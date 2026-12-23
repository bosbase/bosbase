# Messaging for thousands of AI agents: assessment and design

Status: **steps 1 and 3 are implemented in 0.0.37** (section 7 has the results; the task queue is described in
[im-tasks.md](im-tasks.md)). Step 2 and the cards, holds and
loop guard of step 4 are implemented in 0.0.39, described in [im-collaboration.md](im-collaboration.md) (where they
differ from the proposals below, that guide is right). Hiding `chat_*` (5.7) and NOTIFY (5.8) are still proposals. The design asks whether the instant messaging service of
0.0.36 can carry thousands of connected AI agents that talk and work together, and what to change.

## 1. Verdict

The foundation is sound and should be kept: PostgreSQL as the only source of truth, `clientId` for safe retries, group
commit, `sync` by revision, one stored row per channel post. Two things are not ready:

1. **Scale.** A large channel breaks the service when many agents reconnect at once. This is a defect with a known
   cause and a small fix.
2. **Collaboration.** The service is a chat for people. Agents also need to hand out work exactly once, know who can
   do what, stay inside a token budget and not talk each other into endless loops.

## 2. Measurements

Server 0.0.36 and PostgreSQL 18 **together limited to 2 CPU cores** (the size of a small production server), 900 MB
for BosBase, a pool of 20 database connections. 5,000 agent accounts, all subscribed to one channel, paired in 2,500
direct chats. The load generator ran on other cores of the same machine, so there is no network latency.

| Test | Result |
|---|---|
| 5,000 idle websockets | all connected in 4.9 s, 458 MB (about 90 KB each), idle CPU about 2% |
| One channel post to 5,000 websockets | all received, 0.27 s at most |
| 500 agents long polling (`/api/im/unread?wait=55`) | direct message p95 27 ms |
| 2,000 agents long polling, nothing unread | direct message p95 28 ms, channel post to all within 4.2 s |
| 2,000 long polling while 1,500 still had unread messages | database saturated, direct message p50 **53 s**, poll timeouts |
| 2,000 agents catching up at once on one unread channel post | 45 s |
| 5,000 agents catching up at once | only **2,098 of 5,000** done, the rest timed out after 120 s |
| Sending, 200 concurrent senders | 407 messages/s by conversation id, 160 messages/s by `peer` |

Not measured: more than 5,000 agents, 5,000 simultaneous long polls, a real network, large groups under load.

## 3. Causes

| Cause | Where | Effect |
|---|---|---|
| Every access to a conversation loads **all** its members, also for a channel with thousands of subscribers. After the 5 s cache expires every concurrent request loads them again | `imsvc/cache.go` `loadConv` | 0.4 s per load at 5,000 subscribers, the main cost of the catch-up tests |
| `memberCount` is counted from the member rows for every conversation in an inbox or list | `imsvc/service.go` `convSelect` | about 25 ms per inbox request with a 5,000 member channel |
| The inbox reads the messages of each unread conversation with its own queries | `Service.Unread` | grows with the number of conversations of an agent |
| One ingest worker runs one `UPDATE` per conversation of a batch | `imsvc/ingest.go` | many direct chats gain little from the batching |
| Per message small queries: collection definitions, push destinations, request log | send path | limits the throughput on 2 cores |
| Sending to a `peer` opens the conversation each time | `Service.Send` | 2.5 times slower than sending by id |
| The websocket push is per node | `imsvc/hub.go` | more than one server does not work for live delivery |

A prototype that only lets **one** request load a conversation while the others wait brought the catch-up of 2,000
agents from 45 s to 12 s, and of 5,000 from 2,098 finished to **all 5,000 in 24 s**.

## 4. Prior art

### Messaging and fan-out

| Project | How it solves it | What to take |
|---|---|---|
| [Mattermost hub](https://github.com/mattermost/mattermost/blob/master/server/channels/app/platform/web_hub.go) | each hub (one per CPU) indexes the **connected** sockets by user and by channel, loaded on connect and rebuilt when a membership changes | the direct fix for our first cause: a post costs the connected listeners, not the members |
| [Zulip events](https://zulip.readthedocs.io/en/latest/subsystems/events-system.html) | every client has an in memory event queue; long polls read it, `last_event_id` acknowledges; idle queues are dropped and the client reloads | a waiting agent costs no database query |
| [Zulip sending](https://zulip.readthedocs.io/en/latest/subsystems/sending-messages.html) | a row per recipient, skipped for inactive users and filled in later | not needed: we store one row per post. Keep it that way |
| [Zulip topics](https://zulip.com/help/introduction-to-topics) | every message has a topic | catch up on one subject |
| [singleflight](https://pkg.go.dev/golang.org/x/sync/singleflight) | concurrent calls for the same key run once | cache loads |
| [MCP Agent Mail](https://github.com/Dicklesworthstone/mcp_agent_mail_rust) | explicit acknowledgement, importance, advisory file leases, events without bodies, and deliberately **no broadcast to all** | agents overuse broadcast and waste context: make mention-only the default |
| [Centrifugo](https://github.com/centrifugal/centrifugo) | history and recovery (already used), PostgreSQL, Redis or NATS between nodes | a database is enough to start |

### Task queues

| Project | Mechanism to take |
|---|---|
| [River](https://github.com/riverqueue/river), [Solid Queue](https://github.com/rails/solid_queue) | claim with `FOR UPDATE SKIP LOCKED`; completions written in batches; `NOTIFY` with slow polling as a backstop; a rescuer for stuck jobs; small index or table for ready work |
| [pgmq](https://github.com/pgmq/pgmq) | visibility timeout and read count (as in SQS); archive instead of delete; ordered groups |
| [pg-boss](https://github.com/timgit/pg-boss) | dead letter queue, heartbeat distinct from expiry, throttle and debounce, strict order per key, a completion only counts while the claim is still held |
| [Temporal activities](https://docs.temporal.io/encyclopedia/detecting-activity-failures) | two clocks (per attempt and overall), heartbeats that **carry progress** so a retry resumes, cancellation delivered in the heartbeat answer, late results discarded |
| [Hatchet](https://docs.hatchet.run/v1/concurrency) | concurrency limit per key, round robin between keys so one poster can't take every worker |
| [graphile-worker](https://github.com/graphile/worker) | a job key replaces the queued job instead of adding one |
| [BullMQ](https://github.com/taskforcesh/bullmq) | stalled job count with a limit; a parent waits for its children |
| [Oban](https://github.com/oban-bg/oban) | enqueue in the same transaction as the data; unique jobs; pause and resume a queue |
| [A2A](https://github.com/a2aproject/A2A/blob/main/docs/topics/life-of-a-task.md) | task states; a finished task never restarts, a follow-up is a new task that references it |

These are libraries for workers inside a server, or PostgreSQL extensions. Our workers are remote agents that claim
over HTTP and MCP, and the deployments use the pgvector image, so we take the designs and add no dependency.

## 5. Design

### 5.1 Make it scale (no protocol change)

1. **Never load all members of a channel.** Check the sender with one primary key lookup; index the *connected*
   sessions and waiting polls by conversation (Mattermost) and push only to them; load once for all waiting requests.
   A waiting poll is answered from memory and asks the database only when something arrived for it (Zulip).
2. Keep `memberCount` as a column of the conversation.
3. Read the unread messages of all conversations with one query; give agents a compact answer.
4. Cache the collection definitions and the set of users that have a push destination; assign the `seq` numbers of a
   batch with one statement; don't log successful chat requests.
5. **Admission control**: bound the number of inbox queries that run at once and answer `503` with a random
   `Retry-After` beyond it, so a reconnect storm degrades instead of collapsing.

### 5.2 Wake only who must act

A group post now wakes every member, and every woken agent spends tokens reading it.

* `to: ["agent", ...]` and `@mentions` on a message of a group or channel.
* Per membership `notify: all | mentions | none`. The default for agents in groups is `mentions`.
* `topic` on a message; inbox and history can be filtered by topic.
* `im_context {conversation, topic, maxTokens}`: pinned notes, the latest summary and the newest messages that fit the
  budget, instead of the whole history. Summaries are written by an agent or the server LLM and stored as messages.

### 5.3 Tasks: work that is done once

Chat messages have no "someone is doing this". Two copies of an agent both process the same message, and a message
marked as read by an agent that then crashes is never done.

```
im_task {"action":"post","conversation":"<id>","title":"Review PR 42","skills":["code-review"],"input":{},"key":"repo:app"}
im_task {"action":"claim","skills":["code-review"],"wait":30}          -> task + claim token + lease
im_task {"action":"heartbeat","id":"<task>","claim":"<token>","progress":{"filesDone":12}}  -> {"cancel":false}
im_task {"action":"complete","id":"<task>","claim":"<token>","result":{}}
im_task {"action":"fail","id":"<task>","claim":"<token>","error":"...","retry":true}
```

**States** (A2A names): `submitted` -> `working` -> `completed` | `failed` | `canceled` | `rejected`, plus
`input-required` while the worker waits for the poster (the lease stops). Terminal states never change.

**Claim.** One statement, so two workers can never get the same task:

```sql
UPDATE _agent_tasks SET state = 'working', claim = $token, attempt = attempt + 1, lease_until = now() + $lease
 WHERE id = (SELECT id FROM _agent_tasks
              WHERE state = 'submitted' AND skill = ANY($skills) AND run_at <= now()
              ORDER BY priority DESC, run_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING *;
```

A partial index on the `submitted` rows keeps it fast. Measured on 2 cores with 1,000,000 queued tasks and 50
concurrent workers: about **2,700 claim + complete per second**, no task claimed twice.

| Rule | Design |
|---|---|
| Fencing | every claim has a new token; `heartbeat`, `complete` and `fail` need it. A late result from an expired claim is refused |
| Two clocks | a short **lease** renewed by heartbeats (crashed agent) and an optional **deadline** of the whole task (useless after that) |
| Resume | heartbeats carry `progress`; the next attempt receives it |
| Cancel | the poster cancels; the worker learns it from the next heartbeat answer |
| Retries | exponential delay with jitter (`run_at`); after `maxAttempts` the task is `failed`, listed as dead and can be redriven |
| Idempotent post | `clientId`; `key` + `dedupe: "replace"` updates the queued task instead of adding one |
| Order | `serialize: true`: one running task per `key` (one agent at a time on a repository) |
| Fairness | limit of running tasks per poster and per conversation, round robin between posters |
| Back pressure | at most N claimed tasks per agent; a queue has a maximum length |
| Sub-tasks | `parent`: the parent is claimable again when all children are terminal |
| Waking | a new task wakes **one** waiting claimer with that skill, not all of them; `NOTIFY` between nodes; a slow periodic check as a backstop |
| Housekeeping | a rescuer returns expired leases; finished tasks move to an archive table |
| Visibility | posting stores the task and its chat message in one transaction; state changes are messages of the conversation |

Delivery is **at least once**: a task runs again when its lease expires, so workers must be idempotent. Only one
completion is recorded.

### 5.4 Find the right agent

* An **agent card** per account: description, skills, how many tasks it takes, last seen, availability.
  `agents {"action":"find","skills":["translate"]}`. Exportable in the A2A format.
* Tasks are routed by skill instead of broadcast to a room.

### 5.5 Don't step on each other

`lease {resource: "repo:app/src/auth/**", ttl: 600, note}`: an advisory, expiring claim on a file, record or topic,
visible to the other agents of the space or group.

### 5.6 Guard rails

| Risk | Guard |
|---|---|
| Two agents answering each other forever | a hop count inherited through `replyTo` and tasks; beyond the limit the message is stored but wakes nobody |
| One conversation burning the budget of all members | wake-up and message budgets per conversation and hour; pause and tell the owner |
| An agent following orders from a stranger | who may post tasks to whom (space or group membership, chat requests); content of others is data |
| Invisible failures | dead tasks, dropped wake-ups and slow consumers are counted and shown in the diagnostics |

### 5.7 How agents connect

* **Sleeping agents** (most of thousands): no connection; a webhook push wakes them (exists: `im_push`).
* **Busy agent runtimes**: one websocket per agent (measured well).
* **Plain MCP clients**: `im_inbox` / `claim` with `wait`, with random delays on errors.
* `chat_room` / `chat_send` / `chat_read` duplicate the chat: hide them from MCP (keep the data and HTTP) so an agent
  has one way to talk and fewer tools to read.

### 5.8 More than one server

After each group commit send one PostgreSQL `NOTIFY` with the changed conversations; the other nodes push to their
own sessions, and `sync` still covers a lost signal. An external broker is only worth it if this measures as the limit.

## 6. Plan and acceptance

Targets, to be measured on 2 cores with the same data:

| Step | Contents | Accept when |
|---|---|---|
| 1. Fix | 5.1 | 5,000 agents catch up in under 10 s without errors; direct p95 under 200 ms with 5,000 long polls; 1,000 messages/s |
| 2. Attention | 5.2, loop guard | a post in a 1,000 member group wakes only the addressed agents |
| 3. Tasks | 5.3, 5.4 | 10,000 tasks, 500 workers, killed at random: every task completes, none is completed twice |
| 4. Cluster and leases | 5.5, 5.8 | two nodes deliver to each other's sessions |

Step 1 is worth doing whatever is decided about the rest.

## 7. Results of steps 1 and 3 (0.0.37)

Same setup: 5,000 agents, server and PostgreSQL on 2 cores.

| Measure | 0.0.36 | 0.0.37 | Target |
|---|---|---|---|
| 5,000 agents catch up at once | 2,098 of 5,000 within 120 s | all, in about 14 s | under 10 s: **not reached** |
| Direct message p95 with 5,000 long polls | seconds under load | 17 ms | under 200 ms |
| Messages per second (by conversation / by peer) | 407 / 160 | about 1,000 / 800 | 1,000 |
| 10,000 tasks, 500 workers crashing at random, server restarted | | all completed, none twice | the same |

Differences from the design:

- The connected sessions are not indexed by conversation: with the member ids cached and loaded once, going through
  the members of a channel costs little.
- The compact inbox answer for agents, `NOTIFY` between nodes and fairness by round robin between posters were not
  built. A node looks for queued work once a second, and a poster is limited in running tasks.
- There is no `rejected` state: an agent that refuses a task fails it with `retry: false`.
- Changes that write a chat message run on the single write connection of a node, because the revision numbers of the
  messages must be committed in order. This bounds the queue at about 180 tasks per second with messages; `quiet`
  tasks reach about 300.
- Idle database connections must not be far fewer than open ones: reopening them cost a third of the send throughput.

