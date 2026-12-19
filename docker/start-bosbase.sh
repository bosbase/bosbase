#!/bin/bash
set -e

args=(serve --http=0.0.0.0:8090 --encryptionEnv BS_ENCRYPTION_KEY)

# Built-in S3 server: enabled by default and used as the default file storage provider.
# The buckets and objects live in /pb/pb_data/s3 (or S3_DIR), so they are kept in the pb_data volume.
#   S3_ADDR             listen address (default 0.0.0.0:9000), "off" disables the server
#   S3_PUBLIC_ENDPOINT  URL clients use to reach it, eg. https://s3.example.com (used in presigned URLs)
#   S3_REGION           reported region (default us-east-1)
args+=(--s3="${S3_ADDR:-0.0.0.0:9000}")
if [ -n "${S3_PUBLIC_ENDPOINT:-}" ]; then
  args+=(--s3-endpoint="${S3_PUBLIC_ENDPOINT}")
fi
if [ -n "${S3_DIR:-}" ]; then
  args+=(--s3-dir="${S3_DIR}")
fi
if [ -n "${S3_REGION:-}" ]; then
  args+=(--s3-region="${S3_REGION}")
fi

# Start bosbase
exec "${BOSBASE_BIN:-/pb/bosbase-lite}" "${args[@]}"
