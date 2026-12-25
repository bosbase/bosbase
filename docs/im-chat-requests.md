# Chat requests: approval before a stranger can chat

A BosBase user can ask for approval before strangers start a chat with them. It works like the message requests of
Instagram and Signal, or a Matrix invite: a stranger sends a short request, the user accepts or declines it, and the
chat opens after the user accepts. Users who do not ask for approval can be chatted with directly, as before.

## The rules

- **Setting.** Each user has `chatApproval`: `true` asks strangers for a request, `false` lets anybody chat. A user
  who never chose follows the server default, `IM_CHAT_APPROVAL_DEFAULT` (off unless you set it to `true`). The choice
  of the user always wins over the server default.
- **Who needs no request.** People who already have a chat together, and people whose request was accepted (in either
  direction). The support chat of the website widget is exempt. Server admins (superusers) are not chat users.
- **What a request carries.** Only a short note (200 characters at most). The first message can be sent after the
  request is accepted. No e-mail address is ever shown to the other side.
- **Send by e-mail or id.** `user` is an e-mail address or a user id. An unknown e-mail gets the same answer as a real
  request (`pending`), so nobody can probe which addresses have an account.
- **Decline is silent.** The sender keeps seeing `pending` and can't repeat the request. The recipient can still
  accept it later from the declined list. Withdrawing a declined request removes it from the sender's list, but it
  is remembered: sending it again changes nothing and notifies nobody.
- **Both asked.** When two users send a request to each other, the second one accepts the first and the chat opens.
- **Blocks and limits.** A user who blocked you never receives your request (it looks like `pending`). A user can send
  30 new requests per day.
- **Groups.** Adding a user who asks for approval to a group needs an accepted request too.

Opening a chat, sending a message with `peer`, starting a call and adding to a group all answer `403` with the code
`approval_required` (websocket frames: `code: "approval_required"`) when a request is needed first.

## HTTP API (all routes need a user token or API key)

| Route | What it does |
|---|---|
| `GET /api/im/settings` | `{chatApproval, default}`; `default` is true while the server default applies. |
| `PUT /api/im/settings` | Body `{"chatApproval": true \| false \| null}`; `null` goes back to the server default. |
| `POST /api/im/chat-requests` | Body `{"user": "<id or e-mail>", "note": "..."}`. Answers `{status, request?, conversation?}`: `open` (no approval needed, the chat is ready), `pending`, or `accepted` (the other user had asked you first, the chat is ready). |
| `GET /api/im/chat-requests?direction=incoming\|outgoing&status=pending\|accepted\|declined` | Your requests: `{items: [{id, direction, user, name, note, status, created}]}`. |
| `POST /api/im/chat-requests/{id}/accept` | Accepts a request sent to you: `{status: "accepted", conversation}`. |
| `POST /api/im/chat-requests/{id}/decline` | Declines it. |
| `DELETE /api/im/chat-requests/{id}` | Withdraws a request you sent (`204`). |

Websocket events: `chat_request` (`request`, to the recipient, in realtime) and `chat_request_accepted` (`request`,
`conversation`, to the sender). A recipient who is not connected gets an offline push notification of type `request`
(see [im-push.md](im-push.md)).

## Client flow

```js
// Bob asks for approval
await bob.setChatApproval(true);

// Alice wants to chat with bob@example.com
const r = await alice.requestChat("bob@example.com", "Hi, Alice from the forum");
if (r.status === "open") openChat(r.conversation);  // bob doesn't need approval
else showWaiting();                                 // pending

// Bob's client
bob.on("chat_request", ({ request }) => showRequest(request));        // realtime
const { conversation } = await bob.acceptChatRequest(request.id);     // or declineChatRequest

// Alice's client
alice.on("chat_request_accepted", ({ conversation }) => openChat(conversation));
```

`examples/im/bosbase-im.js` has `chatSettings`, `setChatApproval`, `requestChat`, `chatRequests`, `acceptChatRequest`,
`declineChatRequest` and `cancelChatRequest`. The MCP tool `im_requests` offers the same actions to an AI agent.

## Settings

| Variable | Default | Description |
|---|---|---|
| `IM_CHAT_APPROVAL_DEFAULT` | `false` | `true`: users who never chose a setting ask strangers for a request. The choice of a user wins. |

## Test

`examples/im/tests/requests.mjs` (42 checks): the setting and the default, refused chats, realtime events, accept,
decline (invisible to the sender), withdraw, both-asked, unknown e-mail, blocks, limits, MCP.
