# Use the BosBase user system from your other systems (SSO) and personal API keys

The users of an existing system (your website, app, SaaS, an identity provider) can use BosBase (records, files, chat,
calls, AI memory, MCP ...) **as themselves**, without a second password, and their AI agents can act for them with an
API key.

```
 your system ──(app key)──► POST /api/sso/token ──► BosBase user (created or found) ──► token  +  optional API key (bbu_...)
 your browser ─(your JWT)─► POST /api/sso/token ──►            (same)
 an AI with the API key  ──► any BosBase route, the websocket, the MCP server, as that user
```

## 1. Register your application (superuser, once)

Dashboard or API (superuser token):

```sh
curl -X POST $BASE/api/sso/apps -H "Authorization: $SUPERUSER_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "my-shop", "collection": "users"}'
# -> {"id": "...", "apiKey": "bbsso_...", ...}   the key is shown once
```

| Field | Default | |
|---|---|---|
| `name` | | Unique name of the application. |
| `collection` | `users` | The auth collection of the users it signs in (any auth collection except the superusers). |
| `apiKey` | `true` | Make an application key for the server to server exchange (rotate with `POST /api/sso/apps/{id}/rotate-key`). |
| `jwksUrl` / `hmacSecret` | | Verify JWTs of your system: a JWKS URL (RS256/384/512, ES256/384/512) and/or a shared secret of 32+ characters (HS256/384/512). |
| `issuer`, `audience` | | The `iss` / `aud` that the JWTs must carry. **Required with `jwksUrl` or `hmacSecret`**: they are what keeps the JWTs of other applications that share the same identity provider out. |
| `allowCreate` | `true` | Create the BosBase user on the first sign-in. |
| `linkExisting` | `false` | Link a BosBase user that already has the same email (only when the email is verified, see below). |
| `trustEmail` | `false` | Treat the emails of this application as verified even without `email_verified: true` in the JWT. |
| `tokenSeconds` | `3600` | Maximum life of the tokens (60 s to 30 days). |
| `enabled` | `true` | `false` stops the application at once. |

`GET /api/sso/apps`, `PATCH /api/sso/apps/{id}`, `DELETE /api/sso/apps/{id}` (also removes its links),
`GET /api/sso/apps/{id}/links` (who signed in).

## 2. Sign a user in

### A. From your backend (the application key)

```sh
curl -X POST $BASE/api/sso/token -H "Authorization: Bearer bbsso_..." -H 'Content-Type: application/json' \
  -d '{"externalId": "user-42", "email": "alice@example.com", "name": "Alice"}'
# -> {"token": "...", "tokenExpiresAt": "...", "created": true, "email": "alice@example.com", "record": {...}}
```

`externalId` is the id of the user in your system (default: the email). The same `externalId` is always the same BosBase
user, even if the email changes later. `tokenSeconds` asks for a shorter token. Add `"apiKey": "my agent"` to get a
personal API key as well (section 3). Hand the token to your frontend: it is a normal BosBase token.
Examples: [`examples/sso/exchange.mjs`](../examples/sso/exchange.mjs), [`exchange.py`](../examples/sso/exchange.py).
The key is a **server secret**: never send it to a browser or an app.

### B. From the browser (the JWT of your system)

When your login already gives the browser a JWT (your backend, Auth0, Clerk, Firebase, Keycloak ...), register its `jwksUrl`
(or `hmacSecret`) with `issuer` and `audience`, then:

```js
const r = await fetch(`${BASE}/api/sso/token`, { method: "POST", headers: {"Content-Type": "application/json"},
  body: JSON.stringify({ app: "my-shop", jwt }) });   // -> { token, record, ... }
```

BosBase checks the signature (the keys are fetched from the JWKS URL, cached, and re-fetched when your provider
rotates them), `exp` (required), `iss`, `aud`; the user is `sub`, with `email`, `email_verified`, `name` /
`preferred_username`. The JWKS URL must be public: private addresses are refused (set `BOSBASE_ALLOW_PRIVATE_UPSTREAMS=true`
on the server for an identity provider on your own network). Any failure is a plain `401 Invalid credentials.`

### Who is the user?

1. Linked by `(application, externalId)` → that user.
2. Else a BosBase user with the same email exists → `409`, unless `linkExisting` is on **and** the email is verified
   (server mode: `emailVerified` is true unless you send `false`; JWT mode: `email_verified: true` or `trustEmail`).
   This is what prevents a taking over of an account through an unverified email.
3. Else, with `allowCreate`, a new user with a random password (nobody knows it; the user never signs in with a password)
   and `verified` set when the email is trusted. Without an email the user gets a placeholder `sso-...@sso.invalid`.

The name follows your system at every sign-in; the email and the password are never changed.

## 3. Personal API keys: an AI acts as the user

A key `bbu_...` works wherever a token does (`Authorization: Bearer bbu_...`, the websocket `?token=`, the MCP server
`/api/mcp`) and acts as its user with that user's permissions: an AI agent of the user can read their records, chat, use
their memory and notes, send files, call the LLM relay, ...

| Route | |
|---|---|
| `POST /api/api-keys` `{name, expiresDays?}` | A signed in user makes a key for themselves. Returned once. At most 20 per user. `expiresDays` is 1 to 36500; 0 or omitted means the key does not expire. |
| `GET /api/api-keys` | Their keys (prefix, name, expiry, last use; never the secret). |
| `DELETE /api/api-keys/{id}` | Revoke (effective at once). |
| `POST /api/admin/users/{id}/api-keys` `{name, expiresDays?}` (superuser, `?collection=` if not `users`) | A key for any user, e.g. an agent account. `GET` lists, `DELETE /api/admin/api-keys/{id}`. |
| `POST /api/sso/token` with `"apiKey": "name"` | The exchange returns a key for the user it signed in. |

Safety: only the SHA-256 hash is stored; a key can expire; it dies with its user; **a key cannot create keys** (sign in with
a token for that); superuser accounts have no keys. Give an agent its own user (or a user with narrow collection rules)
rather than your main account. In `PB_SUPERUSER_ONLY` mode keys stop working, like every user session.

## Typical setups

* **A website with its own accounts** (like www.bosbase.com): a server route calls `/api/sso/token` with the signed in
  user: `offical_web/src/app/api/bosbase-token/route.ts`. Put the key in the server environment (`BOSBASE_SSO_KEY`).
* **A SaaS with Auth0 / Clerk / Firebase**: register their JWKS URL, issuer and audience, call section 2B from the browser.
* **AI agents of your users**: the exchange with `"apiKey"`, then give the agent `bbu_...` and the MCP URL
  (`$BASE/api/mcp`).
* **Own the sign-ups**: `PB_ADMIN_ONLY_REGISTRATION=true` closes self-registration; only the applications and the
  superusers can create users.

Test: `node examples/im/tests/sso.mjs` (server started with `BOSBASE_ALLOW_PRIVATE_UPSTREAMS=true`, it serves its own JWKS).
