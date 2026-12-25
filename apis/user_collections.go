package apis

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/dbutils"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Private collections of the regular users: a user creates, changes and drops tables of their own, and nobody else
// (but a superuser) can read or write them. It is off unless PB_USER_COLLECTIONS=true.
//
// Design:
//   - every user gets a short prefix once ("u" + 8 letters or digits + "_", derived from the user id and stored in
//     _user_spaces) and a table is <prefix><name>, eg. u7k2m9qxa_notes. The prefix keeps the tables of the users apart
//     and away from the system tables, so no two users can collide and nobody can take a system name
//   - the name is at most 40 characters, so a table stays far inside the 63 bytes of a PostgreSQL identifier (longer
//     names are truncated silently by PostgreSQL, which the collection validation now refuses)
//   - the access rules are fixed by the server: all five rules only let the owner in, so the normal records API, the
//     realtime subscriptions, the batch API and the MCP record tools work on the table with the token or the API key
//     of the user, and the user can't loosen the rules
//   - only simple field types are allowed (no file, password, vector or rich auth fields) and the indexes are built by
//     the server from field names, so a user never writes SQL; relations only point to the user's own tables
//   - a user has a limited number of tables and fields; the tables are dropped with the user
//
// Settings (environment): PB_USER_COLLECTIONS, PB_USER_COLLECTIONS_MAX (default 20), PB_USER_COLLECTION_MAX_FIELDS (default 50).

const (
	userSpacePrefixLen   = 10 // "u" + 8 + "_"
	userCollectionNameMx = 40
	userCollectionIdxMax = 10
)

var userCollectionNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func userCollectionsEnabled() bool {
	v, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("PB_USER_COLLECTIONS")))
	return v
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && n > 0 {
		return n
	}
	return def
}

func bindUserCollections(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	// the tables of a user are dropped with the user
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if c := e.Record.Collection(); c != nil && c.IsAuth() && c.Name != core.CollectionNameSuperusers {
			dropUserCollections(e.App, e.Record.Id)
			forgetShares(e.App, e.Record.Id)
			_, _ = e.App.DB().NewQuery(`DELETE FROM {{_user_quotas}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": e.Record.Id}).Execute()
			forgetLimits()
		}
		return e.Next()
	})

	g := rg.Group("/my").Bind(RequireAuth(), userCollectionsAccess())
	g.GET("/space", userSpaceView)
	g.GET("/collections", userCollectionList)
	g.POST("/collections", userCollectionCreate)
	g.GET("/collections/{name}", userCollectionView)
	g.PATCH("/collections/{name}", userCollectionUpdate)
	g.DELETE("/collections/{name}", userCollectionDelete)
	bindUserCollectionShares(g)
	bindUserCollectionLimits(rg)

	// storage limits
	app.OnRecordCreate().BindFunc(userQuotaHook(true))
	app.OnRecordUpdate().BindFunc(userQuotaHook(false))
}

func userCollectionsAccess() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "__userCollectionsAccess__",
		Func: func(e *core.RequestEvent) error {
			if e.HasSuperuserAuth() {
				return e.ForbiddenError("Superusers manage the collections with /api/collections.", nil)
			}
			if !userCollectionsEnabled() {
				return e.ForbiddenError("Private collections are turned off on this server.", nil)
			}
			return e.Next()
		},
	}
}

// ---- the prefix of a user --------------------------------------------------------------------------------------

var prefixEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// userPrefix returns the prefix of the user, made on first use.
func userPrefix(app core.App, user, userCollection string) (string, error) {
	var prefix string
	if err := app.DB().NewQuery(`SELECT [[prefix]] FROM {{_user_spaces}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Row(&prefix); err == nil && prefix != "" {
		return prefix, nil
	}
	for salt := 0; salt < 20; salt++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", user, salt)))
		prefix = "u" + prefixEnc.EncodeToString(sum[:])[:8] + "_"
		res, err := app.DB().NewQuery(`INSERT INTO {{_user_spaces}} ([[user]], [[ownerCollection]], [[prefix]]) VALUES ({:u}, {:c}, {:p}) ON CONFLICT DO NOTHING`).
			Bind(dbx.Params{"u": user, "c": userCollection, "p": prefix}).Execute()
		if err != nil {
			return "", err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return prefix, nil
		}
		// the user row exists (a parallel request) or the prefix is taken by another user
		var got string
		if err := app.DB().NewQuery(`SELECT [[prefix]] FROM {{_user_spaces}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Row(&got); err == nil && got != "" {
			return got, nil
		}
	}
	return "", errors.New("no free prefix")
}

type userColl struct {
	Id    string `db:"collection"`
	Short string `db:"name"`
}

func ownedCollections(app core.App, user string) ([]userColl, error) {
	var rows []userColl
	err := app.DB().NewQuery(`SELECT [[collection]], [[name]] FROM {{_user_collections}} WHERE [[owner]] = {:u} ORDER BY [[name]]`).Bind(dbx.Params{"u": user}).All(&rows)
	return rows, err
}

func dropUserCollections(app core.App, user string) {
	rows, _ := ownedCollections(app, user)
	// a table that others point to with a relation can only go after them: repeat until nothing is left to drop
	for pass := 0; pass < 10 && len(rows) > 0; pass++ {
		left := rows[:0]
		for _, r := range rows {
			c, err := app.FindCollectionByNameOrId(r.Id)
			if err != nil {
				continue
			}
			if app.Delete(c) != nil {
				left = append(left, r)
			}
		}
		rows = left
	}
	_, _ = app.DB().NewQuery(`DELETE FROM {{_user_collection_shares}} WHERE [[collection]] IN (SELECT [[collection]] FROM {{_user_collections}} WHERE [[owner]] = {:u})`).Bind(dbx.Params{"u": user}).Execute()
	_, _ = app.DB().NewQuery(`DELETE FROM {{_user_collections}} WHERE [[owner]] = {:u}`).Bind(dbx.Params{"u": user}).Execute()
	_, _ = app.DB().NewQuery(`DELETE FROM {{_user_spaces}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Execute()
}

// shortName turns "notes" or "u7k2m9qxa_notes" into "notes" and checks it.
func shortName(prefix, name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.TrimPrefix(name, prefix)
	if !userCollectionNameRe.MatchString(name) {
		return "", fmt.Errorf("the table name is 1 to %d characters: a letter, then letters, digits or underscores", userCollectionNameMx)
	}
	return name, nil
}

// ---- fields ----------------------------------------------------------------------------------------------------

// allowed keys of a field per type (everything else is dropped); "name", "type", "required", "presentable" and
// "hidden" are always allowed.
var userFieldKeys = map[string][]string{
	"text":     {"min", "max", "pattern"},
	"number":   {"min", "max", "onlyInt"},
	"bool":     {},
	"email":    {},
	"url":      {},
	"date":     {"min", "max"},
	"select":   {"values", "maxSelect"},
	"json":     {"maxSize"},
	"editor":   {"maxSize"},
	"autodate": {"onCreate", "onUpdate"},
	"geoPoint": {},
	"relation": {"maxSelect", "minSelect"},
}

// buildField turns the input of the user into the JSON of a field, with the allowed keys only.
func buildField(app core.App, user string, in map[string]any, own map[string]userColl) (map[string]any, error) {
	typ, _ := in["type"].(string)
	keys, ok := userFieldKeys[typ]
	if !ok {
		return nil, fmt.Errorf("the field type %q is not available (use text, number, bool, email, url, date, select, json, editor, autodate, geoPoint or relation)", typ)
	}
	out := map[string]any{}
	for _, k := range append([]string{"name", "type", "required", "presentable", "hidden"}, keys...) {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	if name, _ := out["name"].(string); name == "" {
		return nil, errors.New("every field needs a name")
	}
	if typ == "relation" {
		target, _ := in["collection"].(string)
		target = strings.ToLower(strings.TrimSpace(target))
		var id string
		for short, c := range own {
			if short == target || c.Id == target {
				id = c.Id
			}
		}
		if id == "" {
			return nil, fmt.Errorf("the relation field %q must point to one of your own tables (by its short name, created before this one)", out["name"])
		}
		out["collectionId"] = id
		out["cascadeDelete"] = false
	}
	return out, nil
}

// buildIndexes makes the index statements from [{"fields": [...], "unique": true}]; the user never writes SQL.
func buildIndexes(c *core.Collection, in []any) ([]string, error) {
	if len(in) > userCollectionIdxMax {
		return nil, fmt.Errorf("at most %d indexes", userCollectionIdxMax)
	}
	var out []string
	tmp := &core.Collection{Name: c.Name}
	for _, raw := range in {
		m, _ := raw.(map[string]any)
		list, _ := m["fields"].([]any)
		if len(list) == 0 || len(list) > 5 {
			return nil, errors.New("an index needs 1 to 5 fields")
		}
		cols := make([]string, 0, len(list))
		for _, f := range list {
			name, _ := f.(string)
			if name != "id" && c.Fields.GetByName(name) == nil {
				return nil, fmt.Errorf("the index field %q does not exist", name)
			}
			cols = append(cols, "`"+name+"`")
		}
		sum := sha256.Sum256([]byte(c.Name + "|" + strings.Join(cols, ",")))
		unique, _ := m["unique"].(bool)
		tmp.AddIndex("idx_"+hex.EncodeToString(sum[:])[:16], unique, strings.Join(cols, ", "), "")
	}
	out = append(out, tmp.Indexes...)
	return out, nil
}

// ---- views -----------------------------------------------------------------------------------------------------

func userCollectionJSON(c *core.Collection, short string) map[string]any {
	fields := []map[string]any{}
	for _, f := range c.Fields {
		if f.GetSystem() {
			continue
		}
		raw, _ := json.Marshal(f)
		m := map[string]any{}
		_ = json.Unmarshal(raw, &m)
		for _, drop := range []string{"id", "system"} {
			delete(m, drop)
		}
		fields = append(fields, m)
	}
	return map[string]any{
		"id": c.Id, "name": c.Name, "shortName": short, "fields": fields, "indexes": c.Indexes,
		"recordsUrl": "/api/collections/" + c.Name + "/records",
	}
}

func userSpaceView(e *core.RequestEvent) error {
	prefix, err := userPrefix(e.App, e.Auth.Id, e.Auth.Collection().Name)
	if err != nil {
		return e.InternalServerError("Failed to read your space.", err)
	}
	rows, _ := ownedCollections(e.App, e.Auth.Id)
	names := []string{}
	for _, r := range rows {
		names = append(names, prefix+r.Short)
	}
	l := limitsFor(e.App, e.Auth.Id)
	return e.JSON(http.StatusOK, map[string]any{
		"prefix": prefix, "maxCollections": lim(l.MaxCollections), "maxFields": lim(l.MaxFields), "limits": l.view(), "maxNameLength": userCollectionNameMx,
		"fieldTypes": fieldTypeNames(userFieldKeys), "collections": names,
		"usage": userUsageView(e.App, e.Auth.Id, rows, prefix), "maxShares": lim(l.MaxShares),
	})
}

func fieldTypeNames(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func userCollectionList(e *core.RequestEvent) error {
	prefix, err := userPrefix(e.App, e.Auth.Id, e.Auth.Collection().Name)
	if err != nil {
		return e.InternalServerError("Failed to read your space.", err)
	}
	rows, _ := ownedCollections(e.App, e.Auth.Id)
	items := []map[string]any{}
	for _, r := range rows {
		if c, err := e.App.FindCollectionByNameOrId(r.Id); err == nil {
			items = append(items, userCollectionJSON(c, r.Short))
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"prefix": prefix, "items": items})
}

func findOwned(e *core.RequestEvent, name string) (*core.Collection, string, error) {
	prefix, err := userPrefix(e.App, e.Auth.Id, e.Auth.Collection().Name)
	if err != nil {
		return nil, "", err
	}
	short, err := shortName(prefix, name)
	if err != nil {
		return nil, "", e.NotFoundError("Table not found.", nil)
	}
	var id string
	if err := e.App.DB().NewQuery(`SELECT [[collection]] FROM {{_user_collections}} WHERE [[owner]] = {:u} AND [[name]] = {:n}`).Bind(dbx.Params{"u": e.Auth.Id, "n": short}).Row(&id); err != nil {
		return nil, "", e.NotFoundError("Table not found.", nil)
	}
	c, err := e.App.FindCollectionByNameOrId(id)
	if err != nil {
		return nil, "", e.NotFoundError("Table not found.", nil)
	}
	return c, short, nil
}

func userCollectionView(e *core.RequestEvent) error {
	c, short, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, userCollectionJSON(c, short))
}

// ---- create, update, delete ------------------------------------------------------------------------------------

type userCollectionBody struct {
	Name        string           `json:"name"`
	Fields      []map[string]any `json:"fields"`
	Indexes     []any            `json:"indexes"`
	DropMissing bool             `json:"dropMissing"`
}

func validationMessage(err error) string {
	var ve validation.Errors
	if errors.As(err, &ve) {
		parts := make([]string, 0, len(ve))
		for k, v := range ve {
			parts = append(parts, k+": "+v.Error())
		}
		sort.Strings(parts)
		return strings.Join(parts, "; ")
	}
	return err.Error()
}

func ownMap(e *core.RequestEvent) map[string]userColl {
	rows, _ := ownedCollections(e.App, e.Auth.Id)
	m := map[string]userColl{}
	for _, r := range rows {
		m[r.Short] = r
	}
	return m
}

func userCollectionCreate(e *core.RequestEvent) error {
	var body userCollectionBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	prefix, err := userPrefix(e.App, e.Auth.Id, e.Auth.Collection().Name)
	if err != nil {
		return e.InternalServerError("Failed to read your space.", err)
	}
	short, err := shortName(prefix, body.Name)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	limits := limitsFor(e.App, e.Auth.Id)
	if len(body.Fields) == 0 || len(body.Fields) > limits.MaxFields {
		return e.BadRequestError(fmt.Sprintf("A table has 1 to %s fields.", limitText(limits.MaxFields)), nil)
	}
	own := ownMap(e)
	if _, exists := own[short]; exists {
		return e.BadRequestError("You already have a table with this name.", nil)
	}

	var result map[string]any
	err = e.App.RunInTransaction(func(tx core.App) error {
		// one creation at a time per user: parallel requests can't pass the limit together
		if _, err := tx.DB().NewQuery(`SELECT pg_advisory_xact_lock(hashtext({:k}))`).Bind(dbx.Params{"k": "usercoll:" + e.Auth.Id}).Execute(); err != nil {
			return err
		}
		var n int
		_ = tx.DB().NewQuery(`SELECT COUNT(*) FROM {{_user_collections}} WHERE [[owner]] = {:u}`).Bind(dbx.Params{"u": e.Auth.Id}).Row(&n)
		if n >= limits.MaxCollections {
			return &userCollErr{fmt.Sprintf("You can have at most %s tables.", limitText(limits.MaxCollections))}
		}
		c := core.NewBaseCollection(prefix + short)
		applyRules(c, e.Auth.Id, e.Auth.Collection().Name, nil)
		for _, in := range body.Fields {
			f, err := buildField(tx, e.Auth.Id, in, own)
			if err != nil {
				return &userCollErr{err.Error()}
			}
			raw, _ := json.Marshal(f)
			if err := c.Fields.AddMarshaledJSON(raw); err != nil {
				return &userCollErr{"invalid field: " + err.Error()}
			}
		}
		if len(body.Indexes) > 0 {
			idx, err := buildIndexes(c, body.Indexes)
			if err != nil {
				return &userCollErr{err.Error()}
			}
			c.Indexes = idx
		}
		if err := tx.Save(c); err != nil {
			return &userCollErr{validationMessage(err)}
		}
		if _, err := tx.DB().NewQuery(`INSERT INTO {{_user_collections}} ([[collection]], [[owner]], [[ownerCollection]], [[name]]) VALUES ({:c}, {:u}, {:oc}, {:n})`).
			Bind(dbx.Params{"c": c.Id, "u": e.Auth.Id, "oc": e.Auth.Collection().Name, "n": short}).Execute(); err != nil {
			return err
		}
		result = userCollectionJSON(c, short)
		return nil
	})
	if err != nil {
		var ue *userCollErr
		if errors.As(err, &ue) {
			return e.BadRequestError(ue.msg, nil)
		}
		return e.InternalServerError("Failed to create the table.", err)
	}
	return e.JSON(http.StatusOK, result)
}

type userCollErr struct{ msg string }

func (u *userCollErr) Error() string { return u.msg }

func userCollectionUpdate(e *core.RequestEvent) error {
	var body userCollectionBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	c, short, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	limits := limitsFor(e.App, e.Auth.Id)
	if len(body.Fields) > limits.MaxFields {
		return e.BadRequestError(fmt.Sprintf("A table has at most %s fields.", limitText(limits.MaxFields)), nil)
	}
	own := ownMap(e)
	delete(own, short) // no relation to itself
	var result map[string]any
	err = e.App.RunInTransaction(func(tx core.App) error {
		c, err := tx.FindCollectionByNameOrId(c.Id)
		if err != nil {
			return err
		}
		if body.Fields != nil {
			next := core.NewFieldsList()
			for _, f := range c.Fields {
				if f.GetSystem() {
					next.Add(f)
				}
			}
			named := map[string]bool{}
			renamed := map[string]string{} // lower case old name -> new name
			for _, in := range body.Fields {
				f, err := buildField(tx, e.Auth.Id, in, own)
				if err != nil {
					return &userCollErr{err.Error()}
				}
				oldName, _ := in["renameFrom"].(string)
				if oldName == "" {
					oldName, _ = f["name"].(string)
				}
				if old := c.Fields.GetByName(oldName); old != nil && old.GetSystem() {
					return &userCollErr{fmt.Sprintf("the field %q is a system field", oldName)}
				} else if old != nil {
					if old.Type() != f["type"] {
						return &userCollErr{fmt.Sprintf("the type of the field %q can't change", oldName)}
					}
					f["id"] = old.GetId()
					named[oldName] = true
					if newName, _ := f["name"].(string); newName != old.GetName() {
						renamed[strings.ToLower(old.GetName())] = newName
					}
				}
				raw, _ := json.Marshal(f)
				if err := next.AddMarshaledJSON(raw); err != nil {
					return &userCollErr{"invalid field: " + err.Error()}
				}
			}
			if !body.DropMissing {
				for _, f := range c.Fields {
					if !f.GetSystem() && !named[f.GetName()] {
						next.Add(f)
					}
				}
			}
			userFields := 0
			for _, f := range next {
				if !f.GetSystem() {
					userFields++
				}
			}
			if userFields > limits.MaxFields {
				return &userCollErr{fmt.Sprintf("A table has at most %s fields.", limitText(limits.MaxFields))}
			}
			c.Fields = next
			if body.Indexes == nil {
				// an index on a field that is gone goes with it
				kept := []string{}
				for _, idx := range c.Indexes {
					ok, changed := true, false
					parsed := dbutils.ParseIndex(idx)
					for i, col := range parsed.Columns {
						name := strings.Trim(col.Name, "`\"")
						if newName, found := renamed[strings.ToLower(name)]; found {
							name, changed = newName, true
							parsed.Columns[i].Name = newName
						}
						if c.Fields.GetByName(name) == nil {
							ok = false
						}
					}
					if ok && changed {
						kept = append(kept, parsed.Build())
					} else if ok {
						kept = append(kept, idx)
					}
				}
				c.Indexes = kept
			}
		}
		if body.Indexes != nil {
			idx, err := buildIndexes(c, body.Indexes)
			if err != nil {
				return &userCollErr{err.Error()}
			}
			c.Indexes = idx
		}
		if err := tx.Save(c); err != nil {
			return &userCollErr{validationMessage(err)}
		}
		result = userCollectionJSON(c, short)
		return nil
	})
	if err != nil {
		var ue *userCollErr
		if errors.As(err, &ue) {
			return e.BadRequestError(ue.msg, nil)
		}
		return e.InternalServerError("Failed to update the table.", err)
	}
	return e.JSON(http.StatusOK, result)
}

func userCollectionDelete(e *core.RequestEvent) error {
	c, _, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM {{_user_collection_shares}} WHERE [[collection]] = {:c}`).Bind(dbx.Params{"c": c.Id}).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM {{_user_collections}} WHERE [[collection]] = {:c}`).Bind(dbx.Params{"c": c.Id}).Execute(); err != nil {
			return err
		}
		return tx.Delete(c)
	})
	if err != nil {
		return e.BadRequestError("Failed to delete the table: "+err.Error(), nil)
	}
	return e.NoContent(http.StatusNoContent)
}
