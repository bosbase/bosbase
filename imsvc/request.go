package imsvc

import (
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"dbx"
)

// Chat requests: a user can ask for chat approval, so strangers have to send a request before they can start a chat
// (like the message requests of Instagram or Signal, or a Matrix invite). The rules:
//
//   - the setting of the recipient decides: chatApproval=false (the default, see ChatApprovalDefault) lets anybody
//     start a chat, chatApproval=true needs an accepted request first. The setting of the user wins over the default
//   - the people who already have a chat together, and the people with an accepted request, are not asked again
//   - a request carries only a short note; the first message can be sent once the request is accepted
//   - a declined request is invisible to the sender (it stays "pending"): a refusal is never shown, and it can't be
//     repeated; the recipient can still accept it later
//   - when both users sent a request to each other, the second one accepts the first
//   - the people who blocked you never see your request; the number of requests is limited per day
const (
	// MaxRequestNote is the length (in characters) of the note of a request.
	MaxRequestNote = 200
	// MaxRequestsPerDay is the number of new requests a user can send per day.
	MaxRequestsPerDay = 30

	RequestPending  = "pending"
	RequestDeclined = "declined"
	// requestWithdrawn is a declined request that the sender withdrew: it is kept, so that they can't send it again.
	requestWithdrawn = "withdrawn"
	RequestAccepted  = "accepted"

	// ErrApproval: the user only accepts chats after a chat request (HTTP 403, code "approval_required").
	ErrApproval = "approval_required"
)

// ChatApprovalDefault is the setting of the users who never chose one: IM_CHAT_APPROVAL_DEFAULT=true asks every
// stranger for a request, anything else (the default) lets anybody start a chat. The choice of a user wins.
func ChatApprovalDefault() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("IM_CHAT_APPROVAL_DEFAULT"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// ChatSettings are the chat settings of a user.
type ChatSettings struct {
	// ChatApproval is the effective setting: strangers must send a chat request first.
	ChatApproval bool `json:"chatApproval"`
	// Default is true when the user did not choose and the server default applies.
	Default bool `json:"default"`
}

// ChatSettings returns the effective chat settings of the user.
func (s *Service) ChatSettings(user string) ChatSettings {
	var v bool
	err := s.db().NewQuery(`SELECT [[chatApproval]] FROM {{_im_settings}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Row(&v)
	if err != nil {
		return ChatSettings{ChatApproval: ChatApprovalDefault(), Default: true}
	}
	return ChatSettings{ChatApproval: v}
}

// SetChatApproval stores the choice of the user; nil removes it (the server default applies again).
func (s *Service) SetChatApproval(user string, on *bool) (ChatSettings, error) {
	var err error
	if on == nil {
		_, err = s.db().NewQuery(`DELETE FROM {{_im_settings}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Execute()
	} else {
		_, err = s.db().NewQuery(`
			INSERT INTO {{_im_settings}} ([[user]], [[chatApproval]]) VALUES ({:u}, {:v})
			ON CONFLICT ([[user]]) DO UPDATE SET [[chatApproval]] = EXCLUDED.[[chatApproval]]`).
			Bind(dbx.Params{"u": user, "v": *on}).Execute()
	}
	if err != nil {
		return ChatSettings{}, err
	}
	return s.ChatSettings(user), nil
}

// mayChat reports whether from may start a direct chat with to without a request.
func (s *Service) mayChat(from, to string) bool {
	if from == to || !s.ChatSettings(to).ChatApproval {
		return true
	}
	var n int
	_ = s.db().NewQuery(`
		SELECT COUNT(*) FROM {{_im_chat_requests}}
		WHERE [[status]] = 'accepted' AND (([[sender]] = {:a} AND [[recipient]] = {:b}) OR ([[sender]] = {:b} AND [[recipient]] = {:a}))`).
		Bind(dbx.Params{"a": from, "b": to}).Row(&n)
	if n > 0 {
		return true
	}
	_ = s.db().NewQuery(`
		SELECT COUNT(*) FROM {{_im_conversations}} c
		JOIN {{_im_members}} x ON x.[[conversation]] = c.[[id]] AND x.[[user]] = {:a}
		JOIN {{_im_members}} y ON y.[[conversation]] = c.[[id]] AND y.[[user]] = {:b}
		WHERE c.[[kind]] = 'direct'`).Bind(dbx.Params{"a": from, "b": to}).Row(&n)
	return n > 0
}

func approvalErr(name string) error {
	return newErr(ErrApproval, name+" only accepts chats after a chat request. Send a request first and wait until it is accepted.")
}

// ChatRequest is a request to chat.
type ChatRequest struct {
	Id string `json:"id"`
	// Direction is "incoming" (sent to the user) or "outgoing" (sent by the user).
	Direction string `json:"direction"`
	// User is the other side of the request.
	User string `json:"user"`
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	// Status: pending, accepted or declined (the sender never sees "declined", it shows pending).
	Status  string `json:"status"`
	Created string `json:"created"`
}

type requestRow struct {
	Id        string `db:"id"`
	Sender    string `db:"sender"`
	Recipient string `db:"recipient"`
	Status    string `db:"status"`
	Note      string `db:"note"`
	Created   string `db:"created"`
}

const requestColumns = `[[id]], [[sender]], [[recipient]], [[status]], [[note]], ` +
	`COALESCE(to_char([[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[created]]`

func (s *Service) requestView(r requestRow, viewer string) ChatRequest {
	v := ChatRequest{Id: r.Id, Note: r.Note, Status: r.Status, Created: r.Created}
	if r.Recipient == viewer {
		v.Direction, v.User = "incoming", r.Sender
		if r.Status == requestWithdrawn {
			v.Status = RequestDeclined
		}
	} else {
		v.Direction, v.User = "outgoing", r.Recipient
		if r.Status == RequestDeclined || r.Status == requestWithdrawn {
			v.Status = RequestPending // a refusal is not shown to the sender
		}
	}
	v.Name = s.UserName(v.User)
	return v
}

// RequestResult is the outcome of sending or answering a request.
type RequestResult struct {
	// Status: open (no request needed, the chat is ready), pending, or accepted (the chat is ready).
	Status       string        `json:"status"`
	Request      *ChatRequest  `json:"request,omitempty"`
	Conversation *Conversation `json:"conversation,omitempty"`
}

func cleanNote(note string) (string, error) {
	note = strings.TrimSpace(strings.ReplaceAll(note, "\x00", ""))
	if utf8.RuneCountInString(note) > MaxRequestNote {
		return "", newErr(ErrBadRequest, "The note is too long (max 200 characters).")
	}
	return note, nil
}

// SendChatRequest asks a user (id or e-mail) for a chat. When no approval is needed the chat is opened at once.
func (s *Service) SendChatRequest(user, ref, note string) (*RequestResult, error) {
	note, err := cleanNote(note)
	if err != nil {
		return nil, err
	}
	if err := s.limit(user, "chatreq", 10, time.Minute); err != nil {
		return nil, err
	}
	peer, _, err := s.ResolveUser(user, ref)
	if err != nil {
		if e, ok := AsError(err); ok && e.Kind == ErrNotFound && strings.Contains(ref, "@") {
			// the answer for an unknown e-mail looks like any other request: nobody can probe the accounts
			return &RequestResult{Status: RequestPending}, nil
		}
		return nil, err
	}
	if peer == user {
		return nil, newErr(ErrBadRequest, "Choose another user to chat with.")
	}
	if s.isBlocked(user, peer) {
		return nil, newErr(ErrBlocked, "You blocked this user. Unblock them to send a request.")
	}
	if s.isBlocked(peer, user) {
		return &RequestResult{Status: RequestPending}, nil // silent
	}
	if s.mayChat(user, peer) {
		conv, err := s.OpenTrusted(user, peer, false)
		if err != nil {
			return nil, err
		}
		return &RequestResult{Status: "open", Conversation: conv}, nil
	}

	// the other user asked first: both want to chat
	var back requestRow
	if err := s.db().NewQuery(`SELECT ` + requestColumns + ` FROM {{_im_chat_requests}} WHERE [[sender]] = {:p} AND [[recipient]] = {:u} AND [[status]] <> 'accepted'`).
		Bind(dbx.Params{"p": peer, "u": user}).One(&back); err == nil {
		return s.AnswerChatRequest(user, back.Id, true)
	}

	var n int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_chat_requests}} WHERE [[sender]] = {:u} AND [[created]] > NOW() - INTERVAL '24 hours'`).Bind(dbx.Params{"u": user}).Row(&n)
	var existing requestRow
	err = s.db().NewQuery(`SELECT ` + requestColumns + ` FROM {{_im_chat_requests}} WHERE [[sender]] = {:u} AND [[recipient]] = {:p}`).
		Bind(dbx.Params{"u": user, "p": peer}).One(&existing)
	if err == nil {
		// repeating a request changes nothing and notifies nobody
		v := s.requestView(existing, user)
		return &RequestResult{Status: v.Status, Request: &v}, nil
	}
	if n >= MaxRequestsPerDay {
		return nil, newErr(ErrRateLimited, "You sent too many chat requests today.")
	}
	// withdrawn requests are deleted and not counted above
	if err := s.limit(user, "chatreq_day", MaxRequestsPerDay, 24*time.Hour); err != nil {
		return nil, err
	}
	var row requestRow
	if err := s.db().NewQuery(`
		INSERT INTO {{_im_chat_requests}} ([[sender]], [[recipient]], [[note]]) VALUES ({:u}, {:p}, {:n})
		ON CONFLICT ([[sender]], [[recipient]]) DO UPDATE SET [[updated]] = NOW()
		RETURNING ` + requestColumns).Bind(dbx.Params{"u": user, "p": peer, "n": note}).One(&row); err != nil {
		return nil, err
	}
	incoming := s.requestView(row, peer)
	s.Hub.Publish([]string{peer}, Event{"type": "chat_request", "request": incoming})
	s.pushRequest(&incoming, peer)
	out := s.requestView(row, user)
	return &RequestResult{Status: RequestPending, Request: &out}, nil
}

// AnswerChatRequest accepts or declines a request sent to the user. Accepting opens the chat for both users.
func (s *Service) AnswerChatRequest(user, id string, accept bool) (*RequestResult, error) {
	var row requestRow
	if err := s.db().NewQuery(`SELECT ` + requestColumns + ` FROM {{_im_chat_requests}} WHERE [[id]] = {:i} AND [[recipient]] = {:u}`).
		Bind(dbx.Params{"i": id, "u": user}).One(&row); err != nil {
		return nil, newErr(ErrNotFound, "Request not found.")
	}
	if !accept {
		if row.Status == RequestPending {
			_, _ = s.db().NewQuery(`UPDATE {{_im_chat_requests}} SET [[status]] = 'declined', [[updated]] = NOW() WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": id}).Execute()
			row.Status = RequestDeclined
		}
		v := s.requestView(row, user)
		return &RequestResult{Status: v.Status, Request: &v}, nil
	}
	if s.isBlocked(row.Sender, user) || s.isBlocked(user, row.Sender) {
		return nil, newErr(ErrBlocked, "You can't chat with this user.")
	}
	if s.findUser(row.Sender) == nil {
		return nil, newErr(ErrNotFound, "User not found.")
	}
	if _, err := s.db().NewQuery(`UPDATE {{_im_chat_requests}} SET [[status]] = 'accepted', [[updated]] = NOW() WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": id}).Execute(); err != nil {
		return nil, err
	}
	row.Status = RequestAccepted
	conv, err := s.OpenTrusted(user, row.Sender, false)
	if err != nil {
		return nil, err
	}
	v := s.requestView(row, user)
	if theirs, err := s.Conversation(row.Sender, conv.Id); err == nil {
		sv := s.requestView(row, row.Sender)
		s.Hub.Publish([]string{row.Sender}, Event{"type": "chat_request_accepted", "request": sv, "conversation": theirs})
	}
	return &RequestResult{Status: RequestAccepted, Request: &v, Conversation: conv}, nil
}

// CancelChatRequest withdraws a request the user sent (and not yet accepted). For the sender a declined request
// disappears too, but it is remembered: the recipient said no and is not asked again.
func (s *Service) CancelChatRequest(user, id string) error {
	res, err := s.db().NewQuery(`UPDATE {{_im_chat_requests}} SET [[status]] = 'withdrawn', [[updated]] = NOW() WHERE [[id]] = {:i} AND [[sender]] = {:u} AND [[status]] = 'declined'`).
		Bind(dbx.Params{"i": id, "u": user}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	res, err = s.db().NewQuery(`DELETE FROM {{_im_chat_requests}} WHERE [[id]] = {:i} AND [[sender]] = {:u} AND [[status]] = 'pending'`).
		Bind(dbx.Params{"i": id, "u": user}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "Request not found.")
	}
	return nil
}

// ChatRequests lists the requests of the user. direction: incoming, outgoing or empty for both; status filters
// pending / declined / accepted (for the sender a declined request is pending).
func (s *Service) ChatRequests(user, direction, status string) ([]ChatRequest, error) {
	where := `([[recipient]] = {:u} OR [[sender]] = {:u})`
	switch direction {
	case "incoming":
		where = `[[recipient]] = {:u}`
	case "outgoing":
		where = `[[sender]] = {:u}`
	case "", "all":
	default:
		return nil, newErr(ErrBadRequest, "direction must be incoming or outgoing.")
	}
	var rows []requestRow
	if err := s.db().NewQuery(`SELECT ` + requestColumns + ` FROM {{_im_chat_requests}} WHERE ` + where + ` ORDER BY [[created]] DESC LIMIT 200`).
		Bind(dbx.Params{"u": user}).All(&rows); err != nil {
		return nil, err
	}
	out := []ChatRequest{}
	for _, r := range rows {
		if r.Status == requestWithdrawn && r.Sender == user {
			continue
		}
		v := s.requestView(r, user)
		if status != "" && v.Status != status {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

// OpenTrusted opens the direct chat without the approval check: for the server's own flows (the support chat) and
// after a request was accepted.
func (s *Service) OpenTrusted(user, peer string, encrypted bool) (*Conversation, error) {
	return s.open2(user, peer, encrypted, false)
}
