package apis

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

// Personal API keys: a long lived secret (bbu_...) that acts as its user, for the AI agents and the programs of that
// user. Send it like a token (Authorization: Bearer bbu_...): every route, the websocket and the MCP server accept it and
// the permissions are those of the user. Only the SHA-256 hash is stored, a key can expire and is revoked at once.
// A key cannot create other keys (the user signs in with a password, an SSO token or the OAuth2 flow for that).

const (
	userAPIKeyPrefix   = "bbu_"
	apiKeyAuthStoreKey = "bbAuthByAPIKey"
	userAPIKeyMax      = 20
	userAPIKeyCacheTTL = 30 * time.Second
)

type apiKeyHit struct {
	user, collection string
	expires          time.Time
	until            time.Time
}

var apiKeyCache = struct {
	sync.Mutex
	m map[string]apiKeyHit
}{m: map[string]apiKeyHit{}}

func apiKeyForget() { apiKeyCache.Lock(); apiKeyCache.m = map[string]apiKeyHit{}; apiKeyCache.Unlock() }

// findUserByAPIKey returns the user of a valid personal API key (nil otherwise).
func findUserByAPIKey(app core.App, key string) *core.Record {
	if len(key) < 20 || len(key) > 100 {
		return nil
	}
	h := ssoHash(key)
	now := time.Now()
	apiKeyCache.Lock()
	hit, ok := apiKeyCache.m[h]
	apiKeyCache.Unlock()
	if !ok || now.After(hit.until) {
		var row struct {
			User       string `db:"user"`
			Collection string `db:"collection"`
			Expires    string `db:"expires"`
			Id         string `db:"id"`
		}
		err := app.DB().NewQuery(`SELECT [[id]], [[user]], [[collection]], COALESCE([[expires]]::text, '') AS [[expires]] FROM {{_user_api_keys}} WHERE [[keyHash]] = {:h}`).Bind(dbx.Params{"h": h}).One(&row)
		if err != nil {
			return nil
		}
		hit = apiKeyHit{user: row.User, collection: row.Collection, until: now.Add(userAPIKeyCacheTTL)}
		if row.Expires != "" {
			if t, err := time.Parse("2006-01-02 15:04:05.999999-07", row.Expires); err == nil {
				hit.expires = t
			} else if t, err := time.Parse(time.RFC3339Nano, row.Expires); err == nil {
				hit.expires = t
			}
		}
		apiKeyCache.Lock()
		if len(apiKeyCache.m) > 5000 {
			apiKeyCache.m = map[string]apiKeyHit{}
		}
		apiKeyCache.m[h] = hit
		apiKeyCache.Unlock()
		go app.DB().NewQuery(`UPDATE {{_user_api_keys}} SET [[lastUsed]] = NOW() WHERE [[id]] = {:i} AND ([[lastUsed]] IS NULL OR [[lastUsed]] < NOW() - INTERVAL '1 minute')`).Bind(dbx.Params{"i": row.Id}).Execute()
	}
	if !hit.expires.IsZero() && now.After(hit.expires) {
		return nil
	}
	rec, err := app.FindRecordById(hit.collection, hit.user)
	if err != nil || !rec.Collection().IsAuth() || rec.Collection().Name == core.CollectionNameSuperusers {
		return nil
	}
	return rec
}

func apiKeyView(id, name, prefix, createdBy, expires, lastUsed, created string) map[string]any {
	return map[string]any{"id": id, "name": name, "prefix": prefix, "createdBy": createdBy, "expires": expires, "lastUsed": lastUsed, "created": created}
}

// createUserAPIKey makes a key for a user; the key is returned once.
func createUserAPIKey(app core.App, user *core.Record, name string, expires *time.Time, createdBy string) (string, map[string]any, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", nil, errAPIKey("name is required (at most 80 characters).")
	}
	var n int
	_ = app.DB().NewQuery(`SELECT COUNT(*) FROM {{_user_api_keys}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user.Id}).Row(&n)
	if n >= userAPIKeyMax {
		return "", nil, errAPIKey("A user can have at most 20 API keys: delete one first.")
	}
	key := userAPIKeyPrefix + security.RandomStringWithAlphabet(40, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	prefix := key[:len(userAPIKeyPrefix)+4]
	var exp any
	expStr := ""
	if expires != nil {
		exp = expires.UTC().Format(time.RFC3339)
		expStr = exp.(string)
	}
	var id string
	err := app.DB().NewQuery(`INSERT INTO {{_user_api_keys}} ([[user]], [[collection]], [[name]], [[keyHash]], [[keyPrefix]], [[createdBy]], [[expires]])
		VALUES ({:u}, {:c}, {:n}, {:h}, {:p}, {:by}, {:e}) RETURNING [[id]]`).
		Bind(dbx.Params{"u": user.Id, "c": user.Collection().Name, "n": name, "h": ssoHash(key), "p": prefix, "by": createdBy, "e": exp}).Row(&id)
	if err != nil {
		return "", nil, err
	}
	return key, apiKeyView(id, name, prefix, createdBy, expStr, "", time.Now().UTC().Format(time.RFC3339)), nil
}

type errAPIKey string

func (e errAPIKey) Error() string { return string(e) }

func bindUserAPIKeys(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	// the keys of a user are removed with the user
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if c := e.Record.Collection(); c != nil && c.IsAuth() {
			_, _ = e.App.DB().NewQuery(`DELETE FROM {{_user_api_keys}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": e.Record.Id}).Execute()
			_, _ = e.App.DB().NewQuery(`DELETE FROM {{_sso_links}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": e.Record.Id}).Execute()
			apiKeyForget()
		}
		return e.Next()
	})

	g := rg.Group("/api-keys").Bind(RequireAuth(), notSuperuserKeys())
	g.GET("", apiKeyList)
	g.POST("", apiKeyCreate)
	g.DELETE("/{id}", apiKeyDelete)

	// a superuser makes a key for any user (an agent account, a user of an external system)
	rg.POST("/admin/users/{id}/api-keys", apiKeyAdminCreate).Bind(RequireSuperuserAuth())
	rg.GET("/admin/users/{id}/api-keys", apiKeyAdminList).Bind(RequireSuperuserAuth())
	rg.DELETE("/admin/api-keys/{id}", apiKeyAdminDelete).Bind(RequireSuperuserAuth())
}

// notSuperuserKeys: the superusers manage the keys of the users through /api/admin/..., and a request that is itself
// authenticated by an API key cannot create keys.
func notSuperuserKeys() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "__apiKeysUsersOnly__",
		Func: func(e *core.RequestEvent) error {
			if e.HasSuperuserAuth() {
				return e.ForbiddenError("Superusers manage the keys of the users with /api/admin/users/{id}/api-keys.", nil)
			}
			if e.Request.Method == http.MethodPost {
				if v, _ := e.Get(apiKeyAuthStoreKey).(bool); v {
					return e.ForbiddenError("An API key cannot create other API keys: sign in with a password or a token.", nil)
				}
			}
			return e.Next()
		},
	}
}

type apiKeyBody struct {
	Name        string `json:"name"`
	ExpiresDays int    `json:"expiresDays"`
}

// maxAPIKeyDays keeps the expiry date far from the overflow of time.Duration.
const maxAPIKeyDays = 36500

func (b apiKeyBody) validate() error {
	if b.ExpiresDays < 0 || b.ExpiresDays > maxAPIKeyDays {
		return errors.New("expiresDays must be between 1 and 36500 (0 or omitted: the key does not expire).")
	}
	return nil
}

func (b apiKeyBody) expires() *time.Time {
	if b.ExpiresDays <= 0 {
		return nil
	}
	t := time.Now().Add(time.Duration(b.ExpiresDays) * 24 * time.Hour)
	return &t
}

func apiKeyRows(app core.App, user string) ([]map[string]any, error) {
	type row struct {
		Id        string `db:"id"`
		Name      string `db:"name"`
		Prefix    string `db:"keyPrefix"`
		CreatedBy string `db:"createdBy"`
		Expires   string `db:"expires"`
		LastUsed  string `db:"lastUsed"`
		Created   string `db:"created"`
	}
	rows := []row{}
	err := app.DB().NewQuery(`SELECT [[id]], [[name]], [[keyPrefix]], [[createdBy]], COALESCE([[expires]]::text, '') AS [[expires]], COALESCE([[lastUsed]]::text, '') AS [[lastUsed]], [[created]]::text AS [[created]]
		FROM {{_user_api_keys}} WHERE [[user]] = {:u} ORDER BY [[created]] DESC`).Bind(dbx.Params{"u": user}).All(&rows)
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, apiKeyView(r.Id, r.Name, r.Prefix, r.CreatedBy, r.Expires, r.LastUsed, r.Created))
	}
	return out, err
}

func apiKeyList(e *core.RequestEvent) error {
	items, err := apiKeyRows(e.App, e.Auth.Id)
	if err != nil {
		return e.InternalServerError("Failed to list the keys.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func apiKeyCreate(e *core.RequestEvent) error {
	var b apiKeyBody
	if err := e.BindBody(&b); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if err := b.validate(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	key, view, err := createUserAPIKey(e.App, e.Auth, b.Name, b.expires(), "self")
	if err != nil {
		if _, ok := err.(errAPIKey); ok {
			return e.BadRequestError(err.Error(), nil)
		}
		return e.InternalServerError("Failed to create the key.", err)
	}
	view["apiKey"] = key
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, view)
}

func apiKeyDelete(e *core.RequestEvent) error {
	res, err := e.App.DB().NewQuery(`DELETE FROM {{_user_api_keys}} WHERE [[id]] = {:i} AND [[user]] = {:u}`).Bind(dbx.Params{"i": e.Request.PathValue("id"), "u": e.Auth.Id}).Execute()
	if err != nil {
		return e.InternalServerError("Failed to delete the key.", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e.NotFoundError("Key not found.", nil)
	}
	apiKeyForget()
	return e.NoContent(http.StatusNoContent)
}

func apiKeyAdminUser(e *core.RequestEvent) (*core.Record, error) {
	col := e.Request.URL.Query().Get("collection")
	if col == "" {
		col = "users"
	}
	c, err := e.App.FindCollectionByNameOrId(col)
	if err != nil || !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
		return nil, e.BadRequestError("collection must be an auth collection (not the superusers).", nil)
	}
	rec, err := e.App.FindRecordById(c, e.Request.PathValue("id"))
	if err != nil {
		return nil, e.NotFoundError("User not found.", nil)
	}
	return rec, nil
}

func apiKeyAdminCreate(e *core.RequestEvent) error {
	rec, err := apiKeyAdminUser(e)
	if err != nil {
		return err
	}
	var b apiKeyBody
	if err := e.BindBody(&b); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if err := b.validate(); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	key, view, err := createUserAPIKey(e.App, rec, b.Name, b.expires(), "admin")
	if err != nil {
		if _, ok := err.(errAPIKey); ok {
			return e.BadRequestError(err.Error(), nil)
		}
		return e.InternalServerError("Failed to create the key.", err)
	}
	view["apiKey"] = key
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, view)
}

func apiKeyAdminList(e *core.RequestEvent) error {
	rec, err := apiKeyAdminUser(e)
	if err != nil {
		return err
	}
	items, err := apiKeyRows(e.App, rec.Id)
	if err != nil {
		return e.InternalServerError("Failed to list the keys.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func apiKeyAdminDelete(e *core.RequestEvent) error {
	if _, err := e.App.DB().NewQuery(`DELETE FROM {{_user_api_keys}} WHERE [[id]] = {:i}`).Bind(dbx.Params{"i": e.Request.PathValue("id")}).Execute(); err != nil {
		return e.InternalServerError("Failed to delete the key.", err)
	}
	apiKeyForget()
	return e.NoContent(http.StatusNoContent)
}
