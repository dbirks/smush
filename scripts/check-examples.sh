#!/usr/bin/env bash
# Example gate for the starter apps (EX-01, B-01, AC-26).
#
# For every example this runs
#   1. pnpm --filter @smush-examples/<name> typecheck
#   2. pnpm --filter @smush-examples/<name> test
#   3. a bundle check plus a Node-builtin scan, and prints a size table
# Mock/preview evidence only — nothing here is hardware or simulator proof.
#
# BUNDLE GATE
#   The gate is the real CLI: `smush build --project <dir> --target watchos
#   --json`. The binary is always built fresh from this checkout
#   (`go build -o "$work/bin/smush" ./cmd/smush`, scratch dir removed on exit), so
#   a leftover bin/smush or a stale `smush` on PATH can never be the thing under
#   test. Set SMUSH_BIN to point the gate at a specific binary instead, or
#   SMUSH_GATE=esbuild to run the fallback below without Go.
#   The Node-builtin scan runs over the bundle the CLI wrote (.smush/build/
#   bundle.js, path taken from the JSON result); the declared wasm-js backend
#   handler is still bundled with esbuild + the §8 options, because `smush build`
#   only emits the UI bundle. Sizes are unminified local builds.
#   Fallback (no Go toolchain, or SMUSH_GATE=esbuild): esbuild 0.28.2 driven with
#   the exact options from docs/ARCHITECTURE.md §8 — IIFE, platform neutral,
#   target ES2020, main-fields module,main, conditions smush,import, JSX
#   automatic with the react import source, no legal comments, UTF-8 — plus the
#   synthetic entry wrapper the Go builder generates. The fallback proves the
#   apps bundle and contain no Node builtins; it does not enforce the Go
#   size/dependency policy.
#
# @smush/* RESOLUTION AND THE CONTAINMENT POLICY (read before "fixing this")
#   internal/build rejects bundle inputs whose realpath leaves the project
#   directory (internal/build/containment.go, inputEscapeCheck →
#   "import escapes project: <path>; the resolved file is outside the project
#   directory (B-02)"). In this monorepo, examples/<name>/node_modules/@smush/*
#   are pnpm links into ../../packages, so their realpath is outside the example
#   directory: running `smush build` on examples/<name> in a bare workspace
#   checkout fails that check by design, and that failure is not an example bug.
#   The supported layout is a per-project SDK kit, which the policy allows as a
#   second authorized root (vendor/smush-sdk):
#     smush sdk pack --output ./sdk-kit
#     smush sdk install --project examples/<name>
#   So the CLI gate does exactly that, on a scratch copy of the example (never on
#   the checkout — `sdk install` rewrites package.json): the example's sources are
#   copied to $work/projects/<name> (node_modules excluded), the kit is installed
#   there, its dependencies are installed there, and only then is
#   `smush build --project $work/projects/<name>` run. The script deliberately
#   does not weaken the policy.
#
# Usage: scripts/check-examples.sh [example ...]     (default: all examples)
# Env:   SMUSH_BIN=path/to/smush   use this CLI for the bundle gate (skip the build)
#        SMUSH_GATE=esbuild        force the esbuild fallback (no Go build)
#        SMUSH_GO_LOCK=path        take this flock around `go build` (shared machine)
#        KEEP_WORK=1               keep the scratch directory with the bundles
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

all=(hello counter counter-react idea-inbox research homelab launcher backend-demo)
names=("$@")
if [ ${#names[@]} -eq 0 ]; then names=("${all[@]}"); fi

work="$(mktemp -d)"
wrapper=''
cleanup() {
  if [ -n "$wrapper" ]; then rm -f "$wrapper"; fi
  rm -rf "$work"
}
if [ -n "${KEEP_WORK:-}" ]; then
  trap - EXIT
  echo "check-examples: keeping $work"
else
  trap cleanup EXIT
fi

manifest_field() { sed -n "s/^$2 = \"\\([A-Za-z0-9_./-]*\\)\"/\\1/p" "examples/$1/smush.toml" | head -1; }

# Workspace packages typecheck against their dist/ declarations (§7).
for pkg in protocol runtime ui sdk react testing server; do
  if [ ! -d "packages/$pkg/dist" ]; then
    echo "check-examples: building packages/$pkg (dist is gitignored)"
    pnpm --filter "@smush/$pkg" build >/dev/null
  fi
done

esbuild_bin() {
  if [ -x "$root/node_modules/.bin/esbuild" ]; then
    printf '%s\n' "$root/node_modules/.bin/esbuild"
    return 0
  fi
  local found
  found="$(pnpm --filter @smush/preview exec sh -c 'command -v esbuild' 2>/dev/null | tail -1 || true)"
  [ -n "$found" ] || return 1
  printf '%s\n' "$found"
}

# The CLI under test, built from *this* checkout. Never $root/bin/smush and never
# a `smush` on PATH: both are leftovers of an earlier build.
fresh_smush() {
  local out="$work/bin/smush"
  mkdir -p "$work/bin"
  local cmd=(env CGO_ENABLED=0 go build -o "$out" ./cmd/smush)
  if [ -n "${SMUSH_GO_LOCK:-}" ]; then
    cmd=(flock "$SMUSH_GO_LOCK" "${cmd[@]}")
  fi
  if ! "${cmd[@]}"; then
    echo "check-examples: go build ./cmd/smush FAILED (no CLI bundle gate)" >&2
    return 1
  fi
  if [ ! -x "$out" ] || ! "$out" build --help >/dev/null 2>&1; then
    echo "check-examples: $out has no 'build' command (no CLI bundle gate)" >&2
    return 1
  fi
  printf '%s\n' "$out"
}

pick_smush() {
  if [ "${SMUSH_GATE:-auto}" = "esbuild" ]; then
    return 1
  fi
  if [ -n "${SMUSH_BIN:-}" ]; then
    # Validated up front (see below); an explicit override is honoured as given.
    printf '%s\n' "$SMUSH_BIN"
    return 0
  fi
  fresh_smush
}

# Copy an example into the supported standalone layout and install its
# dependencies there. Prints the staged project directory, or fails.
stage_project() {
  local name="$1" dst="$work/projects/$1"
  mkdir -p "$dst"
  tar -C "examples/$name" --exclude=./node_modules --exclude=./.smush -cf - . | tar -C "$dst" -xf -
  if ! "$SMUSH" sdk install --project "$dst" --kit "$work/kit" >"$dst/.sdk-install.log" 2>&1; then
    sed 's/^/    /' "$dst/.sdk-install.log" >&2
    return 1
  fi
  rm -f "$dst/.sdk-install.log"
  # The store is warm on any machine that has built this repo, so start offline;
  # fall back to the registry (or the build store) when it is not.
  if ! (cd "$dst" && pnpm install --offline --ignore-scripts --reporter=silent) >"$work/deps.log" 2>&1; then
    echo "  staged offline install failed, retrying against the registry"
    if ! (cd "$dst" && pnpm install --ignore-scripts --reporter=silent) >>"$work/deps.log" 2>&1; then
      tail -12 "$work/deps.log" | sed 's/^/    /' >&2
      return 1
    fi
  fi
  printf '%s\n' "$dst"
}

json_field() { # first scalar (string or number) value of a key in `smush build --json`
  # output; the CLI writes data.bytes before the nested size.bytes, so the first
  # hit is the bundle size. The pattern is built with printf to keep the quoting
  # of the JSON double quotes out of the shell parser.
  local pat
  pat=$(printf '"%s":("[^"]*"|[0-9]+)' "$2")
  grep -oE "$pat" "$1" | head -1 | sed -E 's/^"[^"]*"://; s/^"//; s/"$//'
}

# esbuild options, verbatim from docs/ARCHITECTURE.md §8.
# Matches internal/build/bundle.go (AbsWorkingDir = project, IIFE, neutral,
# ES2020, main-fields, conditions, JSX automatic/react, no legal comments,
# UTF-8, NODE_ENV=production). The Go builder feeds the wrapper through stdin
# with ResolveDir = project dir; this script writes it inside the project
# instead, which is equivalent for resolution and also lets one React copy be
# pinned for react entries (see the alias below).
ESBUILD_OPTS=(--bundle --format=iife --platform=neutral --target=es2020
  --main-fields=module,main --conditions=smush,import,default
  --jsx=automatic --jsx-import-source=react
  --legal-comments=none --charset=utf8
  "--define:process.env.NODE_ENV=\"production\"")

ESBUILD="$(esbuild_bin || true)"
if [ -n "${SMUSH_BIN:-}" ] && [ "${SMUSH_GATE:-auto}" != "esbuild" ]; then
  # A bad explicit override is an error, not a silent downgrade to esbuild.
  if [ ! -x "$SMUSH_BIN" ] || ! "$SMUSH_BIN" build --help >/dev/null 2>&1; then
    echo "check-examples: SMUSH_BIN=$SMUSH_BIN is not executable or has no 'build' command" >&2
    exit 1
  fi
fi
SMUSH="$(pick_smush || true)"
if [ -n "$SMUSH" ]; then
  # One kit for every example: `sdk pack` builds the @smush/* packages and
  # publishes them into a directory of tarballs (source checkout only).
  if ! "$SMUSH" sdk pack --output "$work/kit" >"$work/pack.log" 2>&1; then
    echo "check-examples: 'smush sdk pack' FAILED; bundle gate falls back to esbuild" >&2
    tail -12 "$work/pack.log" | sed 's/^/    /' >&2
    SMUSH=''
  fi
fi
if [ -n "$SMUSH" ]; then
  echo "check-examples: bundle gate = $("$SMUSH" version 2>/dev/null || echo '?') built from this checkout"
  echo "check-examples:   $SMUSH build --project <staged copy> --target watchos --json (SDK kit layout, B-02)"
elif [ -n "$ESBUILD" ]; then
  echo "check-examples: bundle gate = $ESBUILD ($("$ESBUILD" --version)) with §8 options (no CLI gate)"
else
  echo "check-examples: WARNING: no bundle gate available (no smush build, no esbuild)" >&2
fi

fail=0
report=()

for name in "${names[@]}"; do
  dir="examples/$name"
  if [ ! -d "$dir" ]; then
    echo "check-examples: no such example: $dir" >&2
    fail=1
    continue
  fi
  echo "===== $name"
  if ! pnpm --filter "@smush-examples/$name" typecheck; then fail=1; continue; fi
  if ! pnpm --filter "@smush-examples/$name" test; then fail=1; continue; fi

  kind="$(manifest_field "$name" entry_kind)"
  entry="$(manifest_field "$name" entry)"
  bentry="$(awk '/^\[backend\]/{f=1;next} f&&/^entry/{gsub(/^entry = "|"$/,"");print;exit}' "$dir/smush.toml")"
  has_backend=0
  if grep -q 'kind = "wasm-js"' "$dir/smush.toml"; then has_backend=1; fi
  bytes='-'
  backend_bytes='-'
  builtins='not checked'
  gate=''

  # --- CLI gate: build the current tree's CLI against a staged standalone copy.
  if [ -n "$SMUSH" ]; then
    if staged="$(stage_project "$name")"; then
      gate='smush build'
      if "$SMUSH" build --project "$staged" --target watchos --json >"$work/$name.build.json" 2>&1; then
        bytes="$(json_field "$work/$name.build.json" bytes || true)"
        [ -n "$bytes" ] || bytes='?'
        bundle="$(json_field "$work/$name.build.json" bundlePath || true)"
        if [ -n "$bundle" ] && [ -f "$bundle" ]; then
          # pipefail makes a no-match grep fail, so the scan is wrapped.
          builtins="$( { grep -Eo 'node:[A-Za-z_]+' "$bundle" || true; } | sort -u | tr '\n' ' ')"
          builtins="${builtins% }"
          [ -n "$builtins" ] || builtins='none'
        fi
        if [ "$has_backend" = 1 ] && [ -n "$bentry" ]; then
          # The CLI builds the UI bundle only, so the declared backend handler is
          # bundled with the §8 options inside the staged project (same layout the
          # UI bundle just resolved through).
          if [ -z "$ESBUILD" ]; then
            echo '  WARNING: no esbuild; backend handler not bundled' >&2
          elif "$ESBUILD" "$staged/$bentry" "${ESBUILD_OPTS[@]}" --outfile="$work/$name.backend.js" \
            >"$work/$name.esbuild.log" 2>&1; then
            backend_bytes="$(wc -c <"$work/$name.backend.js" | tr -d ' ')"
          else
            echo '  backend bundle FAILED:'
            sed 's/^/    /' "$work/$name.esbuild.log" | head -12
            backend_bytes='FAILED'
            fail=1
          fi
        fi
      else
        echo '  smush build FAILED:'
        sed 's/^/    /' "$work/$name.build.json" | head -12
        bytes='FAILED'
        fail=1
      fi
    else
      echo '  WARNING: could not stage the example into the SDK kit layout;' >&2
      echo '           falling back to the esbuild gate for this example' >&2
    fi
  fi

  # --- esbuild fallback: the checkout itself, §8 options, no Go policy checks.
  if [ -z "$gate" ] && [ -n "$ESBUILD" ]; then
    gate='esbuild'
    wrapper="$dir/.check-entry.$$.ts"
    alias_opts=()
    if [ "$kind" = "react" ]; then
      # One React copy (SPEC SDK-01): the synthetic entry lives in the example
      # dir, where bare "react" / "react/jsx-runtime" would otherwise resolve to
      # the repo root install. Pin both to the example's own dependency tree.
      react_dir="$(cd "$dir" && node -e 'process.stdout.write(require("path").dirname(require.resolve("react")))' || true)"
      if [ -n "$react_dir" ]; then
        alias_opts=(--alias:react="$react_dir" --alias:react/jsx-runtime="$react_dir/jsx-runtime.js"
          --alias:react/jsx-dev-runtime="$react_dir/jsx-dev-runtime.js")
      else
        echo '  WARNING: could not resolve react for this example; bundling without the alias' >&2
      fi
    fi
    # Synthetic entry, exactly as docs/ARCHITECTURE.md §8 describes it. It must sit
    # inside the project so the entry path and the project's node_modules resolve.
    printf 'import * as m from "./%s";\nglobalThis.__smushApp = { kind: "%s", default: m.default };\n' "$entry" "$kind" >"$wrapper"
    if "$ESBUILD" "$root/$wrapper" "${ESBUILD_OPTS[@]}" ${alias_opts[@]+"${alias_opts[@]}"} --outfile="$work/$name.js" \
      --metafile="$work/$name.meta.json" >"$work/$name.esbuild.log" 2>&1; then
      bytes="$(wc -c <"$work/$name.js" | tr -d ' ')"
      builtins="$( { grep -Eo 'node:[A-Za-z_]+' "$work/$name.js" || true; } | sort -u | tr '\n' ' ')"
      builtins="${builtins% }"
      [ -n "$builtins" ] || builtins='none'
    else
      echo '  esbuild FAILED:'
      sed 's/^/    /' "$work/$name.esbuild.log" | head -12
      bytes='FAILED'
      fail=1
    fi
    rm -f "$wrapper"
    wrapper=''

    # Backend bundle, when the manifest declares a wasm-js handler.
    if [ "$has_backend" = 1 ] && [ -n "$bentry" ]; then
      if "$ESBUILD" "$root/$dir/$bentry" "${ESBUILD_OPTS[@]}" ${alias_opts[@]+"${alias_opts[@]}"} --outfile="$work/$name.backend.js" \
        >>"$work/$name.esbuild.log" 2>&1; then
        backend_bytes="$(wc -c <"$work/$name.backend.js" | tr -d ' ')"
      else
        echo '  backend bundle FAILED:'
        sed 's/^/    /' "$work/$name.esbuild.log" | tail -12
        backend_bytes='FAILED'
        fail=1
      fi
    fi
  fi

  report+=("$(printf '%-14s %-6s %10s %10s %s %s' "$name" "$kind" "$bytes" "$backend_bytes" "$builtins" "$gate")")
done

if [ ${#report[@]} -gt 0 ]; then
  echo
  echo 'bundle gate summary (UI and backend bundle bytes)'
  printf '%-14s %-6s %10s %10s %-12s %s\n' example kind ui-bytes backend node-builtin-imports gate
  for row in "${report[@]}"; do printf '%s\n' "$row"; done
fi

exit $fail
