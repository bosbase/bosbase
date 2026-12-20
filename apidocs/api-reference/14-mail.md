# Built-in Mail Service

The built-in mail service receives and sends e-mail for the domains registered by a superuser. Every route requires
authentication, and unless `MAIL_USER_ACCESS=true` only superusers can use them (regular users get `403`, the status route excepted) and acts on the mailboxes of the authenticated user: a message, address or delivery of another user
answers `404`. Superusers can add `all=true` to the list routes. The user guide (DNS records, ports, limits) is
[docs/mail-guide.md](../../docs/mail-guide.md); the instructions for AI agents are in [docs/ai-mail-guide.md](../../docs/ai-mail-guide.md). The routes have an MCP tool each (`mail_status`, `mail_domain`,
`mail_address`, `mail_messages`, `mail_send`).

## Status

`GET /api/mail/status`

```json
{ "enabled": true, "hostname": "mail.example.com", "smtp": "[::]:25", "receiving": true,
  "domains": ["example.com"], "maxMessage": 26214400, "sendPerHour": 100, "folders": ["inbox","sent","spam","trash"] }
```

`enabled` is `false` when the service is disabled (`MAIL_ENABLE=false`); the other routes then answer `400`.

## Domains

| Route | Description |
|---|---|
| `GET /api/mail/domains` | Domains served by the server (the private DKIM key is never returned). |
| `POST /api/mail/domains` | Superusers. `{"domain": "example.com"}`: generates the DKIM key and returns `{domain, dns}`. |
| `GET /api/mail/domains/{domain}/dns[?check=true]` | DNS records to publish: `{type, name, value, priority, purpose}`. With `check=true` each record also has a `status`: `ok`, `missing` or `mismatch`. |
| `PATCH /api/mail/domains/{domain}` | Superusers. `{"enabled": false}` stops receiving and sending for the domain. |
| `DELETE /api/mail/domains/{domain}` | Superusers. Deletes the domain and its addresses (the messages are kept). |

## Addresses

| Route | Description |
|---|---|
| `GET /api/mail/addresses` | Your addresses. |
| `POST /api/mail/addresses` | `{"address": "alice@example.com", "name": "Alice"}`. The domain must be enabled, the address must be free, a regular user can have 10 addresses. Superusers can add `owner` (and `ownerCollection`, default `users`). |
| `DELETE /api/mail/addresses/{id}` | Deletes an address (the messages are kept). |

## Messages

| Route | Description |
|---|---|
| `GET /api/mail/messages` | Query: `folder` (`inbox`, `sent`, `spam`, `trash`), `address`, `unread=true`, `starred=true`, `search`, `page`, `perPage` (max 200). Returns `{page, perPage, totalItems, items}` without the bodies. |
| `GET /api/mail/messages/{id}` | The message with `text`, `html`, `attachments` (`index`, `filename`, `contentType`, `size`) and the `spf`, `dkim`, `dmarc` results. Marks it read unless `markRead=false`. |
| `GET /api/mail/messages/{id}/raw` | The original message (`message/rfc822`, downloaded). |
| `GET /api/mail/messages/{id}/attachments/{index}` | The attachment, always as a download. |
| `PATCH /api/mail/messages/{id}` | `{"read": true, "starred": false, "folder": "trash"}`. |
| `DELETE /api/mail/messages/{id}` | Moves the message to `trash`; deletes it when it is already there or with `?permanent=true`. |

## Sending

`POST /api/mail/send`

```json
{ "from": "alice@example.com", "to": ["bob@example.org"], "cc": [], "bcc": [],
  "subject": "Hello", "text": "Body", "html": "<p>Body</p>", "inReplyTo": "<id@example.org>", "references": "",
  "attachments": [{ "filename": "a.txt", "contentType": "text/plain", "contentBase64": "SGk=" }] }
```

`from` must be one of your addresses (default: your first address). At most 50 recipients (to, cc and bcc together),
25MB, and the per-user hourly limit (`400` with a message when reached). Answer:

```json
{ "id": "<id of the message in Sent>", "messageId": "<...@example.com>", "from": "alice@example.com",
  "delivered": ["local@example.com"], "queued": ["bob@example.org"], "failed": [] }
```

`delivered` are the recipients hosted on this server, `queued` the remote ones, `failed` the ones that were refused
at once (eg. an unknown address on a served domain).

## Queue

`GET /api/mail/queue[?limit=50]` lists your outgoing deliveries: `recipient`, `status` (`queued`, `sending`, `sent`,
`failed`), `attempts`, `nextAttempt`, `lastError`, `sentAt`.

## Receiving

The SMTP server listens on `MAIL_SMTP_ADDR` (default `:25`, STARTTLS). It accepts mail only for the addresses of the
registered domains (`550` for unknown users and for any other domain, so it is not an open relay), checks SPF, DKIM and
DMARC, applies the DMARC policy of the sender domain (`p=reject` is refused with `550`, `p=quarantine` goes to the spam
folder) and stores one independent copy per recipient mailbox.
