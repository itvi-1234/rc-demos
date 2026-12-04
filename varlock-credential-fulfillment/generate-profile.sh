#!/bin/sh
set -eu
cd "$(dirname "$0")"
case "${1:-}" in
  ''|--check) ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac
rc=${RC_CLI:-$(sh ../portable-profile/scripts/install-rc.sh)}
generated=$(mktemp)
trap 'rm -f "$generated"' EXIT
go mod download
"$rc" profile generate --dir . --name authenticated-todos \
  --workload-uri github.com/runtimeconditions/rc-demos/varlock-credential-fulfillment/workload \
  --workload-version dev --out "$generated"
"$rc" profile validate "$generated"
if [ "${1:-}" = --check ]; then
  diff -u profile.yaml "$generated"
else
  cp "$generated" profile.yaml
fi
