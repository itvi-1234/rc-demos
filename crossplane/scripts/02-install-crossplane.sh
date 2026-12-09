#!/usr/bin/env bash
# Install Crossplane and the Runtime Conditions CRDs with pinned Helm charts,
# then let Crossplane read Profiles and write Fulfillments.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

require_command helm
require_command kubectl

log "installing Crossplane chart ${CROSSPLANE_CHART_VERSION}"
helm repo add crossplane-stable https://charts.crossplane.io/stable --force-update
helm repo update crossplane-stable
helm_demo upgrade --install crossplane crossplane-stable/crossplane \
  --namespace crossplane-system \
  --create-namespace \
  --version "${CROSSPLANE_CHART_VERSION}" \
  --wait \
  --timeout 10m

log "installing Runtime Conditions CRDs chart ${RC_CRD_CHART_VERSION}"
helm_demo upgrade --install runtime-conditions-crd "${RC_CRD_CHART}" \
  --namespace crossplane-system \
  --version "${RC_CRD_CHART_VERSION}" \
  --wait \
  --timeout 5m
for crd in runtimeconditionsprofiles.runtimeconditions.io runtimeconditionsfulfillments.runtimeconditions.io; do
  kctl wait --for=create "crd/${crd}" --timeout=120s
  kctl wait --for=condition=Established "crd/${crd}" --timeout=120s
done

log "letting Crossplane read Profiles and write Fulfillments"
kctl apply -f "${MANIFEST_DIR}/crossplane/rbac.yaml"

kctl -n crossplane-system rollout status deployment/crossplane --timeout=5m
kctl -n crossplane-system get pods
log "Crossplane ${CROSSPLANE_CHART_VERSION} is installed"
