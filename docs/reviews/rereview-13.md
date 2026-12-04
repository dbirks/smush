# Independent Re-Review 13

Reviewed `HEAD` (`79c93c4`) and the scoped changes since `8ff31f0` against `docs/ARCHITECTURE.md` and the capability registry. This is a static review supplemented by the checks below; no native runtime, simulator, or hardware results are claimed.

## New findings

| ID | Severity | File:Line | Failure scenario | Suggested fix |
|---|---|---|---|---|
| **RR13-001** | Medium | `packages/preview/src/providers/navigation.ts:81-103`, `:119-121` | Valid navigation params containing an `ok` key, for example `{screen:"detail",params:{ok:true}}`, are mistaken for a `ProviderResult`. The handler returns the params object as the bridge response instead of pushing the screen. This also affects replace and openApp; a false `ok` can produce a malformed error response. | Use a discriminated validation result separate from user data; test `ok`, `__proto__`, and other valid JSON property names on all three methods. |
| **RR13-002** | Medium | `packages/preview/src/providers/voice.ts:10-20`, `:30-40`, `:52-55` | Voice fakes do not enforce the registry schemas: `record({maxSeconds:-1})` can return a negative duration, `dictate` accepts oversized prompts or invalid `maxSeconds`, and `transcribe` accepts malformed handles and unknown keys. Canned text can exceed output limits. Preview can therefore accept an app that native hosts reject or emit invalid responses. | Validate all inputs and canned outputs against the voice registry, including bounds and extra keys; add boundary and invalid-result tests. |
| **RR13-003** | Medium | `packages/preview/src/providers/notifications.ts:33-57` | The hourly limiter bounds request rate but every accepted notification remains in `items` indefinitely, including already due notifications. A long-running preview can accumulate an unbounded number of title and body strings and exhaust browser memory. | Bound or expire stored notifications, including already delivered entries, independently of the rolling rate limiter. |
| **RR13-004** | Medium | `fixtures/conformance/cases.json:29-33`, `:87-90`, `:105-110` | Native evidence can show a pass for a case the mapped test does not assert: the Apple cross-app debug-ref test is not an event addressed to another instance; Android's default-slice test asserts interruption but not disposal or process health; Android's registry parity test compares method/grant rows, not engine resource budgets. | Remove these mappings or replace them with tests that assert the complete named scenario. Audit other mappings against actual assertions. |
| **RR13-005** | Low | `scripts/conformance-report.test.mjs:582-589`, `:604-614` | The stale-ID self-test assigns every function in a file to every class found in that file and ignores Android package names. A mapping to the wrong class or package can pass this gate although no reported test identifier will match it. | Parse declarations with class and package ownership, or validate identifiers against actual test discovery output; include negative tests for wrong class and package. |
| **RR13-006** | Medium | `scripts/verify.sh:40-47` | Once `node_modules/.modules.yaml` exists, verify skips the frozen install entirely. After a manifest or lockfile change, stale dependencies can be used and a manifest/lockfile mismatch can pass this step, unlike a clean CI install. On a fresh checkout it also initiates a network-capable install during verification. | Always validate the lockfile and dependency state with frozen semantics, and document or explicitly opt into network installation. |
| **RR13-007** | Low | `scripts/fetch-quickjs.sh:11-12`, `scripts/verify.sh:139` | The new verification step trusts the cached `.sha256` marker without checking extracted source. Modified or missing source files with a matching marker are reported as present and can be used in native builds, despite the pinned-archive integrity check on fresh downloads. | Verify cached source against a trusted extracted-file manifest, or re-extract a verified pinned archive before using it. |

## Verified / assessed

- `pnpm --filter @smush/preview test`: 15 files, 109 tests passed. `pnpm --filter @smush/web test`: 7 files, 49 tests passed. `node --test scripts/*.test.mjs`: 54 passed, 0 failed. `pnpm sdk:check`: 4 generated files up to date. `node scripts/check-target-matrix.mjs`: target-matrix OK.
- Spot-checked ten native mappings across stale-instance and stale-revision events, timeout, cancellation, timer fault, interrupt disposal, memory budget, default budgets, and denial/validation cases. The concrete unsupported assertions found are RR13-004; the stale-revision debug test does exercise a stale debug reference but does not establish the full future/previous revision event case. Absence of a mapping is not a pass.
- The voice registry and permissions mirror agree on `unavailable`; generated SDK metadata, Android embedded metadata and SDK offline documentation reflect that contract. The preview dispatcher returns `OFFLINE` for server calls while offline. The SDK generation check does not establish native runtime behavior.
- The sidebar route matching, preview toolbar and statically bundled target-gap mapping were inspected; no concrete defect was established. Preview grant checks precede provider dispatch. Navigation params are retained as data, with no concrete prototype-pollution path established; the `ok` property collision is RR13-001. Log output uses a bounded host ring and a bounded rolling rate limiter.
- `verify.sh` uses `--frozen-lockfile` when it does install and verifies the downloaded QuickJS archive SHA-256; RR13-006 and RR13-007 concern the existing-dependency and cached-source paths. The shared worktree had a pre-existing change to `docs/TEST-MATRIX.md`; it was not edited for this review.

## Dispositions

| ID | Disposition |
|---|---|
| RR13-001 | Fixed in `packages/preview/src/providers/navigation.ts`: `validateScreen` and `validateParams` now return a discriminated `{ kind: "value" \| "error" }` result instead of overloading `ProviderResult` / `"ok" in value`. `packages/preview/test/navigation.test.ts` tests `params` containing `{ ok: true }`, `{ ok: false }`, forged error shapes, own `"__proto__"`, and `{ constructor: 1 }` across `navigation.push`, `navigation.replace`, and `navigation.openApp`. |
| RR13-002 | Fixed in `packages/preview/src/providers/voice.ts`: `voice.dictate`, `voice.record`, and `voice.transcribe` now reject unexpected keys (`INVALID_ARGUMENT`), enforce `voice.json` input bounds and patterns (`mode`, `prompt` 1..256 chars, `maxSeconds` integer 1..120, `handle`, `provider`), and clamp/validate canned outputs via `sanitizeDictateResult`, `sanitizeRecordResult`, and `sanitizeTranscribeResult`. Covered by `packages/preview/test/voice.test.ts`. |
| RR13-003 | Fixed in `packages/preview/src/providers/notifications.ts`: `createNotificationStore` now bounds stored items to `MAX_STORED_NOTIFICATIONS` (64) independently of `maxPerHour`, evicting delivered/expired entries (`scheduledAtMs <= nowMs`) before still-pending entries. Covered by `packages/preview/test/notifications.test.ts`. |
| RR13-004 | Removed the three cited mappings and the stale-revision debug mapping. Also removed `QuickJsEngineTest#interruptsInfiniteLoop` and `EngineTests/testInfiniteLoopIsInterrupted` (no subsequent usability assertion), `QuickJsEngineTest#containsOutOfMemory` (no out-of-memory classification assertion), `EngineTests/testWatchDefaultLimitsMatchBudget` (defaults only, not enforcement), and `EngineTests/testEventInterruptIsReported` (no host recovery assertion). The complete native mapping audit follows; each retained identifier independently covers its named scenario. |
| RR13-005 | The source check now matches Kotlin package and class and class-scoped `@Test` methods, and Swift XCTestCase classes and their test methods. Synthetic wrong-class and wrong-package checks exercise ownership. |
| RR13-006 | Fixed in `2aa42e3`: `scripts/verify.sh` `ensure_js_deps` always runs `pnpm install --frozen-lockfile --prefer-offline`, so a manifest/lockfile mismatch fails like a clean CI install and stale `node_modules` are reconciled; on a fresh clone the install downloads lockfile-pinned packages (documented in the step comment). |
| RR13-007 | Fixed in `2aa42e3`: `scripts/fetch-quickjs.sh` writes a per-file sha256 manifest right after the verified archive extraction and, on a cache hit, re-hashes the sources and re-fetches on any mismatch; checked locally by appending to `quickjs-amalgam.c` (re-fetched and re-verified). |

### RR13-004 native mapping audit

Each row evaluates the mapping present at the start of the follow-up. Removed mappings no longer contribute to native report cells.

| Case | Test ID | Verdict | Assertion evidence |
|---|---|---|---|
| cancellation-stops-inflight-work | `ReleaseCacheTests/testBootWatchdogCancellationResolvesWithoutHanging` | keep | cancelled watchdog returns promptly with failed outcome. |
| timer-fault-reports-fatal-and-disposes | `com.smush.quickjs.QuickJsEngineFaultTest#timerFaultIsReportedToHostAndDisposesEngine` | keep | runaway timer emits fatal and disposed engine refuses eval. |
| timer-fault-reports-fatal-and-disposes | `EngineTests/testTimerInterruptReportsFatal` | keep | runaway timer emits fatal and disposed engine refuses eval. |
| memory-budget-contained | `EngineTests/testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine` | keep | allocation faults out of memory, disposes engine, replacement works. |
| denied-vs-unavailable-distinct | `com.smush.core.CapabilityDenialTest#everyGrantMethodWithoutItsGrantReturnsDenied` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| denied-vs-unavailable-distinct | `com.smush.core.CapabilityDenialTest#unknownMethodFailsClosedAsUnavailable` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| denied-vs-unavailable-distinct | `com.smush.core.ServerCapabilityMethodsTest#deniedWithoutGrantAndUnavailableWhenServerClientIsNull` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| denied-vs-unavailable-distinct | `com.smush.core.CapabilityBrokerHostUITest#unconfiguredHostUiReturnsUnavailableAndReportsStatusCorrectly` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| denied-vs-unavailable-distinct | `CapabilityBrokerStorageTests/testRegistryGrantParity` | keep | probes denied, unimplemented, and unknown methods with distinct responses. |
| denied-vs-unavailable-distinct | `ServerCapabilityMethodTests/testNilServerClientReturnsUnavailableAfterGrantCheck` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| denied-vs-unavailable-distinct | `HostUICapabilityTests/testNilHostUIReturnsUnavailableAfterGrantChecks` | remove | only tests a subset of denied, unimplemented, and unknown methods. |
| invalid-argument-rejected | `com.smush.core.CapabilityBrokerTest#storageKeysDeniedWithoutGrantAndValidatesArgs` | remove | rejects inputs but does not assert the handler or fake was not called. |
| invalid-argument-rejected | `com.smush.core.CapabilityBrokerTest#dbRequiresGrantThenPortAndValidatesArgsAndResults` | remove | rejects inputs but does not assert the handler or fake was not called. |
| invalid-argument-rejected | `com.smush.core.ServerCapabilityMethodsTest#invalidArgumentsAreRejectedBeforeCallingServerClient` | keep | invalid server arguments return INVALID_ARGUMENT and fake has no calls. |
| invalid-argument-rejected | `com.smush.core.CapabilityContractTest#statusRejectsInvalidArguments` | remove | rejects inputs but does not assert the handler or fake was not called. |
| invalid-argument-rejected | `DebugSessionClientTests/testUnknownKindAndEvalReturnErrorResult` | remove | rejects inputs but does not assert the handler or fake was not called. |
| invalid-argument-rejected | `ServerCapabilityMethodTests/testArgValidationRejectsMalformedInputsBeforeCallingServerClient` | keep | malformed server arguments return INVALID_ARGUMENT and fake has no calls. |
| invalid-argument-rejected | `CapabilityBrokerNotificationTests/testRequestValidatesBeforeUnavailable` | remove | rejects inputs but does not assert the handler or fake was not called. |
| response-contract-violation-contained | `com.smush.app.HostBridgeMethodsTest#responsesAlwaysCarryRequestIdAndContractEnvelope` | remove | checks normal envelopes, not a malformed handler result. |
| response-contract-violation-contained | `com.smush.core.CapabilityBrokerTest#dbRequiresGrantThenPortAndValidatesArgsAndResults` | keep | malformed DB port results return INTERNAL. |
| response-contract-violation-contained | `com.smush.core.CapabilityBrokerTest#deviceInfoRejectsContractViolations` | keep | malformed device results return INTERNAL. |
| response-contract-violation-contained | `TreeValidatorTests/testRejectsUnknownNodeTypeAndHandlerInjection` | remove | rejects UI trees rather than malformed handler responses. |
| bridge-error-text-without-host-stack | `com.smush.quickjs.QuickJsEngineFaultTest#hostFatalEnvelopeIsJsonWithArbitraryText` | remove | tests host-generated envelope encoding, not guest error propagation. |
| bridge-error-text-without-host-stack | `com.smush.quickjs.QuickJsEngineFaultTest#errorMessageWithEmojiRoundTrips` | remove | checks emoji substring, not verbatim text or absence of host stack. |
| storage-quota-budget | `com.smush.app.AppDataIsolationInstrumentedTest#collectionsEnforceSchemaContractsSharedQuotaAndDiskFull` | remove | checks failed shared-budget writes but does not assert failed write leaves state unchanged. |
| storage-quota-budget | `CapabilityBrokerStorageTests/testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe` | keep | quota failure rolls back transaction and leaves prior key absent. |
| files-sandboxed-per-app | `com.smush.core.AppDataIsolationTest#fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation` | remove | only checks cross-app read, not list and delete. |
| files-sandboxed-per-app | `com.smush.app.AppDataIsolationInstrumentedTest#guestCannotReachAnotherInstallsDataThroughTheBridge` | remove | probes escapes but does not assert all three cross-app read, list and delete operations. |
| files-sandboxed-per-app | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | keep | cross-app read, list and remove are refused or absent. |
| files-path-escape-refused | `com.smush.core.AppDataIsolationTest#escapingGuestPathsAreRefusedAndNeverLeakAnotherInstall` | remove | probes escapes and absolute paths but no symlink. |
| files-path-escape-refused | `com.smush.app.AppDataIsolationInstrumentedTest#guestCannotReachAnotherInstallsDataThroughTheBridge` | keep | probes absolute, escape and planted symlink paths and checks foreign data intact. |
| files-path-escape-refused | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | keep | escape and absolute paths plus planted symlink refused without exposing other app. |
| files-per-file-limit | `com.smush.core.AppDataIsolationTest#fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation` | keep | oversized replacement returns QUOTA and previous contents remain. |
| files-per-file-limit | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | keep | oversized replacement returns QUOTA and previous contents remain. |
| files-sandbox-isolation | `com.smush.core.AppDataIsolationTest#escapingGuestPathsAreRefusedAndNeverLeakAnotherInstall` | remove | checks escape and grant but not quota. |
| files-sandbox-isolation | `com.smush.core.AppDataIsolationTest#fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation` | remove | checks quotas and read isolation but not grant and path escapes. |
| files-sandbox-isolation | `com.smush.app.AppDataIsolationInstrumentedTest#guestCannotReachAnotherInstallsDataThroughTheBridge` | remove | checks escapes and isolation but not quotas and grant. |
| files-sandbox-isolation | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | keep | checks grant, cross-app isolation, escapes, symlink and quotas. |
| files-sandbox-isolation | `CapabilityBrokerStorageTests/testRegistryGrantParity` | remove | checks registry and bridge grants, not file sandbox and quotas. |
| jobs-budget-quota | `com.smush.core.OutboxTest#quotas` | remove | checks outbox row and byte quotas, not the hourly job budget. |
| jobs-budget-quota | `OutboxTests/testQuotasRowsAndBytesPerApp` | remove | checks outbox row and byte quotas, not the hourly job budget. |
| transaction-rollback-atomic | `com.smush.core.CapabilityBrokerTest#storageTransactionRollsBackEveryOpWhenOneFails` | keep | failing transaction is followed by assertions that earlier writes rolled back. |
| transaction-rollback-atomic | `com.smush.app.HostBridgeMethodsTest#transactionAppliesAtomicallyAndRollsBackThroughTheBridge` | keep | failing transaction is followed by assertions that earlier writes rolled back. |
| transaction-rollback-atomic | `com.smush.app.AppDataIsolationInstrumentedTest#collectionsEnforceSchemaContractsSharedQuotaAndDiskFull` | keep | failing transaction is followed by assertions that earlier writes rolled back. |
| transaction-rollback-atomic | `CapabilityBrokerStorageTests/testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe` | keep | failing transaction is followed by assertions that earlier writes rolled back. |
| transaction-rollback-atomic | `AppCollectionsTests/testTransactionAtomicCommitAndRollback` | keep | failing transaction is followed by assertions that earlier writes rolled back. |
| queued-work-cancel | `com.smush.core.OutboxTest#duplicateAndCancel` | remove | checks outbox cancellation only, not queued server job cancellation. |
| queued-work-cancel | `OutboxTests/testDuplicateKeyAndCancelRules` | remove | checks outbox cancellation only, not queued server job cancellation. |
| shared-ui-fixtures-validated | `com.smush.core.FixtureTest#uiFixtures` | keep | validates both valid and invalid shared UI fixtures. |
| shared-ui-fixtures-validated | `TreeValidatorTests/testRejectsInvalidUIFixturesFromProtocol` | remove | only checks invalid fixtures. |
| shared-ui-fixtures-validated | `TreeValidatorTests/testAcceptsValidUIFixturesAndAllR03NodeTypes` | remove | only checks valid fixtures, and permits an empty fixture list. |
| storage-crud-roundtrip | `com.smush.core.CapabilityBrokerTest#storageMethodsReturnContractShapes` | keep | checks storage get, set, delete, absence and argument validation. |
| storage-crud-roundtrip | `com.smush.core.AppDataIsolationTest#perInstallDataIsIsolatedAndSurvivesAHostRestart` | remove | checks isolation and persistence, not complete CRUD and invalid arguments. |
| storage-crud-roundtrip | `CapabilityBrokerStorageTests/testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe` | remove | checks CRUD and absence but not invalid arguments. |
| storage-keys-pagination | `com.smush.core.CapabilityBrokerTest#storageKeysPagesAndReportsTruncation` | remove | checks pagination but not per-app isolation. |
| storage-keys-pagination | `com.smush.core.CapabilityBrokerTest#storageKeysNeverCrossAppBoundaries` | remove | checks isolation but not full pagination and truncation. |
| storage-keys-pagination | `com.smush.app.HostBridgeMethodsTest#storageKeysPagesThroughTheBridgeAndStaysPerApp` | remove | checks cursor and isolation but does not test a prefix or follow the cursor. |
| storage-keys-pagination | `CapabilityBrokerStorageTests/testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe` | remove | checks prefix pagination and truncation for one app, not per-app isolation. |
| files-read-write-roundtrip | `com.smush.core.AppDataIsolationTest#fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation` | remove | checks UTF-8 read/write and isolation but not base64, size and mtime. |
| files-read-write-roundtrip | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | keep | asserts UTF-8 and base64 read/write, size, mtime and app scoping. |
| files-list-and-remove-notfound | `com.smush.core.AppFilesToctouTest#parentDirectorySwappedForSymlinkBeforeEachOperationIsDeniedAndOutsideIsUntouched` | remove | tests symlink race, not list ordering and missing paths. |
| files-list-and-remove-notfound | `com.smush.core.AppDataIsolationTest#fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation` | remove | tests quota and read isolation, not list and remove behavior. |
| files-list-and-remove-notfound | `AppDataIsolationTests/testFilesAreSandboxedPerApp` | remove | checks a one-item list and idempotent removal but not deterministic ordering and all missing cases. |
| files-symlink-refused | `com.smush.core.AppFilesAnchorTest#finalAndTemporarySymlinksAreRefused` | keep | planted or swapped symlink is refused without redirecting writes outside sandbox. |
| files-symlink-refused | `com.smush.core.AppFilesAnchorTest#symlinkedAncestorOfTheHostRootIsAllowedButLinksInsideTheSandboxAreRefused` | remove | checks symlinked read denial but does not attempt redirected writes. |
| files-symlink-refused | `com.smush.core.AppFilesToctouTest#concurrentDirSymlinkSwapDuringWritesNeverLeaksFilesOutsideTheAnchor` | remove | checks no outside writes during race but does not assert DENIED. |
| files-symlink-refused | `com.smush.core.AppDataIsolationTest#releaseFilesStayScopedToTheirInstallAcrossRestartAndSymlink` | remove | tests release cache symlink, not files capability. |
| files-symlink-refused | `AppFileSandboxSymlinkTests/testPlantedDirectorySymlinkIsDenied` | keep | planted or swapped symlink is refused without redirecting writes outside sandbox. |
| files-symlink-refused | `AppFileSandboxSymlinkTests/testPlantedSandboxAncestorSymlinksAreDenied` | keep | planted or swapped symlink is refused without redirecting writes outside sandbox. |
| files-symlink-refused | `AppFileSandboxSymlinkTests/testConcurrentDirectorySymlinkSwapDoesNotWriteOutside` | remove | checks no outside writes during race but does not assert DENIED. |
| files-symlink-refused | `AppDataIsolationTests/testPlantedFileSymlinkCannotRedirectStorageIntoAnotherApp` | remove | checks storage.sqlite symlink, not files capability. |
| files-symlink-refused | `AppDataIsolationTests/testPlantedDirectorySymlinkCannotRedirectStorageIntoAnotherApp` | remove | checks KV storage directory, not files capability. |
| outbox-method-roundtrip | `com.smush.core.OutboxBridgeTest#nullIdTreatedAsAbsentAndNonUuidRejected` | remove | checks ID validation only. |
| outbox-method-roundtrip | `com.smush.core.OutboxBridgeTest#canonicalizesPayloadJsonBeforeIdempotencyComparison` | remove | checks enqueue idempotency only. |
| outbox-method-roundtrip | `OutboxTests/testCapabilityBrokerOutboxMethodsAndGrants` | remove | checks bridge methods and missing item but not enqueue idempotency. |
| outbox-method-roundtrip | `OutboxTests/testDuplicateKeyAndCancelRules` | remove | checks outbox directly, not all methods through bridge. |
| outbox-disk-full-clean | `com.smush.core.OutboxDiskFullTest#statementFullEscapesEnqueueWithNoPartialRow` | remove | injects raw disk error into fake store, not SQLite QUOTA mapping. |
| outbox-disk-full-clean | `com.smush.core.OutboxDiskFullTest#commitFullEscapesEnqueueWithNoPartialRow` | remove | injects raw disk error into fake store, not SQLite QUOTA mapping. |
| outbox-disk-full-clean | `com.smush.core.OutboxDiskFullTest#flushRefusedCommitBeforeDeliveryEscapesWithoutPartialState` | remove | injects raw disk error into fake store, not SQLite QUOTA mapping. |
| outbox-disk-full-clean | `com.smush.app.OutboxDiskFullTest#enqueueFailsCleanlyWhenDbIsFullAndRecoveryReplaysCommits` | remove | checks raw SQLite full exception and recovery, not QUOTA mapping. |
| outbox-disk-full-clean | `com.smush.app.AppDataIsolationInstrumentedTest#collectionsEnforceSchemaContractsSharedQuotaAndDiskFull` | remove | tests collection disk full, not outbox. |
| outbox-disk-full-clean | `AppDataIsolationTests/testCollectionsAreSandboxedPerApp` | remove | tests collections isolation, not outbox disk full. |
| outbox-process-kill-dedup | `com.smush.core.OutboxTest#committedBeforeReturnAndNewInstanceResumes` | remove | reopens or retries a store without killing a process. |
| outbox-process-kill-dedup | `com.smush.core.OutboxTest#lostResponseRetriesSameKey` | remove | reopens or retries a store without killing a process. |
| outbox-process-kill-dedup | `com.smush.app.OutboxKillTest#survivesRealProcessKillAndLostResponseRetryDeduplicates` | remove | kills before sending, not during in-flight request. |
| outbox-process-kill-dedup | `com.smush.app.OutboxInFlightKillTest#replaysSendingRowAfterProcessKill` | remove | kills in-flight sender and checks same key twice, but does not assert server side effect settles exactly once. |
| outbox-process-kill-dedup | `OutboxTests/testPersistedBeforeResolveAndSurvivesSQLiteReopen` | remove | reopens or retries a store without killing a process. |
| outbox-process-kill-dedup | `OutboxLostResponseTests/testLostResponseReplaysSameKeyAfterSQLiteReopenAndSettlesExactlyOnce` | remove | reopens or retries a store without killing a process. |
| outbox-process-kill-dedup | `OutboxLostResponseTests/testKillMidFlightBeforeRecordingResponseReplaysSameKeyOnReopenAndSettlesOnce` | remove | reopens or retries a store without killing a process. |
| db-create-collection-idempotent-conflict | `com.smush.app.AppDataIsolationInstrumentedTest#collectionsEnforceSchemaContractsSharedQuotaAndDiskFull` | keep | repeats identical schema and rejects changed schema with CONFLICT. |
| db-create-collection-idempotent-conflict | `AppDataIsolationTests/testCollectionsAreSandboxedPerApp` | remove | checks per-app collections but not replay and conflicting declaration. |
| db-crud-notfound | `com.smush.core.AppDataIsolationTest#escapingGuestPathsAreRefusedAndNeverLeakAnotherInstall` | remove | checks invalid names and isolation, not CRUD schema and missing record behavior. |
| db-crud-notfound | `com.smush.core.AppDataIsolationTest#collectionsAreIsolatedAndSurviveHostRestart` | remove | checks creation, insert and isolation, not update/delete validation and NOT_FOUND. |
| db-crud-notfound | `AppCollectionsTests/testAllFieldTypesWhereOperatorsOrderingAndPagination` | remove | tests query operators and fields, not all CRUD validation and missing records. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityBrokerTest#unsupportedMethodsAndMissingOutboxFailClosed` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityBrokerTest#grantIsPerMethodFamilyAndDefaultDenyHolds` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityDenialTest#unrelatedGrantDoesNotUnlockAGrantMethod` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityBrokerTest#dbRequiresGrantThenPortAndValidatesArgsAndResults` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.ServerCapabilityMethodsTest#deniedWithoutGrantAndUnavailableWhenServerClientIsNull` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityBrokerHostUITest#unconfiguredHostUiReturnsUnavailableAndReportsStatusCorrectly` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `com.smush.core.CapabilityBrokerConsentTest#notificationsPermissionRequiresGrantAndPromptsOnlyWhenUndetermined` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `CapabilityBrokerStorageTests/testRegistryGrantParity` | keep | probes every registry method for grant denial and unavailable unimplemented methods. |
| grant-denied-vs-unavailable-per-method | `AppDataIsolationTests/testUngrantedAppsCannotReadAnyStorage` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `ServerCapabilityMethodTests/testNilServerClientReturnsUnavailableAfterGrantCheck` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `HostUICapabilityTests/testNilHostUIReturnsUnavailableAfterGrantChecks` | remove | checks selected grants or methods, not the full per-method distinctions. |
| grant-denied-vs-unavailable-per-method | `CapabilityBrokerNotificationTests/testPermissionRequiresGrantAndReportsAuthorizationState` | remove | checks selected grants or methods, not the full per-method distinctions. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityRegistryParityTest#storageAndOutboxFamiliesKeepTheirGrants` | remove | checks registry metadata, not capabilities.status. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityRegistryParityTest#grantFreeRowsAreNeverDeniable` | remove | checks registry grant metadata, not capabilities.status. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityBrokerTest#capabilitiesDescribeAndStatusEvaluateGrantAndConfiguration` | keep | checks supported, granted and available across grant and configuration states. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityContractTest#statusDbQueryWithoutGrantIsSupportedButNotGranted` | remove | checks ungranted state only. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityContractTest#statusDbQueryWithGrantIsAvailable` | remove | checks granted state only. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityContractTest#statusReportsEverySupportedMethodAvailableWhenWiredAndGranted` | remove | checks granted state only. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityBrokerConsentTest#capabilitiesStatusReportsNotConfiguredWhenHostUiIsNull` | keep | checks supported, granted and available when grant and configuration change. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityBrokerHostUITest#unconfiguredHostUiReturnsUnavailableAndReportsStatusCorrectly` | remove | checks configuration and availability, not grant changes in status. |
| capabilities-status-reflects-grants | `com.smush.core.CapabilityBrokerVoiceTest#voiceStatusRequiresHostUiAndServerClientAppropriately` | remove | checks configuration changes with a fixed grant. |
| capabilities-status-reflects-grants | `com.smush.core.ServerCapabilityMethodsTest#capabilitiesStatusReflectsServerClientAndAppUuid` | keep | checks status fields with grant and configuration changes. |
| capabilities-status-reflects-grants | `CapabilityBrokerPermissionStatusTests/testStatusUsesEffectiveMethodAndRegistryGrants` | remove | checks permissions.status, not capabilities.status. |
| capabilities-status-reflects-grants | `CapabilityBrokerStorageTests/testCapabilitiesStatusAndDescribeContract` | keep | checks supported, granted and available across grant states. |
| capabilities-status-reflects-grants | `ServerCapabilityMethodTests/testCapabilitiesStatusReflectsServerClientAndAppUuid` | remove | checks configuration changes but not grant changes. |
| instance-teardown-refuses-work | `DebugSessionClientTests/testBackgroundCloseStopsSessionAndRejectsCommands` | remove | closes debug session, not the app instance or its engine. |

---

## Corrections (2026-12-04, from milestone-review-audit.md)

- **"Dispositions" section (including the RR13-004 native mapping audit table) is a self-review, not an independent verdict.** Dispositions below were written by the fixing commits `2aa42e3` (`git show --stat 2aa42e3` → `docs/reviews/rereview-13.md | 23 +++`) and `09d0fa5` (`git show --stat 09d0fa5` → `docs/reviews/rereview-13.md | 137 ++++`), i.e. self-review per `T-03` ("no independent reviewer available → separate self-review labeled as such", `SMUSH_IMPLEMENTATION_SPEC.md:573`); they were not labelled as such when written. (`milestone-review-audit.md` §6 also names `18d23b9`; `git show --stat 18d23b9` touches only `packages/preview/**`, so its RR13-001..003 rows were written by the commits above, not by `18d23b9` itself.) Independent re-check: `rereview-14.md`. The RR13-001..007 findings and the "Verified / assessed" section above are the independent reviewer's work and are unchanged.
