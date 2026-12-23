package apis

// Node sharing: identity, request signing and the HTTP client used between nodes.
// See docs/node-sync-protocol.md.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

const (
	nodeSyncPrefix = "/api/sync/v1"

	nodeHeaderId        = "X-Node-Id"
	nodeHeaderTime      = "X-Node-Time"
	nodeHeaderNonce     = "X-Node-Nonce"
	nodeHeaderSignature = "X-Node-Signature"

	nodeClockSkew       = 5 * time.Minute
	nodeMaxRequestBody  = 64 << 10
	nodeMaxResponseBody = 8 << 20
	nodeMaxPeers        = 32
)

var (
	nodeAliasRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	nodeIdRegex    = regexp.MustCompile(`^[A-Za-z0-9_\-:.]{1,100}$`)
)

// nodeSyncEnabled reports whether node sharing is turned on (off by default).
func nodeSyncEnabled() bool {
	v, _ := strconv.ParseBool(os.Getenv("NODE_SYNC_ENABLED"))
	return v
}

func nodeAllowHTTP() bool {
	v, _ := strconv.ParseBool(os.Getenv("NODE_SYNC_ALLOW_HTTP"))
	return v
}

// nodeAllowPrivate permits peers on private networks (off by default: protects against request forgery).
func nodeAllowPrivate() bool {
	v, _ := strconv.ParseBool(os.Getenv("BOSBASE_ALLOW_PRIVATE_UPSTREAMS"))
	return v
}

// nodeDirection is what a pairing allows, seen from this node.
type nodeDirection struct {
	Send    bool `db:"can_send" json:"send"`
	Receive bool `db:"can_receive" json:"receive"`
}

func nodeParseDirection(s string) (nodeDirection, error) {
	switch strings.TrimSpace(s) {
	case "", "both":
		return nodeDirection{true, true}, nil
	case "send":
		return nodeDirection{Send: true}, nil
	case "receive":
		return nodeDirection{Receive: true}, nil
	}
	return nodeDirection{}, nodeErr(400, "invalid_direction", "direction is send, receive or both")
}

func (d nodeDirection) String() string {
	switch {
	case d.Send && d.Receive:
		return "both"
	case d.Send:
		return "send"
	case d.Receive:
		return "receive"
	}
	return "none"
}

// mirrored is the same agreement seen from the other node.
func (d nodeDirection) mirrored() nodeDirection {
	return nodeDirection{Send: d.Receive, Receive: d.Send}
}

func (d nodeDirection) and(o nodeDirection) nodeDirection {
	return nodeDirection{Send: d.Send && o.Send, Receive: d.Receive && o.Receive}
}

func nodePublicURL(app core.App) string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("NODE_SYNC_PUBLIC_URL")), "/"); v != "" {
		return v
	}
	return strings.TrimRight(app.Settings().Meta.AppURL, "/")
}

// nodeValidateURL validates the base URL of a peer. The address itself is checked when the connection is made.
func nodeValidateURL(raw string) (string, error) {
	u, err := validateUpstreamURL(raw, false)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(u, "https://") && !nodeAllowHTTP() {
		return "", errors.New("the node URL must use https")
	}
	if strings.ContainsAny(u, "?#") {
		return "", errors.New("the node URL can't have a query or fragment")
	}
	return u, nil
}

// nodeAllowed applies the optional server side allowlist of peer IDs.
func nodeAllowed(nodeId string) bool {
	list := strings.TrimSpace(os.Getenv("NODE_SYNC_ALLOWED_PEERS"))
	if list == "" {
		return true
	}
	for _, v := range strings.Split(list, ",") {
		if strings.TrimSpace(v) == nodeId {
			return true
		}
	}
	return false
}

// nodeError is an error with a stable code that both the API and MCP report.
type nodeError struct {
	Status  int
	Code    string
	Message string
}

func (e *nodeError) Error() string { return e.Code + ": " + e.Message }

func nodeErr(status int, code, message string) error {
	return &nodeError{Status: status, Code: code, Message: message}
}

// -------------------------------------------------------------------
// Identity
// -------------------------------------------------------------------

type nodeIdentity struct {
	Id      string
	Public  ed25519.PublicKey
	Private ed25519.PrivateKey
}

func nodeIdFromKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "n_" + hex.EncodeToString(sum[:16])
}

func nodeParseKey(encoded string) (ed25519.PublicKey, error) {
	key, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("invalid node public key")
	}
	return ed25519.PublicKey(key), nil
}

func nodeEncryptionKey(app core.App) (string, error) {
	key := ""
	if env := app.EncryptionEnv(); env != "" {
		key = os.Getenv(env)
	}
	if len(key) != 32 {
		return "", nodeErr(400, "encryption_key_required", "node sharing needs a 32 character app encryption key")
	}
	return key, nil
}

// nodeLoadIdentity returns the identity of this node, creating it on the first use.
func nodeLoadIdentity(app core.App) (*nodeIdentity, error) {
	encKey, err := nodeEncryptionKey(app)
	if err != nil {
		return nil, err
	}

	row := struct {
		Public  string `db:"public_key"`
		Private string `db:"private_key"`
	}{}
	load := func() error {
		return app.DB().NewQuery("SELECT public_key, private_key FROM {{_node_identity}} WHERE id = 'self'").One(&row)
	}

	if load() != nil {
		pub, priv, err := ed25519.GenerateKey(crand.Reader)
		if err != nil {
			return nil, err
		}
		sealed, err := security.Encrypt(priv, encKey)
		if err != nil {
			return nil, err
		}
		if _, err := app.DB().NewQuery(`INSERT INTO {{_node_identity}} (id, public_key, private_key)
			VALUES ('self', {:pub}, {:priv}) ON CONFLICT (id) DO NOTHING`).
			Bind(dbx.Params{"pub": base64.RawURLEncoding.EncodeToString(pub), "priv": sealed}).Execute(); err != nil {
			return nil, err
		}
		if err := load(); err != nil {
			return nil, err
		}
	}

	pub, err := nodeParseKey(row.Public)
	if err != nil {
		return nil, err
	}
	priv, err := security.Decrypt(row.Private, encKey)
	if err != nil || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("can't decrypt the node private key (was the encryption key changed?)")
	}

	return &nodeIdentity{Id: nodeIdFromKey(pub), Public: pub, Private: ed25519.PrivateKey(priv)}, nil
}

// -------------------------------------------------------------------
// Signatures
// -------------------------------------------------------------------

func nodeRandom() string {
	b := make([]byte, 18)
	_, _ = crand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func nodeSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func nodeRequestString(method, uri, sender, receiver, ts, nonce string, body []byte) []byte {
	return []byte(strings.Join([]string{"bosbase-node-v1", method, uri, sender, receiver, ts, nonce, nodeSHA(body)}, "\n"))
}

func nodeResponseString(status int, sender, receiver, nonce string, body []byte) []byte {
	return []byte(strings.Join([]string{"bosbase-node-v1-response", strconv.Itoa(status), sender, receiver, nonce, nodeSHA(body)}, "\n"))
}

// nodeVerificationCode is the short code both superusers compare before the pairing is approved.
func nodeVerificationCode(secret []byte, inviterKey, joinerKey ed25519.PublicKey) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("code"))
	mac.Write(inviterKey)
	mac.Write(joinerKey)
	n := binary.BigEndian.Uint32(mac.Sum(nil)) % 1000000
	return fmt.Sprintf("%03d-%03d", n/1000, n%1000)
}

// -------------------------------------------------------------------
// Client
// -------------------------------------------------------------------

type nodePeer struct {
	Id          string `db:"id" json:"id"`
	Alias       string `db:"alias" json:"alias"`
	URL         string `db:"url" json:"url"`
	PublicKey   string `db:"public_key" json:"-"`
	Status      string `db:"status" json:"status"`
	Direction   string `db:"direction" json:"direction"`
	Code        string `db:"code" json:"verificationCode,omitempty"`
	LastContact string `db:"last_contact" json:"lastContact,omitempty"`
	Send        bool   `db:"can_send" json:"send"`
	Receive     bool   `db:"can_receive" json:"receive"`
}

func (p *nodePeer) agreement() nodeDirection { return nodeDirection{p.Send, p.Receive} }

const nodePeerColumns = "id, alias, url, public_key, status, direction, code, can_send, can_receive, COALESCE(last_contact::text, '') AS last_contact"

// nodeFindPeer returns a peer by its alias or node ID.
func nodeFindPeer(app core.App, ref string) (*nodePeer, error) {
	p := &nodePeer{}
	err := app.DB().NewQuery("SELECT " + nodePeerColumns + " FROM {{_node_peers}} WHERE id = {:ref} OR alias = {:ref} LIMIT 1").
		Bind(dbx.Params{"ref": strings.TrimSpace(ref)}).One(p)
	if err != nil {
		return nil, nodeErr(404, "peer_not_found", "unknown peer "+strconv.Quote(ref))
	}
	return p, nil
}

var errNodeUnreachable = errors.New("peer_unreachable")

// nodeCall sends a signed request to the peer and verifies the signature of the answer.
// Errors reported by the peer are only trusted when they are signed.
func nodeCall(ctx context.Context, app core.App, peer *nodePeer, method, path string, in, out any) error {
	self, err := nodeLoadIdentity(app)
	if err != nil {
		return err
	}
	peerKey, err := nodeParseKey(peer.PublicKey)
	if err != nil {
		return err
	}

	body := []byte{}
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}

	var offset time.Duration
	for attempt := 0; ; attempt++ {
		ts := strconv.FormatInt(time.Now().Add(offset).Unix(), 10)
		nonce := nodeRandom()
		uri := nodeSyncPrefix + path

		req, err := http.NewRequestWithContext(ctx, method, peer.URL+uri, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set(nodeHeaderId, self.Id)
		req.Header.Set(nodeHeaderTime, ts)
		req.Header.Set(nodeHeaderNonce, nonce)
		req.Header.Set(nodeHeaderSignature, base64.RawURLEncoding.EncodeToString(
			ed25519.Sign(self.Private, nodeRequestString(method, uri, self.Id, peer.Id, ts, nonce, body))))

		client := newIntegrationHTTPClient(nodeAllowPrivate(), 55*time.Second)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

		res, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %v", errNodeUnreachable, err)
		}
		data, err := nodeReadResponse(res)
		if err != nil {
			return fmt.Errorf("%w: %v", errNodeUnreachable, err)
		}

		sig, _ := base64.RawURLEncoding.DecodeString(res.Header.Get(nodeHeaderSignature))
		if !ed25519.Verify(peerKey, nodeResponseString(res.StatusCode, peer.Id, self.Id, nonce, data), sig) {
			return fmt.Errorf("%w: unsigned or invalid answer (HTTP %d)", errNodeUnreachable, res.StatusCode)
		}

		if res.StatusCode >= 300 {
			failure := struct {
				Error      string `json:"error"`
				Message    string `json:"message"`
				ServerTime int64  `json:"serverTime"`
			}{}
			_ = json.Unmarshal(data, &failure)
			if failure.Error == "clock_skew" && attempt == 0 {
				offset = time.Until(time.Unix(failure.ServerTime, 0))
				continue
			}
			return &nodeError{Status: res.StatusCode, Code: failure.Error, Message: failure.Message}
		}

		_, _ = app.DB().NewQuery("UPDATE {{_node_peers}} SET last_contact = now() WHERE id = {:id}").Bind(dbx.Params{"id": peer.Id}).Execute()

		if out == nil {
			return nil
		}
		return json.Unmarshal(data, out)
	}
}

// nodeReadResponse reads a (possibly gzipped) body, limiting both the compressed and the decompressed size.
func nodeReadResponse(res *http.Response) ([]byte, error) {
	defer res.Body.Close()

	var reader io.Reader = io.LimitReader(res.Body, nodeMaxResponseBody)
	if res.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(reader)
		if err != nil {
			return nil, err
		}
		reader = zr
	}

	data, err := io.ReadAll(io.LimitReader(reader, nodeMaxResponseBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > nodeMaxResponseBody {
		return nil, errors.New("the answer of the peer is too large")
	}
	return data, nil
}
