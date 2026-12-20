# Notes HTTP API and Built-in S3 Server

## Notes HTTP API

The knowledge vault of the MCP note tools is also available over HTTP. All the routes require authentication and act on the private vault of the authenticated user (superusers can pass `ownerId` or `shared`, and members can pass `space`, exactly like the MCP tools). The arguments are the ones of the matching MCP tool; `GET` routes take them as query parameters.

| Route | MCP tool |
|---|---|
| `GET /api/notes` | `note_list` (`project`, `folder`, `recursive`, `tags`, `sort`, `limit`, `offset`) |
| `PUT /api/notes` | `note_write` |
| `DELETE /api/notes?path=` | `note_delete` |
| `POST /api/notes/import` | `note_import` |
| `POST /api/notes/attachments` | `note_attachment_import` |
| `GET /api/notes/read?path=` | `note_read` |
| `POST /api/notes/move` | `note_move` |
| `GET /api/notes/backlinks?path=` | `note_backlinks` |
| `GET /api/notes/tags` | `note_tags` |
| `GET /api/notes/graph` | `note_graph` |
| `GET /api/notes/associate?q=` | `knowledge_associate` |
| `POST /api/notes/suggest-links` | `knowledge_suggest_links` |

### POST /api/notes/import

```json
{
  "project": "vault",
  "onConflict": "overwrite",
  "notes": [
    { "path": "projects/a.md", "content": "# A\nSee [[B]] #idea" },
    { "path": "B.md", "content": "---\nstatus: done\n---\n# B" }
  ]
}
```

Response: `total`, `created`, `updated`, `unchanged`, `skipped`, `failed` and a `results` array with the `status` (and `error` when failed) of every note. Paths are normalized inside the vault, a note failing validation never aborts the batch, and links to notes imported later (in the same or another call) are resolved automatically. Embeddings are computed with a single provider call per batch.

### POST /api/notes/attachments

Imports the attachments of a vault (images, PDFs...) into your file storage under `notes/<project>/<path>`.

```json
{
  "project": "vault",
  "public": true,
  "files": [
    { "path": "assets/diagram.png", "contentBase64": "iVBORw0..." },
    { "path": "docs/Spec Sheet.pdf", "contentBase64": "JVBERi0...", "contentType": "application/pdf" }
  ]
}
```

Up to 40 files and 24MB per call, 20MB per file. `.md` files and the `.obsidian`, `.trash` and `.git` folders are
skipped. The response has `created`, `updated`, `unchanged`, `skipped`, `failed` and a `results` array (`path`,
`status`, `id`, `key`, `size`, and the public `url` when `public` is true). With `"public": true` the whole
`notes/<project>/` folder becomes readable by anybody (see "Anonymous access and public files" below); this only works
for the built-in S3 server (`publicError` otherwise). Re-importing is idempotent.

Then call `POST /api/notes/import` with `"rewriteAttachments": true` to replace `![[image.png]]`,
`![alt](relative/path.png)` and `[[doc.pdf]]` by the links to the public files of the same project. The response adds
`attachmentsRewritten` and `unresolvedAttachments`.

## Built-in S3 server

BosBase runs an S3 compatible server ([versitygw](https://github.com/versity/versitygw), POSIX backend) next to the HTTP API.
**It is enabled by default** and it is the default file storage of BosBase: it is registered as the shared storage
provider `bosbase-s3` (bucket `bosbase`), so `POST /api/storage/objects` and the MCP storage tools store the files there
unless a provider is chosen. Users can still add third party providers (AWS S3, R2, MinIO...) with `/api/storage/providers`
and make them their default; the shared provider remains available with `"provider": "bosbase-s3"`.

The buckets are directories and the objects are plain files under `--s3-dir` (default `<data dir>/s3`).

| Flag | Environment | Description |
|---|---|---|
| `--s3` | `S3_ADDR` | Listen address (default `127.0.0.1:9000`, `0.0.0.0:9000` in the Docker image). `off` disables the server |
| `--s3-endpoint` | `S3_PUBLIC_ENDPOINT` | URL clients use to reach the server (eg. `https://s3.example.com`): used in the presigned URLs, the public file links and as the endpoint of the built-in provider. BosBase itself reaches the server it runs with its local address, so this URL can be behind a proxy or a CDN (see the environment variables guide). Defaults to the listen address, which is only reachable from the BosBase host itself |
| `--s3-dir` | `S3_DIR` (Docker) | Directory of the buckets and objects |
| `--s3-region` | `S3_REGION` (Docker) | Reported region (default `us-east-1`) |
| `--s3-cert`, `--s3-key` | | Enable TLS |
| `--s3-domain` | | Enable virtual-hosted style requests (`bucket.<domain>`) |
| `--s3-sidecar` | | Keep the object metadata in a sidecar directory instead of the extended attributes |
| `--s3-fsync` | | Flush the objects to the disk before acknowledging the uploads |

Object metadata uses extended attributes when the filesystem supports them (ext4, xfs, btrfs...) and falls back to a sidecar
directory next to `--s3-dir` otherwise. Back up the directory (and the sidecar directory when present) to back up the objects.

Root credentials come from `S3_ROOT_ACCESS_KEY` / `S3_ROOT_SECRET_KEY`, or are generated on the first start and stored in
`_s3_accounts`. The secret keys are encrypted at rest when BosBase runs with an encryption key (`--encryptionEnv`); a warning is
logged otherwise.

### Users and isolation

Every BosBase user issues its own access keys. All the keys of a user act as **the same S3 identity**, which owns the buckets it
creates: a key can be rotated or revoked without losing access to the buckets, and no other user can read, list, write or delete
them. The bucket namespace is shared by all the users (like on AWS S3), so name your buckets accordingly. The default bucket
`bosbase` is only reachable with the root key: the users reach their files through the storage API, where each user is confined to
`u/<user id>/` and can only see, read, update and delete their own files (superusers can access the files of all the users).

The keys of a deleted BosBase user are revoked. A single object key segment can't be longer than 255 bytes (a limit of the filesystem).

### Credentials

| Route | Description |
|---|---|
| `GET /api/s3/status` | Whether the server runs, its address and region (superusers also get the directory and the root access key) |
| `GET /api/s3/credentials` | Your keys (superusers: `?all=true` for every key) |
| `POST /api/s3/credentials` | Create a key (`name`); the secret key is returned once. Superusers may pass a `role` (`admin`, `user`, `userplus`) |
| `DELETE /api/s3/credentials/{id}` | Revoke a key (owner or superuser) |
| `GET /api/s3/root` | Superuser only: the root credentials |

```sh
curl -X POST https://your-host/api/s3/credentials -H "Authorization: $TOKEN" -H "Content-Type: application/json" -d '{"name":"laptop"}'
aws --endpoint-url http://your-host:9000 s3 mb s3://my-bucket
```

## Files API (create, read, update, delete)

The storage API stores the files in the default provider and records each of them per user. The same operations are
available to AI agents with the MCP tools `storage_upload` (create) and `storage_objects` (`list`, `get`, `read`, `update`,
`complete`, `delete`).

| Route | MCP | Description |
|---|---|---|
| `POST /api/storage/objects` | `storage_upload` | Create a file: JSON (`filename`, `text` or `contentBase64`, `contentType`, `prefix`, `key`, `metadata`, `provider`) or multipart (`file`) |
| `GET /api/storage/objects` | `storage_objects` `list` | List your files (`provider`, `status`, `prefix`, `contentType`, `search`, `page`, `perPage`, `includeDeleted`); superusers: `all=true` lists the files of all the users |
| `GET /api/storage/objects/{id}` | `get` | One file with a temporary download URL |
| `GET /api/storage/objects/{id}/content` | `read` | The content inline: `encoding` is `utf8` or `base64`; `maxBytes` (default 1MB, max 8MB) |
| `GET /api/storage/objects/{id}/download` | | Streams the file |
| `PUT /api/storage/objects/{id}` | `update` | Replace the content (`text`, `contentBase64` or multipart `file`, with an optional `contentType`) and/or change `filename` and `metadata`. The key never changes |
| `DELETE /api/storage/objects/{id}` | `delete` | Remove the file from the storage (the history is kept) |

Permissions: a user can only see, read, update and delete **their own** files (the files of others answer `404`); a superuser can
do it for the files of **all** users. On a shared provider the keys of the users are confined to `u/<user id>/`, so an explicit
`key` can never overwrite the file of another user.

### Anonymous access and public files

Every request to the built-in S3 server must be signed with the key of a BosBase user (or the root key), except for
the files a user made public with a **public access rule** (see below). Bucket ACLs are not supported and bucket
policies can't be set through the S3 API (a policy for everybody is rejected with `MalformedPolicy`): public access is
only managed by the rules, which are read-only (`GET`/`HEAD`, ranges included; no listing, no public upload).

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/s3/public` | Your rules with the public `url` of each (`?all=true` for superusers) |
| `POST` | `/api/s3/public` | Make public: `{"objectId": "<file id>"}` or `{"bucket": "...", "prefix": "..."}` (a key, a folder prefix ending with `/`, or an empty prefix for the whole bucket). Idempotent |
| `DELETE` | `/api/s3/public/{id}` | Make private again |

Users can publish only the buckets they own and, in the shared `bosbase` bucket, the keys under `u/<userId>/`;
superusers can manage all of them. The public URL is `<endpoint>/<bucket>/<key>`, where the endpoint is
`S3_PUBLIC_ENDPOINT`: put a CDN or a reverse proxy with TLS in front of it to serve the files to the internet.
See the [AI guide](../../docs/ai-file-storage-guide.md) for the MCP tools.
