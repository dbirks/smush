#!/usr/bin/env bash
# Regenerate (or check) the A2UI starter bundle the Android instrumented test renders (AC-24).
#
# The committed asset is clients/android/app/src/androidTest/assets/a2ui/bundle.js: the real
# `smush build --target android` output for examples/a2ui, so A2uiStarterTest exercises the same
# bytes a device would run instead of a hand-written stand-in.
#
# WHY THE PROJECT IS STAGED THROUGH AN SDK KIT INSTEAD OF BUILT IN PLACE
#   `smush build --project examples/a2ui` on a bare workspace checkout fails the containment
#   policy (internal/build/containment.go): examples/a2ui/node_modules/@smush/* are pnpm links
#   into ../../packages, so their realpath leaves the project directory and the build aborts with
#   "import escapes project: ../../packages/... (B-02)". The supported layout is a vendored kit
#   (vendor/smush-sdk), which the policy authorizes as a second root — the same trick
#   scripts/regen-sdk-fixture.sh uses for the protocol fixtures and the reason its header exists.
#   Staging is byte-neutral: esbuild comments are project-relative and the tgz paths inside the
#   bundle are relative to the staged project, so two runs produce identical output.
#
# Requires go + pnpm only (no Android tooling), which is why verify.sh may run --check.
#
# Usage: scripts/regen-a2ui-android-fixture.sh [--check]
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
if [[ ${1:-} != "" && ${1:-} != --check ]] || (( $# > 1 )); then
  echo "usage: $0 [--check]" >&2; exit 2
fi
fixture="$root/clients/android/app/src/androidTest/assets/a2ui"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$root"
go build -o "$tmp/smush" ./cmd/smush
"$tmp/smush" sdk pack --output "$tmp/kit"
app="$tmp/a2ui"
mkdir "$app"
tar -C examples/a2ui --exclude=node_modules --exclude=.smush -cf - . | tar -C "$app" -xf -
"$tmp/smush" sdk install --kit "$tmp/kit" --project "$app"
(cd "$app" && pnpm install --ignore-workspace >/dev/null)
# The target only picks the size budget; the a2ui starter must fit the Android one (B-02).
"$tmp/smush" build --project "$app" --target android --json >/dev/null
if [[ ${1:-} == --check ]]; then
  cmp "$app/.smush/build/bundle.js" "$fixture/bundle.js"
  echo "a2ui androidTest bundle matches a fresh build"
else
  mkdir -p "$fixture"
  cp "$app/.smush/build/bundle.js" "$fixture/bundle.js"
  echo "wrote ${fixture#"$root"/}/bundle.js"
fi
