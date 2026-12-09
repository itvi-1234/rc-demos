#!/usr/bin/env bash
# Install the platform API (ApplicationRelease and RedisCache), the API
# catalog, and the todos API provider that the request-logger app calls.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kubectl
PLATFORM_DIR="${MANIFEST_DIR}/platform"
KRATIX_MANIFEST_DIR="${REPO_ROOT}/kratix/manifests"

log "installing the ApplicationRelease and RedisCache APIs"
kctl apply -f "${PLATFORM_DIR}/xrd-redis-cache.yaml" -f "${PLATFORM_DIR}/xrd-application-release.yaml"
for xrd in rediscaches.crossplane.demoteam.io applicationreleases.crossplane.demoteam.io; do
  kctl wait --for=condition=Established "compositeresourcedefinition.apiextensions.crossplane.io/${xrd}" --timeout=120s
  kctl wait --for=create "crd/${xrd}" --timeout=120s
  kctl wait --for=condition=Established "crd/${xrd}" --timeout=120s
done

log "installing the compositions"
kctl apply -f "${PLATFORM_DIR}/composition-redis-cache.yaml" -f "${PLATFORM_DIR}/composition-application-release.yaml"

log "publishing the API catalog"
kctl apply -f "${KRATIX_MANIFEST_DIR}/catalog/todos-api-catalog.yaml"

log "deploying the todos API provider"
apply_with_pull_policy "${KRATIX_MANIFEST_DIR}/apps/todos-api.yaml"
kctl -n demo rollout status deployment/todos-api --timeout=180s

kctl get compositeresourcedefinitions.apiextensions.crossplane.io,compositions.apiextensions.crossplane.io
log "platform API is installed"
