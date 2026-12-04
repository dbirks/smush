#!/usr/bin/env bash
# RR14-002 (closes RR13-007): the per-file manifest of the QuickJS cache must not be its own trust anchor.
# Drives scripts/fetch-quickjs.sh against a temp repo-shaped tree using a PATH-stubbed curl, so the test is
# fully offline: the cache-hit cases expect a failed download attempt (that is how a rejected cache shows up),
# and the download cases serve a locally built synthetic archive.
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$here/.."
fail() { printf 'test-fetch-quickjs: FAIL: %s\n' "$1" >&2; exit 1; }
ok() { printf 'ok - %s\n' "$1"; }

[ -f "$repo/engines/quickjs/files.sha256" ] || fail "committed manifest engines/quickjs/files.sha256 is missing"
[ -d "$repo/engines/quickjs/src" ] || fail "run scripts/fetch-quickjs.sh first: $repo/engines/quickjs/src is absent"

work=$(mktemp -d) || fail "mktemp -d"
trap 'rm -rf "$work"' EXIT

# Reuse the shipped manifest() (extracted from the script) instead of duplicating it, so the test cannot drift.
sed -n '/^manifest() {/,/^}$/p' "$repo/scripts/fetch-quickjs.sh" > "$work/manifest.sh"
# shellcheck source=/dev/null
. "$work/manifest.sh" || fail "could not extract manifest() from scripts/fetch-quickjs.sh"
declare -f manifest >/dev/null || fail "manifest() extraction failed"

digest() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi
}

# --- fake repo shaped like the real one, with a pristine verified cache copy -------------------------------
src_root="$repo/engines/quickjs/src"
fake_repo="$work/repo"
mkdir -p "$fake_repo/scripts" "$fake_repo/engines/quickjs"
cp "$repo/scripts/fetch-quickjs.sh" "$fake_repo/scripts/fetch-quickjs.sh"
cp "$repo/engines/quickjs/VERSION" "$fake_repo/engines/quickjs/VERSION"
cp "$repo/engines/quickjs/files.sha256" "$fake_repo/engines/quickjs/files.sha256"
cp -R "$src_root" "$fake_repo/engines/quickjs/src"
cp -R "$src_root" "$work/pristine"

# Stub curl: records that a download was attempted, then fails like an unreachable network.
bin="$work/bin"; mkdir -p "$bin"; mark="$work/curl-attempted"
cat > "$bin/curl" <<EOF
#!/usr/bin/env bash
: > "$mark"
exit 1
EOF
chmod +x "$bin/curl"

fake_dest="$fake_repo/engines/quickjs/src"
run_fetch() {
  rm -f "$mark"
  PATH="$bin:$PATH" bash "$fake_repo/scripts/fetch-quickjs.sh" >"$work/out" 2>"$work/err"
}
# A rejected cache must show up as: non-zero exit (stub curl fails), cache deleted, download attempted.
expect_rejected() {
  local why="$1"
  [ "$rc" -ne 0 ] || fail "$why: still served from cache (exit 0)"
  grep -q 'already present' "$work/out" && fail "$why: reported a cache hit"
  [ -e "$mark" ] || fail "$why: no re-download attempted ($work/out $work/err)"
  [ ! -e "$fake_dest/quickjs.h" ] || fail "$why: tampered cache was not deleted"
}

# 1. Clean cache: hit without any download.
run_fetch; rc=$?
[ "$rc" -eq 0 ] || fail "pristine cache should be a hit, rc=$rc: $(cat "$work/err")"
grep -q 'already present' "$work/out" || fail "pristine cache: expected an 'already present' hit, got: $(cat "$work/out")"
[ ! -e "$mark" ] || fail "pristine cache: a cache hit must not attempt a download"
ok "clean cache is a hit and needs no download"

# 2. One tampered source byte, in-cache bookkeeping untouched.
printf 'X' >> "$fake_dest/quickjs.h"
run_fetch; rc=$?
expect_rejected "tampered source byte"
ok "one tampered source byte is rejected"

# 3. Tampered source AND the in-cache .files.sha256 regenerated to match the tampering (RR13-007 bypass).
rm -rf "$fake_dest"; cp -R "$work/pristine" "$fake_dest"
printf 'X' >> "$fake_dest/quickjs.h"
manifest "$fake_dest" > "$fake_dest/.files.sha256"
run_fetch; rc=$?
expect_rejected "tampered source with a matching in-cache .files.sha256"
ok "source tampered together with its in-cache .files.sha256 is still rejected"

# 4. Self-consistent substituted source set with the archive-pin marker present (RR14-002 bypass).
rm -rf "$fake_dest"; mkdir -p "$fake_dest"
printf 'int JS_Call(void){return -1;}\n' > "$fake_dest/quickjs-amalgam.c"
printf '#define _QUICKJS 1\n' > "$fake_dest/quickjs.h"
grep '^sha256=' "$fake_repo/engines/quickjs/VERSION" | cut -d= -f2 > "$fake_dest/.sha256"
manifest "$fake_dest" > "$fake_dest/.files.sha256"
run_fetch; rc=$?
expect_rejected "substituted source set with matching local bookkeeping"
ok "self-consistent substituted sources are rejected"

# 5. Missing committed manifest: fail loudly, do not silently regenerate, do not download.
mv "$fake_repo/engines/quickjs/files.sha256" "$fake_repo/engines/quickjs/files.sha256.bak"
run_fetch; rc=$?
[ "$rc" -ne 0 ] || fail "missing committed manifest must fail, not regenerate"
grep -q 'files.sha256' "$work/err" || fail "missing committed manifest: unclear error: $(cat "$work/err")"
[ ! -e "$mark" ] || fail "missing committed manifest: refused before any download"
mv "$fake_repo/engines/quickjs/files.sha256.bak" "$fake_repo/engines/quickjs/files.sha256"
ok "a missing committed manifest fails with a clear message and no download"

# --- synthetic archive: exercise the fresh-download path offline -------------------------------------------
stage="$work/stage"; mkdir -p "$stage"
printf 'int main(void){return 0;}\n' > "$stage/a.c"
printf '#define FAKE 1\n' > "$stage/b.h"
archive="$work/fake.zip"
python3 - "$stage" "$archive" <<'PY'
import os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, "w") as z:
    for f in sorted(os.listdir(src)):
        z.write(os.path.join(src, f), f)
PY
sum=$(digest "$archive")

dl_repo="$work/repo-download"
mkdir -p "$dl_repo/scripts" "$dl_repo/engines/quickjs"
cp "$repo/scripts/fetch-quickjs.sh" "$dl_repo/scripts/fetch-quickjs.sh"
printf 'name=quickjs-ng\ntag=v0.0.0-fake\nurl=https://invalid.invalid/fake.zip\nsha256=%s\nlicense=MIT\n' \
  "${sum%% *}" > "$dl_repo/engines/quickjs/VERSION"
manifest "$stage" > "$dl_repo/engines/quickjs/files.sha256"
# Stub curl #2: serve the synthetic archive for `-o <path>`.
cat > "$bin/curl" <<EOF
#!/usr/bin/env bash
prev=""; out=""
for a in "\$@"; do
  if [ "\$prev" = "-o" ]; then out="\$a"; break; fi
  prev="\$a"
done
[ -n "\$out" ] || exit 2
cp "$archive" "\$out"
EOF
chmod +x "$bin/curl"

out=$(PATH="$bin:$PATH" bash "$dl_repo/scripts/fetch-quickjs.sh" 2>&1); rc=$?
[ "$rc" -eq 0 ] || fail "synthetic fresh download failed (rc=$rc): $out"
[ -f "$dl_repo/engines/quickjs/src/a.c" ] || fail "synthetic fresh download did not populate the cache"
cmp -s "$stage/a.c" "$dl_repo/engines/quickjs/src/a.c" || fail "downloaded content differs from the archive"
[ -f "$dl_repo/engines/quickjs/src/.sha256" ] || fail "verified extraction should record the archive pin"
grep -q '^\.files\.sha256$' "$dl_repo/engines/quickjs/files.sha256" && fail "committed manifest should not track cache bookkeeping"
ok "fresh extraction is accepted against the committed manifest"

# 7. A committed manifest that does not describe the pinned archive must reject the fresh extraction.
rm -rf "$dl_repo/engines/quickjs/src"
printf '0000000000000000000000000000000000000000000000000000000000000000  not-in-archive.c\n' \
  >> "$dl_repo/engines/quickjs/files.sha256"
out=$(PATH="$bin:$PATH" bash "$dl_repo/scripts/fetch-quickjs.sh" 2>&1); rc=$?
[ "$rc" -ne 0 ] || fail "fresh extraction must be checked against the committed manifest"
printf '%s\n' "$out" | grep -q 'does not match committed manifest' ||
  fail "fresh-extraction mismatch must be reported clearly, got: $out"
[ ! -d "$dl_repo/engines/quickjs/src" ] || fail "an extraction that fails the committed manifest must be deleted"
ok "an extraction that does not match the committed manifest is rejected and removed"

printf 'test-fetch-quickjs: all cases passed\n'
