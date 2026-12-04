# Independent Review: QuickJS-NG 0.18.0 WASM Build Recipe (`third_party/qjs-wasm`, `.github/workflows/qjs-wasm-build.yml`)

Reviewed against:
- `third_party/qjs-wasm/*` (`build.sh`, `check-exports.go`, `exports.txt`, `README.md`, `LICENSE.fastschema`, `LICENSE.quickjs-ng`, patches `01`–`05`)
- `.github/workflows/qjs-wasm-build.yml`
- Upstream `fastschema/qjs` @ `461716f4f380f81ffd09378751f1812919cddbca` (`v0.0.6`, verified identical to `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjswasm/*`)
- Upstream `quickjs-ng/quickjs` @ `d7215b0ad3fc2c562e8317fd9bca058fd4863804` (`v0.18.0`)
- `internal/backend/wasm/{engine.go,engine_pin_test.go,guest.go,driver.go,limits.go}`, `docs/research/{qjs-optionA-feasibility.md,qjs-server-ci-build.md}`, `scripts/{check-workflows.mjs,check-engine-versions.mjs,license-audit.mjs}`, `NOTICE`, `docs/THIRD-PARTY.md`, `fixtures/engine-versions.json`.

**Verdict:** Not ready to ship or replace the embedded `qjs.wasm`. The patches apply cleanly and Patch 05 fixes a real UAF, but `.github/workflows/qjs-wasm-build.yml` currently breaks `make verify` (`scripts/check-workflows.mjs`), `03-export-visibility.patch` omits `--stack-first` / `--initial-memory` on `qjswasm` due to CMake target-creation order, `check-exports.go` does not verify arity/types/imports/memory, and no build or wazero runtime test has been executed yet.

---

## Summary of Findings

| ID | Severity | Location | Summary |
|---|---|---|---|
| QJS-01 | **High** | `.github/workflows/qjs-wasm-build.yml:1-27` | Missing `concurrency:` block fails `scripts/check-workflows.mjs` (breaks `make verify`). |
| QJS-02 | **High** | `third_party/qjs-wasm/03-export-visibility.patch:10-11` | `--stack-first` and `--initial-memory=1310720` are silently dropped on `qjswasm`; `-z,stack-size=1048576` runs without `--stack-first`. |
| QJS-03 | **High** | `third_party/qjs-wasm/check-exports.go:37-76` | Parses Section 7 names/kinds only; does not enforce arity, param/return types, imports, or memory geometry. |
| QJS-04 | **High** | `internal/backend/wasm/{guest.go,engine.go,engine_pin_test.go,limits.go}` | Replacement bytes are not wired/embedded, no wazero smoke or 0.18.0 error-taxonomy tests exist, and `engine_pin_test.go` + R-01 checks still pin `0.10.1`. |
| QJS-05 | **Medium** | `.github/workflows/qjs-wasm-build.yml:10,19` | Uses rolling `ubuntu-latest` (migrating to 26.04) and omits `actions/setup-go` (`go.mod` requires `1.27.4`). |
| QJS-06 | **Medium** | `third_party/qjs-wasm/build.sh:9,36-44`, `.github/workflows/qjs-wasm-build.yml:16-27` | Reproducibility is unverified (no rebuild `cmp` check, randomized `$work`, unpinned host `cmake`/`ninja`, no build manifest). |
| QJS-07 | **Medium** | `scripts/license-audit.mjs`, `docs/THIRD-PARTY.md`, `NOTICE` | `wasi-libc` / LLVM `compiler-rt` statically linked by `wasi-sdk-29` into a self-built `qjs.wasm` are not yet covered by `license-audit.mjs` / `NOTICE`. |
| QJS-08 | **Low** | `third_party/qjs-wasm/build.sh:40,44` | `QJS_BUILD_WERROR=ON` does not cover `qjswasm` (CMake order); `wasm-opt --closed-world` is a WasmGC pass unnecessary for C/WASI modules. |

---

## 1. Patch Applicability and Correctness

All five patches apply cleanly both individually and sequentially (`git apply --check` and `git apply`) against `fastschema/qjs` @ `461716f4f380f81ffd09378751f1812919cddbca`.

### Patch-by-patch assessment

1. **`01-module-loader-attributes.patch` — Applies cleanly; correct.**
   - Updates `QJS_ModuleLoader` in `qjswasm/eval.c:205` and `qjswasm/qjs.h:96` to accept `JSValueConst attributes`, forwards `attributes` to `js_module_loader(ctx, module_name, opaque, attributes)` (`qjswasm/eval.c:217`, matching `quickjs-libc.h:59-61` at `d7215b0a`), and registers via `JS_SetModuleLoaderFunc2(runtime, NULL, QJS_ModuleLoader, NULL, NULL)` (`qjswasm/qjs.c:47`, matching `quickjs.h:1244-1263`).
   - Passing `NULL` for `module_check_attrs` is safe (`quickjs-amalgam.c:44445,44993` null-checks `ctx->rt->module_check_attrs`). `QJS_ModuleLoader` is never called by name from Go (`0` matches in `fastschema/qjs@v0.0.6/*.go`), so widening the C callback signature does not affect Go. (Minor pre-existing quirk: `js_module_loader_json` at `qjswasm/eval.c:212-215` does not inspect `attributes`.)

2. **`02-js-is-error-arity.patch` — Applies cleanly; correct.**
   - Adapts `qjswasm/helpers.c:272-275` from `JS_IsError(ctx, val)` to `(void)ctx; return JS_IsError(val);`, matching `quickjs.h:842` (`JS_EXTERN bool JS_IsError(JSValueConst val);`) while preserving the 2-arg exported `QJS_IsError(JSContext *ctx, JSValue val)` ABI called by Go at `github.com/fastschema/qjs@v0.0.6/value.go:468`.

3. **`03-export-visibility.patch` — Applies cleanly; High finding on stack/memory link options (QJS-02).**
   - `add_compile_definitions(BUILDING_QJS_SHARED)` + `target_compile_definitions(qjswasm PRIVATE BUILDING_QJS_SHARED)` correctly restores default visibility on `JS_EXTERN` / `JS_LIBC_EXTERN` (`quickjs.h:71-95`) for both `libqjs` (created later at `CMakeLists.txt:305`) and `qjswasm` (created earlier at `qjswasm.cmake:36`).
   - **QJS-02 [High] (`third_party/qjs-wasm/03-export-visibility.patch:10-11`, upstream `qjswasm/qjswasm.cmake:36,183-184`):** Because `CMAKE_PROJECT_INCLUDE` runs inside `project(quickjs LANGUAGES C)` (`CMakeLists.txt:3`), `add_executable(qjswasm ...)` at `qjswasm.cmake:36` runs *before* `qjswasm.cmake:180-184` and *before* `CMakeLists.txt:92-180`. In CMake, `add_compile_options()` and `add_link_options()` apply only to targets created *after* they are invoked.
     - Verified directly on the shipped `github.com/fastschema/qjs@v0.0.6/qjs.wasm`: initial memory is `3` pages (`196608` bytes) and global 0 (stack pointer) is `165408` — `qjswasm.cmake:183-184` (`--stack-first` and `--initial-memory=1310720`) never reached `qjswasm`.
     - Consequently, `CMakeLists.txt:176` (`-Wl,-z,stack-size=2097152`) does not apply to `qjswasm` either, and `03-export-visibility.patch:11` (`target_link_options(qjswasm PRIVATE "LINKER:-z,stack-size=1048576")`) sets a 1 MiB C stack **without** `--stack-first`, placing `.data`/`.bss` below the stack so a C stack overflow corrupts static data instead of trapping at page 0.
     - **Fix:** In `03-export-visibility.patch`, set `target_link_options(qjswasm PRIVATE "LINKER:--stack-first" "LINKER:--initial-memory=1310720" "LINKER:-z,stack-size=1048576")` explicitly on `qjswasm`, and inspect the built module's memory section and global 0 stack pointer. (Similarly, **QJS-08 [Low]**, `QJS_BUILD_WERROR=ON` at `build.sh:40` only applies `-Wall -Wextra -Werror` to targets created after `CMakeLists.txt:92-98`, not `qjswasm`.)

4. **`04-cutils-inline.patch` — Applies cleanly; correct.**
   - Removes `int js__has_suffix(const char *str, const char *suffix);` (`qjswasm/qjs.h:59`), which conflicts with `static inline int js__has_suffix(...)` in 0.18.0 `cutils.h:141,754`, and removes dead `JS_DeletePropertyInt64` (`qjswasm/qjs.h:15`, removed in 0.18.0 `quickjs.h:1002`).

5. **`05-fix-json-stringify-uaf.patch` — Applies cleanly; bug is real at `v0.0.6` and Go's free contract is preserved.**
   - **UAF at current pin (`v0.0.6`):** In `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjswasm/helpers.c:604-607`, `QJS_JSONStringify` packs `(uintptr_t)ptr << 32 | len` into `*result` and then immediately calls `JS_FreeValue(ctx, ref)` and `JS_FreeCString(ctx, ptr)` before returning `result`. Go reads `*result` and the string bytes *after* the WASM call returns, at `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/value.go:609-612`:
     ```go
     result := v.Call("QJS_JSONStringify", v.Ctx(), v.Raw())
     defer result.handle.Free()

     return result.handle.String(), nil
     ```
     (`handle.go:196` -> `mem.go:260-269` `StringFromPackedPtr` reads `[ptr, ptr+len+1)` from linear memory). Thus the use-after-free is real in `v0.0.6` (which is why `internal/backend/wasm/guest.go:193-195,315-318` avoids `Value.JSONStringify` and invokes captured `JSON.stringify` instead).
   - **Free contract preserved:** `result.handle.Free()` (`handle.go:35-44`) calls `h.runtime.FreeHandle(h.raw)` (`runtime.go:259-263`), which calls WASM `free(result)` and never frees the unpacked string pointer. Patch 05 allocates a single block `malloc(sizeof(*result) + len + 1)`, copies `ptr` (`len + 1` bytes) to `(char *)(result + 1)`, packs `(uintptr_t)copy << 32 | (uint32_t)len` into `*result`, and safely frees `ptr` (`JS_FreeCString` at `quickjs-amalgam.c:15917` releases the refcounted `JSString` header independently of `ref`) and `ref` (`JS_FreeValue`) before returning `result`. Both OOM and success paths uphold Go's single-`free(result)` contract.
   - *(Note: `QJS_ToCString` at `helpers.c:355-374` and `QJS_AtomToCString` at `helpers.c:500-517` share Go's `defer result.handle.Free()` pattern at `value.go:593-598` and `value.go:75-80`; they do not UAF because they omit `JS_FreeCString`, leaking the C string instead.)*

---

## 2. ABI Enforcement (`exports.txt` and `check-exports.go`)

- **QJS-03 [High] (`third_party/qjs-wasm/check-exports.go:37-76`):** `exports.txt` matches the 99 exports (98 functions + `memory`) of the shipped `v0.0.6` `qjs.wasm` (`go run third_party/qjs-wasm/check-exports.go ...` -> `ABI OK: 99 exports including memory`), **but `check-exports.go` only enforces export names and kinds, not arity, types, imports, or memory geometry**.
  - Specifically, `check-exports.go:45-74` reads only WASM Section `7` (Export) and discards each export's function index (`_ = number(section, &q)` at line 68). It never reads:
    - Section `1` (Type): function signatures `(params) -> (results)`
    - Section `2` (Import): imported function count (required to index defined functions) and import surface (`env.jsFunctionProxy` `(i32, i64, i32, i32) -> i64` + 23 `wasi_snapshot_preview1` functions)
    - Section `3` (Function): mapping from function index to type index
    - Section `5` (Memory): initial and maximum page counts.
  - A build with a wrong C signature (e.g., 1-arg `QJS_IsError` or changed `JSValue` representation), unexpected host imports, or changed memory geometry passes `check-exports.go` unchecked.
  - **Fix:** Parse Sections 1, 2, 3, and 5 in `check-exports.go` (or a manifest checked by it) to verify the exact WASM signatures of exported functions, the 24 imports (`env.jsFunctionProxy` signature + 23 `wasi_snapshot_preview1`), and the memory initial/max pages.

---

## 3. Workflow Hygiene (`.github/workflows/qjs-wasm-build.yml` and `build.sh`)

- **QJS-01 [High] — Policy violation (`missing concurrency block`):** Running `node scripts/check-workflows.mjs` fails with:
  ```
  .github/workflows/qjs-wasm-build.yml:-:-: missing concurrency block
  check-workflows: 1 workflow policy violation(s)
  ```
  Rule 6 of `scripts/check-workflows.mjs:17` requires a top-level `concurrency:` block with `group` and `cancel-in-progress`; this blocks `make verify` (`scripts/verify.sh:136`).
  - Other policy checks pass: `permissions: contents: read` (lines 5–6), `workflow_dispatch:` only (lines 2–3), `persist-credentials: false` (line 15), `timeout-minutes: 45` (line 11), no `${{ }}` inside `run:`, and SHA-pinned actions (`actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1`, `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9`) matching `.github/workflows/linux-core.yml`.
  - All four external pins in `build.sh:11-14` match GitHub API: `fastschema/qjs` `v0.0.6` tag peels to `461716f4f380f81ffd09378751f1812919cddbca`, `quickjs-ng/quickjs` `v0.18.0` commit is `d7215b0ad3fc2c562e8317fd9bca058fd4863804`, `wasi-sdk-29.0-x86_64-linux.tar.gz` digest is `sha256:87d1d1a2...`, and `binaryen-version_133-x86_64-linux.tar.gz` digest is `sha256:2dc9c781...`.
  - **Fix:** Add `concurrency: { group: qjs-wasm-build-${{ github.workflow }}-${{ github.ref }}, cancel-in-progress: false }`.

- **QJS-05 [Medium] — Rolling `ubuntu-latest` and missing `actions/setup-go` (`.github/workflows/qjs-wasm-build.yml:10,19`):**
  - `actions/runner-images` now maps `ubuntu-latest` to `ubuntu-26.04` (`Ubuntu2604-Readme.md` lists Go `1.25.14` and `1.26.11`, CMake `4.5.1`, Ninja `1.13.2`), while all other Linux workflows in `.github/workflows/` pin `ubuntu-24.04` (which lists Go `1.25.14`, `1.26.11`, `1.27.4`, CMake `3.31.6`, Ninja `1.13.2`).
  - Because `go.mod:3` specifies `go 1.27.4` and the runner default Go is `1.26` (`Ubuntu2404-Readme.md` / `Ubuntu2604-Readme.md`), `go run third_party/qjs-wasm/check-exports.go ...` works only when `GOTOOLCHAIN` is at its `auto` default and triggers an uncached download of `go1.27.4` from `proxy.golang.org` on every run (it would fail if `GOTOOLCHAIN=local` were set).
  - **Fix:** Pin `runs-on: ubuntu-24.04` and add `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0` with `go-version-file: go.mod`.

- **Ninja on `ubuntu-latest`:** Yes — `Ninja 1.13.2` is preinstalled on both `ubuntu-24.04` and `ubuntu-26.04` (`Ubuntu2404-Readme.md`, `Ubuntu2604-Readme.md`).

- **QJS-06 [Medium] — Reproducibility is unestablished (`build.sh:9,36-44`, `qjs-wasm-build.yml:16-27`):**
  - Good controls present: pinned source SHAs and toolchain SHA-256s, fixed `-j 4`, `-ffile-prefix-map=$work=/build`, `wasm-opt --strip-debug --strip-producers`.
  - Gaps: `cmake` and `ninja` come unpinned from a rolling runner image; `$work` uses a random `mktemp -d` suffix; no `build-manifest.json` records host tool versions; and the workflow performs no rebuild-and-`cmp` determinism check (as noted in `third_party/qjs-wasm/README.md:26-28`). Also (**QJS-08 [Low]**), `build.sh:44` passes `--closed-world` to `wasm-opt`, which is a WasmGC pass not used by upstream `fastschema/qjs/Makefile:17`.
  - **Fix:** Add an optional rebuild-and-`cmp` gate to `.github/workflows/qjs-wasm-build.yml`, record `cmake`/`ninja`/`clang`/`wasm-opt` versions in an uploaded manifest, and drop `--closed-world` unless measured beneficial.

---

## 4. Missing Pieces Before Replacing the Embedded `qjs.wasm`

1. **QJS-04 [High] — Runtime wiring, functional wazero tests, and 0.18.0 error-taxonomy alignment:**
   - `internal/backend/wasm/guest.go:88-96` does not pass `QuickJSWasmBytes` to `qjs.New`, and `internal/backend/wasm/engine.go:102-130` locates `fastschema/qjs@v0.0.6/qjs.wasm` on disk instead of embedding replacement bytes.
   - Neither `build.sh` nor any wazero smoke test has been run yet: `WithStartFunctions("")` lazy WASI init on `wasi-sdk-29` (`fd_write`, `clock_time_get` via `QJS_ToEpochTime`), `env.jsFunctionProxy` roundtrips, `QJS_JSONStringify` after Patch 05, `TestEngineGuestFileSurfaceDenied`, and stack/memory limits (`qjsStackCap` vs `--stack-first` + `-z,stack-size=1048576`) are unverified at runtime.
   - `internal/backend/wasm/limits.go:72-91` and `driver_test.go` must be verified and updated for 0.18.0 runtime semantics (uncatchable OOM, catchable stack-overflow `RangeError`, WASI `JS_SetMemoryLimit` accounting).

2. **QJS-04 [High] — Engine pin test (`engine_pin_test.go`) and R-01 checks (`check-engine-versions.mjs`, `fixtures/engine-versions.json`):**
   - `internal/backend/wasm/engine.go:44,47,50-51` and `internal/backend/wasm/engine_pin_test.go:28-36,38-87,93-107,158-169` still pin `0.10.1` / `88fcbeea...` (`engine_pin_test.go:83-85` explicitly fails if `"0.18.0"` appears in the module bytes, and `:159` uses `"0.18.0"` as the `"upgraded"` WARN test case).
   - `fixtures/engine-versions.json:4-5`, `docs/ENGINE-VERSIONS.md:16,24`, `docs/ARCHITECTURE.md:23-24`, `docs/THREAT-MODEL.md`, and `docs/STATUS.md:207` (`R-01`) still reflect `0.10.1`.
   - `scripts/check-engine-versions.mjs:247-265` checks `enginePinnedVersion` and `engineDepVersionPinned == go.mod` (`v0.0.6`), but does not read the embedded WASM bytes (`engineVersionFromBinary`) or `third_party/qjs-wasm/build.sh` pin once the engine version diverges from `fastschema/qjs v0.0.6`.

3. **QJS-07 [Medium] — `NOTICE` / `docs/THIRD-PARTY.md` / `scripts/license-audit.mjs` for self-built WASM:**
   - `NOTICE:77-129` and `docs/THIRD-PARTY.md:370-371` already carry `quickjs-ng 0.18.0 — MIT` and `Unicode-3.0`, and `third_party/qjs-wasm/{LICENSE.fastschema,LICENSE.quickjs-ng}` carry both MIT texts.
   - However, `scripts/license-audit.mjs` has no coverage for `third_party/qjs-wasm/` or the `wasi-libc` and LLVM `compiler-rt` libraries statically linked from `wasi-sdk-29` into a self-built `qjs.wasm` (currently `fastschema/qjs` is audited only as an upstream Go module). Update `scripts/license-audit.mjs`, `docs/THIRD-PARTY.md`, and `NOTICE` before shipping a self-built `qjs.wasm`.
