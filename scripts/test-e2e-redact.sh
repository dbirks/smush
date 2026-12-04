#!/usr/bin/env bash
# test-e2e-redact.sh — the e2e-preview failure artifacts must never carry a credential.
# Feeds obviously fake sentinels through the REDACT_SED filter that scripts/e2e-preview.sh
# applies to every captured line (M9-002 / review M-02), and through its JS mirror
# scripts/e2e-redact.mjs, which the browser driver uses for the text it prints itself
# (RR15-005 — screenshots are separate artifacts and cannot be redacted after the fact).
# Only the REDACT_SED assignment is sourced from that script; no server, no network.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

rc=0
session='FAKESESSIONVALUE-tx_yZ0123456789abcdefghijklmnop'
cookie='FAKECOOKIEVALUEdeadbeef'
csrf='FAKECSRFVALUE-x'
bearer='FAKEBEARERTOKENVALUE'
bootstrap='smush_adm_FAKESENTINELnotarealtoken-_0'

fail() {
  echo "test-e2e-redact: FAIL: $*" >&2
  rc=1
}

# Pull just the filter value out of the script (it is a single-quoted one-liner).
line=$(grep -m1 '^REDACT_SED=' scripts/e2e-preview.sh)
[ -n "$line" ] || {
  echo 'test-e2e-redact: FAIL: no REDACT_SED in scripts/e2e-preview.sh' >&2
  exit 1
}
REDACT_SED=${line#*\'}
REDACT_SED=${REDACT_SED%\'}
redact() { sed -E -e "$REDACT_SED"; }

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

check_equals() { # check_equals <case name> <expected line> <input line>
  local name="$1" want="$2" input="$3" out
  out=$(printf '%s\n' "$input" | redact) || { fail "$name: filter exited non-zero"; return; }
  if [ "$out" != "$want" ]; then
    fail "$name: expected '$want', got '$out'"
  fi
}

# Response header form (what a request/panic log would carry for a session cookie).
check_hidden "Set-Cookie session value" "$session" \
  "Set-Cookie: smush_session=$session; Path=/; HttpOnly"

# Request header form.
check_hidden "Cookie request header" "$cookie" \
  "Cookie: smush_session=$cookie"

# Authorization header.
check_hidden "Authorization header" "$bearer" \
  "Authorization: Bearer $bearer"

# JSON values, including the ones a Go struct field would produce.
check_hidden "cookie JSON value" "$cookie" \
  "{\"cookie\":\"smush_session=$cookie\",\"csrfToken\":\"$csrf\"}"
check_hidden "csrfToken JSON value" "$csrf" \
  "{\"csrfToken\":\"$csrf\",\"username\":\"admin\",\"scopes\":[\"admin\"]}"
check_hidden "authorization JSON value" "$bearer" \
  "{\"authorization\":\"$bearer\",\"requestId\":\"dead-beef\"}"

# Bootstrap token lines (the pre-existing patterns must keep working).
check_hidden "bootstrap token" "$bootstrap" \
  "First run: redeem this one-time token within 15 minutes:" \
  "Token: $bootstrap"
check_equals "short token line" 'Token: [redacted]' 'Token: x'

# JSON sibling fields must survive, otherwise the artifact is useless.
keep=$(printf '{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"preview purge failed","count":3}\n' | redact)
if [ "$keep" != '{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"preview purge failed","count":3}' ]; then
  fail "ordinary diagnostic JSON was mangled: $keep"
fi
keep=$(printf 'startup failed: bind 127.0.0.1:9999: address already in use\n' | redact)
if [ "$keep" != "startup failed: bind 127.0.0.1:9999: address already in use" ]; then
  fail "ordinary diagnostic text was mangled: $keep"
fi

# --- RR15-005: the JS mirror and the pipe that carries the driver's output -----------------

# Differential check: on these vectors the JS mirror must agree with the sed filter byte for
# byte, otherwise the two implementations drift apart silently (the driver has to scrub where
# sed cannot reach — screenshots and the values it types into the page).
vectors=$(mktemp)
printf '%s\n' \
  "Set-Cookie: smush_session=$session; Path=/; HttpOnly" \
  "Cookie: smush_session=$cookie" \
  "Authorization: Bearer $bearer" \
  "{\"cookie\":\"smush_session=$cookie\",\"csrfToken\":\"$csrf\"}" \
  "{\"csrfToken\":\"$csrf\",\"username\":\"admin\",\"scopes\":[\"admin\"]}" \
  "{\"authorization\":\"$bearer\",\"requestId\":\"dead-beef\"}" \
  'First run: redeem this one-time token within 15 minutes:' \
  "Token: $bootstrap" \
  'Token: x' \
  'GET /auth/me -> 500' \
  'startup failed: bind 127.0.0.1:9999: address already in use' \
  '{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"preview purge failed","count":3}' \
  'FAIL hello/watch: page.goto: Timeout 45000ms exceeded; token: TTT' >"$vectors"
if ! command -v node >/dev/null 2>&1; then
  fail 'node not on PATH, cannot test the JS redact mirror'
else
  jsout=$(mktemp)
  node --input-type=module -e '
    const { redact } = await import("./scripts/e2e-redact.mjs");
    process.stdout.write(redact(await new Promise((r) => {
      const c = [];
      process.stdin.on("data", (d) => c.push(d));
      process.stdin.on("end", () => r(Buffer.concat(c).toString("utf8")));
    })));
  ' <"$vectors" >"$jsout" || fail 'JS mirror exited non-zero'
  if ! diff -u <(redact <"$vectors") "$jsout" >&2; then
    fail 'JS mirror (scripts/e2e-redact.mjs) disagrees with REDACT_SED'
  fi

  # The same sentinel lines, now through the driver-facing entry point and its extra rules.
  if node --test scripts/e2e-redact.test.mjs >"$jsout" 2>&1; then
    js_case=$(grep -cE '^✔ ' "$jsout" || true)
    echo "test-e2e-redact: js mirror ok (${js_case:-0} node --test cases passed)"
  else
    fail 'node --test scripts/e2e-redact.test.mjs failed'
    sed 's/^/  /' "$jsout" >&2
  fi
  rm -f "$jsout"
fi
rm -f "$vectors"

# The driver must run behind this filter, keeping its own exit status.
if ! grep -Eq 'node scripts/e2e-preview\.mjs.*2>&1 \| redact' scripts/e2e-preview.sh ||
  ! grep -q 'PIPESTATUS\[0\]' scripts/e2e-preview.sh; then
  fail 'scripts/e2e-preview.sh no longer pipes the browser driver through redact with PIPESTATUS'
fi
if ! grep -q "from './e2e-redact.mjs'" scripts/e2e-preview.mjs; then
  fail 'scripts/e2e-preview.mjs no longer imports the JS redact mirror'
fi

if [ "$rc" -eq 0 ]; then
  echo "test-e2e-redact: ok (fake sentinels redacted by sed and by the JS mirror)"
fi
exit "$rc"
