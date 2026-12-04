# docs/STATUS.md evidence audit (AC-01..AC-31, P-01..P-18) — report only

Audit date: 2026-12-04 · worktree HEAD `34c8a3b` · audited file `docs/STATUS.md` (review date 2026-12-04, matrix at `b71fc2f`, evidence refreshed through `5cfd617`/`62b2714`).
No edits were made to `docs/STATUS.md`.

## Method

- **Commits**: every hex SHA token (7–40 chars) in each AC/P row was checked with
  `git cat-file -e <sha>^{commit}`. 71 unique SHAs cited; **all 71 exist** (plus `5341568`, `b71fc2f`,
  `f310bbd`, `8549695`, `4f42000` from surrounding text — all exist).
- **CI runs**: 11 unique run ids cited in AC/P rows, each checked with
  `gh api repos/dbirks/smush/actions/runs/<id> --jq '.conclusion,.head_sha,.name'` and a per-job
  `/jobs` listing. All exist; cited head_shas match the commits rows attribute them to. Conclusions below.
- **Files / test names**: every path token checked with `git cat-file -e HEAD:<path>` / `git ls-tree`,
  basenames resolved via `git ls-files`; every `Test*/test*` identifier and `*Test(s)` class name grepped
  at HEAD outside `docs/` (`git grep`), plus spot checks of key tests **at their cited commits**
  (`TestSecretNeverReachesJSOrLogsOrSnapshot@1c6681a`, `TestJobsSurviveSIGKILL@0272f9d`,
  `TestCounterParity@33ef057`, `TestOpenAPIDrift@d31b665`, `TestRevocationEvidenceAndConfigAge@62b2714`,
  `TestUICLIDrivesLivePreviewSession@259849c`, `TestQRPayloadSpkiMatchesOpenSSL@d31b665`,
  `TestUnavailableWhenPodmanAbsent@cad4988`, `testRegistryGrantParity@b65056f`,
  `windowCaptureProducesPngOfAppSurface@30ec203`, `TestMemBombContained@089c455` — all present at the
  cited commits). Migration `007_grant_revocations.sql` exists at `62b2714`. Kotlin backticked case names
  (`rendersSharedCounter`, `fullDiskOnBundleWriteLeavesPreviousRelease`,
  `theStoredPairingPinReachesTheClientTheRepositoryBuilds`, all six AC-23 instrumented cases) and
  `CaptureIntent`/`CaptureShortcut`/`SetWallTimeForTest`/`DependentBackups`/`CheckKeyRetirement`/
  `RekeyBackups`/`smush://capture` all resolve in source.
- **Completeness**: every row with a tested-level state was scanned for a commit, a command, and an
  artifact/run reference (the STATUS legend's level "implemented-and-tested" does not literally occur;
  audited all rows above `not started`/`n/a`). All rows have all three elements.
- **Blocked rows**: AC-04, AC-05, AC-10, AC-21, AC-22, AC-23, P-08, P-09 — every one gives a physical
  hardware / Apple signing / physical-Android reason (the only allowed reasons). No violation.

## CI run conclusions (verified via `gh api`)

| Run | Cited at | Conclusion | Match with STATUS claim |
|---|---|---|---|
| 47238288700 | AC-06/08/19/24/27/28…, P-03/08/12/17 | success, head `8e86e31` | ok — still the newest green `apple-simulator.yml` run (later runs failed/cancelled/in-progress as of audit) |
| 47243101368 | AC-04/05/08/11/19…, P-03/06/12 | success, head `2c44c4a`, jobs `build`+`emulator` green | ok |
| 47243101440 | AC-15/19, P-04/10 | success, head `2c44c4a`, job `oci` | ok |
| 47244736483 | many rows | success, head `d31b665`, all 10 jobs green | ok ("all 10 jobs" verified) |
| 47247947964 | AC-19/20, P-01/18 | success, head `e7b3a91`, 4/4 jobs green | ok |
| **47247948079** | **AC-01/17/18/25, P-07/15** | **failure**, head `e7b3a91` | **finding** — cited as "`<job>` success"; the named jobs (`e2e preview (AC-01)`, `agent workflow (AC-18)`, `standalone scaffold (AC-25)`) were individually green, but the run concluded `failure` (`verify (linux/amd64)` ESLint over `fixtures/parity/counter/bundle.js`, fixed in `b71fc2f`). Also cited in out-of-scope rows PKG-03, W-02. |
| 47257197043 | AC-19 | success, head `97bce26`, `build`+`emulator` | ok |
| 47258185854 | AC-19 + 32 rows' open text | success, head `35f0c28`, all 10 jobs green | ok, but **stale**: the STATUS header itself records newer green `47275861154` (`8549695`, verified success) |
| 47259241431 | AC-19 | failure, head `6d23a5e` | ok — row explicitly labels it failed |
| 47259241502 | AC-19 | failure, head `6d23a5e` | ok — row explicitly labels it failed |
| 47273084149 | AC-23 | success, head `30ec203`, `build`+`emulator`; artifact `android-instrumentation-reports` present | ok |

## Per-row verdicts

| ID | State | Problems found |
|---|---|---|
| AC-01 | integration-tested | Cites failed run `47247948079` as "`e2e preview (AC-01)` success" (job green, run red). Manual Node-free check at `0bc033e` has explicitly uncommitted artifacts ("session scratchpad, not committed") — no durable evidence for that claim. Stale "latest green `35f0c28`" open text. |
| AC-02 | integration-tested | ok (stale "latest green `35f0c28`" open text only) |
| AC-03 | integration-tested | ok |
| AC-04 | blocked | ok — allowed blocked reason (hardware/signing) |
| AC-05 | blocked | ok — allowed reason; `server.toml` is prose for owner config, fine |
| AC-06 | simulator-tested | ok |
| AC-07 | integration-tested | ok (stale green-CI open text only) |
| AC-08 | simulator-tested | ok |
| AC-09 | integration-tested | ok (stale green-CI open text only) |
| AC-10 | blocked | ok — allowed reason |
| AC-11 | integration-tested | ok |
| AC-12 | integration-tested | ok |
| AC-13 | integration-tested | ok |
| AC-14 | integration-tested | ok |
| AC-15 | integration-tested | ok |
| AC-16 | integration-tested | ok (stale green-CI open text only) |
| AC-17 | integration-tested | Cites failed run `47247948079` as "`e2e preview (AC-01)` success" |
| AC-18 | integration-tested | Cites failed run `47247948079` as "`agent workflow (AC-18)` success" |
| AC-19 | simulator-tested | ok — failed runs `47259241431`/`47259241502` are labelled as failures, matching `gh api`; apple "newest green 47238288700" still true; "all 10 jobs success" on `47258185854` verified |
| AC-20 | implemented | ok |
| AC-21 | blocked | ok — allowed reason; `CaptureIntent`/`CaptureShortcut`/deep-link test all present in source |
| AC-22 | blocked | ok — allowed reason; all six `TestQRPayload*`/`TestQRRoute*` tests present |
| AC-23 | blocked | ok — allowed reason (physical-device evidence); deep checks pass: run `47273084149` success with artifact `android-instrumentation-reports`, `DebugSessionClientTest` has exactly 10 `@Test` methods, all 6 named instrumented cases exist, `git log --grep 'AC-23 Android'` returns `83fcde1` and `5dbe1f5` |
| AC-24 | simulator-tested | ok |
| AC-25 | integration-tested | Cites failed run `47247948079` as "`standalone scaffold (AC-25)` success" |
| AC-26 | simulator-tested | **Cited Apple test `testSDKReactCounterIncrements` does not exist** — actual name is `testSDKReactCounterStartsAndIncrements` (`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/SDKBundleTests.swift`, present since `b65056f`); the two sibling cited names are correct |
| AC-27 | simulator-tested | ok |
| AC-28 | simulator-tested | ok |
| AC-29 | integration-tested | ok |
| AC-30 | simulator-tested | ok |
| AC-31 | integration-tested | ok |
| P-01 | implemented | ok |
| P-02 | integration-tested | Minor: `dist/sbom.json` is a build output inside the security run's artifact (artifact name is `sbom`), not a committed path — cite the artifact name |
| P-03 | simulator-tested | ok |
| P-04 | integration-tested | ok |
| P-05 | integration-tested | ok |
| P-06 | simulator-tested | ok |
| P-07 | integration-tested | Cites failed run `47247948079` as "`agent workflow (AC-18)` success" |
| P-08 | blocked | ok — allowed reason |
| P-09 | blocked | ok — allowed reason |
| P-10 | integration-tested | ok ("all 10 jobs incl. 5 binary cross-compile" verified on green run) |
| P-11 | integration-tested | ok |
| P-12 | simulator-tested | ok |
| P-13 | integration-tested | ok |
| P-14 | integration-tested | ok (stale green-CI open text only) |
| P-15 | integration-tested | Cites failed run `47247948079` as "`standalone scaffold (AC-25)` success" |
| P-16 | integration-tested | ok (`check-python-lock.sh` + test + `verify.sh` wiring all exist) |
| P-17 | simulator-tested | Same wrong test name as AC-26 (`testSDKReactCounterIncrements` → `testSDKReactCounterStartsAndIncrements`) |
| P-18 | implemented | ok |

## Concrete fixes for the STATUS owner

1. **Failed-run citations** (AC-01, AC-17, AC-18, AC-25, P-07, P-15 — plus out-of-scope PKG-03, W-02):
   either replace `e7b3a91 · gh run view 47247948079 · <job> success` with the same green jobs from run
   `47244736483`/`47258185854`, or keep the run but annotate "(run red on `verify` ESLint, fixed `b71fc2f`;
   named job green)".
2. **Wrong Apple test name** (AC-26, P-17 — and R-03 in the normative table): `testSDKReactCounterIncrements`
   → `testSDKReactCounterStartsAndIncrements`.
3. **Stale "latest green linux-core.yml `47258185854`/`35f0c28`"** repeated in 32 AC/P rows' open text,
   contradicting the document header's own newer verified green run `47275861154` (`8549695`). Refresh the
   per-row open text (or reword to "green at matrix refresh time") in the next status refresh.
4. **AC-01 `0bc033e` manual Node-free check** has no durable artifact (explicitly "not committed").
   Attach the evidence (e.g. paste the playwright session log into `docs/reviews/`) or rely solely on the
   CI `e2e preview (AC-01)` job for that claim.
5. **P-02**: cite the security-run artifact by its real name (`sbom`) instead of the in-artifact path
   `dist/sbom.json`.
6. Everything else verified clean: all 71 cited commits exist; all other cited files, Go/TS test names,
   Kotlin/Swift test classes and backticked Kotlin case names resolve (spot-checked at cited commits);
   all blocked rows use allowed reasons; every tested-state row has commit + command + artifact.
