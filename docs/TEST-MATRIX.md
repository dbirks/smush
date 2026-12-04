# Smush Test Matrix (T-01, T-02, AC-19)

This matrix describes the current commands and CI configuration, not proof that every
listed test passed. Evidence is the workflow-level output of `gh run list --limit 40
--json databaseId,name,conclusion,headSha`, observed 2026-12-03. A workflow failure
or pending conclusion does not identify the outcome of any individual job or test.
Some workflows use path filters, so their latest runs have different commits.

| Evidence key | Latest observed workflow run | Result | Head SHA |
|---|---|---|---|
| Linux | 47247948079 | failure | `e7b3a91cb83ceeef73200b91b0db3063d4456c42` |
| Android | 47247482929 | failure | `3a7374404fcd0b5ebd532e5954bf886fb6e112f2` |
| Apple | 47247948054 | no conclusion yet | `e7b3a91cb83ceeef73200b91b0db3063d4456c42` |
| Security | 47247947964 | success | `e7b3a91cb83ceeef73200b91b0db3063d4456c42` |
| OCI | 47243101440 | success | `2c44c4a19da8389450649097468ca719e91d8b5c` |

The latest completed Apple workflow in that output is **failure**, run 47247522285
at `8cfbc4c9e89a422c3a2970443473b8b01dc19333`. Evidence keys below refer to the
workflow results above, not individual job results. Changes after those SHAs have no
implied CI result. Simulator and emulator runs are not physical-device evidence.

The suites added after `0bc033e` are listed in
[New suites since `0bc033e`](#new-suites-since-0bc033e) below. Their evidence status is
`TBD-run`: they have landed in the commit history but no CI run id has been captured for
them yet, so no CI result is claimed for them. The only post-`0bc033e` suite with an
observed run is the instrumented `OutboxDiskFullTest`.

| Layer and coverage | Command | Local target / CI job | Latest observed CI |
|---|---|---|---|
| Linux gate: formatting, redaction, Python locks, notices, Go, TS, fixture drift, engine, build, browser E2E and binary smoke | `make verify` (`scripts/verify.sh`; `ONLY_STEPS` selects steps, `SKIP_SMOKE=1` skips smoke) | local `make verify`; Linux `verify` | Linux |
| Go unit and race: server packages, security, jobs, storage, releases and integrations | `make test-go`: `go vet ./...`, `go test ./...`, `CGO_ENABLED=1 go test -race ./...` | local `make test-go`; Linux `verify` | Linux; race is skipped by the target without a C compiler |
| API wire/integration: router and OpenAPI, deployed app flows, multi-device isolation and config sync | `go test ./internal/api/` (included in `make test-go`) | local; Linux `verify` | Linux |
| Go regression coverage: GC concurrent puts and crash boundaries, backup rekey/recovery and the backup key inventory/rekey routes (`RR6-002`), settled-winner idempotency interleaving, legacy job hash upgrade (`RR5-004`, `RR7-008`), Counter parity and Apple catalog copy guard | `go test ./internal/objects/ ./internal/snapshots/ ./internal/idempotency/ ./internal/jobs/ ./internal/releases/ ./internal/api/` (also race in `make test-go`) | local; Linux `verify` | Linux |
| TypeScript Vitest per package: protocol, runtime, UI, SDK, React, preview, tooling, web and examples | `pnpm test` recursively runs package test scripts; `make test-ts` also builds, typechecks and lints | local `make test-ts`; Linux `verify` | Linux |
| SDK drift and fixture checks | `pnpm sdk:check`; `bash scripts/regen-sdk-fixture.sh --check`; `bash scripts/regen-a2ui-android-fixture.sh --check` | `make test-ts` and `make verify`; Linux `verify` | Linux |
| Playwright browser E2E: console and preview host | `make test-e2e` → `pnpm test:e2e` (web then preview) | local Chromium; Linux `verify` | Linux |
| Agent workflow: executable `docs/AGENT-WORKFLOW.md` walkthrough | `bash scripts/test-agent-workflow.sh` | local; Linux `agent-workflow` | Linux |
| Standalone scaffold: pack SDK, init/install/build/test counter projects outside repo | `bash scripts/test-standalone-scaffold.sh` | local; Linux `standalone-scaffold` | Linux |
| Out-of-repo deploy and browser preview, including screenshot evidence | `make e2e-preview` → `scripts/e2e-preview.sh` | local Chromium; Linux `e2e-preview` | Linux |
| Native QuickJS shim tests | `make test-engine` | local; Linux `verify` | Linux |
| Android JVM core/app: API, bridge, outbox, sync/recovery, Counter parity, `OutboxDiskFullTest`, per-install isolation `AppDataIsolationTest` (`AC-07`/`AC-09`) and outbox replay against the real server `RealServerReplayTest` (`NATIVE-013`/`AC-11`); app lint and APK builds | `cd clients/android && ./gradlew :core:test :app:testDebugUnitTest :app:lintDebug :app:assembleDebug :app:assembleDebugAndroidTest :quickjs:assembleDebug`; the CI step starts `scripts/testserver` first and exports `SMUSH_TESTSERVER_DESCRIPTOR` | Android `build` (step `Test Android with real replay server`); local `make test-android` is shorter (`:core:test :app:assembleDebug`) and skips the replay suite, which needs the descriptor | Android |
| Android instrumented: `ShellTest`, `RendererComposeTest`, `A2uiStarterTest`, `HealthCandidateIsolationTest`, `ReleaseRecoveryTest`, `OutboxPersistenceTest`, `OutboxKillTest`, `OutboxDiskFullTest`, `LauncherTwoAppsTest`, `LauncherCrashRecoveryTest`, in-flight-kill replay `OutboxInFlightKillTest` and process-death pair `OutboxProcessDeathTest` (`NATIVE-013`), on-disk isolation `AppDataIsolationInstrumentedTest` (`AC-07`/`AC-09`); QuickJS `CounterParityTest`, `SdkBundleTest`, `QuickJsEngineTest`, `QuickJsEngineFaultTest` | `./clients/android/scripts/ci-emulator-test.sh` → `./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true` and screenshot pull, then the `OutboxProcessDeathTest` write / `adb shell am force-stop` / verify phases | Android `emulator`, API 35 x86_64 | Android |
| Apple core iOS: bridge, storage, sync, SDK bundles, `CounterParityTests`, `LiveTLSTests`, ack bounds and retry queue `AckDetailBoundsTests`, test-only launch flags `LaunchOptionsTests` and outbox replay against the real server `RealServerReplayTests` | From `clients/apple`: `xcodebuild test -project Smush.xcodeproj -scheme SmushPhone -only-testing:SmushCoreTests -destination "platform=iOS Simulator,id=${IOS_SIM_UDID}" -resultBundlePath build/SmushCoreTests.xcresult CODE_SIGNING_ALLOWED=NO` | Apple `apple-simulators`; local macOS `make test-apple` uses the SmushCoreTests scheme | Apple |
| Apple core watchOS: same suite except eight skipped classes (seven URLProtocol mock classes plus iOS-only `RealServerReplayTests`), including live TLS, Counter parity, `AckDetailBoundsTests` and `LaunchOptionsTests` | From `clients/apple/Packages/SmushCore`: `xcodebuild test -scheme SmushCore -only-testing:SmushCoreTests` with the eight `-skip-testing` options listed below, `-destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}" -resultBundlePath "$GITHUB_WORKSPACE/clients/apple/build/SmushCoreWatchTests.xcresult" CODE_SIGNING_ALLOWED=NO` | Apple `apple-simulators` | Apple |
| Apple Watch and Phone UI: counter, pairing, launcher two-app state, crash recovery and Phone outbox survival across a real process kill (`SmushPhoneUITests.testOutboxSurvivesProcessKill`, `NATIVE-011`) | From `clients/apple`, run `xcodebuild test -project Smush.xcodeproj -scheme SmushWatch -only-testing:SmushWatchUITests -retry-tests-on-failure -test-iterations 2 -destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}" -resultBundlePath build/SmushWatchUITests.xcresult CODE_SIGNING_ALLOWED=NO`; repeat for `SmushPhone` / `SmushPhoneUITests`, iOS destination and `build/SmushPhoneUITests.xcresult` | Apple `apple-simulators` | Apple; one retry for a failed UI test, with attempts retained in xcresult, addresses intermittent hosted simulator launch timeouts |
| Live TLS: real URLSession, SPKI match/mismatch and redirect/HTTP refusal | `go build -o "$tls_dir/livetls-server" ./scripts/livetls`, start with two temporary certificates and descriptor, then the iOS and watchOS core commands above with `TEST_RUNNER_SMUSH_TLS_DESCRIPTOR` | Apple `apple-simulators` starts and stops server and removes certificates | Apple |
| License audit and notices/SBOM | `node scripts/license-audit.mjs --require-engine-source`; `node scripts/license-audit.mjs --sbom dist/sbom.json`; `node scripts/license-audit.mjs --markdown` compared with `docs/THIRD-PARTY.md` | local `make license-audit` (without CI's extra flag), `make verify` notice check; Security `license-and-sbom` | Security; Linux for notice check |
| Secret scan and regression | `make secret-scan`; `bash scripts/test-secret-scan.sh` where available; CI history scan `gitleaks git --config .gitleaks.toml --redact --no-banner .` | local; Security `gitleaks` | Security |
| Python lock guard | `bash scripts/check-python-lock.sh` | local `make verify`; Linux `verify` | Linux |
| OCI integration | `make test-oci` → `go test -tags oci ./internal/backend/oci/...` | local with rootless Podman; OCI `oci` | OCI |
| Vulnerability/advisory scans | `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...`; `pnpm audit --prod --audit-level high` | Security `govulncheck`, `js-advisories` | Security |
| Physical devices and live provider | owner procedures in `docs/RELEASE-CHECKLIST.md` and `docs/PROVIDERS-LIVE-TEST.md` | owner-run | Not observed; no hardware or live provider result claimed |

The watchOS exclusions are `-skip-testing:SmushCoreTests/DebugSessionClientTests`,
`OutboxTests`, `OutboxReplayContractTests`, `SecurityHardeningTests`,
`SyncAndMockServerTests`, `DPoPRecoveryTests`, `OutboxLostResponseTests` and
`RealServerReplayTests` (each latter name has the same `-skip-testing:SmushCoreTests/`
prefix). The first seven use custom URLProtocol mock servers, which the workflow
documents as unsupported by watchOS URLSession; they run on iOS. `RealServerReplayTests`
is skipped on watchOS for a different reason: it reads the `scripts/testserver` descriptor
that the workflow exports only into the iOS core step. LiveTLSTests uses a real server on
both platforms.

## New suites since `0bc033e`

Commit range `0bc033e..HEAD` as inspected with `git log --oneline` and `git show --stat`.
`TBD-run` means the suite is in the history and wired into the command/CI job named here,
but no workflow run id or test outcome has been captured for it; `landed, awaiting CI run`
is the evidence status. Nothing in this table is device evidence, and no row below claims
an Apple compile or an emulator run that was not performed.

| Suite | Requirement IDs | Platform / layer | Command or CI job that runs it | Evidence |
|---|---|---|---|---|
| `scripts/testserver` in-process real API harness and `TestFixture` | NATIVE-011, NATIVE-013, AC-11 | Go, server-side harness | `go test ./scripts/testserver/` (part of `make test-go` and Linux `verify`); the binary is also built and started by Android `build` and Apple `apple-simulators` | landed, awaiting CI run (`TBD-run`) |
| `RealServerReplayTest.persistedOutboxReplaysAgainstRealServer` | NATIVE-013, AC-11 | Android JVM (`core` unit test) | Android `build` step `Test Android with real replay server` (`:core:test` with `SMUSH_TESTSERVER_DESCRIPTOR` set; the test assumes out when the variable is unset, so local `make test-android` does not exercise it) | landed, awaiting CI run (`TBD-run`) |
| `RealServerReplayTests.testPersistedOutboxReplaysAgainstRealServer` | NATIVE-011, AC-11 | Apple, iOS simulator (`SmushCoreTests`) | Apple `apple-simulators` step `Run SmushCoreTests on iOS Simulator`; explicitly skipped on the watchOS core step | landed, awaiting CI run (`TBD-run`) |
| `OutboxInFlightKillTest.replaysSendingRowAfterProcessKill` | NATIVE-013 | Android instrumented, API 35 x86_64 emulator | Android `emulator` → `clients/android/scripts/ci-emulator-test.sh` (`connectedDebugAndroidTest`) | landed, awaiting CI run (`TBD-run`) |
| `OutboxProcessDeathTest.writeThenVerifyAfterForceStop` and `OutboxKillWriterActivity` helper | NATIVE-013 | Android instrumented, API 35 x86_64 emulator | Android `emulator` → `ci-emulator-test.sh` write phase, host-side `adb shell am force-stop com.smush.app`, verify phase with `-e killedPid`, plus the `ApplicationExitInfo` check | landed, awaiting CI run (`TBD-run`); compiled, not yet observed on an emulator |
| `SmushPhoneUITests.testOutboxSurvivesProcessKill` | NATIVE-011 | Apple UI, iOS simulator | Apple `apple-simulators` step `Run SmushPhoneUITests on iOS Simulator` (test-only `-SmushOutboxProbe`, DEBUG build) | landed, awaiting CI run (`TBD-run`); uncompiled in the source commit |
| `AppDataIsolationTest` (3 cases: isolation/restart, escaping guest paths, release-file scoping) | AC-07, AC-09 | Android JVM (`core` unit test) | Android `build` (`:core:test`) | landed, awaiting CI run (`TBD-run`); the source commit reports 3/3 passing locally, not re-observed for this matrix refresh |
| `AppDataIsolationInstrumentedTest` (3 cases incl. symlinked foreign release quarantine) | AC-07, AC-09, RR7-009 | Android instrumented, API 35 x86_64 emulator | Android `emulator` → `ci-emulator-test.sh` | landed, awaiting CI run (`TBD-run`) |
| `AckDetailBoundsTests` (9 cases: 512-scalar clamp, per-app pending-ack persistence and replay, non-retryable 4xx, stale-sequence drop, dedupe + newest-16 cap, transient read error, no overwrite of unread queue) | RR6-001, RR7-002, RR7-003, RR7-004, RR7-005, RR8-004 | Apple core, iOS simulator and watchOS (not in the skip list) | Apple `apple-simulators` core steps for both platforms | landed, awaiting CI run (`TBD-run`); uncompiled in the source commits. Two cases install a URLProtocol mock and are not in the watchOS skip list — see the note below |
| `LaunchOptionsTests` (4 cases: test-only flags parsed in DEBUG and empty in Release, flag without value ignored, Release-safe/demo flags unaffected) | RR7-001 | Apple core, iOS simulator and watchOS | Apple `apple-simulators` core steps for both platforms | landed, awaiting CI run (`TBD-run`); uncompiled in the source commit |
| Release-build fixture/flag exclusion check (builds both apps in Release, fails on `fixture-*` resources or the `-SmushFixtureApps` / `-SmushOutboxProbe` strings in the binaries) | RR8-003 | Apple, Release build step (no tests executed) | Apple `apple-simulators` step `Build Release apps and verify test-only fixtures and flags are excluded` | landed, awaiting CI run (`TBD-run`); RR8-003 recorded as unverified in `4c390aa` |
| `TestBackupKeyRoutes` (`/admin/backups/keys` inventory, `/admin/backups/rekey` dry-run default, unrestricted-admin only) | RR6-002, RR7-006, RR7-007 | Go server, control DB via `testutil.DB` | `go test -run TestBackupKeyRoutes ./internal/snapshots/` (in `make test-go`, Linux `verify`) | landed, awaiting CI run (`TBD-run`) |
| `TestLegacyHashUpgradeReplay` extended to compare limits, schedule, generation and `safeToRetry` | RR5-004, RR7-008 | Go server | `go test -run TestLegacyHashUpgradeReplay ./internal/jobs/` (in `make test-go`, Linux `verify`) | landed, awaiting CI run (`TBD-run`) |
| `scripts/check-workflows.test.mjs` (20 node:test cases) plus the `check-workflows.mjs` lint it feeds (unpinned actions, missing/read-only permissions, publish/push commands, non-`GITHUB_TOKEN` secrets) | P-18 | Node script gate | `node --test scripts/check-workflows.test.mjs && node scripts/check-workflows.mjs --quiet` — `make verify` step `workflows`; Linux `verify` | landed, awaiting CI run (`TBD-run`); 20/20 pass locally on Node 26 at this commit |
| `scripts/check-engine-versions.test.mjs` (11 node:test cases) plus the native/preview/server QuickJS-NG parity guard | R-01 | Node script gate | `node --test scripts/check-engine-versions.test.mjs && node scripts/check-engine-versions.mjs` — `make verify` step `engine-versions`; Linux `verify` | landed, awaiting CI run (`TBD-run`); 11/11 pass locally at this commit |
| `scripts/conformance-report.test.mjs` (11 node:test cases for JUnit XML ingest of Android unit + instrumented results) | AC-30 | Node script gate | `node --test scripts/conformance-report.test.mjs`; no `make` target, `verify.sh` step or CI job runs this file yet, unlike the two guards above | landed, awaiting CI run (`TBD-run`) and not yet wired into any job; the report it tests is exercised by the CI step below |
| Android conformance artifacts (`conformance-android-build.*` from unit-test XML, `conformance-android-emulator.*` from instrumented XML) | AC-30 | GitHub Actions artifacts | Android `build` and `emulator` steps `Generate Android conformance report` + `actions/upload-artifact`; missing results stay not-run | landed, awaiting CI run (`TBD-run`) |
| Apple flaky-test report (Repetition nodes via `jq`, `python3` fallback; never fails the job) | AC-19 support (not a pass/fail gate) | Apple CI reporting step | Apple `apple-simulators` step `Report retried (flaky) UI tests`, after stale `.xcresult` bundles are cleared before each UI step | landed, awaiting CI run (`TBD-run`); reporting only, produces no test result |
| `OutboxDiskFullTest` (Android) | NATIVE-013 support | Android instrumented, API 35 x86_64 emulator | Android `emulator` → `ci-emulator-test.sh` | **Pass observed by the orchestrator on the emulator in Android run 47254583062** at `b5e7bf27de974d9b0b6a4741bf368b68226d4612`, after `31aa6f7` kept the real `SQLiteFullException`; that run is the Android workflow, conclusion `failure`, with `build` success and `emulator` failure (`gh run view 47254583062`), and `6eb4eca` cites the same run for an unrelated instrumented signing error |

Two caveats found while refreshing this table, both outside this file: the Apple
`AckDetailBoundsTests` cases that install `AckBoundsMockURLProtocol` are not in the
watchOS `-skip-testing` list, so on watchOS those two requests go to real DNS, which the
workflow itself documents as unsupported; and the Apple workflow comment above the watchOS
core step still says "seven classes" next to eight `-skip-testing` options.
