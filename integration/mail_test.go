package integration

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bosbase/bosbase-enterprise/mailsvc"
	"github.com/bosbase/bosbase-enterprise/tests"
	"github.com/bosbase/bosbase-enterprise/tools/mailer"
	"github.com/emersion/go-msgauth/dkim"
	"github.com/emersion/go-smtp"
)

// ---------------------------------------------------------------------------------------------------------
// fake internet: a remote SMTP server, fake DNS records and a fake SPF result
// ---------------------------------------------------------------------------------------------------------

type remoteMessage struct {
	From string
	To   []string
	Raw  []byte
	TLS  bool
}

// remoteMX is a fake mail server of another organization.
type remoteMX struct {
	ln       net.Listener
	mu       sync.Mutex
	messages []remoteMessage
	// reject returns an SMTP error for a recipient.
	reject func(rcpt string) *smtp.SMTPError
}

func selfSignedTLS(t testing.TB) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mx.remote.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"mx.remote.test"}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

type remoteBackend struct{ mx *remoteMX }

func (b *remoteBackend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	_, tlsOn := c.TLSConnectionState()
	return &remoteSession{mx: b.mx, tls: tlsOn}, nil
}

type remoteSession struct {
	mx   *remoteMX
	tls  bool
	from string
	to   []string
}

func (s *remoteSession) Reset()        { s.from, s.to = "", nil }
func (s *remoteSession) Logout() error { return nil }
func (s *remoteSession) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	return nil
}
func (s *remoteSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.mx.reject != nil {
		if err := s.mx.reject(to); err != nil {
			return err
		}
	}
	s.to = append(s.to, to)
	return nil
}
func (s *remoteSession) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.mx.mu.Lock()
	s.mx.messages = append(s.mx.messages, remoteMessage{From: s.from, To: s.to, Raw: raw, TLS: s.tls})
	s.mx.mu.Unlock()
	return nil
}

func newRemoteMX(t testing.TB, withTLS bool) *remoteMX {
	t.Helper()
	mx := &remoteMX{}
	srv := smtp.NewServer(&remoteBackend{mx: mx})
	srv.Domain = "mx.remote.test"
	srv.AllowInsecureAuth = true
	if withTLS {
		srv.TLSConfig = selfSignedTLS(t)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mx.ln = ln
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return mx
}

func (mx *remoteMX) received() []remoteMessage {
	mx.mu.Lock()
	defer mx.mu.Unlock()
	return append([]remoteMessage(nil), mx.messages...)
}

// fakeInternet is the DNS and the network seen by the mail service.
type fakeInternet struct {
	mu  sync.Mutex
	txt map[string][]string
	mx  map[string][]string
	// hosts maps a mail host name to the address of a fake server
	hosts map[string]string
	spf   string
}

func newFakeInternet() *fakeInternet {
	return &fakeInternet{txt: map[string][]string{}, mx: map[string][]string{}, hosts: map[string]string{}, spf: "pass"}
}

func (f *fakeInternet) network() *mailsvc.Network {
	return &mailsvc.Network{
		LookupMX: func(ctx context.Context, domain string) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if v, ok := f.mx[domain]; ok {
				return v, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: domain, IsNotFound: true}
		},
		LookupTXT: func(name string) ([]string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if v, ok := f.txt[name]; ok {
				return v, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
		Dial: func(ctx context.Context, host string) (net.Conn, error) {
			f.mu.Lock()
			addr, ok := f.hosts[host]
			f.mu.Unlock()
			if !ok {
				return nil, fmt.Errorf("connection to %s refused", host)
			}
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
		},
		CheckSPF: func(ctx context.Context, ip net.IP, helo, sender string) string {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.spf
		},
	}
}

func (f *fakeInternet) setTXT(name string, v ...string) {
	f.mu.Lock()
	f.txt[name] = v
	f.mu.Unlock()
}

func (f *fakeInternet) setSPF(v string) {
	f.mu.Lock()
	f.spf = v
	f.mu.Unlock()
}

// ---------------------------------------------------------------------------------------------------------

type mailEnv struct {
	*testEnv
	svc   *mailsvc.Service
	net   *fakeInternet
	alice *testUser
	bob   *testUser
}

func newMailEnv(t *testing.T, cfg mailsvc.Config) *mailEnv {
	t.Helper()
	inet := newFakeInternet()
	cfg.Network = inet.network()
	cfg.Addr = "127.0.0.1:0"
	cfg.AllowUsers = true
	cfg.Hostname = "mail.example.test"
	cfg.Dir = t.TempDir()
	// like in production, the service is registered before the server starts (it starts with OnServe)
	env := newEnv(t, envOptions{setup: func(app *tests.TestApp) { mailsvc.Register(app, cfg) }})
	// the OnServe hooks were triggered by newEnv: wait for the service
	deadline := time.Now().Add(5 * time.Second)
	var svc *mailsvc.Service
	for {
		if svc = mailsvc.Current(); svc != nil && svc.Config().Dir == cfg.Dir && svc.ListenAddr() != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the mail service didn't start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	m := &mailEnv{testEnv: env, svc: svc, net: inet, alice: env.newUser("alice"), bob: env.newUser("bob")}
	return m
}

func (m *mailEnv) addDomain(domain string) {
	m.t.Helper()
	res := m.do(http.MethodPost, "/api/mail/domains", m.Super.Token, map[string]any{"domain": domain})
	expectStatus(m.t, res, http.StatusOK)
	d, err := m.svc.Store.FindDomain(domain)
	if err != nil {
		m.t.Fatal(err)
	}
	// publish the DKIM key of the domain in the fake DNS
	m.net.setTXT(d.Selector+"._domainkey."+domain, mailsvc.DKIMRecord(d))
}

func (m *mailEnv) addAddress(u *testUser, address string) *response {
	m.t.Helper()
	return m.do(http.MethodPost, "/api/mail/addresses", u.Token, map[string]any{"address": address, "name": strings.Split(address, "@")[0]})
}

func (m *mailEnv) messages(u *testUser, query string) []map[string]any {
	m.t.Helper()
	res := m.do(http.MethodGet, "/api/mail/messages?"+strings.ReplaceAll(query, " ", "%20"), u.Token, nil)
	expectStatus(m.t, res, http.StatusOK)
	var out []map[string]any
	for _, it := range res.list("items") {
		out = append(out, asMap(it))
	}
	return out
}

func eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// smtpSend delivers a message to the inbound server like another mail server would.
func (m *mailEnv) smtpSend(from string, rcpts []string, raw string) error {
	c, err := smtp.Dial(m.svc.ListenAddr())
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("sender.remote.test"); err != nil {
		return err
	}
	return c.SendMail(from, rcpts, strings.NewReader(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\n", "\r\n")))
}

func TestMail(t *testing.T) {
	m := newMailEnv(t, mailsvc.Config{SendPerHour: 1000})
	remote := newRemoteMX(t, true)
	m.net.hosts["mx.remote.test"] = remote.ln.Addr().String()
	m.net.mx["remote.test"] = []string{"mx.remote.test"}

	t.Run("only superusers manage the domains, the DNS records are provided", func(t *testing.T) {
		expectStatus(t, m.do(http.MethodPost, "/api/mail/domains", m.alice.Token, map[string]any{"domain": "example.test"}), http.StatusForbidden)
		expectStatus(t, m.do(http.MethodPost, "/api/mail/domains", "", map[string]any{"domain": "example.test"}), http.StatusUnauthorized)
		expectStatus(t, m.do(http.MethodPost, "/api/mail/domains", m.Super.Token, map[string]any{"domain": "not a domain"}), http.StatusBadRequest)

		res := m.do(http.MethodPost, "/api/mail/domains", m.Super.Token, map[string]any{"domain": "Example.Test"})
		expectStatus(t, res, http.StatusOK)
		raw := string(res.Raw)
		expect(t, strings.Contains(raw, "v=spf1"), "SPF record: %s", raw)
		expect(t, strings.Contains(raw, "v=DKIM1"), "DKIM record: %s", raw)
		expect(t, strings.Contains(raw, "_dmarc.example.test"), "DMARC record: %s", raw)
		expect(t, strings.Contains(raw, "mail.example.test"), "MX record: %s", raw)
		expect(t, !strings.Contains(raw, "PRIVATE"), "the private key must never be returned: %s", raw)
		expectStatus(t, m.do(http.MethodPost, "/api/mail/domains", m.Super.Token, map[string]any{"domain": "example.test"}), http.StatusBadRequest)
		d, err := m.svc.Store.FindDomain("example.test")
		if err != nil {
			t.Fatal(err)
		}
		m.net.setTXT(d.Selector+"._domainkey.example.test", mailsvc.DKIMRecord(d))

		list := m.do(http.MethodGet, "/api/mail/domains", m.alice.Token, nil)
		expectStatus(t, list, http.StatusOK)
		expect(t, !strings.Contains(string(list.Raw), "dkimPrivate"), "no private key in the list: %s", list)

		st := m.do(http.MethodGet, "/api/mail/status", m.alice.Token, nil)
		expectStatus(t, st, http.StatusOK)
		expectEqual(t, st.Body["enabled"], any(true), "enabled")
		expectEqual(t, st.Body["receiving"], any(true), "receiving")
	})

	m.addDomain("strict.test")
	m.addDomain("lenient.test")
	m.net.setTXT("_dmarc.strict.test", "v=DMARC1; p=reject")
	m.net.setTXT("_dmarc.lenient.test", "v=DMARC1; p=quarantine")

	t.Run("users create their own addresses", func(t *testing.T) {
		expectStatus(t, m.addAddress(m.alice, "alice@example.test"), http.StatusOK)
		expectStatus(t, m.addAddress(m.bob, "bob@example.test"), http.StatusOK)
		// taken, unknown domain, malformed
		expectStatus(t, m.addAddress(m.bob, "alice@example.test"), http.StatusBadRequest)
		expectStatus(t, m.addAddress(m.bob, "bob@unknown.test"), http.StatusBadRequest)
		expectStatus(t, m.addAddress(m.bob, "no-at-sign"), http.StatusBadRequest)
		expectStatus(t, m.do(http.MethodPost, "/api/mail/addresses", "", map[string]any{"address": "x@example.test"}), http.StatusUnauthorized)
		// a user can't create an address for somebody else
		expectStatus(t, m.do(http.MethodPost, "/api/mail/addresses", m.bob.Token, map[string]any{"address": "carol@example.test", "owner": m.alice.Id}), http.StatusForbidden)

		a := m.do(http.MethodGet, "/api/mail/addresses", m.alice.Token, nil)
		expectEqual(t, len(a.list("items")), 1, "addresses of alice")
		expect(t, !strings.Contains(string(a.Raw), "bob@example.test"), "alice must not see the addresses of bob: %s", a)
	})

	var aliceToBob map[string]any

	t.Run("local delivery lands only in the mailbox of the recipient", func(t *testing.T) {
		res := m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"bob@example.test"}, "subject": "Hello Bob", "text": "secret plan",
		})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, len(res.list("delivered")), 1, "delivered")

		inbox := m.messages(m.bob, "folder=inbox")
		expectEqual(t, len(inbox), 1, "bob inbox")
		aliceToBob = inbox[0]
		expectEqual(t, aliceToBob["subject"], any("Hello Bob"), "subject")
		expectEqual(t, aliceToBob["from"], any("alice@example.test"), "from")
		expectEqual(t, aliceToBob["read"], any(false), "unread")
		expectEqual(t, aliceToBob["owner"], any(m.bob.Id), "owner")

		sent := m.messages(m.alice, "folder=sent")
		expectEqual(t, len(sent), 1, "alice sent")
		expectEqual(t, len(m.messages(m.alice, "folder=inbox")), 0, "alice inbox must be empty")
		expectEqual(t, len(m.messages(m.bob, "folder=sent")), 0, "bob sent must be empty")
		// every user only sees the own mailbox, even when asking for everything
		for _, u := range []*testUser{m.alice, m.bob} {
			for _, q := range []string{"", "all=true", "search=secret"} {
				for _, msg := range m.messages(u, q) {
					expectEqual(t, msg["owner"], any(u.Id), "owner of a listed message")
				}
			}
		}
		expectEqual(t, len(m.messages(m.alice, "search=secret")), 1, "search finds the own message only")
	})

	t.Run("a user can't read, change, delete or send as another user", func(t *testing.T) {
		id := fmt.Sprint(aliceToBob["id"])
		carol := m.newUser("carol")
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/mail/messages/" + id},
			{http.MethodGet, "/api/mail/messages/" + id + "/raw"},
			{http.MethodGet, "/api/mail/messages/" + id + "/attachments/0"},
			{http.MethodPatch, "/api/mail/messages/" + id},
			{http.MethodDelete, "/api/mail/messages/" + id + "?permanent=true"},
		} {
			// the message of bob is invisible to the user carol, who has no mailbox at all
			res := m.do(tc.method, tc.path, carol.Token, map[string]any{"read": true})
			expectStatus(t, res, http.StatusNotFound)
		}
		sent := m.messages(m.alice, "folder=sent")[0]
		expectStatus(t, m.do(http.MethodGet, "/api/mail/messages/"+fmt.Sprint(sent["id"]), m.bob.Token, nil), http.StatusNotFound)
		expectStatus(t, m.do(http.MethodDelete, "/api/mail/messages/"+fmt.Sprint(sent["id"]), m.bob.Token, nil), http.StatusNotFound)
		expectEqual(t, len(m.messages(m.alice, "folder=sent")), 1, "the message of alice must be intact")

		// sending as the address of another user
		res := m.do(http.MethodPost, "/api/mail/send", m.bob.Token, map[string]any{"from": "alice@example.test", "to": []string{"bob@example.test"}, "subject": "forged", "text": "x"})
		expectStatus(t, res, http.StatusBadRequest)
		// deleting the address of another user
		a := m.do(http.MethodGet, "/api/mail/addresses", m.alice.Token, nil)
		aid := fmt.Sprint(asMap(a.list("items")[0])["id"])
		expectStatus(t, m.do(http.MethodDelete, "/api/mail/addresses/"+aid, m.bob.Token, nil), http.StatusNotFound)
		// a superuser sees everything with all=true
		expect(t, len(m.messages(m.Super, "all=true")) >= 2, "the superuser sees all the messages")
	})

	t.Run("flags, trash and deletion", func(t *testing.T) {
		id := fmt.Sprint(aliceToBob["id"])
		view := m.do(http.MethodGet, "/api/mail/messages/"+id, m.bob.Token, nil)
		expectStatus(t, view, http.StatusOK)
		expectEqual(t, view.str("text"), "secret plan", "text")
		expectEqual(t, m.messages(m.bob, "unread=true") == nil, true, "reading marks the message as read")

		res := m.do(http.MethodPatch, "/api/mail/messages/"+id, m.bob.Token, map[string]any{"starred": true})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, res.Body["starred"], any(true), "starred")
		expectStatus(t, m.do(http.MethodPatch, "/api/mail/messages/"+id, m.bob.Token, map[string]any{"folder": "nowhere"}), http.StatusBadRequest)

		expectStatus(t, m.do(http.MethodDelete, "/api/mail/messages/"+id, m.bob.Token, nil), http.StatusOK)
		expectEqual(t, len(m.messages(m.bob, "folder=inbox")), 0, "moved out of the inbox")
		expectEqual(t, len(m.messages(m.bob, "folder=trash")), 1, "in the trash")
		// the sent copy of alice is not affected by the deletion of bob
		expectEqual(t, len(m.messages(m.alice, "folder=sent")), 1, "alice keeps her copy")
		d := m.do(http.MethodDelete, "/api/mail/messages/"+id, m.bob.Token, nil)
		expectStatus(t, d, http.StatusOK)
		expectEqual(t, d.Body["deleted"], any(true), "deleted")
		expectEqual(t, len(m.messages(m.bob, "folder=trash")), 0, "gone")
		// the raw message is still available to alice (shared file with a reference count)
		sent := m.messages(m.alice, "folder=sent")[0]
		raw := m.do(http.MethodGet, "/api/mail/messages/"+fmt.Sprint(sent["id"])+"/raw", m.alice.Token, nil)
		expectStatus(t, raw, http.StatusOK)
		expect(t, strings.Contains(string(raw.Raw), "Subject: Hello Bob"), "raw message: %s", raw)
	})

	t.Run("outgoing mail is DKIM signed, queued and delivered with STARTTLS", func(t *testing.T) {
		before := len(remote.received())
		res := m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"carol@remote.test"}, "cc": []string{"dave@remote.test"}, "bcc": []string{"hidden@remote.test"},
			"subject": "Hello remote", "text": "plain", "html": "<p>html</p>",
		})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, len(res.list("queued")), 3, "queued")

		eventually(t, "the remote server to receive the three deliveries", func() bool { return len(remote.received())-before >= 3 })
		msgs := remote.received()[before:]
		for _, rm := range msgs {
			expect(t, rm.TLS, "the delivery must use STARTTLS")
			expectEqual(t, rm.From, "alice@example.test", "envelope sender")
			expect(t, !strings.Contains(string(rm.Raw), "hidden@remote.test"), "the Bcc recipient must not appear in the headers")
		}
		// the signature is valid for the published DKIM key
		verifications, err := dkim.VerifyWithOptions(bytes.NewReader(msgs[0].Raw), &dkim.VerifyOptions{LookupTXT: m.net.network().LookupTXT})
		if err != nil || len(verifications) == 0 {
			t.Fatalf("verification failed: %v %v", verifications, err)
		}
		for _, v := range verifications {
			expect(t, v.Err == nil, "DKIM signature error: %v", v.Err)
			expectEqual(t, v.Domain, "example.test", "DKIM domain")
		}

		eventually(t, "the queue items to be marked as sent", func() bool {
			q := m.do(http.MethodGet, "/api/mail/queue", m.alice.Token, nil)
			items := q.list("items")
			if len(items) != 3 {
				return false
			}
			for _, it := range items {
				if asMap(it)["status"] != "sent" {
					return false
				}
			}
			return true
		})
		// the queue of the other users is not visible
		expectEqual(t, len(m.do(http.MethodGet, "/api/mail/queue", m.bob.Token, nil).list("items")), 0, "queue of bob")
	})

	t.Run("a permanent failure produces a bounce message in the mailbox of the sender", func(t *testing.T) {
		remote.reject = func(rcpt string) *smtp.SMTPError {
			if strings.HasPrefix(rcpt, "nobody@") {
				return &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such user"}
			}
			return nil
		}
		defer func() { remote.reject = nil }()
		expectStatus(t, m.do(http.MethodPost, "/api/mail/send", m.bob.Token, map[string]any{
			"from": "bob@example.test", "to": []string{"nobody@remote.test"}, "subject": "To nobody", "text": "x",
		}), http.StatusOK)
		eventually(t, "the bounce", func() bool {
			for _, msg := range m.messages(m.bob, "folder=inbox") {
				if strings.Contains(fmt.Sprint(msg["subject"]), "nobody@remote.test") {
					return true
				}
			}
			return false
		})
		// the bounce is private to the sender
		for _, msg := range m.messages(m.alice, "") {
			expect(t, !strings.Contains(fmt.Sprint(msg["subject"]), "nobody@remote.test"), "the bounce must not reach another user")
		}
	})

	t.Run("a temporary failure keeps the message in the queue", func(t *testing.T) {
		m.net.mx["down.test"] = []string{"mx.down.test"} // no server behind this host
		expectStatus(t, m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"x@down.test"}, "subject": "retry", "text": "x",
		}), http.StatusOK)
		eventually(t, "the first attempt", func() bool {
			for _, it := range m.do(http.MethodGet, "/api/mail/queue", m.alice.Token, nil).list("items") {
				q := asMap(it)
				if q["recipient"] == "x@down.test" && asInt(q["attempts"]) >= 1 && q["lastError"] != "" && q["status"] == "queued" {
					return true
				}
			}
			return false
		})
	})

	t.Run("an unknown local address is bounced", func(t *testing.T) {
		res := m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"ghost@example.test"}, "subject": "ghost", "text": "x",
		})
		expectStatus(t, res, http.StatusOK)
		expectEqual(t, len(res.list("failed")), 1, "failed")
	})

	t.Run("incoming mail from the internet", func(t *testing.T) {
		raw := "From: Stranger <stranger@remote.test>\nTo: alice@example.test\nSubject: Greetings\nMessage-ID: <abc@remote.test>\nDate: Mon, 02 Jan 2026 15:04:05 +0000\n\nHello Alice\n"
		expect(t, m.smtpSend("stranger@remote.test", []string{"alice@example.test"}, raw) == nil, "delivery must succeed")
		var got map[string]any
		eventually(t, "the incoming message", func() bool {
			for _, msg := range m.messages(m.alice, "folder=inbox") {
				if msg["subject"] == "Greetings" {
					got = msg
					return true
				}
			}
			return false
		})
		expectEqual(t, got["spf"], any("pass"), "spf result")
		expectEqual(t, got["fromName"], any("Stranger"), "from name")
		expectEqual(t, len(m.messages(m.bob, "search=Greetings")), 0, "bob must not receive the message of alice")

		// one message to two users: each one gets an own copy
		raw2 := strings.ReplaceAll(raw, "Greetings", "Both")
		expect(t, m.smtpSend("stranger@remote.test", []string{"alice@example.test", "bob@example.test"}, raw2) == nil, "delivery must succeed")
		eventually(t, "both copies", func() bool {
			return len(m.messages(m.alice, "search=Both")) == 1 && len(m.messages(m.bob, "search=Both")) == 1
		})
		// the copies are independent
		a := m.messages(m.alice, "search=Both")[0]
		expectStatus(t, m.do(http.MethodDelete, "/api/mail/messages/"+fmt.Sprint(a["id"])+"?permanent=true", m.alice.Token, nil), http.StatusOK)
		b := m.messages(m.bob, "search=Both")[0]
		expectStatus(t, m.do(http.MethodGet, "/api/mail/messages/"+fmt.Sprint(b["id"])+"/raw", m.bob.Token, nil), http.StatusOK)
	})

	t.Run("the server is not an open relay and rejects unknown users", func(t *testing.T) {
		raw := "From: a@remote.test\nTo: x@gmail.test\nSubject: relay\n\nx\n"
		err := m.smtpSend("a@remote.test", []string{"x@gmail.test"}, raw)
		expect(t, err != nil && strings.Contains(err.Error(), "550"), "relay must be denied: %v", err)
		err = m.smtpSend("a@remote.test", []string{"missing@example.test"}, raw)
		expect(t, err != nil && strings.Contains(err.Error(), "550"), "unknown user must be rejected: %v", err)
		// a disabled domain is not served
		expectStatus(t, m.do(http.MethodPatch, "/api/mail/domains/lenient.test", m.Super.Token, map[string]any{"enabled": false}), http.StatusNoContent)
		err = m.smtpSend("a@remote.test", []string{"x@lenient.test"}, raw)
		expect(t, err != nil, "a disabled domain must not accept mail")
		expectStatus(t, m.do(http.MethodPatch, "/api/mail/domains/lenient.test", m.Super.Token, map[string]any{"enabled": true}), http.StatusNoContent)
	})

	t.Run("DMARC policy of the sender domain is enforced", func(t *testing.T) {
		expectStatus(t, m.addAddress(m.alice, "alice@strict.test"), http.StatusOK)
		expectStatus(t, m.addAddress(m.alice, "alice@lenient.test"), http.StatusOK)
		m.net.setSPF("fail")
		defer m.net.setSPF("pass")

		// the policy of the sender domain (not ours) matters: use domains of the "remote" world
		m.net.setTXT("_dmarc.spoof-reject.test", "v=DMARC1; p=reject")
		m.net.setTXT("_dmarc.spoof-quarantine.test", "v=DMARC1; p=quarantine")
		raw := func(domain string) string {
			return fmt.Sprintf("From: ceo@%s\nTo: alice@example.test\nSubject: pay now %s\nMessage-ID: <1@%s>\n\nplease\n", domain, domain, domain)
		}
		err := m.smtpSend("ceo@spoof-reject.test", []string{"alice@example.test"}, raw("spoof-reject.test"))
		expect(t, err != nil && strings.Contains(err.Error(), "550"), "p=reject must be refused: %v", err)
		expectEqual(t, len(m.messages(m.alice, "search=spoof-reject")), 0, "rejected message must not be stored")

		expect(t, m.smtpSend("ceo@spoof-quarantine.test", []string{"alice@example.test"}, raw("spoof-quarantine.test")) == nil, "quarantine is accepted")
		spam := m.messages(m.alice, "folder=spam&search=spoof-quarantine")
		expectEqual(t, len(spam), 1, "the message must be in the spam folder")
		expectEqual(t, len(m.messages(m.alice, "folder=inbox&search=spoof-quarantine")), 0, "and not in the inbox")

		// without policy the message is accepted in the inbox even if SPF fails
		expect(t, m.smtpSend("x@nopolicy.test", []string{"alice@example.test"}, "From: x@nopolicy.test\nTo: alice@example.test\nSubject: nopolicy\n\nhi\n") == nil, "accepted")
		expectEqual(t, len(m.messages(m.alice, "folder=inbox&search=nopolicy")), 1, "message without DMARC policy")
	})

	t.Run("DKIM aligned mail passes DMARC even when SPF fails", func(t *testing.T) {
		// a second instance of the service signs a message that the first one receives through the network
		m.net.setSPF("fail")
		defer m.net.setSPF("pass")
		// alice sends from a local domain to a remote server, then the remote server relays the signed mail back
		before := len(remote.received())
		expectStatus(t, m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@strict.test", "to": []string{"loop@remote.test"}, "subject": "signed", "text": "dkim",
		}), http.StatusOK)
		eventually(t, "delivery", func() bool { return len(remote.received()) > before })
		signed := remote.received()[len(remote.received())-1].Raw
		// the same mail arrives from the internet (SPF fails because of forwarding) for bob
		m.net.setTXT("_dmarc.strict.test", "v=DMARC1; p=reject")
		raw := strings.ReplaceAll(string(signed), "loop@remote.test", "bob@example.test")
		_ = raw // the To header is signed: use the original headers and only change the envelope
		err := m.smtpSend("alice@strict.test", []string{"bob@example.test"}, string(signed))
		expect(t, err == nil, "a DKIM aligned message must pass a p=reject policy: %v", err)
		got := m.messages(m.bob, "search=signed")
		expectEqual(t, len(got), 1, "message of bob")
		expectEqual(t, got[0]["dkim"], any("pass"), "dkim result")
		expectEqual(t, got[0]["dmarc"], any("pass"), "dmarc result")
	})

	t.Run("attachments", func(t *testing.T) {
		data := []byte("PNG\x00\x01\x02binary\xff")
		res := m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"bob@example.test"}, "subject": "with file", "text": "see attachment",
			"attachments": []map[string]any{{"filename": "data.bin", "contentType": "application/octet-stream", "contentBase64": base64.StdEncoding.EncodeToString(data)}},
		})
		expectStatus(t, res, http.StatusOK)
		msg := m.messages(m.bob, "search=with file")
		expectEqual(t, len(msg), 1, "message")
		id := fmt.Sprint(msg[0]["id"])
		view := m.do(http.MethodGet, "/api/mail/messages/"+id, m.bob.Token, nil)
		atts := view.list("attachments")
		expectEqual(t, len(atts), 1, "attachments")
		expectEqual(t, asMap(atts[0])["filename"], any("data.bin"), "attachment name")
		dl := m.do(http.MethodGet, "/api/mail/messages/"+id+"/attachments/0", m.bob.Token, nil)
		expectStatus(t, dl, http.StatusOK)
		expect(t, bytes.Equal(dl.Raw, data), "attachment content must be identical")
		expectStatus(t, m.do(http.MethodGet, "/api/mail/messages/"+id+"/attachments/5", m.bob.Token, nil), http.StatusNotFound)

		bad := m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{
			"from": "alice@example.test", "to": []string{"bob@example.test"}, "subject": "x", "text": "x",
			"attachments": []map[string]any{{"filename": "a", "contentBase64": "***"}},
		})
		expectStatus(t, bad, http.StatusBadRequest)
	})

	t.Run("sending validation and limits", func(t *testing.T) {
		send := func(body map[string]any) *response {
			return m.do(http.MethodPost, "/api/mail/send", m.bob.Token, body)
		}
		expectStatus(t, send(map[string]any{"from": "bob@example.test", "subject": "x", "text": "x"}), http.StatusBadRequest)
		expectStatus(t, send(map[string]any{"from": "bob@example.test", "to": []string{"bad address"}, "subject": "x", "text": "x"}), http.StatusBadRequest)
		many := []string{}
		for i := 0; i < 51; i++ {
			many = append(many, fmt.Sprintf("u%d@remote.test", i))
		}
		expectStatus(t, send(map[string]any{"from": "bob@example.test", "to": many, "subject": "x", "text": "x"}), http.StatusBadRequest)
		expectStatus(t, send(map[string]any{"from": "bob@example.test", "to": []string{"alice@example.test"}}), http.StatusBadRequest)
		big := strings.Repeat("A", 26<<20)
		expectStatus(t, send(map[string]any{"from": "bob@example.test", "to": []string{"alice@example.test"}, "subject": "big", "text": big}), http.StatusBadRequest)

	})

	t.Run("MCP tools use the same isolation", func(t *testing.T) {
		out, isErr, text := m.mcp(m.bob.Token, "mail_messages", map[string]any{"action": "list", "folder": "inbox", "perPage": 50})
		expect(t, !isErr, "list: %s", text)
		for _, it := range out["items"].([]any) {
			expectEqual(t, asMap(it)["owner"], any(m.bob.Id), "owner")
		}
		out, isErr, text = m.mcp(m.alice.Token, "mail_send", map[string]any{"from": "alice@example.test", "to": []string{"bob@example.test"}, "subject": "via mcp", "text": "ai"})
		expect(t, !isErr, "send: %s", text)
		expectEqual(t, len(out["delivered"].([]any)), 1, "delivered")
		got := m.messages(m.bob, "search=via mcp")
		expectEqual(t, len(got), 1, "bob received it")
		id := fmt.Sprint(got[0]["id"])
		_, isErr, _ = m.mcp(m.alice.Token, "mail_messages", map[string]any{"action": "get", "id": id})
		expect(t, isErr, "alice must not read the mailbox of bob through MCP")
		_, isErr, _ = m.mcp(m.alice.Token, "mail_messages", map[string]any{"action": "delete", "id": id, "permanent": true})
		expect(t, isErr, "alice must not delete the mail of bob through MCP")
		got2, isErr, text := m.mcp(m.bob.Token, "mail_messages", map[string]any{"action": "get", "id": id})
		expect(t, !isErr, "bob reads: %s", text)
		expectEqual(t, got2["text"], any("ai"), "text")
		_, isErr, _ = m.mcp(m.alice.Token, "mail_domain", map[string]any{"action": "create", "domain": "evil.test"})
		expect(t, isErr, "a user must not create domains through MCP")
		out, isErr, text = m.mcp(m.alice.Token, "mail_domain", map[string]any{"action": "dns", "domain": "example.test"})
		expect(t, !isErr, "dns: %s", text)
		expect(t, len(out["records"].([]any)) >= 4, "dns records")
		out, isErr, text = m.mcp(m.alice.Token, "mail_address", map[string]any{"action": "list"})
		expect(t, !isErr, "addresses: %s", text)
		for _, it := range out["items"].([]any) {
			expectEqual(t, asMap(it)["owner"], any(m.alice.Id), "address owner")
		}
	})

	t.Run("the system e-mails use the built-in mail service unless SMTP is enabled", func(t *testing.T) {
		before := len(remote.received())
		client := m.svc.Mailer()
		err := client.Send(&mailer.Message{
			From: mailAddr("noreply@example.test"), To: []mailAddrT{mailAddr("someone@remote.test")}, Subject: "Reset your password", HTML: "<p>click</p>",
		})
		expect(t, err == nil, "the system e-mail must be sent: %v", err)
		eventually(t, "the system e-mail", func() bool {
			if len(remote.received()) > before {
				return true
			}
			q, _ := m.svc.Store.QueueItems("", true, 50)
			for _, it := range q {
				t.Logf("queue: %s %s attempts=%d err=%s", it.Recipient, it.Status, it.Attempts, it.LastError)
			}
			return false
		})
		last := remote.received()[len(remote.received())-1]
		expect(t, strings.Contains(string(last.Raw), "DKIM-Signature"), "the system e-mail must be signed")
		expect(t, strings.Contains(string(last.Raw), "Reset your password"), "subject")

		// local recipient of a system e-mail lands in the mailbox of that user
		expect(t, client.Send(&mailer.Message{From: mailAddr("noreply@example.test"), To: []mailAddrT{mailAddr("bob@example.test")}, Subject: "Welcome system", Text: "hi"}) == nil, "local system e-mail")
		expectEqual(t, len(m.messages(m.bob, "search=Welcome system")), 1, "system e-mail in the mailbox")

		// the third party SMTP settings win when they are enabled
		m.app.Settings().SMTP.Enabled = true
		m.app.Settings().SMTP.Host = "smtp.third-party.test"
		_, builtin := m.app.NewMailClient().(*mailsvc.Mailer)
		expect(t, !builtin, "the enabled SMTP settings must be used")
		m.app.Settings().SMTP.Enabled = false
		_, builtin = m.app.NewMailClient().(*mailsvc.Mailer)
		expect(t, builtin, "the built-in mailer is the default")
	})

	t.Run("deleting a user removes the mailbox", func(t *testing.T) {
		carol := m.newUser("carol2")
		expectStatus(t, m.addAddress(carol, "carol2@example.test"), http.StatusOK)
		expectStatus(t, m.do(http.MethodPost, "/api/mail/send", m.alice.Token, map[string]any{"from": "alice@example.test", "to": []string{"carol2@example.test"}, "subject": "for carol", "text": "x"}), http.StatusOK)
		expectEqual(t, len(m.messages(carol, "")), 1, "message of carol")
		rec, err := m.app.FindRecordById("users", carol.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.app.Delete(rec); err != nil {
			t.Fatal(err)
		}
		list, _, err := m.svc.Store.ListMessages(mailsvc.ListFilter{Owner: carol.Id, Limit: 10})
		if err != nil || len(list) != 0 {
			t.Fatalf("the messages of a deleted user must be removed: %v %v", list, err)
		}
		addrs, _ := m.svc.Store.Addresses(carol.Id, false)
		expectEqual(t, len(addrs), 0, "addresses of the deleted user")
		// the address can be taken again by another user
		expectStatus(t, m.addAddress(m.bob, "carol2@example.test"), http.StatusOK)
	})
}

type mailAddrT = mail.Address

func mailAddr(a string) mailAddrT { return mailAddrT{Address: a} }

func TestMailSendingLimit(t *testing.T) {
	m := newMailEnv(t, mailsvc.Config{SendPerHour: 3})
	m.addDomain("example.test")
	expectStatus(t, m.addAddress(m.alice, "alice@example.test"), http.StatusOK)
	expectStatus(t, m.addAddress(m.bob, "bob@example.test"), http.StatusOK)
	send := func(u *testUser, from, to string) *response {
		return m.do(http.MethodPost, "/api/mail/send", u.Token, map[string]any{"from": from, "to": []string{to}, "subject": "n", "text": "x"})
	}
	for i := 0; i < 3; i++ {
		expectStatus(t, send(m.alice, "alice@example.test", "bob@example.test"), http.StatusOK)
	}
	res := send(m.alice, "alice@example.test", "bob@example.test")
	expectStatus(t, res, http.StatusBadRequest)
	expect(t, strings.Contains(string(res.Raw), "limit"), "limit message: %s", res)
	// the limit is per user
	expectStatus(t, send(m.bob, "bob@example.test", "alice@example.test"), http.StatusOK)
}

func TestMailSuperuserOnlyByDefault(t *testing.T) {
	m := newMailEnv(t, mailsvc.Config{})
	// the mailEnv helper opens the service to the users: close it like the default configuration
	m.svc.SetAllowUsers(false)

	// the superuser configures everything
	m.addDomain("example.test")
	res := m.do(http.MethodPost, "/api/mail/addresses", m.Super.Token, map[string]any{"address": "alice@example.test", "owner": m.alice.Id})
	expectStatus(t, res, http.StatusOK)
	expectStatus(t, m.do(http.MethodPost, "/api/mail/addresses", m.Super.Token, map[string]any{"address": "admin@example.test"}), http.StatusOK)
	expectStatus(t, m.do(http.MethodPost, "/api/mail/send", m.Super.Token, map[string]any{"from": "admin@example.test", "to": []string{"alice@example.test"}, "subject": "hi", "text": "x"}), http.StatusOK)
	out, isErr, text := m.mcp(m.Super.Token, "mail_domain", map[string]any{"action": "list"})
	expect(t, !isErr && out != nil, "superuser MCP: %s", text)

	// the regular users are refused everywhere (HTTP and MCP), except the status
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/mail/domains"}, {http.MethodGet, "/api/mail/addresses"}, {http.MethodGet, "/api/mail/messages"},
		{http.MethodPost, "/api/mail/send"}, {http.MethodGet, "/api/mail/queue"}, {http.MethodPost, "/api/mail/addresses"},
	} {
		expectStatus(t, m.do(tc.method, tc.path, m.alice.Token, map[string]any{}), http.StatusForbidden)
	}
	_, isErr, _ = m.mcp(m.alice.Token, "mail_messages", map[string]any{"action": "list"})
	expect(t, isErr, "MCP must be refused to a regular user")
	st := m.do(http.MethodGet, "/api/mail/status", m.alice.Token, nil)
	expectStatus(t, st, http.StatusOK)
	expectEqual(t, st.Body["userAccess"], any(false), "userAccess")
	expectEqual(t, m.do(http.MethodGet, "/api/mail/status", m.Super.Token, nil).Body["userAccess"], any(true), "userAccess for the superuser")

	// the mail of the user is still received, and becomes usable when the access is opened
	m.svc.SetAllowUsers(true)
	expectEqual(t, len(m.messages(m.alice, "folder=inbox")), 1, "alice inbox")
	expectStatus(t, m.do(http.MethodGet, "/api/mail/messages", m.alice.Token, nil), http.StatusOK)
}
