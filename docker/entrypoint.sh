#!/bin/bash
# Container entrypoint: starts only the components that are enabled, to keep the memory use low
# (a BosBase container with everything disabled runs in well under 128MB, on a 512MB VPS).
#
#   FUNCTIONS_ENABLE  true: also run the Python functions service (gunicorn, ~130MB for the
#                     first worker and ~85MB for each additional one, see SCRIPT_CONCURRENCY).
#                     Default: false.
#   WASM_ENABLE       true: use the WasmEdge enabled binary (~20MB more, plus the plugin
#                     instances, see WASM_INSTANCE_NUM). Default: false: the lighter binary
#                     without WasmEdge is used.
set -e

is_true() {
  case "$(echo "${1:-}" | tr '[:upper:]' '[:lower:]')" in
    1 | true | yes | on) return 0 ;;
    *) return 1 ;;
  esac
}

if is_true "${WASM_ENABLE:-false}"; then
  export WASM_ENABLE=true
  export BOSBASE_BIN=/pb/bosbase
else
  export WASM_ENABLE=false
  export BOSBASE_BIN=/pb/bosbase-lite
fi

if is_true "${FUNCTIONS_ENABLE:-false}"; then
  echo "entrypoint: Python functions service enabled (workers: ${SCRIPT_CONCURRENCY:-1}), WASM enabled: ${WASM_ENABLE}"
  exec /usr/bin/supervisord -c /etc/supervisor/conf.d/supervisord.conf
fi

echo "entrypoint: Python functions service disabled (FUNCTIONS_ENABLE=true enables it), WASM enabled: ${WASM_ENABLE}"
exec /pb/start-bosbase.sh
