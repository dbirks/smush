#!/usr/bin/env bash
# AC-25 / PKG-03: Standalone scaffold test outside the monorepo.
# Prints PASS/FAIL per step and exits non-zero if any step fails.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ORIG_STORE_DIR="$(pnpm store path 2>/dev/null || true)"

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
    const m = /^  '?(@smush\/[^':]+)@([^':]+)'?:/.exec(line);
    if (m) {
      foundSmush++;
      const pkg = m[1];
      const ver = m[2];
      if (!ver.startsWith("file:")) {
        console.error(`Expected file: resolution for ${pkg}, got ${ver}`);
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

step_pnpm_install() {
  local counter_args=(install --offline)
  if [ -n "$ORIG_STORE_DIR" ] && [ -d "$ORIG_STORE_DIR" ]; then
    counter_args+=(--config.store-dir="$ORIG_STORE_DIR")
  fi
  (cd "$APP_DIR" && pnpm "${counter_args[@]}") || return 1
  verify_lockfile_file_deps "$APP_DIR" || return 1

  (cd "$APP_REACT_DIR" && pnpm install --config.registry=https://registry.npmjs.org/) || return 1
  verify_lockfile_file_deps "$APP_REACT_DIR" || return 1
}

step_smush_build() {
  "$SMUSH_BIN" build --project "$APP_DIR" --json &&
    "$SMUSH_BIN" build --project "$APP_REACT_DIR" --json
}

step_project_tests() {
  (cd "$APP_DIR" && pnpm test) &&
    (cd "$APP_REACT_DIR" && pnpm test)
}

run_step "1.sdk-pack" step_pack
run_step "2.build-smush" step_build_smush
run_step "3.init-apps" step_init_apps
run_step "4.sdk-install" step_sdk_install
run_step "5.pnpm-install-and-verify-lockfile" step_pnpm_install
run_step "6.smush-build" step_smush_build
run_step "7.project-tests" step_project_tests

if [ "$failures" -ne 0 ]; then
  printf 'STANDALONE SCAFFOLD TEST FAILED (%d step(s) failed)\n' "$failures" >&2
  exit 1
fi
printf 'STANDALONE SCAFFOLD TEST PASSED\n'
