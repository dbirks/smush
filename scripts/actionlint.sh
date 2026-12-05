#!/usr/bin/env bash
# Run the SHA-256-pinned actionlint over the GitHub Actions workflows, so the
# "actionlint clean" claim in reviews is enforced rather than asserted
# (docs/research/toolchain-pins-2026-12-04.md actionlint row,
#  docs/research/actions-audit-2026-12.md recommendation 2).
#
# Trust model: the exact release tarball is downloaded over HTTPS and its sha256 must
# equal the hash pinned below, which was read from the release's own
# actionlint_1.7.12_checksums.txt asset. That tarball pin is the only trust anchor. Any
# other hash, OS or architecture is refused. The extracted binary is additionally hashed
# at install time ($DEST/.bin-sha256) and re-hashed on every run, including a cache hit,
# so a replaced or truncated cached binary is reinstalled from the pinned tarball instead
# of being executed (RR33-002).
#
# The embedded `run:` scripts are additionally analysed by shellcheck when that binary is on
# PATH (actionlint invokes it itself); this script never installs it, so CI and local runs
# differ only by whether the runner happens to have it. The tool's name is never written at
# the start of a comment line below, which shellcheck would read as a directive.
#
# Usage: bash scripts/actionlint.sh
# Env:   SMUSH_TOOLS_DIR  cache root for the pinned binary (default $HOME/.cache/smush-tools)
# Exit:  actionlint's exit code (0 = clean, 1 = findings or refused environment)
set -euo pipefail

VERSION="1.7.12"
TOOLS_DIR="${SMUSH_TOOLS_DIR:-$HOME/.cache/smush-tools}"
DEST="$TOOLS_DIR/actionlint-$VERSION"
BIN="$DEST/actionlint"
TARBALL_MARKER="$DEST/.sha256"
BINARY_MARKER="$DEST/.bin-sha256"

# sha256 of the release tarballs, copied from
# https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt
# (fetched from the v1.7.12 release assets; nothing else is trusted). Every platform this
# script can run on is pinned, so no architecture silently falls back to "verify is broken".
SHA256_linux_amd64="8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8"
SHA256_linux_arm64="325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6"
SHA256_darwin_amd64="5b44c3bc2255115c9b69e30efc0fecdf498fdb63c5d58e17084fd5f16324c644"
SHA256_darwin_arm64="aba9ced2dee8d27fecca3dc7feb1a7f9a52caefa1eb46f3271ea66b6e0e6953f"

# Narrow, behaviour-preserving suppressions. Every entry needs a comment saying exactly
# which message it hides; never add a catch-all.
IGNORES=()

die() {
  printf 'actionlint %s: %s\n' "$VERSION" "$1" >&2
  exit 1
}

# Lower-case an ASCII string without `tr`: the unsupported-platform refusal must speak in one named
# message even on a minimal PATH, where a missing external tool would die with a bare 127 (RR34-011).
lower() {
  local text="$1" i=0 u l
  local upper='ABCDEFGHIJKLMNOPQRSTUVWXYZ'
  local lower='abcdefghijklmnopqrstuvwxyz'
  while [ "$i" -lt 26 ]; do
    u="${upper:i:1}"
    l="${lower:i:1}"
    text="${text//$u/$l}"
    i=$((i + 1))
  done
  printf '%s' "$text"
}

# Drop the cached install so the next run reinstalls from the pinned tarball (RR34-010). Guarded: only
# the exact pinned install directory under $TOOLS_DIR is ever removed.
invalidate_cache() {
  case "$DEST" in
    "$TOOLS_DIR"/actionlint-*) rm -rf -- "$DEST" ;;
    *) printf 'actionlint %s: refusing to remove unexpected cache directory %s\n' "$VERSION" "$DEST" >&2 ;;
  esac
}

# Prerequisites are checked by name (RR33-011, RR34-011) so a missing tool says so instead of
# aborting with a bare 127 — and the list covers every tool this script reaches for before it lints,
# not just the download commands. `dirname` and `tr` are gone: parameter expansion instead.
for tool in curl tar uname mktemp mkdir cp chmod mv rm; do
  command -v "$tool" >/dev/null 2>&1 \
    || die "required tool '$tool' not found on PATH; install it, or skip this gate locally with ONLY_STEPS set to the verify steps without actionlint"
done
[ -n "$TOOLS_DIR" ] || die "SMUSH_TOOLS_DIR must not be empty"
case "$TOOLS_DIR" in
  /) die "SMUSH_TOOLS_DIR must not be / (it would put the pinned install at the filesystem root)" ;;
esac
HASH_TOOL=""
if command -v sha256sum >/dev/null 2>&1; then
  HASH_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  HASH_TOOL="shasum"
else
  die "neither sha256sum nor shasum found on PATH; cannot verify the pinned download"
fi

os="$(uname -s)"
arch="$(uname -m)"
case "$os/$arch" in
Linux/x86_64 | Linux/amd64)
  goos=linux
  goarch=amd64
  want="$SHA256_linux_amd64"
  ;;
Linux/aarch64 | Linux/arm64)
  goos=linux
  goarch=arm64
  want="$SHA256_linux_arm64"
  ;;
Darwin/x86_64 | Darwin/amd64)
  goos=darwin
  goarch=amd64
  want="$SHA256_darwin_amd64"
  ;;
Darwin/arm64)
  goos=darwin
  goarch=arm64
  want="$SHA256_darwin_arm64"
  ;;
*)
  hint="$(lower "$os")_$(lower "$arch")"
  hint="${hint//\//}"
  printf 'actionlint %s: unsupported platform %s/%s\n' "$VERSION" "$os" "$arch" >&2
  printf '  pinned: linux/amd64, linux/arm64, darwin/amd64, darwin/arm64\n' >&2
  printf '  remedy: add SHA256_%s (read it from\n' "$hint" >&2
  printf '    https://github.com/rhysd/actionlint/releases/download/v%s/actionlint_%s_checksums.txt)\n' "$VERSION" "$VERSION" >&2
  printf '    in the case block of scripts/actionlint.sh, keeping the fail-closed rule for\n' >&2
  printf '    anything unpinned; to skip this gate locally run\n' >&2
  printf '    ONLY_STEPS=<comma-separated steps without actionlint> bash scripts/verify.sh\n' >&2
  exit 1
  ;;
esac
asset="actionlint_${VERSION}_${goos}_${goarch}.tar.gz"

# The repository root, resolved without `dirname` (RR34-011); this script lives in scripts/.
script_path="${BASH_SOURCE[0]:-$0}"
case "$script_path" in
  */*) root_dir="${script_path%/*}" ;;
  *) root_dir="." ;;
esac
root="$(cd "$root_dir/.." && pwd)"

sha256_of() { # one file -> bare hex digest
  local line
  if [ "$HASH_TOOL" = "sha256sum" ]; then
    line="$(sha256sum "$1")"
  else
    line="$(shasum -a 256 "$1")"
  fi
  printf '%s\n' "${line%% *}"
}

tmp=""
cleanup() {
  [ -z "$tmp" ] || rm -rf "$tmp"
}
trap cleanup EXIT

# Download the pinned tarball, verify its hash before anything is executed, extract only
# the `actionlint` member, and publish the binary with an atomic rename (a concurrent cold
# run then either sees the old or the new inode, never a half-written file — no ETXTBSY).
install_pinned() {
  tmp="$(mktemp -d)"
  curl -fsSL --retry 3 -o "$tmp/$asset" \
    "https://github.com/rhysd/actionlint/releases/download/v$VERSION/$asset" \
    || die "download of $asset failed"
  got="$(sha256_of "$tmp/$asset")"
  if [ "$got" != "$want" ]; then
    printf 'actionlint %s: sha256 mismatch for %s\n' "$VERSION" "$asset" >&2
    printf '  got:  %s\n' "$got" >&2
    printf '  want: %s (pinned from the release checksums.txt)\n' "$want" >&2
    exit 1
  fi
  tar -xzf "$tmp/$asset" -C "$tmp" actionlint || die "could not extract actionlint from $asset"
  mkdir -p "$DEST"
  # Markers are removed first so a crash mid-install can only leave a cache miss, never a
  # valid-looking marker next to a different binary; the old binary stays until the rename.
  rm -f "$BINARY_MARKER" "$TARBALL_MARKER"
  cp "$tmp/actionlint" "$DEST/.actionlint.part.$$"
  chmod 0755 "$DEST/.actionlint.part.$$"
  mv -f "$DEST/.actionlint.part.$$" "$BIN"
  printf '%s\n' "$(sha256_of "$BIN")" >"$BINARY_MARKER"
  printf '%s\n' "$want" >"$TARBALL_MARKER"
}

# A cache hit is valid only when the tarball pin matches, the binary digest marker matches
# the installed file and that file hashes to it (RR33-002). Anything else reinstalls from
# the pinned tarball. Residual, documented on purpose: `.bin-sha256` is self-attesting, so
# an attacker who can already write anywhere under $DEST can also make marker and file
# agree; that is the same trust domain as the cached binary itself, and every install path
# re-verifies the tarball against the pinned hash. To close it further, pin the four
# binary digests here (or drop the cache and re-download+verify like the gitleaks step in
# .github/workflows/security.yml).
cache_is_trusted() {
  local tarball_hash binary_hash
  [ -f "$BIN" ] && [ -x "$BIN" ] || return 1
  tarball_hash=""
  binary_hash=""
  if [ -f "$TARBALL_MARKER" ]; then tarball_hash="$(<"$TARBALL_MARKER")"; fi
  if [ -f "$BINARY_MARKER" ]; then binary_hash="$(<"$BINARY_MARKER")"; fi
  [ "$tarball_hash" = "$want" ] || return 1
  [ "${#binary_hash}" = 64 ] || return 1
  [ "$binary_hash" = "$(sha256_of "$BIN")" ]
}

if ! cache_is_trusted; then
  install_pinned
  cache_is_trusted || die "cache at $DEST is still untrusted after reinstall"
fi

# Exact match on the first version line (a substring test accepted 1.7.120 and forged
# banners) — actionlint prints the bare version as its first line. No `head`/`cut`/`cat` on this path
# either (RR34-011): the first line comes from parameter expansion.
version_out="$("$BIN" --version 2>/dev/null || true)"
version_line="${version_out%%$'\n'*}"
if [ "$version_line" != "$VERSION" ]; then
  # The comparison is on stdout only (a stub that answers solely on stderr must not pass the gate); the
  # refusal prints whatever the binary did say.
  stderr_line="$("$BIN" --version 2>&1 1>/dev/null || true)"
  stderr_line="${stderr_line%%$'\n'*}"
  printf 'actionlint at %s is not v%s: %s\n' "$BIN" "$VERSION" "${version_line:-$stderr_line}" >&2
  # The hash gate self-heals by reinstalling; a wrong version banner means the cached install cannot be
  # trusted, and leaving it in place made every later `make verify` fail identically until a human
  # deleted it (RR34-010). Invalidate it now, then fail.
  invalidate_cache
  printf 'actionlint %s: invalidated the cached install at %s; the next run reinstalls from the pinned tarball\n' "$VERSION" "$DEST" >&2
  exit 1
fi

cd "$root"
# No file arguments: actionlint discovers .github/workflows/*.yml plus the composite actions
# under .github/actions/*/action.yml itself. Passing those paths explicitly is wrong for
# v1.7.12 — every argument is then parsed as a *workflow*, so a valid composite action
# produces false "jobs/on section is missing" syntax-check findings (verified locally).

args=(-color)
# ${ARR[@]+...} guard: bash 3.2 (macOS /bin/bash) treats an empty array as unset under set -u.
for re in ${IGNORES[@]+"${IGNORES[@]}"}; do
  args+=(-ignore "$re")
done
"$BIN" "${args[@]}"
