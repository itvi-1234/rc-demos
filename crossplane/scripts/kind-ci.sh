#!/usr/bin/env bash
# Run the whole Crossplane demo on a new, throwaway KinD cluster, the way CI
# does. It never touches your current kubectl context: it uses a private
# kubeconfig, refuses to reuse an existing cluster, and always deletes the
# cluster at the end. Diagnostics are written to DIAGNOSTICS_DIR.
#
# Usage: crossplane/scripts/kind-ci.sh
set -euo pipefail

export KIND_CLUSTER_NAME="${KIND_CLUSTER_NAME:-crossplane-ci}"
export IMAGE_PULL_POLICY=IfNotPresent

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

DIAGNOSTICS_DIR="${DIAGNOSTICS_DIR:-${DEMO_DIR}/generated/diagnostics}"

if [[ "$#" -ne 0 ]]; then
  printf 'usage: %s\n' "$0" >&2
  exit 2
fi

require_command kind
if kind_cluster_exists; then
  die "refusing to reuse existing kind cluster ${KIND_CLUSTER_NAME}"
fi

log "checking that the Profile in artifacts/ matches the app"
"${REPO_ROOT}/portable-profile/scripts/generate-profile.sh" --check

config_dir="$(mktemp -d)"
export KUBECONFIG="${config_dir}/kubeconfig"

collect_diagnostics() {
  local dir="${DIAGNOSTICS_DIR}"
  mkdir -p "${dir}"
  log "writing diagnostics to ${dir}"
  kctl get all -A -o wide >"${dir}/all.txt" 2>&1 || true
  kctl get events -A --sort-by=.lastTimestamp >"${dir}/events.txt" 2>&1 || true
  kctl get compositeresourcedefinitions,compositions,functions,functionrevisions,deploymentruntimeconfigs \
    -o yaml >"${dir}/crossplane-packages.yaml" 2>&1 || true
  kctl get composite -A -o wide >"${dir}/composite.txt" 2>&1 || true
  kctl -n demo get applicationreleases,rediscaches,runtimeconditionsprofiles,runtimeconditionsfulfillments \
    -o yaml >"${dir}/demo-objects.yaml" 2>&1 || true
  kctl -n demo describe applicationreleases,rediscaches >"${dir}/describe-xrs.txt" 2>&1 || true
  kctl -n platform-demo-system get configmap platform-api-catalog -o yaml >"${dir}/catalog.yaml" 2>&1 || true
  kctl -n crossplane-system logs deployment/crossplane --all-containers=true --tail=500 \
    >"${dir}/crossplane.log" 2>&1 || true
  kctl -n crossplane-system logs -l pkg.crossplane.io/function=function-runtime-conditions \
    --all-containers=true --tail=500 --prefix >"${dir}/function-runtime-conditions.log" 2>&1 || true
  kctl -n crossplane-system logs -l pkg.crossplane.io/function=function-auto-ready \
    --all-containers=true --tail=200 --prefix >"${dir}/function-auto-ready.log" 2>&1 || true
  kctl -n demo logs deployment/request-logger --all-containers=true --tail=200 \
    >"${dir}/request-logger.log" 2>&1 || true
  kctl -n xpkg-registry logs deployment/registry --tail=200 >"${dir}/registry.log" 2>&1 || true
}

cleanup() {
  local code=$?
  collect_diagnostics
  kind delete cluster --name "${KIND_CLUSTER_NAME}" || true
  rm -rf "${config_dir}"
  if [[ "${code}" -eq 0 ]]; then
    log "kind CI run passed"
  else
    printf '[crossplane-demo] kind CI run failed with exit code %s\n' "${code}" >&2
  fi
  exit "${code}"
}
trap cleanup EXIT

"${SCRIPT_DIR}/00-check-prereqs.sh"
"${SCRIPT_DIR}/01-create-cluster.sh"
"${SCRIPT_DIR}/02-install-crossplane.sh"
"${SCRIPT_DIR}/load-images.sh"
"${SCRIPT_DIR}/03-install-functions.sh"
"${SCRIPT_DIR}/04-install-platform.sh"
"${SCRIPT_DIR}/05-deploy-application.sh"
"${SCRIPT_DIR}/06-smoke-test.sh"
"${SCRIPT_DIR}/07-demo-breaking-change.sh"
