#!/usr/bin/env bash
# Installs BosBase (PostgreSQL + Caddy with automatic HTTPS + the built-in S3 and mail servers) with Docker.
#
#   sudo ./install.sh --domain bosbase.example.com --email you@example.com
#   curl -fsSL https://raw.githubusercontent.com/bosbase/bosbase/main/deploy/install.sh | sudo bash -s -- --domain bosbase.example.com --email you@example.com
#
# Options:
#   --domain NAME        public domain of the site (required, its DNS record must point to this server)
#   --email ADDRESS      e-mail given to Let's Encrypt (default: admin@<domain>)
#   --dir PATH           install directory (default: /opt/bosbase)
#   --version TAG        image tag of bosbase/bosbase (default: latest)
#   --mail-hostname NAME MX host name of the mail server (default: mail.<domain>)
#   --public-ip IP       public IP of the server, only shown in the DNS records (default: detected from the network interfaces)
#   --admin-email ADDRESS  e-mail of the first superuser (default: admin@<domain>)
#   --full               enable the optional Python functions and WASM plugins (needs about 1GB more memory)
#   --no-firewall        do not open the ports 25, 80 and 443 in ufw or firewalld
#   --no-start           write the files only
#
# It is safe to run it again: the existing secrets and data are kept, and the containers are updated. An installation made
# with PostgreSQL 16 or 17 is upgraded to PostgreSQL 18 (dump and restore, the old data directory is kept, see
# upgrade-postgres.sh and docs/postgres-upgrade.md).
set -euo pipefail

RAW="https://raw.githubusercontent.com/bosbase/bosbase/main/deploy"
DOMAIN="" EMAIL="" DIR="/opt/bosbase" VERSION="latest" MAIL_HOSTNAME="" PUBLIC_IP="" ADMIN_EMAIL=""
FULL=0 FIREWALL=1 START=1

log() { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --domain) DOMAIN="${2:-}"; shift 2 ;;
    --email) EMAIL="${2:-}"; shift 2 ;;
    --dir) DIR="${2:-}"; shift 2 ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --mail-hostname) MAIL_HOSTNAME="${2:-}"; shift 2 ;;
    --public-ip) PUBLIC_IP="${2:-}"; shift 2 ;;
    --admin-email) ADMIN_EMAIL="${2:-}"; shift 2 ;;
    --full) FULL=1; shift ;;
    --no-firewall) FIREWALL=0; shift ;;
    --no-start) START=0; shift ;;
    -h | --help) sed -n '2,22p' "$0"; exit 0 ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
done

[ -n "$DOMAIN" ] || die "--domain is required, eg. --domain bosbase.example.com"
case "$DOMAIN" in *[!A-Za-z0-9.-]* | .* | *. ) die "invalid domain: $DOMAIN" ;; esac
[ "$(id -u)" -eq 0 ] || die "run it as root (sudo)"
EMAIL="${EMAIL:-admin@$DOMAIN}"
ADMIN_EMAIL="${ADMIN_EMAIL:-admin@$DOMAIN}"
MAIL_HOSTNAME="${MAIL_HOSTNAME:-mail.$DOMAIN}"
[[ "$ADMIN_EMAIL" =~ ^[^@[:space:]]+@[^@[:space:]]+\.[^@[:space:]]+$ ]] || die "invalid superuser e-mail: $ADMIN_EMAIL (use --admin-email)"

rand() { # rand <hex-bytes>
  if command -v openssl >/dev/null 2>&1; then openssl rand -hex "$1"; else head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; fi
}

# ---- Docker ----------------------------------------------------------------------------------------------------
if ! command -v docker >/dev/null 2>&1; then
  log "Installing Docker"
  command -v curl >/dev/null 2>&1 || die "curl is required to install Docker"
  curl -fsSL https://get.docker.com | sh
fi
docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing (https://docs.docker.com/compose/install/linux/)"
systemctl enable --now docker >/dev/null 2>&1 || true

# ---- files -----------------------------------------------------------------------------------------------------
# the directory of this script, when it runs from a file (not piped from curl)
SRC=""
if [ -n "${BASH_SOURCE[0]:-}" ] && [ -f "${BASH_SOURCE[0]}" ]; then SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"; fi
mkdir -p "$DIR"
cd "$DIR"
for f in docker-compose.yml Caddyfile update.sh backup.sh upgrade-postgres.sh; do
  if [ -n "$SRC" ] && [ -f "$SRC/$f" ]; then
    [ "$SRC" = "$DIR" ] || cp "$SRC/$f" "$f"
  else
    log "Downloading $f"
    curl -fsSL "$RAW/$f" -o "$f"
  fi
done
chmod +x update.sh backup.sh upgrade-postgres.sh

if [ ! -f .env ]; then
  log "Writing .env with generated secrets"
  if [ -z "$PUBLIC_IP" ]; then
    PUBLIC_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "src") {print $(i + 1); exit}}' || true)"
  fi
  umask 077
  cat >.env <<ENV
DOMAIN=$DOMAIN
ACME_EMAIL=$EMAIL
POSTGRES_PASSWORD=$(rand 16)
BS_ENCRYPTION_KEY=$(rand 16)
PB_SUPERUSER_ONLY=false
PB_ADMIN_ONLY_REGISTRATION=false
PB_DASHBOARD_ENABLED=true
BOSBASE_VERSION=$VERSION
MAIL_HOSTNAME=$MAIL_HOSTNAME
MAIL_PUBLIC_IP=$PUBLIC_IP
MAIL_USER_ACCESS=false
MAIL_MAX_ADDRESSES=10
MAIL_ENABLE=true
FUNCTIONS_ENABLE=$([ "$FULL" = 1 ] && echo true || echo false)
WASM_ENABLE=$([ "$FULL" = 1 ] && echo true || echo false)
BOSBASE_MEM_LIMIT=$([ "$FULL" = 1 ] && echo 2g || echo 900m)
POSTGRES_SHARED_BUFFERS=128MB
ENV
  umask 022
else
  log ".env already exists: the secrets are kept"
  sed -i "s|^DOMAIN=.*|DOMAIN=$DOMAIN|; s|^ACME_EMAIL=.*|ACME_EMAIL=$EMAIL|; s|^BOSBASE_VERSION=.*|BOSBASE_VERSION=$VERSION|" .env
fi
chmod 600 .env
mkdir -p bosbase-data pb_hooks postgres-data

# ---- firewall --------------------------------------------------------------------------------------------------
if [ "$FIREWALL" = 1 ]; then
  if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
    log "Opening the ports 25, 80 and 443 in ufw"
    ufw allow 25/tcp >/dev/null; ufw allow 80/tcp >/dev/null; ufw allow 443/tcp >/dev/null; ufw allow 443/udp >/dev/null
  elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    log "Opening the ports 25, 80 and 443 in firewalld"
    for p in 25/tcp 80/tcp 443/tcp 443/udp; do firewall-cmd --permanent --add-port="$p" >/dev/null; done
    firewall-cmd --reload >/dev/null
  fi
fi

if [ "$START" != 1 ]; then
  log "Files written to $DIR (run: cd $DIR && docker compose up -d)"
  if [ -f postgres-data/PG_VERSION ] && [ "$(cut -d. -f1 postgres-data/PG_VERSION)" -lt 18 ]; then
    warn "the database in postgres-data/ was created by PostgreSQL $(cut -d. -f1 postgres-data/PG_VERSION): run ./upgrade-postgres.sh BEFORE docker compose up -d (the new compose file uses PostgreSQL 18)"
  fi
  exit 0
fi

# ---- PostgreSQL major upgrade ----------------------------------------------------------------------------------
# the compose file runs PostgreSQL 18, which can't open the data of an older version: migrate it (dump and restore)
if [ -f postgres-data/PG_VERSION ] && [ "$(cut -d. -f1 postgres-data/PG_VERSION)" -lt 18 ]; then
  log "The database was created by PostgreSQL $(cut -d. -f1 postgres-data/PG_VERSION): upgrading it to PostgreSQL 18"
  ./upgrade-postgres.sh
fi

# ---- start -----------------------------------------------------------------------------------------------------
log "Starting BosBase"
docker compose pull
docker compose up -d

log "Waiting for BosBase to be healthy"
for _ in $(seq 1 60); do
  [ "$(docker compose ps --format '{{.Health}}' bosbase 2>/dev/null)" = "healthy" ] && break
  sleep 3
done
[ "$(docker compose ps --format '{{.Health}}' bosbase 2>/dev/null)" = "healthy" ] || {
  docker compose logs --tail 40 bosbase || true
  die "BosBase did not become healthy (see the logs above)"
}

# ---- first superuser -------------------------------------------------------------------------------------------
if [ ! -f credentials.txt ]; then
  PASSWORD="$(rand 12)"
  log "Creating the first superuser $ADMIN_EMAIL"
  # </dev/null: docker compose exec must not read the standard input of this script
  if ! UPSERT="$(docker compose exec -T bosbase /pb/bosbase-lite superuser upsert "$ADMIN_EMAIL" "$PASSWORD" --encryptionEnv BS_ENCRYPTION_KEY 2>&1 </dev/null)"; then
    die "failed to create the superuser: $UPSERT"
  fi
  # the command can print an error and still exit with 0: check that the superuser can really sign in
  if ! docker compose exec -T bosbase curl -fsS -H 'Content-Type: application/json' \
    http://localhost:8090/api/collections/_superusers/auth-with-password \
    -d "{\"identity\":\"$ADMIN_EMAIL\",\"password\":\"$PASSWORD\"}" </dev/null >/dev/null 2>&1; then
    die "the superuser $ADMIN_EMAIL cannot sign in: $UPSERT"
  fi
  umask 077
  printf 'Superuser: %s\nPassword:  %s\n' "$ADMIN_EMAIL" "$PASSWORD" >credentials.txt
  umask 022
  NEW_CREDENTIALS=1
fi

IP="$(grep '^MAIL_PUBLIC_IP=' .env | cut -d= -f2-)"
cat <<DONE

BosBase is running in $DIR.

  Site / API:  https://$DOMAIN
  Admin UI:    https://$DOMAIN/_/
  S3 endpoint: https://$DOMAIN   (path style: /<bucket>/<key>)
$([ "${NEW_CREDENTIALS:-0}" = 1 ] && cat credentials.txt | sed 's/^/  /' && echo "  (saved in $DIR/credentials.txt: change the password after the first login)")

Next steps
  1. DNS: an A record of $DOMAIN pointing to ${IP:-this server} must exist, or Caddy cannot get the HTTPS certificate.
  2. Mail (optional): see docs/mail-dns-setup.md. Create the records MX, A for $MAIL_HOSTNAME, SPF, DKIM, DMARC
     and the reverse DNS (PTR). The mail server listens on port 25: ask your hosting provider to unblock it if needed.
     Register the mail domain with POST /api/mail/domains (superuser) to get the exact records.
  3. Logs: cd $DIR && docker compose logs -f     Update: ./update.sh     Backup: ./backup.sh
DONE
