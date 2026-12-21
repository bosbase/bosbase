#!/usr/bin/env bash
# Upgrades the database of an installation to PostgreSQL 18 (pgvector/pgvector:pg18) when it was created by an older
# major version (16, 17...). install.sh runs it, you can also run it by hand: cd /opt/bosbase && ./upgrade-postgres.sh
#
# PostgreSQL can't open the data of another major version, so the data is dumped with the version that wrote it and
# restored into a new PostgreSQL 18 cluster:
#   1. the stack is stopped (the site is down for the duration of the dump and the restore: seconds to minutes),
#   2. the database is dumped with the OLD version into backups/postgres-<old>-before-18-<date>.dump,
#   3. the old data directory is renamed postgres-data.pg<old> (kept: it is your rollback),
#   4. PostgreSQL 18 starts on an empty postgres-data and the dump is restored and checked (same number of tables).
# Nothing is deleted. If something fails the old directory is still there, the script says how to go back.
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"

TARGET=18 DATA=postgres-data DB=pbosbase
log() { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

[ -f .env ] || die ".env not found: run this script in the install directory"
[ -f "$DATA/PG_VERSION" ] || { log "No existing database in $DATA/: nothing to upgrade"; exit 0; }
OLD="$(cut -d. -f1 "$DATA/PG_VERSION")"
[ "$OLD" -lt "$TARGET" ] 2>/dev/null || { log "The database already runs PostgreSQL $OLD: nothing to upgrade"; exit 0; }
[ "$OLD" -ge 12 ] || die "PostgreSQL $OLD is too old for this script: dump it by hand with pg_dump and restore it into PostgreSQL $TARGET"
docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing"

# disk space: the new cluster, the dump and the kept old directory
NEED_KB="$(du -sk "$DATA" | cut -f1)"
AVAIL_KB="$(df -k --output=avail . | tail -1 | tr -d ' ')"
[ "$AVAIL_KB" -gt $((NEED_KB * 12 / 10 + 102400)) ] || die "not enough free disk space: the upgrade needs about $((NEED_KB * 12 / 10 / 1024)) MB, $((AVAIL_KB / 1024)) MB are free"

log "Upgrading the database from PostgreSQL $OLD to $TARGET"
docker compose stop >/dev/null 2>&1 || true   # a clean shutdown of the old database and of the application

mkdir -p backups
STAMP="$(date +%Y%m%d-%H%M%S)"
DUMP="backups/postgres-$OLD-before-$TARGET-$STAMP.dump"
NAME="bosbase-pg-upgrade-$$"
cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; }
trap cleanup EXIT

# 1. dump with the version that wrote the data (an existing cluster is never initialised again by the image)
log "Dumping the database with PostgreSQL $OLD"
docker run -d --name "$NAME" -e POSTGRES_PASSWORD=unused -v "$PWD/$DATA:/var/lib/postgresql/data" "pgvector/pgvector:pg$OLD" >/dev/null
for _ in $(seq 1 60); do docker exec "$NAME" pg_isready -U postgres -d "$DB" >/dev/null 2>&1 && break; sleep 2; done
docker exec "$NAME" pg_isready -U postgres -d "$DB" >/dev/null 2>&1 || { docker logs --tail 20 "$NAME" >&2 || true; die "the old PostgreSQL $OLD did not start"; }
OLD_TABLES="$(docker exec "$NAME" psql -U postgres -d "$DB" -tAc "SELECT count(*) FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema')")"
umask 077
docker exec "$NAME" pg_dump -U postgres -d "$DB" -Fc >"$DUMP" || { rm -f "$DUMP"; die "pg_dump failed"; }
umask 022
[ -s "$DUMP" ] || die "the dump is empty"
docker stop -t 60 "$NAME" >/dev/null
cleanup
log "Dump written to $DUMP ($(du -h "$DUMP" | cut -f1), $OLD_TABLES tables)"

# 2. the old directory is kept, a new empty one is initialised by PostgreSQL 18
OLD_DIR="$DATA.pg$OLD"
[ ! -e "$OLD_DIR" ] || OLD_DIR="$OLD_DIR.$STAMP"
mv "$DATA" "$OLD_DIR"
mkdir "$DATA"
rollback() {
  printf '\033[1;33mTo go back to PostgreSQL %s:\033[0m rm -rf %s && mv %s %s && set the image of postgres-db to pgvector/pgvector:pg%s in docker-compose.yml\n' "$OLD" "$DATA" "$OLD_DIR" "$DATA" "$OLD" >&2
}

# 3. PostgreSQL 18 on the empty directory, then the restore
log "Starting PostgreSQL $TARGET"
docker compose up -d postgres-db >/dev/null
for _ in $(seq 1 60); do
  [ "$(docker compose ps --format '{{.Health}}' postgres-db 2>/dev/null)" = "healthy" ] && break
  sleep 2
done
[ "$(docker compose ps --format '{{.Health}}' postgres-db 2>/dev/null)" = "healthy" ] || { docker compose logs --tail 20 postgres-db >&2 || true; rollback; die "PostgreSQL $TARGET did not start"; }

log "Restoring the database"
# --no-owner: everything belongs to the postgres user. pg_restore exits with 1 when it ignored harmless errors: the
# result is verified below instead of relying on its exit code.
docker compose exec -T postgres-db pg_restore -U postgres -d "$DB" --no-owner --clean --if-exists <"$DUMP" >/dev/null 2>restore.log || true
NEW_TABLES="$(docker compose exec -T postgres-db psql -U postgres -d "$DB" -tAc "SELECT count(*) FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema')" </dev/null | tr -d '[:space:]')"
if [ "$NEW_TABLES" != "$OLD_TABLES" ]; then
  tail -20 restore.log >&2 || true
  rollback
  die "the restored database has $NEW_TABLES tables instead of $OLD_TABLES (see restore.log)"
fi
rm -f restore.log
docker compose exec -T postgres-db psql -U postgres -d "$DB" -c "ALTER EXTENSION vector UPDATE" </dev/null >/dev/null 2>&1 || true
docker compose exec -T postgres-db psql -U postgres -d "$DB" -c "ANALYZE" </dev/null >/dev/null 2>&1 || true

log "Done: the database runs PostgreSQL $TARGET ($NEW_TABLES tables restored)."
log "Kept: $DUMP (the dump) and $OLD_DIR/ (the old data directory). Delete $OLD_DIR/ when you are happy."
