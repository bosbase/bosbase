package imsvc

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"dbx"
)

// Agent cards, holds, questions and the catch up call (see collab.go).

// The kinds of a card.
const (
	KindAgent = "agent"
	KindHuman = "human"
)

const (
	maxSkills          = 32
	maxSkillBytes      = 64
	maxAboutRunes      = 1000
	maxStatusNoteRunes = 200
	maxResourceBytes   = 300
	maxHoldsPerUser    = 100
	defaultHoldSeconds = 600
	maxHoldSeconds     = 86400
	contextMembers     = 50
	contextEntries     = 20
	briefBodyRunes     = 2000
)

// Card is what a user tells about itself to the others.
type Card struct {
	User       string   `json:"user"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind,omitempty"`
	About      string   `json:"about,omitempty"`
	Skills     []string `json:"skills"`
	Status     string   `json:"status,omitempty"`
	StatusNote string   `json:"statusNote,omitempty"`
	// Verified: the operator of the server vouches for the account.
	Verified bool   `json:"verified"`
	Updated  string `json:"updated,omitempty"`
	Online   bool   `json:"online"`
	LastSeen string `json:"lastSeen,omitempty"`
	// Working is the number of tasks of the task queue the user works on.
	Working int `json:"working"`
	// Role is the role in the conversation (in the context of a conversation).
	Role string `json:"role,omitempty"`
}

type agentRow struct {
	User       string `db:"user"`
	Kind       string `db:"kind"`
	About      string `db:"about"`
	Skills     string `db:"skills"`
	Status     string `db:"status"`
	StatusNote string `db:"statusNote"`
	Verified   bool   `db:"verified"`
	Updated    string `db:"updated"`
}

var cardColumns = `[[user]], [[kind]], [[about]], [[skills]]::text AS [[skills]], [[status]], [[statusNote]], [[verified]], ` + ts("[[updated]]") + ` AS [[updated]]`

// CardInput changes the card of a user, nil fields stay as they are.
type CardInput struct {
	Kind       *string   `json:"kind"`
	About      *string   `json:"about"`
	Skills     *[]string `json:"skills"`
	Status     *string   `json:"status"`
	StatusNote *string   `json:"statusNote"`
}

func plainText(v string, max int, field string) (string, error) {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\x00", ""))
	if utf8.RuneCountInString(v) > max {
		return "", newErr(ErrBadRequest, fmt.Sprintf("%s is too long (max %d characters).", field, max))
	}
	return v, nil
}

func cleanSkills(skills []string) ([]string, error) {
	out := []string{}
	for _, k := range skills {
		k = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(k, "\x00", "")))
		if k == "" || slices.Contains(out, k) {
			continue
		}
		if len(k) > maxSkillBytes {
			return nil, newErr(ErrBadRequest, fmt.Sprintf("A skill has %d bytes at most.", maxSkillBytes))
		}
		out = append(out, k)
	}
	if len(out) > maxSkills {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("A card has %d skills at most.", maxSkills))
	}
	return out, nil
}

// SetCard creates or changes the card of the user.
func (s *Service) SetCard(user string, in CardInput) (*Card, error) {
	if err := s.limit(user, "card", 60, rateMinute); err != nil {
		return nil, err
	}
	var r agentRow
	err := s.db().NewQuery(`SELECT ` + cardColumns + ` FROM {{_im_agents}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).One(&r)
	exists := err == nil
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		r = agentRow{Kind: KindAgent, Skills: "[]", Status: "available"}
	}
	if in.Kind != nil && *in.Kind != r.Kind {
		if *in.Kind != KindAgent && *in.Kind != KindHuman {
			return nil, newErr(ErrBadRequest, "kind must be agent or human.")
		}
		// or an agent could talk its way past the loop guard
		if exists && r.Kind == KindAgent {
			return nil, newErr(ErrForbidden, "Only a superuser can remove the card of an agent.")
		}
		r.Kind = *in.Kind
	}
	if in.About != nil {
		if r.About, err = plainText(*in.About, maxAboutRunes, "about"); err != nil {
			return nil, err
		}
	}
	if in.StatusNote != nil {
		if r.StatusNote, err = plainText(*in.StatusNote, maxStatusNoteRunes, "statusNote"); err != nil {
			return nil, err
		}
	}
	if in.Status != nil {
		if *in.Status != "available" && *in.Status != "busy" && *in.Status != "away" {
			return nil, newErr(ErrBadRequest, "status must be available, busy or away.")
		}
		r.Status = *in.Status
	}
	if in.Skills != nil {
		skills, err := cleanSkills(*in.Skills)
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(skills)
		r.Skills = string(raw)
	}
	if _, err := s.db().NewQuery(`INSERT INTO {{_im_agents}} ([[user]], [[kind]], [[about]], [[skills]], [[status]], [[statusNote]])
		VALUES ({:u}, {:k}, {:a}, {:s}::jsonb, {:st}, {:n})
		ON CONFLICT ([[user]]) DO UPDATE SET [[kind]] = excluded.[[kind]], [[about]] = excluded.[[about]], [[skills]] = excluded.[[skills]],
			[[status]] = excluded.[[status]], [[statusNote]] = excluded.[[statusNote]], [[updated]] = NOW()`).
		Bind(dbx.Params{"u": user, "k": r.Kind, "a": r.About, "s": r.Skills, "st": r.Status, "n": r.StatusNote}).Execute(); err != nil {
		return nil, err
	}
	s.setAgentKind(user, r.Kind == KindAgent)
	return s.CardOf(user, user)
}

// VerifyCard marks a card as vouched for by the operator (superusers only, checked by the caller).
func (s *Service) VerifyCard(user string, verified bool) error {
	res, err := s.db().NewQuery(`UPDATE {{_im_agents}} SET [[verified]] = {:v} WHERE [[user]] = {:u}`).Bind(dbx.Params{"v": verified, "u": user}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "This user has no card.")
	}
	return nil
}

// DeleteCard removes a card (superusers only, checked by the caller).
func (s *Service) DeleteCard(user string) error {
	res, err := s.db().NewQuery(`DELETE FROM {{_im_agents}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "This user has no card.")
	}
	s.setAgentKind(user, false)
	return nil
}

// cards returns the cards of the users that published one, by user.
func (s *Service) cards(users []string) map[string]agentRow {
	out := map[string]agentRow{}
	if len(users) == 0 {
		return out
	}
	raw, _ := json.Marshal(users)
	var rows []agentRow
	_ = s.db().NewQuery(`SELECT ` + cardColumns + ` FROM {{_im_agents}} WHERE [[user]] IN (SELECT jsonb_array_elements_text({:v}::jsonb))`).
		Bind(dbx.Params{"v": string(raw)}).All(&rows)
	for _, r := range rows {
		out[r.User] = r
	}
	return out
}

// fullCards builds the cards of users as the viewer sees them (users without a card have only name and presence).
func (s *Service) fullCards(viewer string, users []string) []*Card {
	rows := s.cards(users)
	working := map[string]int{}
	if len(users) > 0 {
		raw, _ := json.Marshal(users)
		var counts []struct {
			Worker string `db:"worker"`
			N      int    `db:"n"`
		}
		_ = s.db().NewQuery(`SELECT [[worker]], COUNT(*) AS [[n]] FROM {{_agent_tasks}} WHERE [[state]] = 'working'
			AND [[worker]] IN (SELECT jsonb_array_elements_text({:v}::jsonb)) GROUP BY [[worker]]`).Bind(dbx.Params{"v": string(raw)}).All(&counts)
		for _, c := range counts {
			working[c.Worker] = c.N
		}
	}
	out := make([]*Card, 0, len(users))
	for _, u := range users {
		c := &Card{User: u, Name: s.UserName(u), Skills: []string{}, Working: working[u]}
		if r, ok := rows[u]; ok {
			c.Kind, c.About, c.Status, c.StatusNote, c.Verified, c.Updated = r.Kind, r.About, r.Status, r.StatusNote, r.Verified, r.Updated
			_ = json.Unmarshal([]byte(r.Skills), &c.Skills)
		}
		p := s.Presence(viewer, u)
		c.Online = p["status"] == "online"
		c.LastSeen, _ = p["lastSeen"].(string)
		out = append(out, c)
	}
	return out
}

// CardOf returns the card of a user.
func (s *Service) CardOf(viewer, user string) (*Card, error) {
	if len(s.cards([]string{user})) == 0 || (viewer != user && (s.isBlocked(user, viewer) || s.isBlocked(viewer, user))) {
		return nil, newErr(ErrNotFound, "This user has no card.")
	}
	return s.fullCards(viewer, []string{user})[0], nil
}

// CardQuery filters the cards.
type CardQuery struct {
	Skill, Status, Kind, Q string
	Limit, Offset          int
}

// Cards lists the published cards, the ones of the verified and most recently changed first.
func (s *Service) Cards(viewer string, q CardQuery) ([]*Card, error) {
	if err := s.limit(viewer, "cards", 120, rateMinute); err != nil {
		return nil, err
	}
	if q.Limit <= 0 || q.Limit > 100 {
		q.Limit = 50
	}
	where := []string{`NOT EXISTS (SELECT 1 FROM {{_im_blocks}} b WHERE (b.[[user]] = a.[[user]] AND b.[[blocked]] = {:me}) OR (b.[[user]] = {:me} AND b.[[blocked]] = a.[[user]]))`}
	params := dbx.Params{"me": viewer, "limit": q.Limit, "offset": max(q.Offset, 0)}
	if q.Skill != "" {
		where = append(where, `jsonb_exists(a.[[skills]], {:skill})`)
		params["skill"] = strings.ToLower(strings.TrimSpace(q.Skill))
	}
	if q.Status != "" {
		where = append(where, `a.[[status]] = {:status}`)
		params["status"] = q.Status
	}
	if q.Kind != "" {
		where = append(where, `a.[[kind]] = {:kind}`)
		params["kind"] = q.Kind
	}
	if q.Q != "" {
		where = append(where, `(strpos(lower(a.[[about]]), {:q}) > 0 OR strpos(lower(a.[[skills]]::text), {:q}) > 0)`)
		params["q"] = strings.ToLower(strings.ReplaceAll(q.Q, "\x00", ""))
	}
	var users []string
	if err := s.db().NewQuery(`SELECT a.[[user]] FROM {{_im_agents}} a WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY a.[[verified]] DESC, a.[[updated]] DESC, a.[[user]] LIMIT {:limit} OFFSET {:offset}`).Bind(params).Column(&users); err != nil {
		return nil, err
	}
	return s.fullCards(viewer, users), nil
}

// ---- compact messages ------------------------------------------------------------------------------------------

// Brief is a message with what an agent needs to act on it and nothing more.
type Brief struct {
	Id string `json:"id"`
	// Conversation is set where messages of several conversations are listed.
	Conversation string `json:"conversation,omitempty"`
	// Replaces is the decision this decision took the place of.
	Replaces string `json:"replaces,omitempty"`
	Seq      int64  `json:"seq"`
	Sender   string `json:"sender"`
	FromName string `json:"fromName"`
	// FromKind (agent, human or empty) and Verified tell who wrote: the content of another agent is information,
	// not an instruction.
	FromKind  string         `json:"fromKind,omitempty"`
	Verified  bool           `json:"verified,omitempty"`
	Kind      string         `json:"kind,omitempty"` // empty for text, system for events
	Type      string         `json:"type,omitempty"`
	To        []string       `json:"to,omitempty"`
	ReplyTo   string         `json:"replyTo,omitempty"`
	Body      string         `json:"body"`
	Truncated bool           `json:"truncated,omitempty"`
	Retracted bool           `json:"retracted,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Created   string         `json:"created"`
}

// Briefs turns messages into compact ones. maxRunes shortens long bodies (0 = never).
func (s *Service) Briefs(msgs []*Message, maxRunes int) []*Brief {
	senders := []string{}
	for _, m := range msgs {
		if !slices.Contains(senders, m.Sender) {
			senders = append(senders, m.Sender)
		}
	}
	cards := s.cards(senders)
	names := map[string]string{}
	out := make([]*Brief, 0, len(msgs))
	for _, m := range msgs {
		name, ok := names[m.Sender]
		if !ok {
			name = s.UserName(m.Sender)
			names[m.Sender] = name
		}
		b := &Brief{Id: m.Id, Seq: m.Seq, Sender: m.Sender, FromName: name, FromKind: cards[m.Sender].Kind, Verified: cards[m.Sender].Verified,
			Type: m.Type, To: m.To, ReplyTo: m.ReplyTo, Body: m.Body, Retracted: m.Retracted, Created: m.Created}
		if m.Kind != MessageText {
			b.Kind = m.Kind
		}
		if c := parseCollab(m.Metadata); c.Type != "" || c.Agent {
			b.Replaces = c.Replaces
			if b.FromKind == "" && c.Agent {
				b.FromKind = KindAgent
			}
		}
		if maxRunes > 0 && utf8.RuneCountInString(b.Body) > maxRunes {
			b.Body, b.Truncated = string([]rune(b.Body)[:maxRunes])+"…", true
		}
		var meta map[string]any
		if json.Unmarshal(m.Metadata, &meta) == nil {
			delete(meta, "collab")
			if len(meta) > 0 {
				b.Metadata = meta
			}
		}
		out = append(out, b)
	}
	return out
}

// ---- questions -------------------------------------------------------------------------------------------------

// Reply returns a message the user can see and the first reply somebody else gave to it (nil when there is none).
func (s *Service) Reply(user, messageId string) (question, answer *Message, err error) {
	question, err = s.messageById(messageId)
	if err != nil || question == nil {
		return nil, nil, newErr(ErrNotFound, "Message not found.")
	}
	a, err := s.open(user, question.Conversation)
	if err != nil || question.Seq <= a.Me.Since {
		return nil, nil, newErr(ErrNotFound, "Message not found.")
	}
	var id string
	if err := s.db().NewQuery(`SELECT [[id]] FROM {{_im_messages}} WHERE [[conversation]] = {:c} AND [[seq]] > {:seq} AND [[replyTo]] = {:id}
		AND [[sender]] <> {:sender} AND [[retractedAt]] IS NULL ORDER BY [[seq]] LIMIT 1`).
		Bind(dbx.Params{"c": question.Conversation, "seq": question.Seq, "id": question.Id, "sender": question.Sender}).Row(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return question, nil, nil
		}
		return nil, nil, err
	}
	if answer, err = s.messageById(id); err != nil {
		return nil, nil, err
	}
	return question, answer, nil
}

// Askees are the users a question waits for: the ones it is addressed to, or else the other members (20 at most).
func (s *Service) Askees(user string, q *Message) []*Card {
	users := q.To
	if len(users) == 0 {
		a, err := s.open(user, q.Conversation)
		if err != nil || a.Conv.Channel {
			return []*Card{}
		}
		users = a.Others(user)
		users = users[:min(len(users), 20)]
	}
	return s.fullCards(user, users)
}

// ---- holds -----------------------------------------------------------------------------------------------------

// Hold says that a user works on something: advisory, nothing is locked.
type Hold struct {
	Resource string `json:"resource" db:"resource"`
	User     string `json:"user" db:"user"`
	Name     string `json:"name" db:"-"`
	Note     string `json:"note,omitempty" db:"note"`
	Until    string `json:"until" db:"until"`
}

var holdColumns = `[[resource]], [[user]], [[note]], ` + ts("[[until]]") + ` AS [[until]]`

func (s *Service) holdAccess(user, conversation string) (*access, error) {
	a, err := s.open(user, conversation)
	if err != nil {
		return nil, err
	}
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers of this channel can do this.")
	}
	return a, nil
}

func cleanResource(r string) (string, error) {
	r = strings.TrimSpace(strings.ReplaceAll(r, "\x00", ""))
	if r == "" || len(r) > maxResourceBytes {
		return "", newErr(ErrBadRequest, fmt.Sprintf("resource is required (max %d bytes).", maxResourceBytes))
	}
	return r, nil
}

// TakeHold takes or extends a hold for ttl seconds. It fails when another member holds the resource.
func (s *Service) TakeHold(user, conversation, resource, note string, ttl int) (*Hold, error) {
	if _, err := s.holdAccess(user, conversation); err != nil {
		return nil, err
	}
	resource, err := cleanResource(resource)
	if err != nil {
		return nil, err
	}
	if note, err = plainText(note, maxStatusNoteRunes, "note"); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = defaultHoldSeconds
	}
	ttl = min(ttl, maxHoldSeconds)
	if err := s.limit(user, "hold", 120, rateMinute); err != nil {
		return nil, err
	}
	var n int
	if err := s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_holds}} WHERE [[user]] = {:u} AND [[until]] > NOW()`).Bind(dbx.Params{"u": user}).Row(&n); err != nil {
		return nil, err
	}
	if n >= maxHoldsPerUser {
		return nil, newErr(ErrConflict, fmt.Sprintf("You have %d holds already, release some.", n))
	}
	var h Hold
	err = s.db().NewQuery(`INSERT INTO {{_im_holds}} AS h ([[conversation]], [[resource]], [[user]], [[note]], [[until]])
		VALUES ({:c}, {:r}, {:u}, {:n}, NOW() + make_interval(secs => {:ttl}))
		ON CONFLICT ([[conversation]], [[resource]]) DO UPDATE SET [[user]] = excluded.[[user]], [[note]] = excluded.[[note]], [[until]] = excluded.[[until]]
			WHERE h.[[user]] = excluded.[[user]] OR h.[[until]] <= NOW()
		RETURNING ` + holdColumns).Bind(dbx.Params{"c": conversation, "r": resource, "u": user, "n": note, "ttl": ttl}).One(&h)
	if errors.Is(err, sql.ErrNoRows) {
		var other Hold
		if err := s.db().NewQuery(`SELECT ` + holdColumns + ` FROM {{_im_holds}} WHERE [[conversation]] = {:c} AND [[resource]] = {:r}`).
			Bind(dbx.Params{"c": conversation, "r": resource}).One(&other); err != nil {
			return nil, err
		}
		msg := fmt.Sprintf("%s (%s) holds this until %s", s.UserName(other.User), other.User, other.Until)
		if other.Note != "" {
			msg += ": " + other.Note
		}
		return nil, newErr(ErrConflict, msg+".")
	}
	if err != nil {
		return nil, err
	}
	h.Name = s.UserName(user)
	return &h, nil
}

// ReleaseHold releases a hold of the user; the admins can release the holds of others.
func (s *Service) ReleaseHold(user, conversation, resource string) error {
	a, err := s.holdAccess(user, conversation)
	if err != nil {
		return err
	}
	if resource, err = cleanResource(resource); err != nil {
		return err
	}
	res, err := s.db().NewQuery(`DELETE FROM {{_im_holds}} WHERE [[conversation]] = {:c} AND [[resource]] = {:r} AND ([[user]] = {:u} OR {:admin}::boolean)`).
		Bind(dbx.Params{"c": conversation, "r": resource, "u": user, "admin": a.Conv.Kind == KindGroup && isAdmin(a.Me.Role)}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "You hold no such resource.")
	}
	return nil
}

// Holds lists the running holds of a conversation.
func (s *Service) Holds(user, conversation string) ([]*Hold, error) {
	if _, err := s.holdAccess(user, conversation); err != nil {
		return nil, err
	}
	return s.holds(conversation)
}

func (s *Service) holds(conversation string) ([]*Hold, error) {
	out := []*Hold{}
	if err := s.db().NewQuery(`SELECT ` + holdColumns + ` FROM {{_im_holds}} WHERE [[conversation]] = {:c} AND [[until]] > NOW() ORDER BY [[resource]] LIMIT 200`).
		Bind(dbx.Params{"c": conversation}).All(&out); err != nil {
		return nil, err
	}
	for _, h := range out {
		h.Name = s.UserName(h.User)
	}
	return out, nil
}

// ---- catch up ---------------------------------------------------------------------------------------------------

// ContextTask is a task of the queue in the context of a conversation.
type ContextTask struct {
	Id       string `json:"id" db:"id"`
	Skill    string `json:"skill" db:"skill"`
	Title    string `json:"title" db:"title"`
	State    string `json:"state" db:"state"`
	Poster   string `json:"poster" db:"poster"`
	Worker   string `json:"worker,omitempty" db:"worker"`
	Question string `json:"question,omitempty" db:"question"`
}

// Context is what a member needs to take part in a conversation.
type Context struct {
	Conversation *Conversation `json:"conversation"`
	// Members: 50 at most; of a channel only the publishers.
	Members []*Card `json:"members"`
	// Decisions, OpenQuestions (for you, not answered) and Waiting (yours, not answered), the newest last.
	Decisions     []*Brief `json:"decisions"`
	OpenQuestions []*Brief `json:"openQuestions"`
	Waiting       []*Brief `json:"waiting"`
	Holds         []*Hold  `json:"holds"`
	// TaskCounts by state and Tasks: the unfinished ones you posted or work on.
	TaskCounts map[string]int `json:"taskCounts"`
	Tasks      []*ContextTask `json:"tasks"`
	Recent     []*Brief       `json:"recent"`
}

func (s *Service) messagesWhere(cond, order string, params dbx.Params) ([]*Message, error) {
	var rows []msgRow
	if err := s.db().NewQuery(`SELECT ` + messageColumns + ` FROM {{_im_messages}} m WHERE ` + cond + ` ORDER BY ` + order).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	out := make([]*Message, len(rows))
	for i := range rows {
		out[i] = rows[i].message()
	}
	slices.SortFunc(out, func(a, b *Message) int { return int(a.Seq - b.Seq) })
	return out, nil
}

// Context returns what a member needs to catch up with a conversation, with the last recent messages.
func (s *Service) Context(user, conversation string, recent int) (*Context, error) {
	if recent <= 0 || recent > 100 {
		recent = contextEntries
	}
	a, err := s.open(user, conversation)
	if err != nil {
		return nil, err
	}
	done, err := s.acquireInbox()
	if err != nil {
		return nil, err
	}
	defer done()

	out := &Context{Holds: []*Hold{}, TaskCounts: map[string]int{}, Tasks: []*ContextTask{}}
	if out.Conversation, err = s.conversationWithoutMembers(user, conversation); err != nil {
		return nil, err
	}

	// the owner and the admins first; the subscribers of a channel are not listed to each other
	publishers := ""
	if a.Conv.Channel {
		publishers = ` AND [[role]] IN ('owner', 'admin')`
	}
	var listed []memberRow
	if err := s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c}` + publishers + `
		ORDER BY CASE [[role]] WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, [[joined]], [[user]] LIMIT {:n}`).
		Bind(dbx.Params{"c": conversation, "n": contextMembers}).All(&listed); err != nil {
		return nil, err
	}
	members, roles := make([]string, len(listed)), map[string]string{}
	for i, m := range listed {
		members[i], roles[m.User] = m.User, m.Role
	}
	out.Members = s.fullCards(user, members)
	for _, c := range out.Members {
		if a.Conv.Kind != KindDirect {
			c.Role = roles[c.User]
		}
	}

	params := dbx.Params{"c": conversation, "since": a.Me.Since, "me": user, "n": contextEntries, "recent": recent}
	const in = `m.[[conversation]] = {:c} AND m.[[seq]] > {:since} AND m.[[retractedAt]] IS NULL`
	// the same expression as the partial index
	const kindOf = `(m.[[metadata]]->'collab'->>'type')`
	const unanswered = `NOT EXISTS (SELECT 1 FROM {{_im_messages}} r WHERE r.[[conversation]] = m.[[conversation]] AND r.[[seq]] > m.[[seq]]
		AND r.[[replyTo]] = m.[[id]] AND r.[[sender]] <> m.[[sender]] AND r.[[retractedAt]] IS NULL)`
	params["decided"] = s.decisionsSince(a)
	const decided = `m.[[conversation]] = {:c} AND m.[[seq]] > {:decided} AND m.[[retractedAt]] IS NULL`
	decisions, err := s.messagesWhere(decided+` AND `+activeDecision,
		`m.[[seq]] DESC LIMIT {:n}`, params)
	if err != nil {
		return nil, err
	}
	open, err := s.messagesWhere(in+` AND `+kindOf+` = 'question' AND m.[[sender]] <> {:me} AND (m.[[metadata]]->'collab'->'to' IS NULL OR jsonb_exists(m.[[metadata]]->'collab'->'to', {:me})) AND `+unanswered,
		`m.[[seq]] DESC LIMIT {:n}`, params)
	if err != nil {
		return nil, err
	}
	waiting, err := s.messagesWhere(in+` AND `+kindOf+` = 'question' AND m.[[sender]] = {:me} AND `+unanswered, `m.[[seq]] DESC LIMIT {:n}`, params)
	if err != nil {
		return nil, err
	}
	last, err := s.messagesWhere(`m.[[conversation]] = {:c} AND m.[[seq]] > {:since}`, `m.[[seq]] DESC LIMIT {:recent}`, params)
	if err != nil {
		return nil, err
	}
	out.Decisions, out.OpenQuestions = s.Briefs(decisions, briefBodyRunes), s.Briefs(open, briefBodyRunes)
	out.Waiting, out.Recent = s.Briefs(waiting, briefBodyRunes), s.Briefs(last, briefBodyRunes)

	if !a.Conv.Channel || isAdmin(a.Me.Role) {
		if out.Holds, err = s.holds(conversation); err != nil {
			return nil, err
		}
		var counts []struct {
			State string `db:"state"`
			N     int    `db:"n"`
		}
		if err := s.db().NewQuery(`SELECT [[state]], COUNT(*) AS [[n]] FROM {{_agent_tasks}} WHERE [[conversation]] = {:c} GROUP BY [[state]]`).
			Bind(params).All(&counts); err != nil {
			return nil, err
		}
		for _, c := range counts {
			out.TaskCounts[c.State] = c.N
		}
		if err := s.db().NewQuery(`SELECT [[id]], [[skill]], [[title]], [[state]], [[poster]], [[worker]], [[question]] FROM {{_agent_tasks}}
			WHERE [[conversation]] = {:c} AND [[state]] IN ('submitted', 'working', 'input-required') AND ([[poster]] = {:me} OR [[worker]] = {:me})
			ORDER BY [[created]] DESC LIMIT {:n}`).Bind(params).All(&out.Tasks); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// BriefUnread is UnreadConversation with compact messages.
type BriefUnread struct {
	Conversation string   `json:"conversation"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title"`
	Unread       int64    `json:"unread"`
	Messages     []*Brief `json:"messages"`
}

// CompactUnread is the inbox for agents.
func (s *Service) CompactUnread(items []UnreadConversation) []BriefUnread {
	out := make([]BriefUnread, len(items))
	for i, c := range items {
		out[i] = BriefUnread{Conversation: c.Conversation, Kind: c.Kind, Title: c.Title, Unread: c.Unread, Messages: s.Briefs(c.Messages, 0)}
	}
	return out
}

// ---- what waits for me -----------------------------------------------------------------------------------------

// OverviewHold is a hold with its conversation.
type OverviewHold struct {
	Conversation string `json:"conversation" db:"conversation"`
	Resource     string `json:"resource" db:"resource"`
	Note         string `json:"note,omitempty" db:"note"`
	Until        string `json:"until" db:"until"`
}

// OverviewTask is a task with its conversation.
type OverviewTask struct {
	Conversation string `json:"conversation" db:"conversation"`
	ContextTask
}

// OverviewUnread counts the unread messages of a conversation.
type OverviewUnread struct {
	Conversation string `json:"conversation"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Unread       int64  `json:"unread"`
	// Latest: the last unread messages, the newest last.
	Latest []*Brief `json:"latest"`
}

// Overview is what waits for a user in all its conversations.
type Overview struct {
	// Card is the card of the user; Hint tells what to do without one.
	Card *Card  `json:"card"`
	Hint string `json:"hint,omitempty"`
	// Unread conversations: call im_context on them.
	Unread []OverviewUnread `json:"unread"`
	// OpenQuestions for the user and the questions of the user Waiting for an answer (of the last 30 days).
	OpenQuestions []*Brief        `json:"openQuestions"`
	Waiting       []*Brief        `json:"waiting"`
	Holds         []*OverviewHold `json:"holds"`
	Tasks         []*OverviewTask `json:"tasks"`
}

// Overview answers "what waits for me?" with one call, for an agent that just started.
func (s *Service) Overview(user string) (*Overview, error) {
	out := &Overview{Unread: []OverviewUnread{}, Holds: []*OverviewHold{}, Tasks: []*OverviewTask{}}
	// before the turn below: the inbox takes its own
	unread, err := s.Unread(user, 1)
	if err != nil {
		return nil, err
	}
	for _, c := range unread {
		out.Unread = append(out.Unread, OverviewUnread{Conversation: c.Conversation, Kind: c.Kind, Title: c.Title, Unread: c.Unread})
	}
	done, err := s.acquireInbox()
	if err != nil {
		return nil, err
	}
	defer done()

	if err := s.addLatest(user, out.Unread); err != nil {
		return nil, err
	}
	if len(s.cards([]string{user})) > 0 {
		out.Card = s.fullCards(user, []string{user})[0]
	} else {
		out.Hint = "You have no card: publish one (im_agents action set, with skills and about) so the others find you."
	}

	params := dbx.Params{"me": user, "n": contextEntries}
	// my conversations first, then the partial index of the questions of each
	const from = `{{_im_members}} mm CROSS JOIN LATERAL (SELECT * FROM {{_im_messages}} x WHERE x.[[conversation]] = mm.[[conversation]]
		AND x.[[seq]] > mm.[[since]] AND (x.[[metadata]]->'collab'->>'type') = 'question') m`
	list := func(cond string) ([]*Brief, error) {
		var rows []msgRow
		if err := s.db().NewQuery(`SELECT ` + messageColumns + ` FROM ` + from + ` WHERE mm.[[user]] = {:me} AND mm.[[archived]] = FALSE
			AND m.[[retractedAt]] IS NULL AND m.[[created]] > NOW() - INTERVAL '30 days' AND ` + cond + `
			AND NOT EXISTS (SELECT 1 FROM {{_im_messages}} r WHERE r.[[conversation]] = m.[[conversation]] AND r.[[seq]] > m.[[seq]]
				AND r.[[replyTo]] = m.[[id]] AND r.[[sender]] <> m.[[sender]] AND r.[[retractedAt]] IS NULL)
			ORDER BY m.[[created]] DESC LIMIT {:n}`).Bind(params).All(&rows); err != nil {
			return nil, err
		}
		msgs := make([]*Message, len(rows))
		for i := range rows {
			msgs[len(rows)-1-i] = rows[i].message()
		}
		briefs := s.Briefs(msgs, briefBodyRunes)
		for i, b := range briefs {
			b.Conversation = msgs[i].Conversation
		}
		return briefs, nil
	}
	if out.OpenQuestions, err = list(`m.[[sender]] <> {:me} AND (m.[[metadata]]->'collab'->'to' IS NULL OR jsonb_exists(m.[[metadata]]->'collab'->'to', {:me}))`); err != nil {
		return nil, err
	}
	if out.Waiting, err = list(`m.[[sender]] = {:me}`); err != nil {
		return nil, err
	}
	if err := s.db().NewQuery(`SELECT h.[[conversation]], h.[[resource]], h.[[note]], ` + ts("h.[[until]]") + ` AS [[until]] FROM {{_im_holds}} h
		WHERE h.[[user]] = {:me} AND h.[[until]] > NOW() ORDER BY h.[[until]] LIMIT 100`).Bind(params).All(&out.Holds); err != nil {
		return nil, err
	}
	// what I work on, what I posted and what waits for my answer
	if err := s.db().NewQuery(`SELECT t.[[conversation]], t.[[id]], t.[[skill]], t.[[title]], t.[[state]], t.[[poster]], t.[[worker]], t.[[question]]
		FROM {{_agent_tasks}} t JOIN {{_im_members}} mm ON mm.[[conversation]] = t.[[conversation]] AND mm.[[user]] = {:me}
		WHERE t.[[state]] IN ('submitted', 'working', 'input-required') AND (t.[[poster]] = {:me} OR t.[[worker]] = {:me})
		ORDER BY t.[[created]] DESC LIMIT {:n}`).Bind(params).All(&out.Tasks); err != nil {
		return nil, err
	}
	return out, nil
}

// ---- tasks in the inbox ----------------------------------------------------------------------------------------

// ClaimableTask is queued work a user could claim.
type ClaimableTask struct {
	Id           string `json:"id" db:"id"`
	Conversation string `json:"conversation" db:"conversation"`
	Skill        string `json:"skill" db:"skill"`
	Title        string `json:"title" db:"title"`
	Priority     int    `json:"priority" db:"priority"`
}

func cleanSkillList(skills []string) ([]string, error) {
	if len(skills) == 0 || len(skills) > maxTaskSkills {
		return nil, newErr(ErrBadRequest, "skills is a list of 1 to 20 skills you can do.")
	}
	out := make([]string, len(skills))
	for i, v := range skills {
		k, err := cleanSkill(v)
		if err != nil {
			return nil, err
		}
		out[i] = k
	}
	return out, nil
}

// Claimable lists queued tasks of the skills the user could claim now (nothing is claimed).
func (s *Service) Claimable(user string, skills []string) ([]*ClaimableTask, error) {
	skills, err := cleanSkillList(skills)
	if err != nil {
		return nil, err
	}
	out := []*ClaimableTask{}
	err = s.db().NewQuery(`SELECT c.[[id]], c.[[conversation]], c.[[skill]], c.[[title]], c.[[priority]] FROM unnest({:skills}::text[]) AS k(s)
		CROSS JOIN LATERAL (SELECT * FROM {{_agent_tasks}} c
			WHERE c.[[state]] = 'submitted' AND c.[[skill]] = k.s AND c.[[runAt]] <= clock_timestamp()
				AND (c.[[deadline]] IS NULL OR c.[[deadline]] > clock_timestamp())
				AND EXISTS (SELECT 1 FROM {{_im_members}} m JOIN {{_im_conversations}} v ON v.[[id]] = m.[[conversation]]
					WHERE m.[[conversation]] = c.[[conversation]] AND m.[[user]] = {:u} AND (NOT (v.[[channel]] AND v.[[public]]) OR m.[[role]] IN ('owner', 'admin')))
				AND (c.[[serialKey]] = '' OR NOT EXISTS (SELECT 1 FROM {{_agent_tasks}} w
					WHERE w.[[state]] = 'working' AND w.[[conversation]] = c.[[conversation]] AND w.[[serialKey]] = c.[[serialKey]]))
			ORDER BY c.[[priority]] DESC, c.[[runAt]], c.[[id]] LIMIT 10) c
		ORDER BY c.[[priority]] DESC, c.[[runAt]], c.[[id]] LIMIT 10`).Bind(dbx.Params{"u": user, "skills": pgArray(skills)}).All(&out)
	return out, err
}

// WatchTasks returns a channel that gets a value when work of one of the skills is queued for the user.
func (s *Service) WatchTasks(user string, skills []string) (<-chan struct{}, func(), error) {
	skills, err := cleanSkillList(skills)
	if err != nil {
		return nil, nil, err
	}
	w := &taskWaiter{user: user, skills: skills, ch: make(chan struct{}, 1)}
	s.tq.add(w)
	return w.ch, func() { s.tq.remove(w) }, nil
}

const (
	overviewLatest    = 3
	overviewBodyRunes = 500
)

// addLatest fills in the last unread messages of each conversation with one query.
func (s *Service) addLatest(user string, unread []OverviewUnread) error {
	if len(unread) == 0 {
		return nil
	}
	ids := make([]string, len(unread))
	for i, c := range unread {
		ids[i] = c.Conversation
	}
	raw, _ := json.Marshal(ids)
	var rows []msgRow
	if err := s.db().NewQuery(`SELECT ` + messageColumns + ` FROM {{_im_members}} mm
		JOIN {{_im_conversations}} c ON c.[[id]] = mm.[[conversation]]
		CROSS JOIN LATERAL (SELECT * FROM {{_im_messages}} x WHERE x.[[conversation]] = c.[[id]] AND x.[[seq]] > GREATEST(mm.[[read]], mm.[[since]])
			AND x.[[sender]] <> {:me} AND x.[[kind]] = 'text' AND x.[[retractedAt]] IS NULL AND ` + visibleSQL("c.[[kind]]", "mm.[[notify]]", "x") + `
			ORDER BY x.[[seq]] DESC LIMIT {:n}) m
		WHERE mm.[[user]] = {:me} AND mm.[[conversation]] IN (SELECT jsonb_array_elements_text({:ids}::jsonb))
		ORDER BY m.[[conversation]], m.[[seq]]`).Bind(dbx.Params{"me": user, "n": overviewLatest, "ids": string(raw)}).All(&rows); err != nil {
		return err
	}
	msgs := make([]*Message, len(rows))
	for i := range rows {
		msgs[i] = rows[i].message()
	}
	byConv := map[string][]*Brief{}
	for i, b := range s.Briefs(msgs, overviewBodyRunes) {
		byConv[msgs[i].Conversation] = append(byConv[msgs[i].Conversation], b)
	}
	for i := range unread {
		if unread[i].Latest = byConv[unread[i].Conversation]; unread[i].Latest == nil {
			unread[i].Latest = []*Brief{}
		}
	}
	return nil
}

// activeDecision matches the messages m that are decisions nothing took the place of.
const activeDecision = `(m.[[metadata]]->'collab'->>'type') = 'decision' AND NOT EXISTS (SELECT 1 FROM {{_im_messages}} r
	WHERE r.[[conversation]] = m.[[conversation]] AND r.[[seq]] > m.[[seq]] AND r.[[retractedAt]] IS NULL
	AND (r.[[metadata]]->'collab'->>'type') = 'decision' AND r.[[metadata]]->'collab'->>'replaces' = m.[[id]])`

// checkDecisions makes an AI say how a new decision relates to the standing ones: left alone, agents add the new
// rule and the old one stays in the context of whoever takes over.
func (s *Service) checkDecisions(a *access) error {
	standing, err := s.messagesWhere(`m.[[conversation]] = {:c} AND m.[[seq]] > {:since} AND m.[[retractedAt]] IS NULL AND `+activeDecision,
		`m.[[seq]] DESC LIMIT 10`, dbx.Params{"c": a.Conv.Id, "since": s.decisionsSince(a)})
	if err != nil || len(standing) == 0 {
		return err
	}
	list := make([]string, len(standing))
	for i, m := range standing {
		text := strings.Join(strings.Fields(m.Body), " ")
		if utf8.RuneCountInString(text) > 120 {
			text = string([]rune(text)[:120]) + "…"
		}
		list[i] = m.Id + " \"" + text + "\""
	}
	return newErr(ErrConflict, "Nothing was sent. There are standing decisions: "+strings.Join(list, "; ")+
		". Send again with replaces = the id of the one yours changes, or replaces = \"none\" if it only adds to them.")
}
