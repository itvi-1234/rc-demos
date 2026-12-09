#!/usr/bin/env bash
# Install the pinned Crossplane CLI into a private user cache and print its path.
# The download is checked against a pinned sha256; nothing unverified is run.
# Set CROSSPLANE_CLI to use a crossplane binary you already have.
#
# Usage: crossplane/scripts/install-crossplane-cli.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=_lib.sh
source "${SCRIPT_DIR}/_lib.sh"

if [[ "$#" -ne 0 ]]; then
  printf 'usage: %s\n' "$0" >&2
  exit 2
fi

if [[ -n "${CROSSPLANE_CLI:-}" ]]; then
  [[ -x "${CROSSPLANE_CLI}" ]] || die "CROSSPLANE_CLI is not an executable file: ${CROSSPLANE_CLI}"
  printf '%s\n' "${CROSSPLANE_CLI}"
  exit 0
fi

require_command curl

version="${CROSSPLANE_CLI_VERSION}"
os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) die "crossplane CLI: unsupported CPU type $(uname -m)" ;;
esac
case "${version}/${os}_${arch}" in
  v2.5.0/linux_amd64) digest=065dd6b40c9ea5fc71e49900d5c924cc0bec7f58375922ddbde6b402f292347e ;;
  v2.5.0/linux_arm64) digest=2ae3bfe43206e47454c2634dace1427bd35794f616619e8f34ce23ce5b811dfd ;;
  v2.5.0/darwin_amd64) digest=b7d5749caff9c467ec03376b03772aaee2135aaf55f970a8a8fcbc341daf1a42 ;;
  v2.5.0/darwin_arm64) digest=6e0e00370fce82299b931fabee8559eed8a79446172ceb2c24c6d1d76f76fb8c ;;
  *) die "crossplane CLI: no pinned checksum for ${version} on ${os}_${arch}; set CROSSPLANE_CLI to your own binary" ;;
esac

cache="${XDG_CACHE_HOME:-$HOME/.cache}/rc-demos/crossplane-cli/${version}/${os}-${arch}"
binary="${cache}/crossplane"

if [[ -f "${binary}" ]] && [[ "$(sha256_of_stdin <"${binary}")" == "${digest}" ]]; then
  printf '%s\n' "${binary}"
  exit 0
fi

mkdir -p "${cache}"
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

log "downloading Crossplane CLI ${version} for ${os}_${arch}" >&2
curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --max-time 300 \
  "https://cli.crossplane.io/stable/${version}/bin/${os}_${arch}/crossplane" \
  -o "${work}/crossplane"

actual="$(sha256_of_stdin <"${work}/crossplane")"
[[ "${actual}" == "${digest}" ]] || die "crossplane CLI checksum mismatch: expected ${digest}, got ${actual}"

chmod +x "${work}/crossplane"
mv "${work}/crossplane" "${binary}"
"${binary}" version --client >&2
printf '%s\n' "${binary}"
