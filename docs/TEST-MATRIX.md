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

| Layer and coverage | Command | Local target / CI job | Latest observed CI |
|---|---|---|---|
| Linux gate: formatting, redaction, Python locks, notices, Go, TS, fixture drift, engine, build, browser E2E and binary smoke | `make verify` (`scripts/verify.sh`; `ONLY_STEPS` selects steps, `SKIP_SMOKE=1` skips smoke) | local `make verify`; Linux `verify` | Linux |
| Go unit and race: server packages, security, jobs, storage, releases and integrations | `make test-go`: `go vet ./...`, `go test ./...`, `CGO_ENABLED=1 go test -race ./...` | local `make test-go`; Linux `verify` | Linux; race is skipped by the target without a C compiler |
| API wire/integration: router and OpenAPI, deployed app flows, multi-device isolation and config sync | `go test ./internal/api/` (included in `make test-go`) | local; Linux `verify` | Linux |
| Go regression coverage: GC concurrent puts and crash boundaries, backup rekey/recovery, settled-winner idempotency interleaving, legacy job hash upgrade, Counter parity and Apple catalog copy guard | `go test ./internal/objects/ ./internal/snapshots/ ./internal/idempotency/ ./internal/jobs/ ./internal/releases/ ./internal/api/` (also race in `make test-go`) | local; Linux `verify` | Linux |
| TypeScript Vitest per package: protocol, runtime, UI, SDK, React, preview, tooling, web and examples | `pnpm test` recursively runs package test scripts; `make test-ts` also builds, typechecks and lints | local `make test-ts`; Linux `verify` | Linux |
| SDK drift and fixture checks | `pnpm sdk:check`; `bash scripts/regen-sdk-fixture.sh --check`; `bash scripts/regen-a2ui-android-fixture.sh --check` | `make test-ts` and `make verify`; Linux `verify` | Linux |
| Playwright browser E2E: console and preview host | `make test-e2e` → `pnpm test:e2e` (web then preview) | local Chromium; Linux `verify` | Linux |
| Agent workflow: executable `docs/AGENT-WORKFLOW.md` walkthrough | `bash scripts/test-agent-workflow.sh` | local; Linux `agent-workflow` | Linux |
| Standalone scaffold: pack SDK, init/install/build/test counter projects outside repo | `bash scripts/test-standalone-scaffold.sh` | local; Linux `standalone-scaffold` | Linux |
| Out-of-repo deploy and browser preview, including screenshot evidence | `make e2e-preview` → `scripts/e2e-preview.sh` | local Chromium; Linux `e2e-preview` | Linux |
| Native QuickJS shim tests | `make test-engine` | local; Linux `verify` | Linux |
| Android JVM core/app: API, bridge, outbox, sync/recovery, Counter parity and `OutboxDiskFullTest`; app lint and APK builds | `cd clients/android && ./gradlew :core:test :app:testDebugUnitTest :app:lintDebug :app:assembleDebug :app:assembleDebugAndroidTest :quickjs:assembleDebug` | Android `build`; local `make test-android` is shorter (`:core:test :app:assembleDebug`) | Android |
| Android instrumented: `ShellTest`, `RendererComposeTest`, `A2uiStarterTest`, `HealthCandidateIsolationTest`, `ReleaseRecoveryTest`, `OutboxPersistenceTest`, `OutboxKillTest`, `OutboxDiskFullTest`, `LauncherTwoAppsTest`, `LauncherCrashRecoveryTest`; QuickJS `CounterParityTest`, `SdkBundleTest`, `QuickJsEngineTest`, `QuickJsEngineFaultTest` | `./clients/android/scripts/ci-emulator-test.sh` → `./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true` and screenshot pull | Android `emulator`, API 35 x86_64 | Android |
| Apple core iOS: bridge, storage, sync, SDK bundles, `CounterParityTests` and `LiveTLSTests` | From `clients/apple`: `xcodebuild test -project Smush.xcodeproj -scheme SmushPhone -only-testing:SmushCoreTests -destination "platform=iOS Simulator,id=${IOS_SIM_UDID}" -resultBundlePath build/SmushCoreTests.xcresult CODE_SIGNING_ALLOWED=NO` | Apple `apple-simulators`; local macOS `make test-apple` uses the SmushCoreTests scheme | Apple |
| Apple core watchOS: same suite except seven URLProtocol mock classes, including live TLS and Counter parity | From `clients/apple/Packages/SmushCore`: `xcodebuild test -scheme SmushCore -only-testing:SmushCoreTests` with the seven `-skip-testing` options listed below, `-destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}" -resultBundlePath "$GITHUB_WORKSPACE/clients/apple/build/SmushCoreWatchTests.xcresult" CODE_SIGNING_ALLOWED=NO` | Apple `apple-simulators` | Apple |
| Apple Watch and Phone UI: counter, pairing, launcher two-app state and crash recovery | From `clients/apple`, run `xcodebuild test -project Smush.xcodeproj -scheme SmushWatch -only-testing:SmushWatchUITests -retry-tests-on-failure -test-iterations 2 -destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}" -resultBundlePath build/SmushWatchUITests.xcresult CODE_SIGNING_ALLOWED=NO`; repeat for `SmushPhone` / `SmushPhoneUITests`, iOS destination and `build/SmushPhoneUITests.xcresult` | Apple `apple-simulators` | Apple; one retry for a failed UI test, with attempts retained in xcresult, addresses intermittent hosted simulator launch timeouts |
| Live TLS: real URLSession, SPKI match/mismatch and redirect/HTTP refusal | `go build -o "$tls_dir/livetls-server" ./scripts/livetls`, start with two temporary certificates and descriptor, then the iOS and watchOS core commands above with `TEST_RUNNER_SMUSH_TLS_DESCRIPTOR` | Apple `apple-simulators` starts and stops server and removes certificates | Apple |
| License audit and notices/SBOM | `node scripts/license-audit.mjs --require-engine-source`; `node scripts/license-audit.mjs --sbom dist/sbom.json`; `node scripts/license-audit.mjs --markdown` compared with `docs/THIRD-PARTY.md` | local `make license-audit` (without CI's extra flag), `make verify` notice check; Security `license-and-sbom` | Security; Linux for notice check |
| Secret scan and regression | `make secret-scan`; `bash scripts/test-secret-scan.sh` where available; CI history scan `gitleaks git --config .gitleaks.toml --redact --no-banner .` | local; Security `gitleaks` | Security |
| Python lock guard | `bash scripts/check-python-lock.sh` | local `make verify`; Linux `verify` | Linux |
| OCI integration | `make test-oci` → `go test -tags oci ./internal/backend/oci/...` | local with rootless Podman; OCI `oci` | OCI |
| Vulnerability/advisory scans | `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...`; `pnpm audit --prod --audit-level high` | Security `govulncheck`, `js-advisories` | Security |
| Physical devices and live provider | owner procedures in `docs/RELEASE-CHECKLIST.md` and `docs/PROVIDERS-LIVE-TEST.md` | owner-run | Not observed; no hardware or live provider result claimed |

The watchOS exclusions are `-skip-testing:SmushCoreTests/DebugSessionClientTests`,
`OutboxTests`, `OutboxReplayContractTests`, `SecurityHardeningTests`,
`SyncAndMockServerTests`, `DPoPRecoveryTests`, and `OutboxLostResponseTests`
(each latter name has the same `-skip-testing:SmushCoreTests/` prefix). These use
custom URLProtocol mock servers, which the workflow documents as unsupported by
watchOS URLSession; they run on iOS. LiveTLSTests uses a real server on both.

`AppDataIsolationTest`, `AppDataIsolationInstrumentedTest`, and Apple
`AppDataIsolationTests` were present as untracked work in the shared tree when this
matrix was refreshed; they have not landed in the inspected commit history and have
no claimed CI result. The same applies to any other uncommitted work.
