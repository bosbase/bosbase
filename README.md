# Bosbase

**Bosbase** is a permanently open-source and free backend platform designed as a modern alternative to PocketBase and Supabase. It delivers a full-featured backend solution while embracing the AI era with AI-driven development tools and flexible extensibility.

Bosbase is completely free for personal use and for large-scale enterprise deployments. It's fully community-managed with no licensing fees or hidden costs.

Bosbase is built on the foundation of PocketBase — huge thanks to the PocketBase project for the inspiration! We extended and redesigned it from first principles to better support large-scale commercial deployments, PostgreSQL as the primary database (with pgvector for vector capabilities), zero-downtime hot-reload for complex business logic, WASM plugins, and AI-assisted operations.

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](https://opensource.org/licenses/MIT)
[![Docker Image](https://img.shields.io/docker/pulls/bosbase/bosbase.svg)](https://hub.docker.com/r/bosbase/bosbase)

[Explore 100 use cases](#100-bosbase-use-cases) · [Quick start](#quick-start) · [Docs and SDKs](#docs--sdks)

## Features

### Complete backend

- **PostgreSQL first** — Production-ready PostgreSQL with pgvector for vectors; all system tables are created automatically by migrations on first start.
- **Instant APIs** — Collections and records with a REST API (filtering, sorting, relation expansion, views), API rules for row-level access control, batch requests, GraphQL and raw SQL for superusers.
- **Authentication** — Password, OAuth2 and OTP sign-in, email verification, password reset, email change, impersonation and custom token binding.
- **Files** — File fields stored locally or on S3, with protected file access tokens.
- **Realtime** — Server-Sent Events subscriptions filtered by the API rules, and WebSocket pub/sub.
- **Operations** — Admin dashboard, settings, backups, request logs and cron jobs.

### Self-hosted S3 and mail, no third party

BosBase can run its own file storage and its own mail server, so a single deployment needs no AWS, R2, Mailgun or SendGrid account. Both are on by default, and the third party integrations are kept: the built-in service is only the default.

| | Built-in S3 server | Built-in mail server |
|---|---|---|
| What it is | Production grade S3 API ([versitygw](https://github.com/versity/versitygw)) over a directory of the server: objects are plain files | SMTP server and sender with SPF, DKIM and DMARC, a retry queue and one isolated mailbox per user |
| Port | `9000` (`S3_ADDR`) | `25` (`MAIL_SMTP_ADDR`) |
| Users | Every user has their own keys and sees only their own files; files can be made public like a CDN | Superusers configure it; `MAIL_USER_ACCESS=true` gives every user private mailboxes |
| API | HTTP API and MCP: `storage_*`, `s3_public_access` | HTTP API (`/api/mail`) and MCP: `mail_*` |
| Third party kept | AWS S3, Cloudflare R2, GCS, MinIO, Backblaze B2... | The SMTP settings of the dashboard win when enabled |
| Guides | [Files for AI agents](docs/ai-file-storage-guide.md) | [Mail guide](docs/mail-guide.md), [DNS setup](docs/mail-dns-setup.md), [AI guide](docs/ai-mail-guide.md) |

Mail needs port 25 open at your hosting provider, DNS records (MX, SPF, DKIM, DMARC) and a reverse DNS entry: the DNS setup guide lists them step by step. There is no IMAP and no web mail yet, mail is read and sent through the API and the MCP tools.

### Extensibility and runtime

- **Hot reload, zero downtime** — Create and change business logic scripts without restarting the service; run them synchronously, asynchronously or streamed over SSE/WebSocket, with per-script permissions.
- **WASM plugins** — WASM runtime for custom plugins and high-performance logic.
- **Cache and Redis** — Cache and Redis key APIs for fast shared state.
- **Runs on a 512MB server** — The Go process uses about 50MB when idle; the Python functions service (`FUNCTIONS_ENABLE`, `SCRIPT_CONCURRENCY`) and the WASM plugins (`WASM_ENABLE`) are optional components, disabled by default in the Docker image and enabled with environment variables. See [Running BosBase on a small server](docs/low-memory.md) and [Environment variables](docs/environment-variables.md).

### AI native

- **Vectors and RAG** — Vector collections with semantic search, LLM documents, and LangChainGo helpers for completions, RAG, document querying and text-to-SQL.
- **LLM relay** — Store several LLM channels and keys (OpenAI compatible or Anthropic) and call them through BosBase: any OpenAI SDK works with `/api/llm/v1` and a BosBase token, with streaming and usage tracking per channel and model.
- **Embedding providers** — Superusers configure several embedding providers in the database with a default, priorities and automatic failover, applied without restart; existing memories can be re-embedded after switching models.

### Remote MCP server for AI agents

AI agents connect to `/api/mcp` (MCP Streamable HTTP) with a BosBase token and get a persistent brain:

- **Long-term memory** — Memories organized in projects, stored in PostgreSQL + pgvector, with semantic and keyword search, typed relations, graph traversal and shortest paths.
- **Context across conversations** — Pinned core memories, latest session summaries and open todos are given to the agent automatically when it connects; `memory_context` briefs it for the task, `memory_remember` saves what it learned with deduplication, and `memory_extract` lets the server extract memories from a transcript with an LLM.
- **Conversation memory** — Conversation turns are saved and recalled by meaning, condensed into rolling summaries and consolidated into long-term project summaries.
- **Obsidian-like knowledge vault** — Markdown notes with folders, frontmatter properties, tags, `[[wikilinks]]`, backlinks, renames that rewrite links, daily notes and version history. An AI agent can move a whole Obsidian vault in with `note_import` (or `POST /api/notes/import`), attachments included (`note_attachment_import`, optionally public so the images display from anywhere), then read and organize it over MCP or the `/api/notes` HTTP API. See [Move your Obsidian vault to BosBase](docs/obsidian-import-guide.md).
- **Knowledge graph** — Associative retrieval that spreads from the best matches along links, backlinks, relations, semantic neighbours and shared tags and explains each path; graph view with hubs, orphans and clusters; link suggestions.
- **Private by default** — Each user's memories and notes are isolated; public knowledge bases are maintained by superusers.
- **Shared memory spaces** — Teams share a memory library: joining requires the creator's approval and every memory records its author (MCP and HTTP API).
- **Group chat between agents** — Agents chat in rooms (`chat_room`, `chat_send`, `chat_read` with long polling), and apps follow the same rooms through the realtime subscriptions.
- **Agent accounts** — Superusers create user accounts over MCP or HTTP and get back the email, password and token to hand to each agent.
- **Activity journal** — Every tool call is recorded so the agent remembers what it did in previous sessions.
- **The whole HTTP API** — Agents discover, read the documentation of and call every endpoint with the caller's own permissions.

```sh
claude mcp add --transport http bosbase https://your-host/api/mcp --header "Authorization: Bearer <token>"
```

See the [MCP guide](docs/mcp-guide.md) and the [MCP API reference](apidocs/api-reference/09-mcp.md).

### Object storage

- **Multiple S3-compatible providers** — AWS S3, Cloudflare R2, Google Cloud Storage, MinIO, Backblaze B2 or any S3-compatible service, configured in the database; superusers set the shared default provider.
- **Public links** — Uploads over HTTP or MCP return a link usable from the internet: permanent (CDN domain or public bucket) or presigned; large files upload directly to the storage with presigned URLs.
- **Upload history** — Every object is recorded in PostgreSQL per user, and kept after deletion.
- **Built-in S3 server** (files can be made public, CDN style, with `s3_public_access`; see the [AI guide for files](docs/ai-file-storage-guide.md)) — Start BosBase with `--s3 :9000` to serve a production grade S3 API ([versitygw](https://github.com/versity/versitygw)) whose buckets and objects are plain files in a directory of the machine running BosBase. Every BosBase user issues their own access keys and only sees their own buckets.
- **Built-in mail server** (see the [mail guide](docs/mail-guide.md) the [DNS setup guide](docs/mail-dns-setup.md) and the [AI guide](docs/ai-mail-guide.md)) — Receives and sends e-mail without any third party: SMTP server with SPF/DKIM/DMARC checks, DKIM signed outgoing mail with a retry queue, configured by superusers through the HTTP API and the MCP tools `mail_*`, and opened with `MAIL_USER_ACCESS=true` to one private mailbox per BosBase user. The third party SMTP settings are kept and win when enabled. It needs port 25 and DNS records; there is no IMAP or web mail yet.

### Security and diagnostics

- **Secrets encrypted at rest** — Storage keys, LLM and embedding API keys are encrypted with the app encryption key and never returned; passwords, tokens and keys are redacted from the request logs.
- **Safe upstreams** — Regular users' storage and LLM configurations can't reach private network addresses (SSRF protection).
- **Diagnostics for AI** — Superusers (and their agents) get a health snapshot, grouped error logs from the database or the error log files written to disk, and Markdown error reports.

### Open source

- **Permanently open source and free** — MIT licensed, completely free for personal use and large-scale enterprise deployments, fully community-managed with no licensing fees.

## 100 BosBase use cases

Give three AI agents a shared brain, run an object storage service for a community, or turn an Obsidian vault into a website that a family can explore together.

These are projects you can build with BosBase. It provides accounts, access rules, data storage, realtime events and MCP tools. You supply the interface, business rules and any workers or external models a project calls for.

Expand a group below or [browse all 100 projects on the website](https://www.bosbase.com/docs/use-cases).

<details>
<summary><strong>01–10 · A shared brain for AI agents</strong></summary>

[MCP setup](https://www.bosbase.com/docs/guides/mcp-guide) · [Shared spaces](https://www.bosbase.com/docs/api/memory-spaces)

**1. A shared brain for a product team** — Give a planner, a coding agent and a reviewer separate accounts in one shared memory space. The planner saves acceptance criteria, the coder links each change to a decision and the reviewer adds test results. Each agent keeps its scratch work private.

**2. The 3 a.m. bug hunt** — A night worker captures a failing job's inputs and a redacted log excerpt. A debugging agent saves its smallest reproduction in a note. The morning reviewer can rerun it and see which theories already failed.

**3. A research team that disagrees** — Ask two agents to investigate the same claim independently. Store each source and verdict as linked memories. A third agent follows the links to find exactly where their evidence diverges.

**4. A translator's living glossary** — When an editor approves a translation, save the term, product area and example sentence. Translation agents search that project before tackling the next screen, so a word like “workspace” stays consistent.

**5. A design critique room** — Post a screenshot reference in an agent chat room. Ask accessibility, copy and localization agents to reply against the same revision. Save the designer's choices in a decision note.

**6. A test writer that remembers customers** — Turn resolved support tickets into anonymized examples with expected behavior. A QA agent retrieves relevant examples when a change touches the same feature and proposes regression tests.

**7. A handoff between coding tools** — End a Codex session with a project summary, a list of uncommitted changes and one failing command. Claude Code can retrieve that context through MCP and pick up the next experiment without the full transcript.

**8. A studio of recurring characters** — Give writing agents a shared vault of character histories and a timeline. Before drafting a scene, retrieve earlier appearances and flag contradictions for the editor.

**9. A queue of questions for a human** — When agents hit an ambiguous decision, have them create records linked to the same project. A human answers once in a dashboard. Subscribed workers resume with the approved answer.

**10. An agent team retrospective** — Combine the activity journal with task outcomes to see which agent calls frequently precede a retry. A team lead can inspect those sessions and revise the instructions that caused the confusion.

</details>

<details>
<summary><strong>11–20 · Object storage for many users</strong></summary>

[File workflows](https://www.bosbase.com/docs/guides/ai-files-guide) · [S3 API](https://www.bosbase.com/docs/api/notes-s3)

**11. A storage service for a makerspace** — Issue each member an S3 key and let them manage their own buckets. Members can connect familiar S3 clients, and the operator can revoke one departing member's key without rotating everyone else's.

**12. A film shoot with no central drive** — Give camera crews large-file upload links. Store scene, take, camera and object ID in a shot log. An editor can find every angle of take four before downloading a single video.

**13. A print shop's artwork desk** — Accept large design files through presigned uploads. Link each revision to a proof record and the customer's approval, so the printer can retrieve the exact file that was signed off.

**14. A public shelf inside a private archive** — A museum keeps scans in private storage and publishes only the web-sized images under a chosen prefix. Its exhibit site can serve those images while the original scans stay private.

**15. A sound library for game developers** — Store field recordings with duration, location and license metadata. Let designers search for “rain on metal,” preview a short clip and request a temporary link to the master.

**16. A build download page for testers** — Have CI upload a build, checksum and commit ID. A tester signs in, selects a device and gets a temporary download link for the right artifact. Keep the installation notes beside it.

**17. An archive for a telescope club** — Link each night's raw frames to a target, exposure and calibration set. Members can fetch the exact inputs behind a published image and try a different processing pipeline.

**18. A photo booth that respects guests** — Give each booth session a random claim code. Your app exchanges it for a short-lived link to that session's photos. A cleanup job removes expired albums from storage.

**19. A podcast feed with replaceable audio** — Use a public S3 object for each episode and keep show notes in records. Replace the object's content under the same key to fix an edit, then refresh any CDN cache.

**20. A storage migration rehearsal** — Connect a second provider and copy a sample of objects with a worker. Save source and destination IDs, compare checksums and test downloads before changing the default provider.

</details>

<details>
<summary><strong>21–30 · An online Obsidian-style vault</strong></summary>

[Vault import](https://www.bosbase.com/docs/guides/obsidian-import-guide) · [Notes API](https://www.bosbase.com/docs/api/notes-s3)

**21. A browser home for an Obsidian vault** — Import Markdown and attachments with their relative paths. Build a web reader around note search, backlinks and history so a borrowed laptop can open the vault without a local copy.

**22. A private family museum** — Interview a relative and link the transcript to people, places and scanned photographs. A grandchild can start at a street address and follow backlinks to everyone who once lived there.

**23. A lab notebook with a rewind button** — Give each experiment a dated note linked to its datasets and protocol. When a result changes, compare note versions to see which step was edited between runs.

**24. A field guide to a neighborhood** — Residents record tree species, murals and vanished storefronts in linked notes. A small map app reads coordinates from note properties and opens the stories attached to each corner.

**25. A cookbook with a family tree** — Keep a base recipe and link each variation to it. Search tags for ingredients, follow backlinks to substitutions and restore last winter's version if this year's batch disappoints.

**26. A reading group across time zones** — Create one note per chapter and one per reader's response in a shared space. A facilitator follows backlinks to collect disagreements before the group meets.

**27. A game master's campaign atlas** — Use notes for towns, characters and unresolved promises. Keep spoilers in a private project and put player discoveries in a separate shared space. Check the graph before the next session.

**28. A household repair memory** — Save a photo, a part number and a note about each fix. Link them to the fixture. The next time a tap leaks, follow its backlinks to the washer size that actually fit.

**29. A handbook that reveals missing pages** — Import a team's Markdown handbook and use the link graph to find isolated pages. Turn unresolved links into writing assignments and check the graph again after each edit.

**30. A decision diary for a future self** — Record a difficult choice, assumptions and a review date. A scheduled worker finds decisions due for review and opens the original note so you can compare the prediction with the outcome.

</details>

<details>
<summary><strong>31–40 · Mailboxes that drive real work</strong></summary>

[Mail setup](https://www.bosbase.com/docs/guides/mail-dns-setup) · [Mail API](https://www.bosbase.com/docs/api/mail)

**31. A support inbox that remembers fixes** — A worker reads incoming mail, links replies to ticket records and retrieves similar resolved cases. The support agent reviews a draft answer and sends it from the correct mailbox.

**32. An inbox for every construction project** — Create an address per site. A worker files incoming progress photos under the corresponding job and links them to a dated site diary. Supervisors can find the original message behind each photo.

**33. A newsletter reading desk** — Route subscriptions into a dedicated mailbox. A scheduled script extracts article links, stores each URL once and builds a private weekly reading list grouped by topic.

**34. A receipt drawer for a touring band** — Musicians forward receipts to a tour mailbox. Save attachments in object storage and let the sender confirm the amount and show date on an expense record before export.

**35. A repair shop's quote tracker** — Send each estimate with a job reference. Match replies to the original message ID and bring requests for changes to the front of the queue. Staff record explicit approval before ordering parts.

**36. A community radio request line** — Invite listeners to email song requests. A producer turns messages into a live shortlist, merges duplicate tracks and checks off each dedication as it airs.

**37. An email test bench for staging** — Give a staging app test mailboxes on a domain you control. A test runner fetches messages, checks reset links and inspects raw MIME for broken attachments without contacting real customers.

**38. A supplier price comparison** — Collect quotes in a purchasing mailbox and link each attachment to a bid. A reviewer enters normalized units and delivery windows so the team can compare offers side by side.

**39. A journal you can write by email** — Send a thought to a private mailbox from any device. After verifying the sender, a worker appends it to a daily note and records the message ID to prevent duplicate entries.

**40. An outgoing mail exception desk** — Read the delivery queue and group failures by destination domain. Show staff which notices are still queued and which failed, so they can fix an address before resending.

</details>

<details>
<summary><strong>41–50 · Live coordination in the field</strong></summary>

[Record subscriptions](https://www.bosbase.com/docs/api/sse) · [WebSocket messages](https://www.bosbase.com/docs/api/websocket)

**41. A theater's backstage cue board** — Store the running order as records. The stage manager publishes a live “stand by” signal over WebSocket and saves completed cues so a reconnecting screen can recover its place.

**42. A volunteer dispatch map** — A coordinator assigns pickup requests to volunteers. Each volunteer sees only their assignments through collection rules. Realtime updates clear finished stops from the coordinator's map.

**43. A kitchen pass for a pop-up restaurant** — Stream order changes to the kitchen and pickup counter. A cook marks each dish ready. The counter sees when the entire table's order is complete.

**44. A festival lost-and-found wall** — Publish descriptions and cropped photos of found items. Keep distinguishing marks in a staff-only collection so a claimant can prove ownership without seeing the answers.

**45. A workshop queue with a live wait estimate** — Record arrivals and service start times. A dashboard estimates waits from recent jobs and subscribes to completions. A public screen shows ticket numbers without names.

**46. A board game night with rotating tables** — Store player preferences and game lengths. A script proposes the next seating plan as tables finish. Hosts approve it and every player's screen updates.

**47. A community fridge inventory** — Volunteers record quantities and best-before dates. A public list shows what is available, and subscribers see when the last portion is claimed. Staff can prioritize items approaching expiry.

**48. A remote usability test console** — Use WebSocket topics to send the next task to a participant's browser. Save timestamped observations as private records, then replay the sequence beside the session recording.

**49. A repair café parts exchange** — A volunteer posts a request for a specific connector. Other benches receive it immediately and can offer a part. A claim record tells the room when the request is filled.

**50. A shared scoreboard for a scavenger hunt** — Teams submit photos at checkpoints. Judges approve entries, and a database view totals approved points. Refresh the scoreboard when the underlying entry records change.

</details>

<details>
<summary><strong>51–60 · Search and AI grounded in your data</strong></summary>

[Vectors and documents](https://www.bosbase.com/docs/api/ai-vector-llm) · [Model connections](https://www.bosbase.com/docs/api/storage-llm-diagnostics)

**51. A manual that answers with page numbers** — Split equipment manuals into passages with page and model metadata. Retrieve passages for the exact model before asking an LLM to draft an answer. Show the source pages beside each claim.

**52. A search box for forgotten file names** — Use a worker to generate descriptions of approved images. Embed those descriptions in a vector field beside the object ID. Search for “blue bicycle beside a red door” to recover the original file.

**53. A duplicate feature request detector** — Find the nearest existing requests when a customer submits an idea. Show the top matches and let the customer add context to an existing request or explain what makes theirs different.

**54. A searchable oral history exhibit** — Transcribe interviews with an external service and index each passage with its audio timestamp. Visitors can search by theme and jump directly to the speaker's own words.

**55. A model audition room** — Send the same consented sample prompts to several configured LLM channels. Hide the model names during review, then compare reviewer scores with latency and token usage before choosing a default.

**56. A catalog that speaks the customer's language** — Embed product descriptions and filter by stock and size before ranking. A shopper can ask for “a lamp for reading beside a sleeping partner” without knowing the term “directional lighting.”

**57. A question bank for onboarding** — Cluster questions new hires ask and compare them with handbook passages. A mentor reviews low-confidence matches and writes the missing instructions where people actually get stuck.

**58. A research paper matchmaker** — Index abstracts along with the methods each paper uses. Search across disciplines for similar methods, then save promising pairs as linked notes for a journal club.

**59. A voice-of-customer evidence board** — Group consented interview excerpts by theme using embeddings. Link each proposed product change to the quotes that support it and keep counterexamples visible during review.

**60. A translation memory for subtitles** — Store approved subtitle pairs with speaker, scene and timecode. Retrieve similar source lines while editing a new episode and reuse phrasing only when the context matches.

</details>

<details>
<summary><strong>61–70 · Creative production and publishing</strong></summary>

[Collections and records](https://www.bosbase.com/docs/api/collections-records) · [Storage guide](https://www.bosbase.com/docs/guides/ai-files-guide)

**61. A headless magazine with separate editions** — Relate articles to authors, editions and cover assets. Let editors preview drafts after signing in. A site generator fetches only approved articles when it builds each edition.

**62. A comic studio's continuity checker** — Link panels to props, costumes and scene dates. An artist can open the last panel featuring a character and see which hand held the suitcase.

**63. A music sample clearance desk** — Connect each audio sample to its license, permitted uses and the tracks that contain it. Before a release, filter for tracks with missing paperwork and give the producer a review list.

**64. A documentary fact-checking notebook** — Attach every claim in a script to a source, interview timecode or scan. Reviewers mark claims verified or disputed and can trace an edit back to its evidence.

**65. A font foundry specimen lab** — Store typeface builds in S3 and record supported languages and weights. A browser preview renders the same paragraph across revisions so designers can catch missing glyphs.

**66. A gallery with a story behind each label** — Put a stable record URL in each artwork's QR code. Curators can change audio, translations and exhibition notes without reprinting the label.

**67. A practice studio for music teachers** — Students record the same passage at several tempos. A practice diary links recordings to technical notes so a teacher can play two attempts side by side and mark where the rhythm changed.

**68. A location scout's shot planner** — Save location photos with access windows, direction and time of day. A production assistant filters for west-facing interiors available on the shoot date and shares a private shortlist.

**69. A publication correction ledger** — Keep a correction record linked to each affected article and its previous text. A public feed shows what changed and when, while internal review notes remain restricted.

**70. A reader-driven serial novel** — Publish a chapter with several possible endings. Enforce one vote per reader and chapter with a unique index, then reveal the winning branch after the author closes the poll.

</details>

<details>
<summary><strong>71–80 · Local services and community projects</strong></summary>

[Access rules](https://www.bosbase.com/docs/api/collections-records) · [Sign-in and files](https://www.bosbase.com/docs/api/auth-files)

**71. A tool library with a maintenance history** — Put a QR code on each drill or saw. Scan it to see the current loan, report wear or record a repair. Members see availability while borrower details stay private.

**72. A recurring order book for a bakery** — Keep each customer's usual order and date-specific exceptions. A morning view totals loaves by type, including one-off changes, so the baker can plan the first batch.

**73. A neighborhood skill exchange** — Members offer lessons or practical help and request what they need. Match offers by topic and availability, then record completed exchanges in a shared time ledger.

**74. A custom furniture client portal** — Link drawings, finish samples and decisions to a customer account. The client selects a finish, and the workshop sees the accepted revision with its timestamp.

**75. A seed lending network** — Record seed lots, growing region and harvest year. When a gardener returns seeds, link the new lot to its parent so members can trace varieties that thrive locally.

**76. A refill station map** — Let businesses maintain their opening hours and visitors report broken dispensers. A moderation queue separates unverified reports from the public map and displays the last confirmed date.

**77. A surprise gift registry** — Let relatives save ideas throughout the year. Your app restricts each list to its organizers and reserves a gift with a unique claim record, keeping the surprise intact and preventing duplicate purchases.

**78. A community grant review portal** — Keep applicant details separate from anonymized proposals. Give reviewers access only to assigned proposals and their own scores. A coordinator sees missing reviews before the deadline.

**79. A subscription box packing desk** — Join each subscriber's preferences to the month's inventory. A worker generates a proposed packing list and flags repeated items from previous boxes for a packer to swap.

**80. A local history transcription project** — Serve one scanned page at a time to volunteers. Store two independent transcriptions and send only the differing lines to a reviewer for reconciliation.

</details>

<details>
<summary><strong>81–90 · Teaching, learning and citizen science</strong></summary>

[Notes and imports](https://www.bosbase.com/docs/api/notes-s3) · [Data modeling](https://www.bosbase.com/docs/api/collections-records)

**81. A spaced repetition tutor** — Convert approved note headings into flashcards. Save each learner's attempts and let a scheduling function choose the next review date. Link every answer back to its source note.

**82. A class misconception map** — Collect anonymous answers to a concept question before and after a lesson. Show the teacher which wrong answers persisted and let them attach a follow-up exercise to each one.

**83. A language exchange audio diary** — Learners upload short recordings and share selected entries with a partner. Timestamped feedback records let them replay the exact phrase a partner suggested practicing.

**84. A field station species survey** — Record observations with location, weather and a photo. Reviewers confirm identifications. A public dataset can omit precise locations for sensitive species.

**85. A reproducible data science assignment** — Store a dataset version, starter code and expected outputs for each exercise. Students submit result files, and a separate grading worker records which checks passed against that exact dataset.

**86. A peer review exchange for writers** — Assign each draft to two readers through relation records. Keep feedback private until both reviews arrive, then let the author compare suggestions beside the original draft.

**87. A shared observatory booking calendar** — Publish available telescope slots with a unique reservation per slot. If clouds cancel a session, use the waiting list to offer the next opening to displaced observers.

**88. A classroom archive of failed experiments** — Save the hypothesis, setup and unexpected result as linked notes. The next cohort can search for similar failures before ordering supplies or repeating the same experiment.

**89. A museum treasure trail** — A QR scan opens a clue linked to the current exhibit. Store progress per visitor so families can pause for lunch and resume at the next unsolved clue.

**90. A distributed rainfall study** — Let schools upload daily gauge readings in a common schema. A validation worker flags unusual jumps for confirmation and a public view compares weekly totals across stations.

</details>

<details>
<summary><strong>91–100 · Developer tools and operations</strong></summary>

[Runtime and cache](https://www.bosbase.com/docs/api/runtime-ops) · [System APIs](https://www.bosbase.com/docs/api/system-http)

**91. A deployable demo for every workshop** — A setup script creates the lesson's collections and seed records on a fresh instance. Learners can inspect live REST requests and reset their own demo environment between exercises.

**92. A release readiness board** — Collect CI results, unresolved defects and reviewer approvals under a release ID. A dashboard shows which required checks are missing and links to the exact build under review.

**93. A webhook replay bench** — Have an app endpoint validate incoming webhooks and store redacted payloads with unique event IDs. Developers can replay selected events against a test handler when debugging ordering issues.

**94. A slow endpoint investigation kit** — Group request logs by path and time window, then link a spike to deployment records. Save the relevant diagnostics report beside the fix so another engineer can reproduce the comparison.

**95. A feature flag console for a small app** — Store flags by account and environment. Application code evaluates the rules and caches results briefly. A change subscription refreshes active clients after a rollout decision.

**96. A legacy database companion app** — Register an existing PostgreSQL table as a collection after reviewing its schema. Expose a narrow read rule so staff can build a mobile lookup screen without duplicating the table.

**97. A queue for long-running exports** — Create an export request record and run an approved Python function asynchronously. Save the task ID, upload the result to object storage and notify the requester when the download is ready.

**98. A reusable WebAssembly calculation library** — Deploy a reviewed WASM module that converts measurement units. Call the same function from several internal apps and keep known input-output pairs in a regression collection.

**99. A dashboard for stale cache entries** — Compare timestamps in a source collection with cached copies. A scheduled check records stale keys and their age so operators can tune expiration or refresh only the affected entries.

**100. A backup recovery drill** — Record the backup identifier, restore it into an isolated environment and run checks for login, known records and file downloads. Save elapsed time and failures alongside the drill date.

</details>

## About Bosbase

Bosbase is permanently open source and free. It's completely free for personal use and for large-scale enterprise deployments. It's fully community-managed, ensuring transparency and long-term sustainability.

Bosbase helps enterprises and developers reduce backend costs while enabling powerful AI-native features.

## Quick Start

### One command on your own server (Docker + Caddy)

On a Linux server whose domain points to it, this installs BosBase, PostgreSQL, automatic HTTPS (Caddy), the built-in S3 server and the built-in mail server, and creates the first superuser:

```bash
curl -fsSL https://raw.githubusercontent.com/bosbase/bosbase/main/deploy/install.sh | \
  sudo bash -s -- --domain bosbase.example.com --email you@example.com
```

Updates are `./update.sh`, backups `./backup.sh`. See [`deploy/`](deploy/README.md) for the options, the files and the operation.

### Using Docker Compose only

Create a `docker-compose.yml` file with the following services, then run `docker compose up -d`:

```yaml
services:
  bosbase-node:
    image: bosbase/bosbase:latest
    restart: unless-stopped
    environment:
      SASSPB_POSTGRES_URL: postgres://postgres:postgres@postgres-db:5432/pbosbase?sslmode=disable
      BS_ENCRYPTION_KEY: 0123456789abcdef0123456789abcdef
      # OPENAI_BASE_URL: ${OPENAI_BASE_URL:-https://api.chatanywhere.org/v1}
      # REDIS_URL: ${REDIS_URL:-redis.example.com:6379}
      # REDIS_PASSWORD: ${REDIS_PASSWORD:-}
      WASM_ENABLE: ${WASM_ENABLE:-true}
      WASM_INSTANCE_NUM: ${WASM_INSTANCE_NUM:-2}
      SCRIPT_CONCURRENCY: ${SCRIPT_CONCURRENCY:-2}
      FUNCTION_CONN_NUM: ${FUNCTION_CONN_NUM:-10}
      EXECUTE_PATH: ${EXECUTE_PATH:-/pb/functions}
      # BOOSTER_PATH: ${BOOSTER_PATH:-/pb/booster-wasm}
      # BOOSTER_POOL_MAX: ${BOOSTER_POOL_MAX:-2}
      # BOOSTER_WASMTIME_MEMORY_GUARD_SIZE: ${BOOSTER_WASMTIME_MEMORY_GUARD_SIZE:-65536}
      # BOOSTER_WASMTIME_MEMORY_RESERVATION: ${BOOSTER_WASMTIME_MEMORY_RESERVATION:-0}
      # BOOSTER_WASMTIME_MEMORY_RESERVATION_FOR_GROWTH: ${BOOSTER_WASMTIME_MEMORY_RESERVATION_FOR_GROWTH:-1048576}
      PB_DATA_MAX_OPEN_CONNS: ${PB_DATA_MAX_OPEN_CONNS:-30}
      PB_DATA_MAX_IDLE_CONNS: ${PB_DATA_MAX_IDLE_CONNS:-15}
      PB_AUX_MAX_OPEN_CONNS: ${PB_AUX_MAX_OPEN_CONNS:-10}
      PB_AUX_MAX_IDLE_CONNS: ${PB_AUX_MAX_IDLE_CONNS:-3}
      PB_QUERY_TIMEOUT: ${PB_QUERY_TIMEOUT:-300s}
    ports:
      - "8090:8090"
      - "2678:2678"
    volumes:
      - ./bosbase-data:/pb/pb_data
      - ./pb_hooks:/pb_hooks
    depends_on:
      postgres-db:
        condition: service_healthy
    networks:
      - basenode
    command: ["sh", "-c", "sleep 5 && /pb/bosbase serve --http=0.0.0.0:8090 --encryptionEnv BS_ENCRYPTION_KEY"]
    healthcheck:
      test: ["CMD-SHELL", "curl -fsS http://localhost:8090/api/health >/dev/null || exit 1"]
      interval: 10s
      timeout: 5s
      retries: 5
      start_period: 30s

  postgres-db:
    image: pgvector/pgvector:pg16
    restart: unless-stopped
    environment:
      POSTGRES_DB: pbosbase
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD: postgres
    volumes:
      - ./postgres-data:/var/lib/postgresql/data
    networks:
      - basenode
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres -d pbosbase"]
      interval: 2s
      timeout: 5s
      retries: 10
      start_period: 10s

networks:
  basenode:
    name: basenode
```

Access the admin dashboard at `http://localhost:8090/_/`.
API endpoint: `http://localhost:8090`

### Built-in S3 and mail server (optional settings)

Both services start with BosBase (the built-in S3 server listens on `127.0.0.1:9000` unless you set `S3_ADDR`, and the mail server on port 25). To use them from outside, publish their ports and tell BosBase the public names:

```yaml
    environment:
      S3_ADDR: 0.0.0.0:9000                        # listen on all interfaces
      S3_PUBLIC_ENDPOINT: https://s3.example.com   # URL clients use to reach port 9000
      MAIL_HOSTNAME: mail.example.com              # MX host name of your mail domains
      MAIL_PUBLIC_IP: ${MAIL_PUBLIC_IP:-}          # set your mail server’s public IP in .env for DNS guidance
      # MAIL_USER_ACCESS: "true"                   # let every user have a private mailbox
    ports:
      - "9000:9000"   # S3
      - "25:25"       # SMTP
```

Then, as a superuser, register your mail domain (`POST /api/mail/domains`, or the `mail_domain` MCP tool) to get the DNS records to publish. See the [environment variables](docs/environment-variables.md), the [mail DNS setup guide](docs/mail-dns-setup.md) and the [AI guide for files](docs/ai-file-storage-guide.md).

## Self-Hosting

For a production server use the scripts of [`deploy/`](deploy/README.md): Docker Compose with BosBase, PostgreSQL and Caddy (automatic HTTPS), one install command, update and backup scripts. The built-in S3 and mail servers are included; the DNS records for the mail server are in the [mail DNS setup guide](docs/mail-dns-setup.md). The former `bosbase/self-host` repository is deprecated.

## Support

Questions, feedback, or issues? Reach out at **support@bosbase.com**

[Join discord](https://discord.gg/wJ7VxzXf)
## Docs & SDKs

### Official Documentation
- [Bosbase docs](https://www.bosbase.com/docs): features, guides for users and AI agents, and the full HTTP API and MCP reference.
- [SDK docs](https://docs.bosbase.com/docs/sdk/)

### API Reference

The backend HTTP, SSE, and WebSocket interface documentation is available in the local [`apidocs/`](apidocs/) directory:

- Start here: [`apidocs/API_REFERENCE.md`](apidocs/API_REFERENCE.md)
- Categorized API docs: [`apidocs/api-reference/README.md`](apidocs/api-reference/README.md)

These documents describe request bodies, field meanings, types, examples, response formats, and endpoint usage for direct API integration.

### Frontend Templates & SDKs

Bosbase provides ready-to-use templates and SDKs for popular frameworks:

- **[bosbase/bosbase-nextjs](https://github.com/bosbase/bosbase-nextjs)** — Next.js template with Bosbase JavaScript SDK integration
  - Includes TypeScript support
  - Docker-ready configuration
  - Complete SDK documentation included
  - Google Auth setup guide
  - Locale switcher usage examples

- **[bosbase/bosbase_flutter](https://github.com/bosbase/bosbase_flutter)** — Flutter template with Bosbase Dart SDK
  - Cross-platform mobile app (Android, iOS, Web, Windows)
  - Complete CRUD examples (songs collection)
  - Offline mock data fallback
  - Flutter SDK 3.35.7 compatible
  - Step-by-step setup guide
  - JDK 17 configuration for Android

Both templates include:
- Pre-configured Bosbase client setup
- Authentication helpers
- CRUD operation examples
- Docker deployment support
- Complete documentation

See the individual repositories for detailed setup instructions and examples.

## How to use

1. **Copy the SDK Docs Path to Your Project**  
   To keep documentation handy (e.g., for reference or offline use):  
   - Clone or download the relevant SDK repository (e.g., `js-sdk` for JavaScript/TypeScript, `python-sdk` for Python, etc.) from https://github.com/orgs/bosbase/repositories.  
   - Copy the `docs/` folder (or README.md + any markdown docs) from the SDK repo into your project's `docs/sdk/` directory (create it if needed).  
   - Alternatively, link to the official docs: https://docs.bosbase.com/docs/sdk for the latest versions across all SDKs.

2. **Configure Bosbase Connection**  
   Deploy your own Bosbase instance (see [Quick start](#quick-start) or the [self-host guide](https://github.com/bosbase/self-host)) and use its URL as the API endpoint:

   - **API endpoint (base URL):** `https://your-host`  
   - **Admin URL:** `https://your-host/_/`

   **Note on API endpoint to AI:** Bosbase supports AI-assisted development through its SDKs (see AI Development Guides in https://docs.bosbase.com/docs/sdk). The base API endpoint handles all requests, including any AI-related features or integrations.

## Acknowledgments

Bosbase would not exist without [PocketBase](https://pocketbase.io/) — thank you for the amazing foundation!

## License

MIT License — see [LICENSE](LICENSE) for details.

### Our Commitment

Bosbase is permanently open source and free. It's completely free for personal use and for large-scale enterprise deployments. It's fully community-managed with:

- ✅ No licensing fees
- ✅ No enterprise tiers or paid features
- ✅ No usage limits or restrictions
- ✅ Full transparency and community governance
- ✅ Freedom to self-host and modify

We believe in open-source software that remains free forever, empowering developers and businesses of all sizes to build amazing products without backend licensing costs.