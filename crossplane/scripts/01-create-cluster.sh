#!/usr/bin/env bash
# Create the KinD cluster for the demo if it does not exist yet, then add the
# demo namespaces.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kind
require_command kubectl

if kind_cluster_exists; then
  log "kind cluster ${KIND_CLUSTER_NAME} already exists; leaving it unchanged"
  # Add the cluster to the kubeconfig if it is missing there.
  if ! kubectl config get-contexts "kind-${KIND_CLUSTER_NAME}" >/dev/null 2>&1; then
    kind export kubeconfig --name "${KIND_CLUSTER_NAME}"
  fi
else
  log "creating kind cluster ${KIND_CLUSTER_NAME} with ${KIND_NODE_IMAGE}"
  kind create cluster --name "${KIND_CLUSTER_NAME}" --image "${KIND_NODE_IMAGE}" --wait 120s
fi

kctl apply -f "${MANIFEST_DIR}/namespaces.yaml"
kctl get nodes
log "kind cluster ${KIND_CLUSTER_NAME} is ready (kubectl context kind-${KIND_CLUSTER_NAME})"
