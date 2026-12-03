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
for example in counter counter-react a2ui; do
  app="$tmp/$example"
  mkdir "$app"
  tar -C "examples/$example" --exclude=node_modules --exclude=.smush -cf - . | tar -C "$app" -xf -
  "$tmp/smush" sdk install --kit "$tmp/kit" --project "$app"
  (cd "$app" && pnpm install --ignore-workspace)
  "$tmp/smush" build --project "$app" --json
  case "$example" in
    counter) fixture_name=sdk-counter ;;
    counter-react) fixture_name=sdk-react-counter ;;
    a2ui) fixture_name=sdk-a2ui ;;
  esac
  fixture="$root/protocol/fixtures/bundles/$fixture_name"
  if [[ ${1:-} == --check ]]; then
    cmp "$app/.smush/build/bundle.js" "$fixture/bundle.js"
    cmp "$app/.smush/build/manifest.json" "$fixture/manifest.json"
    echo "$fixture_name fixture matches fresh build"
  else
    mkdir -p "$fixture"
    cp "$app/.smush/build/"{bundle.js,manifest.json} "$fixture/"
  fi
done
