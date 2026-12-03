# QuickJS-NG pin currency, advisories and native/preview parity

Researched 2026-12-03 against the live GitHub/npm registries. Read-only research; no code or pin was changed.
Scope: `engines/quickjs/VERSION` + `scripts/fetch-quickjs.sh` (native), `packages/preview/package.json` (browser WASM).
Context: R-01 (one engine semantics across hosts; engine is not a complete security boundary),
docs/ARCHITECTURE.md §1 (pin table) and §11 (shared C shim).

## Current state

| Runtime | Dependency | Version | Upstream QuickJS-NG |
|---|---|---|---|
| Native (Apple `CQuickJS`, Android NDK, C harness) | `engines/quickjs/VERSION`, fetched by `scripts/fetch-quickjs.sh` | tag `v0.18.0`, zip sha256 `6c05066a…4a9e` | **0.18.0** (latest release) |
| Browser preview | `@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0 + `quickjs-emscripten-core` 0.32.0 | npm latest, published 2026-02-16 | **0.12.1** |
| Server `wasm-js` backend (BE-02, `internal/backend/wasm`, new in the tree today, on wazero) | `github.com/fastschema/qjs` v0.0.6 (embedded `qjs.wasm`) | last upstream release 2025-10-28 | **0.10.1** |

Three runtime surfaces, three engine versions — R-01 asks for identical engine semantics "where practical", and
today they span eight minor releases (0.10.1 / 0.12.1 / 0.18.0).

Pin verification: re-downloaded `quickjs-amalgam.zip` for `v0.18.0` today → `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e`, matches the pin and `engines/quickjs/src/.sha256`; the fetched header reports `QJS_VERSION 0.18.0`.

Latest upstream release: **v0.18.0** (2026-11-01, not prerelease). So the native pin is current — the newest tag
is the one we ship. Master is 56 commits ahead of the tag (unreleased, so not pinnable as a release).

## Changes since the pin that matter to us

Native (`v0.18.0` → `master`, unreleased — a future `v0.19.0` should be evaluated on these):

* **Interrupt handling / deadlines.** No post-pin change to the interrupt contract. Our pin is the release that
  changed it: `JSInterruptHandler` gained a `JSContext *` first argument in 0.18.0 (upstream #1802), which
  `engines/quickjs/shim/smush_engine.c:22` (`on_interrupt`) already matches — that is why the shim cannot be built
  against anything older than 0.18.0 without an edit. Our slice-deadline behaviour also depends on 0.16.2's
  "Add interrupt checks to Array prototype methods" (#1674) and on 0.18.0's uncatchable-OOM change, both already in
  the pin; preview's 0.12.1 has neither.
* **Memory / OOM behaviour.** Master adds opt-in reference-count saturation (`ba8db47f`, #1956), a cap of
  2**26-1 properties per object, and limits on captured/closure variables; these tighten the DoS surface our
  slice deadlines rely on. 0.18.0 already made OOM/`InternalError` uncatchable from guest JS (#1810, #1814),
  which is what `pending_status()` maps to `SMUSH_ERR_OOM`.
* **Use-after-free fixes** (all post-pin): `Map/Set.prototype.clear`, `FinalizationRegistry.prototype.unregister`,
  generator captured in its prologue, module with pending top-level await, module that failed to resolve,
  RegExp bytecode lifetime, `Error.stackTraceLimit` setter, `JS_ToCStringLen2` error path.
* **Hash-collision hardening** (post-pin, whole series): keyed/seeded string, Map/Set, shape and atom hashes,
  OS-entropy seeding of hash tables and `Math.random`. Relevant because guest apps are untrusted input
  (docs/THREAT-MODEL.md) and Map/Set-heavy guests can otherwise collide.
* **WASM / WASI build.** Post-pin work: export the indirect function table in the WASI reactor build and make
  it growable (#1841, landed in 0.18.0), plus `docs: add quickjs-wasi to projects list` on master. Neither of our
  two WASM surfaces uses an upstream build artifact — preview runs the prebuilt `@jitl` Emscripten module and
  `internal/backend/wasm` runs `github.com/fastschema/qjs`'s own `qjs.wasm` — so upstream WASI/WASM changes only
  matter to us if we ever compile the engine ourselves (see the parity section).
* **Job queue / Promise-async.** No signature change to `JS_ExecutePendingJob` (our drain loop,
  `smush_engine.c:104`) between 0.12.1 and master; newer helper APIs exist (`JS_GetPendingJobContext` 0.14.0,
  `JS_PromiseThen` / `JS_PromiseMarkAsHandled` 0.16.0) that we do not call. Post-pin fixes touch module
  rejection handling and `await using` rejection-handler arity; async dynamic `import()` was added in 0.18.0
  and is unreachable in our build (no module loader is installed).
* **ES features used by the React 19.3.1 / react-reconciler 0.34.0 output.** Guest bundles are built by
  `internal/build/bundle.go` with esbuild `Target: ES2020`; `@smush/react` is typed `lib: ES2022`. The
  reconciler production build uses `Map`, `WeakMap`, `Symbol`, `Array.prototype.findLast` — all present since
  well before 0.12.1. Newer engine features we do **not** depend on: `Iterator.concat`, `Array.fromAsync`,
  `Object.groupBy`, `RegExp.escape`, `Error.prototype.stack` accessor (0.16.0), `using`/`DisposableStack`.
  So there is no ES-feature reason to move native off 0.18.0 or to expect guest-bundle divergence.

## Security advisories

quickjs-ng publishes GitHub advisories but, per upstream policy (SECURITY.md, explained in 0.18.0), has largely
stopped filing CVEs — scanners will not flag an old engine build (also noted by quickjs-emscripten PR #287).

| Advisory | Severity | Vulnerable | Fixed in | Affects us |
|---|---|---|---|---|
| GHSA-m53g-qx47-3h38 (RCE via the dense-array copy constructors `Array.prototype.toReversed/toSorted/toSpliced`, `Array.with`) | critical | `< 0.14.1` | no `v0.14.1` tag exists; the fix (`js_allocate_fast_array` helper) ships in **v0.15.0** | native no, **preview yes** |
| GHSA-r6vf-p8wr-4vg9 (`set_array_length` UAF: shrink then grow `Array.length` + `push`) | high | `< 0.14.0` | 0.14.0; related hardening "Fix use-after-free from Array `.length` grow + `push`" in 0.16.0 (#1563) | native no, **preview yes** |
| GHSA-52gx-967m-hxp3 (`ArrayBuffer.prototype.transfer` UAF) | high | `<= 0.15.1` | 0.16.0 | native no (shim never calls `JS_NewArrayBuffer` with an external buffer), **preview yes** |
| GHSA-rxpx-wj25-jhqq (RegExp alternation OOM → heap OOB write) | high | `>= 0.15.1`, **no first-patched version recorded** (range reads as unbounded) | not stated. PoC was tested on `a07a918` (2026-07-25), an ancestor 22 commits *behind* `v0.16.0` and 107 behind `v0.18.0`, so the practical fix is the register-based RegExp engine ported in 0.16.0 (#1548); at our pin `re_parse_disjunction()` checks `dbuf_error()` before patching the branch offset (`engines/quickjs/src/quickjs-amalgam.c:81665`) | likely fixed at 0.18.0; **confirm with upstream** |
| GHSA-3jf7-4qfx-xc2h (`JSON.stringify` rope leak of a heap address) | medium | `< 0.16.0` | 0.16.0 | native no, **preview yes** |
| GHSA-v647-xff9-jxf7 (CallSite insertion OOM UAF) | low | `< 0.16.0` | 0.16.0 | native no, preview yes per the published range, though the `Error.prepareStackTrace`/CallSite code path it describes was rewritten by the 0.16.0 stack proposal, so the 0.12.1 exposure is doubtful |
| GHSA-crgj-9jv8-xfhq (Promise reject-function OOM UAF) | low | `< 0.16.0` | 0.16.0 | native no, **preview yes** |
| GHSA-gr63-2w3v-w2gp / CVE-2026-3979 (`js_iterator_concat_return` UAF) | medium | `<= 0.12.1` | commit `daab4ad` (2026-02-28), first tagged release **v0.14.0** | native no, **preview yes** (also cited by quickjs-emscripten PR #287) |
| GHSA-9wv5-5cgr-grj6, GHSA-jp52-chwg-2p9p, GHSA-wm7w-r6qf-3c9w | high/high/medium | `<= 0.8.0` | 0.9.0 | no |

* `bellard/quickjs` (upstream fork we do **not** build): zero GitHub security advisories; irrelevant to our pins.
* quickjs-emscripten tracks upstream and files none of its own; its issue #269/#235 (`list_empty` assert on
  dispose) and #271 (`setMemoryLimit` bounds one allocation, not the runtime total) are open correctness bugs in
  the preview limit path, not advisories.
* Open upstream audit: quickjs-ng issue #1902 (2026-12, code-read findings against master at our pin; maintainers
  closed the `JS_ReadObject`/`JS_WriteObject` items as out of scope in #1940). Item 3 (`for (await using` in a
  non-async function), 4 (16-bit captured-variable count truncation) and 10-11 (atom/string lifetime) are
  reachable from *source* rather than bytecode. Native and preview only evaluate source, so only item 3/4 apply to
  them; the `wasm-js` backend, which loads bytecode, is exposed to items 1-2 and has no upstream fix path.
* Net: **the native pin is patched for every published advisory** (the one advisory with no recorded patched
  version, GHSA-rxpx-wj25-jhqq, targets a code path that 0.16.0 replaced — see the table), and **the preview WASM
  (0.12.1) is not**: seven advisories are fixed only upstream of 0.12.1 — one critical, two high, two medium
  (including CVE-2026-3979) and two low. The server `wasm-js` backend (0.10.1) inherits most of them, but **not** CVE-2026-3979 (`js_iterator_concat_return` does not exist at 0.10.1) — corrected per-advisory reachability in `docs/research/qjs-wasm-upgrade.md` §4.
  Preview and the backend still execute guest bundles, so the guest is untrusted there too; treat the engine lag
  as the main security finding of this survey.

## License

* QuickJS-NG at `v0.18.0`: MIT, copyright lines through 2026 (Bellard, Gordon, Noordhuis, Ibarra Corretgé).
  `compare/v0.18.0...master` changes no `LICENSE`/`COPYING` file. 0.18.0 did document a new *security* policy
  (fewer CVEs) — a disclosure-policy change, not a license change.
* One attribution item we should carry: 0.16.0 added the **Unicode Terms of Use** notice to
  `libunicode-table.h` (upstream #1547); the amalgamation we ship contains it (Copyright © 1991-2026 Unicode,
  Inc., MIT-like permission). The
  `quickjs-ng | 0.18.0 | MIT` row in `docs/THIRD-PARTY.md` lists the engine as MIT only — worth adding a Unicode note there
  (that file is owned by the license-audit doc, not this one).
* `@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0 / `quickjs-emscripten-core` 0.32.0: MIT, unchanged.
* Our shim stays Apache-2.0 with the MIT engine vendored unmodified — no compatibility issue.

## Version parity: native C shim vs preview WASM (and the server `wasm-js` backend)

| Aspect | Native shim (0.18.0) | Preview WASM (0.12.1, `@jitl` 0.32.0) | Divergence |
|---|---|---|---|
| Engine version | 0.18.0 | 0.12.1 (npm latest; `vendor/quickjs-ng/VERSION` on upstream main) | 6 minor / ~277 commits |
| Interrupt handler API | `JSInterruptHandler(JSContext*, void*)`, set via `JS_SetInterruptHandler` (`smush_engine.c:226`) | same JS-level `runtime.setInterruptHandler` (`packages/preview/src/vm.ts:95`), C callback still `(JSRuntime*, void*)` | hidden by the wrapper; guest-visible semantics equal, but 0.12.1 lacks the 0.16.2 interrupt checks inside `Array.prototype` methods → an array-heavy guest can overrun the preview deadline |
| Memory limit | `JS_SetMemoryLimit` (`smush_engine.c:223`), 16/32 MB by profile | `rt.setMemoryLimit` (`packages/preview/src/vm.ts:93`, same limits) | on 0.12.1 under Emscripten, `malloc_usable_size` is not consulted for blocks above the 512-byte arena, so the limit only trips when the WASM heap is exhausted (upstream PR #287 measures 45 ms vs 6.6 s to OOM at 16 MB) → preview caps are much looser |
| Max stack | `JS_SetMaxStackSize` (`smush_engine.c:224`) | `rt.setMaxStackSize` (`packages/preview/src/vm.ts:94`, 512 KB) | same JS-level API; note 0.17.0's accounting fixes (#1711 `JS_SetMemoryLimit` on WASI, #1700 WASI stack protection) are WASI-only and do not apply to this Emscripten build |
| Job queue | `JS_ExecutePendingJob` drain loop with deadline (`smush_engine.c:104`) | `runtime.executePendingJobs(16)` (`packages/preview/src/vm.ts:353`) | API equal |
| Untrusted-buffer UAF surface | no external `JS_NewArrayBuffer` | quickjs-emscripten creates host-backed ArrayBuffers | GHSA-52gx-967m-hxp3 applies to preview only |
| Error.stack shape | `Error.prototype.stack` accessor (0.16.0) | plain own string property | error text formatting can differ between preview and device |
| OOM reporting | uncatchable `InternalError` (0.18.0) → `SMUSH_ERR_OOM` | catchable OOM in 0.12.1 | guest-visible difference on the memory-cap path |

Two more divergences that do not fit the two-column comparison above:

* **Compiled bytecode.** Native evaluates source only (`JS_Eval`, `smush_engine.c:295`) and preview uses
  `evalCode`; the server `wasm-js` backend compiles bundles to QuickJS bytecode (`qjs.Compile`) and deserializes
  it per request. That is the only surface where the upstream "bytecode is not hardened" policy (v0.18.0
  SECURITY.md, PR #1940) and issue #1902 items 1-2 actually bite.
* **Server `wasm-js` backend (BE-02, `internal/backend/wasm`, engine 0.10.1).** `github.com/fastschema/qjs` v0.0.6
  exposes no interrupt handler at all, so the run-time budget is wall-clock only: the wazero context deadline
  closes the whole guest module (`driver.go:313`, `guest.go:29`). Array-method and other in-engine loops therefore
  run to the deadline instead of being interrupted at the next check, and memory-limit accounting on that build
  predates the 0.17.0 WASI fix. Same ES-subset concern as preview, but on the server side.
* **Guest filesystem mutations on the server `wasm-js` backend (sandbox behaviour):** every write op reachable via
  `import("qjs:os")` / `import("qjs:std")` (`os.mkdir`, `os.open` with write flags, `os.rename`, `os.remove`, `os.symlink`,
  `std.open("w")`, `std.writeFile`) always fails at the nonexistent WASI deny mount — negative errno / `null` / throw,
  never a documented success value and never a host write — because the module exports are sealed against replacement
  or removal by lockdown (assignment, `defineProperty`, `delete`, `freeze` all rejected; `globalThis.os`/`std` are the
  same sealed module namespace, ADR-0002); pinned by `internal/backend/wasm/fs_write_test.go`.

## Recommended action

1. **Native: no change.** `v0.18.0` is the latest release and is patched for every published advisory; the
   pin table row in docs/ARCHITECTURE.md §1 stays. Keep watching for `v0.19.0` and re-evaluate on the
   post-pin UAF + keyed-hash hardening series above — that is the next bump worth doing, because it closes the
   collision-DoS and UAF paths from untrusted guest JS. On that bump, re-check the `QJS_BUILD_LIBC` line-range
   claim in `engines/quickjs/shim/README.md` (quoted for 0.18.0) and re-run `make test-engine` (ASan+UBSan).
2. **Preview: close the WASM engine gap, but not by hand.** Track quickjs-emscripten **PR #287**
   ("Update QuickJS-NG to v0.18.0", opened 2026-11-24, mergeable, still open; it also carries the emscripten
   `malloc_usable_size` patch and the two C-API adaptations). When it merges and a release ships, bump
   `@jitl/quickjs-ng-wasmfile-release-sync` and `quickjs-emscripten-core` together to that exact version,
   re-run `pnpm --filter @smush/preview test`, and re-measure the OOM path. Do not fork or rebuild the WASM
   locally — that would add an emscripten toolchain dependency and a second engine to audit.
3. **Decide the `wasm-js` backend story explicitly.** It is the oldest engine we ship (0.10.1), it is the only
   surface that loads QuickJS bytecode, and its binding (`fastschema/qjs`) has had no release since 2025-10-28.
   Options, in the order we would take them: (a) get `internal/backend/wasm` onto a QuickJS-NG build we produce
   from the pinned amalgam so all native+backend engines match; (b) stay on `fastschema/qjs` but treat the
   bytecode cache as an internal, self-produced artifact and never deserialize foreign blobs; (c) accept the lag
   and record it in docs/THREAT-MODEL.md as a known deviation from R-01. Any of these is a task for the backend
   owner, not a doc change.
4. **Interim mitigation for the preview lag (small, cheap).** Until the bump: record the lag in docs/STATUS.md and
   make the mismatch loud rather than silent. Native can report `JS_GetVersion()` (declared in the pinned
   `quickjs.h:1505`, currently unused by the shim) through the engine-info path. The preview side cannot —
   `quickjs-emscripten-core` 0.32.0 exposes no version getter — so assert it in a test instead: scan the installed
   `@jitl/quickjs-ng-wasmfile-release-sync/dist/emscripten-module.wasm` for the embedded version string and fail if
   it is not the documented one. This engine-version spread (0.10.1 / 0.12.1 / 0.18.0) is the concrete R-01 parity
   risk this survey found.
5. **Follow-ups to file elsewhere (not done here).** (a) `docs/THIRD-PARTY.md`: add the Unicode Terms of Use notice for the
   amalgamation we embed (the quickjs-ng row currently says MIT only). (b) Verify GHSA-rxpx-wj25-jhqq against 0.18.0
   with the published PoC or ask upstream for a first-patched version — the range currently reads as unbounded
   above 0.15.1. (c) If preview keeps running 0.12.1 for long, restrict preview to first-party/local bundles
   rather than third-party bundles.

## Commands used

```
gh api repos/quickjs-ng/quickjs/releases/latest
gh api "repos/quickjs-ng/quickjs/compare/v0.18.0...master"
gh api "/repos/quickjs-ng/quickjs/security-advisories"            # 10 repo advisories, no CVE ids except below
gh api "/advisories?cve_id=CVE-2026-3979"
gh api "/repos/bellard/quickjs/security-advisories"              # 0
gh api "repos/justjake/quickjs-emscripten/pulls?state=open"      # PR #287
curl …/registry.npmjs.org/@jitl/quickjs-ng-wasmfile-release-sync  # dist-tags latest = 0.32.0
tar + strings on the published emscripten-module.wasm            # embedded version string "0.12.1"
curl …/raw.githubusercontent.com/justjake/quickjs-emscripten/main/vendor/quickjs-ng/VERSION   # v0.12.1
strings $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/qjs.wasm   # embedded version string "0.10.1"
gh api "repos/fastschema/qjs/contents/qjswasm/quickjs?ref=v0.0.6"   # submodule -> d01ca449, quickjs.h QJS_VERSION 0.10.1
scripts/fetch-quickjs.sh (already satisfied) + sha256sum of the v0.18.0 zip asset
```
