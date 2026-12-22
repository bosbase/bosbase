# Support chat with an AI agent for a website

Put a chat button on any website: a visitor (no account) talks to a support agent whose answers are written by an
LLM, through the instant messaging service of a BosBase server. The BosBase website uses it
(`offical_web/src/components/support/chat.tsx`).

```
 visitor's browser ── POST /api/im/support/session ──► guest account + conversation with the agent
        │   websocket /api/im/ws  (or HTTP)                       │
        └───────── messages ─────────────────────────────────────►│ debounce 1.2 s, last 20 messages
                                                                  ▼
                              the LLM (an LLM relay channel, or any OpenAI / Anthropic compatible URL)
        ◄──────────── typing, then the answer, sent as the agent ──┘
```

## Turn it on

It is off by default. Set on the server, then recreate the container:

| Variable | Default | |
|---|---|---|
| `IM_SUPPORT` | `false` | `true` turns the support chat on. |
| `IM_SUPPORT_LLM_CHANNEL` | | Name or id of an enabled channel of the [LLM relay](../apidocs/api-reference/10-storage-llm-diagnostics.md) (a superuser creates it in the dashboard or with `POST /api/llm/channels`). |
| `IM_SUPPORT_LLM_URL`, `IM_SUPPORT_LLM_KEY`, `IM_SUPPORT_LLM_TYPE` | | Without a channel: the base URL of an OpenAI compatible API (`https://api.openai.com/v1`), the key, and `openai` (default) or `anthropic`. |
| `IM_SUPPORT_MODEL` | channel default | The model. |
| `IM_SUPPORT_KNOWLEDGE_FILE` | | A Markdown file (up to 60 KB) added to the prompt as notes: the product facts the agent may use. |
| `IM_SUPPORT_PROMPT_FILE` | built in | Replaces the system prompt (the rules for the agent). |
| `IM_SUPPORT_AGENT_NAME`, `IM_SUPPORT_AGENT_EMAIL`, `IM_SUPPORT_GREETING` | `BosBase Support`, `support-agent@support.invalid` | The agent is a regular user created on first use. |
| `IM_SUPPORT_GUEST_DAYS` | `7` | Guests (and their chats) are deleted after this many days. |
| `IM_SUPPORT_REPLIES_PER_HOUR` | `40` | AI answers per conversation per hour (then a polite refusal). |
| `IM_SUPPORT_SESSIONS_PER_HOUR` | `30` | New chats per IP address per hour. |

## Routes

| Route | |
|---|---|
| `GET /api/im/support/status` | `200 {enabled, agent}`, `404` when the support chat is off: the website shows the button only on `200`. |
| `POST /api/im/support/session` | No authentication: creates a guest and returns `{token, user, conversation, agent, collection}`. With the guest's token in `Authorization`: resumes the same conversation (the greeting is sent once). `429` when an address starts too many chats. |

Then use the normal chat API with the token: `GET|POST /api/im/conversations/{id}/messages`, the websocket
`/api/im/ws?token=...` (events `message` and `typing`), `POST .../read`, `POST .../typing`, `GET /api/im/sync`.

## Safety

* **A guest is boxed in.** Its token only works for the routes above, on its own conversation: it cannot open
  chats, create groups or channels, call, register push devices, list users, or use the records API, the LLM relay
  or any other route (`403`), whatever the rules of your collections say.
* **Costs are bounded:** answers are debounced (a burst of messages is one LLM call), limited per conversation and
  per hour, the history sent is the last 20 messages of at most 2000 characters, the answer is at most 700 tokens.
  Chats are also rate limited by the normal chat limits.
* **Prompt injection:** the visitor's text is only ever a `user` message; the agent has no tools and no access to
  accounts or data, so the worst a visitor can do is to read the notes you put in the prompt. Do not put secrets in
  the knowledge file.
* The agent answers anyone who writes to it, a guest or a regular user. Its answers are idempotent (one per visitor
  message), and a failure of the LLM gives a short apology instead of silence.
* Browsers call the server directly, so the CORS headers of the server must allow your site (the default allows all
  origins).

## Add it to your own site

Copy `offical_web/src/components/support/chat.tsx` (React) and set `NEXT_PUBLIC_SUPPORT_URL` to your server. It
resumes the visitor from `localStorage`, reconnects the websocket, falls back to the history after a drop, and shows
a typing indicator. The same routes work for any UI (see [im-builder-guide.md](im-builder-guide.md)).

Test: start the server with `IM_SUPPORT=true`, `IM_SUPPORT_LLM_URL=http://127.0.0.1:9911`, `IM_SUPPORT_MODEL=fake-1`,
`IM_SUPPORT_REPLIES_PER_HOUR=8` and run `node examples/im/tests/support.mjs` (it plays the LLM itself).
