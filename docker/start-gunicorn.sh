#!/bin/bash
set -e

# Change to functions directory
cd /pb/functions || { echo "ERROR: Cannot cd to /pb/functions"; exit 1; }

# Number of worker processes: every worker costs memory (about 85MB each), keep it low on small machines
WORKERS=${SCRIPT_CONCURRENCY:-1}
if ! [[ "${WORKERS}" =~ ^[0-9]+$ ]] || [ "${WORKERS}" -lt 1 ]; then
  echo "WARNING: invalid SCRIPT_CONCURRENCY=\"${WORKERS}\" (a positive integer is expected), using 1 worker"
  WORKERS=1
fi
echo "SCRIPT WORKERS: ${WORKERS}"

# Use the virtualenv directly: "uv run" would keep a resident wrapper process (~40MB)
# and the workers are recycled regularly to bound the memory growth of long running scripts.
exec /pb/functions/.venv/bin/gunicorn main:app \
  -k uvicorn.workers.UvicornWorker \
  --workers "${WORKERS}" \
  --bind 0.0.0.0:8000 \
  --timeout 120 \
  --worker-tmp-dir /dev/shm \
  --max-requests "${SCRIPT_MAX_REQUESTS:-5000}" \
  --max-requests-jitter 500
