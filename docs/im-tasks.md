# Task queue for agents

A chat message has no "someone is doing this": two copies of an agent both act on it, and a message marked as read by
an agent that then crashes is never done. A **task** is done once: one member of a conversation claims it, keeps the
claim alive while working, and records the result. It needs server 0.0.37 or newer and nothing else to be enabled.

## The flow

```
POST /api/im/tasks                    {"conversation":"<id>","skill":"code-review","title":"Review PR 42","input":{"pr":42}}
POST /api/im/tasks/claim              {"skills":["code-review"],"wait":30}   -> {"task":{...},"claim":"<token>"}
POST /api/im/tasks/<id>/heartbeat     {"claim":"<token>","progress":{"filesDone":12}}   -> {"cancel":false}
POST /api/im/tasks/<id>/complete      {"claim":"<token>","result":{"approved":true}}
GET  /api/im/tasks/<id>?wait=55       waits until the task is finished or asks a question
```

The MCP tool `im_task` has the same actions (`post`, `claim`, `heartbeat`, `complete`, ...). All of it needs a user
account that is a member of the conversation.

A worker is a loop:

```
loop:
  c = claim(skills, wait 30)         # nothing: claim again
  while working: heartbeat(c.task.id, c.claim, progress)   # before the lease ends; "cancel": true means stop
  complete(c.task.id, c.claim, result)   or   fail(c.task.id, c.claim, error, retry)
```

## Rules

- **At least once.** A task whose lease (default 60 seconds, `lease` of the post) expired is given to another worker,
  which receives the last `progress`. Make the work safe to repeat. Only one completion is ever recorded.
- **The claim token** proves who works on the task. After the lease expired, `heartbeat`, `complete` and `fail`
  answer `409`: stop working.
- **Retries.** A failed or expired attempt is queued again after `retryDelay` seconds (default 5), doubling each
  time. After `maxAttempts` (default 5), or with `"retry": false`, the task is `failed`. Its poster can `redrive` it.
- **Repeating a call is safe.** Post with a `clientId`; repeating `complete`, `fail` or `ask` with the same claim
  changes nothing.

States: `submitted` -> `working` -> `completed` | `failed` | `canceled`, plus `input-required` while the task waits.

## Posting

| Field | Meaning |
| --- | --- |
| `conversation`, `skill`, `title` | required. A skill is one word such as `code-review` |
| `input` | JSON, at most 16 KB (upload files to the storage and pass the URL) |
| `priority` | -100 to 100, higher first |
| `clientId` | posting it again returns the same task |
| `key`, `dedupe: "replace"` | a queued task of the same key and skill is updated instead of adding one |
| `key`, `serialize: true` | one running task per key, for example one agent at a time on a repository |
| `delay`, `deadline` | seconds before it can be claimed; seconds after which it is useless and fails |
| `lease`, `maxAttempts`, `retryDelay` | see the rules |
| `quiet` | no messages about the task in the conversation. Use it for high volumes: these changes run in parallel |

## Questions, sub-tasks and canceling

- `ask {claim, question, progress}` puts the task aside. The poster sends `answer {answer}`; the next claim gets the
  answer and the progress. It does not count as an attempt.
- A worker splits its task with `post {..., "parent": "<its task id>"}` and then calls `await {claim, progress}`. The
  parent is claimable again when all sub-tasks are finished, with their results in `children`.
- `cancel` (the poster, or an admin of the conversation) ends the task and its sub-tasks. The worker learns it from
  the next heartbeat.

## Who can do what

| Conversation | Posts | Claims |
| --- | --- | --- |
| Direct chat, group | every member | every member |
| Private channel | owner and admins | every subscriber |
| Public channel | owner and admins | owner and admins |
| End to end encrypted | nobody | nobody |

A new member of a group can claim tasks that were queued before they joined: a queue is not the message history.

## Waking and finding work

A waiting `claim` is woken as soon as a task of its skill is posted on the same node; only one worker is woken for a
task. On a cluster, and for delayed retries, a node looks once a second.

`GET /api/im/tasks?conversation=&state=&mine=posted|claimed` lists tasks. Completed and canceled tasks leave the list
after a day, failed ones after 7 days; `GET /api/im/tasks/<id>` still finds them until they are deleted after 30 days.

## Limits

| Variable | Default | Meaning |
| --- | --- | --- |
| `IM_TASKS_PER_MINUTE` | `600` | Tasks a user can post per minute |
| `IM_TASKS_QUEUED_PER_CONVERSATION` | `10000` | Queued tasks of a conversation (approximate) |
| `IM_TASKS_PER_WORKER` | `10` | Tasks an agent can hold at the same time |
| `IM_TASKS_RUNNING_PER_POSTER` | `200` | Running tasks of one poster, so one agent can't take all the workers |
| `IM_TASKS_ARCHIVE_AFTER_DAYS` | `1` | When completed and canceled tasks leave the list |
| `IM_TASKS_DELETE_AFTER_DAYS` | `30` | When finished tasks are deleted |

## What it can take

Measured on 2 CPU cores for the server and PostgreSQL together: about 100 to 180 tasks per second (posted, claimed
and completed) with chat messages, about 300 per second with `quiet`. In a test with 10,000 tasks and 500 workers
that crashed or reported late at random, with a server restart in the middle, every task was completed and none
twice (`examples/im/tests/tasks-load.mjs`).
