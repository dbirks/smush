#!/usr/bin/env bash
# Sync the generated embedded trees (EX-01, CLI-02):
#   examples/<name>/  -> internal/scaffold/templates/<name>/
#   skills/<name>/    -> internal/skills/embedded/<name>/
# Excluded everywhere: node_modules, dist, .smush* (build/dev leftovers).
#
# Usage:
#   scripts/sync-templates.sh            # copy source -> generated
#   scripts/sync-templates.sh --check    # exit 1 on drift (CI / go test)
# Go cannot embed files from outside its own package directory, so the copies
# are committed and byte-compared against the sources by Go tests.
#
# Exit codes: 0 in sync, 1 drift, 2 usage error or a scan that could not run to
# completion. --check runs inside `go test ./...`, in parallel with packages
# that build examples/ and, on this host, with `git reset/clean` runs that
# re-populate the very worktree being checked. A listing taken from a tree that
# is being rewritten is not evidence of drift, so this script (a) never lets a
# failed scan masquerade as drift, and (b) confirms drift with a second,
# independent pass before reporting it.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
mode="sync"
case "${1:-}" in
  "") ;;
  --check) mode=check ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
drift=0

# die <message>: the scan itself failed. Exit 2, never 1, so a run that could
# not read the trees cannot be mistaken for real drift by `make verify`.
die() {
  echo "sync-templates: $*" >&2
  exit 2
}

is_excluded() {
  case "$1" in
    node_modules | dist | .smush*) return 0 ;;
    *) return 1 ;;
  esac
}

# files_of <dir>: relative file paths of the tree, sorted, noise components out
#
# Three hard rules, all of them about running this check while other things own
# the same worktree (the flake: one committed file, examples/counter/AGENTS.md,
# reported once as "drift: ... (extra generated file)" and never reproduced):
#
# 1. The noise directories are pruned by find itself, so the walk never opens
#    anything below node_modules/dist/.smush*. That is where the churn is (pnpm
#    and vitest runs of other packages, `git clean -fdx`), the entries are thrown
#    away afterwards anyway, and every file find touches there is a chance to
#    fail mid-walk. Measured on examples/counter: 14 entries walked, 11 kept.
# 2. A failing find is fatal here, not noise. The previous form was
#       find ... 2>/dev/null || true
#    which hid every failure and left a *partial* listing behind, and a partial
#    source listing reads as a stale generated file. stderr and the exit status
#    are captured instead: an unreadable or vanishing directory, a full disk or a
#    killed find is now exit 2 with the find message, never a drift verdict.
# 3. Even a clean, complete listing of a tree that is being rewritten is not
#    proof of drift: a concurrent `git reset --hard` / `git clean -fdx` of the
#    same checkout (e.g. a verification worktree being re-synced while tests run)
#    unlinks tracked files for a moment, which reproduces the observed signature
#    precisely - one absent source entry, no other drift. Hence the confirmation
#    pass at the bottom of this script.
files_of() {
  local dir="$1"
  [ -d "$dir" ] || return 0
  local raw kept err rc rel part skip oldIFS
  raw="$(mktemp "$tmp/raw.XXXX")" || die "mktemp under $tmp failed"
  kept="$(mktemp "$tmp/kept.XXXX")" || die "mktemp under $tmp failed"
  err="$(mktemp "$tmp/err.XXXX")" || die "mktemp under $tmp failed"
  rc=0
  ( cd "$dir" && find . -mindepth 1 \
      \( -name node_modules -o -name dist -o -name '.smush*' \) -prune \
      -o -type f -print ) >"$raw" 2>"$err" || rc=$?
  if [ "$rc" -ne 0 ]; then
    die "listing $dir failed: find exit $rc: $(head -n1 "$err" 2>/dev/null || true)"
  fi
  : >"$kept"
  while IFS= read -r rel; do
    rel="${rel#./}" # find prefixes every path with ./; strip it without a second process
    [ -n "$rel" ] || continue
    skip=0
    oldIFS=$IFS; IFS='/'
    for part in $rel; do
      if is_excluded "$part"; then skip=1; break; fi
    done
    IFS=$oldIFS
    if [ "$skip" -eq 0 ]; then printf '%s\n' "$rel" >>"$kept"; fi
  done <"$raw"
  LC_ALL=C sort "$kept"
}

dirs_of() {
  local dir="$1"
  [ -d "$dir" ] || return 0
  local raw err rc
  raw="$(mktemp "$tmp/dirs.XXXX")" || die "mktemp under $tmp failed"
  err="$(mktemp "$tmp/err.XXXX")" || die "mktemp under $tmp failed"
  rc=0
  ( cd "$dir" && find . -mindepth 1 -maxdepth 1 -type d -print ) >"$raw" 2>"$err" || rc=$?
  if [ "$rc" -ne 0 ]; then
    die "listing directories of $dir failed: find exit $rc: $(head -n1 "$err" 2>/dev/null || true)"
  fi
  sed 's|^\./||' "$raw" | LC_ALL=C sort
}

# in_listing <name> <newline-listing>: literal, whole-line membership test.
#
# Deliberately a builtin pattern match, for two reasons.
#
# 1. The previous form was `printf '%s\n' "$sl" | grep -qxF "$rel" && continue`.
#    Under `set -o pipefail` that pipeline can report failure while grep
#    succeeded: `grep -q` exits as soon as it matches, and a writer that still
#    has bytes to send is then killed by SIGPIPE (141), the `&& continue` does not
#    run, and a file present on both sides is called an extra generated file. Measured here: a
#    3000-line listing with the match on line 1 gives exit 141 and no `continue`.
#    Today's ~15-file listings are far below the 64 KiB pipe buffer, so their single
#    write always lands (grep cannot have exited before it read the match, which is
#    what the write delivers) - so this was NOT the cause of the observed flake, but
#    a listing is exactly the kind of thing that grows.
# 2. A case pattern with the variable quoted matches literally, so `*`, `?` and
#    `[a]` in a file name are not globbed, and it forks nothing.
in_listing() {
  local nl=$'\n' needle="$1" listing="$2"
  case "$nl$listing$nl" in
    *"$nl$needle$nl"*) return 0 ;;
  esac
  return 1
}

# compare_or_copy <src> <dst> <label>
compare_or_copy() {
  local src="$1" dst="$2" label="$3" rel
  local sl dl
  sl="$(files_of "$src")"
  dl="$(files_of "$dst")"
  while IFS= read -r rel; do
    [ -n "$rel" ] || continue
    if [ ! -f "$dst/$rel" ]; then
      if [ "$mode" = check ]; then
        echo "drift: $label/$rel (missing)" >&2; drift=1
      else
        mkdir -p "$dst/$(dirname "$rel")"
        cp -p "$src/$rel" "$dst/$rel"
      fi
    elif ! cmp -s "$src/$rel" "$dst/$rel"; then
      if [ "$mode" = check ]; then
        echo "drift: $label/$rel (differs)" >&2; drift=1
      else
        cp -p "$src/$rel" "$dst/$rel"
      fi
    fi
  done <<<"$sl"
  while IFS= read -r rel; do
    [ -n "$rel" ] || continue
    in_listing "$rel" "$sl" && continue
    if [ "$mode" = check ]; then
      echo "drift: $label/$rel (extra generated file)" >&2; drift=1
    else
      rm -f "$dst/$rel"
    fi
  done <<<"$dl"
}

# sync_tree <srcRoot> <dstRoot> <label> <requireFile> <dstKeepRegex>
# One subdirectory per entry. Only source directories containing <requireFile>
# are entries: examples/ also holds non-template material (examples/oci-demo is
# a backend demo service), and that must not become a `smush init` template.
sync_tree() {
  local src="$1" dst="$2" label="$3" require="$4" keep="${5:-}" name rf
  mkdir -p "$dst"
  local all tops err rc
  all="$(mktemp "$tmp/names.XXXX")" || die "mktemp under $tmp failed"
  err="$(mktemp "$tmp/err.XXXX")" || die "mktemp under $tmp failed"
  # No pipeline: dirs_of dies loudly, and a die() inside `a | b` would be
  # swallowed by the exit status of the last element.
  dirs_of "$src" >"$all" || die "listing $src failed"
  dirs_of "$dst" >>"$all" || die "listing $dst failed"
  sort -u -o "$all" "$all" || die "sorting entry names failed"
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    if [ -d "$src/$name" ] && [ ! -f "$src/$name/$require" ]; then
      echo "skip: $label/$name (no $require: not a $label entry)" >&2
      if [ -d "$dst/$name" ]; then
        if [ "$mode" = check ]; then
          echo "drift: $label/$name (generated entry whose source is not a $label)" >&2; drift=1
        else
          rm -rf "${dst:?}/$name"
        fi
      fi
      continue
    fi
    if [ ! -d "$src/$name" ]; then
      if [ "$mode" = check ]; then
        echo "drift: $label/$name (generated entry with no source)" >&2; drift=1
      else
        rm -rf "${dst:?}/$name"
      fi
      continue
    fi
    if [ ! -d "$dst/$name" ] && [ "$mode" = check ]; then
      echo "drift: $label/$name (source entry not copied)" >&2; drift=1
      continue
    fi
    compare_or_copy "$src/$name" "$dst/$name" "$label/$name"
  done <"$all"
  # Generated files sitting directly in the destination root (only README.md is
  # allowed there). Listed into a file and read back so names with spaces stay
  # whole words, and matched with =~ so no pipeline is involved.
  tops="$(mktemp "$tmp/tops.XXXX")" || die "mktemp under $tmp failed"
  rc=0
  ( cd "$dst" && find . -mindepth 1 -maxdepth 1 -type f -print ) >"$tops" 2>"$err" || rc=$?
  if [ "$rc" -ne 0 ]; then
    die "listing $dst failed: find exit $rc: $(head -n1 "$err" 2>/dev/null || true)"
  fi
  while IFS= read -r rf; do
    rf="${rf#./}"
    [ -n "$rf" ] || continue
    if [ -n "$keep" ] && [[ $rf =~ $keep ]]; then
      continue
    fi
    echo "drift: $label/$rf (generated file with no source)" >&2; drift=1
  done <"$tops"
}

check_once() {
  sync_tree "$root/examples" "$root/internal/scaffold/templates" templates smush.toml '^README\.md$'
  sync_tree "$root/skills" "$root/internal/skills/embedded" skills SKILL.md ''
}

if [ "$mode" != check ]; then
  check_once
  # In sync mode every drift branch except a stray file directly under the
  # destination root repairs itself, so a non-zero drift there means something
  # this script will not delete. Say so instead of exiting 0 next to a drift
  # line (the previous behaviour: the caller only saw the failure later, in
  # --check).
  if [ "$drift" -ne 0 ]; then
    echo "sync-templates: copied, but drift remains (a file directly under a destination root is never deleted)" >&2
    exit 1
  fi
  echo "synced examples/ and skills/ into internal/scaffold/templates and internal/skills/embedded"
  exit 0
fi

# Confirmation pass. The first pass can see a half-rewritten tree: a concurrent
# `git reset --hard` / `git clean -fdx` of this worktree unlinks tracked files
# for a moment, and an install replaces node_modules trees underneath us. Real
# drift is a property of the committed content, so it reproduces; a transient
# read does not. Retry count/delay are env-overridable for tests.
attempts="${SMUSH_SYNC_CHECK_ATTEMPTS:-2}"
retry_delay="${SMUSH_SYNC_CHECK_RETRY_DELAY:-2}"
case $attempts in ''|*[!0-9]*) die "SMUSH_SYNC_CHECK_ATTEMPTS must be a whole number, got '$attempts'" ;; esac
case $retry_delay in ''|*[!0-9.]*) die "SMUSH_SYNC_CHECK_RETRY_DELAY must be a number of seconds, got '$retry_delay'" ;; esac
[ "$attempts" -ge 1 ] || die "SMUSH_SYNC_CHECK_ATTEMPTS must be at least 1"
attempt=1
while :; do
  drift=0
  check_once
  [ "$drift" -eq 0 ] && break
  [ "$attempt" -ge "$attempts" ] && break
  echo "sync-templates: drift reported (attempt $attempt/$attempts), re-checking in ${retry_delay}s" >&2
  attempt=$((attempt + 1))
  sleep "$retry_delay"
done

if [ "$drift" -ne 0 ]; then
  echo "run scripts/sync-templates.sh" >&2
  exit 1
fi
echo "templates and skills are in sync"
