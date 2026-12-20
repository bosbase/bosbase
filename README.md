# Bosbase

**Bosbase** is a permanently open-source and free backend platform designed as a modern alternative to PocketBase and Supabase. It delivers a full-featured backend solution while embracing the AI era with AI-driven development tools and flexible extensibility.

Bosbase is completely free for personal use and for large-scale enterprise deployments. It's fully community-managed with no licensing fees or hidden costs.

Bosbase is built on the foundation of PocketBase — huge thanks to the PocketBase project for the inspiration! We extended and redesigned it from first principles to better support large-scale commercial deployments, PostgreSQL as the primary database (with pgvector for vector capabilities), zero-downtime hot-reload for complex business logic, WASM plugins, and AI-assisted operations.

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](https://opensource.org/licenses/MIT)
[![Docker Image](https://img.shields.io/docker/pulls/bosbase/bosbase.svg)](https://hub.docker.com/r/bosbase/bosbase)

[100 ways to use AI with BosBase](#100-bosbase-use-cases) · [Quick start](#quick-start) · [Docs and SDKs](#docs--sdks)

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

“Can you find the photos I saved under Lake Trip?” “Where did I stop reading?” “What did the other assistant try yesterday?”

BosBase gives your AI a place to keep the files, notes and conversations you choose to save. Connect your assistant to the same BosBase account on another device and it can look them up there, too.

[Connect your assistant](https://www.bosbase.com/docs/guides/mcp-guide) and give it access only to what it needs. Away from home, your device needs a secure connection to your server. The assistant handles tasks like reading images, speaking aloud and running on a schedule if it supports them. BosBase stores the material and handles sharing, chat and mail.

[Read all 100 examples on the website](https://www.bosbase.com/docs/use-cases) or expand a group below.

<details open>
<summary><strong>01–10 · Photos, books, email and a shared AI brain</strong></summary>

Try asking your assistant, “Save these photos in BosBase under Lake Trip. Keep them private. Give me a temporary link to the first one so I can check it on my phone.”

**1. See my family photos away from home** — I can ask my AI assistant to set up private storage in BosBase and upload the family photos I choose. When I’m visiting my parents, I can ask for a link to last summer’s pictures without bringing my laptop.

**2. Keep my Obsidian notes online** — I can ask AI to import my Obsidian notes into BosBase with their folders and links. From another computer, I can ask it to find the packing list I wrote last year and read it back.

**3. Give several AI assistants one shared memory** — My planning assistant can save the budget and deadline in a shared BosBase space. When my shopping assistant compares quotes, it can look up those limits instead of asking me all over again.

**4. Let my AI assistants talk to each other live** — My coding assistant can post “The fix is ready” in a BosBase chat room. While both assistants are running, my testing assistant can pick up the message and reply with the test results. I don’t have to copy messages between windows.

**5. Run email for a whole group of companies** — I can have AI set up each subsidiary’s domain and department addresses in BosBase. Once mail is configured, BosBase receives incoming mail automatically and delivers outgoing messages. With a schedule and my approval, an AI agent can send the weekly notice from our head office mailbox.

**6. Give everyone their own space for files** — I can have AI set up separate BosBase accounts for family members or coworkers. We use the same server, but each person can upload and retrieve their own files without sharing a password.

**7. Take my paper books with me** — I can photograph pages from a book I’m allowed to copy. An AI that can read images can extract the text and save it chapter by chapter in BosBase. On the train, I can ask a voice assistant to read from the last paragraph I bookmarked.

**8. Work across time zones without waiting for a meeting** — Before I sign off, I can ask AI to save a draft in our shared BosBase notebook and add temporary links to photos and video I uploaded. A teammate with editing rights can ask their assistant to revise the draft, upload an edited video and leave a note about what changed.

**9. Keep a family history in everyone’s own words** — I can have AI save Grandma’s account of the move and my uncle’s version as separate notes linked to the same house. Later I can ask where the two stories differ and see both originals.

**10. Pick up a project with a different AI** — Before I close Codex, I can ask it to save what changed, what failed and what to try next. Later, Claude Code can read that handoff from BosBase and start with the unfinished part.

[Connect an AI assistant](https://www.bosbase.com/docs/guides/mcp-guide) · [Install BosBase](https://www.bosbase.com/docs/quickstart)

</details>

<details>
<summary><strong>11–20 · Photos, videos and files</strong></summary>

A temporary link works for anyone who has it until it expires. Share it only with the intended recipient.

**11. Send a video that won’t fit in an email** — I can ask AI to upload the original video to my private storage and give me a temporary download link. My cousin can get the full video without my having to split it into pieces.

**12. Hear my child grow up** — Every birthday I can record my child answering the same three questions. I can ask AI to store each recording by year, then bring up “What do you want to be?” at ages five, eight and twelve for us to play together.

**13. Put names back on old family photographs** — While my relatives still remember who stood where, I can ask AI to save their captions beside each scan. Years later a search for a name can bring back the photo and the story behind it.

**14. Give a printer one file, not my whole folder** — I can ask for a temporary link to the approved poster. The printer gets the file without an account or access to my unfinished designs.

**15. Replace a menu without reprinting the QR code** — I can ask AI to publish a café menu from BosBase and use that link for the QR code. When prices change, AI can replace the PDF at the same address.

**16. Find out what I’ve made public** — I can ask AI to list the files and folders I’ve made public in BosBase. After the event, I can have it remove the public link for the handouts. Copies people already downloaded stay with them.

**17. Rebuild the order of a box of home movies** — As we watch digitized tapes, I can tell AI which birthdays, houses and people we recognize. It can save those clues with the file names and make a viewing order that flags any dates we’re unsure of.

**18. Send a fresh link without uploading again** — If a client comes back after their download link expires, I can ask AI for a new link to the same stored file. I don’t need to track down the original drive.

**19. Use the storage I already pay for** — I can ask AI to connect my existing S3-compatible storage account to BosBase. I can choose where a new archive goes without moving all my old files first.

**20. Retire a lost laptop’s storage key** — If I gave each computer its own storage key, I can ask AI to revoke just the lost laptop’s key. My desktop can carry on uploading with its own key.

[Work with files](https://www.bosbase.com/docs/guides/ai-files-guide) · [Storage and sharing](https://www.bosbase.com/docs/api/notes-s3)

</details>

<details>
<summary><strong>21–30 · Notes I can actually find again</strong></summary>

Importing makes a copy of your notes. Changes in your local Obsidian vault need another import or an explicit update.

**21. Bring the pictures along with my notes** — I can ask AI to import the diagrams and photos that go with my Obsidian notes, keeping their original paths. I can retrieve a diagram by name without making my private attachments public.

**22. Combine two notebooks without losing a page** — I can ask AI to skip any note that would overwrite a page in my BosBase vault and show me the conflicts. I can then decide which version to keep.

**23. Undo an edit that lost the best paragraph** — I can ask AI to show me yesterday’s saved version of a note. It can copy the missing paragraph into the current draft while leaving today’s edits alone.

**24. Rename a project without leaving broken links** — I can ask AI to rename a note in BosBase and update the other notes that point to it. My old meeting notes will still lead me to the right page.

**25. Find every place I mentioned a person** — I can ask which notes link to a colleague’s page and which mention their name without a link. Before a catch-up, I can see the conversations I wanted to revisit.

**26. Remember why I made a decision** — I can ask AI to link a purchase decision to the quotes and notes behind it. Six months later, I can see why I turned down the cheapest offer.

**27. Turn scattered entries into a travel diary** — Each evening I can ask AI to append a few lines to that day’s note. Back home, I can ask it to put those entries in date order without mixing in my work journal.

**28. Turn forgotten ideas into a weekend project** — I can ask AI to find old notes that have no links to other pages. It can compare those ideas with my saved list of spare materials and suggest something I can make without a trip to the store.

**29. Clean up years of inconsistent labels** — I can ask AI to list my note tags and their counts. If I’ve used “recipes,” “recipe” and “cooking” for the same thing, I can review the affected notes before combining those labels.

**30. Reconstruct the route of an old journey** — I can give AI the dated entries from a relative’s travel journal. It can make a note for each stop and link it to the original entries so I can follow the trip without guessing where a detail came from.

[Bring in an Obsidian vault](https://www.bosbase.com/docs/guides/obsidian-import-guide) · [Use notes](https://www.bosbase.com/docs/api/notes-s3)

</details>

<details>
<summary><strong>31–40 · An AI that remembers what matters to me</strong></summary>

**31. Stop explaining how I like to work** — I can save a few preferences, like “give me metric measurements and put the shopping list first.” A connected assistant can retrieve them when I start a new conversation.

**32. Keep two clients with similar names apart** — I can ask AI to store notes under separate projects and search only the one I name. I don’t have to untangle two different sets of instructions every time I return.

**33. Correct something my AI keeps getting wrong** — I can ask AI to find the saved detail that says our shop closes at five, show it to me and change it to six. The next lookup will find the corrected hours.

**34. Recover the exact words I agreed to** — If I’ve saved the conversation, I can ask AI to find the line about “two rounds of edits” and show the messages on either side. I can check what I actually promised.

**35. Return to a hobby after a long break** — Before I put away an unfinished sweater, I can tell AI the needle size, row number and next pattern step. When I pick it up months later, I can ask where to start without unraveling a row.

**36. Remember what I already tried** — I can ask AI to log each attempted fix for a noisy microphone and the result. When I ask for help again, it can rule out the cables and settings I’ve already tested.

**37. Keep private thoughts out of the team notebook** — After a meeting, I can save personal reflections in my own notes and ask AI to put only the agreed actions in our shared space.

**38. Remember which bedtime story we made up** — After my child and I invent a story, I can have AI save the characters, the last scene and the question we left open. The next evening we can start at the same cliffhanger with a different assistant.

**39. Check whether my predictions came true** — Before a launch, I can ask AI to save my forecast and the assumptions behind it. When I give it the actual results, it can compare the numbers with my original prediction, before hindsight changes my memory.

**40. See what my assistant actually did** — I can ask for the recent BosBase activity recorded for my account. If I’m unsure whether the assistant tried to save a note, I can check the activity and then open the note itself.

[AI memory](https://www.bosbase.com/docs/guides/mcp-guide) · [Available tools](https://www.bosbase.com/docs/api/mcp)

</details>

<details>
<summary><strong>41–50 · People and AI working together</strong></summary>

Give each assistant its own account and invite it to the right room or space. Keep superuser-only mode off for regular accounts. Agents must be running to respond live.

**41. Give a new teammate the right background** — I can approve their request to join our project space. Their assistant can then pull up our glossary and decisions without my forwarding months of private chats.

**42. Plan a surprise without spoiling it** — I can set up a shared space just for the party organizers. Our assistants can check the guest list, budget and gifts already bought without putting surprise plans in the family space.

**43. Stop sharing when a contract ends** — I can ask AI to show the current members of my shared space and remove the account that finished the job. I can check the member list again without changing everyone else’s access.

**44. Keep two shifts in step** — The closing team can ask AI to save stock shortages and unfinished orders in a shift note. The morning team can ask for the handoff before opening the doors.

**45. Let two researchers compare findings** — Each assistant can save its findings and sources under its own name in a shared space. I can ask a third assistant to show where they disagree and quote the evidence.

**46. Catch up on a busy group chat** — I can ask my assistant to read only the room messages since the last one it saved and pull out questions addressed to me. I don’t have to reread the whole discussion.

**47. Keep the game going between sessions** — After a game night, one assistant can post the score and unfinished round in our private room. The next host’s assistant can read it back and tell us whose turn it is.

**48. Keep a translation consistent across a team** — When an editor chooses a translation, I can have AI add the term and an example sentence to our shared glossary. The next translator can check it before choosing a different word.

**49. Have a second assistant check a quote** — My sales assistant can save a draft quote in our workspace. A second assistant can compare it with our saved price list and send discrepancies back in the team chat before anything goes to the customer.

**50. Trace where an instruction came from** — When two colleagues remember different priorities, I can ask AI to bring up the shared entry, who wrote it and the original discussion in the room. We can settle it without relying on memory.

[Shared memory spaces](https://www.bosbase.com/docs/api/memory-spaces) · [Chat rooms](https://www.bosbase.com/docs/api/chat-accounts)

</details>

<details>
<summary><strong>51–60 · Home, family and travel</strong></summary>

**51. Buy the right replacement part** — I can save a picture of the tap and the washer size that fixed it. At the hardware store I can ask AI for the exact size from my repair note instead of guessing.

**52. Find the receipt before the warranty runs out** — I can have AI save each receipt with the appliance name, purchase date and warranty end date I give it. When the fridge breaks, I can ask for the receipt and check the dates together.

**53. Remember which box holds the coffee maker** — While packing, I can ask AI to record what goes into each numbered box. In the new house I can ask which box to open before breakfast.

**54. Know who borrowed the ladder** — I can tell AI who borrowed each tool and when they returned it. Before buying another one, I can ask what’s still on loan and to whom.

**55. Keep the family recipe that actually worked** — After each attempt I can have AI record what changed and how it tasted. When the next cake sinks, I can recover the last successful quantities from the saved versions.

**56. Find my booking when the hotel desk asks** — Before leaving, I can ask AI to save each booking confirmation under the city and arrival date. With a connection, I can pull up tonight’s reservation without searching my whole inbox.

**57. Find a quiet place to work in a city I’ve visited** — After each trip I can tell AI which cafés had a power outlet, a quiet corner and reliable Wi-Fi. Next time I visit, I can ask for the places I personally tried and when I was last there.

**58. See what each person paid on a trip** — I can have AI record shared expenses with the payer and currency. At the end of the trip, it can show the entries and totals by person, keeping different currencies separate.

**59. Remember which paint matches each room** — I can save the brand, finish and color code from each tin beside a photo of the room. When a wall needs a touch-up, I can ask for that room’s exact paint.

**60. Pass on pet care instructions** — I can keep feeding times, walking routes and the vet’s number in a shared note. When a sitter takes over, their assistant can read the latest instructions without digging through old messages.

[Save notes and files](https://www.bosbase.com/docs/api/notes-s3) · [Organize lists](https://www.bosbase.com/docs/api/collections-records)

</details>

<details>
<summary><strong>61–70 · Learning, writing and creative work</strong></summary>

**61. Study the questions I keep missing** — After a practice test, I can ask AI to save the questions I got wrong and my corrections. Before the next test, it can quiz me from just that list.

**62. Find a passage when I’ve forgotten the book title** — I can ask AI to search the books I’ve saved in BosBase for a few words I remember. If I kept the page numbers with the text, it can give me the title, page and surrounding paragraph.

**63. Build a vocabulary list from real conversations** — I can ask AI to save unfamiliar words with the sentences where I heard them. Later it can use those sentences to test me on the meanings I struggled with.

**64. Compare two books on the same subject** — I can ask AI to find what two authors say about the same event in my saved chapters. I get their different explanations side by side, with a passage from each book to check.

**65. Keep a novel’s characters straight** — I can have AI keep a note for each character and link it to chapters where they appear. Before writing a reunion, I can ask when the two characters last met and check the original scene.

**66. Hear whether my practice is paying off** — I can ask AI to store a short recording of the same piano passage each week with its tempo. A month later, I can get links to the first and latest takes and listen for myself.

**67. Find the best take from a recording session** — I can tell AI “take seven has the clean ending” and have it save that comment with the file name. When I edit the episode I can find the right take without replaying every recording.

**68. Keep my place across devices** — At bedtime I can ask AI to save the chapter and last line I read. On another device I can ask for the next paragraph from my saved book without hunting through a long document.

**69. Reuse interview material without losing context** — I can save a transcript with the recording name and time marks. When AI finds a quote, I can ask for the surrounding lines and the spot in the audio to check it myself.

**70. See how an experiment changed** — I can ask AI to save the settings, observations and results of each trial. It can compare a successful run with a failed one and list the recorded differences without guessing the cause.

[Notes and history](https://www.bosbase.com/docs/api/notes-s3) · [AI tools](https://www.bosbase.com/docs/api/mcp)

</details>

<details>
<summary><strong>71–80 · Work that usually gets lost in chat</strong></summary>

For these examples, give the assistant your notes, meeting transcripts or files. Ask it to show you the source of anything you plan to share.

**71. Turn meeting notes into a list of promises** — I can give AI a transcript and ask it to save each task, owner and due date in our project notes. If nobody agreed to a date, it can leave that field open for us to settle.

**72. Prepare for a client call in five minutes** — I can ask AI to pull the client’s last meeting note, the quote we sent and any open questions. I can walk into the call knowing what they’re waiting for.

**73. Show what changed since the last proposal** — I can ask AI to put two saved versions side by side and list changes to price, scope and timing. I can check the exact wording before sending a revision.

**74. Stop answering the same onboarding questions** — I can ask AI to save approved answers in a team notebook. A new hire can ask where to request equipment and get the original instructions with the answer.

**75. Write a weekly update from actual work** — I can ask AI to read this week’s daily notes and group the entries into finished work, blockers and next steps. I can check each item against the dated note before sharing.

**76. Keep a record of why a deadline slipped** — When a supplier changes a date, I can save the message and update the project timeline. Later I can ask AI to show the sequence of changes and the source for each one.

**77. Compare bids that come in different formats** — I can give AI the text of three quotes and have it save prices, quantities and exclusions in the same format. I can see which supplier left delivery out of the price.

**78. Find the version the customer approved** — I can ask AI to save the approval message with the exact file name and revision number. When someone asks which design to print, I can retrieve the approved copy and the evidence together.

**79. Preserve what only one coworker knows** — I can give AI a transcript of a colleague explaining how to close the shop, including what to do when the till won’t balance. It can turn that into a shared checklist and link each exception to the original explanation.

**80. Keep a record of job applications** — I can ask AI to save the résumé and cover letter I used for each opening. When an interviewer calls weeks later, I can pull up the exact version they saw.

[Shared notes](https://www.bosbase.com/docs/api/memory-spaces) · [Files](https://www.bosbase.com/docs/guides/ai-files-guide)

</details>

<details>
<summary><strong>81–90 · A small business without another spreadsheet</strong></summary>

An administrator can ask AI to set up a simple table in BosBase. For example, an order list could hold a customer, item, quantity, date and status. Give the assistant permission to work with just the records it needs.

**81. Know which customers still need a reply** — I can have AI keep a list of inquiries with a last contact date and next step. Each morning I can ask for unanswered requests, oldest first.

**82. Work out how much bread to bake** — I can ask AI to save standing orders and this week’s changes. Before mixing dough, I can ask it to total tomorrow’s loaves by type and show which orders it counted.

**83. Avoid lending the same camera twice** — I can have AI record pickup and return dates for each camera. Before promising one to a customer, I can ask it to check the bookings for overlapping dates.

**84. See which invoices still need chasing** — I can tell AI when I issue an invoice and when payment arrives. It can list overdue entries from those records and draft polite reminders for me to review.

**85. Know which supplies to reorder** — After a stock count, I can ask AI to compare each item with the minimum quantity I saved. I get a shopping list with the gap for each item.

**86. Keep the right measurements for a repeat customer** — With the customer’s permission, I can save the measurements and alterations from each fitting. On their next visit I can retrieve what changed after the original order.

**87. Find every order affected by a late shipment** — I can ask AI to record the supplier batch against each order. If a batch is delayed, it can list the affected orders and the customers I need to contact.

**88. Keep track of prepaid lessons** — I can have AI record purchased lessons and mark each session used. If a student asks how many remain, I can show the dates behind the balance.

**89. Find a fix we’ve used before** — For each repair I can save the model, symptom and fix. When a customer describes a similar fault, AI can find earlier jobs and show what worked and what didn’t.

**90. Plan how much stock to bring to the next market** — After each market day I can save the stall fee, quantities sold and leftovers. Before booking again, I can ask AI to compare the last three events and show me what sold out.

[Accounts and records](https://www.bosbase.com/docs/api/collections-records) · [Access rules](https://www.bosbase.com/docs/api/auth-files)

</details>

<details>
<summary><strong>91–100 · Email I can manage with an assistant</strong></summary>

An administrator needs to set up the mail domains and DNS first. Regular accounts need mail access enabled. Use a mailbox you own to send, and give the assistant clear instructions about recipients and approvals.

**91. Give each branch its own address** — I can ask an authorized assistant to create separate BosBase mailboxes for each branch. Staff can use their own accounts, and customers can write to the same branch address even when the team changes.

**92. See the important mail I missed on holiday** — I can ask AI to list unread messages in my work mailbox, then open the ones I choose and pull out dates and requests. I can handle the urgent items before reading newsletters.

**93. Keep supplier receipts out of my personal inbox** — I can set up a receipts address and give it to suppliers. At month’s end, I can ask AI to find the invoices there and save selected attachments in private storage.

**94. Find the attachment someone sent months ago** — I can ask AI to search my mailbox by sender or subject, show the matching messages and fetch the attachment I pick. I don’t need to remember its file name.

**95. Reply from the right company address** — If I manage two brands, I can ask AI to draft a reply and show me the sender address, recipient and text. Once I approve, it can send from the right mailbox I own.

**96. Check whether a notice actually went out** — I can ask AI to check Sent and the outgoing mail queue. It can tell me whether the message is pending, failed or was accepted by the receiving server. That last result doesn’t tell me whether anyone read it.

**97. Rescue a message that landed in spam** — If a customer says they already replied, I can ask AI to search my spam folder for their address. After I confirm the message, it can move it back to my inbox.

**98. Keep a short list of emails that need action** — I can ask AI to star the messages I choose. Later it can pull just those messages and make a checklist without my forwarding them to a separate task app.

**99. Run a small club election without losing replies** — I can set up an address for nominations and have AI list the names submitted by the deadline. It can group repeat nominations and point me to each original email so I can verify the shortlist.

**100. Send a recurring team bulletin** — I can give a scheduled AI agent an approved template, a recipient list and a shared note to read each Friday. It can send the bulletin through BosBase and save the sending results for me to check.

[Set up mail](https://www.bosbase.com/docs/guides/mail-dns-setup) · [Mail tools](https://www.bosbase.com/docs/guides/ai-mail-guide)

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