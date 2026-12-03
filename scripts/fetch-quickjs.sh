#!/usr/bin/env bash
# Fetch the pinned QuickJS-NG amalgamation into engines/quickjs/src/ and verify its sha256 (R-01, ADR-0004).
# Sources are not committed; native builds (Apple/Android) call this first.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
. <(grep -E '^(tag|url|sha256)=' "$root/engines/quickjs/VERSION")
dest="$root/engines/quickjs/src"
if [ -f "$dest/.sha256" ] && [ "$(cat "$dest/.sha256")" = "$sha256" ]; then echo "quickjs-ng $tag already present"; exit 0; fi
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/q.zip" "$url"
echo "$sha256  $tmp/q.zip" | sha256sum -c - >/dev/null || { echo "sha256 mismatch for $url" >&2; exit 1; }
mkdir -p "$dest"
python3 -c "import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])" "$tmp/q.zip" "$dest"
echo "$sha256" > "$dest/.sha256"
echo "quickjs-ng $tag -> $dest"
