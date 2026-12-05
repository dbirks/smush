#!/usr/bin/env bash
# Install the Android SDK packages named by the caller using a *pinned* sdkmanager.
#
# Why: CI pins every SDK artifact it builds against (platforms / build-tools / NDK / CMake,
# WF-07 in docs/research/workflow-perms-2026-12-04.md), but until now it bootstrapped them
# with the runner image's `cmdline-tools/latest` alias, which floats: `latest` serves
# cmdline-tools 24.0 today, the ubuntu-24.04 image README records 12.0, and the
# ubuntu-26.04 image ships 20.0 (docs/research/android-toolchain-2026-12-05.md rows
# "CI OS" and "CI sdkmanager bootstrap", recommendation 9). The tool that installs the pins
# is now pinned too, and its bytes are hash-verified instead of trusted from the image.
#
# Trust model, mirroring scripts/fetch-quickjs.sh and scripts/actionlint.sh: the download must
# match the pinned byte size, the sha1 published by the metadata and the pinned sha256 below.
# Nothing is executed before those checks pass, and the extracted install is published with a
# rename, so a cache hit can only ever mean "bytes we already hashed".
#
# Pins read from Google's SDK repository metadata
# <https://dl.google.com/android/repository/repository2-3.xml>, `<remotePackage
# path="cmdline-tools;24.0">` (channel-0 = stable, no `<preview>`), linux `<archive>`:
#   url      commandlinetools-linux-17093898_latest.zip
#   size     172115615
#   sha1     004febf4fc1c08a429c3a8bb9811ce5b48c69652
# The metadata publishes sha1 + size only, so the sha256 was computed locally from the
# artifact served from that URL (`sha256sum` of the 172115615-byte download whose sha1
# matches the metadata line above). To bump the pin, re-read the metadata, re-download and
# recompute:
#   curl -fsSL -o /tmp/clt.zip "$URL"; sha256sum /tmp/clt.zip; sha1sum /tmp/clt.zip
# Checked 2026-12-05 against the live URL: the download was 172115615 bytes with that exact
# sha1, and the extraction is the install this script publishes.
#
# Usage:
#   scripts/install-android-sdk.sh <sdkmanager package>...   # bootstrap + install, then exit with sdkmanager's status
#   scripts/install-android-sdk.sh                           # bootstrap only, print the sdkmanager path
# Env:
#   ANDROID_HOME (or ANDROID_SDK_ROOT)  existing SDK directory to install into
# Output:
#   $ANDROID_HOME/cmdline-tools/24.0/bin/sdkmanager  (the only sdkmanager this script uses)
# Exit: 0 = packages installed (or bootstrap-only), 1 = refused or install failed
set -euo pipefail

CMDLINE_TOOLS_VERSION="24.0"
CMDLINE_TOOLS_ZIP="commandlinetools-linux-17093898_latest.zip"
CMDLINE_TOOLS_URL="https://dl.google.com/android/repository/${CMDLINE_TOOLS_ZIP}"
CMDLINE_TOOLS_SIZE="172115615"
CMDLINE_TOOLS_SHA1="004febf4fc1c08a429c3a8bb9811ce5b48c69652"
CMDLINE_TOOLS_SHA256="c71a5ad028f8cd0ed744b0876beb0007f93d082a7ba3e215685bb2b6420da9d3"

die() {
  printf 'install-android-sdk: %s\n' "$1" >&2
  exit 1
}

# Pinned archive is the linux host-os package. macOS/Windows archives exist in the same
# metadata (`commandlinetools-mac_{x86_64,arm64}-17093898_latest.zip`,
# `commandlinetools-win-17093898_latest.zip`); extend the case block with their own pins
# rather than falling back to the image's or the developer's `latest`.
case "$(uname -s)/$(uname -m)" in
Linux/*) ;;
*) die "no pinned cmdline-tools;${CMDLINE_TOOLS_VERSION} archive for $(uname -s)/$(uname -m); add its sha256 here instead of using an unpinned sdkmanager" ;;
esac

for tool in curl uname mktemp mkdir mv rm chmod wc grep sed; do
  command -v "$tool" >/dev/null 2>&1 || die "required tool '$tool' not found on PATH"
done
# Two extractors, in preference order. `unzip` restores the archive's unix mode bits and is
# preinstalled on the GitHub ubuntu runner images; python3's zipfile module is the fallback
# used by scripts/fetch-quickjs.sh and is present on macOS and on slim Linux images, but it
# does not preserve modes — hence the explicit chmod of bin/ before publishing.
EXTRACT_TOOL=""
if command -v unzip >/dev/null 2>&1; then
  EXTRACT_TOOL="unzip"
elif command -v python3 >/dev/null 2>&1; then
  EXTRACT_TOOL="python3"
else
  die "neither unzip nor python3 found on PATH; cannot extract the pinned archive"
fi
HASH_TOOL=""
if command -v sha256sum >/dev/null 2>&1; then
  HASH_TOOL="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  HASH_TOOL="shasum"
else
  die "neither sha256sum nor shasum found on PATH; cannot verify the pinned download"
fi
if ! command -v sha1sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
  die "neither sha1sum nor shasum found on PATH; cannot check the download against the sha1 published by repository2-3.xml"
fi

sha_of() { # <file> <256|1> -> bare hex digest
  case "$2" in
    256)
      if [ "$HASH_TOOL" = "sha256sum" ]; then set -- sha256sum "$1"
      else set -- shasum -a 256 "$1"; fi
      ;;
    1)
      if command -v sha1sum >/dev/null 2>&1; then set -- sha1sum "$1"
      else set -- shasum "$1"; fi
      ;;
  esac
  line="$("$@")"
  printf '%s\n' "${line%% *}"
}

sdk_root="${ANDROID_HOME:-}"
[ -n "$sdk_root" ] || sdk_root="${ANDROID_SDK_ROOT:-}"
[ -n "$sdk_root" ] || die "set ANDROID_HOME (or ANDROID_SDK_ROOT) to an existing Android SDK directory"
[ -d "$sdk_root" ] || die "ANDROID_HOME=$sdk_root is not a directory"
case "$sdk_root" in
  /*) ;;
  *) die "ANDROID_HOME must be an absolute path (got $sdk_root)" ;;
esac
# sdkmanager's --licenses acceptance lives in $SDK_ROOT/licenses; CI images pre-accept it.
[ -d "$sdk_root/licenses" ] \
  || printf "install-android-sdk: note: %s/licenses is not readable; package installs may need 'sdkmanager --licenses' first\n" "$sdk_root" >&2

DEST="$sdk_root/cmdline-tools/$CMDLINE_TOOLS_VERSION"
MARKER="$DEST/.smush-sha256"
# The pin the marker must equal: url + archive sha256. A marker is only ever written by this
# script, after a hash-verified extraction, so a matching marker means the bytes are ours.
WANT_MARKER="$CMDLINE_TOOLS_SHA256  $CMDLINE_TOOLS_URL"

# Install counts as good only when the marker matches, the published revision is the pinned
# one and the entry point is executable. Gated on source.properties, not `sdkmanager
# --version`: the pinned 24.0 archive prints `1.1.16919734 (Android CLI)` for --version (a CLI
# build number, not the package revision — checked locally), whereas Pkg.Revision=24.0 is what
# the SDK tooling itself records and what sdkmanager --list_installed reports as 24.0.0.
install_is_pinned() {
  [ -f "$MARKER" ] && [ "$(<"$MARKER")" = "$WANT_MARKER" ] || return 1
  [ -x "$DEST/bin/sdkmanager" ] || return 1
  [ -f "$DEST/source.properties" ] || return 1
  grep -qx "Pkg.Revision=$CMDLINE_TOOLS_VERSION" "$DEST/source.properties"
}

tmp=""
cleanup() { [ -z "$tmp" ] || rm -rf "$tmp"; }
trap cleanup EXIT

# Download, hash-verify, extract, then publish with a rename. Any pre-existing directory at
# $DEST (for instance an image that starts preinstalling this version) is replaced rather
# than reused, so this script never executes bytes it did not hash.
install_pinned() {
  tmp="$(mktemp -d)"
  curl -fsSL --retry 3 -o "$tmp/$CMDLINE_TOOLS_ZIP" "$CMDLINE_TOOLS_URL" \
    || die "download of $CMDLINE_TOOLS_URL failed"
  size="$(wc -c <"$tmp/$CMDLINE_TOOLS_ZIP" | sed 's/[^0-9]//g')"
  [ "$size" = "$CMDLINE_TOOLS_SIZE" ] \
    || die "size mismatch for $CMDLINE_TOOLS_ZIP: got $size bytes, want $CMDLINE_TOOLS_SIZE (published by repository2-3.xml)"
  got1="$(sha_of "$tmp/$CMDLINE_TOOLS_ZIP" 1)"
  [ "$got1" = "$CMDLINE_TOOLS_SHA1" ] \
    || die "sha1 mismatch for $CMDLINE_TOOLS_ZIP: got $got1, want $CMDLINE_TOOLS_SHA1 (published by repository2-3.xml)"
  got256="$(sha_of "$tmp/$CMDLINE_TOOLS_ZIP" 256)"
  if [ "$got256" != "$CMDLINE_TOOLS_SHA256" ]; then
    printf 'install-android-sdk: sha256 mismatch for %s\n' "$CMDLINE_TOOLS_ZIP" >&2
    printf '  got:  %s\n' "$got256" >&2
    printf '  want: %s\n' "$CMDLINE_TOOLS_SHA256" >&2
    exit 1
  fi
  if [ "$EXTRACT_TOOL" = unzip ]; then
    unzip -q "$tmp/$CMDLINE_TOOLS_ZIP" -d "$tmp/unz" || die "could not extract $CMDLINE_TOOLS_ZIP (corrupt archive?)"
  else
    mkdir -p "$tmp/unz"
    python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' \
      "$tmp/$CMDLINE_TOOLS_ZIP" "$tmp/unz" || die "could not extract $CMDLINE_TOOLS_ZIP (corrupt archive?)"
  fi
  # The archive's single top-level directory is `cmdline-tools/`; the pinned install lives
  # under the versioned path sdkmanager itself uses.
  [ -f "$tmp/unz/cmdline-tools/bin/sdkmanager" ] || die "pinned archive has no cmdline-tools/bin/sdkmanager"
  chmod 0755 "$tmp/unz/cmdline-tools/bin/"* 2>/dev/null || true
  mkdir -p "$sdk_root/cmdline-tools"
  part="$sdk_root/cmdline-tools/.${CMDLINE_TOOLS_VERSION}.part.$$"
  rm -rf "$part"
  mv "$tmp/unz/cmdline-tools" "$part"
  printf '%s\n' "$WANT_MARKER" >"$part/.smush-sha256"
  # Guarded: only the exact pinned directory under $sdk_root/cmdline-tools is ever removed.
  case "$DEST" in
    "$sdk_root"/cmdline-tools/*) rm -rf -- "$DEST" ;;
    *) die "refusing to replace unexpected install directory $DEST" ;;
  esac
  mv "$part" "$DEST"
}

if ! install_is_pinned; then
  install_pinned
  install_is_pinned || die "install at $DEST is not the pinned cmdline-tools;${CMDLINE_TOOLS_VERSION} after extraction"
fi

if [ "$#" -eq 0 ]; then
  printf '%s\n' "$DEST/bin/sdkmanager"
  exit 0
fi

# sdkmanager needs a JDK 17+; both CI jobs run actions/setup-java (temurin 21) first.
exec "$DEST/bin/sdkmanager" "$@"
