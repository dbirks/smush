# Server QuickJS wasm build

This manual CI build prepares the artifact embedded by the server. Run the `Build QuickJS wasm` workflow from
Actions, or on a Linux x86_64 machine with git, curl, sha256sum, tar, CMake,
Ninja and Go installed run `third_party/qjs-wasm/build.sh /absolute/output/path`
then `go run third_party/qjs-wasm/check-exports.go /absolute/output/path/qjs.wasm third_party/qjs-wasm/exports-target.txt`.
The script downloads and verifies the toolchains, clones sources into a temporary
directory, applies the numbered patches in order, and outputs `qjs.wasm` and
`SHA256SUMS` and `build-manifest.txt`. It requires substantial temporary disk space.
The fixed work path defaults to `/tmp/smush-qjs-build-$UID`; set `QJS_WORK_DIR`
to an absent absolute path to override it. The script removes that directory on exit.

Inputs:

- [fastschema/qjs v0.0.6](https://github.com/fastschema/qjs/tree/461716f4f380f81ffd09378751f1812919cddbca), commit `461716f4f380f81ffd09378751f1812919cddbca` (the Go module's `Origin.Hash`, also the peeled v0.0.6 tag).
- [QuickJS-NG v0.18.0](https://github.com/quickjs-ng/quickjs/tree/d7215b0ad3fc2c562e8317fd9bca058fd4863804), commit `d7215b0ad3fc2c562e8317fd9bca058fd4863804`.
- [wasi-sdk 29.0 Linux x86_64](https://github.com/WebAssembly/wasi-sdk/releases/tag/wasi-sdk-29), tarball SHA-256 `87d1d1a2879d139cdc624b968efad3d4a97b8078cdff95e63ac88ecafd1a0171`.
- [Binaryen version 133 Linux x86_64](https://github.com/WebAssembly/binaryen/releases/tag/version_133), tarball SHA-256 `2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489`; wasm-opt preserves the binding's optimization step.

The patches adapt the module loader and error API, restore export visibility,
remove obsolete declarations, and fix JSON stringify's returned pointer lifetime.
The last fix stores the bytes and handle in one allocation because the unchanged
Go binding frees the handle only. The split-source build does not need the
amalgamation-specific include change described in the feasibility study.
`exports.txt` records the shipped v0.0.6 function signatures, imports and memory
geometry. Pass it with `--shipped` to validate the original module. The default
uses the explicitly supplied `exports-target.txt` for the new 20-page,
stack-first layout (1 MiB stack). Its loader export has the extra attributes
argument and it imports WASI `random_get`. No Go code in the binding or backend
calls the loader export; C registers it with QuickJS.

The vendored binding configures WASI with `WithRandSource(crypto/rand.Reader)`,
supplying host cryptographic entropy to `random_get`. This does not make
`Math.random` cryptographically secure or expose a Web Crypto API. The backend
embeds a copy of the pinned module and verifies its SHA-256 at process init.

The workflow builds twice at the same work path and compares bytes; CMake and
Ninja versions are recorded but depend on the runner image. Run 47411753451
produced identical wasm and manifests before its ABI check failed. The vendored artifact comes from run 47437193475 (engine patches 02-04, flag never cleared; the first adopted build was run 47422370594). See `docs/research/qjs-optionA-feasibility.md` and
`docs/research/qjs-server-ci-build.md` for the remaining risks.

fastschema/qjs is MIT licensed, copyright (c) 2025 Nguyen Ngoc Phuong and
Contributors; QuickJS-NG is MIT licensed. The full MIT notices are in `LICENSE.fastschema` and `LICENSE.quickjs-ng`;
the QuickJS-NG Unicode-3.0 notice is in the repository's `NOTICE`.

Engine patches, applied in order by `build.sh` from `engine-patches/`:

- `01-oom-flag.patch` adds a runtime OOM flag, set in `JS_ThrowOutOfMemory` (even when allocating its exception
  fails) and never cleared; the exported `Smush_TakeOutOfMemory` only reads it (a guest runtime is single-use).
- `02-await-abort-on-oom.patch` makes the libc job pumps (`js_std_loop`, the pending-job drain and `js_std_await`)
  stop as soon as the flag is set.
- `03-oom-uncatchable.patch` makes the flag uncatchable in the interpreter, async-function resume and promise
  reaction jobs.
- `04-oom-sync-callbacks.patch` stops six synchronous C callback paths from running guest code after OOM.

The vendored artifact (run 47437193475, SHA-256 `1504d309…`) carries all four patches. The Go binding latches the
flag for the guest's lifetime (`docs/reviews/qjs-server-switch-review.md`).
