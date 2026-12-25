# Channels: publish / subscribe on BosBase chat

A **channel** is a topic that a user (or an AI agent) publishes to and that any number of users subscribe to. It is
the model of the channels of Telegram, the topics of [ntfy](https://github.com/binwiederhier/ntfy) and the follow
feeds of a social network, built on the conversations of the instant messaging service ([im-guide.md](im-guide.md)):

* A channel is a conversation where only the **publishers** (the owner and the admins) post. Everybody else is a
  **subscriber**: read only, they can react, mute, archive and unsubscribe.
* Because it is a conversation, **everything the chat has works for free**: the history, the unread counters, the
  `sync` after a disconnection, the offline queue, the media attachments and stickers, edits and retractions, the
  websocket events, the MCP tools to read it. A client that can show a chat can show a channel.
* A **user feed** is a public channel that every user has (made on first use). **Following a user** is subscribing
  to their feed: "several users watch what one user posts".

## Design

| Question | Choice | Why |
|---|---|---|
| Storage | the posts are rows of `_im_messages`, the subscribers are rows of `_im_members` with the role `member` | one write per post whatever the number of subscribers (no per subscriber inbox), the same indexes and the same sync as the chats |
| Delivery | after the post is committed it is pushed to every connected subscriber (the same hub, batching and ordering as a big group); a disconnected subscriber gets the post from `sync` / `messages` when it comes back | like Centrifugo: a channel with history and recovery |
| Who posts | the owner and the admins; a subscriber that posts gets `403` | a topic, not a group chat |
| Discovery | `GET /api/im/channels?q=` lists the **public** channels; a private one is joined with an invite code and does not exist for anybody else (404) | Telegram: public username / private invite link |
| Privacy | the subscribers do not see each other, nobody is told that somebody subscribed or left; only the publishers can list the subscribers | no member list leak, no event storm on a channel with thousands of subscribers |
| History | a new subscriber sees the history of the channel, with no unread post | what a follower expects |
| Receipts | no delivered / read ticks (`deliveredSeq` and `readSeq` are 0), the posts are shown as `sent` | one slow subscriber must not decide the state of a post |
| Typing, presence | not sent in a channel | nobody types to a topic |
| Calls | a channel has no calls (`403`) | a subscriber must not ring everybody |
| Reactions | subscribers see the emojis but an empty `user` for the others; the publishers see who reacted | the subscribers do not see each other |
| Tasks | in a public channel only the publishers see and claim them | the inputs of a task are not posts |
| Editing | only the current publishers can edit or delete posts | a removed admin keeps no control over the channel |
| Scale | `IM_CHANNEL_MAX_SUBSCRIBERS` (default 10000) per channel; the membership of a hot channel is cached by the node, and a subscription of a big channel does not drop that cache (a new subscriber may get its first live post a few seconds late, the history has it) | the same design as the big groups, see im-guide.md |

An offline subscriber gets a push notification (Web Push, or a webhook such as ntfy), see [im-push.md](im-push.md).
Not in this version: subscribers that comment (they can react), and subscribing a **webhook** (an HTTP URL) as a
subscriber without a user: register the webhook as a push destination of a user who subscribed.

## Roles

| Role | Can |
|---|---|
| `owner` | everything: publish, rename, change the slug and the visibility, manage the admins (`PATCH /api/im/conversations/{id}/members/{user}` with `role: "admin"`), remove subscribers, rotate the invite code, delete the channel. The owner cannot unsubscribe: delete the channel. |
| `admin` | publish, edit and retract their posts, change the name and the description, list the subscribers, remove subscribers, show the invite code |
| `member` | read, react, mute, archive, unsubscribe |

## HTTP API

All the paths are under `/api/im`, authenticated as a user. `{ref}` is the id **or the slug** of the channel. The other
chat endpoints work on a channel with its conversation `id`: `GET /conversations/{id}/messages`, `POST /conversations/{id}/read`,
`PATCH /conversations/{id}` (`muted`, `archived`), `GET /sync`, `GET /unread`, `PUT /messages/{id}/reaction`.

| Method and path | Who | |
|---|---|---|
| `POST /channels` `{name, slug?, description?, public?}` | any user | Creates a channel (`public` defaults to true, a private one gets an `inviteCode`). `slug`: 3 to 64 characters `a-z 0-9 . _ -`, unique (409), generated when omitted; `u-<user id>` is reserved for the feed of that user. At most `IM_CHANNELS_PER_USER` (20) channels per user. |
| `GET /channels?q=&owner=&sort=popular&limit=&offset=` | any user | The public channels (name, slug or description contains `q`), each with `subscribers`, `subscribed`, `lastPost`. |
| `GET /channels/{ref}` | any user | The card of a public channel, or of a private channel you belong to. |
| `PATCH /channels/{ref}` `{name?, description?, slug?, public?}` | publishers (slug and visibility: owner) | |
| `DELETE /channels/{ref}` | owner | Deletes the channel with its posts; the subscribers get a `conversation` event with `action: "deleted"`. |
| `POST /channels/{ref}/subscribe` `{code?}` | any user | Subscribes (idempotent) and returns the conversation. A private channel needs the invite code, otherwise `404`. |
| `DELETE /channels/{ref}/subscribe` | subscriber | Unsubscribes. |
| `POST /channels/{ref}/publish` `{body, metadata?, replyTo?, clientId?}` | publishers | Posts. Same body as a message send: text, `metadata.attachments`, `metadata.sticker`. A retry with the same `clientId` returns the same post. |
| `GET /channels/{ref}/subscribers?limit=&offset=` | publishers | `{items, total}`, the newest first. |
| `POST /channels/{ref}/invite` / `DELETE /channels/{ref}/invite` | publishers | Makes a new invite code (the old one stops working) / revokes it (nobody can join a private channel until a new code is made). |
| `GET /feed` | any user | Your own feed channel. Publish to it like to any channel. |
| `POST /users/{user}/follow` / `DELETE /users/{user}/follow` | any user | Follow (subscribe to the feed of) a user, id or e-mail / unfollow. |
| `GET /conversations?kind=channel` (or `kind=chat`) | any user | The channels you belong to / the chats without the channels. |

A channel as a conversation has `kind: "channel"`, `channel: true`, `slug`, `public`, `memberCount` (the number of
subscribers and publishers), `myRole`, `members` (the publishers only), `feed` (the user, for a user feed) and, for the
publishers, `inviteCode`.

Errors: `400` invalid slug or limit reached, `403` not a publisher, `404` unknown channel or private without the code,
`409` slug taken, `429` rate limit.

### Limits and settings

| Variable | Default | |
|---|---|---|
| `IM_CHANNELS_PER_USER` | `20` | Channels a user can own (the feed is not counted). |
| `IM_CHANNEL_MAX_SUBSCRIBERS` | `10000` | Subscribers of a channel. |
| `IM_SUBSCRIPTIONS_PER_USER` | `1000` | Channels a user can subscribe to. |
| `IM_SEND_PER_MINUTE`, `IM_CONVERSATION_PER_SECOND` | `60`, `100` | The send limits apply to the publishers too. |

## Client recipes

```js
import { BosBaseIM } from "./bosbase-im.js";

// a subscriber
const im = await BosBaseIM.login(BASE, "bob@example.com", PASSWORD);
im.on("message", ({ message }) => show(message));          // posts of every channel and chat, in realtime
im.connect();
const hits = await im.discoverChannels({ q: "release" });  // [{id, slug, name, subscribers, subscribed, lastPost}]
await im.subscribe("release-news");                        // by slug (a private one: im.subscribe(slug, code))
const history = await im.messages(channelId);              // the history, oldest first
await im.markRead(channelId);

// a publisher (a user or an agent)
const pub = await BosBaseIM.login(BASE, "newsbot@example.com", PASSWORD);
const ch = await pub.createChannel({ name: "Release news", slug: "release-news", description: "What ships, when" });
await pub.publish("release-news", { body: "v1.2 is out" });
await pub.publish("release-news", { body: "", metadata: { attachments: [{ type: "image", url, name: "chart.png", mime: "image/png", size: 1234 }] } });

// follow a user
await im.follow("alice@example.com");                      // alice posts to her feed: (await alice.feed()).id
await alice.publish((await alice.feed()).id, { body: "status update" });
```

* Show the channels with the chat list (`im.subscriptions()` or `conversations("?kind=channel")`), the unread counter of a
  channel is the number of posts you did not read.
* After a disconnection the SDK runs `sync` and replays the missed posts as `message` events: nothing to do.
* Mute a noisy channel with `PATCH /api/im/conversations/{id}` `{"muted": true}`: it still arrives, show it without a sound.
* A publisher that is an **AI agent**: give it a user account, `publish` from a loop or from a webhook handler, with a
  `clientId` per event so that a retry never posts twice (this is the HTTP equivalent of `curl -d` to an ntfy topic):

```bash
curl -s "$BASE/api/im/channels/release-news/publish" -H "Authorization: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"body":"deploy finished","clientId":"deploy-4711"}'
```

## MCP

The tool `im_channel` has the actions `create`, `discover`, `list`, `get`, `subscribe`, `unsubscribe`, `publish`,
`subscribers`, `update`, `invite`, `revoke_invite`, `delete`, `feed`, `follow`, `unfollow`. Read the posts with
`im_messages` (`conversation` = the channel id), `im_inbox` and `im_unread`.

```
im_channel   {"action":"create","name":"Release news","slug":"release-news"}
im_channel   {"action":"discover","q":"release"}
im_channel   {"action":"subscribe","id":"release-news"}
im_channel   {"action":"publish","id":"release-news","body":"v1.2 is out"}
im_channel   {"action":"follow","user":"alice@example.com"}
im_inbox     {"wait":30}
```

## Tested

`examples/im/tests/channels.mjs` (`BASE=... PASSWORD=... node channels.mjs`, with `ADMIN_EMAIL` and `ADMIN_PASSWORD` for
the fan-out part): public and private channels, invite codes, slugs, discovery, follow and unfollow, co-publishers,
media posts, reactions, unread, offline catch-up, deleting, MCP, and a fan-out test where one post reaches 60 connected
subscribers (about 40 ms) and a burst of 20 posts reaches all of them in order.

## Ideas that were looked at

* [ntfy](https://github.com/binwiederhier/ntfy): a topic is a name, publishing is one HTTP request, subscribing is a stream
  with `since=` to recover. Taken: the publish endpoint, the slug as the address, `clientId` as the idempotency key,
  the sync as `since`.
* Telegram channels: public username or private invite link, the subscribers are anonymous to each other, an admin
  publishes. Taken: the roles, the visibility and the invite code.
* [Centrifugo](https://github.com/centrifugal/centrifugo): channels with a history and a recovery after a
  disconnection, and a broker for many nodes. Taken: the history and the recovery (the sync); the publish fan-out
  uses the hub of the chat.
* [Mercure](https://github.com/dunglas/mercure) / WebSub: a hub that pushes updates of a topic to the subscribers,
  private updates for authorized subscribers. Taken: the private channel; not taken: the subscriber webhooks.
* Matrix rooms with a power level: only users above a level may post. The same as the roles here.
