package apis

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// Sharing and storage limits of the private collections (see user_collections.go).
//
// Sharing: the owner of a table lets other users in with a permission:
//   - read:  list and view the records
//   - write: read, and create, update and delete records
//
// The fields, the indexes, the sharing and the drop stay with the owner. The shares are stored in
// _user_collection_shares and written into the five rules of the collection (a list of "(@request.auth.id = ... )"
// terms), so the normal records API, realtime and the record tools apply them. A table has a limited number of
// shares, and a share goes away with its user.
//
// Limits: PB_USER_STORAGE_MB (default 100): the total size of the tables of a user, PB_USER_COLLECTION_MAX_RECORDS
// (default 100000): the records of a table, PB_USER_COLLECTION_MAX_SHARES (default 20): the users a table is shared
// with. A table that reached a limit refuses new records (and the updates, for the size) but deletes still work. The
// records written by a user the table is shared with count for the owner.

var userPrefixedRe = regexp.MustCompile(`^u[a-z2-7]{8}_[a-z][a-z0-9_]*$`)

type userShare struct {
	User           string `db:"user" json:"user"`
	UserCollection string `db:"userCollection" json:"-"`
	Permission     string `db:"permission" json:"permission"`
	Created        string `db:"created" json:"created"`
}

func principalTerm(id, coll string) string {
	return fmt.Sprintf(`(@request.auth.id = %q && @request.auth.collectionName = %q)`, id, coll)
}

// applyRules writes the five rules of a table: the owner and the shared users read, the owner and the "write" users change.
func applyRules(c *core.Collection, owner, ownerColl string, shares []userShare) {
	read := []string{principalTerm(owner, ownerColl)}
	write := []string{principalTerm(owner, ownerColl)}
	for _, s := range shares {
		t := principalTerm(s.User, s.UserCollection)
		read = append(read, t)
		if s.Permission == "write" {
			write = append(write, t)
		}
	}
	r, w := strings.Join(read, " || "), strings.Join(write, " || ")
	c.ListRule, c.ViewRule, c.CreateRule, c.UpdateRule, c.DeleteRule = &r, &r, &w, &w, &w
}

func tableShares(app core.App, collection string) ([]userShare, error) {
	var items []userShare
	err := app.DB().NewQuery(`SELECT [[user]], [[userCollection]], [[permission]], [[created]]::text AS [[created]] FROM {{_user_collection_shares}} WHERE [[collection]] = {:c} ORDER BY [[created]]`).
		Bind(dbx.Params{"c": collection}).All(&items)
	return items, err
}

// refreshRules rewrites the rules of a table from the shares.
func refreshRules(app core.App, collectionId string) error {
	var owner, ownerColl string
	if err := app.DB().NewQuery(`SELECT [[owner]], [[ownerCollection]] FROM {{_user_collections}} WHERE [[collection]] = {:c}`).Bind(dbx.Params{"c": collectionId}).Row(&owner, &ownerColl); err != nil {
		return err
	}
	c, err := app.FindCollectionByNameOrId(collectionId)
	if err != nil {
		return err
	}
	shares, err := tableShares(app, collectionId)
	if err != nil {
		return err
	}
	applyRules(c, owner, ownerColl, shares)
	return app.Save(c)
}

// forgetShares removes the shares of a deleted user and rewrites the rules of those tables.
func forgetShares(app core.App, user string) {
	var ids []string
	_ = app.DB().NewQuery(`SELECT [[collection]] FROM {{_user_collection_shares}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Column(&ids)
	_, _ = app.DB().NewQuery(`DELETE FROM {{_user_collection_shares}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Execute()
	for _, id := range ids {
		_ = refreshRules(app, id)
	}
}

// ---- routes ----------------------------------------------------------------------------------------------------

func bindUserCollectionShares(g *router.RouterGroup[*core.RequestEvent]) {
	g.GET("/collections/{name}/shares", shareList)
	g.PUT("/collections/{name}/shares", shareSet)
	g.DELETE("/collections/{name}/shares/{user}", shareRemove)
	g.GET("/shared", sharedList)
	g.GET("/shared/{name}", sharedView)
	g.DELETE("/shared/{name}", sharedLeave)
}

// resolveShareUser finds a regular user (not a superuser, not a support visitor) by id or e-mail.
func resolveShareUser(app core.App, ref string) (id, coll, name string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return
	}
	cols, err := app.FindAllCollections(core.CollectionTypeAuth)
	if err != nil {
		return
	}
	for _, c := range cols {
		if c.Name == core.CollectionNameSuperusers || c.Name == supportGuestCollection {
			continue
		}
		var r *core.Record
		if strings.Contains(ref, "@") {
			r, _ = app.FindAuthRecordByEmail(c, ref)
		} else {
			r, _ = app.FindRecordById(c, ref)
		}
		if r != nil {
			n := r.GetString("name")
			if n == "" {
				n = r.GetString("username")
			}
			return r.Id, c.Name, n, true
		}
	}
	return
}

func shareList(e *core.RequestEvent) error {
	c, _, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	items, err := tableShares(e.App, c.Id)
	if err != nil {
		return e.InternalServerError("Failed to list the shares.", err)
	}
	out := make([]map[string]any, 0, len(items))
	for _, s := range items {
		name := "deleted user"
		if rec, err := e.App.FindRecordById(s.UserCollection, s.User); err == nil {
			if name = rec.GetString("name"); name == "" {
				name = rec.GetString("username")
			}
		}
		out = append(out, map[string]any{"user": s.User, "name": name, "permission": s.Permission, "created": s.Created})
	}
	return e.JSON(http.StatusOK, map[string]any{"name": c.Name, "items": out, "maxShares": lim(limitsFor(e.App, e.Auth.Id).MaxShares)})
}

func shareSet(e *core.RequestEvent) error {
	body := struct {
		User       string `json:"user"`
		Permission string `json:"permission"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if body.Permission == "" {
		body.Permission = "read"
	}
	if body.Permission != "read" && body.Permission != "write" {
		return e.BadRequestError("permission must be read or write.", nil)
	}
	c, _, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	id, coll, name, ok := resolveShareUser(e.App, body.User)
	if !ok {
		return e.NotFoundError("User not found.", nil)
	}
	if id == e.Auth.Id {
		return e.BadRequestError("The table is already yours.", nil)
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`SELECT pg_advisory_xact_lock(hashtext({:k}))`).Bind(dbx.Params{"k": "usershare:" + c.Id}).Execute(); err != nil {
			return err
		}
		var n int
		_ = tx.DB().NewQuery(`SELECT COUNT(*) FROM {{_user_collection_shares}} WHERE [[collection]] = {:c} AND [[user]] <> {:u}`).Bind(dbx.Params{"c": c.Id, "u": id}).Row(&n)
		if n >= limitsFor(tx, e.Auth.Id).MaxShares {
			return &userCollErr{fmt.Sprintf("A table can be shared with at most %s users.", limitText(limitsFor(tx, e.Auth.Id).MaxShares))}
		}
		if _, err := tx.DB().NewQuery(`
			INSERT INTO {{_user_collection_shares}} ([[collection]], [[user]], [[userCollection]], [[permission]]) VALUES ({:c}, {:u}, {:uc}, {:p})
			ON CONFLICT ([[collection]], [[user]]) DO UPDATE SET [[permission]] = EXCLUDED.[[permission]]`).
			Bind(dbx.Params{"c": c.Id, "u": id, "uc": coll, "p": body.Permission}).Execute(); err != nil {
			return err
		}
		return refreshRules(tx, c.Id)
	})
	if err != nil {
		var ue *userCollErr
		if errors.As(err, &ue) {
			return e.BadRequestError(ue.msg, nil)
		}
		return e.InternalServerError("Failed to share the table.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"table": c.Name, "user": id, "name": name, "permission": body.Permission})
}

func shareRemove(e *core.RequestEvent) error {
	c, _, err := findOwned(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	ref := e.Request.PathValue("user")
	if id, _, _, ok := resolveShareUser(e.App, ref); ok {
		ref = id
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		res, err := tx.DB().NewQuery(`DELETE FROM {{_user_collection_shares}} WHERE [[collection]] = {:c} AND [[user]] = {:u}`).Bind(dbx.Params{"c": c.Id, "u": ref}).Execute()
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return &userCollErr{"This user has no access to the table."}
		}
		return refreshRules(tx, c.Id)
	})
	if err != nil {
		var ue *userCollErr
		if errors.As(err, &ue) {
			return e.NotFoundError(ue.msg, nil)
		}
		return e.InternalServerError("Failed to remove the share.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

type sharedRow struct {
	Collection string `db:"collection"`
	Permission string `db:"permission"`
	Owner      string `db:"owner"`
	OwnerColl  string `db:"ownerCollection"`
}

func sharedWithMe(app core.App, user string) []sharedRow {
	var rows []sharedRow
	_ = app.DB().NewQuery(`
		SELECT s.[[collection]], s.[[permission]], u.[[owner]], u.[[ownerCollection]]
		FROM {{_user_collection_shares}} s JOIN {{_user_collections}} u ON u.[[collection]] = s.[[collection]]
		WHERE s.[[user]] = {:u} ORDER BY s.[[created]]`).Bind(dbx.Params{"u": user}).All(&rows)
	return rows
}

func sharedItem(app core.App, r sharedRow) map[string]any {
	c, err := app.FindCollectionByNameOrId(r.Collection)
	if err != nil {
		return nil
	}
	v := userCollectionJSON(c, "")
	delete(v, "shortName")
	delete(v, "indexes")
	v["permission"] = r.Permission
	owner := "deleted user"
	if rec, err := app.FindRecordById(r.OwnerColl, r.Owner); err == nil {
		if owner = rec.GetString("name"); owner == "" {
			owner = rec.GetString("username")
		}
	}
	v["owner"] = owner
	return v
}

func sharedList(e *core.RequestEvent) error {
	items := []map[string]any{}
	for _, r := range sharedWithMe(e.App, e.Auth.Id) {
		if it := sharedItem(e.App, r); it != nil {
			items = append(items, it)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func findShared(e *core.RequestEvent, name string) (*sharedRow, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !userPrefixedRe.MatchString(name) {
		return nil, e.NotFoundError("Table not found.", nil)
	}
	c, err := e.App.FindCollectionByNameOrId(name)
	if err != nil {
		return nil, e.NotFoundError("Table not found.", nil)
	}
	for _, r := range sharedWithMe(e.App, e.Auth.Id) {
		if r.Collection == c.Id {
			return &r, nil
		}
	}
	return nil, e.NotFoundError("Table not found.", nil)
}

func sharedView(e *core.RequestEvent) error {
	r, err := findShared(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, sharedItem(e.App, *r))
}

func sharedLeave(e *core.RequestEvent) error {
	r, err := findShared(e, e.Request.PathValue("name"))
	if err != nil {
		return err
	}
	err = e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM {{_user_collection_shares}} WHERE [[collection]] = {:c} AND [[user]] = {:u}`).Bind(dbx.Params{"c": r.Collection, "u": e.Auth.Id}).Execute(); err != nil {
			return err
		}
		return refreshRules(tx, r.Collection)
	})
	if err != nil {
		return e.InternalServerError("Failed to leave the table.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- storage limits --------------------------------------------------------------------------------------------

type usageEntry struct {
	at      time.Time
	bytes   int64
	records int
}

var (
	usageMu    sync.Mutex
	usageCache = map[string]usageEntry{} // by collection id for the records, by "u:"+owner for the bytes
)

// tableUsage returns the size of all the tables of the owner and the number of records of the table (cached a few seconds).
func tableUsage(app core.App, owner, collection, table string) (bytes int64, records int) {
	now := time.Now()
	usageMu.Lock()
	b, okb := usageCache["u:"+owner]
	r, okr := usageCache["c:"+collection]
	usageMu.Unlock()
	if !okb || now.Sub(b.at) > 5*time.Second {
		var names []string
		_ = app.DB().NewQuery(`SELECT c.[[name]] FROM {{_user_collections}} u JOIN {{_collections}} c ON c.[[id]] = u.[[collection]] WHERE u.[[owner]] = {:o}`).Bind(dbx.Params{"o": owner}).Column(&names)
		var total int64
		for _, n := range names {
			total += tableBytes(app, n)
		}
		b = usageEntry{at: now, bytes: total}
		usageMu.Lock()
		usageCache["u:"+owner] = b
		usageMu.Unlock()
	}
	if !okr || now.Sub(r.at) > 5*time.Second {
		var n int
		if userPrefixedRe.MatchString(table) {
			_ = app.DB().NewQuery(`SELECT COUNT(*) FROM {{` + table + `}}`).Row(&n)
		}
		r = usageEntry{at: now, records: n}
		usageMu.Lock()
		usageCache["c:"+collection] = r
		usageMu.Unlock()
	}
	return b.bytes, r.records
}

// tableBytes is the size of the data of a table: the sum of its rows, so deleting records gives the space back at once
// (the size of the files only shrinks after a VACUUM FULL, which would block users who deleted their data).
func tableBytes(app core.App, table string) int64 {
	if !userPrefixedRe.MatchString(table) {
		return 0
	}
	var n int64
	_ = app.DB().NewQuery(`SELECT COALESCE(SUM(pg_column_size(t)), 0) FROM {{` + table + `}} t`).Row(&n)
	return n
}

func usageForget(owner, collection string) {
	usageMu.Lock()
	delete(usageCache, "u:"+owner)
	delete(usageCache, "c:"+collection)
	usageMu.Unlock()
}

// userQuotaHook refuses a new record (or a change) in a table of a user who reached a limit.
func userQuotaHook(creating bool) func(e *core.RecordEvent) error {
	return func(e *core.RecordEvent) error {
		c := e.Record.Collection()
		if c == nil || !userPrefixedRe.MatchString(c.Name) || !userCollectionsEnabled() {
			return e.Next()
		}
		var owner string
		if err := e.App.DB().NewQuery(`SELECT [[owner]] FROM {{_user_collections}} WHERE [[collection]] = {:c}`).Bind(dbx.Params{"c": c.Id}).Row(&owner); err != nil {
			return e.Next() // not a table of a user
		}
		bytes, records := tableUsage(e.App, owner, c.Id, c.Name)
		ol := limitsFor(e.App, owner)
		if bytes >= ol.storageBytes() {
			return router.NewApiError(http.StatusForbidden, fmt.Sprintf("The storage of this table's owner is full (%s MB). Delete data to write again.", limitText(ol.StorageMB)), nil)
		}
		if creating && records >= ol.MaxRecords {
			return router.NewApiError(http.StatusForbidden, fmt.Sprintf("A table holds at most %s records.", limitText(ol.MaxRecords)), nil)
		}
		if creating {
			usageMu.Lock()
			if r, ok := usageCache["c:"+c.Id]; ok {
				r.records++
				usageCache["c:"+c.Id] = r
			}
			usageMu.Unlock()
		}
		return e.Next()
	}
}

func userUsageView(app core.App, owner string, tables []userColl, prefix string) map[string]any {
	var total int64
	items := []map[string]any{}
	for _, t := range tables {
		name := prefix + t.Short
		var size int64
		var n int
		size = tableBytes(app, name)
		_ = app.DB().NewQuery(`SELECT COUNT(*) FROM {{` + name + `}}`).Row(&n)
		total += size
		items = append(items, map[string]any{"name": name, "bytes": size, "records": n})
	}
	l := limitsFor(app, owner)
	return map[string]any{"bytes": total, "limitMB": lim(l.StorageMB), "maxRecordsPerTable": lim(l.MaxRecords), "tables": items}
}
