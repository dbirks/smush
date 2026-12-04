# Independent Review: Server Engine Switch to Self-Built QuickJS-NG 0.18.0 (`afee43c`)

Reviewed against commit `afee43c624b842cc2e4fc1c96cb27440f58af033`:
- `internal/backend/wasm/{engine.go,guest.go,limits.go,driver.go,compilecache.go,response.go,engine_pin_test.go,entropy_test.go,null_exception_test.go}`
- `third_party/fastschema-qjs/*` and `PATCHES/{README,01-wasm-and-entropy.patch,02-oom-flag.patch}` diffed against `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6`
- `third_party/qjs-wasm/{build.sh,check-exports.go,exports-target.txt,README.md,LICENSE.wasi-libc,LICENSE.compiler-rt,06-export-oom-flag.patch,engine-patches/01-oom-flag.patch}` and `third_party/qjs-wasm/dist/{build-manifest.txt,SHA256SUMS,qjs-0.18.0.wasm}`
- `go.mod`, `NOTICE`, `docs/THIRD-PARTY.md`, `docs/ENGINE-VERSIONS.md`, `fixtures/engine-versions.json`, `docs/THREAT-MODEL.md`, `docs/reviews/qjs-wasm-build-review.md`
- `engines/quickjs/src/quickjs-amalgam.c` (0.18.0) and `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjswasm/*`

**Verdict:** Functional switch to self-built QuickJS-NG `0.18.0` (`8960746a...`) succeeds at the core goals (vendoring `fastschema/qjs`, fail-closed init SHA-256 verification, `crypto/rand` on WASI `ModuleConfig`, `Smush_TakeOutOfMemory` wiring, and `QJS-07` notices). However, **three High findings** remain in the OOM / async job path (an async `await` OOM hangs `js_std_await` until wall-clock timeout; a detached microtask OOM during `js_std_await` is ignored if the main promise resolves; and an OOM inside `JS_MakeError` falls back to catchable `JS_NULL`), alongside **Medium** gaps in `entropy_test.go` (tests `Math.random()`, which uses `gettimeofday`, not `random_get`), `limits.go` (substring OOM classification allows guest forgery), and stale `0.10.1` text in `docs/THREAT-MODEL.md`.

---

## Summary of Findings

| ID | Severity | Location | Summary |
|---|---|---|---|
| QJS-SW-01 | **High** | `engines/quickjs/src/quickjs-amalgam.c:33565,89855-89858`, `third_party/fastschema-qjs/{eval.go:38,value.go:527}` | Async OOM after `await` in an `async` handler leaves the promise pending while `js_std_await` consumes the exception and spins until the 5 s wall-clock timeout (`CodeTimeout`). |
| QJS-SW-02 | **High** | `third_party/fastschema-qjs/eval.go:66-90`, `engines/quickjs/src/quickjs-amalgam.c:89855-89858` | `normalizeJsValue` ignores `oom := c.TakeOutOfMemory()` when `hasException` and `value.IsError()` are false, hiding OOMs from background microtasks swallowed by `js_std_await`. |
| QJS-SW-03 | **High** | `engines/quickjs/src/quickjs-amalgam.c:19359-19364,23741-23749,32984,33565`, `internal/backend/wasm/driver.go:451-452` | When `JS_MakeError` inside `JS_ThrowOutOfMemory` itself OOMs, `JS_ThrowError2` throws `JS_NULL`, which is catchable (`JS_IsUncatchableError(JS_NULL) == false`), letting `try/catch` or `InvokeJob` hide the OOM. |
| QJS-SW-04 | **Medium** | `internal/backend/wasm/entropy_test.go:8-27`, `engines/quickjs/src/quickjs-amalgam.c:13788-13793` | `TestFreshGuestsRandomSequencesDiffer` tests `Math.random()`, which QuickJS-NG seeds from `js__gettimeofday_us()`, not WASI `random_get`; it passes even without `WithRandSource(rand.Reader)`. |
| QJS-SW-05 | **Medium** | `internal/backend/wasm/limits.go:72-90`, `internal/backend/wasm/driver.go:354,362,366,377,427,435,455` | `driver.go` never checks `errors.Is(err, qjs.ErrOutOfMemory)`; `classifyGuestFault` matches `"out of memory"` by substring, so `throw new Error("out of memory")` forges a sandbox OOM report. |
| QJS-SW-06 | **Medium** | `docs/THREAT-MODEL.md:239` | Residual-risks bullet still claims server is on `0.10.1`, vulnerable to `GHSA-m53g-qx47-3h38`, and nothing is vendored — contradicting `docs/THREAT-MODEL.md:19`. |
| QJS-SW-07 | **Low** | `internal/backend/wasm/guest.go:243,365-378,441,452`, `internal/backend/wasm/response.go:74`, `third_party/fastschema-qjs/context.go:126-131` | Non-eval calls (`ParseJSON`, `GetOwnPropertyNames`) do not reset/check `TakeOutOfMemory`; `loadBundle` ignores `evalBytes` OOM/timeout and falls back to source eval. |
| QJS-SW-08 | **Low** | `third_party/qjs-wasm/README.md:49-53`, `docs/ENGINE-VERSIONS.md:34,121,138-140`, `internal/backend/wasm/{engine.go:30,39-40,compilecache.go:177}` | Stale docs/comments (`qjs-wasm/README.md` says vendored WASM predates `Smush_TakeOutOfMemory`; `ENGINE-VERSIONS.md` still has `0.10.1` heading and `qjs.wasm` / hypothetical-build prose). |
| QJS-SW-09 | **Low** | `third_party/qjs-wasm/LICENSE.wasi-libc:1-17`, `scripts/license-audit.mjs:295`, `docs/THIRD-PARTY.md:370` | `LICENSE.wasi-libc` references `dlmalloc` (`CC0`), `musl-fts` (`BSD-3-Clause`), `LICENSE-APACHE`, `LICENSE-APACHE-LLVM` not appended there; `scopeLabel` omits server WASM. |

---

## Detailed Answers

### 1. Vendored-Binding Delta vs `third_party/fastschema-qjs/PATCHES/`
- **Modified Go files:** Applying `PATCHES/01-wasm-and-entropy.patch` and `PATCHES/02-oom-flag.patch` sequentially onto `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/{context,eval,runtime,value}.go` produces an **exact byte-for-byte match** with `third_party/fastschema-qjs/{context,eval,runtime,value}.go`. All other retained files (`collection.go`, `common.go`, `errors.go`, `functojs.go`, `go.mod`, `go.sum`, `gotojs.go`, `handle.go`, `jstogo.go`, `LICENSE`, `mem.go`, `options.go`, `proxy.go`, `README.md`, `utils.go`) are identical to upstream. **Zero undocumented code hunks.**
- **Omitted upstream files (not listed in `PATCHES/README`):** `qjs.wasm`, `qjswasm/`, `testdata/`, all 16 `*_test.go` files, `.codecov.yml`, `.github/`, `.gitignore`, `.gitmodules`, `.golangci.yml`, `.goreleaser.yaml`, `Makefile`, `test.sh`.
- **Note (QJS-SW-08):** `third_party/qjs-wasm/README.md:49-53` still says `"The currently vendored artifact predates this export"`, whereas `internal/backend/wasm/qjs-0.18.0.wasm` (matching `third_party/qjs-wasm/dist/qjs-0.18.0.wasm`, SHA-256 `8960746a...`) already exports `Smush_TakeOutOfMemory` (`third_party/qjs-wasm/exports-target.txt:94`).

### 2. Entropy Wiring (`crypto/rand.Reader`) and `entropy_test.go`
- **Wiring:** `third_party/fastschema-qjs/runtime.go:135-147` (`New`) contains the sole `InstantiateModule` call in the binding and attaches `.WithRandSource(rand.Reader)` to each fresh `wazero.NewModuleConfig()`. `createGlobalCompiledModule` (`runtime.go:36-80`) caches only `compiledQJSModule` and `cachedRuntimeConfig` (not `ModuleConfig`), so every `qjs.New` call — including `warmEngine`, `newGuestUnreported`, `probeEngineVersion` (`internal/backend/wasm/guest.go:74,88`, `engine.go:150`), `uiWirePage.startGuest` (`internal/cli/ui_cli_wire_test.go:433`), and `qjs.Pool.createNewRuntime` (`runtime.go:413`) — gets `crypto/rand.Reader`. Reused `Pool` runtimes keep their existing module (also created with `rand.Reader`), and Smush does not use `qjs.Pool`.
- **Proof gap (QJS-SW-04, Medium):** `internal/backend/wasm/entropy_test.go:8-27` (`TestFreshGuestsRandomSequencesDiffer`) only checks that two sequential guests produce different `Math.random()` sequences. In QuickJS-NG `0.18.0` (`engines/quickjs/src/quickjs-amalgam.c:13788-13793`), `JS_NewContextRaw` seeds `ctx->random_state = js__gettimeofday_us()` (wall-clock microseconds via `gettimeofday`), not `random_get`. Thus `TestFreshGuestsRandomSequencesDiffer` passes even if `WithRandSource(rand.Reader)` is removed.
  - **Fix:** Add a test that pins WASI walltime/clock to a constant (or exercises WASI `random_get` directly) to prove non-deterministic `crypto/rand` output reaches the guest.

### 3. OOM Flag Lifecycle, Forgery/Hiding, Async Jobs, and Promise Rejections
- **Lifecycle:**
  1. `JSRuntime.smush_out_of_memory` (`01-oom-flag.patch`, `06-export-oom-flag.patch`) is zero-initialized on runtime creation, set to `true` inside `JS_ThrowOutOfMemory(ctx)` (even if `JS_ThrowInternalError` fails to allocate), and read+cleared without allocating by `Smush_TakeOutOfMemory(ctx)`.
  2. Go resets the flag via `Context.TakeOutOfMemory()` (`context.go:284-286`) before `QJS_Load` (`eval.go:21`), `QJS_Eval` (`eval.go:37`), `QJS_Compile2` (`eval.go:49`), `QJS_Call` (`context.go:390`, `value.go:354`), and `js_std_await` (`value.go:526`).
  3. After return, `normalizeJsValue` (`eval.go:68-90`) consumes `oom := c.TakeOutOfMemory()`, returning `ErrOutOfMemory` when `c.HasException()` (after clearing `JS_GetException`) or `value.IsError()` is true and `oom` is set. `Context.Exception()` (`context.go:289-298`) performs the same check, and `Value.Exception()` (`value.go:395-397`) guards `v.IsNull() || v.IsUndefined()`.
- **Can a guest forge OOM?**
  - At the `qjs` / `Smush_TakeOutOfMemory` boundary: **No** (`Smush_TakeOutOfMemory` is not exposed to JS and `throw new InternalError("out of memory")` does not set `rt->smush_out_of_memory`).
  - At the backend driver boundary (**QJS-SW-05, Medium**): **Yes.** `driver.go` passes `err.Error()` to `classifyGuestFault` (`internal/backend/wasm/limits.go:72-90`) without checking `errors.Is(err, qjs.ErrOutOfMemory)`, and `limits.go:86` matches `strings.Contains(lower, "out of memory")`. A guest executing `throw new Error("out of memory")` or `Promise.reject("out of memory")` is classified identically to a real sandbox OOM. **Fix:** Check `errors.Is(err, qjs.ErrOutOfMemory)` (and typed context/exit errors) before string matching, and stop matching guest-thrown strings as infrastructure faults.
- **Can a guest hide a real OOM? What about async jobs and promise rejections?**
  - **Uncatchable OOM (`InternalError` allocated):** When `InternalError("out of memory")` succeeds, `is_uncatchable_error = 1` prevents `try/catch` (`quickjs-amalgam.c:32984`) and `js_async_function_resume` (`:33565`) from catching it synchronously.
  - **QJS-SW-01 (High) — Async OOM after `await` hangs until wall-clock timeout:** When an `async` handler hits OOM *after* an `await`, `js_async_function_resume` (`quickjs-amalgam.c:33565`) sees `JS_IsUncatchableError` is true and returns `false` **without rejecting the returned promise**. `JS_ExecutePendingJob` returns `-1`, and `js_std_await` (`:89855-89858`) calls `js_std_dump_error(ctx1)` (clearing `JS_GetException`) and loops indefinitely on the still-pending promise until wazero's 5 s `WallTime` deadline fires (`CodeTimeout`). **Fix:** Replace/patch `js_std_await` so `JS_ExecutePendingJob < 0` or `rt->smush_out_of_memory` aborts immediately and preserves the error.
  - **QJS-SW-02 (High) — Detached microtask OOM swallowed:** If a detached microtask hits OOM inside `js_std_await` while the main promise fulfills, `js_std_dump_error` clears `current_exception` and `normalizeJsValue` (`eval.go:68-90`) ignores `oom == true` because `hasException` and `value.IsError()` are both false — returning `200 OK`. **Fix:** In `normalizeJsValue`, if `oom` is true, always free `value`, clear any pending exception, and return `nil, ErrOutOfMemory`.
  - **QJS-SW-03 (High) — `JS_NULL` OOM fallback is catchable:** When `JS_MakeError` inside `JS_ThrowOutOfMemory` itself OOMs, `JS_ThrowError2` (`quickjs-amalgam.c:19360-19364`) throws `JS_NULL`. `js_set_uncatchable_error(JS_NULL, true)` (`:23744`) is a no-op, so `try/catch`, `.catch()`, or `InvokeJob`'s wrapper (`driver.go:451-452`) can catch `null` and return normally, hiding the OOM (`retryable: true` in `InvokeJob`). **Fix:** Unconditionally fail on `oom == true` in `normalizeJsValue`, and in `01-oom-flag.patch` treat `rt->smush_out_of_memory` as uncatchable in `OP_catch` / `js_async_function_resume` / `promise_reaction_job`.
  - **Promise rejections:** `JS_SetHostPromiseRejectionTracker` is commented out in `qjswasm/qjs.c:41`, so unhandled detached rejections do not abort the runtime. Returned rejected promises (including `Promise.reject(null)`) are converted by `js_std_await` (`quickjs-amalgam.c:89848-89850`) into a pending exception and handled cleanly by `normalizeJsValue` + `Value.Exception()` (`value.go:395-397`).
  - **QJS-SW-07 (Low) — Non-eval C paths and `loadBundle` fallback:** `Context.ParseJSON` (`context.go:126-131`, called in `guest.go:243,452`) and `Value.GetOwnPropertyNames` (`value.go:221`, called in `response.go:74`) do not reset/check `TakeOutOfMemory`. `loadBundle` (`guest.go:366-378`) discards an `ErrOutOfMemory`/`CodeTimeout` from `evalBytes` and falls through to `g.eval("bundle", string(p.source))`. **Fix:** Abort `loadBundle` on `ErrOutOfMemory` or `g.dead`, and check `HasException`/`TakeOutOfMemory` after `ParseJSON`/`GetOwnPropertyNames`.

### 4. Init-Time SHA-256 Check
- **Fail-closed & universal:** `internal/backend/wasm/engine.go:88-98` embeds `qjs-0.18.0.wasm` and panics in `init()` if `sha256(embeddedEngine) != enginePinnedSHA256`. `QuickJSWasmBytes()` (`engine.go:92`) returns `bytes.Clone(embeddedEngine)`. `third_party/fastschema-qjs/runtime.go:48-52` fails closed (`"QuickJSWasmBytes is required"`) if no bytes are passed. Every `qjs.New` call in the repository (`internal/backend/wasm/guest.go:90`, `internal/cli/ui_cli_wire_test.go:435`) uses `QuickJSWasmBytes()`.
- Minor cleanup (QJS-SW-08): `engine.go:30,39-40` still refers to `qjs.wasm` and `docs/research/qjs-wasm-upgrade.md`; `compilecache.go:177` still comments `"If the module bytes cannot be located on disk"`.

### 5. Licenses and Notices (`QJS-07`)
- `fastschema/qjs` MIT (`third_party/fastschema-qjs/LICENSE`), `compiler-rt` (`third_party/qjs-wasm/LICENSE.compiler-rt`, `Apache-2.0 WITH LLVM-exception` + Legacy LLVM UIUC/MIT), and `wasi-libc` (`third_party/qjs-wasm/LICENSE.wasi-libc`, `MIT AND BSD-2-Clause`) are wired into `scripts/license-audit.mjs:72-74`, reproduced in full in `NOTICE:80-700`, and listed in `docs/THIRD-PARTY.md:27,371-373`. `QJS-07` is **closed**.
- **Minor gaps (QJS-SW-09, Low):** `LICENSE.wasi-libc:3,9,13` cites `LICENSE-APACHE`, `LICENSE-APACHE-LLVM`, `dlmalloc/` (`CC0`), and `fts/musl-fts/` (`BSD-3-Clause`), which are not appended to `LICENSE.wasi-libc` (`Apache-2.0 WITH LLVM-exception` is already in `LICENSE.compiler-rt`; `dlmalloc` is CC0; `musl-fts` is BSD-3-Clause if any `fts_*` symbol were linked). `scripts/license-audit.mjs:295` (`scopeLabel`) and `docs/THIRD-PARTY.md:370` omit the server WASM binary, and `third_party/qjs-wasm/README.md:42-44` omits `LICENSE.wasi-libc` and `LICENSE.compiler-rt`.

### 6. `docs/THREAT-MODEL.md` and `docs/ENGINE-VERSIONS.md` Consistency
- `docs/ENGINE-VERSIONS.md:16,24`, `fixtures/engine-versions.json:2-5`, and `docs/THREAT-MODEL.md:19` match the code (`server 0.18.0`, `native 0.18.0`, `preview 0.12.1`).
- **Discrepancy (QJS-SW-06, Medium):** `docs/THREAT-MODEL.md:239` (Residual risks) still states that server is on `0.10.1`, exposed to `GHSA-m53g-qx47-3h38`, and `"nothing is vendored, so the engine pins and this exposure are unchanged"`. **Fix:** Update line 239 to match line 19 (server `0.18.0` mitigated; preview `0.12.1` still exposed until upgraded).
- **Discrepancy (QJS-SW-08, Low):** `docs/ENGINE-VERSIONS.md:34` heading (`0.10.1 and 0.18.0`), `:121` (`qjs.wasm`), and `:138-140` (`"may instead mean building our own WASM"`) are stale. Also `scripts/check-engine-versions.mjs:247-265` checks `enginePinnedVersion` in `engine.go` rather than reading the embedded WASM bytes directly (Go's `TestEnginePinVersion` covers the bytes).

### Status of `QJS-04` and `QJS-07` (`docs/reviews/qjs-wasm-build-review.md`)
- **`QJS-07`:** Closed.
- **`QJS-04`:** Wiring, `qjs-0.18.0.wasm` embed + SHA-256 pin, and `engine_pin_test.go` / `null_exception_test.go` landed; remains **partially open** on the async/JS_NULL/driver OOM gaps (`QJS-SW-01`, `QJS-SW-02`, `QJS-SW-03`, `QJS-SW-05`).

---

## Checks Run

- `go run third_party/qjs-wasm/check-exports.go internal/backend/wasm/qjs-0.18.0.wasm third_party/qjs-wasm/exports-target.txt`: **PASS** — `ABI OK: 127 manifest entries; memory min=20 max=none stack=1048576`
- `make test-engine`: **PASS** — `SUMMARY: 17 cases, 0 failed checks`
- `node scripts/check-engine-versions.mjs`: **FAIL (unrelated dirty-tree preview bump)** — `native 0.18.0`, `wasm 0.18.0`, `preview 0.18.0` (another worker's uncommitted `packages/preview/package.json` / `pnpm-lock.yaml` / `packages/preview/vendor/` edit caused `preview` to disagree with `fixtures/engine-versions.json` `0.12.1`).
- `node scripts/license-audit.mjs`: **FAIL (unrelated dirty-tree workflow edit)** — `license audit: 288 components ... VIOLATIONS (1): [freshness] docs/THIRD-PARTY.md is stale` (only diff is `XcodeGen` removed by another worker's uncommitted edit to `.github/workflows/apple-simulator.yml`; clean at `afee43c`).
- `flock ~/.cache/pi-orch/smush/go.lock go test -race -count=1 ./internal/backend/...`: **PASS** — `ok github.com/dbirks/smush/internal/backend 8.979s`, `ok github.com/dbirks/smush/internal/backend/oci 1.527s`, `ok github.com/dbirks/smush/internal/backend/wasm 11.911s`.

## Fixes (fix-qjs-oom-async)

- **QJS-SW-01 — fixed.** Engine patch 02 stops `js_std_await` and the wrapper's `js_std_loop` job pump when the sticky OOM flag is set, preserving the exception and flag for Go. Rebuilt by qjs-wasm-build run 47427268762 (double build, SHA-256 `d16b885d…`, ABI OK 127 entries), vendored by the orchestrator; `TestAsyncAfterAwaitOutOfMemory` now runs and passes in 0.56 s with an OOM classification, not TIMEOUT. The Go panic path still falls back to timeout if a trapped or closed module cannot expose its flag.
- **QJS-SW-02 — addressed.** Normalization consumes the OOM flag regardless of the returned value or pending exception. A detached microtask regression test exercises the successful-main-promise case.
- **QJS-SW-03 — addressed at the Go return boundary.** A caught allocation failure is rejected using the flag, including job calls; OOM problems are non-retryable. This does not prevent catchable null from continuing to execute guest code before the boundary.
- **QJS-SW-04 — addressed at the module configuration level.** The test verifies that the actual module configuration uses `crypto/rand.Reader`; QuickJS's `Math.random()` is time-seeded and there is no guest Web Crypto API in this build. The test relies on the pinned wazero configuration representation.
- **QJS-SW-05 — addressed.** OOM classification uses `errors.Is` with the binding's sentinel rather than guest message matching; the forged-message test checks the result.

### Follow-up

Rebuild and pin the WASM with engine patch 02, then run the async-after-`await` regression and verify the exported ABI. To prevent guest code from continuing after the catchable `JS_NULL` fallback, make the runtime OOM flag uncatchable in `OP_catch`, `js_async_function_resume`, and `promise_reaction_job`. A Go read after module closure cannot recover the flag.

---

## Re-review (`rereview-qjs-oom`)

Re-reviewed against `HEAD` (`a4f9e6e`, commits `7735525`, `25a4527`, `a4f9e6e`) with rebuilt server engine `internal/backend/wasm/qjs-0.18.0.wasm` (`d16b885d5f1137d7a567007b73e712972fa8b5a66d1c9ea18e39cb392e5de4c4`, `ABI OK: 127 manifest entries`) and new probe suite [rereview_oom_test.go](file:///home/david/dev/smush/internal/backend/wasm/rereview_oom_test.go).

### Disposition of `QJS-SW-01`..`05`

| ID | Status | Evidence & Notes |
|---|---|---|
| QJS-SW-01 | **closed** | Engine patch `02-await-abort-on-oom.patch` stops `js_std_loop`, `js_std_loop_once`, and `js_std_await` on `Smush_HasOutOfMemory(rt)`. `TestAsyncAfterAwaitOutOfMemory` (`oom_async_test.go`) and `TestRereviewSW01To05ClosedCases` (`invoke/async-oom-after-await`, `job/asyncOomAfterAwait`, `patch02/*` across global/`TypeModule`/`FlagAsync` + `JS_NULL` fallback) all fail in `0.02–0.34 s` with OOM rather than `CodeTimeout`. |
| QJS-SW-02 | **closed** | `normalizeJsValue` (`third_party/fastschema-qjs/eval.go:68-77`) reads `oom := c.TakeOutOfMemory()` unconditionally, frees `value` and any pending exception, and returns `ErrOutOfMemory` regardless of exception state. Verified for detached microtasks (`detached-oom`, `sync-detached-oom`, `job/detachedOom`) and promise rejection handlers (`oom-rejection-handler`, `oom-detached-rejection-handler`). |
| QJS-SW-03 | **partial** | Sync/async `try/catch` (`caught`, `/oom-jsnull-catch-return`, `patch02/*-jsnull`), `finally` (`/oom-finally`), and `toJSON()` (`/oom-tojson`) returning normally now fail with OOM via `normalizeJsValue`. However, `JS_NULL` (`quickjs-amalgam.c:19360-19364`) is still catchable in `OP_catch`, `js_async_function_resume`, and `promise_reaction_job`: a guest catching `null` continues executing JS, enabling AppDB mutation + flag wipe (**QJS-SW-10**) and `while (true) {}` misclassification as `CodeTimeout` (`Retryable: true`). |
| QJS-SW-04 | **closed** | `third_party/fastschema-qjs/runtime.go:84-86,143` extracts `NewWASIModuleConfig()` with `WithRandSource(rand.Reader)` and uses it in `New`; `entropy_test.go:12-18` verifies `randSource` directly on `NewWASIModuleConfig()`, and `check-exports.go` confirms `import wasi_snapshot_preview1.random_get` in `qjs-0.18.0.wasm`. |
| QJS-SW-05 | **closed** | `limits.go:75-98` removed substring matching for `"out of memory"` and classifies OOM solely via `errors.Is(err, qjs.ErrOutOfMemory)` (`classifyGuestError`, plus `asProblem` in `driver.go:509-511`). Verified in `TestRereviewSW01To05ClosedCases` (`forged-error`, `forged-internal-error`, `forged-reject`, `job/forgedOom`). |

### Regression & Safety Checks

- **Can a guest still hide OOM?**
  - **Catch `null` and return / `finally` / promise `.catch()` / `JSON.stringify` (`toJSON()`):** Caught by `normalizeJsValue` (`ErrOutOfMemory` -> `CodeInternal`, `Retryable: false`) **unless** the `catch`/`finally` block either calls a Go host method that resets `TakeOutOfMemory()` (**QJS-SW-10**, observed returning `200 OK` + mutating AppDB) or loops until `WallTime` (observed returning `CodeTimeout`, `Retryable: true`).
  - **`extractResponse` getters:** OOM in `headers` getter without `body` returns `200 OK` (**QJS-SW-11**).
- **Is engine patch `02-await-abort-on-oom.patch` safe?**
  - Returning `JS_EXCEPTION` from `js_std_await` without a pending exception (`rt->current_exception == JS_UNINITIALIZED`, e.g., after `js_async_function_resume` consumes `JS_NULL`) does **not** confuse Go's binding: `QJS_Eval` (`eval.c:304-308`) and `Value.Await()` (`value.go:527-529`) enter `normalizeJsValue`, which checks `oom := c.TakeOutOfMemory()` before `hasException` and frees `JS_EXCEPTION` (non-refcounted no-op). Confirmed across global, `TypeModule()`, and `FlagAsync()` in `patch02/*-jsnull`.
  - Patch 02's `JS_FreeValue(ctx, obj)` matches `js_std_await`'s move-ownership contract (`JS_PROMISE_FULFILLED`/`JS_PROMISE_REJECTED`) with no leak or UAF inside `QJS_Eval`. However, `Value.Await()` itself violates that contract for direct Go callers (**QJS-SW-12**).
- **Is OOM ever retryable in `InvokeJob`?**
  - Direct OOMs (`ErrOutOfMemory` -> `asProblem`) produce `CodeInternal` (`Retryable: false`). However, if `JS_MakeError` OOMs (`JS_NULL` fallback) and the job handler catches `null` and spins until `WallTime`, `Driver.InvokeJob` returns `httpx.Errorf(httpx.CodeTimeout, ...)` which sets `Retryable: true` (`internal/httpx/httpx.go:50`) — observed in `TestRereviewOpenRegressionProbes` (`InvokeJob jsNullCatchLoop`).

### New Findings (`QJS-SW-1x`)

| ID | Severity | Location | Summary |
|---|---|---|---|
| QJS-SW-10 | **High** | `third_party/fastschema-qjs/{context.go:390,eval.go:21,37,49,value.go:354,526}`, `internal/backend/wasm/guest.go:130-133,259,342`, `engines/quickjs/src/quickjs-amalgam.c:19360-19364` | **Catchable `JS_NULL` OOM + `Context.Invoke` flag reset allows OOM bypass (`200 OK`) and `Retryable: true` timeouts.** When `catch (e)` catches `JS_NULL` and calls `await ctx.db.set(...)`, `g.jsonArg` -> `g.stringifyJSON` -> `g.ctx.Invoke` calls `c.TakeOutOfMemory()` before `QJS_Call`, **clearing** `rt->smush_out_of_memory`; `Driver.Invoke` then commits the AppDB write and returns `200 OK` (observed in `/oom-jsnull-catch-db`). If `catch (e)` instead spins until `WallTime`, `g.takeOOMSafe()` panics on the closed wazero module and `Invoke`/`InvokeJob` return `CodeTimeout` (`Retryable: true`). **Fix:** Make `rt->smush_out_of_memory` uncatchable in `OP_catch`/`js_async_function_resume`/`promise_reaction_job` (or latch a sticky OOM state in Go `Context`/`guest` instead of discarding it on nested `Invoke`/`Eval` calls). |
| QJS-SW-11 | **Medium** | `internal/backend/wasm/{response.go:59-91,driver.go:466,guest.go:350}`, `third_party/fastschema-qjs/{value.go:221-271,285-290,598-603,handle.go:188-194}` | **`extractResponse` getters and `String()` bypass `TakeOutOfMemory()`, swallowing OOM as `200 OK` or panicking.** `v.GetPropertyStr` and `hv.GetOwnPropertyNames` never check `TakeOutOfMemory()` or `HasException()`: `/oom-headers-getter-nobody` (`response.go:74`, no `body`) returns `200 OK`; `/oom-status-getter` reports missing numeric status; `/oom-headers-getter` / `/oom-body-getter` leave a pending exception that `g.stringifyJSON` -> `Context.Invoke` strips of its OOM flag (`context.go:390`) and misreports as non-JSON-serializable. Separately, if `QJS_ToCString` OOMs in `Handle.String()`, it clears `TakeOutOfMemory()` inside `Context.Exception()` and panics (`handle.go:190`) — unrecovered in `driver.go:466` (`InvokeJob`) and `response.go:80` (`extractResponse`), and misclassified as `"json: quickjs out of memory"` in `guest.go:350`. |
| QJS-SW-12 | **Medium** | `third_party/fastschema-qjs/value.go:521-530`, `internal/backend/wasm/guest.go:435-443` | **`qjs.Value.Await()` double-frees `obj` if caller frees `v`.** `js_std_await` frees `obj` on return, but `Value.Await()` passes `v.Raw()` without `v.Clone()` or clearing `v.handle.raw`. `guest.go:435` (`defer g.freeSafe(v)`) and any caller freeing the promise after `Await()` triggers a WASM double-free trap (`QJS_FreeValue: wasm error: out of bounds memory access`, observed in `await-double-free`). Normal `g.eval` calls avoid `v.Await()` only because `QJS_Eval` awaits promises in C first. |

### Re-review Checks Run

- `go run third_party/qjs-wasm/check-exports.go internal/backend/wasm/qjs-0.18.0.wasm third_party/qjs-wasm/exports-target.txt`: **PASS** — `ABI OK: 127 manifest entries; memory min=20 max=none stack=1048576`
- `gofmt -l internal/backend/wasm/`: **PASS** (empty output)
- `go vet ./internal/backend/wasm/`: **PASS**
- `flock ~/.cache/pi-orch/smush/go.lock go test -race -count=1 ./internal/backend/wasm/`: **PASS**
- `make test-engine`: **PASS** — `SUMMARY: 17 cases, 0 failed checks`


## Fixes (fix-qjs-sw10)

- Patch 03 makes an active engine OOM bypass bytecode catch/finally unwinding, async rejection, and promise reactions; it adds no exports. The embedded module has not been rebuilt.
- The Go binding latches a consumed OOM for the context lifetime, and host callbacks reject after OOM before side effects. Response getters and string conversions propagate OOM; `Await` supplies the owned reference consumed by QuickJS.
- Regression tests cover blocked database writes, response getters and promise ownership. Catch-and-loop tests remain skipped for the embedded module with SHA-256 `d16b885d5f1137d7a567007b73e712972fa8b5a66d1c9ea18e39cb392e5de4c4`; they must pass once the engine is rebuilt with patch 03. While that old binary is in use, a catch-and-loop can still be classified as a retryable timeout because the closed module cannot expose its flag.
- Validation: backend race suite, backend and third-party vet, gofmt, engine shim tests, patch application and C syntax check passed locally. The shim tests exercise the native shim, not the rebuilt server WASM.

## Engine rebuild with patch 03 (orchestrator)

qjs-wasm-build run 47430179380 rebuilt the server engine with engine patches 01–03: double build, SHA-256
`95a02d92da1131056a49dc4ddb320bc26362465e5ace94df717853cfe925e753`, `check-exports` ABI OK with 127 entries. It is
vendored as `internal/backend/wasm/qjs-0.18.0.wasm`. The `catch-loop` probe in `TestRereviewOpenRegressionProbes` no
longer skips: catching the JS_NULL OOM and looping now ends as non-retryable OOM in 0.27 s, for both Invoke and
InvokeJob. QJS-SW-03 and QJS-SW-10 are closed at both layers.
