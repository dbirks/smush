#!/usr/bin/env bash
# e2e-preview.sh — repeatable out-of-repo deploy + browser preview check.
# Evidence for AC-01 (fresh Go binary serves the console and apps with no Node on PATH),
# AC-03/W-02 (real deployed generation rendered in the browser preview through the console).
#
# Everything runs in a throwaway directory; the cleanup trap kills only the server PID it
# started. Screenshots land in .work-e2e-preview/ (gitignored). Never prints the bootstrap
# token: all captured output goes through redact(), including the browser driver's own
# stdout/stderr (RR15-005), which it also scrubs itself — see scripts/e2e-redact.mjs.
#
# Usage: scripts/e2e-preview.sh          (or: make e2e-preview)
#   E2E_INBOX_CAPTURE=0  skip the idea-inbox capture flow (simulated dictation transcript
#                        through the preview voice/outbox providers; on by default).
#   E2E_OUT=DIR          screenshot directory (default .work-e2e-preview).
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$REPO"

OUT=${E2E_OUT:-$REPO/.work-e2e-preview}
APPS=(hello counter idea-inbox)
PROFILES=(watch iphone android)
INBOX_CAPTURE=${E2E_INBOX_CAPTURE:-1}
# JSON credential values first: the header rule below is line-greedy like the old
# [Tt]oken: rule, and session cookie / CSRF values are unprefixed base64url, so the
# smush_ pattern alone could never catch them (review M-02).
# KEEP IN SYNC: scripts/e2e-redact.mjs is the JS mirror the browser driver uses for the text
# it prints itself (screenshots cannot be filtered); scripts/test-e2e-redact.sh feeds fake
# sentinels through both implementations.
REDACT_SED='s/"(csrf[Tt]oken|cookie|authorization)"[[:space:]]*:[[:space:]]*"[^"]*"/"\1":"[redacted]"/g; s/(Set-Cookie|Cookie|Authorization)[[:space:]]*[:=][[:space:]]*.*/\1: [redacted]/Ig; s/smush_[A-Za-z0-9_-]*/[redacted]/g; s/[Tt]oken:.*/Token: [redacted]/g'

T=$(mktemp -d)
PID=""
LOG=""
# L-04: bind port 0 and read the addresses the server actually bound back from its log, so no
# probed port is ever released and re-bound (the classic free_port TOCTOU race). Both origins
# get their own ephemeral port; the server logs the real bound addresses and derives the
# preview origin from them (internal/api/server.go logs adminLn/previewLn.Addr()).
LISTEN_SPEC='127.0.0.1:0'
PORT=''            # real admin port, filled in by start_server
URL=''             # real admin origin, filled in by start_server
PW=$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | cut -c1-20)

redact() { sed -E -e "$REDACT_SED"; }
say() { printf 'e2e-preview: %s\n' "$*"; }
die() {
  die_as 1 "$@"
}
# die_as <exit code> <message> — same evidence, but keeps a child's own status (RR15-005).
die_as() {
  local code=$1
  shift
  printf 'e2e-preview: FAILED: %s\n' "$*" >&2
  if [ -n "$LOG" ] && [ -f "$LOG" ]; then
    printf -- '--- last 40 server log lines (redacted) ---\n' >&2
    tail -n 40 "$LOG" | redact >&2
  fi
  exit "$code"
}
# Anything printed from captured output is redacted (M9-002 discipline).
dump() { redact; }

cleanup() {
  local rc=$?
  # Stop the server before copying, so shutdown records reach the artifact (L-06), and
  # make every step non-fatal: an aborted EXIT trap would orphan the server and leave the
  # unredacted temp dir behind (M-03).
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  PID=""
  if [ "$rc" -ne 0 ] && [ -d "$OUT" ]; then
    # Keep redacted server logs for the CI artifact when a check fails. Truncate once, on
    # the first log copied, so artifacts from two failing runs never mix (L-05) and a build
    # failure leaves no empty artifact behind.
    copied=0
    for f in "$T"/serve*.log; do
      [ -f "$f" ] || continue
      [ "$copied" = 1 ] || { : >"$OUT/server.log" || true; copied=1; }
      redact <"$f" >>"$OUT/server.log" || true
    done || true
  fi
  rm -rf "$T" || true
  exit $rc
}
trap cleanup EXIT

# jget <dot.path> — read JSON on stdin, print one field (Node is allowed for tooling).
jget() {
  node --input-type=commonjs -e '
    const j = JSON.parse(require("fs").readFileSync(0, "utf8"));
    let v = j;
    for (const k of process.argv[1].split(".")) v = v == null ? v : v[k];
    process.stdout.write(String(v == null ? "" : v));
  ' "$1"
}

stop_server() {
  [ -n "$PID" ] || return 0
  kill "$PID" 2>/dev/null || true
  wait "$PID" 2>/dev/null || true   # the data-dir lock is released only after exit
  PID=""
}

start_server() { # start_server <logfile>; sets PORT/URL from the bound admin address
  LOG=$1
  : >"$LOG"
  # AC-01: the server process must not need Node. PATH is rebuilt without it.
  env PATH="$T/nonode" "$T/smush" serve --home "$T/home" \
    --listen "$LISTEN_SPEC" --preview-listen "$LISTEN_SPEC" --no-open \
    >>"$LOG" 2>&1 &
  PID=$!
  local i line bound preview
  for ((i = 0; i < 120; i++)); do
    kill -0 "$PID" 2>/dev/null || die "server exited during startup"
    if grep -q 'server listening' "$LOG"; then
      # Read the real ports from the JSON "server listening" record instead of assuming them.
      line=$(grep 'server listening' "$LOG" | tail -n 1)
      bound=$(printf '%s' "$line" | sed -nE 's/.+"listen":"([^"]*)".*/\1/p')
      preview=$(printf '%s' "$line" | sed -nE 's/.+"previewListen":"([^"]*)".*/\1/p')
      case "$bound" in '' | *:0) die "server did not report a bound admin address" ;; esac
      case "$preview" in '' | *:0) die "server did not report a bound preview origin" ;; esac
      PORT=${bound##*:}
      URL="http://$bound"
      # Anything printed from captured output is redacted (M9-002 discipline).
      printf 'e2e-preview: admin origin %s (port %s); preview origin %s\n' "$URL" "$PORT" "$preview" | redact
      return 0
    fi
    sleep 0.5
  done
  die "server did not report 'server listening' within 60 s"
}

say "build (make web + go build)"
make web >/dev/null
go build -o "$T/smush" ./cmd/smush

say "pack the SDK kit"
"$T/smush" sdk pack --output "$T/kit" | dump

say "install the SDK kit into out-of-repo copies of the examples"
mkdir -p "$T/apps" "$T/cli" "$T/home" "$OUT"
for e in "${APPS[@]}"; do
  cp -r "examples/$e" "$T/apps/$e"
  rm -rf "$T/apps/$e/node_modules"
  "$T/smush" sdk install --kit "$T/kit" --project "$T/apps/$e" | dump
  (cd "$T/apps/$e" && pnpm install --ignore-workspace --no-frozen-lockfile >/dev/null) ||
    die "pnpm install failed for $T/apps/$e"
done

say "stage a PATH without node/npm/npx/pnpm/corepack"
mkdir -p "$T/nonode"
shopt -s nullglob
EXCLUDE=' node nodejs npm npx pnpm corepack '
IFS=':' read -r -a PATHDIRS <<<"$PATH"
for d in "${PATHDIRS[@]}"; do
  [ -d "$d" ] || continue
  for f in "$d"/*; do
    n=${f##*/}
    case "$EXCLUDE" in *" $n "*) continue ;; esac
    [ -x "$f" ] && [ ! -d "$f" ] || continue
    [ -e "$T/nonode/$n" ] && continue
    ln -s "$f" "$T/nonode/$n"
  done
done
shopt -u nullglob
for n in node nodejs npm npx pnpm corepack; do
  [ -e "$T/nonode/$n" ] && die "staged PATH still contains $n"
done

say "start server on $LISTEN_SPEC (ephemeral ports, Node-less PATH)"
start_server "$T/serve1.log"

say "bootstrap the CLI against the running server"
TOKEN=$(sed -n 's/^Token: //p' "$T/serve1.log" | head -n 1)
[ -n "$TOKEN" ] || die "no bootstrap token in the server log"
printf '%s\n' "$TOKEN" | "$T/smush" --home "$T/cli" --server "$URL" login --bootstrap | dump
unset TOKEN

# The browser signs in with the admin password; set-password is offline maintenance, so
# stop the server first (the data-dir lock) and start it again afterwards. The restart binds
# new ephemeral ports, so URL is refreshed by start_server before it is used again; the CLI
# admin token is not bound to an origin (internal/cli stores it per home), and every preview
# session below is created against the final origin.
say "set the admin password and restart the server"
stop_server
printf '%s\n' "$PW" | "$T/smush" --home "$T/home" --server "$URL" admin set-password |
  dump || die "admin set-password failed"
start_server "$T/serve2.log"

cli() { "$T/smush" --home "$T/cli" --server "$URL" "$@"; }

say "register, deploy and open preview sessions"
SESSIONS=$T/sessions.json
printf '[' >"$SESSIONS"
first=1
for e in "${APPS[@]}"; do
  toml="$T/apps/$e/smush.toml"
  mid=$(sed -nE 's/^id[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$toml" | head -n 1)
  mname=$(sed -nE 's/^name[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$toml" | head -n 1)
  [ -n "$mid" ] && [ -n "$mname" ] || die "cannot read id/name from $toml"
  uuid=$(cli apps create "$mid" "$mname") || die "apps create failed for $e"
  cli deploy "$T/apps/$e" | dump || die "deploy failed for $e"
  for p in "${PROFILES[@]}"; do
    # --headless=false: this script drives its own Chromium, so the CLI must not launch the
    # built-in preview driver (which would attach a second page and consume the command queue).
    json=$(cli --json preview start "$uuid" --profile "$p" --headless=false) ||
      die "preview start failed for $e/$p"
    url=$(printf '%s' "$json" | jget data.consoleUrl)
    sid=$(printf '%s' "$json" | jget data.id)
    [ -n "$url" ] && [ -n "$sid" ] || die "preview start returned no session for $e/$p"
    [ $first -eq 1 ] || printf ',' >>"$SESSIONS"
    first=0
    printf '{"app":"%s","check":"%s","profile":"%s","id":"%s","consoleUrl":"%s"}' \
      "$e" "$e" "$p" "$sid" "$url" >>"$SESSIONS"
  done
done
printf ']' >>"$SESSIONS"

say "drive the console in a browser"
# The driver prints Playwright errors, page text, URLs and console lines, so its stdout AND
# stderr go through redact() too (RR15-005): a raw Authorization header, CSRF value or the
# generated password must never reach the console log or the CI log. pipefail is on, so read
# PIPESTATUS[0] to keep the driver's own exit status instead of sed's. Failure screenshots
# stay unredacted artifacts by nature — the driver scrubs what it prints, and the example
# apps must never show a credential on screen.
rc=0
E2E_OUT=$OUT E2E_USER=admin E2E_PASS=$PW E2E_INBOX_CAPTURE=$INBOX_CAPTURE \
  node scripts/e2e-preview.mjs "$SESSIONS" 2>&1 | redact || rc=${PIPESTATUS[0]}
[ "$rc" -eq 0 ] || die_as "$rc" "browser driver exited $rc (output above is redacted)"

say "assert the server never spawned Node"
kids=$(pgrep -P "$PID" || true)
for c in $kids; do
  comm=$(cat "/proc/$c/comm" 2>/dev/null || echo unknown)
  case "$comm" in node | nodejs | npm | npx | pnpm | corepack)
    die "server pid $PID has a child named $comm"
    ;;
  esac
done
printf 'PASS server (pid %s) has no Node child process (children: %s)\n' "$PID" \
  "${kids:-none}"

redact <"$T/serve1.log" >"$OUT/server.log"
redact <"$T/serve2.log" >>"$OUT/server.log"
printf '\ne2e-preview: all checks passed — screenshots and redacted server log in %s\n' "$OUT"
