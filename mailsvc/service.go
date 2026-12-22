package mailsvc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/mailer"
	"github.com/emersion/go-smtp"
)

const (
	// DefaultAddr is the address of the inbound SMTP server.
	DefaultAddr = ":25"
	// DefaultMaxMessageBytes is the maximum size of a message.
	DefaultMaxMessageBytes = 25 << 20
	// DefaultSendPerHour is the number of messages a user can send per hour.
	DefaultSendPerHour = 100
	// DefaultMaxAddresses is the number of addresses a regular user can create.
	DefaultMaxAddresses = 10
	// MaxRecipients is the maximum number of recipients of a message.
	MaxRecipients = 50
)

// Config configures the mail service.
type Config struct {
	// Addr is the listen address of the inbound SMTP server ("off" and its aliases disable it, the sending still works).
	Addr string
	// Hostname is the name the server announces (EHLO) and the host of the MX record: it should have a matching
	// reverse DNS (PTR) record. Defaults to the host name of the machine.
	Hostname string
	// CertFile and KeyFile are the TLS certificate (STARTTLS) of the SMTP server. A self-signed certificate is
	// generated when they are empty, which is accepted by the other mail servers (opportunistic TLS).
	CertFile, KeyFile string
	// AllowUsers opens the mail API (mailboxes, sending) to the regular users. By default only the superusers
	// can use it: they configure the domains and can create addresses for the users.
	AllowUsers bool
	// PublicIP is the public IP of the server, only used to show the A and PTR records to create.
	PublicIP string
	// Dir is the directory of the raw messages (default <pb_data>/mail).
	Dir string
	// MaxMessageBytes limits the size of the messages (default 25MB).
	MaxMessageBytes int64
	// SendPerHour limits the messages a user can send per hour (default 100, negative: unlimited).
	SendPerHour int
	// MaxAddresses limits the addresses a regular user can create (default 10, negative: unlimited).
	MaxAddresses int
	// Network overrides the DNS and the connections (tests).
	Network *Network
}

// ResolveAddr returns the listen address ("" when the inbound server is disabled).
func ResolveAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	switch strings.ToLower(addr) {
	case "":
		return DefaultAddr
	case "off", "false", "disabled", "disable", "none", "0":
		return ""
	}
	return addr
}

// Network abstracts the DNS lookups and the outgoing connections.
type Network struct {
	// LookupMX returns the mail hosts of a domain by preference (the domain itself when it has no MX record).
	LookupMX func(ctx context.Context, domain string) ([]string, error)
	// LookupTXT returns the TXT records of a name.
	LookupTXT func(name string) ([]string, error)
	// Dial connects to the SMTP port of a mail host.
	Dial func(ctx context.Context, host string) (net.Conn, error)
	// CheckSPF evaluates the SPF policy of the sender (default: the SPF library with the system resolver).
	CheckSPF func(ctx context.Context, ip net.IP, helo, sender string) string
}

var errNullMX = errors.New("the domain doesn't accept mail (null MX)")

func defaultNetwork() *Network {
	return &Network{
		LookupMX: func(ctx context.Context, domain string) ([]string, error) {
			mxs, err := net.DefaultResolver.LookupMX(ctx, domain)
			if err != nil {
				var dnsErr *net.DNSError
				if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
					return implicitMX(ctx, domain)
				}
				if len(mxs) == 0 {
					return nil, err
				}
			}
			if len(mxs) == 0 {
				return implicitMX(ctx, domain)
			}
			if len(mxs) == 1 && strings.TrimSuffix(mxs[0].Host, ".") == "" {
				return nil, errNullMX
			}
			sort.SliceStable(mxs, func(i, j int) bool { return mxs[i].Pref < mxs[j].Pref })
			hosts := make([]string, 0, len(mxs))
			for _, mx := range mxs {
				hosts = append(hosts, strings.TrimSuffix(mx.Host, "."))
			}
			return hosts, nil
		},
		LookupTXT: net.LookupTXT,
		Dial: func(ctx context.Context, host string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 20 * time.Second}
			return d.DialContext(ctx, "tcp", net.JoinHostPort(host, "25"))
		},
	}
}

// implicitMX handles a domain without MX record: its A/AAAA record is the mail host (RFC 5321).
func implicitMX(ctx context.Context, domain string) ([]string, error) {
	if addrs, err := net.DefaultResolver.LookupHost(ctx, domain); err == nil && len(addrs) > 0 {
		return []string{domain}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: domain, IsNotFound: true}
}

// Service is the running mail service.
type Service struct {
	reserved   *ReservedMatcher
	reservedAt time.Time
	reservedMu sync.Mutex
	app   core.App
	Store *Store
	cfg   Config
	net   *Network

	hostname string
	tlsCfg   *tls.Config

	wake   chan struct{}
	server *smtp.Server

	mu       sync.Mutex
	listenOn string
}

var current atomic.Pointer[Service]

// Current returns the running service (nil when the mail service is disabled).
func Current() *Service { return current.Load() }

// New creates a service (Run starts it).
func New(app core.App, cfg Config) *Service {
	if cfg.MaxMessageBytes <= 0 {
		cfg.MaxMessageBytes = DefaultMaxMessageBytes
	}
	if cfg.SendPerHour == 0 {
		cfg.SendPerHour = DefaultSendPerHour
	}
	if cfg.MaxAddresses == 0 {
		cfg.MaxAddresses = DefaultMaxAddresses
	}
	s := &Service{app: app, Store: NewStore(app, cfg.Dir), cfg: cfg, wake: make(chan struct{}, 1)}
	s.net = defaultNetwork()
	if n := cfg.Network; n != nil {
		if n.LookupMX != nil {
			s.net.LookupMX = n.LookupMX
		}
		if n.LookupTXT != nil {
			s.net.LookupTXT = n.LookupTXT
		}
		if n.Dial != nil {
			s.net.Dial = n.Dial
		}
		s.net.CheckSPF = n.CheckSPF
	}
	s.hostname = strings.TrimSpace(cfg.Hostname)
	if s.hostname == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			s.hostname = h
		} else {
			s.hostname = "localhost"
		}
	}
	return s
}

// Hostname returns the name the server announces.
func (s *Service) Hostname() string { return s.hostname }

// Config returns the configuration of the service.
func (s *Service) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// ListenAddr returns the address of the inbound server ("" when it isn't running).
func (s *Service) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listenOn
}

// Register starts the mail service when the app starts serving and stops it on termination.
func Register(app core.App, cfg Config) {
	ctx, cancel := context.WithCancel(context.Background())
	svc := New(app, cfg)

	// the built-in service sends the system e-mails of BosBase unless the SMTP settings are enabled
	core.BuiltInMailer = func(core.App) mailer.Mailer {
		if cur := Current(); cur != nil {
			return &Mailer{svc: cur}
		}
		return nil
	}

	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if e.Record.Collection().IsAuth() {
			if err := svc.Store.DeleteOwner(e.Record.Id); err != nil {
				e.App.Logger().Warn("Failed to remove the mailboxes of a deleted user", "user", e.Record.Id, "error", err)
			}
		}
		return e.Next()
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		go func() {
			if err := svc.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				app.Logger().Error("The mail service stopped", "error", err)
			}
		}()
		return e.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		cancel()
		return e.Next()
	})
}

// Run runs the service (queue worker and inbound SMTP server) until ctx is cancelled.
func (s *Service) Run(ctx context.Context) error {
	if err := os.MkdirAll(s.Store.Dir(), 0o750); err != nil {
		return fmt.Errorf("failed to create the mail directory: %w", err)
	}
	current.Store(s)
	defer current.CompareAndSwap(s, nil)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runQueue(ctx)
	}()

	if addr := ResolveAddr(s.cfg.Addr); addr != "" {
		if err := s.startSMTP(ctx, addr); err != nil {
			// the sending keeps working without the inbound server (eg. the port 25 is not available)
			s.app.Logger().Warn("The inbound SMTP server is not running", "addr", addr, "error", err)
		}
	} else {
		s.app.Logger().Info("The inbound SMTP server is disabled: the built-in mail service can send but not receive")
	}

	<-ctx.Done()
	if s.server != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.server.Shutdown(shutdownCtx)
		cancel()
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Service) loadTLS() (*tls.Config, error) {
	if s.cfg.CertFile != "" && s.cfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(s.cfg.CertFile, s.cfg.KeyFile)
		if err != nil {
			return nil, err
		}
		return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: s.hostname},
		DNSNames:     []string{s.hostname},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, nil
}

// kick wakes the queue worker.
func (s *Service) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// SetAllowUsers opens or closes the mail API to the regular users (tests).
func (s *Service) SetAllowUsers(v bool) {
	s.mu.Lock()
	s.cfg.AllowUsers = v
	s.mu.Unlock()
}
