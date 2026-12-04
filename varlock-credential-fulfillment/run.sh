#!/bin/sh
set -eu
cd "$(dirname "$0")"
rc=${RC_CLI:-$(sh ../portable-profile/scripts/install-rc.sh)}
command -v docker >/dev/null || { echo "Docker Engine is required" >&2; exit 1; }
if [ ! -x node_modules/.bin/varlock ]; then
  echo "Run npm ci --ignore-scripts in varlock-credential-fulfillment first" >&2
  exit 1
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go build -o "$work/consumer" ./consumer
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$work/workload" ./workload
python3 demo.py "$work/consumer" "$work/workload" "$rc" "${1:-profile.yaml}"
