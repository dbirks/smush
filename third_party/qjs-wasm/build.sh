#!/usr/bin/env bash
set -euo pipefail

# Linux x86_64; downloads and builds only in a disposable directory.
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
out=${1:-"$root/qjs-wasm-build"}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=${QJS_WORK_DIR:-/tmp/smush-qjs-build-${UID}}
mkdir "$work"
work=$(cd "$work" && pwd)
trap 'rm -rf "$work"' EXIT
wrapper=461716f4f380f81ffd09378751f1812919cddbca
engine=d7215b0ad3fc2c562e8317fd9bca058fd4863804
wasi_sha=87d1d1a2879d139cdc624b968efad3d4a97b8078cdff95e63ac88ecafd1a0171
binaryen_sha=2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489

curl -fL --retry 3 -o "$work/wasi.tar.gz" https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-29/wasi-sdk-29.0-x86_64-linux.tar.gz
printf '%s  %s\n' "$wasi_sha" "$work/wasi.tar.gz" | sha256sum -c -
curl -fL --retry 3 -o "$work/binaryen.tar.gz" https://github.com/WebAssembly/binaryen/releases/download/version_133/binaryen-version_133-x86_64-linux.tar.gz
printf '%s  %s\n' "$binaryen_sha" "$work/binaryen.tar.gz" | sha256sum -c -
mkdir "$work/wasi" "$work/binaryen"
tar -xzf "$work/wasi.tar.gz" -C "$work/wasi" --strip-components=1
tar -xzf "$work/binaryen.tar.gz" -C "$work/binaryen" --strip-components=1

git clone --filter=blob:none --no-checkout https://github.com/fastschema/qjs.git "$work/wrapper"
git -C "$work/wrapper" checkout --detach "$wrapper"
test "$(git -C "$work/wrapper" rev-parse HEAD)" = "$wrapper"
for patch in "$root"/third_party/qjs-wasm/*.patch; do
  git -C "$work/wrapper" apply --check "$patch"
  git -C "$work/wrapper" apply "$patch"
done
# The wrapper's CMake file refers to ../eval.c etc.; preserve that layout.
git clone --filter=blob:none --no-checkout https://github.com/quickjs-ng/quickjs.git "$work/wrapper/qjswasm/quickjs"
git -C "$work/wrapper/qjswasm/quickjs" checkout --detach "$engine"
test "$(git -C "$work/wrapper/qjswasm/quickjs" rev-parse HEAD)" = "$engine"
for patch in "$root"/third_party/qjs-wasm/engine-patches/*.patch; do
  git -C "$work/wrapper/qjswasm/quickjs" apply --check "$patch"
  git -C "$work/wrapper/qjswasm/quickjs" apply "$patch"
done
src="$work/wrapper/qjswasm/quickjs"
cmake -S "$src" -B "$work/build" -G Ninja \
  -DCMAKE_TOOLCHAIN_FILE="$work/wasi/share/cmake/wasi-sdk.cmake" \
  -DCMAKE_PROJECT_INCLUDE="$work/wrapper/qjswasm/qjswasm.cmake" \
  -DCMAKE_BUILD_TYPE=Release -DCMAKE_POLICY_VERSION_MINIMUM=3.10 \
  -DQJS_BUILD_LIBC=ON -DQJS_BUILD_CLI_WITH_MIMALLOC=OFF -DQJS_BUILD_WERROR=ON \
  -DCMAKE_INTERPROCEDURAL_OPTIMIZATION=ON \
  -DCMAKE_C_FLAGS="-ffile-prefix-map=$work=/build"
cmake --build "$work/build" --target qjswasm -j 4
"$work/binaryen/bin/wasm-opt" -O3 --strip-debug --strip-producers "$work/build/qjswasm" -o "$out/qjs.wasm"
(cd "$out" && sha256sum qjs.wasm | tee SHA256SUMS)
{
  printf 'wrapper_commit=%s\nengine_commit=%s\nwasi_sdk_sha256=%s\nbinaryen_sha256=%s\n' "$wrapper" "$engine" "$wasi_sha" "$binaryen_sha"
  cmake --version | head -n 1
  ninja --version | sed 's/^/ninja /'
  "$work/wasi/bin/clang" --version | head -n 1
  "$work/binaryen/bin/wasm-opt" --version
  cat "$out/SHA256SUMS"
} > "$out/build-manifest.txt"
