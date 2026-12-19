# Running BosBase on a small server (512MB)

BosBase itself is light: the Go process uses about **50MB** when idle (about 70MB with the WasmEdge
libraries linked). What uses the memory are the optional components, so they are **disabled by default
in the Docker image** and enabled with environment variables.

## Optional components

| Variable | Default | Effect | Memory |
|---|---|---|---|
| `FUNCTIONS_ENABLE` | `false` | `true` starts the Python functions service (gunicorn) next to BosBase. When `false`, no Python process is started at all. | ~130MB for the first worker, ~85MB for each additional one |
| `SCRIPT_CONCURRENCY` | `1` | Number of Python worker processes (only used when `FUNCTIONS_ENABLE=true`). An invalid value falls back to 1. | ~85MB per extra worker |
| `SCRIPT_MAX_REQUESTS` | `5000` | A worker is recycled after this many requests, which bounds the memory growth of long running scripts. | |
| `WASM_ENABLE` | `false` | `true` uses the WasmEdge enabled binary. When `false` the lighter binary without WasmEdge is used (it doesn't load the WasmEdge and LLVM libraries). | ~20MB + the plugin instances |
| `WASM_INSTANCE_NUM` | `4` in the bundled compose file | Maximum number of WASM plugin instances (only used when `WASM_ENABLE=true`). | |
| `S3_ADDR` | `0.0.0.0:9000` | Address of the built-in S3 server, `off` disables it. | a few MB when idle |

Existing deployments that use the Python functions or the WASM plugins must set
`FUNCTIONS_ENABLE=true` and/or `WASM_ENABLE=true`.

## Automatic tuning

- **Go memory limit** — BosBase reads the memory limit of the container (cgroup) or the RAM of the machine and
  sets a soft Go memory limit of 75% of it (unless `GOMEMLIMIT` is set), so the garbage collector works harder
  before the process can be killed by the OOM killer. On machines with 1GB or less the GC percent is also lowered
  (unless `GOGC` is set). `BOSBASE_MEMORY_LIMIT_MB` overrides the detected limit.
- **Connection pools** — on machines with 1GB or less the default database pools are smaller
  (20 open / 4 idle connections for the data database, 8 / 2 for the auxiliary one). Every connection also
  costs memory in the PostgreSQL server. Set `PB_DATA_MAX_OPEN_CONNS`, `PB_DATA_MAX_IDLE_CONNS`,
  `PB_AUX_MAX_OPEN_CONNS` and `PB_AUX_MAX_IDLE_CONNS` to choose your own values.

## Example

```yaml
services:
  bosbase:
    image: bosbase/bosbase:latest
    mem_limit: 512m
    environment:
      SASSPB_POSTGRES_URL: postgres://user:password@db-host:5432/bosbase?sslmode=disable
      BS_ENCRYPTION_KEY: <32 characters>
      # FUNCTIONS_ENABLE: "true"   # Python functions service
      # SCRIPT_CONCURRENCY: "1"    # Python workers
      # WASM_ENABLE: "true"        # WASM plugins
    ports:
      - "8090:8090"
      - "9000:9000"
    volumes:
      - ./bosbase-data:/pb/pb_data
```

PostgreSQL needs its own memory (about 100MB for a small instance with pgvector): on a 512MB server use a
managed database, or run it with a small `shared_buffers` and `max_connections`.
