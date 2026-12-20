#!/usr/bin/env bash
# Backs up the database (pg_dump), the files (S3 objects, mail) and the configuration into ./backups/<date>.tar.gz
# (a copy of the .env file is included: the encryption key is needed to restore, keep the archive private).
#   ./backup.sh            ./backup.sh /mnt/backups
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"
OUT="${1:-./backups}"
STAMP="$(date +%Y%m%d-%H%M%S)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$OUT"
docker compose exec -T postgres-db pg_dump -U postgres -d pbosbase -Fc </dev/null >"$TMP/database.dump"
tar -czf "$OUT/bosbase-$STAMP.tar.gz" -C "$TMP" database.dump -C "$PWD" bosbase-data pb_hooks .env Caddyfile docker-compose.yml
chmod 600 "$OUT/bosbase-$STAMP.tar.gz"
echo "backup written to $OUT/bosbase-$STAMP.tar.gz"
# restore: docker compose exec -T postgres-db pg_restore -U postgres -d pbosbase --clean --if-exists < database.dump
