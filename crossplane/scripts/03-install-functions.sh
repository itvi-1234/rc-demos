#!/usr/bin/env bash
# Build the function-runtime-conditions composition function, publish its
# package to a registry inside the cluster, and install it together with
# function-auto-ready.
#
# Nothing leaves your machine: the runtime image is loaded into KinD, and the
# package goes to the in-cluster registry through a port-forward.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

for command_name in docker kind kubectl curl; do
  require_command "${command_name}"
done

REGISTRY_LOCAL_PORT="${REGISTRY_LOCAL_PORT:-5000}"
TAG="$(function_tag)"
FUNCTION_IMAGE="${FUNCTION_IMAGE_REPO}:${TAG}"
FUNCTION_PACKAGE="${FUNCTION_PACKAGE_REPO}:${TAG}"
WORK_DIR="$(mktemp -d)"
PORT_FORWARD_LOG="${WORK_DIR}/registry-port-forward.log"
PF_PID=""

cleanup() {
  if [[ -n "${PF_PID}" ]]; then
    kill "${PF_PID}" >/dev/null 2>&1 || true
  fi
  rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

log "building function image ${FUNCTION_IMAGE}"
docker build -q -f "${DEMO_DIR}/function/Dockerfile" -t "${FUNCTION_IMAGE}" "${REPO_ROOT}" >/dev/null
log "loading ${FUNCTION_IMAGE} into kind cluster ${KIND_CLUSTER_NAME}"
kind_load_image "${FUNCTION_IMAGE}"

log "starting the package registry at ${REGISTRY_CLUSTER_IP}:5000"
sed -e "s|\${REGISTRY_IMAGE}|${REGISTRY_IMAGE}|g" \
  -e "s|\${REGISTRY_CLUSTER_IP}|${REGISTRY_CLUSTER_IP}|g" \
  "${MANIFEST_DIR}/crossplane/registry.yaml" | kctl apply -f -
kctl -n xpkg-registry rollout status deployment/registry --timeout=180s

CROSSPLANE="$("${SCRIPT_DIR}/install-crossplane-cli.sh")"

log "building function package"
"${CROSSPLANE}" xpkg build \
  --package-root "${DEMO_DIR}/function/package" \
  --embed-runtime-image "${FUNCTION_IMAGE}" \
  -o "${WORK_DIR}/function.xpkg"

log "opening port-forward to svc/registry on localhost:${REGISTRY_LOCAL_PORT}"
# Run kubectl itself in the background, not the kctl function: then $! is the
# kubectl process, and kill stops it and frees the port.
kubectl --context "kind-${KIND_CLUSTER_NAME}" -n xpkg-registry \
  port-forward svc/registry "${REGISTRY_LOCAL_PORT}:5000" >"${PORT_FORWARD_LOG}" 2>&1 &
PF_PID="$!"
registry_up=false
for _ in $(seq 1 30); do
  # Stop if our kubectl has exited. Then something else may be on the port.
  if ! kill -0 "${PF_PID}" >/dev/null 2>&1; then
    break
  fi
  if grep -q 'Forwarding from' "${PORT_FORWARD_LOG}" &&
    curl -fsS "http://127.0.0.1:${REGISTRY_LOCAL_PORT}/v2/" >/dev/null 2>&1; then
    registry_up=true
    break
  fi
  sleep 1
done
if [[ "${registry_up}" != true ]]; then
  cat "${PORT_FORWARD_LOG}" >&2 || true
  die "cannot reach the registry on localhost:${REGISTRY_LOCAL_PORT}; is the port free? Set REGISTRY_LOCAL_PORT to use another one"
fi

log "pushing package as ${FUNCTION_PACKAGE}"
"${CROSSPLANE}" xpkg push -f "${WORK_DIR}/function.xpkg" \
  "localhost:${REGISTRY_LOCAL_PORT}/${FUNCTION_PACKAGE#*/}"

kill "${PF_PID}" >/dev/null 2>&1 || true
PF_PID=""

log "installing functions"
sed -e "s|\${FUNCTION_AUTO_READY_PACKAGE}|${FUNCTION_AUTO_READY_PACKAGE}|g" \
  -e "s|\${FUNCTION_PACKAGE}|${FUNCTION_PACKAGE}|g" \
  -e "s|\${FUNCTION_IMAGE}|${FUNCTION_IMAGE}|g" \
  "${MANIFEST_DIR}/crossplane/functions.yaml" | kctl apply -f -

for function_name in function-auto-ready function-runtime-conditions; do
  wait_condition crossplane-system "function.pkg.crossplane.io/${function_name}" Healthy 5m
done

kctl get functions.pkg.crossplane.io
log "functions are installed (function-runtime-conditions ${TAG})"
