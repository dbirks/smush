# QuickJS-NG engine versions (R-01)

Smush executes guest JavaScript on three QuickJS-NG runtimes (ADR-0004: one engine family everywhere). They are
pinned in three different places, by three different artifacts. Since the preview vendor switch all three run
**0.18.0**; **R-01** in `docs/STATUS.md` tracks keeping them in step.

This page is the human-readable record. The machine-readable record is `fixtures/engine-versions.json`, and
`scripts/check-engine-versions.mjs` (parser tests: `scripts/check-engine-versions.test.mjs`) fails when a pin moves
without that fixture and this page moving with it. The script contains no version numbers: it reads each one back
from its source.

| Engine surface | Where the version is pinned | QuickJS-NG | Upstream release | Licence |
|---|---|---|---|---|
| Native: Apple `CQuickJS`, Android NDK, C harness, `make test-engine` | `engines/quickjs/VERSION` (`tag=`, `sha256=`), fetched and hash-checked by `scripts/fetch-quickjs.sh` into `engines/quickjs/src/` (gitignored) | **0.18.0** | <https://github.com/quickjs-ng/quickjs/releases/tag/v0.18.0> (2026-11-01) — amalgamation URL pinned in the file | MIT (engine); our shim in `engines/quickjs/shim/` is Apache-2.0 |
| Browser preview (`@smush/preview`, `packages/preview`) | `packages/preview/package.json` dependency `@jitl/quickjs-ng-wasmfile-release-sync` as `file:./vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz` (+ `quickjs-emscripten-core` `0.32.0` from npm), integrity-locked in `pnpm-lock.yaml` (sha512 of the tarball; `vendor/quickjs-emscripten/SHA256SUMS`); the engine version is read out of the installed `dist/emscripten-module.wasm` bytes | **0.18.0** | Self-built by `.github/workflows/preview-engine-build.yml` from quickjs-emscripten PR #287 head `0479295` with emsdk 5.0.1 by digest; provenance in `packages/preview/vendor/quickjs-emscripten/PREVIEW-BUILD.json` (tarball SHA-256 `1204b005…`, wasm SHA-256 `57079d16f3917aea40d5a5cbde54b6972f04691c38bff65fdbe960b121e81ac0`, 67 FFI symbols) | MIT (engine and both packages) |
| Server `wasm-js` backend | Embedded `internal/backend/wasm/qjs-0.18.0.wasm`, SHA-256 pinned in `engine.go`; vendored binding `fastschema/qjs` v0.0.6 | **0.18.0** | [Workflow run 47437193475](https://github.com/dbirks/smush/actions/runs/47437193475), commit `461716f4f380f81ffd09378751f1812919cddbca`; reproducible double build, engine patches 01-oom-flag, 02-await-abort-on-oom, 03-oom-uncatchable and 04-oom-sync-callbacks, SHA-256 `1504d309cb472ea0c3f99a9ef12865b7537d85b4afc920a864fef14db44fc426` | MIT (binding and engine); wasi-libc and compiler-rt notices in NOTICE |

What the check reads, per engine (all three must agree with `fixtures/engine-versions.json`):

```
node scripts/check-engine-versions.mjs
native  0.18.0   engines/quickjs/VERSION tag
preview 0.18.0   packages/preview/node_modules/@jitl/quickjs-ng-wasmfile-release-sync/dist/emscripten-module.wasm (via @jitl/quickjs-ng-wasmfile-release-sync@file:packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz)
wasm    0.18.0   internal/backend/wasm/engine.go enginePinnedVersion
```

The preview row is read from the engine binary itself (the version literal is its own NUL-delimited string in the
module's rodata), not from the npm version, so a distributor bumping the vendored engine without bumping its own
package version still trips the check. The installed copy under `node_modules` wins; a copy found in the vite build
output (`packages/preview/dist/assets/emscripten-module-*.wasm`) is only used when nothing is installed. The check
also cross-reads `go.mod` against `engineDepVersionPinned` and `package.json` against `pnpm-lock.yaml`, so a pin and
its lockfile cannot drift apart silently.

## What differs between 0.10.1 and 0.18.0 that matters to Smush

Between the older preview pin and the native/server pin there are ten QuickJS-NG releases
(v0.11.0 2025-10-28, v0.12.0/v0.12.1 2026-02-10/12, v0.13.0 2026-03-21, v0.14.0 2026-04-11, v0.15.0/v0.15.1
2026-05-21/06-04, v0.16.0/v0.16.1/v0.16.2 2026-07-31/08-04/08-20, v0.17.0 2026-09-18, v0.18.0 2026-11-01 —
<https://github.com/quickjs-ng/quickjs/releases>). The changes that affect how a guest behaves, or how our
containment works, are these:

* **Interrupt callback signature (0.18.0).** `JSInterruptHandler` gained a `JSContext *` first argument
  ([#1802](https://github.com/quickjs-ng/quickjs/pull/1802)). Our shim's `on_interrupt`
  (`engines/quickjs/shim/smush_engine.c`) matches 0.18.0, so the shim cannot be compiled against an older engine
  without an edit. The JS-level interrupt path the preview uses (`runtime.setInterruptHandler`,
  `packages/preview/src/vm.ts`) hides the C signature, so the guest-visible contract is the same.
* **Interrupt checks inside `Array.prototype` methods (0.16.2).**
  [#1674](https://github.com/quickjs-ng/quickjs/pull/1674) means an in-engine array loop now returns to our
  deadline callback. On 0.12.1 and 0.10.1 an array-heavy guest can keep running past the slice deadline because the
  engine never calls the interrupt handler inside those builtins. This is the sharpest behavioural divergence
  between preview and device today.
* **OOM is uncatchable (0.18.0).** `InternalError` thrown for out-of-memory can no longer be caught by guest code
  ([#1810](https://github.com/quickjs-ng/quickjs/pull/1810)); our shim maps that to `SMUSH_ERR_OOM`. At 0.12.1 and
  0.10.1 a guest can catch its own OOM and keep running, so the memory-cap path is observable differently from guest
  code.
* **Memory-limit accounting.** `JS_SetMemoryLimit` byte accounting on the WASI build was fixed in 0.17.0
  ([#1711](https://github.com/quickjs-ng/quickjs/pull/1711)) and WASI stack-overflow protection became configurable
  ([#1700](https://github.com/quickjs-ng/quickjs/pull/1700)); both are WASI-only and apply to the server but not the Emscripten preview. The preview
  lag that does apply is in the wrapper, not the engine: under Emscripten `malloc_usable_size` is not consulted for
  blocks above the 512-byte arena, so the limit only trips when the WASM heap is exhausted — measured upstream in
  <https://github.com/justjake/quickjs-emscripten/pull/287>, and quickjs-emscripten issue #271 records that
  `setMemoryLimit` bounds one allocation rather than the runtime total. Practical effect: the same 16/32 MB profile
  caps are much looser in preview than on device.
* **Error.stack shape (0.16.0).** `Error.prototype.stack` became an accessor
  ([#1536](https://github.com/quickjs-ng/quickjs/pull/1536)) instead of a plain own string property, so error text
  produced by a guest differed between preview (0.12.1, before the vendor switch) and device (0.18.0); they now match. Anything that parses guest stack
  traces should treat the string as opaque.
* **Bytecode / wire format.** Constant atoms are stored more compactly in the wire format in 0.17.0
  ([#1719](https://github.com/quickjs-ng/quickjs/pull/1719)) and malformed-bytecode handling was fixed in 0.11.0
  ([#1146](https://github.com/quickjs-ng/quickjs/pull/1146)); 0.15.0 documented the trust requirements of
  `JS_READ_OBJ_BYTECODE` ([#1484](https://github.com/quickjs-ng/quickjs/pull/1484)). Only the server `wasm-js`
  backend compiles and deserializes QuickJS bytecode (`qjs.Compile`), so only that surface can be affected by a
  wire-format change — and upstream states bytecode input is not hardened (SECURITY.md,
  [#1495](https://github.com/quickjs-ng/quickjs/pull/1495), restated in 0.18.0 by
  [#1818](https://github.com/quickjs-ng/quickjs/pull/1818)). Our own policy: the backend bytecode cache is an
  internally produced artifact; never deserialize a foreign blob.
* **Security fixes that the lagging preview engine does not have.** quickjs-ng publishes advisories at
  <https://github.com/quickjs-ng/quickjs/security/advisories> (2026-12 check). The ones whose vulnerable range
  covers the old preview (0.12.1) or former backend (0.10.1): GHSA-m53g-qx47-3h38 (critical, dense-array copy constructors,
  `< 0.14.1`, first tagged fix ships in 0.15.0), GHSA-r6vf-p8wr-4vg9 (high, `set_array_length` UAF, `< 0.14.0`),
  GHSA-52gx-967m-hxp3 (high, `ArrayBuffer.prototype.transfer` UAF, `<= 0.15.1`; preview only — the native shim
  never creates external ArrayBuffers), GHSA-3jf7-4qfx-xc2h (medium, `JSON.stringify` heap-address leak,
  `< 0.16.0`), GHSA-crgj-9jv8-xfhq and GHSA-v647-xff9-jxf7 (low UAFs, `< 0.16.0`), GHSA-rxpx-wj25-jhqq (high,
  RegExp alternation OOM → OOB write, `>= 0.15.1` with no first-patched version recorded; effectively fixed by the
  register-based RegExp engine in 0.16.0, [#1548](https://github.com/quickjs-ng/quickjs/pull/1548)). Per-advisory
  reachability analysis and the CVE-2026-3979 correction are in
  [`docs/research/quickjs-ng.md`](research/quickjs-ng.md) — guests are untrusted input on all three surfaces
  (`docs/THREAT-MODEL.md`), so the lag is a security finding, not only a cleanliness one.
* **What we do not depend on.** The guest bundles are built with esbuild `target: es2020`
  (`internal/build/bundle.go`), and the React/react-reconciler output uses only features present long before
  0.12.1 (`Map`, `WeakMap`, `Symbol`, `Array.prototype.findLast`). Newer engine features (`Object.groupBy`,
  `Array.fromAsync`, `Iterator.concat`, `using`/`DisposableStack`, `RegExp.escape`) are unreachable from our
  bundles, so no ES-feature gap forces the WASM engines up — the containment and security diffs above do.

## The parity guarantee we actually rely on

R-01 asks for identical engine *semantics where practical*, not identical *versions*. Practically, the guarantee is
carried by fixtures and conformance cases, not by version equality:

1. **One shared counter bundle, one expected render tree.** `fixtures/parity/counter/` holds a signed release
   (`signed-release.json`, `bundle.js`, `public-key.txt`) and two expected trees (`expected-tree.json`,
   `expected-tree-after-press.json`). The fixture is generated from the TS mock host
   (`scripts/gen-parity-trees.mjs`) and re-verified byte-for-byte by `internal/releases/parity_test.go`
   (`SMUSH_UPDATE_PARITY=1` regenerates). The same bundle is executed and the committed tree compared against
   `expected-tree-after-press.json` by `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/CounterParityTests.swift`
   (watchOS/iOS simulator, engine 0.18.0) and by the instrumented
   `clients/android/quickjs/src/androidTest/kotlin/com/smush/quickjs/CounterParityTest.kt` (real NDK engine, so it
   needs a device or emulator). On the JVM side, `clients/android/core/.../CounterParityTest.kt` covers the same
   fixture's signature verification and staging rather than JS execution, and
   `TestAppleCounterParityFixtureCopy` fails if the Apple resource copy drifts from `fixtures/parity/counter`.
2. **Cross-runtime engine conformance cases.** `fixtures/conformance/cases.json` names the engine-semantics cases
   (`timeout-interrupts-runaway-script` — the same case with the same title is evidenced by a Go test on the
   backend, an instrumentation test on Android and an XCTest on Apple — `cancellation-stops-inflight-work`,
   `timer-fault-reports-fatal-and-disposes`, `interrupt-disposes-engine`, `memory-budget-contained`,
   `budget-defaults-declared`) and, per runtime, the exact test ids that evidence them; `scripts/conformance-report.mjs`
   assembles the matrix (see `docs/CONFORMANCE.md`).
3. **Per-engine containment tests for the surfaces not in the shared fixture set.** The C shim harness
   (`make test-engine`, ASan+UBSan, fetched sources) covers interrupt latency and OOM on the native engine;
   `packages/preview/test/vm.test.ts` covers the preview time-slice interrupt and disposal;
   `internal/backend/wasm/driver_test.go` (`TestLoopTerminates`, `TestMemBombContained`) and
   `engine_pin_test.go` (version + SHA-256 of the embedded `qjs.wasm`) cover the backend.
   `internal/backend/wasm/fs_write_test.go` pins the backend's filesystem-denial behaviour.

Known gaps in that guarantee, stated plainly: the browser preview is not in the shared counter-fixture set (its
equivalence is covered by the VM unit tests plus the out-of-repo browser flow in `scripts/e2e-preview.sh`), the
`wasm-js` backend has no interrupt handler exposed by its binding so only the wall-clock context deadline stops a
runaway, and per `docs/research/quickjs-ng.md` the preview memory cap trips later than native's. Anything that
behaves differently on those three diffs is a real risk of preview/device divergence, which is why R-01 stays open.

## Bumping an engine

1. Change the pin only in its source: `engines/quickjs/VERSION` (native; re-run `scripts/fetch-quickjs.sh` and
   `make -C engines/quickjs/shim test` — ASan/UBSan), or `packages/preview/package.json` + `pnpm-lock.yaml`
   (preview; bump `@jitl/quickjs-ng-wasmfile-release-sync` and `quickjs-emscripten-core` together and track
   <https://github.com/justjake/quickjs-emscripten/pull/287> "Update QuickJS-NG to v0.18.0", open as of this
   writing — `0.32.0` is the npm `latest` of both packages as of 2026-12-04, so the preview lag is upstream's, not
   ours; once a release carries 0.18.x, `pnpm install --frozen-lockfile` and `pnpm --filter @smush/preview test`),
   or `go.mod` + the
   `engine*` constants in `internal/backend/wasm/engine.go` (backend; `fastschema/qjs` has released nothing since
   2025-10-28, so an upgrade may instead mean building our own WASM from the pinned amalgamation).
2. Re-run `node scripts/check-engine-versions.mjs`, then update `fixtures/engine-versions.json` (`native`,
   `preview`, `wasm`, `acceptedDrift`) and this page — including the release dates, the advisories and the parity gaps.
   Do not delete `acceptedDrift`; if the three versions converge, say so in it instead of deleting keys.
3. Re-run the shared parity fixture and the conformance evidence for the engine that moved, and update
   `docs/STATUS.md` R-01.

Related: `docs/ARCHITECTURE.md` §1 (dependency pins) and §11 (shared C shim), ADR-0004, ADR-0002 (wasm backend),
`docs/research/quickjs-ng.md` (pin currency survey), `docs/research/qjs-wasm-upgrade.md` (backend upgrade notes),
`docs/THIRD-PARTY.md` (notices), `docs/THREAT-MODEL.md`.

## Preview on 0.18.0: OOM classification

On 0.18.0 heap exhaustion is an uncatchable InternalError. A large single allocation still surfaces the readable
"out of memory" message, but gradual heap fill surfaces an exception value of `null`. `packages/preview/src/vm.ts`
classifies an opaque (`null`/`undefined`) exception as the memory-limit fatal when the runtime's C-side memory
counter (`dumpMemoryUsage`) is within max(3 MiB, 17% of the cap) of the cap. The measured gap was 2.7 MiB at a 16 MiB
cap and 5 MiB at 32 MiB. Any other opaque exception is a fatal "unreadable engine error". In both cases the VM is
disposed, because a fresh context on a runtime after an OOM can crash. Follow-up: the dev-only
`evalInIsolatedContext` has no OOM classification.
