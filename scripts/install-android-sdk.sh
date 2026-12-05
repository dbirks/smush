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
# Trust model, mirroring scripts/fetch-quickjs.sh and scripts/actionlint.sh: the archive must match
# the pinned byte size, the sha1 published by the metadata and the pinned sha256 below, and nothing
# is executed before those checks pass. The trust root is this script's pins, never $DEST (RR38-002):
# every run extracts a fresh copy of the archive it verified *in that same run* and renames it over
# $DEST, so the bytes of the sdkmanager this script execs always come from the pinned archive. A
# "cache hit" therefore means "the retained archive re-hashed to the pins in this run", not
# "a directory that looks right": the marker file, source.properties and the executable
# bit inside $DEST are bookkeeping/shape checks and prove nothing on their own — a planted directory
# carrying all three is replaced, not executed (see scripts/test-install-android-sdk.sh). To keep
# that republish cheap, the verified archive itself is retained at
#   $ANDROID_HOME/cmdline-tools/.smush-cache/<pinned sha256>.zip
# (172 MB, best-effort) and re-hashed on the next run; a missing, altered or unreadable retained
# archive is simply a cache miss and costs one re-download, never a trusted byte.
# Consequence worth knowing: if `sdkmanager` ever upgrades the cmdline-tools package inside $DEST, the
# next run of this script overwrites that upgrade. That is the pin holding, not a bug.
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
#   $ANDROID_HOME/cmdline-tools/.smush-cache/<pinned sha256>.zip  (retained verified archive; the
#   only state that can make a later run skip the download, and it is re-hashed on every such run)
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

for tool in curl cp uname mktemp mkdir mv rm chmod wc grep sed; do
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
# The pin the marker records: url + archive sha256. This file is bookkeeping written by this script
# after a verified publish. It is checked for shape only and is never the reason to trust $DEST: a
# marker the caller can write cannot prove the caller did not write it (RR38-002).
WANT_MARKER="$CMDLINE_TOOLS_SHA256  $CMDLINE_TOOLS_URL"
# Retained copy of the hash-verified archive. Its path is derived from the pinned sha256 and its
# bytes are re-verified against every pin before they are used, so substituting this file is
# equivalent to substituting the download: it fails and the script re-downloads.
CACHE_DIR="$sdk_root/cmdline-tools/.smush-cache"
CACHE_ZIP="$CACHE_DIR/$CMDLINE_TOOLS_SHA256.zip"

# install_has_expected_shape is the post-publish shape check: marker written, published revision is
# the pinned one, entry point executable. Gated on source.properties, not `sdkmanager --version`:
# the pinned 24.0 archive prints `1.1.16919734 (Android CLI)` for --version (a CLI build number, not
# the package revision — checked locally), whereas Pkg.Revision=24.0 is what the SDK tooling itself
# records and what sdkmanager --list_installed reports as 24.0.0. It is NOT the trust gate: it only
# ever runs on a directory this script just extracted and renamed into place, so it guards against a
# malformed archive rather than against a planted install.
install_has_expected_shape() {
  [ -f "$MARKER" ] && [ "$(<"$MARKER")" = "$WANT_MARKER" ] || return 1
  [ -x "$DEST/bin/sdkmanager" ] || return 1
  [ -f "$DEST/source.properties" ] || return 1
  grep -qx "Pkg.Revision=$CMDLINE_TOOLS_VERSION" "$DEST/source.properties"
}

tmp=""
cleanup() { [ -z "$tmp" ] || rm -rf "$tmp"; }
trap cleanup EXIT

# verify_archive <file> -> 0 iff the bytes match every pin of the pinned archive: the byte size and
# sha1 published by the metadata and the pinned sha256. This is the only fact in this script that
# can license executing sdkmanager.
verify_archive() {
  local file="$1" label size got1 got256
  [ -f "$file" ] || return 1
  label="${file##*/}"
  size="$(wc -c <"$file" | sed 's/[^0-9]//g')"
  if [ "$size" != "$CMDLINE_TOOLS_SIZE" ]; then
    printf 'install-android-sdk: size mismatch for %s: got %s bytes, want %s (published by repository2-3.xml)\n' \
      "$label" "$size" "$CMDLINE_TOOLS_SIZE" >&2
    return 1
  fi
  got1="$(sha_of "$file" 1)"
  if [ "$got1" != "$CMDLINE_TOOLS_SHA1" ]; then
    printf 'install-android-sdk: sha1 mismatch for %s: got %s, want %s (published by repository2-3.xml)\n' \
      "$label" "$got1" "$CMDLINE_TOOLS_SHA1" >&2
    return 1
  fi
  got256="$(sha_of "$file" 256)"
  if [ "$got256" != "$CMDLINE_TOOLS_SHA256" ]; then
    printf 'install-android-sdk: sha256 mismatch for %s\n  got:  %s\n  want: %s\n' \
      "$label" "$got256" "$CMDLINE_TOOLS_SHA256" >&2
    return 1
  fi
  return 0
}

# publish_from_archive <archive already verified in this run>: extract it, then publish with a
# rename. This is the only way $DEST is ever created or replaced, which is what makes the executed
# bytes provably the pinned archive's bytes: any pre-existing directory at $DEST (an image that
# starts preinstalling this version, or a planted one) is deleted, never reused.
publish_from_archive() {
  local archive="$1"
  tmp="$(mktemp -d)"
  mkdir -p "$tmp/unz"
  if [ "$EXTRACT_TOOL" = unzip ]; then
    unzip -q "$archive" -d "$tmp/unz" || die "could not extract $archive (corrupt archive?)"
  else
    python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' \
      "$archive" "$tmp/unz" || die "could not extract $archive (corrupt archive?)"
  fi
  # The archive's single top-level directory is `cmdline-tools/`; the pinned install lives
  # under the versioned path sdkmanager itself uses.
  [ -f "$tmp/unz/cmdline-tools/bin/sdkmanager" ] || die "verified archive has no cmdline-tools/bin/sdkmanager"
  # python3's zipfile does not preserve unix modes; sdkmanager must be executable after either one.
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
  rm -rf "$tmp"
  tmp=""
  install_has_expected_shape \
    || die "install at $DEST is not the pinned cmdline-tools;${CMDLINE_TOOLS_VERSION} after extraction"
}

# retain_archive <archive already verified in this run>: best-effort copy so the next run can
# republish offline. Failing to retain costs a re-download next run, never a trusted byte.
retain_archive() {
  local stale
  if ! mkdir -p "$CACHE_DIR" 2>/dev/null; then
    printf 'install-android-sdk: note: cannot create %s; the next run will re-download\n' "$CACHE_DIR" >&2
    return 0
  fi
  chmod 700 "$CACHE_DIR" 2>/dev/null || true
  if cp "$1" "$CACHE_ZIP.tmp.$$" && chmod 600 "$CACHE_ZIP.tmp.$$" && mv -f "$CACHE_ZIP.tmp.$$" "$CACHE_ZIP"; then
    # Drop retained archives of any other pin: only the pinned sha256 path is ever read back.
    for stale in "$CACHE_DIR"/*.zip "$CACHE_DIR"/*.zip.tmp.*; do
      [ -e "$stale" ] || continue
      [ "$stale" = "$CACHE_ZIP" ] || rm -f -- "$stale"
    done
    return 0
  fi
  rm -f -- "$CACHE_ZIP.tmp.$$"
  printf 'install-android-sdk: note: cannot retain %s; the next run will re-download\n' "$CACHE_ZIP" >&2
  return 0
}

# Cache hit = the retained archive re-hashes to the pins in this run. Cache miss (absent, truncated,
# substituted, unreadable) = download and verify. Either way the run ends by publishing $DEST from
# bytes it hashed moments earlier, so no execution path can reach an sdkmanager that is not the pinned
# archive's.
if verify_archive "$CACHE_ZIP"; then
  printf 'install-android-sdk: republishing from the retained archive %s (size, sha1 and sha256 re-verified against this script)\n' "$CACHE_ZIP" >&2
  publish_from_archive "$CACHE_ZIP"
else
  [ -e "$CACHE_ZIP" ] && printf 'install-android-sdk: retained archive %s does not match the pins; re-downloading\n' "$CACHE_ZIP" >&2
  tmp="$(mktemp -d)"
  curl -fsSL --retry 3 -o "$tmp/$CMDLINE_TOOLS_ZIP" "$CMDLINE_TOOLS_URL" \
    || die "download of $CMDLINE_TOOLS_URL failed"
  verify_archive "$tmp/$CMDLINE_TOOLS_ZIP" \
    || die "downloaded $CMDLINE_TOOLS_ZIP does not match the pins in this script"
  retain_archive "$tmp/$CMDLINE_TOOLS_ZIP"
  publish_from_archive "$tmp/$CMDLINE_TOOLS_ZIP"
fi

if [ "$#" -eq 0 ]; then
  printf '%s\n' "$DEST/bin/sdkmanager"
  exit 0
fi

# sdkmanager needs a JDK 17+; both CI jobs run actions/setup-java (temurin 21) first.
exec "$DEST/bin/sdkmanager" "$@"
