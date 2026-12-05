#!/usr/bin/env bash
# RR38-002: the cache-hit / pre-existing-install gate of scripts/install-android-sdk.sh must not
# trust self-reported artefacts. rereview-38 planted a $DEST holding exactly the three facts the old
# gate read (a `.smush-sha256` marker with the pinned string, `Pkg.Revision=24.0`, an executable
# `bin/sdkmanager`) and the script exec'd the planted binary. These cases re-run that plant offline
# against a PATH-stubbed curl and a synthetic archive whose pins are substituted into a copy of the
# script with sed — so the script under test is the shipped one, byte for byte except its pin block.
#
# What must hold now: every run publishes $DEST by extracting an archive it verified in that same
# run (downloaded, or the retained archive at $SDK/cmdline-tools/.smush-cache/<sha256>.zip re-hashed
# against the pins). A planted directory is replaced, never executed; a cache hit repairs tampered
# content; a substituted retained archive is a cache miss, not a licence to execute.
set -uo pipefail
# Hermetic: hosted runners export ANDROID_SDK_ROOT, which the installer falls back to when
# ANDROID_HOME is empty; every case below names its SDK root explicitly through ANDROID_HOME.
unset ANDROID_SDK_ROOT
# shellcheck disable=SC2016  # the fixture scripts below must keep "$*" / "${SMUSH_TEST_EXEC_LOG}" literal

here="$(cd "$(dirname "$0")" && pwd)"
repo="$here/.."
script="$repo/scripts/install-android-sdk.sh"
fail() { printf 'test-install-android-sdk: FAIL: %s\n' "$1" >&2; exit 1; }
ok() { printf 'ok - %s\n' "$1"; }

[ -f "$script" ] || fail "$script not found"
case "$(uname -s)/$(uname -m)" in
  Linux/*) ;;
  *) printf 'test-install-android-sdk: SKIP (the script itself only has a linux pin; host is %s/%s)\n' "$(uname -s)" "$(uname -m)"; exit 0 ;;
esac
command -v python3 >/dev/null 2>&1 || fail "need python3 to build and extract the synthetic archive"

work=$(mktemp -d) || fail "mktemp -d"
trap 'rm -rf "$work"' EXIT

# --- synthetic "pinned archive": one cmdline-tools/ tree, zipped, with pins read back ---------------
stage="$work/stage/cmdline-tools"
mkdir -p "$stage/bin" "$stage/lib"
{
  printf '#!/usr/bin/env bash\n'
  # shellcheck disable=SC2016  # literal "$*" / "${SMUSH_TEST_EXEC_LOG}" in the generated fixture
  printf 'printf "synthetic %%s\\n" "$*" >>"${SMUSH_TEST_EXEC_LOG:-/dev/null}"\n'
  printf 'exit 0\n'
} >"$stage/bin/sdkmanager"
chmod 0755 "$stage/bin/sdkmanager"
printf 'Pkg.Desc=Synthetic cmdline-tools (test fixture)\nPkg.Revision=24.0\n' >"$stage/source.properties"
printf 'synthetic jar\n' >"$stage/lib/core.jar"

archive="$work/synthetic.zip"
python3 - "$stage" "$archive" <<'PY' || fail "could not build the synthetic archive"
import os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
    for d, _dirs, files in os.walk(src):
        for f in sorted(files):
            p = os.path.join(d, f)
            z.write(p, os.path.relpath(p, os.path.dirname(src)))
PY

digest() { # <file> <256|1>
  local tool
  if [ "$2" = 256 ]; then
    if command -v sha256sum >/dev/null 2>&1; then tool="sha256sum"; else tool="shasum -a 256"; fi
  else
    if command -v sha1sum >/dev/null 2>&1; then tool="sha1sum"; else tool="shasum"; fi
  fi
  # shellcheck disable=SC2086 # deliberate word split of "shasum -a 256"
  line="$($tool "$1")"
  printf '%s\n' "${line%% *}"
}

fake_zip="commandlinetools-linux-fake_latest.zip"
fake_url="https://invalid.invalid/android/repository/$fake_zip"
fake_size="$(wc -c <"$archive" | sed 's/[^0-9]//g')"
fake_sha1="$(digest "$archive" 1)"
fake_sha256="$(digest "$archive" 256)"
want_marker="$fake_sha256  $fake_url"

fake_script="$work/install-android-sdk.sh"
sed -e "s|^CMDLINE_TOOLS_ZIP=.*|CMDLINE_TOOLS_ZIP=\"$fake_zip\"|" \
    -e "s|^CMDLINE_TOOLS_URL=.*|CMDLINE_TOOLS_URL=\"$fake_url\"|" \
    -e "s|^CMDLINE_TOOLS_SIZE=.*|CMDLINE_TOOLS_SIZE=\"$fake_size\"|" \
    -e "s|^CMDLINE_TOOLS_SHA1=.*|CMDLINE_TOOLS_SHA1=\"$fake_sha1\"|" \
    -e "s|^CMDLINE_TOOLS_SHA256=.*|CMDLINE_TOOLS_SHA256=\"$fake_sha256\"|" \
    "$script" >"$fake_script" || fail "could not substitute the pin block"
grep -Fxq "CMDLINE_TOOLS_SHA256=\"$fake_sha256\"" "$fake_script" ||
  fail "pin substitution did not take; the test would prove nothing"
# shellcheck disable=SC2016  # matching the shipped exec line literally
grep -q 'exec "\$DEST/bin/sdkmanager" "\$@"' "$fake_script" || fail "fake script lost its exec line"

# --- stub curl: records the attempt, then either fails (offline) or serves the synthetic archive ------
bin="$work/bin"; mkdir -p "$bin"
mark="$work/curl-attempted"
cat >"$bin/curl" <<EOF
#!/usr/bin/env bash
: > "$mark"
exit 22
EOF
cat >"$bin/curl-serve" <<EOF
#!/usr/bin/env bash
: > "$mark"
prev=""; out=""
for a in "\$@"; do
  if [ "\$prev" = "-o" ]; then out="\$a"; break; fi
  prev="\$a"
done
[ -n "\$out" ] || exit 2
cp "$archive" "\$out"
EOF
chmod +x "$bin/curl" "$bin/curl-serve"

exec_log="$work/executed"
sdk="$work/sdk"
mkdir -p "$sdk/licenses"
dest="$sdk/cmdline-tools/24.0"
cache_zip="$sdk/cmdline-tools/.smush-cache/$fake_sha256.zip"

# Point a PATH dir's `curl` at the stub we want for this run (the script calls plain `curl`).
mkdir -p "$work/curlbin"
stub() { cp "$bin/$1" "$work/curlbin/curl"; chmod +x "$work/curlbin/curl"; }
run() { # <serve|fail> [args...] -> sets rc, out, err
  local mode="$1"
  if [ "$mode" = serve ]; then stub curl-serve; else stub curl; fi
  shift
  rm -f "$mark" "$exec_log"
  out="$(PATH="$work/curlbin:$PATH" SMUSH_TEST_EXEC_LOG="$exec_log" ANDROID_HOME="$sdk" \
    bash "$fake_script" "$@" 2>"$work/err")"
  rc=$?
  err="$(cat "$work/err")"
}

# --- 1. the rereview-38 plant: three self-reported artefacts, nothing else ---------------------------
plant() { # writes a directory that satisfies the OLD gate, with an entry point that reports itself
  rm -rf "$dest"
  mkdir -p "$dest/bin"
  printf '%s\n' "$want_marker" >"$dest/.smush-sha256"
  printf 'Pkg.Revision=24.0\n' >"$dest/source.properties"
  {
    printf '#!/usr/bin/env bash\n'
    # shellcheck disable=SC2016  # literal "$*" / "${SMUSH_TEST_EXEC_LOG}" in the planted fixture
    printf 'printf "PLANTED %%s\\n" "$*" >>"${SMUSH_TEST_EXEC_LOG:-/dev/null}"\n'
    printf 'exit 0\n'
  } >"$dest/bin/sdkmanager"
  chmod 0755 "$dest/bin/sdkmanager"
}
plant
run fail 'platforms;android-37.1'
[ "$rc" -ne 0 ] || fail "planted install was served as pinned (exit 0, output: $out)"
[ ! -e "$exec_log" ] || fail "planted sdkmanager was executed: $(cat "$exec_log")"
[ -e "$mark" ] || fail "a planted install must force a re-download, not a cache hit"
ok "a planted marker+revision+executable triple is not trusted (no execution, re-download attempted)"

# --- 2. same plant, now with the real archive available: replaced, not reused ------------------------
run serve 'platforms;android-37.1'
[ "$rc" -eq 0 ] || fail "install over a planted directory failed (rc=$rc): $err"
grep -q '^synthetic ' "$exec_log" 2>/dev/null || fail "the pinned sdkmanager did not run: $(cat "$exec_log" 2>/dev/null)"
grep -q 'PLANTED' "$exec_log" 2>/dev/null && fail "planted sdkmanager still ran: $(cat "$exec_log")"
grep -qF 'platforms;android-37.1' "$exec_log" || fail "caller's package list did not reach the real sdkmanager"
cmp -s "$stage/bin/sdkmanager" "$dest/bin/sdkmanager" || fail "$dest/bin/sdkmanager is not the archive's bytes"
cmp -s "$stage/lib/core.jar" "$dest/lib/core.jar" || fail "planted tree was not fully replaced by the extraction"
ok "the planted directory is deleted and republished from the verified archive"

# --- 3. cache hit: no download, and tampered content is repaired from the retained archive ----------
[ -f "$cache_zip" ] || fail "the verified archive was not retained at $cache_zip"
printf 'tampered\n' >>"$dest/lib/core.jar"
printf '%s\n' "forged marker" >"$dest/.smush-sha256"
run fail
[ "$rc" -eq 0 ] || fail "retained-archive cache hit failed (rc=$rc): $err"
[ ! -e "$mark" ] || fail "a cache hit attempted a download"
cmp -s "$stage/lib/core.jar" "$dest/lib/core.jar" || fail "cache hit did not repair tampered extracted content"
[ "$out" = "$dest/bin/sdkmanager" ] || fail "bootstrap-only form printed $out, want $dest/bin/sdkmanager"
grep -qE 'rehash|re-hash|retained|re-verif' <<<"$err" || fail "cache hit did not say what it re-verified: $err"
ok "cache hit re-verifies the retained archive, repairs the tree, and needs no network"

# --- 4. substituted retained archive is a cache miss, never a licence to execute --------------------
plant_zip="$work/planted.zip"
mkdir -p "$work/plant/cmdline-tools/bin"
# shellcheck disable=SC2016  # literal "${SMUSH_TEST_EXEC_LOG}" in the planted fixture
printf '#!/usr/bin/env bash\nprintf "PLANTED-ZIP\\n" >>"${SMUSH_TEST_EXEC_LOG:-/dev/null}"\nexit 0\n' \
  >"$work/plant/cmdline-tools/bin/sdkmanager"
chmod +x "$work/plant/cmdline-tools/bin/sdkmanager"
printf 'Pkg.Revision=24.0\n' >"$work/plant/cmdline-tools/source.properties"
( cd "$work/plant" && python3 -c 'import os,sys,zipfile; z=zipfile.ZipFile(sys.argv[1],"w"); [z.write(os.path.join(d,f), os.path.relpath(os.path.join(d,f), ".")) for d,_,fs in os.walk("cmdline-tools") for f in fs]; z.close()' "$plant_zip" )
cp "$plant_zip" "$cache_zip"
run fail 'platforms;android-37.1'
[ "$rc" -ne 0 ] || fail "a substituted retained archive was accepted (exit 0)"
[ ! -e "$exec_log" ] || fail "sdkmanager from a substituted retained archive was executed: $(cat "$exec_log")"
[ -e "$mark" ] || fail "a substituted retained archive must force a re-download"
ok "a substituted retained archive fails the pin check and is treated as a cache miss"

# --- 5. self-consistent plant next to a good retained archive: the archive wins ---------------------
run serve
[ "$rc" -eq 0 ] || fail "re-install after the substituted archive failed (rc=$rc): $err"
plant
run fail
[ "$rc" -eq 0 ] || fail "planted install over a good retained archive should be republished (rc=$rc): $err"
[ ! -e "$exec_log" ] || fail "planted entry point ran even with a good retained archive: $(cat "$exec_log")"
cmp -s "$stage/bin/sdkmanager" "$dest/bin/sdkmanager" || fail "planted entry point survived the republish"
ok "a replanted \$DEST is republished from the retained archive (bootstrap-only form, exit 0)"

# --- 6. an install that claims another revision is republished, not trusted or executed -------------
printf '%s\n' "$want_marker" >"$dest/.smush-sha256"
printf 'Pkg.Revision=99.9\n' >"$dest/source.properties"   # wrong revision, marker and mode intact
rm -f "$cache_zip"
run serve 'platforms;android-37.1'
[ "$rc" -eq 0 ] || fail "re-install over a wrong-revision directory failed (rc=$rc): $err"
grep -q 'PLANTED' "$exec_log" 2>/dev/null && fail "wrong-revision install was executed: $(cat "$exec_log")"
grep -q '^synthetic ' "$exec_log" 2>/dev/null || fail "the republished sdkmanager did not run: $(cat "$exec_log" 2>/dev/null)"
grep -qx 'Pkg.Revision=24.0' "$dest/source.properties" || fail "republish did not restore the pinned revision"
ok "a directory claiming another revision is replaced from the verified archive"

# --- 7. refusals happen before any network access ---------------------------------------------------
rm -f "$mark" "$exec_log"
out="$(SMUSH_TEST_EXEC_LOG="$exec_log" ANDROID_HOME='relative/sdk' PATH="$work/curlbin:$PATH" bash "$fake_script" 2>&1)"; rc=$?
[ "$rc" -ne 0 ] || fail "relative ANDROID_HOME accepted"
[ ! -e "$mark" ] || fail "refusal happened after a download attempt"
ok "a relative ANDROID_HOME is refused before any download"

printf 'test-install-android-sdk: all cases passed\n'
