package imsvc

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"dbx"
)

// The inbox is what a client asks for when it (re)connects. Thousands of agents do that together after a restart or
// a post in a large channel, so the number of inbox queries that run at once is bounded: the others wait, and who
// would wait too long is told to come back after a random delay instead of piling up on the database.

var (
	// InboxConcurrency is the number of inbox queries of a node that run at once (IM_INBOX_CONCURRENCY).
	InboxConcurrency = 16
	// InboxQueueTimeout is how long an inbox query waits for its turn before the client is told to retry.
	InboxQueueTimeout = 15 * time.Second
)

// Busy is the error of a request the server sheds: retry after RetryAfter seconds.
func Busy() error {
	return &Error{Kind: ErrBusy, Msg: "The chat service is busy, retry in a moment.", RetryAfter: 1 + rand.IntN(5)}
}

// acquireInbox waits for a turn to run an inbox query and returns the function that ends it.
func (s *Service) acquireInbox() (func(), error) {
	release := func() { <-s.inbox }
	select {
	case s.inbox <- struct{}{}:
		return release, nil
	default:
	}
	t := time.NewTimer(InboxQueueTimeout)
	defer t.Stop()
	select {
	case s.inbox <- struct{}{}:
		return release, nil
	case <-t.C:
		return nil, Busy()
	}
}

// UnreadConversation is a conversation with messages the user didn't read yet.
type UnreadConversation struct {
	Conversation string     `json:"conversation"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Unread       int64      `json:"unread"`
	Messages     []*Message `json:"messages"`
}

type unreadRow struct {
	Id     string `db:"id"`
	Kind   string `db:"kind"`
	Name   string `db:"name"`
	Peer   string `db:"peer"`
	After  int64  `db:"after"`
	Unread int64  `db:"unread"`
	Notify string `db:"notify"`
}

// Unread returns the unread messages of the active conversations of the user (at most perConversation each, the
// oldest first). Reading them marks them as delivered, call MarkRead to mark them as read.
func (s *Service) Unread(user string, perConversation int) ([]UnreadConversation, error) {
	if perConversation <= 0 || perConversation > MaxPageSize {
		perConversation = DefaultPageSize
	}
	done, err := s.acquireInbox()
	if err != nil {
		return nil, err
	}
	defer done()

	// lastSeq > read skips the conversations without anything new before their messages are counted
	var rows []unreadRow
	err = s.db().NewQuery(`
		SELECT c.[[id]], c.[[kind]], c.[[name]], mm.[[notify]], GREATEST(mm.[[read]], mm.[[since]]) AS [[after]], u.[[unread]],
			CASE WHEN c.[[kind]] = 'direct' THEN COALESCE((SELECT p.[[user]] FROM {{_im_members}} p WHERE p.[[conversation]] = c.[[id]] AND p.[[user]] <> {:me} LIMIT 1), '') ELSE '' END AS [[peer]]
		FROM {{_im_members}} mm
		JOIN {{_im_conversations}} c ON c.[[id]] = mm.[[conversation]]
		CROSS JOIN LATERAL (SELECT COUNT(*) AS [[unread]] FROM {{_im_messages}} x WHERE x.[[conversation]] = c.[[id]] AND x.[[seq]] > mm.[[read]]
			AND x.[[sender]] <> {:me} AND x.[[kind]] = 'text' AND x.[[retractedAt]] IS NULL AND ` + visibleSQL("c.[[kind]]", "mm.[[notify]]", "x") + `) u
		WHERE mm.[[user]] = {:me} AND mm.[[archived]] = FALSE AND c.[[lastSeq]] > mm.[[read]] AND u.[[unread]] > 0
		ORDER BY c.[[lastAt]] DESC, c.[[id]] LIMIT 100`).Bind(dbx.Params{"me": user}).All(&rows)
	if err != nil {
		return nil, err
	}
	out := make([]UnreadConversation, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}

	// the messages of all of them with one query
	params := dbx.Params{"n": perConversation, "me": user}
	values := make([]string, len(rows))
	for i, r := range rows {
		values[i] = fmt.Sprintf("({:c%[1]d}::text, {:a%[1]d}::bigint, {:k%[1]d}::text, {:l%[1]d}::text)", i)
		params[fmt.Sprintf("k%d", i)] = r.Kind
		params[fmt.Sprintf("l%d", i)] = r.Notify
		params[fmt.Sprintf("c%d", i)] = r.Id
		params[fmt.Sprintf("a%d", i)] = r.After
	}
	var found []msgRow
	if err := s.db().NewQuery(`SELECT ` + messageColumns + ` FROM (VALUES ` + strings.Join(values, ", ") + `) AS v(cv, av, kv, lv)
		CROSS JOIN LATERAL (SELECT * FROM {{_im_messages}} x WHERE x.[[conversation]] = v.cv AND x.[[seq]] > v.av
			AND ` + visibleSQL("v.kv", "v.lv", "x") + ` ORDER BY x.[[seq]] ASC LIMIT {:n}) m
		ORDER BY m.[[conversation]], m.[[seq]]`).Bind(params).All(&found); err != nil {
		return nil, err
	}
	all := make([]*Message, len(found))
	byConv := make(map[string][]*Message, len(rows))
	delivered := map[string]int64{}
	for i := range found {
		m := found[i].message()
		all[i] = m
		byConv[m.Conversation] = append(byConv[m.Conversation], m)
		if m.Sender != user {
			delivered[m.Conversation] = max(delivered[m.Conversation], m.Seq)
		}
	}
	s.attachReactions(user, all)
	s.setStatuses(user, all)
	for conv, seq := range delivered {
		s.noteMark(conv, user, seq, 0)
	}

	for _, r := range rows {
		title := r.Name
		if r.Kind == KindDirect {
			title = s.UserName(r.Peer)
		}
		msgs := byConv[r.Id]
		if msgs == nil {
			msgs = []*Message{}
		}
		out = append(out, UnreadConversation{Conversation: r.Id, Kind: r.Kind, Title: title, Unread: r.Unread, Messages: msgs})
	}
	return out, nil
}

// setStatuses sets the sent / delivered / read state of the messages the user sent, one query per conversation.
func (s *Service) setStatuses(user string, msgs []*Message) {
	marks := map[string][2]int64{}
	for _, m := range msgs {
		if m.Sender != user || m.Kind != MessageText {
			continue
		}
		w, ok := marks[m.Conversation]
		if !ok {
			w[0], w[1] = s.marks(m.Conversation)
			marks[m.Conversation] = w
		}
		m.Status = statusFor(user, m, w[0], w[1])
	}
}

// UnreadFromEvent answers a waiting poll with the message that woke it up, without reading the inbox again. It
// returns false when the event is not a new message for the user. Later messages come with the next poll.
func (s *Service) UnreadFromEvent(user string, ev Event) ([]UnreadConversation, bool) {
	if t, _ := ev["type"].(string); t != "message" {
		return nil, false
	}
	m, _ := ev["message"].(*Message)
	if m == nil || m.Kind != MessageText || m.Sender == user {
		return nil, false
	}
	var me memberRow
	if err := s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
		Bind(dbx.Params{"c": m.Conversation, "u": user}).One(&me); err != nil {
		return nil, false
	}
	if me.Archived || m.Seq <= me.Read || m.Seq <= me.Since {
		return nil, false
	}
	c, err := s.loadConv(m.Conversation, false)
	if err != nil {
		return nil, false
	}
	if !visibleTo(c.conv.Kind, me.Notify, m.To, user) {
		return nil, false
	}
	title := c.conv.Name
	if c.conv.Kind == KindDirect {
		title = s.UserName(m.Sender)
	}
	s.noteMark(m.Conversation, user, m.Seq, 0)
	msg := *m // the event is shared by all the receivers
	msg.Status = ""
	return []UnreadConversation{{Conversation: m.Conversation, Kind: c.conv.Kind, Title: title, Unread: 1, Messages: []*Message{&msg}}}, true
}
