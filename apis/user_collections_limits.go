package apis

import (
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// The limits of the private collections (tables, fields, shares, records per table, storage). A superuser sets them
// for every user (the general limits) and for single users, with the API and the MCP tool user_collection_limits:
//
//	a value of the user  >  the general value (row "*")  >  the environment variable  >  the built-in default
//
// -1 means unlimited. Environment: PB_USER_COLLECTIONS_MAX (20), PB_USER_COLLECTION_MAX_FIELDS (50),
// PB_USER_COLLECTION_MAX_SHARES (20), PB_USER_COLLECTION_MAX_RECORDS (100000), PB_USER_STORAGE_MB (100).

const generalLimitsKey = "*"

// userLimits are the effective limits of a user; a field is math.MaxInt for "unlimited".
type userLimits struct {
	StorageMB      int
	MaxRecords     int
	MaxCollections int
	MaxFields      int
	MaxShares      int
}

type limitRow struct {
	User           string         `db:"user"`
	StorageMB      sql.NullInt64  `db:"storageMB"`
	MaxRecords     sql.NullInt64  `db:"maxRecords"`
	MaxCollections sql.NullInt64  `db:"maxCollections"`
	MaxFields      sql.NullInt64  `db:"maxFields"`
	MaxShares      sql.NullInt64  `db:"maxShares"`
	Note           string         `db:"note"`
	Updated        sql.NullString `db:"updated"`
}

func envLimits() userLimits {
	return userLimits{
		StorageMB: envInt("PB_USER_STORAGE_MB", 100), MaxRecords: envInt("PB_USER_COLLECTION_MAX_RECORDS", 100000),
		MaxCollections: envInt("PB_USER_COLLECTIONS_MAX", 20), MaxFields: envInt("PB_USER_COLLECTION_MAX_FIELDS", 50),
		MaxShares: envInt("PB_USER_COLLECTION_MAX_SHARES", 20),
	}
}

func (r limitRow) applyTo(l *userLimits) {
	set := func(dst *int, v sql.NullInt64) {
		if !v.Valid {
			return
		}
		if v.Int64 < 0 {
			*dst = math.MaxInt32
		} else if v.Int64 > 0 {
			*dst = int(v.Int64)
		}
	}
	set(&l.StorageMB, r.StorageMB)
	set(&l.MaxRecords, r.MaxRecords)
	set(&l.MaxCollections, r.MaxCollections)
	set(&l.MaxFields, r.MaxFields)
	set(&l.MaxShares, r.MaxShares)
}

var (
	limitsMu    sync.Mutex
	limitsCache = map[string]struct {
		at time.Time
		l  userLimits
	}{}
)

func forgetLimits() {
	limitsMu.Lock()
	limitsCache = map[string]struct {
		at time.Time
		l  userLimits
	}{}
	limitsMu.Unlock()
}

// limitsFor returns the effective limits of a user (cached a few seconds).
func limitsFor(app core.App, user string) userLimits {
	limitsMu.Lock()
	if c, ok := limitsCache[user]; ok && time.Since(c.at) < 5*time.Second {
		limitsMu.Unlock()
		return c.l
	}
	limitsMu.Unlock()
	l := envLimits()
	for _, key := range []string{generalLimitsKey, user} {
		var r limitRow
		if err := app.DB().NewQuery(`SELECT [[user]], [[storageMB]], [[maxRecords]], [[maxCollections]], [[maxFields]], [[maxShares]], [[note]] FROM {{_user_quotas}} WHERE [[user]] = {:u}`).
			Bind(dbx.Params{"u": key}).One(&r); err == nil {
			r.applyTo(&l)
		}
	}
	limitsMu.Lock()
	limitsCache[user] = struct {
		at time.Time
		l  userLimits
	}{time.Now(), l}
	limitsMu.Unlock()
	return l
}

func lim(n int) any {
	if n >= math.MaxInt32 {
		return "unlimited"
	}
	return n
}

func (l userLimits) view() map[string]any {
	return map[string]any{
		"storageMB": lim(l.StorageMB), "maxRecords": lim(l.MaxRecords), "maxCollections": lim(l.MaxCollections),
		"maxFields": lim(l.MaxFields), "maxShares": lim(l.MaxShares),
	}
}

func (l userLimits) storageBytes() int64 {
	if l.StorageMB >= math.MaxInt32 {
		return math.MaxInt64
	}
	return int64(l.StorageMB) << 20
}

func limitText(n int) string {
	if n >= math.MaxInt32 {
		return "unlimited"
	}
	return fmt.Sprint(n)
}

// ---- superuser API ---------------------------------------------------------------------------------------------

func bindUserCollectionLimits(rg *router.RouterGroup[*core.RequestEvent]) {
	g := rg.Group("/admin/user-collections").Bind(RequireSuperuserAuth())
	g.GET("/limits", limitsList)
	g.PUT("/limits", limitsSet)
	g.GET("/limits/{user}", limitsGet)
	g.DELETE("/limits/{user}", limitsClear)
	g.GET("/usage", limitsUsage)
}

func rowView(r limitRow) map[string]any {
	v := func(n sql.NullInt64) any {
		if !n.Valid {
			return nil
		}
		return n.Int64
	}
	return map[string]any{"user": r.User, "storageMB": v(r.StorageMB), "maxRecords": v(r.MaxRecords), "maxCollections": v(r.MaxCollections),
		"maxFields": v(r.MaxFields), "maxShares": v(r.MaxShares), "note": r.Note}
}

func allLimitRows(app core.App) []limitRow {
	var rows []limitRow
	_ = app.DB().NewQuery(`SELECT [[user]], [[storageMB]], [[maxRecords]], [[maxCollections]], [[maxFields]], [[maxShares]], [[note]] FROM {{_user_quotas}} ORDER BY [[user]]`).All(&rows)
	return rows
}

func limitsList(e *core.RequestEvent) error {
	var general any
	users := []map[string]any{}
	for _, r := range allLimitRows(e.App) {
		if r.User == generalLimitsKey {
			general = rowView(r)
			continue
		}
		users = append(users, rowView(r))
	}
	return e.JSON(http.StatusOK, map[string]any{
		"environment": envLimits().view(), "general": general, "effectiveGeneral": limitsFor(e.App, "").view(), "users": users,
	})
}

// limitsUserRef turns an id or an e-mail into a user id ("*" and "general" are the general limits).
func limitsUserRef(app core.App, ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == generalLimitsKey || strings.EqualFold(ref, "general") {
		return generalLimitsKey, true
	}
	id, _, _, ok := resolveShareUser(app, ref)
	return id, ok
}

func limitsGet(e *core.RequestEvent) error {
	id, ok := limitsUserRef(e.App, e.Request.PathValue("user"))
	if !ok {
		return e.NotFoundError("User not found.", nil)
	}
	out := map[string]any{"user": id, "effective": limitsFor(e.App, id).view()}
	for _, r := range allLimitRows(e.App) {
		if r.User == id {
			out["override"] = rowView(r)
		}
	}
	if id != generalLimitsKey {
		prefix, _ := userPrefix(e.App, id, "users")
		rows, _ := ownedCollections(e.App, id)
		out["usage"] = userUsageView(e.App, id, rows, prefix)
	}
	return e.JSON(http.StatusOK, out)
}

func limitsSet(e *core.RequestEvent) error {
	body := map[string]any{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	ref, _ := body["user"].(string)
	id, ok := limitsUserRef(e.App, ref)
	if !ok {
		return e.NotFoundError("User not found.", nil)
	}
	cols := []string{"storageMB", "maxRecords", "maxCollections", "maxFields", "maxShares"}
	set := []string{}
	params := dbx.Params{"u": id}
	for _, c := range cols {
		v, present := body[c]
		if !present {
			continue
		}
		if v == nil {
			params[c] = nil // back to the inherited value
		} else if f, isNum := v.(float64); isNum && (f == -1 || (f >= 1 && f <= 1e9)) && f == math.Trunc(f) {
			params[c] = int64(f)
		} else {
			return e.BadRequestError(c+" must be a whole number of at least 1, -1 (unlimited) or null (inherit).", nil)
		}
		set = append(set, c)
	}
	if len(set) == 0 {
		return e.BadRequestError("Give at least one of storageMB, maxRecords, maxCollections, maxFields, maxShares.", nil)
	}
	note, _ := body["note"].(string)
	if len(note) > 200 {
		return e.BadRequestError("The note is too long (max 200 characters).", nil)
	}
	params["note"] = note
	colsSQL, valsSQL, upd := "[[user]]", "{:u}", "[[updated]] = NOW()"
	for _, c := range set {
		colsSQL += ", [[" + c + "]]"
		valsSQL += ", {:" + c + "}"
		upd += ", [[" + c + "]] = EXCLUDED.[[" + c + "]]"
	}
	if _, present := body["note"]; present {
		colsSQL += ", [[note]]"
		valsSQL += ", {:note}"
		upd += ", [[note]] = EXCLUDED.[[note]]"
	}
	if _, err := e.App.DB().NewQuery(`INSERT INTO {{_user_quotas}} (` + colsSQL + `) VALUES (` + valsSQL + `) ON CONFLICT ([[user]]) DO UPDATE SET ` + upd).Bind(params).Execute(); err != nil {
		return e.InternalServerError("Failed to save the limits.", err)
	}
	forgetLimits()
	return limitsGet(withPathUser(e, id))
}

// withPathUser lets limitsGet answer for a user id after a save.
func withPathUser(e *core.RequestEvent, id string) *core.RequestEvent {
	e.Request.SetPathValue("user", id)
	return e
}

func limitsClear(e *core.RequestEvent) error {
	ref := e.Request.PathValue("user")
	id, ok := limitsUserRef(e.App, ref)
	if !ok {
		// the user may be gone: an id that has an override can still be cleared
		var n int
		_ = e.App.DB().NewQuery(`SELECT COUNT(*) FROM {{_user_quotas}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": ref}).Row(&n)
		if n == 0 {
			return e.NotFoundError("User not found.", nil)
		}
		id = ref
	}
	if _, err := e.App.DB().NewQuery(`DELETE FROM {{_user_quotas}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": id}).Execute(); err != nil {
		return e.InternalServerError("Failed to clear the limits.", err)
	}
	forgetLimits()
	return e.NoContent(http.StatusNoContent)
}

// limitsUsage lists who uses the most storage.
func limitsUsage(e *core.RequestEvent) error {
	type row struct {
		Owner  string `db:"owner" json:"user"`
		Tables int    `db:"tables" json:"tables"`
		Bytes  int64  `db:"bytes" json:"bytes"`
	}
	var rows []row
	if err := e.App.DB().NewQuery(`
		SELECT u.[[owner]], COUNT(*) AS [[tables]], 0 AS [[bytes]] FROM {{_user_collections}} u GROUP BY u.[[owner]] LIMIT 1000`).All(&rows); err != nil {
		return e.InternalServerError("Failed to read the usage.", err)
	}
	for i := range rows {
		var names []string
		_ = e.App.DB().NewQuery(`SELECT c.[[name]] FROM {{_user_collections}} u JOIN {{_collections}} c ON c.[[id]] = u.[[collection]] WHERE u.[[owner]] = {:o}`).Bind(dbx.Params{"o": rows[i].Owner}).Column(&names)
		for _, n := range names {
			rows[i].Bytes += tableBytes(e.App, n)
		}
	}
	sort.Slice(rows, func(a, b int) bool { return rows[a].Bytes > rows[b].Bytes })
	if len(rows) > 200 {
		rows = rows[:200]
	}
	items := []map[string]any{}
	for _, r := range rows {
		l := limitsFor(e.App, r.Owner)
		items = append(items, map[string]any{"user": r.Owner, "tables": r.Tables, "bytes": r.Bytes, "limitMB": lim(l.StorageMB)})
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}
