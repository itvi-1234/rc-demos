#!/usr/bin/env bash
# Call the deployed request-logger and check that both of its dependencies,
# the todos API and the Redis cache, work.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kubectl
require_command curl
LOCAL_PORT="${LOCAL_PORT:-8080}"
PORT_FORWARD_LOG="$(mktemp "${TMPDIR:-/tmp}/rc-crossplane-port-forward.XXXXXX")"

log "opening port-forward to svc/request-logger on localhost:${LOCAL_PORT}"
# Run kubectl itself in the background, not the kctl function: then $! is the
# kubectl process, and kill stops it and frees the port.
kubectl --context "kind-${KIND_CLUSTER_NAME}" -n demo \
  port-forward svc/request-logger "${LOCAL_PORT}:8080" >"${PORT_FORWARD_LOG}" 2>&1 &
PF_PID="$!"
trap 'kill "${PF_PID}" >/dev/null 2>&1 || true; rm -f "${PORT_FORWARD_LOG}"' EXIT

ready=false
for _ in $(seq 1 30); do
  # Stop if our kubectl has exited. Then something else may be on the port.
  if ! kill -0 "${PF_PID}" >/dev/null 2>&1; then
    break
  fi
  if grep -q 'Forwarding from' "${PORT_FORWARD_LOG}" &&
    curl -fsS "http://127.0.0.1:${LOCAL_PORT}/ready" >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 1
done
if [[ "${ready}" != true ]]; then
  cat "${PORT_FORWARD_LOG}" >&2 || true
  die "request-logger did not become ready on localhost:${LOCAL_PORT}"
fi

RESPONSE="$(curl -fsS "http://127.0.0.1:${LOCAL_PORT}/demo")"
printf '%s\n' "${RESPONSE}"

if [[ "${RESPONSE}" != *'"todosApi":"ok"'* ]]; then
  die "todos API smoke check failed"
fi
if [[ "${RESPONSE}" != *'"cache":"ok"'* ]]; then
  die "cache smoke check failed"
fi

log "smoke test passed"
