# TEST-MATRIX.md reference audit — cited files/names and uncited new tests

Audit of `docs/TEST-MATRIX.md` only; TEST-MATRIX.md was not edited.

* Tree audited: `HEAD = 7007624` (matrix's newest section claims working tree `f4e5d4d`, which is an
  ancestor of `HEAD` — 4 commits newer). The worktree is shared with concurrent workers, so uncommitted
  edits outside this audit (`scripts/testserver/*`, `clients/android/.../OutboxServerRestartTest.kt`) are
  expected and were ignored; nothing in the audit depends on them.
* Method: every path and identifier cited in the matrix was resolved with `git ls-files` /
  `git grep` / `sed -n`; numeric claims were re-measured (`grep -c`, `node --test`,
  `vitest run`, `node scripts/check-target-matrix.mjs`). New tests were collected with
  `git log --since=2026-12-03 --name-only --diff-filter=A` filtered to `*_test.go`,
  `*.test.ts(x)`, `*Test.kt`, `*Tests.swift`; a file counts as cited when its file name (Go/TS),
  its class name (Kotlin/Swift) or one of its `TestXxx` function names appears in the matrix.

## (a) Dangling references

**No cited test file is missing.** All cited `_test.go` / `.test.ts(x)` / `.test.mjs` paths, the cited
Swift and Kotlin sources, the cited `make verify` step names, the cited CI job/step names
(`Test Android with real replay server`, `Generate Android conformance report`,
`Run SmushCoreTests on iOS Simulator`, `Verify outbox recovery after process kill on Phone and Watch`,
`Build Release apps and verify test-only fixtures and flags are excluded`, `Report retried (flaky) UI tests`,
`Start real replay test server`, `Export xcresult test results to JSON`, `Generate Apple conformance report`,
`Conformance results (mock runtime, vitest junit)` / `(browser preview, vitest json)` / `(Go wasm backend, go test -json)`,
`Generate Linux conformance report (AC-30)`), the artifact names (`conformance-linux`,
`conformance-android-build`, `conformance-android-emulator`, `conformance-apple`) and every cited Go /
Swift / Kotlin test identifier resolve in the tree. The defects are in three names and in several counts.

| # | Matrix location | What it says | What exists |
|---|---|---|---|
| A1 | caveat under *New suites since `6eb7f99`* | new `internal/store/migration_009_test.go` (`TestMigration009FloorBuckets`) | file exists (added by `2605540`, four commits **after** the matrix's `f4e5d4d`); its only test is `TestMigration009Buckets`. `TestMigration009FloorBuckets` is declared nowhere — the string exists only inside the matrix commit itself |
| A2 | cross-platform conformance row (`AC-30`) and the `conformance-selftest` row | the self-test "resolves every one of the **129** native identifiers in `cases.json`" | `fixtures/conformance/cases.json` carries **33** native identifiers (16 android + 17 apple). 129 was true at `df291bf`; `09d0fa5` (RR13-004/005) deleted 87 mappings and is an ancestor of the matrix's own `f4e5d4d`, so the number was already stale when written |
| A3 | same two rows + the `0bc033e` row | `scripts/conformance-report.test.mjs` has **19** cases | **20** (`node --test scripts/conformance-report.test.mjs` → `ℹ tests 20 / pass 20 / fail 0`; 20 `test(` declarations at both `f4e5d4d` and `HEAD`) — `09d0fa5` added `native declarations retain class and Kotlin package ownership` |
| A4 | main gate row and the `js-deps`/`engine-source` row | `make verify` has **17 steps** | **19** unconditional + conditional `smoke` = 20: fmt, test-redaction, test-e2e-redaction, python-lock, js-deps, workflows, engine-versions, engine-source, quickjs-cache-test, third-party, test-go, test-ts, target-matrix, conformance-selftest, sdk-fixture, a2ui-android-fixture, test-engine, build, test-e2e. The matrix cites `test-e2e-redaction` and `quickjs-cache-test` (`3a73b02`) in its own newer rows but never folded them into the count |
| A5 | evidence-key table, Linux row | "`verify` and the other **nine** jobs" | `.github/workflows/linux-core.yml` defines **6** jobs (`verify`, `standalone-scaffold`, `e2e-preview`, `web-assets`, `build-binaries`, `agent-workflow`); `verify` is one job named `verify (linux/amd64)` with no matrix legs |
| A6 | TypeScript row and the `log/navigation/notifications` row | preview provider suites `{log,navigation,notifications}` = **5+4+5** cases | **5+5+6**: `navigation.test.ts` gained the RR13-001 params case and `notifications.test.ts` the RR13-003 64-entry bound case (`18d23b9`, ancestor of `f4e5d4d`). Measured: the six cited preview files run `Tests 57 passed (57)` = quota 15 + db 15 + ai-connections 11 + log 5 + navigation 5 + notifications 6 |
| A7 | TypeScript row vs the *since `6eb7f99`* pagination row | `packages/preview/test/db.test.ts` "**14** cases" in one row, "**15** cases" in the other | **15** — the two rows contradict each other; 14 was the count before `54faacf` |
| A8 | caveat under *New suites since `0bc033e`* | "`cases.json` does now name Android identifiers for **both** `db.*` cases (`db-create-collection-idempotent-conflict` → instrumented id, `db-crud-notfound` → two `AppDataIsolationTest` cases, mapped in `df291bf`)" | `db-crud-notfound` now names **no** native identifier (mock 2 + preview 2 only); `db-create-collection-idempotent-conflict` names exactly one (`AppDataIsolationInstrumentedTest#collectionsEnforceSchemaContractsSharedQuotaAndDiskFull`), not the `AppDataIsolationTest` pair. Closed by `09d0fa5` — already false at the matrix's HEAD |
| A9 | `AppFilesToctouTest` row | "also covers the `files-symlink-refused` conformance case" | that case maps to `com.smush.core.AppFilesAnchorTest#finalAndTemporarySymlinksAreRefused` (android) and two `AppFileSandboxSymlinkTests` cases (apple); `AppFilesToctouTest` is named nowhere in `cases.json`. The neighbouring Apple row's claim is correct |
| A10 | `ServerCapabilityMethodTests` row | "the two `DPoPServerCapabilityClient` cases are separately guarded (lines **123**, 440)" | the guard at 123 closes at 128 over a helper; both DPoP cases (458, 730) are inside the single guard 440–788. The 8-iOS / 6-watchOS claim itself holds |
| A11 | Go regression-coverage row | "escaped-path DPoP `htu` (`RR8-001`, `internal/devices/dpop_htu_test.go` plus new `TestRequestURL` subtests)" | `internal/devices/dpop_htu_test.go` declares only `TestVerifyProofEscapedPath`; `TestRequestURL` is at `internal/devices/dpop_test.go:413`. Both exist, the pairing in the row is misleading |

Checked-true, no action needed: the watchOS skip list matches `.github/workflows/apple-simulator.yml:259-266`
exactly (8 `-skip-testing` options; the comment at line 242 still says "seven classes" — the matrix already
flags that); `CapabilityContractTest` = 20 `@Test` / 0 real `@Ignore` (the one `@Ignore` grep hit is KDoc);
`HostUiInstrumentedTest` 5; `ScheduledNotificationStoreTest` 4; `CapabilityBrokerConsentTest` 9;
`CapabilityBrokerVoiceTest` 8; `CapabilityBrokerHostUITest` 5; `BridgeDispatcherTest` 4; `AppFilesToctouTest` 2;
`AppDataIsolationTest` 5; `AckDetailBoundsTests` 10; `HostUICapabilityTests` 11; `ServerCapabilityMethodTests` 8;
`OutboxSuspendFlusherTests` 8; `AppFileSandboxSymlinkTests` 3; `CapabilityBroker{PermissionStatus,Notification,Persistence}Tests` 3/2/2;
`LaunchOptionsTests` 4; `RealServerReplayTests` 4; `VoiceTranscriptionTransportTests` 1; `quota.test.ts` 15;
`ai-connections.test.ts` 11; `web/src/App.test.tsx` 4; `web/src/pages/Sdk.test.tsx` 5 (the cited case name
`does not let a preview-only gap dim a native target` is at line 98); `packages/protocol/test/fixtures.test.ts -t outbox`
→ `25 passed | 18 skipped (43)` (matches verbatim); 24 outbox bridge fixture files = the cited 12 vectors;
`node scripts/check-target-matrix.mjs` → watchos/ios/android 52/53 with 1 accepted gap each, preview 53/53 with 0 gaps;
the `#if !os(watchOS)` line numbers cited for `AckDetailBoundsTests` (175, 199) and `VoiceTranscriptionTransportTests` (5) are still exact.

## (b) Test files added since 2026-12-03 that TEST-MATRIX.md does not mention

97 of the 175 test files added in the window are never cited by name. Most are still executed by a
generic matrix row (`make test-go`, `go test ./internal/api/`, "TypeScript Vitest per package …"), so for
those the gap is naming only; the exceptions are called out in the suggested rows after the tables.
`cases` = declarations of `@Test` / `func Test…` / `it(` / `test(` / `func test…` counted in the file.

### Android instrumented (`connectedDebugAndroidTest`)

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `clients/android/app/src/androidTest/kotlin/com/smush/app/DebugSessionInstrumentedTest.kt` | 6 | `83fcde1` 2026-12-04 | AC-23 Android: debug session client in :core |

### Android JVM `:app:testDebugUnitTest`

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `clients/android/app/src/test/kotlin/com/smush/app/HealthCandidateSlotTest.kt` | 5 | `ae7b5a9` 2026-12-03 | NATIVE Android shell: health candidate renders off-screen, invisible, semantics-cleared and input-consuming; e |
| `clients/android/app/src/test/kotlin/com/smush/app/HostBridgeMethodsTest.kt` | 11 | `d3800ad` 2026-12-03 | Android bridge: real haptics/log sinks, full device.info, storage.keys/transaction, device.capabilities; grant |
| `clients/android/app/src/test/kotlin/com/smush/app/HostRepositoryCrashTest.kt` | 3 | `0fc616c` 2026-12-03 | NATIVE-003 Android sync: grants and config are published only for the durably active generation |
| `clients/android/app/src/test/kotlin/com/smush/app/HostRepositoryGrantTest.kt` | 8 | `4ad488a` 2026-12-03 | Android: appId grants with deny-wins, per-app sync failures no longer abort sync or outbox flush, outbox repla |
| `clients/android/app/src/test/kotlin/com/smush/app/HostRepositorySyncTest.kt` | 21 | `b457fcf` 2026-12-03 | Android: HostRepository test seams |
| `clients/android/app/src/test/kotlin/com/smush/app/LauncherRecoveryTest.kt` | 2 | `f08011b` 2026-12-03 | Android: designated launcher role persisted in its own atomic journal, launcher boot failures counted persiste |
| `clients/android/app/src/test/kotlin/com/smush/app/MainActivityMessageTest.kt` | 5 | `4aef804` 2026-12-03 | Android instrumented fixes: recovery test guests post the canonical {type:ui.commit,tree} |
| `clients/android/app/src/test/kotlin/com/smush/app/PairingLinkTest.kt` | 9 | `6cc8d1e` 2026-12-03 | NATIVE-002/CFG-01 Android wiring: pairing accepts the QR link and stores its SPKI pin beside the server, every |
| `clients/android/app/src/test/kotlin/com/smush/app/RendererModalIsolationTest.kt` | 6 | `f77fd57` 2026-12-03 | NATIVE-003: an open Modal in a boot-health candidate renders inline |
| `clients/android/app/src/test/kotlin/com/smush/app/SqliteOutboxStoreTest.kt` | 2 | `fe11665` 2026-12-03 | Android: DPoP nonce cache + one-shot nonce/clock-skew retry, replay URLs with ?app= and backend.request plus I |
| `clients/android/app/src/test/kotlin/com/smush/app/UiStyleMapTest.kt` | 14 | `3278bb3` 2026-12-03 | Android Compose renderer: style props, accessibility hints, line limits, stack alignment, list endReached, but |

### Android JVM `:core:test`

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `clients/android/core/src/test/kotlin/com/smush/core/AndroidApiLevelGuardTest.kt` | 1 | `f91e496` 2026-12-03 | Android core: replace JDK 11 Files.readString/writeString |
| `clients/android/core/src/test/kotlin/com/smush/core/ApiClientPinTest.kt` | 8 | `d27bba5` 2026-12-03 | NATIVE Android SPKI pin: ApiClient pins the pairing-QR SPKI hash via OkHttp CertificatePinner |
| `clients/android/core/src/test/kotlin/com/smush/core/AppFilesAnchorTest.kt` | 2 | `21aed78` 2026-12-03 | Android files.*: check for symlinks only below the host-owned root |
| `clients/android/core/src/test/kotlin/com/smush/core/CapabilityDenialTest.kt` | 7 | `4405b4d` 2026-12-03 | Android broker: registry methods without their grant return DENIED before the implemented-method check |
| `clients/android/core/src/test/kotlin/com/smush/core/CapabilityRegistryParityTest.kt` | 5 | `4405b4d` 2026-12-03 | Android broker: registry methods without their grant return DENIED before the implemented-method check |
| `clients/android/core/src/test/kotlin/com/smush/core/ConfigSchemaTest.kt` | 6 | `baf29e6` 2026-12-03 | Android ConfigSchema: host-side validator matching internal/appconfig |
| `clients/android/core/src/test/kotlin/com/smush/core/OutboxBridgeTest.kt` | 2 | `fe11665` 2026-12-03 | Android: DPoP nonce cache + one-shot nonce/clock-skew retry, replay URLs with ?app= and backend.request plus I |
| `clients/android/core/src/test/kotlin/com/smush/core/ReleaseCacheCrashTest.kt` | 5 | `bf58e2e` 2026-12-03 | Android release cache: IO fault-injection seam; crash-consistency tests fail every IO step of stage/activate,  |
| `clients/android/core/src/test/kotlin/com/smush/core/ServerCapabilityMethodsTest.kt` | 11 | `8ff31f0` 2026-12-04 | Android server-located methods |

### Apple `SmushCoreTests`

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/ConfigCacheTests.swift` | 2 | `1e6c1b9` 2026-12-03 | Apple: decode device sync apps[].config, cache it per app after schema check |
| `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/ReleaseCacheCrashTests.swift` | 11 | `45c2c0c` 2026-12-03 | NATIVE-005 Apple: ReleaseCache IO seam |
| `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/SDKBundleTests.swift` | 3 | `dbd9e6a` 2026-12-03 | SDK-built counter fixture (deterministic, regen --check in verify) booted with a tap by preview e2e, C shim ha |
| `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/SyncServiceRollbackTests.swift` | 1 | `3eac112` 2026-12-03 | Apple sync: a failed (sequence, generation) is never re-downloaded or re-acked, even with a different release; |

### TypeScript (packages, web, examples, scaffold templates)

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `examples/counter-react/tests/contract.test.ts` | 0 | `d3a3bbf` 2026-12-03 | AC-26/P-17: shared Counter contract |
| `examples/counter/tests/contract.test.ts` | 0 | `d3a3bbf` 2026-12-03 | AC-26/P-17: shared Counter contract |
| `examples/idea-inbox/tests/research.test.ts` | 4 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `internal/scaffold/templates/counter-react/tests/contract.test.ts` | 0 | `e5ff576` 2026-12-03 | scaffold templates synced with the examples' new Counter contract tests |
| `internal/scaffold/templates/counter/tests/contract.test.ts` | 0 | `e5ff576` 2026-12-03 | scaffold templates synced with the examples' new Counter contract tests |
| `internal/scaffold/templates/idea-inbox/tests/research.test.ts` | 4 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `packages/preview/test/files.test.ts` | 13 | `6d23a5e` 2026-12-03 | files.* preview provider: in-memory per-app sandbox with registry limits |
| `packages/preview/test/outbox.test.ts` | 6 | `d875777` 2026-12-03 | Preview: fake outbox provider |
| `packages/preview/test/voice.test.ts` | 5 | `18d23b9` 2026-12-04 | RR13-001/002/003 preview: navigation validation uses a discriminated result so params with ok/__proto__ keys a |
| `packages/server/test/jobs.test.ts` | 3 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `packages/testing/test/files.test.ts` | 7 | `be184de` 2026-12-03 | files.* in @smush/testing mock host |
| `web/src/pages/Preview.test.tsx` | 5 | `d875777` 2026-12-03 | Preview: fake outbox provider |

### Go

| Uncited test file | cases | Added by | Adding commit subject (truncated) |
|---|---|---|---|
| `internal/api/backend_wire_test.go` | 1 | `8a6adc6` 2026-12-03 | Backend: mount /apps/{id}/backend/{path...} on the wasm backend manager |
| `internal/api/catalog_copy_test.go` | 1 | `b65056f` 2026-12-03 | AC-26/P-17, AC-27 (Apple): SDKBundleTests runs both the raw-TS sdk-counter and the React counter bundles in Qu |
| `internal/api/config_backup_age_test.go` | 3 | `d8cb417` 2026-12-04 | ADR-0024: config-restore age limit is the server setting [snapshots] max_config_backup_age |
| `internal/api/config_sync_wire_test.go` | 1 | `9b1da05` 2026-12-03 | AC-28: config sync wire test: a valid admin config reaches the device sync for the deployed generation, an inv |
| `internal/api/connections_wire_test.go` | 1 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/api/jobs_restart_wire_test.go` | 1 | `8fcb3fd` 2026-12-03 | API acceptance tests: restart preserves apps and enrolled devices |
| `internal/api/jobs_runtime_wire_test.go` | 1 | `6fac274` 2026-12-03 | J-01 runtime: job submit is pinned to the device's healthy |
| `internal/api/jobs_sigkill_test.go` | 1 | `0272f9d` 2026-12-03 | AC-11/J-01: real smush serve SIGKILLed mid-job and restarted on the same data dir: a safe_to_retry kind replay |
| `internal/api/multidevice_wire_test.go` | 1 | `b168b7b` 2026-12-03 | P-05: multi-device acceptance wire test: two enrolled devices get their own per-device grants and config in sy |
| `internal/api/notes_restart_wire_test.go` | 1 | `0686540` 2026-12-03 | AC-14: backend notes survive a server restart end to end |
| `internal/api/openapi_test.go` | 6 | `8a6adc6` 2026-12-03 | Backend: mount /apps/{id}/backend/{path...} on the wasm backend manager |
| `internal/api/outbox_fixture_copy_test.go` | 1 | `c79d4b4` 2026-12-03 | NATIVE-010 Apple: OutboxReplayContractTests assert Apple replay builds exactly the shared golden requests |
| `internal/api/outbox_replay_contract_test.go` | 1 | `8e40ebe` 2026-12-03 | NATIVE-010/013: shared outbox-replay golden fixtures |
| `internal/api/restart_wire_test.go` | 1 | `8fcb3fd` 2026-12-03 | API acceptance tests: restart preserves apps and enrolled devices |
| `internal/api/tls_wire_test.go` | 1 | `8fcb3fd` 2026-12-03 | API acceptance tests: restart preserves apps and enrolled devices |
| `internal/appdata/diskfull_test.go` | 2 | `a122b62` 2026-12-03 | Appdata: values survive manager reopen with isolation intact; real disk-full |
| `internal/appdata/reopen_test.go` | 1 | `a122b62` 2026-12-03 | Appdata: values survive manager reopen with isolation intact; real disk-full |
| `internal/appdata/revision_test.go` | 2 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/backend/manager_test.go` | 5 | `8a6adc6` 2026-12-03 | Backend: mount /apps/{id}/backend/{path...} on the wasm backend manager |
| `internal/backend/wasm/compilecache_test.go` | 9 | `be4377a` 2026-12-04 | wasm: process-wide LRU of compiled bundle bytecode keyed by |
| `internal/backend/wasm/driver_test.go` | 16 | `9bceb50` 2026-12-03 | Backend sandbox (M0-001, BE-02): QuickJS-NG WASM in wazero via fastschema/qjs with deadline termination, memor |
| `internal/backend/wasm/export_test.go` | 0 | `089c455` 2026-12-03 | wasm: TestMemBombContained lifts the wall budget past New's 5 s BE-02 clamp through a test-only hook |
| `internal/backend/wasm/fs_write_test.go` | 1 | `f9424eb` 2026-12-03 | Backend sandbox: guest filesystem mutations |
| `internal/backend/wasm/isolation_test.go` | 2 | `187d18c` 2026-12-03 | Backend wasm: pin embedded QuickJS-NG 0.10.1 by sha256 + engine-reported version |
| `internal/backend/wasm/jobs_test.go` | 1 | `6fac274` 2026-12-03 | J-01 runtime: job submit is pinned to the device's healthy |
| `internal/build/case_test.go` | 2 | `c321056` 2026-12-03 | M2-002 residuals: a recorded pnpm storeDir is trusted only when absolute and outside the project and node_modu |
| `internal/build/frozen_bypass_test.go` | 3 | `ef83e8f` 2026-12-03 | CI gates: standalone-scaffold job |
| `internal/build/frozen_store_test.go` | 7 | `a6dbd08` 2026-12-03 | Frozen-install verification reuses the pnpm store the project's install recorded |
| `internal/build/kit_integrity_test.go` | 1 | `d3307b7` 2026-12-03 | Build: compare installed package trees against an offline frozen pnpm install and verify SDK kit archive/tree  |
| `internal/build/minify_test.go` | 6 | `15ce7f8` 2026-12-03 | Build: deploy minifies every target |
| `internal/build/project_jobs_test.go` | 2 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `internal/cli/cmd_debug_command_test.go` | 7 | `2e12818` 2026-12-04 | CLI: smush debug list and smush debug command SESSION KIND [--args-json] [--wait] [--output] |
| `internal/cli/cmd_deploy_jobs_test.go` | 2 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `internal/cli/cmd_deploy_test.go` | 3 | `15ce7f8` 2026-12-03 | Build: deploy minifies every target |
| `internal/cli/ui_cli_wire_test.go` | 1 | `259849c` 2026-12-03 | AC-18/W-03: smush ui drives a live preview session through the CLI |
| `internal/devices/capabilities_test.go` | 1 | `e6ed7b3` 2026-12-03 | CLI: doctor --dev/--deep, deps/pair help text; GET /devices/{id}/capabilities |
| `internal/devices/ratelimit_test.go` | 2 | `2605540` 2026-12-04 | RR15-001/002/003: shared bounded internal/ratelimit.SlidingLimiter |
| `internal/jobs/runtime_test.go` | 3 | `6fac274` 2026-12-03 | J-01 runtime: job submit is pinned to the device's healthy |
| `internal/objects/gc_crash_test.go` | 2 | `3a73744` 2026-12-03 | M4-008 (AC-16/P-14): object GC race test (concurrent identical Puts vs repeated GC, every row's file exists an |
| `internal/objects/gc_race_test.go` | 1 | `3a73744` 2026-12-03 | M4-008 (AC-16/P-14): object GC race test (concurrent identical Puts vs repeated GC, every row's file exists an |
| `internal/perf/perf_test.go` | 1 | `9bceb50` 2026-12-03 | Backend sandbox (M0-001, BE-02): QuickJS-NG WASM in wazero via fastschema/qjs with deadline termination, memor |
| `internal/permissions/grants_audit_test.go` | 3 | `71ad006` 2026-12-04 | RR9-004: grant create and its audit event commit in one transaction |
| `internal/providers/aliases_independent_test.go` | 1 | `f06f81e` 2026-12-03 | Providers: opt-in live provider test |
| `internal/providers/live_test.go` | 1 | `f06f81e` 2026-12-03 | Providers: opt-in live provider test |
| `internal/ratelimit/ratelimit_test.go` | 1 | `2605540` 2026-12-04 | RR15-001/002/003: shared bounded internal/ratelimit.SlidingLimiter |
| `internal/releases/ack_schema_negative_test.go` | 1 | `4948200` 2026-12-03 | M6-002: POST /device/ack is checked against device-ack.v1.json on the raw JSON before decoding: unknown fields |
| `internal/releases/ack_test.go` | 1 | `97e14b0` 2026-12-03 | M5-001..003, M6-001/002, J-01-001: idempotent effects reserve before dispatch |
| `internal/releases/deploy_jobs_test.go` | 2 | `b2fb0b1` 2026-12-03 | J-01 build side: smush.toml [[backend.jobs]] validated and carried into the deploy draft and signed manifest;  |
| `internal/releases/parity_test.go` | 2 | `33ef057` 2026-12-03 | AC-04 (non-hardware): one deterministic server-signed Counter release (fake fixed test seed) in fixtures/parit |
| `internal/releases/trust_chain_test.go` | 5 | `97e14b0` 2026-12-03 | M5-001..003, M6-001/002, J-01-001: idempotent effects reserve before dispatch |
| `internal/scaffold/sync_script_test.go` | 6 | `f6892e7` 2026-12-04 | sync-templates --check: find errors are exit 2 instead of silent truncation, excluded dirs pruned, drift re-co |
| `internal/sdkkit/publish_guard_test.go` | 2 | `ef83e8f` 2026-12-03 | CI gates: standalone-scaffold job |
| `internal/snapshots/config_expiry_test.go` | 5 | `611aa8b` 2026-12-03 | RR5-002/RR5-003: config exports carry each grant's expiresAt and omit expired grants; restore skips expired gr |
| `internal/snapshots/configrestore_test.go` | 4 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/snapshots/crypto_test.go` | 2 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/snapshots/rekey_test.go` | 4 | `e735f88` 2026-12-03 | M4-007: backup key retirement guard and re-encryption: DependentBackups/CheckKeyRetirement refuse retiring a v |
| `internal/snapshots/restore_concurrency_test.go` | 2 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/snapshots/restore_planning_guard_test.go` | 2 | `611aa8b` 2026-12-03 | RR5-002/RR5-003: config exports carry each grant's expiresAt and omit expired grants; restore skips expired gr |
| `internal/snapshots/route_backups_test.go` | 3 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |
| `internal/snapshots/vaultkeys_test.go` | 2 | `1c6681a` 2026-12-03 | M4-001..003/006/009: version-aware vault backup keys, v2 envelope with AEAD-bound identity, config restore |

### Suggested rows (one per group; IDs read from the adding commits and `docs/reviews/`)

1. **Android instrumented** — append `DebugSessionInstrumentedTest` (6 cases, `83fcde1`, `AC-23`) to the
   existing "Android instrumented" enumeration row, same `Android emulator` / `ci-emulator-test.sh` command,
   evidence `TBD-run` like its neighbours.
2. **New row "Android `:core:test` host plumbing"**: `ReleaseCacheCrashTest` (NATIVE-003/005),
   `ApiClientPinTest` (NATIVE-002), `AppFilesAnchorTest` (RR9-003 — and the android column of the
   `files-symlink-refused` conformance case), `CapabilityDenialTest` + `CapabilityRegistryParityTest`
   (AC-27/SDK-04), `ConfigSchemaTest` (CFG-01), `OutboxBridgeTest` (NATIVE-013),
   `AndroidApiLevelGuardTest` (NATIVE-004), `ServerCapabilityMethodsTest` (SDK-07/RR11-004, also named in
   `cases.json`). Command `cd clients/android && ./gradlew :core:test` under Android `build`; evidence:
   job level, same wording as the existing core rows.
3. **New row "Android `:app:testDebugUnitTest` host layer"**: `HostRepository{Sync,Grant,Crash}Test`,
   `HostBridgeMethodsTest`, `SqliteOutboxStoreTest`, `LauncherRecoveryTest`, `RendererModalIsolationTest`,
   `HealthCandidateSlotTest`, `MainActivityMessageTest`, `PairingLinkTest`, `UiStyleMapTest`
   (NATIVE-003, NATIVE-010/013, AC-10, AC-27, CFG-01). Same job/step as row 2.
4. **Extend the two Apple core rows** to name `SDKBundleTests`, `ConfigCacheTests`, `ReleaseCacheCrashTests`
   and `SyncServiceRollbackTests` (AC-04/P-17, CFG-01/AC-28, NATIVE-005, NATIVE-012): they are not in the
   watchOS skip list, so the existing Apple core commands already run them; the enumeration is simply incomplete.
5. **Extend the TypeScript row** to name `packages/preview/test/{files,outbox,voice}.test.ts`,
   `packages/testing/test/files.test.ts`, `packages/server/test/jobs.test.ts`, `web/src/pages/Preview.test.tsx`
   and `examples/{counter,counter-react}/tests/contract.test.ts` + `examples/idea-inbox/tests/research.test.ts`
   (AC-26/P-17, J-01, RR13-002/003, W-02) — all already run by `pnpm test` / `make test-ts`.
6. **Extend the Go rows** to name the acceptance-wire files (`internal/api/{restart,tls,jobs_restart,
   jobs_runtime,jobs_sigkill,multidevice,notes_restart,config_sync_wire,connections_wire,backend_wire,openapi,
   outbox_replay_contract,outbox_fixture_copy,catalog_copy,config_backup_age}_test.go`; AC-01/02/11/14/28,
   P-05, J-01, NATIVE-010, ADR-0024), the backup/crypto files (`internal/snapshots/{vaultkeys,crypto,
   configrestore,config_expiry,restore_concurrency,restore_planning_guard,route_backups,rekey}_test.go`;
   M4-001..009, RR5-002/003, RR6-002/RR7-006/007), the wasm backend (`internal/backend/wasm/{driver,isolation,
   fs_write,jobs,export}_test.go` + `internal/backend/manager_test.go` + `internal/perf/perf_test.go`;
   M0-001/BE-02/R-01 — note `engine_pin_test.go` is referenced in prose only as `TestEnginePinVersion`, and
   `compilecache_test.go` (`be4377a`) has no row at all), the build/kit gates (`internal/build/{case,frozen_bypass,
   frozen_store,kit_integrity,minify,project_jobs}_test.go`, `internal/sdkkit/publish_guard_test.go`; AC-25/AC-29/RR-003),
   the CLI (`internal/cli/{cmd_deploy,cmd_deploy_jobs,cmd_debug_command,ui_cli_wire}_test.go`; J-01, AC-18/W-03),
   the object GC files (`internal/objects/gc_{race,crash}_test.go`; M4-008 — already described in prose, never named),
   `internal/appdata/{diskfull,reopen,revision}_test.go` (AC-09/AC-16), `internal/providers/{live,aliases_independent}_test.go`
   (AC-12, owner-run opt-in — the matrix's live-provider row should cite `live_test.go`),
   `internal/releases/{ack,ack_schema_negative,trust_chain,deploy_jobs,parity}_test.go` (M5/M6, AC-04 — `parity_test.go`
   is only described as "Counter parity"), `internal/devices/{capabilities,ratelimit}_test.go`, `internal/jobs/runtime_test.go`,
   `internal/ratelimit/ratelimit_test.go` and `internal/scaffold/sync_script_test.go` (RR15-001/002, `f6892e7`).
7. **Unwired — nothing runs it**: `scripts/test-check-python-lock.sh` (`781ef59`, P-16) is a fixture test for
   the Python lock guard, but no `verify.sh` step, `Makefile` target or workflow invokes it, and the matrix's
   "Python lock guard" row cites only `bash scripts/check-python-lock.sh`. Suggested row: add it as a
   `make verify` step beside `python-lock`, or record it as deliberately unrun.
8. **New test names inside already-cited files** (all newer than the matrix, so no row covers them):
   `internal/pairing/pairing_test.go` gained `TestSlidingLimiter`, `TestPerIPFloodBounded`,
   `TestGlobalEnrollmentConservativeBoundary`, `TestAttemptBucket`, `TestEnrollmentRetention`,
   `TestEnrollmentRetentionLazy` and `TestGlobalEnrollmentFloodBounded`/`TestGlobalEnrollmentConcurrentClients`
   (`2605540`, RR15-001/002/003 + M3-002); `internal/store/migration_009_test.go` gained
   `TestMigration009Buckets` (see A1). These belong in a new "New suites since `f4e5d4d`" section.
9. **Uncited but outside the window** (older than 2026-12-03, listed only so the sweep is honest):
   Swift `AckStateMachineTests`, `DPoPTests`, `EngineTests`, `PairingQRTests`, `ReleaseCacheTests`,
   `ReleaseVerifierTests`, `TreeValidatorTests`, `CapabilityBrokerStorageTests`; Kotlin `ApiClientTest`,
   `BootHealthTest`, `DeviceKeyTest`, `DpopClaimsTest`, `HostBridgeTest`, `HostSecurityTest`,
   `ReleaseVerifierTest`, `TrustRotationsTest`. Several of them (`EngineTests`, `ReleaseCacheTests`,
   `CapabilityBrokerStorageTests`) are named in `fixtures/conformance/cases.json`, so the AC-30 row covers
   them indirectly even though no class row does.

## (c) Other observations

* `docs/RELEASE-CHECKLIST.md`, `docs/PROVIDERS-LIVE-TEST.md`, `docs/AGENT-WORKFLOW.md`,
  `scripts/{test-agent-workflow,test-standalone-scaffold,test-secret-scan,e2e-preview,test-e2e-redact,test-fetch-quickjs,check-python-lock}.sh`,
  `scripts/livetls/main.go`, `engines/quickjs/files.sha256`, `fixtures/engine-versions.json`,
  `protocol/target-gaps.json`, both migrations `008`/`009` and `internal/store/migration_009_test.go` are tracked.
* `scripts/test-fetch-quickjs.sh` is cited as "4 cases"; it emits 7 `ok -` assertions over those 4 scenarios,
  and every behaviour the row describes is present.
* `packages/testing/test/db-pagination.test.ts` (2) and `scripts/e2e-redact.test.mjs` (10 node:test cases)
  match their cited counts.
* The conformance case ids cited in prose (`storage-quota-budget`, `db-crud-notfound`,
  `outbox-method-roundtrip`, `capabilities-status-reflects-grants`, `files-symlink-refused`) all still exist in
  `cases.json`; only their native mappings moved (A2/A8).
* `docs/CONFORMANCE.md` states 39 cases, matching `cases.json` (39).
