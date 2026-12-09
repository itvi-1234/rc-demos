#!/usr/bin/env bash
# Delete the demo KinD cluster and everything in it.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kind

if kind_cluster_exists; then
  log "deleting kind cluster ${KIND_CLUSTER_NAME}"
  kind delete cluster --name "${KIND_CLUSTER_NAME}"
  log "kind cluster ${KIND_CLUSTER_NAME} deleted"
else
  log "kind cluster ${KIND_CLUSTER_NAME} does not exist; nothing to delete"
fi
