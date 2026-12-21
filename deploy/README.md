# Self-hosting BosBase with Docker and Caddy

This directory installs a complete BosBase on one server: BosBase, PostgreSQL with pgvector, and
[Caddy](https://caddyserver.com), which gets and renews the HTTPS certificate by itself. The built-in S3 server and
the built-in mail server are included. It replaces the former `bosbase/self-host` scripts.

| Path | What |
|---|---|
| `install.sh` | Installs Docker if needed, writes the configuration with generated secrets, starts everything and creates the first superuser. |
| `docker-compose.yml` | Caddy, BosBase and PostgreSQL. |
| `Caddyfile` | HTTPS for your domain: the API and the admin UI go to BosBase, every other path to the built-in S3 server. |
| `update.sh` | Pulls the new image and restarts. |
| `backup.sh` | Archives the database, the files and the configuration. |
| `.env.example` | Every setting of `docker-compose.yml`. |

## Superuser-only mode

By default `PB_SUPERUSER_ONLY=false`. To disable public access, regular user access and
self-registration, first confirm you can sign in at `/_/` as a superuser. Set
`PB_SUPERUSER_ONLY=true` in `.env`. On older installations also add
`PB_SUPERUSER_ONLY: ${PB_SUPERUSER_ONLY:-false}` under the BosBase service's
`environment` in `docker-compose.yml`. Apply either change from the deployment directory.

```sh
docker compose up -d --no-deps --force-recreate bosbase
```

Set it back to `false` and repeat the command to restore the previous permissions and
registration rules. A simple restart does not reload environment variables. See
[access and S3 details](../docs/environment-variables.md#superuser-only-mode).

## Requirements

- A Linux server with Docker (the installer installs it when it is missing) and `root` access. 1GB of memory is enough
  for BosBase and PostgreSQL, 2GB is comfortable.
- A domain whose **A record points to the server**, with the ports **80 and 443** open (Let's Encrypt needs them).
- Optional, for e-mail: port **25** open in both directions at your hosting provider, see
  [the mail DNS setup guide](../docs/mail-dns-setup.md).

## Install

```bash
git clone https://github.com/bosbase/bosbase.git
cd bosbase/deploy
sudo ./install.sh --domain bosbase.example.com --email you@example.com
```

or without cloning:

```bash
curl -fsSL https://raw.githubusercontent.com/bosbase/bosbase/main/deploy/install.sh | \
  sudo bash -s -- --domain bosbase.example.com --email you@example.com
```

It installs into `/opt/bosbase` (`--dir` to change it) and prints the URL of the admin UI and the first superuser,
whose password is also saved in `/opt/bosbase/credentials.txt`. Change the password after the first login.

On first start, the installer sets the public application URL to `https://<domain>` from `--domain`.
BosBase uses it in verification and password reset emails. Upgrades keep the saved URL.
After a domain change, update it at `/_/#/settings`.

| Option | Default | |
|---|---|---|
| `--domain` | required | Public domain of the site. |
| `--email` | `admin@<domain>` | Address given to Let's Encrypt. |
| `--admin-email` | `admin@<domain>` | E-mail of the first superuser. |
| `--version` | `latest` | Image tag of [`bosbase/bosbase`](https://hub.docker.com/r/bosbase/bosbase/tags), eg. `0.0.8`. |
| `--mail-hostname` | `mail.<domain>` | MX host name of the mail server. |
| `--public-ip` | detected | Public IP, only shown in the DNS records of the mail setup. |
| `--full` | off | Also run the Python functions service and the WASM plugins (they need about 1GB more memory). |
| `--no-firewall` | | Do not open the ports 25, 80 and 443 in ufw or firewalld. |
| `--no-start` | | Write the files only. |

The script can be run again: the secrets and the data are kept and the containers are updated.

## What you get

| Address | |
|---|---|
| `https://<domain>` | The API, `https://<domain>/_/` is the admin UI. |
| `https://<domain>/<bucket>/<key>` | The built-in S3 server, path style (S3 clients use `https://<domain>` as the endpoint). Public files are served here. |
| port `25` | The built-in mail server (receives mail, STARTTLS). |

Files are stored in `bosbase-data/` (S3 objects in `bosbase-data/s3`, raw mail in `bosbase-data/mail`) and the
database in `postgres-data/`: keep both on a persistent disk and back them up.

The database is PostgreSQL 18 with pgvector. An installation made with PostgreSQL 16 or 17 is upgraded by re-running
`install.sh` (or `./upgrade-postgres.sh`), see [PostgreSQL 18 and pgvector](../docs/postgres-upgrade.md).

## Operate

```bash
cd /opt/bosbase
docker compose logs -f bosbase     # logs
./update.sh                        # update to the version of .env (latest), or ./update.sh 0.0.9
./backup.sh                        # archive into ./backups, or ./backup.sh /mnt/backups
```

Edit `.env` and run `docker compose up -d` to change a setting, see the
[environment variables](../docs/environment-variables.md). For example `MAIL_USER_ACCESS=true` gives every user a
private mailbox, `WASM_ENABLE=true` and `FUNCTIONS_ENABLE=true` enable the optional components.

**Never lose or change `BS_ENCRYPTION_KEY`** in `.env`: it encrypts the stored secrets (API keys, S3 keys) and is
needed to restore a backup.

## Notes

- **Cloudflare:** keep the site proxied if you like, but create the **mail host** (`mail.<domain>`) as a *DNS only*
  (grey cloud) record, a proxy does not forward SMTP. The proxy rewrites headers that break the signature of external S3
  clients: use a DNS only host name for S3 (a second Caddy site with `reverse_proxy bosbase:9000`) if you use S3 clients
  from outside, and set `S3_PUBLIC_ENDPOINT` to it.
- **Firewall:** the installer opens 25, 80 and 443 in ufw or firewalld only. Cloud providers have their own firewall
  panel: open the same ports there.
- **Several servers:** run one S3 and one mail server only (`S3_ADDR=off` and `MAIL_SMTP_ADDR=off` on the others) and
  share the PostgreSQL database.
