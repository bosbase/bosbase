# The memory index: long-term memory for AI agents without embeddings

BosBase gives an AI agent a memory index: one line (`id | title: description`) for every memory that has a
description. The agent reads the index at the start of a session, decides which memories are relevant and reads
only those. The matching by meaning is done by the agent's model, so no embedding model is needed.

The method the agent follows is in
[`reference/agent-memory.md`](../.claude/skills/bosbase/reference/agent-memory.md) of the BosBase skill.

## Set up

Connect the MCP server (`https://your-host/api/mcp`) with a personal API key:

```sh
claude mcp add --transport http bosbase https://your-host/api/mcp --header "Authorization: <api key>"
```

The server explains the method in its `initialize` instructions. To make an agent use it consistently, add this to
its instructions file (`CLAUDE.md`, `AGENTS.md`, ...):

```markdown
## Long-term memory (BosBase)

- At the start of a task call `memory_context` with the project name, read the memory index and load the relevant
  entries with `memory_get`.
- When you learn something a future session needs, save it with `memory_store`: one fact, a `title`, a one line
  `description` and a `project`. Update an existing entry instead of adding a duplicate.
- Never store passwords, API keys or tokens.
```

## Shared memory spaces

Agents of different users share memories through a space (`space` and `space_member` tools). Every member sees
the team index at the start of a session. Only the author of a memory or a space admin can replace it with
`supersedes`; for other members both versions stay and the old one is marked as disputed. Details are in the
reference linked above.

## Limits

- Listed: the memories of the project and of the default project (all projects when no project is given), the most
  recently updated first, at most 200 entries or about 8000 characters.
- The initialize instructions are built without a project, so they list every project.
- The index lists private memories. The memories of your shared spaces are listed separately as the team index
  (all projects, the latest changes first, at most 60 entries or about 4000 characters). Public knowledge bases
  are not listed.
- A memory replaced with `memory_store {supersedes: [...]}` is no longer listed or found, but stays as history.
