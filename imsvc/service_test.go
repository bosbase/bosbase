package imsvc

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder is a Subscriber that counts what it receives.
type recorder struct {
	mu     sync.Mutex
	events []Event
	raw    [][]byte
}

func (r *recorder) Push(ev Event) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() }

type rawRecorder struct{ recorder }

func (r *rawRecorder) PushRaw(b []byte) { r.mu.Lock(); r.raw = append(r.raw, b); r.mu.Unlock() }

func TestCleanBody(t *testing.T) {
	cases := []struct {
		in      string
		wantErr bool
	}{
		{"hello", false},
		{"  ", true},
		{"", true},
		{"\x00\x00", true},
		{strings.Repeat("a", MaxBodyBytes), false},
		{strings.Repeat("a", MaxBodyBytes+1), true},
		{"bad \xff utf8", true},
	}
	for _, c := range cases {
		_, err := cleanBody(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("cleanBody(%q...): err = %v, wantErr %v", c.in[:min(len(c.in), 10)], err, c.wantErr)
		}
	}
	if got, _ := cleanBody("a\x00b"); got != "ab" {
		t.Errorf("NUL bytes must be removed, got %q", got)
	}
}

func TestDirectKeyIsSymmetric(t *testing.T) {
	if directKey("a", "b", false) != directKey("b", "a", false) {
		t.Fatal("the key of a direct conversation must not depend on the order of the users")
	}
	if directKey("a", "b", false) == directKey("a", "b", true) {
		t.Fatal("the encrypted conversation of two users is another conversation")
	}
	if directKey("a", "b", false) == directKey("a", "c", false) {
		t.Fatal("different pairs must have different keys")
	}
}

func TestStatusFor(t *testing.T) {
	m := &Message{Sender: "me", Kind: MessageText, Seq: 5}
	cases := []struct {
		viewer          string
		delivered, read int64
		want            string
	}{
		{"me", 0, 0, StatusSent},
		{"me", 5, 0, StatusDelivered},
		{"me", 9, 4, StatusDelivered},
		{"me", 9, 5, StatusRead},
		{"other", 9, 9, ""}, // only the sender sees the ticks
	}
	for _, c := range cases {
		if got := statusFor(c.viewer, m, c.delivered, c.read); got != c.want {
			t.Errorf("statusFor(%s, d=%d, r=%d) = %q, want %q", c.viewer, c.delivered, c.read, got, c.want)
		}
	}
	if statusFor("me", &Message{Sender: "me", Kind: MessageSystem, Seq: 1}, 9, 9) != "" {
		t.Error("system messages have no ticks")
	}
}

func TestRateLimiter(t *testing.T) {
	s := &Service{rl: map[string][]time.Time{}}
	for i := 0; i < 3; i++ {
		if !s.allow("u", "x", 3, time.Hour) {
			t.Fatalf("call %d must be allowed", i)
		}
	}
	if s.allow("u", "x", 3, time.Hour) {
		t.Fatal("the 4th call must be refused")
	}
	if !s.allow("other", "x", 3, time.Hour) || !s.allow("u", "y", 3, time.Hour) {
		t.Fatal("the limit is per user and per bucket")
	}
	if !s.allow("u", "x", 3, time.Nanosecond) {
		t.Fatal("old entries leave the window")
	}
	s.rl["old|u"] = []time.Time{time.Now().Add(-time.Hour)}
	s.sweepLimiter()
	if _, ok := s.rl["old|u"]; ok {
		t.Fatal("the sweep must forget quiet keys")
	}
	s.allow("u", "day", 3, 24*time.Hour)
	s.rl["day|u"] = []time.Time{time.Now().Add(-time.Hour)}
	s.sweepLimiter()
	if _, ok := s.rl["day|u"]; !ok {
		t.Fatal("the sweep must keep a key while its window lasts")
	}
}

func TestHubFanOut(t *testing.T) {
	h := newHub()
	a1, a2, b := &recorder{}, &rawRecorder{}, &recorder{}
	if !h.add("alice", a1) || h.add("alice", a2) {
		t.Fatal("add must report the first session of a user")
	}
	h.add("bob", b)
	if !h.Online("alice") || h.Online("carol") || h.Sessions("alice") != 2 {
		t.Fatal("online state")
	}

	h.Publish([]string{"alice", "alice", "bob", "nobody"}, Event{"type": "x"})
	if len(a1.events) != 1 || len(b.events) != 1 {
		t.Fatalf("each session gets the event once, got %d and %d", len(a1.events), len(b.events))
	}
	if len(a2.raw) != 1 || len(a2.events) != 0 || !strings.Contains(string(a2.raw[0]), `"type":"x"`) {
		t.Fatalf("a RawPusher gets the encoded event: %#v", a2.raw)
	}

	h.Broadcast(Event{"type": "all"})
	if len(a1.events) != 2 || len(b.events) != 2 || len(a2.raw) != 2 {
		t.Fatal("broadcast reaches every session")
	}
	if got := h.OnlineUsers([]string{"alice", "carol", "bob"}); len(got) != 2 {
		t.Fatalf("OnlineUsers = %v", got)
	}

	if h.remove("alice", a1) || !h.remove("alice", a2) {
		t.Fatal("remove must report the last session of a user")
	}
	if h.remove("alice", a2) {
		t.Fatal("removing twice is a no-op")
	}
}

func TestMarksAreMergedAsMaximum(t *testing.T) {
	s := &Service{mq: &marks{pending: map[markKey]markVal{}, published: map[string]markVal{}}}
	s.noteMark("c", "u", 5, 0)
	s.noteMark("c", "u", 3, 0) // a late, lower confirmation must not move the watermark back
	s.noteMark("c", "u", 4, 7) // read implies delivered
	s.noteMark("c", "v", 2, 0)

	got := s.mq.pending[markKey{"c", "u"}]
	if got.delivered != 7 || got.read != 7 {
		t.Fatalf("merged marks = %+v, want delivered 7 read 7", got)
	}
	if len(s.mq.pending) != 2 {
		t.Fatalf("one entry per conversation and user, got %d", len(s.mq.pending))
	}
}

func TestIngestRejectsWhenFull(t *testing.T) {
	in := &ingest{q: make(chan *sendReq, 1), stop: make(chan struct{})}
	in.q <- &sendReq{} // the queue is full and nobody consumes it
	_, err := in.submit(&sendReq{})
	e, ok := AsError(err)
	if !ok || e.Kind != ErrBusy {
		t.Fatalf("a full queue must shed the load with a busy error, got %v", err)
	}
}

func TestSystemMetaIsJSON(t *testing.T) {
	m := systemMeta("member_added", "a", []string{"b"}, map[string]any{"name": "x"})
	for _, want := range []string{`"event":"member_added"`, `"actor":"a"`, `"users":["b"]`, `"name":"x"`} {
		if !strings.Contains(m, want) {
			t.Errorf("%s missing in %s", want, m)
		}
	}
}

func TestMediaMetadata(t *testing.T) {
	img := map[string]any{"attachments": []any{map[string]any{"type": "image", "url": "https://x/y.png"}}}
	if !hasMedia(img) || checkMedia(img) != nil {
		t.Error("a valid attachment must be accepted")
	}
	if !hasMedia(map[string]any{"sticker": map[string]any{"id": "laugh"}}) {
		t.Error("a sticker is media")
	}
	if hasMedia(map[string]any{"kind": "task"}) || hasMedia(nil) {
		t.Error("other metadata is not media")
	}
	for _, bad := range []map[string]any{
		{"attachments": []any{"x"}},
		{"attachments": []any{map[string]any{"type": "image"}}},
		{"attachments": []any{map[string]any{"url": "u"}}},
		{"attachments": make([]any, 11)},
	} {
		if checkMedia(bad) == nil {
			t.Errorf("checkMedia(%v) must fail", bad)
		}
	}
}

func TestCallSettingsAndSFUToken(t *testing.T) {
	s := &Service{cl: &calls{}}
	s.SetCallConfig(CallConfig{AudioEnabled: true, STUNURLs: []string{"stun:s:3478"}, TURNURLs: []string{"turn:t:3478"}, TURNSecret: "sec"})
	cs, err := s.CallSettings("u1")
	if err != nil || len(cs.ICEServers) != 2 {
		t.Fatalf("settings: %v %v", cs, err)
	}
	turn := cs.ICEServers[1]
	if !strings.HasSuffix(turn.Username, ":u1") || turn.Credential == "" || cs.Expires <= time.Now().Unix() {
		t.Errorf("TURN credentials must be temporary and tied to the user: %+v", turn)
	}
	if cs.SFU {
		t.Error("no SFU configured")
	}
	s.SetCallConfig(CallConfig{STUNURLs: []string{"stun:s:3478"}, TURNURLs: []string{"turn:t:3478"}, TURNSecret: "sec"})
	if cs, err := s.CallSettings("u1"); err != nil || len(cs.ICEServers) != 0 || cs.Audio || cs.Video {
		t.Errorf("calls off: no ICE servers: %+v %v", cs, err)
	}
	tok, err := hs256(map[string]any{"iss": "k"}, "secret")
	if err != nil || strings.Count(tok, ".") != 2 {
		t.Errorf("token: %q %v", tok, err)
	}
	// the signature is an HMAC-SHA256 of "header.payload" with the secret
	parts := strings.Split(tok, ".")
	m := hmac.New(sha256.New, []byte("secret"))
	m.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(m.Sum(nil)) != parts[2] {
		t.Error("bad signature")
	}
}
