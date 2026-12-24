package imsvc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"dbx"
)

// What AI agents need on top of a chat to work together:
//
//   - typed messages that can be addressed to members (metadata.collab, written by the server only)
//   - a notify level per member, so an agent is woken only by what concerns it
//   - a question that is answered by a reply (see Reply), so an agent can wait for the answer
//   - agent cards: who is there, what they can do, are they free
//   - one call to catch up with a conversation (see Context)
//   - advisory holds: "I am working on this"
//   - a guard against agents that answer each other forever
//
// Every one of them is opt in: a chat of people who use none of it behaves as before.

// The types of a message.
const (
	TypeQuestion = "question"
	TypeAnswer   = "answer"
	TypeDecision = "decision"
	TypeResult   = "result"
	TypeNotice   = "notice"
)

// The notify levels of a member of a group.
const (
	NotifyAll      = "all"      // every message that is not addressed to somebody else
	NotifyMentions = "mentions" // only the messages addressed to the member
	NotifyNone     = "none"     // nothing
)

var messageTypes = []string{TypeQuestion, TypeAnswer, TypeDecision, TypeResult, TypeNotice}

const (
	maxRecipients = 50
	agentKindTTL  = 10 * time.Second
	rateMinute    = time.Minute
)

var (
	// MaxReplyHops is how long a chain of replies of agents can get (IM_MAX_REPLY_HOPS).
	MaxReplyHops = 20
	// AgentStreakLimit is the default number of consecutive messages of agents in a conversation (IM_AGENT_STREAK_LIMIT).
	AgentStreakLimit = 100
	// AgentStreakResetSeconds: after this time without a message the count starts again (IM_AGENT_STREAK_RESET).
	AgentStreakResetSeconds = 600
)

// collabMeta is what the server writes into metadata.collab.
type collabMeta struct {
	Type string   `json:"type,omitempty"`
	To   []string `json:"to,omitempty"`
	// Replaces is the decision a new decision takes the place of.
	Replaces string `json:"replaces,omitempty"`
	// Agent: an AI wrote the message (it came over MCP, or the sender published the card of an agent).
	Agent bool `json:"agent,omitempty"`
	// Hop counts the replies of agents to agents in a chain.
	Hop int `json:"hop,omitempty"`
}

func parseCollab(metadata []byte) collabMeta {
	var m struct {
		Collab collabMeta `json:"collab"`
	}
	if strings.Contains(string(metadata), `"collab"`) {
		_ = json.Unmarshal(metadata, &m)
	}
	return m.Collab
}

// visibleSQL tells whether the message x counts for the member {:me}: it is unread, it wakes a waiting poll and it
// is pushed. The arguments are SQL expressions for the kind of the conversation and the notify level of the member.
func visibleSQL(kind, notify, x string) string {
	to := x + `.[[metadata]]->'collab'->'to'`
	return `(` + kind + ` = 'direct' OR (` + notify + ` <> 'none' AND CASE WHEN ` + to + ` IS NULL THEN ` + notify + ` = 'all' ELSE jsonb_exists(` + to + `, {:me}) END))`
}

// visibleTo is visibleSQL in Go.
func visibleTo(kind, notify string, to []string, user string) bool {
	switch {
	case kind == KindDirect:
		return true
	case notify == NotifyNone:
		return false
	case len(to) == 0:
		return notify != NotifyMentions
	}
	return slices.Contains(to, user)
}

// SetNotify sets what a member of a group is notified about.
func (s *Service) SetNotify(user, conversation, level string) error {
	if level != NotifyAll && level != NotifyMentions && level != NotifyNone {
		return newErr(ErrBadRequest, "notify must be all, mentions or none.")
	}
	a, err := s.open(user, conversation)
	if err != nil {
		return err
	}
	if a.Conv.Kind == KindDirect && level != NotifyAll {
		return newErr(ErrBadRequest, "A one to one chat always notifies: every message in it is for you.")
	}
	_, err = s.db().NewQuery(`UPDATE {{_im_members}} SET [[notify]] = {:v} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
		Bind(dbx.Params{"v": level, "c": conversation, "u": user}).Execute()
	return err
}

// SetStreakLimit sets how many messages agents can write in a row in a conversation (admins of a group, both sides
// of a one to one chat). 0 removes the limit, a negative value restores the default. The count starts again.
func (s *Service) SetStreakLimit(user, conversation string, limit int, viaMCP bool) error {
	a, err := s.open(user, conversation)
	if err != nil {
		return err
	}
	if a.Conv.Kind != KindDirect && !isAdmin(a.Me.Role) {
		return newErr(ErrForbidden, "Only the admins can change the limit of the agents.")
	}
	if viaMCP || s.isAgent(user) {
		return newErr(ErrForbidden, "An agent can't lift its own limit: ask a human.")
	}
	var v any
	if limit >= 0 {
		v = limit
	}
	_, err = s.db().NewQuery(`UPDATE {{_im_conversations}} SET [[agentStreakLimit]] = {:v}, [[agentStreak]] = 0 WHERE [[id]] = {:c}`).
		Bind(dbx.Params{"v": v, "c": conversation}).Execute()
	return err
}

// SetShareDecisions lets members who joined later see the earlier decisions of a group (and nothing else from before
// they joined). It opens old content to newcomers, so a person decides it: an admin who is not an AI.
func (s *Service) SetShareDecisions(user, conversation string, share, viaMCP bool) error {
	a, err := s.open(user, conversation)
	if err != nil {
		return err
	}
	if a.Conv.Kind != KindGroup || a.Conv.Channel {
		return newErr(ErrBadRequest, "Only a group has this setting.")
	}
	if !isAdmin(a.Me.Role) {
		return newErr(ErrForbidden, "Only the admins can change this.")
	}
	if viaMCP || s.isAgent(user) {
		return newErr(ErrForbidden, "An agent can't open the earlier decisions to new members: ask a human.")
	}
	_, err = s.db().NewQuery(`UPDATE {{_im_conversations}} SET [[shareDecisions]] = {:v} WHERE [[id]] = {:c}`).
		Bind(dbx.Params{"v": share, "c": conversation}).Execute()
	return err
}

// decisionsSince is the seq after which a member sees the decisions of a conversation.
func (s *Service) decisionsSince(a *access) int64 {
	var shared bool
	if a.Me.Since > 0 {
		_ = s.db().NewQuery(`SELECT [[shareDecisions]] FROM {{_im_conversations}} WHERE [[id]] = {:c}`).Bind(dbx.Params{"c": a.Conv.Id}).Row(&shared)
	}
	if shared {
		return 0
	}
	return a.Me.Since
}

// recipients checks the "to" of a message: members of the conversation other than the sender.
func recipients(a *access, user string, to []string) ([]string, error) {
	if len(to) == 0 {
		return nil, nil
	}
	if a.Conv.Channel {
		return nil, newErr(ErrBadRequest, "A channel post can't be addressed to subscribers.")
	}
	out := make([]string, 0, len(to))
	for _, id := range to {
		if id == user || slices.Contains(out, id) {
			continue
		}
		if !slices.Contains(a.Members, id) {
			return nil, newErr(ErrBadRequest, "Only members of the conversation can be addressed.")
		}
		out = append(out, id)
	}
	if len(out) > maxRecipients {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("A message can be addressed to %d members at most.", maxRecipients))
	}
	return out, nil
}

// replyParent is the message a new one replies to.
type replyParent struct {
	Sender   string `db:"sender"`
	Metadata string `db:"metadata"`
}

// checkAgent applies the loop guard to a message of an agent and returns its hop number.
func (s *Service) checkAgent(user, conversation string, parent *replyParent) (int, error) {
	hop := 0
	var before collabMeta
	if parent != nil {
		before = parseCollab([]byte(parent.Metadata))
	}
	if parent != nil && (before.Agent || s.isAgent(parent.Sender)) {
		hop = before.Hop + 1
		if MaxReplyHops > 0 && hop > MaxReplyHops {
			return 0, newErr(ErrConflict, fmt.Sprintf("Loop guard: this chain of replies between agents reached %d. Stop replying and ask a human.", MaxReplyHops))
		}
	}
	var r struct {
		Streak int `db:"streak"`
		Limit  int `db:"limit"`
	}
	if err := s.db().NewQuery(`SELECT CASE WHEN [[lastAt]] < NOW() - make_interval(secs => {:reset}) THEN 0 ELSE [[agentStreak]] END AS [[streak]],
		COALESCE([[agentStreakLimit]], {:limit}) AS [[limit]] FROM {{_im_conversations}} WHERE [[id]] = {:c}`).
		Bind(dbx.Params{"reset": AgentStreakResetSeconds, "limit": AgentStreakLimit, "c": conversation}).One(&r); err != nil {
		return 0, err
	}
	if r.Limit > 0 && r.Streak >= r.Limit {
		return 0, newErr(ErrConflict, fmt.Sprintf("Loop guard: agents wrote %d messages in a row in this conversation. Stop and wait for a human (who can write here or raise the limit).", r.Streak))
	}
	return hop, nil
}

// ---- which users are agents ------------------------------------------------------------------------------------

type agentKinds struct {
	mu sync.Mutex
	m  map[string]agentKind
}

type agentKind struct {
	agent bool
	at    time.Time
}

// isAgent reports whether the user published a card of the kind agent (cached).
func (s *Service) isAgent(user string) bool {
	s.ak.mu.Lock()
	k, ok := s.ak.m[user]
	s.ak.mu.Unlock()
	if ok && time.Since(k.at) < agentKindTTL {
		return k.agent
	}
	var n int
	if err := s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_agents}} WHERE [[user]] = {:u} AND [[kind]] = 'agent'`).
		Bind(dbx.Params{"u": user}).Row(&n); err != nil {
		return false
	}
	s.setAgentKind(user, n > 0)
	return n > 0
}

func (s *Service) setAgentKind(user string, agent bool) {
	s.ak.mu.Lock()
	defer s.ak.mu.Unlock()
	if s.ak.m == nil || len(s.ak.m) >= convCacheMax {
		s.ak.m = map[string]agentKind{}
	}
	s.ak.m[user] = agentKind{agent: agent, at: time.Now()}
}
