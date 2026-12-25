docker build -t bosbase:ve1 .
docker build -t bosbase:ve1 -f docker/Dockerfile .
docker tag bosbase:ve1 bosbase/bosbase:ve1
docker push bosbase/bosbase:ve1





docker build -t bosbase:0.0.2 -f docker/Dockerfile .
docker tag bosbase:0.0.2 bosbase/bosbase:0.0.2
docker tag bosbase:0.0.2 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.2
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.4 -f docker/Dockerfile .
docker tag bosbase:0.0.4 bosbase/bosbase:0.0.4
docker tag bosbase:0.0.4 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.4
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.5 -f docker/Dockerfile .
docker tag bosbase:0.0.5 bosbase/bosbase:0.0.5
docker tag bosbase:0.0.5 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.5
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.6 -f docker/Dockerfile .
docker tag bosbase:0.0.6 bosbase/bosbase:0.0.6
docker tag bosbase:0.0.6 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.6
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.7 -f docker/Dockerfile .
docker tag bosbase:0.0.7 bosbase/bosbase:0.0.7
docker tag bosbase:0.0.7 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.7
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.8 -f docker/Dockerfile .
docker tag bosbase:0.0.8 bosbase/bosbase:0.0.8
docker tag bosbase:0.0.8 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.8
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.16 -f docker/Dockerfile .
docker tag bosbase:0.0.16 bosbase/bosbase:0.0.16
docker tag bosbase:0.0.16 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.16
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.17 -f docker/Dockerfile .
docker tag bosbase:0.0.17 bosbase/bosbase:0.0.17
docker tag bosbase:0.0.17 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.17
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.18 -f docker/Dockerfile .
docker tag bosbase:0.0.18 bosbase/bosbase:0.0.18
docker tag bosbase:0.0.18 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.18
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.19 -f docker/Dockerfile .
docker tag bosbase:0.0.19 bosbase/bosbase:0.0.19
docker tag bosbase:0.0.19 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.19
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.20 -f docker/Dockerfile .
docker tag bosbase:0.0.20 bosbase/bosbase:0.0.20
docker tag bosbase:0.0.20 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.20
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.21 -f docker/Dockerfile .
docker tag bosbase:0.0.21 bosbase/bosbase:0.0.21
docker tag bosbase:0.0.21 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.21
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.22 -f docker/Dockerfile .
docker tag bosbase:0.0.22 bosbase/bosbase:0.0.22
docker tag bosbase:0.0.22 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.22
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.23 -f docker/Dockerfile .
docker tag bosbase:0.0.23 bosbase/bosbase:0.0.23
docker tag bosbase:0.0.23 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.23
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.24 -f docker/Dockerfile .
docker tag bosbase:0.0.24 bosbase/bosbase:0.0.24
docker tag bosbase:0.0.24 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.24
docker push bosbase/bosbase:latest

docker build -t bosbase:0.0.25 -f docker/Dockerfile .
docker tag bosbase:0.0.25 bosbase/bosbase:0.0.25
docker tag bosbase:0.0.25 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.25
docker push bosbase/bosbase:latest

# 0.0.26: smarter AI memory (types, hybrid search, conflict resolution, persona)
docker build -t bosbase:0.0.26 -f docker/Dockerfile .
docker tag bosbase:0.0.26 bosbase/bosbase:0.0.26
docker tag bosbase:0.0.26 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.26
docker push bosbase/bosbase:latest

# 0.0.27: AI memory conflict resolution survives transient LLM errors
docker build -t bosbase:0.0.27 -f docker/Dockerfile .
docker tag bosbase:0.0.27 bosbase/bosbase:0.0.27
docker tag bosbase:0.0.27 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.27
docker push bosbase/bosbase:latest

# 0.0.28: the AI of the user embeds and decides (memory_resolve, persona review/set, client embeddings)
docker build -t bosbase:0.0.28 -f docker/Dockerfile .
docker tag bosbase:0.0.28 bosbase/bosbase:0.0.28
docker tag bosbase:0.0.28 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.28
docker push bosbase/bosbase:latest

# 0.0.29: keyword search for whole sentences and Chinese, more tools take client embeddings, the AI data of deleted users is removed
docker build -t bosbase:0.0.29 -f docker/Dockerfile .
docker tag bosbase:0.0.29 bosbase/bosbase:0.0.29
docker tag bosbase:0.0.29 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.29
docker push bosbase/bosbase:latest

# 0.0.30: the memory index (descriptions listed at every session, no embeddings needed)
docker build -t bosbase:0.0.30 -f docker/Dockerfile .
docker tag bosbase:0.0.30 bosbase/bosbase:0.0.30
docker tag bosbase:0.0.30 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.30
docker push bosbase/bosbase:latest

# 0.0.31: team memory in every session, disputes instead of members replacing each other's memories
docker build -t bosbase:0.0.31 -f docker/Dockerfile .
docker tag bosbase:0.0.31 bosbase/bosbase:0.0.31
docker tag bosbase:0.0.31 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.31
docker push bosbase/bosbase:latest

# 0.0.32: settle a dispute with memory_update {supersedes}, memory_get accepts id
docker build -t bosbase:0.0.32 -f docker/Dockerfile .
docker tag bosbase:0.0.32 bosbase/bosbase:0.0.32
docker tag bosbase:0.0.32 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.32
docker push bosbase/bosbase:latest

# 0.0.33: voice and video calls are opt-in (CALLS_AUDIO_ENABLED, CALLS_VIDEO_ENABLED)
docker build -t bosbase:0.0.33 -f docker/Dockerfile .
docker tag bosbase:0.0.33 bosbase/bosbase:0.0.33
docker tag bosbase:0.0.33 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.33
docker push bosbase/bosbase:latest

# 0.0.34: WASM, script execution and shell commands answer 403 unless WASM_ENABLE / FUNCTIONS_ENABLE are true
docker build -t bosbase:0.0.34 -f docker/Dockerfile .
docker tag bosbase:0.0.34 bosbase/bosbase:0.0.34
docker tag bosbase:0.0.34 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.34
docker push bosbase/bosbase:latest

# 0.0.35: node sharing of collections and AI memory between instances (off unless NODE_SYNC_ENABLED=true)
docker build -t bosbase:0.0.35 -f docker/Dockerfile .
docker tag bosbase:0.0.35 bosbase/bosbase:0.0.35
docker tag bosbase:0.0.35 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.35
docker push bosbase/bosbase:latest

# 0.0.36: node sharing: the inviting side hides the verification code, clear 403 for writes to read-only copies,
# automatic fields are not conflicts
docker build -t bosbase:0.0.36 -f docker/Dockerfile .
docker tag bosbase:0.0.36 bosbase/bosbase:0.0.36
docker tag bosbase:0.0.36 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.36
docker push bosbase/bosbase:latest

# 0.0.37: instant messaging holds thousands of connected agents; task queue for agents (im_task, /api/im/tasks)
docker build -t bosbase:0.0.37 -f docker/Dockerfile .
docker tag bosbase:0.0.37 bosbase/bosbase:0.0.37
docker tag bosbase:0.0.37 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.37
docker push bosbase/bosbase:latest

# 0.0.38: no panic on shutdown or with plugin flags (--publicDir...), built-in commands run once
docker build -t bosbase:0.0.38 -f docker/Dockerfile .
docker tag bosbase:0.0.38 bosbase/bosbase:0.0.38
docker tag bosbase:0.0.38 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.38
docker push bosbase/bosbase:latest

# 0.0.39: agents working together over the chat (cards, addressed messages, ask and wait, context, holds, loop guard)
docker build -t bosbase:0.0.39 -f docker/Dockerfile .
docker tag bosbase:0.0.39 bosbase/bosbase:0.0.39
docker tag bosbase:0.0.39 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.39
docker push bosbase/bosbase:latest

# 0.0.40: what waits for an agent in one call, one place to wait, decisions that replace decisions, loop guard for MCP
docker build -t bosbase:0.0.40 -f docker/Dockerfile .
docker tag bosbase:0.0.40 bosbase/bosbase:0.0.40
docker tag bosbase:0.0.40 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.40
docker push bosbase/bosbase:latest

# 0.0.41: latest unread messages in the overview, earlier decisions for new group members (opt in)
docker build -t bosbase:0.0.41 -f docker/Dockerfile .
docker tag bosbase:0.0.41 bosbase/bosbase:0.0.41
docker tag bosbase:0.0.41 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.41
docker push bosbase/bosbase:latest

# 0.0.42: an agent says whether its decision replaces a standing one
docker build -t bosbase:0.0.42 -f docker/Dockerfile .
docker tag bosbase:0.0.42 bosbase/bosbase:0.0.42
docker tag bosbase:0.0.42 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.42
docker push bosbase/bosbase:latest

# 0.0.43: backups include the database, stale auth tokens, filter and script permission fixes
docker build -t bosbase:0.0.43 -f docker/Dockerfile .
docker tag bosbase:0.0.43 bosbase/bosbase:0.0.43
docker tag bosbase:0.0.43 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.43
docker push bosbase/bosbase:latest

# 0.0.44: case-insensitive unique indexes, unique errors per field and fixes around view collections
docker build -t bosbase:0.0.44 -f docker/Dockerfile .
docker tag bosbase:0.0.44 bosbase/bosbase:0.0.44
docker tag bosbase:0.0.44 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.44
docker push bosbase/bosbase:latest

# 0.0.45: @collection rules, new multi-value fields, collection imports and log filters
docker build -t bosbase:0.0.45 -f docker/Dockerfile .
docker tag bosbase:0.0.45 bosbase/bosbase:0.0.45
docker tag bosbase:0.0.45 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.45
docker push bosbase/bosbase:latest

# 0.0.46: instant messaging permissions, vector distances, cache, storage, SQL and MCP fixes
docker build -t bosbase:0.0.46 -f docker/Dockerfile .
docker tag bosbase:0.0.46 bosbase/bosbase:0.0.46
docker tag bosbase:0.0.46 bosbase/bosbase:latest
docker push bosbase/bosbase:0.0.46
docker push bosbase/bosbase:latest
