#!/usr/bin/env bash
# P-16 / PKG-05 guard: Python is optional in this repo, and where it is used it
# must be uv-based with a committed lockfile. This script proves that stays true.
#
# Rules applied to tracked files only (read-only git; nothing is ever written):
#   * every tracked pyproject.toml needs a tracked sibling uv.lock
#   * a tracked requirements*.txt / Pipfile / poetry.lock is only allowed next to
#     a tracked pyproject.toml + uv.lock (pip/pipenv/poetry are not the standard)
#   * anything under node_modules/ is ignored (dependency trees are not projects)
# With no Python project anywhere the script prints
# "python lock: no Python projects" and exits 0.
#
# Usage: scripts/check-python-lock.sh [repo-dir]   (default: this repo root)
set -euo pipefail

repo="${1:-}"
if [ -n "$repo" ]; then
  [ -d "$repo" ] || { echo "python lock: no such directory: $repo" >&2; exit 2; }
  cd "$repo"
else
  cd "$(git rev-parse --show-toplevel)"
fi
git rev-parse --git-dir >/dev/null 2>&1 || {
  echo "python lock: not a git repository: $PWD" >&2
  exit 2
}

# git ls-files with a leading-* glob also matches nested paths, and paths under
# node_modules are dropped here (git pathspecs are matched against the full path).
tracked() { # tracked <pathspec>... -> tracked paths outside node_modules, newline separated
  local spec=("$@")
  local f
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    case "$f" in
    node_modules/* | */node_modules/*) continue ;;
    esac
    printf '%s\n' "$f"
  done < <(git ls-files -- "${spec[@]}")
}

tracked_in_dir() { # tracked_in_dir <path> -> 0 when <path> is tracked
  git ls-files --error-unmatch -- "$1" >/dev/null 2>&1
}

pyprojects="$(tracked '*pyproject.toml')"
legacy="$(tracked '*requirements*.txt' '*Pipfile' '*Pipfile.lock' '*poetry.lock')"

dir_of() { # dir_of <path>
  local d
  d="$(dirname "$1")"
  [ "$d" = "." ] && d="" || d="$d/"
  printf '%s' "$d"
}

fail=0
check() { # check <condition-result> <message>
  if [ "$1" -ne 0 ]; then
    echo "python lock: $2" >&2
    fail=1
  fi
}

while IFS= read -r pj; do
  [ -n "$pj" ] || continue
  d="$(dir_of "$pj")"
  if tracked_in_dir "${d}uv.lock"; then
    continue
  fi
  if [ -f "${d}uv.lock" ]; then
    check 1 "$pj: uv.lock exists but is not committed (PKG-05 requires a committed lockfile)"
  else
    check 1 "$pj: missing committed uv.lock next to it (PKG-05: use uv with pyproject.toml + uv.lock)"
  fi
done <<<"$pyprojects"

while IFS= read -r lf; do
  [ -n "$lf" ] || continue
  d="$(dir_of "$lf")"
  tracked_in_dir "${d}pyproject.toml" || {
    check 1 "$lf: pip/pipenv/poetry metadata without a uv pyproject.toml in the same directory (PKG-05: Python uses uv)"; continue; }
  tracked_in_dir "${d}uv.lock" ||
    check 1 "$lf: pyproject.toml present but no committed uv.lock in the same directory (PKG-05)"
done <<<"$legacy"

if [ "$fail" -ne 0 ]; then
  exit 1
fi

if [ -z "$pyprojects" ]; then
  echo "python lock: no Python projects"
else
  printf 'python lock: %s uv project(s) with committed lockfiles\n' "$(printf '%s\n' "$pyprojects" | grep -c .)"
fi
