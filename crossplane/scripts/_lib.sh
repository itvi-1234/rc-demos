#!/usr/bin/env bash
# Shared helpers for the Crossplane demo scripts. Source it; do not run it.
set -euo pipefail

LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEMO_DIR="$(cd "${LIB_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${DEMO_DIR}/.." && pwd)"
# shellcheck disable=SC2034 # used by the scripts that source this file
MANIFEST_DIR="${DEMO_DIR}/manifests"
# shellcheck source=../versions.env
source "${DEMO_DIR}/versions.env"

# Always for the published images. Use IfNotPresent after load-images.sh.
IMAGE_PULL_POLICY="${IMAGE_PULL_POLICY:-Always}"
export IMAGE_PULL_POLICY

log() {
  printf '[crossplane-demo] %s\n' "$*"
}

die() {
  printf '[crossplane-demo] %s\n' "$*" >&2
  exit 1
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

# True when the demo KinD cluster exists.
kind_cluster_exists() {
  grep -Fxq "${KIND_CLUSTER_NAME}" <<<"$(kind get clusters 2>/dev/null)"
}

# kubectl, always against the demo cluster and never the current context.
kctl() {
  kubectl --context "kind-${KIND_CLUSTER_NAME}" "$@"
}

helm_demo() {
  helm --kube-context "kind-${KIND_CLUSTER_NAME}" "$@"
}

# Apply a manifest after changing every "imagePullPolicy: Always" in it to
# IMAGE_PULL_POLICY.
apply_with_pull_policy() {
  sed "s|^\( *\)imagePullPolicy: Always|\1imagePullPolicy: ${IMAGE_PULL_POLICY}|" "$1" |
    kctl apply -f -
}

sha256_of_stdin() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum | awk '{print $1}'
  else
    shasum -a 256 | awk '{print $1}'
  fi
}

# Print the function image and package tag: dev-<12 hex>. The hash covers the
# function sources, so any code change gives a new tag and Crossplane installs
# a new package revision.
function_tag() {
  local file
  local hash
  hash="$(
    cd "${REPO_ROOT}"
    find crossplane/function -type f \
      ! -path '*/__pycache__/*' ! -name '*.pyc' ! -path '*/.pytest_cache/*' |
      LC_ALL=C sort |
      while IFS= read -r file; do
        printf '%s  %s\n' "$(sha256_of_stdin <"${file}")" "${file}"
      done | sha256_of_stdin
  )"
  printf 'dev-%s\n' "${hash:0:12}"
}

# Print the one tag that every ghcr.io/runtimeconditions image reference in
# this demo uses. Stop if they use different tags or the mutable "latest".
app_image_tag() {
  local tags
  tags="$(grep -rhoIE --exclude-dir=generated 'ghcr\.io/runtimeconditions/[a-z-]+:[A-Za-z0-9._-]+' "${DEMO_DIR}" |
    sed 's/.*://' | sort -u || true)"
  if [[ -z "${tags}" || "${tags}" == *$'\n'* || "${tags}" == latest ]]; then
    die "the app image references in crossplane/ must share one tag other than latest, found: ${tags//$'\n'/ }"
  fi
  printf '%s\n' "${tags}"
}

# The CPU type of the KinD node, which is the CPU type of the Docker host.
node_platform() {
  printf 'linux/%s\n' "$(docker version --format '{{.Server.Arch}}')"
}

# Load a local Docker image into the KinD cluster. Saving only the node's
# platform avoids a known kind failure with multi-platform images in Docker's
# containerd image store. Older Docker versions do not know --platform, and
# they do not need it.
kind_load_image() {
  local image="$1"
  local archive
  local status=0
  archive="$(mktemp "${TMPDIR:-/tmp}/rc-crossplane-image.XXXXXX")"
  if ! docker save --platform "$(node_platform)" -o "${archive}" "${image}" 2>/dev/null; then
    docker save -o "${archive}" "${image}" || status=1
  fi
  if [[ "${status}" -eq 0 ]]; then
    kind load image-archive "${archive}" --name "${KIND_CLUSTER_NAME}" || status=1
  fi
  rm -f "${archive}"
  return "${status}"
}

# Print the status conditions of a resource to stderr.
# Usage: show_conditions NAMESPACE RESOURCE
show_conditions() {
  kctl -n "$1" get "$2" \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}' >&2 || true
}

# Wait until a resource has the condition TYPE=True. On timeout, print its
# conditions and stop. Usage: wait_condition NAMESPACE RESOURCE TYPE TIMEOUT
wait_condition() {
  local namespace="$1" resource="$2" type="$3" timeout="$4"
  if ! kctl -n "${namespace}" wait "${resource}" --for="condition=${type}=True" --timeout="${timeout}"; then
    show_conditions "${namespace}" "${resource}"
    die "${resource} did not become ${type} within ${timeout}"
  fi
}
