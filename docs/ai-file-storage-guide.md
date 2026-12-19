# Guide for AI agents: files, S3 and public links

This guide tells an AI agent how to store, read, change, delete and share files in BosBase. Use it as instructions for
an agent connected to the BosBase MCP server (`POST /api/mcp`, authenticated as a BosBase user) or calling the HTTP API.

## Rules the agent must know

- Every file belongs to the BosBase user whose token is used. You can only see and change **your own** files.
  Other users' files answer "not found". A **superuser** token can access the files of all users.
- Files are private by default. Nobody can download them without a key, unless you make them public (see below).
- Files uploaded with `storage_upload` go to the built-in S3 server by default. The user can also add third party
  providers (AWS S3, R2, MinIO...) with `storage_provider`; the same tools work with them with the `provider` argument.
- In the shared built-in bucket your keys are stored under `u/<yourUserId>/`. This is added automatically.

## MCP tools

| Task | Tool and arguments |
|---|---|
| Create a file | `storage_upload` with `filename` and `text` (or `contentBase64`), optional `prefix` (folder), `key`, `contentType`, `metadata`, `provider`. Returns `id`, `key`, `url`. |
| Upload a large file | `storage_presign_upload` (returns a PUT URL), upload to it, then `storage_objects` with `action: "complete"` and the `id`. |
| List / search | `storage_objects` with `action: "list"` and optional `search`, `prefix`, `contentType`, `provider`, `page`, `perPage`. |
| Read | `storage_objects` with `action: "read"` and `id` (text comes back as `utf8`, binary as `base64`, up to `maxBytes`, default 1MB, max 8MB). `action: "get"` returns the metadata and a temporary `downloadUrl`. |
| Change | `storage_objects` with `action: "update"`, `id` and `text` / `contentBase64` (new content, the key stays the same), `filename`, `metadata`. |
| Delete | `storage_objects` with `action: "delete"` and `id`. Only your own files. |
| Make public | `s3_public_access` with `action: "make_public"` and `objectId` (a file id), or `bucket` + `prefix`. Returns the public `url`. |
| Make private | `s3_public_access` with `action: "make_private"` and `id` (the rule id), `objectId`, or `bucket` + `prefix`. |
| See what is public | `s3_public_access` with `action: "list"` (superusers: `all: true`). |

### Public files (CDN style)

`make_public` lets **anybody on the internet, without a BosBase account or any key**, download the file with a plain
`GET` (ranges and `HEAD` work too) from `<endpoint>/<bucket>/<key>`. Public access is read-only: there is no public
listing and no public upload. A rule can target:

- one file: `objectId`, or `bucket` + `prefix` = the full key;
- a folder: `bucket` + `prefix` ending with `/` (also files added later are public);
- a whole bucket you own: `bucket` and an empty `prefix`.

In the shared `bosbase` bucket you can only publish keys under `u/<yourUserId>/`. For your own buckets you can publish
anything. Ask before making something public, and tell the user the resulting `url`. Use `make_private` to take a file
offline (caches of a CDN in front of it may keep serving it until they expire).

Example (the agent publishes a report it just wrote):

```json
{"name": "storage_upload", "arguments": {"filename": "report.md", "text": "# Report", "prefix": "reports"}}
{"name": "s3_public_access", "arguments": {"action": "make_public", "objectId": "<id returned above>"}}
{"name": "s3_public_access", "arguments": {"action": "make_private", "objectId": "<same id>"}}
```

## HTTP API

All requests need `Authorization: <user token>`.

| Method | Path | Description |
|---|---|---|
| `POST` | `/api/storage/objects` | Upload a file (JSON with `text` / `contentBase64`, or multipart) |
| `GET` | `/api/storage/objects` | List your files |
| `GET` | `/api/storage/objects/{id}` | Metadata and download URL |
| `GET` | `/api/storage/objects/{id}/content` | Content inline (`?maxBytes=`) |
| `PUT` | `/api/storage/objects/{id}` | Replace the content and/or change the name and metadata |
| `DELETE` | `/api/storage/objects/{id}` | Delete |
| `GET` / `POST` | `/api/s3/public` | List / create public access rules (`{"objectId"}` or `{"bucket","prefix"}`) |
| `DELETE` | `/api/s3/public/{id}` | Make private |

## Using the S3 protocol directly

Any S3 client works with a key of your own: `POST /api/s3/credentials` (`{"name": "my key"}`) returns the `accessKey`
and the `secretKey` (shown only once). Use path style addressing and the endpoint and region of `GET /api/s3/status`.
You can create buckets (their names are global on the server) and see only the buckets you own. Bucket ACLs and bucket
policies are not available: use `s3_public_access` to share files. `DELETE /api/s3/credentials/{id}` revokes a key.

## Errors an agent can meet

| Message / status | Meaning |
|---|---|
| 404 file, bucket or rule not found | It doesn't exist or it isn't yours. |
| 403 "only publish your own files" | In the shared bucket the key must start with `u/<yourUserId>/`. |
| 400 "isn't stored on the built-in S3 server" | `objectId` points to a file of a third party provider: it can't be published with this tool. |
| 400 prefix errors | A prefix can't contain `* ? " \`, `..`, `//` or start with `/`. |
| 400 "The built-in S3 server is disabled." | The deployment runs with `S3_ADDR=off`. |
