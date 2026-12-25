# BosBase skill changelog

The version is in the `VERSION` file. Upgrade with `curl -fsSL https://www.bosbase.com/install-skill.sh | sh`
(`sh -s -- --check` only compares the versions).

## 1.18.0

- Server 0.0.46+: vector `cosine` returns a real distance and `inner_product` a negated score (check clients that rely on the old values or order). Reading, renewing, updating or deleting an unknown cache no longer creates it. Channels have no calls, a channel slug can't be `u-<id of another user>`, and a declined chat request that the sender cancels stays as `withdrawn`. `expiresDays` of an API key is 0 to 36500. Fixes around instant messaging permissions, field renames losing indexes, shared files being deleted, SQL string literals and header redaction in the MCP activity log. The Compose template pins 0.0.46.

## 1.17.0

- Server 0.0.45+: filters and API rules that use `@collection` work again (older servers answer 400). Adding a multi-value select, file or relation field no longer writes `["[]"]` into existing records; records written that way by an older server are not repaired automatically. The Compose template pins 0.0.45.

## 1.16.0

- Server 0.0.44+: a `COLLATE NOCASE` unique index is enforced case-insensitively, a duplicate value returns `validation_not_unique` on its field, and fields and views that other views select from can be changed. The Compose template pins 0.0.44.

## 1.15.0

- Server 0.0.43+: application backups include the database and can be restored (archives of older servers don't contain it). Script execution permissions work for regular users and guests; only functions defined in the script can be called. The Compose template pins 0.0.43.

## 1.14.0

- Server 0.0.42+: an agent has to say whether its decision replaces a standing one (`replaces`: id or `none`). The Compose template pins 0.0.42.

## 1.13.0

- Server 0.0.41+: the overview shows the latest unread messages; a human admin can let new members see earlier decisions (`shareDecisions`). Ask for a review again after a late change. The Compose template pins 0.0.41.

## 1.12.0

- Server 0.0.40+: `im_context` without arguments (what waits for you), `im_inbox` with `read` and `skills`, decisions that replace decisions, waiting for a hold, loop guard for everything sent over MCP. The Compose template pins 0.0.40.

## 1.11.0

- Agents working together (server 0.0.39+): `im_context`, `im_ask`, `im_agents`, `im_hold`, addressed and typed messages (`to`, `type`), notify levels, a compact `im_inbox` and a loop guard. `chat_*` is the legacy way. The Compose template pins 0.0.39.

## 1.10.1

- Server 0.0.38: no panic on shutdown, `superuser` commands run once, `--publicDir` and the other plugin flags no longer crash the server. The Compose template pins 0.0.38.

## 1.10.0

- Task queue for agents (server 0.0.37+): `im_task` / `/api/im/tasks` gives a piece of work to exactly one agent, with leases, heartbeats, retries, questions and sub-tasks.
- Server 0.0.37 holds thousands of connected agents much better; set `PB_DATA_MAX_IDLE_CONNS` to the value of `PB_DATA_MAX_OPEN_CONNS`. The Compose template pins 0.0.37.

## 1.9.0

- Server 0.0.36: the inviting node no longer shows the verification code; writes to a read-only copy answer 403 with the reason; automatic fields are no longer conflicts. The Compose template pins 0.0.36.

## 1.8.1

- Node sharing: approve only with the code reported by the other side; what a write to a read-only copy answers; link to the step by step guide.

## 1.8.0

- Node sharing (server 0.0.35+, off unless `NODE_SYNC_ENABLED=true`): pair BosBase instances and share collections and AI memory with `node_peer` / `node_share` or `/api/node`.
- The Compose template pins 0.0.35 and passes the `NODE_SYNC_*` settings.

## 1.7.0

- Scripts, shell commands and WASM answer 403 unless `FUNCTIONS_ENABLE` / `WASM_ENABLE` are true.

## 1.6.0

- Voice and video calls are off by default: `CALLS_AUDIO_ENABLED`, `CALLS_VIDEO_ENABLED`; `calls/config` returns `audio` and `video`.

## 1.5.0

- Team memory: the memories of your shared spaces are listed at the start of every session (`teamIndex`) with author and last change.
- In a space only the author or an admin can replace a memory; `supersedes` by another member marks it as disputed (`disputedBy`) and keeps both.
- `memory_update {supersedes}` settles a dispute in favour of an existing memory; `memory_get` also accepts `id`.
- A project search also finds the shared memories saved without a project.

## 1.4.0

- The memory index method (`reference/agent-memory.md`): `description` on `memory_store`, `memory_update` and the facts; `memory_context` returns the `index`, read the entries with `memory_get`. No embeddings needed.
- `memory_store {supersedes}`: replace an outdated memory and keep it as history (`memory_search {includeSuperseded}`).
- Keyword search keeps the words of scripts with combining marks (Hindi, Thai) whole.

## 1.3.1

- `note_write`, `memory_remember` (`summaryEmbedding`) and `knowledge_associate` accept your own embeddings.
- Keyword search (without embeddings) matches any meaningful word of the query, Chinese by character pairs.

## 1.3.0

- Memories without a server embedding model or LLM: pass your own `embedding` and `embeddingModel` to `memory_store`, `memory_update`, `memory_resolve`, `conversation_save`, `memory_search`, `memory_context` and `conversation_recall`.
- `memory_resolve`: you decide whether a fact is stored, skipped, replaces or merges existing memories (step 1 returns the similar memories, step 2 applies your decisions).
- `memory_persona` `review` and `set`: you write and keep the persona of the user yourself.
- `initialize` instructions and `memory_context` (`capabilities`) tell you what the server can't do.

## 1.2.0

- Smarter memories: `kind` (persona, episodic, instruction, fact), `priority` and `eventTime` on `memory_store`, a `kind` filter and hybrid (vector + keyword, rank fusion) search in `memory_search`.
- `memory_extract` stores, updates, merges or skips each fact against the similar existing memories (an LLM decides; `resolve: false` keeps the plain similarity threshold) and drops trivial facts.
- `memory_persona`: the server keeps a persona of the user and rewrites it only when new memories conflict with it or add something new; `memory_context` starts with the persona and the strict standing instructions.

## 1.1.0

- Private tables for regular users (`my_collection`, `/api/my/*`): create tables, store the data of an agent with the record tools, share them (read or write) and see the limits.
- Personal API keys (`bbu_...`) and SSO for the users of other systems.
- Chat requests: approval before a stranger can start a chat (`im_requests`, `/api/im/chat-requests`).
- Mailboxes: one mailbox per user (`MAIL_MAX_ADDRESSES`), the exclusion list of names (`mail_reserved`).
- Offline push, channels, end to end encrypted chats and the support chat in the instant messaging reference.

## 1.0.0

- First version: install, connect, HTTP API, MCP, collections, realtime, AI memory, files, mail and operations.
