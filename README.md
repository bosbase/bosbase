# BosBase

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](https://opensource.org/licenses/MIT)
[![Docker Image](https://img.shields.io/docker/pulls/bosbase/bosbase.svg)](https://hub.docker.com/r/bosbase/bosbase)

**BosBase is your digital brain for the AI era. Built to be operated entirely by AI agents.**

[![Watch the BosBase video on YouTube](https://img.youtube.com/vi/S6FWPP2gCWE/maxresdefault.jpg)](https://www.youtube.com/watch?v=S6FWPP2gCWE)

BosBase is open source and runs on your own server. Agents can manage knowledge, files, databases and email directly over HTTP or MCP. You decide what each agent can see, change and share.

[Quick start](#quick-start) · [Try the HTTP API](#let-an-ai-assistant-use-bosbase) · [100 everyday examples](#100-bosbase-use-cases) · [Self-hosting](#running-your-server) · [Website](https://www.bosbase.com) · [Video](https://www.youtube.com/watch?v=S6FWPP2gCWE)

## What can I do with BosBase?

| What you want to do | What you can ask your assistant to do |
| --- | --- |
| Take your family photos with you | “Save these pictures in private storage. Give me a temporary link so I can open the first one on my phone.” |
| Keep an Obsidian vault online | “Import these notes and attachments. Keep the folders and links, and skip any notes that already exist.” |
| Give several AI agents a shared memory | “Save the agreed budget in our team space. Before comparing quotes, check the limit we set.” |
| Work across time zones | “Post the draft in our shared notebook, link the footage and tell the editing team in our chat room what still needs work.” |
| Add chat and calls to your own app | “Build a team chat with groups, photos, read receipts, voice and video calls and push notifications on BosBase. Create the test users and try it with two agents.” |
| Listen to a book on the train | “Save the text of these chapters and my last reading position. Pick up from that paragraph on my phone.” |
| Manage mail for several businesses | “Check the support inboxes I manage. Group unanswered requests by company and draft replies for my review.” |

BosBase stores the material and controls access. Your assistant needs the right tools to read scanned pages, speak aloud or run on a schedule. To reach your files away from home, your device needs a secure connection to your server.

## Quick start

Choosing a backend? [Compare BosBase, PocketBase and Supabase](https://www.bosbase.com/docs/guides/bosbase-vs-pocketbase-vs-supabase) by database, hosting and agent workflow.

Already have an account? [Try saving a private note](#let-an-ai-assistant-use-bosbase). For a new installation, choose a server with a domain or a local trial.

### Install on a server with HTTPS

Use a Linux AMD64 server with root access and a domain pointing to it. Caddy needs ports 80 and 443. The default installation also binds port 25 for mail. If you already run a web or mail server, review the [deployment files](deploy/) before installing.

Replace the example domain and addresses. The installer uses the [published Docker image](https://hub.docker.com/r/bosbase/bosbase/tags), sets up Docker if needed, starts BosBase, PostgreSQL and Caddy, and creates the first superuser. Use `--no-firewall` if you manage firewall rules yourself.

```bash
git clone https://github.com/bosbase/bosbase.git
cd bosbase
sudo ./deploy/install.sh \
  --domain bosbase.example.com \
  --email admin@example.com \
  --admin-email admin@example.com
```

1. Open `https://bosbase.example.com/_/`. The installer prints the first login and saves it in `/opt/bosbase/credentials.txt`. Keep the file private and change the password after signing in.
2. Check `https://bosbase.example.com/api/health` for HTTP 200.
3. Open `/_/#/settings` and verify that the public URL matches your domain. BosBase uses it in verification and password reset emails. On first setup, `PB_APP_URL` can supply this value. Change it in the dashboard for an existing database.

<details>
<summary><strong>Try it locally with Docker Compose, without a domain</strong></summary>

This example uses Bash, Docker Compose v2 and OpenSSL. It runs the Linux AMD64 image, binds the app and S3 to the local machine and disables email. Use a new directory and keep the generated secrets for future starts.

```bash
mkdir bosbase-local && cd bosbase-local && (
  umask 077
  printf 'POSTGRES_PASSWORD=%s\nBS_ENCRYPTION_KEY=%s\n' \
    "$(openssl rand -hex 16)" "$(openssl rand -hex 16)" > .env
)
```

Save this as `compose.yaml` beside `.env`.

```yaml
services:
  db:
    image: pgvector/pgvector:pg18
    environment:
      PGDATA: /var/lib/postgresql/data
      POSTGRES_DB: bosbase
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?}
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "bosbase"]
      interval: 3s
      timeout: 3s
      retries: 30
  bosbase:
    image: bosbase/bosbase:0.0.15
    depends_on:
      db:
        condition: service_healthy
    environment:
      SASSPB_POSTGRES_URL: postgres://postgres:${POSTGRES_PASSWORD:?}@db:5432/bosbase?sslmode=disable
      BS_ENCRYPTION_KEY: ${BS_ENCRYPTION_KEY:?}
      PB_APP_URL: http://127.0.0.1:8090
      PB_SUPERUSER_ONLY: ${PB_SUPERUSER_ONLY:-false}
      S3_PUBLIC_ENDPOINT: http://127.0.0.1:9000
      MAIL_ENABLE: "false"
    ports:
      - "127.0.0.1:8090:8090"
      - "127.0.0.1:9000:9000"
    volumes:
      - files:/pb/pb_data
    healthcheck:
      test: ["CMD", "curl", "-fsS", "http://127.0.0.1:8090/api/health"]
      interval: 3s
      timeout: 3s
      retries: 30
volumes:
  pgdata:
  files:
```

Start the services, wait for the health check to succeed and create your first administrator once.

```bash
docker compose up -d --wait --wait-timeout 120
curl -fsS http://127.0.0.1:8090/api/health
read -rs -p 'New admin password: ' ADMIN_PASSWORD
printf '\n'
printf '%s\n' "$ADMIN_PASSWORD" | docker compose exec -T bosbase sh -c \
  'read -r pw && /pb/bosbase-lite superuser create admin@example.com "$pw" --encryptionEnv BS_ENCRYPTION_KEY'
unset ADMIN_PASSWORD
```

Sign in at [the local dashboard](http://127.0.0.1:8090/_/) as `admin@example.com`. Use `http://127.0.0.1:8090` as the base URL below. Stop with `docker compose stop` and resume with `docker compose up -d`. Keep both named volumes and the original `.env`.

</details>

## Let an AI assistant use BosBase

An assistant with HTTP access can sign in, save a note and read it back using three requests. The same requests work in a terminal. Use a **regular account** for personal work. A superuser can manage settings and access other users’ data.

### 1. Sign in

If you just installed BosBase, sign in to the dashboard as the superuser and create a record in **Collections → users** with an email and password. The example below uses that regular account, Bash, `curl` and `jq`. It assumes password login without a second factor. Replace `BASE` with your own site address, without a trailing slash.

```bash
BASE=https://bosbase.example.com
read -r -p 'User email: ' EMAIL
read -rs -p 'Password: ' PASSWORD
printf '\n'
BOSBASE_TOKEN=$(
  printf '%s' "$PASSWORD" | jq -Rs --arg email "$EMAIL" '{identity: $email, password: .}' |
    curl -fsS "$BASE/api/collections/users/auth-with-password" \
      -H 'Content-Type: application/json' --data-binary @- |
    jq -er '.token | select(type == "string" and length > 0)'
)
unset PASSWORD
```

If sign-in fails, check the [account’s sign-in methods](apidocs/api-reference/03-auth-files.md) before continuing. Give your assistant the base URL and token through its private settings. Use HTTPS outside your local machine. Keep passwords and tokens out of prompts, screenshots and source control.

### 2. Save a private note

```bash
curl -fsS -X PUT "$BASE/api/notes" \
  -H "Authorization: Bearer $BOSBASE_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"project":"weekend","path":"packing.md","mode":"create","content":"Rain jacket and phone charger"}'
```

Using `create` protects an existing note from being overwritten. If the note already exists, read it first.

### 3. Read it back

```bash
curl -fsS --get "$BASE/api/notes/read" \
  -H "Authorization: Bearer $BOSBASE_TOKEN" \
  --data-urlencode 'project=weekend' --data-urlencode 'path=packing.md' |
  jq -r '.content'
```

You should see `Rain jacket and phone charger`. To try this in a new chat, give an assistant with HTTP access the following instructions after configuring its credentials.

> Use the BosBase HTTP API at my configured base URL. Use my private Bearer token without displaying it. Read `GET /api/notes/read?project=weekend&path=packing.md` and tell me what to pack. If you can’t find the note, say so.

### What to try next

| Task | HTTP request |
| --- | --- |
| [Import a folder of notes](docs/obsidian-import-guide.md) | `POST /api/notes/import` |
| [Upload a file](docs/ai-file-storage-guide.md) | `POST /api/storage/objects` |
| [Get a fresh download link](apidocs/api-reference/13-notes-s3.md) | `GET /api/storage/objects/{id}` |
| [List shared spaces](apidocs/api-reference/11-memory-spaces.md) | `GET /api/memory/spaces` |
| [Read a mailbox](docs/ai-mail-guide.md) | `GET /api/mail/messages` |
| [Read records from a collection](apidocs/api-reference/02-collections-records.md) | `GET /api/collections/{collection}/records` |

**For AI agents.** A playbook for an agent that has to deploy, operate and build on BosBase (install, PostgreSQL 18 upgrade, TURN for calls, chat apps, checks): [docs/ai-agent-guide.md](docs/ai-agent-guide.md).

**Optional MCP connection.** If your assistant supports [Model Context Protocol](docs/mcp-guide.md), connect it to `https://bosbase.example.com/api/mcp` with Streamable HTTP and the same Bearer token. It can discover tools for memory, notes, files, mail and chat. If you work in this repository, you can also point a coding assistant to the [BosBase skill](.claude/skills/bosbase/SKILL.md).

[View the BosBase MCP server on Glama](https://glama.ai/mcp/servers/bosbase/bosbase) or [connect Claude Code to BosBase](https://www.bosbase.com/docs/guides/claude-code-memory) and verify that a new session can retrieve a saved project decision.

## For app developers

- **Data and accounts.** Create collections, relations and views in the dashboard. Filter, sort, paginate and expand related records over HTTP. Set separate rules for listing, viewing, creating, updating and deleting records. Test them with a regular account because superusers bypass collection rules. When you open [private tables](docs/user-collections.md) (`PB_USER_COLLECTIONS=true`), every regular user can also create tables of their own, store an AI agent's data in them, and share them (read or write) with other users, within limits that superusers set per user or for everybody.
- **Live updates.** Subscribe to permitted record changes with [Server-Sent Events](apidocs/api-reference/07-sse.md) or exchange messages on [WebSocket topics](apidocs/api-reference/08-websocket.md). Running agents can use [chat rooms](apidocs/api-reference/12-chat-accounts.md) to coordinate.
- **Chat, calls and push.** Build WhatsApp-style apps for people and agents: one to one and group chats with read receipts, announcements, end to end encrypted chats, publish / subscribe [channels](docs/im-channels.md), voice and video calls with TURN (off until `CALLS_AUDIO_ENABLED` / `CALLS_VIDEO_ENABLED` are set), and [offline push](docs/im-push.md) through Web Push or webhooks. Users can ask for [chat requests](docs/im-chat-requests.md): strangers send a request and chat after it is accepted (off by default). A [support chat](docs/im-support.md) for your website is one script tag: any AI you run, logged in as a BosBase user, answers the visitors. Start with the [instant messaging guide](docs/im-guide.md) and the [API reference](apidocs/api-reference/15-instant-messaging.md); the `im_*` MCP tools cover the same features. A [task queue](docs/im-tasks.md) gives each piece of work to exactly one agent, with leases, retries and results. [Agents work together](docs/im-collaboration.md) with agent cards, addressed messages, ask and wait, a one call catch up, holds and a loop guard.
- **Your other systems and AI agents.** Let the users of an existing system use BosBase as themselves: your backend exchanges an application key for a user token, or the browser sends the JWT of your identity provider (JWKS), and each user can have personal API keys so their AI agents act on their behalf over HTTP and MCP. See [SSO and API keys](docs/sso-integration.md).
- **Search and models.** Search memory by keyword without a model provider. Configure embeddings for semantic search. Store vectors in pgvector, retrieve passages from [documents](apidocs/api-reference/05-ai-vector-llm.md) or use the [LLM relay](apidocs/api-reference/10-storage-llm-diagnostics.md) to manage model connections and usage.
- **Sharing between instances.** Two BosBase servers can pair, with the consent of both superusers, and copy selected collections and AI memory to each other (off until `NODE_SYNC_ENABLED=true`). AI agents do it over MCP or HTTP: [node sharing guide](docs/node-sync-guide.md).
- **Automation.** Use [batch operations, scheduled jobs and logs](apidocs/api-reference/04-system-http.md). Python functions and WebAssembly are optional. The [runtime guide](apidocs/api-reference/06-runtime-ops.md) also covers the built-in cache and Redis integration.

## Running your server

The installer keeps its configuration in `/opt/bosbase`. Open the profile menu in the dashboard to choose built-in storage and mail or configure an external provider.

| Setting | What it changes |
| --- | --- |
| `PB_SUPERUSER_ONLY=false` | Normal access rules apply. Set it to `true` to restrict use to superusers and block self-registration, regular sessions and anonymous data access. Switch back to restore the previous rules. |
| `PB_ADMIN_ONLY_REGISTRATION=false` | Anyone allowed by the collection rules can register. Set it to `true` to close the sign-up channels (record create and OAuth2 sign-up): only superusers can create regular users. Sign-in and data access do not change. |
| `PB_DASHBOARD_ENABLED=true` | Serves the admin dashboard (`/_/`), where only superusers can sign in. Set it to `false` to stop serving it (`/_/` answers 404); the API, MCP and CLI keep working. |
| `MAIL_USER_ACCESS=false` | Mailbox access starts with superusers. Set it to `true` to let regular users work with their own mailboxes. |
| `MAIL_MAX_ADDRESSES=10` | Mailboxes a regular user can create. Set it to `1` for one mailbox per user (`name@your-domain`). Names are unique, and names such as `admin`, `support` or anything with your brand are on an exclusion list (table `_mail_reserved`) that superusers edit with the API or the MCP tool `mail_reserved`. |
| `PB_USER_COLLECTIONS=false` | Set it to `true` to let every regular user create [private tables](docs/user-collections.md) (`<prefix><name>`) that only they, and the users they share them with, can use. Limits (tables, fields, shares, records, storage) come from `PB_USER_COLLECTIONS_MAX`, `PB_USER_COLLECTION_MAX_FIELDS`, `PB_USER_COLLECTION_MAX_SHARES`, `PB_USER_COLLECTION_MAX_RECORDS`, `PB_USER_STORAGE_MB`, and superusers override them per user. |
| `IM_CHAT_APPROVAL_DEFAULT=false` | Set it to `true` to make users ask strangers for a [chat request](docs/im-chat-requests.md) before a chat starts. Each user can choose their own setting, which wins. |
| `MAIL_ENABLE=true` | Runs the built-in mail service in the server deployment. Public delivery needs port 25 and [mail DNS records](docs/mail-dns-setup.md). External SMTP is also available for application emails. |
| `S3_PUBLIC_ENDPOINT` | The address clients use for built-in object storage. With Caddy this is your site URL. Files start private. Anyone with a temporary link can use it until it expires. |
| `FUNCTIONS_ENABLE=false` and `WASM_ENABLE=false` | Keep optional runtimes off unless you need them. The installer’s `--full` option enables both on a new installation. |

Before switching on [superuser-only mode](https://www.bosbase.com/docs/guides/environment-variables#superuser-only-mode), verify that you can log in as a superuser. It also suspends ordinary S3 keys and anonymous access to public objects on the built-in server. It does not revoke administrator credentials or change third-party storage policies.

To apply a change, check that the variable appears under the BosBase service’s `environment` in `docker-compose.yml`, set its value in `.env` and recreate the container. For example, the mapping for restricted access is `PB_SUPERUSER_ONLY: ${PB_SUPERUSER_ONLY:-false}`. On older installations, add any missing mappings first.

```bash
cd /opt/bosbase
sudo docker compose up -d --no-deps --force-recreate --wait bosbase
sudo docker compose ps
```

### Back up before updating

Run the backup first and verify the archive before starting the update. `update.sh` uses the image tag in `.env` unless you pass a version. It also prunes dangling Docker images on the host.

```bash
cd /opt/bosbase
sudo ./backup.sh
sudo ./update.sh
```

Keep a private copy of the backup off the server. It includes the PostgreSQL dump, local files, mail, hooks and configuration. **Preserve the original 32-character `BS_ENCRYPTION_KEY`.** You need it to decrypt saved secrets after a restore. Back up external storage separately.

## 100 BosBase use cases

[Browse all 100 examples online](https://www.bosbase.com/docs/use-cases) or expand a group below. Each example describes a task you can ask a connected assistant to do.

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

[Try the HTTP API](#let-an-ai-assistant-use-bosbase) · [Install BosBase](https://www.bosbase.com/docs/quickstart)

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

## Project

[Report an issue](https://github.com/bosbase/bosbase/issues) · [Contribute](CONTRIBUTING.md) · [Contact support](mailto:support@bosbase.com)

BosBase is built on [PocketBase](https://pocketbase.io/) and released under the [MIT License](LICENSE).
