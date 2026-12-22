# BosBase instant messaging examples

* `bosbase-im.js`: a dependency free client SDK (browser, Node 22+, Deno, Bun, React Native). Copy it into your app.
* `web/index.html`: a complete responsive chat app (conversation list, threads, groups, replies, reactions, edit and
  delete, ticks, typing, presence, announcements, offline banner) built on the SDK.
* `agent/agent.mjs`: an AI agent that chats with users through the MCP endpoint (replace `think()` with your model).

* `tests/media-chat.mjs`: a simulation of four AIs chatting with text, stickers, images, video, voice and files against a running server (`BASE=... node tests/media-chat.mjs`).
* `tests/requests.mjs`: chat requests (approval before a stranger can chat): settings, refused chats, accept / decline, events, MCP (`BASE=... node tests/requests.mjs`).

See [docs/im-builder-guide.md](../../docs/im-builder-guide.md).
