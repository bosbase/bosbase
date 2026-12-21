package imsvc

import (
	"fmt"
	"net"
	"sync"

	"github.com/pion/logging"
	"github.com/pion/turn/v4"
)

// TURNConfig configures the embedded TURN (and STUN) server, a relay for the calls whose peers can't reach each other
// directly (symmetric NATs, corporate firewalls: about one call in five on the public internet). It is the Pion TURN
// server, the Go implementation that Galene and LiveKit also build on, authenticated with the TURN REST API ephemeral
// credentials that CallSettings hands to the clients, so it needs no user database.
type TURNConfig struct {
	Listen     string // UDP listen address, eg. ":3478"
	PublicIP   string // the address the relay ports are reachable at (the public IP of the server)
	Secret     string // shared secret of the credentials
	Realm      string
	MinPort    uint16 // relay port range: open it in the firewall
	MaxPort    uint16
	AllowLocal bool // relay to loopback / private addresses (off: a relay must not reach the internal network)
	MaxPerUser int  // simultaneous allocations per credential (default 8: one per peer of a mesh call, with retries)
}

// TURNServer is a running embedded TURN server.
type TURNServer struct {
	srv  *turn.Server
	conn net.PacketConn
	mu   sync.Mutex
	used map[string]int
}

// StartTURN starts the embedded TURN server.
func StartTURN(cfg TURNConfig) (*TURNServer, error) {
	if cfg.Secret == "" {
		return nil, fmt.Errorf("the TURN secret is empty")
	}
	ip := net.ParseIP(cfg.PublicIP)
	if ip == nil {
		return nil, fmt.Errorf("the TURN public IP %q is not an IP address", cfg.PublicIP)
	}
	if cfg.Realm == "" {
		cfg.Realm = "bosbase"
	}
	if cfg.MaxPerUser <= 0 {
		cfg.MaxPerUser = 8
	}
	conn, err := net.ListenPacket("udp4", cfg.Listen)
	if err != nil {
		return nil, err
	}
	gen := &turn.RelayAddressGeneratorPortRange{RelayAddress: ip, Address: "0.0.0.0", MinPort: cfg.MinPort, MaxPort: cfg.MaxPort}
	if cfg.MinPort == 0 || cfg.MaxPort == 0 {
		gen.MinPort, gen.MaxPort = 49152, 49999
	}
	t := &TURNServer{conn: conn, used: map[string]int{}}
	lf := logging.NewDefaultLoggerFactory()
	srv, err := turn.NewServer(turn.ServerConfig{
		Realm:         cfg.Realm,
		LoggerFactory: lf,
		AuthHandler:   turn.LongTermTURNRESTAuthHandler(cfg.Secret, lf.NewLogger("turn")),
		QuotaHandler: func(username, _ string, _ net.Addr) bool {
			t.mu.Lock()
			defer t.mu.Unlock()
			return t.used[username] < cfg.MaxPerUser
		},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(_, _ net.Addr, _, username, _ string, _ net.Addr, _ int) {
				t.mu.Lock()
				t.used[username]++
				t.mu.Unlock()
			},
			OnAllocationDeleted: func(_, _ net.Addr, _, username, _ string) {
				t.mu.Lock()
				if t.used[username]--; t.used[username] <= 0 {
					delete(t.used, username)
				}
				t.mu.Unlock()
			},
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn:            conn,
			RelayAddressGenerator: gen,
			PermissionHandler: func(_ net.Addr, peer net.IP) bool {
				return cfg.AllowLocal || !(peer.IsLoopback() || peer.IsPrivate() || peer.IsLinkLocalUnicast() || peer.IsUnspecified() || peer.IsMulticast())
			},
		}},
	})
	if err != nil {
		conn.Close()
		return nil, err
	}
	t.srv = srv
	return t, nil
}

// Addr is the address the server listens on.
func (t *TURNServer) Addr() net.Addr { return t.conn.LocalAddr() }

// Close stops the server.
func (t *TURNServer) Close() error { return t.srv.Close() }
