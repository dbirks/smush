#!/usr/bin/env bash
# Copy QuickJS-NG amalgamation, shared C shim, and protocol fixtures into Packages/SmushCore
# so SwiftPM can build CQuickJS and SmushCoreTests without referencing files outside the package.
set -euo pipefail

APPLE_DIR="$(cd "$(dirname "$0")/.." && pwd)"
REPO_ROOT="$(cd "$APPLE_DIR/../.." && pwd)"

QJS_SRC="$REPO_ROOT/engines/quickjs/src"
SHIM_SRC="$REPO_ROOT/engines/quickjs/shim"
CQUICKJS_DIR="$APPLE_DIR/Packages/SmushCore/Sources/CQuickJS"
CQUICKJS_INC="$CQUICKJS_DIR/include"
FIXTURES_DST="$APPLE_DIR/Packages/SmushCore/Tests/SmushCoreTests/Resources/fixtures"

if [ ! -f "$QJS_SRC/quickjs-amalgam.c" ] || [ ! -f "$QJS_SRC/quickjs.h" ]; then
  echo "QuickJS-NG sources not found in $QJS_SRC. Run scripts/fetch-quickjs.sh first." >&2
  exit 1
fi

if [ ! -f "$SHIM_SRC/smush_engine.c" ] || [ ! -f "$SHIM_SRC/smush_engine.h" ]; then
  echo "smush_engine.{c,h} not found in $SHIM_SRC." >&2
  exit 1
fi

mkdir -p "$CQUICKJS_DIR" "$CQUICKJS_INC"
cp "$QJS_SRC/quickjs-amalgam.c" "$CQUICKJS_DIR/quickjs-amalgam.c"
cp "$QJS_SRC/quickjs.h" "$CQUICKJS_DIR/quickjs.h"
if [ -f "$QJS_SRC/quickjs-libc.h" ]; then
  cp "$QJS_SRC/quickjs-libc.h" "$CQUICKJS_DIR/quickjs-libc.h"
fi
# All shim translation units and private headers; the public API header goes to include/.
for f in "$SHIM_SRC"/*.c; do cp "$f" "$CQUICKJS_DIR/"; done
for f in "$SHIM_SRC"/*.h; do
  case "$(basename "$f")" in
    smush_engine.h|smush_engine_extra.h) cp "$f" "$CQUICKJS_INC/" ;;
    *) cp "$f" "$CQUICKJS_DIR/" ;;
  esac
done

rm -rf "$FIXTURES_DST"
mkdir -p "$FIXTURES_DST"
if [ -d "$REPO_ROOT/protocol/fixtures" ]; then
  cp -R "$REPO_ROOT/protocol/fixtures/." "$FIXTURES_DST/"
fi

echo "Synced CQuickJS and protocol fixtures into $APPLE_DIR/Packages/SmushCore"
