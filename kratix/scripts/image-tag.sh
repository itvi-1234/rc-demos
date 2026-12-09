#!/usr/bin/env bash
# Print the one tag every ghcr.io/runtimeconditions/* demo image reference uses.
# Fails when the references disagree or use the mutable "latest" tag.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

tags="$(grep -rhoE --exclude-dir=generated 'ghcr\.io/runtimeconditions/[a-z-]+:[A-Za-z0-9._-]+' \
  "${REPO_ROOT}/kratix" "${REPO_ROOT}/validated-profile-handoff/kratix" "${REPO_ROOT}/crossplane" |
  sed 's/.*://' | sort -u)"

if [[ "$(printf '%s\n' "${tags}" | wc -l)" -ne 1 || -z "${tags}" || "${tags}" == "latest" ]]; then
  printf 'demo image references must share one immutable tag, found: %s\n' "${tags//$'\n'/ }" >&2
  exit 1
fi

printf '%s\n' "${tags}"
