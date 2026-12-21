# PostgreSQL 18 and pgvector

The Docker Compose files of this repository (`deploy/`, `docker/`, `docker/prod-deploy/`, the README snippet) run
`pgvector/pgvector:pg18` (PostgreSQL 18 with the pgvector extension). Earlier versions used `pg16`.

## Why PGDATA is pinned

Every database service sets

```yaml
environment:
  PGDATA: /var/lib/postgresql/data
```

and keeps the old volume mount `.../postgres-data:/var/lib/postgresql/data`. Without the pin, the PostgreSQL 18 image
expects the data in a version specific sub directory of `/var/lib/postgresql`. An existing PG16 volume mounted at the
old path then fails to start, which is loud. Mounting it at the new path would silently initialise an empty cluster
next to the old data. With `PGDATA` pinned, an old data directory is never read by a newer server and never replaced
by an empty one:

```
FATAL: database files are incompatible with server
DETAIL: The data directory was initialized by PostgreSQL version 16, which is not compatible with this version 18.x.
```

The container exits, the data is untouched, and you migrate it with the steps below.

## New installations

Nothing to do: `deploy/install.sh` and the compose files start PostgreSQL 18 on an empty database and BosBase applies
its migrations.

## Upgrading an installation made by `deploy/install.sh`

Re-run the installer (it refreshes `docker-compose.yml` and the helper scripts, it keeps your `.env`; use the same options as the first time):

```bash
curl -fsSL https://raw.githubusercontent.com/bosbase/bosbase/main/deploy/install.sh | sudo bash -s -- --domain <your domain> --email <your email>
```

or run the helper directly in the install directory:

```bash
cd /opt/bosbase && sudo ./upgrade-postgres.sh && docker compose up -d
```

`./update.sh` only pulls newer images, it does not change the compose file, so it never moves the database to
PostgreSQL 18 by itself.

`upgrade-postgres.sh` does the following, and deletes nothing:

1. does nothing when `postgres-data/PG_VERSION` is missing or already 18 or newer;
2. checks the free disk space (about 1.2x the data size plus 100 MB);
3. stops the stack (the site is down while the database is dumped and restored);
4. starts the **old** major version on the old data and writes `pg_dump -Fc` to
   `backups/postgres-<old>-before-18-<timestamp>.dump` (mode 0600);
5. renames `postgres-data` to `postgres-data.pg<old>`, your rollback copy;
6. starts PostgreSQL 18 on a new `postgres-data`, restores the dump, compares the number of tables with the old
   database, runs `ALTER EXTENSION vector UPDATE` and `ANALYZE`.

If the table count differs, the script stops and prints how to go back.

Rollback: `docker compose down`, move `postgres-data` away, rename `postgres-data.pg<old>` back to `postgres-data`,
use the previous `docker-compose.yml` (image `pg<old>`, without `PGDATA`) and `docker compose up -d`.

Delete `postgres-data.pg<old>` and the old dump once you are satisfied with the upgraded system.

## Upgrading a manual deployment

```bash
# 1. dump with the OLD server (still running, old image)
docker compose exec -T postgres-db pg_dump -U postgres -d pbosbase -Fc > pbosbase-old.dump
docker compose down
mv postgres-data postgres-data.old

# 2. switch the image to pgvector/pgvector:pg18 and add PGDATA (see above), then
docker compose up -d postgres-db
docker compose exec -T postgres-db pg_restore -U postgres -d pbosbase --no-owner --clean --if-exists < pbosbase-old.dump
docker compose exec -T postgres-db psql -U postgres -d pbosbase -c 'ALTER EXTENSION vector UPDATE'
docker compose up -d
```

`pg_restore` can print harmless warnings about objects that do not exist yet (`--clean --if-exists`). Compare the
table counts of the two databases before deleting anything.

Note for `docker/prod-deploy/docker-compose.yml`: it now uses PostgreSQL 18. Dump and restore the production database
as above before you re-deploy it, otherwise the database container refuses to start on the old data.

## Verified

The upgrade was rehearsed with a real BosBase database (49 tables, an instant message, a stored S3 object) written on
PostgreSQL 16.16 with pgvector 1.0.0, upgraded with `upgrade-postgres.sh`, and then served by BosBase on PostgreSQL
18.7: login, conversation history, idempotent re-send, storage history and new writes all worked.
`scripts/smoke-test.py` runs an end to end check (records, filters, batch, files, realtime, vectors, built-in S3,
MCP, instant messaging) against any running server:

```bash
BASE=http://127.0.0.1:8090 SU_EMAIL=admin@example.com SU_PASSWORD='...' python3 scripts/smoke-test.py
```

## Vector indexes

Vector collections use an HNSW index (it needs no training and works on empty and growing tables). Earlier versions
built an `ivfflat` index on the empty table, which made a search on a small collection return fewer rows than `limit`.
Migration `1722000017_vector_hnsw` replaces the ivfflat indexes of existing vector collections with HNSW ones when the
server starts.
