# `docs/TEST-MATRIX.md` reference audit (paths, test names, commands)

Audited at working tree `34c8a3b` (main), with other workers' uncommitted edits present in
the tree. Scope: every row of `docs/TEST-MATRIX.md` — check that each cited file exists and
each cited test class / method / func name is present, and re-run the cited Go tests where
the row claims a pass and the package is fast (`internal/api` and slow packages skipped).

Method: `find` / `grep` across `internal/`, `packages/`, `web/`, `tooling/`, `examples/`,
`e2e` specs, `clients/`, `scripts/`, `.github/workflows/`, `protocol/fixtures/`, plus
`flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -run '^<Name>$' ./<pkg>/` for the
Go names. CI run ids, workflow conclusions and SHAs quoted in the matrix were verified only
as *existing objects* (`git cat-file -t`) — no `gh` queries were re-run, so every
"observed CI" claim is carried forward unchanged.

## Verdict summary

* 0 cited test files missing.
* 0 cited test class / method / func names missing (all Android, Apple, Go and Node names
  present, and the case counts the matrix asserts are correct).
* 5 corrections applied to `docs/TEST-MATRIX.md` across 4 edits (details per row below):
  one dangling section anchor, the stale watchOS signing flags, the missing watchOS retry
  flags, one stale CI step name, and one stale "four steps sign" count that went out of
  date with `e5550f4`.
* No "Missing tests" entries — see the last section.

## Main matrix, row by row

| Row | Cited artifacts checked | Result |
|---|---|---|
| Linux gate (`make verify`, `scripts/verify.sh`, `ONLY_STEPS`, `SKIP_SMOKE=1`) | `Makefile:91 verify`, `scripts/verify.sh`; steps `fmt`, `test-redaction`, `python-lock`, `workflows`, `engine-versions`, `third-party`, `test-go`, `test-ts`, `sdk-fixture`, `a2ui-android-fixture`, `test-engine`, `build`, `test-e2e`, smoke guard (`SKIP_SMOKE`) | OK — every step named by the row's prose exists |
| Go unit and race (`make test-go`) | `Makefile:64` runs `go vet ./...`, `go test ./...`, `CGO_ENABLED=1 go test -race ./...` behind a `command -v cc` guard | OK — matches "race is skipped without a C compiler" |
| API wire/integration (`go test ./internal/api/`) | `internal/api/` exists, incl. `jobs_sigkill_test.go` with `TestJobsSurviveSIGKILL` (cited in the intro as the `660cca7` flake) | OK — **run skipped** per brief (`internal/api`) |
| Go regression coverage | `internal/snapshots/rekey_routes_test.go` → `TestBackupKeyRoutes`; `internal/jobs/hash_upgrade_test.go` → `TestLegacyHashUpgradeReplay`; `internal/permissions/revocations_test.go` → `TestRevokeTombstoneAndAudit`; `internal/snapshots/config_revocations_test.go` → `TestRevocationEvidenceAndConfigAge`; `internal/devices/dpop_htu_test.go` → `TestVerifyProofEscapedPath` + `TestRequestURL` (in `internal/devices/dpop_test.go:413`); `internal/pairing/pairing_test.go` → `TestEnrollmentRetention`; packages `internal/objects`, `internal/idempotency`, `internal/releases` (`TestCounterParity`, plus the Apple catalog copy guard `TestAppleCounterParityFixtureCopy`) | OK — all present; all named tests re-ran green (see "Go test runs") |
| TypeScript Vitest per package | `pnpm -r --filter './packages/*' --filter ./web --filter ./tooling --filter './examples/*' run test` (root `package.json:11`); `packages/{protocol,runtime,ui,sdk,react,preview}`, root `tooling/`, `web/`, `examples/*` all have `test` scripts; `@smush/testing` suites in `packages/testing/test/{host,files,conformance,fakes,units}.test.ts`; preview `files.*` provider `packages/preview/src/providers/files.ts`; bridge goldens `protocol/fixtures/bridge/` (`request-db-*.json`, `request-files-*.json`, `response-db-*`, `response-files-*`) driven by `packages/protocol/test/fixtures.test.ts` | OK |
| SDK drift and fixture checks | `pnpm sdk:check` (root `package.json:15`), `scripts/regen-sdk-fixture.sh`, `scripts/regen-a2ui-android-fixture.sh` | OK |
| Playwright browser E2E | `make test-e2e` → `pnpm test:e2e` = `web` then `@smush/preview`; specs `web/e2e/console.spec.ts`, `packages/preview/e2e/preview.spec.ts` | OK |
| Agent workflow | `scripts/test-agent-workflow.sh`, Linux job `agent-workflow` | OK |
| Standalone scaffold | `scripts/test-standalone-scaffold.sh`, Linux job `standalone-scaffold` | OK |
| Out-of-repo deploy preview | `make e2e-preview` → `scripts/e2e-preview.sh`, Linux job `e2e-preview` | OK |
| Native QuickJS shim tests | `make test-engine` → `scripts/fetch-quickjs.sh` + `make -C engines/quickjs/shim test` (`engines/quickjs/shim/test/` present) | OK |
| Android JVM core/app | `:core:test` suite names `RealServerReplayTest` (`clients/android/core/src/test/kotlin/com/smush/core/RealServerReplayTest.kt:57`), `AppDataIsolationTest`, `OutboxDiskFullTest` (core copy), `CounterParityTest`; gradle tasks in the CI step match `.github/workflows/android.yml` (`Test Android with real replay server` step) verbatim, incl. `:quickjs:assembleDebug` | OK |
| Android instrumented | all ten app `androidTest` classes exist (`ShellTest`, `RendererComposeTest`, `A2uiStarterTest`, `HealthCandidateIsolationTest`, `ReleaseRecoveryTest`, `OutboxPersistenceTest`, `OutboxKillTest`, `OutboxDiskFullTest` app copy, `LauncherTwoAppsTest`, `LauncherCrashRecoveryTest`, `OutboxInFlightKillTest`, `OutboxProcessDeathTest`, `AppDataIsolationInstrumentedTest`) plus `clients/android/quickjs/src/androidTest/.../{CounterParityTest,SdkBundleTest,QuickJsEngineTest,QuickJsEngineFaultTest}.kt`; `clients/android/scripts/ci-emulator-test.sh` exists and contains the write / `adb shell am force-stop com.smush.app` / verify `-e killedPid` phases and `-Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true` | OK — note the `ApplicationExitInfo` check lives inside `OutboxProcessDeathTest.kt:52` (in-test), not the shell script; wording accepted |
| Apple core iOS | `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/{CounterParityTests,LiveTLSTests,AckDetailBoundsTests,LaunchOptionsTests,BridgeFixtureTests,AppDataIsolationTests,AppCollectionsTests,OutboxSuspendFlusherTests,RealServerReplayTests}.swift` all exist; quoted `xcodebuild` flags match the `Run SmushCoreTests on iOS Simulator` step | OK |
| Apple core watchOS | eight `-skip-testing` options in the workflow = the eight listed in the matrix (7 URLProtocol-mock classes + `RealServerReplayTests`) | **Fixed (stale command)**: the step now runs `CODE_SIGNING_ALLOWED=NO` (was `YES` + `CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`, changed in `e5550f4`) and adds `-retry-tests-on-failure -test-iterations 2` (added in `30ec203`). Also corrected the iOS row's "the four simulator test steps ad-hoc sign" → "the three host-app simulator test steps", since the watchOS package step is now the unsigned exception. |
| Apple Watch/Phone UI | `clients/apple/Tests/{WatchUITests/SmushWatchUITests.swift,PhoneUITests/SmushPhoneUITests.swift}`; `SmushPhoneUITests.testOutboxSurvivesProcessKill` at `SmushPhoneUITests.swift:152`; retry/timeouts/signing flags match the `Run SmushWatchUITests on watchOS Simulator` and `Run SmushPhoneUITests on iOS Simulator` steps | OK |
| Live TLS | `scripts/livetls` (`go build -o "$tls_dir/livetls-server" ./scripts/livetls`) matches the `Start live TLS test server` step; `SMUSH_TLS_DESCRIPTOR` env exported into both core steps | OK |
| Apple conformance evidence (`AC-30`) | steps `Export xcresult test results to JSON` and `Generate Apple conformance report` exist; `node scripts/conformance-report.mjs --apple` supported | **Fixed (stale step name)**: `Upload … conformance-apple` → the upload is an *unnamed* `actions/upload-artifact` step whose artifact is `conformance-apple`; the only named upload step in that job is `Upload test results and screenshots`. Sibling claims checked: `conformance-linux` (Linux), `conformance-android-build` / `-emulator` (Android) exist. |
| License audit / notices / SBOM | `scripts/license-audit.mjs` supports `--require-engine-source`, `--sbom`, `--markdown`; `make license-audit` runs it bare; Security job `license-and-sbom` | OK |
| Secret scan | `make secret-scan` → `scripts/secret-scan.sh`; `scripts/test-secret-scan.sh`; `.gitleaks.toml`; Security job `gitleaks` | OK |
| Python lock guard | `scripts/check-python-lock.sh`, verify step `python-lock` | OK |
| OCI integration | `make test-oci` → `go test -tags oci ./internal/backend/oci/...`; `internal/backend/oci/integration_test.go` present; OCI job `oci` | OK (not run — needs rootless Podman) |
| Vulnerability/advisory scans | Security job `govulncheck` runs `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...`; job `js-advisories` runs `pnpm audit --prod --audit-level high --json` | OK |
| Physical devices / live provider | `docs/RELEASE-CHECKLIST.md`, `docs/PROVIDERS-LIVE-TEST.md` exist | OK — row already claims no result |
| WatchOS exclusion list paragraph | `clients/apple/Packages/SmushCore` scheme `SmushCore` (project.yml:155) and `SmushCoreTests` target; eight skip options | OK — the workflow comment above the step still says "seven classes" next to eight options (already recorded as a caveat in the matrix; outside this file, not touched) |

## "New suites since `0bc033e`" table, row by row

| Suite cited | Where it lives | Result |
|---|---|---|
| `scripts/testserver` harness + `TestFixture` | `scripts/testserver/main_test.go` (`TestFixture`), also `internal/releases/fixtures_test.go` | OK — `go test ./scripts/testserver/` green |
| `RealServerReplayTest.persistedOutboxReplaysAgainstRealServer` | `clients/android/core/src/test/.../RealServerReplayTest.kt:57` | OK (not run — needs Gradle lock + descriptor; assumes out without `SMUSH_TESTSERVER_DESCRIPTOR`) |
| `RealServerReplayTests.testPersistedOutboxReplaysAgainstRealServer` | `clients/apple/.../RealServerReplayTests.swift:50` | OK (no Swift toolchain here) |
| `OutboxInFlightKillTest.replaysSendingRowAfterProcessKill` | `.../OutboxInFlightKillTest.kt:27` | OK |
| `OutboxProcessDeathTest.writeThenVerifyAfterForceStop` + `OutboxKillWriterActivity` | `.../OutboxProcessDeathTest.kt:22`; helper `clients/android/app/src/debug/kotlin/com/smush/app/OutboxKillWriterActivity.kt` (+ debug manifest entry) | OK |
| `SmushPhoneUITests.testOutboxSurvivesProcessKill` (test-only `-SmushOutboxProbe`, DEBUG) | `clients/apple/Tests/PhoneUITests/SmushPhoneUITests.swift:152`; flag referenced in the Release exclusion step and `LaunchOptionsTests` | OK |
| `AppDataIsolationTest` (4 cases incl. `fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation`, `a7e5cfc`) | exactly 4 `@Test` methods, incl. that name | OK |
| `AppDataIsolationInstrumentedTest` (3 cases incl. symlinked foreign release quarantine) | exactly 3 `@Test` methods | OK |
| `AckDetailBoundsTests` (10 cases incl. `testPendingAckWriteFailureIsRetriedAndSurvivesRestart`, `bae9dcd`) | 10 `func test…`, that method at line 1141 | OK |
| `LaunchOptionsTests` (4 cases) | 4 `func test…` | OK |
| Release-build fixture/flag exclusion check | step `Build Release apps and verify test-only fixtures and flags are excluded`, greps `-SmushFixtureApps` / `-SmushOutboxProbe` | OK |
| `TestBackupKeyRoutes` in `internal/snapshots/rekey_routes_test.go` | line 15 | OK — re-ran green |
| `TestLegacyHashUpgradeReplay` in `internal/jobs/hash_upgrade_test.go` | line 13 | OK — re-ran green |
| `scripts/check-workflows.test.mjs` (20 node:test cases) + `check-workflows.mjs --quiet` | 20 `test(` occurrences; verify step `workflows` runs exactly the quoted command | OK (node tests not re-run here) |
| `scripts/check-engine-versions.test.mjs` (11 cases) + parity guard | 11 `test(`; verify step `engine-versions` | OK |
| `scripts/conformance-report.test.mjs` (18 cases) | 18 `test(`; row correctly says no `make` target / verify step / CI job runs it | OK |
| Android conformance artifacts | `Generate Android conformance report` steps + `name: conformance-android-build` / `-emulator` uploads | OK |
| Apple flaky-test report step | `Report retried (flaky) UI tests` | OK — since `30ec203` it also covers the watch core bundle; row wording ("after stale `.xcresult` bundles are cleared before each UI step") is still true and reporting-only |
| `OutboxDiskFullTest` (Android) | `clients/android/core/src/test/.../OutboxDiskFullTest.kt` and `clients/android/app/src/androidTest/.../OutboxDiskFullTest.kt` | OK |
| Intro anchor "the suites added after `4c390aa` in [New suites since `4c390aa`]" | no such heading exists (and never did — `git log -S` on the heading is empty); `0bc033e` is an ancestor of `4c390aa`, so the single `0bc033e` section is a superset | **Fixed** — dangling anchor rewritten to point at the one existing section |

## Go test runs (lock: `flock ~/.cache/pi-orch/smush/go.lock go test -count=1`)

```
TestLegacyHashUpgradeReplay        ./internal/jobs/        ok  0.011s (0.59s wall incl. lock wait)
TestBackupKeyRoutes                ./internal/snapshots/   ok  0.021s
TestCounterParity                  ./internal/releases/    ok  0.025s
TestRequestURL|TestVerifyProofEscapedPath  ./internal/devices/   ok  0.014s
TestRevokeTombstoneAndAudit        ./internal/permissions/ ok  0.018s
TestRevocationEvidenceAndConfigAge ./internal/snapshots/   ok  0.027s
TestBackupRekeyRouteReportsPartialProgress ./internal/snapshots/ ok  0.032s
TestEnrollmentRetention            ./internal/pairing/     ok  0.019s
./scripts/testserver/ (whole pkg)                          ok  0.033s
```

Skipped per the brief: `TestJobsSurviveSIGKILL` / anything in `internal/api` (explicitly
excluded), all Kotlin/Swift suites (Gradle lock + emulator/Xcode hosts are owned by other
rows' CI jobs; not run here), `make test-oci` (needs rootless Podman), and the three
`node --test` script gates (counts verified statically only). No test exceeded 60 s; the
longest wall time was the first `internal/jobs` invocation (38 s cold build, 11 ms test).

## Edits made to `docs/TEST-MATRIX.md`

1. Intro: `New suites since 4c390aa` (dangling section link) → folded into the
   `0bc033e` section reference, with the ancestry stated. old → new: "the suites added
   after `4c390aa` in [New suites since `4c390aa`]" → "`0bc033e` — a superset of the suites
   added after `4c390aa`, which is a descendant of `0bc033e`".
2. Apple core iOS row: "the four simulator test steps ad-hoc sign" → "the three host-app
   simulator test steps ad-hoc sign …, watchOS core is the unsigned exception (`e5550f4`)".
3. Apple core watchOS row: quoted command
   `… CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`
   → `… CODE_SIGNING_ALLOWED=NO`, and `-retry-tests-on-failure -test-iterations 2` added to
   the quoted `xcodebuild` args (`30ec203`, `e5550f4`).
4. Apple conformance row: step `Upload … conformance-apple` → unnamed
   `actions/upload-artifact` step with artifact name `conformance-apple`.

## Missing tests

None. Every test file, class, method and func name cited anywhere in
`docs/TEST-MATRIX.md` resolves to a present artifact at `34c8a3b`, including the case counts
(4 / 3 / 10 / 4 / 20 / 11 / 18) the matrix asserts. Nothing was invented or removed.

## Other caveats noticed (outside this file, not changed)

* Apple workflow comment above the watchOS core step still says "seven classes" next to
  eight `-skip-testing` options (already recorded in the matrix's closing paragraph).
* `AckDetailBoundsTests` installs `AckBoundsMockURLProtocol` (`…/AckDetailBoundsTests.swift:29`,
  used at lines 1189 and 1231) and is not in the watchOS skip list — the matrix's caveat
  stands and is confirmed against the workflow.
* The matrix's evidence table and CI run ids were not re-queried (`gh`); they are reported
  as of `2026-12-04` in the doc itself.
