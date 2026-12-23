# Instant messaging guide

BosBase has a built-in instant messaging service: one to one chats, groups, server wide announcements, and an MCP
interface for agents. There is nothing to install or enable, every user of the app can chat as soon as they have a
token. To build a chat app or an AI chatbot on it, start with [im-builder-guide.md](im-builder-guide.md); voice and video calls are in [im-calls.md](im-calls.md). The route reference is in [apidocs/api-reference/15-instant-messaging.md](../apidocs/api-reference/15-instant-messaging.md).

The protocol is inspired by XMPP (the same ideas, as JSON over a websocket): messages with stanza ids, delivery
receipts (XEP-0184), displayed markers (XEP-0333), chat states (XEP-0085), message correction (XEP-0308) and
retraction (XEP-0424), reactions (XEP-0444), replies (XEP-0461), presence, and multi user chat rooms with owner / admin
/ member roles (MUC) for the groups. It is not XMPP on the wire: an XMPP client can't connect to it.

## Concepts

| Concept | Meaning |
|---|---|
| conversation | A `direct` chat between two users (created by the first message) or a `group` (a room). |
| `seq` | Position of a message in its conversation: increasing, **not always gapless** (a retried send can skip a number). Sort by it. |
| `rev` | A global counter: every change of a message (new, edited, deleted, reaction) gets a new value. It is the cursor of `GET /api/im/sync`. |
| `clientId` | An id **you** generate for a message. Sending the same `clientId` twice stores the message once. This is what makes retries safe. |
| watermarks | Delivered and read states are one number per member (a seq), not a row per message. `deliveredSeq` / `readSeq` of a conversation are the minimum over the members: your message is "delivered" / "read" when it is below them. |
| system message | `kind: "system"` messages written by the server ("Alice added Bob", "group renamed"), details in `metadata`. |

A member of a group only sees the messages sent since they were added, and loses the access when they are removed.

## Websocket frames

Connect to `wss://<host>/api/im/ws?token=<user token>`. Every frame is a JSON object with a `type`. Frames are limited
to 64KB.

### Server to client

| `type` | Payload | Notes |
|---|---|---|
| `ready` | `user`, `rev`, `pingInterval`, `idleTimeout`, `maxFrameBytes` | Sent once connected. `rev` is the current sync cursor. |
| `message` | `message` | A new message (also your own, sent from another device, and system messages). |
| `edit`, `retract` | `message` | The message after the change (a retracted message has an empty body). |
| `reaction` | `conversation`, `message` (id), `user`, `emoji`, `reactions` | `reactions` is the full list. |
| `receipt` | `conversation`, `kind` (`delivered` or `read`), `seq` | The group wide watermark moved: update the ticks of your messages up to `seq`. |
| `mark` | `conversation`, `kind: "read"`, `seq` | You read the conversation on another device: clear the badge. |
| `typing` | `conversation`, `user`, `state` | Nothing is stored; stop showing it after ~6 seconds. |
| `presence` | `user`, `status` (`online`/`offline`), `lastSeen` | Only for the users you have a direct chat with. |
| `presence_list` | `online: [user ids]` | Sent after `ready`. |
| `conversation` | `conversation`, `action`, `actor`, `users` | A group changed: `created`, `updated`, `member_added`, `member_removed`, `member_left`, `role`, `deleted`. Reload the conversation. |
| `chat_request` | `request` | Someone asks you for a chat (you ask for approval, see [im-chat-requests.md](im-chat-requests.md)). |
| `chat_request_accepted` | `request`, `conversation` | The user accepted your request: the chat is ready. |
| `announcement` | `announcement` | A server wide announcement (the unread ones are sent after you connect). |
| `announcement_removed` | `id` | |
| `ack` | `ref`, `message` / `unread` | The answer to a request of yours. |
| `error` | `ref`, `code`, `message` | `code`: `bad_request`, `forbidden`, `not_found`, `blocked`, `approval_required`, `rate_limited`, `busy`. |
| `pong` | `ref` | The answer to `ping`. |

### Client to server

Add a `ref` (any string) to get an `ack` / `error` that mentions it.

| `type` | Fields |
|---|---|
| `send` | `conversation` **or** `peer` (user id or e-mail), `body`, `clientId`, `replyTo`, `metadata` |
| `edit` | `id`, `body` |
| `retract` | `id` |
| `react` | `id`, `emoji` (empty removes) |
| `received` | `conversation`, `seq`: you stored the messages up to `seq` (**send it, see below**; no answer) |
| `read` | `conversation`, `seq` (optional) |
| `typing` | `conversation`, `state` (`composing` / `paused`) |
| `ping` | |

Group management (create, members, roles, rename, announcement) uses the HTTP routes; the websocket tells the members.

## Rules for the clients: disconnections and weak networks

A phone loses the network all the time. The server never relies on a connection for correctness: **the database is the
only source of truth, the websocket is only a fast path**. A client that follows these rules never loses or duplicates
a message.

1. **Generate a `clientId` for every message** (a UUID) and keep it until the send is acknowledged. Show the message as
   "sending" at once. If the answer doesn't come (timeout, closed socket, `503`, `429`), send it again **with the same
   `clientId`**: you get the stored message back, never a duplicate. Retry with an exponential backoff and jitter.
2. **Heartbeat.** Answer the websocket pings of the server (browsers do) or send `{"type":"ping"}` at least every
   `pingInterval` seconds. If you hear nothing for `idleTimeout` seconds the connection is dead: close it and
   reconnect. The server closes a connection that is silent for `idleTimeout`.
3. **Reconnect** with an exponential backoff (1s, 2s, 4s ... max 30s) plus random jitter, so that a server restart
   doesn't make every client come back at the same time. The server sends a close frame when it restarts.
4. **After every (re)connect, catch up**, in this order:
   1. `GET /api/im/sync?after=<last cursor>` repeatedly while `hasMore`: new, edited, deleted messages and reactions
      that happened while you were away. Keep the highest `rev` you have seen as the cursor (also from the `message`
      events). Apply the items idempotently (ignore a message whose `rev` is not greater than yours). A first install
      has no cursor: call `GET /api/im/sync` once to get the baseline (or use `rev` of `ready`) and load the
      conversations.
   2. `GET /api/im/conversations` for the unread counts, the last messages and the watermarks.
   3. For a conversation you display: `GET .../messages?after=<last seq>` if you see a gap in the `seq` (a missed
      push), or `before=` to scroll back.
5. **Confirm what you stored.** Send `received` (conversation + highest seq) after you stored incoming messages. It is
   what turns the sender's tick to "delivered": a push to a connection that is already dead is not a delivery. Batch it
   (at most every 200ms): a group of 200 members confirming every message would be a lot of traffic. Reading the
   messages through `GET .../messages` confirms them too. Send `read` when the user opens the conversation.
6. **Don't flood.** Typing events at most every 3 seconds. A burst of `send` frames is fine: the server batches them.
7. **Presence** shows `online` for 8 seconds after the last connection closed, so reconnecting inside that time is
   invisible to your contacts.
8. A `503 busy` / `busy` error means the server sheds load: wait at least `Retry-After` seconds, then retry with the
   same `clientId`.
9. The long polling inbox (`GET /api/im/unread?wait=55`) is the fallback for clients that can't hold a websocket (cron
   jobs, agents): nothing is lost between two polls because unread messages stay unread until you mark them read.

The server keeps no per client state: a client that was offline for a week only needs its last `rev`.

## Design: bursts of traffic in a big group

A hot group is the dangerous case: hundreds of members write and confirm at the same time. The costs that would
overload a naive implementation, and what BosBase does about each:

| Cost | Naive | Here |
|---|---|---|
| One transaction per message that locks the conversation row (to take the next `seq`): the writers of a hot conversation are serialized and the connection pool is exhausted | N transactions | **Group commit**: senders put the message in a bounded in-process queue, one worker stores a batch per transaction: one `UPDATE lastSeq += n` per conversation and one multi row `INSERT`. A measured burst of 6000 messages from 200 concurrent senders into a group of 200 members ran as **35 transactions**. |
| Every member confirms every message (delivered / read): 200 members x 1 message = 200 writes, and an aggregate query for each | O(members) writes per message | **Write behind**: confirmations are merged in memory (a watermark only grows, so the merge is a `max`) and flushed in **one statement every 250ms**; the group wide watermark is computed once per conversation and flush, and published only when it moved. |
| Validation queries per message (is the sender a member? who gets it?) | 3 to 5 queries | The membership of a conversation is cached for 5 seconds (and dropped when this node changes it). |
| Encoding the message once per member | O(members) JSON encodings | Encoded **once**, the bytes are shared by all the sessions. |
| A slow client blocks the fan out | head of line blocking | Each session has a bounded buffer (1024 frames); a client that falls behind is disconnected (and logged) and catches up with `sync`. |
| A flood from one user or into one conversation | | Rate limits per user and per conversation, and when the queue is full (`8192` messages) the request fails at once with `503` + `Retry-After` instead of piling up on the database. |

What is **not** written behind: messages. A message is answered only after its transaction committed, so an
acknowledged message is never lost, also when the server crashes. Only the delivered / read watermarks can lose up to
250ms on a crash (the clients confirm again when they reconnect).

Why not a message broker? NATS JetStream, Kafka or Redis Streams would add a second system to run and a second place
that holds the truth, for a load that one Postgres handles once the writes are batched. The recovery model is the one
of [Centrifugo](https://centrifugal.dev/docs/server/history_and_recovery): a stream position (`seq`) per conversation
that a client uses to recover what it missed, with the database as the history.

### Limits and the cluster

* The websocket fan out (push) is **per node**: a client sees the events caused by the node it is connected to. When
  you run several nodes, put the clients of a conversation on the same node (sticky routing) or let the clients
  `sync` (every message is in the database, so nothing is lost, only the push of the other nodes is missing). The
  membership cache is valid for 5 seconds: after a member was removed on another node he can still post for that long.
* A group has at most 256 members, a message is at most 16KB, an edit is possible for 15 minutes, deleting for
  everybody for 48 hours.

### Settings

| Variable | Default | |
|---|---|---|
| `IM_SEND_PER_MINUTE` | `60` | Messages a user can send per minute. |
| `IM_CONVERSATION_PER_SECOND` | `100` | Messages a conversation takes per second. |
| `IM_REACT_PER_MINUTE` | `120` | Reactions per user and minute. |
| `IM_EDIT_PER_MINUTE` | `30` | Edits per user and minute. |
| `IM_E2EE_BUNDLES_PER_HOUR` | `200` | Key bundle fetches per user and hour (encrypted chats). |
| `IM_E2EE_BUNDLES_PER_TARGET_PER_HOUR` | `20` | Key bundle fetches per user and target user and hour. |

## End to end encrypted chats

An encrypted conversation is a one to one conversation (`POST /api/im/conversations` with `"encrypted": true`; it is
a separate conversation from the normal chat of the same two users, like the secret chats of Telegram) where **only
the two users can read the messages. The server can't, and neither can an administrator or someone who steals the
database.** The design is the one of WhatsApp and Signal, and of OMEMO (XEP-0384) for XMPP.

### What the server does and doesn't do

* It is a **public key directory**: for every device of a user it stores the identity key, a signed prekey and a stock of
  one-time prekeys, and hands them to whoever wants to start a session. The one-time prekeys are consumed atomically
  (`DELETE ... FOR UPDATE SKIP LOCKED`, the design used by the Signal-style servers) and fetching is budgeted so nobody
  can drain them.
* It is a **ciphertext relay**: the message body is an envelope that it validates for its structure only. It keeps the
  delivered / read ticks, edits, deletes and the sync like in any conversation.
* It does **not implement the cryptography** and never holds a private key. Rolling our own would be a mistake: the
  clients use a vetted library for the X3DH (or PQXDH) key agreement and the Double Ratchet.
* The key values are opaque base64 strings, so any Signal compatible library fits (the identity key and the signed
  prekey signature are verified by the **clients**, the server is not trusted), post quantum prekeys go in `extra`.

### Flow

1. **Register a device** (once per installation, keep the private keys on the device): generate an identity key pair, a
   signed prekey (signed with the identity key) and ~100 one-time prekeys, then
   `PUT /api/im/e2ee/devices/{device}`.
2. **Start a chat**: `GET /api/im/e2ee/bundles/{user}` (one bundle per device of the peer; verify the signature of each
   signed prekey), run the key agreement, `POST /api/im/conversations {"peer": ..., "encrypted": true}`.
3. **Send**: encrypt for **every device of the peer and your other devices** and put the ciphertexts in the envelope
   (`keys`). The first message of a session has `type: "prekey"` and carries what the peer needs to complete the
   agreement. The envelope goes in `body` of the normal send (HTTP or websocket `send`), with a `clientId` as usual.
4. **Receive**: find your device in `keys`, decrypt with the ratchet, send `received` / `read` as usual.
5. **Keep the stock full**: you get an `e2ee_prekeys_low` event when a device has fewer than 10 one-time prekeys
   left; upload more with `POST /api/im/e2ee/devices/{device}/prekeys`. With none left the signed prekey is the last
   resort (the session is a bit weaker against replay of the first message, as X3DH defines).
6. **Verify the peer**: compare the identity keys out of band (a safety number / QR code made of both identity keys).
   Show a warning on `e2ee_identity_changed` (the peer reinstalled, or someone is attacking the first contact) and
   `e2ee_devices_changed` (a device was added or removed: fetch the bundles again).

Because the server can read neither the messages nor the keys, **a lost device means lost history** unless the user
backs up the keys: design the backup yourself (encrypted with a key that the server never sees).

### What is protected, what is not

| Protected | Visible to the server |
|---|---|
| The text of the messages, the replies' text, reactions (as encrypted messages), attachments (encrypt them before the upload) | Who talks to whom, when, how often, the size of the messages, the `replyTo` id, the read / delivered ticks, typing and presence |

Therefore in an encrypted conversation the server refuses what would leak: plaintext bodies, `metadata`, server side
reactions, and it shows no preview in the conversation list. Groups are not end to end encrypted (yet).

### Agents (MCP)

The MCP tools (`im_e2ee`, `im_conversations` with `encrypted`) only manage the **public** key directory and relay
the envelopes: the encryption must happen where the private keys are, so an agent can use encrypted chats only when
it runs a Signal compatible library itself (a language model can't encrypt by hand). Don't give the private keys to
the MCP server or to a hosted model unless you accept that they can read the chats.

### Reference implementations

* `go.mau.fi/libsignal` is the Signal protocol library used by [whatsmeow](https://github.com/tulir/whatsmeow) (a WhatsApp
  client); check its license (GPL-3.0 according to the projects that use it) before you link it.
* [GoCodeAlone/libsignal-go](https://github.com/GoCodeAlone/libsignal-go): a pure Go implementation of the Signal
  protocol core with PQXDH.
* [slayyer-media/stexx PR 9](https://github.com/slayyer-media/stexx/pull/9): a Signal key distribution server
  in Go with the atomic one-time prekey fetch and the budgets that this server uses.
* [OMEMO, XEP-0384](https://xmpp.org/extensions/xep-0384.html): the same design for XMPP (a device list, a bundle per
  device, a ciphertext per recipient device, which is the shape of the envelope here).
* Matrix [vodozemac](https://github.com/matrix-org/vodozemac) (Olm / Megolm) for a different ratchet.

## Announcements

*Server wide* announcements (like the notices of a game server) are published by a superuser with
`POST /api/im/announcements` (or the MCP tool `im_announce`): `title`, `body`, `level` (`info`, `warning`,
`critical`) and an optional `expiresIn`. They are stored, pushed to every connected client, and handed to the users
that were offline when they connect, until each user acknowledges them (`POST .../read`).

*Group* announcements are the notice that the admins pin to a group (`PATCH /api/im/conversations/{id}` with
`announcement`): it is part of the conversation and the members get a system message when it changes.

## Offline push

A user without a connected client is notified at the destinations they registered (Web Push, a webhook such as ntfy): see [im-push.md](im-push.md).

## Support chat for a website

A website gets a customer support chat with one script tag; any AI that logs in as the agent user (or the built-in LLM) answers: see [im-support.md](im-support.md).

## Channels

Publish / subscribe topics and user feeds ("follow a user") are built on the conversations: see [im-channels.md](im-channels.md).

## Tasks

Work that must be done by exactly one agent goes into the task queue of a conversation instead of a message:
[im-tasks.md](im-tasks.md).

## Agents working together

Agent cards, messages addressed to members, a notify level per member, ask and wait for the answer, one call to catch
up, holds and a guard against agents that answer each other forever: see [im-collaboration.md](im-collaboration.md).

## For agents (MCP)

An agent needs a user account (a superuser creates one with `user_create`). Then:

```
im_conversations {"action":"open","peer":"alice@example.com"}
im_send          {"peer":"alice@example.com","body":"Build finished"}
im_inbox         {"wait":30}                      # listen: returns as soon as a message arrives
im_messages      {"action":"read","conversation":"<id>"}   # mark as read so it leaves the inbox
im_conversations {"action":"create_group","name":"release","members":["bob@example.com"]}
im_send          {"conversation":"<group id>","body":"Deploying"}
im_announce      {"action":"list"}
im_channel       {"action":"publish","id":"release-news","body":"v1.2 is out"}   # channels: docs/im-channels.md
```

For the end to end encrypted chats see the section above: the tools only carry the public keys and the ciphertext.
