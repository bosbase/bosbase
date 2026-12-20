package mailsvc

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/emersion/go-smtp"
)

// retryDelays is the delay before the next attempt of a delivery (the last one is repeated).
var retryDelays = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour,
	4 * time.Hour, 8 * time.Hour, 12 * time.Hour,
}

const (
	maxDeliveryAge  = 3 * 24 * time.Hour
	maxAttempts     = 15
	queueBatch      = 10
	queueWorkers    = 8
	queuePoll       = 15 * time.Second
	finishedKeepFor = 30 * 24 * time.Hour
)

// permanentError marks a delivery that will never succeed.
type permanentError struct{ msg string }

func (e *permanentError) Error() string { return e.msg }

func (s *Service) runQueue(ctx context.Context) {
	ticker := time.NewTicker(queuePoll)
	defer ticker.Stop()
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()

	var wg sync.WaitGroup
	sem := make(chan struct{}, queueWorkers)
	defer wg.Wait()

	for {
		for {
			items, err := s.claim(queueBatch)
			if err != nil {
				s.app.Logger().Warn("Failed to read the mail queue", "error", err)
				break
			}
			for _, it := range items {
				sem <- struct{}{}
				wg.Add(1)
				go func(it *QueueItem) {
					defer func() { <-sem; wg.Done() }()
					s.process(ctx, it)
				}(it)
			}
			if len(items) < queueBatch || ctx.Err() != nil {
				break
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		case <-cleanup.C:
			s.cleanupFinished()
		}
	}
}

// claim takes the deliveries that are due (safe with several nodes). A claimed delivery that is not finished
// within 10 minutes (eg. the node stopped) becomes available again.
func (s *Service) claim(n int) ([]*QueueItem, error) {
	items := []*QueueItem{}
	err := s.Store.db().NewQuery(fmt.Sprintf(`
		UPDATE {{%[1]s}} SET [[status]] = 'sending', [[attempts]] = [[attempts]] + 1, [[nextAttempt]] = NOW() + INTERVAL '10 minutes'
		WHERE [[id]] IN (
			SELECT [[id]] FROM {{%[1]s}} WHERE [[status]] IN ('queued', 'sending') AND [[nextAttempt]] <= NOW()
			ORDER BY [[nextAttempt]] LIMIT {:n} FOR UPDATE SKIP LOCKED)
		RETURNING %[2]s`, queueTable, queueColumns)).Bind(dbx.Params{"n": n}).All(&items)
	return items, err
}

func (s *Service) process(ctx context.Context, it *QueueItem) {
	raw, err := s.Store.readRaw(it.RawPath)
	if err == nil {
		err = s.deliver(ctx, it.Sender, it.Recipient, raw)
	}
	if err == nil {
		_, _ = s.Store.db().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET [[status]] = 'sent', [[sentAt]] = NOW(), [[lastError]] = '' WHERE [[id]] = {:id}", queueTable)).
			Bind(dbx.Params{"id": it.Id}).Execute()
		return
	}
	if ctx.Err() != nil {
		// shutting down: the delivery is retried after the claim expires
		return
	}

	var perm *permanentError
	age := time.Duration(it.Age) * time.Second
	if errors.As(err, &perm) || errors.Is(err, ErrNotFound) || it.Attempts >= maxAttempts || age >= maxDeliveryAge {
		_, _ = s.Store.db().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET [[status]] = 'failed', [[lastError]] = {:e} WHERE [[id]] = {:id}", queueTable)).
			Bind(dbx.Params{"id": it.Id, "e": truncate(err.Error(), 1000)}).Execute()
		s.bounce(it, err.Error())
		return
	}
	delay := retryDelays[min(it.Attempts-1, len(retryDelays)-1)]
	if it.Attempts < 1 {
		delay = retryDelays[0]
	}
	_, _ = s.Store.db().NewQuery(fmt.Sprintf(
		"UPDATE {{%s}} SET [[status]] = 'queued', [[lastError]] = {:e}, [[nextAttempt]] = NOW() + {:s} * INTERVAL '1 second' WHERE [[id]] = {:id}", queueTable)).
		Bind(dbx.Params{"id": it.Id, "e": truncate(err.Error(), 1000), "s": int(delay.Seconds())}).Execute()
}

// bounce tells the sender, in their mailbox, that a message could not be delivered.
func (s *Service) bounce(it *QueueItem, reason string) {
	if it.Owner == "" {
		s.app.Logger().Warn("A system e-mail could not be delivered", "to", it.Recipient, "error", reason)
		return
	}
	addr, err := s.Store.FindAddress(it.Sender)
	if err != nil || addr.Owner != it.Owner {
		return
	}
	s.postmasterNote(addr, "Undelivered mail: "+it.Recipient,
		fmt.Sprintf("Your message to %s could not be delivered.\r\n\r\nReason: %s\r\n", it.Recipient, reason), it.MessageId)
}

// postmasterNote stores a notification of the server in a mailbox.
func (s *Service) postmasterNote(addr *Address, subject, text, inReplyTo string) {
	from := "mailer-daemon@" + domainOf(addr.Address)
	c := &Compose{Subject: subject, Text: text, InReplyTo: inReplyTo, Domain: s.hostname}
	c.From.Address, c.From.Name = from, "Mail Delivery System"
	c.To = append(c.To, addrOf(addr.Address))
	raw, _, err := c.Build()
	if err != nil {
		return
	}
	parsed, err := Parse(raw)
	if err != nil {
		return
	}
	rel, err := s.Store.writeRaw(raw)
	if err != nil {
		return
	}
	if _, err := s.Store.InsertMessage(&MessageInput{
		Owner: addr.Owner, Address: addr.Address, Folder: FolderInbox, Direction: "in", Parsed: parsed, RawPath: rel, Size: int64(len(raw)),
		SPF: "local", DKIM: "local", DMARC: "local",
	}); err != nil {
		s.Store.removeRaw(rel)
	}
}

func (s *Service) cleanupFinished() {
	paths := []string{}
	_ = s.Store.db().NewQuery(fmt.Sprintf(
		"SELECT [[rawPath]] FROM {{%s}} WHERE [[status]] IN ('sent', 'failed') AND [[created]] < NOW() - {:s} * INTERVAL '1 second'", queueTable,
	)).Bind(dbx.Params{"s": int(finishedKeepFor.Seconds())}).Column(&paths)
	if len(paths) == 0 {
		return
	}
	_, _ = s.Store.db().NewQuery(fmt.Sprintf(
		"DELETE FROM {{%s}} WHERE [[status]] IN ('sent', 'failed') AND [[created]] < NOW() - {:s} * INTERVAL '1 second'", queueTable,
	)).Bind(dbx.Params{"s": int(finishedKeepFor.Seconds())}).Execute()
	for _, p := range paths {
		s.Store.removeRaw(p)
	}
}

// deliver sends a message to the mail server of the recipient.
func (s *Service) deliver(ctx context.Context, sender, recipient string, raw []byte) error {
	domain := domainOf(recipient)
	hosts, err := s.net.LookupMX(ctx, domain)
	if err != nil {
		if errors.Is(err, errNullMX) {
			return &permanentError{err.Error()}
		}
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return &permanentError{"the domain " + domain + " doesn't exist or has no mail server"}
		}
		return fmt.Errorf("MX lookup of %s: %w", domain, err)
	}
	if len(hosts) > 5 {
		hosts = hosts[:5]
	}

	var lastErr error
	for _, host := range hosts {
		err := s.deliverTo(ctx, host, sender, recipient, raw)
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%s: %w", host, err)
		var perm *permanentError
		if errors.As(err, &perm) {
			return lastErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}

func classify(err error) error {
	var se *smtp.SMTPError
	if errors.As(err, &se) && se.Code >= 500 {
		return &permanentError{se.Error()}
	}
	return err
}

func (s *Service) deliverTo(ctx context.Context, host, sender, recipient string, raw []byte) error {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	conn, err := s.net.Dial(dctx, host)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	conn, err = s.startTLS(conn, host)
	if err != nil {
		return err
	}
	c := smtp.NewClient(conn)
	defer c.Close()

	if err := c.Hello(s.hostname); err != nil {
		return classify(err)
	}
	if size, ok := c.MaxMessageSize(); ok && size > 0 && int64(len(raw)) > int64(size) {
		return &permanentError{fmt.Sprintf("the message is larger than the limit of the server (%d bytes)", size)}
	}
	if err := c.Mail(sender, nil); err != nil {
		return classify(err)
	}
	if err := c.Rcpt(recipient, nil); err != nil {
		return classify(err)
	}
	w, err := c.Data()
	if err != nil {
		return classify(err)
	}
	if _, err := io.Copy(w, bytes.NewReader(crlf(raw))); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return classify(err)
	}
	_ = c.Quit()
	return nil
}

// crlf makes sure the lines end with CRLF (the DKIM signature is computed on the canonical form, which is the same).
func crlf(b []byte) []byte {
	if !bytes.Contains(b, []byte("\n")) {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))
}

// ---- helpers -------------------------------------------------------------------------------------------------

func isLocalDomain(s *Service, domain string) bool {
	d, err := s.Store.FindDomain(domain)
	return err == nil && d.Enabled
}

var _ = strings.TrimSpace

// greetConn replays a greeting before the data of the connection: the SMTP client expects the 220 greeting
// of the server, which doesn't exist again after the TLS handshake of STARTTLS.
type greetConn struct {
	net.Conn
	greeting []byte
}

func (g *greetConn) Read(p []byte) (int, error) {
	if len(g.greeting) > 0 {
		n := copy(p, g.greeting)
		g.greeting = g.greeting[n:]
		return n, nil
	}
	return g.Conn.Read(p)
}

// startTLS negotiates STARTTLS opportunistically: the certificate of the other server is not verified (like
// most mail servers do without DANE or MTA-STS), the encryption still protects the message from passive
// eavesdropping. The EHLO is sent with the host name of this server (the SMTP client of the library can't
// set it before STARTTLS). It returns the connection to use: a TLS one, or the plain one when the server
// doesn't offer STARTTLS (a new greeting is replayed in both cases).
func (s *Service) startTLS(conn net.Conn, host string) (net.Conn, error) {
	tp := textproto.NewConn(conn)
	if _, _, err := tp.ReadResponse(220); err != nil {
		return nil, classify(err)
	}
	id, err := tp.Cmd("EHLO %s", s.hostname)
	if err != nil {
		return nil, err
	}
	tp.StartResponse(id)
	_, msg, err := tp.ReadResponse(250)
	tp.EndResponse(id)
	if err != nil {
		return nil, classify(err)
	}
	offered := false
	for _, line := range strings.Split(msg, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), "STARTTLS") {
			offered = true
		}
	}
	if !offered {
		return &greetConn{Conn: conn, greeting: []byte("220 ready\r\n")}, nil
	}
	id, err = tp.Cmd("STARTTLS")
	if err != nil {
		return nil, err
	}
	tp.StartResponse(id)
	_, _, err = tp.ReadResponse(220)
	tp.EndResponse(id)
	if err != nil {
		return nil, classify(err)
	}
	tc := tls.Client(conn, &tls.Config{ServerName: host, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err := tc.Handshake(); err != nil {
		return nil, fmt.Errorf("STARTTLS: %w", err)
	}
	return &greetConn{Conn: tc, greeting: []byte("220 ready\r\n")}, nil
}
