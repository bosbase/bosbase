// A headless WebRTC client for BosBase calls, built on Pion (the Go WebRTC stack). It is both
//
//   - the reference for how a client uses the call API: ring (propose / ringing / accept / reject / end), relay the SDP and
//     ICE candidates through the server, and send and receive RTP media, with the roles of a mesh call: the participant
//     that joins is the one that offers to everybody already in the call;
//   - the end to end test of the call feature: it signs in as several users and runs 1:1, group, relayed, rejected,
//     cancelled, missed, busy, late-join and dropped-connection calls and checks the media that arrives.
//
// It is also the starting point of an AI agent that takes part in calls: replace the generated RTP payloads with the
// output of a speech synthesizer (Opus) and feed what it receives to a speech recognizer.
//
//	go run . -base http://127.0.0.1:8099 [-relay] [-only sfu]
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

var (
	base  = flag.String("base", "http://127.0.0.1:8099", "BosBase URL")
	relay = flag.Bool("relay", false, "force the media through the TURN server (ICE transport policy relay)")
	only  = flag.String("only", "", "run only this group of checks: sfu")
	sim   = flag.String("sim", "", "AI call simulation: a directory with the media files (see sim.go)")
	pass  = flag.String("password", "Passw0rd!234", "password of the test users")
)

var passed, failed int

func check(ok bool, what string, extra ...any) {
	status := "PASS"
	if ok {
		passed++
	} else {
		failed++
		status = "FAIL"
	}
	fmt.Printf("%s  %s %s\n", status, what, strings.TrimSpace(fmt.Sprint(extra...)))
}

// ---- HTTP helpers ----------------------------------------------------------------------------------------------

func call(token, method, path string, body any) (int, map[string]any) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, *base+path, rd)
	req.Header.Set("Authorization", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// ---- a participant ---------------------------------------------------------------------------------------------

type client struct {
	name, id, token string
	ws              *websocket.Conn
	wmu             sync.Mutex
	mu              sync.Mutex
	events          []map[string]any
	sess            map[string]*session // call id -> media
	ice             []webrtc.ICEServer
	sim             *simCfg // when set, the client plays real media files and records what it receives (see sim.go)
}

func login(name string) *client {
	c := &client{name: name, sess: map[string]*session{}}
	b, _ := json.Marshal(map[string]string{"identity": name + "@example.com", "password": *pass})
	res, err := http.Post(*base+"/api/collections/users/auth-with-password", "application/json", bytes.NewReader(b))
	if err != nil || res.StatusCode != 200 {
		fmt.Println("login failed for", name)
		os.Exit(2)
	}
	var out struct {
		Token  string
		Record struct{ Id string }
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	c.token, c.id = out.Token, out.Record.Id
	_, cfg := call(c.token, "GET", "/api/im/calls/config", nil)
	for _, s := range cfg["iceServers"].([]any) {
		m := s.(map[string]any)
		var urls []string
		for _, u := range m["urls"].([]any) {
			urls = append(urls, u.(string))
		}
		srv := webrtc.ICEServer{URLs: urls}
		if u, ok := m["username"].(string); ok {
			srv.Username, srv.Credential = u, m["credential"].(string)
		}
		c.ice = append(c.ice, srv)
	}
	return c
}

func (c *client) connect() {
	u := strings.Replace(*base, "http", "ws", 1) + "/api/im/ws?token=" + c.token
	ws, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		fmt.Println("ws dial", err)
		os.Exit(2)
	}
	c.ws = ws
	go func() {
		for {
			var ev map[string]any
			if err := ws.ReadJSON(&ev); err != nil {
				return
			}
			c.mu.Lock()
			c.events = append(c.events, ev)
			c.mu.Unlock()
			if ev["type"] == "call" && ev["action"] == "signal" {
				go c.onSignal(ev)
			}
		}
	}()
	c.wait(func(ev map[string]any) bool { return ev["type"] == "ready" }, 5*time.Second)
}

func (c *client) drop() { c.ws.UnderlyingConn().Close() } // a network failure: no close frame

func (c *client) wait(pred func(map[string]any) bool, d time.Duration) map[string]any {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		c.mu.Lock()
		for _, ev := range c.events {
			if pred(ev) {
				c.mu.Unlock()
				return ev
			}
		}
		c.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func (c *client) waitCall(id, action string, d time.Duration) map[string]any {
	return c.wait(func(ev map[string]any) bool {
		if ev["type"] != "call" || ev["action"] != action {
			return false
		}
		ci, _ := ev["call"].(map[string]any)
		return ci != nil && ci["id"] == id
	}, d)
}

func (c *client) act(action, id string, body map[string]any) (int, map[string]any) {
	path := "/api/im/calls"
	if id != "" {
		path += "/" + id + "/" + action
	}
	if body == nil {
		body = map[string]any{}
	}
	return call(c.token, "POST", path, body)
}

func (c *client) start(peerOrConv, media string, group bool) (string, map[string]any) {
	body := map[string]any{"media": media, "sid": c.name + "-dev1"}
	if group {
		body["conversation"] = peerOrConv
	} else {
		body["peer"] = peerOrConv
	}
	code, ci := c.act("start", "", body)
	if code != 200 {
		return "", ci
	}
	return ci["id"].(string), ci
}

// accept takes the call and, as the participant that joins, offers media to everybody already in it.
func (c *client) accept(id string) map[string]any {
	code, ci := c.act("accept", id, map[string]any{"sid": c.name + "-dev1"})
	if code != 200 {
		return nil
	}
	video := ci["media"] == "video"
	c.sess[id] = &session{c: c, id: id, video: video, pcs: map[string]*peer{}, recv: map[string]*int64{}, stop: make(chan struct{})}
	for _, p := range ci["participants"].([]any) {
		u := p.(map[string]any)["user"].(string)
		if u != c.id {
			c.sess[id].peerFor(u).offer()
		}
	}
	return ci
}

// ---- media session -----------------------------------------------------------------------------------------------

type session struct {
	c     *client
	id    string
	video bool
	mu    sync.Mutex
	pcs   map[string]*peer
	recv  map[string]*int64 // "<user>/<kind>" -> RTP packets received
	stop  chan struct{}     // closed when the call ends (stops the players)
}

type peer struct {
	s       *session
	user    string
	pc      *webrtc.PeerConnection
	mu      sync.Mutex
	pending []webrtc.ICECandidateInit
	remote  bool
	closers []io.Closer // files written by the simulation
}

func (s *session) counter(key string) *int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recv[key] == nil {
		s.recv[key] = new(int64)
	}
	return s.recv[key]
}

func (s *session) got(user, kind string) int64 { return atomic.LoadInt64(s.counter(user + "/" + kind)) }

func (s *session) peerFor(user string) *peer {
	s.mu.Lock()
	if p := s.pcs[user]; p != nil {
		s.mu.Unlock()
		return p
	}
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	cfg := webrtc.Configuration{ICEServers: s.c.ice}
	if *relay {
		cfg.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(cfg)
	if err != nil {
		panic(err)
	}
	p := &peer{s: s, user: user, pc: pc}
	s.pcs[user] = p
	s.mu.Unlock()

	if s.c.sim != nil {
		p.setupSim()
		pc.OnICECandidate(func(cand *webrtc.ICECandidate) {
			if cand != nil {
				p.signal(map[string]any{"kind": "candidate", "candidate": cand.ToJSON()})
			}
		})
		return p
	}
	// tracks: Opus audio, and VP8 video in a video call. The payload is a recognizable pattern, not real audio: a real
	// client writes the microphone / camera samples (an AI agent: synthesized speech) here.
	kinds := []struct{ kind, mime string }{{"audio", webrtc.MimeTypeOpus}}
	if s.video {
		kinds = append(kinds, struct{ kind, mime string }{"video", webrtc.MimeTypeVP8})
	}
	for _, k := range kinds {
		tr, _ := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: k.mime}, k.kind, "stream-"+s.c.name)
		sender, _ := pc.AddTrack(tr)
		go func() { // RTCP must be read for the interceptors to work
			buf := make([]byte, 1500)
			for {
				if _, _, err := sender.Read(buf); err != nil {
					return
				}
			}
		}()
		go p.pump(tr, k.kind)
	}
	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		ctr := s.counter(user + "/" + remote.Kind().String())
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			if len(pkt.Payload) == 8 && string(pkt.Payload[:4]) == "BOSB" { // the pattern arrived intact
				atomic.AddInt64(ctr, 1)
			}
		}
	})
	pc.OnICECandidate(func(cand *webrtc.ICECandidate) {
		if cand != nil {
			p.signal(map[string]any{"kind": "candidate", "candidate": cand.ToJSON()})
		}
	})
	return p
}

// pump sends a packet every 20 ms for a while (the RTP of a real call is the encoded media).
func (p *peer) pump(tr *webrtc.TrackLocalStaticRTP, kind string) {
	payload := []byte("BOSB\x00\x00\x00\x01")
	var seq uint16
	var ts uint32
	for i := 0; i < 400 && p.pc.ConnectionState() != webrtc.PeerConnectionStateClosed; i++ {
		time.Sleep(20 * time.Millisecond)
		seq++
		ts += 960
		_ = tr.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: ts, Marker: true}, Payload: payload})
	}
}

func (p *peer) signal(data map[string]any) {
	p.s.c.act("signal", p.s.id, map[string]any{"to": p.user, "data": data})
}

func (p *peer) offer() {
	o, err := p.pc.CreateOffer(nil)
	if err != nil {
		return
	}
	_ = p.pc.SetLocalDescription(o)
	p.signal(map[string]any{"kind": "offer", "sdp": o.SDP})
}

func (c *client) onSignal(ev map[string]any) {
	id, _ := ev["id"].(string)
	from, _ := ev["from"].(string)
	var data map[string]any
	_ = json.Unmarshal(mustJSON(ev["data"]), &data)
	// the callee may receive the first offer before its accept() returned: wait for the session
	var s *session
	for i := 0; i < 100 && s == nil; i++ {
		c.mu.Lock()
		s = c.sess[id]
		c.mu.Unlock()
		if s == nil {
			if i == 0 { // an existing participant creates its session on the first offer
				c.mu.Lock()
				if c.sess[id] == nil {
					video := false
					if len(c.events) > 0 {
						for _, e := range c.events {
							if ci, ok := e["call"].(map[string]any); ok && ci["id"] == id && ci["media"] == "video" {
								video = true
							}
						}
					}
					c.sess[id] = &session{c: c, id: id, video: video, pcs: map[string]*peer{}, recv: map[string]*int64{}, stop: make(chan struct{})}
				}
				c.mu.Unlock()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if s == nil {
		return
	}
	p := s.peerFor(from)
	switch data["kind"] {
	case "offer":
		_ = p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: data["sdp"].(string)})
		a, _ := p.pc.CreateAnswer(nil)
		_ = p.pc.SetLocalDescription(a)
		p.markRemote()
		p.signal(map[string]any{"kind": "answer", "sdp": a.SDP})
	case "answer":
		_ = p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: data["sdp"].(string)})
		p.markRemote()
	case "candidate":
		var init webrtc.ICECandidateInit
		_ = json.Unmarshal(mustJSON(data["candidate"]), &init)
		p.mu.Lock()
		if p.remote {
			p.mu.Unlock()
			_ = p.pc.AddICECandidate(init)
		} else {
			p.pending = append(p.pending, init)
			p.mu.Unlock()
		}
	}
}

func (p *peer) markRemote() {
	p.mu.Lock()
	p.remote = true
	pend := p.pending
	p.pending = nil
	p.mu.Unlock()
	for _, c := range pend {
		_ = p.pc.AddICECandidate(c)
	}
}

func (c *client) closeMedia(id string) {
	c.mu.Lock()
	s := c.sess[id]
	delete(c.sess, id)
	c.mu.Unlock()
	if s != nil {
		if s.stop != nil {
			close(s.stop)
		}
		for _, p := range s.pcs {
			_ = p.pc.Close()
			for _, cl := range p.closers {
				_ = cl.Close()
			}
		}
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// flows waits until every listed receiver got media from every listed sender.
func flows(id string, kinds []string, d time.Duration, parts ...*client) (bool, string) {
	end := time.Now().Add(d)
	for {
		missing := ""
		for _, to := range parts {
			for _, from := range parts {
				if from == to {
					continue
				}
				for _, k := range kinds {
					to.mu.Lock()
					s := to.sess[id]
					to.mu.Unlock()
					if s == nil || s.got(from.id, k) < 25 {
						missing += fmt.Sprintf(" %s<-%s(%s)", to.name, from.name, k)
					}
				}
			}
		}
		if missing == "" {
			return true, ""
		}
		if time.Now().After(end) {
			return false, "missing:" + missing
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func record(c *client, conv, callId string) map[string]any {
	_, out := call(c.token, "GET", "/api/im/conversations/"+conv+"/messages?limit=50", nil)
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		if md, _ := m["metadata"].(map[string]any); md != nil && md["callId"] == callId {
			return md
		}
	}
	return nil
}

func convOf(c *client, peerEmail string) string {
	_, out := call(c.token, "POST", "/api/im/conversations", map[string]any{"peer": peerEmail})
	return out["id"].(string)
}

func main() {
	flag.Parse()
	if *only == "sfu" {
		sfu()
	} else if *sim != "" {
		simulate(*sim)
	} else {
		all()
	}
	fmt.Printf("\n%d passed, %d failed\n", passed, failed)
	if failed > 0 {
		os.Exit(1)
	}
}

func sfu() {
	alice := login("alice")
	alice.connect()
	var emails []string
	for _, n := range []string{"bob", "carol", "dave", "erin"} {
		emails = append(emails, n+"@example.com")
	}
	_, g := call(alice.token, "POST", "/api/im/groups", map[string]any{"name": "big", "members": emails})
	id, ci := alice.start(g["id"].(string), "video", true)
	check(id != "" && ci["mode"] == "sfu", "a 5 member group call uses the SFU", fmt.Sprint(ci["mode"]))
	code, acc := call(alice.token, "GET", "/api/im/calls/"+id+"/sfu", nil)
	check(code == 200 && acc["url"] == "wss://lk.example.com" && acc["room"] == id, "the SFU url and room are returned")
	tok, _ := acc["token"].(string)
	parts := strings.Split(tok, ".")
	mac := hmac.New(sha256.New, []byte("lk-secret"))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	var claims map[string]any
	pb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(pb, &claims)
	vg, _ := claims["video"].(map[string]any)
	check(len(parts) == 3 && parts[2] == sig, "the LiveKit token is a valid HS256 JWT signed with the API secret")
	check(claims["iss"] == "lk-key" && claims["sub"] == alice.id && vg["room"] == id && vg["roomJoin"] == true, "token claims: issuer, identity, room, roomJoin")
	bob := login("bob")
	_, mesh := call(bob.token, "GET", "/api/im/calls/"+id+"/sfu", nil)
	check(mesh["token"] != nil, "another member gets its own token")
	alice.act("end", id, nil)
}
