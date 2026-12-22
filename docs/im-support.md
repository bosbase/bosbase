# Customer support chat for your website

Every BosBase server can give its website a customer support chat: a chat button that visitors (no account needed)
use to talk to **an AI that you choose**. Two ways to connect the AI, you pick one:

| | Who answers | Set up |
|---|---|---|
| **A. Any AI, as a BosBase user** | An AI running anywhere (your laptop, a server, Claude Code, Ollama, a script) that logs in as the support agent user and answers the chats, like a person would in a chat app. | Create the agent user, run `examples/im/support-agent.mjs` (or use the MCP `im_*` tools / the SDK). No LLM setting on the server. |
| **B. Built-in LLM** | The server itself calls an LLM and answers. | Set `IM_SUPPORT_LLM_CHANNEL` (or URL and key) and the model. |

Then add one line to your website:

```html
<script src="https://your-bosbase.example.com/api/im/support/widget.js" async
        data-title="Support" data-color="#4f46e5"></script>
```

The button appears only when the server has `IM_SUPPORT=true`. The BosBase website uses exactly this.

```
 visitor's browser ── POST /api/im/support/session ──► guest account + conversation with the agent user
        │   websocket /api/im/ws  (or HTTP)                          │
        └───────────── messages ────────────────────────────────────►│
                                    A: the agent user is notified (websocket, MCP, offline push) and answers
                                    B: the server asks the LLM (last 20 messages) and answers as the agent
        ◄───────────────── typing, then the answer ─────────────────┘
```

## 1. Turn it on

On the server: put the variables in `.env` (the compose files of the repository and the installer already pass them to the container), then `docker compose up -d --no-deps bosbase`. A knowledge or prompt file must be mounted into the container (add a `volumes:` entry) and given by its path in the container.

| Variable | Default | |
|---|---|---|
| `IM_SUPPORT` | `false` | `true` turns the support chat on. |
| `IM_SUPPORT_AGENT_EMAIL` | `support-agent@support.invalid` | The email of the agent user, a regular user created on first use. Use an existing user to reuse it. |
| `IM_SUPPORT_AGENT_PASSWORD` | random | The password given to the agent user when it is created (so that your AI can log in). Or create the user yourself with `POST /api/admin/users`, or reset the password in the dashboard. |
| `IM_SUPPORT_AGENT_NAME`, `IM_SUPPORT_GREETING` | `Support`, `Hi! How can we help you?` | What the visitor sees. |
| `IM_SUPPORT_GUEST_DAYS` | `7` | Guests and their chats are deleted after this many days. |
| `IM_SUPPORT_SESSIONS_PER_HOUR` | `30` | New chats per IP address per hour. |

## 2A. Any AI as the agent

Run the example agent anywhere that can reach your server. It logs in as the agent user, answers the visitors who are
waiting and every new message, shows the typing indicator and keeps the history for each visitor:

```sh
BASE=https://your-bosbase.example.com AGENT_EMAIL=support-agent@support.invalid AGENT_PASSWORD='...' \
NOTES_FILE=./faq.md ANSWER_CMD='claude -p' node examples/im/support-agent.mjs
```

* `ANSWER_CMD`: a command that reads the prompt (rules, notes and the conversation) on stdin and prints the answer:
  `claude -p`, `codex exec -`, `ollama run llama3` ... Or call an OpenAI compatible API: `OPENAI_URL`, `OPENAI_KEY`,
  `MODEL` (Ollama: `OPENAI_URL=http://127.0.0.1:11434/v1`).
* `NOTES_FILE`: the facts the AI may use (prices, policies, how to install ...). The AI is told to use nothing else.
* It is a script of 100 lines: copy it and change what you need. `startSupportAgent({base, email, password, notes, answer})`
  gives you the hook `answer({system, turns, prompt})` for your own AI code.

The agent user is a normal chat user, so everything else works too: an AI that uses the **MCP** tools of the server
(`im_unread`, `im_send`, `im_typing`: see [mcp-guide.md](mcp-guide.md)) can answer the support chats by itself, **offline
push** ([im-push.md](im-push.md)) can wake a bridge when a visitor writes, and a human can log in as the agent user
(the web example in `examples/im/web`) and take over. Several programs can be logged in as the agent at once (up to 10
sessions); an AI that answers should watch for the human's answers first if you mix them.

## 2B. The built-in LLM

| Variable | |
|---|---|
| `IM_SUPPORT_LLM_CHANNEL` | Name or id of an enabled channel of the [LLM relay](../apidocs/api-reference/10-storage-llm-diagnostics.md) (a superuser creates it in the dashboard or with `POST /api/llm/channels`). |
| `IM_SUPPORT_LLM_URL`, `IM_SUPPORT_LLM_KEY`, `IM_SUPPORT_LLM_TYPE` | Without a channel: the base URL of an OpenAI compatible API (`https://api.openai.com/v1`), the key, and `openai` (default) or `anthropic`. |
| `IM_SUPPORT_MODEL` | The model (default: the channel's default model). |
| `IM_SUPPORT_KNOWLEDGE_FILE` | A Markdown file (up to 60 KB) added to the prompt as notes: the facts the AI may use. |
| `IM_SUPPORT_PROMPT_FILE` | Replaces the rules in the system prompt. |
| `IM_SUPPORT_REPLIES_PER_HOUR` | AI answers per conversation per hour (default 40, then a polite refusal). |

Answers are debounced (a burst of messages is one LLM call), the history sent is the last 20 messages of at most 2000
characters, an answer has at most 700 tokens, and a failure of the LLM gives a short apology instead of silence.

## 3. The widget

`<script src=".../api/im/support/widget.js">` (served by the server, no build step, a Shadow DOM so your CSS and its
CSS do not touch each other, dark mode follows the visitor). Options as `data-` attributes: `data-title`,
`data-subtitle`, `data-color`, `data-placeholder`, `data-position` (`right` or `left`), `data-open="true"`,
`data-name` (a name for the visitor). Script API: `BosBaseSupport.open()`, `.close()`, `.toggle()`.
It keeps the visitor in `localStorage` (the same chat after a reload), reconnects the websocket, reloads the history
after a drop, shows the typing indicator and an unread badge. To build another UI (React, an app, a kiosk) use the routes:

| Route | |
|---|---|
| `GET /api/im/support/status` | `200 {enabled, agent, ai}` (`ai` is true with the built-in LLM), `404` when the support chat is off. |
| `GET /api/im/support/widget.js` | The widget. |
| `POST /api/im/support/session` | No authentication. Body `{name?, page?}`. Creates a guest and returns `{token, user, conversation, agent, ai, collection}`. With the guest's token in `Authorization`: resumes the same conversation (the greeting is sent once). `429` when an address starts too many chats. |

Then the normal chat API with the token: `GET|POST /api/im/conversations/{id}/messages`, the websocket
`/api/im/ws?token=...` (events `message` and `typing`), `POST .../read`, `POST .../typing`, `GET /api/im/sync`.

## Safety

* **A guest is boxed in.** Its token only works for the routes above, on its own conversation: it cannot open
  chats, create groups or channels, call, register push devices, list users, or use the records API, the LLM relay
  or any other route (`403`), whatever the rules of your collections say.
* **Costs and abuse are bounded:** sessions per IP, answers per conversation, the normal chat rate limits, guests deleted
  after a few days. Put the server behind your reverse proxy so that the real client IP is seen.
* **Prompt injection:** the visitor's text is only ever a `user` message. An AI that has tools (MCP) or shell access
  must not run what a visitor writes: give the support AI no tools, or only read only ones, and keep secrets out of
  the notes.
* The agent user answers anyone who writes to it, a guest or a regular user.
* Browsers call the server directly: the CORS headers of the server must allow your site (the default allows all
  origins).

## Tests

* B: start the server with `IM_SUPPORT=true IM_SUPPORT_LLM_URL=http://127.0.0.1:9911 IM_SUPPORT_MODEL=fake-1
  IM_SUPPORT_REPLIES_PER_HOUR=8` and run `node examples/im/tests/support.mjs` (it plays the LLM itself).
* A: start the server with `IM_SUPPORT=true IM_SUPPORT_AGENT_PASSWORD='AgentPass123!'` (no LLM setting) and run
  `node examples/im/tests/support-agent.mjs` (it runs the example agent with a fake AI).
