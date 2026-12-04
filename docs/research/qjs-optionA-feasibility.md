# Option A, made concrete: building QuickJS-NG 0.18.0 as `qjs.wasm` for `fastschema/qjs`

Feasibility study for option A of `docs/research/qjs-wasm-upgrade.md` §5. Research only: **nothing in this
document was built or run** — no toolchain downloaded, no wasm produced, no repo code changed. Everything below
was read from primary sources (`gh api` against `fastschema/qjs@master`, `quickjs-ng/quickjs` at the submodule
pin and at `v0.18.0`, `WebAssembly/wasi-sdk`, `WebAssembly/wasi-libc`, `WebAssembly/binaryen`) plus the pinned
sources already vendored in this repo and the shipped `qjs.wasm` in the local Go module cache.
Upstream links are cited in §9.

## Bottom line

1. **The build is reproducible in CI, and the ABI is portable, with 6 concrete source edits.** I diffed every
   QuickJS symbol the wrapper uses (137 distinct `JS_*`/`js_*` names in 1,740 lines of C) between the submodule
   commit the shipped wasm was built from (`d01ca449`, self-reported `0.10.1`) and our native pin `v0.18.0`
   (`engines/quickjs/VERSION`). **2 hard compile breaks, 1 link/export-level break, 2 return-type changes, 1
   linkage conflict, and 1 commented-out breakage.** Everything else is unchanged, including the ABI-critical
   constants (NaN boxing, tag values, eval flags) — see §3.
2. **The blocker nobody has written down is visibility, not the C API.** quickjs-ng moved `JS_EXTERN` behind
   `BUILDING_QJS_SHARED` and set `CMAKE_C_VISIBILITY_PRESET hidden`, so on 0.18.0 the 26 upstream `JS_*` exports
   in the wrapper's `--export` block become hidden and `wasm-ld` cannot export them. The fix is the same two-line
   `target_compile_definitions(... BUILDING_QJS_SHARED)` that upstream's own WASI reactor job uses
   (`quickjs-ng CMakeLists.txt:411-412` at `v0.18.0`). Without it the link fails, and the failure mode is a wall
   of `error: unknown exported symbol` rather than anything diagnostic.
3. **wasi-sdk: the binding's README pins 20.0; the engine we want needs 29.0.** Upstream `v0.18.0` validates
   `wasi-sdk-29` in both its CI and its release job, and its WASI branch now adds `-Wl,-z,stack-size=2097152`
   (absent at our pin), which interacts with the wrapper's `--stack-first` + `--initial-memory=1310720`. Use
   wasi-sdk 29 and expect the exported memory's initial size to change — assert it, don't assume it (§5).
4. **Reproducibility is achievable to the level of "CI rebuilds the artifact and fails if the committed sha256
   moves".** GitHub's Releases API now publishes a `sha256:` `digest` for wasi-sdk-29 and binaryen assets (I read
   the values, §6), the engine tag is pinned by commit SHA, and binaryen documents its tools as deterministic. What
   is *not* reproducible today: `fastschema/qjs` has **no workflow that builds the wasm at all** (its CI is
   lint + `go test`; the artifact is produced by hand via `make build` + an unpinned `wasm-opt`), and wasi-sdk-20
   has no published digest — so a sha256 for it must be self-recorded.
5. **Corrected effort: 3–5 engineer-days**, not 4–6. The C-side port is ~40 lines across 5 files (§4); the cmake
   project-include needs 3 edits; the rest is repo plumbing (vendored tree, build script, artifact pin test, CI
   job) that mirrors things we already do (`scripts/fetch-quickjs.sh`, `internal/backend/wasm/engine_pin_test.go`).
   The wazero ≥1.12 issue-#50 patch stays as a separate ~10-line item, unchanged from the earlier doc.

## 1. What the binding builds today, exactly

Authoritative build inputs (`fastschema/qjs@master`, read 2026-12-04):

| Input | Value | Source |
|---|---|---|
| Toolchain | wasi-sdk **20.0** installed at `/opt/wasi-sdk` (README pins the exact asset `wasi-sdk-20.0-linux.tar.gz`) | `README.md:788-789` |
| Configure | `cmake -B build -DQJS_BUILD_LIBC=ON -DQJS_BUILD_CLI_WITH_MIMALLOC=OFF -DCMAKE_TOOLCHAIN_FILE=/opt/wasi-sdk/share/cmake/wasi-sdk.cmake -DCMAKE_PROJECT_INCLUDE=../qjswasm.cmake` | `Makefile:7-11` |
| Build | `make -C qjswasm/quickjs/build qjswasm -j$(nproc)`, then `cp build/qjswasm qjs.wasm`, then `wasm-opt -O3 qjs.wasm -o qjs.wasm` (in place, **unpinned binaryen**) | `Makefile:13-17` |
| Engine source | git submodule `qjswasm/quickjs` → `quickjs-ng/quickjs` @ `d01ca4491fb24ccfeccb4c7394e28a3b21fd5986` (`.gitmodules:1-3`), whose `quickjs.h:1270-1273` says 0/10/1 | `…/contents/qjswasm/quickjs?ref=master` |
| Wrapper target | `add_executable(qjswasm ../eval.c ../function.c ../helpers.c ../proxy.c ../qjs.c)` — 5 TUs, 1,408 lines of C + `qjs.h` (148) + this cmake include (184) | `qjswasm.cmake:36-42` |
| libc handling | macro `add_qjs_libc_if_needed(target)` adds `quickjs-libc.c` to the target **only when `QJS_BUILD_LIBC=OFF`**; the Makefile uses `ON`, so libc is inside `libqjs` and `target_link_libraries(qjswasm qjs)` is enough | `qjswasm.cmake:1-5,162` + `Makefile:8` |
| WASI defines/libs | `_WASI_EMULATED_PROCESS_CLOCKS`, `_WASI_EMULATED_SIGNAL`; link `-lwasi-emulated-process-clocks -lwasi-emulated-signal` | `qjswasm.cmake:15-24` |
| Visibility | `target_compile_options(qjswasm PRIVATE "-fvisibility=default")` — **wrapper TU only**, not `libqjs` | `qjswasm.cmake:158` |
| Optimisation | `CMAKE_BUILD_TYPE=Release` (FORCE), `CMAKE_INTERPROCEDURAL_OPTIMIZATION ON` (LTO), `add_compile_options(-O3 -DNDEBUG)`, `add_link_options(-O3)` | `qjswasm.cmake:177-181` |
| Link layout | `-Wl,--stack-first`, `-Wl,--initial-memory=1310720` (20 pages) | `qjswasm.cmake:183-184` |
| Exports | `target_link_options` block `qjswasm.cmake:53-156`: 100 `--export=` entries, 98 unique (dupes: `QJS_CloneValue`, `QJS_ToInt32`); `JS_Call` is present but **commented out** (`:81`) | `qjswasm.cmake:53-156` |
| Debug variant | `make build-debug` adds `-DQJS_DEBUG_RUNTIME_ADDRESS=ON` → `QJS_DEBUG_RUNTIME_ADDRESS` define enables `randomize_address_space()` (`qjs.c:24-25`, `helpers.c:12`) | `Makefile:23-27` |
| CI that builds it | **none.** `.github/workflows/` is `ci.yml` (golangci-lint + `gotestsum`) and `docker.yml` (image build). The shipped `qjs.wasm` is a hand-built, unreviewed binary. | `…/contents/.github/workflows` |

Artifact facts for the shipped module (verified locally against
`$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm`, sha256 `88fcbeea…89b7`, **1,038,767 bytes** —
the earlier doc's "2.11 MB" is wrong): 98 function exports, 1 memory export, 24 imports (1 `env` + 23
`wasi_snapshot_preview1`).

## 2. The ABI a replacement module must reproduce

Decoded from the shipped artifact, cross-checked against the cmake block:

* **98 function exports + `memory`.** Composition: **65 wrapper-defined** (`New_QJS`, `New_QJSContext`, every
  `QJS_*`, plus the three hand-rolled shims `JS_NewNull`/`JS_NewUndefined`/`JS_NewUninitialized` at
  `helpers.c:37-39` and the wrapper's own `initialize` at `qjs.c:114`), **26 upstream `JS_EXTERN` `JS_*`
  functions**, `js_std_await` (quickjs-libc), and `malloc`/`free`/`_start` from wasi-libc.
  `_start` is the only export *not* in the `--export` block (implicit for a command-module target); `JS_Call` is
  in the block only as a comment and is indeed absent from the artifact. Full list:
  `JS_AtomToValue JS_CallConstructor JS_DeleteProperty JS_FreeAtom JS_FreeCString JS_FreeContext JS_FreeValue
  JS_GetException JS_GetGlobalObject JS_GetProperty JS_GetPropertyStr JS_HasException JS_HasProperty JS_IsDate
  JS_NewArray JS_NewArrayBufferCopy JS_NewAtom JS_NewAtomUInt32 JS_NewDate JS_NewError JS_NewNull JS_NewObject
  JS_NewUndefined JS_NewUninitialized JS_SetProperty JS_SetPropertyStr JS_SetPropertyUint32 JS_Throw JS_ToBool
  JS_ToObject JS_ValueToAtom New_QJS New_QJSContext QJS_AtomToCString QJS_Call QJS_CloneValue QJS_Compile
  QJS_Compile2 QJS_CreateEvalOption QJS_CreateFunctionProxy QJS_Eval QJS_Free QJS_FreeValue QJS_GetArrayBuffer
  QJS_GetContext QJS_GetOwnPropertyNames QJS_GetPropertyUint32 QJS_GetRuntime QJS_IsArray QJS_IsBigInt QJS_IsBool
  QJS_IsConstructor QJS_IsError QJS_IsException QJS_IsFunction QJS_IsInstanceOf QJS_IsNull QJS_IsNumber
  QJS_IsObject QJS_IsPromise QJS_IsString QJS_IsSymbol QJS_IsUndefined QJS_IsUninitialized QJS_JSONStringify
  QJS_Load QJS_ModuleLoader QJS_NewArrayBufferCopy QJS_NewAtomUInt32 QJS_NewBigInt64 QJS_NewBigUint64 QJS_NewBool
  QJS_NewFloat64 QJS_NewInt32 QJS_NewInt64 QJS_NewProxyValue QJS_NewString QJS_NewUint32 QJS_Panic QJS_ParseJSON
  QJS_SetPropertyUint32 QJS_ThrowInternalError QJS_ThrowRangeError QJS_ThrowReferenceError QJS_ThrowSyntaxError
  QJS_ThrowTypeError QJS_ToCString QJS_ToEpochTime QJS_ToFloat64 QJS_ToInt32 QJS_ToInt64 QJS_ToUint32
  QJS_UpdateStackTop _start free initialize js_std_await malloc`
* **The load-bearing subset is smaller than 98.** The Go binding resolves exports lazily by name and panics on a
  miss (`runtime.go:312-317`); the names it actually invokes are 83 (`r.Call("<name>")` across the package,
  including one deliberate `"NonExistentFunction"` negative test), of which `malloc`, `free`, `New_QJS` and
  `QJS_GetContext` are mandatory at `initializeRuntime()` (`runtime.go:296-303`). `QJS_ModuleLoader` and
  `JS_CallConstructor` are exported but never called by name from Go (the former is only a C-side callback), so
  its *signature* may change without touching Go — see §3 #1.
* **Value representation is unchanged 0.10.1 → 0.18.0.** `quickjs.h` selects NaN boxing identically at both
  revisions (pinned `quickjs.h:82-84`; `v0.18.0` `quickjs.h:173-176`), so on `wasm32` a `JSValue` stays one `i64`.
  That is what pins the single host import's signature — `function.c:7` declares
  `__attribute__((import_module("env"), import_name("jsFunctionProxy"))) extern JSValue jsFunctionProxy(JSContext*,
  JSValueConst, int, JSValueConst*)`, which lowers to `i32 i64 i32 i32 -> i64`, matching the module's actual import.
  Tag values used by the wrapper (`JS_TAG_MODULE == -3`, `JS_TAG_FIRST == -9`) and all `JS_EVAL_*` constants are
  numerically identical (pinned `quickjs.h:90-95,376-392` vs `v0.18.0` `quickjs.h:181-187,449-465`).
* **String/byte transfer is `(ptr<<32)|len`** (`helpers.c:372,515,546,579,604`, read back by Go's `mem.go`) — unchanged
  by the engine bump, but see §3 #7 for the UAF inside it that vendoring lets us fix.
* **23 WASI imports** stay, because `quickjs-libc.c` is linked in; the writable-looking `path_*` surface remains a
  deny-dir-mount-only mitigation. Deleting `std`/`os`/`bjson` (a goal in the earlier doc) requires also dropping
  `quickjs-libc.c` from the link, which would remove `js_std_await`, `js_std_init_handlers`,
  `js_std_add_helpers`, `js_module_loader` and `js_load_file` — i.e. it is **not** a free win: the wrapper's
  `qjs.c:43-47`, `eval.c:22,132,217,264-306` and `helpers.c:159` all sit on that layer.

## 3. API-break list (submodule `d01ca449` → `v0.18.0`)

Wrapper line refs are `fastschema/qjs@master:qjswasm/…`; header refs are the pinned-commit and `v0.18.0`
upstream files; `engines/quickjs/src/quickjs.h` is our vendored 0.18.0 copy (identical bytes).

| # | Verdict | Wrapper call site | Pinned 0.10.1-era decl | 0.18.0 decl | Fix |
|---|---|---|---|---|---|
| 1 | **HARD: arg count** | `eval.c:217` `js_module_loader(ctx, module_name, opaque)` inside `QJS_ModuleLoader` (`eval.c:205`) | `quickjs-libc.h:59-60` 3 params | `quickjs-libc.h:59-60` `js_module_loader(JSContext*, const char*, void*, JSValueConst attributes)` (4 params) | give `QJS_ModuleLoader` a 4th `JSValueConst attributes` param and forward it; register via `JS_SetModuleLoaderFunc2` (`quickjs.h:1244-1246,1259-1263`) so attributes survive. `qjs.c:47` is the registration site. The old 3-arg `JSModuleLoaderFunc` typedef still exists (`quickjs.h:1254-1256`), so the minimal edit is to keep the typedef and pass `JS_UNDEFINED` as attributes |
| 2 | **HARD: arg count** | `helpers.c:274` `return JS_IsError(ctx, val);` | `quickjs.h:750` `bool JS_IsError(JSContext *ctx, JSValueConst val)` | `quickjs.h:842` / vendored `quickjs.h:842`, def `quickjs-amalgam.c:23726` `bool JS_IsError(JSValueConst val)` | drop `ctx` in `QJS_IsError` body; keep the exported `QJS_IsError(ctx, val)` signature so Go is untouched |
| 3 | **HARD: link/export** | the 26 upstream `JS_*` names in `qjswasm.cmake:54-152` | `quickjs.h:44` `JS_EXTERN` = `__attribute__((visibility("default")))` unconditionally on non-Windows | `quickjs.h:71-74` (vendored `quickjs.h:71-74`; amalgam `quickjs-amalgam.c:7777`): visibility attribute **only** if `BUILDING_QJS_SHARED`, and `CMakeLists.txt:8` sets `CMAKE_C_VISIBILITY_PRESET hidden` | `target_compile_definitions(qjs PRIVATE BUILDING_QJS_SHARED)` + the same on `qjswasm` — exactly upstream's reactor recipe (`CMakeLists.txt:411-412`) |
| 4 | **Linkage conflict** | `qjs.h:59` re-declares `int js__has_suffix(const char*, const char*)`; used at `eval.c:212` | `cutils.h:136` plain extern definition (in `cutils.c`) | `cutils.h:141` `static inline` decl + `cutils.h:754` `static inline` def | delete `qjs.h:59`; the header now supplies it. Left alone it is `error: static declaration follows non-static declaration` |
| 5 | Return type `void`→`int` | `proxy.c:87` `JS_SetConstructor(ctx, ctor, proto);` | `quickjs.h:1162` void | `quickjs.h:1407` `int` (0 = ok) | check it and free `ctor`/`proto` on failure — the current code silently leaks the constructor on error |
| 6 | Return type `void`→`int` | `helpers.c:137,143` `JS_SetPropertyFunctionList(...)` | `quickjs.h:1228` void | `quickjs.h:1478` `int` | check, or `(void)`; no build break |
| 7 | Latent bug, unchanged | `helpers.c:583-608` `QJS_JSONStringify` frees `ptr` (`:606`) after packing it into the returned `(ptr<<32)\|len` | — | — | upstream issue #44; unaffected by the bump, but vendoring is the only way to fix it (copy into a `js_malloc` buffer, or return a length out-param) |
| 8 | Commented-out code that would not compile as written | `helpers.c:61-98` (`QJS_TimeoutHandler`, `SetExecuteTimeout`, `QJS_InterruptHandler`), registered via `JS_SetInterruptHandler(rt, cb, opaque)` | `quickjs.h:1046` `typedef int JSInterruptHandler(JSRuntime *rt, void *opaque)` | `quickjs.h:1192` `typedef int JSInterruptHandler(JSContext *ctx, void *opaque)` | when we re-enable the deadline, the handler takes `JSContext *` first — which is what our native shim already does (`engines/quickjs/shim/smush_engine.c:22`), so one deadline story for both engines |
| 9 | Stale decl, harmless | `qjs.h:15` `JS_DeletePropertyInt64` | not declared | not declared | never called; delete for tidiness |
| 10 | Bytecode format | `QJS_Compile`/`QJS_Compile2`/`QJS_Load` | `quickjs.c:35042` `#define BC_VERSION 21` | `quickjs-amalgam.c:50984` `#define BC_VERSION 29` | not forward/back compatible. Safe for us only because `internal/backend/wasm/driver.go:38-42,179-183,199` keeps bytecode in memory and never loads a foreign blob — assert it in a test |

**Not breaks (correcting the earlier doc).** `JS_IsBigInt` is *already* the 1-arg form at the submodule pin
(`sub/quickjs.h:696`), so `helpers.c:331` compiles as-is — the 2-arg form is only at the `v0.10.1` **tag**, and the
submodule is a post-tag commit (`d01ca449`, "Add JS_NewCFunctionData2 (#1195)", 2025-10-15). That is also why the
earlier doc's "64 of 66 symbols found, two misses" undersold the risk: `js_gc` and `js_navigator_get_userAgent`
are wrapper statics (`helpers.c:108,118`), but the real break list is the arity/visibility set above. Other
checked-and-clean items: `JSCFunction`/`JSCFunctionMagic`/`JSCFunctionData` typedefs byte-identical (pinned
`quickjs.h:394-396` vs `v0.18.0` `quickjs.h:467-469`); `JS_CFUNC_DEF`/`JS_CGETSET_DEF2` macro bodies identical
(pinned `:1230,1236` vs `v0.18.0` `:1457,1463`); `JS_UpdateStackTop(JSRuntime*)` unchanged (pinned `:449` vs
`v0.18.0` `:524`), so `qjs.c:104` is fine; `js_init_module_std/os/bjson` gained only the `JS_LIBC_EXTERN` spelling
(`quickjs-libc.h:41,43,45`), so `qjs.c:8-10` compiles; `js_std_await`/`js_std_loop`/`js_std_add_helpers`/
`js_std_init_handlers`/`js_std_set_worker_new_context_func`/`js_load_file`/`js_free`/`js_module_set_import_meta`
unchanged in signature (attribute spelling only) — `qjs.h:64`'s private re-declaration of `js_std_await` still
matches; the wrapper's synthetic `navigator` does not collide with the engine (`"navigator"` appears 0 times in
either `quickjs.c`).

Behavioural deltas to expect at runtime (from the earlier doc's upstream reading, not re-verified here): OOM
becomes uncatchable (0.18.x #1810/#1814), WASI stack overflow becomes a catchable `RangeError` with a raised
`stack-size` (#1700), `JS_SetMemoryLimit` accounting is fixed for WASI (#1711), and interrupt checks land inside
`Array.prototype` methods. Each of those touches `internal/backend/wasm/limits.go` classification, so they belong
in the same change as the bump.

## 4. Patch series for the vendored wrapper

Vendor `qjswasm/{qjs.h,eval.c,function.c,helpers.c,proxy.c,qjs.c,qjswasm.cmake}` (1,740 lines total) under
`engines/quickjs/wasm/` with the upstream LICENSE and a provenance note, then apply five small patches:

1. `module-loader-attributes.patch` — `eval.c:205,217` + `qjs.c:47`: 4-arg loader, `JS_SetModuleLoaderFunc2`.
2. `js-is-error-arity.patch` — `helpers.c:274`.
3. `export-visibility.patch` — `qjswasm.cmake`: add `BUILDING_QJS_SHARED` to `qjs` and `qjswasm`; keep the export
   block otherwise identical so the ABI diff is reviewable line by line.
4. `cutils-inline.patch` — drop `qjs.h:59` (and `qjs.h:15`); for the amalgam variant also make `qjs.h:1-3`
   includes conditional (`cutils.h` does not exist as a separate header in the amalgam zip — its content is inlined
   at `quickjs-amalgam.c:198,811`).
5. `fix-json-stringify-uaf.patch` — `helpers.c:583-608`, closing issue #44 instead of working around it in
   `internal/backend/wasm/guest.go:191-193`; plus optional `interrupt-deadline.patch` (§3 #8) implementing
   `WallTime` inside the engine.

Two CMake variants, both viable:

* **A1 (recommended, upstream-supported).** Build the upstream split sources at the tag. `git checkout` of the tag
  is replaced by checkout-by-SHA (§6), no submodules needed (`test262` is the only submodule and is test-only).
  `CMAKE_PROJECT_INCLUDE=…/qjswasm.cmake` keeps working because upstream still uses that hook point; with
  `-DQJS_BUILD_LIBC=ON` the `add_qjs_libc_if_needed` macro stays a no-op (0.18.0 `CMakeLists.txt:258-262,280-283`).
* **A2 (byte-parity with the native engine).** Build from the vendored `quickjs-amalgam.c` (already sha256-pinned
  by `engines/quickjs/files.sha256`, single TU, libc content under `#ifdef QJS_BUILD_LIBC` at
  `quickjs-amalgam.c:84807`) with a hand-written ~30-line `CMakeLists.txt`. Guarantees the wasm and the iOS/watch/
  Android hosts compile the *same* engine bytes; costs us a custom build file and loses upstream's own WASI CI
  validation of that tree. Pick A1 unless the two-engine drift concern materialises; the R-01 story is satisfied
  either way because both inputs trace to `v0.18.0` = `d7215b0a`.

## 5. Build recipe (commented; **not executed**)

```bash
#!/usr/bin/env bash
# engines/quickjs/wasm/build-qjs-wasm.sh — build qjs.wasm for the wasm-js backend (option A).
# Inputs are pinned by digest; nothing here is optional. See docs/research/qjs-optionA-feasibility.md §6.
set -euo pipefail

# ---- pins (copy into engines/quickjs/wasm/VERSION) --------------------------------
QJS_TAG=v0.18.0                                   # == engines/quickjs/VERSION tag
QJS_SHA=d7215b0ad3fc2c562e8317fd9bca058fd4863804  # peel of tags/v0.18.0 (NOT the tag object)
WASI_SDK=29                                       # upstream v0.18.0 CI+release both use 29
WASI_SDK_DEB_SHA=20a5b880814adc14b93f8b14a2230e75a6174a1b77493c50e8fc00d27dcfdcb2
BINARYEN=version_133
BINARYEN_SHA=2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489

# ---- 1. toolchain: pinned release asset + sha256 check (never "latest") ---------
curl -fL --retry 3 -o "$RUNNER_TEMP/wasi.deb" \
  "https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-$WASI_SDK/wasi-sdk-$WASI_SDK.0-x86_64-linux.deb"
echo "$WASI_SDK_DEB_SHA  $RUNNER_TEMP/wasi.deb" | sha256sum -c -     # RR14-002 style: fail closed
sudo dpkg -i "$RUNNER_TEMP/wasi.deb"                                # installs to /opt/wasi-sdk, like upstream
# tar.gz alternative (no dpkg): sha256 87d1d1a2879d139cdc624b968efad3d4a97b8078cdff95e63ac88ecafd1a0171,
# extract with --strip-components=1 to /opt/wasi-sdk. /opt/wasi-sdk/bin/ contains clang + wasm-ld + llvm-nm.

# ---- 2. engine source, pinned by commit, without submodules --------------------
git -c protocol.version=2 clone --filter=blob:none https://github.com/quickjs-ng/quickjs.git qjs-src
git -C qjs-src checkout --detach "$QJS_SHA"     # == $QJS_TAG; avoids GH's digest-less auto tarballs

# ---- 3. configure: the binding's flags, with the 0.18.0 deltas -----------------
cmake -S qjs-src -B build -G Ninja \
  -DCMAKE_TOOLCHAIN_FILE=/opt/wasi-sdk/share/cmake/wasi-sdk.cmake \
  -DCMAKE_BUILD_TYPE=Release \
  -DQJS_BUILD_LIBC=ON -DQJS_BUILD_CLI_WITH_MIMALLOC=OFF \
  -DQJS_BUILD_WERROR=ON \
  -DCMAKE_PROJECT_INCLUDE="$PWD/engines/quickjs/wasm/qjswasm.cmake" \
  -DCMAKE_INTERPROCEDURAL_OPTIMIZATION=ON
# Vendored-layout gotcha: the upstream `qjswasm.cmake` adds its sources as `../eval.c`, `../helpers.c`, … i.e. it
# assumes the wrapper dir is a sibling of the engine checkout (fastschema keeps them as quickjs + qjswasm inside
# its own repo). Our layout is engines/quickjs/wasm/ + a temp checkout, so either vendor it under
# .work-qjs-wasm/quickjs/../qjswasm or patch those 5 paths to absolute; getting this wrong yields a confusing
# "no input files" clang error, not an ABI problem.
# The engine declares cmake_minimum_required(3.10) (v0.18.0 CMakeLists.txt:1): use cmake 3.31+ or pass
#   -DCMAKE_POLICY_VERSION_MINIMUM=3.10 (older cmakes reject that minimum without it). Upstream's own wasi job
#   just uses the runner's cmake.
# Preserved from the binding: Release+FORCE, -O3 -DNDEBUG, LTO, --stack-first,
#   --initial-memory=1310720, _WASI_EMULATED_PROCESS_CLOCKS/_WASI_EMULATED_SIGNAL and their -l libs,
#   the 98-name --export block.
# Changed vs the binding: BUILDING_QJS_SHARED on qjswasm AND qjs (upstream CMakeLists.txt:8,411-412 — §3 #3);
#   upstream's WASI branch now also injects -Wl,-z,stack-size=2097152 (CMakeLists.txt:176), which our
#   --initial-memory=1310720 does not cover: wasm-ld rounds the initial memory up to hold a 2 MiB stack-first
#   region. Decide explicitly — either shrink the stack to match qjsStackCap (4 MiB, guest.go:18) with
#   -DCMAKE_EXE_LINKER_FLAGS='-Wl,-z,stack-size=1048576', or accept the larger memory and add --max-memory.
#   Do not guess: read the value back in step 5 and assert it.

# ---- 4. build + post-process ---------------------------------------------------
cmake --build build --target qjswasm
cp build/qjswasm qjs.wasm.raw
tar xzf "$RUNNER_TEMP/binaryen.tar.gz"                     # sha256-verified first
bin/wasm-opt --closed-world -O3 --strip-debug --strip-producers qjs.wasm.raw -o qjs.wasm
# `--strip-producers` + a fixed input path are what make wasm-opt byte-stable; binaryen documents its tools as
# deterministic (README "All of the Binaryen tools are deterministic"), but the guarantee is per-version, hence
# the pin. Skipping wasm-opt entirely is the lower-risk option (expect ~1.5 MB vs today's 1,038,767 B: upstream's
# un-opt'd 0.18.0 WASI artifacts are 1,571,399/1,560,132 B).

# ---- 5. verify the ABI before it is trusted (mirrors upstream's own wasi job) --
for s in $(grep -o 'LINKER:--export=[A-Za-z_0-9]*' engines/quickjs/wasm/qjswasm.cmake | cut -d= -f2); do
  /opt/wasi-sdk/bin/llvm-nm --extern-only --defined-only --just-symbol-name qjs.wasm.raw \
    | grep -qx "$s" || { echo "MISSING EXPORT: $s"; exit 1; }
done
node -e 'const m=new WebAssembly.Module(require("fs").readFileSync(process.argv[1]));
 const ex=WebAssembly.Module.exports(m), im=WebAssembly.Module.imports(m);
 const f=ex.filter(e=>e.kind==="function").map(e=>e.name).sort();
 if(f.length!==98) throw new Error("expected 98 function exports, got "+f.length);
 if(ex.length!==99||!ex.some(e=>e.kind==="memory")) throw new Error("memory export changed");
 const w=im.filter(i=>i.module==="wasi_snapshot_preview1"), e=im.filter(i=>i.module==="env");
 if(w.length!==23||e.length!==1||e[0].name!=="jsFunctionProxy") throw new Error("import surface changed");
 console.log("ABI ok", f.length)' qjs.wasm
# Then a functional gate, which is the only thing that proves the no-_start + lazy-wasi-libc-init story still
# holds on wasi-sdk 29 (wasi-libc documents that it does not use constructors for environ:
# libc-bottom-half/sources/__wasilibc_initialize_environ.c:10-20, and `_start`'s __main_void is weak —
# libc-bottom-half/sources/__main_void.c:19-21 — which is why a target with no main still links):
#   go test ./internal/backend/wasm/ -run 'TestWasmArtifact'   # sha256 + qjs.New + eval 1+1 + JSON roundtrip

sha256sum qjs.wasm    # commit this into engines/quickjs/wasm/VERSION
```

## 6. CI job sketch (pinned actions) and the honest reproducibility verdict

Action SHAs are the ones already audited in `docs/research/actions-pins.md`; `permissions`/`concurrency`/
`persist-credentials` follow `linux-core.yml`.

```yaml
# .github/workflows/qjs-wasm.yml — build + verify the backend wasm artifact (option A)
name: qjs wasm artifact
on:
  pull_request:
  push: { branches: [main] }
  schedule: [{ cron: "17 3 * * 1", workflow: "." }]   # weekly rebuild; cron is UTC, see check-workflows.mjs
  workflow_dispatch:
permissions: { contents: read }
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with: { persist-credentials: false }
      - name: Pin sanity          # engine tag peel must equal the vendored amalgam's provenance
        run: |
          test "$(gh api repos/quickjs-ng/quickjs/git/ref/tags/$(cut -d= -f2 engines/quickjs/VERSION | head -1) --jq .object.sha)" \
               = "$(grep '^QJS_SHA=' engines/quickjs/wasm/VERSION | cut -d= -f2)"
      - name: Fetch wasi-sdk (digest-pinned)
        run: |
          curl -fL -o "$RUNNER_TEMP/wasi.deb" https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-29/wasi-sdk-29.0-x86_64-linux.deb
          echo "20a5b880814adc14b93f8b14a2230e75a6174a1b77493c50e8fc00d27dcfdcb2  $RUNNER_TEMP/wasi.deb" | sha256sum -c -
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with: { go-version-file: go.mod }
      - name: Build               # the §5 script, in a pinned container or with pinned cmake/ninja recorded
        run: engines/quickjs/wasm/build-qjs-wasm.sh
      - name: ABI check (98 exports, 1 memory, 24 imports)
        run: engines/quickjs/wasm/check-abi.sh qjs.wasm
      - name: Smoke through wazero   # qjs.New(QuickJSWasmBytes) + eval + JSON + a SetFunc roundtrip
        run: flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run TestWasmArtifact ./internal/backend/wasm/
      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        with: { name: qjs-wasm-0.18.0, path: engines/quickjs/wasm/qjs.wasm }
      - name: Rebuild must equal the committed artifact
        run: |
          sha256sum -c engines/quickjs/wasm/SHA256SUMS
          cp engines/quickjs/wasm/qjs.wasm /tmp/new.wasm && git checkout -- engines/quickjs/wasm/qjs.wasm
          cmp /tmp/new.wasm engines/quickjs/wasm/qjs.wasm   # "rebuild determinism" gate; fails loudly on drift
```

**Reproducibility verdict.** Yes — a GH Actions job can build this reproducibly *enough to gate a pin*, and the
missing pieces are mechanical:

* All four inputs are digest-pinnable: `quickjs-amalgam.zip` `sha256:6c05066a…` (already our native pin),
  `wasi-sdk-29.0-x86_64-linux.deb` `sha256:20a5b880…`, `-x86_64-linux.tar.gz` `sha256:87d1d1a2…`,
  `binaryen-version_133-x86_64-linux.tar.gz` `sha256:2dc9c781…` — all read today from the Releases API `digest`
  field (`gh api repos/WebAssembly/wasi-sdk/releases/tags/wasi-sdk-29 --jq '.assets[].digest'`). Note the API did
  **not** publish digests for wasi-sdk-20 (`no-digest`), so the *current* artifact's toolchain cannot be pinned
  retroactively by digest — one more reason not to stay on it. `v0.18.0`'s auto-generated source archives have no
  digest either; use the commit SHA (`d7215b0a…`), which is strictly better.
* Determinism risks that must be handled explicitly, or the rebuild gate will flap: unpinned `wasm-opt` (today's
  `Makefile:17` has no version at all), `__FILE__`/`assert` strings from a variable source path (fixed by a
  constant build dir + `-ffile-prefix-map`, and `-DNDEBUG` already kills most asserts), the runner image /
  `cmake`/`ninja` versions bleeding into link order, and any `-j` effect on LTO output. A container pinned by
  image digest removes all four at once; if we keep a matrix runner, the CI job is "assert sha equality", i.e. we
  get *detection* rather than a hermetic guarantee. Say that in `docs/ARCHITECTURE.md` §1 rather than claiming
  reproducibility we don't have.
* The gate belongs next to the existing engine pin: extend `internal/backend/wasm/engine_pin_test.go` (which today
  asserts the 0.10.1 `88fcbeea…` bytes) with the artifact's own sha256, export count and engine version string
  (`JS_GetVersion` is **not** exported today, so either add `--export=JS_GetVersion` to the block or read the
  version the wrapper already publishes as `navigator.userAgent`, `helpers.c:118-122`), and add a
  rebuild-equals-committed step to `scripts/verify.sh` behind a `SMUSH_QJS_WASM_REBUILD=1`
  opt-in (a full wasi-sdk download does not belong in every PR run; `check-engine-versions.mjs` is the model for
  "warn in PR, fail nightly").

## 7. Risks / known unknowns (each is a test, not an assumption)

1. **No-`_start` execution on wasi-sdk 29.** The binding instantiates with `WithStartFunctions("")`
   (`runtime.go:142`, and `internal/backend/wasm/guest.go:88-96` never sets `StartFunctionName`), so wasi-libc's
   `__wasm_call_ctors` never runs and the module relies on lazy init. wasi-libc documents lazy environ init
   (`__wasilibc_initialize_environ.c:10-20`) and a weak `__main_void` (`__main_void.c:19-21`, which is why a
   target with no `main` links), so this should hold — but verify with a wazero smoke test *including*
   `fd_write` to the captured stdout, `getenv`-free but `clock_time_get`-bearing paths (`QJS_ToEpochTime`), because
   an SDK bump is exactly where this would break.
2. **Memory geometry change.** `-Wl,-z,stack-size=2097152` is new vs our pin (absent at `CMakeLists-pin.txt:104-112`)
   and interacts with `--initial-memory=1310720`/`--stack-first`. Measure the initial page count and reconcile it
   with `MemoryLimit`/`qjsStackCap` before touching `internal/backend/wasm/limits.go`.
3. **`wasm-opt -O3` + `--stack-first` + LTO** may reorder the stack/heap layout; run the deep-recursion case
   (upstream issue #47 analogue) on the post-`wasm-opt` bytes, not the pre-`wasm-opt` ones.
4. **Behavioural regressions in our error taxonomy**: uncatchable OOM and catchable stack overflow change which
   guest failures become 500s vs JS errors. Expect to edit `limits.go:82-91` and `guest.go` classification.
5. **The wazero ≥1.12 wall is orthogonal and unaffected by all of this** (issue #50 / wazero PR #2511): a
   self-built module breaks on 1.12 exactly as the current one does. Keep `go.mod` at 1.11.0 and land the ~10-line
   vendored-binding patch in the same change, or this work buys us nothing on the dependency-front.
6. Nobody has run upstream's WASI CI against a *command-style wrapper* target on 0.18.0 — the reactor is a
   different target with `-mexec-model=reactor`. Our `qjswasm` path is a supported-but-untested configuration, so
   the first build is a spike: budget for cmake/link surprises beyond §3.

## 8. What this doc does not decide

Whether to do A at all (that's `docs/research/qjs-wasm-upgrade.md` §5), whether to also drop `std`/`os`/`bjson`
(§2's last bullet says it is not free), and the pin-table edits themselves. If A is approved, the file set is:
`engines/quickjs/wasm/{VERSION,SHA256SUMS,qjs.wasm,qjswasm.cmake,qjs.h,eval.c,function.c,helpers.c,proxy.c,qjs.c,build-qjs-wasm.sh,check-abi.sh,PARTIAL_LICENSE}`,
`internal/backend/wasm/{guest.go,limits.go,driver.go,engine_pin_test.go,qjs_wasm_artifact_test.go}`,
`.github/workflows/qjs-wasm.yml`, `scripts/verify.sh`, `docs/ARCHITECTURE.md` §1, `docs/THREAT-MODEL.md`,
`docs/STATUS.md`.

## 9. Commands / evidence

```
# binding build inputs
gh api "repos/fastschema/qjs/contents/Makefile?ref=master"                       # lines 7-17
gh api "repos/fastschema/qjs/contents/README.md?ref=master"                      # 788-789 wasi-sdk-20 install
gh api "repos/fastschema/qjs/contents/qjswasm?ref=master"                        # 7 files (+ submodule entry)
gh api "repos/fastschema/qjs/contents/qjswasm/qjswasm.cmake?ref=master"          # export block 53-156, flags 158-184
gh api "repos/fastschema/qjs/contents/.github/workflows?ref=master"              # only ci.yml, docker.yml → no wasm build
gh api "repos/fastschema/qjs/contents/qjswasm/quickjs?ref=master"                # submodule → d01ca449…
gh api repos/quickjs-ng/quickjs/commits/d01ca449… --jq '.commit.message,.commit.committer.date'
# engine-side decls, both revisions
gh api "repos/quickjs-ng/quickjs/contents/{quickjs.h,quickjs-libc.h,cutils.h,CMakeLists.txt}?ref=d01ca449…"   # baseline
gh api "repos/quickjs-ng/quickjs/contents/{quickjs.h,quickjs-libc.h,cutils.h,CMakeLists.txt}?ref=v0.18.0"      # target
diff -u <(...h@pin) engines/quickjs/src/quickjs.h                               # identical to our vendored 0.18.0
grep -n 'define BC_VERSION' sub/quickjs.c quickjs-amalgam.c                     # 21 vs 29
# the artifact itself (no toolchain needed)
node -e '…WebAssembly.Module.exports/imports…' $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm
  # → 98 function exports, memory:memory, 24 imports (env.jsFunctionProxy + 23 wasi_snapshot_preview1)
grep -ohE 'Call\("[A-Za-z_0-9]+"' $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/*.go   # 83 named exports
# toolchain / pin facts
gh api repos/quickjs-ng/quickjs/git/ref/tags/v0.18.0                             # → commit d7215b0a…
gh api repos/quickjs-ng/quickjs/releases/tags/v0.18.0 --jq '.assets[]|"\(.name) \(.digest)"'
gh api repos/WebAssembly/wasi-sdk/releases --jq '.[].tag_name'                   # latest is wasi-sdk-34 (2026-08-25); upstream 0.18.0 uses 29
gh api repos/WebAssembly/wasi-sdk/releases/tags/wasi-sdk-29 --jq '.assets[]|select(.name|test("x86_64-linux"))|"\(.name) \(.digest)"'
gh api repos/WebAssembly/wasi-sdk/releases/tags/wasi-sdk-20 --jq '.assets[]|"\(.name) \(.digest // \"no-digest\")"'
gh api "repos/quickjs-ng/quickjs/contents/.github/workflows/{ci,release}.yml?ref=v0.18.0"   # wasi-sdk-29, wasmtime smoke, llvm-nm export check
gh api -H 'Accept: application/vnd.github.raw+json' "repos/WebAssembly/wasi-libc/contents/libc-bottom-half/crt/crt1-command.c?ref=main"
gh api -H 'Accept: application/vnd.github.raw+json' "repos/WebAssembly/wasi-libc/contents/libc-bottom-half/sources/{__main_void.c,__wasilibc_initialize_environ.c}?ref=main"
gh api repos/WebAssembly/binaryen/releases/tags/version_133 --jq '.assets[]|select(.name|test("x86_64-linux"))|"\(.name) \(.digest)"'
gh api -H 'Accept: application/vnd.github.raw+json' "repos/WebAssembly/binaryen/contents/README.md?ref=version_125" | grep -n deterministic
```

### Corrections to `docs/research/qjs-wasm-upgrade.md`

* §3 "Symbol delta: none blocking (64 of 66)": the delta is 2 hard compile breaks (#1, #2), 1 visibility/link
  break (#3), 1 linkage conflict (#4), 2 return-type changes (#5, #6). `JS_IsBigInt` is *not* a delta at the
  actual submodule pin (post-tag).
* §1 "embedded `qjs.wasm` … 2.11 MB": it is 1,038,767 bytes (sha256 `88fcbeea…89b7` confirmed).
* §3 flags list: add `BUILDING_QJS_SHARED` (mandatory on 0.18.0) and the new upstream
  `-Wl,-z,stack-size=2097152`; note `wasm-opt` is in-place and unpinned upstream, and upstream CI never builds the
  wrapper at all.
