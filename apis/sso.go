package apis

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	"github.com/bosbase/bosbase-enterprise/tools/security"
	"github.com/golang-jwt/jwt/v5"
)

// Single sign-on for external applications: the users of another system use BosBase (records, files, chat, calls, AI
// memory, MCP ...) with their own identity, without a second password.
//
// A superuser registers an application (POST /api/sso/apps). The application then signs its users in, in one of two ways:
//
//  1. Server to server (RFC 8693 style token exchange, like Supabase / Hasura "backend for frontend"): its backend calls
//     POST /api/sso/token with its API key and the user (id, email, name). The key never reaches a browser.
//  2. External JWT (like Supabase "third party auth"): the browser sends the JWT that the application (or an identity
//     provider such as Auth0, Clerk, Firebase, Keycloak) issued, and BosBase verifies it with the JWKS URL or the shared
//     secret of the application. No secret is needed in the browser, and no call from the backend.
//
// Both return a BosBase token for a user of an auth collection. The user is found through the link (application, external
// id), created on first sign-in (allowCreate), or an existing user with the same email is linked (linkExisting).

const (
	ssoApps           = "_sso_apps"
	ssoLinks          = "_sso_links"
	ssoKeyPrefix      = "bbsso_"
	ssoMaxSeconds     = 30 * 24 * 3600
	ssoJWKSTTL        = 10 * time.Minute
	ssoJWKSMinRefetch = 30 * time.Second
	ssoPerMinute      = 120
)

type ssoApp struct {
	Id           string `db:"id" json:"id"`
	Name         string `db:"name" json:"name"`
	Collection   string `db:"collection" json:"collection"`
	KeyHash      string `db:"keyHash" json:"-"`
	KeyPrefix    string `db:"keyPrefix" json:"keyPrefix"`
	JwksUrl      string `db:"jwksUrl" json:"jwksUrl"`
	HmacSecret   string `db:"hmacSecret" json:"-"`
	Issuer       string `db:"issuer" json:"issuer"`
	Audience     string `db:"audience" json:"audience"`
	AllowCreate  bool   `db:"allowCreate" json:"allowCreate"`
	LinkExisting bool   `db:"linkExisting" json:"linkExisting"`
	TrustEmail   bool   `db:"trustEmail" json:"trustEmail"`
	TokenSeconds int    `db:"tokenSeconds" json:"tokenSeconds"`
	Enabled      bool   `db:"enabled" json:"enabled"`
	LastUsed     string `db:"lastUsed" json:"lastUsed"`
	Created      string `db:"created" json:"created"`
}

const ssoAppColumns = `[[id]], [[name]], [[collection]], [[keyHash]], [[keyPrefix]], [[jwksUrl]], [[hmacSecret]], [[issuer]], [[audience]],
	[[allowCreate]], [[linkExisting]], [[trustEmail]], [[tokenSeconds]], [[enabled]], COALESCE([[lastUsed]]::text, '') AS [[lastUsed]], [[created]]::text AS [[created]]`

func (a *ssoApp) view(app core.App) map[string]any {
	return map[string]any{
		"id": a.Id, "name": a.Name, "collection": a.Collection, "keyPrefix": a.KeyPrefix, "hasKey": a.KeyHash != "",
		"jwksUrl": a.JwksUrl, "hasSecret": a.HmacSecret != "", "issuer": a.Issuer, "audience": a.Audience,
		"allowCreate": a.AllowCreate, "linkExisting": a.LinkExisting, "trustEmail": a.TrustEmail,
		"tokenSeconds": a.TokenSeconds, "enabled": a.Enabled, "lastUsed": a.LastUsed, "created": a.Created,
	}
}

func bindSSOApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	admin := rg.Group("/sso/apps").Bind(RequireSuperuserAuth())
	admin.GET("", ssoAppList)
	admin.POST("", ssoAppCreate)
	admin.PATCH("/{id}", ssoAppUpdate)
	admin.DELETE("/{id}", ssoAppDelete)
	admin.POST("/{id}/rotate-key", ssoAppRotate)
	admin.GET("/{id}/links", ssoAppLinks)

	// public: the caller proves itself with the API key or with a JWT
	rg.POST("/sso/token", ssoToken)
}

// ------------------------------------------------------------------- administration

type ssoAppPayload struct {
	Name         *string `json:"name"`
	Collection   *string `json:"collection"`
	JwksUrl      *string `json:"jwksUrl"`
	HmacSecret   *string `json:"hmacSecret"`
	Issuer       *string `json:"issuer"`
	Audience     *string `json:"audience"`
	AllowCreate  *bool   `json:"allowCreate"`
	LinkExisting *bool   `json:"linkExisting"`
	TrustEmail   *bool   `json:"trustEmail"`
	TokenSeconds *int    `json:"tokenSeconds"`
	Enabled      *bool   `json:"enabled"`
	// ApiKey: true (default on create) generates an API key for the server to server exchange.
	ApiKey *bool `json:"apiKey"`
}

func ssoNewKey() (key, hash, prefix string) {
	key = ssoKeyPrefix + security.RandomStringWithAlphabet(40, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	return key, ssoHash(key), key[:len(ssoKeyPrefix)+4]
}

func ssoHash(key string) string { h := sha256.Sum256([]byte(key)); return hex.EncodeToString(h[:]) }

func ssoApply(e *core.RequestEvent, a *ssoApp, p *ssoAppPayload, isNew bool) error {
	if p.Name != nil {
		a.Name = strings.TrimSpace(*p.Name)
	}
	if a.Name == "" || len(a.Name) > 100 {
		return e.BadRequestError("name is required (at most 100 characters).", nil)
	}
	if p.Collection != nil {
		a.Collection = strings.TrimSpace(*p.Collection)
	}
	if a.Collection == "" {
		a.Collection = "users"
	}
	if c, err := e.App.FindCollectionByNameOrId(a.Collection); err != nil || !c.IsAuth() || c.Name == core.CollectionNameSuperusers {
		return e.BadRequestError("collection must be an existing auth collection (not the superusers).", nil)
	}
	if p.JwksUrl != nil {
		u := strings.TrimSpace(*p.JwksUrl)
		if u != "" {
			pu, err := url.Parse(u)
			if err != nil || pu.Host == "" || (pu.Scheme != "https" && pu.Scheme != "http") {
				return e.BadRequestError("jwksUrl must be an https URL.", nil)
			}
		}
		a.JwksUrl = u
	}
	if p.HmacSecret != nil {
		if s := *p.HmacSecret; s != "" {
			if len(s) < 32 {
				return e.BadRequestError("hmacSecret must have at least 32 characters.", nil)
			}
			enc, err := encryptIntegrationSecret(e.App, s)
			if err != nil {
				return e.InternalServerError("Failed to store the secret.", err)
			}
			a.HmacSecret = enc
		} else {
			a.HmacSecret = ""
		}
	}
	if p.Issuer != nil {
		a.Issuer = strings.TrimSpace(*p.Issuer)
	}
	if p.Audience != nil {
		a.Audience = strings.TrimSpace(*p.Audience)
	}
	if (a.JwksUrl != "" || a.HmacSecret != "") && a.Issuer == "" && a.Audience == "" {
		return e.BadRequestError("With a JWKS URL or a secret, set the issuer or the audience that the JWTs must carry (otherwise any JWT signed by the same key would be accepted).", nil)
	}
	if p.AllowCreate != nil {
		a.AllowCreate = *p.AllowCreate
	}
	if p.LinkExisting != nil {
		a.LinkExisting = *p.LinkExisting
	}
	if p.TrustEmail != nil {
		a.TrustEmail = *p.TrustEmail
	}
	if p.TokenSeconds != nil {
		a.TokenSeconds = *p.TokenSeconds
	}
	if a.TokenSeconds < 60 || a.TokenSeconds > ssoMaxSeconds {
		return e.BadRequestError("tokenSeconds must be between 60 and 2592000 (30 days).", nil)
	}
	if p.Enabled != nil {
		a.Enabled = *p.Enabled
	}
	return nil
}

func ssoSave(e *core.RequestEvent, a *ssoApp, isNew bool) error {
	params := dbx.Params{"id": a.Id, "name": a.Name, "col": a.Collection, "kh": a.KeyHash, "kp": a.KeyPrefix, "ju": a.JwksUrl, "hs": a.HmacSecret,
		"iss": a.Issuer, "aud": a.Audience, "ac": a.AllowCreate, "le": a.LinkExisting, "te": a.TrustEmail, "ts": a.TokenSeconds, "en": a.Enabled}
	var q string
	if isNew {
		q = `INSERT INTO {{_sso_apps}} ([[name]], [[collection]], [[keyHash]], [[keyPrefix]], [[jwksUrl]], [[hmacSecret]], [[issuer]], [[audience]],
			[[allowCreate]], [[linkExisting]], [[trustEmail]], [[tokenSeconds]], [[enabled]])
			VALUES ({:name}, {:col}, {:kh}, {:kp}, {:ju}, {:hs}, {:iss}, {:aud}, {:ac}, {:le}, {:te}, {:ts}, {:en}) RETURNING [[id]]`
		return e.App.DB().NewQuery(q).Bind(params).Row(&a.Id)
	}
	q = `UPDATE {{_sso_apps}} SET [[name]]={:name}, [[collection]]={:col}, [[keyHash]]={:kh}, [[keyPrefix]]={:kp}, [[jwksUrl]]={:ju}, [[hmacSecret]]={:hs},
		[[issuer]]={:iss}, [[audience]]={:aud}, [[allowCreate]]={:ac}, [[linkExisting]]={:le}, [[trustEmail]]={:te}, [[tokenSeconds]]={:ts}, [[enabled]]={:en} WHERE [[id]]={:id}`
	_, err := e.App.DB().NewQuery(q).Bind(params).Execute()
	return err
}

func ssoLoad(app core.App, where string, params dbx.Params) (*ssoApp, error) {
	a := &ssoApp{}
	err := app.DB().NewQuery("SELECT " + ssoAppColumns + " FROM {{_sso_apps}} WHERE " + where + " LIMIT 1").Bind(params).One(a)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func ssoManaged(e *core.RequestEvent) (*ssoApp, error) {
	a, err := ssoLoad(e.App, "[[id]] = {:id}", dbx.Params{"id": e.Request.PathValue("id")})
	if err != nil {
		return nil, e.NotFoundError("Application not found.", nil)
	}
	return a, nil
}

func ssoAppList(e *core.RequestEvent) error {
	items := []*ssoApp{}
	if err := e.App.DB().NewQuery("SELECT " + ssoAppColumns + " FROM {{_sso_apps}} ORDER BY [[created]]").All(&items); err != nil {
		return e.InternalServerError("Failed to list the applications.", err)
	}
	out := make([]map[string]any, 0, len(items))
	for _, a := range items {
		out = append(out, a.view(e.App))
	}
	return e.JSON(http.StatusOK, map[string]any{"items": out})
}

func ssoAppCreate(e *core.RequestEvent) error {
	var p ssoAppPayload
	if err := e.BindBody(&p); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	a := &ssoApp{Collection: "users", AllowCreate: true, TokenSeconds: 3600, Enabled: true}
	if err := ssoApply(e, a, &p, true); err != nil {
		return err
	}
	var key string
	if p.ApiKey == nil || *p.ApiKey {
		key, a.KeyHash, a.KeyPrefix = ssoNewKey()
	}
	if a.KeyHash == "" && a.JwksUrl == "" && a.HmacSecret == "" {
		return e.BadRequestError("Give the application a way to sign in: an API key, a jwksUrl or an hmacSecret.", nil)
	}
	if err := ssoSave(e, a, true); err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return e.BadRequestError("An application with this name already exists.", nil)
		}
		return e.InternalServerError("Failed to create the application.", err)
	}
	out := a.view(e.App)
	if key != "" {
		out["apiKey"] = key // shown once
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, out)
}

func ssoAppUpdate(e *core.RequestEvent) error {
	a, err := ssoManaged(e)
	if err != nil {
		return err
	}
	var p ssoAppPayload
	if err := e.BindBody(&p); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if err := ssoApply(e, a, &p, false); err != nil {
		return err
	}
	if err := ssoSave(e, a, false); err != nil {
		return e.InternalServerError("Failed to update the application.", err)
	}
	return e.JSON(http.StatusOK, a.view(e.App))
}

func ssoAppDelete(e *core.RequestEvent) error {
	a, err := ssoManaged(e)
	if err != nil {
		return err
	}
	_, _ = e.App.DB().NewQuery("DELETE FROM {{_sso_links}} WHERE [[app]] = {:a}").Bind(dbx.Params{"a": a.Id}).Execute()
	if _, err := e.App.DB().NewQuery("DELETE FROM {{_sso_apps}} WHERE [[id]] = {:a}").Bind(dbx.Params{"a": a.Id}).Execute(); err != nil {
		return e.InternalServerError("Failed to delete the application.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

func ssoAppRotate(e *core.RequestEvent) error {
	a, err := ssoManaged(e)
	if err != nil {
		return err
	}
	key, hash, prefix := ssoNewKey()
	a.KeyHash, a.KeyPrefix = hash, prefix
	if err := ssoSave(e, a, false); err != nil {
		return e.InternalServerError("Failed to rotate the key.", err)
	}
	out := a.view(e.App)
	out["apiKey"] = key
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, out)
}

func ssoAppLinks(e *core.RequestEvent) error {
	a, err := ssoManaged(e)
	if err != nil {
		return err
	}
	type link struct {
		ExternalId string `db:"externalId" json:"externalId"`
		User       string `db:"user" json:"user"`
		Created    string `db:"created" json:"created"`
	}
	items := []link{}
	if err := e.App.DB().NewQuery(`SELECT [[externalId]], [[user]], [[created]]::text AS [[created]] FROM {{_sso_links}} WHERE [[app]] = {:a} ORDER BY [[created]] DESC LIMIT 200`).
		Bind(dbx.Params{"a": a.Id}).All(&items); err != nil {
		return e.InternalServerError("Failed to list the links.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

// ------------------------------------------------------------------- the exchange

type ssoTokenBody struct {
	// server to server (Authorization: Bearer bbsso_...)
	ExternalId    string `json:"externalId"`
	Email         string `json:"email"`
	Name          string `json:"name"`
	EmailVerified *bool  `json:"emailVerified"`
	// JWT mode
	App string `json:"app"`
	Jwt string `json:"jwt"`
	// both
	TokenSeconds int `json:"tokenSeconds"`
	// ApiKey: also return a personal API key (bbu_...) of the user, with this name, that the user's AI can use instead of a token
	ApiKey string `json:"apiKey"`
}

type ssoIdentity struct {
	ExternalId, Email, Name string
	EmailVerified           bool
}

var ssoLimiter = struct {
	sync.Mutex
	hits map[string][]time.Time
}{hits: map[string][]time.Time{}}

func ssoAllow(ip string) bool {
	ssoLimiter.Lock()
	defer ssoLimiter.Unlock()
	now := time.Now()
	l := ssoLimiter.hits[ip][:0:0]
	for _, t := range ssoLimiter.hits[ip] {
		if now.Sub(t) < time.Minute {
			l = append(l, t)
		}
	}
	if len(l) >= ssoPerMinute {
		ssoLimiter.hits[ip] = l
		return false
	}
	ssoLimiter.hits[ip] = append(l, now)
	if len(ssoLimiter.hits) > 20000 {
		ssoLimiter.hits = map[string][]time.Time{ip: ssoLimiter.hits[ip]}
	}
	return true
}

func ssoDenied(e *core.RequestEvent) error {
	// the same answer whatever the reason (unknown application, bad key, bad signature): nothing to probe
	return e.UnauthorizedError("Invalid credentials.", nil)
}

func ssoToken(e *core.RequestEvent) error {
	if !ssoAllow(e.RealIP()) {
		e.Response.Header().Set("Retry-After", "30")
		return e.TooManyRequestsError("Too many requests.", nil)
	}
	var body ssoTokenBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	var app *ssoApp
	var id ssoIdentity
	if auth := strings.TrimSpace(e.Request.Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer "+ssoKeyPrefix) {
		key := strings.TrimPrefix(auth, "Bearer ")
		a, err := ssoLoad(e.App, "[[keyHash]] = {:h} AND [[keyHash]] <> ''", dbx.Params{"h": ssoHash(key)})
		if err != nil || !a.Enabled || subtle.ConstantTimeCompare([]byte(a.KeyHash), []byte(ssoHash(key))) != 1 {
			return ssoDenied(e)
		}
		app = a
		id = ssoIdentity{ExternalId: strings.TrimSpace(body.ExternalId), Email: strings.ToLower(strings.TrimSpace(body.Email)), Name: strings.TrimSpace(body.Name), EmailVerified: true}
		if body.EmailVerified != nil {
			id.EmailVerified = *body.EmailVerified
		}
		if id.ExternalId == "" {
			id.ExternalId = id.Email
		}
	} else if body.Jwt != "" && body.App != "" {
		a, err := ssoLoad(e.App, "([[id]] = {:a} OR [[name]] = {:a})", dbx.Params{"a": body.App})
		if err != nil || !a.Enabled || (a.JwksUrl == "" && a.HmacSecret == "") {
			return ssoDenied(e)
		}
		app = a
		ident, err := ssoVerifyJWT(e.Request.Context(), e.App, a, body.Jwt)
		if err != nil {
			e.App.Logger().Info("SSO: JWT refused", slog.String("app", a.Name), slog.String("reason", err.Error()))
			return ssoDenied(e)
		}
		id = ident
	} else {
		return e.BadRequestError("Send the API key of the application (Authorization: Bearer bbsso_...) with {externalId, email, name}, or {app, jwt}.", nil)
	}
	if id.ExternalId == "" || len(id.ExternalId) > 300 {
		return e.BadRequestError("externalId (the id of the user in your system) is required.", nil)
	}
	if id.Email != "" && (len(id.Email) > 254 || !strings.Contains(id.Email, "@")) {
		return e.BadRequestError("Invalid email.", nil)
	}

	record, created, err := ssoResolve(e.App, app, id)
	if err != nil {
		var ae *router.ApiError
		if errors.As(err, &ae) {
			return err
		}
		return e.InternalServerError("Failed to sign the user in.", err)
	}
	secs := app.TokenSeconds
	if body.TokenSeconds > 0 && body.TokenSeconds < secs {
		secs = body.TokenSeconds
	}
	token, err := record.NewStaticAuthToken(time.Duration(secs) * time.Second)
	if err != nil {
		return e.InternalServerError("Failed to generate the token.", err)
	}
	out := map[string]any{
		"token": token, "tokenExpiresAt": time.Now().Add(time.Duration(secs) * time.Second).UTC().Format(time.RFC3339),
		"collection": app.Collection, "created": created, "record": record, "email": record.Email(),
	}
	if name := strings.TrimSpace(body.ApiKey); name != "" {
		key, view, err := createUserAPIKey(e.App, record, name, nil, "sso:"+app.Name)
		if err != nil {
			return e.BadRequestError(err.Error(), nil)
		}
		out["apiKey"], out["apiKeyInfo"] = key, view
	}
	_, _ = e.App.DB().NewQuery("UPDATE {{_sso_apps}} SET [[lastUsed]] = NOW() WHERE [[id]] = {:a}").Bind(dbx.Params{"a": app.Id}).Execute()
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(http.StatusOK, out)
}

// ssoResolve finds, creates or links the BosBase user of an identity.
func ssoResolve(app core.App, a *ssoApp, id ssoIdentity) (*core.Record, bool, error) {
	col, err := app.FindCollectionByNameOrId(a.Collection)
	if err != nil {
		return nil, false, err
	}
	var userId string
	_ = app.DB().NewQuery("SELECT [[user]] FROM {{_sso_links}} WHERE [[app]] = {:a} AND [[externalId]] = {:x}").Bind(dbx.Params{"a": a.Id, "x": id.ExternalId}).Row(&userId)
	if userId != "" {
		if rec, err := app.FindRecordById(col, userId); err == nil {
			ssoSync(app, rec, id)
			return rec, false, nil
		}
		// the user was deleted: forget the link and start again
		_, _ = app.DB().NewQuery("DELETE FROM {{_sso_links}} WHERE [[app]] = {:a} AND [[externalId]] = {:x}").Bind(dbx.Params{"a": a.Id, "x": id.ExternalId}).Execute()
	}
	link := func(rec *core.Record) {
		_, _ = app.DB().NewQuery(`INSERT INTO {{_sso_links}} ([[app]], [[externalId]], [[collection]], [[user]]) VALUES ({:a}, {:x}, {:c}, {:u}) ON CONFLICT DO NOTHING`).
			Bind(dbx.Params{"a": a.Id, "x": id.ExternalId, "c": col.Name, "u": rec.Id}).Execute()
	}
	trusted := id.EmailVerified || a.TrustEmail
	if id.Email != "" {
		if existing, err := app.FindAuthRecordByEmail(col, id.Email); err == nil {
			if !a.LinkExisting || !trusted {
				return nil, false, router.NewApiError(http.StatusConflict, "A BosBase user with this email already exists and is not linked to this application.", nil)
			}
			link(existing)
			ssoSync(app, existing, id)
			return existing, false, nil
		}
	}
	if !a.AllowCreate {
		return nil, false, router.NewApiError(http.StatusForbidden, "This application cannot create users.", nil)
	}
	rec := core.NewRecord(col)
	email := id.Email
	if email == "" {
		email = "sso-" + security.RandomStringWithAlphabet(14, "abcdefghijklmnopqrstuvwxyz0123456789") + "@sso.invalid"
	}
	rec.SetEmail(email)
	rec.SetPassword(security.RandomStringWithAlphabet(40, adminPasswordAlphabet))
	rec.SetVerified(id.Email != "" && trusted)
	if name := id.Name; name != "" && col.Fields.GetByName("name") != nil {
		if len(name) > 100 {
			name = name[:100]
		}
		rec.Set("name", name)
	}
	if err := app.Save(rec); err != nil {
		return nil, false, err
	}
	link(rec)
	return rec, true, nil
}

// ssoSync keeps the name of the BosBase user in line with the application (never the email or the password).
func ssoSync(app core.App, rec *core.Record, id ssoIdentity) {
	if id.Name != "" && rec.Collection().Fields.GetByName("name") != nil && rec.GetString("name") != id.Name {
		n := id.Name
		if len(n) > 100 {
			n = n[:100]
		}
		rec.Set("name", n)
		_ = app.Save(rec)
	}
}

// ------------------------------------------------------------------- JWT verification

func ssoVerifyJWT(ctx context.Context, app core.App, a *ssoApp, raw string) (ssoIdentity, error) {
	if len(raw) > 16*1024 {
		return ssoIdentity{}, errors.New("token too large")
	}
	opts := []jwt.ParserOption{jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "HS256", "HS384", "HS512"}),
		jwt.WithExpirationRequired(), jwt.WithLeeway(30 * time.Second), jwt.WithIssuedAt()}
	if a.Issuer != "" {
		opts = append(opts, jwt.WithIssuer(a.Issuer))
	}
	if a.Audience != "" {
		opts = append(opts, jwt.WithAudience(a.Audience))
	}
	claims := jwt.MapClaims{}
	tok, err := jwt.NewParser(opts...).ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		alg := t.Method.Alg()
		if strings.HasPrefix(alg, "HS") {
			if a.HmacSecret == "" {
				return nil, errors.New("no shared secret for HS tokens")
			}
			s, err := decryptIntegrationSecret(app, a.HmacSecret)
			if err != nil {
				return nil, err
			}
			return []byte(s), nil
		}
		if a.JwksUrl == "" {
			return nil, errors.New("no JWKS URL for asymmetric tokens")
		}
		kid, _ := t.Header["kid"].(string)
		return ssoKey(ctx, a.JwksUrl, kid, alg)
	})
	if err != nil || !tok.Valid {
		return ssoIdentity{}, fmt.Errorf("invalid token: %v", err)
	}
	str := func(k string) string { v, _ := claims[k].(string); return strings.TrimSpace(v) }
	sub := str("sub")
	if sub == "" {
		return ssoIdentity{}, errors.New("no sub claim")
	}
	id := ssoIdentity{ExternalId: sub, Email: strings.ToLower(str("email")), Name: str("name")}
	if id.Name == "" {
		id.Name = str("preferred_username")
	}
	switch v := claims["email_verified"].(type) {
	case bool:
		id.EmailVerified = v
	case string:
		id.EmailVerified = v == "true"
	}
	return id, nil
}

type ssoJWKS struct {
	keys    map[string]any // kid -> *rsa.PublicKey | *ecdsa.PublicKey
	fetched time.Time
	tried   time.Time
}

var ssoJWKSCache = struct {
	sync.Mutex
	m map[string]*ssoJWKS
}{m: map[string]*ssoJWKS{}}

func ssoKey(ctx context.Context, jwksUrl, kid, alg string) (any, error) {
	ssoJWKSCache.Lock()
	c := ssoJWKSCache.m[jwksUrl]
	if c == nil {
		c = &ssoJWKS{}
		ssoJWKSCache.m[jwksUrl] = c
	}
	pick := func() (any, bool) {
		if kid != "" {
			k, ok := c.keys[kid]
			return k, ok
		}
		if len(c.keys) == 1 {
			for _, k := range c.keys {
				return k, true
			}
		}
		return nil, false
	}
	if k, ok := pick(); ok && time.Since(c.fetched) < ssoJWKSTTL {
		ssoJWKSCache.Unlock()
		return k, nil
	}
	// refetch (a new key was published, or the cache is old), but not more than every few seconds
	if time.Since(c.tried) < ssoJWKSMinRefetch {
		k, ok := pick()
		ssoJWKSCache.Unlock()
		if ok {
			return k, nil
		}
		return nil, errors.New("unknown signing key")
	}
	c.tried = time.Now()
	ssoJWKSCache.Unlock()

	keys, err := ssoFetchJWKS(ctx, jwksUrl)
	ssoJWKSCache.Lock()
	defer ssoJWKSCache.Unlock()
	if err != nil {
		if k, ok := pick(); ok {
			return k, nil // keep serving with the old keys while the provider is down
		}
		return nil, err
	}
	c.keys, c.fetched = keys, time.Now()
	if k, ok := pick(); ok {
		return k, nil
	}
	return nil, errors.New("unknown signing key")
}

// ssoHTTPClient never reaches private addresses (SSRF), unless BOSBASE_ALLOW_PRIVATE_UPSTREAMS=true (an identity provider on your own network, tests).
var ssoHTTPClient = func() *http.Client {
	return newIntegrationHTTPClient(isTrustedIntegrationOwner("sso", "users"), 10*time.Second)
}

func ssoFetchJWKS(ctx context.Context, jwksUrl string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksUrl, nil)
	if err != nil {
		return nil, err
	}
	client := ssoHTTPClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the JWKS URL answered %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var set struct {
		Keys []struct {
			Kty, Kid, Crv, N, E, X, Y, Use string
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, err
	}
	b64 := func(s string) (*big.Int, error) {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			return nil, err
		}
		return new(big.Int).SetBytes(b), nil
	}
	keys := map[string]any{}
	for i, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		id := k.Kid
		if id == "" {
			id = fmt.Sprint(i)
		}
		switch k.Kty {
		case "RSA":
			n, err1 := b64(k.N)
			e, err2 := b64(k.E)
			if err1 != nil || err2 != nil || !e.IsInt64() || n.BitLen() < 2048 {
				continue
			}
			keys[id] = &rsa.PublicKey{N: n, E: int(e.Int64())}
		case "EC":
			x, err1 := b64(k.X)
			y, err2 := b64(k.Y)
			var curve elliptic.Curve
			switch k.Crv {
			case "P-256":
				curve = elliptic.P256()
			case "P-384":
				curve = elliptic.P384()
			case "P-521":
				curve = elliptic.P521()
			}
			if err1 != nil || err2 != nil || curve == nil || !curve.IsOnCurve(x, y) {
				continue
			}
			keys[id] = &ecdsa.PublicKey{Curve: curve, X: x, Y: y}
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("the JWKS has no usable signing key")
	}
	return keys, nil
}
