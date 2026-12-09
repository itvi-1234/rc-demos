#!/usr/bin/env bash
# Build the demo app images under the names the manifests use, pull Redis, and
# load all of them into the KinD cluster. Then run the other scripts with
# IMAGE_PULL_POLICY=IfNotPresent so the cluster uses these images.
#
# The published ghcr.io images are amd64 only. On arm64 hosts (for example
# Apple silicon) run this script. On amd64 hosts it is optional.
#
# Usage: crossplane/scripts/load-images.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command docker
require_command kind

REGISTRY="ghcr.io/runtimeconditions"
TAG="$("${REPO_ROOT}/kratix/scripts/image-tag.sh")"

build() {
  log "building ${REGISTRY}/$1:${TAG}"
  docker build -q -t "${REGISTRY}/$1:${TAG}" "$2" >/dev/null
}

build todos-api "${REPO_ROOT}/apps/todos-api"
build request-logger "${REPO_ROOT}/apps/request-logger-http"

log "pulling ${REDIS_IMAGE} for $(node_platform)"
docker pull -q --platform "$(node_platform)" "${REDIS_IMAGE}" >/dev/null

for image in "${REGISTRY}/todos-api:${TAG}" "${REGISTRY}/request-logger:${TAG}" "${REDIS_IMAGE}"; do
  log "loading ${image} into kind cluster ${KIND_CLUSTER_NAME}"
  kind_load_image "${image}"
done

log "local images loaded; run the next steps with IMAGE_PULL_POLICY=IfNotPresent"
