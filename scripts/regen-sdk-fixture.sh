#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
if [[ ${1:-} != "" && ${1:-} != --check ]] || (( $# > 1 )); then
  echo "usage: $0 [--check]" >&2; exit 2
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$root"
go build -o "$tmp/smush" ./cmd/smush
"$tmp/smush" sdk pack --output "$tmp/kit"
mkdir "$tmp/app"
tar -C examples/counter --exclude=node_modules --exclude=.smush -cf - . | tar -C "$tmp/app" -xf -
"$tmp/smush" sdk install --kit "$tmp/kit" --project "$tmp/app"
(cd "$tmp/app" && pnpm install --ignore-workspace)
"$tmp/smush" build --project "$tmp/app" --json
fixture="$root/protocol/fixtures/bundles/sdk-counter"
if [[ ${1:-} == --check ]]; then
  cmp "$tmp/app/.smush/build/bundle.js" "$fixture/bundle.js"
  cmp "$tmp/app/.smush/build/manifest.json" "$fixture/manifest.json"
  echo 'SDK counter fixture matches fresh build'
else
  mkdir -p "$fixture"
  cp "$tmp/app/.smush/build/"{bundle.js,manifest.json} "$fixture/"
fi
