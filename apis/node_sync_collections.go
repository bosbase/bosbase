package apis

// Node sharing of collections: which collections can be published, the change capture on their tables, the schema
// that travels to the subscriber and the copy collections created there.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

const nodeCollectionPrefix = "collection:"

var (
	nodeTableRegex = regexp.MustCompile(`^\w{1,63}$`)
	nodeFieldRegex = regexp.MustCompile(`^[A-Za-z_]\w{0,62}$`)
	nodeCidRegex   = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
)

// nodeField is the portable description of a field. The subscriber builds its own fields from it and takes no
// other option (no rules, patterns or defaults) from the peer.
type nodeField struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int    `json:"size,omitempty"` // vector dimensions
}

type nodeCollectionSchema struct {
	Id     string      `json:"id"`
	Name   string      `json:"name"`
	Fields []nodeField `json:"fields"`
}

// nodePublishableCollection returns a base collection created by a superuser. Auth and system collections, the
// private tables of the users and copies received from other nodes can't be published.
func nodePublishableCollection(app core.App, ref string) (*core.Collection, error) {
	c, err := app.FindCollectionByNameOrId(ref)
	if err != nil {
		return nil, nodeErr(404, "resource_not_found", "unknown collection "+strconv.Quote(ref))
	}
	if c.System || !c.IsBase() || strings.HasPrefix(c.Name, "_") || !nodeTableRegex.MatchString(c.Name) || !nodeCidRegex.MatchString(c.Id) {
		return nil, nodeErr(400, "not_publishable", "only base collections of superusers can be published, not "+strconv.Quote(c.Name))
	}
	var private, copies int
	if err := app.DB().NewQuery("SELECT (SELECT COUNT(*) FROM {{_user_collections}} WHERE collection = {:id}), (SELECT COUNT(*) FROM {{_node_copy_collections}} WHERE local_id = {:id})").
		Bind(dbx.Params{"id": c.Id}).Row(&private, &copies); err != nil {
		return nil, err
	}
	if private > 0 {
		return nil, nodeErr(400, "not_publishable", "private collections of users can't be published")
	}
	if copies > 0 {
		return nil, nodeErr(400, "forwarding_not_allowed", "a copy received from another node can't be published")
	}
	return c, nil
}

// nodeFieldsOf describes the shared fields of a collection. Files and passwords don't travel.
func nodeFieldsOf(c *core.Collection, exclude []string) []nodeField {
	fields := []nodeField{}
	for _, f := range c.Fields {
		name := f.GetName()
		if name == "id" || slices.Contains(exclude, name) || !nodeFieldRegex.MatchString(name) {
			continue
		}
		out := nodeField{Name: name}
		switch v := f.(type) {
		case *core.TextField:
			out.Type = "text"
		case *core.NumberField:
			out.Type = "number"
		case *core.BoolField:
			out.Type = "bool"
		case *core.EmailField:
			out.Type = "email"
		case *core.URLField:
			out.Type = "url"
		case *core.EditorField:
			out.Type = "editor"
		case *core.DateField, *core.AutodateField:
			out.Type = "date"
		case *core.JSONField:
			out.Type = "json"
		case *core.GeoPointField:
			out.Type = "geoPoint"
		case *core.SelectField:
			out.Type = "text"
			if v.IsMultiple() {
				out.Type = "json"
			}
		case *core.RelationField:
			out.Type = "text" // the related records may not be shared: the ids travel as values
			if v.IsMultiple() {
				out.Type = "json"
			}
		case *core.VectorField:
			out.Type, out.Size = "vector", v.Dimension
		default:
			continue
		}
		fields = append(fields, out)
	}
	return fields
}

func (f nodeField) build() (core.Field, error) {
	if !nodeFieldRegex.MatchString(f.Name) || strings.EqualFold(f.Name, "id") {
		return nil, fmt.Errorf("invalid field name %q", f.Name)
	}
	switch f.Type {
	case "text":
		return &core.TextField{Name: f.Name, Max: 5 << 20}, nil
	case "number":
		return &core.NumberField{Name: f.Name}, nil
	case "bool":
		return &core.BoolField{Name: f.Name}, nil
	case "email":
		return &core.EmailField{Name: f.Name}, nil
	case "url":
		return &core.URLField{Name: f.Name}, nil
	case "editor":
		return &core.EditorField{Name: f.Name}, nil
	case "date":
		return &core.DateField{Name: f.Name}, nil
	case "json":
		return &core.JSONField{Name: f.Name, MaxSize: 5 << 20}, nil
	case "geoPoint":
		return &core.GeoPointField{Name: f.Name}, nil
	case "vector":
		if f.Size < 1 || f.Size > 16000 {
			return nil, fmt.Errorf("invalid vector size of %q", f.Name)
		}
		return &core.VectorField{Name: f.Name, Dimension: f.Size}, nil
	}
	return nil, fmt.Errorf("unsupported field type %q", f.Type)
}

// nodePublicationSchema returns the schema of the published (and selected) collections and its hash.
func nodePublicationSchema(app core.App, publication string, only []string) ([]nodeCollectionSchema, string, error) {
	var excludeRaw string
	if err := app.DB().NewQuery("SELECT exclude::text FROM {{_node_publications}} WHERE id = {:id}").
		Bind(dbx.Params{"id": publication}).Row(&excludeRaw); err != nil {
		return nil, "", err
	}
	exclude := map[string][]string{}
	_ = json.Unmarshal([]byte(excludeRaw), &exclude)

	owners := []string{}
	if err := app.DB().NewQuery("SELECT owner FROM {{_node_pub_resources}} WHERE publication = {:id} AND owner LIKE 'collection:%' ORDER BY owner").
		Bind(dbx.Params{"id": publication}).Column(&owners); err != nil {
		return nil, "", err
	}
	schema := []nodeCollectionSchema{}
	for _, owner := range owners {
		if len(only) > 0 && !slices.Contains(only, owner) {
			continue
		}
		c, err := app.FindCollectionByNameOrId(strings.TrimPrefix(owner, nodeCollectionPrefix))
		if err != nil {
			continue // deleted at the source
		}
		schema = append(schema, nodeCollectionSchema{Id: c.Id, Name: c.Name, Fields: nodeFieldsOf(c, exclude[c.Name])})
	}
	raw, err := json.Marshal(schema)
	return schema, nodeSHA(raw), err
}

// nodeAttachCapture adds or removes the capture trigger of the collections, following what is published.
func nodeAttachCapture(tx core.App) error {
	published := []string{}
	if err := tx.DB().NewQuery("SELECT DISTINCT owner FROM {{_node_pub_resources}} WHERE owner LIKE 'collection:%'").Column(&published); err != nil {
		return err
	}
	attached := []struct {
		Table string `db:"tbl"`
		Def   string `db:"def"`
	}{}
	if err := tx.DB().NewQuery(`SELECT c.relname AS tbl, pg_get_triggerdef(t.oid) AS def FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid WHERE t.tgname = 'node_sync_capture_record' AND c.relnamespace = current_schema()::regnamespace`).
		All(&attached); err != nil {
		return err
	}
	wanted := map[string]string{} // table -> collection id
	for _, owner := range published {
		c, err := tx.FindCollectionByNameOrId(strings.TrimPrefix(owner, nodeCollectionPrefix))
		if err == nil && nodeTableRegex.MatchString(c.Name) && nodeCidRegex.MatchString(c.Id) {
			wanted[c.Name] = c.Id
		}
	}
	for _, t := range attached {
		if _, ok := wanted[t.Table]; ok {
			delete(wanted, t.Table)
			continue
		}
		if nodeTableRegex.MatchString(t.Table) {
			if _, err := tx.DB().NewQuery("DROP TRIGGER node_sync_capture_record ON {{" + t.Table + "}}").Execute(); err != nil {
				return err
			}
		}
	}
	for table, cid := range wanted {
		if _, err := tx.DB().NewQuery("CREATE TRIGGER node_sync_capture_record AFTER INSERT OR UPDATE OR DELETE ON {{" + table +
			"}} FOR EACH ROW EXECUTE FUNCTION node_sync_capture_record('" + cid + "')").Execute(); err != nil {
			return err
		}
	}
	return nil
}

// nodeLoadRecord returns the shared fields of a published record, nil when it is gone or no longer published.
func nodeLoadRecord(app core.App, publication, key string) (json.RawMessage, error) {
	parts := strings.SplitN(key, ":", 3)
	if len(parts) != 3 {
		return nil, nil
	}
	var count int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM {{_node_pub_resources}} WHERE publication = {:p} AND owner = {:o}").
		Bind(dbx.Params{"p": publication, "o": nodeCollectionPrefix + parts[1]}).Row(&count); err != nil || count == 0 {
		return nil, err
	}
	c, err := app.FindCollectionByNameOrId(parts[1])
	if err != nil || !nodeTableRegex.MatchString(c.Name) {
		return nil, nil
	}
	schema, _, err := nodePublicationSchema(app, publication, []string{nodeCollectionPrefix + parts[1]})
	if err != nil || len(schema) == 0 {
		return nil, err
	}
	values, err := nodeRowValues(app, c.Name, parts[2], nodeFieldNames(schema[0].Fields), false)
	if errors.Is(err, errNodeNoRow) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(values)
}

func nodeFieldNames(fields []nodeField) []string {
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = f.Name
	}
	return names
}

var errNodeNoRow = errors.New("no row")

// nodeRowValues reads the given columns of a row as JSON values.
func nodeRowValues(app core.App, table, id string, fields []string, lock bool) (map[string]any, error) {
	q := "SELECT to_jsonb(t)::text FROM {{" + table + "}} t WHERE t.id = {:id}"
	if lock {
		q += " FOR UPDATE"
	}
	var raw string
	if err := app.DB().NewQuery(q).Bind(dbx.Params{"id": id}).Row(&raw); err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, errNodeNoRow
		}
		return nil, err
	}
	all := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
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
// Copy collections (subscriber)
// -------------------------------------------------------------------

type nodeCopyCollection struct {
	RemoteId string `db:"remote_id"`
	LocalId  string `db:"local_id"`
	Fields   string `db:"fields"`
}

func nodeCopyCollections(app core.App, subscription string) ([]nodeCopyCollection, error) {
	rows := []nodeCopyCollection{}
	err := app.DB().NewQuery("SELECT remote_id, local_id, fields::text AS fields FROM {{_node_copy_collections}} WHERE subscription = {:s}").
		Bind(dbx.Params{"s": subscription}).All(&rows)
	return rows, err
}

// nodeSyncSchema creates the copy collections and adds new fields. An existing collection is never reused, and a
// field removed at the source stays in the copy.
func nodeSyncSchema(ctx context.Context, app core.App, peer *nodePeer, sub *nodeSubscription) (bool, error) {
	out := struct {
		Hash        string                 `json:"hash"`
		Collections []nodeCollectionSchema `json:"collections"`
	}{}
	if err := nodeCall(ctx, app, peer, http.MethodGet,
		"/publications/"+sub.Publication+"/schema?"+nodeOnlyQuery(sub).Encode(), nil, &out); err != nil {
		return false, err
	}
	if len(out.Collections) > 100 {
		return false, errors.New("too many collections")
	}

	existing, err := nodeCopyCollections(app, sub.Id)
	if err != nil {
		return false, err
	}
	changed := false
	for _, remote := range out.Collections {
		if !nodeCidRegex.MatchString(remote.Id) || !nodeTableRegex.MatchString(remote.Name) || len(remote.Fields) > 300 {
			return false, errors.New("invalid schema from the peer")
		}
		var known *nodeCopyCollection
		for i := range existing {
			if existing[i].RemoteId == remote.Id {
				known = &existing[i]
			}
		}

		err := app.RunInTransaction(func(tx core.App) error {
			var collection *core.Collection
			types := map[string]string{}
			if known != nil {
				c, err := tx.FindCollectionByNameOrId(known.LocalId)
				if err != nil {
					return errNodeNoCopy
				}
				collection = c
				for _, f := range nodeFieldsOf(c, nil) {
					types[f.Name] = f.Type
				}
			} else {
				base := "peer_" + strings.ReplaceAll(peer.Alias, "-", "_") + "_" + remote.Name
				if len(base) > 55 {
					base = base[:46] + "_" + nodeSHA([]byte(base))[:8]
				}
				name := base
				for i := 2; ; i++ {
					if _, err := tx.FindCollectionByNameOrId(name); err != nil && !tx.HasTable(name) {
						break
					}
					name = base + "_" + strconv.Itoa(i)
				}
				collection = core.NewBaseCollection(name) // nil rules: superusers only
			}

			added := known == nil
			for _, f := range remote.Fields {
				if old, ok := types[f.Name]; ok {
					if old != f.Type {
						return nodeErr(409, "schema_conflict", fmt.Sprintf("field %q of %q changed from %s to %s; unsubscribe with purge and subscribe again",
							f.Name, remote.Name, old, f.Type))
					}
					continue
				}
				field, err := f.build()
				if err != nil {
					return err
				}
				collection.Fields.Add(field)
				added = true
			}
			if !added {
				return nil
			}
			changed = true
			if err := tx.Save(collection); err != nil {
				return fmt.Errorf("copy collection of %q: %w", remote.Name, err)
			}
			fields, _ := json.Marshal(nodeFieldNames(remote.Fields))
			if _, err := tx.DB().NewQuery(`INSERT INTO {{_node_copy_collections}} (subscription, remote_id, local_id, fields)
				VALUES ({:s}, {:r}, {:l}, {:f}::jsonb) ON CONFLICT (subscription, remote_id) DO UPDATE SET fields = excluded.fields`).
				Bind(dbx.Params{"s": sub.Id, "r": remote.Id, "l": collection.Id, "f": string(fields)}).Execute(); err != nil {
				return err
			}
			if known == nil {
				if _, err := tx.DB().NewQuery("CREATE TRIGGER node_sync_guard_record BEFORE INSERT OR UPDATE OR DELETE ON {{" + collection.Name +
					"}} FOR EACH ROW EXECUTE FUNCTION node_sync_guard_record('" + sub.Id + "')").Execute(); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return false, err
		}
	}

	// new columns need their values: read everything again
	if _, err := app.DB().NewQuery("UPDATE {{_node_subscriptions}} SET schema_hash = {:h} WHERE id = {:id}").
		Bind(dbx.Params{"h": out.Hash, "id": sub.Id}).Execute(); err != nil {
		return false, err
	}
	return changed && len(existing) > 0, nil
}
