#!/usr/bin/env bash
# M9-002: a failed smoke run must never publish the bootstrap credential.
# Feeds obviously fake sentinel tokens through the redaction filter that
# scripts/verify.sh uses for its diagnostics and fails if any sentinel survives.
# No server, no network, no real credentials.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

rc=0
sentinel='smush_adm_FAKESENTINELnotarealtoken-_0'
other='smush_dev_FAKESECONDnotarealtoken123'

fail() {
  echo "test-verify-redaction: FAIL: $*" >&2
  rc=1
}

# redact < text-through-the-real-filter
redact() { bash scripts/verify.sh --redact-stdin; }

check_hidden() { # check_hidden <case name> <needle that must vanish> <input...>
  local name="$1" needle="$2"
  shift 2
  local out
  out=$(printf '%s\n' "$@" | redact) || { fail "$name: filter exited non-zero"; return; }
  if printf '%s\n' "$out" | grep -qF -- "$needle"; then
    fail "$name: sentinel $needle survived redaction"
    printf '  output: %s\n' "$out" >&2
  fi
  if ! printf '%s\n' "$out" | grep -qF '[redacted]'; then
    fail "$name: no [redacted] marker in output"
    printf '  output: %s\n' "$out" >&2
  fi
}

# serve prints "Token: <bootstrap token>" on first run; the smoke test echoes the
# captured log on startup failure or timeout.
check_hidden "serve token line" "$sentinel" \
  "First run: redeem this one-time token within 15 minutes:" \
  "  smush login --bootstrap   (paste token)" \
  "Token: $sentinel" \
  "error: listener busy"

check_hidden "bare token in a log line" "$sentinel" \
  "{\"time\":\"2026-01-01T00:00:00Z\",\"level\":\"ERROR\",\"msg\":\"startup failed\",\"admin_token\":\"$sentinel\"}"

check_hidden "lowercase token label" "$other" \
  "admin token: $other"

check_hidden "two tokens on one line" "$sentinel" \
  "Token: $sentinel backup=$other"

# Text that is not a credential must survive, otherwise diagnostics are useless.
keep=$(printf 'startup failed: bind 127.0.0.1:9999: address already in use\n' | redact)
if [ "$keep" != "startup failed: bind 127.0.0.1:9999: address already in use" ]; then
  fail "ordinary diagnostic text was mangled: $keep"
fi

# The smoke test must not have a raw log dump path left behind.
raw=$(grep -nE "sed -n '1,40p'.*>&2" scripts/verify.sh | grep -v redact || true)
if [ -n "$raw" ]; then
  fail "verify.sh still prints an unredacted log tail: $raw"
fi

if [ "$rc" -eq 0 ]; then
  echo "test-verify-redaction: ok (fake sentinels redacted)"
fi
exit "$rc"
