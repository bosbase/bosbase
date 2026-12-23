package apis

// Node sharing, publisher side: pairing, publications, the change log and the endpoints called by the peers.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

// -------------------------------------------------------------------
// Pairing
// -------------------------------------------------------------------

const nodeInvitePrefix = "bbnode1."

type nodeInvite struct {
	URL     string `json:"url"`
	Key     string `json:"key"`
	Id      string `json:"id"`
	Secret  string `json:"secret"`
	Expires int64  `json:"exp"`
	// Direction offered by the inviter, seen from the inviter.
	Direction string `json:"direction"`
}

type nodePairRequest struct {
	Invite    string `json:"inviteId"`
	PublicKey string `json:"publicKey"`
	URL       string `json:"url"`
	Alias     string `json:"alias"`
	MAC       string `json:"mac"`
	// Direction wanted by the joiner, seen from the joiner.
	Direction string `json:"direction"`
}

func nodePairMAC(secret []byte, inviteId string, inviterKey, joinerKey ed25519.PublicKey, joinerURL string) []byte {
	mac := hmac.New(sha256.New, secret)
	for _, part := range [][]byte{[]byte("pair"), []byte(inviteId), inviterKey, joinerKey, []byte(joinerURL)} {
		mac.Write(part)
		mac.Write([]byte{0})
	}
	return mac.Sum(nil)
}

func nodeCreateInvite(app core.App, direction string) (map[string]any, error) {
	offered, err := nodeParseDirection(direction)
	if err != nil {
		return nil, err
	}
	self, err := nodeLoadIdentity(app)
	if err != nil {
		return nil, err
	}
	publicURL, err := nodeValidateURL(nodePublicURL(app))
	if err != nil {
		return nil, nodeErr(400, "public_url_required", "set NODE_SYNC_PUBLIC_URL (or the application URL): "+err.Error())
	}
	encKey, err := nodeEncryptionKey(app)
	if err != nil {
		return nil, err
	}

	secret := make([]byte, 32)
	if _, err := crand.Read(secret); err != nil {
		return nil, err
	}
	sealed, err := security.Encrypt(secret, encKey)
	if err != nil {
		return nil, err
	}
	id := security.RandomString(20)
	expires := time.Now().Add(10 * time.Minute)

	if _, err := app.DB().NewQuery("DELETE FROM {{_node_invites}} WHERE expires < now()").Execute(); err != nil {
		return nil, err
	}
	if _, err := app.DB().NewQuery("INSERT INTO {{_node_invites}} (id, secret, expires, can_send, can_receive) VALUES ({:id}, {:s}, {:e}, {:cs}, {:cr})").
		Bind(dbx.Params{"id": id, "s": sealed, "e": expires.UTC().Format(time.RFC3339), "cs": offered.Send, "cr": offered.Receive}).Execute(); err != nil {
		return nil, err
	}

	raw, _ := json.Marshal(nodeInvite{
		URL: publicURL, Key: base64.RawURLEncoding.EncodeToString(self.Public), Id: id,
		Secret: base64.RawURLEncoding.EncodeToString(secret), Expires: expires.Unix(), Direction: offered.String(),
	})

	app.Logger().Info("node sharing: invite created", "invite", id)

	return map[string]any{
		"invite":    nodeInvitePrefix + base64.RawURLEncoding.EncodeToString(raw),
		"expiresAt": expires.UTC().Format(time.RFC3339),
		"nextStep":  "Give the invite to the superuser of the other node (action join), then approve with the verification code they report.",
	}, nil
}

// nodeSavePeer inserts a peer or renews the pairing of a disconnected one.
func nodeSavePeer(app core.App, p *nodePeer) error {
	var count int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM {{_node_peers}} WHERE status <> 'disconnected' AND id <> {:id}").
		Bind(dbx.Params{"id": p.Id}).Row(&count); err != nil {
		return err
	}
	if count >= nodeMaxPeers {
		return nodeErr(400, "quota_exceeded", "too many paired nodes")
	}

	// a known node keeps its alias: the names of its copies depend on it
	if old, err := nodeFindPeer(app, p.Id); err == nil {
		p.Alias = old.Alias
	} else {
		base := p.Alias
		for i := 2; ; i++ {
			if _, err := nodeFindPeer(app, p.Alias); err != nil {
				break
			}
			p.Alias = base + "_" + strconv.Itoa(i)
		}
	}

	_, err := app.DB().NewQuery(`INSERT INTO {{_node_peers}} (id, alias, url, public_key, status, direction, code, can_send, can_receive)
		VALUES ({:id}, {:alias}, {:url}, {:key}, {:status}, {:direction}, {:code}, {:cs}, {:cr})
		ON CONFLICT (id) DO UPDATE SET url = excluded.url, status = excluded.status, direction = excluded.direction, code = excluded.code,
			can_send = excluded.can_send, can_receive = excluded.can_receive`).
		Bind(dbx.Params{
			"id": p.Id, "alias": p.Alias, "url": p.URL, "key": p.PublicKey,
			"status": p.Status, "direction": p.Direction, "code": p.Code, "cs": p.Send, "cr": p.Receive,
		}).Execute()
	return err
}

// nodeJoin accepts the invite of another node.
func nodeJoin(ctx context.Context, app core.App, invite, alias, direction string) (map[string]any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(invite), nodeInvitePrefix))
	inv := nodeInvite{}
	if err != nil || json.Unmarshal(raw, &inv) != nil || !nodeIdRegex.MatchString(inv.Id) {
		return nil, nodeErr(400, "invalid_invite", "the invite is not valid")
	}
	if time.Now().After(time.Unix(inv.Expires, 0).Add(nodeClockSkew)) {
		return nil, nodeErr(400, "invite_expired", "the invite has expired, ask for a new one")
	}
	if !nodeAliasRegex.MatchString(alias) {
		return nil, nodeErr(400, "invalid_alias", "alias: lowercase letters, digits, - and _ (max 32)")
	}
	inviterKey, err := nodeParseKey(inv.Key)
	if err != nil {
		return nil, nodeErr(400, "invalid_invite", err.Error())
	}
	secret, err := base64.RawURLEncoding.DecodeString(inv.Secret)
	if err != nil || len(secret) != 32 {
		return nil, nodeErr(400, "invalid_invite", "the invite is not valid")
	}
	url, err := nodeValidateURL(inv.URL)
	if err != nil {
		return nil, nodeErr(400, "invalid_invite", err.Error())
	}
	self, err := nodeLoadIdentity(app)
	if err != nil {
		return nil, err
	}

	// the agreement is what both sides allow
	offered, err := nodeParseDirection(inv.Direction)
	if err != nil {
		return nil, nodeErr(400, "invalid_invite", "the invite is not valid")
	}
	agreed := offered.mirrored()
	if strings.TrimSpace(direction) != "" {
		wanted, err := nodeParseDirection(direction)
		if err != nil {
			return nil, err
		}
		agreed = agreed.and(wanted)
	}
	if !agreed.Send && !agreed.Receive {
		return nil, nodeErr(400, "direction_mismatch", "the invite offers "+offered.mirrored().String()+" for you, which doesn't overlap with what you ask")
	}

	peer := &nodePeer{
		Send: agreed.Send, Receive: agreed.Receive,
		Id: nodeIdFromKey(inviterKey), Alias: alias, URL: url, PublicKey: inv.Key,
		Status: "pending", Direction: "joined", Code: nodeVerificationCode(secret, inviterKey, self.Public),
	}
	if peer.Id == self.Id {
		return nil, nodeErr(400, "invalid_invite", "a node can't pair with itself")
	}
	if !nodeAllowed(peer.Id) {
		return nil, nodeErr(403, "peer_not_allowed", "node "+peer.Id+" is not in NODE_SYNC_ALLOWED_PEERS")
	}

	myURL := nodePublicURL(app)
	req := nodePairRequest{
		Invite: inv.Id, PublicKey: base64.RawURLEncoding.EncodeToString(self.Public), URL: myURL, Alias: alias,
		MAC:       base64.RawURLEncoding.EncodeToString(nodePairMAC(secret, inv.Id, inviterKey, self.Public, myURL)),
		Direction: agreed.String(),
	}
	if err := nodeCall(ctx, app, peer, http.MethodPost, "/pair", req, nil); err != nil {
		return nil, err
	}
	if err := nodeSavePeer(app, peer); err != nil {
		return nil, err
	}

	app.Logger().Info("node sharing: joined", "peer", peer.Id, "alias", peer.Alias)

	return map[string]any{
		"peer": peer.Id, "alias": peer.Alias, "status": peer.Status, "verificationCode": peer.Code, "direction": agreed.String(),
		"nextStep": "Tell the verification code to the superuser of the other node over a separate channel; they approve with it.",
	}, nil
}

func nodeApprove(app core.App, ref, code, direction string) (map[string]any, error) {
	peer, err := nodeFindPeer(app, ref)
	if err != nil {
		return nil, err
	}
	if peer.Status != "pending" || peer.Direction != "invited" {
		return nil, nodeErr(400, "not_pending", "this peer is not waiting for your approval")
	}
	if strings.ReplaceAll(strings.TrimSpace(code), "-", "") != strings.ReplaceAll(peer.Code, "-", "") {
		return nil, nodeErr(400, "code_mismatch", "the verification code doesn't match; check that the right node joined")
	}
	// the approver can narrow what the joiner asked for, never widen it
	agreed := peer.agreement()
	if strings.TrimSpace(direction) != "" {
		wanted, err := nodeParseDirection(direction)
		if err != nil {
			return nil, err
		}
		agreed = agreed.and(wanted)
		if !agreed.Send && !agreed.Receive {
			return nil, nodeErr(400, "direction_mismatch", "the other node asks for "+peer.agreement().String())
		}
	}
	if _, err := app.DB().NewQuery("UPDATE {{_node_peers}} SET status = 'active', can_send = {:cs}, can_receive = {:cr} WHERE id = {:id}").
		Bind(dbx.Params{"id": peer.Id, "cs": agreed.Send, "cr": agreed.Receive}).Execute(); err != nil {
		return nil, err
	}
	app.Logger().Info("node sharing: pairing approved", "peer", peer.Id, "alias", peer.Alias)

	return map[string]any{
		"peer": peer.Id, "alias": peer.Alias, "status": "active", "direction": agreed.String(),
		"nextStep": "Publish with node_share action publish.",
	}, nil
}

// nodeRefreshPeer asks the inviter whether a pending pairing was approved.
func nodeRefreshPeer(ctx context.Context, app core.App, peer *nodePeer) {
	if peer.Status != "pending" || peer.Direction != "joined" {
		return
	}
	out := struct {
		Status  string `json:"status"`
		Send    bool   `json:"send"`
		Receive bool   `json:"receive"`
	}{}
	if err := nodeCall(ctx, app, peer, http.MethodGet, "/status", nil, &out); err != nil {
		return
	}
	if out.Status == "active" || out.Status == "disconnected" {
		peer.Status = out.Status
		agreed := peer.agreement().and(nodeDirection{out.Send, out.Receive}.mirrored())
		peer.Send, peer.Receive = agreed.Send, agreed.Receive
		_, _ = app.DB().NewQuery("UPDATE {{_node_peers}} SET status = {:s}, can_send = {:cs}, can_receive = {:cr} WHERE id = {:id}").
			Bind(dbx.Params{"s": out.Status, "id": peer.Id, "cs": agreed.Send, "cr": agreed.Receive}).Execute()
	}
}

// nodeDisconnectLocal ends the pairing on this side. The copies stay.
func nodeDisconnectLocal(app core.App, peerId string) error {
	return app.RunInTransaction(func(tx core.App) error {
		for _, q := range []string{
			"UPDATE {{_node_peers}} SET status = 'disconnected' WHERE id = {:id}",
			"DELETE FROM {{_node_pub_peers}} WHERE peer = {:id}",
			"UPDATE {{_node_subscriptions}} SET state = 'revoked' WHERE peer = {:id} AND state <> 'stopped'",
		} {
			if _, err := tx.DB().NewQuery(q).Bind(dbx.Params{"id": peerId}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

func nodeDisconnect(ctx context.Context, app core.App, ref string) (map[string]any, error) {
	peer, err := nodeFindPeer(app, ref)
	if err != nil {
		return nil, err
	}
	if err := nodeDisconnectLocal(app, peer.Id); err != nil {
		return nil, err
	}
	app.Logger().Info("node sharing: disconnected", "peer", peer.Id, "alias", peer.Alias)

	// best effort: an offline peer gets "revoked" on its next request
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	notified := nodeCall(callCtx, app, peer, http.MethodPost, "/disconnect", map[string]any{}, nil) == nil

	return map[string]any{
		"peer": peer.Id, "alias": peer.Alias, "status": "disconnected", "peerNotified": notified,
		"nextStep": "Copies already synced are kept. Use node_share unsubscribe with purge=true to delete them.",
	}, nil
}

// -------------------------------------------------------------------
// Publications
// -------------------------------------------------------------------

type nodePublishInput struct {
	Name          string
	Resources     []string
	Peers         []string
	ExcludeFields map[string][]string
}

// nodeResolveOwners maps the publishable resources to memory owner keys. Private memory of other users and copies
// received from other nodes can't be published.
func nodeResolveOwners(app core.App, resources []string, superuserId string) ([]string, error) {
	owners := []string{}
	for _, r := range resources {
		r = strings.TrimSpace(r)
		switch {
		case strings.HasPrefix(r, nodeCollectionPrefix):
			c, err := nodePublishableCollection(app, strings.TrimPrefix(r, nodeCollectionPrefix))
			if err != nil {
				return nil, err
			}
			owners = append(owners, nodeCollectionPrefix+c.Id)
		case r == "public":
			owners = append(owners, "")
		case r == "own":
			owners = append(owners, superuserId)
		case strings.HasPrefix(r, mcpSpaceOwnerPrefix):
			space, err := mcpLoadSpace(app, strings.TrimPrefix(r, mcpSpaceOwnerPrefix))
			if err != nil {
				return nil, nodeErr(404, "resource_not_found", "unknown space "+strconv.Quote(r))
			}
			var copies int
			if err := app.DB().NewQuery("SELECT COUNT(*) FROM {{_node_subscriptions}} WHERE space = {:s}").
				Bind(dbx.Params{"s": space.Id}).Row(&copies); err != nil {
				return nil, err
			}
			if copies > 0 {
				return nil, nodeErr(400, "forwarding_not_allowed", "a copy received from another node can't be published")
			}
			owners = append(owners, mcpSpaceOwnerKey(space.Id))
		default:
			return nil, nodeErr(400, "invalid_resource", `resources are "collection:<name>", "public", "own" or "space:<id or name>"`)
		}
	}
	return owners, nil
}

// nodePublish creates a publication or replaces the resources and peers of an existing one.
func nodePublish(app core.App, in nodePublishInput, superuserId string) (map[string]any, error) {
	if !nodeAliasRegex.MatchString(in.Name) {
		return nil, nodeErr(400, "invalid_name", "name: lowercase letters, digits, - and _ (max 32)")
	}

	var id string
	_ = app.DB().NewQuery("SELECT id FROM {{_node_publications}} WHERE name = {:n}").Bind(dbx.Params{"n": in.Name}).Row(&id)
	if id == "" && (len(in.Resources) == 0 || len(in.Peers) == 0) {
		return nil, nodeErr(400, "invalid_publication", "resources and peers are required")
	}

	owners, err := nodeResolveOwners(app, in.Resources, superuserId)
	if err != nil {
		return nil, err
	}
	peers := []*nodePeer{}
	for _, ref := range in.Peers {
		p, err := nodeFindPeer(app, ref)
		if err != nil {
			return nil, err
		}
		if p.Status != "active" {
			nodeRefreshPeer(context.Background(), app, p)
		}
		if p.Status != "active" {
			return nil, nodeErr(400, "not_approved", "peer "+p.Alias+" is "+p.Status)
		}
		if !p.Send {
			return nil, nodeErr(400, "direction_not_allowed", "the pairing with "+p.Alias+" doesn't allow sending to it")
		}
		peers = append(peers, p)
	}

	err = app.RunInTransaction(func(tx core.App) error {
		exec := func(q string, params dbx.Params) error {
			_, err := tx.DB().NewQuery(q).Bind(params).Execute()
			return err
		}
		// no memory write may slip between registering the resources and listing their content
		if err := exec("LOCK TABLE {{_mcp_memories}} IN SHARE MODE", nil); err != nil {
			return err
		}
		if id == "" {
			id = "pub_" + security.RandomString(15)
			if err := exec("INSERT INTO {{_node_publications}} (id, name, epoch) VALUES ({:id}, {:n}, {:e})",
				dbx.Params{"id": id, "n": in.Name, "e": security.RandomString(12)}); err != nil {
				return err
			}
		}
		if len(owners) > 0 {
			// items of removed resources become deletions, items of added ones become new entries
			if err := exec("INSERT INTO {{_node_dirty}} (publication, item) SELECT publication, item FROM {{_node_log}} WHERE publication = {:id}",
				dbx.Params{"id": id}); err != nil {
				return err
			}
			if err := exec("DELETE FROM {{_node_pub_resources}} WHERE publication = {:id}", dbx.Params{"id": id}); err != nil {
				return err
			}
			for _, owner := range owners {
				if err := exec("INSERT INTO {{_node_pub_resources}} (publication, owner) VALUES ({:id}, {:o}) ON CONFLICT DO NOTHING",
					dbx.Params{"id": id, "o": owner}); err != nil {
					return err
				}
				if err := exec(`INSERT INTO {{_node_dirty}} (publication, item) SELECT {:id}, m.id FROM {{_mcp_memories}} m
					WHERE m.owner = {:o} AND NOT EXISTS (SELECT 1 FROM {{_node_log}} l WHERE l.publication = {:id} AND l.item = m.id AND NOT l.deleted)`,
					dbx.Params{"id": id, "o": owner}); err != nil {
					return err
				}
			}
		}
		if in.ExcludeFields != nil {
			raw, _ := json.Marshal(in.ExcludeFields)
			if err := exec("UPDATE {{_node_publications}} SET exclude = {:x}::jsonb WHERE id = {:id}", dbx.Params{"id": id, "x": string(raw)}); err != nil {
				return err
			}
			// the content of the records changes: send them again
			if err := exec("INSERT INTO {{_node_dirty}} (publication, item) SELECT publication, item FROM {{_node_log}} WHERE publication = {:id} AND item LIKE 'c:%'",
				dbx.Params{"id": id}); err != nil {
				return err
			}
		}
		if len(owners) > 0 {
			for _, owner := range owners {
				if !strings.HasPrefix(owner, nodeCollectionPrefix) {
					continue
				}
				cid := strings.TrimPrefix(owner, nodeCollectionPrefix)
				c, err := tx.FindCollectionByNameOrId(cid)
				if err != nil {
					return err
				}
				if err := exec("LOCK TABLE {{"+c.Name+"}} IN SHARE MODE", nil); err != nil {
					return err
				}
				if err := exec(`INSERT INTO {{_node_dirty}} (publication, item) SELECT {:id}, 'c:' || {:cid}::text || ':' || t.id FROM {{`+c.Name+`}} t
					WHERE NOT EXISTS (SELECT 1 FROM {{_node_log}} l WHERE l.publication = {:id} AND l.item = 'c:' || {:cid}::text || ':' || t.id AND NOT l.deleted)`,
					dbx.Params{"id": id, "cid": cid}); err != nil {
					return err
				}
			}
			if err := nodeAttachCapture(tx); err != nil {
				return err
			}
		}
		if len(peers) > 0 {
			keep := []any{}
			for _, p := range peers {
				keep = append(keep, p.Id)
				if err := exec("INSERT INTO {{_node_pub_peers}} (publication, peer) VALUES ({:id}, {:p}) ON CONFLICT DO NOTHING",
					dbx.Params{"id": id, "p": p.Id}); err != nil {
					return err
				}
			}
			if _, err := tx.DB().Delete("_node_pub_peers", dbx.And(dbx.HashExp{"publication": id}, dbx.NotIn("peer", keep...))).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := nodeSequence(app, id); err != nil {
		return nil, err
	}

	app.Logger().Info("node sharing: published", "publication", id, "name", in.Name, "resources", in.Resources, "peers", in.Peers)

	return map[string]any{
		"publication": id, "name": in.Name, "state": "published",
		"nextStep": "On the other node: node_share action offers, then subscribe.",
	}, nil
}

func nodeUnpublish(app core.App, name string) (map[string]any, error) {
	err := app.RunInTransaction(func(tx core.App) error {
		res, err := tx.DB().NewQuery("DELETE FROM {{_node_publications}} WHERE name = {:n} OR id = {:n}").Bind(dbx.Params{"n": name}).Execute()
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nodeErr(404, "publication_not_found", "unknown publication")
		}
		return nodeAttachCapture(tx)
	})
	if err != nil {
		return nil, err
	}
	app.Logger().Info("node sharing: unpublished", "publication", name)
	return map[string]any{"publication": name, "state": "removed"}, nil
}

// nodeSequence assigns sequence numbers to the committed changes of a publication.
func nodeSequence(app core.App, publication string) error {
	return app.RunInTransaction(func(tx core.App) error {
		var head int64
		if err := tx.DB().NewQuery("SELECT head FROM {{_node_publications}} WHERE id = {:id} FOR UPDATE").
			Bind(dbx.Params{"id": publication}).Row(&head); err != nil {
			return err
		}
		// an item exists when it is still part of a published resource
		owners := []string{}
		if err := tx.DB().NewQuery("SELECT owner FROM {{_node_pub_resources}} WHERE publication = {:id}").
			Bind(dbx.Params{"id": publication}).Column(&owners); err != nil {
			return err
		}
		exists := `EXISTS (SELECT 1 FROM {{_mcp_memories}} m JOIN {{_node_pub_resources}} r
			ON r.publication = {:id} AND r.owner = m.owner WHERE m.id = i.item)`
		for _, owner := range owners {
			if !strings.HasPrefix(owner, nodeCollectionPrefix) {
				continue
			}
			c, err := tx.FindCollectionByNameOrId(strings.TrimPrefix(owner, nodeCollectionPrefix))
			if err != nil || !nodeTableRegex.MatchString(c.Name) || !nodeCidRegex.MatchString(c.Id) {
				continue // deleted: its items become deletions
			}
			prefix := "c:" + c.Id + ":"
			exists += " OR (starts_with(i.item, '" + prefix + "') AND EXISTS (SELECT 1 FROM {{" + c.Name +
				"}} t WHERE t.id = substr(i.item, " + strconv.Itoa(len(prefix)+1) + ")))"
		}
		if _, err := tx.DB().NewQuery(`
			WITH d AS (DELETE FROM {{_node_dirty}} WHERE publication = {:id} RETURNING item, n),
			i AS (SELECT item, MAX(n) AS n FROM d GROUP BY item)
			INSERT INTO {{_node_log}} (publication, item, seq, deleted)
			SELECT {:id}, i.item, {:head} + row_number() OVER (ORDER BY i.n), NOT (` + exists + `)
			FROM i
			ON CONFLICT (publication, item) DO UPDATE SET seq = excluded.seq, deleted = excluded.deleted`).
			Bind(dbx.Params{"id": publication, "head": head}).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`UPDATE {{_node_publications}} SET head = GREATEST(head,
			COALESCE((SELECT MAX(seq) FROM {{_node_log}} WHERE publication = {:id}), 0)) WHERE id = {:id}`).
			Bind(dbx.Params{"id": publication}).Execute()
		return err
	})
}

// -------------------------------------------------------------------
// Serving changes
// -------------------------------------------------------------------

// nodeItem is the content of a memory as it travels between nodes.
type nodeItem struct {
	Namespace      string          `json:"namespace"`
	Path           string          `json:"path"`
	Title          string          `json:"title"`
	Content        string          `json:"content"`
	Tags           json.RawMessage `json:"tags"`
	Metadata       json.RawMessage `json:"metadata"`
	Properties     json.RawMessage `json:"properties"`
	Links          json.RawMessage `json:"links"`
	Embedding      string          `json:"embedding,omitempty"`
	EmbeddingModel string          `json:"embeddingModel,omitempty"`
}

type nodeBlobRef struct {
	SHA  string `json:"sha256"`
	Size int    `json:"size"`
}

type nodeChange struct {
	Seq     int64           `json:"seq"`
	Id      string          `json:"id"`
	Deleted bool            `json:"deleted,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Blob    *nodeBlobRef    `json:"blob,omitempty"`
}

type nodeBatch struct {
	Epoch    string       `json:"epoch"`
	Next     int64        `json:"next"`
	Head     int64        `json:"head"`
	Stamp    string       `json:"stamp"`
	UpToDate bool         `json:"upToDate"`
	Schema   string       `json:"schema"`
	Changes  []nodeChange `json:"changes"`
}

// nodeLoadRaw returns the JSON of an item, nil when it is gone, no longer published or not selected.
func nodeLoadRaw(app core.App, publication, key string, only []string) (raw json.RawMessage, skip bool, err error) {
	if strings.HasPrefix(key, "c:") {
		raw, err = nodeLoadRecord(app, publication, key)
		return raw, false, err
	}
	item, owner, err := nodeLoadItem(app, publication, key)
	if err != nil || item == nil {
		return nil, false, err
	}
	if len(only) > 0 && !slices.Contains(only, owner) {
		return nil, true, nil
	}
	raw, err = json.Marshal(item)
	return raw, false, err
}

type nodeMemoryRow struct {
	Id             string `db:"id"`
	Namespace      string `db:"namespace"`
	Path           string `db:"path"`
	Title          string `db:"title"`
	Content        string `db:"content"`
	Tags           string `db:"tags"`
	Metadata       string `db:"metadata"`
	Properties     string `db:"properties"`
	Links          string `db:"links"`
	Embedding      string `db:"embedding"`
	EmbeddingModel string `db:"embeddingModel"`
	Owner          string `db:"owner"`
}

func (row *nodeMemoryRow) item() *nodeItem {
	return &nodeItem{
		Namespace: row.Namespace, Path: row.Path, Title: row.Title, Content: row.Content,
		Tags: json.RawMessage(row.Tags), Metadata: json.RawMessage(row.Metadata),
		Properties: json.RawMessage(row.Properties), Links: json.RawMessage(row.Links),
		Embedding: row.Embedding, EmbeddingModel: row.EmbeddingModel,
	}
}

const nodeMemorySelect = `SELECT m.id, m.owner, m.namespace, m.path, m.title, m.content, m.tags::text AS tags,
		(m.metadata - 'nodeSource')::text AS metadata, m.properties::text AS properties, m.links::text AS links,
		COALESCE(m.embedding::text, '') AS embedding, m.[[embeddingModel]]
	FROM {{_mcp_memories}} m JOIN {{_node_pub_resources}} r ON r.publication = {:p} AND r.owner = m.owner`

// nodeLoadItem returns nil when the memory is gone or no longer part of the publication.
func nodeLoadItem(app core.App, publication, id string) (*nodeItem, string, error) {
	row := nodeMemoryRow{}
	err := app.DB().NewQuery(nodeMemorySelect + " WHERE m.id = {:id}").Bind(dbx.Params{"p": publication, "id": id}).One(&row)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, "", nil
		}
		return nil, "", err
	}
	return row.item(), row.Owner, nil
}

// nodeAuthorizePublication loads a publication offered to the peer. Anything else is "revoked",
// so a peer can't probe what exists.
func nodeAuthorizePublication(app core.App, publication, peer string) (epoch string, head int64, err error) {
	err = app.DB().NewQuery(`SELECT p.epoch, p.head FROM {{_node_publications}} p
		JOIN {{_node_pub_peers}} pp ON pp.publication = p.id AND pp.peer = {:peer} WHERE p.id = {:id}`).
		Bind(dbx.Params{"id": publication, "peer": peer}).Row(&epoch, &head)
	if err != nil {
		return "", 0, nodeErr(403, "revoked", "not shared with this node")
	}
	return epoch, head, nil
}

func nodeChanges(app core.App, peer, publication, epoch string, cursor int64, stamp string, maxBytes int, only []string) (*nodeBatch, error) {
	if _, _, err := nodeAuthorizePublication(app, publication, peer); err != nil {
		return nil, err
	}
	if err := nodeSequence(app, publication); err != nil {
		return nil, err
	}
	currentEpoch, head, err := nodeAuthorizePublication(app, publication, peer)
	if err != nil {
		return nil, err
	}
	maxBytes = min(max(maxBytes, 16<<10), 1<<20)

	// The checkpoint stamp proves that the cursor was handed out by this database: after a restore from a backup the
	// stamp is unknown and the subscriber starts over.
	if cursor != 0 {
		var known int
		if err := app.DB().NewQuery("SELECT COUNT(*) FROM {{_node_checkpoints}} WHERE publication = {:id} AND seq = {:c} AND stamp = {:s}").
			Bind(dbx.Params{"id": publication, "c": cursor, "s": stamp}).Row(&known); err != nil {
			return nil, err
		}
		if epoch != currentEpoch || cursor > head || known == 0 {
			return nil, nodeErr(409, "resync_required", "the position is unknown, start again from 0")
		}
	}

	rows := []struct {
		Item    string `db:"item"`
		Seq     int64  `db:"seq"`
		Deleted bool   `db:"deleted"`
	}{}
	const page = 500
	if err := app.DB().NewQuery(`SELECT item, seq, deleted FROM {{_node_log}}
		WHERE publication = {:id} AND seq > {:cursor} ORDER BY seq LIMIT 500`).
		Bind(dbx.Params{"id": publication, "cursor": cursor}).All(&rows); err != nil {
		return nil, err
	}

	_, schemaHash, err := nodePublicationSchema(app, publication, only)
	if err != nil {
		return nil, err
	}
	batch := &nodeBatch{Schema: schemaHash, Epoch: currentEpoch, Head: head, Next: cursor, Changes: []nodeChange{}}
	keys := []string{}
	for _, row := range rows {
		if !row.Deleted {
			keys = append(keys, row.Item)
		}
	}
	loaded, skipped, err := nodeLoadRawMany(app, publication, keys, only)
	if err != nil {
		return nil, err
	}

	size, sent := 0, 0
	for _, row := range rows {
		change := nodeChange{Seq: row.Seq, Id: row.Item, Deleted: row.Deleted}
		if cid, ok := strings.CutPrefix(row.Item, "c:"); ok && len(only) > 0 {
			cid, _, _ = strings.Cut(cid, ":")
			if !slices.Contains(only, nodeCollectionPrefix+cid) {
				batch.Next = row.Seq
				sent++
				continue
			}
		}
		if !row.Deleted {
			raw := loaded[row.Item]
			switch {
			case skipped[row.Item]:
				batch.Next = row.Seq
				sent++
				continue
			case raw == nil:
				change.Deleted = true
			case len(raw) > maxBytes:
				// too large for one batch: fetched in resumable pieces
				change.Blob = &nodeBlobRef{SHA: nodeSHA(raw), Size: len(raw)}
				size += 200
			default:
				if size+len(raw) > maxBytes && len(batch.Changes) > 0 {
					row.Seq = 0
				} else {
					change.Data = raw
					size += len(raw)
				}
			}
		}
		if row.Seq == 0 {
			break
		}
		batch.Changes = append(batch.Changes, change)
		batch.Next = row.Seq
		sent++
		if size >= maxBytes {
			break
		}
	}
	batch.UpToDate = sent == len(rows) && len(rows) < page

	// one stamp per position, never overwritten, so that repeated or concurrent requests stay valid
	if batch.Next > 0 {
		if err := app.DB().NewQuery(`INSERT INTO {{_node_checkpoints}} (publication, seq, stamp) VALUES ({:id}, {:seq}, {:s})
			ON CONFLICT (publication, seq) DO UPDATE SET stamp = {{_node_checkpoints}}.stamp RETURNING stamp`).
			Bind(dbx.Params{"id": publication, "seq": batch.Next, "s": security.RandomString(20)}).Row(&batch.Stamp); err != nil {
			return nil, err
		}
	}

	return batch, nil
}

// -------------------------------------------------------------------
// Endpoints called by the peers
// -------------------------------------------------------------------

type nodeResponder struct {
	e     *core.RequestEvent
	self  *nodeIdentity
	peer  string
	nonce string
}

// reply sends a signed (and gzipped when accepted) JSON answer.
func (r *nodeResponder) reply(status int, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	h := r.e.Response.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set(nodeHeaderSignature, base64.RawURLEncoding.EncodeToString(
		ed25519.Sign(r.self.Private, nodeResponseString(status, r.self.Id, r.peer, r.nonce, raw))))

	if len(raw) > 1024 && strings.Contains(r.e.Request.Header.Get("Accept-Encoding"), "gzip") {
		buf := &bytes.Buffer{}
		zw := gzip.NewWriter(buf)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		raw = buf.Bytes()
		h.Set("Content-Encoding", "gzip")
	}
	r.e.Response.WriteHeader(status)
	_, err = r.e.Response.Write(raw)
	return err
}

func (r *nodeResponder) fail(err error) error {
	var ne *nodeError
	if !errors.As(err, &ne) {
		r.e.App.Logger().Error("node sharing request failed", "peer", r.peer, "error", err)
		ne = &nodeError{Status: 500, Code: "internal", Message: "internal error"}
	}
	return r.reply(ne.Status, map[string]any{"error": ne.Code, "message": ne.Message, "serverTime": time.Now().Unix()})
}

// nodeOnly is the selection of a subscriber (empty: everything offered).
func nodeOnly(q url.Values) []string {
	if v := q.Get("only"); v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

// nodeAuthenticate verifies the signature of a peer request with the given public key.
func nodeAuthenticate(e *core.RequestEvent, key ed25519.PublicKey, peerId string, body []byte) (*nodeResponder, error) {
	self, err := nodeLoadIdentity(e.App)
	if err != nil {
		return nil, e.NotFoundError("", nil)
	}
	h := e.Request.Header
	ts, nonce := h.Get(nodeHeaderTime), h.Get(nodeHeaderNonce)
	sig, _ := base64.RawURLEncoding.DecodeString(h.Get(nodeHeaderSignature))
	if len(nonce) < 16 || len(nonce) > 64 ||
		!ed25519.Verify(key, nodeRequestString(e.Request.Method, e.Request.URL.RequestURI(), peerId, self.Id, ts, nonce, body), sig) {
		return nil, e.UnauthorizedError("Invalid node signature.", nil)
	}

	r := &nodeResponder{e: e, self: self, peer: peerId, nonce: nonce}

	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || time.Since(time.Unix(seconds, 0)).Abs() > nodeClockSkew {
		return nil, r.fail(nodeErr(401, "clock_skew", "the request time is outside the accepted window"))
	}

	// used nonces are stored so that a restart or another instance of a cluster doesn't reopen the replay window
	res, err := e.App.DB().NewQuery("INSERT INTO {{_node_nonces}} (peer, nonce) VALUES ({:p}, {:n}) ON CONFLICT DO NOTHING").
		Bind(dbx.Params{"p": peerId, "n": nonce}).Execute()
	if err != nil {
		return nil, r.fail(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, r.fail(nodeErr(401, "replayed_request", "this request was already received"))
	}
	if time.Now().UnixNano()%64 == 0 { // prune from time to time
		_, _ = e.App.DB().NewQuery("DELETE FROM {{_node_nonces}} WHERE created < now() - interval '15 minutes'").Execute()
	}

	return r, nil
}

func nodeReadBody(e *core.RequestEvent) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(e.Request.Body, nodeMaxRequestBody+1))
	if err != nil || len(body) > nodeMaxRequestBody {
		return nil, e.BadRequestError("Invalid request body.", nil)
	}
	return body, nil
}

// nodePeerHandler authenticates a paired node. Unless allowInactive, the pairing must be approved.
func nodePeerHandler(allowInactive bool, handler func(r *nodeResponder, peer *nodePeer) (any, error)) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		id := e.Request.Header.Get(nodeHeaderId)
		peer := &nodePeer{}
		if len(id) > 40 || e.App.DB().NewQuery("SELECT "+nodePeerColumns+" FROM {{_node_peers}} WHERE id = {:id}").
			Bind(dbx.Params{"id": id}).One(peer) != nil {
			return e.UnauthorizedError("Unknown node.", nil)
		}
		key, err := nodeParseKey(peer.PublicKey)
		if err != nil {
			return e.UnauthorizedError("Unknown node.", nil)
		}
		body, err := nodeReadBody(e)
		if err != nil {
			return err
		}
		r, err := nodeAuthenticate(e, key, peer.Id, body)
		if r == nil {
			return err
		}
		if !allowInactive && (peer.Status != "active" || !nodeAllowed(peer.Id)) {
			code := "revoked"
			if peer.Status == "pending" {
				code = "not_approved"
			}
			return r.fail(nodeErr(403, code, "the pairing is not active"))
		}
		_, _ = e.App.DB().NewQuery("UPDATE {{_node_peers}} SET last_contact = now() WHERE id = {:id}").Bind(dbx.Params{"id": peer.Id}).Execute()

		// the peer is back: don't wait for the end of a backoff to sync from it
		if res, err := e.App.DB().NewQuery("UPDATE {{_node_subscriptions}} SET next_run = now() WHERE peer = {:id} AND state = 'unreachable' AND next_run > now() + interval '2 seconds'").
			Bind(dbx.Params{"id": peer.Id}).Execute(); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				nodeWake(e.App)
			}
		}

		out, err := handler(r, peer)
		if err != nil {
			return r.fail(err)
		}
		return r.reply(http.StatusOK, out)
	}
}

// nodeHandlePair receives the join request of the node that got one of our invites.
func nodeHandlePair(e *core.RequestEvent) error {
	body, err := nodeReadBody(e)
	if err != nil {
		return err
	}
	req := nodePairRequest{}
	if json.Unmarshal(body, &req) != nil {
		return e.BadRequestError("Invalid request.", nil)
	}
	key, err := nodeParseKey(req.PublicKey)
	if err != nil || nodeIdFromKey(key) != e.Request.Header.Get(nodeHeaderId) {
		return e.UnauthorizedError("Unknown node.", nil)
	}
	// anyone can sign with a new key: nothing is stored unless an open invite is named
	var open int
	if err := e.App.DB().NewQuery("SELECT COUNT(*) FROM {{_node_invites}} WHERE id = {:id} AND NOT used AND expires > now() AND attempts < 5").
		Bind(dbx.Params{"id": req.Invite}).Row(&open); err != nil || open == 0 {
		// signed, so that the joiner can trust the reason; signing stores nothing
		self, err := nodeLoadIdentity(e.App)
		if err != nil {
			return e.NotFoundError("", nil)
		}
		refused := &nodeResponder{e: e, self: self, peer: e.Request.Header.Get(nodeHeaderId), nonce: e.Request.Header.Get(nodeHeaderNonce)}
		return refused.fail(nodeErr(403, "invite_expired", "the invite is unknown, used or expired"))
	}
	r, err := nodeAuthenticate(e, key, nodeIdFromKey(key), body)
	if r == nil {
		return err
	}

	out, err := func() (any, error) {
		invalid := nodeErr(403, "invite_expired", "the invite is unknown, used or expired")

		// every attempt counts, the invite dies after a few failed ones
		var sealed string
		var offered nodeDirection
		if err := e.App.DB().NewQuery(`UPDATE {{_node_invites}} SET attempts = attempts + 1
			WHERE id = {:id} AND NOT used AND expires > now() AND attempts < 5 RETURNING secret, can_send, can_receive`).
			Bind(dbx.Params{"id": req.Invite}).Row(&sealed, &offered.Send, &offered.Receive); err != nil {
			return nil, invalid
		}
		encKey, err := nodeEncryptionKey(e.App)
		if err != nil {
			return nil, err
		}
		secret, err := security.Decrypt(sealed, encKey)
		if err != nil {
			return nil, err
		}
		mac, _ := base64.RawURLEncoding.DecodeString(req.MAC)
		if !hmac.Equal(mac, nodePairMAC(secret, req.Invite, r.self.Public, key, req.URL)) {
			return nil, invalid
		}
		peerId := nodeIdFromKey(key)
		if !nodeAllowed(peerId) {
			return nil, nodeErr(403, "peer_not_allowed", "this node is not allowed here")
		}
		url := ""
		if req.URL != "" {
			url, _ = nodeValidateURL(req.URL)
		}
		alias := req.Alias
		if !nodeAliasRegex.MatchString(alias) {
			alias = "node"
		}
		// the joiner chose an alias for us; ours for it is derived from its host name
		if u := strings.TrimPrefix(strings.TrimPrefix(url, "https://"), "http://"); u != "" {
			host := strings.ToLower(strings.NewReplacer(".", "-", ":", "-", "/", "-").Replace(u))
			if len(host) > 32 {
				host = host[:32]
			}
			if nodeAliasRegex.MatchString(host) {
				alias = host
			}
		} else {
			alias = "node-" + peerId[2:8]
		}

		wanted, err := nodeParseDirection(req.Direction)
		if err != nil {
			return nil, err
		}
		agreed := offered.and(wanted.mirrored())
		if !agreed.Send && !agreed.Receive {
			return nil, nodeErr(400, "direction_mismatch", "nothing is allowed by both sides")
		}

		res, err := e.App.DB().NewQuery("UPDATE {{_node_invites}} SET used = TRUE WHERE id = {:id} AND NOT used").
			Bind(dbx.Params{"id": req.Invite}).Execute()
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, invalid
		}
		peer := &nodePeer{
			Id: peerId, Alias: alias, URL: url, PublicKey: req.PublicKey, Send: agreed.Send, Receive: agreed.Receive,
			Status: "pending", Direction: "invited", Code: nodeVerificationCode(secret, r.self.Public, key),
		}
		if err := nodeSavePeer(e.App, peer); err != nil {
			return nil, err
		}
		e.App.Logger().Warn("node sharing: a node asks to pair and waits for approval", "peer", peer.Id, "alias", peer.Alias, "url", url)
		return map[string]any{"status": "pending"}, nil
	}()
	if err != nil {
		return r.fail(err)
	}
	return r.reply(http.StatusOK, out)
}

func bindNodeSyncPeerRoutes(app core.App, routes func(method, path string, handler func(*core.RequestEvent) error)) {
	routes(http.MethodPost, "/pair", nodeHandlePair)

	routes(http.MethodGet, "/status", nodePeerHandler(true, func(r *nodeResponder, peer *nodePeer) (any, error) {
		return map[string]any{"status": peer.Status, "send": peer.Send, "receive": peer.Receive}, nil
	}))

	routes(http.MethodPost, "/disconnect", nodePeerHandler(true, func(r *nodeResponder, peer *nodePeer) (any, error) {
		if peer.Status == "disconnected" {
			return map[string]any{"status": "disconnected"}, nil
		}
		r.e.App.Logger().Info("node sharing: the peer disconnected", "peer", peer.Id, "alias", peer.Alias)
		return map[string]any{"status": "disconnected"}, nodeDisconnectLocal(r.e.App, peer.Id)
	}))

	routes(http.MethodGet, "/offers", nodePeerHandler(false, func(r *nodeResponder, peer *nodePeer) (any, error) {
		if !peer.Send {
			return nil, nodeErr(403, "revoked", "the pairing doesn't allow this direction")
		}
		offers := []struct {
			Id        string           `db:"id" json:"publication"`
			Name      string           `db:"name" json:"name"`
			Resources []map[string]any `db:"-" json:"resources"`
		}{}
		err := r.e.App.DB().NewQuery(`SELECT p.id, p.name FROM {{_node_publications}} p
			JOIN {{_node_pub_peers}} pp ON pp.publication = p.id AND pp.peer = {:peer} ORDER BY p.name`).
			Bind(dbx.Params{"peer": peer.Id}).All(&offers)
		if err != nil {
			return nil, err
		}
		for i := range offers {
			owners := []string{}
			if err := r.e.App.DB().NewQuery("SELECT owner FROM {{_node_pub_resources}} WHERE publication = {:id} ORDER BY owner").
				Bind(dbx.Params{"id": offers[i].Id}).Column(&owners); err != nil {
				return nil, err
			}
			for _, owner := range owners {
				name := owner
				if cid, ok := strings.CutPrefix(owner, nodeCollectionPrefix); ok {
					if c, err := r.e.App.FindCollectionByNameOrId(cid); err == nil {
						name = nodeCollectionPrefix + c.Name
					}
				} else if sid := mcpSpaceIdFromOwner(owner); sid != "" {
					if s, err := mcpLoadSpace(r.e.App, sid); err == nil {
						name = mcpSpaceOwnerPrefix + s.Name
					}
				} else if owner == "" {
					name = "public"
				} else {
					name = "own"
				}
				offers[i].Resources = append(offers[i].Resources, map[string]any{"resource": owner, "name": name})
			}
		}
		return map[string]any{"offers": offers}, nil
	}))

	routes(http.MethodGet, "/publications/{id}/changes", nodePeerHandler(false, func(r *nodeResponder, peer *nodePeer) (any, error) {
		q := r.e.Request.URL.Query()
		cursor, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
		maxBytes, _ := strconv.Atoi(q.Get("maxBytes"))
		if !peer.Send {
			return nil, nodeErr(403, "revoked", "the pairing doesn't allow this direction")
		}
		return nodeChanges(r.e.App, peer.Id, r.e.Request.PathValue("id"), q.Get("epoch"), max(cursor, 0), q.Get("stamp"), maxBytes, nodeOnly(q))
	}))

	routes(http.MethodGet, "/publications/{id}/schema", nodePeerHandler(false, func(r *nodeResponder, peer *nodePeer) (any, error) {
		publication := r.e.Request.PathValue("id")
		if _, _, err := nodeAuthorizePublication(r.e.App, publication, peer.Id); err != nil {
			return nil, err
		}
		schema, hash, err := nodePublicationSchema(r.e.App, publication, nodeOnly(r.e.Request.URL.Query()))
		return map[string]any{"collections": schema, "hash": hash}, err
	}))

	// a piece of an item that is too large for a batch
	routes(http.MethodGet, "/publications/{id}/items/{item}", nodePeerHandler(false, func(r *nodeResponder, peer *nodePeer) (any, error) {
		publication := r.e.Request.PathValue("id")
		if _, _, err := nodeAuthorizePublication(r.e.App, publication, peer.Id); err != nil {
			return nil, err
		}
		q := r.e.Request.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		length, _ := strconv.Atoi(q.Get("length"))
		raw, _, err := nodeLoadRaw(r.e.App, publication, r.e.Request.PathValue("item"), nil)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, nodeErr(409, "item_changed", "the item changed")
		}
		if nodeSHA(raw) != q.Get("sha") || offset < 0 || offset >= len(raw) {
			return nil, nodeErr(409, "item_changed", "the item changed")
		}
		end := min(offset+min(max(length, 4<<10), 1<<20), len(raw))
		return map[string]any{"offset": offset, "data": []byte(raw[offset:end])}, nil
	}))
}
