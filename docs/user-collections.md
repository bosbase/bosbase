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

| Setting | Default | |
|---|---|---|
| `PB_USER_COLLECTIONS` | `false` | `true` opens the feature. |
| `PB_USER_COLLECTIONS_MAX` | `20` | Tables per user (checked under a lock, parallel requests can't exceed it). |
| `PB_USER_COLLECTION_MAX_FIELDS` | `50` | Fields per table. |

- Field types: `text`, `number`, `bool`, `email`, `url`, `date`, `select`, `json`, `editor`, `autodate`, `geoPoint`,
  `relation`. No `file`, `password`, `vector` or auth fields. Only the documented options of each type are kept.
- A `relation` field can only point to another table of the same user.
- Indexes are `[{"fields": ["a", "b"], "unique": true}]`: the server builds the SQL, a user never writes any.
- The tables are dropped with the user (and a table that others point to goes after them).
- The size of the stored data is not limited by this feature: set the limits of the body size and the storage of your
  server, and delete accounts that abuse it.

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

`my_collection` (`space`, `list`, `get`, `create`, `update`, `delete`) manages the tables. The data is read and written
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
