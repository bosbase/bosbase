#!/usr/bin/env bash
# Updates BosBase to the image version of .env (BOSBASE_VERSION, "latest" by default), or to the version given as argument:
#   ./update.sh            ./update.sh 0.0.9
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"
[ -f .env ] || { echo "error: .env not found, run install.sh first" >&2; exit 1; }
if [ $# -ge 1 ]; then sed -i "s|^BOSBASE_VERSION=.*|BOSBASE_VERSION=$1|" .env; fi
docker compose pull
docker compose up -d
docker image prune -f >/dev/null
docker compose ps
