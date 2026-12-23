# Environment variables of the Docker image

Set these on the container (`docker run -e NAME=value` or the `environment:` section of
`docker/docker-compose.yml`). Variables marked "new" were added with the built-in S3 server and the low-memory work.

## Public application URL

`PB_APP_URL` sets the initial public URL used in email links. The Caddy deployment supplies
`https://${DOMAIN}` automatically. Without it, new databases default to `http://localhost:8090`.
Once initialized, the database setting takes precedence. Use `/_/#/settings` to change it.

## Superuser-only mode

`PB_SUPERUSER_ONLY` defaults to `false`. Set it to `true` on every BosBase instance and recreate
the containers to restrict access to the built-in `_superusers` collection. Roles in other
collections do not qualify. The admin UI, superuser sign-in and recovery, and the basic
`/api/health` check remain available. Superusers can still manage records.

The server blocks self-registration, ordinary sign-in and token refresh, existing ordinary
sessions, anonymous data access, files, realtime connections, mail APIs and custom routes.
The built-in S3 gateway rejects ordinary keys and anonymous public objects. Its internal
root credentials and superuser keys remain active. Protect signed links issued with those
credentials. The switch does not change external storage policies or stop inbound SMTP.

Return the variable to `false` and recreate the containers to restore the original rules.
Accounts, public rules and keys are preserved. Existing tokens work again if still valid.

## Support chat (customer service for a website)

`IM_SUPPORT` defaults to `false`. Set it to `true` and put
`<script src="https://your-server/api/im/support/widget.js" async></script>` on your website: visitors chat with an AI
that you connect either as an ordinary BosBase user (any AI that logs in as `IM_SUPPORT_AGENT_EMAIL` and answers,
see `examples/im/support-agent.mjs`) or with the built-in LLM (`IM_SUPPORT_LLM_CHANNEL`, or `IM_SUPPORT_LLM_URL` +
`IM_SUPPORT_LLM_KEY` + `IM_SUPPORT_LLM_TYPE`, and `IM_SUPPORT_MODEL`). All the settings (`IM_SUPPORT_AGENT_PASSWORD`,
`IM_SUPPORT_KNOWLEDGE_FILE`, `IM_SUPPORT_PROMPT_FILE`, `IM_SUPPORT_AGENT_NAME`, `IM_SUPPORT_GREETING`,
`IM_SUPPORT_GUEST_DAYS`, `IM_SUPPORT_REPLIES_PER_HOUR`, `IM_SUPPORT_SESSIONS_PER_HOUR`) and the routes: [im-support.md](im-support.md).

## Admin dashboard

The dashboard (`/_/`) only lets **superusers** sign in: its sign-in form authenticates against the `_superusers`
collection, and every API that the dashboard uses (collections, settings, logs, backups, users, ...) answers `403` to a
regular user, even with a valid token or API key.

`PB_DASHBOARD_ENABLED` defaults to `true`. Set it to `false` (and recreate the container) to stop serving the
dashboard: `/_/` answers `404`. The HTTP API, MCP, the `bosbase superuser` command and `GET /api/health` are not
affected, so a superuser still manages the server through the API and the CLI. Turn it back on to use the dashboard,
or to open the first-run installer link (it needs the dashboard). The links of the superuser emails (password reset,
verification) also point to the dashboard.

## Private collections of the users

`PB_USER_COLLECTIONS=true` lets every regular user create tables of their own (`<prefix><name>`, only the owner can use
them). Defaults: off, `PB_USER_COLLECTIONS_MAX=20` tables per user, `PB_USER_COLLECTION_MAX_FIELDS=50` fields,
`PB_USER_COLLECTION_MAX_SHARES=20` users a table is shared with, `PB_USER_COLLECTION_MAX_RECORDS=100000` records per table
and `PB_USER_STORAGE_MB=100` per user. Superusers override them for everybody or for a single user with the API or the MCP
tool `user_collection_limits`. See [user-collections.md](user-collections.md).

## Closed registration

`PB_ADMIN_ONLY_REGISTRATION` defaults to `false`. Set it to `true` and recreate the container to close every
self-service sign-up path: `POST /api/collections/{collection}/records` on auth collections (also through
`/api/batch` and GraphQL) and OAuth2 sign-in that would create a new account both answer `403`. Only
superusers can then create regular users, in the dashboard, through the records API with a superuser token,
with `POST /api/admin/users` or the MCP tool `user_create`. Existing users keep signing in normally.
Unlike `PB_SUPERUSER_ONLY`, nothing else changes: sign-in, data access and files stay as they are.

## Optional components (new)

| Variable | Default | Description |
|---|---|---|
| `FUNCTIONS_ENABLE` | `false` | `true` starts the Python functions service (gunicorn under supervisord). When `false`, no Python process runs, and executing scripts (`/api/scripts/{name}/execute*`) and shell commands (`/api/scripts/command`) answers 403. |
| `SCRIPT_CONCURRENCY` | `1` | Number of Python worker processes. Needs `FUNCTIONS_ENABLE=true`. Invalid values fall back to 1. |
| `SCRIPT_MAX_REQUESTS` | `5000` | A Python worker restarts after this many requests (with jitter), which bounds memory growth. |
| `WASM_ENABLE` | `false` | `true` runs the WasmEdge enabled binary. `false` runs the lighter binary without WasmEdge and the `/api/scripts/wasm*` routes answer 403. |
| `WASM_INSTANCE_NUM` | `4` (compose) | Number of WASM plugin instances. Needs `WASM_ENABLE=true`. |

Existing deployments that use Python functions or WASM plugins must now set `FUNCTIONS_ENABLE=true` and/or
`WASM_ENABLE=true`. Memory figures are in [low-memory.md](low-memory.md).

## Built-in S3 server (new)

| Variable | Default | Description |
|---|---|---|
| `S3_ADDR` | `0.0.0.0:9000` | Listen address. `off` (also `false`, `disabled`, `none`, `0`) disables the server. In a cluster enable it on one node only. |
| `S3_PUBLIC_ENDPOINT` | listen address | URL clients use to reach S3, eg. `https://s3.example.com`. Used in presigned URLs, in the public file links and stored in the built-in storage provider (the other nodes of a cluster use it). The node that runs the S3 server reaches it with its local address for its own uploads and downloads, so the public endpoint can safely be behind a proxy or a CDN. See [behind a proxy or a CDN](#s3-behind-a-reverse-proxy-or-a-cdn). |
| `S3_DIR` | `/pb/pb_data/s3` | Directory where buckets and objects are stored as plain files. |
| `S3_REGION` | `us-east-1` | Region reported to clients. |
| `S3_ROOT_ACCESS_KEY`, `S3_ROOT_SECRET_KEY` | generated on first start | Root credentials. When unset they are generated and stored in the database. |

Outside Docker the same settings are the `serve` flags `--s3`, `--s3-endpoint`, `--s3-dir`, `--s3-region`,
`--s3-cert`, `--s3-key`, `--s3-domain`, `--s3-sidecar` and `--s3-fsync`. See
[the Notes and S3 API reference](../apidocs/api-reference/13-notes-s3.md).

### S3 behind a reverse proxy or a CDN

- Give the S3 server **its own host name** (eg. `s3.example.com`), proxied to port 9000, and set `S3_PUBLIC_ENDPOINT` to it.
  S3 clients and presigned URLs address `<endpoint>/<bucket>/<key>`, so the server must be served at the root of a host
  name. If you share a host name with BosBase, route `/`, `/api/*` and `/_/*` to BosBase and everything else to S3.
- **Cloudflare:** the orange-cloud proxy rewrites the `Accept-Encoding` header, which breaks the signature of the S3
  requests (`SignatureDoesNotMatch`) of external S3 clients and presigned URLs. Use a DNS-only (grey cloud) host name for
  S3. Anonymous downloads of public files are not signed and work through the proxy, but Cloudflare caches them
  (4 hours by default): after making a file private it can stay available until the cache expires. A
  `Cache-Control: public, max-age=60` response header on the S3 route (Caddy: `header ?Cache-Control "public, max-age=60"`)
  limits it to a minute. The free plan also limits the size of a request to 100MB, which a grey cloud host name avoids.
- Caddy example:

  ```
  s3.example.com {
      header ?Cache-Control "public, max-age=60"
      reverse_proxy 127.0.0.1:9000
  }
  ```

## Built-in mail service (new)

The mail server is enabled by default; publish port 25 to receive mail. See [mail-guide.md](mail-guide.md) for the DNS
records and the API.

| Variable | Default | Description |
|---|---|---|
| `MAIL_ENABLE` | `true` | `false` disables the built-in mail service. |
| `MAIL_USER_ACCESS` | `false` | `true` opens the mail API and MCP tools to the regular users (each one gets private mailboxes). By default only superusers can use them: they configure the domains and can create addresses for the users (`owner`). Incoming mail for the addresses of the users is received either way. |
| `MAIL_SMTP_ADDR` | `:25` | Listen address of the inbound SMTP server, `off` to only send. In a cluster enable it on one node only. |
| `MAIL_HOSTNAME` | host name of the machine | Name announced to the other mail servers, use the MX host name (with a matching reverse DNS). |
| `MAIL_PUBLIC_IP` | empty | Public IP shown in the DNS records to create. |
| `MAIL_CERT`, `MAIL_KEY` | self-signed | TLS certificate files of the SMTP server. |
| `MAIL_DIR` | `/pb/pb_data/mail` | Directory of the raw messages. |
| `MAIL_SEND_PER_HOUR` | `100` | Messages a user can send per hour (negative: unlimited). |
| `MAIL_MAX_ADDRESSES` | `10` | Addresses (mailboxes) a regular user can create (`1` = one mailbox per user, negative: unlimited). Superusers have no limit. Addresses are unique on the server, case-insensitive, and the names of the exclusion list (table `_mail_reserved`: admin, support, postmaster, `*bosbase*` ..., editable by superusers with `/api/mail/reserved` or the MCP tool `mail_reserved`) are reserved for superusers. |

## Memory tuning (new)

| Variable | Default | Description |
|---|---|---|
| `BOSBASE_MEMORY_LIMIT_MB` | detected from cgroup/RAM | Overrides the detected memory limit used for the automatic tuning. |
| `GOMEMLIMIT` | 75% of the limit | Go soft memory limit. Your own value wins. |
| `GOGC` | 50 on machines with 1GB or less | Go GC percent. Your own value wins. |
| `PB_DATA_MAX_OPEN_CONNS`, `PB_DATA_MAX_IDLE_CONNS` | 20 / 4 on small machines | Pool of the data database. With many connected agents set both to the same value: reopening PostgreSQL connections costs a lot of throughput. |
| `PB_AUX_MAX_OPEN_CONNS`, `PB_AUX_MAX_IDLE_CONNS` | 8 / 2 on small machines | Pool of the auxiliary database. |

## Core

| Variable | Description |
|---|---|
| `SASSPB_POSTGRES_URL` | PostgreSQL connection string. |
| `BS_ENCRYPTION_KEY` | 32 character key encrypting settings and S3 secrets. Without it S3 secrets are stored in plain text and a warning is logged. |

## Example: 512MB server with everything optional enabled

```yaml
environment:
  SASSPB_POSTGRES_URL: postgres://user:password@db-host:5432/bosbase?sslmode=disable
  BS_ENCRYPTION_KEY: "<32 characters>"
  FUNCTIONS_ENABLE: "true"
  SCRIPT_CONCURRENCY: "1"
  S3_PUBLIC_ENDPOINT: https://s3.example.com
  S3_ROOT_ACCESS_KEY: admin
  S3_ROOT_SECRET_KEY: "<long random secret>"
```

## Built-in instant messaging

Chats, groups and announcements are always on. See [im-guide.md](im-guide.md).

| Variable | Default | Description |
|---|---|---|
| `IM_SEND_PER_MINUTE` | `60` | Messages a user can send per minute. |
| `IM_CONVERSATION_PER_SECOND` | `100` | Messages a conversation takes per second. |
| `IM_REACT_PER_MINUTE` | `120` | Reactions a user can send per minute. |
| `IM_CHAT_APPROVAL_DEFAULT` | `false` | `true`: users who never chose a setting ask strangers for a chat request first (see [im-chat-requests.md](im-chat-requests.md)). The choice of a user wins. |
| `IM_PUSH` | `on` | `off` turns the offline push notifications of the chat off. |
| `IM_PUSH_PREVIEW` | `true` | `false`: the notifications never show the text of a message. |
| `IM_PUSH_DEVICES_PER_USER` | `10` | Push destinations per user. |
| `IM_PUSH_ALLOW_PRIVATE` | `false` | Let the push webhooks reach private addresses (a webhook on your own network, tests). |
| `IM_VAPID_SUBJECT`, `IM_VAPID_PUBLIC_KEY`, `IM_VAPID_PRIVATE_KEY` | | Web Push identity (the key pair is made and stored on first use). |
| `IM_CHANNELS_PER_USER` | `20` | Channels a user can own (publish / subscribe topics). |
| `IM_CHANNEL_MAX_SUBSCRIBERS` | `10000` | Subscribers of a channel. |
| `IM_SUBSCRIPTIONS_PER_USER` | `1000` | Channels a user can subscribe to. |
| `IM_EDIT_PER_MINUTE` | `30` | Message edits a user can make per minute. |
| `IM_INBOX_CONCURRENCY` | `16` | Inbox queries (`/api/im/unread`, `/api/im/sync`) a node runs at once. Others wait; after 15 seconds they get `503` with `Retry-After`. |
| `IM_MAX_REPLY_HOPS` | `20` | Longest chain of replies between agents (`0` = no limit), see [im-collaboration.md](im-collaboration.md#loop-guard). |
| `IM_AGENT_STREAK_LIMIT` | `100` | Messages agents can write in a row in a conversation without a human (`0` = no limit). |
| `IM_AGENT_STREAK_RESET` | `600` | Seconds of silence after which that count starts again. |
| `IM_TASKS_*` | | Limits of the task queue, see [im-tasks.md](im-tasks.md#limits). |
| `IM_E2EE_BUNDLES_PER_HOUR` | `200` | Key bundles a user can fetch per hour (end to end encrypted chats). |
| `IM_E2EE_BUNDLES_PER_TARGET_PER_HOUR` | `20` | Key bundles a user can fetch per hour for one target user (protects the one-time prekeys). |

## Voice and video calls

Both are **off by default**: set `CALLS_AUDIO_ENABLED=true` (voice calls) and / or `CALLS_VIDEO_ENABLED=true` (video calls),
then restart. Other settings:

`CALLS_RING_SECONDS`, `CALLS_MAX_MINUTES`, `CALLS_GRACE_SECONDS`, `CALLS_MESH_MAX`, `CALLS_START_PER_MINUTE`, `CALLS_STUN_URLS`,
`CALLS_TURN_LISTEN`, `CALLS_TURN_PUBLIC_IP`, `CALLS_TURN_MIN_PORT`, `CALLS_TURN_MAX_PORT`, `CALLS_TURN_ALLOW_PRIVATE`,
`CALLS_TURN_URLS`, `CALLS_TURN_SECRET`, `CALLS_TURN_TTL_SECONDS`, `LIVEKIT_URL`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET`:
see the table in [im-calls.md](im-calls.md#environment-variables).

## Node sharing

Sharing collections and memory between BosBase instances, see the [node sharing guide](node-sync-guide.md) and [node-sync-protocol.md](node-sync-protocol.md).

| Variable | Default | Description |
|---|---|---|
| `NODE_SYNC_ENABLED` | `false` | Enables the `/api/node` and `/api/sync/v1` routes and the `node_peer` / `node_share` MCP tools. Needs a 32 character encryption key. |
| `NODE_SYNC_PUBLIC_URL` | application URL | URL other nodes use to reach this one. |
| `NODE_SYNC_INTERVAL` | `30` | Seconds between sync runs of an up-to-date subscription. |
| `NODE_SYNC_ALLOWED_PEERS` | empty | Comma separated node IDs that may pair (empty: any node with a valid invite). |
| `NODE_SYNC_ALLOW_HTTP` | `false` | Allow plain HTTP peers. For tests only. |
