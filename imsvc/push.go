package imsvc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"dbx"
	webpush "github.com/SherClockHolmes/webpush-go"
)

// Offline push: when a message (or a call) arrives for a user that has no connected client, a notification is sent to
// the devices the user registered, so a closed app or browser tab can show it:
//
//   - webpush: a Web Push subscription (RFC 8030, encrypted with RFC 8291, identified with VAPID, RFC 8292) made by a
//     browser or a PWA with the PushManager, which covers Chrome, Firefox, Edge, Safari 16+ and Android. The push
//     service of the vendor wakes the page's service worker (see examples/im/web/sw.js).
//   - webhook: an HTTPS URL that gets the notification: ntfy, Gotify, Bark, UnifiedPush gateways, Slack style
//     incoming webhooks, or your own bridge to FCM and APNs. This is how a native mobile app is reached without
//     keeping vendor credentials in the server.
//
// Rules: nothing is sent to a user who is connected (the websocket has it), to the sender, to a user who muted the
// conversation or who blocked the sender; the notifications of one conversation are coalesced (one per few seconds
// and device: the notification carries the latest message); an encrypted conversation never leaks its text; a device
// that the push service reports gone (404, 410) or that keeps failing is forgotten. The sending is done by a bounded
// pool of workers behind a bounded queue, so a burst in a big channel can not exhaust the server: what does not fit is
// dropped (the messages are still delivered by sync when the user opens the app).

var (
	// PushEnabled turns the offline push off with IM_PUSH=off.
	PushEnabled = true
	// PushPreview is whether the notification shows the text of the message (a device can ask for no text).
	PushPreview = true
	// PushDevicesPerUser is the number of push devices of a user.
	PushDevicesPerUser = 10
	// PushAllowPrivate lets the server send to loopback and private addresses (tests, a webhook on the same network).
	PushAllowPrivate = false
	// PushCoalesce is the minimal time between two notifications of one conversation for one device.
	PushCoalesce = 4 * time.Second
	// PushSubject is the VAPID subject (a mailto: or https: URL of the operator).
	PushSubject = ""
)

const (
	pushQueue    = 8192
	pushWorkers  = 8
	pushMaxFails = 10
)

// PushDevice is a registered push destination, without its secrets.
type PushDevice struct {
	Id       string `json:"id"`
	Kind     string `json:"kind"`
	Endpoint string `json:"endpoint"` // shortened: the host and the end of the path
	Format   string `json:"format,omitempty"`
	Label    string `json:"label,omitempty"`
	Preview  bool   `json:"preview"`
	Failures int    `json:"failures"`
	LastOk   string `json:"lastOk,omitempty"`
	Created  string `json:"created"`
}

// PushDeviceInput registers a push destination.
type PushDeviceInput struct {
	Kind     string // "webpush" or "webhook"
	Endpoint string
	P256dh   string // webpush: the p256dh key of the subscription (base64url)
	Auth     string // webpush: the auth secret of the subscription (base64url)
	Secret   string // webhook: sent as "Authorization: Bearer <secret>"
	Format   string // webhook: "json" (default) or "text" (the body is the text, the title in the Title header: ntfy, Gotify)
	Label    string
	Preview  *bool
}

// PushPayload is what the device receives (JSON for a Web Push and a json webhook).
type PushPayload struct {
	Type         string `json:"type"` // message | call | request | test
	Title        string `json:"title"`
	Body         string `json:"body"`
	Conversation string `json:"conversation,omitempty"`
	Message      string `json:"message,omitempty"`
	Seq          int64  `json:"seq,omitempty"`
	Sender       string `json:"sender,omitempty"`
	Call         string `json:"call,omitempty"`
	Media        string `json:"media,omitempty"` // call: audio | video
	Urgent       bool   `json:"urgent,omitempty"`
	Tag          string `json:"tag,omitempty"`
}

type pushDeviceRow struct {
	Id       string  `db:"id"`
	User     string  `db:"user"`
	Kind     string  `db:"kind"`
	Endpoint string  `db:"endpoint"`
	P256dh   string  `db:"p256dh"`
	Auth     string  `db:"auth"`
	Secret   string  `db:"secret"`
	Format   string  `db:"format"`
	Label    string  `db:"label"`
	Preview  bool    `db:"preview"`
	Failures int     `db:"failures"`
	LastOk   *string `db:"lastOk"`
	Created  string  `db:"created"`
	// Notify is the notify level of the user in the conversation of a message.
	Notify string `db:"notify"`
}

const pushColumns = `[[id]], [[user]], [[kind]], [[endpoint]], [[p256dh]], [[auth]], [[secret]], [[format]], [[label]], [[preview]], [[failures]], ` +
	`CASE WHEN [[lastOk]] IS NULL THEN NULL ELSE to_char([[lastOk]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') END AS [[lastOk]], ` +
	`COALESCE(to_char([[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[created]]`

type pushJob struct {
	conv    string
	msg     *Message
	members []string
	call    *CallInfo
	callees []string
	// request is a chat request for requestTo
	request   *ChatRequest
	requestTo string
}

type pusher struct {
	usersMu sync.Mutex
	users   map[string]struct{} // users with a push destination, nil = not loaded
	usersAt time.Time

	s      *Service
	q      chan pushJob
	client *http.Client
	done   chan struct{}
	wg     sync.WaitGroup

	mu       sync.Mutex
	last     map[string]time.Time // user|conversation|device -> last notification
	vapidPub string
	vapidKey string

	// Dropped counts the jobs that did not fit in the queue.
	dropped int64
}

func newPusher(s *Service) *pusher {
	p := &pusher{s: s, q: make(chan pushJob, pushQueue), done: make(chan struct{}), last: map[string]time.Time{}}
	p.client = &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, Control: pushDialControl}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for i := 0; i < pushWorkers; i++ {
		p.wg.Add(1)
		go p.work()
	}
	return p
}

// deviceUsersTTL: how long a device registered on another node can stay unnoticed.
const deviceUsersTTL = 10 * time.Second

func (p *pusher) forgetUsers() {
	p.usersMu.Lock()
	p.users = nil
	p.usersMu.Unlock()
}

// anyHasDevice reports whether one of the users registered a push destination (true when that is unknown).
func (p *pusher) anyHasDevice(users []string) bool {
	p.usersMu.Lock()
	defer p.usersMu.Unlock()
	if p.users == nil || time.Since(p.usersAt) > deviceUsersTTL {
		var ids []string
		if err := p.s.db().NewQuery(`SELECT DISTINCT [[user]] FROM {{_im_push_devices}}`).Column(&ids); err != nil {
			return true
		}
		p.users, p.usersAt = make(map[string]struct{}, len(ids)), time.Now()
		for _, id := range ids {
			p.users[id] = struct{}{}
		}
	}
	if len(p.users) == 0 {
		return false
	}
	for _, u := range users {
		if _, ok := p.users[u]; ok {
			return true
		}
	}
	return false
}

func (p *pusher) stop() {
	select {
	case <-p.done:
	default:
		close(p.done)
	}
	p.wg.Wait()
}

// blockedIP is an address a notification is never sent to (the server's own network), unless PushAllowPrivate.
func blockedIP(ip net.IP) bool {
	if PushAllowPrivate {
		return false
	}
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64 { // 100.64.0.0/10, carrier grade NAT
		return true
	}
	return false
}

// pushDialControl runs after the name was resolved, on the address that is really dialed: a host name that points to
// a private address (or changes its answer between the check and the connection) can not reach the internal network.
func pushDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if blockedIP(net.ParseIP(host)) {
		return errors.New("the address is not allowed for a push notification")
	}
	return nil
}

func (s *Service) pushOn() bool { return PushEnabled && s.push != nil }

// ---- VAPID ------------------------------------------------------------------------------------------------------

// vapid returns the key pair of the server: IM_VAPID_PUBLIC_KEY / IM_VAPID_PRIVATE_KEY, or the pair stored in the
// database (made on first use, so that the subscriptions of the browsers survive a restart).
func (p *pusher) vapid() (pub, priv string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.vapidPub != "" {
		return p.vapidPub, p.vapidKey, nil
	}
	if pub, priv = strings.TrimSpace(os.Getenv("IM_VAPID_PUBLIC_KEY")), strings.TrimSpace(os.Getenv("IM_VAPID_PRIVATE_KEY")); pub != "" && priv != "" {
		p.vapidPub, p.vapidKey = pub, priv
		return pub, priv, nil
	}
	db := p.s.db()
	load := func() bool {
		var rows []struct {
			Key   string `db:"key"`
			Value string `db:"value"`
		}
		_ = db.NewQuery(`SELECT [[key]], [[value]] FROM {{_im_push_config}} WHERE [[key]] IN ('vapidPublic', 'vapidPrivate')`).All(&rows)
		for _, r := range rows {
			if r.Key == "vapidPublic" {
				pub = r.Value
			} else {
				priv = r.Value
			}
		}
		return pub != "" && priv != ""
	}
	if !load() {
		newPriv, newPub, e := webpush.GenerateVAPIDKeys()
		if e != nil {
			return "", "", e
		}
		// another node may have made a pair at the same moment: the first one stays
		for k, v := range map[string]string{"vapidPublic": newPub, "vapidPrivate": newPriv} {
			if _, e := db.NewQuery(`INSERT INTO {{_im_push_config}} ([[key]], [[value]]) VALUES ({:k}, {:v}) ON CONFLICT ([[key]]) DO NOTHING`).Bind(dbx.Params{"k": k, "v": v}).Execute(); e != nil {
				return "", "", e
			}
		}
		if !load() {
			return "", "", errors.New("the VAPID keys could not be stored")
		}
	}
	p.vapidPub, p.vapidKey = pub, priv
	return pub, priv, nil
}

// PushConfig is what a client needs to subscribe.
type PushConfig struct {
	Enabled bool `json:"enabled"`
	// VapidPublicKey is the applicationServerKey of PushManager.subscribe().
	VapidPublicKey string   `json:"vapidPublicKey,omitempty"`
	Preview        bool     `json:"preview"`
	Kinds          []string `json:"kinds"`
}

// PushSettings returns the push configuration for the clients.
func (s *Service) PushSettings() (*PushConfig, error) {
	cfg := &PushConfig{Enabled: s.pushOn(), Preview: PushPreview, Kinds: []string{"webpush", "webhook"}}
	if !cfg.Enabled {
		return cfg, nil
	}
	pub, _, err := s.push.vapid()
	if err != nil {
		return nil, err
	}
	cfg.VapidPublicKey = pub
	return cfg, nil
}

// ---- devices ----------------------------------------------------------------------------------------------------

func shortEndpoint(e string) string {
	u, err := url.Parse(e)
	if err != nil || u.Host == "" {
		return "…"
	}
	tail := u.Path
	if len(tail) > 8 {
		tail = "…" + tail[len(tail)-6:]
	}
	return u.Scheme + "://" + u.Host + tail
}

func (r *pushDeviceRow) device() PushDevice {
	d := PushDevice{Id: r.Id, Kind: r.Kind, Endpoint: shortEndpoint(r.Endpoint), Label: r.Label, Preview: r.Preview, Failures: r.Failures, Created: r.Created}
	if r.Kind == "webhook" {
		d.Format = r.Format
	}
	if r.LastOk != nil {
		d.LastOk = *r.LastOk
	}
	return d
}

func decodeB64URL(v string, n int) bool {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(v, "="))
	return err == nil && len(b) == n
}

// RegisterPushDevice stores (or updates, for the same endpoint) a push destination of the user.
func (s *Service) RegisterPushDevice(user string, in PushDeviceInput) (*PushDevice, error) {
	defer s.push.forgetUsers()
	if !s.pushOn() {
		return nil, newErr(ErrBadRequest, "Offline push is turned off on this server.")
	}
	in.Endpoint = strings.TrimSpace(in.Endpoint)
	u, err := url.Parse(in.Endpoint)
	if err != nil || u.Host == "" || len(in.Endpoint) > 2000 || (u.Scheme != "https" && !(u.Scheme == "http" && PushAllowPrivate)) {
		return nil, newErr(ErrBadRequest, "endpoint must be an https URL (at most 2000 characters).")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && blockedIP(ip) || strings.EqualFold(u.Hostname(), "localhost") && !PushAllowPrivate {
		return nil, newErr(ErrBadRequest, "This address can't be used for push notifications.")
	}
	switch in.Kind {
	case "webpush":
		if !decodeB64URL(in.P256dh, 65) || !decodeB64URL(in.Auth, 16) {
			return nil, newErr(ErrBadRequest, "A webpush device needs the keys p256dh (65 bytes) and auth (16 bytes) of the subscription, base64url.")
		}
		in.Secret, in.Format = "", "json"
	case "webhook":
		in.P256dh, in.Auth = "", ""
		if in.Format == "" {
			in.Format = "json"
		}
		if in.Format != "json" && in.Format != "text" {
			return nil, newErr(ErrBadRequest, "format must be json or text.")
		}
		if len(in.Secret) > 500 {
			return nil, newErr(ErrBadRequest, "secret is too long.")
		}
	default:
		return nil, newErr(ErrBadRequest, "kind must be webpush or webhook.")
	}
	if r := []rune(in.Label); len(r) > 80 {
		in.Label = string(r[:80])
	}
	preview := true
	if in.Preview != nil {
		preview = *in.Preview
	}
	if err := s.limit(user, "push_register", 60, time.Hour); err != nil {
		return nil, err
	}
	var count int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_push_devices}} WHERE [[user]] = {:u} AND [[endpoint]] <> {:e}`).Bind(dbx.Params{"u": user, "e": in.Endpoint}).Row(&count)
	if count >= PushDevicesPerUser {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("You can register at most %d push devices.", PushDevicesPerUser))
	}
	var row pushDeviceRow
	if err := s.db().NewQuery(`INSERT INTO {{_im_push_devices}} ([[user]], [[kind]], [[endpoint]], [[p256dh]], [[auth]], [[secret]], [[format]], [[label]], [[preview]])
		VALUES ({:u}, {:k}, {:e}, {:p}, {:a}, {:s}, {:f}, {:l}, {:v})
		ON CONFLICT ([[user]], [[endpoint]]) DO UPDATE SET [[kind]] = EXCLUDED.[[kind]], [[p256dh]] = EXCLUDED.[[p256dh]], [[auth]] = EXCLUDED.[[auth]], [[secret]] = EXCLUDED.[[secret]],
			[[format]] = EXCLUDED.[[format]], [[label]] = EXCLUDED.[[label]], [[preview]] = EXCLUDED.[[preview]], [[failures]] = 0
		RETURNING ` + pushColumns).Bind(dbx.Params{"u": user, "k": in.Kind, "e": in.Endpoint, "p": in.P256dh, "a": in.Auth, "s": in.Secret, "f": in.Format, "l": in.Label, "v": preview}).One(&row); err != nil {
		return nil, err
	}
	d := row.device()
	return &d, nil
}

// PushDevices lists the push destinations of the user.
func (s *Service) PushDevices(user string) ([]PushDevice, error) {
	var rows []pushDeviceRow
	if err := s.db().NewQuery(`SELECT ` + pushColumns + ` FROM {{_im_push_devices}} WHERE [[user]] = {:u} ORDER BY [[created]]`).Bind(dbx.Params{"u": user}).All(&rows); err != nil {
		return nil, err
	}
	out := make([]PushDevice, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].device())
	}
	return out, nil
}

// RemovePushDevice unregisters a destination of the user.
func (s *Service) RemovePushDevice(user, id string) error {
	res, err := s.db().NewQuery(`DELETE FROM {{_im_push_devices}} WHERE [[id]] = {:i} AND [[user]] = {:u}`).Bind(dbx.Params{"i": id, "u": user}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "Push device not found.")
	}
	return nil
}

// PushTestResult is the outcome of a test notification for one device.
type PushTestResult struct {
	Device string `json:"device"`
	Kind   string `json:"kind"`
	Ok     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// TestPush sends a notification to every push device of the user at once and reports what each push service said.
func (s *Service) TestPush(user string) ([]PushTestResult, error) {
	if !s.pushOn() {
		return nil, newErr(ErrBadRequest, "Offline push is turned off on this server.")
	}
	if err := s.limit(user, "push_test", 10, time.Hour); err != nil {
		return nil, err
	}
	var rows []pushDeviceRow
	if err := s.db().NewQuery(`SELECT ` + pushColumns + ` FROM {{_im_push_devices}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).All(&rows); err != nil {
		return nil, err
	}
	out := []PushTestResult{}
	for i := range rows {
		status, err := s.push.send(&rows[i], PushPayload{Type: "test", Title: "BosBase", Body: "Push notifications work on this device.", Tag: "test"}, false, 60)
		r := PushTestResult{Device: rows[i].Id, Kind: rows[i].Kind, Ok: err == nil, Status: status}
		if err != nil {
			r.Error = err.Error()
		}
		out = append(out, r)
	}
	return out, nil
}

// ---- sending ----------------------------------------------------------------------------------------------------

// send delivers one payload to one device. It returns the HTTP status of the push service.
func (p *pusher) send(d *pushDeviceRow, pl PushPayload, urgent bool, ttl int) (int, error) {
	body, _ := json.Marshal(pl)
	var resp *http.Response
	var err error
	switch d.Kind {
	case "webpush":
		pub, priv, e := p.vapid()
		if e != nil {
			return 0, e
		}
		urg := webpush.UrgencyNormal
		if urgent {
			urg = webpush.UrgencyHigh
		}
		subject := PushSubject
		if subject == "" {
			subject = "mailto:admin@example.com"
		}
		topic := ""
		if pl.Conversation != "" && len(pl.Conversation) <= 32 {
			topic = pl.Conversation // a newer notification of the conversation replaces the one still waiting at the push service
		}
		resp, err = webpush.SendNotification(body, &webpush.Subscription{Endpoint: d.Endpoint, Keys: webpush.Keys{P256dh: d.P256dh, Auth: d.Auth}},
			&webpush.Options{HTTPClient: p.client, Subscriber: subject, VAPIDPublicKey: pub, VAPIDPrivateKey: priv, TTL: ttl, Urgency: urg, Topic: topic})
	default:
		var req *http.Request
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if d.Format == "text" {
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, d.Endpoint, strings.NewReader(pl.Body))
			if err == nil {
				req.Header.Set("Content-Type", "text/plain; charset=utf-8")
				req.Header.Set("Title", headerSafe(pl.Title))
				if urgent {
					req.Header.Set("Priority", "5")
				}
			}
		} else {
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, d.Endpoint, bytes.NewReader(body))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", "BosBase-Push/1")
		req.Header.Set("X-BosBase-Event", pl.Type)
		if d.Secret != "" {
			req.Header.Set("Authorization", "Bearer "+d.Secret)
		}
		resp, err = p.client.Do(req)
	}
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, fmt.Errorf("the push service answered %d", resp.StatusCode)
}

func headerSafe(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, v)
	return url.PathEscape(v) // header values must be ASCII: ntfy decodes a percent-encoded Title
}

// deliver sends and keeps the books of the device: it is forgotten when it is gone or fails for too long.
func (p *pusher) deliver(d *pushDeviceRow, pl PushPayload, urgent bool, ttl int) {
	status, err := p.send(d, pl, urgent, ttl)
	if err != nil && (status == 0 || status >= 500 || status == 429) {
		select { // one more try for a network error or a server error
		case <-p.done:
		case <-time.After(1500 * time.Millisecond):
			status, err = p.send(d, pl, urgent, ttl)
		}
	}
	db := p.s.db()
	switch {
	case err == nil:
		_, _ = db.NewQuery(`UPDATE {{_im_push_devices}} SET [[failures]] = 0, [[lastOk]] = NOW() WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": d.Id}).Execute()
	case status == 404 || status == 410:
		_, _ = db.NewQuery(`DELETE FROM {{_im_push_devices}} WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": d.Id}).Execute()
	default:
		_, _ = db.NewQuery(`UPDATE {{_im_push_devices}} SET [[failures]] = [[failures]] + 1 WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": d.Id}).Execute()
		_, _ = db.NewQuery(`DELETE FROM {{_im_push_devices}} WHERE [[id]] = {:i} AND [[failures]] >= {:n}`).Bind(dbx.Params{"i": d.Id, "n": pushMaxFails}).Execute()
		p.s.Logger().Debug("Push notification failed", "device", d.Id, "kind", d.Kind, "status", status, "error", err)
	}
}

func (p *pusher) enqueue(j pushJob) {
	select {
	case p.q <- j:
	default:
		p.mu.Lock()
		p.dropped++
		p.mu.Unlock()
	}
}

func (p *pusher) work() {
	defer p.wg.Done()
	for {
		select {
		case <-p.done:
			return
		case j := <-p.q:
			func() {
				defer func() { _ = recover() }() // a bad job never kills a worker
				if j.request != nil {
					p.handleRequest(j)
				} else if j.call != nil {
					p.handleCall(j)
				} else {
					p.handleMessage(j)
				}
			}()
		}
	}
}

// coalesce is true when the device has been notified of the conversation a moment ago.
func (p *pusher) coalesce(user, conv, device string) bool {
	key := user + "|" + conv + "|" + device
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.last[key]; ok && now.Sub(t) < PushCoalesce {
		return true
	}
	if len(p.last) > 50000 {
		for k, t := range p.last {
			if now.Sub(t) > PushCoalesce {
				delete(p.last, k)
			}
		}
	}
	p.last[key] = now
	return false
}

func mediaWord(meta json.RawMessage) string {
	var m struct {
		Attachments []struct {
			Type string `json:"type"`
		} `json:"attachments"`
		Sticker any `json:"sticker"`
	}
	_ = json.Unmarshal(meta, &m)
	switch {
	case len(m.Attachments) > 0:
		switch m.Attachments[0].Type {
		case "image":
			return "Photo"
		case "video":
			return "Video"
		case "audio":
			return "Voice message"
		default:
			return "File"
		}
	case m.Sticker != nil:
		return "Sticker"
	}
	return ""
}

func (p *pusher) handleMessage(j pushJob) {
	s, m := p.s, j.msg
	if m == nil || m.Kind != MessageText {
		return
	}
	c, err := s.loadConv(j.conv, false)
	if err != nil {
		return
	}
	// most members of a large channel registered no device: don't join them with the devices for every message
	if !p.anyHasDevice(j.members) {
		return
	}
	// the devices of the members who are not connected, who did not mute the conversation and who can see the message
	var rows []pushDeviceRow
	if err := s.db().NewQuery(`SELECT d.[[id]], d.[[user]], d.[[kind]], d.[[endpoint]], d.[[p256dh]], d.[[auth]], d.[[secret]], d.[[format]], d.[[label]], d.[[preview]], d.[[failures]], NULL AS [[lastOk]], '' AS [[created]], mm.[[notify]]
		FROM {{_im_push_devices}} d JOIN {{_im_members}} mm ON mm.[[user]] = d.[[user]] AND mm.[[conversation]] = {:c}
		WHERE mm.[[muted]] = FALSE AND mm.[[since]] < {:seq} AND d.[[user]] <> {:sender}`).Bind(dbx.Params{"c": j.conv, "seq": m.Seq, "sender": m.Sender}).All(&rows); err != nil {
		return
	}
	if len(rows) == 0 {
		return
	}
	sender := s.UserName(m.Sender)
	text := previewOf(m.Body)
	if w := mediaWord(m.Metadata); w != "" {
		if text == "" {
			text = w
		} else {
			text = w + ": " + text
		}
	}
	title, bodyOf := sender, func(preview bool) string {
		if c.conv.Encrypted {
			return "New encrypted message"
		}
		if !preview || !PushPreview {
			return "New message"
		}
		return text
	}
	direct := c.conv.Kind == KindDirect
	if !direct {
		title = c.conv.Name
	}
	for i := range rows {
		d := &rows[i]
		if s.Hub.Online(d.User) {
			continue
		}
		if !visibleTo(c.conv.Kind, d.Notify, m.To, d.User) {
			continue
		}
		if direct && s.isBlocked(d.User, m.Sender) {
			continue
		}
		if p.coalesce(d.User, j.conv, d.Id) {
			continue
		}
		body := bodyOf(d.Preview)
		if !direct && !c.conv.Channel && body != "New message" && body != "New encrypted message" {
			body = sender + ": " + body
		}
		p.deliver(d, PushPayload{Type: "message", Title: title, Body: body, Conversation: j.conv, Message: m.Id, Seq: m.Seq, Sender: m.Sender, Tag: j.conv}, false, 86400)
	}
}

func (p *pusher) handleCall(j pushJob) {
	s, ci := p.s, j.call
	if len(j.callees) == 0 {
		return
	}
	var rows []pushDeviceRow
	if err := s.db().NewQuery(`SELECT ` + pushColumns + ` FROM {{_im_push_devices}} WHERE [[user]] = ANY({:users}::text[])`).Bind(dbx.Params{"users": pgArray(j.callees)}).All(&rows); err != nil {
		return
	}
	kind := "voice"
	if ci.Media == "video" {
		kind = "video"
	}
	caller := s.UserName(ci.Caller)
	ttl := ci.RingSeconds
	if ttl <= 0 || ttl > 120 {
		ttl = 45
	}
	for i := range rows {
		d := &rows[i]
		if s.Hub.Online(d.User) || d.User == ci.Caller {
			continue
		}
		p.deliver(d, PushPayload{Type: "call", Title: "Incoming " + kind + " call", Body: caller, Conversation: ci.Conversation, Call: ci.Id, Media: ci.Media, Sender: ci.Caller, Urgent: true, Tag: "call-" + ci.Id}, true, ttl)
	}
}

func (p *pusher) handleRequest(j pushJob) {
	s := p.s
	var rows []pushDeviceRow
	if err := s.db().NewQuery(`SELECT ` + pushColumns + ` FROM {{_im_push_devices}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": j.requestTo}).All(&rows); err != nil {
		return
	}
	for i := range rows {
		d := &rows[i]
		if s.Hub.Online(d.User) {
			continue
		}
		body := "Someone wants to chat with you"
		if d.Preview {
			body = j.request.Name + " wants to chat with you"
		}
		p.deliver(d, PushPayload{Type: "request", Title: "New chat request", Body: body, Sender: j.request.User, Tag: "request-" + j.request.Id}, false, 86400)
	}
}

// pgArray formats a list of ids as a PostgreSQL array literal.
func pgArray(ids []string) string {
	q := make([]string, len(ids))
	for i, v := range ids {
		q[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
	}
	return "{" + strings.Join(q, ",") + "}"
}

// ---- hooks ------------------------------------------------------------------------------------------------------

// pushMessage is called after a message is stored and published: the members that are not connected are notified.
func (s *Service) pushMessage(conv string, m *Message, members []string) {
	if s.pushOn() {
		s.push.enqueue(pushJob{conv: conv, msg: m, members: members})
	}
}

// pushRequest notifies the recipient of a chat request when no client is connected.
func (s *Service) pushRequest(r *ChatRequest, to string) {
	if s.pushOn() {
		s.push.enqueue(pushJob{request: r, requestTo: to})
	}
}

// pushCall is called when users are rung: the ones that are not connected are notified (a call is urgent).
func (s *Service) pushCall(ci *CallInfo, users []string) {
	if s.pushOn() && len(users) > 0 {
		s.push.enqueue(pushJob{call: ci, callees: users})
	}
}
