#!/usr/bin/env bash
# Fetch the pinned QuickJS-NG amalgamation into engines/quickjs/src/ and verify its sha256 (R-01, ADR-0004).
# Sources are not committed; native builds (Apple/Android) call this first.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
# Parse key=value pins without process substitution (macOS ships bash 3.2).
tag=""; url=""; sha256=""
while IFS='=' read -r k v; do
  case "$k" in tag) tag="$v" ;; url) url="$v" ;; sha256) sha256="$v" ;; esac
done < "$root/engines/quickjs/VERSION"
dest="$root/engines/quickjs/src"
if [ -f "$dest/.sha256" ] && [ "$(cat "$dest/.sha256")" = "$sha256" ]; then echo "quickjs-ng $tag already present"; exit 0; fi
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/q.zip" "$url"
if command -v sha256sum >/dev/null; then sum=$(sha256sum "$tmp/q.zip"); else sum=$(shasum -a 256 "$tmp/q.zip"); fi
[ "${sum%% *}" = "$sha256" ] || { echo "sha256 mismatch for $url" >&2; exit 1; }
mkdir -p "$dest"
python3 -c "import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])" "$tmp/q.zip" "$dest"
echo "$sha256" > "$dest/.sha256"
echo "quickjs-ng $tag -> $dest"
