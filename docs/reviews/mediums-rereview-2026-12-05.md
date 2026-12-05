# Mediums re-review — open/pending Medium findings in the register (2026-12-05, `(flash)`)

Independent re-verification at HEAD `9bf55d0` of every finding the `docs/THREAT-MODEL.md` register
still lists as `open` or `fixed (pending re-review)` at Medium: NATIVE-006, NATIVE-007, NATIVE-008,
NATIVE-009, NATIVE-012, NATIVE-014, NATIVE-015 (`docs/reviews/native-clients-review.md` and its
re-review-3 addendum), M0-003 (`docs/reviews/M0-review.md`), M9-001 (`docs/reviews/M8-M9-review.md`)
and RR19-002 (`docs/reviews/rereview-19.md` / `rereview-20.md` /
`docs/reviews/independent-dispositions-2026-12-04.md`). Method: quote the original claim, inspect the
code at HEAD (path:line), grep the test suite for a named test that proves the fix, and cite the
newest **concluded** CI lane run that executes it. Verdicts below are the reviewer's own reading of
the current tree, not a transcription of commit messages.

CI runs cited (only concluded runs read via `gh run list -L 20 --json headSha,name,conclusion` /
`gh run view --json jobs` on 2026-12-05):

- Android green `47490939442` (`0cee251`, `build` + `emulator` jobs success) and `47490210983`
  (`cbc8f07`).
- Apple Simulator CI green `47490211018` (`cbc8f07`, iOS + watchOS + release-build jobs success);
  Apple core (macOS swift test) green `47490939460` (`0cee251`).
- Security green `47490939436` (`0cee251`) and `47491859274` (`32d3f92`); at HEAD `9bf55d0` the
  Security workflow run `47492808373` is **failed at job level only for `license audit + SBOM`** —
  the `secret scan (full history)` job itself concluded `success`.
- Linux core green `47491859151` (`32d3f92`).
- Observation (not a re-reviewed finding): all four concluded lanes at HEAD `9bf55d0` are red
  (Linux `47492808528`, Android `47492808397`, Apple core `47492808336`, Security
  `47492808373` — license-audit job), with concurrent worker churn in the tree; every fix cited
  below is inside a concluded green run at an ancestor head, and the newest-green-per-lane citations
  above are the delivery evidence.

## Summary table

| Finding | Original severity | Verdict at `9bf55d0` | Evidence (HEAD) | Test / newest green CI lane |
|---|---|---|---|---|
| NATIVE-006 | Medium | **CLOSED** | `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:36-42,93-121` (real haptic/log/device-info sinks); `MainActivity.kt:617,637`; `HostRepository.kt:755,759`; `core/CapabilityBroker.kt:132-137` (`device.info`, `device.capabilities`, `storage.keys`, `storage.transaction`) | `HostBridgeMethodsTest` (JVM, `build` lane); `AppDataIsolationInstrumentedTest.guestCannotReachAnotherInstallsDataThroughTheBridge` (live `QuickJsEngine` guest → production bridge); Android `47490939442` (`0cee251`) |
| NATIVE-007 | Medium | **CLOSED** | `internal/releases/sync.go:175-194` emits `trustRotations` (wire cap 32, `sync.go:220`; `protocol/schemas/device-sync.v1.json:91`); Android `HostRepository.kt:586-601` verifies chain and persists `status: retired`; Apple `ReleaseVerifier.swift:84-192` enforces `notBefore <= now` (`:141-147`) and marks the previous key `retired` (`:165-172`) | `TrustRotationsTest.acceptsSignedChainAndRejectsTampering`; `ReleaseVerifierTests.testRotationChainVerifiesAndPinsNewKeys:205`, `testTamperedOrUntrustedRotationChainIsRejectedAtomically:242`; `SecurityHardeningTests.testSyncAdoptsVerifiedRotationChainAndRejectsUnauthenticatedKey:707`; Go `TestDeviceSyncSchemaAndRotations` (`internal/releases/sync_test.go:102`); Apple `47490211018`, Linux `47491859151` |
| NATIVE-008 | Medium | **CLOSED** | Apple outbox replay routed through the client: `Outbox.swift:619-632` → `APIClient.sendAuthenticatedDPoPRequest` (`APIClient.swift:1368`) → `executeWithDPoP` with cached nonce + one-shot retry (`:1456-1503`); Android `core/ApiClient.kt:78-96` caches `DPoP-Nonce`, inspects `WWW-Authenticate`, `:128-146` retries nonce and clock-skew 401s; shared vectors `protocol/fixtures/dpop/` (19 proofs + README) | `ApiClientTest.nonceCachedAcrossRequestsAndWwwAuthenticateRetriesOnce:47`, `clockSkew401WithoutNonceRetriesOnce:82`, `nonceChallengeRetriesOnceWithFreshProofAndClockOffset:23`; `SecurityHardeningTests.testDPoPNonceChallengeRetriesOnceAndStopsAfterOneRetry:1235`, `testBoundedClockOffsetFromServerDateRecoversWithinFiveMinAndRejectsOverFiveMin:1327`; `DPoPTests.testDPoPFixturesFromProtocolIfPresent` (skip guard only fires when fixtures are absent, and they exist); Android `47490939442`, Apple `47490211018` |
| NATIVE-009 | Medium | **CLOSED** (residuals Info) | Ephemeral fallback removed: `DeviceKey.swift:179-198` ("never to an ephemeral key", `errSecInteractionNotAllowed` rethrown); UI surfaces `deviceKeyError` (`HostShellView.swift:251`); update-first Keychain write with `OSStatus` checks: `ServerStore.swift:101-131`; Android records actual `KeyInfo` level across reloads: `app/DeviceKey.kt:15-26` | `SecurityHardeningTests.testDeviceKeyThrowsWithoutEphemeralFallbackAndSurfacesErrorInUI:1402`, `testServerStoreUpdatesViaSecItemUpdateAndChecksEveryOSStatus:1425`; `DeviceKeyTest.reportsActualSecurityLevel`; real-Keystore use on the emulator lane (`AckConflictBackoffInstrumentedTest.kt:357`); Apple `47490939460`, Android `47490939442` |
| NATIVE-012 | Medium | **CLOSED** | `SyncService.swift:275-296`: a recorded `(sequence, failedGeneration)` short-circuits to `rolledBack`/`failed` without re-download or re-ack; verify-failure is permanent by classification (`:1270-1286`) and journaled via `recordPermanentFailure` (`:481-491`); `failedAck` now reports the failed generation (`:448,494`), not `observedBefore`; ack delivery after rollback goes through `deliverOrQueueAcks` and cannot overwrite the failure reason with the ack error; suspend runs in `MainActor.run` (`:485-489,517-520`) | `SecurityHardeningTests.testPermanentStagingFailureSkipsRepeatedDownloadAndReportsFailedGeneration:822`, `testBootRollbackAckFailureAndPostStageRestorePreserveFailedReason:915`; Apple `47490211018` (iOS lane runs all `SmushCoreTests`, `apple-simulator.yml:257`) |
| NATIVE-014 | Medium | **PARTIALLY CLOSED** (re-grade Low) | Fixed: style props (`Renderer.kt:107-130,304`), `accessibilityHint` (`:315`), `lineLimit` (`:406`), `List.onEndReached` (`:335-356`), buffered `TextInput` + submit (`:456`), icon vectors, `FatalErrorView` (`:194-207`), fatal frames handled (`MainActivity.kt:604-618,710-726`). **Open:** `Image` still loads via `remember(path) { asset(path) }` in composition (`Renderer.kt:562-564`) → `HostRepository.asset` (`HostRepository.kt:473-476`) → fresh `ReleaseCache` (`:308-309`) → `verifyCached` re-hashes the bundle **and every asset** per call (`core/ReleaseCache.kt:136-156`) — synchronous disk I/O + full Ed25519/SHA-256 re-verification on the UI thread remains exactly as reported | `UiStyleMapTest` (14 JVM cases, `build` lane `android.yml:67`); `RendererComposeTest` (incl. `fatalErrorViewShowsMessageWithRetryAndBack:144`, `textInputHonoursMaxLength:125`) — emulator lane; remaining half has **no** test (see fix below) |
| NATIVE-015 | Medium | **PARTIALLY CLOSED** (re-grade Low) | Fixed: the UI suites are no longer demo-only — `SmushPhoneUITests` 8 cases incl. pairing paste valid/invalid with SPKI-pin prefill (`:79,118`), outbox across process kill (`:152`), launcher/crash recovery (`:205,253`); `SmushWatchUITests` 7 cases incl. A2UI starter and React counter; the Android instrumented list (TEST-MATRIX row "Android instrumented") covers isolation, outbox kill/durability, host UI, debug session. STATUS/TEST-MATRIX carry dated CI refresh passes (sixth/seventh pass in `docs/TEST-MATRIX.md` at HEAD). **Open:** silent screenshot artifacts — `clients/android/scripts/ci-emulator-test.sh:48` still ends the fallback pull with `|| true` and `.github/workflows/android.yml:149` keeps `if-no-files-found: ignore` on the upload whose paths include `clients/android/build/screenshots/` | Screenshot-artifact gap is CI-config-only; no test. Coverage above runs in Apple `47490211018` (UI jobs success) and Android `47490939442` (`emulator` job success) |
| M0-003 | Medium | **CLOSED** | `QuickJsEngine.kt:62-68` catches timer faults (never unwinds the executor thread) and `reportTimerFault` (`:76-81`) disposes the engine on INTERRUPTED/OOM and posts a host `fatal` envelope (`:118`); `setSliceMs` + `STARTUP_SLICE_MS = 2000` exposed (`:44,110`) and used by the host (`MainActivity.kt:665`); `smush_jni.c:74` binds `nativeSetSliceMs`, `:76-85` returns error bytes via `NewByteArray` (explicit no-`NewStringUTF` comment) | `QuickJsEngineFaultTest.timerFaultIsReportedToHostAndDisposesEngine:21`, `startupSliceAllowsLongEvalAndStart:48`, `defaultSliceStillInterruptsLongEval:57`, `errorMessageWithEmojiRoundTrips:66`, `hostFatalEnvelopeIsJsonWithArbitraryText:75` — module is in the instrumented set (TEST-MATRIX "Android instrumented"; `quickjs:assembleDebug` in `build`, `android.yml:67`); Android `47490939442` |
| M9-001 | Medium | **CLOSED** | `.gitleaks.toml` (HEAD): single exact-path entry for `protocol/fixtures/releases/test-signing-key\.txt`; DPoP suppression is `targetRules = ["jwt"]` + a regex naming only the 19 exact proof files, no directory wildcard — as claimed. Live probe (below) confirms non-suppression in both directions | Probed with `gitleaks dir` at HEAD (see section); CI gate is `gitleaks git --config .gitleaks.toml` (`security.yml:54`), job success in `47490939436`/`47492808373`/`47491859274` |
| RR19-002 | Medium | **CLOSED** as a total resource bound (residual Info) | Apple queue now bounded at three independent levels: sequences ≤ 64 (`SyncService.swift:62,853-856`), entries ≤ 512 = 64×8 with whole-oldest-sequence eviction (`:63,858-862`), on-disk file ≤ 1 MiB checked by `fileSize` stat **before** decode and truncated read cap (`ReleaseCache.swift:539-556`, oversized queue discarded, corrupt file quarantined); ack `detail` capped at 512 unicode scalars (`SyncService.swift:61,741-747`). The re-review-3/RR20-001 compaction gap (many generations in one sequence) is closed by status-compaction + the entry loop, and is tested | `AckDetailBoundsTests.testDistinctGenerationsCompactByStatus:1052` (1000 generations, one sequence → 1 entry), `testOversizedQueueDiscardedAndRecoveryDelivers:1069`, `testQueueRetainsNewestCompleteSequenceChains:1111`, `testBoundedAckDetailRespects512UnicodeScalarLimit:204`; Apple `47490211018`. Android has no persisted ack queue — the equivalent is per-sequence journals `rollback-<seq>` / `ack-backoff-<seq>` that are single small files deleted on clear (`AckProgress.kt:53,59,262,315,342`), so it is bounded by pending sequences by construction |

## M9-001 probe detail

Original claim (M8-M9-review): ".gitleaks.toml:26 … the global path allowlist excludes every finding
in every file beneath `protocol/fixtures/dpop/` … Replace the directory wildcard with narrowly scoped
exact fixture paths … and test that a synthetic secret in a different file in that directory fails
scanning."

Probe at HEAD (temp dir under the repo scratch, deleted afterwards): copied `protocol/fixtures/dpop/`
+ `.gitleaks.toml`, planted (a) a fake Stripe key **inside a copy of the allowlisted
`proof-valid.json`** (exact path kept), and (b) a copy of a golden proof under the non-allowlisted
name `proof-valid-aws.json` / `proof-valid-clone.json` (one also carrying an appended fake
AWS-style `AKIA…EXAMPLE` id). Results with the repo config: exactly 3 findings —
`stripe-access-token proof-valid.json`, `jwt proof-valid-aws.json`, `jwt proof-valid-clone.json` —
while all 19 genuine golden proofs stayed suppressed (baseline scan **without** config: 21 `jwt` +
1 `stripe-access-token`). So the allowlist suppresses only the `jwt` rule on the exact 19 files; any
other secret type in an allowlisted file, and the same fake JWT in any other file in the directory,
still fails the scan, as the fix claims. Caveat: the local `gitleaks` binary (Debian `/usr/bin/gitleaks`,
version string not reported) did **not** fire on the AWS-style `AKIA…` id even with default rules in
a control dir, so the planted non-JWT secret was a fake Stripe token; CI pins gitleaks v8.30.1
(`security.yml:31-36`) and runs history mode (`gitleaks git`), whose path matching the `(^|/)`-rooted
patterns are written for. Verdict: **CLOSED**.

## Per-finding notes

**NATIVE-006 (Android guest bridge).** The re-review-3 residuals are all gone: `HostBridge.kt:36-42`
wires `AndroidHaptics` (Vibrator/View feedback with the 5/s quota from the capability contract,
`:146-206`) and `AndroidLogSink` (debuggable-gated Logcat mirror + redaction, ring mirror via
`:93-97`), `AndroidDeviceInfo` carries `platform/screenClass/runtimeVersion/sdkVersion/locale`
(`:216-247`), and `CapabilityBroker` implements `storage.keys`, `storage.transaction` and
`device.capabilities`. The missing *live-guest* test exists: `AppDataIsolationInstrumentedTest`
drives probe bundles on the production `QuickJsEngine` posting `bridge.request` through the
production `HostBridge`/`BridgeDispatcher` (`:486-531`), and `DebugLogsRoundtripTest` round-trips
guest log calls; both run on the CI emulator lane. Closed.

**NATIVE-007 (rotation + outbox).** Field names now converge on the schema key `trustRotations`
(server, schema, Android; Apple additionally tolerates the legacy `rotationStatements`). Android
persists rotated keys with explicit `retired` status (HostRepository.kt:593-601), Apple enforces
`notBefore ≤ now` and retires the predecessor atomically. The outbox half of the original claim
(J-02 durable outboxes) exists on both platforms and its successor defects are tracked and closed
under NATIVE-010/011/013 and RR17-RR25. Closed.

**NATIVE-008 (DPoP nonce/clock).** Both re-review-3 residuals closed: Apple outbox replay goes
through `APIClient` (no bypassing `executeWithDPoP` any more), and Android caches the server nonce
across requests and retries both nonce-challenge and clock-skew-only 401s. The shared vector set
`protocol/fixtures/dpop/` is present and consumed by `DPoPTests` (the `XCTSkip` fires only when the
directory is empty). Closed.

**NATIVE-009 (identity fallback).** The *pairing-loss* mechanism the finding named is gone: no
ephemeral fallback (errors surface to UI), update-first credential writes with per-call `OSStatus`
checks, and Android records the actual Keystore security level across reloads. Residuals I judged
Info-level, not Medium: the deliberate Secure-Enclave→Keychain-software fallback (persistent, not a
pairing loss) and the fact that real Secure Keychain / real-StrongBox behaviour is exercised only
via `MockKeychain` / an emulator Keystore — the hardware gates live in `docs/RELEASE-CHECKLIST.md`
§7 and no hardware result is claimed. Closed with that note.

**NATIVE-012 (Apple staging/rollback).** The permanent-failure loop is broken at the state check, not
just papered over: `failedGenerations` short-circuit (`SyncService.swift:275-296`) means a failed
`(sequence, generation)` is reported from journal without touching the network, and only a **new**
sequence retries — matching fix commit `3eac112`. Verify-failure now rolls back/quarantines even
before staging because verification is classified permanent (`:1270-1286`) and journaled
(`:481-491`). Two named tests cover the reported shapes (`:822`, `:915`). Closed.

**NATIVE-014 (Android renderer) — still open half, re-grade Medium → Low.** The renderer now honours
the style prop set, accessibility hints, line limits, endReached, buffered input and fatal frames
(`UiStyleMapTest`, `RendererComposeTest` cover them). What survives verbatim from the original claim
is the `Image` path: composition performs `remember(path) { asset(path) }` on the UI thread, and
`HostRepository.asset` builds a fresh `ReleaseCache` whose `verifyCached` re-hashes the bundle and
every asset file on **each** call (`core/ReleaseCache.kt:136-156` — despite the name there is no
memoization at that layer, and `HostRepository.asset` adds a credential read + verifier build per
call). Reason for the downgrade: it is a pure performance/ANR-shape issue on a self-hosted single-user
host with already-verified content on local disk; it cannot execute altered code (verification still
happens, just redundantly), so it no longer meets the Medium bar the original framing used ("omits …
fatal error handling" — now closed — was the security-shaped half). Concrete fix: make the asset
callback async (`produceState` on `Dispatchers.IO` with a placeholder) and add a per-process verified
memo keyed by the release dir hash (the directory name **is** `sha256(release.json)`, `:137-141`) so
`verifyCached` re-checks once per generation instead of once per pixel; assert with a Compose test
that two `Image` nodes with the same path perform one verification (counting `MessageDigest` via an
injectable hasher).

**NATIVE-015 (CI evidence + UI breadth) — still open half, re-grade Medium → Low.** The tracking
staleness the finding named is now a managed practice (dated CI-refresh passes in
`docs/TEST-MATRIX.md` that re-read every cited run id; any review at a later HEAD will again find
the newest commits uncovered — that is inherent, not a defect), and the UI breadth complaint is
largely resolved on both platforms as tabled. Surviving exactly as reported: `ci-emulator-test.sh:48`
`adb pull … || true` and `android.yml:149` `if-no-files-found: ignore` on the path set containing
screenshots, so a lane that produces no screenshot artifacts passes silently (Apple lanes use
`warn`). Downgraded because screenshots are debug evidence only — test pass/fail is decided by the
instrumentation exit codes and JUnit XML, which the same job uploads with `warn` for the conformance
reports. Concrete fix: split the emulator upload into `android-instrumentation-reports`
(`if-no-files-found: warn`) and a dedicated `android-screenshots` upload (`warn`), and in
`ci-emulator-test.sh` replace the trailing `|| true` with a counted `echo "::warning::no screenshot
artifacts pulled"`.

**M0-003 (Android QuickJS JNI).** All three named defects are fixed at HEAD with the exact shapes the
review asked for (fault → host `fatal` envelope + engine disposal, no executor unwind; bytes via
`NewByteArray` + Kotlin UTF-8 decode; `setSliceMs` bound and raised to 2000 ms for startup,
Apple-parity). Five named instrumented tests, quickjs module wired into both Android CI jobs
(`android.yml:67` compile; TEST-MATRIX instrumented row for the emulator run). Closed.

**M9-001 (gitleaks allowlist).** Closed; see probe section. Governance note: the config carries the
promised review-by date (`2027-06-01`) and CI runs history mode, so the directory-scan probe stands
as a proxy for the git-mode semantics (the patterns are written to match both).

**RR19-002 (ack queue total resource bound).** The register's remaining half ("open as a total
resource bound") is closed: entry, sequence, byte and detail-length bounds all now exist
independently of one another, oversized files are discarded *before* decode (bounding input, which
was the RR20-001 sub-demand), corrupt files are quarantined, and the RR20-001 compaction case
(1000 generations, one sequence) is a named test. Residual (Info, suggest a follow-up ticket rather
than a register row): the in-process per-app ack mutex at `SyncService.swift:995-1013` has no
waiter cap (`ackWaitersByAppId` grows with concurrent `deliverOrQueueAcks` callers); today callers
are one-per-app-sync-iteration so this cannot grow without the queue itself, but a future fan-out
of ack senders should bound the FIFO or reject with backpressure, mirroring the `ackWaiterCount`
accessor that already exists for observability.

## Provenance

Reviewer tag `(flash)`. HEAD reviewed: `9bf55d0`. Files created: this file only. Temp probe dirs
deleted after the scan; no repo files other than this review were touched. No tests were executed
locally beyond `gitleaks dir`; all native test claims are name-greps + concluded CI job-level
evidence, per the citations above.
