# AC-01..AC-31 row evidence audit (STATUS.md)

Read-only audit of the Acceptance-Criteria table in `docs/STATUS.md` (rows at lines 73–103,
state = 4th column, evidence = 5th column). Written 2026-12-04 against the working tree; STATUS.md
was **not** modified.

Method:
- Every 7-hex commit cited in an AC row extracted and checked with `git cat-file -t <sha>` (all 113
  unique tokens resolve to `commit`).
- Every CI run ID cited (`47xxxxxxxx`, 50 unique) checked with `gh run view <id> --json
  name,status,conclusion,headSha` — **all 50 exist** and the run name/workflow matches how the rows cite them.
- Containment claims checked with `git merge-base --is-ancestor <cited> <run head>` for every
  "inside green head" assertion in the rows (Apple `7007624`, Android `be4377a`/`fd46fcb`, Linux
  `efd4895`/`7007624`/`2605540`/`be4377a`, plus the AC-09/AC-10/AC-16 fix commits) — all hold.
- Named test functions/files checked by `grep` against the tree at HEAD (plus `git ls-tree` at the
  cited commit for path-claim checks); cited files (checklist sections, reviews, fixtures, scripts,
  workflows, `docs/reviews/node-free-check-2026-12-04/` incl. README + 12 screenshots = 13 files at `a291ed5`) checked with `[ -e ]`.
- Spot log checks: `gh run view <id> --log | grep` confirmed the RR12-003 line
  `notification delivered after host process death` in Android runs `47342286230` and `47336115814`,
  and `testPhase2RecoverAfterKill` / `testBackgroundCloseStopsSessionAndRejectsCommands` lines in Apple run `47339597610`.
  Job logs expire (GH keeps ~90 days), so log-level checks were only possible for the newest cited runs; older
  job-level claims (e.g. `AppDataIsolationTest` in `47337665144`) were verified at commit/workflow level only
  — the rows themselves label those as job-level evidence, which is consistent.

Legend: **commit ok** = every cited SHA resolves (`git cat-file -t`); **command present** = the row
names at least one reproducible command (a `gh run view`, `go test`, `node --test`, `make verify`, …);
**artifact ok** = cited files/tests/fixtures exist (at HEAD, or at the cited commit where the row
implies the citation is a path claim) and cited run IDs exist with a matching workflow; **state** is
the row's own state column, "impl+tested" = implemented-and-tested-style state vs `blocked`.

## Table

| row | state | commit ok | command present | artifact ok | problems |
|---|---|---|---|---|---|
| AC-01 | integration-tested | ✓ | ✓ (`gh run view 47244736483`, `47291538215`) | ✓ (`docs/reviews/node-free-check-2026-12-04/` at `a291ed5`; the 4 Go tests exist) | minor: `0bc033e` cited as a commit is "research: Android emulator CI stability" — the manual Node-free check is not the commit subject; evidence itself (`8ff31f0` run green + committed artifacts) stands |
| AC-02 | integration-tested | ✓ | ✓ (`gh run view 47244736483`) | ✓ (all 9 named Go tests exist) | none |
| AC-03 | integration-tested | ✓ | ✓ (`gh run view` + quoted `flock … go test ./internal/pairing/`) | ✓ (all 12 named Go tests exist, incl. the 2 flood tests) | local `flock` run not reproducible after the fact (job-level green CI is the checkable claim; it verifies) |
| AC-04 | blocked | ✓ | ✓ (`gh run view`) | ✓ (parity fixtures `fixtures/parity/counter`, all 3 parity tests, checklist §1/§2/§3 anchors) | blocked reason is hardware/signing only (Apple signing, physical LAN, signed Android APK) ✓; open clauses (files/db re-review, per-test CI) are honest |
| AC-05 | blocked | ✓ | ✓ (`gh run view`) | ✓ (`scripts/livetls`, `LiveTLSTests` + both named test funcs, checklist §1/§2) | blocker physical hardware/signing only ✓; "outcome-pending wording stale" self-correction verified (`b9f5caf` ⊑ green `7007624`) |
| AC-06 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (`ReleaseCacheCrashTests.swift`, both named Swift tests, Android `ReleaseVerifierTest`/`ReleaseCacheCrashTest`/`ReleaseRecoveryTest`) | none |
| AC-07 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (`AppDataIsolationTest.kt`/`.swift`, engine tests; log for `47337665144` expired, job-level label honest) | row itself flags per-test CI confirmation outstanding — honest open item |
| AC-08 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (all named Android/Swift tests incl. `testSafeModeLaunchRendersNativeAppListWithoutJS`, `TestLauncherAuthorization`) | none |
| AC-09 | integration-tested | ✓ | ✓ (`gh run view`) | ⚠ path partially wrong; tests ✓ | **wrong path**: row says `internal/appdata/reopen_test.go … restore_concurrency_test.go` — `restore_concurrency_test.go` exists only in `internal/snapshots/` (and at cited `1c6681a`); both named `reopen_test.go`/`diskfull_test.go` tests exist ✓; `TestMigration009Buckets` exists and row correctly denies `TestMigration009FloorBuckets` does not |
| AC-10 | blocked | ✓ | ✓ (`gh run view 47307231435`) | ✓ (all voice files/tests, checklist §1/§2/§4, `watch-capture.md`) | **mislabeled evidence**: `529ac6f` is "HostUiInstrumentedTest: never revoke POST_NOTIFICATIONS", not voice work; the run's `build`/`emulator` jobs are green so the job-level claim holds, but "job-level **voice** evidence" overstates what the commit log shows; blocker hardware-only ✓ |
| AC-11 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (all named Go/Kotlin/Swift tests exist; `OutboxServerRestartTest` asserts child PID change ✓; `scripts/testserver/{main.go,child.go}` ✓) | **stale**: "Apple CI pending at/after `fd46fcb`" — run `47342286359`@`fd46fcb` now **completed success**, so that clause is out of date (conservative, not false); power-loss owner gate is physical-device ✓ |
| AC-12 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (all 4 provider tests; `docs/PROVIDERS-LIVE-TEST.md`, `docs/TEST-MATRIX.md`) | owner opt-in live-provider check open (external-provider, not strictly hardware/Apple-signing — but row is not `blocked`, it's integration-tested with an optional open item; acceptable) |
| AC-13 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (`TestSecretNeverReachesJSOrLogsOrSnapshot`, `rereview-4.md`) | none |
| AC-14 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (all 6 named Go tests, `SetWallTimeForTest`) | none |
| AC-15 | integration-tested | ✓ | ✓ (`gh run view 47243101440`) | ✓ (`driver_test.go`, 3 tests, `oci-integration.yml`) | none |
| AC-16 | integration-tested | ✓ | ✓ (`gh run view`) | ⚠ paths partially wrong; tests ✓ | **wrong paths**: `rekey_test.go`/`gc_race_test.go`/`gc_crash_test.go` grouped so as to read as `internal/snapshots/…` — the gc tests live in `internal/objects/` (also at cited `3a73744`); the 3 named restore tests + `rekey_test.go` in `internal/snapshots/` ✓ |
| AC-17 | integration-tested | ✓ | ✓ (`gh run view 47291538215`) | ✓ (`packages/preview/e2e/preview.spec.ts`, `TestUICLIDrivesLivePreviewSession`, job `e2e preview (AC-01)` exists) | none |
| AC-18 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (`scripts/test-agent-workflow.sh`, job `agent workflow (AC-18)`, `docs/AGENT-WORKFLOW.md`, `f6892e7` ⊑ green head) | none |
| AC-19 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (all cited run IDs exist with claimed conclusions incl. the cancelled `47342286366` and failed `47347169122`; `sbom` artifact on `47292736508`) | **stale**: `47342286359`@`fd46fcb` listed `in_progress` — now completed success (row's conclusion unchanged); footer's "in progress" claims likewise stale |
| AC-20 | implemented | ✓ | ✓ (`gh run view 47247947964`, `47347168954`) | ⚠ run ok, claims stale | **stale/contradicted**: "all three [RR17 fixes] … with CI still pending" — Apple Simulator CI `47348460345`@`455d80d` has **completed failure** (job `apple-simulators`, step `Run SmushCoreTests on iOS Simulator`); Android `47348460655`@`455d80d` is green, Security `47348460478`@`455d80d` green. Footer's "`47348460345` … in progress" and "RR17-003 is only CI-covered if `455d80d` goes green" need updating to red; also `TestPendingAckWriteFailureIsRetriedAndSurvivesRestart` exists (`AckDetailBoundsTests.swift:1288`) but the row's cited line `:1176` vs current `:1288` (file moved with the fix commits — footer only, informational) |
| AC-21 | blocked | ✓ | ✓ (`gh run view`) | ✓ (`CaptureIntent`/`CaptureShortcut` at `9539ce6`/`f6f8705`, checklist §1/§2/§4 anchors, `watch-capture.md`) | blocker hardware/signing only ✓; owner steps exact ✓ |
| AC-22 | blocked | ✓ | ✓ (`gh run view`) | ✓ (all 6 `internal/pairing/qr_test.go` tests exist, `PairingLinkTest`, `PairingQRTests`, checklist §1/§2 step 3) | blocker hardware/signing only ✓; no-QR-TTL decision documented ✓ |
| AC-23 | blocked | ✓ | ✓ (`gh run view`) | ✓ (`DebugSessionClientTests.swift`, instrumented test names all present, `internal/cli/cmd_debug.go`, checklist §5 anchor, `git log --grep "AC-23 Android"` finds `83fcde1`) | **stale**: "Apple `47342286359`@`fd46fcb` was `in_progress`" — now **completed success**, which would make the greenest citable Apple head `fd46fcb`; row's evidence (green `47339597610`) remains valid but the "heads past `7007624` are not citable" sentence needs a refresh pass; blocker physical-device evidence only ✓ |
| AC-24 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (both UITest names, `A2uiStarterTest`, regen scripts, `@smush-examples/a2ui`) | none |
| AC-25 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (both `TestInstall…` tests, job `standalone scaffold (AC-25)` exists) | none |
| AC-26 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (all 3 Apple UITest names, `SdkBundleTest`, shared contract `packages/testing/src/contracts/counter.ts` at `d3a3bbf` — a file, not a directory) | none |
| AC-27 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (all named parity/denial/registry tests + `TestAppleCatalogCopy`) | none |
| AC-28 | simulator-tested | ✓ | ✓ (`gh run view`) | ✓ (`TestConfigSyncWire`, `ConfigSchemaTest`, `ConfigCacheTests`, the long `HostRepositorySyncTest::theStoredPairingPin…` test) | none |
| AC-29 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (`frozen_store_test.go`) | none |
| AC-30 | simulator-tested | ✓ | ✓ (`node --test scripts/conformance-report.test.mjs`, `gh run view`) | ✓ (`cases.json`, `conformance-selftest` step in `scripts/verify.sh:144`, conformance steps/artifacts in all three workflows) | **misnames**: "`android.yml` `conformance-android-build`/`conformance-android-emulator`" are step + artifact names, not job names (jobs are `build`/`emulator`); "`apple-simulator.yml` `conformance-apple` (Generate Apple conformance report) ran inside green run `47339597610`" — job is `apple-simulators`, step name/artifact are correct (claim substance verifies) |
| AC-31 | integration-tested | ✓ | ✓ (`gh run view`) | ✓ (`SourceEditor.test.tsx`, `web/e2e/console.spec.ts`, `docs/console-editor.md`) | none |

## Blocked-row check (AC-04, AC-05, AC-10, AC-21, AC-22, AC-23)

All six blocked rows (1) link exact numbered sections of `docs/RELEASE-CHECKLIST.md` (§1/§2/§3/§4/§5;
the anchors used match real headings at lines 227/327/524/619/689), (2) name concrete owner actions
(sign/install, pair over LAN HTTPS, SPKI pin check, scan QR, capture online+offline, measure taps/latency,
screenshot on physical device), and (3) the blocker is physical-device capture and/or code signing only.
No blocked row cites a non-physical/non-signing blocker. ✓

## Fix list (for the STATUS owner — not applied here)

1. **AC-09**: change `internal/appdata/… restore_concurrency_test.go` — that file is
   `internal/snapshots/restore_concurrency_test.go`; the row's other two appdata files are correct.
2. **AC-16**: clarify `gc_race_test.go`/`gc_crash_test.go` are in `internal/objects/`, not
   `internal/snapshots/` (`rekey_test.go` is correctly snapshots).
3. **AC-10**: drop or relabel `529ac6f · … android.yml … (job-level voice evidence)` — that commit is a
   notification-permission test fix, not voice evidence; keep the run as job-level CI green and cite
   `a34b1d5`'s `CapabilityBrokerVoiceTest` for the voice tests.
4. **AC-11 / AC-19 / AC-23 (and footer)**: refresh the Apple-@`fd46fcb` clauses — run `47342286359` has
   completed **success**; `fd46fcb` (and the `7007624`/`0930cf9`-containing history) is now inside a green
   Apple head, so "Apple CI pending at/after `fd46fcb`" and "in progress" wording is stale.
5. **AC-20 (and footer)**: Apple run `47348460345`@`455d80d` has completed **failure** (`apple-simulators`,
   step `Run SmushCoreTests on iOS Simulator`), not "in progress"; Android/Security at `455d80d` are green.
   The footer's conditional "RR17-003 is only CI-covered if `455d80d` goes green" resolves to not
   CI-covered at that head — say so and re-check the newest `455d80d`/later runs before citing.
6. **AC-30**: rename `conformance-android-build`/`conformance-android-emulator`/`conformance-apple`
   references from "job" to step/artifact names (jobs are `build`/`emulator`/`apple-simulators`).
7. Footer "CI state to re-check": the Do-not-claim list ("no green Apple run containing
   `fd46fcb`… exists") is now falsified by `47342286359`; refresh the whole CI snapshot block.

## Verdict

Every AC row cites at least one commit and at least one command; every cited commit exists and every
cited CI run ID exists with the workflow/conclusion the row claims; job-level containment claims all
verify by `merge-base`. Two rows carry wrong file-path attributions (AC-09, AC-16), one cites a
mislabeled commit (AC-10's `529ac6f`), one mislabels steps as jobs (AC-30), and the Apple-CI-progress
clauses in AC-11/19/20/23 + the footer are stale against runs that have since concluded (one green, one
red). No row's *state* is contradicted: all non-blocked rows have committed, CI-contained test evidence;
all blocked rows are gated solely on physical hardware or Apple/Android signing with exact owner steps.
