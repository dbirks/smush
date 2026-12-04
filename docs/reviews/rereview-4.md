# Independent Re-review 4 (HEAD `f4b69a2`)

Independent re-review of every Critical and High finding in `docs/reviews/*.md` not yet confirmed Fixed, plus `J-01` lease/replay correctness after `6fac274`. Inspected and tested solely against committed `HEAD` of `main` (`f4b69a2`) in clean worktree `~/.cache/pi-orch/smush/e2e/jwt`; uncommitted edits in the shared working tree were excluded. Apple/Android were reviewed statically and cross-checked against GitHub Actions CI runs (`gh run list` / `gh run view`); no local Xcode or Android emulator was run.

## Summary Table

| Finding | Severity | Verdict | Evidence Commit(s) |
|---|---|---|---|
| **M0-001** | High | **Fixed** | `9bceb50`, `187d18c`, `26befec` |
| **M0-002** | High | **Partially fixed** | `0dce2da`, `8fe5f19`, `2149ca7` |
| **M1-R-001** | Critical | **Fixed** | `d75deeb` |
| **M1-R-002** | High | **Fixed** | `663179a`, `24e0392` |
| **M1-R-004** | High | **Fixed** | `08f01ac` |
| **M1-B2-001** | High | **Fixed** | `393138c` |
| **M1-B2-002** | High | **Partially fixed** | `393138c`, `6fac274` |
| **M1-B2-003** | High | **Fixed** | `a0e903a` |
| **M1-B2-004** | High | **Fixed** | `b38cf69` |
| **M1-B2-005** | High | **Fixed** | `b38cf69` |
| **M2-002 / RR-003** | High | **Partially fixed** | `c4e5009`, `d3307b7`, `feb716d` |
| **M3-001** | High | **Fixed** | `24c34c5` |
| **M4-001** | High | **Fixed** | `1c6681a` |
| **M4-002** | High | **Fixed** | `1c6681a` |
| **M4-003** | High | **Fixed** | `1c6681a` |
| **M4-004** | High | **Fixed** | `24e0392` |
| **M4-005** | High | **Fixed** | `24e0392`, `2c8970c` |
| **M5-001** | High | **Not yet landed** | `f4b69a2` (no fix in `main`) |
| **M5-002** | High | **Not fixed** | `f4b69a2` (unfixed in `main`) |
| **M7-001** | High | **Fixed** | `ea7237a`, `24e0392` |
| **NATIVE-001** | High | **Fixed** | `a85380c`, `0dce2da`, `e085def` |
| **NATIVE-002** | High | **Partially fixed** | `d27bba5` |
| **NATIVE-003** | High | **Partially fixed** | `bf58e2e`, `ae7b5a9`, `f4b69a2` |
| **NATIVE-005** | High | **Partially fixed** | `a85380c`, `bf58e2e` |
| **NATIVE-010** | High | **Partially fixed** | `e085def` |
| **NATIVE-011** | High | **Partially fixed** | `4a0d2c2`, `0dce2da` |
| **NATIVE-013** | High | **Partially fixed** | `0377215`, `e085def` |
| **J-01-001** (New) | High | **Not fixed** | `6fac274` |
| **J-01-002** (New) | High | **Not fixed** | `6fac274` |

---

## Findings

### M0-001 — High — Go/wazero WASM backend spike and termination proof
- **Verdict:** **Fixed**
- **Commit(s):** `9bceb50`, `187d18c`, `26befec`
- **Evidence:** `internal/backend/wasm/driver.go:302-376`, `internal/backend/wasm/engine.go`, `internal/backend/wasm/guest.go`, `docs/DECISIONS.md:12-16` (`ADR-0002` `accepted`). The wazero + `fastschema/qjs` QuickJS-NG WASM sandbox is implemented, pinned by SHA-256 and runtime version (`0.10.1`), strips host capabilities, and terminates infinite loops via context deadline/cancellation (`WithCloseOnContextDone`) and OOM bombs via memory caps.
- **Test(s):** `go test -count=1 ./internal/backend/wasm/...` (`TestLoopTerminates`, `TestMemBombContained`, `TestEscapeNoCapabilities`, `TestIsolationProbe`, `TestEnginePinSHA256`, `TestEnginePinVersion`, `TestInvokeJobs`) — `ok github.com/dbirks/smush/internal/backend/wasm 4.301s`.

### M0-002 — High — Apple Watch QuickJS React, interrupt, and OOM evidence
- **Verdict:** **Partially fixed**
- **Commit(s):** `0dce2da`, `8fe5f19`, `9329315`, `2149ca7`
- **Evidence:**
  - `clients/apple/Packages/SmushCore/Sources/SmushCore/Engine.swift:99-110`: `CallbackBox.scheduleTimer` now emits `{"type":"fatal","message":...}` to `onPost` before `disposeOnQueue()` on `SMUSH_ERR_INTERRUPTED` / `SMUSH_ERR_OOM`.
  - `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/EngineTests.swift:111-172`: adds `testWatchDefaultLimitsMatchBudget`, `testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine`, `testEventInterruptIsReported`, and `testTimerInterruptReportsFatal`.
  - `.github/workflows/apple-simulator.yml:122-134`: runs `SmushCoreTests` (except 4 `URLProtocol`-mock network classes) on `watchOS Simulator`.
  - CI run `47134743359` (`0dce2da`) passed `apple-simulators`. Run `47136995654` (`d9f6017`) passed `SmushCoreTests` on both iOS and watchOS Simulators, while `SmushWatchUITests` failed on AC-24 (`testA2uiStarterRendersSupportedSubset`). Commit `2149ca7` fixes `Renderer.swift` for that UI test, but has not yet run in `apple-simulator.yml`.
- **Test(s):** CI `gh run view 47134743359 -R dbirks/smush` (success) and `47136995654` (`SmushCoreTests` pass on iOS/watchOS; `SmushWatchUITests` failed prior to `2149ca7`).
- **Remaining work:**
  1. Push/run `.github/workflows/apple-simulator.yml` on `HEAD` (`>= 2149ca7`) and record the green `apple-simulators` run ID and artifact.
  2. Complete the owner-hardware Apple Watch verification step (`docs/RELEASE-CHECKLIST.md` §1–2).

### M1-R-001 — Critical — Web console auth paths and CSRF reload loss
- **Verdict:** **Fixed**
- **Commit(s):** `d75deeb`
- **Evidence:** `internal/auth/routes.go:17-22` removed `Root: true`, so `mountRoutes` (`internal/api/wire.go:260-263`) mounts `/auth/login`, `/auth/logout`, `/auth/me`, `/admin/tokens`, `/admin/tokens/{id}/revoke` under `/api/v1`, matching `web/src/api/client.ts:52`. `handleMe` (`internal/auth/routes.go:85-92`) returns `csrfToken` for browser sessions, and `web/src/App.tsx:90` restores it via `setCsrfToken`.
- **Test(s):** `go test -count=1 ./internal/auth/...` and `go test -count=1 -run TestAuthScopeCSRFBootstrapAndLogsRedaction ./internal/api/` — passed (`ok` at `f4b69a2`).

### M1-R-002 — High — Unscoped device provider invocation without deployment or grant
- **Verdict:** **Fixed**
- **Commit(s):** `663179a`, `24e0392`
- **Evidence:** `internal/providers/routes.go:83-102, 137-210` enforces `d.authorizeCall` on `/providers/{alias}/chat` and `/providers/{alias}/transcribe`. `internal/api/wire.go:46-56, 154` wires `Deployments: deployed` (`dep.Status == releases.DeployHealthy`), `Authorizer: s.permissions`, and `Requested: s.lookupRequested` (`latestManifest` + device platform). Minor note: `s.lookupRequested` (`wire.go:202-216`) reads `Latest` rather than the device's pinned healthy generation, though `Authorizer.Authorize` still requires an explicit `allow` grant in `capability_grants`.
- **Test(s):** `go test -count=1 ./internal/providers/...` (`TestDeviceCallsRequireDeploymentAndGrant`, `TestDeviceDenialWithoutPlatformOrAnonymous`) — `ok 0.151s`.

### M1-R-004 — High — Preview frame origin checks and `frame-ancestors` CSP
- **Verdict:** **Fixed**
- **Commit(s):** `08f01ac`
- **Evidence:** `packages/preview/src/frame.ts:210-224, 312-317, 374-376` parses `expectedParentOrigin` from `#parent=`, rejects messages unless `expectedParentOrigin && event.source === window.parent && event.origin === expectedParentOrigin`, and never posts to `"*"`. `internal/web/embed.go:120-126, 188-202` sets `frame-ancestors <adminOrigin>` (`'none'` when absent/invalid).
- **Test(s):** `go test -count=1 ./internal/web/...` (`TestPreviewHandlerCSPAndHeaders`, `TestPreviewHandlerRejectsUnsafeAdminOriginsAndPaths`) — `ok 0.003s`; `packages/preview/test/frame.test.ts:4` and `packages/preview/e2e/preview.spec.ts:317` cover origin validation and hostile third-origin framing in the preview package.

### M1-B2-001 — High — Job runner spins and stops scheduling
- **Verdict:** **Fixed**
- **Commit(s):** `393138c`
- **Evidence:** `internal/jobs/worker.go:128-165` replaces spinning `takeSlots` with single-token `select { case <-slots: case <-ctx.Done(): break loop }`, releasing the token and calling `wait(ctx, poll)` on errors or empty claims.
- **Test(s):** `go test -count=1 ./internal/jobs/...` (`TestRunnerShutdownIsPromptWhileASlotIsBlocked`, `internal/jobs/worker_slot_test.go`) — `ok 1.608s`.

### M1-B2-002 — High — Expired and cancelled jobs replayed despite ambiguous side effects
- **Verdict:** **Partially fixed**
- **Commit(s):** `393138c`, `6fac274`
- **Evidence:** `internal/jobs/claim.go:116-135` atomically settles expired `cancel_requested` rows and expired unsafe rows (`NOT (safe_to_retry = 1 OR type IN (...))`) to `unknown_outcome`. However, timed-out or throwing non-idempotent jobs (`safe_to_retry = 0`) are still requeued by `Runner.execute` + `Queue.Fail` (see **M5-002** and **J-01-001** below).
- **Test(s):** `go test -count=1 ./internal/jobs/...` (`TestServerRestartDoesNotReplayAmbiguousEffect`, `TestRowRetryPolicy`) — `ok 1.608s`.
- **Remaining work:** Same as **M5-002** / **J-01-001**: prevent `Queue.Fail` from requeuing when `!j.SafeToRetry`.

### M1-B2-003 — High — Driver token creates an unrestricted dev session
- **Verdict:** **Fixed**
- **Commit(s):** `a0e903a`
- **Evidence:** `internal/preview/preview.go:497-537` calls `s.auth.MintPreviewSession`, issuing a session with `ScopePreview` bound in memory to `(appID, previewSessionID)` (`internal/auth/session.go:280-355`). `internal/api/middleware.go:289-304` and `preview.go:142-151` restrict that session to `/auth/me` and driver routes for `boundID`, `preview.Service.close` (`preview.go:251-255`) revokes bound sessions, and server restart invalidates in-memory bindings.
- **Test(s):** `go test -count=1 ./internal/preview/... ./internal/auth/...` (`TestDriverTokenRestrictedSessionCrossAppNonPreviewAndClose`, `TestMintPreviewSessionRestrictedAndFailClosedOnRestart`) — passed (`0.031s`, `4.748s`).

### M1-B2-004 — High — Vault silently generates a replacement for a missing historical key
- **Verdict:** **Fixed**
- **Commit(s):** `b38cf69`
- **Evidence:** `internal/vault/masterkey.go:154-164`: `loadFile` returns `&ErrKeyMissing{Version: version, Path: path}` on `fs.ErrNotExist` and never auto-creates missing files; key creation occurs only in `newKeyRing` (empty keyring) and `rotate` (`createKeyFile`).
- **Test(s):** `go test -count=1 ./internal/vault/...` (`TestMissingKeysAndExclusiveCreation`, `TestRotateDoesNotOverwriteKey`) — `ok 0.394s`.

### M1-B2-005 — High — Concurrent vault operations race key rotation
- **Verdict:** **Fixed**
- **Commit(s):** `b38cf69`
- **Evidence:** `internal/vault/masterkey.go:36`: `keyRing.mu` (`sync.RWMutex`) serializes `Vault.Set` (`internal/vault/vault.go:132`), `Vault.Rotate` (`vault.go:247`), `Vault.decrypt` (`vault.go:95`), and `keyRing.get` (`masterkey.go:301`).
- **Test(s):** `go test -count=1 -race ./internal/vault/...` (`TestConcurrentSetResolveRotate`) — `ok 2.730s`.

### M2-002 / RR-003 — High — Build dependency & frozen-install integrity
- **Verdict:** **Partially fixed**
- **Commit(s):** `c4e5009`, `d3307b7`, `feb716d`
- **Evidence:**
  - `feb716d` added `checkNodeModulesLayout` (`internal/build/frozen.go:51, 133-187`) before the `SMUSH_BUILD_SKIP_FROZEN_INSTALL` check (`frozen.go:54`), rejecting nested `node_modules` and case-variant `Node_Modules` outside root `node_modules`; updated `copyProjectForVerification` (`frozen.go:224`), `packageDirOf` (`containment.go:171-200`), and `canonicalDeniedName` (`containment.go:216-223`); and added `TestVerifyFrozenInstallFlagsExtraPackageNotInLockfile` (`frozen_test.go:192-243`).
  - **Residual gaps still open at `f4b69a2`:**
    1. **Untrusted `node_modules/.modules.yaml` `storeDir`:** `projectStoreDir` (`internal/build/frozen.go:195-209`) still reads `storeDir` blindly from `projectDir/node_modules/.modules.yaml` and passes `--store-dir=...` to `InstallDeps` (`frozen.go:83`), which runs `pnpm --offline` (`deps.go:318-324`) without verifying store contents against `pnpm-lock.yaml`'s `resolution.integrity`.
    2. **Case-sensitive attribution in `bundle.go` and `policy.go`:** `packageOfInput` (`internal/build/bundle.go:437-448`) and `isNodeModulesInput` (`bundle.go:450`) still use case-sensitive `strings.LastIndex(path, "node_modules/")` / `strings.Contains(path, "node_modules/")`, and `policyFilter` (`internal/build/policy.go:92`) is case-sensitive. On case-insensitive filesystems (macOS APFS / Windows NTFS) where the root directory on disk is spelled `node_modules` (passing `checkNodeModulesLayout`), importing `"./Node_Modules/react-dom/index.js"` (or a `Node_Modules/` directory inside `node_modules/`, which `checkNodeModulesLayout` skips at `frozen.go:164`) records `"Node_Modules/..."` in `mf.Inputs`, causing `isNodeModulesInput` to return `false` and `bundledPackageDirs` (`identity.go:295`) to skip `lockedPackageCheck`.
    3. **CI guard scope:** `.github/workflows/linux-core.yml` runs `Refuse frozen-install bypass (AC-29)` in `verify` (`57-73`), not in `standalone-scaffold` (`92-116`) or `e2e-preview` (`118-157`).
- **Test(s):** `go test -count=1 ./internal/build/...` (`TestVerifyFrozenInstallFlagsExtraPackageNotInLockfile`, `TestVerifyFrozenInstallRejectsNestedNodeModules`, `TestVerifyFrozenInstallRejectsCaseVariantNodeModulesDir`, `TestBundleRejectsCaseVariantNodeModulesImport`) — `ok 1.256s`.
- **Remaining work:**
  1. Reject or ignore untrusted `storeDir` paths from `node_modules/.modules.yaml` (never accept paths inside `projectDir` or untrusted roots; prefer host-configured store or verify package files against `resolution.integrity` in Go).
  2. Switch `isNodeModulesInput`, `packageOfInput`, and `policyFilter` (`internal/build/bundle.go:437-450`, `internal/build/policy.go:92`) to case-insensitive matching (`isNodeModulesName` / `lastNodeModulesComponent` / `(?i)`), with a test simulating `Node_Modules/` input paths under a root `node_modules/`.
  3. Add the `SMUSH_BUILD_SKIP_FROZEN_INSTALL` CI guard to `standalone-scaffold` and `e2e-preview` in `.github/workflows/linux-core.yml`.

### M3-001 — High — Unauthenticated refresh requests filling the replay store
- **Verdict:** **Fixed**
- **Commit(s):** `24c34c5`
- **Evidence:** `internal/devices/routes.go:83-126` (`handleRefresh`) enforces: (1) per-IP sliding-window rate limit (`s.refreshLimit.Allow`, `internal/devices/ratelimit.go:13-56`: 30 attempts / 10 min, max 4096 keys); (2) refresh token format check (`validateTokenFormat`); (3) proof verification without writing to the replay table (`verifyProofCore(..., nil, false, ...)`); (4) read-only `checkRefreshToken`; and (5) bounded `admitJTI(..., jtiStoreCap)` (`internal/devices/replay.go:22-46`, 100k cap failing closed with `UNAVAILABLE`). Note: `refreshLimit` is in-memory per-IP without a cross-IP global request cap, though unauthenticated callers write nothing to SQLite.
- **Test(s):** `go test -count=1 -race ./internal/devices/...` (`TestRefreshBogusTokensWriteNoReplayRows`, `TestRefreshWrongKeyWritesNothing`, `TestRefreshReplayStillProtected`, `TestAdmitJTICapFailsClosed`) — `ok 5.506s` (and `go test -count=1 ./internal/devices/...` `ok 0.300s`).

### M4-001 — High — Config backup retrieval bypassing app scope
- **Verdict:** **Fixed**
- **Commit(s):** `1c6681a`
- **Evidence:** `internal/snapshots/routes.go:106-124` (`handleConfig`) loads the snapshot via `s.Get` first and checks `actor.AllowsApp(snap.AppID)` before calling `s.ConfigExport`.
- **Test(s):** `go test -count=1 ./internal/snapshots/...` (`TestRouteConfigReadEnforcesAppScope`) — `ok 1.543s`.

### M4-002 — High — Encrypted backup does not authenticate source identity
- **Verdict:** **Fixed**
- **Commit(s):** `1c6681a`
- **Evidence:** `internal/snapshots/crypto.go:28, 151-260`, `internal/snapshots/snapshots.go:234-239, 450-505` use envelope `v2`, serialize `envIdentity` (`V`, `ServerID`, `AppID`, `BackupID`, `Kind`, `Format`) into AEAD associated data, and validate it in `checkIdentity` before restore planning or application.
- **Test(s):** `go test -count=1 ./internal/snapshots/...` (`TestBackupEnvelopeBindsIdentity`, `TestCrossServerRestoreIsRejected`) — `ok 1.543s`.

### M4-003 — High — Data backups default to plaintext
- **Verdict:** **Fixed**
- **Commit(s):** `1c6681a`
- **Evidence:** `internal/snapshots/routes.go:56-80` sets `encrypt = !req.Plaintext` by default (plaintext requires explicit audited opt-out), and `internal/snapshots/restore.go:124` encrypts pre-restore backups whenever `s.keys != nil`.
- **Test(s):** `go test -count=1 ./internal/snapshots/...` (`TestRouteDataBackupEncryptedByDefaultAndPlaintextAudited`) — `ok 1.543s`.

### M4-004 — High — Generation objects neither recorded nor protected
- **Verdict:** **Fixed**
- **Commit(s):** `24e0392`
- **Evidence:** `internal/releases/generations.go:139-166` stores `next.EntryObject` in `bundle_object` and transactionally calls `st.objects.Ref(ctx, tx, hash)` for `EntryObject`, `SourceObject`, `backendObject`, and all `assets`. `internal/releases/deploy_routes.go:24-28` calls `gens.SetObjects(refs)` when wired by `internal/api/wire.go:163`.
- **Test(s):** `go test -count=1 ./internal/releases/...` (`TestGenerationUploadRoute`, `TestSyncRollbackAndArtifactRetention`) — `ok 0.340s`.

### M4-005 — High — Deployment and rollback recovery absent
- **Verdict:** **Fixed**
- **Commit(s):** `24e0392`, `2c8970c`
- **Evidence:** `internal/api/wire.go:163-164` wires `releases.DeployRoutes` and `releases.SyncRoutes`. `internal/releases/deploy_routes.go:31-45` and `internal/releases/deploy.go:89-245, 345-432` implement app-scoped `POST /apps/{id}/deployments` (with `rollback` + `confirm` + `approveMigration`), generation CRUD/pinning, monotonic per-device/app sequences, artifact availability checks, and stale-ack `STALE_REVISION` rejection.
- **Test(s):** `go test -count=1 ./internal/releases/...` (`TestDeployRoutes`, `TestRollbackUsesANewerSequenceForAnOlderGeneration`, `TestAckForAnOlderSequenceIsRecordedButNotApplied`, `TestMigrationApprovalRoute`) and `go test -count=1 -run TestDeployPreviewWire ./internal/api/` — passed.

### M5-001 — High — Outbox effects repeated after crash or ambiguous error
- **Verdict:** **Not yet landed**
- **Commit(s):** `f4b69a2` (unfixed in `main`; fix in progress in working tree)
- **Evidence:** At `HEAD` of `main` (`f4b69a2`), `internal/idempotency/idempotency.go:94-103` still runs `handler(rec, r)` before writing to `idempotency_receipts`, so a crash, disconnect, or DB write error after upstream execution leaves no receipt and replays the upstream call.
- **Test(s):** `go test -count=1 ./internal/idempotency/...` (`TestReplayConcurrentConflictAndExpiry`, `ok 0.014s`) does not test crash/disconnect before receipt commit.
- **Remaining work:** Land durable pre-dispatch operation reservation and ambiguous-outcome reconciliation in `internal/idempotency` (with crash/disconnect boundary tests) onto `main`.

### M5-002 — High — Timeouts automatically retry potentially non-idempotent jobs
- **Verdict:** **Not fixed**
- **Commit(s):** `f4b69a2` (unfixed in `main`; also see **J-01-001**)
- **Evidence:** `internal/jobs/worker.go:247-253` returns `Retryable: true` on handler `context.DeadlineExceeded`, and `internal/jobs/queue.go:482-488` requeues whenever `p.Retryable && j.Attempt < j.MaxAttempts` without consulting `j.SafeToRetry`.
- **Test(s):** `internal/jobs/worker_test.go:99` (`TestRunnerTimeoutIsRetryable`) explicitly tests retrying a timed-out job regardless of `SafeToRetry`.
- **Remaining work:** In `Queue.Fail` (`internal/jobs/queue.go:482`), only requeue if `j.SafeToRetry` (or a registered safe kind) is true; otherwise settle timed-out / ambiguous failures to `unknown_outcome` (and add a test for a `safe_to_retry = false` job timing out after a side effect).

### M7-001 — High — Connection requests bypass capability grants
- **Verdict:** **Fixed**
- **Commit(s):** `ea7237a`, `24e0392`
- **Evidence:** `internal/connections/routes.go:93-119` and `internal/api/wire.go:153` enforce `d.Deployments` (`dep.Status == releases.DeployHealthy`), `d.Requested`, non-empty device `platform`, and `d.Authorizer.Authorize(..., "connections.request", 1)` before `broker.Do`. (Same minor note as `M1-R-002`: `s.lookupRequested` reads `Latest` rather than the device's pinned healthy generation, while `Authorizer` still requires an explicit `allow` grant.)
- **Test(s):** `go test -count=1 ./internal/connections/...` (`TestDeviceAuthorizationFailsClosed`, `TestDeviceGrantIntersection`) — `ok 0.725s`.

### NATIVE-001 — High — Apple & Android capability grants fail open / ignore expiry or scope
- **Verdict:** **Fixed**
- **Commit(s):** `a85380c`, `0dce2da`, `e085def`
- **Evidence:**
  - **Apple:** `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:334-350` persists full grant policy (`appUuid`, `deviceId`, `policy`); `CapabilityBroker.swift:190-200` calls `releaseCache.policyGrants(for:deviceId:now:)` at every dispatch; `SyncService.swift:529-539` re-evaluates `parseGrants(..., now: clock())` at outbox flush. Tested by `SecurityHardeningTests.swift:496-610` (`testRollbackAfterGrantExpiryUsesCurrentPolicy`) and `OutboxTests.swift:864-882` (CI run `47134743359` / `47136995654`).
  - **Android:** `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:109-160, 339, 472-480` parses `allow`/`deny` with deny-wins, `deviceId` scope, and `expiresAt` tokens (`capability#<expiryMs>`), re-evaluated against `deps.clock()` via `liveGrants` on every `grants(id)` call (bridge dispatch + outbox flush). Tested by `HostRepositoryGrantTest.kt` and `HostRepositorySyncTest.kt:702-863` (executed in Android CI `:app:testDebugUnitTest`, run `47136995651`, and `47236687953` `build`).
- **Test(s):** CI runs `47134743359`, `47136995654` (`SmushCoreTests`), and `47136995651` (`build`).

### NATIVE-002 — High — Cleartext / unpinned TLS trust on Apple & Android
- **Verdict:** **Partially fixed**
- **Commit(s):** `d27bba5`
- **Evidence:**
  - **Android:** `clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:53, 99-121, 289-342` implements OkHttp `CertificatePinner` (`ServerPinMismatchException`) with unit tests in `ApiClientPinTest.kt` (`47236687953` `build` passed). **However**, `clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:234-273` (`Pairing()`) has no QR/SPKI pin input and saves `{"server": address, "credentials": tokens}` without any pin, and `HostRepository.defaultDeps` (`HostRepository.kt:206`) constructs `ApiClient(server, ...)` without passing `spkiPin` — so SPKI pinning is unwired in the Android app.
  - **Apple:** `.github/workflows/apple-simulator.yml:127-134` still skips `SecurityHardeningTests` on watchOS, and `SecurityHardeningTests.swift` still tests `URLProtocol` mocks / `SecTrust` helpers rather than real `URLSession` TLS + redirect handshakes on Phone and Watch simulators.
- **Test(s):** CI runs `47236687953` (`build`), `47136995654` (iOS `SmushCoreTests`; watchOS skipped `SecurityHardeningTests`).
- **Remaining work:**
  1. Wire QR/SPKI pin capture, persistence in `CredentialStore`, and `ApiClient.create(server, pair, spkiPin)` into Android `MainActivity.Pairing()` and `HostRepository.defaultDeps`.
  2. Add live local TLS + redirect tests (platform-trusted bootstrap and mismatched explicit pin) to Apple Phone and Watch CI suites without relying on `URLProtocol` on watchOS.

### NATIVE-003 — High — Android activation health check & crash consistency
- **Verdict:** **Partially fixed**
- **Commit(s):** `bf58e2e`, `ae7b5a9`, `f4b69a2`
- **Evidence:** `clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:118-119, 191-218` isolates `HealthCandidateSurface` via `.offset(y = -CandidateOffScreen)` (`-10_000.dp`, placed before `.testTag` in `f4b69a2` after `47236687953` failed `HealthCandidateIsolationTest`), `.alpha(0f)`, `.clearAndSetSemantics { }`, and `PointerEventPass.Initial` input consumption. `clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:12-35` and `ReleaseCacheCrashTest.kt` test IO failures/ENOSPC at every step of stage/activate/rollback/quarantine (`47135623045`).
- **Test(s):** CI runs `47135623045`, `47136995651` (prior to `ae7b5a9`); `47236687953` failed `emulator` (`HealthCandidateIsolationTest`) prior to `f4b69a2`, and `f4b69a2` has not yet run on CI.
- **Remaining work:**
  1. Obtain a green Android `emulator` CI run covering `f4b69a2`.
  2. Prevent `Modal` nodes inside a health candidate from escaping `HealthCandidateSurface` via `Renderer.kt`'s separate dialog window (`MainActivity.kt:187-189`).
  3. Add process-kill / fault-injection tests spanning `HostRepository.sync` `journal.json` / `prefs` / ack boundaries.

### NATIVE-005 — High — Cached releases executed without rechecking integrity
- **Verdict:** **Partially fixed**
- **Commit(s):** `a85380c`, `bf58e2e`
- **Evidence:**
  - **Apple:** `ReleaseCache.swift:594-623, 1213-1224` now quarantines corrupt `state.json` on `DecodingError` and rebuilds `currentGeneration`/`previousGeneration` only from re-verified signed releases (`testMalformedStateRecoversOnlyVerifiedGenerations` in `ReleaseCacheTests.swift:226-260`, CI `47134743359`).
  - **Android:** `ReleaseCache.kt:100-103, 168-174` quarantines corrupt `journal.json` and persists updated `journal.json` after quarantining corrupt directories; `ReleaseCacheCrashTest.kt` tests IO faults at every quarantine/recovery step (`47135623045`).
- **Test(s):** CI runs `47134743359` (Apple), `47135623045` / `47136995651` (Android).
- **Remaining work:** Add IO fault-injection / failed-quarantine tests on Apple (matching Android's `ReleaseCacheCrashTest`), and verify non-`DecodingError` read/JSON edge cases in Apple `loadState`.

### NATIVE-010 — High — Outbox replay endpoints, grant decisions, and sync fields diverge from server contracts
- **Verdict:** **Partially fixed**
- **Commit(s):** `e085def`
- **Evidence:** Android `HostRepository.kt:477` now resolves canonical registry grants via `CapabilityRegistry.grantFor(operation)` (`backend.request` -> `"backend"`, `CapabilityRegistry.kt:19`) and tests all 4 operations in `HostRepositorySyncTest.kt:768-863` (`47236687953` `build`). However, neither Apple nor Android has cross-stack integration tests replaying the 4 operations against the real Go server.
- **Test(s):** CI runs `47236687953` (`build`), `47134743359` (`OutboxTests` with mocks).
- **Remaining work:** Add cross-stack integration tests driving Apple and Android outbox replay (`jobs.submit`, `connections.request`, `ai.chat`, `backend.request`) against the real Go server routes, verifying URLs, `?app=`, `Idempotency-Key`, replay, and `409 CONFLICT`.

### NATIVE-011 — High — Apple outbox server identity, DPoP nonce/clock recovery, and SQLite kill recovery
- **Verdict:** **Partially fixed**
- **Commit(s):** `4a0d2c2`, `0dce2da`
- **Evidence:** `OutboxTests.swift:864-882, 1134-1315` covers grant-expiry at flush, 4xx terminal fail-fast, and `launchCachedApp` pairing hydration (`47134743359`). However, `OutboxTests.swift` still lacks a replay-specific clock-skew challenge test, a live `URLSession` TLS/redirect test, an Apple process-kill SQLite lost-response recovery test, and a real Go server replay test.
- **Test(s):** CI runs `47134743359`, `47136995654` (`SmushCoreTests` on iOS; `OutboxTests` skipped on watchOS per `8fe5f19`).
- **Remaining work:** Add Apple replay clock-skew retry, live TLS/redirect, process-kill SQLite lost-response recovery, and real-server replay tests.

### NATIVE-013 — High — Android outbox replay grant checks, WAL durability, and sync error isolation
- **Verdict:** **Partially fixed**
- **Commit(s):** `0377215`, `e085def`
- **Evidence:** `e085def` fixed `backend` grant mapping (`HostRepository.kt:477`), and `0377215` enabled `:app:testDebugUnitTest` in `.github/workflows/android.yml:23` (`47136995651`, `47236687953`). Still missing from `Re-review 3`: an instrumented disk-full / SQLite write-failure test on `Outbox.enqueue`, and a real-server restart / lost-response replay test (`OutboxKillTest` uses a mock server).
- **Test(s):** CI runs `47136995651` (`build` + `emulator`), `47236687953` (`build`).
- **Remaining work:** Add an instrumented disk-full `Outbox.enqueue` durability test and a real Go server lost-response replay test.

---

## J-01 Lease / Replay Correctness (`6fac274`)

Inspected `internal/jobs/claim.go`, `internal/jobs/routes.go`, `internal/jobs/worker.go`, `internal/jobs/queue.go`, `internal/backend/manager.go` (`RunJob`), `internal/backend/wasm/driver.go` (`InvokeJob`), and `internal/api/wire.go` (`resolveJobs`, `deviceGeneration`, `Fallback`) at `f4b69a2`.

- **What holds:**
  - `POST /apps/{id}/jobs` (`internal/jobs/routes.go:87-117`) checks idempotent replay before `deps.Resolve`, pins new device submissions to the device's latest healthy generation (`internal/api/wire.go:71-98` via `deployer.PreviousHealthy`), rejects apps with no deployed backend (`503 UNAVAILABLE`), rejects undeclared `type` (`400 INVALID_ARGUMENT`), and persists `generation` and `safe_to_retry` from the signed manifest (`006_job_kind_policy.sql`).
  - `Claim` (`internal/jobs/claim.go:116-135`) settles expired `cancel_requested` rows and expired rows with `safe_to_retry = 0` (when not in `RegisterKind` safe types) to `unknown_outcome`.
  - `Runner.Fallback` (`internal/api/wire.go:82-84`) calls `backendMgr.RunJob` using `j.Generation` (`internal/backend/manager.go:704`).

- **Two High bugs and one Caveat found:**

### J-01-001 (High, overlaps M5-002) — Non-idempotent jobs (`safe_to_retry = 0`) are re-executed after timeouts and thrown errors
- **Verdict:** **Not fixed**
- **Commit(s):** `6fac274`
- **Evidence:**
  1. `internal/jobs/worker.go:247-253`: on `context.DeadlineExceeded`, `Runner.execute` emits `&httpx.Problem{Code: httpx.CodeTimeout, ..., Retryable: true}`.
  2. `internal/backend/wasm/driver.go:444, 465`: any JS error thrown by `__smushBackend.jobs[type]` returns `Retryable: true` unless `e.retryable === false` explicitly (and `worker.go:365` `toProblem` defaults non-`*httpx.Problem` errors to `Retryable: true`).
  3. `internal/jobs/queue.go:482-488`: `Queue.Fail` requeues whenever `p.Retryable && j.Attempt < j.MaxAttempts`, **never checking `j.SafeToRetry`**. Consequently, a non-idempotent job (`safe_to_retry = false`, default `max_attempts = 3`) that mutates `ctx.db` or calls an external system and then times out or throws is automatically re-claimed and executed up to 3 times.
- **Test(s):** `go test -count=1 ./internal/jobs/... ./internal/backend/wasm/... ./internal/api/...` passes (`TestRowRetryPolicy` only tests lease expiry, not `Fail`/timeout/throw on `safe_to_retry = false`; `TestRunnerTimeoutIsRetryable` expects retry).
- **Remaining work:** Gate requeuing in `Queue.Fail` (`internal/jobs/queue.go:482`) on `j.SafeToRetry` (or explicitly idempotent server kinds); mark timed-out or ambiguous failures of `safe_to_retry = false` jobs as `unknown_outcome` (or terminal `failed` with `reconcile: required`) and add tests for side-effect-then-timeout and side-effect-then-throw with `safe_to_retry = false`.

### J-01-002 (High) — `POST /apps/{id}/jobs` and `Runner.Fallback` bypass `jobs.submit` / `backend` capability grants
- **Verdict:** **Not fixed**
- **Commit(s):** `6fac274`
- **Evidence:** `protocol/capabilities/jobs.json:8, 144, 259, 399` requires `"grant": "jobs.submit"` for all `jobs.*` methods, and `internal/backend/routes.go:127-160` enforces `backend.request` via `permissions.Authorizer`. By contrast, `internal/jobs/routes.go:73-207` and `internal/api/wire.go:156` only verify `requireDeviceDeployment` (`deployments` row existence in `internal/api/middleware.go:337-349`) and `deviceGeneration` (`PreviousHealthy` in `wire.go:71-81`) — neither `jobs.Routes` nor `Runner.Fallback` (`wire.go:82-84`) / `backendMgr.RunJob` (`manager.go:699-726`) invokes `permissions.Service.Authorize`. A paired device with a healthy deployment can therefore submit and execute backend jobs even when both `jobs.submit` and `backend` grants are denied or revoked. (Note: `internal/api/jobs_runtime_wire_test.go:141` grants `"backend"` and never `"jobs.submit"`, yet `POST /apps/{id}/jobs` succeeds.)
- **Test(s):** `go test -count=1 -run TestJobsRuntimeWiredDevice ./internal/api/` (`ok 1.075s`, demonstrates no `jobs.submit` grant is checked).
- **Remaining work:** Wire `Authorizer` / `RequestedLookup` into `jobs.RouteDeps` (`internal/jobs/routes.go`, `internal/api/wire.go:156`) and enforce `permissions.Authorize(..., "jobs.submit", 1)` for device actors on job endpoints (plus verify `backend` / `jobs.submit` policy consistently), with negative tests for missing/denied/revoked grants.

### J-01-003 (Caveat) — Global `RegisterKind` overrides per-row `safe_to_retry = 0` and dispatch
- **Evidence:** `internal/jobs/claim.go:98-108` constructs `(safe_to_retry = 1 OR type IN (<RegisterKind safe types>))`, and `internal/jobs/worker.go:203-206` resolves `r.lookup(job.Type)` before `r.Fallback` without scoping to system vs app jobs (`job.Generation == 0`). If a server-internal kind is registered with `SafeToRetry: true` under a name an app also declares as `[[backend.jobs]] type = "...", safe_to_retry = false`, lease expiry replays the non-idempotent app job and `Runner` routes it to the internal handler.
- **Remaining work:** Restrict `RegisterKind` / `r.lookup` matching to unpinned system jobs (`generation IS NULL`) or reserve a prefix so app job kinds (`generation > 0`) are governed solely by `safe_to_retry` and `Fallback`.

---

## Corrections (2026-12-04, from milestone-review-audit.md)

Citation errors in this file found by `docs/reviews/milestone-review-audit.md` §3, re-verified with `git show --stat` / `git log -S`. The verdicts and the history above are unchanged; only the citations are wrong.

- **M0-001 (summary table and finding): `26befec` cited for `internal/backend/wasm/guest.go`.** Wrong: `git show --stat 26befec` changes only `internal/backend/wasm/driver_test.go` (a 30 s wall budget for `TestMemBombContained`). `guest.go` (433 lines) was added by `9bceb50`, already cited in the same row. **Verdict unchanged: Fixed** (on `9bceb50` / `187d18c`).
- **M1-R-001 (the only Critical): `d75deeb` cited together with `web/src/App.tsx:90`.** Wrong: `git show --stat d75deeb` touches only `internal/api/server_test.go` and `internal/auth/{auth,password,routes,session,tokens}.go`(+tests) — it never touches `web/`. The web half (restoring the session CSRF token from `/auth/me`) predates this finding and came from `04b9d27` (`git log -S 'me.csrfToken' -- web/src/App.tsx` → `04b9d27`; the line is `web/src/App.tsx:90` at the reviewed `f4b69a2`, `web/src/App.tsx:118` at HEAD). **Verdict unchanged: Fixed** — the route/CSRF-server half is `d75deeb`, the client half is `04b9d27`, both present in the tree.
- **M4-005: `2c8970c` cited with `internal/api/wire.go:163-164`.** Wrong: `git show --stat 2c8970c` touches only `internal/releases/{deploy.go,deploy_routes.go,migration_approval_test.go}`. The `releases.DeployRoutes` / `releases.SyncRoutes` wiring at `internal/api/wire.go:163-164` came from `24e0392` (already listed in the same row; `git show 24e0392 -- internal/api/wire.go` adds those two lines). **Verdict unchanged: Fixed**.
- **M0-002: `9329315` listed among the fix commits.** Wrong attribution for this finding: `git show --stat 9329315` is the AC-24 SDK-built A2UI starter fixture commit (`protocol/fixtures/bundles/sdk-a2ui/{bundle.js,manifest.json}`, `SmushPhoneUITests.swift`, `SmushWatchUITests.swift`, `clients/apple/project.yml`, `scripts/regen-sdk-fixture.sh`) — no interrupt/OOM evidence. The M0-002 evidence is `0dce2da` (`Engine.swift` fatal-before-dispose + `EngineTests`), `8fe5f19` (watchOS `SmushCoreTests` in CI) and `2149ca7` (`Renderer.swift` AC-24 UI test). **Verdict unchanged: Partially fixed** (still needs a green `apple-simulator.yml` run ≥ `2149ca7` and the owner-hardware gate).
