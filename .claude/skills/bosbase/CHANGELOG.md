# BosBase skill changelog

The version is in the `VERSION` file. Upgrade with `curl -fsSL https://www.bosbase.com/install-skill.sh | sh`
(`sh -s -- --check` only compares the versions).

## 1.1.0

- Private tables for regular users (`my_collection`, `/api/my/*`): create tables, store the data of an agent with the record tools, share them (read or write) and see the limits.
- Personal API keys (`bbu_...`) and SSO for the users of other systems.
- Chat requests: approval before a stranger can start a chat (`im_requests`, `/api/im/chat-requests`).
- Mailboxes: one mailbox per user (`MAIL_MAX_ADDRESSES`), the exclusion list of names (`mail_reserved`).
- Offline push, channels, end to end encrypted chats and the support chat in the instant messaging reference.

## 1.0.0

- First version: install, connect, HTTP API, MCP, collections, realtime, AI memory, files, mail and operations.
