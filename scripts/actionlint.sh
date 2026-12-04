#!/usr/bin/env bash
# Run the SHA-256-pinned actionlint over the GitHub Actions workflows, so the
# "actionlint clean" claim in reviews is enforced rather than asserted
# (docs/research/toolchain-pins-2026-12-04.md actionlint row,
#  docs/research/actions-audit-2026-12.md recommendation 2).
#
# Trust model mirrors the pinned gitleaks install in .github/workflows/security.yml:
# the exact release tarball is downloaded over HTTPS and its sha256 must equal the
# hash pinned below, which was read from the release's own
# actionlint_1.7.12_checksums.txt asset. Any other hash, OS or architecture is refused.
#
# The embedded `run:` scripts are additionally analysed by shellcheck when that binary is on
# PATH (actionlint invokes it itself); this script never installs it, so CI and local runs
# differ only by whether the runner happens to have it. The tool's name is never written at
# the start of a comment line below, which shellcheck would read as a directive.
#
# Usage: bash scripts/actionlint.sh
# Env:   SMUSH_TOOLS_DIR  cache root for the pinned binary (default $HOME/.cache/smush-tools)
# Exit:  actionlint's exit code (0 = clean, 1 = findings)
set -euo pipefail

VERSION="1.7.12"
TOOLS_DIR="${SMUSH_TOOLS_DIR:-$HOME/.cache/smush-tools}"
DEST="$TOOLS_DIR/actionlint-$VERSION"
BIN="$DEST/actionlint"

# sha256 of the release tarballs, copied from
# https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt
# (fetched from the v1.7.12 release assets on 2026-12-04; nothing else is trusted).
SHA256_linux_amd64="8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8"
SHA256_darwin_arm64="aba9ced2dee8d27fecca3dc7feb1a7f9a52caefa1eb46f3271ea66b6e0e6953f"

# Narrow, behaviour-preserving suppressions. Every entry needs a comment saying exactly
# which message it hides; never add a catch-all.
IGNORES=()

root="$(cd "$(dirname "$0")/.." && pwd)"

os="$(uname -s)"
arch="$(uname -m)"
case "$os/$arch" in
Linux/x86_64 | Linux/amd64)
  goos=linux
  goarch=amd64
  want="$SHA256_linux_amd64"
  ;;
Darwin/arm64)
  goos=darwin
  goarch=arm64
  want="$SHA256_darwin_arm64"
  ;;
*)
  echo "actionlint $VERSION: unsupported platform $os/$arch (pinned: linux/amd64, darwin/arm64)" >&2
  exit 1
  ;;
esac
asset="actionlint_${VERSION}_${goos}_${goarch}.tar.gz"

sha256_of() { # one file -> bare hex digest
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

if [ ! -x "$BIN" ] || [ "$(cat "$DEST/.sha256" 2>/dev/null || true)" != "$want" ]; then
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --retry 3 -o "$tmp/$asset" \
    "https://github.com/rhysd/actionlint/releases/download/v$VERSION/$asset"
  got="$(sha256_of "$tmp/$asset")"
  if [ "$got" != "$want" ]; then
    echo "actionlint $VERSION: sha256 mismatch for $asset" >&2
    echo "  got:  $got" >&2
    echo "  want: $want (pinned from the release checksums.txt)" >&2
    exit 1
  fi
  tar -xzf "$tmp/$asset" -C "$tmp" actionlint
  mkdir -p "$DEST"
  install -m 0755 "$tmp/actionlint" "$BIN"
  printf '%s\n' "$want" >"$DEST/.sha256"
  trap - EXIT
  rm -rf "$tmp"
fi

if ! "$BIN" --version 2>/dev/null | grep -Fq "$VERSION"; then
  echo "actionlint at $BIN is not v$VERSION: $("$BIN" --version 2>&1 | head -1)" >&2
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
