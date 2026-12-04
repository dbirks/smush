#!/usr/bin/env bash
# AC-25 / PKG-03: Standalone scaffold test outside the monorepo.
# Prints PASS/FAIL per step and exits non-zero if any step fails.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

T="$(mktemp -d)"
cleanup() {
  rm -rf "$T"
}
trap cleanup EXIT

# Keep Go tool/module caches so `go build` works offline, while isolating HOME
# and npm/pnpm/smush config so no user ~/.npmrc or ~/.config leaks in.
export GOCACHE="${GOCACHE:-$(go env GOCACHE 2>/dev/null || true)}"
export GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE 2>/dev/null || true)}"
export GOPATH="${GOPATH:-$(go env GOPATH 2>/dev/null || true)}"
export HOME="$T/home"
export SMUSH_HOME="$T/smush-home"
export XDG_CONFIG_HOME="$T/xdg-config"
export XDG_DATA_HOME="$T/xdg-data"
export XDG_CACHE_HOME="$T/xdg-cache"
export npm_config_userconfig="$HOME/.npmrc"
mkdir -p "$HOME" "$SMUSH_HOME" "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"

KIT_DIR="$T/kit"
SMUSH_BIN="$T/bin/smush"
SPACE_DIR="$T/dir with spaces"
APP_DIR="$SPACE_DIR/app"
APP_REACT_DIR="$SPACE_DIR/app-react"

failures=0

run_step() {
  local name="$1"
  shift
  printf '==> %s\n' "$name"
  if "$@"; then
    printf 'PASS %s\n' "$name"
    return 0
  else
    printf 'FAIL %s\n' "$name" >&2
    failures=$((failures + 1))
    return 1
  fi
}

step_pack() {
  (cd "$REPO_ROOT" && pnpm sdk:pack -- --output "$KIT_DIR")
}

step_build_smush() {
  mkdir -p "$(dirname "$SMUSH_BIN")"
  (cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$SMUSH_BIN" ./cmd/smush)
}

step_init_apps() {
  mkdir -p "$SPACE_DIR"
  (cd "$SPACE_DIR" && "$SMUSH_BIN" init app --template counter) &&
    (cd "$SPACE_DIR" && "$SMUSH_BIN" init app-react --template counter-react)
}

step_sdk_install() {
  "$SMUSH_BIN" sdk install --project "$APP_DIR" --kit "$KIT_DIR" &&
    "$SMUSH_BIN" sdk install --project "$APP_REACT_DIR" --kit "$KIT_DIR"
}

verify_lockfile_file_deps() {
  local dir="$1"
  (cd "$dir" && pnpm why @smush/sdk) || return 1
  node --input-type=module - "$dir/pnpm-lock.yaml" <<'NODE'
import fs from "node:fs";

const lockPath = process.argv[2];
const text = fs.readFileSync(lockPath, "utf8");
const lines = text.split(/\r?\n/);

let section = "";
let foundSmush = 0;

for (let i = 0; i < lines.length; i++) {
  const line = lines[i];
  if (/^[a-zA-Z0-9_-]+:/.test(line)) {
    section = line.split(":")[0];
    continue;
  }
  if (section === "packages") {
    // pnpm keys file: dependencies with the full spec in the key itself, e.g.
    //   '@smush/protocol@file:vendor/smush-sdk/protocol-0.1.0.tgz':
    // so the version part may contain ':' — split on the '@' after the scope.
    const m = /^  '(@smush\/[^']+)'?:\s*$/.exec(line) ?? /^  (@smush\/[^'\s]+)'?:\s*$/.exec(line);
    if (m) {
      foundSmush++;
      const key = m[1];
      const sep = key.indexOf("@", 1); // skip the leading scope '@'
      const pkg = sep < 0 ? key : key.slice(0, sep);
      const ver = sep < 0 ? "" : key.slice(sep + 1);
      if (!ver.startsWith("file:")) {
        console.error(`Expected file: resolution for ${pkg}, got ${ver || key}`);
        process.exit(1);
      }
      const next = lines[i + 1] ?? "";
      if (!next.includes("tarball: file:vendor/smush-sdk/")) {
        console.error(`Expected vendor/smush-sdk tarball in lockfile for ${pkg}, got: ${next}`);
        process.exit(1);
      }
    }
  }
  if (section === "importers") {
    const m = /^      '?(@smush\/[^':]+)'?:/.exec(line);
    if (m) {
      const pkg = m[1];
      const specLine = lines[i + 1] ?? "";
      const verLine = lines[i + 2] ?? "";
      if (!specLine.includes("file:") || !verLine.includes("file:")) {
        console.error(`Expected file: importer spec/version for ${pkg}, got:\n${specLine}\n${verLine}`);
        process.exit(1);
      }
    }
  }
}

if (foundSmush === 0) {
  console.error(`No @smush/* packages found in ${lockPath}`);
  process.exit(1);
}
console.log(`Verified ${foundSmush} @smush/* lockfile entries resolve via file:`);
NODE
}

# Install a scaffolded project's dependencies. Both starters declare vitest
# (smush init injects the exact version the workspace pins, AC-25), so the
# frozen install reaches the registry once. Everything goes into the isolated
# store XDG_DATA_HOME/pnpm/store — the same store `smush build`'s offline
# dependency install uses (see internal/build/deps.go); pnpm would otherwise
# fall back to a different store when the project and the default store live on
# different filesystems, and the build would fail offline.
PNPM_ARGS=(--config.registry=https://registry.npmjs.org/ --config.store-dir="$XDG_DATA_HOME/pnpm/store")
# smush build trusts only a host-chosen store (M2-002), so name the same store for it explicitly.
export SMUSH_BUILD_STORE_DIR="$XDG_DATA_HOME/pnpm/store"

install_project_deps() {
  local dir="$1" mode="$2"
  case "$mode" in
    registry)
      (cd "$dir" && pnpm install "${PNPM_ARGS[@]}") || return 1 ;;
    offline)
      # No network at all: requires the lockfile plus a warm store.
      (cd "$dir" && pnpm install --offline --frozen-lockfile "${PNPM_ARGS[@]}") || return 1 ;;
    *)
      printf 'FAIL internal: unknown install mode %s\n' "$mode" >&2
      return 1 ;;
  esac
}

step_pnpm_install() {
  install_project_deps "$APP_DIR" registry || return 1
  verify_lockfile_file_deps "$APP_DIR" || return 1
  install_project_deps "$APP_REACT_DIR" registry || return 1
  verify_lockfile_file_deps "$APP_REACT_DIR" || return 1
  # AC-25 also demands the *frozen* install: with lockfiles written and the
  # store warmed, both projects must reinstall with networking disabled.
  install_project_deps "$APP_DIR" offline || return 1
  install_project_deps "$APP_REACT_DIR" offline || return 1
}

step_smush_build() {
  "$SMUSH_BIN" build --project "$APP_DIR" --json &&
    "$SMUSH_BIN" build --project "$APP_REACT_DIR" --json
}

# AC-25: a scaffolded standalone project must run its own tests. `smush init`
# injects an exact vitest devDependency into any starter whose test script runs
# vitest, so step 5 installs the runner and `pnpm test` must pass outside the
# monorepo. Only a starter that declares no test script at all may skip.
project_test_script() {
  node -e 'const p=require(process.argv[1]);const s=(p.scripts||{}).test;process.stdout.write(s==null?"":String(s))' "$1/package.json"
}

project_vitest_spec() {
  node -e 'const p=require(process.argv[1]);const v=(p.devDependencies||{}).vitest;process.stdout.write(v==null?"":String(v))' "$1/package.json"
}

project_typecheck_script() {
  node -e 'const p=require(process.argv[1]);const s=(p.scripts||{}).typecheck;process.stdout.write(s==null?"":String(s))' "$1/package.json"
}

project_typescript_spec() {
  node -e 'const p=require(process.argv[1]);const v=(p.devDependencies||{}).typescript;process.stdout.write(v==null?"":String(v))' "$1/package.json"
}

run_project_tests() {
  local dir="$1" label="$2" mode="$3"
  local script
  script=$(project_test_script "$dir") || return 1
  if [ -z "$script" ]; then
    printf 'SKIP %s tests: %s declares no test script\n' "$label" "$dir/package.json"
    return 0
  fi
  local vitest_spec
  vitest_spec=$(project_vitest_spec "$dir") || return 1
  if [ -z "$vitest_spec" ]; then
    printf 'FAIL %s tests: test script %q is present but package.json declares no devDependencies.vitest\n' "$label" "$script" >&2
    return 1
  fi
  if ! printf '%s' "$vitest_spec" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
    printf 'FAIL %s tests: starter declares non-exact vitest spec %s\n' "$label" "$vitest_spec" >&2
    return 1
  fi
  # Re-run the frozen install so the test toolchain is definitely linked in
  # (step 6 builds through smush's own offline dependency install).
  install_project_deps "$dir" "$mode" || return 1
  local log="$T/tests-${label// /-}.log"
  printf 'Running %s tests (pnpm test, vitest %s)\n' "$label" "$vitest_spec"
  if ! (cd "$dir" && pnpm test) >"$log" 2>&1; then
    printf 'FAIL %s tests: pnpm test exited non-zero; last 40 lines:\n' "$label" >&2
    sed -e 's/\x1b\[[0-9;]*m//g' "$log" | tail -n 40 >&2
    return 1
  fi
  local summary
  summary=$(sed -e 's/\x1b\[[0-9;]*m//g' "$log" |
    grep -E '(Test Files|Tests)[[:space:]]+[0-9]' |
    sed -e 's/^[[:space:]]*//' || true)
  if [ -z "$summary" ]; then
    printf 'FAIL %s tests: pnpm test succeeded but reported no vitest summary; last 20 lines:\n' "$label" >&2
    sed -e 's/\x1b\[[0-9;]*m//g' "$log" | tail -n 20 >&2
    return 1
  fi
  local line
  while IFS= read -r line; do
    printf 'VITEST %s: %s\n' "$label" "$line"
  done <<<"$summary"
  return 0
}

step_project_tests() {
  run_project_tests "$APP_DIR" "counter app" registry &&
    run_project_tests "$APP_REACT_DIR" "react app" registry
}

# AC-25 (typecheck half): a scaffolded standalone project must run its own
# `pnpm typecheck`. Every shipped template declares `"typecheck": "tsc --noEmit"`
# and `smush init` injects the exact typescript + @types/node the workspace pins
# (internal/scaffold/rewrite.go), so `tsc` must resolve from the project's own
# node_modules/.bin outside the monorepo. Only a starter that declares no
# typecheck script at all may skip.
run_project_typecheck() {
  local dir="$1" label="$2"
  local script
  script=$(project_typecheck_script "$dir") || return 1
  if [ -z "$script" ]; then
    printf 'SKIP %s typecheck: %s declares no typecheck script\n' "$label" "$dir/package.json"
    return 0
  fi
  local ts_spec
  ts_spec=$(project_typescript_spec "$dir") || return 1
  if [ -z "$ts_spec" ]; then
    printf 'FAIL %s typecheck: typecheck script %q is present but package.json declares no devDependencies.typescript\n' "$label" "$script" >&2
    return 1
  fi
  if ! printf '%s' "$ts_spec" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
    printf 'FAIL %s typecheck: starter declares non-exact typescript spec %s\n' "$label" "$ts_spec" >&2
    return 1
  fi
  local log="$T/typecheck-${label// /-}.log"
  printf 'Running %s typecheck (pnpm typecheck, typescript %s)\n' "$label" "$ts_spec"
  if ! (cd "$dir" && pnpm typecheck) >"$log" 2>&1; then
    printf 'FAIL %s typecheck: pnpm typecheck exited non-zero; last 40 lines:\n' "$label" >&2
    sed -e 's/\x1b\[[0-9;]*m//g' "$log" | tail -n 40 >&2
    return 1
  fi
  if ! (cd "$dir" && pnpm exec tsc --version) | grep -Fq "$ts_spec"; then
    printf 'FAIL %s typecheck: tsc --version does not report the declared typescript %s\n' "$label" "$ts_spec" >&2
    return 1
  fi
  printf 'TYPECHECK %s: pnpm typecheck passed (typescript %s)\n' "$label" "$ts_spec"
  return 0
}

step_project_typecheck() {
  run_project_typecheck "$APP_DIR" "counter app" &&
    run_project_typecheck "$APP_REACT_DIR" "react app"
}

run_step "1.sdk-pack" step_pack
run_step "2.build-smush" step_build_smush
run_step "3.init-apps" step_init_apps
run_step "4.sdk-install" step_sdk_install
run_step "5.pnpm-install-and-verify-lockfile" step_pnpm_install
run_step "6.smush-build" step_smush_build
run_step "7.project-tests" step_project_tests
run_step "8.project-typecheck" step_project_typecheck

if [ "$failures" -ne 0 ]; then
  printf 'STANDALONE SCAFFOLD TEST FAILED (%d step(s) failed)\n' "$failures" >&2
  exit 1
fi
printf 'STANDALONE SCAFFOLD TEST PASSED\n'
