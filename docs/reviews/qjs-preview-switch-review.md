# Review: preview → self-built QuickJS-NG 0.18.0 (commit `dd7d5f4`)

Independent adversarial review of the browser-preview engine switch (vendor-qjs-preview, 27b). Scope: the five
questions in the review brief — supply chain of the vendored tarball, `vm.ts` OOM classification on 0.18.0's
opaque null OOM, interrupt/time-slice behavior on 0.18, `check-engine-versions.mjs` pin acceptance, and residual
0.12.1 assumptions. All experiments were run locally on this tree (Node v26.13.1); scratch work under
`~/.cache/pi-orch/smush/tmp-review-pv/` (extracted tarball, isolated frozen-install tamper project, esbuild
bundle of `src/vm.ts` for host-side experiments).

## Findings

| ID | Severity | Location | Issue | Fix |
|---|---|---|---|---|
| QJS-PV-01 | Medium | `packages/preview/vendor/quickjs-emscripten/SHA256SUMS`, `scripts/check-engine-versions.mjs` | No ongoing check binds the committed tarball to its provenance. `check-engine-versions.mjs` reads the version literal out of the wasm bytes only; `SHA256SUMS` / `PREVIEW-BUILD.json` are never re-verified by any script or CI step (grep: only `preview-engine-build.yml:194` produces them). A swapped tarball whose lock integrity is updated in the same commit would pass everything as long as the embedded `0.18.0` literal is kept. | Add `sha256sum -c packages/preview/vendor/quickjs-emscripten/SHA256SUMS` to `check-engine-versions.mjs` (or a `make verify` / CI step). The vendored bytes are currently byte-identical to CI artifact run `47417624230` (verified by download + `cmp`), so this closes the gap without re-vendoring. |
| QJS-PV-02 | Medium | `packages/preview/vendor/.../dist/emscripten-module.wasm`; `packages/preview/src/vm.ts:354-376` | The vendored wasm is built with **C asserts enabled**. After a guest OOM, disposing the runtime while an error handle is still live deterministically aborts the whole WebAssembly instance: `Aborted(Assertion failed: list_empty(&rt->gc_obj_list), at: quickjs-amalgam.c:13608, JS_FreeRuntime)` — reproduced **12/12** with a raw runtime (16 MiB cap, string-fill OOM, error handle not disposed). Every path in the shipped `vm.ts` disposes the error handle first (`checkEvalResult`, `drainJobsWithinDeadline`), and all 12 `SmushVm` OOM scenarios (object-fill and string-fill at 8/16/32/64 MiB) disposed cleanly, so this is not currently reachable — but there is no test pinning "dispose after OOM", and one future leaked handle turns a guest OOM into a full wasm-instance abort (in a browser: preview worker dies; blast radius bounded to that app's preview — one `SmushVm` per worker, `frame.ts:144` maps the worker death to a fatal). | Rebuild the preview wasm with asserts disabled (upstream Makefile / `-DNDEBUG`, recorded in `PREVIEW-BUILD.json`), and/or add a vitest that drives an OOM and asserts `dispose()` is safe after it. |
| QJS-PV-03 | Low | `packages/preview/src/vm.ts:332-345, 354-376` | The OOM label is forgeable/misattributable, consequence-free. Verified: `throw new Error("out of memory")` and `throw new RangeError("OutOfMemory")` both produce `Script exceeded memory limit (16 MiB)`; `throw null` after filling the heap to within the slack does the same; conversely a real OOM whose counter sits below `cap − slack` is labeled `Script failed with an unreadable engine error`. In every case the outcome is identical — dispose + fatal + that VM stops (per-app worker, no host/other-VM effect), and the guest could already self-kill via an infinite loop. The slack heuristic itself is sound at the measured caps: object-fill gaps at OOM were 1.28 / 2.66 / 4.73 / 9.71 MiB at 8/16/32/64 MiB caps vs slack 3 / 3 / 5.44 / 10.88 MiB (max(3 MiB, 17%)), so all four classify as memory-limit (docs' "2.7 MiB @ 16, 5 MiB @ 32" matches the 2.66/4.73 measured). `evalInIsolatedContext` also always disposes in `finally`, so no reuse path exists after OOM on either code path. | Optional: distinguish the three branches in the fatal text (e.g. "memory limit" vs "suspected memory limit") so diagnostics are honest; no action strictly required. |
| QJS-PV-04 | Medium | `packages/preview/test/vm.test.ts` (interrupt test at line 57) | No test proves the deadline fires **inside** `Array.prototype` methods — the 0.16.2 in-builtin interrupt check (PR #1674) that `docs/ENGINE-VERSIONS.md` and the research docs now rely on for preview parity. The committed interrupt test only runs `while (true) {}`. Behavior was verified present in this build by local experiment (`a.sort()` on a 2 M-element array killed by a 250 ms slice; `while (true) { a.push(1) }` also interrupted), but a future re-vendor could silently regress it with no test failing. | Add a vitest case: large array + `sort()` (memory cap high enough not to OOM, small `evalSliceMs`) expecting `INTERRUPT_ERROR_MESSAGE` + disposed VM. |
| QJS-PV-05 | Medium | `third_party/preview-engine/README.md:3`; `docs/STATUS.md:64,72,99,112,162,180,207`; `docs/ARCHITECTURE.md:25` | Docs left behind by the switch. `third_party/preview-engine/README.md` still opens with "The preview currently uses the published 0.32.0 package containing QuickJS-NG 0.12.1. No CI build or reproducibility result has yet been observed" — directly contradicted by this commit. `docs/STATUS.md` rows M9/P-03/AC-07/AC-20/R-01/SEC-04 still state the current security position as "preview 0.12.1 / server 0.10.1 inside GHSA-m53g-qx47-3h38" and quote the pre-switch `check-engine-versions` output (`preview 0.12.1 / wasm 0.10.1`); the `SEC-04` "not clean" rationale therefore overstates exposure. `docs/ARCHITECTURE.md` §1 (line 25) still names the browser pin as registry `@jitl/... 0.32.0` instead of the integrity-locked `file:` tarball. (`docs/research/*` 0.12.1 mentions are dated research snapshots — acceptable as-is.) | One follow-up docs commit: README first paragraph, STATUS rows (advisory exposure now closed on all surfaces), ARCHITECTURE §1 browser row. |
| QJS-PV-06 | Low | `scripts/check-engine-versions.mjs:273-275`; `scripts/check-engine-versions.test.mjs` | The new `file:` pin-acceptance branch has no unit test (the test file exercises parsers only; no `file:` lock fixture). The logic is fail-closed: a registry pin still requires `lock.version === lock.specifier` and must match the fixture via the wasm bytes (a swapped-back registry 0.32.0 resolves to 0.12.1 bytes and fails), a `file:./x.tgz` specifier only passes when the lock version is exactly `file:packages/preview/x.tgz`, and any other `file:` spelling fails. Residual: as QJS-PV-01, the accepted resolution is never hash-checked. | Add a `compare`/`collect`-level test with a synthetic `file:./…tgz` importer entry (matching and non-matching cases). |
| QJS-PV-07 | Low | `packages/preview/src/vm.ts:327-346` | An emscripten abort thrown from the engine itself (e.g. an in-eval C assert, see QJS-PV-02) surfaces as an `Error` whose message starts with `Aborted(` — not "opaque", not "out of memory" — so `runWithDeadline` reports a fatal **without disposing**; `isDisposed` stays `false` and every later call re-throws into new fatals. Only reachable on top of an engine assert. | Treat `WebAssembly.RuntimeError` / messages starting `Aborted(` as fatal-with-dispose. |

## Question answers

**1. Supply chain — is the vendored tarball provably the CI artifact?** Yes, verified end to end:
- Recomputed tarball SHA-256 `1204b0054005c2bfda76aee511b8c659b49421f34af5d647524ffa1beea2d41a` — matches
  `PREVIEW-BUILD.json` (`tarballSha256`), `SHA256SUMS`, and the commit message.
- `gh run list --workflow preview-engine-build`: run `47417624230` (success, `workflow_dispatch`,
  head `2acb369f2afbdc53438f4c0a725408fe12437900` — the `2acb369` named in the commit, an ancestor of `dd7d5f4`),
  all 17 steps green including the double-build `cmp` reproducibility step and the `inspect.mjs` attestation.
- Downloaded the run's artifact (to scratch, not the repo): the tarball inside is **byte-identical** (`cmp`) to
  `packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz`, and its
  `PREVIEW-BUILD.json` is identical. `gh api`'s zip-bundle digest was not needed — byte comparison is stronger.
- Installed wasm (`packages/preview/node_modules/…/dist/emscripten-module.wasm`) SHA-256 `57079d16f391…e81ac0`
  and size 572415 match `PREVIEW-BUILD.json.inspection`; `inspect.mjs` on the extracted tarball prints
  `wasm_engine_version=0.18.0`, 67 unique FFI symbols, fingerprint `d55c2a49…cf2be` — all matching the manifest.
- **Frozen install rejects tampering:** isolated scratch project, same dependency + lockfile entry; pristine
  `pnpm install --frozen-lockfile` succeeds; after flipping one byte of the tarball it fails with
  `Integrity check failed` (sha512 `Ai0qeQsg…` wanted vs actual) — same integrity value as the repo lock.
  (pnpm 12.23.0; repo pins pnpm 12.26.0 — same major, integrity check is core behavior.)
- **No install-time scripts:** the packed `package.json` declares only `build`/`build:c`/`build:ts`/
  `check:types`/`clean` — no `preinstall`/`install`/`postinstall`/`prepare`, and `files` excludes everything but
  `LICENSE`, `README.md`, `dist/**` (no Makefile, no engine sources).
- Gap: nothing re-verifies the committed bytes against these hashes afterwards — see QJS-PV-01.

**2. `vm.ts` OOM classification.**
- *Forgery:* yes, a guest can forge the "memory limit" fatal (`throw new Error("out of memory")`, `throw null`
  within the counter slack) or force the "unreadable engine error" fatal (`throw null` at low memory) — all
  verified. Consequence in every case is disposal of **its own** runtime: each preview app gets its own worker
  and its own `SmushVm`/`newRuntime()`, and `dispose()` is per-runtime; no path reaches the host or another VM.
  (Self-kill already existed via infinite loop; this changes no capability, only labels — QJS-PV-03.)
- *Slack across caps:* covered at 8/16/32/64 MiB for both fill patterns measured (gaps 1.28–9.71 MiB vs
  slack 3–10.88 MiB); all 12 raw-OOM and 12 `SmushVm`-OOM scenarios produced the expected fatal + dispose.
- *Always disposed:* yes — every OOM/opaque/interrupt branch in `runWithDeadline` disposes, all entry points
  (`evalBundle`/`start`/`deliver`/timers) gate on `disposed`, `worker.ts` never reuses a runtime, and
  `evalInIsolatedContext` disposes in `finally`. The one non-dispose residual is an in-eval engine abort
  (QJS-PV-07), and the one assert-triggerable abort behind it is QJS-PV-02.

**3. Interrupt/time-slice on 0.18 (array-heavy).** Behavior is correct: local experiments show the deadline
fires inside `Array.prototype.sort` (2 M elements, 250 ms slice → `Script exceeded time slice (infinite
loop?)`, VM disposed) and in a `while (true) { a.push(1) }` loop. **But no committed test proves it** —
QJS-PV-04. (The e2e "terminates infinite-loop bundle" test passes and exercises the same fatal path end to end,
with a plain loop.)

**4. `check-engine-versions.mjs` pin acceptance.** Not fooled by specifier/lock divergence: the new branch
accepts only `lock.specifier === dep.specifier` plus either `lock.version === lock.specifier` (registry) or the
exact `file:packages/preview/<same path>` spelling (vendored); anything else fails the cross-check, and the
engine version is always read from the installed wasm bytes, so a registry swap back to 0.32.0 fails the fixture
comparison (0.12.1 bytes vs 0.18.0 fixture). Remaining weaknesses: the accepted `file:` resolution is not
hash-checked (QJS-PV-01) and the new branch is untested (QJS-PV-06).

**5. Residual 0.12.1 assumptions.** None in `packages/preview/src` or its tests (grep clean). Docs: the stale
spots are exactly QJS-PV-05 (README first paragraph, STATUS rows, ARCHITECTURE §1); `docs/research/*` mentions
are dated snapshots. `docs/ENGINE-VERSIONS.md`, `docs/THREAT-MODEL.md`, `docs/DECISIONS.md` (ADR-0033 adoption
note) and `fixtures/engine-versions.json` were updated consistently, and the ADR's cited provenance (run on
`2acb369`, tarball `1204b005…`, wasm `57079d16…`) matches what was verified in question 1.

## Checks run (this tree, `dd7d5f4` + concurrent uncommitted worker changes)

- `pnpm --filter @smush/preview test` → `Test Files 16 passed (16)`, `Tests 117 passed (117)` (includes the
  16 MiB gradual-fill OOM test, which exercises the opaque-null classification end to end)
- `cd packages/preview && pnpm exec playwright test` → `11 passed (7.9s)` (no port flake; one run)
- `node scripts/check-engine-versions.mjs` → `native 0.18.0 / preview 0.18.0 (via …file:packages/preview/vendor/…)
  / wasm 0.18.0`, `3/3 engine pins match fixtures/engine-versions.json`, rc 0
- `node --test scripts/check-engine-versions.test.mjs` → `tests 11, pass 11, fail 0`
- `sha256sum` of vendored tarball + extracted wasm; `third_party/preview-engine/inspect.mjs` on the extracted
  tarball; `gh run view 47417624230` + artifact download to scratch + `cmp` against vendored bytes
- Frozen-install tamper experiment in scratch (pristine OK, tampered tarball rejected with integrity mismatch)
- OOM/interrupt experiments via esbuild bundle of `src/vm.ts` (12/12 `SmushVm` OOM scenarios at 8/16/32/64 MiB;
  36 raw-runtime OOM+dispose runs; sort/push interrupt probes; forge probes)

## Verdict

**Approve with follow-ups.** The switch is sound: the vendored bytes are provably the reviewed CI artifact
(byte-identical to run `47417624230`, all manifest hashes re-verified), the install chain is integrity-locked
and rejects tampering, and the 0.18.0 OOM/interrupt containment was confirmed empirically across 8–64 MiB caps
with no host or cross-VM blast radius. No Critical or High findings against this commit. Follow-ups, in order:
QJS-PV-01 (add the sha256 gate — cheap, closes the one real supply-chain hole), QJS-PV-02 (assert-enabled
wasm + missing OOM→dispose regression test), QJS-PV-04 (in-builtin interrupt test), QJS-PV-05 (docs refresh);
QJS-PV-03/06/07 are Low.

## Fixes (fix-qjs-preview-review, flash; recorded by the orchestrator)

- **QJS-PV-01** — fixed. `scripts/check-engine-versions.mjs` now binds a vendored `file:` tarball to the
  `tarballSha256` in PREVIEW-BUILD.json and to SHA256SUMS, and the installed wasm to `inspection.wasm_sha256`.
  A temp-copy tamper (+1 byte to either file) fails with rc 1. The check already runs in `make verify`.
- **QJS-PV-02** — mitigated. The error dump is freed in `try/finally`, and in-flight timer handles are freed by
  `dispose()` before the runtime. That handle leak was reachable when a timer callback raised a fatal error. A
  12-times-OOM regression test is green. The assert-enabled wasm itself is unchanged: a `-DNDEBUG` rebuild is a
  follow-up for the preview-engine workflow.
- **QJS-PV-04** — tested, with a new finding. The deadline fires inside Array methods that call guest code
  (`sort(cmp)`, `map`, `forEach`, `Array.from`). A comparator-less `a.sort()` over 1M strings is **not**
  interrupted: it ran 587 ms against a 60 ms slice and completed. **QJS-PV-08 (Low)**: native builtins that never
  call back into guest code can overrun the time slice. The impact is limited to the author's own preview tab,
  because guest memory is still capped, and the slice resumes afterwards.
- **QJS-PV-06** — fixed. Unit tests cover the `file:` pin branch and the hash checks (20 pass).
- **QJS-PV-07** — fixed. An emscripten `Aborted(` error disposes the VM and reports "Script failed with an engine
  abort".
- **QJS-PV-03** — Low, consequence-free, unchanged.
- **QJS-PV-05** — the docs were updated earlier (README, ARCHITECTURE).

Checks: `pnpm --filter @smush/preview test` passes 17 files and 124 tests; typecheck and lint are clean;
`check-engine-versions` matches 3/3.
