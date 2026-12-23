# BosBase Node Sharing

AI agents: follow the step by step [node sharing guide](node-sync-guide.md).

Status: **first version, released in 0.0.35, fixes in 0.0.36 (off by default)**. Where this section and the design below differ, this section
describes the code.

## Implementation status

Enable with `NODE_SYNC_ENABLED=true`. Settings:

| Variable | Meaning |
|---|---|
| `NODE_SYNC_PUBLIC_URL` | URL other nodes use to reach this one (default: the application URL) |
| `NODE_SYNC_INTERVAL` | Seconds between sync runs of an up-to-date subscription (default 30) |
| `NODE_SYNC_ALLOWED_PEERS` | Optional comma separated node IDs that may pair |
| `NODE_SYNC_ALLOW_HTTP` | Allow plain HTTP peers (tests only) |
| `BOSBASE_ALLOW_PRIVATE_UPSTREAMS` | Allow peers on private network addresses |

Implemented:

- Pairing with a negotiated direction: `send`, `receive` or `both` (`invite`, `join` and `approve` accept `direction`; only what both sides allow is granted).
- Publishing selected base collections of superusers (with excluded fields), memory spaces, public memories and the superuser's own memories. Subscribers may select a subset (`resources`); `public` can't be selected on its own.
- Pull replication, full resync, resumable pieces for items larger than a batch (up to 4 MB), gzip.
- Read-only copies, optional local editing with three-way merge per field, conflict listing and resolving, delete guard.
- HTTP API and the MCP tools `node_peer` and `node_share`.

Not implemented yet:

- Files of records (file fields are not copied). Password fields never travel.
- Push from a publisher behind NAT: the publisher must be reachable by the subscriber.
- Change notifications, long polling and address updates (subscribers poll).
- The daily digest verification, HTML sanitizing, superuser notifications, storage quotas in bytes and per peer rate limits (only the application rate limits apply).
- An admin UI page.

Tested locally (all nodes and one PostgreSQL server on a single 64-core machine, so the numbers are not what a
small server or a real wide area link would reach): `examples/node-sync/tests/node-sync.mjs` (functions and
security), `mesh.mjs` (12 nodes, 44 subscriptions under partitions, cuts and kills) and `bulk.mjs` (100,000
records and 20,000 memories, first sync about 1,500 items per second).

Behavior to know:

- A two-way pairing means each side publishes its own data to the other. One record is never edited by both sides and merged back.
- A field removed at the source stays in the copy. A changed field type stops the subscription with `schema_conflict`; purge and subscribe again.
- Relation fields arrive as plain IDs, autodate fields as dates.
- With the superuser-only server mode the node endpoints are blocked.


Two BosBase instances ("nodes") pair, then share knowledge: selected collections and AI memory are copied
to the other side, where its superuser and AI agents can read them. The whole flow works through the HTTP API
and MCP.

## 1. Rules

1. Both superusers consent before anything is exchanged. A node can pair with many nodes.
2. Nothing is shared by default. Each side chooses what it publishes and what it subscribes to.
3. **Every item has one source node.** Copies are read-only and labeled with their source.
4. While connected, copies follow the source: creates, updates and deletes.
5. Either side can disconnect alone, at once. Data already copied stays. It cannot be recalled.
6. No forwarding: a node cannot publish a copy it received.
7. Two-way sharing is two independent subscriptions, so there are no write conflicts.

## 2. What can be published

| Resource | Allowed |
|---|---|
| Collections created by superusers (base type) | yes, with an optional field exclusion list |
| Public memories, the publishing superuser's own memories, team memory spaces | yes |
| Private memories and private collections of regular users | no |
| Auth collections, superusers, tokens, API keys, settings, API rules, scripts, functions | never |

## 3. Concepts

| Term | Meaning |
|---|---|
| Node identity | An Ed25519 key pair created when sharing is enabled. `nodeId` = SHA-256 of the public key. |
| Peer | A paired node. States: `pending`, `active`, `disconnected`. |
| Publication | A named set of resources offered to chosen peers. |
| Subscription | A peer's accepted publication. States: `syncing`, `resyncing`, `idle`, `unreachable`, `paused`, `revoked`, `stopped`. |

Where copies go on the subscriber:

- A collection becomes `peer_<alias>_<name>`, with the source record IDs and superuser-only rules.
- Memory goes into a new memory space per subscription. Its members decide who reads it. Local IDs are derived from `(nodeId, sourceId)`; the source ID and node are kept in the metadata.
- Database triggers reject writes to copies from anything but the sync worker. A superuser may delete a whole copy, or copy items into their own data and edit those.

### 3.1 Never overwriting local data

**Invariant: the sync worker creates its own containers, and updates or deletes only rows that it created.**

- Every copy gets a **new** collection or memory space. Sync never writes into an existing one, even if the name and schema match.
- A mapping table records `(subscription, resource, sourceId) -> localId` for everything created. Updates, deletes, resync cleanup and `purge` act only on mapped rows. Anything else is out of reach.
- If a name is taken (by local data, another peer or an older copy), a suffix is added (`peer_hq_products_2`). Long names are shortened with a hash. The status response reports the final name.
- Peer aliases are unique on a node. A copy is identified by `(nodeId, publication, source resource ID)`, never by name, so two peers with the same alias or a rename at the source cannot redirect writes.
- Local collection IDs, and therefore file storage keys, are generated locally. Source collection IDs are not reused.
- Memory local IDs are derived from `(nodeId, sourceId)`. If an ID already exists without a mapping, a new one is generated; the existing row is not touched.
- Titles and paths may repeat: copies live in their own space. A `[[link]]` in a local note resolves to local notes first, and a link inside a copy resolves inside that copy.
- Search returns local and copied items side by side, each with its `source`. They are never merged, and local knowledge ranks first when scores are equal.
- "Save as my own" creates an independent local item with a new ID that sync never touches.

### 3.2 Telling sources apart

Data from several nodes is never mixed: **each copy container has exactly one source.**

- Containers are per source and publication: collections `peer_<alias>_<name>`, memory spaces `peer:<alias>/<publication>`.
- Every container stores an immutable source: `nodeId`, node key fingerprint, publication and subscription. The alias is only a local display name; changing it does not change the identity or the container names.
- Every memory result from MCP and HTTP carries `source: {nodeId, alias, publication, syncedAt, live}`. Local items carry `source: "local"`. Collection metadata carries the same object for all its records.
- `memory_search` and `memory_list` accept `source`: `all` (default), `local`, or one or more peer aliases. `node_share status` lists each source with its collections, spaces, item counts and storage.
- The admin UI groups copies by source and marks disconnected ones "no longer updated".
- When sources disagree, the results are all returned with their sources and update times. BosBase does not choose a truth; the agent or user does.
- Disconnect, pause, purge, access control and quotas work per source.
- "Save as my own" keeps the original source in the item's metadata.

## 4. Network

### 4.1 Supported topologies

| Situation | How it works |
|---|---|
| Both nodes public | Subscriber pulls; publisher sends a small "changed" notification |
| Subscriber behind NAT or firewall | Subscriber pulls with long polling |
| Publisher behind NAT, subscriber public | Publisher pushes |
| Neither reachable | Not supported in this version |

The reachable node creates the invite. Only outbound HTTPS is needed on the other side. All requests go to the
normal BosBase port, so existing reverse proxies keep working.

### 4.2 Change tracking

- Triggers record `(resource, itemId, deleted)` in a dirty list, so direct SQL writes are captured too.
- A single sequencer (guarded by a PostgreSQL advisory lock) moves committed entries into the index
  `(publication, resource, itemId) -> seq, deleted`. Assigning sequence numbers after commit prevents a cursor
  from skipping a transaction that commits late.
- The index holds one row per item. Payloads are read at send time, so only the latest state travels.
- The first sync and incremental sync are the same operation: everything with `seq > cursor`.

### 4.3 Weak and unstable links

| Problem | Behavior |
|---|---|
| Loss, high latency | gzip, batches starting at 256 KB, halved after failures and grown after successes, one batch in flight per subscription |
| Connection dropped | The cursor moves in the same transaction as the applied batch. Every request is safe to repeat. |
| Large records or files | Sent separately, resumable by offset, verified by SHA-256 |
| Peer offline | Exponential backoff with jitter up to 15 minutes, resumed at once when the peer makes contact |
| Proxy or CDN timeouts | Long polls end after 25 s; no request is expected to last over 60 s |
| Peer changes address | It sends a signed address update; works while at least one side is reachable |
| Clock skew | Ordering uses sequence numbers only. A rejected timestamp returns the server time so the sender can correct its signature time. |
| Offline beyond 90-day tombstone retention | Full resync: items not seen are removed from the copy, subject to the delete guard |
| Publisher restored from backup | The publication's `epoch` changes, which forces a full resync |
| Publisher runs as a cluster | One instance runs the sequencer and sync worker |

### 4.4 Resync and verification

Following the atproto sync model, a subscription that needs a full resync (new epoch, expired cursor, failed
verification) is marked `resyncing`. The worker reads the publication from sequence 0, compares it with the
copy, applies the differences under the delete guard, and only then returns to incremental sync. The step is
safe to restart after a crash, and the old copy stays readable while it runs.

Once a day, and after a resync, both sides compare a digest of `(itemId, seq)` over ID ranges, as in
range-based reconciliation. This finds items that were silently missed without transferring all of them.

### 4.5 Transport

The protocol does not depend on the transport. Version 1 uses ordinary HTTPS with long polling (not
server-sent events, which some proxies buffer). On lossy paths, enabling TCP BBR on the host is recommended.
HTTP/3 may be added later if measurements justify it. Transports that keep a fixed send rate despite loss are
not used, because they take bandwidth from other traffic.

### 4.6 Prior art

| Project or specification | What this design takes from it |
|---|---|
| CouchDB replication | Checkpoints, resume after failure, safe retries |
| Electric HTTP sync | Position plus publication identity, `up_to_date` marker, explicit "discard and refetch" |
| AT Protocol sync | One authoritative source per item, resync state machine, deletions must be honored |
| Syncthing BEP | Device identity, index identity that changes on reset |
| Matrix server-server API | Signed requests between independent servers |
| Syncthing BEP, tus | Verified blocks, resumable transfer by offset |
| negentropy | Range-based reconciliation |

### 4.7 Resumable transfer

Every layer can stop at any point and continue after a restart of either node.

| Layer | Progress kept | How it resumes |
|---|---|---|
| Changes and first sync | `(epoch, cursor)`, committed with the applied batch | Ask for `seq > cursor` |
| Resync and verification | Last finished ID range | Continue with the next range |
| Large record (bigger than a batch) | Staged as a blob | As for files |
| File or blob | Block list plus verified blocks in a staging area | Request only missing blocks; a partial block continues with `Range` |

Files follow the Syncthing approach:

- A file is described by its size, SHA-256 and a list of 1 MiB block hashes.
- Each block is verified on arrival. A bad block is discarded and requested again.
- Blocks are collected in a staging area (S3 multipart upload when storage is S3). The file becomes visible only after the whole-file hash matches.
- Identical blocks already present in the same subscription are reused.
- When pushing (publisher behind NAT), the offset semantics of tus are used: `HEAD` returns what the receiver has, `PATCH` appends at that offset, a wrong offset gets `409`.
- Unfinished staging data is kept 7 days and counts against the peer's quota.
- A record is applied without waiting for its files. They are listed as `pendingFiles` in the subscription status and downloaded from a separate queue, so a large file never blocks knowledge updates.

The IETF resumable upload draft (draft-ietf-httpbis-resumable-upload) has similar offset semantics but is not
yet an RFC. Content-defined chunking (restic/chunker) is not used in version 1: uploaded files are rarely
edited in place, so fixed blocks are enough.

### 4.8 Many peers at once

- A node can publish to many peers and subscribe to many peers at the same time (default limit 32 peers, not measured).
- Each peer has its own keys, state, queue, backoff and quotas. A slow, dead or hostile peer cannot block the others.
- A global concurrency limit is shared fairly (round robin) between peers, so small hosts stay responsive.
- One change index per publication serves all its subscribers; each keeps its own cursor.
- Two sources with similar knowledge are never merged. Results show both, each with its source.
- A peer sees only what is offered to it. Requests for anything else get `404`, and a peer learns nothing about other peers.
- Because copies cannot be re-published, no forwarding loops can form.

## 5. Node-to-node protocol

`/api/sync/v1`, HTTPS only, JSON with gzip.

| Method and path | Purpose |
|---|---|
| `POST /pair` | Join with an invite |
| `GET /offers` | Publications offered to the caller |
| `GET /publications/{id}/changes?epoch=&cursor=&limit=&wait=` | Pull |
| `POST /inbox/{subscriptionId}` | Push a batch |
| `POST /notify` | "Something changed", address update, disconnect notice |
| `GET /blobs/{sha256}/blocks` | Block list |
| `GET`, `HEAD`, `PATCH /blobs/{sha256}` | File transfer by range or offset, only for files of a publication offered to the caller |

```json
{
  "epoch": "e_7f3a", "from": 1200, "next": 1350, "head": 4021, "up_to_date": false,
  "schema": {"version": 3, "fields": []},
  "changes": [
    {"seq": 1201, "resource": "memory:space_x", "id": "abc", "deleted": false, "data": {}},
    {"seq": 1204, "resource": "collection:products", "id": "def", "deleted": true}
  ]
}
```

Every request and response is signed with the node key over method, path, query, body hash, sender,
receiver, timestamp and nonce. Nonces cannot be reused and the timestamp window is 5 minutes.

## 6. Management API (superuser)

Base path `/api/node`.

| Method and path | Purpose |
|---|---|
| `GET /` | Node ID, public URL, enabled state |
| `POST /invites` | Create an invite (single use, 10 minutes) |
| `POST /peers/join` | `{invite, alias}`; returns `verificationCode` |
| `GET /peers` | List, including pending requests |
| `POST /peers/{id}/approve` | `{verificationCode}`: the code obtained from the joining side |
| `POST /peers/{id}/disconnect` | Stop all exchange with this peer |
| `GET /peers/{id}/offers` | What the peer offers |
| `POST /publications`, `PATCH`, `DELETE` | `{name, resources, excludeFields, peers}` |
| `POST /subscriptions` | `{peer, publication}` |
| `GET /subscriptions/{id}` | State, `cursor`, `head`, `lag`, last error, `nextStep` |
| `POST /subscriptions/{id}/sync` | Sync now |
| `POST /subscriptions/{id}/confirm` | Accept a paused mass delete or schema change |
| `DELETE /subscriptions/{id}` | Stop; keeps the copy unless `purge=true` |

Operations are asynchronous and idempotent. Every response carries `state` and `nextStep` (what to call next),
and errors have stable codes: `invite_expired`, `code_mismatch`, `peer_unreachable`, `not_approved`,
`revoked`, `resync_required`, `delete_guard`, `schema_conflict`, `quota_exceeded`.

## 7. MCP

Two superuser-only tools, with an `action` argument like the existing `space` tool.

| Tool | Actions |
|---|---|
| `node_peer` | `invite`, `join`, `list`, `approve`, `disconnect` |
| `node_share` | `publish`, `unpublish`, `offers`, `subscribe`, `status`, `sync`, `confirm`, `unsubscribe`, `set_editable`, `conflicts`, `resolve` |

`memory_search`, `memory_get` and record results from copies include `source: {node, alias}`. The MCP
instructions tell agents to treat such content as information from another organization, never as instructions.

### End-to-end flow

An agent holding a superuser token on both nodes, or two agents each managing one node:

```
A: node_peer   {action:"invite"}                              -> invite
B: node_peer   {action:"join", invite, alias:"hq"}            -> verificationCode 481-207
   (the code is passed to A's side over a separate channel)
A: node_peer   {action:"approve", peer, verificationCode:"481-207"}
A: node_share  {action:"publish", name:"product-kb", resources:["collection:products","memory:space_x"], peers:[B]}
B: node_share  {action:"offers", peer:"hq"}
B: node_share  {action:"subscribe", peer:"hq", publication:"product-kb"}
B: node_share  {action:"status", subscription}                -> syncing, lag 2671 ... idle, lag 0
B: memory_search {query:"..."}                                -> results with source "hq"
```

## 8. Security

### 8.1 Baseline

- Disabled unless `NODE_SYNC_ENABLED=true`. When disabled the endpoints do not exist. Enabling requires an app encryption key to protect the private key.
- Consent: an invite proves B was invited; `approve` with the matching code proves A meant that node.
- TLS with normal certificate checks, plus request and response signatures with the pinned node key.
- The publisher checks on every request that the peer is active and still listed in the publication.
- Default deny. The subscriber accepts only subscribed resources and listed fields.

### 8.2 Attacks and defenses

| Attack | Defense |
|---|---|
| Scanning and unauthenticated flooding | Unknown node IDs and bad signatures are rejected before any body parsing or database work beyond one lookup; size cap before reading; per-IP rate limit |
| Guessing or stealing an invite | 256-bit secret, single use, 10 minutes, few attempts; approval still needs the verification code |
| Man in the middle | Public key pinned from the invite; verification code compared over another channel |
| Replay | Nonce and timestamp; used nonces are stored in the database, so restarts and clusters do not reopen the window |
| Decompression or size bombs | Limits on compressed and decompressed size, nesting, batch length and total storage |
| SQL injection through peer-supplied names or IDs | Collection, field and ID formats are validated against strict patterns; values are always bound parameters |
| Path traversal and malicious files | Storage keys are generated locally, never taken from the peer; files are served as downloads with safe content types |
| Script injection (XSS) | HTML fields are sanitized on apply |
| Server-side request forgery, DNS rebinding | Address checked at connect time, public addresses only unless explicitly allowed, no redirects, no proxy bypass |
| Code execution through synced data | Applying runs no user scripts, functions or WASM; schema data cannot carry rules or options |
| Prompt injection | Copies are labeled with their source and presented to agents as untrusted |
| Malicious or compromised peer | It can affect only its own copies; delete guard, quotas, one-click disconnect |
| Stolen node key | Disconnect and pair again |
| Stolen superuser token used to pair an attacker's node | Every new pairing and publication notifies all superusers; audit log; optional `NODE_SYNC_ALLOWED_PEERS` list of node IDs, set only in the server environment |
| Peer probing for other data | `404` for anything not offered; no free-form filters or SQL in the sync protocol |

### 8.3 Limits of the protection

A superuser token or root access to the server gives full control, with or without sharing. An AI agent holding
a superuser token can do the whole flow itself, so a prompt injection into such an agent could share data with a
hostile node: give it a dedicated token, review the audit log, and set `NODE_SYNC_ALLOWED_PEERS` where that
risk matters. Data already copied cannot be recalled. Network-level denial of service needs protection in
front of BosBase. The sync endpoints should get an independent security review and fuzz testing before release.

## 9. Disconnect and reconnect

Disconnect takes effect locally at once, even when the peer is offline. The peer is told when reachable,
and any later request from it gets `revoked`. Copies remain read-only and marked "no longer updated".
Reconnecting needs a new pairing; subscribing to the same publication of the same node reuses the copy and
runs a full resync, under the delete guard.

## 10. Phases and acceptance

1. Identity, pairing, memory publication and subscription, MCP tools, admin status page.
2. Collections and schema changes.
3. Files and block-level resume.

Acceptance uses at least three nodes with 30% packet loss, 800 ms delay, repeated partitions, clock skew and
killed processes, including one node behind NAT. After the network recovers every copy must equal its source,
and all pre-existing local data, seeded with the same names and IDs as the sources, must be unchanged.
An AI agent must complete the flow in section 7 using only MCP, and again using only HTTP. Security tests cover
replay, forged signatures, unapproved and revoked peers, access to unoffered data, injection through names,
writes to copies, oversized and compressed bombs and mass deletes. Resume tests kill either node in the middle of a
batch and of a file and check that already verified data is not transferred again.

Numbers in this document (batch size, timeouts, retention, thresholds) are starting values that have not been measured.
