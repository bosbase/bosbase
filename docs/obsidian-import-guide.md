# Move your Obsidian vault to BosBase and reach it from anywhere

This guide shows how to import a whole Obsidian vault into BosBase so that you (and your AI agents) can read, search
and extend it from any device on the internet. Every BosBase user gets a **private** vault: other users can't see
your notes, superusers excepted.

What you get after the import:

- your folders, notes, `[[wikilinks]]`, backlinks, `#tags` and frontmatter properties, with the same relative paths;
- semantic and keyword search, a graph view, and AI-suggested links between related notes;
- access over HTTPS from any MCP client (Claude Code, Claude Desktop, Cursor...) or the HTTP API.

## 1. Prerequisites

1. A BosBase server reachable from the internet over HTTPS (a domain and a reverse proxy or load balancer with TLS,
   forwarding to port 8090). Without this the vault is only reachable from the machine running BosBase.
2. A BosBase user account (ask the administrator or sign up) and its token:

   ```sh
   curl -X POST https://your-host/api/collections/users/auth-with-password \
     -H 'Content-Type: application/json' -d '{"identity":"me@example.com","password":"..."}'
   # the response contains "token"
   ```

3. Optional but recommended: the administrator configures an **embedding provider** (see
   [the MCP guide](mcp-guide.md#4-embedding-providers-superusers)). Without one the notes are still imported and found
   with keyword search, and the semantic search and the link suggestions are limited.

## 2. Connect your AI agent

Claude Code:

```sh
claude mcp add --transport http bosbase https://your-host/api/mcp \
  --header "Authorization: Bearer <token>"
```

Other clients: use the `mcp.json` snippet of [the MCP guide](mcp-guide.md#13-connect). The agent must also be able to
read the vault folder on your machine (Claude Code does it from the folder where it runs).

## 3. Import the vault with the AI agent

Open your AI agent in the folder of the vault and give it this instruction:

> Import this Obsidian vault into BosBase with the `note_import` tool, project name "vault".
> Read every `.md` file, keep its path relative to the vault root as `path` and its text as `content`.
> Skip the `.obsidian` folder, the `.trash` folder and every file that isn't markdown.
> Send the notes in batches of about 100, and check the per-note `status` of each result: retry the `failed` ones.
> When all the batches are done, run `note_graph` and report the orphan notes and the hubs, then run
> `knowledge_suggest_links` with `apply: true` to connect related notes.

Things to know:

- Attachments: see section 4. A call accepts up to **200 notes or 16MB**; the agent calls it again for the next batch. Links between notes are
  resolved whatever the order and across batches, so a note can link to a note imported later.
- **Re-importing is safe**: unchanged notes are reported as `unchanged`; changed notes are updated (the previous version
  is kept in the version history). Use `onConflict: "skip"` to keep the notes already in BosBase.
- A note that fails (too big: the limit is 100000 bytes of content, invalid path...) is reported with its error and never
  stops the batch.
- Frontmatter properties and `#tags` are kept. Daily notes are normal notes under their path.

### Without an AI agent (HTTP API)

```sh
curl -X POST https://your-host/api/notes/import \
  -H "Authorization: <token>" -H 'Content-Type: application/json' \
  -d '{"project":"vault","notes":[
        {"path":"projects/a.md","content":"# A\nSee [[B]] #idea"},
        {"path":"B.md","content":"---\nstatus: done\n---\n# B"}
      ]}'
```

The response lists `created`, `updated`, `unchanged`, `skipped`, `failed` and the status of every note. Write a small
script that walks the vault folder and posts the notes in batches the same way.

## 4. Attachments (images, PDFs, audio...)

`note_import` imports markdown only. The attachments are imported with `note_attachment_import`, which stores them in
the file storage of your account (the built-in S3 server by default) under `notes/<project>/<vault relative path>`.
Add this to the instruction of section 3, **before** importing the notes:

> Import the attachments of the vault first: every file that isn't a `.md` note, skipping the `.obsidian` folder.
> Use `note_attachment_import` with the same project name, `public: true`, the vault relative paths and the file
> content in base64, in batches of up to 40 files / 24MB. Check the per-file `status`.
> Then import the notes with `note_import` and `rewriteAttachments: true`.

What happens:

- Re-importing is safe: unchanged files are reported as `unchanged` and changed files are updated in place.
- With `public: true` the attachments of the project become readable by **anybody with the link** (read-only, no
  login, CDN style, see the [AI guide for files](ai-file-storage-guide.md)). That is what makes the images of a note
  display from anywhere. Without it they stay private: you and your agent can read them with `storage_objects`, but
  the notes can't show them to browsers without your token.
- With `rewriteAttachments: true`, `note_import` replaces the references to the public attachments of the project:
  `![[image.png]]`, `![[image.png|300]]`, `![[folder/image.png|alt text]]`, `![alt](assets/image.png)` (relative to
  the note, URL-encoded names such as `My%20image.png` included) become `![alt](https://.../image.png)`, and
  `[[doc.pdf]]` / `![[doc.pdf]]` become `[doc.pdf](https://.../doc.pdf)`. Links to notes, external URLs and the text
  inside code blocks are never changed. The response lists the `unresolvedAttachments` it could not find (for example
  files that were not imported, or two attachments with the same name in different folders referenced by name only).
- Without `rewriteAttachments` the notes are stored exactly as they are in Obsidian.
- A file larger than 20MB is refused: upload it with `storage_presign_upload` instead.
- Only the built-in S3 server can make files public. If the default provider of the account is a third party
  storage, the call reports a `publicError` and the files stay as they are.

Over HTTP, `POST /api/notes/attachments` takes the same body (see the [API reference](../apidocs/api-reference/13-notes-s3.md)).

## 5. Use the vault from anywhere

From any machine, install the MCP connection of section 2 and ask your agent, for example:

- "Search my vault for notes about the Q3 roadmap" (`knowledge_associate`, `note_list`)
- "Read `projects/a.md` and list its backlinks" (`note_read`, `note_backlinks`)
- "Add a daily note for today and link it to the project notes" (`note_write`)
- "Which notes are orphans and what should they link to?" (`note_graph`, `knowledge_suggest_links`)

The same operations exist over HTTP under `/api/notes` (see the [API reference](../apidocs/api-reference/13-notes-s3.md)).
Use a long-lived token for an agent (see [the MCP guide](mcp-guide.md#12-get-a-token)) and keep it secret: anybody with
the token can read and change your vault.

## 6. Keep the vault in sync

Obsidian remains your editor. To push the changes later, run the same import instruction again: only the changed
notes are written. Notes deleted in Obsidian are **not** deleted in BosBase by an import; ask the agent to compare the
paths (`note_list`) with the vault and call `note_delete` for the notes you removed.

## Privacy and limits

- The notes are stored in the PostgreSQL database of the BosBase server and are only visible to your user.
- Content sent to the embedding provider leaves your server: choose a provider you trust, or a local one (Ollama,
  vLLM) if the notes must not leave your infrastructure.
- 200 notes / 16MB per `note_import` call, 100000 bytes of content per note.
