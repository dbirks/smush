# Worker log — status-rows-reconcile (`docs/STATUS.md` requirement rows)

Worker: pi worker claude-opus-5, orchestrator session `019f90f7-0e86-7e7e-8565-f785490.
Task file: `.pi/worker/019f90f7-0e86-7e7e-8565-f785490/task-status-rows-reconcile.md`
Reads performed: `2026-12-05T04:5xZ` … `2026-12-05T05:3xZ` (`gh run list`/`gh run view`/`gh run download`, `git show`, `grep` on `docs/reviews/*`, `docs/THREAT-MODEL.md`, `docs/RELEASE-CHECKLIST.md`).
Scope honoured: only the 49 `| P-NN |` / `| AC-NN |` rows in `docs/STATUS.md` changed (49 insertions, 49 deletions, all inside the two table bodies). No commit, no push, no publish, no file outside `docs/STATUS.md` and this log.

## Newest concluded-green run per lane (verified by `gh run view --json workflowName,headSha,conclusion,jobs`)

| Lane | Run | Head | Jobs |
| --- | --- | --- | --- |
| Linux core (runs `make verify` → `scripts/verify.sh`, 21 steps, on a clean checkout; also `e2e preview (AC-01)`, `agent workflow (AC-18)`, `standalone scaffold (AC-25)`, `console assets`, four `binary` jobs, `package`/`package smoke`) | `47487832469` | `5c4d650` | 10/10 success |
| Android (JVM+lint, `SDK_OFFICE_BUNDLE` build, app + quickjs instrumentation on the emulator) | `47485883861` | `eb8b8ae` | `build`, `emulator` success |
| Apple Simulator CI | `47485883783` | `eb8b8ae` | `iOS simulator`, `watchOS simulator`, `Release build and static audit`, `Apple conformance report` success |
| Apple core (`swift test` on the macOS host) | `47485883778` | `eb8b8ae` | success |
| Security (full-history secret scan, gsec vuln scan, pnpm audit, license audit + SBOM) | `47490211143` | `cbc8f07` | 4/4 success |
| OCI integration (real podman: distroless, real apt, py3.13, alpine) | `47438477450` | `0442e08` | success |
| Build QuickJS wasm (production engine artifact) | `47437193475` | `e47905a` | success |
| preview-engine-build | `47417624230` | `2acb369` | success |

Lanes re-read three times (04:5xZ, 06:38Z, 06:44Z) because the repository is live: the Apple Simulator CI lane caught up, so `47485883783`/`eb8b8ae` replaced `47484975559`/`b2b5114` in every row; Linux core moved to `47487832469`/`5c4d650`; Security moved to `47490211143`/`cbc8f07`. Every cited run was re-checked concluded-green at 06:44Z. `Linux core`, `Android`, `Apple Simulator CI` and `Apple core` runs at `cbc8f07` were `in_progress` at that read and are therefore **not** cited.

`Android` at `5f1c011` (`47480145438`) failed on the `sdkkit` `Test kit source trees carry no publication auth` step (RR36-008's pre-refetch copies at `android-34`/`android-36` had no `licenses/` dir); fixed by `4e114bf`, green again in `47485883861`. `Apple Simulator CI` at `412aa84` (`47484975543`) was cancelled; the first concluded-green lane run is `47427722789` at `412aa84`.

Per-case evidence, not job level: Android JUnit from `gh run download 47485883861 -n android-instrumentation-reports` → app package 272 cases (2 skipped: `A2uiStarterTest#rendersCatalogAndStarterSurface`, `NotificationPatchInstrumentedTest#staleBaseIsRejected`), quickjs package 11 cases (1 skipped: `HostUiVoiceTest#voiceCapabilityStaysDeclared`), 0 failures. Apple per-suite lines from `gh run view 47485883783 --log`: `OutboxTests` 15/0, `AckDetailBoundsTests` 17/0, `HostUICapabilityTests` 11/0, `ReleaseCacheCrashTests` 11/0, `DebugSessionClientTests` 11/0, `AppDataIsolationTests` 10/0, `SyncServicePendingAckReadErrorTests` 10/0, `LiveTLSTests` 8/0, `OutboxSuspendFlusherTests` 8/0, `ServerCapabilityMethodTests` 8/0, `SDKBundleTests` 3/0, `CounterParityTests` 1/0, `AppFileSandboxSymlinkTests` 3/0, `AckStateMachineTests` 2/0, `OutboxLostResponseTests` 2/0, `OutboxProcessKillTests` 1/0, `SmushWatchUITests` 7/0, `SmushPhoneUITests` 8/0, and the `Report retried (flaky) UI tests` step printing `0 test(s) failed for good` for every bundle.

## Dispositions (per row)

Counts are open-item clauses in the row's `open:` region before → after (hardware/signing separated from non-hardware).

| Row | Before | After | Disposition |
| --- | --- | --- | --- |
| P-01 | 1 | hw 1 | all cited items CLOSED (`f4b7be7` gate + `docs/reviews/rereview-4.md §8`); `public npm/docker` is a separate future decision, not an open item |
| P-02 | 3 | open 1 | dep bumps/audit closed (`d14bf0e` runner + `3faf27a` pin, Security green at `5c4d650`); STILL OPEN = owner `P-02` redistribution sign-off (register `M0-004`), pointer = RELEASE-CHECKLIST §Release Gates licence gate |
| P-03 | 5 | hw 1 | isolation tests, `RR9-003`/`RR11-002`/`RR11-003`, `R-01` engine drift all CLOSED with citations; hardware-only tail |
| P-04 | 1 | 0 | CI refreshed; native-side clause already covered by `RR2-001` in `rereview-3` |
| P-05 | 3 | 0 | `M3-003` `098158e`, `M3-002`+`RR14-001` `18bb7b7`, `M3-004` `e85e3eb`+`rereview-11`; OCI green at `47438477450` |
| P-06 | 6 | hw 1 | engine + ack chain + capability + resource-budget closures cited; tail = owner power-loss step (§6) |
| P-07 | 1 | 0 | CI refreshed; `M6-001` recorded |
| P-08 | 2 | hw 1 | files/db host verdicts delivered (`rereview-14`); CI refreshed; owner signing/install tail (§1–§3) |
| P-09 | 2 | hw 1 | CI claim replaced by two verified Apple runs; signing is genuinely CI-impossible (§1) |
| P-10 | 2 | 0 | CI refreshed + OCI green (`47438477450`, `0442e08`); wasm artifact run + reviewed map cited |
| P-11 | 1 | 0 | CI refreshed (the `docs/DEBT.md` item is a fact, not an open row item) |
| P-12 | 3 | hw 1 | `NATIVE-003` CLOSED (`rereview-18`/`e9a6383`), files/db host closure, CI refreshed; device tail (§1) |
| P-13 | 2 | hw 1 | `RR5-001` CLOSED (`rereview-9` + `e9a6383`); CI refreshed; device tail (§1) |
| P-14 | 3 | 0 | `RR5-002`/`RR5-003` independently verified (`rereview-9`/`rereview-10`); `e9a6383` inside the green Android run; CI refreshed |
| P-15 | 2 | 0 | `M8-004` CLOSED (`rereview-15`); CI refreshed |
| P-16 | 3 | 0 | `M2-002` CLOSED (`rereview-10`), `pnpm@10.30.4` re-audited, CI refreshed |
| P-17 | 2 | 0 | AC-26 contract landed (`06a923a`+`a7e5cfc`+`8f7e902`), files/db host closure, CI refreshed |
| P-18 | 2 | 0 | workflow-lint item done (`0696434`, `check-workflows.test.mjs`, verify step `workflows`); `P-02` pointer gap fixed (audit fix 10); Security green at `5c4d650` |
| AC-01 | 2 | 0 | CI refreshed; `be4377a` is inside the green run and now also carries the RR33/34/36 fixes |
| AC-02 | 2 | 0 | files/db closure + CI refreshed |
| AC-03 | 5 | 0 | `M3-003`/`M3-002`/`M3-004` closures + CI refreshed |
| AC-04 | 3 | hw 1 | files/db host closure, per-case CI on both surfaces; §1 tail |
| AC-05 | 2 | hw 1 | Apple lane supersession fixed (newest Apple green cited), `NATIVE-002` verdict cited; §1+§2 tail |
| AC-06 | 0 | 0 | CI/`R-01` closure cited; residual wording kept |
| AC-07 | 3 | 0 | isolation tests, `RR10-004` `f4b7be7`, files/db closure, `R-01` closed, CI refreshed |
| AC-08 | 0 | 0 | engine + `a7e5cfc` `db.*` evidence cited |
| AC-09 | 6 | 0 | `a7e5cfc` + `13a03a8` verified per case; CI refreshed on all lanes |
| AC-10 | 1 | hw 1 | `60a8280` A2ui parity recorded; the row's only gap is device measurement (§1) |
| AC-11 | 10 | open 2 + hw 1 | ack chain closed end-to-end with review citations; STILL OPEN = (a) no automated device test for the conflict backoff, (b) Apple discards a CONFLICT lacking `currentStatus` (ADR-0032 residual); §4 tail |
| AC-12 | 1 | open 1 | STILL OPEN (optional) = no recorded run of `SMUSH_LIVE_PROVIDER=1` |
| AC-13 | 1 | 0 | CI refreshed; `scripts/check-registry-selfhost.mjs` is now a verify step inside the green run |
| AC-14 | 2 | 0 | `e9a6383` inside green Android run; CI refreshed |
| AC-15 | 2 | 0 | CI refreshed + OCI green; wasm/preview artifact runs cited |
| AC-16 | 3 | 0 | `RR11-003` fixed (`0d08dcd`), `RR11-002` mitigated, `RR5-003` verified (`rereview-10`), CI refreshed |
| AC-17 | 1 | 0 | CI refreshed |
| AC-18 | 2 | 0 | `RR23-003` CLOSED (`rereview-24`); `M1-002` is an accepted residual; CI refreshed |
| AC-19 | 3 | hw 0 + note | every lane now cited at its newest green with per-case logs; note kept that register row `M0-005` still reads `open (partial ce6ae95)` — the register line lags, not this row |
| AC-20 | 3 | open 1 (Medium/Low) | engine advisory closed on every surface, QJS-SW closed, `RR28`/`RR29` closed (`rereview-32`/`rereview-30`); open = self-verdict re-review owed + `RR35-003`, `RR19-002`, register Mediums |
| AC-21 | 0 | hw 1 | §1/§2/§4 tail only |
| AC-22 | 0 | hw 1 | §1/§2/§4 tail only |
| AC-23 | 3 | hw 1 | `61c84e8` proven inside `b2b5114`; §5 tail |
| AC-24 | 2 | 0 | CI refreshed; starter counter covered per case (Android + Apple); fixture-freshness step is inside `verify` |
| AC-25 | 1 | 0 | `a7e5cfc`/`13a03a8` closures + CI refreshed |
| AC-26 | 2 | 0 | `8f7e902` inside the Apple green; Android per-case `LauncherTwoAppsTest` 1/1; CI refreshed |
| AC-27 | 3 | 0 | `files.*` host closure cited; the three named runs replaced by current greens; register residual kept as documented limit |
| AC-28 | 2 | 0 | CI refreshed; the template validator now runs inside `verify` |
| AC-29 | 2 | 0 | files/db host closure; `RR12-*`/`RR13-*` dispositions independently re-checked (`rereview-14`) |
| AC-30 | 5 | 0 | all three conformance reports regenerated in current green runs; `R-01` closed; CI refreshed |
| AC-31 | 1 | 0 | CI refreshed (`test-ts` 597 web tests, `test-e2e`) |

Status column: no changes in any of the 49 rows. Every remaining `blocked` row is blocked purely on hardware/signing (P-08, P-09, AC-04, AC-05, AC-10, AC-21, AC-22, AC-23), so no `blocked → *` change is warranted; `P-18` was considered for `implemented → integration-tested` (its guard is now CI-enforced: `node scripts/check-workflows.mjs` as verify step `workflows`, `bash scripts/test-secret-scan.sh`, `internal/sdkkit/publish_guard_test.go`) and left as `implemented`, because those are build/pipeline guards rather than an integration test of the requirement's own surface, and the row's evidence now says exactly that. Every remaining `blocked` row is blocked purely on hardware/signing; `P-18` was left `implemented` rather than promoted, because what the new citations prove is a CI-enforced guard (`node scripts/check-workflows.mjs` as verify step `workflows`, `scripts/test-secret-scan.sh`, the `publish_guard_test.go` cases) rather than an integration test of a device surface — the row's evidence text says exactly that.

## Checks run

- `awk -F'|'` over the table: 49 rows, `P-*` rows 4 columns, `AC-*` rows 5 columns, no malformed row; every row still on one line.
- `gitleaks dir docs/STATUS.md --no-banner` → `no leaks found`.
- `git diff --stat -- docs/STATUS.md` → `1 file changed, 49 insertions(+), 49 deletions(-)`; `git diff -U0` hunks land only at `@@ -78,18 @@` and `@@ -101,31 @@` (the two table bodies).

## Worker trailer

- Files changed: `docs/STATUS.md` (49 requirement rows only), this log.
- Verdict: every row's `open:` clause is true today. Final shape of the 49 rows:
  - **31 rows carry no `open:` clause at all** — P-04, P-05, P-07, P-10, P-11, P-14, P-15, P-16, P-17, P-18, AC-01, AC-02, AC-03, AC-06, AC-07, AC-08, AC-09, AC-13, AC-14, AC-15, AC-16, AC-17, AC-18, AC-24, AC-25, AC-26, AC-27, AC-28, AC-29, AC-30, AC-31.
  - **13 rows are open on hardware/signing only**, each pointing at a RELEASE-CHECKLIST anchor — P-01, P-03, P-06, P-08, P-09, P-12, P-13, AC-04, AC-05, AC-10, AC-21, AC-22, AC-23.
  - **4 rows still owe something that is not hardware** — P-02, AC-11 (×2), AC-12, AC-20.
  - AC-19 reports no open item on its own row and instead flags that the `docs/THREAT-MODEL.md` row `M0-005` still reads `open (partial ce6ae95)`; the register line, not this row, is what lags.
  - Before this refresh the 49 rows carried 143 `;`-separated clauses inside their `open:`/`refreshed:` regions across 40 rows; now 34 clauses across 18 rows.
The two `** TEST FAILED **` lines in the Apple log are inside the `Verify outbox recovery after process kill on Phone/Watch` steps, where phase 1 must die (the step fails the build if phase 1 *succeeds*) and phase 2 asserts `OutboxProcessKillTests/testPhase2RecoverAfterKill` ran exactly once and passed; they are not test failures.

- Commands run: `gh run list/view/download`, `git show/log/diff`, `grep`, `awk`, `python3`, `gitleaks dir`. Not run: `make verify`, `pnpm install`, `gofmt` (per brief). No commit, no push, no publish.
- Read at `2026-12-05T05:36Z`; HEAD was `5c4d650` when this log started and had moved (other workers' commits) by the time the last row was written — each fact is stated against the commit or run id it belongs to.
