package apis

// Node sharing, subscriber side: subscriptions, the sync worker, applying changes with a three-way merge and
// resolving conflicts. The worker only ever updates or deletes the rows listed in _node_copies, which it created.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

const (
	nodeMaxItemBytes    = 4 << 20
	nodeMaxCopyItems    = 200000
	nodeWorkers         = 4
	nodeMaxBackoff      = 5 * time.Minute
	nodeLeaseSeconds    = 30
	nodeDeleteGuardMax  = 100
	nodeDeleteGuardMin  = 10
	nodeDeletedLocally  = "deleted"
	nodeSourceMetaField = "nodeSource"
)

// nodeFields are the merged fields of a memory.
var nodeFields = []string{"namespace", "path", "title", "content", "tags", "metadata", "properties", "links"}

type nodeSubscription struct {
	Id           string `db:"id" json:"subscription"`
	Peer         string `db:"peer" json:"peer"`
	Alias        string `db:"alias" json:"alias"`
	Publication  string `db:"publication" json:"publication"`
	Name         string `db:"name" json:"name"`
	Space        string `db:"space" json:"space"`
	SpaceName    string `db:"space_name" json:"spaceName"`
	Editable     bool   `db:"editable" json:"editable"`
	State        string `db:"state" json:"state"`
	Epoch        string `db:"epoch" json:"-"`
	Cursor       int64  `db:"cursor" json:"cursor"`
	Stamp        string `db:"stamp" json:"-"`
	Head         int64  `db:"head" json:"head"`
	Generation   int    `db:"generation" json:"-"`
	Resync       bool   `db:"resync" json:"resyncing"`
	BatchBytes   int    `db:"batch_bytes" json:"-"`
	Failures     int    `db:"failures" json:"failures"`
	LastSync     string `db:"last_sync" json:"lastSync"`
	LastError    string `db:"last_error" json:"lastError"`
	AllowDeletes bool   `db:"allow_deletes" json:"-"`
	Selected     string `db:"selected" json:"-"`
	SchemaHash   string `db:"schema_hash" json:"-"`
}

func nodeOnlyQuery(sub *nodeSubscription) url.Values {
	q := url.Values{}
	if sub.Selected != "" {
		q.Set("only", sub.Selected)
	}
	return q
}

const nodeSubscriptionQuery = `SELECT s.id, s.peer, COALESCE(p.alias, '') AS alias, s.publication, s.name, s.space,
	COALESCE(sp.name, '') AS space_name, s.editable, s.state, s.epoch, s.cursor, s.stamp, s.head, s.generation, s.resync,
	s.selected, s.schema_hash, s.batch_bytes, s.failures, COALESCE(s.last_sync::text, '') AS last_sync, s.last_error, s.allow_deletes
	FROM {{_node_subscriptions}} s
	LEFT JOIN {{_node_peers}} p ON p.id = s.peer
	LEFT JOIN {{_mcp_spaces}} sp ON sp.id = s.space`

func nodeFindSubscription(app core.App, ref string) (*nodeSubscription, error) {
	s := &nodeSubscription{}
	err := app.DB().NewQuery(nodeSubscriptionQuery + " WHERE s.id = {:ref} OR s.space = {:ref} OR sp.name = {:ref} LIMIT 1").
		Bind(dbx.Params{"ref": strings.TrimSpace(ref)}).One(s)
	if err != nil {
		return nil, nodeErr(404, "subscription_not_found", "unknown subscription "+strconv.Quote(ref))
	}
	return s, nil
}

func (s *nodeSubscription) status(app core.App) map[string]any {
	var items, conflicts int
	_ = app.DB().NewQuery("SELECT COUNT(*), COUNT(conflict) FROM {{_node_copies}} WHERE subscription = {:id}").
		Bind(dbx.Params{"id": s.Id}).Row(&items, &conflicts)

	collections := []string{}
	if rows, err := nodeCopyCollections(app, s.Id); err == nil {
		for _, row := range rows {
			if c, err := app.FindCollectionByNameOrId(row.LocalId); err == nil {
				collections = append(collections, c.Name)
			}
		}
	}

	next := "Read the copy with memory_search (space " + strconv.Quote(s.SpaceName) + ") or records_list."
	switch {
	case s.State == "paused":
		next = "Check lastError, then node_share action confirm to apply, or unsubscribe."
	case s.State == "revoked":
		next = "The sharing ended. The copy is kept; unsubscribe with purge=true deletes it."
	case s.State == "unreachable":
		next = "It retries automatically; node_share action sync retries now."
	case s.State == "syncing" || s.State == "resyncing":
		next = "Call node_share action status again in a moment."
	case conflicts > 0:
		next = "node_share action conflicts, then resolve."
	}

	raw, _ := json.Marshal(s)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	out["items"] = items
	out["conflicts"] = conflicts
	out["collections"] = collections
	out["lag"] = max(s.Head-s.Cursor, 0)
	out["live"] = s.State != "revoked" && s.State != "stopped"
	out["nextStep"] = next
	return out
}

func nodeOffers(ctx context.Context, app core.App, ref string) (map[string]any, error) {
	peer, err := nodeFindPeer(app, ref)
	if err != nil {
		return nil, err
	}
	nodeRefreshPeer(ctx, app, peer)
	if peer.Status != "active" {
		return nil, nodeErr(400, "not_approved", "the pairing with "+peer.Alias+" is "+peer.Status)
	}
	out := map[string]any{}
	if err := nodeCall(ctx, app, peer, http.MethodGet, "/offers", nil, &out); err != nil {
		return nil, err
	}
	out["nextStep"] = "node_share action subscribe with peer and publication."
	return out, nil
}

// nodeSubscribe creates the copy (a new memory space) and starts syncing. Subscribing again to the same
// publication of the same node reuses the copy and resynchronizes it.
func nodeSubscribe(ctx context.Context, app core.App, ref, publication string, resources []string, superuserId string, editable bool) (map[string]any, error) {
	peer, err := nodeFindPeer(app, ref)
	if err != nil {
		return nil, err
	}
	nodeRefreshPeer(ctx, app, peer)
	if peer.Status != "active" {
		return nil, nodeErr(400, "not_approved", "the pairing with "+peer.Alias+" is "+peer.Status)
	}
	if !peer.Receive {
		return nil, nodeErr(400, "direction_not_allowed", "the pairing with "+peer.Alias+" doesn't allow receiving from it")
	}
	offers := struct {
		Offers []struct {
			Id        string `json:"publication"`
			Name      string `json:"name"`
			Resources []struct {
				Resource string `json:"resource"`
				Name     string `json:"name"`
			} `json:"resources"`
		} `json:"offers"`
	}{}
	if err := nodeCall(ctx, app, peer, http.MethodGet, "/offers", nil, &offers); err != nil {
		return nil, err
	}
	remoteId, name := "", ""
	selected := []string{}
	hasMemory := false
	for _, o := range offers.Offers {
		if o.Id != publication && o.Name != publication {
			continue
		}
		remoteId, name = o.Id, o.Name
		for _, wanted := range resources {
			found := false
			for _, r := range o.Resources {
				if r.Name == wanted || r.Resource == wanted && wanted != "" {
					if strings.ContainsAny(r.Resource, ",") {
						continue
					}
					selected, found = append(selected, r.Resource), true
				}
			}
			if !found {
				return nil, nodeErr(404, "resource_not_found", "the publication doesn't offer "+strconv.Quote(wanted))
			}
		}
		for _, r := range o.Resources {
			if !strings.HasPrefix(r.Resource, nodeCollectionPrefix) && (len(resources) == 0 || slices.Contains(selected, r.Resource)) {
				hasMemory = true
			}
		}
	}
	// "public" memories have an empty owner key, which can't be part of the comma separated filter
	if slices.Contains(selected, "") {
		return nil, nodeErr(400, "invalid_resource", `"public" can't be selected on its own; subscribe to the whole publication`)
	}
	only := strings.Join(selected, ",")
	if remoteId == "" || !nodeIdRegex.MatchString(remoteId) || !nodeAliasRegex.MatchString(name) {
		return nil, nodeErr(404, "publication_not_found", "the peer doesn't offer "+strconv.Quote(publication))
	}

	var id string
	_ = app.DB().NewQuery("SELECT id FROM {{_node_subscriptions}} WHERE peer = {:p} AND publication = {:pub}").
		Bind(dbx.Params{"p": peer.Id, "pub": remoteId}).Row(&id)

	if id != "" {
		if _, err := app.DB().NewQuery(`UPDATE {{_node_subscriptions}} SET state = 'syncing', cursor = 0, stamp = '', epoch = '',
			generation = generation + 1, resync = TRUE, failures = 0, next_run = now(), last_error = '', schema_hash = '',
			selected = {:sel} WHERE id = {:id}`).
			Bind(dbx.Params{"id": id, "sel": only}).Execute(); err != nil {
			return nil, err
		}
	} else {
		id = "sub_" + security.RandomString(15)
		err := app.RunInTransaction(func(tx core.App) error {
			spaceId := ""
			if hasMemory {
				var err error
				if spaceId, err = nodeCreateSpace(tx, peer, name, superuserId); err != nil {
					return err
				}
			}
			_, err := tx.DB().NewQuery(`INSERT INTO {{_node_subscriptions}} (id, peer, publication, name, space, editable, state, selected)
				VALUES ({:id}, {:p}, {:pub}, {:n}, {:s}, {:e}, 'syncing', {:sel})`).Bind(dbx.Params{
				"id": id, "p": peer.Id, "pub": remoteId, "n": name, "s": spaceId, "e": editable, "sel": only,
			}).Execute()
			return err
		})
		if err != nil {
			return nil, err
		}
	}

	app.Logger().Info("node sharing: subscribed", "subscription", id, "peer", peer.Id, "publication", remoteId)
	nodeWake(app)

	sub, err := nodeFindSubscription(app, id)
	if err != nil {
		return nil, err
	}
	return sub.status(app), nil
}

// nodeCreateSpace creates the memory space of a copy: a copy is never written into an existing one, whatever
// its name.
func nodeCreateSpace(tx core.App, peer *nodePeer, publication, superuserId string) (string, error) {
	base := "peer:" + peer.Alias + "/" + publication
	name := base
	for i := 2; ; i++ {
		if _, err := mcpLoadSpace(tx, name); err != nil {
			break
		}
		name = base + "_" + strconv.Itoa(i)
	}
	var id string
	if err := tx.DB().NewQuery(`INSERT INTO {{_mcp_spaces}} (name, description, owner, [[ownerCollection]])
		VALUES ({:n}, {:d}, {:o}, '_superusers') RETURNING id`).Bind(dbx.Params{
		"n": name, "d": "Copy of " + publication + " from node " + peer.Id, "o": superuserId,
	}).Row(&id); err != nil {
		return "", err
	}
	_, err := tx.DB().NewQuery(`INSERT INTO {{_mcp_space_members}} (space, member, [[memberCollection]], role, status)
		VALUES ({:s}, {:m}, '_superusers', 'owner', 'active')`).Bind(dbx.Params{"s": id, "m": superuserId}).Execute()
	return id, err
}

// -------------------------------------------------------------------
// Sync
// -------------------------------------------------------------------

var nodeRunning sync.Map

var (
	errNodeStale  = errors.New("the subscription changed during the sync")
	errNodeNoCopy = errors.New("the copy space was deleted")
)

// nodeRunSubscription pulls and applies batches until the copy is up to date or something stops it.
func nodeRunSubscription(ctx context.Context, app core.App, id string) {
	// one run per subscription at a time
	key := fmt.Sprintf("%p/%s", app, id)
	if _, running := nodeRunning.LoadOrStore(key, true); running {
		return
	}
	defer nodeRunning.Delete(key)

	// A short lease, renewed while running: after a crash or a kill the subscription is picked up again quickly.
	renew := func() {
		_, _ = app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET next_run = now() + ({:s} * interval '1 second') WHERE id = {:id} AND next_run <= now() + ({:s} * interval '1 second')").
			Bind(dbx.Params{"id": id, "s": nodeLeaseSeconds}).Execute()
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(nodeLeaseSeconds * time.Second / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				renew()
			}
		}
	}()
	// (waits for the renewal to end, so that it can't overwrite the schedule written by a failure)
	stopLease := sync.OnceFunc(func() { close(done); <-stopped })
	defer stopLease()

	for i := 0; i < 1000 && ctx.Err() == nil; i++ {
		sub, err := nodeFindSubscription(app, id)
		if err != nil || sub.State == "paused" || sub.State == "revoked" || sub.State == "stopped" {
			return
		}
		more, err := nodeSyncStep(ctx, app, sub)
		if errors.Is(err, errNodeStale) {
			return
		}
		if err != nil {
			stopLease()
			nodeSyncFailed(app, sub, err)
			return
		}
		if !more {
			return
		}
		// keep the claim while there is more to fetch
		renew()
	}
}

func nodeSyncFailed(app core.App, sub *nodeSubscription, err error) {
	params := dbx.Params{"id": sub.Id, "err": err.Error()}
	var ne *nodeError
	switch {
	case errors.As(err, &ne) && ne.Code == "resync_required":
		_, _ = app.DB().NewQuery(`UPDATE {{_node_subscriptions}} SET cursor = 0, stamp = '', epoch = '', generation = generation + 1,
			resync = TRUE, state = 'resyncing', next_run = now(), last_error = {:err} WHERE id = {:id}`).Bind(params).Execute()
		nodeWake(app)
		return
	case errors.As(err, &ne) && ne.Code == "revoked":
		_, _ = app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET state = 'revoked', last_error = {:err} WHERE id = {:id}").
			Bind(params).Execute()
		return
	case errors.Is(err, errNodeNoCopy):
		_, _ = app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET state = 'stopped', last_error = {:err} WHERE id = {:id}").
			Bind(params).Execute()
		return
	}

	// exponential backoff with jitter and smaller batches on a bad link
	delay := min(time.Second<<min(sub.Failures, 10), nodeMaxBackoff)
	delay += time.Duration(time.Now().UnixNano() % int64(delay/5+1))
	params["delay"] = delay.Milliseconds()
	params["bytes"] = max(sub.BatchBytes/2, 16<<10)
	_, _ = app.DB().NewQuery(`UPDATE {{_node_subscriptions}} SET state = 'unreachable', failures = failures + 1, batch_bytes = {:bytes},
		next_run = now() + ({:delay} * interval '1 millisecond'), last_error = {:err} WHERE id = {:id}`).Bind(params).Execute()
}

func nodeSyncStep(ctx context.Context, app core.App, sub *nodeSubscription) (bool, error) {
	peer, err := nodeFindPeer(app, sub.Peer)
	if err != nil || peer.Status != "active" {
		return false, &nodeError{Status: 403, Code: "revoked", Message: "the pairing is not active"}
	}
	if !peer.Receive {
		return false, &nodeError{Status: 403, Code: "revoked", Message: "the pairing doesn't allow receiving"}
	}
	if sub.Space != "" {
		if _, err := mcpLoadSpace(app, sub.Space); err != nil {
			return false, errNodeNoCopy
		}
	}

	query := nodeOnlyQuery(sub)
	query.Set("cursor", strconv.FormatInt(sub.Cursor, 10))
	query.Set("stamp", sub.Stamp)
	query.Set("epoch", sub.Epoch)
	query.Set("maxBytes", strconv.Itoa(sub.BatchBytes))

	batch := &nodeBatch{}
	if err := nodeCall(ctx, app, peer, http.MethodGet, "/publications/"+sub.Publication+"/changes?"+query.Encode(), nil, batch); err != nil {
		return false, err
	}
	if batch.Next < sub.Cursor || (batch.Next == sub.Cursor && !batch.UpToDate) || batch.Head < 0 {
		return false, errors.New("invalid batch from the peer")
	}
	if batch.Schema != sub.SchemaHash {
		reread, err := nodeSyncSchema(ctx, app, peer, sub)
		if err != nil {
			return false, err
		}
		if reread {
			return false, &nodeError{Status: 409, Code: "resync_required", Message: "the schema of the source changed"}
		}
	}

	// fetch the large items first, keeping the received pieces for the next attempt
	for i := range batch.Changes {
		c := &batch.Changes[i]
		if c.Blob == nil {
			continue
		}
		data, err := nodeFetchLarge(ctx, app, peer, sub, c.Id, c.Blob)
		if err != nil {
			var ne *nodeError
			if errors.As(err, &ne) && ne.Code == "item_changed" {
				_, _ = app.DB().NewQuery("DELETE FROM {{_node_staging}} WHERE subscription = {:s} AND remote_id = {:r}").
					Bind(dbx.Params{"s": sub.Id, "r": c.Id}).Execute()
			}
			return false, err
		}
		c.Data = data
	}

	paused := ""
	err = app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("SELECT set_config('bosbase.node_sync', 'on', true)").Execute(); err != nil {
			return err
		}
		var cursor int64
		var generation int
		var state string
		if err := tx.DB().NewQuery("SELECT cursor, generation, state FROM {{_node_subscriptions}} WHERE id = {:id} FOR UPDATE").
			Bind(dbx.Params{"id": sub.Id}).Row(&cursor, &generation, &state); err != nil {
			return err
		}
		if cursor != sub.Cursor || generation != sub.Generation || state == "revoked" || state == "stopped" {
			return errNodeStale
		}

		var total int
		if err := tx.DB().NewQuery("SELECT COUNT(*) FROM {{_node_copies}} WHERE subscription = {:id}").
			Bind(dbx.Params{"id": sub.Id}).Row(&total); err != nil {
			return err
		}
		if total += len(batch.Changes); total > nodeMaxCopyItems+len(batch.Changes) {
			return errors.New("quota_exceeded: the publication is too large")
		}
		if err := nodeApplyBatch(tx, sub, peer, batch.Changes); err != nil {
			return fmt.Errorf("apply: %w", err)
		}

		if batch.UpToDate {
			var err error
			if paused, err = nodeApplyDeletes(tx, sub, peer); err != nil {
				return err
			}
		}

		newState := "syncing"
		switch {
		case paused != "":
			newState = "paused"
		case batch.UpToDate:
			newState = "idle"
		case sub.Resync:
			newState = "resyncing"
		}
		_, err := tx.DB().NewQuery(`UPDATE {{_node_subscriptions}} SET cursor = {:c}, stamp = {:stamp}, epoch = {:epoch}, head = {:head},
			state = {:state}, resync = {:resync}, failures = 0, batch_bytes = LEAST(batch_bytes * 2, 1048576), last_error = {:err},
			last_sync = now(), next_run = now() + ({:interval} * interval '1 second') WHERE id = {:id}`).Bind(dbx.Params{
			"id": sub.Id, "c": batch.Next, "stamp": batch.Stamp, "epoch": batch.Epoch, "head": batch.Head, "state": newState,
			"resync": sub.Resync && (!batch.UpToDate || paused != ""), "err": paused, "interval": nodeInterval(),
		}).Execute()
		return err
	})
	if err != nil {
		return false, err
	}

	return !batch.UpToDate && paused == "", nil
}

// nodeFetchLarge downloads an item piece by piece; the pieces survive restarts and dropped connections.
func nodeFetchLarge(ctx context.Context, app core.App, peer *nodePeer, sub *nodeSubscription, id string, blob *nodeBlobRef) (json.RawMessage, error) {
	if !nodeIdRegex.MatchString(id) || blob.Size <= 0 || blob.Size > nodeMaxItemBytes {
		return nil, errors.New("invalid or too large item from the peer")
	}
	key := dbx.Params{"s": sub.Id, "r": id, "sha": blob.SHA, "size": blob.Size}
	if _, err := app.DB().NewQuery(`INSERT INTO {{_node_staging}} (subscription, remote_id, sha, size, data) VALUES ({:s}, {:r}, {:sha}, {:size}, ''::bytea)
		ON CONFLICT (subscription, remote_id) DO UPDATE SET sha = excluded.sha, size = excluded.size, data = excluded.data
		WHERE {{_node_staging}}.sha <> excluded.sha`).Bind(key).Execute(); err != nil {
		return nil, err
	}

	piece := max(sub.BatchBytes, 64<<10)
	failures := 0
	for {
		var have int
		if err := app.DB().NewQuery("SELECT octet_length(data) FROM {{_node_staging}} WHERE subscription = {:s} AND remote_id = {:r}").
			Bind(key).Row(&have); err != nil {
			return nil, err
		}
		if have >= blob.Size {
			break
		}
		query := url.Values{}
		query.Set("sha", blob.SHA)
		query.Set("offset", strconv.Itoa(have))
		query.Set("length", strconv.Itoa(piece))
		out := struct {
			Data []byte `json:"data"`
		}{}
		if err := nodeCall(ctx, app, peer, http.MethodGet,
			"/publications/"+sub.Publication+"/items/"+url.PathEscape(id)+"?"+query.Encode(), nil, &out); err != nil {
			// a lossy link: try the same piece again, smaller, before giving up the whole run
			if failures++; errors.Is(err, errNodeUnreachable) && failures < 8 && ctx.Err() == nil {
				piece = max(piece/2, 16<<10)
				time.Sleep(time.Duration(failures) * 200 * time.Millisecond)
				continue
			}
			return nil, err
		}
		failures = 0
		if len(out.Data) == 0 || have+len(out.Data) > blob.Size {
			return nil, errors.New("invalid piece from the peer")
		}
		if _, err := app.DB().NewQuery(`UPDATE {{_node_staging}} SET data = data || {:data}
			WHERE subscription = {:s} AND remote_id = {:r} AND octet_length(data) = {:have}`).
			Bind(dbx.Params{"s": sub.Id, "r": id, "data": out.Data, "have": have}).Execute(); err != nil {
			return nil, err
		}
		// progress was made, so a slow link isn't treated as a dead one
		_, _ = app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET failures = 0 WHERE id = {:s}").Bind(key).Execute()
	}

	var data []byte
	if err := app.DB().NewQuery("SELECT data FROM {{_node_staging}} WHERE subscription = {:s} AND remote_id = {:r}").
		Bind(key).Row(&data); err != nil {
		return nil, err
	}
	if nodeSHA(data) != blob.SHA || !json.Valid(data) {
		_, _ = app.DB().NewQuery("DELETE FROM {{_node_staging}} WHERE subscription = {:s} AND remote_id = {:r}").Bind(key).Execute()
		return nil, errors.New("the received item is corrupted, fetching it again")
	}
	return data, nil
}

func nodeJSON(raw json.RawMessage, fallback any) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || reflect.TypeOf(v) != reflect.TypeOf(fallback) {
		return fallback
	}
	return v
}

// values returns the item as comparable field values, dropping anything malformed sent by the peer.
func (i *nodeItem) values() map[string]any {
	metadata := nodeJSON(i.Metadata, map[string]any{}).(map[string]any)
	delete(metadata, nodeSourceMetaField)
	return map[string]any{
		"namespace":  i.Namespace,
		"path":       i.Path,
		"title":      i.Title,
		"content":    i.Content,
		"tags":       nodeJSON(i.Tags, []any{}),
		"metadata":   metadata,
		"properties": nodeJSON(i.Properties, map[string]any{}),
		"links":      nodeJSON(i.Links, []any{}),
	}
}

func nodeLocalValues(app core.App, id string) (map[string]any, error) {
	item := struct {
		Namespace  string `db:"namespace"`
		Path       string `db:"path"`
		Title      string `db:"title"`
		Content    string `db:"content"`
		Tags       string `db:"tags"`
		Metadata   string `db:"metadata"`
		Properties string `db:"properties"`
		Links      string `db:"links"`
	}{}
	err := app.DB().NewQuery(`SELECT namespace, path, title, content, tags::text AS tags, metadata::text AS metadata,
		properties::text AS properties, links::text AS links FROM {{_mcp_memories}} WHERE id = {:id} FOR UPDATE`).
		Bind(dbx.Params{"id": id}).One(&item)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, errNodeNoRow
		}
		return nil, err
	}
	return (&nodeItem{
		Namespace: item.Namespace, Path: item.Path, Title: item.Title, Content: item.Content,
		Tags: json.RawMessage(item.Tags), Metadata: json.RawMessage(item.Metadata),
		Properties: json.RawMessage(item.Properties), Links: json.RawMessage(item.Links),
	}).values(), nil
}

// nodeTarget is a place where copied items are stored: the memory space of a subscription or one of its copy
// collections. The merge works the same on both.
type nodeTarget struct {
	sub    *nodeSubscription
	peer   *nodePeer
	kind   string   // "" for memory, otherwise the id of the copy collection
	table  string   // table of the copy collection
	fields []string // merged fields
	auto   []string // filled in automatically (timestamps, authors): they follow the source and are never conflicts
}

// nodeTargetFor returns the target of a remote item key.
func nodeTargetFor(tx core.App, sub *nodeSubscription, peer *nodePeer, remoteId string) (*nodeTarget, error) {
	if !strings.HasPrefix(remoteId, "c:") {
		if sub.Space == "" {
			return nil, errors.New("unexpected memory item from the peer")
		}
		return &nodeTarget{sub: sub, peer: peer, fields: nodeFields}, nil
	}
	parts := strings.SplitN(remoteId, ":", 3)
	if len(parts) != 3 {
		return nil, errors.New("invalid item id from the peer")
	}
	row := nodeCopyCollection{}
	if err := tx.DB().NewQuery("SELECT remote_id, local_id, fields::text AS fields FROM {{_node_copy_collections}} WHERE subscription = {:s} AND remote_id = {:r}").
		Bind(dbx.Params{"s": sub.Id, "r": parts[1]}).One(&row); err != nil {
		return nil, fmt.Errorf("no copy collection for an item of the peer: %w", err)
	}
	c, err := tx.FindCollectionByNameOrId(row.LocalId)
	if err != nil {
		return nil, errNodeNoCopy
	}
	t := &nodeTarget{sub: sub, peer: peer, kind: c.Id, table: c.Name}
	if err := json.Unmarshal([]byte(row.Fields), &t.fields); err != nil {
		return nil, err
	}
	// fields removed from the copy by a superuser are skipped
	t.fields = slices.DeleteFunc(t.fields, func(f string) bool { return !nodeFieldRegex.MatchString(f) || c.Fields.GetByName(f) == nil })
	for _, f := range t.fields {
		if _, ok := c.Fields.GetByName(f).(*core.AutodateField); ok || slices.Contains([]string{"created", "updated", "createdBy", "updatedBy"}, f) {
			t.auto = append(t.auto, f)
		}
	}
	return t, nil
}

// userValues returns the values without the automatic fields.
func (t *nodeTarget) userValues(values map[string]any) map[string]any {
	out := maps.Clone(values)
	for _, f := range t.auto {
		delete(out, f)
	}
	return out
}

// incoming returns the values sent by the source in the same form as the local ones.
func (t *nodeTarget) incoming(tx core.App, data json.RawMessage) (map[string]any, error) {
	if t.kind == "" {
		item := &nodeItem{}
		if err := json.Unmarshal(data, item); err != nil {
			return nil, err
		}
		return item.values(), nil
	}
	sent := map[string]any{}
	if err := json.Unmarshal(data, &sent); err != nil {
		return nil, err
	}
	// let PostgreSQL convert the values to the column types
	var raw string
	if err := tx.DB().NewQuery("SELECT to_jsonb(jsonb_populate_record(NULL::{{" + t.table + "}}, {:d}::jsonb))::text").
		Bind(dbx.Params{"d": string(data)}).Row(&raw); err != nil {
		return nil, err
	}
	all := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		return nil, err
	}
	values := map[string]any{}
	for _, f := range t.fields {
		if _, ok := sent[f]; ok {
			values[f] = all[f]
		}
	}
	return values, nil
}

func (t *nodeTarget) local(tx core.App, localId string) (map[string]any, error) {
	if t.kind == "" {
		return nodeLocalValues(tx, localId)
	}
	return nodeRowValues(tx, t.table, localId, t.fields, true)
}

func (t *nodeTarget) write(tx core.App, localId, remoteId string, values map[string]any, insert bool) error {
	if t.kind == "" {
		return nodeWriteItem(tx, t.sub, t.peer.Id, t.peer.Alias, localId, remoteId, values, insert)
	}
	columns := []string{}
	for _, f := range t.fields {
		if _, ok := values[f]; ok {
			columns = append(columns, "[["+f+"]]")
		}
	}
	data := map[string]any{"id": localId}
	for k, v := range values {
		data[k] = v
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	from := " FROM jsonb_populate_record(NULL::{{" + t.table + "}}, {:d}::jsonb)"
	list := strings.Join(columns, ", ")
	var q string
	switch {
	case insert && len(columns) == 0:
		q = "INSERT INTO {{" + t.table + "}} (id) SELECT id" + from
	case insert:
		q = "INSERT INTO {{" + t.table + "}} (id, " + list + ") SELECT id, " + list + from
	case len(columns) == 0:
		return nil
	default:
		q = "UPDATE {{" + t.table + "}} SET (" + list + ") = (SELECT " + list + from + ") WHERE id = {:id}"
		if len(columns) == 1 {
			q = "UPDATE {{" + t.table + "}} SET " + list + " = (SELECT " + list + from + ") WHERE id = {:id}"
		}
	}
	_, err = tx.DB().NewQuery(q).Bind(dbx.Params{"d": string(raw), "id": localId}).Execute()
	return err
}

func (t *nodeTarget) delete(tx core.App, localId string) error {
	q, params := "DELETE FROM {{_mcp_memories}} WHERE id = {:id} AND owner = {:o}", dbx.Params{"id": localId, "o": mcpSpaceOwnerKey(t.sub.Space)}
	if t.kind != "" {
		q = "DELETE FROM {{" + t.table + "}} WHERE id = {:id}"
	}
	_, err := tx.DB().NewQuery(q).Bind(params).Execute()
	return err
}

// embedding copies the vector of a memory when its text is the one of the source.
func (t *nodeTarget) embedding(tx core.App, localId string, data json.RawMessage) error {
	if t.kind != "" {
		return nil
	}
	item := &nodeItem{}
	if err := json.Unmarshal(data, item); err != nil {
		return err
	}
	return nodeWriteEmbedding(tx, localId, item)
}

// nodeWriteItem inserts or updates a copy row with the given field values.
func nodeWriteItem(tx core.App, sub *nodeSubscription, nodeId, alias, localId, remoteId string, values map[string]any, insert bool) error {
	metadata := map[string]any{}
	for k, v := range values["metadata"].(map[string]any) {
		metadata[k] = v
	}
	metadata[nodeSourceMetaField] = map[string]any{"nodeId": nodeId, "alias": alias, "publication": sub.Name, "remoteId": remoteId}

	owner := mcpSpaceOwnerKey(sub.Space)
	path := values["path"].(string)
	if path != "" {
		var other int
		if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM {{_mcp_memories}} WHERE owner = {:o} AND namespace = {:ns}
			AND LOWER(path) = LOWER({:path}) AND id <> {:id}`).
			Bind(dbx.Params{"o": owner, "ns": values["namespace"], "path": path, "id": localId}).Row(&other); err != nil {
			return err
		}
		if other > 0 {
			path += " (" + localId[:6] + ")"
		}
	}

	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	params := dbx.Params{
		"id": localId, "owner": owner, "ns": values["namespace"], "path": path, "title": values["title"],
		"content": values["content"], "tags": encode(values["tags"]), "metadata": encode(metadata),
		"properties": encode(values["properties"]), "links": encode(values["links"]),
	}

	q := `UPDATE {{_mcp_memories}} SET namespace = {:ns}, path = {:path}, title = {:title}, content = {:content},
		tags = {:tags}::jsonb, metadata = {:metadata}::jsonb, properties = {:properties}::jsonb, links = {:links}::jsonb,
		updated = now() WHERE id = {:id} AND owner = {:owner}`
	if insert {
		q = `INSERT INTO {{_mcp_memories}} (id, owner, [[ownerCollection]], namespace, path, title, content, tags, metadata, properties, links)
			VALUES ({:id}, {:owner}, '_mcp_spaces', {:ns}, {:path}, {:title}, {:content}, {:tags}::jsonb, {:metadata}::jsonb, {:properties}::jsonb, {:links}::jsonb)`
	}
	_, err := tx.DB().NewQuery(q).Bind(params).Execute()
	return err
}

func nodeWriteEmbedding(tx core.App, localId string, item *nodeItem) error {
	// pgvector validates the literal; a malformed one fails the batch
	_, err := tx.DB().NewQuery(`UPDATE {{_mcp_memories}} SET embedding = NULLIF({:e}, '')::vector, [[embeddingModel]] = {:m} WHERE id = {:id}`).
		Bind(dbx.Params{"id": localId, "e": item.Embedding, "m": item.EmbeddingModel}).Execute()
	return err
}

type nodeCopy struct {
	Kind     string `db:"kind"`
	RemoteId string `db:"remote_id"`
	LocalId  string `db:"local_id"`
	Base     string `db:"base"`
	Conflict string `db:"conflict"`
}

// nodeApplyItem merges the new upstream version of an item into the copy.
//
// Per field: what only the source changed is taken, what only the local side changed is kept, and when both changed
// it the local value is kept and a conflict is recorded.
func nodeApplyItem(tx core.App, target *nodeTarget, remoteId string, data json.RawMessage) error {
	sub := target.sub
	theirs, err := target.incoming(tx, data)
	if err != nil {
		return err
	}
	baseRaw, _ := json.Marshal(theirs)
	params := dbx.Params{"s": sub.Id, "r": remoteId, "base": string(baseRaw), "g": sub.Generation}

	row := nodeCopy{}
	err = tx.DB().NewQuery(`SELECT kind, remote_id, local_id, base::text AS base, COALESCE(conflict::text, '') AS conflict
		FROM {{_node_copies}} WHERE subscription = {:s} AND remote_id = {:r}`).Bind(params).One(&row)

	if err != nil {
		return err
	}

	base := map[string]any{}
	if err := json.Unmarshal([]byte(row.Base), &base); err != nil {
		return err
	}
	conflict := map[string]any{}
	if row.Conflict != "" {
		_ = json.Unmarshal([]byte(row.Conflict), &conflict)
	}

	mine, err := target.local(tx, row.LocalId)
	switch {
	case errors.Is(err, errNodeNoRow): // deleted locally (editable copies only)
		if !reflect.DeepEqual(base, theirs) {
			conflict[nodeDeletedLocally] = map[string]any{"base": base}
		}
	case err != nil:
		return err
	default:
		merged := map[string]any{}
		changed, keptText := false, false
		for _, f := range target.fields {
			value, sent := theirs[f]
			before, known := base[f]
			if !sent {
				merged[f] = mine[f]
				continue
			}
			if slices.Contains(target.auto, f) {
				merged[f] = mine[f]
				delete(conflict, f)
				if !known || !reflect.DeepEqual(value, before) {
					merged[f] = value
					changed = true
				}
				continue
			}
			switch {
			case reflect.DeepEqual(mine[f], value):
				merged[f] = mine[f]
				delete(conflict, f)
			case !known || reflect.DeepEqual(mine[f], before):
				merged[f] = value
				delete(conflict, f)
				changed = true
			default:
				merged[f] = mine[f]
				keptText = keptText || f == "content" || f == "title"
				if !reflect.DeepEqual(value, before) {
					if old, ok := conflict[f].(map[string]any); ok {
						before = old["base"]
					}
					conflict[f] = map[string]any{"base": before}
				}
			}
		}
		if changed {
			if err := target.write(tx, row.LocalId, remoteId, merged, false); err != nil {
				return err
			}
		}
		if !keptText {
			if err := target.embedding(tx, row.LocalId, data); err != nil {
				return err
			}
		}
	}

	var conflictValue any
	if len(conflict) > 0 {
		raw, _ := json.Marshal(conflict)
		conflictValue = string(raw)
	}
	params["c"] = conflictValue
	_, err = tx.DB().NewQuery(`UPDATE {{_node_copies}} SET base = {:base}::jsonb, seen = {:g}, pending_delete = FALSE, conflict = {:c}::jsonb
		WHERE subscription = {:s} AND remote_id = {:r}`).Bind(params).Execute()
	return err
}

// nodeUnmodified reports whether the local item still is what the source sent. The fields may have changed since:
// a field added to the schema is empty locally and a removed one is gone, neither is a local edit.
func nodeUnmodified(mine, base map[string]any) bool {
	for name, value := range mine {
		if before, ok := base[name]; ok {
			if !reflect.DeepEqual(value, before) {
				return false
			}
			continue
		}
		if !nodeEmptyValue(reflect.ValueOf(value)) {
			return false
		}
	}
	return true
}

// nodeEmptyValue reports whether a value is the one of an unset field, eg. "", [] or the point {"lon":0,"lat":0}.
func nodeEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Interface:
		return nodeEmptyValue(v.Elem())
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if !nodeEmptyValue(it.Value()) {
				return false
			}
		}
		return true
	case reflect.Slice:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}

// nodeApplyDeletes removes what the source deleted. It returns a message when the delete guard stops it.
func nodeApplyDeletes(tx core.App, sub *nodeSubscription, peer *nodePeer) (string, error) {
	rows := []nodeCopy{}
	where := "pending_delete"
	if sub.Resync {
		where = "(pending_delete OR seen < {:g})"
	}
	if err := tx.DB().NewQuery(`SELECT kind, remote_id, local_id, base::text AS base, '' AS conflict FROM {{_node_copies}}
		WHERE subscription = {:s} AND ` + where).Bind(dbx.Params{"s": sub.Id, "g": sub.Generation}).All(&rows); err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}

	var total int
	if err := tx.DB().NewQuery("SELECT COUNT(*) FROM {{_node_copies}} WHERE subscription = {:s}").
		Bind(dbx.Params{"s": sub.Id}).Row(&total); err != nil {
		return "", err
	}
	if threshold := max(nodeDeleteGuardMin, min(nodeDeleteGuardMax, total/10)); len(rows) > threshold && !sub.AllowDeletes {
		return fmt.Sprintf("delete_guard: the source wants to delete %d of %d items", len(rows), total), nil
	}

	for _, row := range rows {
		base := map[string]any{}
		_ = json.Unmarshal([]byte(row.Base), &base)
		// a locally modified item is not deleted: it becomes an item of its own
		target, err := nodeTargetFor(tx, sub, peer, row.RemoteId)
		if err != nil {
			return "", err
		}
		mine, err := target.local(tx, row.LocalId)
		if err == nil && nodeUnmodified(mine, base) {
			if err := target.delete(tx, row.LocalId); err != nil {
				return "", err
			}
		}
		if _, err := tx.DB().NewQuery("DELETE FROM {{_node_copies}} WHERE subscription = {:s} AND remote_id = {:r}").
			Bind(dbx.Params{"s": sub.Id, "r": row.RemoteId}).Execute(); err != nil {
			return "", err
		}
	}
	_, err := tx.DB().NewQuery("UPDATE {{_node_subscriptions}} SET allow_deletes = FALSE WHERE id = {:s}").
		Bind(dbx.Params{"s": sub.Id}).Execute()
	return "", err
}

// -------------------------------------------------------------------
// Management of the subscriptions
// -------------------------------------------------------------------

func nodeSyncNow(app core.App, ref string, confirm bool) (map[string]any, error) {
	sub, err := nodeFindSubscription(app, ref)
	if err != nil {
		return nil, err
	}
	if sub.State == "revoked" || sub.State == "stopped" {
		return nil, nodeErr(400, "revoked", "this subscription ended; subscribe again")
	}
	if sub.State == "paused" && !confirm {
		return nil, nodeErr(400, "delete_guard", sub.LastError+"; use action confirm to accept it")
	}
	set := "state = 'syncing', failures = 0, next_run = now()"
	if confirm {
		if sub.State != "paused" {
			return nil, nodeErr(400, "nothing_to_confirm", "the subscription is not paused")
		}
		set += ", allow_deletes = TRUE, last_error = ''"
	}
	if _, err := app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET " + set + " WHERE id = {:id}").
		Bind(dbx.Params{"id": sub.Id}).Execute(); err != nil {
		return nil, err
	}
	nodeWake(app)
	sub, err = nodeFindSubscription(app, sub.Id)
	if err != nil {
		return nil, err
	}
	return sub.status(app), nil
}

func nodeUnsubscribe(app core.App, ref string, purge bool) (map[string]any, error) {
	sub, err := nodeFindSubscription(app, ref)
	if err != nil {
		return nil, err
	}
	if !purge {
		if _, err := app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET state = 'stopped' WHERE id = {:id}").
			Bind(dbx.Params{"id": sub.Id}).Execute(); err != nil {
			return nil, err
		}
		return map[string]any{"subscription": sub.Id, "state": "stopped", "nextStep": "The copy is kept. purge=true deletes it."}, nil
	}

	kept := 0
	err = app.RunInTransaction(func(tx core.App) error {
		exec := func(q string) error {
			_, err := tx.DB().NewQuery(q).Bind(dbx.Params{"id": sub.Id, "space": sub.Space, "owner": mcpSpaceOwnerKey(sub.Space)}).Execute()
			return err
		}
		if err := exec("SELECT set_config('bosbase.node_sync', 'on', true)"); err != nil {
			return err
		}
		// only the rows created by the sync; local additions stay
		peer := &nodePeer{Id: sub.Peer}
		rows := []nodeCopy{}
		if err := tx.DB().NewQuery("SELECT kind, remote_id, local_id, '' AS base, '' AS conflict FROM {{_node_copies}} WHERE subscription = {:s} AND kind <> ''").
			Bind(dbx.Params{"s": sub.Id}).All(&rows); err != nil {
			return err
		}
		for _, row := range rows {
			target, err := nodeTargetFor(tx, sub, peer, row.RemoteId)
			if errors.Is(err, errNodeNoCopy) {
				continue
			}
			if err != nil {
				return err
			}
			if err := target.delete(tx, row.LocalId); err != nil {
				return err
			}
		}
		collections, err := nodeCopyCollections(tx, sub.Id)
		if err != nil {
			return err
		}
		for _, cc := range collections {
			c, err := tx.FindCollectionByNameOrId(cc.LocalId)
			if err != nil {
				continue
			}
			var left int
			if err := tx.DB().NewQuery("SELECT COUNT(*) FROM {{" + c.Name + "}}").Row(&left); err != nil {
				return err
			}
			if left == 0 {
				if err := tx.Delete(c); err != nil {
					return err
				}
				continue
			}
			kept += left
			if _, err := tx.DB().NewQuery("DROP TRIGGER IF EXISTS node_sync_guard_record ON {{" + c.Name + "}}").Execute(); err != nil {
				return err
			}
		}
		if err := exec(`DELETE FROM {{_mcp_memories}} WHERE owner = {:owner} AND id IN
			(SELECT local_id FROM {{_node_copies}} WHERE subscription = {:id})`); err != nil {
			return err
		}
		memories := 0
		if sub.Space != "" {
			if err := tx.DB().NewQuery("SELECT COUNT(*) FROM {{_mcp_memories}} WHERE owner = {:o}").
				Bind(dbx.Params{"o": mcpSpaceOwnerKey(sub.Space)}).Row(&memories); err != nil {
				return err
			}
		}
		kept += memories
		if err := exec("DELETE FROM {{_node_subscriptions}} WHERE id = {:id}"); err != nil {
			return err
		}
		if memories == 0 && sub.Space != "" {
			return exec("DELETE FROM {{_mcp_spaces}} WHERE id = {:space}")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	app.Logger().Info("node sharing: copy purged", "subscription", sub.Id)
	return map[string]any{"subscription": sub.Id, "state": "purged", "localItemsKept": kept}, nil
}

// nodeSetEditable allows or forbids local changes of a copy.
func nodeSetEditable(app core.App, ref string, editable bool) (map[string]any, error) {
	sub, err := nodeFindSubscription(app, ref)
	if err != nil {
		return nil, err
	}
	if !editable {
		// a read-only copy must equal its source
		rows := []nodeCopy{}
		if err := app.DB().NewQuery("SELECT kind, remote_id, local_id, base::text AS base, '' AS conflict FROM {{_node_copies}} WHERE subscription = {:s}").
			Bind(dbx.Params{"s": sub.Id}).All(&rows); err != nil {
			return nil, err
		}
		modified := 0
		for _, row := range rows {
			base := map[string]any{}
			_ = json.Unmarshal([]byte(row.Base), &base)
			target, err := nodeTargetFor(app, sub, &nodePeer{Id: sub.Peer}, row.RemoteId)
			if err != nil {
				return nil, err
			}
			mine, err := target.local(app, row.LocalId)
			if err != nil || !reflect.DeepEqual(target.userValues(mine), target.userValues(base)) {
				modified++
			}
		}
		if modified > 0 {
			return nil, nodeErr(400, "local_changes", fmt.Sprintf("%d items have local changes; resolve them with choice theirs first", modified))
		}
	}
	if _, err := app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET editable = {:e} WHERE id = {:id}").
		Bind(dbx.Params{"id": sub.Id, "e": editable}).Execute(); err != nil {
		return nil, err
	}
	app.Logger().Info("node sharing: editable changed", "subscription", sub.Id, "editable", editable)
	sub.Editable = editable
	return sub.status(app), nil
}

func nodeConflicts(app core.App, ref string) (map[string]any, error) {
	sub, err := nodeFindSubscription(app, ref)
	if err != nil {
		return nil, err
	}
	rows := []nodeCopy{}
	if err := app.DB().NewQuery(`SELECT kind, remote_id, local_id, base::text AS base, conflict::text AS conflict FROM {{_node_copies}}
		WHERE subscription = {:s} AND conflict IS NOT NULL ORDER BY local_id LIMIT 100`).Bind(dbx.Params{"s": sub.Id}).All(&rows); err != nil {
		return nil, err
	}
	list := []map[string]any{}
	for _, row := range rows {
		base := map[string]any{}
		conflict := map[string]map[string]any{}
		_ = json.Unmarshal([]byte(row.Base), &base)
		_ = json.Unmarshal([]byte(row.Conflict), &conflict)
		target, err := nodeTargetFor(app, sub, &nodePeer{Id: sub.Peer}, row.RemoteId)
		if err != nil {
			return nil, err
		}
		mine, _ := target.local(app, row.LocalId)

		fields := map[string]any{}
		for field, c := range conflict {
			if field == nodeDeletedLocally {
				fields[field] = map[string]any{"original": c["base"], "theirs": base}
				continue
			}
			fields[field] = map[string]any{"original": c["base"], "mine": mine[field], "theirs": base[field]}
		}
		list = append(list, map[string]any{"item": row.RemoteId, "localId": row.LocalId, "collection": target.table, "fields": fields})
	}
	return map[string]any{
		"subscription": sub.Id, "conflicts": list,
		"nextStep": "node_share action resolve with item and choice mine, theirs or merged (values).",
	}, nil
}

// nodeResolve settles a conflict, or with choice theirs reverts the local changes of any item.
func nodeResolve(app core.App, ref, item, choice string, values map[string]any) (map[string]any, error) {
	sub, err := nodeFindSubscription(app, ref)
	if err != nil {
		return nil, err
	}
	if choice != "mine" && choice != "theirs" && choice != "merged" {
		return nil, nodeErr(400, "invalid_choice", "choice is mine, theirs or merged")
	}
	if choice != "theirs" && !sub.Editable && choice == "merged" {
		return nil, nodeErr(400, "read_only", "the copy is not editable")
	}
	err = app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("SELECT set_config('bosbase.node_sync', 'on', true)").Execute(); err != nil {
			return err
		}
		row := nodeCopy{}
		params := dbx.Params{"s": sub.Id, "r": item}
		if err := tx.DB().NewQuery(`SELECT kind, remote_id, local_id, base::text AS base, '' AS conflict FROM {{_node_copies}}
			WHERE subscription = {:s} AND (remote_id = {:r} OR local_id = {:r}) ORDER BY (remote_id = {:r}) DESC LIMIT 1 FOR UPDATE`).Bind(params).One(&row); err != nil {
			return nodeErr(404, "item_not_found", "not an item of this copy")
		}
		params["r"] = row.RemoteId
		peer, err := nodeFindPeer(tx, sub.Peer)
		if err != nil {
			return err
		}
		target, err := nodeTargetFor(tx, sub, peer, row.RemoteId)
		if err != nil {
			return err
		}
		base := map[string]any{}
		if err := json.Unmarshal([]byte(row.Base), &base); err != nil {
			return err
		}
		for k := range values {
			if !slices.Contains(target.fields, k) {
				return nodeErr(400, "invalid_field", "unknown field "+strconv.Quote(k))
			}
		}
		if choice != "mine" {
			mine, err := target.local(tx, row.LocalId)
			missing := errors.Is(err, errNodeNoRow)
			if err != nil && !missing {
				return err
			}
			wanted := map[string]any{}
			for _, f := range target.fields {
				wanted[f] = base[f]
				if choice == "merged" {
					if !missing {
						wanted[f] = mine[f]
					}
					if v, ok := values[f]; ok {
						wanted[f] = v
					}
					if target.kind == "" && reflect.TypeOf(wanted[f]) != reflect.TypeOf(base[f]) {
						return nodeErr(400, "invalid_field", "wrong type of "+f)
					}
				}
			}
			if err := target.write(tx, row.LocalId, row.RemoteId, wanted, missing); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery("UPDATE {{_node_copies}} SET conflict = NULL WHERE subscription = {:s} AND remote_id = {:r}").
			Bind(params).Execute()
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"subscription": sub.Id, "item": item, "resolved": choice}, nil
}

// -------------------------------------------------------------------
// Worker
// -------------------------------------------------------------------

func nodeInterval() int {
	if v, err := strconv.Atoi(strings.TrimSpace(mcpEnv("NODE_SYNC_INTERVAL"))); err == nil && v > 0 {
		return v
	}
	return 30
}

const nodeWakeKey = "__nodeSyncWake__"

func nodeWake(app core.App) {
	if ch, ok := app.Store().Get(nodeWakeKey).(chan struct{}); ok {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// nodeStartWorker runs the due subscriptions until ctx is canceled. Claiming a subscription moves its next_run,
// so the instances of a cluster don't run it twice.
func nodeStartWorker(ctx context.Context, app core.App) {
	wake := make(chan struct{}, 1)
	app.Store().Set(nodeWakeKey, wake)
	slots := make(chan struct{}, nodeWorkers)

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-wake:
			}
			for len(slots) < cap(slots) {
				var id string
				// the longest waiting one first, so that one peer can't starve the others
				err := app.DB().NewQuery(`UPDATE {{_node_subscriptions}} SET next_run = now() + interval '30 seconds' WHERE id =
					(SELECT id FROM {{_node_subscriptions}} WHERE state IN ('syncing', 'resyncing', 'idle', 'unreachable') AND next_run <= now()
					ORDER BY next_run LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id`).Row(&id)
				if err != nil {
					break
				}
				slots <- struct{}{}
				go func() {
					defer func() {
						<-slots
						if r := recover(); r != nil {
							app.Logger().Error("node sync panic", "subscription", id, "error", fmt.Sprint(r))
						}
					}()
					nodeRunSubscription(ctx, app, id)
				}()
			}
		}
	}()
}
