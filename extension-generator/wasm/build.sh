#!/usr/bin/env bash
# Builds the browser bundle of extension-generator and extension-adapter into one flat folder:
#
#   wasm/build.sh <out-dir>
#
# The folder gets extension-playground.wasm, wasm_exec.js of the same Go version, playground.js,
# worker.js, README.md, examples.json and the example input files. See README.md.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $0 <out-dir>" >&2
  exit 2
fi

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
module="$(dirname "$here")"
repo="$(git -C "$module" rev-parse --show-toplevel)"
# Files of an earlier build, such as an example that was renamed since, would stay in the
# bundle, so only build into a new or empty folder.
if [ -e "$1" ] && [ -n "$(ls -A "$1")" ]; then
  echo "$1 is not empty; remove it or give a new folder" >&2
  exit 1
fi
mkdir -p "$1"
out="$(cd "$1" && pwd)"

version="$(git -C "$repo" describe --always --dirty)"

echo "building extension-playground.wasm, version $version"
(
  cd "$module"
  GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -tags slim -trimpath \
    -ldflags "-s -w -X main.version=$version" \
    -o "$out/extension-playground.wasm" ./wasm
)

chmod 0644 "$out/extension-playground.wasm"

# wasm_exec.js must come from the Go version that built the module. Go 1.24 moved it to lib/wasm.
# install sets the mode, because files in the Go module cache are read-only.
goroot="$(cd "$module" && go env GOROOT)"
if [ -f "$goroot/lib/wasm/wasm_exec.js" ]; then
  install -m 0644 "$goroot/lib/wasm/wasm_exec.js" "$out/"
else
  install -m 0644 "$goroot/misc/wasm/wasm_exec.js" "$out/"
fi

install -m 0644 "$here/web/playground.js" "$here/web/worker.js" "$here/README.md" "$out/"

# The examples are the demo inputs of this repository, copied as they are. Each line is:
# id, title, input file below the repository root, and the generate options as JSON.
# idPrefix is the example prefix of the extension-generator README. The XRD has no version
# label, and no file in the repository gives the version of its extension, so it uses the
# version of the README example for this XRD.
examples=(
  'kratix-redis|Kratix Promise: Redis|kratix/manifests/promises/redis.yaml|{"idPrefix": "https://platform.example.com/extensions"}'
  'crossplane-redis-cache|Crossplane XRD: RedisCache|crossplane/manifests/platform/xrd-redis-cache.yaml|{"idPrefix": "https://platform.example.com/extensions", "version": "0.1.0"}'
)
declare -A used=()
{
  echo "["
  separator=""
  for example in "${examples[@]}"; do
    IFS='|' read -r id title source options <<<"$example"
    # The bundle is flat, so each input keeps only its file name.
    file="$(basename "$source")"
    if [ -n "${used[$file]:-}" ]; then
      echo "two examples use the file name $file" >&2
      exit 1
    fi
    used[$file]=1
    install -m 0644 "$repo/$source" "$out/$file"
    printf '%s  {"id": "%s", "title": "%s", "file": "%s", "options": %s}' "$separator" "$id" "$title" "$file" "$options"
    separator=$',\n'
  done
  printf '\n]\n'
} >"$out/examples.json"
chmod 0644 "$out/examples.json"

ls -l "$out"
