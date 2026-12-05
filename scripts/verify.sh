#!/usr/bin/env bash
# T-02: single Linux verification entry point (`make verify`).
# Every gate is a step; the first failing step prints its name and exits non-zero.
# SKIP_SMOKE=1 scripts/verify.sh   -> skip the release-binary smoke test (serve not implemented yet).
# ONLY_STEPS=<step,step>          -> run only the named steps (debugging aid).
set -uo pipefail

# M9-002: the smoke test captures `smush serve` output, and a first-run server prints
# its one-time bootstrap token there. Diagnostic lines are never printed raw. The
# filter is part of verify.sh's contract: scripts/test-verify-redaction.sh drives it
# through --redact-stdin so the test exercises the shipped filter, not a copy.
REDACT_SED='s/smush_[a-z]+_[A-Za-z0-9_-]+/[redacted]/g; s/[Tt]oken:.*/Token: [redacted]/g'
redact() { sed -E -e "$REDACT_SED"; }

if [ "${1:-}" = "--redact-stdin" ]; then
  redact
  exit $?
fi

cd "$(git rev-parse --show-toplevel)" || exit 1

export CGO_ENABLED=0

step() {
  local name="$1"
  shift
  if [ -n "${ONLY_STEPS:-}" ] && [[ ",$ONLY_STEPS," != *",$name,"* ]]; then
    printf '\n==> %s\n    skipped (ONLY_STEPS=%s)\n' "$name" "$ONLY_STEPS"
    return 0
  fi
  printf '\n==> %s\n' "$name"
  if "$@"; then
    printf '    %s: ok\n' "$name"
  else
    printf '\nverify: FAILED STEP: %s\n' "$name" >&2
    exit 1
  fi
}

# Always install with frozen-lockfile semantics (RR13-006): a lockfile/manifest mismatch fails here exactly as in a
# clean CI install, and stale node_modules are reconciled to the lockfile. With an up-to-date store this is a no-op;
# on a fresh clone it downloads from the registry (pinned by the lockfile's integrity hashes). --prefer-offline reuses
# the local store first.
ensure_js_deps() {
  pnpm install --frozen-lockfile --prefer-offline
}

check_gofmt() {
  local unformatted
  unformatted=$(gofmt -l cmd internal)
  if [ -n "$unformatted" ]; then
    printf 'gofmt needed on:\n%s\n' "$unformatted" >&2
    return 1
  fi
}

free_port() { # echo an unused loopback TCP port in 9000-9999
  local p
  for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
    p=$((RANDOM % 1000 + 9000))
    # a successful connect means something is listening -> port is taken
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
      echo "$p"
      return 0
    fi
  done
  return 1
}

# show_log prints the first 40 captured smoke-log lines to stderr with credential
# material removed (M9-002).
show_log() {
  sed -n '1,40p' "$1" | redact >&2
}

smoke() { # start the built binary from an empty data dir and check it serves the console
  local home admin preview log pid i body admin_port preview_port
  home=$(mktemp -d)
  log=$(mktemp)
  admin_port=$(free_port) || { echo "no free port" >&2; return 1; }
  preview_port=$(free_port) || { echo "no free port" >&2; return 1; }
  admin="127.0.0.1:$admin_port"
  preview="127.0.0.1:$preview_port"

  SMUSH_HOME="$home" ./bin/smush serve --listen "$admin" --preview-listen "$preview" \
    >"$log" 2>&1 &
  pid=$!
  # shellcheck disable=SC2064
  trap "kill $pid 2>/dev/null || true; rm -rf '$home'; rm -f '$log'" EXIT

  for ((i = 0; i < 60; i++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "smoke: server exited early:" >&2
      show_log "$log"
      return 1
    fi
    if [ "$(curl -fsS -o /dev/null -w '%{http_code}' "http://$admin/healthz" 2>/dev/null)" = "200" ]; then
      break
    fi
    sleep 0.5
  done
  if [ "$i" -ge 60 ]; then
    echo "smoke: /healthz did not return 200 within 30 s on $admin" >&2
    show_log "$log"
    return 1
  fi
  echo "smoke: /healthz ok on $admin"

  if ! body=$(curl -fsS "http://$admin/"); then
    echo "smoke: GET / failed" >&2
    return 1
  fi
  if [[ "$body" != *'<div id="root">'* ]]; then
    echo "smoke: GET / did not return the console HTML containing <div id=\"root\">" >&2
    printf 'body starts: %.200s\n' "$body" | redact >&2
    return 1
  fi
  echo "smoke: GET / returned console HTML"

  kill "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  trap - EXIT
  rm -rf "$home"; rm -f "$log"
}

third_party_fresh() { # docs/THIRD-PARTY.md must match the dependency tree (same check as the security workflow)
  node scripts/license-audit.mjs --markdown | diff -u docs/THIRD-PARTY.md - >/dev/null || {
    echo 'docs/THIRD-PARTY.md is stale; run: node scripts/license-audit.mjs --markdown > docs/THIRD-PARTY.md'; return 1; }
}

step fmt           check_gofmt
step test-redaction bash scripts/test-verify-redaction.sh
step test-e2e-redaction bash scripts/test-e2e-redact.sh
step python-lock   bash scripts/check-python-lock.sh
step js-deps       ensure_js_deps
step workflows     bash -c 'node --test scripts/check-workflows.test.mjs && node scripts/check-workflows.mjs --quiet'
step actionlint    bash scripts/actionlint.sh  # pinned actionlint v1.7.12 over .github/workflows/*.yml
step engine-versions bash -c 'node --test scripts/check-engine-versions.test.mjs && node scripts/check-engine-versions.mjs'
step engine-source bash scripts/fetch-quickjs.sh  # sha256-pinned, skips when present; third-party verifies the license in it
step quickjs-cache-test bash scripts/test-fetch-quickjs.sh  # RR14-002: the committed manifest, not the cache's own, is the trust anchor
step android-sdk-cache-test bash scripts/test-install-android-sdk.sh  # RR38-002: a planted/pre-existing cmdline-tools install is republished, never executed
step third-party   third_party_fresh
step license-selftest node --test scripts/test-license-audit.mjs
step test-go       make test-go
step test-ts       make test-ts
step target-matrix bash -c 'node --test scripts/check-target-matrix.test.mjs && node scripts/check-target-matrix.mjs'
step conformance-selftest node --test scripts/conformance-report.test.mjs
step sdk-fixture  bash scripts/regen-sdk-fixture.sh --check
step a2ui-android-fixture bash scripts/regen-a2ui-android-fixture.sh --check
step test-engine   make test-engine
step build         make build
step test-e2e      make test-e2e
if [ "${SKIP_SMOKE:-0}" = "1" ]; then
  printf '\n==> smoke\n    skipped (SKIP_SMOKE=1)\n'
else
  step smoke       smoke
fi

printf '\nverify: all steps passed\n'
