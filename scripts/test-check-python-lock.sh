#!/usr/bin/env bash
# Regression test for scripts/check-python-lock.sh (P-16 / PKG-05).
#
# Every case runs in a throwaway repo created with `git init` under mktemp -d and
# is committed with a synthetic test identity, so this script never touches the
# real repository's git state. The fixture files are empty stubs; no real
# project, secret or personal data appears anywhere.
#
# Usage: bash scripts/test-check-python-lock.sh
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
check="$here/check-python-lock.sh"
[ -f "$check" ] || {
  echo "test-check-python-lock: missing $check" >&2
  exit 1
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

rc=0
ok() { echo "test-check-python-lock: ok: $*"; }
fail() {
  echo "test-check-python-lock: FAIL: $*" >&2
  rc=1
}

new_repo() { # new_repo <name> -> echoes the repo dir
  local d="$tmp/$1"
  git -c init.defaultBranch=main init -q "$d" >/dev/null 2>&1
  printf '%s' "$d"
}

commit_all() { # commit_all <repo dir>
  (cd "$1" && git add -A && git -c user.email=test@example.invalid -c user.name=test \
    commit -q -m "python-lock fixture") || fail "could not commit in $1"
}

run_check() { # run_check <repo dir> -> sets got / out
  out="$("$check" "$1" 2>&1)"
  got="$?"
}

expect_rc() { # expect_rc <name> <expected> <actual>
  if [ "$2" = "$3" ]; then
    ok "$1 (exit $3)"
  else
    fail "$1: expected exit $2, got $3; output: $out"
  fi
}

expect_zero() { # expect_zero <name> <repo dir>
  run_check "$2"
  expect_rc "$1" 0 "$got"
}

expect_nonzero() { # expect_nonzero <name> <repo dir> <substring>
  run_check "$2"
  if [ "$got" = "0" ]; then
    fail "$1: expected non-zero exit, got 0; output: $out"
    return
  fi
  if [ -n "$3" ] && ! printf '%s' "$out" | grep -qF -- "$3"; then
    fail "$1: expected message to mention '$3', got: $out"
    return
  fi
  ok "$1 (exit $got, reported as expected)"
}

touch_file() { # touch_file <repo dir> <path> [content]
  mkdir -p "$1/$(dirname "$2")"
  printf '%s\n' "${3:-# synthetic python-lock test fixture, not a real project}" >"$1/$2"
}

# ---- case 1: no Python project at all -> 0 with the "none" message ------------
d="$(new_repo none)"
touch_file "$d" README.md 'no python here'
touch_file "$d" node_modules/pkg/pyproject.toml 'vendored, must be ignored'
touch_file "$d" pkg/node_modules/deep/requirements.txt 'vendored, must be ignored'
commit_all "$d"
expect_zero "clean repo without pyproject" "$d"
run_check "$d"
case "$out" in
*"python lock: no Python projects") ok "clean repo prints 'no Python projects'" ;;
*) fail "clean repo output missing 'no Python projects': $out" ;;
esac

# ---- case 2: pyproject.toml + committed uv.lock -> 0 --------------------------
d="$(new_repo locked)"
touch_file "$d" pyproject.toml '[project]
name = "synthetic-utility"
'
touch_file "$d" uv.lock 'version = 1'
touch_file "$d" tools/oci/pyproject.toml '[project]
name = "synthetic-oci-example"
'
touch_file "$d" tools/oci/uv.lock 'version = 1'
touch_file "$d" tools/oci/requirements.txt 'sibling of a fully locked uv project'
commit_all "$d"
expect_zero "pyproject with committed uv.lock" "$d"

# ---- case 3: pyproject.toml without uv.lock -> non-zero ----------------------
d="$(new_repo nolock)"
touch_file "$d" tools/util/pyproject.toml '[project]
name = "synthetic-unlocked"
'
commit_all "$d"
expect_nonzero "pyproject without uv.lock" "$d" "missing committed uv.lock"

# ---- case 3b: uv.lock present but never committed -> non-zero ----------------
d="$(new_repo untracked)"
touch_file "$d" pyproject.toml '[project]
name = "synthetic-untracked-lock"
'
(cd "$d" && git add pyproject.toml && git -c user.email=test@example.invalid -c user.name=test \
  commit -q -m "python-lock fixture")
touch_file "$d" uv.lock 'present on disk, never committed'
expect_nonzero "untracked uv.lock" "$d" "not committed"

# ---- case 4: requirements.txt alone -> non-zero ------------------------------
d="$(new_repo piponly)"
touch_file "$d" tools/legacy/requirements.txt 'requests==1.2.3'
commit_all "$d"
expect_nonzero "requirements.txt without pyproject+uv.lock" "$d" ""

# The other pip name idiom must be caught by the exact pathspec too.
d="$(new_repo piponly-suffixed)"
touch_file "$d" tools/legacy/dev-requirements.txt 'requests==1.2.3'
commit_all "$d"
expect_nonzero "dev-requirements.txt without pyproject+uv.lock" "$d" ""

d="$(new_repo poetryonly)"
touch_file "$d" poetry.lock 'virtual = 1'
commit_all "$d"
expect_nonzero "poetry.lock without pyproject+uv.lock" "$d" ""

d="$(new_repo pipfileonly)"
touch_file "$d" Pipfile 'source = "pypi"'
commit_all "$d"
expect_nonzero "Pipfile without pyproject+uv.lock" "$d" ""

# ---- case 6: similarly named decoys are not Python project metadata ---------
# RR8-005: the pathspecs are exact file names anchored at a path-segment
# boundary. A loose '*pyproject.toml' would have matched these and demanded a
# uv.lock next to a file that is not a pyproject at all.
d="$(new_repo decoys)"
touch_file "$d" foo-pyproject.toml 'not a pyproject: RR8-005 decoy'
touch_file "$d" notepyproject.toml 'not a pyproject: RR8-005 decoy'
touch_file "$d" pyproject.toml.bak 'backup of a pyproject, not a pyproject'
touch_file "$d" docs/xxpyproject.toml 'nested decoy'
touch_file "$d" docs/pyproject.toml.md 'docs about pyproject'
touch_file "$d" docs/requirements.txt.example 'pip lockfile template, not a requirements file'
touch_file "$d" docs/Pipfile.sample 'Pipfile template, not a Pipfile'
commit_all "$d"
expect_zero "similarly named decoys are ignored" "$d"
run_check "$d"
case "$out" in
*"python lock: no Python projects") ok "decoy repo prints 'no Python projects' (no false positives)" ;;
*) fail "decoy repo output missing 'no Python projects': $out" ;;
esac

# Decoys must not hide a real project sitting next to them.
d="$(new_repo decoys-plus-real)"
touch_file "$d" foo-pyproject.toml 'decoy next to a real project'
touch_file "$d" tools/x/pyproject.toml '[project]
name = "synthetic-unlocked-next-to-decoys"
'
commit_all "$d"
expect_nonzero "decoys do not mask the real pyproject without a lock" "$d" "missing committed uv.lock"

# ---- case 5: bad argument -> usage error (exit 2) -----------------------------
run_check "$tmp/does-not-exist"
expect_rc "missing repo dir argument" 2 "$got"

if [ "$rc" = "0" ]; then
  echo "test-check-python-lock: ok (6 fixture families: none / locked / unlocked / legacy-only / decoy names / bad arg)"
fi
exit "$rc"
