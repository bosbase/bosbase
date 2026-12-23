# Install and verify BosBase

If you already have an address, check `$BASE/api/health` first. Skip the installation when you only need to use an existing instance. The Bash examples below use Docker Compose v2, curl and OpenSSL. In a new terminal, set the working directory, the address and an authorized identity again. Never put passwords, tokens, database connection strings or the full installer output in the conversation or in Git.

## Local trial or development

Run from the project root. The template pins 0.0.36, publishes the application and S3 on the loopback address only, and turns the mail service off. Check the host ports 8090 and 9000 and any existing Compose project. On a conflict, set BOSBASE_PORT and BOSBASE_S3_PORT in the .env of the new directory before the first start and use the real ports afterwards. The example below is for a new directory, an existing directory reuses its configuration and volumes. A shell environment variable of the same name wins over .env.

```bash
set -eu
umask 077
work="$HOME/bosbase-local"
mkdir "$work"
cp .claude/skills/bosbase/assets/compose.yaml "$work/"
cd "$work"
printf 'POSTGRES_PASSWORD=%s\nBS_ENCRYPTION_KEY=%s\n' "$(openssl rand -hex 16)" "$(openssl rand -hex 16)" > .env
docker compose config --quiet
docker compose up -d --wait --wait-timeout 120
BASE=http://127.0.0.1:8090
curl -fsS "$BASE/api/health"
```

Create the administrator only the first time. The user types the password hidden in a terminal, or ADMIN_PASSWORD is injected through protected credentials. Deliver generated credentials through a protected channel. Never run upsert on an existing account to reset its password.

```bash
ADMIN_EMAIL=admin@example.com
if [ -z "${ADMIN_PASSWORD:-}" ]; then
  read -rs -p 'Enter the new administrator password ' ADMIN_PASSWORD
fi
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T bosbase sh -c 'read -r pw && /pb/bosbase-lite superuser create "$1" "$pw" --encryptionEnv BS_ENCRYPTION_KEY' sh "$ADMIN_EMAIL"
unset ADMIN_PASSWORD
```

Verify by signing in at `$BASE/_/`. Pause with `docker compose stop` and resume with `docker compose up -d --wait`. Keep the directory, the .env and the two named volumes. The database is not published. A standalone application container that connects to an existing database uses `SASSPB_POSTGRES_URL`: make sure PostgreSQL has pgvector (the compose files use `pgvector/pgvector:pg18`), and keep the secret `BS_ENCRYPTION_KEY` at exactly 32 characters.

## A new Linux server with HTTPS

First check the target host, the authorized domain, the A record, the administrator e-mail and the ports. By default Caddy takes 80 and 443 and the mail server takes 25. When a proxy or an SMTP server already exists, plan to reuse it and never take over its ports. The script installs Docker, enables the services and adjusts the firewall by default (`--no-firewall` skips the firewall). Run it only on an authorized new deployment. For an existing installation inspect the real Compose file and mounts first, because running the script again overwrites the deployment templates (an older PostgreSQL 16 or 17 database is upgraded to 18 by `upgrade-postgres.sh`, see `docs/postgres-upgrade.md`).

Run from the repository root with the DOMAIN and EMAIL given by the user. The installer prints the initial password, so the command below keeps the output in a temporary log that only root can read. Remove the temporary log after the diagnosis.

```bash
: "${DOMAIN:?a domain is required}" "${EMAIL:?an e-mail is required}"
set -eu
log=$(sudo mktemp)
sudo bash -c 'exec bash deploy/install.sh --domain "$1" --email "$2" --admin-email "$2" >"$3" 2>&1' bash "$DOMAIN" "$EMAIL" "$log"
BASE="https://$DOMAIN"
curl -fsS "$BASE/api/health"
sudo rm -- "$log"
```

- The default directory is `/opt/bosbase`. The first account is in `credentials.txt` on the server: tell the user to fetch it from a secure terminal and change the password. Customize with `--dir`, `--version` and `--full`. See `deploy/README.md` in the repository.
- To verify, check `docker compose ps`, a health response with code 200, the sign-in at `/_/` and the Collections list. A new database takes the address of the mail links from `PB_APP_URL`, for an existing database check it at `/_/#/settings`. Only when the domain really has to change, run `docker compose exec -T bosbase /pb/bosbase-lite settings update-url "$BASE" --encryptionEnv BS_ENCRYPTION_KEY` in the install directory and read the setting back.
- The built-in S3 serves path-style requests at the root of the domain. Sending and receiving mail also needs the DNS records of `docs/mail-dns-setup.md`, port 25 and the provider's policy. A healthy application does not mean that mail is delivered.
- Before upgrading an official deployment, check the output of `./backup.sh` and keep the old version, the Compose file, the custom configuration, the data and the encryption key. Upgrade a given version with `./update.sh "$VERSION"` and check the health and the sign-in again. Upgrade a custom deployment the way it was made and do not overwrite its configuration. On a failure check the container state and the redacted logs first, and when migrations ran, check that the data is compatible before you roll back.
- Voice and video calls need a TURN server for the users behind strict NATs: see `docs/im-calls.md` and `docs/ai-agent-guide.md`.

## Administrator-only mode

Since 0.0.15, `PB_SUPERUSER_ONLY` is `false` by default. Before turning it on, confirm that a superuser can sign in. Set it to true in the .env of every node and make sure bosbase.environment of the Compose file contains `PB_SUPERUSER_ONLY: ${PB_SUPERUSER_ONLY:-false}`. Run the commands below in each deployment directory.

```bash
docker compose up -d --no-deps --force-recreate --wait bosbase
docker compose exec -T bosbase printenv PB_SUPERUSER_ONLY
curl -sS -o /dev/null -w '%{http_code}\n' "$BASE/api/collections/users/auth-methods"
```

With the mode on, the last command is expected to print 403. Superusers can still sign in and the health check works. User sign-up and sign-in, old tokens, anonymous business requests, regular S3 keys and the access to public objects of the built-in server are blocked. The internal S3 root credentials and the administrator keys stay valid, and external storage, the cache and the inbound SMTP must be managed separately. Set it back to false and recreate the container to restore the previous rules. See `docs/environment-variables.md` for more options.
