#!/usr/bin/env bash
# Check that the tools the demo needs are installed and print their versions.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

for command_name in docker kind kubectl helm curl; do
  require_command "${command_name}"
done
if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
  die "required command not found: sha256sum or shasum"
fi

docker version --format 'docker client {{.Client.Version}}, server {{.Server.Version}} ({{.Server.Os}}/{{.Server.Arch}})' ||
  die "docker is installed but the Docker daemon is not reachable"
kind version
kubectl version --client=true
helm version --short
curl --version | head -n 1

log "cluster ${KIND_CLUSTER_NAME} will use ${KIND_NODE_IMAGE} and Crossplane chart ${CROSSPLANE_CHART_VERSION}"
log "prerequisites look usable"
