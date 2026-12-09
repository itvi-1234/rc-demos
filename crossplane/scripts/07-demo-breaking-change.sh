#!/usr/bin/env bash
# Show that Crossplane refuses an application whose Profile does not match the
# published API contract. The script publishes a todos API catalog with a
# breaking change (completed becomes a string), submits a second
# ApplicationRelease, and waits for the refusal to show on its Synced
# condition. It always removes that release and restores the catalog.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kubectl
CATALOG_DIR="${REPO_ROOT}/kratix/manifests/catalog"
RELEASE="applicationrelease/request-logger-breaking"
TIMEOUT_SECONDS="${TIMEOUT_SECONDS:-120}"
restored=false

restore() {
  if [[ "${restored}" == true ]]; then
    return 0
  fi
  restored=true
  log "removing ${RELEASE} and restoring the compatible API catalog"
  kctl -n demo delete "${RELEASE}" --ignore-not-found --timeout=120s || true
  kctl apply -f "${CATALOG_DIR}/todos-api-catalog.yaml" || true
}
trap restore EXIT

condition_field() {
  # Usage: condition_field TYPE FIELD
  kctl -n demo get "${RELEASE}" \
    -o jsonpath="{.status.conditions[?(@.type==\"$1\")].$2}" 2>/dev/null || true
}

log "publishing the breaking API catalog"
kctl apply -f "${CATALOG_DIR}/todos-api-catalog-breaking.yaml"

log "submitting an ApplicationRelease that is expected to fail contract validation"
apply_with_pull_policy "${MANIFEST_DIR}/requests/request-logger-breaking.yaml"

refused=false
message=""
deadline=$((SECONDS + TIMEOUT_SECONDS))
while ((SECONDS < deadline)); do
  if [[ "$(condition_field Ready status)" == "True" ]]; then
    die "the breaking ApplicationRelease became Ready; the contract check did not run"
  fi
  if [[ "$(condition_field Synced status)" == "False" ]]; then
    message="$(condition_field Synced message)"
    if [[ "${message}" == *"API contract validation failed"* && "${message}" == *"response.completed"* ]]; then
      refused=true
      break
    fi
  fi
  sleep 3
done

if [[ "${refused}" != true ]]; then
  show_conditions demo "${RELEASE}"
  die "the breaking ApplicationRelease was not refused with a contract error within ${TIMEOUT_SECONDS}s"
fi

log "Crossplane refused the release as expected. Synced condition message:"
printf '%s\n' "${message}"

log "checking that the running request-logger release is still Ready"
if [[ "$(kctl -n demo get applicationrelease/request-logger -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" != "True" ]]; then
  show_conditions demo applicationrelease/request-logger
  die "applicationrelease/request-logger is no longer Ready"
fi
kctl -n demo rollout status deployment/request-logger --timeout=60s

restore

# The running release also saw the breaking catalog on its last poll. Wait for
# it to resolve cleanly again with the compatible catalog.
wait_condition demo applicationrelease/request-logger Synced 120s

log "breaking change demo completed"
