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
#   Preferred: `smush build --project examples/<name> --json`. As of this
#   writing the CLI has no `build` command (internal/cli registers admin, debug,
#   doctor, init, login, logs, preview, runtime, sdk, serve, skills, ui,
#   version), so the script falls back to esbuild 0.28.2 driven with the exact
#   options from docs/ARCHITECTURE.md §8 — IIFE, platform neutral, target
#   ES2020, main-fields module,main, conditions smush,import, JSX automatic with
#   the react import source, no legal comments, UTF-8 — plus the synthetic entry
#   wrapper the Go builder generates. The fallback proves the apps bundle and
#   contain no Node builtins; it does not enforce the Go size/dependency policy.
#
# @smush/* RESOLUTION AND THE CONTAINMENT POLICY (read before "fixing" this)
#   internal/build rejects bundle inputs whose realpath leaves the project
#   directory (internal/build/containment.go, inputEscapeCheck →
#   "import escapes project: <path>; the resolved file is outside the project
#   directory (B-02)"). In this monorepo, examples/<name>/node_modules/@smush/*
#   are pnpm links into ../../packages, so their realpath is outside the example
#   directory: a Go bundle of a bare workspace checkout is expected to fail that
#   check. The supported layout is a per-project SDK kit, which the policy
#   allows as a second authorized root (vendor/smush-sdk):
#     smush sdk pack --output ./sdk-kit
#     smush sdk install --project examples/<name>
#   This script deliberately does not weaken the policy.
#
# Usage: scripts/check-examples.sh [example ...]     (default: all examples)
# Env:   SMUSH_BIN=path/to/smush   use the CLI bundle gate instead of esbuild
#        KEEP_WORK=1               keep the scratch directory with the bundles
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

all=(hello counter counter-react idea-inbox research homelab launcher backend-demo)
names=("$@")
if [ ${#names[@]} -eq 0 ]; then names=("${all[@]}"); fi

work="$(mktemp -d)"
if [ -n "${KEEP_WORK:-}" ]; then
  trap - EXIT
  echo "check-examples: keeping $work"
else
  trap 'rm -rf "$work"' EXIT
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

smush_bin() {
  local candidate
  for candidate in "${SMUSH_BIN:-}" "$(command -v smush 2>/dev/null || true)" "$root/bin/smush"; do
    if [ -n "$candidate" ] && [ -x "$candidate" ] && "$candidate" build --help >/dev/null 2>&1; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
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
SMUSH="$(smush_bin || true)"
if [ -n "$SMUSH" ]; then
  echo "check-examples: bundle gate = $SMUSH build --project <dir> --json"
elif [ -n "$ESBUILD" ]; then
  echo "check-examples: no 'smush build' command found; bundle gate = $ESBUILD ($("$ESBUILD" --version)) with §8 options"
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
  wrapper="$dir/.check-entry.$$.ts"
  trap 'rm -f "$wrapper"' EXIT   # never leave a scratch entry behind on failure
  bytes='-'
  backend_bytes='-'
  builtins='not checked'

  # Synthetic entry, exactly as docs/ARCHITECTURE.md §8 describes it. It must sit
  # inside the project so the entry path and the project's node_modules resolve.
  printf 'import * as m from "./%s";\nglobalThis.__smushApp = { kind: "%s", default: m.default };\n' "$entry" "$kind" >"$wrapper"

  if [ -n "$SMUSH" ]; then
    if "$SMUSH" build --project "$dir" --target watchos --json >"$work/$name.build.json" 2>&1; then
      bytes="$(python3 -c "
import json,sys
d=json.load(open(sys.argv[1]))
print(d.get('bytes') or d.get('result',{}).get('bytes') or d.get('size') or 0)" "$work/$name.build.json" 2>/dev/null || echo '?')"
      builtins='rejected by CLI policy'
    else
      echo '  smush build FAILED:'
      sed 's/^/    /' "$work/$name.build.json" | head -12
      bytes='FAILED'
      fail=1
    fi
  elif [ -n "$ESBUILD" ]; then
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
    if "$ESBUILD" "$root/$wrapper" "${ESBUILD_OPTS[@]}" ${alias_opts[@]+"${alias_opts[@]}"} --outfile="$work/$name.js" \
      --metafile="$work/$name.meta.json" >"$work/$name.esbuild.log" 2>&1; then
      bytes="$(wc -c <"$work/$name.js" | tr -d ' ')"
      # pipefail makes a no-match grep fail, so the scan is wrapped.
      builtins="$( { grep -Eo 'node:[A-Za-z_]+' "$work/$name.js" || true; } | sort -u | tr '\n' ' ')"
      builtins="${builtins% }"
      [ -n "$builtins" ] || builtins='none'
    else
      echo '  esbuild FAILED:'
      sed 's/^/    /' "$work/$name.esbuild.log" | head -12
      bytes='FAILED'
      fail=1
    fi

    # Backend bundle, when the manifest declares a wasm-js handler.
    bentry="$(awk '/^\[backend\]/{f=1;next} f&&/^entry/{gsub(/^entry = "|"$/,"");print;exit}' "$dir/smush.toml")"
    if grep -q 'kind = "wasm-js"' "$dir/smush.toml" && [ -n "$bentry" ]; then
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

  rm -f "$wrapper"
  trap - EXIT
  report+=("$(printf '%-14s %-6s %10s %10s %s' "$name" "$kind" "$bytes" "$backend_bytes" "$builtins")")
done

if [ ${#report[@]} -gt 0 ]; then
  echo
  echo 'bundle gate summary (UI and backend bundle bytes)'
  printf '%-14s %-6s %10s %10s %s\n' example kind ui-bytes backend node-builtin-imports
  for row in "${report[@]}"; do printf '%s\n' "$row"; done
fi

exit $fail
