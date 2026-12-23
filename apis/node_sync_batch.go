package apis

// Node sharing: loading and applying a batch with a constant number of queries per kind of item. Only the items
// that really need a merge are handled one by one.

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

func nodeJSONParam(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

const nodeInList = " IN (SELECT jsonb_array_elements_text({:ids}::jsonb))"

// -------------------------------------------------------------------
// Publisher
// -------------------------------------------------------------------

// nodeLoadRawMany loads the items of a page. Keys that are gone have no entry, keys excluded by the selection of
// the subscriber are in skip.
func nodeLoadRawMany(app core.App, publication string, keys, only []string) (items map[string]json.RawMessage, skip map[string]bool, err error) {
	items, skip = map[string]json.RawMessage{}, map[string]bool{}
	memories := []string{}
	records := map[string][]string{} // collection id -> record ids
	for _, key := range keys {
		if rest, ok := strings.CutPrefix(key, "c:"); ok {
			cid, id, _ := strings.Cut(rest, ":")
			records[cid] = append(records[cid], id)
		} else {
			memories = append(memories, key)
		}
	}

	if len(memories) > 0 {
		rows := []nodeMemoryRow{}
		if err := app.DB().NewQuery(nodeMemorySelect + " WHERE m.id" + nodeInList).
			Bind(dbx.Params{"p": publication, "ids": nodeJSONParam(memories)}).All(&rows); err != nil {
			return nil, nil, err
		}
		for _, row := range rows {
			if len(only) > 0 && !slices.Contains(only, row.Owner) {
				skip[row.Id] = true
				continue
			}
			raw, err := json.Marshal(row.item())
			if err != nil {
				return nil, nil, err
			}
			items[row.Id] = raw
		}
	}

	if len(records) == 0 {
		return items, skip, nil
	}
	schema, _, err := nodePublicationSchema(app, publication, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range schema {
		ids := records[c.Id]
		if len(ids) == 0 || !nodeTableRegex.MatchString(c.Name) {
			continue
		}
		rows, err := nodeRowsValues(app, c.Name, ids, nodeFieldNames(c.Fields), false)
		if err != nil {
			return nil, nil, err
		}
		for id, values := range rows {
			raw, err := json.Marshal(values)
			if err != nil {
				return nil, nil, err
			}
			items["c:"+c.Id+":"+id] = raw
		}
	}
	return items, skip, nil
}

// nodeRowsValues reads the given columns of several rows.
func nodeRowsValues(app core.App, table string, ids, fields []string, lock bool) (map[string]map[string]any, error) {
	q := "SELECT t.id AS id, to_jsonb(t)::text AS data FROM {{" + table + "}} t WHERE t.id" + nodeInList
	if lock {
		q += " FOR UPDATE"
	}
	rows := []nodeRowData{}
	if err := app.DB().NewQuery(q).Bind(dbx.Params{"ids": nodeJSONParam(ids)}).All(&rows); err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for _, row := range rows {
		values, err := nodeSubset(row.Data, fields)
		if err != nil {
			return nil, err
		}
		out[row.Id] = values
	}
	return out, nil
}

type nodeRowData struct {
	Id   string `db:"id"`
	Data string `db:"data"`
}

func nodeSubset(data string, fields []string) (map[string]any, error) {
	all := map[string]any{}
	if err := json.Unmarshal([]byte(data), &all); err != nil {
		return nil, err
	}
	values := map[string]any{}
	for _, f := range fields {
		if v, ok := all[f]; ok {
			values[f] = v
		}
	}
	return values, nil
}

// -------------------------------------------------------------------
// Subscriber
// -------------------------------------------------------------------

// nodeApplyBatch applies the changes of a batch inside the sync transaction.
func nodeApplyBatch(tx core.App, sub *nodeSubscription, peer *nodePeer, changes []nodeChange) error {
	deleted := []string{}
	upserts := []nodeChange{}
	for _, c := range changes {
		switch {
		case !nodeIdRegex.MatchString(c.Id):
			return errors.New("invalid item id from the peer")
		case c.Deleted:
			deleted = append(deleted, c.Id)
		case len(c.Data) == 0:
			return errors.New("invalid batch from the peer")
		default:
			upserts = append(upserts, c)
		}
	}

	if len(deleted) > 0 {
		// applied together at the end of the run, so that the delete guard sees all of them
		if _, err := tx.DB().NewQuery("UPDATE {{_node_copies}} SET pending_delete = TRUE, seen = {:g} WHERE subscription = {:s} AND remote_id" + nodeInList).
			Bind(dbx.Params{"s": sub.Id, "g": sub.Generation, "ids": nodeJSONParam(deleted)}).Execute(); err != nil {
			return err
		}
	}
	if len(upserts) == 0 {
		return nil
	}

	ids := make([]string, len(upserts))
	for i, c := range upserts {
		ids[i] = c.Id
	}
	rows := []nodeCopy{}
	if err := tx.DB().NewQuery(`SELECT kind, remote_id, local_id, base::text AS base, COALESCE(conflict::text, '') AS conflict
		FROM {{_node_copies}} WHERE subscription = {:s} AND remote_id` + nodeInList).
		Bind(dbx.Params{"s": sub.Id, "ids": nodeJSONParam(ids)}).All(&rows); err != nil {
		return err
	}
	existing := map[string]nodeCopy{}
	for _, row := range rows {
		existing[row.RemoteId] = row
	}

	// one target per kind: the memory space or a copy collection
	targets := map[string]*nodeTarget{}
	groups := map[string][]nodeChange{}
	for _, c := range upserts {
		group := ""
		if rest, ok := strings.CutPrefix(c.Id, "c:"); ok {
			group, _, _ = strings.Cut(rest, ":")
		}
		if _, ok := targets[group]; !ok {
			t, err := nodeTargetFor(tx, sub, peer, c.Id)
			if err != nil {
				return err
			}
			targets[group] = t
		}
		groups[group] = append(groups[group], c)
	}

	for group, list := range groups {
		t := targets[group]
		added, known := []nodeChange{}, []nodeChange{}
		for _, c := range list {
			if _, ok := existing[c.Id]; ok {
				known = append(known, c)
			} else {
				added = append(added, c)
			}
		}
		var err error
		if t.kind == "" {
			err = t.addMemories(tx, added)
		} else {
			err = t.addRecords(tx, added)
		}
		if err != nil {
			return err
		}
		if err := t.mergeKnown(tx, known, existing); err != nil {
			return err
		}
	}
	return nil
}

// nodeAdded is a mapping row of a freshly created copy.
type nodeAdded struct {
	R    string         `json:"r"`
	L    string         `json:"l"`
	Base map[string]any `json:"base"`
}

func (t *nodeTarget) insertMappings(tx core.App, added []nodeAdded) error {
	if len(added) == 0 {
		return nil
	}
	_, err := tx.DB().NewQuery(`INSERT INTO {{_node_copies}} (subscription, remote_id, kind, local_id, base, seen)
		SELECT {:s}, x.r, {:k}, x.l, x.base, {:g} FROM jsonb_to_recordset({:rows}::jsonb) AS x(r text, l text, base jsonb)`).
		Bind(dbx.Params{"s": t.sub.Id, "k": t.kind, "g": t.sub.Generation, "rows": nodeJSONParam(added)}).Execute()
	return err
}

// takenIds returns which of the ids already exist in the table: those rows must not be touched.
func nodeTakenIds(tx core.App, table string, ids []string) (map[string]bool, error) {
	found := []string{}
	if err := tx.DB().NewQuery("SELECT id FROM {{" + table + "}} WHERE id" + nodeInList).
		Bind(dbx.Params{"ids": nodeJSONParam(ids)}).Column(&found); err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, id := range found {
		taken[id] = true
	}
	return taken, nil
}

func (t *nodeTarget) addRecords(tx core.App, changes []nodeChange) error {
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, len(changes))
	for i, c := range changes {
		ids[i] = c.Id[strings.LastIndex(c.Id, ":")+1:]
	}
	taken, err := nodeTakenIds(tx, t.table, ids)
	if err != nil {
		return err
	}

	data := make([]map[string]any, len(changes))
	remote := map[string]string{} // local id -> remote key
	for i, c := range changes {
		values := map[string]any{}
		if err := json.Unmarshal(c.Data, &values); err != nil {
			return err
		}
		id := ids[i]
		if taken[id] || remote[id] != "" {
			id = core.GenerateDefaultRandomId()
		}
		values["id"] = id
		data[i], remote[id] = values, c.Id
	}

	columns := []string{}
	for _, f := range t.fields {
		if _, ok := data[0][f]; ok {
			columns = append(columns, "[["+f+"]]")
		}
	}
	list := strings.Join(append([]string{"id"}, columns...), ", ")
	rows := []nodeRowData{}
	if err := tx.DB().NewQuery("INSERT INTO {{" + t.table + "}} AS t (" + list + ") SELECT " + list +
		" FROM jsonb_populate_recordset(NULL::{{" + t.table + "}}, {:d}::jsonb) RETURNING t.id AS id, to_jsonb(t)::text AS data").
		Bind(dbx.Params{"d": nodeJSONParam(data)}).All(&rows); err != nil {
		return err
	}

	added := make([]nodeAdded, 0, len(rows))
	for _, row := range rows {
		// the base is the value as PostgreSQL stored it, comparable with later reads
		base, err := nodeSubset(row.Data, t.fields)
		if err != nil {
			return err
		}
		added = append(added, nodeAdded{R: remote[row.Id], L: row.Id, Base: base})
	}
	return t.insertMappings(tx, added)
}

func (t *nodeTarget) addMemories(tx core.App, changes []nodeChange) error {
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, len(changes))
	for i, c := range changes {
		ids[i] = "p" + nodeSHA([]byte(t.peer.Id + "|" + t.sub.Id + "|" + c.Id))[:19]
	}
	taken, err := nodeTakenIds(tx, "_mcp_memories", ids)
	if err != nil {
		return err
	}

	rows := []map[string]any{}
	added := []nodeAdded{}
	for i, c := range changes {
		item := &nodeItem{}
		if err := json.Unmarshal(c.Data, item); err != nil {
			return err
		}
		values := item.values()
		id := ids[i]
		if taken[id] {
			id = "p" + strings.ToLower(security.RandomString(19))
		}
		added = append(added, nodeAdded{R: c.Id, L: id, Base: values})

		if values["path"] != "" { // the path may collide: checked one by one
			if err := t.write(tx, id, c.Id, values, true); err != nil {
				return err
			}
			if err := nodeWriteEmbedding(tx, id, item); err != nil {
				return err
			}
			continue
		}
		metadata := map[string]any{}
		for k, v := range values["metadata"].(map[string]any) {
			metadata[k] = v
		}
		metadata[nodeSourceMetaField] = map[string]any{"nodeId": t.peer.Id, "alias": t.peer.Alias, "publication": t.sub.Name, "remoteId": c.Id}
		rows = append(rows, map[string]any{
			"id": id, "namespace": values["namespace"], "title": values["title"], "content": values["content"],
			"tags": values["tags"], "metadata": metadata, "properties": values["properties"], "links": values["links"],
			"embedding": item.Embedding, "model": item.EmbeddingModel,
		})
	}

	if len(rows) > 0 {
		if _, err := tx.DB().NewQuery(`INSERT INTO {{_mcp_memories}}
			(id, owner, [[ownerCollection]], namespace, path, title, content, tags, metadata, properties, links, embedding, [[embeddingModel]])
			SELECT x.id, {:o}, '_mcp_spaces', x.namespace, '', x.title, x.content, x.tags, x.metadata, x.properties, x.links,
				NULLIF(x.embedding, '')::vector, COALESCE(x.model, '')
			FROM jsonb_to_recordset({:rows}::jsonb) AS x(id text, namespace text, title text, content text,
				tags jsonb, metadata jsonb, properties jsonb, links jsonb, embedding text, model text)`).
			Bind(dbx.Params{"o": mcpSpaceOwnerKey(t.sub.Space), "rows": nodeJSONParam(rows)}).Execute(); err != nil {
			return err
		}
	}
	return t.insertMappings(tx, added)
}

// mergeKnown handles the items that already have a copy. The unchanged ones (typical for a resync) are only marked
// as seen, the others are merged one by one.
func (t *nodeTarget) mergeKnown(tx core.App, changes []nodeChange, existing map[string]nodeCopy) error {
	if len(changes) == 0 {
		return nil
	}
	local := make([]string, len(changes))
	for i, c := range changes {
		local[i] = existing[c.Id].LocalId
	}

	mine := map[string]map[string]any{}
	theirs := make([]map[string]any, len(changes))
	if t.kind == "" {
		rows := []nodeMemoryRow{}
		if err := tx.DB().NewQuery(`SELECT id, owner, namespace, path, title, content, tags::text AS tags, metadata::text AS metadata,
			properties::text AS properties, links::text AS links, '' AS embedding, '' AS "embeddingModel"
			FROM {{_mcp_memories}} WHERE id` + nodeInList + " FOR UPDATE").Bind(dbx.Params{"ids": nodeJSONParam(local)}).All(&rows); err != nil {
			return err
		}
		for _, row := range rows {
			mine[row.Id] = row.item().values()
		}
		for i, c := range changes {
			item := &nodeItem{}
			if err := json.Unmarshal(c.Data, item); err != nil {
				return err
			}
			if item.Embedding == "" { // a new vector alone must be written too
				theirs[i] = item.values()
			}
		}
	} else {
		rows, err := nodeRowsValues(tx, t.table, local, t.fields, true)
		if err != nil {
			return err
		}
		mine = rows

		data := make([]json.RawMessage, len(changes))
		for i, c := range changes {
			data[i] = c.Data
		}
		normalized := []nodeRowData{}
		if err := tx.DB().NewQuery("SELECT e.n::text AS id, to_jsonb(jsonb_populate_record(NULL::{{" + t.table + "}}, e.v))::text AS data" +
			" FROM jsonb_array_elements({:d}::jsonb) WITH ORDINALITY AS e(v, n) ORDER BY e.n").
			Bind(dbx.Params{"d": nodeJSONParam(data)}).All(&normalized); err != nil {
			return err
		}
		for i, row := range normalized {
			if theirs[i], err = nodeSubset(row.Data, t.fields); err != nil {
				return err
			}
		}
	}

	unchanged := []string{}
	for i, c := range changes {
		row := existing[c.Id]
		base := map[string]any{}
		if err := json.Unmarshal([]byte(row.Base), &base); err != nil {
			return err
		}
		if row.Conflict == "" && theirs[i] != nil && reflect.DeepEqual(theirs[i], base) && reflect.DeepEqual(mine[row.LocalId], base) {
			unchanged = append(unchanged, c.Id)
			continue
		}
		if err := nodeApplyItem(tx, t, c.Id, c.Data); err != nil {
			return err
		}
	}
	if len(unchanged) == 0 {
		return nil
	}
	_, err := tx.DB().NewQuery("UPDATE {{_node_copies}} SET seen = {:g}, pending_delete = FALSE WHERE subscription = {:s} AND remote_id" + nodeInList).
		Bind(dbx.Params{"s": t.sub.Id, "g": t.sub.Generation, "ids": nodeJSONParam(unchanged)}).Execute()
	return err
}
