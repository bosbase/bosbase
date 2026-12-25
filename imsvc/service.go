package imsvc

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

const (
	// SyncOverlap is how many revisions a sync request goes back: a transaction that committed late can't be missed.
	SyncOverlap = 50

	conversationsTable = "_im_conversations"
	membersTable       = "_im_members"
	messagesTable      = "_im_messages"
	reactionsTable     = "_im_reactions"
	blocksTable        = "_im_blocks"
	presenceTable      = "_im_presence"

	storeKey = "bosbaseIM"

	// KindDirect is a conversation between two users, KindGroup a room with many members (like an XMPP MUC).
	KindDirect = "direct"
	KindGroup  = "group"
	// KindChannel is how a channel is shown to the clients (stored as a group with the channel flag).
	KindChannel = "channel"

	// Kinds of messages: users write texts, the server writes system messages (member added, group renamed...).
	MessageText   = "text"
	MessageSystem = "system"

	// Roles of the members of a group.
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member"

	MaxMembers                = 256
	MaxGroupNameRunes         = 100
	MaxDescriptionRunes       = 500
	MaxGroupAnnouncementRunes = 2000

	// Limits.
	MaxBodyBytes     = 16 * 1024
	MaxMetadataBytes = 4 * 1024
	MaxEmojiBytes    = 32
	MaxPageSize      = 200
	DefaultPageSize  = 50

	// EditWindow is how long the sender can edit a message.
	EditWindow = 15 * time.Minute
	// RetractWindow is how long the sender can retract a message for everybody.
	RetractWindow = 48 * time.Hour

	// Message states of the messages you sent.
	StatusSent      = "sent"
	StatusDelivered = "delivered"
	StatusRead      = "read"

	// Chat states.
	TypingComposing = "composing"
	TypingPaused    = "paused"
)

// Rate limits (variables: the operator can change them with IM_* environment variables, see apis/im.go).
var (
	// SendPerMinute is the number of messages a user can send per minute.
	SendPerMinute = 60
	// ConversationPerSecond is the number of messages a conversation takes per second (the fan out of a message
	// is O(members)).
	ConversationPerSecond = 100
	ReactPerMinute        = 120
	EditPerMinute         = 30
	TypingPer10s          = 20
)

// Error kinds, mapped to HTTP statuses and websocket error codes by the transports.
const (
	ErrBadRequest  = "bad_request"
	ErrForbidden   = "forbidden"
	ErrNotFound    = "not_found"
	ErrBlocked     = "blocked"
	ErrRateLimited = "rate_limited"
	// ErrConflict: the request conflicts with the state (eg. the user is already in a call).
	ErrConflict = "conflict"
	// ErrBusy: the server sheds load, retry (with the same clientId) in a moment.
	ErrBusy = "busy"
)

// Error is an error caused by the request (and not by the server), safe to show to the user.
type Error struct {
	Kind string
	Msg  string
	// RetryAfter, in seconds, is set when the server asks the client to come back later.
	RetryAfter int
}

func (e *Error) Error() string { return e.Msg }

func newErr(kind, msg string) error { return &Error{Kind: kind, Msg: msg} }

// AsError returns the Error wrapped in err, if any.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Service is the instant messaging service of an app.
type Service struct {
	app core.App
	Hub *Hub

	rlMu    sync.Mutex
	rl      map[string][]time.Time
	rlKeep  map[string]time.Duration // window of each rate limit entry, see sweepLimiter
	pending map[string]*time.Timer   // offline notifications waiting for the grace period

	ing *ingest
	mq  *marks
	cc  *convCache
	cl  *calls
	// inbox bounds the concurrent inbox queries (see inbox.go)
	inbox chan struct{}
	// authCols caches the auth collections
	authCols atomic.Pointer[authCache]
	push     *pusher
	tq       *taskQueue
	ak       agentKinds
	// OnMessage, when set, is called (in the ingest worker, so it must not block) for every stored text message.
	OnMessage func(conversation string, m *Message, members []string)
}

// For returns the (lazily created) service of the app.
func For(app core.App) *Service {
	return app.Store().GetOrSet(storeKey, func() any {
		s := &Service{app: app, Hub: newHub(), rl: map[string][]time.Time{}, pending: map[string]*time.Timer{}, cc: newConvCache(), inbox: make(chan struct{}, InboxConcurrency)}
		s.ing = newIngest(s)
		s.mq = newMarks(s)
		s.cl = newCalls(s)
		s.push = newPusher(s)
		s.tq = newTaskQueue(s)
		return s
	}).(*Service)
}

// Shutdown stops the service: the accepted messages are stored, the receipts flushed and the clients are asked to
// reconnect (they find the next instance, or this one after the restart, and catch up with Sync).
func (s *Service) Shutdown() {
	s.tq.close()
	s.push.stop()
	s.cl.close()
	s.ing.close()
	close(s.mq.stop)
	s.mq.wg.Wait()
	s.Hub.CloseAll()
}

func (s *Service) db() dbx.Builder { return s.app.DB() }

// Logger returns the logger of the app.
func (s *Service) Logger() *slog.Logger { return s.app.Logger() }

// allow is a sliding window rate limiter per user and bucket.
func (s *Service) allow(user, bucket string, max int, window time.Duration) bool {
	key := bucket + "|" + user
	now := time.Now()
	cutoff := now.Add(-window)

	s.rlMu.Lock()
	defer s.rlMu.Unlock()

	list := s.rl[key]
	i := 0
	for i < len(list) && list[i].Before(cutoff) {
		i++
	}
	list = list[i:]
	if s.rlKeep == nil {
		s.rlKeep = map[string]time.Duration{}
	}
	s.rlKeep[key] = window
	if len(list) >= max {
		s.rl[key] = list
		return false
	}
	s.rl[key] = append(list, now)
	return true
}

func (s *Service) limit(user, bucket string, max int, window time.Duration) error {
	if !s.allow(user, bucket, max, window) {
		return newErr(ErrRateLimited, "Too many requests, slow down.")
	}
	return nil
}

// ---- model ---------------------------------------------------------------------------------------------------

// Reaction is the emoji a user reacted with.
type Reaction struct {
	User  string `json:"user"`
	Emoji string `json:"emoji"`
}

// Message is a message of a conversation.
type Message struct {
	// Rev grows with every change of any message (new, edited, retracted, reaction): the sync cursor.
	Rev          int64           `json:"rev"`
	Id           string          `json:"id"`
	Conversation string          `json:"conversation"`
	Seq          int64           `json:"seq"`
	Sender       string          `json:"sender"`
	Kind         string          `json:"kind"`
	ClientId     string          `json:"clientId,omitempty"`
	Body         string          `json:"body"`
	ReplyTo      string          `json:"replyTo,omitempty"`
	Metadata     json.RawMessage `json:"metadata"`
	// Type and To come from metadata.collab (see collab.go).
	Type        string     `json:"type,omitempty"`
	To          []string   `json:"to,omitempty"`
	EditedAt    string     `json:"editedAt,omitempty"`
	Retracted   bool       `json:"retracted"`
	RetractedAt string     `json:"retractedAt,omitempty"`
	Reactions   []Reaction `json:"reactions"`
	// Status is set on the messages you sent: sent, delivered or read.
	Status  string `json:"status,omitempty"`
	Created string `json:"created"`
}

// Preview is the last message of a conversation.
type Preview struct {
	Id     string `json:"id"`
	Seq    int64  `json:"seq"`
	Sender string `json:"sender"`
	Kind   string `json:"kind"`
	Body   string `json:"body"`
	// Media is the type of the first attachment of the message ("image", "video", "audio", "file") or "sticker",
	// empty for a plain text: the preview of a message without text ("Photo", "Video"...).
	Media     string `json:"media,omitempty"`
	Retracted bool   `json:"retracted"`
	Created   string `json:"created"`
}

// Member is a member of a conversation.
type Member struct {
	User   string `json:"user"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	Online bool   `json:"online"`
	Joined string `json:"joined"`
}

// Conversation is a conversation as seen by one of its members.
//
// DeliveredSeq and ReadSeq are group wide watermarks: every member has received (read) the messages up to that seq.
// Your messages with a seq up to them are shown as delivered (read).
type Conversation struct {
	Id          string `json:"id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Encrypted conversations are end to end encrypted: the server relays ciphertext and shows no previews.
	Encrypted bool `json:"encrypted"`
	// Announcement is the notice the admins pinned to a group.
	Announcement string   `json:"announcement,omitempty"`
	Peer         string   `json:"peer,omitempty"`
	PeerOnline   bool     `json:"peerOnline"`
	PeerLastSeen string   `json:"peerLastSeen,omitempty"`
	MyRole       string   `json:"myRole,omitempty"`
	MemberCount  int64    `json:"memberCount"`
	Members      []Member `json:"members,omitempty"`
	LastSeq      int64    `json:"lastSeq"`
	LastAt       string   `json:"lastAt"`
	LastMessage  *Preview `json:"lastMessage,omitempty"`
	Unread       int64    `json:"unread"`
	MyRead       int64    `json:"myRead"`
	DeliveredSeq int64    `json:"deliveredSeq"`
	ReadSeq      int64    `json:"readSeq"`
	Muted        bool     `json:"muted"`
	Archived     bool     `json:"archived"`
	// Notify is what you are notified about in a group: all, mentions or none.
	Notify string `json:"notify,omitempty"`
	// ShareDecisions: members who joined later see the earlier decisions.
	ShareDecisions bool   `json:"shareDecisions,omitempty"`
	Blocked        bool   `json:"blocked"`
	Created        string `json:"created"`
	// Channel conversations (kind "channel"): only the publishers (owner, admins) post, the members are subscribers.
	Channel bool   `json:"channel"`
	Slug    string `json:"slug,omitempty"`
	Public  bool   `json:"public"`
	// Feed is the user whose personal feed this channel is.
	Feed string `json:"feed,omitempty"`
	// InviteCode is shown to the publishers of a channel only.
	InviteCode string `json:"inviteCode,omitempty"`
}

type msgRow struct {
	Rev          int64  `db:"rev"`
	Id           string `db:"id"`
	Conversation string `db:"conversation"`
	Seq          int64  `db:"seq"`
	Sender       string `db:"sender"`
	Kind         string `db:"kind"`
	ClientId     string `db:"clientId"`
	Body         string `db:"body"`
	ReplyTo      string `db:"replyTo"`
	Metadata     string `db:"metadata"`
	EditedAt     string `db:"editedAt"`
	RetractedAt  string `db:"retractedAt"`
	Created      string `db:"created"`
}

// ts formats a timestamp column as an RFC 3339 string (” when NULL).
func ts(col string) string {
	return fmt.Sprintf(`COALESCE(to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '')`, col)
}

var messageColumns = `m.[[rev]], m.[[id]], m.[[conversation]], m.[[seq]], m.[[sender]], m.[[kind]], m.[[clientId]], m.[[body]], m.[[replyTo]], m.[[metadata]]::text AS [[metadata]], ` +
	ts("m.[[editedAt]]") + ` AS [[editedAt]], ` + ts("m.[[retractedAt]]") + ` AS [[retractedAt]], ` + ts("m.[[created]]") + ` AS [[created]]`

func (r *msgRow) message() *Message {
	m := &Message{
		Rev: r.Rev, Id: r.Id, Conversation: r.Conversation, Seq: r.Seq, Sender: r.Sender, Kind: r.Kind, ClientId: r.ClientId,
		Body: r.Body, ReplyTo: r.ReplyTo, EditedAt: r.EditedAt, RetractedAt: r.RetractedAt,
		Retracted: r.RetractedAt != "", Created: r.Created, Reactions: []Reaction{},
		Metadata: json.RawMessage("{}"),
	}
	if strings.TrimSpace(r.Metadata) != "" && json.Valid([]byte(r.Metadata)) {
		m.Metadata = json.RawMessage(r.Metadata)
		c := parseCollab(m.Metadata)
		m.Type, m.To = c.Type, c.To
	}
	return m
}

// ---- users ---------------------------------------------------------------------------------------------------

type authCache struct {
	at   time.Time
	cols []*core.Collection
}

// authCollectionsTTL: how long a new or removed auth collection can stay unnoticed on another node (this node drops
// the cache when a collection changes, see DropAuthCache).
const authCollectionsTTL = 10 * time.Second

// DropAuthCache forgets the cached auth collections (a collection was created, changed or deleted).
func (s *Service) DropAuthCache() { s.authCols.Store(nil) }

func (s *Service) authCollections() []*core.Collection {
	if c := s.authCols.Load(); c != nil && time.Since(c.at) < authCollectionsTTL {
		return c.cols
	}
	all, err := s.app.FindAllCollections(core.CollectionTypeAuth)
	if err != nil {
		return nil
	}
	out := make([]*core.Collection, 0, len(all))
	for _, c := range all {
		if c.Name != core.CollectionNameSuperusers {
			out = append(out, c)
		}
	}
	s.authCols.Store(&authCache{at: time.Now(), cols: out})
	return out
}

func displayName(r *core.Record) string {
	for _, f := range []string{"name", "username", "displayName"} {
		if v := strings.TrimSpace(r.GetString(f)); v != "" {
			return v
		}
	}
	if len(r.Id) > 6 {
		return "user-" + r.Id[:6]
	}
	return "user-" + r.Id
}

func (s *Service) findUser(id string) *core.Record {
	for _, c := range s.authCollections() {
		if r, err := s.app.FindRecordById(c, id); err == nil {
			return r
		}
	}
	return nil
}

// UserName returns the display name of a user (never the e-mail).
func (s *Service) UserName(id string) string {
	if r := s.findUser(id); r != nil {
		return displayName(r)
	}
	return "deleted user"
}

// ResolveUser finds a user by id or e-mail for viewer and returns the id and the display name.
func (s *Service) ResolveUser(viewer, ref string) (string, string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", newErr(ErrBadRequest, "The user is required.")
	}
	if strings.Contains(ref, "@") {
		// e-mail lookups could be used to find out who has an account
		if err := s.limit(viewer, "lookup", 30, time.Minute); err != nil {
			return "", "", err
		}
	}
	for _, c := range s.authCollections() {
		var r *core.Record
		var err error
		if strings.Contains(ref, "@") {
			r, err = s.app.FindAuthRecordByEmail(c, ref)
		} else {
			r, err = s.app.FindRecordById(c, ref)
		}
		if err == nil && r != nil {
			return r.Id, displayName(r), nil
		}
	}
	return "", "", newErr(ErrNotFound, "User not found.")
}

// ---- conversations -------------------------------------------------------------------------------------------

// directKey is unique per pair of users and mode: the same two users can have a normal and an end to end encrypted
// direct conversation (like the secret chats of Telegram).
func directKey(a, b string, encrypted bool) string {
	if a > b {
		a, b = b, a
	}
	if encrypted {
		return a + "|" + b + "|e2ee"
	}
	return a + "|" + b
}

type memberRow struct {
	Conversation string `db:"conversation"`
	User         string `db:"user"`
	Role         string `db:"role"`
	Since        int64  `db:"since"`
	Delivered    int64  `db:"delivered"`
	Read         int64  `db:"read"`
	Muted        bool   `db:"muted"`
	Archived     bool   `db:"archived"`
	Joined       string `db:"joined"`
	Notify       string `db:"notify"`
}

const memberColumns = `[[conversation]], [[user]], [[role]], [[since]], [[delivered]], [[read]], [[muted]], [[archived]], [[notify]], ` +
	`COALESCE(to_char([[joined]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[joined]]`

type convInfo struct {
	Id           string `db:"id"`
	Kind         string `db:"kind"`
	Name         string `db:"name"`
	Description  string `db:"description"`
	Announcement string `db:"announcement"`
	Encrypted    bool   `db:"encrypted"`
	CreatedBy    string `db:"createdBy"`
	LastSeq      int64  `db:"lastSeq"`
	Channel      bool   `db:"channel"`
}

// access is a conversation seen by one of its members.
type access struct {
	Conv    convInfo
	Me      memberRow
	Members []string // every member, the user included
}

// Others returns the members other than the user.
func (a *access) Others(user string) []string {
	out := make([]string, 0, len(a.Members))
	for _, m := range a.Members {
		if m != user {
			out = append(out, m)
		}
	}
	return out
}

func (a *access) isGroup() bool { return a.Conv.Kind == KindGroup }

// peer returns the other member of a direct conversation.
func (a *access) peer(user string) string {
	if a.isGroup() {
		return ""
	}
	if o := a.Others(user); len(o) > 0 {
		return o[0]
	}
	return ""
}

// open loads a conversation of the user (from the membership cache); a conversation the user isn't a member of
// doesn't exist for them.
func (s *Service) open(user, conversation string) (*access, error) {
	return s.openAs(user, conversation, false)
}

// openFresh is open without the cache (the operations that manage a conversation).
func (s *Service) openFresh(user, conversation string) (*access, error) {
	return s.openAs(user, conversation, true)
}

func (s *Service) openAs(user, conversation string, fresh bool) (*access, error) {
	// the row of the user first: who is not a member doesn't make the server load anything else
	var me memberRow
	if err := s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
		Bind(dbx.Params{"c": conversation, "u": user}).One(&me); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, newErr(ErrNotFound, "Conversation not found.")
		}
		return nil, err
	}
	c, err := s.loadConv(conversation, fresh)
	if err != nil {
		return nil, err
	}
	members := c.members
	if !slices.Contains(members, user) {
		// joined a moment ago on another node
		if c, err = s.loadConv(conversation, true); err != nil {
			return nil, err
		}
		members = c.members
	}
	return &access{Conv: c.conv, Me: me, Members: members}, nil
}

func (s *Service) memberIds(conversation string) []string {
	c, err := s.loadConv(conversation, false)
	if err != nil {
		return nil
	}
	return c.members
}

// marks returns the group wide delivered and read watermarks of a conversation.
func (s *Service) marks(conversation string) (delivered, read int64) {
	var r struct {
		Delivered int64 `db:"delivered"`
		Read      int64 `db:"read"`
	}
	_ = s.db().NewQuery(`SELECT COALESCE(MIN([[delivered]]), 0) AS [[delivered]], COALESCE(MIN([[read]]), 0) AS [[read]] FROM {{_im_members}} WHERE [[conversation]] = {:c}
		AND NOT (SELECT [[channel]] FROM {{_im_conversations}} WHERE [[id]] = {:c})`).
		Bind(dbx.Params{"c": conversation}).One(&r)
	return r.Delivered, r.Read
}

type convRow struct {
	Id          string `db:"id"`
	Kind        string `db:"kind"`
	Name        string `db:"name"`
	Description string `db:"description"`
	Announce    string `db:"announcement"`
	Encrypted   bool   `db:"encrypted"`
	LastSeq     int64  `db:"lastSeq"`
	LastAt      string `db:"lastAt"`
	Created     string `db:"created"`
	Role        string `db:"role"`
	Muted       bool   `db:"muted"`
	Archived    bool   `db:"archived"`
	MyRead      int64  `db:"myRead"`
	Peer        string `db:"peer"`
	MemberCount int64  `db:"memberCount"`
	DeliveredSq int64  `db:"deliveredSeq"`
	ReadSq      int64  `db:"readSeq"`
	Unread      int64  `db:"unread"`
	Notify      string `db:"notify"`
	Share       bool   `db:"shareDecisions"`
	Channel     bool   `db:"channel"`
	Slug        string `db:"slug"`
	Public      bool   `db:"public"`
	Feed        string `db:"feed"`

	LmId        string `db:"lmId"`
	LmSeq       int64  `db:"lmSeq"`
	LmSender    string `db:"lmSender"`
	LmKind      string `db:"lmKind"`
	LmBody      string `db:"lmBody"`
	LmMedia     string `db:"lmMedia"`
	LmRetracted string `db:"lmRetracted"`
	LmCreated   string `db:"lmCreated"`
}

var convSelect = `
	SELECT c.[[id]], c.[[kind]], c.[[name]], c.[[description]], c.[[announcement]], c.[[encrypted]], c.[[lastSeq]],
		` + `COALESCE(to_char(c.[[lastAt]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[lastAt]],
		` + `COALESCE(to_char(c.[[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[created]],
		mm.[[role]], mm.[[muted]], mm.[[archived]], mm.[[read]] AS [[myRead]],
		COALESCE((SELECT p.[[user]] FROM {{_im_members}} p WHERE p.[[conversation]] = c.[[id]] AND p.[[user]] <> {:me} AND c.[[kind]] = 'direct' LIMIT 1), '') AS [[peer]],
		c.[[memberCount]],
		CASE WHEN c.[[channel]] THEN 0 ELSE COALESCE((SELECT MIN(p.[[delivered]]) FROM {{_im_members}} p WHERE p.[[conversation]] = c.[[id]]), 0) END AS [[deliveredSeq]],
		CASE WHEN c.[[channel]] THEN 0 ELSE COALESCE((SELECT MIN(p.[[read]]) FROM {{_im_members}} p WHERE p.[[conversation]] = c.[[id]]), 0) END AS [[readSeq]],
		c.[[channel]], COALESCE(c.[[slug]], '') AS [[slug]], c.[[public]], COALESCE(c.[[feedOwner]], '') AS [[feed]],
		(SELECT COUNT(*) FROM {{_im_messages}} x WHERE x.[[conversation]] = c.[[id]] AND x.[[seq]] > mm.[[read]]
			AND x.[[sender]] <> {:me} AND x.[[kind]] = 'text' AND x.[[retractedAt]] IS NULL AND ` + visibleSQL("c.[[kind]]", "mm.[[notify]]", "x") + `) AS [[unread]],
		mm.[[notify]], c.[[shareDecisions]],
		COALESCE(lm.[[id]], '') AS [[lmId]], COALESCE(lm.[[seq]], 0) AS [[lmSeq]], COALESCE(lm.[[sender]], '') AS [[lmSender]], COALESCE(lm.[[kind]], '') AS [[lmKind]], COALESCE(lm.[[body]], '') AS [[lmBody]],
		COALESCE(lm.[[metadata]]->'attachments'->0->>'type', CASE WHEN lm.[[metadata]] ? 'sticker' THEN 'sticker' END, '') AS [[lmMedia]],
		` + `COALESCE(to_char(lm.[[retractedAt]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[lmRetracted]],
		` + `COALESCE(to_char(lm.[[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[lmCreated]]
	FROM {{_im_conversations}} c
	JOIN {{_im_members}} mm ON mm.[[conversation]] = c.[[id]] AND mm.[[user]] = {:me}
	LEFT JOIN LATERAL (SELECT * FROM {{_im_messages}} x WHERE x.[[conversation]] = c.[[id]] AND x.[[seq]] > mm.[[since]] ORDER BY x.[[seq]] DESC LIMIT 1) lm ON TRUE`

func previewOf(body string) string {
	body = strings.TrimSpace(body)
	if utf8.RuneCountInString(body) > 200 {
		return string([]rune(body)[:200]) + "…"
	}
	return body
}

func (s *Service) conversationFromRow(me string, r *convRow, blocked map[string]bool) *Conversation {
	c := &Conversation{
		Id: r.Id, Kind: r.Kind, Description: r.Description, Announcement: r.Announce, Encrypted: r.Encrypted, MyRole: r.Role, MemberCount: r.MemberCount, Notify: r.Notify, ShareDecisions: r.Share,
		LastSeq: r.LastSeq, LastAt: r.LastAt, Unread: r.Unread, MyRead: r.MyRead,
		DeliveredSeq: r.DeliveredSq, ReadSeq: r.ReadSq, Muted: r.Muted, Archived: r.Archived, Created: r.Created,
	}
	if r.Kind == KindDirect {
		c.Peer = r.Peer
		c.Title = s.UserName(r.Peer)
		c.Blocked = blocked[r.Peer]
		c.MyRole = ""
		if s.presenceVisible(me, r.Peer, blocked) {
			c.PeerOnline = s.Hub.Online(r.Peer)
			if !c.PeerOnline {
				c.PeerLastSeen = s.lastSeen(r.Peer)
			}
		}
	} else {
		c.Title = r.Name
	}
	if r.Channel {
		c.Kind, c.Channel, c.Slug, c.Public, c.Feed = KindChannel, true, r.Slug, r.Public, r.Feed
	}
	if r.LmId != "" {
		p := &Preview{Id: r.LmId, Seq: r.LmSeq, Sender: r.LmSender, Kind: r.LmKind, Retracted: r.LmRetracted != "", Created: r.LmCreated}
		if !p.Retracted && r.LmKind == MessageText && !r.Encrypted {
			p.Body = previewOf(r.LmBody)
			p.Media = r.LmMedia
		}
		c.LastMessage = p
	}
	return c
}

// presenceVisible: a user's presence is hidden from the users they blocked and from the users that blocked them.
func (s *Service) presenceVisible(me, peer string, blockedByMe map[string]bool) bool {
	if blockedByMe[peer] {
		return false
	}
	return !s.isBlocked(peer, me)
}

// Open returns the direct conversation with the peer, creating it when needed. With encrypted it is the end to end
// encrypted conversation of the two users (a different conversation than the normal one).
func (s *Service) Open(user, peer string, encrypted bool) (*Conversation, error) {
	return s.open2(user, peer, encrypted, true)
}

func (s *Service) open2(user, peer string, encrypted, checkApproval bool) (*Conversation, error) {
	if peer == "" || peer == user {
		return nil, newErr(ErrBadRequest, "Choose another user to chat with.")
	}
	if s.findUser(peer) == nil {
		return nil, newErr(ErrNotFound, "User not found.")
	}
	if s.isBlocked(peer, user) {
		return nil, newErr(ErrBlocked, "You can't message this user.")
	}
	if checkApproval && !s.mayChat(user, peer) {
		return nil, approvalErr(s.UserName(peer))
	}

	key := directKey(user, peer, encrypted)
	var id string
	err := s.app.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery(`
			INSERT INTO {{_im_conversations}} ([[kind]], [[directKey]], [[createdBy]], [[encrypted]]) VALUES ('direct', {:key}, {:by}, {:enc})
			ON CONFLICT ([[directKey]]) WHERE [[directKey]] IS NOT NULL DO UPDATE SET [[kind]] = EXCLUDED.[[kind]]
			RETURNING [[id]]`).Bind(dbx.Params{"key": key, "by": user, "enc": encrypted}).Row(&id); err != nil {
			return err
		}
		for _, u := range []string{user, peer} {
			if _, err := tx.DB().NewQuery(`
				INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]]) VALUES ({:c}, {:u}, 'member') ON CONFLICT DO NOTHING`).
				Bind(dbx.Params{"c": id, "u": u}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Conversation(user, id)
}

func (s *Service) conversationWithoutMembers(user, id string) (*Conversation, error) {
	var r convRow
	err := s.db().NewQuery(convSelect + ` WHERE c.[[id]] = {:id}`).Bind(dbx.Params{"me": user, "id": id}).One(&r)
	if err != nil {
		return nil, newErr(ErrNotFound, "Conversation not found.")
	}
	return s.conversationFromRow(user, &r, s.blockedSet(user)), nil
}

// Conversation returns a conversation of the user; for groups with the list of the members.
func (s *Service) Conversation(user, id string) (*Conversation, error) {
	c, err := s.conversationWithoutMembers(user, id)
	if err != nil {
		return nil, err
	}
	switch {
	case c.Channel:
		// subscribers are not listed to each other: everybody sees the publishers, the publishers can page the rest
		c.Members = s.Publishers(c.Id)
		if isAdmin(c.MyRole) {
			_ = s.db().NewQuery(`SELECT [[inviteCode]] FROM {{_im_conversations}} WHERE [[id]] = {:c} AND [[inviteCode]] IS NOT NULL`).Bind(dbx.Params{"c": c.Id}).Row(&c.InviteCode)
		}
	case c.Kind == KindGroup:
		c.Members = s.Members(c.Id)
	}
	return c, nil
}

// ListOptions of Conversations.
type ListOptions struct {
	// Kind limits the list: "channel" for the subscribed channels, "chat" for the chats without the channels.
	Kind     string
	Archived bool
	Limit    int
	Offset   int
}

// Conversations lists the conversations of the user, the most recently active first.
func (s *Service) Conversations(user string, o ListOptions) ([]*Conversation, error) {
	limit := o.Limit
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	if o.Offset < 0 {
		o.Offset = 0
	}
	var rows []convRow
	kind := ""
	switch o.Kind {
	case "channel":
		kind = ` AND c.[[channel]]`
	case "chat":
		kind = ` AND NOT c.[[channel]]`
	}
	err := s.db().NewQuery(convSelect + ` WHERE mm.[[archived]] = {:archived}` + kind + ` ORDER BY c.[[lastAt]] DESC, c.[[id]] LIMIT {:limit} OFFSET {:offset}`).
		Bind(dbx.Params{"me": user, "archived": o.Archived, "limit": limit, "offset": o.Offset}).All(&rows)
	if err != nil {
		return nil, err
	}
	blocked := s.blockedSet(user)
	out := make([]*Conversation, 0, len(rows))
	for i := range rows {
		out = append(out, s.conversationFromRow(user, &rows[i], blocked))
	}
	return out, nil
}

// Members lists the members of a conversation, the owner first.
func (s *Service) Members(conversation string) []Member {
	var rows []memberRow
	_ = s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c}
		ORDER BY CASE [[role]] WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, [[joined]], [[user]]`).Bind(dbx.Params{"c": conversation}).All(&rows)
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, Member{User: r.User, Name: s.UserName(r.User), Role: r.Role, Online: s.Hub.Online(r.User), Joined: r.Joined})
	}
	return out
}

// SetFlags updates the mute / archive flags of a conversation for the user.
func (s *Service) SetFlags(user, conversation string, muted, archived *bool) error {
	if _, err := s.open(user, conversation); err != nil {
		return err
	}
	if muted != nil {
		if _, err := s.db().NewQuery(`UPDATE {{_im_members}} SET [[muted]] = {:v} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
			Bind(dbx.Params{"v": *muted, "c": conversation, "u": user}).Execute(); err != nil {
			return err
		}
	}
	if archived != nil {
		if _, err := s.db().NewQuery(`UPDATE {{_im_members}} SET [[archived]] = {:v} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
			Bind(dbx.Params{"v": *archived, "c": conversation, "u": user}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

// ---- blocks --------------------------------------------------------------------------------------------------

func (s *Service) isBlocked(blocker, blocked string) bool {
	var n int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_blocks}} WHERE [[user]] = {:a} AND [[blocked]] = {:b}`).
		Bind(dbx.Params{"a": blocker, "b": blocked}).Row(&n)
	return n > 0
}

func (s *Service) blockedSet(user string) map[string]bool {
	set := map[string]bool{}
	var ids []string
	if err := s.db().NewQuery(`SELECT [[blocked]] FROM {{_im_blocks}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Column(&ids); err == nil {
		for _, id := range ids {
			set[id] = true
		}
	}
	return set
}

// BlockedUsers lists the users blocked by the user.
func (s *Service) BlockedUsers(user string) []map[string]string {
	out := []map[string]string{}
	ids := make([]string, 0)
	for id := range s.blockedSet(user) {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, map[string]string{"user": id, "name": s.UserName(id)})
	}
	return out
}

// Block stops the exchange of messages with a user.
func (s *Service) Block(user, target string) error {
	if target == "" || target == user {
		return newErr(ErrBadRequest, "Choose another user.")
	}
	_, err := s.db().NewQuery(`INSERT INTO {{_im_blocks}} ([[user]], [[blocked]]) VALUES ({:u}, {:b}) ON CONFLICT DO NOTHING`).
		Bind(dbx.Params{"u": user, "b": target}).Execute()
	return err
}

// Unblock removes a block.
func (s *Service) Unblock(user, target string) error {
	_, err := s.db().NewQuery(`DELETE FROM {{_im_blocks}} WHERE [[user]] = {:u} AND [[blocked]] = {:b}`).
		Bind(dbx.Params{"u": user, "b": target}).Execute()
	return err
}

// ---- messages ------------------------------------------------------------------------------------------------

// SendInput is a message to send. Provide Conversation or Peer.
type SendInput struct {
	Conversation string
	Peer         string
	// Encrypted: with Peer, send into the end to end encrypted conversation (the body is then a ciphertext envelope).
	Encrypted bool
	// ClientId makes the send idempotent: sending the same ClientId twice stores the message once.
	ClientId string
	Body     string
	ReplyTo  string
	Metadata map[string]any
	// Type is question, answer, decision, result, notice or empty. To addresses the message to members.
	Type string
	To   []string
	// Replaces is the id of the decision this decision takes the place of.
	Replaces string
	// Agent is set when an AI writes (the request came over MCP).
	Agent bool
}

func cleanBody(body string) (string, error) {
	body = strings.ReplaceAll(body, "\x00", "")
	if strings.TrimSpace(body) == "" {
		return "", newErr(ErrBadRequest, "The message is empty.")
	}
	if len(body) > MaxBodyBytes {
		return "", newErr(ErrBadRequest, fmt.Sprintf("The message is too long (max %d bytes).", MaxBodyBytes))
	}
	if !utf8.ValidString(body) {
		return "", newErr(ErrBadRequest, "The message is not valid UTF-8.")
	}
	return body, nil
}

// hasMedia tells whether the metadata of a message describes media: metadata.attachments (a list of {type, url, ...})
// or metadata.sticker. The server doesn't store or inspect the files (they live in the object storage), it only
// keeps this description with the message.
func hasMedia(meta map[string]any) bool {
	if a, ok := meta["attachments"].([]any); ok && len(a) > 0 {
		return true
	}
	_, ok := meta["sticker"].(map[string]any)
	return ok
}

// checkMedia validates the shape of metadata.attachments so that clients can rely on it.
func checkMedia(meta map[string]any) error {
	list, ok := meta["attachments"]
	if !ok {
		return nil
	}
	items, _ := list.([]any)
	if len(items) > 10 {
		return newErr(ErrBadRequest, "A message has at most 10 attachments.")
	}
	for _, it := range items {
		a, ok := it.(map[string]any)
		if !ok {
			return newErr(ErrBadRequest, "Every attachment must be an object {type, url, ...}.")
		}
		if t, _ := a["type"].(string); t == "" {
			return newErr(ErrBadRequest, "Every attachment needs a type (image, video, audio or file).")
		}
		if u, _ := a["url"].(string); u == "" || len(u) > 2048 {
			return newErr(ErrBadRequest, "Every attachment needs a url (max 2048 characters).")
		}
	}
	return nil
}

// checkDirect refuses to talk to a user who blocked you (and to a user you blocked) in a direct conversation.
func (s *Service) checkDirect(a *access, user string) error {
	if a.isGroup() {
		return nil
	}
	peer := a.peer(user)
	if s.isBlocked(peer, user) {
		return newErr(ErrBlocked, "You can't message this user.")
	}
	if s.isBlocked(user, peer) {
		return newErr(ErrBlocked, "You blocked this user. Unblock them to send a message.")
	}
	return nil
}

// directId returns the existing direct conversation the user may write to, "" when Open has to decide (no
// conversation yet, or it would refuse).
func (s *Service) directId(user, peer string, encrypted bool) string {
	if peer == "" || peer == user {
		return ""
	}
	var id string
	_ = s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[directKey]] = {:k}`).
		Bind(dbx.Params{"k": directKey(user, peer, encrypted)}).Row(&id)
	if id == "" || !s.mayChat(user, peer) {
		return ""
	}
	return id
}

// Send stores a message and delivers it to the connected clients of the members.
func (s *Service) Send(user string, in SendInput) (*Message, error) {
	// a message that carries an attachment or a sticker may have no text (a photo without a caption)
	body, err := "", error(nil)
	if !(strings.TrimSpace(in.Body) == "" && !in.Encrypted && hasMedia(in.Metadata)) {
		if body, err = cleanBody(in.Body); err != nil {
			return nil, err
		}
	}
	if err := checkMedia(in.Metadata); err != nil {
		return nil, err
	}
	// PostgreSQL has no NUL in text: it would fail the whole batch the message is stored with
	in.ClientId, in.ReplyTo = strings.ReplaceAll(in.ClientId, "\x00", ""), strings.ReplaceAll(in.ReplyTo, "\x00", "")
	if len(in.ClientId) > 100 {
		return nil, newErr(ErrBadRequest, "clientId is too long (max 100).")
	}
	if in.Type != "" && !slices.Contains(messageTypes, in.Type) {
		return nil, newErr(ErrBadRequest, "type must be "+strings.Join(messageTypes, ", ")+" or empty.")
	}
	// "none": the decision adds to the others
	addsToDecisions := in.Replaces == "none"
	if addsToDecisions {
		in.Replaces = ""
	}
	if in.Replaces != "" {
		if in.Type != "" && in.Type != TypeDecision {
			return nil, newErr(ErrBadRequest, "Only a decision can replace a decision.")
		}
		in.Type = TypeDecision
	}
	// metadata.collab is written by the server only
	if _, ok := in.Metadata["collab"]; ok {
		in.Metadata = maps.Clone(in.Metadata)
		delete(in.Metadata, "collab")
	}
	meta := "{}"
	if len(in.Metadata) > 0 {
		raw, err := json.Marshal(in.Metadata)
		if err != nil || len(raw) > MaxMetadataBytes {
			return nil, newErr(ErrBadRequest, fmt.Sprintf("metadata must be a JSON object of at most %d bytes.", MaxMetadataBytes))
		}
		meta = string(raw)
	}

	conversation := in.Conversation
	if conversation == "" {
		conversation = s.directId(user, in.Peer, in.Encrypted)
	}
	if conversation == "" {
		c, err := s.Open(user, in.Peer, in.Encrypted)
		if err != nil {
			return nil, err
		}
		conversation = c.Id
	}
	a, err := s.open(user, conversation)
	if err != nil {
		return nil, err
	}
	if err := s.checkDirect(a, user); err != nil {
		return nil, err
	}
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers of this channel can post.")
	}
	if a.Conv.Encrypted {
		// the server can't read the message, it only refuses what is not a ciphertext envelope
		if err := ValidateEnvelope(body); err != nil {
			return nil, err
		}
		if len(in.Metadata) > 0 || in.Type != "" || len(in.To) > 0 {
			return nil, newErr(ErrBadRequest, "metadata, type and to are not allowed in an encrypted conversation: put it inside the encrypted payload.")
		}
	}

	// no lookup of the clientId here: the insert skips a message that was stored already (unique index) and the
	// answer is then the stored message, so the hot path has no extra query
	var parent *replyParent
	if in.ReplyTo != "" {
		parent = &replyParent{}
		if err := s.db().NewQuery(`SELECT [[sender]], [[metadata]]::text AS [[metadata]] FROM {{_im_messages}} WHERE [[id]] = {:id} AND [[conversation]] = {:c} AND [[seq]] > {:since}`).
			Bind(dbx.Params{"id": in.ReplyTo, "c": conversation, "since": a.Me.Since}).One(parent); err != nil {
			return nil, newErr(ErrBadRequest, "The message you reply to is not in this conversation.")
		}
	}
	collab := collabMeta{Type: in.Type, Replaces: in.Replaces}
	if in.Replaces != "" {
		var n int
		if err := s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_messages}} WHERE [[id]] = {:id} AND [[conversation]] = {:c} AND [[seq]] > {:since}
			AND ([[metadata]]->'collab'->>'type') = 'decision'`).Bind(dbx.Params{"id": in.Replaces, "c": conversation, "since": s.decisionsSince(a)}).Row(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, newErr(ErrBadRequest, "The message you replace is not a decision of this conversation.")
		}
	}
	if collab.To, err = recipients(a, user, in.To); err != nil {
		return nil, err
	}
	// a reply to a question is its answer and goes back to who asked
	if parent != nil && parent.Sender != user && collab.Type == "" && !a.Conv.Encrypted && !a.Conv.Channel &&
		parseCollab([]byte(parent.Metadata)).Type == TypeQuestion {
		collab.Type = TypeAnswer
		if len(collab.To) == 0 && slices.Contains(a.Members, parent.Sender) {
			collab.To = []string{parent.Sender}
		}
	}
	// nobody can answer a channel post, so a channel has no loops to guard against
	agent := !a.Conv.Channel && (in.Agent || s.isAgent(user))
	collab.Agent = agent && !a.Conv.Encrypted
	if agent {
		// a retry of a stored message is not a new one
		var stored *Message
		if in.ClientId != "" {
			stored, _ = s.byClientId(conversation, user, in.ClientId)
		}
		if stored != nil {
			return s.withStatus(user, stored), nil
		}
		if in.Type == TypeDecision && in.Replaces == "" && !addsToDecisions {
			if err := s.checkDecisions(a); err != nil {
				return nil, err
			}
		}
		if collab.Hop, err = s.checkAgent(user, conversation, parent); err != nil {
			return nil, err
		}
		if a.Conv.Encrypted {
			collab.Hop = 0
		}
	}
	if collab.Type != "" || len(collab.To) > 0 || collab.Agent {
		merged := maps.Clone(in.Metadata)
		if merged == nil {
			merged = map[string]any{}
		}
		merged["collab"] = collab
		raw, err := json.Marshal(merged)
		if err != nil {
			return nil, newErr(ErrBadRequest, "Invalid metadata.")
		}
		meta = string(raw)
	}
	if err := s.limit(user, "send", SendPerMinute, time.Minute); err != nil {
		return nil, err
	}

	if err := s.limit(conversation, "conv", ConversationPerSecond, time.Second); err != nil {
		return nil, newErr(ErrRateLimited, "This conversation is too busy, slow down.")
	}
	// the message is stored by the group commit worker, which also pushes it to the members
	msg, err := s.ing.submit(&sendReq{conv: conversation, sender: user, clientId: in.ClientId, body: body, replyTo: in.ReplyTo, meta: meta, members: a.Members, collab: collab, agent: agent})
	if err != nil {
		if in.ClientId != "" {
			if _, ok := AsError(err); !ok {
				// the commit may have succeeded although the answer was lost: a retry finds it
				if m, _ := s.byClientId(conversation, user, in.ClientId); m != nil {
					return s.withStatus(user, m), nil
				}
			}
		}
		return nil, err
	}
	return msg, nil
}

// withStatus returns a copy of the message with the sent / delivered / read state for its sender.
func (s *Service) withStatus(user string, m *Message) *Message {
	d, r := s.marks(m.Conversation)
	out := *m
	out.Status = statusFor(user, &out, d, r)
	return &out
}

// insertMessage appends a message to a conversation (inside a transaction) and moves the sender's marks.
func insertMessage(tx dbx.Builder, conversation, sender, kind, clientId, body, replyTo, meta string) (string, int64, error) {
	var seq int64
	if err := tx.NewQuery(`UPDATE {{_im_conversations}} SET [[lastSeq]] = [[lastSeq]] + 1, [[lastAt]] = NOW()
		WHERE [[id]] = {:c} RETURNING [[lastSeq]]`).Bind(dbx.Params{"c": conversation}).Row(&seq); err != nil {
		return "", 0, err
	}
	var id string
	if err := tx.NewQuery(`INSERT INTO {{_im_messages}} ([[conversation]], [[seq]], [[sender]], [[kind]], [[clientId]], [[body]], [[replyTo]], [[metadata]])
		VALUES ({:c}, {:seq}, {:sender}, {:kind}, {:cid}, {:body}, {:reply}, {:meta}::jsonb) RETURNING [[id]]`).
		Bind(dbx.Params{"c": conversation, "seq": seq, "sender": sender, "kind": kind, "cid": clientId, "body": body, "reply": replyTo, "meta": meta}).Row(&id); err != nil {
		return "", 0, err
	}
	// the sender has obviously read and received what they sent
	_, err := tx.NewQuery(`UPDATE {{_im_members}} SET [[read]] = GREATEST([[read]], {:seq}), [[delivered]] = GREATEST([[delivered]], {:seq})
		WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).Bind(dbx.Params{"seq": seq, "c": conversation, "u": sender}).Execute()
	return id, seq, err
}

func (s *Service) byClientId(conversation, sender, clientId string) (*Message, error) {
	var id string
	if err := s.db().NewQuery(`SELECT [[id]] FROM {{_im_messages}} WHERE [[conversation]] = {:c} AND [[sender]] = {:s} AND [[clientId]] = {:cid}`).
		Bind(dbx.Params{"c": conversation, "s": sender, "cid": clientId}).Row(&id); err != nil {
		return nil, err
	}
	return s.messageById(id)
}

func (s *Service) messageById(id string) (*Message, error) {
	var r msgRow
	if err := s.db().NewQuery(`SELECT ` + messageColumns + ` FROM {{_im_messages}} m WHERE m.[[id]] = {:id}`).
		Bind(dbx.Params{"id": id}).One(&r); err != nil {
		return nil, newErr(ErrNotFound, "Message not found.")
	}
	m := r.message()
	s.attachReactions("", []*Message{m})
	return m, nil
}

// accessibleMessage loads a message of a conversation the user is a member of (and was a member of when it was sent).
func (s *Service) accessibleMessage(user, id string) (*Message, *access, error) {
	m, err := s.messageById(id)
	if err != nil {
		return nil, nil, err
	}
	a, err := s.open(user, m.Conversation)
	if err != nil || m.Seq <= a.Me.Since {
		return nil, nil, newErr(ErrNotFound, "Message not found.")
	}
	return m, a, nil
}

// attachReactions loads the reactions of the messages as seen by viewer ("" sees everything): the subscribers of a
// channel don't see each other, so only the publishers get the ids of the other users who reacted.
func (s *Service) attachReactions(viewer string, msgs []*Message) {
	if len(msgs) == 0 {
		return
	}
	params := dbx.Params{"viewer": viewer}
	holders := make([]string, len(msgs))
	byId := make(map[string]*Message, len(msgs))
	for i, m := range msgs {
		k := fmt.Sprintf("m%d", i)
		holders[i] = "{:" + k + "}"
		params[k] = m.Id
		byId[m.Id] = m
	}
	var rows []struct {
		Message string `db:"message"`
		User    string `db:"user"`
		Emoji   string `db:"emoji"`
	}
	if err := s.db().NewQuery(`SELECT r.[[message]], r.[[emoji]], CASE
			WHEN {:viewer}::text = '' OR r.[[user]] = {:viewer} OR NOT c.[[channel]] OR EXISTS (SELECT 1 FROM {{_im_members}} v
				WHERE v.[[conversation]] = c.[[id]] AND v.[[user]] = {:viewer} AND v.[[role]] IN ('owner', 'admin'))
			THEN r.[[user]] ELSE '' END AS [[user]]
		FROM {{_im_reactions}} r
		JOIN {{_im_messages}} x ON x.[[id]] = r.[[message]]
		JOIN {{_im_conversations}} c ON c.[[id]] = x.[[conversation]]
		WHERE r.[[message]] IN (` + strings.Join(holders, ",") + `) ORDER BY r.[[emoji]], r.[[user]]`).Bind(params).All(&rows); err != nil {
		return
	}
	for _, r := range rows {
		if m := byId[r.Message]; m != nil {
			m.Reactions = append(m.Reactions, Reaction{User: r.User, Emoji: r.Emoji})
		}
	}
}

// statusFor is the state of a message you sent given the group wide watermarks.
func statusFor(viewer string, m *Message, delivered, read int64) string {
	if m.Sender != viewer || m.Kind != MessageText {
		return ""
	}
	switch {
	case m.Seq <= read:
		return StatusRead
	case m.Seq <= delivered:
		return StatusDelivered
	}
	return StatusSent
}

// MessagesOptions of Messages.
type MessagesOptions struct {
	// After returns the messages with a greater seq, oldest first (catch up).
	After int64
	// Before returns the messages with a smaller seq (history paging); 0 means the latest.
	Before int64
	Limit  int
}

// Messages lists the messages of a conversation, oldest first. Reading marks the messages of the others as
// delivered. A member of a group only sees the messages sent since they joined.
func (s *Service) Messages(user, conversation string, o MessagesOptions) ([]*Message, error) {
	a, err := s.open(user, conversation)
	if err != nil {
		return nil, err
	}
	limit := o.Limit
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}

	var rows []msgRow
	q := `SELECT ` + messageColumns + ` FROM {{_im_messages}} m WHERE m.[[conversation]] = {:c} AND m.[[seq]] > {:since}`
	params := dbx.Params{"c": conversation, "limit": limit, "since": a.Me.Since}
	reverse := false
	switch {
	case o.After > 0:
		q += ` AND m.[[seq]] > {:after} ORDER BY m.[[seq]] ASC LIMIT {:limit}`
		params["after"] = o.After
	case o.Before > 0:
		q += ` AND m.[[seq]] < {:before} ORDER BY m.[[seq]] DESC LIMIT {:limit}`
		params["before"] = o.Before
		reverse = true
	default:
		q += ` ORDER BY m.[[seq]] DESC LIMIT {:limit}`
		reverse = true
	}
	if err := s.db().NewQuery(q).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	if reverse {
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
	}

	msgs := make([]*Message, len(rows))
	var maxFromOthers int64
	for i := range rows {
		msgs[i] = rows[i].message()
		if msgs[i].Sender != user && msgs[i].Seq > maxFromOthers {
			maxFromOthers = msgs[i].Seq
		}
	}
	s.attachReactions(user, msgs)
	if maxFromOthers > 0 {
		s.advance(user, conversation, maxFromOthers, false)
	}
	d, r := s.marks(conversation)
	for _, m := range msgs {
		m.Status = statusFor(user, m, d, r)
	}
	return msgs, nil
}

// advance records that the user received (or read) the conversation up to seq. The write is merged with the other
// confirmations and flushed in a batch (see marks.go); the user's own devices learn about a read at once.
func (s *Service) advance(user, conversation string, seq int64, read bool) bool {
	if read {
		s.noteMark(conversation, user, seq, seq)
		s.Hub.Publish([]string{user}, Event{"type": "mark", "conversation": conversation, "user": user, "kind": "read", "seq": seq})
	} else {
		s.noteMark(conversation, user, seq, 0)
	}
	return true
}

// MarkRead marks the messages of the conversation up to seq (0 = all) as read and returns the unread count.
func (s *Service) MarkRead(user, conversation string, upTo int64) (int64, error) {
	a, err := s.open(user, conversation)
	if err != nil {
		return 0, err
	}
	var last int64
	if err := s.db().NewQuery(`SELECT [[lastSeq]] FROM {{_im_conversations}} WHERE [[id]] = {:c}`).Bind(dbx.Params{"c": conversation}).Row(&last); err != nil {
		return 0, err
	}
	if upTo <= 0 || upTo > last {
		upTo = last
	}
	if upTo > a.Me.Since {
		s.advance(user, conversation, upTo, true)
		// an explicit "read" is written at once (read your writes: the inbox and the unread counts must not show
		// the messages again); it takes along the other pending confirmations
		s.FlushMarks()
	}
	if upTo >= last {
		return 0, nil
	}
	var unread int64
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_messages}} x WHERE x.[[conversation]] = {:c} AND x.[[seq]] > {:seq} AND x.[[sender]] <> {:me}
		AND x.[[kind]] = 'text' AND x.[[retractedAt]] IS NULL AND ` + visibleSQL("{:kind}::text", "{:notify}::text", "x")).
		Bind(dbx.Params{"c": conversation, "seq": upTo, "me": user, "kind": a.Conv.Kind, "notify": a.Me.Notify}).Row(&unread)
	return unread, nil
}

// Edit changes the text of a message you sent (within EditWindow).
func (s *Service) Edit(user, id, body string) (*Message, error) {
	body, err := cleanBody(body)
	if err != nil {
		return nil, err
	}
	m, a, err := s.accessibleMessage(user, id)
	if err != nil {
		return nil, err
	}
	if m.Sender != user || m.Kind != MessageText {
		return nil, newErr(ErrForbidden, "You can only edit your own messages.")
	}
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers can change the posts of a channel.")
	}
	if err := s.checkDirect(a, user); err != nil {
		return nil, err
	}
	if m.Retracted {
		return nil, newErr(ErrBadRequest, "The message was deleted.")
	}
	if a.Conv.Encrypted {
		if err := ValidateEnvelope(body); err != nil {
			return nil, err
		}
	}
	if created, err := time.Parse(time.RFC3339Nano, m.Created); err == nil && time.Since(created) > EditWindow {
		return nil, newErr(ErrForbidden, fmt.Sprintf("Messages can only be edited for %d minutes.", int(EditWindow.Minutes())))
	}
	if err := s.limit(user, "edit", EditPerMinute, time.Minute); err != nil {
		return nil, err
	}
	if _, err := s.db().NewQuery(`UPDATE {{_im_messages}} SET [[body]] = {:b}, [[editedAt]] = NOW(), [[rev]] = nextval('_im_rev_seq') WHERE [[id]] = {:id}`).
		Bind(dbx.Params{"b": body, "id": id}).Execute(); err != nil {
		return nil, err
	}
	return s.publishChange(user, a, id, "edit")
}

// Retract deletes a message you sent for everybody: the content is erased, a tombstone stays in the conversation.
func (s *Service) Retract(user, id string) (*Message, error) {
	m, a, err := s.accessibleMessage(user, id)
	if err != nil {
		return nil, err
	}
	if m.Sender != user || m.Kind != MessageText {
		return nil, newErr(ErrForbidden, "You can only delete your own messages.")
	}
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers can change the posts of a channel.")
	}
	if m.Retracted {
		return m, nil
	}
	if created, err := time.Parse(time.RFC3339Nano, m.Created); err == nil && time.Since(created) > RetractWindow {
		return nil, newErr(ErrForbidden, fmt.Sprintf("Messages can only be deleted for everyone within %d hours.", int(RetractWindow.Hours())))
	}
	err = s.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`UPDATE {{_im_messages}} SET [[body]] = '', [[metadata]] = '{}'::jsonb, [[retractedAt]] = NOW(), [[rev]] = nextval('_im_rev_seq') WHERE [[id]] = {:id}`).
			Bind(dbx.Params{"id": id}).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`DELETE FROM {{_im_reactions}} WHERE [[message]] = {:id}`).Bind(dbx.Params{"id": id}).Execute()
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.publishChange(user, a, id, "retract")
}

func (s *Service) publishChange(user string, a *access, id, event string) (*Message, error) {
	out, err := s.messageById(id)
	if err != nil {
		return nil, err
	}
	d, r := s.marks(out.Conversation)
	out.Status = statusFor(user, out, d, r)
	s.publishToViewers(user, a, out, func(seen *Message, _ string, _ bool) Event { return Event{"type": event, "message": seen} })
	return out, nil
}

// publishToViewers sends an event about an existing message to the members who see that message (who joined before
// it was sent). A subscriber of a channel gets it without the ids of the other users who reacted: the masking is per
// recipient, so everybody keeps the id of their own reaction.
func (s *Service) publishToViewers(actor string, a *access, m *Message, event func(seen *Message, recipient string, masked bool) Event) {
	var rows []struct {
		User string `db:"user"`
		Role string `db:"role"`
	}
	_ = s.db().NewQuery(`SELECT [[user]], [[role]] FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[since]] < {:seq}`).
		Bind(dbx.Params{"c": m.Conversation, "seq": m.Seq}).All(&rows)

	// only the actor and those who reacted need an event of their own, the other subscribers share one
	own := map[string]bool{actor: true}
	for _, r := range m.Reactions {
		own[r.User] = true
	}

	full, shared, personal := []string{}, []string{}, []string{}
	for _, r := range rows {
		switch {
		case !a.Conv.Channel || isAdmin(r.Role):
			full = append(full, r.User)
		case own[r.User]:
			personal = append(personal, r.User)
		default:
			shared = append(shared, r.User)
		}
	}
	s.Hub.Publish(full, event(m, "", false))

	maskedFor := func(recipient string) *Message {
		hidden := *m
		hidden.Reactions = make([]Reaction, len(m.Reactions))
		for i, r := range m.Reactions {
			hidden.Reactions[i] = Reaction{Emoji: r.Emoji}
			if r.User == recipient {
				hidden.Reactions[i].User = recipient
			}
		}
		return &hidden
	}
	if len(shared) > 0 {
		s.Hub.Publish(shared, event(maskedFor(""), "", true))
	}
	for _, user := range personal {
		s.Hub.Publish([]string{user}, event(maskedFor(user), user, true))
	}
}

// React sets (or with an empty emoji removes) the reaction of the user to a message.
func (s *Service) React(user, id, emoji string) (*Message, error) {
	emoji = strings.TrimSpace(emoji)
	if len(emoji) > MaxEmojiBytes || strings.ContainsAny(emoji, " \t\r\n") || !utf8.ValidString(emoji) {
		return nil, newErr(ErrBadRequest, "The reaction must be a single emoji.")
	}
	m, a, err := s.accessibleMessage(user, id)
	if err != nil {
		return nil, err
	}
	if m.Retracted || m.Kind != MessageText {
		return nil, newErr(ErrBadRequest, "You can't react to this message.")
	}
	if a.Conv.Encrypted {
		return nil, newErr(ErrBadRequest, "Reactions of an encrypted conversation are sent as encrypted messages (the server must not see the emoji).")
	}
	if err := s.checkDirect(a, user); err != nil {
		return nil, newErr(ErrBlocked, "You can't react in this conversation.")
	}
	if err := s.limit(user, "react", ReactPerMinute, time.Minute); err != nil {
		return nil, err
	}
	if emoji == "" {
		_, err = s.db().NewQuery(`DELETE FROM {{_im_reactions}} WHERE [[message]] = {:m} AND [[user]] = {:u}`).Bind(dbx.Params{"m": id, "u": user}).Execute()
	} else {
		_, err = s.db().NewQuery(`INSERT INTO {{_im_reactions}} ([[message]], [[user]], [[emoji]]) VALUES ({:m}, {:u}, {:e})
			ON CONFLICT ([[message]], [[user]]) DO UPDATE SET [[emoji]] = EXCLUDED.[[emoji]]`).Bind(dbx.Params{"m": id, "u": user, "e": emoji}).Execute()
	}
	if err != nil {
		return nil, err
	}
	_, _ = s.db().NewQuery(`UPDATE {{_im_messages}} SET [[rev]] = nextval('_im_rev_seq') WHERE [[id]] = {:id}`).Bind(dbx.Params{"id": id}).Execute()
	out, err := s.messageById(id)
	if err != nil {
		return nil, err
	}
	d, r := s.marks(out.Conversation)
	out.Status = statusFor(user, out, d, r)
	s.publishToViewers(user, a, out, func(seen *Message, recipient string, masked bool) Event {
		actor := user
		if masked && recipient != user {
			actor = "" // a subscriber does not learn who reacted
		}
		return Event{"type": "reaction", "rev": seen.Rev, "conversation": seen.Conversation, "message": seen.Id, "user": actor, "emoji": emoji, "reactions": seen.Reactions}
	})
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		s.attachReactionsAgain(user, out)
	}
	return out, nil
}

// attachReactionsAgain reloads the reactions of a message as seen by viewer.
func (s *Service) attachReactionsAgain(viewer string, m *Message) {
	m.Reactions = []Reaction{}
	s.attachReactions(viewer, []*Message{m})
}

// Typing tells the other members that the user is typing. Nothing is stored.
func (s *Service) Typing(user, conversation, state string) error {
	if state != TypingComposing && state != TypingPaused {
		return newErr(ErrBadRequest, "state must be composing or paused.")
	}
	a, err := s.open(user, conversation)
	if err != nil {
		return err
	}
	if s.checkDirect(a, user) != nil || a.Conv.Channel {
		return nil
	}
	if err := s.limit(user, "typing", TypingPer10s, 10*time.Second); err != nil {
		return err
	}
	s.Hub.Publish(a.Others(user), Event{"type": "typing", "conversation": conversation, "user": user, "state": state})
	return nil
}

// ---- presence ------------------------------------------------------------------------------------------------

func (s *Service) lastSeen(user string) string {
	var v string
	_ = s.db().NewQuery(`SELECT ` + ts("[[lastSeen]]") + ` FROM {{_im_presence}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Row(&v)
	return v
}

// contacts returns the users the user has a direct conversation with and who may see their presence.
// (Presence is not shared inside groups, like in WhatsApp.)
func (s *Service) contacts(user string) []string {
	out := []string{}
	_ = s.db().NewQuery(`SELECT p.[[user]] FROM {{_im_members}} m
		JOIN {{_im_conversations}} c ON c.[[id]] = m.[[conversation]] AND c.[[kind]] = 'direct'
		JOIN {{_im_members}} p ON p.[[conversation]] = c.[[id]] AND p.[[user]] <> m.[[user]]
		WHERE m.[[user]] = {:u} AND NOT EXISTS (SELECT 1 FROM {{_im_blocks}} b
			WHERE (b.[[user]] = p.[[user]] AND b.[[blocked]] = m.[[user]]) OR (b.[[user]] = m.[[user]] AND b.[[blocked]] = p.[[user]]))`).
		Bind(dbx.Params{"u": user}).Column(&out)
	return out
}

// Connect registers a session: the contacts of the user are told when it is the first one, and the session gets the
// list of the contacts that are online.
func (s *Service) Connect(user string, sub Subscriber) {
	first := s.Hub.add(user, sub)
	contacts := s.contacts(user)
	if first {
		// a reconnect inside the grace period is invisible to the contacts (they were never told it went offline)
		if !s.cancelOffline(user) {
			s.Hub.Publish(contacts, Event{"type": "presence", "user": user, "status": "online"})
		}
	}
	sub.Push(Event{"type": "presence_list", "online": s.Hub.OnlineUsers(contacts)})
	if !isGuest(sub) {
		s.pushUnreadAnnouncements(user, sub)
	}
	s.pushActiveCalls(user, sub)
}

// OfflineGrace is how long a user without session still counts as online: on a weak network a client reconnects
// all the time and its contacts must not see it flap.
var OfflineGrace = 8 * time.Second

func (s *Service) cancelOffline(user string) bool {
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	if t := s.pending[user]; t != nil {
		delete(s.pending, user)
		return t.Stop()
	}
	return false
}

// Disconnect unregisters a session: when it was the last one, the contacts are told that the user went offline
// (after the grace period, unless the user is back) and the last seen time is stored.
func (s *Service) Disconnect(user string, sub Subscriber) {
	if !s.Hub.remove(user, sub) {
		return
	}
	left := time.Now()
	s.rlMu.Lock()
	if old := s.pending[user]; old != nil {
		old.Stop()
	}
	s.pending[user] = time.AfterFunc(OfflineGrace, func() {
		s.rlMu.Lock()
		delete(s.pending, user)
		s.rlMu.Unlock()
		if s.Hub.Sessions(user) > 0 {
			return
		}
		var seen string
		_ = s.db().NewQuery(`INSERT INTO {{_im_presence}} ([[user]], [[lastSeen]]) VALUES ({:u}, {:t})
			ON CONFLICT ([[user]]) DO UPDATE SET [[lastSeen]] = {:t} RETURNING ` + ts("[[lastSeen]]")).Bind(dbx.Params{"u": user, "t": left.UTC().Format(time.RFC3339Nano)}).Row(&seen)
		s.Hub.Publish(s.contacts(user), Event{"type": "presence", "user": user, "status": "offline", "lastSeen": seen})
	})
	s.rlMu.Unlock()
}

// Presence returns the presence of a user as seen by viewer (hidden when either blocked the other).
func (s *Service) Presence(viewer, user string) map[string]any {
	out := map[string]any{"user": user, "status": "offline"}
	if user != viewer && (s.isBlocked(user, viewer) || s.isBlocked(viewer, user)) {
		return out
	}
	if s.Hub.Online(user) || s.graceOnline(user) {
		out["status"] = "online"
	} else if seen := s.lastSeen(user); seen != "" {
		out["lastSeen"] = seen
	}
	return out
}

// ---- housekeeping --------------------------------------------------------------------------------------------

// PurgeUser removes everything that belongs to a deleted user: the direct conversations with all their messages,
// the membership of the groups (ownership moves to another member) and the blocks.
func (s *Service) PurgeUser(user string) error {
	// the channels of the user go with them (their subscribers are told)
	var owned []string
	_ = s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[channel]] AND [[createdBy]] = {:u}`).Bind(dbx.Params{"u": user}).Column(&owned)
	for _, id := range owned {
		if a, err := s.openFresh(user, id); err == nil {
			if err := s.deleteGroup(a); err != nil {
				return err
			}
		}
	}
	var groups []string
	_ = s.db().NewQuery(`SELECT m.[[conversation]] FROM {{_im_members}} m JOIN {{_im_conversations}} c ON c.[[id]] = m.[[conversation]]
		WHERE m.[[user]] = {:u} AND c.[[kind]] = 'group'`).Bind(dbx.Params{"u": user}).Column(&groups)
	for _, g := range groups {
		if err := s.Leave(user, g); err != nil {
			return err
		}
	}
	return s.app.RunInTransaction(func(tx core.App) error {
		const direct = `(SELECT c.[[id]] FROM {{_im_conversations}} c JOIN {{_im_members}} m ON m.[[conversation]] = c.[[id]] WHERE c.[[kind]] = 'direct' AND m.[[user]] = {:u})`
		stmts := []string{
			`DELETE FROM {{_im_reactions}} WHERE [[user]] = {:u} OR [[message]] IN (SELECT [[id]] FROM {{_im_messages}} WHERE [[conversation]] IN ` + direct + `)`,
			`DELETE FROM {{_im_messages}} WHERE [[conversation]] IN ` + direct,
			`DELETE FROM {{_agent_tasks}} WHERE [[poster]] = {:u} OR [[conversation]] IN ` + direct,
			`DELETE FROM {{_agent_tasks_archive}} WHERE [[poster]] = {:u} OR [[conversation]] IN ` + direct,
			`DELETE FROM {{_im_members}} WHERE [[conversation]] IN ` + direct,
			`DELETE FROM {{_im_conversations}} WHERE [[kind]] = 'direct' AND [[id]] NOT IN (SELECT [[conversation]] FROM {{_im_members}})`,
			`DELETE FROM {{_im_members}} WHERE [[user]] = {:u}`,
			`DELETE FROM {{_im_blocks}} WHERE [[user]] = {:u} OR [[blocked]] = {:u}`,
			`DELETE FROM {{_im_presence}} WHERE [[user]] = {:u}`,
			`DELETE FROM {{_im_announcement_reads}} WHERE [[user]] = {:u}`,
			`DELETE FROM {{_im_push_devices}} WHERE [[user]] = {:u}`,
			`DELETE FROM {{_im_agents}} WHERE [[user]] = {:u}`,
			`DELETE FROM {{_im_holds}} WHERE [[user]] = {:u} OR [[conversation]] NOT IN (SELECT [[id]] FROM {{_im_conversations}})`,
		}
		if err := s.purgeE2EE(tx, user); err != nil {
			return err
		}
		for _, q := range stmts {
			if _, err := tx.DB().NewQuery(q).Bind(dbx.Params{"u": user}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

// Watch registers a temporary subscriber that is not announced as a presence change (long polling). Call the
// returned function to unregister it.
func (s *Service) Watch(user string, sub Subscriber) func() {
	s.Hub.watch(user, sub)
	return func() { s.Hub.unwatch(user, sub) }
}

// Received is the delivery receipt of a client: it stored the messages of the conversation up to seq.
func (s *Service) Received(user, conversation string, seq int64) error {
	a, err := s.open(user, conversation)
	if err != nil {
		return err
	}
	if seq > a.Me.Delivered { // the group commit worker and the flush clamp it to the existing messages
		s.advance(user, conversation, seq, false)
	}
	return nil
}

// SyncResult is the answer of Sync.
type SyncResult struct {
	// Cursor is the value to send as "after" next time.
	Cursor  int64      `json:"cursor"`
	HasMore bool       `json:"hasMore"`
	Items   []*Message `json:"items"`
}

// SyncBaseline returns the current cursor: a client that has no state starts from it (and loads the conversations).
func (s *Service) SyncBaseline() int64 {
	var rev int64
	_ = s.db().NewQuery(`SELECT COALESCE(MAX([[rev]]), 0) FROM {{_im_messages}}`).Row(&rev)
	return rev
}

// Sync returns the messages that changed (new, edited, retracted or reacted to) since the cursor, in the
// conversations of the user, oldest change first. It is how a client catches up after being offline: the
// seq of the messages alone can't show an edit or a retraction of an old message.
//
// The request goes SyncOverlap revisions back, so the client must treat the items idempotently (a message with
// the same or a lower rev than the one it has is ignored).
func (s *Service) Sync(user string, after int64, limit int) (*SyncResult, error) {
	if limit < 100 {
		limit = 100 // must be larger than the overlap to always make progress
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	from := after - SyncOverlap
	if from < 0 {
		from = 0
	}
	done, err := s.acquireInbox()
	if err != nil {
		return nil, err
	}
	defer done()
	var rows []msgRow
	err = s.db().NewQuery(`SELECT ` + messageColumns + ` FROM {{_im_messages}} m
		JOIN {{_im_members}} mm ON mm.[[conversation]] = m.[[conversation]] AND mm.[[user]] = {:u} AND m.[[seq]] > mm.[[since]]
		WHERE m.[[rev]] > {:from} ORDER BY m.[[rev]] ASC LIMIT {:limit}`).
		Bind(dbx.Params{"u": user, "from": from, "limit": limit + 1}).All(&rows)
	if err != nil {
		return nil, err
	}
	res := &SyncResult{Cursor: after, Items: []*Message{}}
	if len(rows) > limit {
		res.HasMore = true
		rows = rows[:limit]
	}
	msgs := make([]*Message, len(rows))
	for i := range rows {
		msgs[i] = rows[i].message()
		if msgs[i].Rev > res.Cursor {
			res.Cursor = msgs[i].Rev
		}
	}
	s.attachReactions(user, msgs)
	s.setStatuses(user, msgs)
	res.Items = msgs
	return res, nil
}

func (s *Service) graceOnline(user string) bool {
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	return s.pending[user] != nil
}
