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

is_excluded() {
  case "$1" in
    node_modules | dist | .smush*) return 0 ;;
    *) return 1 ;;
  esac
}

# files_of <dir>: relative file paths of the tree, sorted, noise components out
files_of() {
  local dir="$1"
  [ -d "$dir" ] || return 0
  local raw kept rel part
  raw="$(mktemp "$tmp/raw.XXXX")"
  kept="$(mktemp "$tmp/kept.XXXX")"
  ( cd "$dir" && find . -mindepth 1 -type f -print | sed 's|^\./||' ) >"$raw" 2>/dev/null || true
  : >"$kept"
  while IFS= read -r rel; do
    local skip=0
    oldIFS=$IFS; IFS='/'
    for part in $rel; do
      if is_excluded "$part"; then skip=1; break; fi
    done
    IFS=$oldIFS
    [ "$skip" -eq 0 ] && printf '%s\n' "$rel" >>"$kept"
  done <"$raw"
  LC_ALL=C sort "$kept"
}

dirs_of() {
  local dir="$1"
  [ -d "$dir" ] || return 0
  ( cd "$dir" && find . -mindepth 1 -maxdepth 1 -type d -print | sed 's|^\./||' ) | LC_ALL=C sort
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
    printf '%s\n' "$sl" | grep -qxF "$rel" && continue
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
  local all
  all="$(mktemp "$tmp/names.XXXX")"
  { dirs_of "$src"; dirs_of "$dst"; } | LC_ALL=C sort -u >"$all"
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
  for rf in $(cd "$dst" && find . -mindepth 1 -maxdepth 1 -type f -print | sed 's|^\./||'); do
    if [ -n "$keep" ] && printf '%s\n' "$rf" | grep -qE "$keep"; then
      continue
    fi
    echo "drift: $label/$rf (generated file with no source)" >&2; drift=1
  done
}

sync_tree "$root/examples" "$root/internal/scaffold/templates" templates smush.toml '^README\.md$'
sync_tree "$root/skills" "$root/internal/skills/embedded" skills SKILL.md ''

if [ "$mode" = check ]; then
  if [ "$drift" -ne 0 ]; then
    echo "run scripts/sync-templates.sh" >&2
    exit 1
  fi
  echo "templates and skills are in sync"
else
  echo "synced examples/ and skills/ into internal/scaffold/templates and internal/skills/embedded"
fi
