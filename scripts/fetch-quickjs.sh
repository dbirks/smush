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
# Per-file manifest written right after a verified extraction; a cache hit must still match it, so a modified or
# missing source file triggers a fresh verified download instead of being trusted (RR13-007).
manifest() { python3 - "$1" <<'PY'
import hashlib, os, sys
root = sys.argv[1]
for d, dirs, files in sorted(os.walk(root)):
    dirs.sort()
    for f in sorted(files):
        if f in (".sha256", ".files.sha256"):
            continue
        p = os.path.join(d, f)
        with open(p, "rb") as fh:
            print(hashlib.sha256(fh.read()).hexdigest(), os.path.relpath(p, root))
PY
}
if [ -f "$dest/.sha256" ] && [ "$(cat "$dest/.sha256")" = "$sha256" ] && [ -f "$dest/.files.sha256" ] &&
  [ "$(manifest "$dest")" = "$(cat "$dest/.files.sha256")" ]; then
  echo "quickjs-ng $tag already present (archive pin and per-file manifest verified)"; exit 0
fi
rm -rf "$dest"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/q.zip" "$url"
if command -v sha256sum >/dev/null; then sum=$(sha256sum "$tmp/q.zip"); else sum=$(shasum -a 256 "$tmp/q.zip"); fi
[ "${sum%% *}" = "$sha256" ] || { echo "sha256 mismatch for $url" >&2; exit 1; }
mkdir -p "$dest"
python3 -c "import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])" "$tmp/q.zip" "$dest"
manifest "$dest" > "$dest/.files.sha256"
echo "$sha256" > "$dest/.sha256"
echo "quickjs-ng $tag -> $dest"
