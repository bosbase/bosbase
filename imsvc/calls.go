package imsvc

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/pion/turn/v4"
)

// Voice and video calls.
//
// The service is the SIGNALING side of WebRTC: it rings the callee, tells the participants who accepted, declined or
// hung up, relays the opaque SDP / ICE messages between the participants and leaves a call record in the conversation.
// The media never goes through the application: 1:1 and small group calls are peer to peer (a mesh), relayed by a TURN
// server when the network doesn't allow a direct path (embedded, see turn.go, or an external coturn); larger group
// calls use an SFU (LiveKit), for which the service only issues the access token.
//
// The call lifecycle follows XEP-0353 (Jingle Message Initiation, the XMPP way to ring a contact): propose (start),
// ringing, proceed (accept), reject, retract (cancel) and finish (end). The state of the calls lives in memory (a call
// lasts minutes, a restart ends the calls: the clients see the websocket close and the peer connections fail); only the
// call records are stored, as system messages of the conversation. Like the push, the state is per node.

// Call settings (environment variables CALLS_*, see docs/im-guide.md).
var (
	CallRingSeconds    = 45  // how long a call rings before it is missed
	CallMaxMinutes     = 240 // hard limit of a call
	CallGraceSeconds   = 20  // a participant without any connection for that long is dropped from the call
	CallMeshMax        = 4   // largest group that calls peer to peer (every participant sends to every other one)
	CallStartPerMinute = 10  // calls a user can start per minute
	CallSignalPer10s   = 300 // signaling messages per user and call per 10 seconds
	CallMaxSignalBytes = 16384
)

// CallConfig is the ICE / TURN / SFU configuration handed to the clients.
type CallConfig struct {
	// voice and video calls are opt-in (CALLS_AUDIO_ENABLED, CALLS_VIDEO_ENABLED)
	AudioEnabled, VideoEnabled bool

	STUNURLs   []string // stun:host:port
	TURNURLs   []string // turn:host:port?transport=udp (the embedded server and / or an external coturn)
	TURNSecret string   // shared secret of the TURN REST API (coturn use-auth-secret)
	TURNTTL    time.Duration

	LiveKitURL, LiveKitKey, LiveKitSecret string
}

// allows refuses a call whose media is not enabled on the server.
func (c CallConfig) allows(media string) error {
	if media == "audio" && !c.AudioEnabled {
		return newErr(ErrForbidden, "Voice calls are not enabled on this server.")
	}
	if media == "video" && !c.VideoEnabled {
		return newErr(ErrForbidden, "Video calls are not enabled on this server.")
	}
	return nil
}

// offersVideo tells whether a signaling message holds an SDP with an active video stream.
func offersVideo(data json.RawMessage) bool {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case string:
			for _, line := range strings.Split(x, "\n") {
				// a port of 0 means that the stream is refused or removed
				if f := strings.Fields(line); len(f) > 1 && f[0] == "m=video" && f[1] != "0" {
					return true
				}
			}
		case map[string]any:
			for _, item := range x {
				if walk(item) {
					return true
				}
			}
		case []any:
			for _, item := range x {
				if walk(item) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// Call states.
const (
	CallRinging = "ringing"
	CallActive  = "active"
	CallEnded   = "ended"
)

// Call end reasons (the status of the call record).
const (
	CallEndedNormally = "ended"
	CallMissed        = "missed"
	CallDeclined      = "declined"
	CallCancelled     = "cancelled"
	CallBusy          = "busy"
	CallFailed        = "failed"
)

// CallParticipant is a user in a call.
type CallParticipant struct {
	User   string `json:"user"`
	Sid    string `json:"sid,omitempty"` // the session (device) of the user that took the call
	Joined string `json:"joined"`
}

// CallInfo is what the clients see of a call.
type CallInfo struct {
	Id           string            `json:"id"`
	Conversation string            `json:"conversation"`
	Kind         string            `json:"kind"`  // direct | group
	Media        string            `json:"media"` // audio | video
	Mode         string            `json:"mode"`  // mesh | sfu
	Caller       string            `json:"caller"`
	State        string            `json:"state"`
	Participants []CallParticipant `json:"participants"`
	Invited      []string          `json:"invited"` // users that are still ringing
	Created      string            `json:"created"`
	Answered     string            `json:"answered,omitempty"`
	RingSeconds  int               `json:"ringSeconds"`
	CalleeOnline bool              `json:"calleeOnline"` // at least one invited user is connected (false: nobody can hear the ring)
}

type call struct {
	id, conversation, kind, media, mode, caller string
	state                                       string
	members                                     []string // members of the conversation at the start
	parts                                       map[string]*CallParticipant
	partAt                                      map[string]time.Time
	invited                                     map[string]bool
	invitedAt                                   map[string]time.Time
	created, answered                           time.Time
	lostAt                                      map[string]time.Time // participants without a connection since
	sigRL                                       map[string][]time.Time
}

type calls struct {
	s      *Service
	mu     sync.Mutex
	byId   map[string]*call
	byUser map[string]string // user -> the call the user is in (participant or caller of a ringing call)
	ring   map[string]string // user -> the call that rings for the user
	stop   chan struct{}
	wg     sync.WaitGroup
	cfg    CallConfig
}

func newCalls(s *Service) *calls {
	c := &calls{s: s, byId: map[string]*call{}, byUser: map[string]string{}, ring: map[string]string{}, stop: make(chan struct{})}
	c.wg.Add(1)
	go c.janitor()
	return c
}

func (c *calls) close() {
	close(c.stop)
	c.wg.Wait()
}

// SetCallConfig sets the ICE / SFU configuration.
func (s *Service) SetCallConfig(cfg CallConfig) {
	if cfg.TURNTTL <= 0 {
		cfg.TURNTTL = 6 * time.Hour
	}
	s.cl.mu.Lock()
	s.cl.cfg = cfg
	s.cl.mu.Unlock()
}

func (c *calls) config() CallConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

// ICEServer is an entry of RTCConfiguration.iceServers.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// CallSettings is the answer of GET /api/im/calls/config.
type CallSettings struct {
	Audio       bool        `json:"audio"` // voice calls are enabled
	Video       bool        `json:"video"` // video calls are enabled
	ICEServers  []ICEServer `json:"iceServers"`
	MeshMax     int         `json:"meshMax"`
	SFU         bool        `json:"sfu"`
	RingSeconds int         `json:"ringSeconds"`
	Expires     int64       `json:"expires"` // unix time the TURN credentials stop working
}

// CallSettings returns the ICE servers with TURN credentials that expire (the TURN REST API: username is
// "<expiry>:<user>" and the credential an HMAC of it with the shared secret, so nothing has to be stored and a leaked
// credential stops working by itself).
func (s *Service) CallSettings(user string) (*CallSettings, error) {
	cfg := s.cl.config()
	out := &CallSettings{ICEServers: []ICEServer{}, MeshMax: CallMeshMax, SFU: cfg.LiveKitURL != "", RingSeconds: CallRingSeconds,
		Audio: cfg.AudioEnabled, Video: cfg.VideoEnabled}
	if !cfg.AudioEnabled && !cfg.VideoEnabled {
		out.SFU = false // no TURN credentials either
		return out, nil
	}
	if len(cfg.STUNURLs) > 0 {
		out.ICEServers = append(out.ICEServers, ICEServer{URLs: cfg.STUNURLs})
	}
	if len(cfg.TURNURLs) > 0 && cfg.TURNSecret != "" {
		name, cred, err := turn.GenerateLongTermTURNRESTCredentials(cfg.TURNSecret, user, cfg.TURNTTL)
		if err != nil {
			return nil, err
		}
		out.ICEServers = append(out.ICEServers, ICEServer{URLs: cfg.TURNURLs, Username: name, Credential: cred})
		out.Expires = time.Now().Add(cfg.TURNTTL).Unix()
	}
	return out, nil
}

// ---- helpers ---------------------------------------------------------------------------------------------------

func callTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// info snapshots a call (the lock is held).
func (c *calls) info(k *call) *CallInfo {
	ci := &CallInfo{Id: k.id, Conversation: k.conversation, Kind: k.kind, Media: k.media, Mode: k.mode, Caller: k.caller, State: k.state,
		Participants: []CallParticipant{}, Invited: []string{}, Created: callTime(k.created), RingSeconds: CallRingSeconds}
	if !k.answered.IsZero() {
		ci.Answered = callTime(k.answered)
	}
	for _, p := range k.parts {
		ci.Participants = append(ci.Participants, *p)
	}
	sort.Slice(ci.Participants, func(i, j int) bool { return ci.Participants[i].Joined < ci.Participants[j].Joined })
	for u := range k.invited {
		ci.Invited = append(ci.Invited, u)
		if c.s.Hub.Online(u) {
			ci.CalleeOnline = true
		}
	}
	sort.Strings(ci.Invited)
	return ci
}

func (c *calls) publish(users []string, action string, ci *CallInfo, extra map[string]any) {
	ev := Event{"type": "call", "action": action, "call": ci}
	for k, v := range extra {
		ev[k] = v
	}
	c.s.Hub.Publish(users, ev)
}

func (k *call) isMember(user string) bool {
	for _, m := range k.members {
		if m == user {
			return true
		}
	}
	return false
}

func (k *call) everyone() []string { return k.members }

func randomId() string {
	return fmt.Sprintf("call%x", time.Now().UnixNano()) + fmt.Sprintf("%04x", time.Now().Nanosecond()&0xffff)
}

// ---- start / ring ----------------------------------------------------------------------------------------------

// StartCallInput starts a call in a conversation, or with a user (peer: the direct conversation is opened).
type StartCallInput struct {
	Conversation string
	Peer         string
	Media        string // audio | video
	Sid          string // the session (device) of the caller, echoed in the signaling
}

// StartCall rings the other members of the conversation.
func (s *Service) StartCall(user string, in StartCallInput) (*CallInfo, error) {
	if in.Media != "audio" && in.Media != "video" {
		return nil, newErr(ErrBadRequest, `media must be "audio" or "video".`)
	}
	if err := s.cl.config().allows(in.Media); err != nil {
		return nil, err
	}
	if err := s.limit(user, "call_start", CallStartPerMinute, time.Minute); err != nil {
		return nil, err
	}
	conversation := in.Conversation
	if conversation == "" {
		conv, err := s.Open(user, in.Peer, false)
		if err != nil {
			return nil, err
		}
		conversation = conv.Id
	}
	a, err := s.openFresh(user, conversation)
	if err != nil {
		return nil, err
	}
	if a.Conv.Channel {
		return nil, newErr(ErrForbidden, "Channels have no calls.")
	}
	if err := s.checkDirect(a, user); err != nil {
		return nil, err
	}
	if len(a.Members) < 2 {
		return nil, newErr(ErrBadRequest, "There is nobody to call.")
	}
	k := &call{id: randomId(), conversation: conversation, kind: a.Conv.Kind, media: in.Media, mode: "mesh", caller: user, state: CallRinging,
		members: append([]string(nil), a.Members...), parts: map[string]*CallParticipant{}, partAt: map[string]time.Time{},
		invited: map[string]bool{}, invitedAt: map[string]time.Time{}, lostAt: map[string]time.Time{}, sigRL: map[string][]time.Time{}, created: time.Now()}
	if k.kind == KindGroup && len(a.Members) > CallMeshMax {
		if s.cl.config().LiveKitURL == "" {
			return nil, newErr(ErrBadRequest, fmt.Sprintf("Group calls are limited to %d members on this server.", CallMeshMax))
		}
		k.mode = "sfu"
	}

	c := s.cl
	c.mu.Lock()
	if c.busyLocked(user) {
		c.mu.Unlock()
		return nil, newErr(ErrConflict, "You are already in a call.")
	}
	k.parts[user] = &CallParticipant{User: user, Sid: in.Sid, Joined: callTime(k.created)}
	c.byUser[user] = k.id
	var busyCallee string
	for _, m := range a.Members {
		if m == user {
			continue
		}
		if c.busyLocked(m) {
			if k.kind == KindDirect {
				busyCallee = m
			}
			continue // a busy member of a group is simply not rung
		}
		if s.blockedEither(user, m) {
			continue
		}
		k.invited[m] = true
		k.invitedAt[m] = k.created
		c.ring[m] = k.id
	}
	c.byId[k.id] = k
	ci := c.info(k)
	invited := keys(k.invited)
	c.mu.Unlock()

	if busyCallee != "" || len(invited) == 0 {
		c.finish(k.id, CallBusy, "")
		ci.State = CallEnded
		return ci, nil
	}
	c.publish(invited, "incoming", ci, nil)
	c.s.pushCall(ci, invited)
	c.publish([]string{user}, "started", ci, nil) // the other devices of the caller
	return ci, nil
}

func (c *calls) busyLocked(user string) bool { return c.byUser[user] != "" || c.ring[user] != "" }

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// blockedEither reports whether one of the users blocked the other.
func (s *Service) blockedEither(a, b string) bool {
	var n int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_blocks}} WHERE ([[user]] = {:a} AND [[blocked]] = {:b}) OR ([[user]] = {:b} AND [[blocked]] = {:a})`).
		Bind(dbx.Params{"a": a, "b": b}).Row(&n)
	return n > 0
}

func (c *calls) get(id string) (*call, error) {
	k := c.byId[id]
	if k == nil {
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	return k, nil
}

// Ringing tells the caller that the phone of the callee rings (XEP-0353 "ringing").
func (s *Service) CallRinging(user, id string) error {
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || !k.invited[user] || k.state != CallRinging {
		c.mu.Unlock()
		return newErr(ErrNotFound, "Call not found.")
	}
	ci := c.info(k)
	c.mu.Unlock()
	c.publish([]string{k.caller}, "ringing", ci, map[string]any{"user": user})
	return nil
}

// AcceptCall takes the call (or joins a running group call).
func (s *Service) AcceptCall(user, id, sid string) (*CallInfo, error) {
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || !k.isMember(user) || k.state == CallEnded {
		c.mu.Unlock()
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	if k.parts[user] != nil { // already in: take over with this session (reconnect)
		k.parts[user].Sid = sid
		delete(k.lostAt, user)
		ci := c.info(k)
		c.mu.Unlock()
		return ci, nil
	}
	if !k.invited[user] && k.state != CallActive {
		c.mu.Unlock()
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	if cur := c.byUser[user]; cur != "" && cur != id {
		c.mu.Unlock()
		return nil, newErr(ErrConflict, "You are already in a call.")
	}
	if k.mode == "mesh" && len(k.parts) >= CallMeshMax {
		c.mu.Unlock()
		return nil, newErr(ErrBadRequest, "The call is full.")
	}
	now := time.Now()
	k.parts[user] = &CallParticipant{User: user, Sid: sid, Joined: callTime(now)}
	delete(k.invited, user)
	delete(c.ring, user)
	c.byUser[user] = id
	if k.state == CallRinging {
		k.state, k.answered = CallActive, now
	}
	ci := c.info(k)
	others := make([]string, 0, len(k.parts))
	for u := range k.parts {
		if u != user {
			others = append(others, u)
		}
	}
	c.mu.Unlock()
	c.publish(others, "accepted", ci, map[string]any{"user": user, "sid": sid})
	c.publish([]string{user}, "handled", ci, map[string]any{"user": user, "sid": sid}) // the other devices of the user stop ringing
	return ci, nil
}

// InviteToCall rings more members of the conversation while the call runs (a member that was busy, or that joined the
// group after the call started). The participants of a call can add anybody of the group, up to the size limit.
func (s *Service) InviteToCall(user, id string, users []string) (*CallInfo, error) {
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || k.parts[user] == nil || k.state != CallActive {
		c.mu.Unlock()
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	var rung []string
	for _, u := range users {
		if !k.isMember(u) || k.parts[u] != nil || k.invited[u] || c.busyLocked(u) || s.blockedEither(user, u) {
			continue
		}
		if k.mode == "mesh" && len(k.parts)+len(k.invited)+len(rung) >= CallMeshMax {
			break
		}
		k.invited[u] = true
		k.invitedAt[u] = time.Now()
		c.ring[u] = id
		rung = append(rung, u)
	}
	ci := c.info(k)
	c.mu.Unlock()
	if len(rung) > 0 {
		c.publish(rung, "incoming", ci, map[string]any{"inviter": user})
		c.s.pushCall(ci, rung)
		c.publish(participantsOf(ci), "invited", ci, map[string]any{"users": rung})
	}
	return ci, nil
}

// RejectCall declines a call that rings for the user.
func (s *Service) RejectCall(user, id string) error {
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || !k.invited[user] || k.state == CallEnded {
		c.mu.Unlock()
		return newErr(ErrNotFound, "Call not found.")
	}
	delete(k.invited, user)
	delete(c.ring, user)
	left := len(k.invited)
	nobody := k.state == CallRinging && left == 0
	ci := c.info(k)
	c.mu.Unlock()
	c.publish([]string{user}, "handled", ci, map[string]any{"user": user, "reason": CallDeclined})
	c.publish(participantsOf(ci), "rejected", ci, map[string]any{"user": user})
	if nobody {
		c.finish(id, CallDeclined, "")
	}
	return nil
}

func participantsOf(ci *CallInfo) []string {
	out := make([]string, 0, len(ci.Participants))
	for _, p := range ci.Participants {
		out = append(out, p.User)
	}
	return out
}

// EndCall hangs up: the caller cancels a call that still rings, a participant leaves a running call (a call between
// two ends for both, a group call ends when one participant is left).
func (s *Service) EndCall(user, id string) error {
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || (k.parts[user] == nil && !k.invited[user]) {
		c.mu.Unlock()
		return newErr(ErrNotFound, "Call not found.")
	}
	if k.state == CallRinging && user == k.caller {
		c.mu.Unlock()
		c.finish(id, CallCancelled, "")
		return nil
	}
	if k.parts[user] == nil { // a callee that hangs up the ringing call = rejects it
		c.mu.Unlock()
		return s.RejectCall(user, id)
	}
	c.mu.Unlock()
	c.leave(id, user, "left")
	return nil
}

// removeFromCalls takes somebody who is no longer a member of the conversation out of its calls.
func (s *Service) removeFromCalls(conversation, user string) {
	c := s.cl
	c.mu.Lock()
	var joined, rung []*CallInfo
	nobody := []string{}
	for id, k := range c.byId {
		if k.conversation != conversation || !k.isMember(user) {
			continue
		}
		// a new slice: the old one may be in use outside of the lock
		members := make([]string, 0, len(k.members))
		for _, m := range k.members {
			if m != user {
				members = append(members, m)
			}
		}
		k.members = members
		if k.invited[user] {
			delete(k.invited, user)
			delete(c.ring, user)
			rung = append(rung, c.info(k))
			if k.state == CallRinging && len(k.invited) == 0 {
				nobody = append(nobody, id)
			}
		}
		if k.parts[user] != nil {
			joined = append(joined, c.info(k))
		}
	}
	c.mu.Unlock()
	for _, ci := range rung {
		c.publish([]string{user}, "ended", ci, map[string]any{"status": CallCancelled, "duration": 0})
	}
	for _, ci := range joined {
		c.leave(ci.Id, user, "removed")
	}
	for _, id := range nobody {
		c.finish(id, CallCancelled, "")
	}
}

// endCalls finishes the calls of a conversation that is about to be deleted.
func (s *Service) endCalls(conversation string) {
	c := s.cl
	c.mu.Lock()
	ids := []string{}
	for id, k := range c.byId {
		if k.conversation == conversation {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	for _, id := range ids {
		c.finish(id, CallEndedNormally, "")
	}
}

// leave removes a participant; the call ends when fewer than two are left.
func (c *calls) leave(id, user, why string) {
	c.mu.Lock()
	k := c.byId[id]
	if k == nil || k.parts[user] == nil {
		c.mu.Unlock()
		return
	}
	delete(k.parts, user)
	delete(k.lostAt, user)
	delete(c.byUser, user)
	remaining := len(k.parts)
	ci := c.info(k)
	notify := participantsOf(ci)
	c.mu.Unlock()
	c.publish(append(notify, user), "left", ci, map[string]any{"user": user, "reason": why})
	if remaining < 2 {
		status := CallEndedNormally
		if why == "disconnected" {
			status = CallFailed
		}
		c.finish(id, status, "")
	}
}

// finish ends the call, tells the people involved and writes the call record.
func (c *calls) finish(id, status, _ string) {
	c.mu.Lock()
	k := c.byId[id]
	if k == nil || k.state == CallEnded {
		c.mu.Unlock()
		return
	}
	wasRinging := k.state == CallRinging
	k.state = CallEnded
	delete(c.byId, id)
	for u := range k.parts {
		delete(c.byUser, u)
	}
	for u := range k.invited {
		delete(c.ring, u)
	}
	ci := c.info(k)
	ci.State = CallEnded
	duration := 0
	if !k.answered.IsZero() {
		duration = int(time.Since(k.answered).Seconds())
	}
	everyone := k.everyone()
	c.mu.Unlock()

	if wasRinging && status == CallEndedNormally {
		status = CallMissed
	}
	// the record first: a client that reads the history when it gets "ended" finds the call in it
	c.record(k, status, duration)
	c.publish(everyone, "ended", ci, map[string]any{"status": status, "duration": duration})
}

// record writes the call record (a system message "call": the history shows "Missed video call", "Call, 3 min").
func (c *calls) record(k *call, status string, duration int) {
	var sysId string
	err := c.s.app.RunInTransaction(func(tx core.App) error {
		id, _, err := addSystem(tx, k.conversation, k.caller, "call", nil, map[string]any{
			"callId": k.id, "media": k.media, "status": status, "duration": duration, "mode": k.mode})
		sysId = id
		return err
	})
	if err != nil {
		c.s.app.Logger().Error("call record failed", "error", err)
		return
	}
	c.s.publishSystem(k.everyone(), sysId)
}

// ---- signaling -------------------------------------------------------------------------------------------------

// CallSignal relays an opaque signaling message (an SDP offer or answer, an ICE candidate) to a participant.
func (s *Service) CallSignal(user, id, to string, data json.RawMessage) error {
	if len(data) == 0 || len(data) > CallMaxSignalBytes {
		return newErr(ErrBadRequest, fmt.Sprintf("data is required (max %d bytes).", CallMaxSignalBytes))
	}
	if !json.Valid(data) {
		return newErr(ErrBadRequest, "data must be JSON.")
	}
	// the server can't see the media, but a video track (camera or screen) has to be negotiated here
	if !s.cl.config().VideoEnabled && offersVideo(data) {
		return newErr(ErrForbidden, "Video calls are not enabled on this server.")
	}
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || k.parts[user] == nil {
		c.mu.Unlock()
		return newErr(ErrNotFound, "Call not found.")
	}
	dst := k.parts[to]
	if dst == nil {
		c.mu.Unlock()
		return newErr(ErrNotFound, "That user is not in the call (yet).")
	}
	now := time.Now()
	win := k.sigRL[user][:0]
	for _, t := range k.sigRL[user] {
		if now.Sub(t) < 10*time.Second {
			win = append(win, t)
		}
	}
	if len(win) >= CallSignalPer10s {
		k.sigRL[user] = win
		c.mu.Unlock()
		return newErr(ErrRateLimited, "Too many signaling messages.")
	}
	k.sigRL[user] = append(win, now)
	from := k.parts[user].Sid
	toSid := dst.Sid
	c.mu.Unlock()
	c.s.Hub.Publish([]string{to}, Event{"type": "call", "action": "signal", "id": id, "from": user, "sid": from, "toSid": toSid, "data": data})
	return nil
}

// GetCall returns a call the user is part of.
func (s *Service) GetCall(user, id string) (*CallInfo, error) {
	c := s.cl
	c.mu.Lock()
	defer c.mu.Unlock()
	k, err := c.get(id)
	if err != nil || !k.isMember(user) {
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	return c.info(k), nil
}

// ActiveCalls lists the running or ringing calls of the user's conversations (optionally one conversation), so that a
// client that reconnects shows the call again and a group member can join a running group call.
func (s *Service) ActiveCalls(user, conversation string) []*CallInfo {
	c := s.cl
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []*CallInfo{}
	for _, k := range c.byId {
		if k.isMember(user) && (conversation == "" || k.conversation == conversation) && (k.state == CallActive || k.invited[user] || k.parts[user] != nil) {
			out = append(out, c.info(k))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created < out[j].Created })
	return out
}

// pushActiveCalls hands the calls to a session that just connected: ringing calls ring again, a call the user is in
// is resumed (the user's grace timer is cancelled).
func (s *Service) pushActiveCalls(user string, sub Subscriber) {
	c := s.cl
	c.mu.Lock()
	var evs []Event
	for _, k := range c.byId {
		switch {
		case k.parts[user] != nil:
			delete(k.lostAt, user)
			evs = append(evs, Event{"type": "call", "action": "resume", "call": c.info(k)})
		case k.invited[user] && k.state == CallRinging:
			evs = append(evs, Event{"type": "call", "action": "incoming", "call": c.info(k)})
		}
	}
	c.mu.Unlock()
	for _, ev := range evs {
		sub.Push(ev)
	}
}

// ---- SFU (LiveKit) token ---------------------------------------------------------------------------------------

// SFUAccess is what a client needs to join the LiveKit room of a call.
type SFUAccess struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Room  string `json:"room"`
}

// CallSFU issues a LiveKit access token (a JWT signed with the API secret) for a participant of a call in sfu mode.
func (s *Service) CallSFU(user, id string) (*SFUAccess, error) {
	cfg := s.cl.config()
	if cfg.LiveKitURL == "" || cfg.LiveKitKey == "" || cfg.LiveKitSecret == "" {
		return nil, newErr(ErrBadRequest, "No SFU is configured on this server.")
	}
	c := s.cl
	c.mu.Lock()
	k, err := c.get(id)
	if err != nil || !k.isMember(user) || (k.parts[user] == nil && !k.invited[user]) {
		c.mu.Unlock()
		return nil, newErr(ErrNotFound, "Call not found.")
	}
	if k.mode != "sfu" {
		c.mu.Unlock()
		return nil, newErr(ErrBadRequest, "This call is peer to peer.")
	}
	c.mu.Unlock()
	grant := map[string]any{"room": id, "roomJoin": true, "canPublish": true, "canSubscribe": true}
	if !cfg.VideoEnabled {
		grant["canPublishSources"] = []string{"microphone"}
	}
	now := time.Now()
	claims := map[string]any{
		"iss": cfg.LiveKitKey, "sub": user, "nbf": now.Unix(), "exp": now.Add(2 * time.Hour).Unix(), "name": s.UserName(user),
		"video": grant,
	}
	tok, err := hs256(claims, cfg.LiveKitSecret)
	if err != nil {
		return nil, err
	}
	return &SFUAccess{URL: cfg.LiveKitURL, Token: tok, Room: id}, nil
}

func hs256(claims map[string]any, secret string) (string, error) {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	msg := head + "." + enc.EncodeToString(body)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(msg))
	return msg + "." + enc.EncodeToString(m.Sum(nil)), nil
}

// ---- janitor ---------------------------------------------------------------------------------------------------

type finishJob struct{ id, status string }
type leaveJob struct{ id, user string }
type expiredInvite struct{ id, user string }

// janitor ends the calls nobody answered, drops the participants that lost their connection for too long and stops
// the calls that run for too long.
func (c *calls) janitor() {
	defer c.wg.Done()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
		}
		now := time.Now()
		var fin []finishJob
		var lv []leaveJob
		var expired []expiredInvite
		c.mu.Lock()
		for id, k := range c.byId {
			switch {
			case k.state == CallRinging && now.Sub(k.created) > time.Duration(CallRingSeconds)*time.Second:
				fin = append(fin, finishJob{id, CallMissed})
			case now.Sub(k.created) > time.Duration(CallMaxMinutes)*time.Minute:
				fin = append(fin, finishJob{id, CallEndedNormally})
			default:
				if k.state == CallActive {
					for u, at := range k.invitedAt {
						if k.invited[u] && now.Sub(at) > time.Duration(CallRingSeconds)*time.Second {
							delete(k.invited, u)
							delete(c.ring, u)
							expired = append(expired, expiredInvite{id, u})
						}
					}
				}
				for u := range k.parts {
					if c.s.Hub.Online(u) {
						delete(k.lostAt, u)
						continue
					}
					if k.lostAt[u].IsZero() {
						k.lostAt[u] = now
					} else if now.Sub(k.lostAt[u]) > time.Duration(CallGraceSeconds)*time.Second {
						lv = append(lv, leaveJob{id, u})
					}
				}
			}
		}
		c.mu.Unlock()
		for _, e := range expired {
			c.publish([]string{e.user}, "handled", &CallInfo{Id: e.id}, map[string]any{"user": e.user, "reason": CallMissed})
		}
		for _, j := range fin {
			c.finish(j.id, j.status, "")
		}
		for _, j := range lv {
			c.leave(j.id, j.user, "disconnected")
		}
	}
}
