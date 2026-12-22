# Offline push notifications

When a user has **no connected client**, a new message (or an incoming call) is sent as a notification to the push
destinations the user registered, so a closed app or browser tab can show it. A connected client never gets a push:
the websocket has the message already.

Two kinds of destinations:

| Kind | What it is | Reaches |
|---|---|---|
| `webpush` | a [Web Push](https://www.rfc-editor.org/rfc/rfc8030) subscription (RFC 8030), the body encrypted for the browser (RFC 8291) and the server identified with VAPID (RFC 8292) | Chrome, Edge, Firefox, Safari 16+ (home screen web apps on iOS 16.4+), Android browsers and PWAs, with a closed tab |
| `webhook` | an HTTPS URL that receives the notification as JSON, or as plain text with a `Title` header | [ntfy](https://github.com/binwiederhier/ntfy) (so Android and iOS apps and UnifiedPush), Gotify, Bark, Slack style hooks, a bot, or **your own bridge to FCM and APNs** for a native app |

BosBase does not hold Firebase or Apple credentials: a native mobile app registers a webhook to the push bridge you
run (a few lines that call FCM or APNs), or uses ntfy / UnifiedPush. A web app or PWA needs nothing else.

## What is sent, to whom

* To the members of the conversation who are **not connected** on this node, who did **not mute** it, who did not block
  the sender (direct chats), and who can see the message. Never to the sender.
* **Coalesced:** at most one notification per conversation and device every 4 seconds (`tag` = the conversation, so
  the newest replaces the old one). The notification carries the latest message; the rest is in the app after `sync`.
* **Private by default where it matters:** an end to end encrypted conversation notifies with `New encrypted message`
  and no content; a device registered with `preview: false` (or a server with `IM_PUSH_PREVIEW=false`) gets
  `New message`; a media post says `Photo`, `Video`, `Voice message`, `File` or `Sticker`.
* **Calls:** an incoming call to an offline user is an urgent notification (`type: "call"`, `urgent: true`, Web Push
  `Urgency: high` with the ring time as TTL), shown until answered.
* **Channels:** an offline subscriber of a channel gets the posts (unless it muted the channel).

Payload (the JSON body of a webhook, the decrypted body of a Web Push):

```json
{ "type": "message", "title": "alice", "body": "hello bob", "conversation": "r1a2b3", "message": "m42", "seq": 12, "sender": "u1", "tag": "r1a2b3" }
{ "type": "call", "title": "Incoming video call", "body": "alice", "conversation": "r1a2b3", "call": "k9", "media": "video", "urgent": true, "tag": "call-k9" }
```

A group notification has the group name as `title` and `alice: text` as `body`. A `text` webhook gets `body` as the request
body and `title` in the `Title` header (percent encoded), and `Priority: 5` for a call: that is the ntfy and Gotify format.

## HTTP API

| Endpoint | |
|---|---|
| `GET /api/im/push/config` | `{enabled, vapidPublicKey, preview, kinds}`: the key the browser passes to `pushManager.subscribe({applicationServerKey})`. |
| `PUT /api/im/push/devices` | Registers (or updates, for the same endpoint) a destination: `{kind:"webhook", endpoint, format?:"json"\|"text", secret?, label?, preview?}` or `{kind:"webpush", endpoint, keys:{p256dh, auth}, label?, preview?}` (what `PushSubscription.toJSON()` gives). At most `IM_PUSH_DEVICES_PER_USER` (10). `secret` is sent as `Authorization: Bearer <secret>` and never returned. |
| `GET /api/im/push/devices` | Your destinations: `{id, kind, endpoint (shortened), format, label, preview, failures, lastOk}`. |
| `DELETE /api/im/push/devices/{id}` | Unregisters one. |
| `POST /api/im/push/test` | Sends a test notification to every destination and returns `{items:[{device, kind, ok, status, error}]}`. |

MCP: the tool `im_push` (`config`, `list`, `register`, `remove`, `test`). An agent registers a webhook to receive its
own notifications.

## Browser: a few lines

```js
// sw.js (examples/im/web/sw.js) shows the notification and opens the chat on a click
const registration = await navigator.serviceWorker.register("sw.js");
await im.enableWebPush(registration);      // asks the permission, subscribes, registers
await im.testPush();                       // [{ok: true, status: 201, ...}]
```

The page must be served over https (or localhost). Safari on iOS needs the site added to the home screen.
`examples/im/web/index.html` has the 🔔 button.

## Reliability and safety

* **Bounded:** a queue of 8192 jobs and 8 workers. A burst in a huge channel that does not fit is dropped (the
  messages are delivered by `sync` when the app opens); a failing push service never blocks the chat.
* **Gone and failing devices:** a destination that answers `404` or `410` is deleted at once; a network error or a `5xx` is retried
  once; after 10 failures in a row the device is deleted. A successful push resets the count.
* **No server side request forgery:** the server never connects to loopback, private, link-local, carrier grade NAT or
  multicast addresses, checked on the address that is really dialed (a name that points inside is refused), redirects are
  not followed, the answer is not read beyond 4 KB, and the timeout is 10 s. `IM_PUSH_ALLOW_PRIVATE=true` lifts this for a
  webhook on your own network (and for tests).
* **VAPID keys** are made on first use and stored in the database (`_im_push_config`), so the browsers' subscriptions
  survive a restart; set `IM_VAPID_PUBLIC_KEY` and `IM_VAPID_PRIVATE_KEY` to pin them. `IM_VAPID_SUBJECT` is the
  contact (`mailto:you@example.com` or an https URL) that the push services ask for.
* **Several nodes:** a user is "offline" when no websocket is connected **to the node that stored the message**. With
  several nodes a user connected to another node can get a push as well: put the nodes behind a sticky balancer or
  accept the duplicate (the `tag` makes the browser replace it).
* The notification text goes through the push service of the browser vendor (encrypted for Web Push, so it only sees
  the size) or to your webhook: use `preview: false` when the text must not leave the server.

## Settings

| Variable | Default | |
|---|---|---|
| `IM_PUSH` | `on` | `off` turns the offline push off. |
| `IM_PUSH_PREVIEW` | `true` | `false`: no notification shows the text of a message. |
| `IM_PUSH_DEVICES_PER_USER` | `10` | Destinations per user. |
| `IM_PUSH_ALLOW_PRIVATE` | `false` | Allow webhooks to private addresses (and plain http). |
| `IM_VAPID_SUBJECT` | | VAPID contact. |
| `IM_VAPID_PUBLIC_KEY`, `IM_VAPID_PRIVATE_KEY` | made on first use | Pin the VAPID key pair. |

## Tested

`examples/im/tests/push.mjs` starts a webhook and a Web Push endpoint, decrypts the Web Push body like a browser
(RFC 8291) and checks the VAPID header, then covers: registration and validation, json and text webhooks, secrets,
coalescing, the sender and the connected users getting nothing, no preview, mute, media words, groups, channels,
encrypted conversations, urgent calls, the test action, `410` cleaning, unreachable devices and MCP.
Run the server with `IM_PUSH_ALLOW_PRIVATE=true` for it.
