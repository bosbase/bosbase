package mailsvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-smtp"
)

func smtpErr(code int, enhanced smtp.EnhancedCode, msg string) *smtp.SMTPError {
	return &smtp.SMTPError{Code: code, EnhancedCode: enhanced, Message: msg}
}

func (s *Service) startSMTP(ctx context.Context, addr string) error {
	tlsCfg, err := s.loadTLS()
	if err != nil {
		return fmt.Errorf("failed to load the TLS certificate: %w", err)
	}
	s.tlsCfg = tlsCfg

	srv := smtp.NewServer(&backend{s: s})
	srv.Addr = addr
	srv.Domain = s.hostname
	srv.TLSConfig = tlsCfg
	srv.MaxRecipients = MaxRecipients
	srv.MaxMessageBytes = s.cfg.MaxMessageBytes
	srv.ReadTimeout = 2 * time.Minute
	srv.WriteTimeout = 2 * time.Minute
	srv.AllowInsecureAuth = false
	srv.ErrorLog = &smtpLogger{s: s}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.server, s.listenOn = srv, ln.Addr().String()
	s.mu.Unlock()
	s.app.Logger().Info("Starting the inbound SMTP server", "addr", ln.Addr().String(), "hostname", s.hostname)

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, smtp.ErrServerClosed) {
			s.app.Logger().Error("The inbound SMTP server stopped", "error", err)
		}
	}()
	return nil
}

type smtpLogger struct{ s *Service }

func (l *smtpLogger) Printf(format string, v ...interface{}) {
	l.s.app.Logger().Debug("SMTP server: " + fmt.Sprintf(format, v...))
}
func (l *smtpLogger) Println(v ...interface{}) {
	l.s.app.Logger().Debug("SMTP server: " + strings.TrimSpace(fmt.Sprintln(v...)))
}

type backend struct{ s *Service }

func (b *backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	return &session{s: b.s, conn: c}, nil
}

// session handles one inbound SMTP connection. The server only accepts the mail addressed to the mailboxes
// it hosts (it is not an open relay): the users send their mail with the API, not through this port.
type session struct {
	s     *Service
	conn  *smtp.Conn
	from  string
	rcpts []*Address
}

func (c *session) Reset() { c.from, c.rcpts = "", nil }

func (c *session) Logout() error { return nil }

func (c *session) Mail(from string, _ *smtp.MailOptions) error {
	c.from = strings.ToLower(strings.TrimSpace(from))
	c.rcpts = nil
	return nil
}

func (c *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if len(c.rcpts) >= MaxRecipients {
		return smtpErr(452, smtp.EnhancedCode{4, 5, 3}, "Too many recipients")
	}
	_, domain, full, err := NormalizeAddress(to)
	if err != nil {
		return smtpErr(550, smtp.EnhancedCode{5, 1, 3}, "Invalid recipient address")
	}
	if d, err := c.s.Store.FindDomain(domain); err != nil || !d.Enabled {
		return smtpErr(550, smtp.EnhancedCode{5, 7, 1}, "Relaying denied")
	}
	addr, err := c.s.Store.FindAddress(full)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return smtpErr(550, smtp.EnhancedCode{5, 1, 1}, "No such user here")
		}
		return smtpErr(451, smtp.EnhancedCode{4, 3, 0}, "Temporary failure, try again later")
	}
	for _, r := range c.rcpts {
		if r.Id == addr.Id {
			return nil
		}
	}
	c.rcpts = append(c.rcpts, addr)
	return nil
}

func (c *session) Data(r io.Reader) error {
	if len(c.rcpts) == 0 {
		return smtpErr(554, smtp.EnhancedCode{5, 5, 1}, "No valid recipients")
	}
	limit := c.s.cfg.MaxMessageBytes
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return smtpErr(552, smtp.EnhancedCode{5, 3, 4}, "Message too large")
	}
	var ip net.IP
	if a, ok := c.conn.Conn().RemoteAddr().(*net.TCPAddr); ok {
		ip = a.IP
	}
	_, tlsOn := c.conn.TLSConnectionState()
	return c.s.receive(context.Background(), &inbound{
		IP: ip, Helo: c.conn.Hostname(), MailFrom: c.from, Rcpts: c.rcpts, Raw: raw, TLS: tlsOn,
	})
}

type inbound struct {
	IP       net.IP
	Helo     string
	MailFrom string
	Rcpts    []*Address
	Raw      []byte
	TLS      bool
}

// receive checks a message received over SMTP and stores it in the mailboxes of the recipients.
func (s *Service) receive(ctx context.Context, in *inbound) error {
	if bytes.Count(in.Raw[:min(len(in.Raw), 64<<10)], []byte("\nReceived:")) > 30 {
		return smtpErr(554, smtp.EnhancedCode{5, 4, 6}, "Too many hops (mail loop)")
	}
	parsed, err := Parse(in.Raw)
	if err != nil {
		return smtpErr(554, smtp.EnhancedCode{5, 6, 0}, "Invalid message")
	}
	if parsed.From == "" {
		parsed.From = in.MailFrom
	}

	auth := s.Authenticate(ctx, in.IP, in.Helo, in.MailFrom, parsed.From, in.Raw)
	folder := FolderInbox
	if auth.DMARC == "fail" {
		switch auth.Policy {
		case "reject":
			return smtpErr(550, smtp.EnhancedCode{5, 7, 1}, "Message rejected by the DMARC policy of "+domainOf(parsed.From))
		case "quarantine":
			folder = FolderSpam
		}
	}

	ipText := "unknown"
	if in.IP != nil {
		ipText = in.IP.String()
	}
	proto := "ESMTP"
	if in.TLS {
		proto = "ESMTPS"
	}
	header := fmt.Sprintf("Return-Path: <%s>\r\nReceived: from %s ([%s]) by %s with %s; %s\r\nAuthentication-Results: %s; spf=%s smtp.mailfrom=%s; dkim=%s; dmarc=%s header.from=%s\r\n",
		in.MailFrom, sanitizeHeader(in.Helo), ipText, s.hostname, proto, time.Now().UTC().Format(time.RFC1123Z),
		s.hostname, auth.SPF, sanitizeHeader(in.MailFrom), auth.DKIM, auth.DMARC, sanitizeHeader(domainOf(parsed.From)))
	raw := append([]byte(header), in.Raw...)

	rel, err := s.Store.writeRaw(raw)
	if err != nil {
		s.app.Logger().Error("Failed to store a received message", "error", err)
		return smtpErr(451, smtp.EnhancedCode{4, 3, 0}, "Temporary failure, try again later")
	}
	stored := 0
	for _, rcpt := range in.Rcpts {
		_, err := s.Store.InsertMessage(&MessageInput{
			Owner: rcpt.Owner, Address: rcpt.Address, Folder: folder, Direction: "in", Parsed: parsed,
			RawPath: rel, Size: int64(len(raw)), SPF: auth.SPF, DKIM: auth.DKIM, DMARC: auth.DMARC,
		})
		if err != nil {
			s.app.Logger().Error("Failed to store a received message", "address", rcpt.Address, "error", err)
			continue
		}
		stored++
	}
	if stored == 0 {
		s.Store.removeRaw(rel)
		return smtpErr(451, smtp.EnhancedCode{4, 3, 0}, "Temporary failure, try again later")
	}
	return nil
}

func sanitizeHeader(v string) string {
	return strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(v)
}
