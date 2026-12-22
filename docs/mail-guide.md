# Built-in mail service

BosBase ships its own mail server, so a deployment can **receive and send e-mail without any third party**
(no Mailgun, SendGrid, Gmail...). Every BosBase user has private mailboxes that are managed with the HTTP API and
the MCP tools, which means that an AI agent can read and write mail on behalf of a user.

- Receives mail from the internet on an SMTP server (port 25, STARTTLS, SPF, DKIM and DMARC checks).
- Sends mail directly to the mail server of the recipient (MX lookup, DKIM signature, TLS when offered, retries for up to
  3 days, a bounce message in the mailbox of the sender when it fails for good).
- **Multi-user and isolated:** every address belongs to one BosBase user, and every query is filtered by the owner.
  A user can never list, read, change, delete or send as the mailbox of another user (the API answers `404`). Only
  superusers can pass `all=true` to inspect every mailbox.
- The system e-mails of BosBase (verification, password reset, OTP...) are sent by the built-in service by default.
  The **third party SMTP settings are kept**: when *Settings > Mail > Use SMTP mail server* is enabled, they win.

> What it is not: there is no IMAP/POP3 server, no SMTP submission port (587) and no web mail screen yet. Mail is
> read and sent through `/api/mail` and the MCP tools, so ordinary mail clients (Outlook, Thunderbird, Apple Mail)
> cannot connect. Use the third party SMTP settings if you need that.

## 1. What you need (the part BosBase cannot do for you)

The full step-by-step DNS procedure (records, reverse DNS, checks, troubleshooting) is in the
[mail DNS setup guide](mail-dns-setup.md).

1. **A server with port 25 open in both directions.** Many cloud providers block port 25 by default (outbound, and
   sometimes inbound); ask the provider to unblock it. Without it you can still send mail through the queue, but
   nothing will be delivered and nothing can be received.
2. **A host name for the mail server**, eg. `mail.example.com`, with an `A` record pointing to the server. It must be
   **DNS only** (grey cloud when you use Cloudflare): a CDN proxy does not forward SMTP.
3. **DNS records for every mail domain** (BosBase generates the values for you, see below).
4. **A reverse DNS (PTR) record** of the server IP pointing to the host name. It is set at the hosting provider, and
   many receivers (Gmail, Outlook...) reject mail without it.
5. A new IP address has no reputation: the first messages to the big providers may land in the spam folder.

## 2. Start it

The service is enabled by default. In Docker publish port 25 (`ports: ["25:25"]`) and set:

```yaml
environment:
  MAIL_HOSTNAME: mail.example.com     # announced in EHLO, the MX host name
  MAIL_PUBLIC_IP: 203.0.113.10        # only used to show the A and PTR records to create
```

| Variable | Flag | Default | Description |
|---|---|---|---|
| `MAIL_ENABLE` | `--mail-disable` | `true` | `false` disables the service (the system e-mails then use the SMTP settings or sendmail). |
| `MAIL_USER_ACCESS` | `--mail-users` | `false` | Opens the mail API and MCP tools to the regular users. **By default only superusers can use them** (regular users get `403`, except on `GET /api/mail/status`, which reports `userAccess`). |
| `MAIL_SMTP_ADDR` | `--mail-smtp` | `:25` | Listen address of the inbound SMTP server. `off` keeps the sending but receives nothing. If the port cannot be bound the service still starts and logs a warning. |
| `MAIL_HOSTNAME` | `--mail-hostname` | machine host name | Name announced to the other servers; use the MX host name. |
| `MAIL_PUBLIC_IP` | `--mail-public-ip` | empty | Public IP, shown in the DNS records to create. |
| `MAIL_CERT`, `MAIL_KEY` | `--mail-cert`, `--mail-key` | self-signed | TLS certificate of the SMTP server (STARTTLS). Other servers accept a self-signed certificate, use a real one if you can. |
| `MAIL_DIR` | `--mail-dir` | `<data dir>/mail` | Directory of the raw messages (`.eml` files). Keep it on the persistent volume. |
| `MAIL_SEND_PER_HOUR` | `--mail-send-per-hour` | `100` | Messages a user can send per hour (negative: unlimited). |
| `MAIL_MAX_ADDRESSES` | | `10` | Addresses a regular user can create. `1` gives every user one mailbox (`name@your-domain`); negative: unlimited. Superusers have no limit. |

Limits: 50 recipients per message, 25MB per message, 10 addresses per regular user by default, set `MAIL_MAX_ADDRESSES` to change it (superusers: unlimited). An address is unique on the server (case-insensitive: `Bob@` and `bob@` are the same address, a taken name is refused), and the names on the exclusion list (see below) are reserved: only a superuser can create them.
In a cluster enable the SMTP server on one node only (set `MAIL_SMTP_ADDR=off` on the others): the queue is safe to
run on every node, the raw messages must be on a shared volume.

## 3. Add a domain (superuser)

```bash
curl -X POST https://your-host/api/mail/domains \
  -H "Authorization: $SUPERUSER_TOKEN" -H "Content-Type: application/json" \
  -d '{"domain": "example.com"}'
```

The answer contains the DNS records to publish (also available with `GET /api/mail/domains/example.com/dns`, and
`?check=true` compares them with what is published):

| Type | Name | Value |
|---|---|---|
| `MX` | `example.com` | `mail.example.com` (priority 10) |
| `A` | `mail.example.com` | your server IP |
| `TXT` | `example.com` | `v=spf1 mx ~all` |
| `TXT` | `default._domainkey.example.com` | `v=DKIM1; k=rsa; p=...` (generated key, the private key never leaves the server) |
| `TXT` | `_dmarc.example.com` | `v=DMARC1; p=none; rua=mailto:postmaster@example.com` |
| `PTR` | server IP | `mail.example.com` (at the hosting provider) |

Tighten the DMARC policy (`p=quarantine`, then `p=reject`) once everything works. The superuser can also `enable`,
`disable` (no more mail in or out) or `delete` a domain.

## 4. Mailboxes of the users

By default only superusers configure and use the mail service, through the HTTP API and the MCP tools: they register the
domains and can create an address for any user with `"owner": "<userId>"`. Set `MAIL_USER_ACCESS=true` to let every
regular user manage their own private mailboxes as described below (a superuser can still use `all=true`).

Every user creates their own addresses on the domains above:

```bash
curl -X POST https://your-host/api/mail/addresses -H "Authorization: $TOKEN" -H "Content-Type: application/json" \
  -d '{"address": "alice@example.com", "name": "Alice"}'
```

Superusers can create an address for another user with `"owner": "<userId>"`. Deleting a BosBase user deletes their
addresses and messages.

| Route | Description |
|---|---|
| `GET /api/mail/status` | Service status, host name, served domains. |
| `GET/POST /api/mail/domains`, `GET /api/mail/domains/{domain}/dns`, `PATCH/DELETE /api/mail/domains/{domain}` | Domains (create, update and delete: superusers). |
| `GET/POST /api/mail/addresses`, `DELETE /api/mail/addresses/{id}` | Your addresses. |
| `GET /api/mail/messages?folder=inbox&unread=true&starred=true&address=&search=&page=&perPage=` | Your messages (folders `inbox`, `sent`, `spam`, `trash`). |
| `GET /api/mail/messages/{id}` | A message with its text, HTML, attachments list and the SPF/DKIM/DMARC results (marks it read, `?markRead=false` to keep it unread). |
| `GET /api/mail/messages/{id}/raw` | The original `.eml`. |
| `GET /api/mail/messages/{id}/attachments/{index}` | An attachment (always sent as a download). |
| `PATCH /api/mail/messages/{id}` | `{"read": true, "starred": true, "folder": "inbox"}`. |
| `DELETE /api/mail/messages/{id}` | Moves to the trash; a message already in the trash (or `?permanent=true`) is deleted. |
| `POST /api/mail/send` | Sends a message. |
| `GET /api/mail/queue` | State of your outgoing deliveries (`queued`, `sending`, `sent`, `failed`). |

Send:

```json
{
  "from": "alice@example.com",
  "to": ["bob@example.org"], "cc": [], "bcc": [],
  "subject": "Hello",
  "text": "Plain text body",
  "html": "<p>Optional HTML body</p>",
  "inReplyTo": "<id@example.org>",
  "attachments": [{"filename": "report.pdf", "contentType": "application/pdf", "contentBase64": "..."}]
}
```

The message is stored in your Sent folder. Recipients hosted on the same server receive it at once in their own
mailbox; the others are queued and delivered with retries (after 1 minute, then longer, up to 15 attempts or 3 days).
When a delivery fails for good, a message explaining why appears in the inbox of the sender.

Incoming mail is checked before it is stored: unknown addresses and relaying are refused during the SMTP
conversation, a message that fails the DMARC policy of its domain is rejected (`p=reject`) or filed in **spam**
(`p=quarantine`), and the results are stored in the `spf`, `dkim` and `dmarc` fields of each message.

### Exclusion list: names regular users can't take

So nobody can pose as the operator (`admin@`, `support@`, `postmaster@`, anything with the brand name), the table
`_mail_reserved` lists the names a regular user can't take; a superuser can always create them. A first list
(admin, administrator, support, help, info, security, billing, noreply, postmaster, abuse, ceo, legal, `*bosbase*` ...)
is added when the server starts for the first time; edit it freely.

An entry is a name (exact), `word*` (starts with), `*word` (ends with) or `*word*` (contains). Names are compared
without dots, underscores, hyphens, `+tag` and trailing digits, so `adm.in`, `Admin_2` and `admin+x` are all `admin`.

| Route | |
|---|---|
| `GET /api/mail/reserved` | The list (every mail user). |
| `GET /api/mail/reserved/check?address=` | `{reserved}`: whether a regular user could not take it. |
| `POST /api/mail/reserved` | Superusers: `{"pattern": "ceo*", "note": "..."}`. |
| `DELETE /api/mail/reserved/{id}` | Superusers. |

MCP: `mail_reserved` (`list`, `check`, `add`, `remove`). Test: `examples/mail/tests/mailboxes.mjs` (43 checks: the limit,
parallel requests, unique names, the exclusion list, an AI creating a mailbox and sending mail).

## 5. Using it from an AI agent (MCP)

The [guide for AI agents](ai-mail-guide.md) explains the rules, the recipes and the errors an agent must know.

| Tool | Actions |
|---|---|
| `mail_status` | Host name, receiving or not, served domains. |
| `mail_domain` | `list`, `dns` (`check: true` verifies the DNS), `create`, `enable`, `disable`, `delete` (the last four: superusers). |
| `mail_address` | `list`, `create` (`address`, `name`), `delete` (`id`). |
| `mail_messages` | `list` (`folder`, `address`, `unread`, `starred`, `search`, `page`, `perPage`), `get`, `attachment` (`id` + `index`, base64), `update` (`read`, `starred`, `folder`), `delete`, `queue`. |
| `mail_send` | `from`, `to`, `cc`, `bcc`, `subject`, `text`, `html`, `inReplyTo`, `attachments`. |

Typical agent flow: `mail_address` `list` (pick the address, create one if needed) → `mail_messages` `list` with
`unread: true` → `get` a message, answer with `mail_send` (`inReplyTo` = the `messageId` of the message) → `update`
`read: true` or move it to `trash`. The tools use the token of the user, so an agent can only touch the mailboxes of
the user it acts for.

## 6. Troubleshooting

- `GET /api/mail/domains/example.com/dns?check=true` shows which records are `missing` or `mismatch`.
- Mail is not received: check that port 25 is reachable from the internet (`telnet mail.example.com 25`), that the MX
  record points to a host with an `A` record that is not proxied, and `GET /api/mail/status` (`receiving`).
- Mail is not delivered: `GET /api/mail/queue` shows `lastError` of every delivery (`connection refused` or timeouts
  usually mean the provider blocks outbound port 25).
- Mail lands in the spam folder of the recipient: check SPF, DKIM and DMARC with `check=true`, the reverse DNS, and
  warm the IP up by sending a few messages a day at first.
- System e-mails (password reset...) need the **sender address** of *Settings > Mail* to be on a domain registered
  here, otherwise they are sent without a DKIM signature and are likely to be filtered.
