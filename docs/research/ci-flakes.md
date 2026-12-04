# CI failure audit — main, 2026-12-04 (runs 03:26–14:02 UTC)

40 failed runs on main (`gh run list --branch main --status failure --limit 40`), all from 2026-12-04.
Classified from `gh run view <id> --log-failed`. Every class below maps to a fix commit unless listed as
still unfixed. Latest tip classes: `779700b2` was green on all three workflows; `c7adae35`/`e9b89356` were still running at audit time.

Note: since 8cfbc4c the Apple suites run with `-retry-tests-on-failure -test-iterations 2`, so a first-attempt
failure can still produce a green run — "fixed" below means the root cause was addressed, "masked" means only the retry hides it.

## Classification table

| Workflow | Step | Failure (test/cause) | Run(s) | Class | Fix |
|---|---|---|---|---|---|
| Apple | Run SmushCoreTests (watch pkg) | `CodeSign` nonzero exit — watchsim SwiftPM resource bundle can't be ad-hoc signed | 47269650407 | real bug (CI config) | e5550f4 |
| Apple | Run SmushCoreTests (watch) | EngineTests.testCounterEventRoundtrip — 100 ms slice overrun on loaded host | 47268052848 | test-timing flake | dea6d87 (2 s slice) |
| Apple | Run SmushCoreTests (watch) | LiveTLSTests.testCrossOriginHostRedirectRefused — transient TLS -1200 | 47271029010 | infra/test flake | 30ec203 (retry once) |
| Apple | Run SmushWatchUITests | SmushWatchUITests.testCrashedAppRecoversToLauncher (7×) — swipe inertia skipped launcher rows | 47273084366, 47275861052, 47277130598, 47277979743, 47278155000, 47279035962, 47279236267 | real UI-test bug | 044102b + 024943e (Crown steps, scroll-to-top first) |
| Apple | Run SmushCoreTests | AppDataIsolationTests.testFilesAreSandboxedPerApp — symlink-list expectation vs descriptor sandbox | 47280486189, 47281753538 | real bug (test) | 6108343 |
| Apple | Run SmushCoreTests | SDKBundleTests react counters — engine start timeout (cold wasm compile) | 47278802956 | timing flake (load) | be4377a (bytecode LRU + warm) |
| Apple | Run SmushCoreTests | Swift compile breaks in intermediate commits: `[String].union` (47284428102), `ServerStore(fileURL:)` (47285536035), async-in-autoclosure (47287216809) | 47284428102, 47285536035, 47287216809 | real bug (broken commits) | 6e3677e, 2479edc, fab5f69 |
| Apple | Run SmushCoreTests | DebugSessionClientTests.testBackgroundCloseRecoveredByExplicitStart, RealServerReplayTests.testBackendRequestReplaysWithoutDuplicateEffect (5 failures, mixed) | 47296867192 | timing flake | 7007624 (30 s wait), be4377a/8db82ac (warm backend) |
| Apple | Run SmushCoreTests | RealServerReplayTests backend replay — cold-compile TIMEOUT | 47329646572 | timing flake | be4377a |
| Apple | Verify outbox recovery after process kill | testPhase1 keychainError(-34018) | 47336115742 | real bug (test) | 7007624 (file-backed keychain) |
| Apple | Verify outbox recovery after process kill | testPhase1 HTTP 429 "too many enrollment attempts" (watch) | 47349702482 | real bug (CI pairing limit) | 3e4fed2 (PairingPerIPLimit; testserver 1000) |
| Apple | Run SmushCoreTests | DebugSessionClientTests screenshot + background-close result timeouts | 47337665229 | timing flake | 7007624 (wait 10 s→30 s) |
| Apple | Run SmushCoreTests | AckDetailBoundsTests.testPendingAckWriteFailureIsRetriedAndSurvivesRestart (3×) | 47347169122, 47348460345, 47349588208 | real bug (RR17-003 follow-up) | a84a54d |
| Linux core | verify | TestJobsSurviveSIGKILL — listen/preview port collision | 47269034702 | test flake | 660cca7 |
| Linux core | verify: sdk-fixture | SDK bundle fixture drift after files.remove desc change | 47277130794 | real bug (drift) | 3c189e1 |
| Linux core | verify | TestCounterParity fixture drift | 47278254624 | real bug (drift) | 5ab8646 |
| Linux core | verify: third-party | THIRD-PARTY stale for new Darwin import | 47284012636 | real bug (drift) | 040308b / c3b1c4b regen |
| Linux core | verify: target-matrix | new SDK-07 gate flagged registry/gap mismatch | 47286059799 | real bug (gate drift) | df291bf + 523142a |
| Linux core | web test | Sdk.test.tsx "preview-only gap" assertion (preview now 53/53) | 47304272078 | real bug (docs/test) | 523142a |
| Security | license audit + SBOM | unknown Swift module "Darwin" | 47277979705, 47278154923 | real bug (license map) | 040308b |
| Security | license audit + SBOM | unknown Swift module "UserNotifications" | 47284012624 | real bug (license map) | c3b1c4b |
| Android | Generate Android conformance report | mapped cases "not in the android results" (AppDataIsolationTest, OutboxDiskFullTest ids) | 47287216949, 47287659049, 47288117920 | real bug (bogus case→test mappings) | df291bf + 09d0fa5 (mapping audit, 87 bad ids removed) |
| Android | android-emulator-runner | adb: failed to stat screenshots — app process killed by permission revoke in HostUiInstrumentedTest | 47305582092 | real bug (test) | 529ac6f |
| Android | Test Android with real replay server | RealServerReplayTest.persistedOutboxReplaysAgainstRealServer AssertionError (shared-server ordering) | 47329646670 (build) | real bug (test isolation) | 408d716 |
| Android | android-emulator-runner | ScheduledNotificationProcessDeathTest.verifyPhase — no active notification within 90 s | 47329646670 (emulator) | real bug (inexact alarm window) | cd09fd2 + f4e5d4d (window + 12 min poll) |
| Android | android-emulator-runner | scheduled-notification `am kill` counted stale process as active | 47349588186 | infra/test flake | b4023d4 (retry kill, SIGKILL fallback) |
| Android | android-emulator-runner | boot loop `adb: device offline`; connectedDebugAndroidTest aborted, no test names | 47259241431 | infra (emulator boot) | no dedicated fix (f64cd04, 0696434 hardening only) |

## Unfixed flakes / residual risks

1. **DebugSessionClientTests.testBackgroundCloseRecoveredByExplicitStart** — step "Run SmushCoreTests on iOS
   Simulator" (and the watch/core suites generally). Still timed out at 14:00:50Z on 455d80d
   (run 47348460345, "Timed out waiting for posted debug result 'bg-x-snap-2'" after the 30 s wait from
   7007624) — later green runs pass only because of `-retry-tests-on-failure`.
   *Suggested hardening*: don't wait a fixed wall-clock for the re-posted result — poll the debug endpoint for
   session readiness after explicit start and raise the result wait to 60 s; or have the test server signal
   "session re-armed" instead of relying on the hosted simulator's wake latency.
2. **Emulator boot flake (Android)** — run 47259241431 class: `adb: device offline` during boot; the connected
   suite aborts without test names. *Suggested hardening*: `adb wait-for-device` + `sys.boot_completed` poll
   with an explicit timeout and one emulator restart before failing the job, per docs/research/android-emulator-ci.md.
3. **Watch simulator transient TLS -1200 (LiveTLSTests)** — mitigated only by retry (30ec203). *Suggested
   hardening*: retry the TLS handshake inside the test (not the whole test) and add a small server-side
   keep-alive so the first watch-sim TLS session isn't racing listener startup.

All other 2026-12-04 failures are attributable to fixes already on main.
