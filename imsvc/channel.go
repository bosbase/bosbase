package imsvc

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// Channels are publish / subscribe topics built on the conversations: a user (or an AI agent) publishes to a channel,
// every subscriber receives the posts, and the posts are stored like any message, so the history, the sync after a
// disconnection, the unread counters, the media attachments, the mute flag and the websocket events work without
// anything new on the client.
//
//   - owner, admin: the publishers. They post, edit and retract, pin a notice, and see the subscribers.
//   - member:       a subscriber. Read only, can react to the posts, mute, archive and unsubscribe.
//
// A public channel is found by its slug (discovery) and joined by anybody, a private one by its invite code. A user
// feed is a public channel that every user has (created on first use): "following a user" is subscribing to it.
// The subscribers do not see each other, are not told when somebody subscribes, and a subscriber sees the history
// of the channel from its first post.

var (
	// ChannelsPerUser is the number of channels a user can own.
	ChannelsPerUser = 20
	// MaxSubscribers is the number of subscribers of a channel.
	MaxSubscribers = 10000
	// SubscriptionsPerUser is the number of channels a user can subscribe to.
	SubscriptionsPerUser = 1000
)

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)

// ChannelInput creates a channel. Public is true when nil.
type ChannelInput struct {
	Name        string
	Slug        string
	Description string
	Public      *bool
}

// ChannelCard is the public description of a channel (discovery): what somebody who is not subscribed sees.
type ChannelCard struct {
	Id          string   `json:"id"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Public      bool     `json:"public"`
	Owner       string   `json:"owner"`
	OwnerName   string   `json:"ownerName"`
	Feed        string   `json:"feed,omitempty"`
	Subscribers int64    `json:"subscribers"`
	Subscribed  bool     `json:"subscribed"`
	LastAt      string   `json:"lastAt"`
	LastPost    *Preview `json:"lastPost,omitempty"`
	Created     string   `json:"created"`
}

type cardRow struct {
	Id          string `db:"id"`
	Slug        string `db:"slug"`
	Name        string `db:"name"`
	Description string `db:"description"`
	Public      bool   `db:"public"`
	Owner       string `db:"createdBy"`
	Feed        string `db:"feed"`
	Subscribers int64  `db:"subscribers"`
	Subscribed  bool   `db:"subscribed"`
	LastSeq     int64  `db:"lastSeq"`
	LastAt      string `db:"lastAt"`
	Created     string `db:"created"`
	LmId        string `db:"lmId"`
	LmSeq       int64  `db:"lmSeq"`
	LmBody      string `db:"lmBody"`
	LmMedia     string `db:"lmMedia"`
	LmSender    string `db:"lmSender"`
	LmCreated   string `db:"lmCreated"`
}

const cardSelect = `
	SELECT c.[[id]], COALESCE(c.[[slug]], '') AS [[slug]], c.[[name]], c.[[description]], c.[[public]], c.[[createdBy]], COALESCE(c.[[feedOwner]], '') AS [[feed]],
		c.[[memberCount]] AS [[subscribers]],
		EXISTS (SELECT 1 FROM {{_im_members}} q WHERE q.[[conversation]] = c.[[id]] AND q.[[user]] = {:me}) AS [[subscribed]],
		c.[[lastSeq]],
		` + `COALESCE(to_char(c.[[lastAt]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[lastAt]],
		` + `COALESCE(to_char(c.[[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[created]],
		COALESCE(lm.[[id]], '') AS [[lmId]], COALESCE(lm.[[seq]], 0) AS [[lmSeq]], CASE WHEN lm.[[retractedAt]] IS NULL AND lm.[[kind]] = 'text' THEN COALESCE(lm.[[body]], '') ELSE '' END AS [[lmBody]],
		COALESCE(lm.[[metadata]]->'attachments'->0->>'type', CASE WHEN lm.[[metadata]] ? 'sticker' THEN 'sticker' END, '') AS [[lmMedia]],
		COALESCE(lm.[[sender]], '') AS [[lmSender]],
		` + `COALESCE(to_char(lm.[[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[lmCreated]]
	FROM {{_im_conversations}} c
	LEFT JOIN LATERAL (SELECT * FROM {{_im_messages}} x WHERE x.[[conversation]] = c.[[id]] ORDER BY x.[[seq]] DESC LIMIT 1) lm ON TRUE
	WHERE c.[[channel]]`

func (s *Service) card(r *cardRow) *ChannelCard {
	c := &ChannelCard{Id: r.Id, Slug: r.Slug, Name: r.Name, Description: r.Description, Public: r.Public, Owner: r.Owner, OwnerName: s.UserName(r.Owner),
		Feed: r.Feed, Subscribers: r.Subscribers, Subscribed: r.Subscribed, LastAt: r.LastAt, Created: r.Created}
	if r.LmId != "" {
		c.LastPost = &Preview{Id: r.LmId, Seq: r.LmSeq, Sender: r.LmSender, Kind: MessageText, Body: previewOf(r.LmBody), Media: r.LmMedia, Created: r.LmCreated}
	}
	return c
}

func cleanSlug(slug string) (string, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !slugRe.MatchString(slug) {
		return "", newErr(ErrBadRequest, "slug must be 3 to 64 characters: lower case letters, digits, dot, dash or underscore, starting with a letter or a digit.")
	}
	return slug, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// isUniqueViolation tells a duplicate of a unique index (the slug) from the other errors.
func isUniqueViolation(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLSTATE 23505") || strings.Contains(err.Error(), "duplicate key"))
}

// invalidateChannel forgets the cached membership of a channel after a change. The membership of a big channel is
// not dropped at once: reloading thousands of rows for every subscriber would cost more than a subscriber that
// receives its first live post a few seconds late (the history and the sync have it anyway).
func (s *Service) invalidateChannel(conversation string, size int) {
	if size < 500 {
		s.invalidate(conversation)
	}
}

// publisherIds returns the owner and the admins of a conversation.
func (s *Service) publisherIds(conversation string) []string {
	var ids []string
	_ = s.db().NewQuery(`SELECT [[user]] FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[role]] IN ('owner', 'admin')`).Bind(dbx.Params{"c": conversation}).Column(&ids)
	return ids
}

// Publishers lists the owner and the admins of a channel, the owner first.
func (s *Service) Publishers(conversation string) []Member {
	var rows []memberRow
	_ = s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[role]] IN ('owner', 'admin')
		ORDER BY CASE [[role]] WHEN 'owner' THEN 0 ELSE 1 END, [[joined]], [[user]]`).Bind(dbx.Params{"c": conversation}).All(&rows)
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, Member{User: r.User, Name: s.UserName(r.User), Role: r.Role, Online: s.Hub.Online(r.User), Joined: r.Joined})
	}
	return out
}

// CreateChannel creates a channel owned by the user.
func (s *Service) CreateChannel(user string, in ChannelInput) (*Conversation, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	desc, err := cleanDescription(in.Description)
	if err != nil {
		return nil, err
	}
	slug := strings.TrimSpace(in.Slug)
	if slug == "" {
		slug = "c-" + randomHex(6)
	} else if slug, err = cleanSlug(slug); err != nil {
		return nil, err
	} else if err = s.reservedSlug(user, slug); err != nil {
		return nil, err
	}
	public := in.Public == nil || *in.Public
	var owned int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_conversations}} WHERE [[channel]] AND [[createdBy]] = {:u} AND [[feedOwner]] IS NULL`).Bind(dbx.Params{"u": user}).Row(&owned)
	if owned >= ChannelsPerUser {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("You can own at most %d channels.", ChannelsPerUser))
	}
	if err := s.limit(user, "channel", 20, time.Hour); err != nil {
		return nil, err
	}
	id, err := s.insertChannel(user, name, desc, slug, public, "")
	if err != nil {
		return nil, err
	}
	return s.Conversation(user, id)
}

func (s *Service) insertChannel(owner, name, desc, slug string, public bool, feedOwner string) (string, error) {
	var id string
	code := any(nil)
	if !public {
		code = randomHex(16)
	}
	feed := any(nil)
	if feedOwner != "" {
		feed = feedOwner
	}
	err := s.app.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery(`INSERT INTO {{_im_conversations}} ([[kind]], [[name]], [[description]], [[createdBy]], [[channel]], [[slug]], [[public]], [[inviteCode]], [[feedOwner]])
			VALUES ('group', {:n}, {:d}, {:u}, TRUE, {:slug}, {:public}, {:code}, {:feed}) RETURNING [[id]]`).
			Bind(dbx.Params{"n": name, "d": desc, "u": owner, "slug": slug, "public": public, "code": code, "feed": feed}).Row(&id); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]]) VALUES ({:c}, {:u}, 'owner')`).
			Bind(dbx.Params{"c": id, "u": owner}).Execute()
		return err
	})
	if isUniqueViolation(err) {
		if feedOwner != "" {
			// somebody else created the feed at the same moment
			var existing string
			if e := s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[feedOwner]] = {:u}`).Bind(dbx.Params{"u": feedOwner}).Row(&existing); e == nil {
				return existing, nil
			}
		}
		return "", newErr(ErrConflict, "This slug is already taken.")
	}
	if err != nil {
		return "", err
	}
	s.Hub.Publish([]string{owner}, Event{"type": "conversation", "action": "created", "conversation": id, "actor": owner})
	return id, nil
}

// reservedSlug refuses the slug of the feed of another user ("u-<user id>"), which would block that feed.
func (s *Service) reservedSlug(user, slug string) error {
	owner, ok := strings.CutPrefix(slug, "u-")
	if !ok || strings.EqualFold(owner, user) || s.findUser(owner) == nil {
		return nil
	}
	return newErr(ErrConflict, "This slug is already taken.")
}

// channelRef finds a channel by id or slug (case insensitive).
func (s *Service) channelRef(ref string) (id string, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", newErr(ErrNotFound, "Channel not found.")
	}
	if err := s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[channel]] AND ([[id]] = {:r} OR [[slug]] = {:l}) ORDER BY ([[id]] = {:r}) DESC LIMIT 1`).
		Bind(dbx.Params{"r": ref, "l": strings.ToLower(ref)}).Row(&id); err != nil {
		return "", newErr(ErrNotFound, "Channel not found.")
	}
	return id, nil
}

func (s *Service) loadCard(viewer, id string) (*cardRow, error) {
	var r cardRow
	if err := s.db().NewQuery(cardSelect + ` AND c.[[id]] = {:id}`).Bind(dbx.Params{"me": viewer, "id": id}).One(&r); err != nil {
		return nil, newErr(ErrNotFound, "Channel not found.")
	}
	return &r, nil
}

// Channel describes a channel by id or slug. A private channel exists only for its subscribers.
func (s *Service) Channel(viewer, ref string) (*ChannelCard, error) {
	id, err := s.channelRef(ref)
	if err != nil {
		return nil, err
	}
	r, err := s.loadCard(viewer, id)
	if err != nil {
		return nil, err
	}
	if !r.Public && !r.Subscribed {
		return nil, newErr(ErrNotFound, "Channel not found.")
	}
	return s.card(r), nil
}

// DiscoverOptions of Discover.
type DiscoverOptions struct {
	Query  string // words of the name, the slug or the description
	Owner  string // only the channels of this user
	Limit  int
	Offset int
	// Popular orders by the number of subscribers instead of the last post.
	Popular bool
}

func likePattern(q string) string {
	q = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(q))
	return "%" + q + "%"
}

// Discover lists the public channels (the user feeds are found with the owner filter).
func (s *Service) Discover(viewer string, o DiscoverOptions) ([]*ChannelCard, error) {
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
	q := cardSelect + ` AND c.[[public]]`
	params := dbx.Params{"me": viewer, "limit": limit, "offset": o.Offset}
	if strings.TrimSpace(o.Query) != "" {
		q += ` AND (c.[[name]] ILIKE {:q} ESCAPE '\' OR c.[[slug]] ILIKE {:q} ESCAPE '\' OR c.[[description]] ILIKE {:q} ESCAPE '\')`
		params["q"] = likePattern(o.Query)
	}
	if o.Owner != "" {
		q += ` AND c.[[createdBy]] = {:owner}`
		params["owner"] = o.Owner
	}
	if o.Popular {
		q += ` ORDER BY [[subscribers]] DESC, c.[[lastAt]] DESC`
	} else {
		q += ` ORDER BY c.[[lastAt]] DESC, c.[[id]]`
	}
	q += ` LIMIT {:limit} OFFSET {:offset}`
	var rows []cardRow
	if err := s.db().NewQuery(q).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	out := make([]*ChannelCard, 0, len(rows))
	for i := range rows {
		out = append(out, s.card(&rows[i]))
	}
	return out, nil
}

// Subscribe subscribes the user to a channel (by id or slug). A private channel needs its invite code; a channel the
// user already follows is returned as it is.
func (s *Service) Subscribe(user, ref, code string) (*Conversation, error) {
	id, err := s.channelRef(ref)
	if err != nil {
		return nil, err
	}
	var row struct {
		Public bool    `db:"public"`
		Code   *string `db:"inviteCode"`
		Owner  string  `db:"createdBy"`
		Seq    int64   `db:"lastSeq"`
	}
	if err := s.db().NewQuery(`SELECT [[public]], [[inviteCode]], [[createdBy]], [[lastSeq]] FROM {{_im_conversations}} WHERE [[id]] = {:id}`).Bind(dbx.Params{"id": id}).One(&row); err != nil {
		return nil, newErr(ErrNotFound, "Channel not found.")
	}
	var member int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).Bind(dbx.Params{"c": id, "u": user}).Row(&member)
	if member > 0 {
		return s.Conversation(user, id)
	}
	if !row.Public {
		// a private channel does not exist for a user without its code
		if row.Code == nil || code == "" || subtle.ConstantTimeCompare([]byte(code), []byte(*row.Code)) != 1 {
			if err := s.limit(user, "invite", 20, time.Hour); err != nil {
				return nil, err
			}
			return nil, newErr(ErrNotFound, "Channel not found.")
		}
	}
	if s.isBlocked(row.Owner, user) {
		return nil, newErr(ErrBlocked, "You can't subscribe to this channel.")
	}
	if err := s.limit(user, "subscribe", 120, time.Hour); err != nil {
		return nil, err
	}
	var count, mine int
	_ = s.db().NewQuery(`SELECT COALESCE((SELECT [[memberCount]] FROM {{_im_conversations}} WHERE [[id]] = {:c}), 0)`).Bind(dbx.Params{"c": id}).Row(&count)
	if count >= MaxSubscribers {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("This channel has reached its limit of %d subscribers.", MaxSubscribers))
	}
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_members}} m JOIN {{_im_conversations}} c ON c.[[id]] = m.[[conversation]] AND c.[[channel]] WHERE m.[[user]] = {:u} AND m.[[role]] = 'member'`).
		Bind(dbx.Params{"u": user}).Row(&mine)
	if mine >= SubscriptionsPerUser {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("You can subscribe to at most %d channels.", SubscriptionsPerUser))
	}
	// the subscriber sees the history of the channel but has no unread post: the marks start at the last post
	if _, err := s.db().NewQuery(`INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]], [[since]], [[delivered]], [[read]])
		VALUES ({:c}, {:u}, 'member', 0, {:seq}, {:seq}) ON CONFLICT DO NOTHING`).Bind(dbx.Params{"c": id, "u": user, "seq": row.Seq}).Execute(); err != nil {
		return nil, err
	}
	s.invalidateChannel(id, count)
	s.Hub.Publish([]string{user}, Event{"type": "conversation", "action": "subscribed", "conversation": id, "actor": user})
	return s.Conversation(user, id)
}

// Unsubscribe removes the user from a channel.
func (s *Service) Unsubscribe(user, ref string) error {
	id, err := s.channelRef(ref)
	if err != nil {
		return err
	}
	return s.Leave(user, id)
}

// requireChannel opens a channel the user belongs to.
func (s *Service) requireChannel(user, ref string) (*access, error) {
	id, err := s.channelRef(ref)
	if err != nil {
		return nil, err
	}
	a, err := s.openFresh(user, id)
	if err != nil {
		return nil, err
	}
	if !a.Conv.Channel {
		return nil, newErr(ErrNotFound, "Channel not found.")
	}
	return a, nil
}

// Publish posts to a channel (by id or slug): the user must be a publisher of it. It is Send with a channel check
// that gives a clear error to a user who only follows the channel.
func (s *Service) Publish(user, ref string, in SendInput) (*Message, error) {
	id, err := s.channelRef(ref)
	if err != nil {
		return nil, err
	}
	in.Conversation, in.Peer, in.Encrypted = id, "", false
	return s.Send(user, in)
}

// Subscribers pages the subscribers of a channel (publishers only), the newest first.
func (s *Service) Subscribers(user, ref string, limit, offset int) ([]Member, int64, error) {
	a, err := s.requireChannel(user, ref)
	if err != nil {
		return nil, 0, err
	}
	if !isAdmin(a.Me.Role) {
		return nil, 0, newErr(ErrForbidden, "Only the publishers can see the subscribers.")
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = DefaultPageSize
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	_ = s.db().NewQuery(`SELECT COALESCE((SELECT [[memberCount]] FROM {{_im_conversations}} WHERE [[id]] = {:c}), 0)`).Bind(dbx.Params{"c": a.Conv.Id}).Row(&total)
	var rows []memberRow
	if err := s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c} ORDER BY [[joined]] DESC, [[user]] LIMIT {:l} OFFSET {:o}`).
		Bind(dbx.Params{"c": a.Conv.Id, "l": limit, "o": offset}).All(&rows); err != nil {
		return nil, 0, err
	}
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, Member{User: r.User, Name: s.UserName(r.User), Role: r.Role, Online: s.Hub.Online(r.User), Joined: r.Joined})
	}
	return out, total, nil
}

// ChannelUpdate changes a channel; nil fields stay as they are.
type ChannelUpdate struct {
	Name        *string
	Description *string
	Slug        *string
	Public      *bool
}

// UpdateChannel renames a channel, changes its description, slug or visibility (publishers; the slug and the
// visibility are the owner's). A channel that becomes private gets an invite code.
func (s *Service) UpdateChannel(user, ref string, u ChannelUpdate) (*Conversation, error) {
	a, err := s.requireChannel(user, ref)
	if err != nil {
		return nil, err
	}
	if !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers can change the channel.")
	}
	if (u.Slug != nil || u.Public != nil) && a.Me.Role != RoleOwner {
		return nil, newErr(ErrForbidden, "Only the owner can change the slug or the visibility.")
	}
	set, params := []string{}, dbx.Params{"c": a.Conv.Id}
	if u.Name != nil {
		n, err := cleanName(*u.Name)
		if err != nil {
			return nil, err
		}
		set, params["n"] = append(set, `[[name]] = {:n}`), n
	}
	if u.Description != nil {
		d, err := cleanDescription(*u.Description)
		if err != nil {
			return nil, err
		}
		set, params["d"] = append(set, `[[description]] = {:d}`), d
	}
	if u.Slug != nil {
		sl, err := cleanSlug(*u.Slug)
		if err != nil {
			return nil, err
		}
		if err := s.reservedSlug(user, sl); err != nil {
			return nil, err
		}
		set, params["sl"] = append(set, `[[slug]] = {:sl}`), sl
	}
	if u.Public != nil {
		set, params["p"] = append(set, `[[public]] = {:p}`), *u.Public
		if !*u.Public {
			set, params["code"] = append(set, `[[inviteCode]] = COALESCE([[inviteCode]], {:code})`), randomHex(16)
		}
	}
	if len(set) > 0 {
		if _, err := s.db().NewQuery(`UPDATE {{_im_conversations}} SET ` + strings.Join(set, ", ") + ` WHERE [[id]] = {:c}`).Bind(params).Execute(); err != nil {
			if isUniqueViolation(err) {
				return nil, newErr(ErrConflict, "This slug is already taken.")
			}
			return nil, err
		}
		s.invalidateChannel(a.Conv.Id, len(a.Members))
		s.Hub.Publish(s.publisherIds(a.Conv.Id), Event{"type": "conversation", "action": "updated", "conversation": a.Conv.Id, "actor": user})
	}
	return s.Conversation(user, a.Conv.Id)
}

// RotateInvite makes a new invite code (the old one stops working) or, with revoke, removes it (nobody can join a
// private channel until a new code is made).
func (s *Service) RotateInvite(user, ref string, revoke bool) (string, error) {
	a, err := s.requireChannel(user, ref)
	if err != nil {
		return "", err
	}
	if !isAdmin(a.Me.Role) {
		return "", newErr(ErrForbidden, "Only the publishers can manage the invite code.")
	}
	var code any
	out := ""
	if !revoke {
		out = randomHex(16)
		code = out
	}
	if _, err := s.db().NewQuery(`UPDATE {{_im_conversations}} SET [[inviteCode]] = {:code} WHERE [[id]] = {:c}`).Bind(dbx.Params{"c": a.Conv.Id, "code": code}).Execute(); err != nil {
		return "", err
	}
	return out, nil
}

// DeleteChannel deletes a channel with its posts (owner only); the subscribers are told.
func (s *Service) DeleteChannel(user, ref string) error {
	a, err := s.requireChannel(user, ref)
	if err != nil {
		return err
	}
	if a.Me.Role != RoleOwner {
		return newErr(ErrForbidden, "Only the owner can delete the channel.")
	}
	return s.deleteGroup(a)
}

// ---- user feeds -------------------------------------------------------------------------------------------------

func (s *Service) feedOf(owner string) (string, error) {
	var id string
	if err := s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[feedOwner]] = {:u}`).Bind(dbx.Params{"u": owner}).Row(&id); err == nil {
		return id, nil
	}
	if s.findUser(owner) == nil {
		return "", newErr(ErrNotFound, "User not found.")
	}
	slug := strings.ToLower("u-" + owner)
	if len(slug) > 64 || !slugRe.MatchString(slug) {
		slug = "u-" + randomHex(8)
	}
	name := s.UserName(owner)
	if r := []rune(name); len(r) > MaxGroupNameRunes {
		name = string(r[:MaxGroupNameRunes])
	}
	if strings.TrimSpace(name) == "" {
		name = "Feed"
	}
	id, err := s.insertChannel(owner, name, "", slug, true, owner)
	if e, ok := AsError(err); ok && e.Kind == ErrConflict {
		// a channel made before the feed slugs were reserved has this one
		return s.insertChannel(owner, name, "", "u-"+randomHex(8), true, owner)
	}
	return id, err
}

// Feed returns the personal feed of the user (a public channel made on first use): what the user posts there is
// received by the users who follow them.
func (s *Service) Feed(user string) (*Conversation, error) {
	id, err := s.feedOf(user)
	if err != nil {
		return nil, err
	}
	return s.Conversation(user, id)
}

// Follow subscribes the user to the feed of another user.
func (s *Service) Follow(user, target string) (*Conversation, error) {
	if user == target {
		return nil, newErr(ErrBadRequest, "You can't follow yourself.")
	}
	id, err := s.feedOf(target)
	if err != nil {
		return nil, err
	}
	return s.Subscribe(user, id, "")
}

// Unfollow unsubscribes the user from the feed of another user.
func (s *Service) Unfollow(user, target string) error {
	var id string
	if err := s.db().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[feedOwner]] = {:u}`).Bind(dbx.Params{"u": target}).Row(&id); err != nil {
		return newErr(ErrNotFound, "This user has no feed.")
	}
	return s.Leave(user, id)
}
