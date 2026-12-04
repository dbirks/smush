#!/usr/bin/env bash
# Fetch the pinned QuickJS-NG amalgamation into engines/quickjs/src/ and verify it (R-01, ADR-0004).
# Sources are not committed; native builds (Apple/Android) call this first.
#
# Trust anchor (RR14-002, closing RR13-007): the committed, versioned per-file manifest
# engines/quickjs/files.sha256, which lives OUTSIDE the writable cache dir. A cache hit requires the
# computed manifest of $dest to equal that committed manifest, so a modified source together with a
# correspondingly modified in-cache manifest is no longer trusted. After a fresh download the extraction
# is verified against the same committed manifest and the cache is discarded on mismatch. The script never
# writes or regenerates the committed manifest: on a version bump, extract the pinned archive once and run the
# manifest() function below over it, e.g. `manifest engines/quickjs/src > engines/quickjs/files.sha256`.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
# Parse key=value pins without process substitution (macOS ships bash 3.2).
tag=""; url=""; sha256=""
while IFS='=' read -r k v; do
  case "$k" in tag) tag="$v" ;; url) url="$v" ;; sha256) sha256="$v" ;; esac
done < "$root/engines/quickjs/VERSION"
dest="$root/engines/quickjs/src"
trusted="$root/engines/quickjs/files.sha256"
if [ ! -f "$trusted" ]; then
  echo "missing committed per-file manifest $trusted: it is the trust anchor for $dest and must be committed; refusing to regenerate it (RR14-002)" >&2
  exit 1
fi
want=$(cat "$trusted")
# Print "<sha256>  <relpath>" for every regular file under $1, sorted by relpath. The archive contains no
# dotfiles; cache bookkeeping files (.sha256, and a stale .files.sha256 left by an older script version)
# are skipped so they can never influence what is compared to the committed manifest.
manifest() { python3 - "$1" <<'PY'
import hashlib, os, sys
root = sys.argv[1]
rows = []
for d, dirs, files in os.walk(root):
    dirs.sort()
    for f in files:
        if f in (".sha256", ".files.sha256"):
            continue
        p = os.path.join(d, f)
        with open(p, "rb") as fh:
            rows.append((os.path.relpath(p, root), hashlib.sha256(fh.read()).hexdigest()))
for rel, h in sorted(rows):
    print(h, "  ", rel, sep="")
PY
}
# Cache hit: archive pin recorded by a previous run AND content equal to the committed manifest.
if [ -f "$dest/.sha256" ] && [ "$(cat "$dest/.sha256")" = "$sha256" ] &&
  [ "$(manifest "$dest")" = "$want" ]; then
  echo "quickjs-ng $tag already present (archive pin and committed per-file manifest verified)"; exit 0
fi
rm -rf "$dest"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/q.zip" "$url"
if command -v sha256sum >/dev/null; then sum=$(sha256sum "$tmp/q.zip"); else sum=$(shasum -a 256 "$tmp/q.zip"); fi
[ "${sum%% *}" = "$sha256" ] || { echo "sha256 mismatch for $url" >&2; exit 1; }
mkdir -p "$dest"
python3 -c "import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])" "$tmp/q.zip" "$dest"
# The archive hash alone does not prove a complete, unaltered extraction; the same committed manifest
# that gates the cache also gates what a fresh extraction may contain (RR14-002).
if [ "$(manifest "$dest")" != "$want" ]; then
  rm -rf "$dest"
  echo "quickjs-ng $tag: fresh extraction does not match committed manifest $trusted (RR14-002)" >&2
  exit 1
fi
echo "$sha256" > "$dest/.sha256"
echo "quickjs-ng $tag -> $dest"
