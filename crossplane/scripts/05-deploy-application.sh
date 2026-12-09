#!/usr/bin/env bash
# Post the generated Profile to the cluster and ask for an ApplicationRelease
# that uses it. Crossplane resolves the Profile, makes a RedisCache for the
# cache condition, and deploys the app with its settings as env vars.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command kubectl
PROFILE="${PROFILE:-${REPO_ROOT}/artifacts/request-logger-http.profile.yaml}"
[[ -f "${PROFILE}" ]] || die "Profile not found: ${PROFILE}"

log "posting the Profile ${PROFILE#"${REPO_ROOT}/"} as a RuntimeConditionsProfile"
kctl -n demo apply -f "${PROFILE}"

log "submitting ApplicationRelease request-logger"
apply_with_pull_policy "${MANIFEST_DIR}/requests/request-logger.yaml"

log "waiting for Crossplane to resolve the Profile"
if ! kctl -n demo wait --for=create rediscache/request-logger-cache --timeout=180s; then
  show_conditions demo applicationrelease/request-logger
  die "ApplicationRelease request-logger did not create its RedisCache"
fi
wait_condition demo rediscache/request-logger-cache Ready 300s
wait_condition demo applicationrelease/request-logger Ready 300s
kctl -n demo rollout status deployment/request-logger --timeout=240s

kctl -n demo get applicationrelease,rediscache,runtimeconditionsprofile,deploy,svc
log "resolved conditions:"
kctl -n demo get applicationrelease/request-logger -o jsonpath='{.status.resolvedConditions}'
printf '\n'
log "application release is ready"
