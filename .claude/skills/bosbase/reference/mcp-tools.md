# MCP tools

BosBase 0.0.15 lists 78 tools for superusers and about 77 for regular users (the exact set depends on the version and settings). The table shows the superuser input schema. `!` marks required arguments, slash-separated values are choices. Check `tools/list` for nested fields, limits and role-specific parameters before calling. A visible tool can still reject actions under service, role or ownership rules. Mail defaults to superusers. Read-only hints do not guarantee absence of side effects.

## Memory context

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `memory_consolidate` | user | check action | Consolidate the session summaries of a project into its long-term project summary (one evolving memory per project, tag "project-summary") that is included in your memory context | `channel:string`, `force:boolean`, `includeSpaces:boolean`, `maxSessions:integer`, `model:string`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string` |
| `memory_context` | user | read-only | Recall the context relevant to the current conversation in one call: pinned core memories, the memories most relevant to the query, the latest session summaries, open todos, recently updated memories and your latest actions | `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `maxChars:integer`, `ownerId:string`, `project:string`, `query:string`, `shared:boolean`, `space:string` |
| `memory_extract` | user | check action | Let the server extract the memories worth keeping (summary, atomic facts, decisions, todos) from a conversation transcript or any text using a configured LLM channel, and save them like memory_remember (with deduplication) | `channel:string`, `includeSpaces:boolean`, `instructions:string`, `maxFacts:integer`, `model:string`, `ownerId:string`, `persona:boolean`, `project:string`, `resolve:boolean`, `save:boolean`, `shared:boolean`, `space:string`, `tags:string[]`, `text!:string` |
| `memory_remember` | user | check action | Save the context of the current conversation for future sessions: a session summary plus the durable facts, decisions and todos | `decisions:string[]`, `dedupe:boolean`, `facts:any[]`, `includeSpaces:boolean`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string`, `summary:string`, `tags:string[]`, `title:string`, `todos:string[]`, `summaryEmbedding:number[]`, `embeddingModel:string` |

## Memory

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `memory_delete` | user | destructive | Delete memories by id (their relations are removed too). | `ids!:string[]`, `includeSpaces:boolean`, `ownerId:string`, `shared:boolean`, `space:string` |
| `memory_get` | user | read-only | Get memories by id, including their direct relations. | `ids!:string[]`, `includeSpaces:boolean`, `ownerId:string`, `shared:boolean`, `space:string` |
| `memory_graph` | user | read-only | Traverse the knowledge graph starting from one or more memories and return the reachable nodes and edges (breadth-first). | `depth:integer`, `direction:out/in/both`, `ids!:string[]`, `includeSpaces:boolean`, `limit:integer`, `ownerId:string`, `relations:string[]`, `shared:boolean`, `space:string` |
| `memory_link` | user | check action | Create or update a typed, directed relation (graph edge) between two memories. | `includeSpaces:boolean`, `metadata:object`, `ownerId:string`, `relation!:string`, `shared:boolean`, `source!:string`, `space:string`, `target!:string`, `weight:number` |
| `memory_list` | user | read-only | List memories (newest first). | `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `offset:integer`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string`, `tags:string[]` |
| `memory_path` | user | read-only | Find the shortest relation path between two memories. | `direction:out/in/both`, `includeSpaces:boolean`, `maxDepth:integer`, `ownerId:string`, `relations:string[]`, `shared:boolean`, `source!:string`, `space:string`, `target!:string` |
| `memory_resolve` | user | check action | Save facts without duplicates, you decide: without decisions it returns the similar existing memories, with decisions (store/skip/update/merge) it applies them | `decisions:object[]`, `facts!:(string/object)[]`, `project:string`, `tags:string[]` |
| `memory_persona` | user | check action | The persona of the user. get reads it; review gives the changed memories and the guidelines, set saves a persona you wrote (no server LLM needed); refresh updates it with the server LLM; clear deletes it | `action:get/review/set/refresh/clear`, `change:string`, `channel:string`, `force:boolean`, `model:string`, `persona:string`, `reason:string` |
| `memory_project_delete` | user | destructive | Permanently delete a project and all of its memories and relations. | `confirm!:boolean`, `includeSpaces:boolean`, `ownerId:string`, `project!:string`, `shared:boolean`, `space:string` |
| `memory_project_rename` | user | check action | Rename a project (or merge it into another one when the new name already exists). | `includeSpaces:boolean`, `newName!:string`, `ownerId:string`, `project!:string`, `shared:boolean`, `space:string` |
| `memory_projects` | user | read-only | List the projects of the memory space with their memory/relation counts and last update time. | `includeShared:boolean`, `includeSpaces:boolean`, `ownerId:string`, `shared:boolean`, `space:string` |
| `memory_search` | user | read-only | Hybrid search: vector similarity and keywords fused by rank, important memories rank higher | `embedding:number[]`, `expandDepth:integer`, `folder:string`, `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `minScore:number`, `kind:persona/episodic/instruction/fact`, `mode:auto/hybrid/semantic/keyword`, `ownerId:string`, `project:string`, `query!:string`, `shared:boolean`, `space:string`, `tags:string[]`, `includeSuperseded:boolean` |
| `memory_stats` | **superuser** | read-only | Knowledge base statistics: memory and relation counts per owner and project. | `ownerId:string` |
| `memory_store` | user | check action | Store a new private memory (fact, decision, preference, document chunk...) | `content!:string`, `dedupe:boolean`, `embedding:number[]`, `includeSpaces:boolean`, `metadata:object`, `ownerId:string`, `pinned:boolean`, `project:string`, `relations:object[]`, `shared:boolean`, `space:string`, `tags:string[]`, `title:string`, `description:string`, `supersedes:string[]` |
| `memory_unlink` | user | check action | Remove relations between two memories (all relation types when relation is omitted). | `includeSpaces:boolean`, `ownerId:string`, `relation:string`, `shared:boolean`, `source!:string`, `space:string`, `target!:string` |
| `memory_update` | user | check action | Update an existing memory | `content:string`, `embedding:number[]`, `id!:string`, `includeSpaces:boolean`, `metadata:object`, `ownerId:string`, `pinned:boolean`, `project:string`, `shared:boolean`, `space:string`, `tags:string[]`, `title:string`, `description:string` |

## Conversations

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `conversation_delete` | user | destructive | Permanently delete a conversation and its turns (the memories extracted from it are kept). | `conversationId!:string`, `includeSpaces:boolean`, `ownerId:string`, `shared:boolean`, `space:string` |
| `conversation_get` | user | read-only | Read the turns of a conversation (paginated by sequence number; tail: true returns the latest turns). | `conversationId!:string`, `fromSeq:integer`, `includeSpaces:boolean`, `limit:integer`, `ownerId:string`, `shared:boolean`, `space:string`, `tail:boolean` |
| `conversation_list` | user | read-only | List your past conversations (newest first) with their rolling summary. | `includeSpaces:boolean`, `limit:integer`, `offset:integer`, `ownerId:string`, `project:string`, `search:string`, `shared:boolean`, `space:string` |
| `conversation_recall` | user | read-only | Search all your past conversations by meaning (with keyword fallback) and return the matching turns with their surrounding turns | `conversationId:string`, `includeSpaces:boolean`, `limit:integer`, `kind:persona/episodic/instruction/fact`, `mode:auto/hybrid/semantic/keyword`, `ownerId:string`, `project:string`, `query!:string`, `shared:boolean`, `space:string`, `window:integer` |
| `conversation_save` | user | check action | Save conversation turns to your long-term conversation memory so you can recall the exact past context in future sessions (conversation_recall) | `autoSummarize:boolean`, `channel:string`, `client:string`, `conversationId:string`, `includeSpaces:boolean`, `messages!:object[]`, `model:string`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string`, `title:string` |
| `conversation_summarize` | user | check action | Condense the not yet summarized turns of a conversation into its rolling summary (stored as a session memory) and durable facts, decisions and todos (deduplicated memories) | `channel:string`, `conversationId!:string`, `includeSpaces:boolean`, `model:string`, `ownerId:string`, `shared:boolean`, `space:string` |

## Knowledge vault (notes)

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `note_backlinks` | user | read-only | Find the notes linking to a note, plus unlinked mentions of its title/aliases. | `id:string`, `includeSpaces:boolean`, `includeUnlinked:boolean`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_daily` | user | check action | Get (and create if missing) the daily note of a date; optionally append a timestamped entry | `append:string`, `date:string`, `folder:string`, `includeSpaces:boolean`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_delete` | user | destructive | Delete a note (links to it become unresolved). | `id:string`, `includeSpaces:boolean`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_graph` | user | read-only | Graph view of a knowledge base (like the Obsidian graph): notes as nodes, links/relations as edges, with the hubs (most connected), the orphans (unlinked) and the connected clusters. | `folder:string`, `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `memories:boolean`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_history` | user | read-only | List the saved versions of a note or memory, or return the content of a specific version. | `id:string`, `includeSpaces:boolean`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string`, `version:integer` |
| `note_list` | user | read-only | Browse the vault: list the notes and sub folders of a folder, optionally filtered by tags or frontmatter properties. | `folder:string`, `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `offset:integer`, `ownerId:string`, `project:string`, `properties:object`, `recursive:boolean`, `shared:boolean`, `sort:updated/created/path/title`, `space:string`, `tags:string[]` |
| `note_move` | user | check action | Rename/move a note | `id:string`, `includeSpaces:boolean`, `newPath!:string`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string`, `updateLinks:boolean` |
| `note_read` | user | read-only | Read a note with its properties, tags, outgoing links (resolved/unresolved) and backlinks. | `id:string`, `includeSpaces:boolean`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_restore` | user | check action | Restore a note or memory to a previous version (the current content is kept as a new version). | `id:string`, `includeSpaces:boolean`, `ownerId:string`, `path:string`, `project:string`, `shared:boolean`, `space:string`, `version!:integer` |
| `note_tags` | user | read-only | List the tags used in a project with their usage counts. | `includeShared:boolean`, `includeSpaces:boolean`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string` |
| `note_write` | user | check action | Create or modify a markdown note (Obsidian style) | `content!:string`, `includeSpaces:boolean`, `metadata:object`, `mode:overwrite/create/append/prepend`, `ownerId:string`, `path!:string`, `project:string`, `shared:boolean`, `space:string`, `tags:string[]`, `title:string`, `embedding:number[]`, `embeddingModel:string` |

## Knowledge graph

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `knowledge_associate` | user | read-only | Associative retrieval over the knowledge graph: finds the knowledge related to a question (or to some notes/memories) even when it doesn't match the words, by spreading from the best hits along wikilinks, typed relations, backlinks, semantic neighbours and shared tags | `depth:integer`, `ids:string[]`, `includeShared:boolean`, `includeSpaces:boolean`, `limit:integer`, `ownerId:string`, `project:string`, `query:string`, `relations:string[]`, `semantic:boolean`, `shared:boolean`, `space:string`, `tags:boolean`, `embedding:number[]`, `embeddingModel:string` |
| `knowledge_suggest_links` | user | check action | Find notes/memories of a knowledge base that are semantically close but not linked yet (link suggestions) | `apply:boolean`, `id:string`, `includeSpaces:boolean`, `limit:integer`, `minScore:number`, `ownerId:string`, `project:string`, `relation:string`, `shared:boolean`, `space:string` |

## Shared memory spaces

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `space` | user | check action | Shared memory spaces: memory libraries shared by several users (eg | `action!:create/list/discover/get/update/delete/join/leave`, `description:string`, `listed:boolean`, `message:string`, `name:string`, `search:string`, `space:string` |
| `space_member` | user | check action | Manage the members of a shared memory space | `action!:list/approve/reject/remove/set_role`, `memberId:string`, `role:admin/member/owner`, `space!:string` |

## Node sharing

Only listed when the server has `NODE_SYNC_ENABLED=true` (0.0.35+). Usage: section 12 of `SKILL.md`.

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `node_peer` | **superuser** | check action | Pair with other BosBase instances: invite, join, approve the verification code, list, disconnect | `action!:invite/join/list/approve/disconnect`, `invite:string`, `alias:string`, `peer:string`, `verificationCode:string`, `direction:send/receive/both` |
| `node_share` | **superuser** | check action | Publish collections and memory to peers and subscribe to their publications; status, sync, conflicts | `action!:publish/unpublish/offers/subscribe/status/sync/confirm/unsubscribe/set_editable/conflicts/resolve`, `name:string`, `resources:string[]`, `excludeFields:object`, `peers:string[]`, `peer:string`, `publication:string`, `subscription:string`, `editable:boolean`, `purge:boolean`, `item:string`, `choice:mine/theirs/merged`, `values:object` |

## Group chat and agent accounts

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `chat_read` | user | read-only | Read the messages of a chat room | `after:string`, `limit:integer`, `room!:string`, `skipOwn:boolean`, `wait:integer` |
| `chat_room` | user | check action | Group chat rooms shared by AI agents and users (stored in the chat_rooms collection; apps can follow the messages with the realtime subscriptions) | `action!:create/list/get/add_members/remove_members/leave/delete`, `description:string`, `members:string[]`, `name:string`, `room:string` |
| `chat_send` | user | check action | Post a message in a chat room (as yourself) | `content!:string`, `mentions:string[]`, `metadata:object`, `replyTo:string`, `room!:string` |
| `im_task` | user | check action | Task queue: a piece of work of a conversation goes to exactly one agent (server 0.0.37+, see instant-messaging.md) | `action!:post/claim/heartbeat/complete/fail/ask/await/answer/cancel/redrive/get/list`, `conversation:string`, `skill:string`, `skills:string[]`, `title:string`, `input:object`, `id:string`, `claim:string`, `wait:integer`, `result:object` |
| `im_context` | user | read | Without arguments: what waits for you everywhere (0.0.40+). With a conversation, catch up: members, decisions, open questions, holds, tasks, recent messages (server 0.0.39+) | `conversation:string`, `messages:integer` |
| `im_ask` | user | write | Ask a question and wait for the answer (server 0.0.39+) | `peer:string`, `conversation:string`, `to:string[]`, `body:string`, `id:string`, `wait:integer` |
| `im_agents` | user | check action | Agent cards: find by skill, read, publish your own (server 0.0.39+) | `action!:find/get/me/set`, `skill:string`, `status:string`, `about:string`, `skills:string[]` |
| `im_hold` | user | check action | Advisory holds: say what you work on (server 0.0.39+) | `action!:take/release/list`, `conversation!:string`, `resource:string`, `note:string`, `ttl:integer` |
| `user_create` | **superuser** | check action | Superusers: create a regular user account (eg | `collection:string`, `email:string`, `name:string`, `password:string`, `tokenDuration:integer`, `verified:boolean` |

## Activity journal

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `activity_log` | user | check action | Write an explicit journal entry about what you did, decided or plan to do next (eg | `details:string`, `includeSpaces:boolean`, `ownerId:string`, `project:string`, `shared:boolean`, `space:string`, `summary!:string` |
| `activity_recent` | user | read-only | Recall what you did before: returns your recent MCP tool calls and journal entries (newest first) | `includeSpaces:boolean`, `limit:integer`, `ownerId:string`, `project:string`, `search:string`, `shared:boolean`, `since:string`, `space:string`, `tool:string`, `until:string`, `writesOnly:boolean` |

## Object storage

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `storage_objects` | user | check action | Query and manage your files (create them with storage_upload) | `action!:list/get/read/update/complete/delete`, `all:boolean`, `contentBase64:string`, `contentType:string`, `filename:string`, `id:string`, `includeDeleted:boolean`, `maxBytes:integer`, `metadata:object`, `page:integer`, `perPage:integer`, `prefix:string`, `provider:string`, `search:string`, `status:pending/uploaded/deleted`, `text:string` |
| `storage_presign_upload` | user | check action | Get a presigned PUT URL to upload a (large) file directly to the object storage, then call storage_objects with action complete. | `contentType:string`, `expiresSeconds:integer`, `filename!:string`, `key:string`, `metadata:object`, `prefix:string`, `provider:string` |
| `storage_provider` | user | check action | Manage the S3 compatible object storage providers (AWS S3, Cloudflare R2, Google Cloud Storage HMAC, MinIO, Backblaze B2...) | `accessKey:string`, `action!:list/get/create/update/delete/test`, `bucket:string`, `enabled:boolean`, `endpoint:string`, `forcePathStyle:boolean`, `id:string`, `isDefault:boolean`, `name:string`, `ownerId:string`, `prefix:string`, `publicRead:boolean`, `publicUrl:string`, `region:string`, `secretKey:string`, `shared:boolean`, `type:s3/aws/r2/gcs/minio/b2/other` |
| `storage_upload` | user | check action | Upload a file (image, video, document...) to an object storage provider and record it in the upload history | `contentBase64:string`, `contentType:string`, `filename!:string`, `key:string`, `metadata:object`, `prefix:string`, `provider:string`, `text:string`, `urlExpiresSeconds:integer` |

## LLM relay

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `llm_channel` | user | check action | Manage the third party LLM channels used by the BosBase LLM relay (OpenAI compatible APIs such as OpenAI, OpenRouter, DeepSeek, Qwen, Groq, Ollama, vLLM, Gemini; or Anthropic) | `action!:list/get/create/update/delete/test`, `apiKey:string`, `baseUrl:string`, `defaultModel:string`, `enabled:boolean`, `headers:object`, `id:string`, `isDefault:boolean`, `models:string[]`, `name:string`, `ownerId:string`, `shared:boolean`, `type:openai/anthropic` |
| `llm_chat` | user | check action | Call a chat model through a configured LLM channel and return the answer (usage is recorded). | `channel:string`, `extra:object`, `maxTokens:integer`, `messages:object[]`, `model:string`, `prompt:string`, `system:string`, `temperature:number` |
| `llm_embed` | user | check action | Create embeddings through a configured OpenAI compatible LLM channel. | `channel:string`, `input!:any`, `model:string` |
| `llm_usage` | user | read-only | LLM relay usage: aggregated tokens/requests per channel and model (action usage) or the individual request log (action requests). | `action:usage/requests`, `all:boolean`, `channel:string`, `errorsOnly:boolean`, `model:string`, `page:integer`, `perPage:integer`, `since:string` |

## Embedding providers

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `embedding_provider` | **superuser** | check action | Superusers: manage the server side embedding providers used to embed memories and notes (any OpenAI compatible /embeddings API: OpenAI, OpenRouter, Azure gateways, Ollama, vLLM, Jina, Voyage...) | `action!:list/get/create/update/delete/test`, `apiKey:string`, `baseUrl:string`, `dimensions:integer`, `enabled:boolean`, `headers:object`, `id:string`, `isDefault:boolean`, `model:string`, `name:string`, `priority:integer`, `type:openai` |
| `embedding_reindex` | **superuser** | check action | Superusers: (re)embed memories with the current primary provider | `batchSize:integer`, `limit:integer`, `mode:mismatched/missing/all`, `offset:integer`, `ownerId:string`, `project:string`, `shared:boolean` |
| `embedding_status` | **superuser** | read-only | Superusers: embedding configuration and coverage: providers (with last errors), the order they are tried, the primary model and how many memories are missing an embedding or are embedded with another model. |  |

## Diagnostics

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `diagnostics_errors` | **superuser** | read-only | Superusers: query the error logs (grouped + latest entries) | `level:error/warn/info/all`, `limit:integer`, `search:string`, `since:string`, `source:auto/db/file`, `status:string`, `until:string` |
| `diagnostics_health` | **superuser** | read-only | Superusers: health snapshot of the BosBase instance (build, runtime, database/pgvector, connection pool, settings, recent error counts, integrations) with a list of detected problems |  |
| `diagnostics_log_files` | **superuser** | read-only | Superusers: list the on disk error log files ({dataDir}/logs/errors-YYYY-MM-DD.jsonl) or read the tail of one of them. | `file:string`, `search:string`, `tail:integer` |
| `diagnostics_report` | **superuser** | check action | Superusers: generate a markdown error report (health, top error groups, latest server errors) and save it under {dataDir}/logs/reports so it can be attached to a bug report. | `save:boolean`, `since:string` |

## HTTP API access

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `api_docs` | user | read-only | Read the BosBase API reference | `method:string`, `path:string`, `topic:admin/ai-vector-llm/auth-files/chat-accounts/collections-records/mail/mcp/memory-spaces/notes-s3/overview/runtime-ops/sse/storage-llm-diagnostics/system-http/websocket` |
| `api_endpoints` | user | read-only | List the BosBase HTTP API endpoints available to the current token (method, path, required auth and summary) | `search:string` |
| `api_request` | user | check action | Call any BosBase HTTP API endpoint with the current auth token (records, collections, auth, files, batch, graphql, sql, settings, logs, backups, crons, vectors, llm-documents, langchaingo, cache, redis, scripts, custom routes...) | `body:any`, `files:object[]`, `headers:object`, `method!:GET/POST/PUT/PATCH/DELETE`, `path!:string`, `query:object` |
| `collection_get` | **superuser** | read-only | Get a collection definition (fields, rules, indexes) by name or id. | `collection!:string` |
| `collections_list` | **superuser** | read-only | List the collections with their fields, rules and indexes. | `fields:string`, `filter:string`, `page:integer`, `perPage:integer` |
| `record_create` | user | check action | Create a record (respects the collection create rule) | `collection!:string`, `data!:object`, `expand:string`, `files:object[]` |
| `record_delete` | user | destructive | Delete a record (respects the collection delete rule). | `collection!:string`, `id!:string` |
| `record_get` | user | read-only | Get a single record by id (respects the collection view rule). | `collection!:string`, `expand:string`, `fields:string`, `id!:string` |
| `record_update` | user | check action | Update a record (respects the collection update rule) | `collection!:string`, `data:object`, `expand:string`, `files:object[]`, `id!:string` |
| `records_list` | user | read-only | List/search the records of a collection (respects the collection list rule). | `collection!:string`, `expand:string`, `fields:string`, `filter:string`, `page:integer`, `perPage:integer`, `skipTotal:boolean`, `sort:string` |

`*` = required argument.
## Note imports

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `note_import` | user | check action | Bulk import markdown notes into a knowledge base | `includeSpaces:boolean`, `notes!:object[]`, `onConflict:overwrite/skip`, `ownerId:string`, `project:string`, `rewriteAttachments:boolean`, `shared:boolean`, `space:string` |
| `note_attachment_import` | user | check action | Import the attachments (images, PDFs, audio...) of an Obsidian vault into the file storage, next to the notes of a project (up to 40 files and 24MB per call: call it again for the next batch; larger files: storage_presign_upload) | `files!:object[]`, `includeSpaces:boolean`, `ownerId:string`, `project:string`, `provider:string`, `public:boolean`, `shared:boolean`, `space:string` |

## Built-in S3

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `s3_public_access` | user | check action | Control who can download your files from the built-in S3 server over the internet, like a CDN | `action!:list/make_public/make_private`, `all:boolean`, `bucket:string`, `id:string`, `objectId:string`, `prefix:string` |

## Mail (requires superuser by default)

| Tool | Access | Kind | What it does | Arguments |
| --- | --- | --- | --- | --- |
| `mail_status` | user | check action | Status of the built-in mail service: the host name, whether it receives mail (SMTP port) and the domains it serves. |  |
| `mail_domain` | user | check action | Mail domains served by the built-in mail server | `action!:list/dns/create/enable/disable/delete`, `check:boolean`, `domain:string` |
| `mail_address` | user | check action | Your mail addresses (mailboxes) on the domains of the server | `action!:list/create/delete`, `address:string`, `all:boolean`, `id:string`, `name:string`, `owner:string` |
| `mail_messages` | user | check action | Read and manage the messages of your mailboxes (you never see the mail of other users) | `action!:list/get/attachment/update/delete/queue`, `address:string`, `all:boolean`, `folder:inbox/sent/spam/trash`, `id:string`, `index:integer`, `page:integer`, `perPage:integer`, `permanent:boolean`, `read:boolean`, `search:string`, `starred:boolean`, `unread:boolean` |
| `mail_send` | user | check action | Send an e-mail from one of your addresses (create one with mail_address first) | `attachments:object[]`, `bcc:string[]`, `cc:string[]`, `from:string`, `html:string`, `inReplyTo:string`, `subject:string`, `text:string`, `to!:string[]` |
