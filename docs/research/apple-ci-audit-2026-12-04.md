# Apple CI audit: what the Apple lanes actually execute (2026-12-04)

No Mac was available for this audit. Every number below was read out of GitHub Actions job logs
(`gh run list --branch main --json …` + `gh run view <id> --log`); the xcresult bundles and the
xunit XML/JSON artifacts were **not** downloaded or opened, so anything only visible in a bundle is
marked as not verified. Parsing scripts and raw logs live in the gitignored `.work-apple-ci-audit/`
(`parse_ci.py` per-suite/per-case, `inventory.py` source inventory, `compare.py` source↔log diff).

## 0. Runs read

| Run ID | Workflow | headSha | event | conclusion | Used for |
|---|---|---|---|---|---|
| 47466288457 | Apple core (macOS swift test) | `4e520deb2` | push | success | §1 (latest green core run; main tip) |
| 47463980289 | Apple core (macOS swift test) | `44da1fb14` | push | success | §1, §3 (same commit as the green sim run) |
| 47461180723 | Apple core (macOS swift test) | `31d2d9b59` | push | success | §3 |
| 47459991429 | Apple core (macOS swift test) | `e90a2a3ce` | push | success | §3 (e90a2a3 itself) |
| 47458676860 | Apple core (macOS swift test) | `960b1fc75` | push | **failure** | §3 (why e90a2a3 exists) |
| 47463980361 | Apple Simulator CI | `44da1fb14` | push | success | §1, §2 (latest green Simulator CI run) |
| 47466288428 | Apple Simulator CI | `4e520deb2` | push | *in_progress while read* | not usable (jobs "iOS simulator"/"watchOS simulator" still running at read time) |
| 47461180656, 47459991309 | Apple Simulator CI | `31d2d9b59`, `e90a2a3ce` | push | success | job-level status only |

At read time the latest green Apple core run was the tip run `47466288457` (`4e520deb2`); the latest
green Apple Simulator CI run was `47463980361` (`44da1fb14`). The tip simulator run had not finished,
so the two lanes audited in §1 are from **different commits**; §1 shows both so the cross-lane
comparison is done on the shared commit `44da1fb14` (core `47463980289` vs simulator `47463980361`).

Simulator run 47463980361 jobs (all success): `iOS simulator`, `watchOS simulator`,
`Release build and static audit`, `Apple conformance report`.

## 1. What executed, lane by lane

### 1.1 Apple core (macOS swift test) — job "SmushCore swift test (macOS host)"

One test step only: `swift test --xunit-output …` in `clients/apple/Packages/SmushCore`
(xcodegen disabled, so the Xcode project and its UI-test targets are never built here).

| Run / commit | Suites | Cases | Pass | Fail | Skip | xcodebuild/swift summary line (verbatim tail) |
|---|---:|---:|---:|---:|---:|---|
| 47466288457 / `4e520deb2` | 38 | 231 | 229 | 0 | 2 | `Executed 231 tests, with 2 tests skipped and 0 failures (0 unexpected) in 82.373 (82.444) seconds` |
| 47463980289 / `44da1fb14` | 38 | 231 | 229 | 0 | 2 | `Executed 231 tests, with 2 tests skipped and 0 failures (0 unexpected) in 76.453 (76.520) seconds` |

Per-suite counts were identical in those two runs (38 suites, same pass/skip per suite; verified by
diffing the parsed tables). swift-testing contributed nothing: the log's only swift-testing line is
`✔ Test run with 0 tests in 0 suites passed after 0.001 seconds.` — the whole Apple core surface is
XCTest today.

Per-suite (identical for both core runs):

| XCTest class (suite) | pass | fail | skip |
|---|---:|---:|---:|
| AckDetailBoundsTests | 17 | 0 | 0 |
| AckStateMachineTests | 2 | 0 | 0 |
| AppCollectionsTests | 3 | 0 | 0 |
| AppDataIsolationTests | 10 | 0 | 0 |
| AppFileSandboxSymlinkTests | 3 | 0 | 0 |
| BridgeFixtureTests | 1 | 0 | 0 |
| CapabilityBrokerNotificationTests | 2 | 0 | 0 |
| CapabilityBrokerPermissionStatusTests | 3 | 0 | 0 |
| CapabilityBrokerPersistenceTests | 2 | 0 | 0 |
| CapabilityBrokerStorageTests | 4 | 0 | 0 |
| ConfigCacheTests | 3 | 0 | 0 |
| CounterParityTests | 1 | 0 | 0 |
| DebugSessionClientTests | 11 | 0 | 0 |
| DPoPRecoveryTests | 6 | 0 | 0 |
| DPoPTests | 3 | 0 | 0 |
| EngineTests | 7 | 0 | 0 |
| HostUICapabilityTests | 11 | 0 | 0 |
| LaunchOptionsTests | 4 | 0 | 0 |
| LiveTLSTests | 8 | 0 | 0 |
| LogSanitizerTests | 15 | 0 | 0 |
| OutboxLostResponseTests | 2 | 0 | 0 |
| OutboxProcessKillTests | 0 | 0 | 2 |
| OutboxReplayContractTests | 1 | 0 | 0 |
| OutboxSuspendFlusherTests | 8 | 0 | 0 |
| OutboxTests | 15 | 0 | 0 |
| PairingQRTests | 11 | 0 | 0 |
| RealServerReplayTests | 4 | 0 | 0 |
| ReleaseCacheCrashTests | 11 | 0 | 0 |
| ReleaseCacheTests | 6 | 0 | 0 |
| ReleaseVerifierTests | 6 | 0 | 0 |
| SDKBundleTests | 3 | 0 | 0 |
| SecurityHardeningTests | 16 | 0 | 0 |
| ServerCapabilityMethodTests | 8 | 0 | 0 |
| SyncAndMockServerTests | 6 | 0 | 0 |
| SyncServicePendingAckReadErrorTests | 10 | 0 | 0 |
| SyncServiceRollbackTests | 1 | 0 | 0 |
| TreeValidatorTests | 4 | 0 | 0 |
| VoiceTranscriptionTransportTests | 1 | 0 | 0 |
| **total** | **229** | **0** | **2** |

Every skipped test in this lane (the whole lane has exactly these two), with the reason strings the
log prints next to the skip:

| Skipped test | Reason in log | Source location in log |
|---|---|---|
| `OutboxProcessKillTests/testPhase1EnqueueSendThenDie` | `Test skipped - process kill test is opt-in` | `Tests/SmushCoreTests/OutboxProcessKillTests.swift:143` |
| `OutboxProcessKillTests/testPhase2RecoverAfterKill` | `Test skipped - SMUSH_PROCESS_KILL_DIR is unset` | `Tests/SmushCoreTests/OutboxProcessKillTests.swift:136` |

Consequence: the core lane never exercises the outbox process-kill path — it only proves the two
cases exist and self-skip. The kill orchestration lives in the two simulator lanes' dedicated steps
(§1.2). The workflow header says so explicitly, and the log confirms it.

### 1.2 Apple Simulator CI run 47463980361 (`44da1fb14`)

| Job | Step (test-executing only) | Suites | Cases | Pass | Fail | Skip | Summary line |
|---|---|---:|---:|---:|---:|---:|---|
| iOS simulator | Run SmushCoreTests on iOS Simulator (`-only-testing:SmushCoreTests`) | 38 | 231 | 229 | 0 | 2 | `Executed 231 tests, with 2 tests skipped and 0 failures (0 unexpected) in 91.629 (92.311) seconds` |
| iOS simulator | Verify outbox recovery after process kill on Phone | 1 | 1 | 1 | 0 | 0 | `Executed 1 test, with 0 failures (0 unexpected) in 0.282 (0.285) seconds` (phase 2) |
| iOS simulator | Run SmushPhoneUITests on iOS Simulator | 1 | 8 | 8 | 0 | 0 | `Executed 8 tests, with 0 failures (0 unexpected) in 184.810 (184.825) seconds` |
| watchOS simulator | Run SmushCoreTests on watchOS Simulator (minus URLProtocol-mock classes) | 28 | 141 distinct | 139 | 0 final (1 first-attempt, §1.3) | 2 | `Executed 142 tests, with 2 tests skipped and 1 failure (0 unexpected) in 36.906 (37.112) seconds` |
| watchOS simulator | Verify outbox recovery after process kill on Watch | 1 | 1 | 1 | 0 | 0 | `Executed 1 test, with 0 failures (0 unexpected) in 0.173 (0.176) seconds` (phase 2) |
| watchOS simulator | Run SmushWatchUITests on watchOS Simulator | 1 | 7 | 7 | 0 | 0 | `Executed 7 tests, with 0 failures (0 unexpected) in 397.048 (397.057) seconds` |
| Release build and static audit | Build Release apps and verify … | – | 0 | – | – | – | no tests: two `xcodebuild build` + `find`/`strings` fixture-and-flag audit only |
| Apple conformance report | Generate Apple conformance report | – | – | – | – | – | report job; reads the four xcresult JSONs: `Apple \| native \| … \| Tests read 387 \| Not claimed by any case 365` |

* iOS-lane core suites/case-counts are byte-identical to the macOS core lane's table in §1.1
  (38 classes, same per-class pass/skip counts, same two skip reasons and source lines).
* Kill steps: phase 1 (`testPhase1EnqueueSendThenDie`) is streamed into a file and `cat` back after
  the step SIGKILLs the test host; its own summary line in the log is
  `Executed 0 tests, with 0 failures (0 unexpected)` because the host died mid-test. The step then
  gates on `xcrun xcresulttool` + `jq` that the phase-1 case is recorded **Failed** and that phase 2
  (`testPhase2RecoverAfterKill`) ran exactly once and passed. The `jq` gates did not print their
  failure messages in either kill step, and both steps ended success.
* The watch core step ran 141 distinct cases and 142 attempts (one retry, §1.3).
* iOS UI = `SmushPhoneUITests` 8/8; watch UI = `SmushWatchUITests` 7/7 — and those classes appear in
  **no** other lane (SwiftPM has one test target, §2.3).

Skipped tests in this run (all four skips are the same pair, twice):

| Lane | Test | Reason | Log location |
|---|---|---|---|
| iOS core step | `OutboxProcessKillTests/testPhase1EnqueueSendThenDie` | `process kill test is opt-in` | `OutboxProcessKillTests.swift:143` |
| iOS core step | `OutboxProcessKillTests/testPhase2RecoverAfterKill` | `SMUSH_PROCESS_KILL_DIR is unset` | `OutboxProcessKillTests.swift:136` |
| watch core step | `OutboxProcessKillTests/testPhase1EnqueueSendThenDie` | `process kill test is opt-in` | `:143` |
| watch core step | `OutboxProcessKillTests/testPhase2RecoverAfterKill` | `SMUSH_PROCESS_KILL_DIR is unset` | `:136` |

Conditional `XCTSkip` sites that did **not** fire in this run (so no skip line for them):
`AppDataIsolationTests.swift:641,1171,1218` (symlink-refusing host FS), `DPoPTests.swift:85`
(missing `protocol/fixtures/dpop/*.json`), `LiveTLSTests.swift:24` (TLS descriptor unset),
`RealServerReplayTests.swift:101` (replay descriptor unset), `ReleaseVerifierTests.swift:51,105,157`
(missing signed-manifest / shared counter fixtures), `TreeValidatorTests.swift:54`. Both test servers
were started by earlier steps in these jobs, so the descriptor-guarded tests really ran —
`LiveTLSTests` 8/8 and `RealServerReplayTests` 4/4 pass in the core and iOS lanes.

### 1.3 One masked flake in the green run

`watchOS simulator / Run SmushCoreTests on watchOS Simulator` used
`-retry-tests-on-failure -test-iterations 2` and log lines

```
Test Case '-[SmushCoreTests.LiveTLSTests testCrossOriginHostRedirectRefused]' failed (27.525 seconds).
Test Case '-[SmushCoreTests.LiveTLSTests testCrossOriginHostRedirectRefused]' started (Iteration 2 of 2).
Test Case '-[SmushCoreTests.LiveTLSTests testCrossOriginHostRedirectRefused]' passed (0.078 seconds).
Test Suite 'LiveTLSTests' failed at 2026-12-05 01:56:50.911.
	 Executed 9 tests, with 1 failure (0 unexpected) in 27.865 (27.870) seconds
```

The job still concluded success, and the lane's own report step printed
`SmushCoreWatchTests: 0 test(s) failed for good` plus
`##[warning]SmushCoreWatchTests :: LiveTLSTests/testCrossOriginHostRedirectRefused() (2 attempts, 1 failed)`.
The same test passed on its single attempt elsewhere at this commit — `passed (0.081 seconds)` in the
macOS core lane (run 47463980289, no retry flags there) and `passed (1.287 seconds)` in the iOS core
step — so the flake is watchOS-lane-local. The iOS core step has **no** retry flags, so an
iOS-core flake would have failed the run instead of hiding.

## 2. Source inventory vs. what the lanes run

Parsed from `clients/apple/**/Tests/**/*.swift` (41 files, 40 XCTestCase classes, 246 test methods):

* `Packages/SmushCore/Tests/SmushCoreTests/` — 38 classes, 231 methods (plus `TestResources.swift`, a
  helper `enum` with no tests).
* `Tests/PhoneUITests/SmushPhoneUITests.swift` — 8 methods. `Tests/WatchUITests/SmushWatchUITests.swift` — 7.

**Headline result: at `44da1fb14` every one of the 246 source test methods appears as a
`Test Case … started/passed/failed/skipped` line in at least one lane of the audited runs.**
The set difference in both directions is empty (`compare.py` → "in source but never …" empty,
"in logs but not matched" empty). There is no silently un-compiled or renamed-away Swift test.
What *is* uneven is per-lane coverage, and each gap has a mechanical reason:

### 2.1 Watch lane: 141 of 231 (90 methods missing), fully accounted for

| Class | Methods | Why absent from the watch core step | Where it does run |
|---|---:|---|---|
| DebugSessionClientTests | 11 | `-skip-testing:SmushCoreTests/DebugSessionClientTests` in `apple-simulator.yml` (watchOS does not route URLSession through custom `URLProtocol`) | core + iOS lanes |
| OutboxTests | 15 | same, `-skip-testing` | core + iOS |
| OutboxReplayContractTests | 1 | same, `-skip-testing` | core + iOS |
| SecurityHardeningTests | 16 | same, `-skip-testing` | core + iOS |
| SyncAndMockServerTests | 6 | same, `-skip-testing` | core + iOS |
| DPoPRecoveryTests | 6 | same, `-skip-testing` | core + iOS |
| OutboxLostResponseTests | 2 | same, `-skip-testing` | core + iOS |
| RealServerReplayTests | 4 | same, `-skip-testing` (step name says "minus URLProtocol-mock network classes") | core + iOS |
| SyncServicePendingAckReadErrorTests | 10 | **whole file** wrapped in `#if !os(watchOS)` (`SyncServicePendingAckReadErrorTests.swift:5…359`) → not compiled into the watchOS test target at all | core + iOS |
| VoiceTranscriptionTransportTests | 1 | **whole file** `#if !os(watchOS)` (`:5…68`) | core + iOS |
| AckDetailBoundsTests | 16 of 17 | method bodies from `AckDetailBoundsTests.swift:221` to `:1603` sit in one `#if !os(watchOS)` block; only `testBoundedAckDetailRespects512UnicodeScalarLimit` (`:204`, outside the block) compiles for watchOS — the log shows exactly `1` for this class | core + iOS (17/17) |
| ServerCapabilityMethodTests | 2 of 8 | `#if !os(watchOS)` at `:440…788` removes `testDPoPServerCapabilityClientRoutesHeadersAndMappings` and `testDPoPServerCapabilityClientMapsHTTPAndTransportErrors`; log shows `6` | core + iOS (8/8) |

61 (eight `-skip-testing` classes) + 11 (two whole-file classes) + 16 + 2 = **90** = 231 − 141 ✓.

### 2.2 Core lane: 231 of 231, but zero UI coverage

`swift test` in `Packages/SmushCore` builds only the SwiftPM `.testTarget("SmushCoreTests")`.
`SmushPhoneUITests` (8) and `SmushWatchUITests` (7) exist only as XcodeGen `bundle.ui-testing`
targets (`clients/apple/project.yml`), so they appear in **no** Apple core run — only in the
`Run SmushPhoneUITests…` / `Run SmushWatchUITests…` steps of Apple Simulator CI. That workflow is
`push: branches: [main]` + `workflow_dispatch` only, so UI-test evidence cannot exist on a PR
(the core lane is the only pre-merge Swift signal, and it has no UI tests by construction).

### 2.3 Target/manifest facts behind the above

* `Packages/SmushCore/Package.swift`: single test target `SmushCoreTests`, `path: "Tests/SmushCoreTests"`,
  `resources: [.copy("Resources")]`, platforms `.watchOS(.v10) .iOS(.v17) .macOS(.v14)`. No `exclude`/`sources`
  filters, so every `.swift` in that directory is compiled on every platform — the only way a class can be
  missing on one platform is the `#if !os(watchOS)` blocks of §2.1.
* `clients/apple/project.yml`: `SmushCoreTests` is a `bundle.unit-test` (iOS 17) whose sources are the same
  directory with `Resources/**` excluded from compile and added back as a folder resource; the `SmushPhone`
  app scheme lists testTargets `[SmushCoreTests, SmushPhoneUITests]`; `SmushWatch` lists `[SmushWatchUITests]`.
  So on iOS the *same* sources run twice, once through Xcode (`-project Smush.xcodeproj -scheme SmushPhone
  -only-testing:SmushCoreTests`) and once through SwiftPM.
* `apple-core-macos.yml` sets `xcodegen: false` in the shared setup action, hence no `.xcodeproj` there.

## 3. Validator-parity and counter-parity Swift tests, at/after `e90a2a3`

`e90a2a3` ("Apple ConfigCacheTests: hoist try await out of XCTAssertEqual autoclosures") is itself a
fix to the validator-parity test file: the immediately preceding core run
`47458676860` (`960b1fc75`) failed to **compile** it, with seven verbatim
`ConfigCacheTests.swift:144:34 … :180:34: error: 'async' call in an autoclosure that does not support
concurrency` lines. Before `e90a2a3` these tests therefore never executed on Apple at all.

Read from the four green core-lane logs (§0):

| Run (commit) | `ConfigCacheTests` | `testPropertyNamesAndNotRefuseIncompatibleConfig` | `CounterParityTests / testSignedCounterRendersSharedTrees` |
|---|---|---|---|
| 47459991429 (`e90a2a3ce`) | 3 executed → 3 passed | `passed` | `passed` |
| 47461180723 (`31d2d9b59`) | 3 executed → 3 passed | `passed` | `passed` |
| 47463980289 (`44da1fb14`) | 3 executed → 3 passed | `passed` | `passed` |
| 47466288457 (`4e520deb2`) | 3 executed → 3 passed | `passed` | `passed` |
| 47463980361 sim (`44da1fb14`) | iOS 3/3 pass; watch 3/3 pass | `passed` in both lanes | `passed` in both lanes |

So: **yes — the propertyNames/`not` validator-parity test and the counter parity test ran and passed in
the Apple core lane at every green run from `e90a2a3` through the tip, and also in both simulator lanes
at `44da1fb`.**

Parity-fixture provenance around those runs (from `git show`, not from logs):

* `31d2d9b` is the RR33-002 commit that regenerated `fixtures/parity/counter/{bundle.js,signed-release.json}`
  **and** the Apple copy. At `e90a2a3` the Apple copy was byte-identical to the Go fixture
  (md5 `1710db50` / `bcd3c70c`), and so it is at `31d2d9b` (`3d7a6425` / `e2611feb`) and at `44da1fb`.
  ⇒ the counter parity test proved green on the *pre*-RR33 bundle at `e90a2a3`, and on the
  RR33-regenerated bundle from run `47461180723` onward.
* The Go side has its own guard (`internal/releases/parity_test.go`: `TestCounterParity` for the
  fixture bytes and `TestAppleCounterParityFixtureCopy` for the Apple directory copy), so a drifted Apple
  copy fails Linux core; the Apple lane is what proves the copied bundle still renders the shared trees.
* Caveat worth recording: `testPropertyNamesAndNotRefuseIncompatibleConfig` asserts **hand-written inline**
  schema/value pairs derived from `protocol/capabilities/{db,navigation,files}.json`; it does not read a
  shared vector file. The shared vectors live in `internal/appconfig/keywords_test.go` (Go) and
  `clients/android/core/src/test/resources/config-schema-vectors.json` (Android, `ConfigSchemaTest`).
  The test's own doc comment says this. So its green status proves Swift-side behaviour, not byte-level
  vector parity with Go/Android.

## 4. Gaps this audit leaves open

1. `gh run view --log` gives the console text; per-test statuses inside the `.xcresult` bundles
   (attachments/screenshots, the phase-1 "Failed" record) were **not** independently read — for the kill
   steps this report only shows that the steps' own `jq` gates stayed silent and the steps succeeded.
2. The tip Simulator CI run (`47466288428`) was still in progress, so this audit's latest simulator
   evidence is one commit behind the latest core evidence.
3. The Apple conformance report claims `Not claimed by any case 365` of `Tests read 387` for Apple:
   ~94% of executed Apple tests are not mapped to a `fixtures/conformance` requirement. Not checked
   case-by-case here (needs the `conformance-apple.json` artifact).
4. `OutboxProcessKillTests` gets no assertion coverage in the core lane at all (§1.1); the simulator
   lanes are its only runner, and `apple-simulator.yml`'s `push.paths` list (lines 7-32) does **not**
   include `cmd/**`, while `apple-core-macos.yml` does (line 27, with a comment saying its own replay/TLS
   servers are built from `cmd/**` + `internal/**`). A change confined to `cmd/**` therefore refreshes
   the core lane's real-server evidence but leaves the simulator kill-step evidence stale — the same P7
   hole the core-lane comment names, still open on the simulator side. (Read from the YAML, not from logs.)
5. The watch core lane's `-retry-tests-on-failure` hid one real failure in an otherwise green run (§1.3);
   the iOS core lane has no retry, so flake handling is inconsistent between the two core runners.
