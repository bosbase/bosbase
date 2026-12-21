# 安装与验收 BosBase

已有地址时先检查 `$BASE/api/health`。只需使用已有实例时跳过安装。下列 Bash 示例使用 Docker Compose v2、curl 和 OpenSSL。使用新终端时重新指定工作目录、地址和有权限的身份。不要把密码、令牌、数据库连接串或完整安装输出写进对话和 Git。

## 本机试用或开发

在项目根目录执行。模板默认固定 0.0.15，仅在回环地址发布应用和 S3，关闭邮件服务。检查宿主机端口 8090、9000 及已有 Compose 项目。若冲突，在首次启动前在新目录的 .env 设置 BOSBASE_PORT 和 BOSBASE_S3_PORT，后续使用实际端口。以下示例用于新目录，已有目录直接复用其配置和卷。注意同名的 shell 环境变量优先于 .env。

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

仅首次创建管理员。由用户在终端隐藏输入或通过受保护的凭据注入 ADMIN_PASSWORD。为自动创建的凭据提供受保护的交付方式。不要对已有账号运行 upsert 重置密码。

```bash
ADMIN_EMAIL=admin@example.com
if [ -z "${ADMIN_PASSWORD:-}" ]; then
  read -rs -p '输入新的管理员密码 ' ADMIN_PASSWORD
fi
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T bosbase sh -c 'read -r pw && /pb/bosbase-lite superuser create "$1" "$pw" --encryptionEnv BS_ENCRYPTION_KEY' sh "$ADMIN_EMAIL"
unset ADMIN_PASSWORD
```

登录 `$BASE/_/` 验证。暂停用 `docker compose stop`，恢复用 `docker compose up -d --wait`。保留该目录、.env 和两个命名卷。数据库不对外发布。独立应用容器连接已有数据库时用 `SASSPB_POSTGRES_URL`，确保 PostgreSQL 有 pgvector，密钥 `BS_ENCRYPTION_KEY` 固定为 32 个字符。

## 新 Linux 服务器与 HTTPS

先核对目标主机、授权的域名、A 记录、管理员邮箱和端口。默认部署 Caddy 占用 80/443，邮件占用 25。已有代理或 SMTP 时先规划复用，不能强占端口。脚本会安装 Docker、启用服务、默认调整防火墙，使用 `--no-firewall` 可跳过防火墙操作。只在授权的新部署上执行。已有安装先检查实际 Compose 和挂载，重跑脚本会覆盖部署模板。

从仓库根目录执行，DOMAIN 和 EMAIL 使用用户提供的域名和邮箱。安装器会输出初始密码，以下命令把输出限制在 root 可读的临时日志中。诊断后清理临时日志。

```bash
: "${DOMAIN:?需要域名}" "${EMAIL:?需要邮箱}"
set -eu
log=$(sudo mktemp)
sudo bash -c 'exec bash deploy/install.sh --domain "$1" --email "$2" --admin-email "$2" >"$3" 2>&1' bash "$DOMAIN" "$EMAIL" "$log"
BASE="https://$DOMAIN"
curl -fsS "$BASE/api/health"
sudo rm -- "$log"
```

- 默认目录 `/opt/bosbase`。首个账号在服务器的 `credentials.txt`，提示用户通过安全终端取用并改密。可用 `--dir`、`--version`、`--full` 定制。详见仓库 `deploy/README.md`。
- 验收时查 `docker compose ps`、健康响应 code 200、`/_/` 登录、Collections 列表。新库从 `PB_APP_URL` 初始化邮件链接地址，已有库在 `/_/#/settings` 核对。仅在明确要改域名时，在安装目录执行 `docker compose exec -T bosbase /pb/bosbase-lite settings update-url "$BASE" --encryptionEnv BS_ENCRYPTION_KEY`，再读回设置。
- 内置 S3 在域名根路径提供 path-style 访问。邮件收发还需按 `docs/mail-dns-setup.md` 配置 DNS、25 端口及服务商策略。应用健康不代表邮件已送达。
- 官方部署升级前检查 `./backup.sh` 的产物，保留原版本、Compose、自定义配置、数据和加密密钥。指定版本执行 `./update.sh "$VERSION"`，复查健康和登录。自定义部署按原方式升级，别覆盖现有配置。故障先检查容器状态及脱敏日志，若有迁移先确认数据兼容性再回滚。

## 管理员独享模式

0.0.15 起默认 `PB_SUPERUSER_ONLY=false`。开启前确认超级管理员可登录。每个节点 .env 设为 true，确认 Compose 的 bosbase.environment 含 `PB_SUPERUSER_ONLY: ${PB_SUPERUSER_ONLY:-false}`。在各部署目录执行以下命令。

```bash
docker compose up -d --no-deps --force-recreate --wait bosbase
docker compose exec -T bosbase printenv PB_SUPERUSER_ONLY
curl -sS -o /dev/null -w '%{http_code}\n' "$BASE/api/collections/users/auth-methods"
```

开启后最后一项预期 403。超级管理员仍可登录，健康检查可用。普通用户注册、登录、旧令牌、匿名业务请求、普通 S3 密钥和内置公开对象访问被阻止。内部 S3 根凭据和管理员密钥仍有效，外部存储、缓存及入站 SMTP 要单独管理。改回 false 并重建恢复原规则。更多选项查 `docs/environment-variables.md`。
