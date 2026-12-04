# Status gap audit 2 — what is actually still open in `docs/STATUS.md` (audit only)

Audit date: **2026-12-04T02:46Z**. `docs/STATUS.md` at HEAD claims `Reviewed HEAD: b71fc2f`; the repo has moved a lot
since then (local `HEAD` = `477a525`, `origin/main` = `a0946c0`, and other workers were still committing while this
audit ran). Nothing here was executed beyond read-only `git log`/`gh run` inspection and artifact downloads; no
simulator, emulator or hardware was run, and `docs/STATUS.md` was **not** edited.

Class legend (the task's four buckets):

- **(a) done** — implemented + tested, commit/command/artifact cited, no `open:` text left that is still true.
- **(b) hardware-blocked only** — the only remaining work is a physical Watch/iPhone/Android or Apple signing step
  with an owner procedure in `docs/RELEASE-CHECKLIST.md`.
- **(c) waiting on CI** — needs a green run of a named workflow at or above a named commit; no new code.
- **(d) still has non-hardware work** — code, a test fix, a review verdict, or an owner decision is still owed.
  Where a (d) row's remaining work is *only* a review verdict or an optional owner action, that is said explicitly;
  where a (d) row also needs a CI run, the workflow + floor is given.

CI snapshot used throughout (observed with `gh run list` / `gh run view` / `gh run download` at 02:44–02:46Z):

| Workflow | Newest green run | Floor / state of the art |
|---|---|---|
| `linux-core.yml` | `47250823800` @ `e5ff576` | Includes `b71fc2f` + `4948200` + `d3a3bbf` + `611aa8b` + `b47ffe8` + `e217ef2` + `ad69107` + `296b16b` + `a59621e`. Run `47253369889` @ `a0946c0` was `in_progress` at snapshot time; nothing ≥ `bccfb96` had finished. |
| `security.yml` | `47253370035` @ `a0946c0` | 4/4 jobs, consecutive greens since `d31b665`. |
| `apple-simulator.yml` | `47238288700` @ `8e86e31` | @ `e5ff576` (`47250823665`) **every suite passed except `SmushWatchUITests`** (4 failures = 2 launcher tests × 2 retries: `testTwoInstalledAppsLauncherNavigation`, `testCrashedAppRecoversToLauncher`, "Launcher should list the first installed app"). @ `a0946c0` (`47253369850`) failed to *compile* `SmushPhoneUITests.swift:168` (`XCUIApplication` has no `isRunning`) — fixed by unpushed `f9db22a`. Apple floor = **`f9db22a`** (needs the launcher fix `a1b887b` and the compile fix to actually run). |
| `android.yml` | `47243101368` @ `2c44c4a` | `build` green at `74322b1` (`47250195276`) but `emulator` failed on a *different* assertion than the `bb9aa3c` fix addressed: `com.smush.app.OutboxDiskFullTest.enqueueFailsCleanlyWhenDbIsFullAndRecoveryReplaysCommits` — `java.lang.AssertionError: Expected a 'full' error, got: cannot rollback - no transaction is active (code 1 SQLITE_ERROR)` (from artifact `android-instrumentation-reports` of that run). So "green `android.yml` on `>= bb9aa3c`" is **not** just a push away: the test/host rollback path needs a code change first. |
| `oci-integration.yml` | `47243101440` @ `2c44c4a` | unchanged. |

Review state used throughout: `docs/reviews/rereview-6.md` (`74322b1`) and `docs/reviews/rereview-7.md` (`2e5613c`,
covering `74322b1..0b3f1ef`) have replaced the "pending re-review" notes that STATUS carries. rereview-6/7 verdicts:
`RR5-001` Fixed, `RR5-003` Fixed, `RR5-004` Fixed for HTTP + limits/schedule (residual `RR7-008`), `M6-002` Fixed
(server side), `M2-002` Fixed within the host-env trust boundary (incl. `296b16b`), `M4-008` Fixed, `J-01-002/003`
Fixed, `M4-007`/`RR6-002` Fixed by `3903d42` (notes `RR7-006/007`), `RR6-001`/`RR5-002`/NATIVE-002/003/011 still
partially fixed, plus **new open findings `RR7-001` (High) … `RR7-009`**. `M0-004`, `M3-002/003/004`, `M8-004` and
`M1-R-007/010/011/012` were *not* covered by either re-review and remain unreviewed.

## Audit table

| ID | Class | Evidence or remaining work | Suggested owner action |
|---|---|---|---|
| AC-01 | (a) | `open:` was only "green `linux-core.yml` `verify` on `b71fc2f`" → run `47250823800` @ `e5ff576` (descends from `b71fc2f`). Manual Node-free check recorded in `8c524b7`; the console bug it found was fixed in `0b3f1ef` and reviewed in rereview-7 (`web/src/App.tsx:131`). | Refresh the row (drop the CI clause). |
| AC-02 | (a) | Same CI clause, now satisfied (`47250823800`). | Refresh the row. |
| AC-03 | (d) | CI clause satisfied (`47250823800`), but `open:` "independent re-review of `M3-002/003/004` (`24c34c5`)" is still true — rereview-6 and rereview-7 neither list them. Review action only, no known code work. | Schedule a re-review covering `M3-002/003/004`. |
| AC-04 | (d) | Needs (i) an Android code fix: `OutboxDiskFullTest` currently fails the Android emulator job for every commit ≥ `bb9aa3c`, so "green `android.yml`" is unreachable as written; (ii) a green Apple run ≥ `f9db22a` (launcher fix `a1b887b` + compile fix `f9db22a` are unpushed). `CounterParityTests` already passed at `e5ff576`, JVM `CounterParityTest` passed in `build` @ `74322b1`. Then it is hardware-only (Checklist §1–§3). | Fix the disk-full test rollback path, push `f9db22a`+, re-run; then owner hardware pass. |
| AC-05 | (d) | CI part already met: `LiveTLSTests` passed at `e5ff576`. Remaining: rereview-7 kept `NATIVE-002` "Partially fixed — no live TLS run observed", i.e. a reviewer needs to accept the CI run as the evidence. Then hardware-only (§1, §2). | Re-review `NATIVE-002` citing run `47250823665`. |
| AC-06 | (d) | `ReleaseCacheCrashTests` + `ReleaseCacheTests` passed at `e5ff576` → the CI clause is met; `open:` "independent re-review of `NATIVE-005` (`45c2c0c`/`12417c9`)" still owed (not in rereview-6/7). Review only. | Re-review `NATIVE-005`. |
| AC-07 | (d) | Apple isolation landed `e217ef2`+`a59621e`, `AppDataIsolationTests` passed on iOS+watchOS at `e5ff576`; Android JVM+instrumented landed `14702c7` (JVM 3/3 locally, instrumented has never run). Still open: `files.*` has no implemented Apple surface (rereview-6/7), `RR7-009` (instrumented symlink probe plants no symlink; JVM test leaks its temp root), `R-01` engine version parity (script `scripts/check-engine-versions.mjs` + `fixtures/engine-versions.json` in flight, untracked). | Close `RR7-009`, decide the Apple `files.*` surface, land the R-01 guard. |
| AC-08 | (c) | Only gate left is a green `apple-simulator.yml` **≥ `f9db22a`** covering `922c3b5` (watch launcher fix `a1b887b` is committed, never run). `NATIVE-003` re-review is additionally owed. | Push `f9db22a`+ and get `apple-simulator.yml` green. |
| AC-09 | (d) | `open:` items are real: native per-app isolation (see AC-07), and `RR5-002` residual — rereview-7: "**Still partially fixed** … lost revocation rows can still be resurrected on config restore" (`internal/snapshots/configrestore.go:285`). Also `M4`/`G-03` re-review of `RR7-006/007`. | Fix the lost-revocation case, then re-review. |
| AC-10 | (b) | Remaining text is only Checklist §1/§2/§4 + `docs/hardware/watch-capture.md` owner measurement. | Owner hardware capture + latency record. |
| AC-11 | (d) | `NATIVE-011` Apple real-server replay now exists (`bccfb96`: `RealServerReplayTests.swift` + testserver wired into `apple-simulator.yml`, skipped on watchOS) and `NATIVE-013` Android equivalent `8246bd7` (`RealServerReplayTest.kt` + `scripts/testserver` + `android.yml` build job) — both unrun, both marked "uncompiled here". Also `NATIVE-013` disk-full rollback fix, Apple suspend-flush, `RR7-002..005` ack-queue fixes (`477a525`, unrun). | Run the new replay tests in CI, fix the Android disk-full test, re-review `NATIVE-010/011/013`. |
| AC-12 | (d) | `RR5-001` re-review (rereview-6) and linux CI (`47250823800`) are done; only the **optional** owner `SMUSH_LIVE_PROVIDER=1` run remains. | Owner: run the opt-in live provider check once, or mark it waived. |
| AC-13 | (a) | `open:` was "re-review `RR5-001`" (Fixed in rereview-6) + "green `linux-core.yml` `verify` on `b71fc2f`" (`47250823800`). | Refresh the row. |
| AC-14 | (a) | Only open text was the linux CI clause. | Refresh the row. |
| AC-15 | (a) | Only open text was the linux CI clause; `oci` green `47243101440`. | Refresh the row. |
| AC-16 | (d) | `RR5-002` residual (see AC-09) and `M4-007`/`RR6-002` follow-ups `RR7-006` (O(K·N) key inventory) / `RR7-007` (OpenAPI error codes missing on the two new `/admin/backups/*` ops). CI clause satisfied. | Close `RR5-002`, `RR7-006`, `RR7-007`. |
| AC-17 | (a) | Only open text was the linux CI clause (`47250823800`; `e2e preview (AC-01)` green at `e7b3a91` and `e5ff576`). | Refresh the row. |
| AC-18 | (a) | Only open text was the linux CI clause; `agent workflow (AC-18)` green at `e5ff576`. | Refresh the row. |
| AC-19 | (d) | `M0-005` (`docs/TEST-MATRIX.md` CI run-ids) was done in `ad69107`, but the ids it recorded (`e7b3a91` failure, `3a73744` failure) are already superseded by `47250823800`/`47253370035`. Green linux/security/oci ✓; Android emulator still failing on the disk-full assert; Apple floor `f9db22a`. | Re-run + refresh `TEST-MATRIX.md` once; fix Android emulator. |
| AC-20 | (d) | `docs/THREAT-MODEL.md` last touched `6b5bc69` — it predates rereview-5/6/7, still lists `NATIVE-007/009/012` open and has no `RR7-*`. Open findings: `RR7-001` (High, `-SmushFixtureApps` honoured in a Release build and wipes state before validation), `RR7-002..009`, `RR5-002` residual. `M0-002` stays a hardware gate. | Refresh `THREAT-MODEL.md`, close `RR7-001`, re-review. |
| AC-21 | (b) | Remaining text is only Checklist §1/§2/§4 + watch-capture. | Owner hardware shortcut trial. |
| AC-22 | (b) | Server/Android/Apple QR evidence cited; P-12/AC-22 decision recorded in `e56049f`; only Checklist §1/§2 step 3 owner steps remain. | Owner iPhone QR + LAN HTTPS. |
| AC-23 | (d) | `open:` "Apple `DebugSessionClientTests` background-close test; Android app-owned screenshot/remote debug parity if SDK permits" is still true — `grep -i background` in `DebugSessionClientTests.swift` at `e5ff576` found nothing, though `DebugSessionClient.swift`/`DebugSessionClientTests.swift` are modified in the working tree right now (in flight, untracked/uncommitted). Then hardware per §5. | Land the background-close test, then owner §5 session. |
| AC-24 | (a) | Only open text was the linux CI clause; A2UI suites passed at `e5ff576`. | Refresh the row. |
| AC-25 | (d) | CI ✓ (`47250823800`, `standalone scaffold (AC-25)` green, `e5ff576` also synced the scaffold templates `TestTemplatesInSync`). Remaining: independent re-review of `M8-004` (`379f573`) — not covered by rereview-6/7. Review only. | Re-review `M8-004`. |
| AC-26 | (a) | `open:` was "**in progress**: `AC-26 shared counter contract`" → landed `d3a3bbf` (`packages/testing/src/contracts/counter.ts`, `examples/counter/tests/contract.test.ts`, `examples/counter-react/tests/contract.test.ts`), templates synced `e5ff576`, green `linux-core.yml` run `47250823800`; Apple `SDKBundleTests` green at `e5ff576`. | Refresh the row (drop "in progress"). |
| AC-27 | (c) | `CapabilityBrokerStorageTests` + `SDKBundleTests` already passed at `e5ff576`; the *workflow* is red only on the Watch launcher tests → needs green `apple-simulator.yml` ≥ `f9db22a`. Linux ✓. | Same CI push as AC-08. |
| AC-28 | (a) | `open:` was only the linux CI clause; `ConfigCacheTests` passed at `e5ff576`, `9b1da05` wire test cited. | Refresh the row. |
| AC-29 | (a) | `open:` was "re-review `M2-002` (`b325d68`)" → rereview-6 **Fixed within the host-env trust boundary** and rereview-7 confirmed the `296b16b` follow-up (`storeProbeBase`); linux CI ✓. | Refresh the row. |
| AC-30 | (d) | `open:` was "**in progress**: `AC-30 conformance report`" → landed `b47ffe8` (`fixtures/conformance/cases.json` 21 cases, `scripts/conformance-report.mjs`, `docs/CONFORMANCE.md`). Still open: the report is not wired into any workflow (`grep -rn conformance-report .github/workflows` → nothing), so `docs/CONFORMANCE.md` records Android/Apple as `not-run`, i.e. no native conformance column exists yet. | Wire the report into CI and publish a filled matrix. |
| AC-31 | (a) | Only open text was the linux CI clause. | Refresh the row. |
| P-01 | (b) | Policy implemented and documented; remainder is owner signing/install (§1–§3) plus the standing "separate future decision". | Owner signed personal build. |
| P-02 | (d) | Linux CI ✓ and `f8b77fc` (Unicode-3.0 notice) is in the tree, but its independent re-review (`M0-004`) was not done in rereview-6/7, and `open:` "independent redistribution notice sign-off" is an owner decision nobody has recorded. | Re-review `M0-004`; owner sign-off note. |
| P-03 | (d) | Same residuals as AC-07 (Apple `files.*`, `RR7-009`, `R-01` version parity guard in flight) + the Apple CI green gate ≥ `f9db22a`. | Close AC-07 residuals, then CI. |
| P-04 | (a) | Only open text was the linux CI clause; `oci` ✓. | Refresh the row. |
| P-05 | (d) | CI ✓; `M3-002/003/004` re-review still owed (same as AC-03). Multi-device decision recorded in `e56049f`/`b168b7b`. | Re-review `M3-002/003/004`. |
| P-06 | (d) | Residuals identical to AC-11 (`NATIVE-010/011/013`, `RR7-002..005`, Android emulator fix); `RR5-001/004` re-review already delivered by rereview-6/7 (so that part of `open:` is stale). | Same as AC-11. |
| P-07 | (a) | Only open text was the linux CI clause. | Refresh the row. |
| P-08 | (d) | Not purely hardware: green `android.yml` is blocked by the `OutboxDiskFullTest` assert (needs code), green `apple-simulator.yml` ≥ `f9db22a` needs a push+run. After that, §1–§4 owner steps. | Fix Android emulator job, push, then owner hardware. |
| P-09 | (b) | Signing cannot run in CI by design (`ADR-0011`); only Checklist §1 owner steps remain (Apple CI green is tracked under AC-08/19/27, not under this row's decision). | Owner archive/install. |
| P-10 | (a) | Only open text was the linux CI clause (10/10 jobs at `47250823800`). | Refresh the row. |
| P-11 | (a) | Only open text was the linux CI clause. | Refresh the row. |
| P-12 | (c) | Launcher/Android evidence cited; remaining gate is a green `apple-simulator.yml` ≥ `f9db22a` covering `922c3b5`, plus the owed `NATIVE-003` re-review; then §1–§3 hardware. | Push + run Apple CI. |
| P-13 | (b) | `RR5-001` re-review delivered (rereview-6) and linux CI ✓, so the only real remainder is physical Watch STT capture (§1/§2/§4, watch-capture.md). | Owner capture. |
| P-14 | (d) | `RR5-002` residual + `RR7-006/007`; `M4-007`/`M4-008` re-review clauses are already answered by rereview-6/7. | Close the restore/OpenAPI/perf residuals. |
| P-15 | (d) | Linux ✓; `M8-004` re-review owed; npm-namespace ownership unconfirmed by design. | Re-review `M8-004`. |
| P-16 | (d) | `b325d68`/`M2-002` reviewed (rereview-6/7) and the python lock guard `781ef59` exists (`scripts/check-python-lock.sh` wired in `verify.sh`); `781ef59` itself has never been independently reviewed, and linux CI ✓. | Add `781ef59` to the next review pass. |
| P-17 | (c) | `open:` "**in progress**: `AC-26 shared counter contract`" is stale (landed `d3a3bbf`/`e5ff576`, green `47250823800`); remaining gate is green `apple-simulator.yml` ≥ `f9db22a`, then §1–§3 physical parity. | Push + run Apple CI. |
| P-18 | (d) | `open:` "CI workflow lint rejecting unapproved external publish/push steps" is being worked **right now**: `scripts/check-workflows.mjs` is untracked in the working tree (publish/push step + unpinned-action + permissions lint). Not in HEAD, so still open. | Land the lint and wire it into `verify.sh`. |

Totals over all 49 rows: (a) done 16 · (b) hardware-blocked only 6 · (c) waiting on CI 4 · (d) non-hardware work 23.

## STATUS.md rows whose text is now stale

1. **Header** (`Reviewed HEAD: b71fc2f`, "commit history `543704d..b71fc2f`") — 20+ commits and two independent
   re-reviews (`74322b1`, `2e5613c`) have landed since; every "no CI run on `b71fc2f` yet" statement is superseded by
   `linux-core.yml` `47250823800` @ `e5ff576` and `security.yml` `47253370035` @ `a0946c0`.
2. **"In-flight uncommitted work" preamble (all five bullets)** — each has landed: `M6-002` → `4948200`
   (rereview-6 Fixed), `RR5-002/003` → `611aa8b` (RR5-003 Fixed, RR5-002 still partial), `AC-30 conformance report` →
   `b47ffe8`, `AC-09/AC-07 native isolation` → `e217ef2`+`a59621e` (Apple, passed at `e5ff576`) and `14702c7`
   (Android, CI-unverified), `AC-26 shared counter contract` → `d3a3bbf`+`e5ff576`. The corresponding
   **"in progress"** markers in rows `M4`, `M6`, `M9`, `AC-07`, `AC-09`, `AC-16`, `AC-26`, `AC-30`, `P-03`, `P-06`,
   `P-14`, `P-17`, `B-04`, `G-03`, `K-03`, `SDK-07` are stale.
3. **Every "open: green `linux-core.yml` `verify` on `b71fc2f`" clause** (AC-01, 02, 14, 15, 17, 18, 24, 28, 31,
   P-04, 07, 10, 11, and the M1/M2/M4/M7/M8 milestone rows) — satisfied by `47250823800` @ `e5ff576`.
4. **Apple CI clause "green `apple-simulator.yml` on `>= e7b3a91`"** — the floor is now `f9db22a`; and the failure it
   implies is much narrower than STATUS suggests: at `e5ff576` *all* suites passed except the two Watch launcher UI
   tests, which `a1b887b` claims to fix. Rows citing `>= e7b3a91` (P-17, AC-26/27, N-01/N-02, M5/M6, K-02, T-01)
   should name `f9db22a` and note the compile break at `a0946c0` (`47253369850`).
5. **"Obtain green `android.yml` on `>= bb9aa3c`"** — understates the gap: the run at `74322b1` (≥ `bb9aa3c`) failed
   `OutboxDiskFullTest.enqueueFailsCleanlyWhenDbIsFullAndRecoveryReplaysCommits` with `cannot rollback - no
   transaction is active`, i.e. a fresh test/host defect, not just a missing run. Affects `M5`, `AC-11`, `P-06`,
   `P-08`, `AC-19`, `T-01`, `N-03`, `J-02`.
6. **"pending re-review" lists** — `RR5-001`, `RR5-004`, `M6-002`, `M2-002`, `M4-007`, `M4-008`, `J-01` were all
   verdicted in `rereview-6`/`rereview-7`; conversely STATUS does **not** mention the new `RR7-001` (High) …
   `RR7-009`, so `AC-20`, `SEC-04`, `T-03`, `M9` and `AC-04` are all optimistic today.
7. **`M0-005` / `T-02` "TEST-MATRIX CI-ID refresh"** — done in `ad69107`, but the run ids it recorded (`47247948079`,
   `47247482929`, "no conclusion yet") were already superseded within the hour; treat as done-but-immediately-stale
   rather than open work.
8. **`AC-01` manual Node-free evidence** — STATUS cites `0bc033e` for the check whose fix actually shipped as
   `0b3f1ef` and was recorded in `8c524b7`; cite the latter.
9. **`P-18`** — the "CI workflow lint" gap is being closed in the working tree (`scripts/check-workflows.mjs`),
   same for `R-01` (`scripts/check-engine-versions.mjs`, `fixtures/engine-versions.json`) and `AC-23`
   (`DebugSessionClient*.swift`); STATUS marks all three as untouched open work.
