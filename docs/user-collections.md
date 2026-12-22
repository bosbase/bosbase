# Private collections for regular users

A regular user can create tables (collections) of their own and has full control of them; nobody else can read or
write them. It gives an AI agent or an app a database of its own on BosBase: the agent creates a table, then stores and
queries data with the normal records API or the MCP record tools. It is **off unless `PB_USER_COLLECTIONS=true`**.

## Names: prefix + table name

Every user gets a short prefix once, for example `u7k2m9qx_` (`u`, 8 letters or digits, `_`), and a table is
`<prefix><name>`, for example `u7k2m9qx_notes`.

- The prefix keeps the tables of the users apart and away from the system tables: two users can both have `notes`, and
  nobody can take a system name.
- The name you choose is 1 to 40 characters: a lower case letter, then letters, digits or `_`. The whole table name is
  at most 50 characters, far inside the 63 bytes of a PostgreSQL identifier (PostgreSQL silently truncates a longer
  name, so a collection name over 63 characters is refused for everybody now).
- The indexes are named by the server (`idx_` + 16 hex characters), so their names are short too.

## Access rules

The server writes the five rules (list, view, create, update, delete) as `@request.auth.id = "<owner>" &&
@request.auth.collectionName = "<users>"`. A user cannot change them, a body with rules is ignored, and the user cannot
use `/api/collections` (superusers only). So everything works with the token or the personal API key of the owner: the
records API (filter, sort, expand, pagination), batch, realtime subscriptions and the MCP record tools. Superusers see
the tables like any collection.

## Limits and safety

The limits have three levels: the limits of a user (set by a superuser), then the general limits (set by a superuser for
everybody), then the environment variables. The first one that is set wins. `-1` means unlimited.

| Limit | Environment variable | Default |
|---|---|---|
| Opens the feature | `PB_USER_COLLECTIONS` | `false` |
| Tables per user | `PB_USER_COLLECTIONS_MAX` | `20` |
| Fields per table | `PB_USER_COLLECTION_MAX_FIELDS` | `50` |
| Users a table is shared with | `PB_USER_COLLECTION_MAX_SHARES` | `20` |
| Records per table | `PB_USER_COLLECTION_MAX_RECORDS` | `100000` |
| Storage of a user in MB (all the tables) | `PB_USER_STORAGE_MB` | `100` |

- **Storage** is the logical size of the rows of all the tables of a user (the records written by the users a table is
  shared with count for the owner). A table that reached the storage or record limit refuses new records (403 with the
  reason); deleting data frees the space at once. The size is measured every few seconds, so a burst of writes can go a
  little over the limit.
- Field types: `text`, `number`, `bool`, `email`, `url`, `date`, `select`, `json`, `editor`, `autodate`, `geoPoint`,
  `relation`. No `file`, `password`, `vector` or auth fields. Only the documented options of each type are kept.
- A `relation` field can only point to another table of the same user.
- Indexes are `[{"fields": ["a", "b"], "unique": true}]`: the server builds the SQL, a user never writes any.
- The tables and their shares are dropped with the user (and a table that others point to goes after them).

### Set the limits (superusers)

| Route | |
|---|---|
| `GET /api/admin/user-collections/limits` | The environment defaults, the general limits and every user override. |
| `PUT /api/admin/user-collections/limits` | `{"user": "<id or e-mail>" or "general", "storageMB": 500, "maxRecords": -1, "maxCollections": 50, "maxFields": null, "maxShares": 5, "note": "..."}`. A value is a whole number >= 1, `-1` (unlimited) or `null` (inherit); a field that is not in the body is left as it is. Without `user` (or with `general`) it sets the general limits. |
| `GET /api/admin/user-collections/limits/{user}` | The effective limits of a user (or `general`), the override and the usage. |
| `DELETE /api/admin/user-collections/limits/{user}` | Removes the override of a user (or the general limits). |
| `GET /api/admin/user-collections/usage` | The users that use the most storage. |

MCP (superusers): `user_collection_limits` (`get`, `set`, `clear`, `usage`). A change applies within a few seconds.
Every user sees their own limits and usage in `GET /api/my/space`.

## Sharing

The owner of a table lets other users in:

- `read`: list and view the records.
- `write`: read, and create, update and delete records.

The fields, the indexes, the sharing and the drop stay with the owner. The server writes the shares into the five rules
of the table, so the normal records API, realtime and the record tools apply them at once, with a token or an API key.

| Route | |
|---|---|
| `PUT /api/my/collections/{name}/shares` | `{"user": "<id or e-mail>", "permission": "read" or "write"}` (again to change it). |
| `GET /api/my/collections/{name}/shares` | Who has access (names, never e-mails). |
| `DELETE /api/my/collections/{name}/shares/{user}` | Removes a share. |
| `GET /api/my/shared` | The tables shared with you, with their fields, your permission and the owner. |
| `GET /api/my/shared/{name}` | One of them. |
| `DELETE /api/my/shared/{name}` | Leave a table shared with you. |

A user you share with must be a regular user (never a superuser or a support visitor). A shared table is used with its
full name, like an own table: `/api/collections/<prefix><name>/records`.

## HTTP API (user token or API key; superusers get 403)

| Route | |
|---|---|
| `GET /api/my/space` | `{prefix, maxCollections, maxFields, fieldTypes, collections}`. |
| `GET /api/my/collections` | Your tables with fields and indexes. |
| `POST /api/my/collections` | `{"name": "notes", "fields": [{"name": "title", "type": "text", "required": true}], "indexes": [...]}`. Returns `{name: "<prefix>notes", shortName, fields, indexes, recordsUrl}`. |
| `GET /api/my/collections/{name}` | One table (short or full name). |
| `PATCH /api/my/collections/{name}` | `{"fields": [...], "indexes": [...], "dropMissing": false}`: `fields` adds or changes fields by name (`"renameFrom": "old"` renames and keeps the data; the type of a field can't change); fields not listed stay unless `dropMissing` is true; `indexes` replaces the indexes. |
| `DELETE /api/my/collections/{name}` | Drops the table and its data (`204`). |

Then use the table with `/api/collections/<prefix><name>/records` (the normal records API).

```sh
curl -X POST $URL/api/my/collections -H "Authorization: Bearer $KEY" -H 'content-type: application/json' \
  -d '{"name":"notes","fields":[{"name":"title","type":"text","required":true},{"name":"done","type":"bool"}]}'
curl -X POST $URL/api/collections/u7k2m9qx_notes/records -H "Authorization: Bearer $KEY" -H 'content-type: application/json' -d '{"title":"first"}'
```

## MCP

`my_collection` (`space`, `list`, `get`, `create`, `update`, `delete`, and for the sharing `share`, `shares`, `unshare`, `shared`, `leave`) manages the tables; `user_collection_limits` is for superusers. The data is read and written
with `record_create`, `records_list`, `record_get`, `record_update` and `record_delete` (the `collection` is the full
table name that `my_collection` returns), or `api_request` for anything else (batch, aggregate queries ...).

## Why prefix tables and not a schema per user?

A schema per tenant isolates more but costs more to run: every migration runs per schema, and the PostgreSQL catalogs get
slow with thousands of schemas (see [PlanetScale](https://planetscale.com/blog/approaches-to-tenancy-in-postgres) and
the multi-tenant comparisons that recommend a shared schema up to thousands of tenants). BosBase already has a rule engine
per collection, the records API and realtime on top of collections, so a table per user table with a fixed owner rule
reuses all of it, with a prefix that keeps the identifier short and unique.

## Test

`examples/collections/tests/user-collections.mjs` (59 checks): names and limits, refused types and SQL, owner-only
rules, parallel creation, update and rename, relations, API key, MCP, drop with the user.
`examples/collections/tests/user-collections-share.mjs` (68 checks): sharing (read, write, remove, leave), the limits of
records, tables, shares and storage, the general and per-user limits set by a superuser, API and MCP.
