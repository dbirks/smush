# Getting the `wasm-js` backend onto a patched QuickJS-NG (server engine 0.10.1 → 0.18.0)

Researched 2026-12-03 against live GitHub/npm/go-module registries plus one local experiment. Research only: no
pin, no binding and no backend code was changed. Follow-up to `docs/research/quickjs-ng.md` §"Server `wasm-js`
backend" and its recommendation 3, which asked the backend owner to decide this story explicitly.
Scope: `internal/backend/wasm` (BE-02) on `github.com/fastschema/qjs` v0.0.6 + `github.com/tetratelabs/wazero`
v1.11.0 (`go.mod:8`, `go.mod:25`), contract refs `docs/ARCHITECTURE.md` §1 (pin table) and ADR-0002.

## Bottom line

1. `fastschema/qjs` is dead as a release vehicle: **v0.0.6 (2025-10-28) is still the latest release and is still
   `master`** (`master` = `461716f4`, tag `v0.0.6` peels to the same commit, 0 commits ahead). Its embedded
   `qjs.wasm` is QuickJS-NG **0.10.1** (submodule `d01ca4491`, `strings` on the module-cache artifact reports
   `0.10.1`; artifact sha256 `88fcbeea…89b7`). One co-maintainer states on the record that the project
   "is no longer maintained AFAIK" (issue #49 comment, 2026-07-17), there is **no SECURITY.md and no private
   vulnerability reporting**, and an outstanding undisclosed report from a Datadog security team (#49, opened
   2026-06-25, last maintainer-side silence since 2026-07-17, past any 90-day window) with nothing published
   as of today. Do not expect a fix for anything below.
2. **The binding already supports a caller-supplied wasm module** (`qjs.Option.QuickJSWasmBytes`), so we can swap
   the engine without touching the Go API we call — but the module must reproduce a ~98-function C ABI that lives
   in the binding's own `qjswasm/*.c` wrapper, and we would be maintaining that wrapper ourselves (see §Options).
3. **The wazero 1.12 break is not an engine problem and not a wasm-bytes problem.** It is the binding's
   global-`CompiledModule`-cache pattern colliding with the type-ID comparison that wazero 1.12 inherited from the
   typed-function-references work. I reproduced it locally: with wazero **1.11.0** every module/pattern combination
   instantiates; with **1.12.0** the binding's pattern (compile on a bare runtime, instantiate on another) fails for
   *both* the shipped 0.10.1 module *and* the official upstream 0.18.0 WASI artifact, with the self-contradictory
   `signature mismatch: i32i32_i32 != i32i32_i32`. Upstream fixed it in wazero **PR #2511 (merged 2026-07-14)** —
   **unreleased**: v1.12.0 (2026-05-29) is still the newest tag. So on stock wazero, `qjs` requires `<1.12` and
   `go.mod` stays at 1.11.0 until wazero ships #2511 or we patch the binding (a ~10-line change).
4. Reachability: at 0.10.1 the backend is exposed to the **critical** array-copy UAF and two **high** UAFs
   (guest-reachable JS builtins, verified present in the 0.10.1 source), plus the medium `JSON.stringify` heap-address
   leak and two low OOM-UAFs — but **not** CVE-2026-3979/`Iterator.concat` (the function does not exist at 0.10.1)
   and not the RegExp-alternation advisory (its range starts at 0.15.1). The earlier survey's "the server `wasm-js`
   backend inherits all of them" is one advisory too broad; corrected table in §4. Blast radius is bounded by wazero's
   linear-memory sandbox and our per-request guest, so the realistic worst case today is **in-sandbox corruption →
   caught trap / wrong response / per-request 500**, not host compromise.

**Recommendation (§5): option A — vendor the wrapper, build QuickJS-NG 0.18.0 ourselves, load it through
`QuickJSWasmBytes` — behind option B as the interim, ~0.5-day mitigation that we can ship this week.** Do not plan
around `fastschema/qjs` releasing again.

## 1. `fastschema/qjs` state and the engine inside the embedded wasm

| Question | Answer | Source |
|---|---|---|
| Latest release | `v0.0.6`, published 2025-10-28T11:59:51Z; releases list ends at v0.0.6 | `gh api repos/fastschema/qjs/releases` |
| Is `master` ahead? | No. `compare/v0.0.6...master` → `total_commits: 0`; `master` = `461716f4`, tag object peels to the same commit | `gh api …/compare`, `…/git/refs/tags` |
| Post-release activity | Only dependabot branches (incl. `go_modules/github.com/tetratelabs/wazero-1.11.0`) and `dependabot` PR #38 open since 2025-12-22 — which is what `pushed_at: 2025-12-22` reflects, not a release | `…/branches`, issue #38 |
| Engine in the shipped wasm | QuickJS-NG **0.10.1**: `qjswasm/quickjs` submodule → `d01ca4491fb24ccfeccb4c7394e28a3b21fd5986`; `strings $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm` → `0.10.1`; sha256 `88fcbeead33cca3ec8394feb0fb3eec8047ec9ac5062aba7a63799cee11989b7` | `…/contents/qjswasm/quickjs?ref=master`, local `strings`/`sha256sum` |
| How the wasm gets in | `//go:embed qjs.wasm` into `wasmBytes`, compiled once into a package-global `wazero.CompiledModule` | `runtime.go:18-20`, `createGlobalCompiledModule` |
| Maintenance signals | 25 open issues, 0 releases in 13 months, no SECURITY.md, no private-vuln reporting, unreceived report #49, open crash reports #43 (wasm out-of-bounds panic on a real bundle), #47 (deep recursion traps instead of a catchable error), #44 (use-after-free in `QJS_JSONStringify`) | repo `security/` overview, issues #43/#44/#47/#49/#50 |

`docs/research/quickjs-ng.md` already recorded the 0.10.1 finding; the new material here is that the gap has no
upstream path at all (no release, no maintainer, no disclosure channel), which changes recommendation 3 from
"decide the story" to "the binding itself is a liability".

## 2. Can we supply our own wasm? Yes — this is the ABI it must satisfy

`qjs.Option` has a supported field for it (`options.go:46` in the published v0.0.6):

```go
QuickJSWasmBytes []byte   // → createGlobalCompiledModule(ctx, closeOnDone, disableCache, cacheDir, bytes)
```

`qjs.New(qjs.Option{QuickJSWasmBytes: myWasm})` compiles *those* bytes instead of the embedded ones (upstream tests
cover it: `runtime_test.go:159`, `:240` `CustomQuickJSWasmBytesGlobalCache`, `:502` with `NewPool`). The cache key is
a hash of the bytes, so mixed modules in one process recompile rather than silently reuse. Two caveats that match
what `internal/backend/wasm/guest.go:45-47` already documents: the `wazero.RuntimeConfig` (including
`WithCloseOnContextDone`) is baked on first use, and everything else about the module is fixed by the binding
(start functions, WASI instantiation, the `env` host module, the CWD dir mount).

Our own call surface is narrower than the module's export table: `internal/backend/wasm` uses `qjs.New` +
`qjs.Option`, `qjs.Code`/`qjs.Bytecode`, `Runtime.Context`/`Close`, `Context.Eval`/`Compile`/`Global`/
`NewObject`/`NewString`/`NewArray`/`NewUndefined`/`NewNull`/`NewError`/`ParseJSON`/`SetFunc`/`SetAsyncFunc` and
`Value.*` — all of which are wrapper-level and survive an engine bump. `SetFunc`/`SetAsyncFunc` are the load-bearing
ones: they ride `QJS_CreateFunctionProxy`/`QJS_NewProxyValue` and the single host import below, so a replacement
module must keep the proxy path, not just the value helpers.

**What a replacement module must export.** The Go side resolves exports by name (`runtime.go:297-298` for
`malloc`/`free`, `:313` for the rest) and traps with a Go panic on a missing export, so the set is a hard
requirement. Authoritative list: `qjswasm/qjswasm.cmake`, the `LINKER:--export=` block plus `malloc/free/initialize`.
I dumped the actual shipped module and it matches — **98 function exports, 1 memory export**:

```
JS_AtomToValue JS_CallConstructor JS_DeleteProperty JS_FreeAtom JS_FreeCString JS_FreeContext JS_FreeValue
JS_GetException JS_GetGlobalObject JS_GetProperty JS_GetPropertyStr JS_HasException JS_HasProperty JS_IsDate
JS_NewArray JS_NewArrayBufferCopy JS_NewAtom JS_NewAtomUInt32 JS_NewDate JS_NewError JS_NewNull JS_NewObject
JS_NewUndefined JS_NewUninitialized JS_SetProperty JS_SetPropertyStr JS_SetPropertyUint32 JS_Throw JS_ToBool
JS_ToObject JS_ValueToAtom New_QJS New_QJSContext QJS_AtomToCString QJS_Call QJS_CloneValue QJS_Compile QJS_Compile2
QJS_CreateEvalOption QJS_CreateFunctionProxy QJS_Eval QJS_Free QJS_FreeValue QJS_GetArrayBuffer QJS_GetContext
QJS_GetOwnPropertyNames QJS_GetPropertyUint32 QJS_GetRuntime QJS_IsArray QJS_IsBigInt QJS_IsBool QJS_IsConstructor
QJS_IsError QJS_IsException QJS_IsFunction QJS_IsInstanceOf QJS_IsNull QJS_IsNumber QJS_IsObject QJS_IsPromise
QJS_IsString QJS_IsSymbol QJS_IsUndefined QJS_IsUninitialized QJS_JSONStringify QJS_Load QJS_ModuleLoader
QJS_NewArrayBufferCopy QJS_NewAtomUInt32 QJS_NewBigInt64 QJS_NewBigUint64 QJS_NewBool QJS_NewFloat64 QJS_NewInt32
QJS_NewInt64 QJS_NewProxyValue QJS_NewString QJS_NewUint32 QJS_Panic QJS_ParseJSON QJS_SetPropertyUint32
QJS_ThrowInternalError QJS_ThrowRangeError QJS_ThrowReferenceError QJS_ThrowSyntaxError QJS_ThrowTypeError
QJS_ToCString QJS_ToEpochTime QJS_ToFloat64 QJS_ToInt32 QJS_ToInt64 QJS_ToUint32 QJS_UpdateStackTop
_start free initialize js_std_await malloc
```

The ABI these exports speak (from `qjswasm/qjs.h`, `helpers.c`, `eval.c`, `proxy.c`):

* **Values are opaque `uint64` handles**, not `JSValue` structs. `New_QJS(memLimit, gcThreshold, maxStackSize, …)`
  → runtime handle, `New_QJSContext` → context handle; `QJS_*` helpers take the context handle first.
* **Strings/bytes cross as packed pointers**: `uint64_t = (ptr << 32) | len` returned by `QJS_NewString`,
  `QJS_ToCString`, `QJS_JSONStringify`, `QJS_GetArrayBuffer`; the Go side reads them through `mem.go`. This is the
  interface that makes issue #44's UAF observable in Go — `QJS_JSONStringify` frees the C string before returning
  the pointer (`helpers.c:583-608`), which is exactly why `internal/backend/wasm/guest.go:156-158` caches
  `JSON.stringify` and avoids `qjs.Value.JSONStringify`.
* **One host import**: `env.jsFunctionProxy`, signature `i32 i64 i32 i32 -> i64` (context ptr, proxy handle, argc,
  argv ptr). Registered in `New()` via `WithFunc(option.ProxyFunction)`; the module registers `QJS_PROXY_VALUE`
  class functions through `QJS_CreateFunctionProxy`/`QJS_NewProxyValue`. Everything our guest exposes
  (`smush.db.get/set/delete/list`, `smush.log`, `ctx.fetch`-style callbacks) rides this single host function.
* **23 WASI p1 imports**: `args_get args_sizes_get clock_time_get environ_get environ_sizes_get fd_close
  fd_fdstat_get fd_fdstat_set_flags fd_prestat_dir_name fd_prestat_get fd_read fd_readdir fd_seek fd_write
  path_create_directory path_filestat_get path_filestat_set_times path_open path_remove_directory path_rename
  path_unlink_file poll_oneoff proc_exit`. These come from `quickjs-libc.c` and are unavoidable while the std/os
  modules are linked — hence the deny-dir mount (`driver.go:118-121`) and the `proc_exit` classifier
  (`limits.go:82-86`). Note `path_create_directory`, `path_rename`, `path_unlink_file`, `path_filestat_set_times`
  are in there: the guest's `import("qjs:os")` really does see a writable-looking FS API, denied only because the
  mounted directory does not exist.
* `initialize` (exported) and `_start` are the C startup; the binding suppresses them with
  `WithStartFunctions(StartFunctionName)` where the default `StartFunctionName` is `""`.

A self-built module must also keep `memory` exported and single, `malloc`/`free` callable from the host (the Go
side allocates guest-visible buffers), and `-mexec-model` command-style with `_start` present but inert.

## 3. Build recipe, and the wazero question

### The recipe (from the binding's own files, plus upstream)

`fastschema/qjs` `Makefile` (`make build`) + README §Building from Source:

```bash
git clone --recursive https://github.com/fastschema/qjs.git && cd qjs
curl -L https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-20/wasi-sdk-20.0-linux.tar.gz | tar xz
sudo mv wasi-sdk-20.0 /opt/wasi-sdk            # README pins wasi-sdk 20.0, at exactly this path
cmake -B build -DQJS_BUILD_LIBC=ON -DQJS_BUILD_CLI_WITH_MIMALLOC=OFF \
      -DCMAKE_TOOLCHAIN_FILE=/opt/wasi-sdk/share/cmake/wasi-sdk.cmake \
      -DCMAKE_PROJECT_INCLUDE=../qjswasm.cmake   # adds the qjswasm target + the --export block
make -C build qjswasm -j"$(nproc)"
cp build/qjswasm ../qjs.wasm && wasm-opt -O3 qjs.wasm -o qjs.wasm   # binaryen, in-place
```

Flags baked into `qjswasm.cmake` that must be preserved for behavioural parity: `-fvisibility=default` on the
wrapper target, `CMAKE_BUILD_TYPE=Release`, `CMAKE_INTERPROCEDURAL_OPTIMIZATION ON` (LTO), `-O3 -DNDEBUG`,
`-Wl,--stack-first` (so stack overflow traps as an OOB access instead of corrupting the heap — the mechanism behind
issue #47), `-Wl,--initial-memory=1310720`, and for WASI: `_WASI_EMULATED_PROCESS_CLOCKS`,
`_WASI_EMULATED_SIGNAL`, `-lwasi-emulated-process-clocks -lwasi-emulated-signal`.

Porting that wrapper from 0.10.1 to **0.18.0** (our native pin, `engines/quickjs/VERSION`):

* **Symbol delta: none blocking.** I checked every upstream symbol used by `qjswasm/*.c`
  (64 of 66) against our pinned `engines/quickjs/src/quickjs-amalgam.c` (`QJS_VERSION_MAJOR/MINOR` = 0/18): the two
  misses, `js_gc` and `js_navigator_get_userAgent`, are the wrapper's own `static` functions (`helpers.c:108,118`).
* **Interrupt handler signature.** `JSInterruptHandler` takes `JSContext *` first as of 0.18.0 (upstream #1802;
  `quickjs-amalgam.c:8897`), and the wrapper's timeout code is **commented out** (`helpers.c:82-98`, and
  `MaxExecutionTime` is ignored upstream — issue #27). Re-enabling it is the single biggest functional win: the
  backend then interrupts at the next engine check instead of being killed by a wazero context deadline that closes
  the whole module, and inherits 0.16.2's interrupt checks inside `Array.prototype` methods. Our native shim
  (`engines/quickjs/shim/smush_engine.c:22`) already matches the 0.18.0 signature, so both engines can share one
  deadline story.
* **Visibility/export check.** From 0.16.0 the C API is marked `JS_EXTERN` = `__attribute__((visibility("default")))`
  only when `BUILDING_QJS_SHARED` is defined (`quickjs-amalgam.c:7776`, upstream #1804). Add
  `-DBUILDING_QJS_SHARED` to the `qjs` library target and verify exports with
  `llvm-nm --extern-only --defined-only --just-symbol-name` the way upstream's own WASI CI job does.
* **Link delta.** 0.18.0's CMake only creates the separate `qjs-libc` static target when `QJS_BUILD_LIBC=OFF`
  (`CMakeLists.txt:339-343`); with `ON`, `quickjs-libc.c` is inside `qjs`, so `target_link_libraries(qjswasm qjs)`
  stays correct — but `add_qjs_libc_if_needed` in the wrapper's include file must keep matching that condition.
* **Bytecode is not forward compatible.** `QJS_Compile`/`QJS_Load` speak the 0.18.0 bytecode format. Harmless for us
  because `internal/backend/wasm` keeps compiled bytecode only in the in-memory `prepared` map
  (`driver.go:38-42,179-183`, dropped on `Stop`/`delete`), never on disk, and never deserializes a blob it did not
  produce. Still worth an explicit "bytecode format version == engine version" assertion in the driver.
* **Toolchain version.** fastschema's README pins wasi-sdk **20.0**; upstream 0.18.0's own CI and release job use
  wasi-sdk **29.0** (`ci.yml` job `wasi`, `release.yml` job `wasi`, `…/wasi-sdk-29/wasi-sdk-29.0-x86_64-linux.deb`),
  and `aperturerobotics/go-quickjs-wasi-reactor` records `WasiSDKVersion = "29"` for the same engine generation.
  Recommend wasi-sdk 29 + a pinned binaryen for `wasm-opt`, run in a Dockerfile with both versions pinned, not on a
  developer machine — otherwise the artifact is not reproducible and the pin in §1 of ARCHITECTURE is meaningless.

### Would that module also run on wazero 1.12? Yes, if the binding stops caching the compiled module

The upstream issue trail, exactly:

* fastschema/qjs **issue #50** "Fix instantiation failure with wazero >= v1.12 (cross-runtime CompiledModule
  reuse)", opened 2026-07-02 by a contributor who bisected it: v1.9.0–v1.11.0 fine, v1.12.0 breaks every
  `qjs.New()`. Root cause as filed: `CompileModule` bakes per-store `FunctionTypeID`s into the cached
  `CompiledModule`; ≤1.11 compared import signatures *structurally*, 1.12 compares the numeric IDs, so the
  throwaway compile-time store's numbering no longer matches the live store's — hence an error message showing two
  *identical* signatures.
* The wazero-side regression came from **PR #2497** "feat: typed function references spec" (merged 2026-05-28,
  released in **v1.12.0**, 2026-05-29) and was fixed by **PR #2511** "fix: store should recompute type IDs at
  instantiation time" (merged **2026-07-14**, `236c2458`). **No release contains it**: `releases/latest` is still
  v1.12.0 and the tag list ends at v1.12.0. The fastschema thread's own follow-up comment says so: "the issue was
  actually a regression caused by wazero, and it has already been fixed upstream" — pointing at that commit.
* Neighbouring datapoint: `aperturerobotics/go-quickjs-wasi-reactor/wazero-quickjs` requires wazero v1.12.0 **with a
  `replace` to their own wazero fork**, i.e. the same wall.

Local experiment (this is the one thing I ran rather than read; scratch dir, no repo changes):
driver that mirrors the binding's two module-config knobs (`WithCloseOnContextDone(true)`, WASI p1 host module,
`env.jsFunctionProxy` host export with the real signature, dir mount at `/`, `WithStartFunctions("")`) against
(a) the shipped `qjs.wasm` v0.0.6/0.10.1 and (b) the **official upstream v0.18.0 `qjs-wasi-reactor.wasm`**
(sha256 `8afa5d73…16678`, matches the release-notes checksum), compiled two ways:

| wazero | module | compile+instantiate on the same runtime | binding's pattern: compile on a bare runtime, instantiate on another |
|---|---|---|---|
| v1.11.0 | qjs.wasm 0.10.1 | OK | OK |
| v1.11.0 | upstream 0.18.0 WASI reactor | OK | OK |
| v1.12.0 | qjs.wasm 0.10.1 | OK | FAIL `import func[wasi_snapshot_preview1.args_get]: signature mismatch: i32i32_i32 != i32i32_i32` |
| v1.12.0 | upstream 0.18.0 WASI reactor | OK | FAIL `… environ_get: signature mismatch: i32i32_i32 != i32i32_i32` |

Read three things off it: (i) the 1.12 failure is reproduced and is pattern-dependent, module-independent — a
self-built 0.18.0 module would break on 1.12 exactly as 0.10.1 does today; (ii) compiling on the instantiating
runtime works on both versions, which is precisely issue #50's proposed patch, so the fix on our side is ~10 lines
in a vendored copy of the binding (or keeping the 1.11 pin until wazero tags a release with #2511); (iii) a
quickjs-ng WASI build of the 0.18.0 generation carries no wasm proposal that wazero 1.11 cannot decode/instantiate
(no GC, tail-call or exception-handling in the output), so the build itself is not a compatibility risk.
Caveat: I validated decode + instantiate + import resolution, not execution of a guest bundle — the reactor's ABI is
not the fastschema ABI, so running real JS through the upstream artifact was out of scope here.

## 4. Which advisories are actually reachable in this backend

Guest code here is untrusted (BE-02, docs/THREAT-MODEL.md), it runs as **source and as engine bytecode**, and the
handler exposes only `smush.db.*` + `smush.log` to JS (`guest.go:179-260`), with `std`/`os`/`bjson`/timer globals
deleted at lockdown (`guest.go:145-152`) while `import("qjs:os")` still resolves into WASI behind a deny-dir mount.

| Advisory (severity) | Published range | Present at 0.10.1? | Reachable from a sandboxed handler? |
|---|---|---|---|
| GHSA-m53g-qx47-3h38 (critical, cvss 9.4) array-copy UAF via `toReversed`/`toSorted`/`toSpliced`/`with` | < 0.14.1, fixed in 0.15.0 | **Yes** — `js_array_toReversed/toSorted/toSpliced` defined and registered unconditionally (`quickjs.c` @ v0.10.1, lines 40853/41422/41018, table 42469-42474) | **Yes.** Plain ES2023 array methods, no host API needed. Highest-priority exposure of the three runtime surfaces. |
| GHSA-r6vf-p8wr-4vg9 (high, 7.8) `set_array_length` UAF | < 0.14.0 | **Yes** — `set_array_length` present | **Yes.** shrink→grow `Array.length` + `push` is a 4-line guest. |
| GHSA-52gx-967m-hxp3 (high, 7.7) `js_array_buffer_transfer` UAF on external buffers | <= 0.15.1 | **Yes** — `js_array_buffer_transfer` + both `transfer`/`transferToFixedLength` registrations (53849-54061) | **Probably, differently from preview.** The advisory's precondition is an *external* buffer (`JS_NewArrayBuffer` with a host pointer); this binding only ever creates buffers with `JS_NewArrayBufferCopy` (internal) and `ctx.NewBytes`, so the published trigger is unlikely — but the range says vulnerable, so treat as unproven-not-exploitable rather than safe. |
| GHSA-3jf7-4qfx-xc2h (medium) `JSON.stringify` rope leak of a heap address | < 0.16.0 | **Yes** | **Yes, and on our own hot path** — `stringifyJSON` calls native `JSON.stringify` on every response (`guest.go:156-158,283`). Leaks a linear-memory address to the guest; useful as a KASLR-bypass step for the two UAFs above rather than a bug in itself. |
| GHSA-crgj-9jv8-xfhq (low) promise reject-function OOM UAF | < 0.16.0 | **Yes** | **Yes, more than on 0.18.0**: at 0.10.1 an OOM is a catchable JS error, so a guest can deliberately drive the engine into allocation failure and continue (0.18.0 made OOM uncatchable, #1810/#1814). Our `MemoryLimit` (`guest.go:57`; 32 MiB ceiling by default, `internal/backend/driver.go:64`, 4 MiB during `Prepare`) is the trigger it needs. Note also that on a WASI build predating 0.17.0's #1711, `JS_SetMemoryLimit` accounting is known to be wrong, so the cap is looser than it looks. |
| GHSA-v647-xff9-jxf7 (low) CallSite insertion OOM UAF | < 0.16.0 | **Yes** (`prepareStackTrace` present, 3 sites) | Marginal, same OOM-dependency as the row above. |
| GHSA-gr63-2w3v-w2gp / CVE-2026-3979 `js_iterator_concat_return` UAF | <= 0.12.1, fixed `daab4ad`, first tag v0.14.0 | **No** — 0 occurrences of `js_iterator_concat_return` at v0.10.1, 2 at v0.12.1: the feature post-dates our engine | Not reachable. **Correction to `docs/research/quickjs-ng.md`**, which says the backend "inherits all of them". |
| GHSA-rxpx-wj25-jhqq (high) RegExp alternation OOM → heap OOB write | `>= 0.15.1`, no first-patched recorded | **Out of range** — and `re_parse_disjunction` (the 0.16+ register compiler) does not exist at 0.10.1 | Not applicable as published; unverified whether the older bf-compiler has an analogous path. Same "ask upstream" follow-up the earlier doc filed. |
| GHSA-9wv5-5cgr-grj6 / jp52-chwg-2p9p / wm7w-r6qf-3c9w | <= 0.8.0 | No | No (already covered by the pin). |
| upstream issue #1902 items 1-2 (`JS_ReadObject`/`JS_WriteObject` not hardened; closed as out of scope in #1940) | n/a | Applies | **Applies here and only here** — `driver.go:199` compiles bundles to bytecode and `guest.go:119-125` deserializes it. Today the input is always self-produced (in-memory `prepared` cache), which is the mitigation `docs/research/quickjs-ng.md` option (b) asks for; it must stay that way, and item 3/4 (`for await using`, captured-var truncation) apply too, reachable from *source*. |
| fastschema/qjs #44 (`QJS_JSONStringify` UAF in the *binding*, not the engine) | v0.0.6 / master | n/a | **Yes, and already worked around** (`guest.go:156-158`). Vendoring the wrapper is the only way to actually fix it. |
| fastschema/qjs #47/#43 (deep recursion → `out of bounds memory access` trap; panic on real bundles) | v0.0.6 | n/a | **Yes.** `--stack-first` + the 4 MiB `qjsStackCap` (`guest.go:18`) make this a deterministic trap; we classify it to a 500 (`limits.go:87-91`) after `recover()` at every qjs call site. 0.18.0's WASI stack protection (#1700) plus a raised `--stack-size` turns it into a catchable `RangeError` inside the guest instead of a dead module. |

Containment, because it is what makes the above tolerable for a week but not for a quarter: every write an
engine bug performs is inside the module's linear memory (wazero bounds-checks `store`/`load`, and the guest has no
`memory.replicate`-style host helpers), the guest is constructed per invocation
(`driver.go:318` `newGuest` + `defer g.close()`, plus per-app `smush.db` closures), and the only host-reachable
function is `env.jsFunctionProxy` bound to that one app's own privileges. So the realistic outcome of an exploited
engine UAF here is a trapped/dead guest, a wrong response body, or a per-request 500 — not host memory disclosure
and not cross-app access. What it does *not* protect: availability of that one app's handler (a trap-heavy guest can
burn its own concurrency slots, `MaxConcurrent`), and any future change that pools or reuses guests across
tenants, which would turn this containment argument into a load-bearing invariant and deserves a test.

## 5. Options, with effort

Effort is in engineer-days for someone who has not seen this code before, including tests and a review pass; "risk"
is the risk of the work, not of the status quo.

| Option | What | Effort | Risk / notes |
|---|---|---|---|
| **B (interim, now)** | Stay on 0.10.1. Add a startup/test assertion that the embedded wasm reports engine `0.10.1` and matches sha256 `88fcbeea…`; assert in a test that `import("qjs:os")`/`std`/`bjson` cannot touch host data through the deny mount; add the backend row + the corrected reachability table to `docs/THREAT-MODEL.md` and record the deviation from R-01 in `docs/STATUS.md` | **0.5–1 d** | Low. Does not close anything; it makes the exposure loud and non-silent, and catches a silent dependency swap. |
| **A (recommended)** | Vendor the wrapper (MIT; `qjswasm/*.c` = 1,408 lines of C, `qjs.h` 148, `qjswasm.cmake` 5.7 KB), point it at the pinned QuickJS-NG 0.18.0 amalgam already in `engines/quickjs/src/`, build `qjs.wasm` reproducibly in Docker (wasi-sdk 29 + pinned binaryen), load via `qjs.Option.QuickJSWasmBytes`, and patch the vendored Go binding's module cache (issue #50) so wazero ≥1.12 stops being a trap | **4–6 d** (build+ABI port 2–3 d; limits/interrupt wiring + tests 1–1.5 d; CI artifact, checksum pin, docs 1 d) | Medium, and it is the only option that fixes rather than documents. Payoffs: engine parity with native (0.18.0, all published advisories patched), real in-engine interrupt deadlines instead of a wall-clock module kill, correct WASI memory-limit accounting (#1711), catchable stack overflow (#1700), and the ability to delete the `qjs:os`/`std`/`bjson` registrations and the `QJS_JSONStringify` helper outright — closing the ADR-0002 "cannot unregister" gap that our lockdown cannot reach. Cost: we own a fork of an unmaintained wrapper (~1.6 k lines of C + one cmake include, MIT, essentially what we already run today). |
| **C** | Replace the binding with `github.com/aperturerobotics/go-quickjs-wasi-reactor` (+`wazero-quickjs`): upstream reactor ABI, engine 0.17.0, wasi-sdk 29 build script + patches (incl. an interrupt-budget patch), active as of 2026-11-25 | **8–12 d** | Higher than it looks: the reactor exports the *raw* C API, so there is no `env.jsFunctionProxy` equivalent — our `smush.db.*` / `log` / async-bridge layer (`guest.go`, 452 lines of that glue) gets rewritten against a JSValue-as-u64 ABI, and it currently pins a forked wazero. Engine 0.17.0 ≠ 0.18.0, single maintainer, 16 stars. Reasonable to revisit if we ever want the re-entrant event loop (`js_std_loop_once`/`js_std_poll_io`, upstream #1308) for real timers. |
| **D** | Kill the `wasm-js` backend kind: make the server backend run the same source-eval path as native, or restrict BE-02 to first-party bundles, and record it | **3–5 d** (mostly elsewhere in the product) | Politically larger than technically. Removes the only bytecode-loading surface, which is the one exposure that has *no* upstream fix path (#1902/#1940). |
| ~~E~~ | Wait for `fastschema/qjs` v0.0.7 | — | Not available: v0.0.6 *is* master, no SECURITY.md, "no longer maintained" on the record, and an unreceived security report. Do not plan on it. |

Sequence I would run: B this week (it is cheap and it is what makes A's absence visible); A as the backend owner's
next sizable task, with the vendored build wired into `make verify` via a checksum assertion before any pin table
row changes; then re-measure the deadline paths (`WallTime`, `MemoryBytes`) and revisit the §1 pin table row and
`docs/THREAT-MODEL.md` together. Keep the wazero `v1.11.0` requirement in `go.mod` until either A lands with the
#50 patch or wazero tags a release after `236c2458` — a Dependabot bump to ≥1.12 without one of those is a
guaranteed boot failure of every backend invocation, and it should get a smoke test (`qjs.New` on the first
invocation) so the failure is caught in CI rather than in production.

## Commands / evidence

```
gh api repos/fastschema/qjs/releases | …/tags | …/branches | …/compare/v0.0.6...master
gh api repos/fastschema/qjs/contents/{Makefile,.gitmodules,go.mod,options.go,runtime.go,qjswasm/qjswasm.cmake}   # ?ref=master
gh api repos/fastschema/qjs/contents/qjswasm/quickjs?ref=master          # submodule -> d01ca449 (0.10.1)
gh api "repos/fastschema/qjs/issues?state=open"                          # #31 #35 #43 #44 #45 #46 #47 #49 #50 #51
gh api repos/fastschema/qjs/issues/{50,49,44,35,45,31}  (+ their comments)
gh api /repos/quickjs-ng/quickjs/security-advisories                     # 10 advisories, ranges quoted in §4
gh api repos/wazero/wazero/pulls/2511  /pulls/2497  /releases  /tags
gh api repos/quickjs-ng/quickjs/contents/{CMakeLists.txt,.github/workflows/{ci,release}.yml}?ref=v0.18.0
gh api repos/quickjs-ng/quickjs/contents/CMakeLists.txt?ref=v0.10.1      # qjs-libc / add_* target delta
gh api repos/aperturerobotics/go-quickjs-wasi-reactor/contents/{version.go,update-quickjs.bash,patches/…}
strings $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$'   # 0.10.1
sha256sum $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm # 88fcbeea…89b7
node -e '…WebAssembly.Module.imports/exports…'                           # 24 imports (23 wasi + env.jsFunctionProxy), 98 function exports
curl -L https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/qjs-wasi-reactor.wasm   # sha256 8afa5d73…16678 = release notes
go run (scratch module, wazero v1.11.0 and v1.12.0): same-runtime / cross-runtime / binding-pattern instantiate  # §3 table
grep -n 'wazero\|qjs\.' go.mod internal/backend/wasm/*.go ; sed -n '40,70p;130,170p' internal/backend/wasm/guest.go
grep -n 'prepared\|newGuest\|denyDir' internal/backend/wasm/driver.go ; sed -n '60,100p' internal/backend/wasm/limits.go
```
