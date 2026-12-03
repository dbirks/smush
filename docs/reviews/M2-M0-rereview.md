# Independent Re-review: M2-002 (RR-003) and M0-002

Review of committed `HEAD` `7339bf13750df66295470b7000e36ee6b4617fe6` (`7339bf1`), conducted in a fresh `git archive 7339bf1` export on 2026-12-03. Only committed `HEAD` was inspected and executed; concurrent working-tree edits were excluded. No code was modified.

## Summary Verdicts

| ID | Severity | Original / Prior State | Re-review Verdict (`7339bf1`) | Threat-model Disposition |
|---|---|---|---|---|
| **M2-002 / RR-003** | High | Partially fixed (`M0-review.md` RR-003); fixes in `35cafb0`, `c4e5009`, `d3307b7`, `a6dbd08`, `e12fb97`, `ef83e8f` | **Partially fixed** — all 3 original RR-003 gaps are closed in code and tested on Linux, **but** two new/residual bypasses remain on paper (`Node_Modules` case-insensitive path bypass; untrusted `node_modules/.modules.yaml` `storeDir` trusted by `pnpm --offline`) | Keep **open** until case-insensitive `node_modules` handling and `storeDir` trust/integrity validation are fixed |
| **M0-002** | High | Open (`d90da72` partial; "CI-verified pending", no watchOS interrupt/OOM pass) | **Partially fixed** — watchOS simulator now runs `@smush/react` UI tap test, `SDKBundleTests`, and `EngineTests.testInfiniteLoopIsInterrupted`, **but** zero OOM / memory-cap tests exist in `clients/apple`, timer-callback faults silently dispose without reporting `fatal`, and no green `apple-simulator.yml` run is recorded on `HEAD` | Keep **open** — cannot close on simulator + owner-hardware step until watchOS OOM + default-limits + timer-fault tests are added and pass in `apple-simulator.yml` |

---

## Findings

### 1. M2-002 / RR-003 — High — Build package integrity: **Partially fixed**

#### A. Verification of RR-003 closures and tests
1. **Default-on frozen-install content comparison (`d3307b7`, `a6dbd08`) — Fixed (with `storeDir` caveat below):**
   - `internal/build/bundle.go:235` invokes `VerifyFrozenInstallWithOptions(ctx, p.Dir, FrozenInstallOptions{})` unconditionally unless `SMUSH_BUILD_SKIP_FROZEN_INSTALL == "1"` (`internal/build/frozen.go:44`).
   - `VerifyFrozenInstallWithOptions` (`internal/build/frozen.go:43-83`) copies the project without `node_modules` or `.git` and without symlinks (`copyProjectForVerification`, `frozen.go:111-151`), runs `InstallDeps` (`deps.go:275-349`) with `--frozen-lockfile --ignore-scripts --config.side-effects-cache=false --offline` (and `--store-dir` from `projectStoreDir`), and compares `treeDigest` (`containment.go:194-240`) for every package directory in `packageDirsUnder` (`frozen.go:175-208`).
   - Tests: `internal/build/frozen_test.go:17-164` (`TestVerifyFrozenInstallExplicitOptOut`, `TestVerifyFrozenInstallComparesAgainstCleanInstall`, `TestVerifyFrozenInstallReportsFailedInstall`, `TestBundleRejectsTamperedRegistryPackageByDefault`) and `internal/build/frozen_store_test.go:9-32` (`TestProjectStoreDirReadsModulesYaml`).
2. **SDK kit local-spec provenance and archive/tree comparison (`c4e5009`, `d3307b7`) — Fixed:**
   - `authorizedByLocalSpec` (`internal/build/identity.go:94-131`) and `kitStates` (`identity.go:134-161`) require local `@smush/*` specs (and any spec resolving into `vendor/smush-sdk`) to target a file directly inside `vendor/smush-sdk` listed in `kit.json` with matching `name`, `version`, `file` basename, and `sha512-` base64 digest.
   - `lockedPackageCheck` (`identity.go:227-241`) calls `kitTreeMatches` (`internal/build/kit_integrity.go:14-31`) -> `compareKitArchive` (`kit_integrity.go:33-97`), which safely extracts the `.tgz` (`O_CREATE|O_EXCL`, rejects path traversal and non-regular/non-dir tar entries such as symlinks) and verifies `treeDigest(tmp) == treeDigest(installed)`.
   - Tests: `internal/build/lockfile_identity_test.go:404-422` (`TestKitLocalSpecRequiresMatchingTargetAndHash`), `lockfile_identity_test.go:312-340` (`TestBundleRejectsSDKKitVersionMismatch`), and `internal/build/kit_integrity_test.go:15-64` (`TestBundleRejectsTamperedRuntimeKit`).
   - Minor note: `kitTreeMatches` (`kit_integrity.go:20`) checks `e.name != id.Name` whereas `lockedPackageCheck` (`identity.go:230`) sets `localKit` for `entry.name == id.Name || entry.name == dirName`.
3. **Nested `resolution.integrity` parsing (`c4e5009`) — Parser fixed, field unused:**
   - `parsePnpmLock` (`internal/build/lockfile.go:81-93`) extracts both inline `resolution: {integrity: ...}` and 6-space nested `resolution:\n      integrity: ...` into `n.Fields["resolution.integrity"]`, populating `lockIdentityList.integrity` (`lockfile.go:268, 287`).
   - Test: `internal/build/lockfile_identity_test.go:396-402` (`TestResolutionIntegrityMapping`).
   - Note: Go code in `identity.go` / `frozen.go` never reads `lockIdentityList.integrity` directly; integrity enforcement for registry packages relies entirely on `pnpm` during `VerifyFrozenInstallWithOptions`.
4. **Symlinked `node_modules` package directories (`d3307b7`) — Fixed:**
   - `packageDirsUnder` (`frozen.go:213-268`) walks `os.ReadDir`, follows symlinks (`e.IsDir() || e.Type()&os.ModeSymlink != 0`), enforces `inside(project, real)` and cycle detection (`parents[real]`), and `digestResolvedPackage` (`frozen.go:270-283`) + `treeDigest` (`containment.go:217-218`) reject symlinks inside a package tree.
   - Test: `internal/build/frozen_test.go:166-185` (`TestFrozenCompareFollowsPackageSymlink`).
5. **Bypass warning, CI guard, and kit publish guard (`d3307b7`, `ef83e8f`) — Fixed (CI job scope note):**
   - `bundle.go:240-242` emits a warning when `SMUSH_BUILD_SKIP_FROZEN_INSTALL == "1"`. Tested in `internal/build/frozen_bypass_test.go:17-85` (`TestFrozenInstallBypassEmitsWarning`, `TestFrozenInstallNoWarningWithoutBypass`, `TestFrozenInstallBypassValueMustBeExactlyOne`).
   - `.github/workflows/linux-core.yml:57-73` (`Refuse frozen-install bypass (AC-29)`) fails the `verify` job if `SMUSH_BUILD_SKIP_FROZEN_INSTALL` is set in env or `$GITHUB_ENV` (note: `standalone-scaffold` at lines 92-116 and `e2e-preview` at lines 118-157 do not include this explicit guard step).
   - `internal/sdkkit/publish_guard_test.go` verifies kit sources carry no `.npmrc`/`.netrc`/npm tokens (`TestKitSourceTreesCarryNoPublicationAuth`, `TestPublicationGuardRejectsKitCarryingNpmrc`).

#### B. Paper-break analysis of M2-002 / RR-003
1. **Symlinks in `node_modules`:**
   - Out-of-project package symlinks are rejected by `packageDirsUnder` (`frozen.go:225`), `installedPackageID` (`containment.go:171`), and `inputEscapeCheck` (`bundle.go:474`). Intra-package symlinks are rejected by `treeDigest` (`containment.go:217`).
   - Minor note: a symlinked **regular file** directly under `node_modules/` (e.g., `node_modules/evil.js -> ../src/secret.ts`) is skipped by `packageDirsUnder` (`!st.IsDir()`, `frozen.go:235`), but if imported it is rejected by `lockedPackageCheck` -> `installedPackageID` (`containment.go:174`, no readable `package.json`).
2. **Package present in `node_modules` but absent from the lockfile:**
   - If imported, rejected by both `lockedPackageCheck` (`identity.go:253-263`) and `frozenInstallCompare` (`frozen.go:183-186`).
   - If unimported and containing `package.json`, rejected by `frozenInstallCompare` (`os.Stat(want)` fails in `copiedDir`, `frozen.go:183-186`).
   - **Test gap**: `frozen_test.go` has no explicit test for an extra unimported package directory in `node_modules` absent from `pnpm-lock.yaml` triggering `frozenInstallCompare`. (And if `SMUSH_BUILD_SKIP_FROZEN_INSTALL=1` is set, an unimported extra directory is not checked, which is acceptable since it is not bundled.)
3. **Tarball whose integrity matches but contents differ after install scripts:**
   - `CheckDeps` (`deps.go:124-130`) rejects `requiresBuild: true` in `pnpm-lock.yaml`, `InstallDeps` (`deps.go:296`) passes `--ignore-scripts --config.side-effects-cache=false`, and `frozenInstallCompare` compares `projectDir` against the script-less `copiedDir` install (while `kitTreeMatches` extracts kit tarballs in Go without executing scripts).
   - Under `SMUSH_BUILD_SKIP_FROZEN_INSTALL=1`, registry packages fall back to `package.json` `name`+`version` checks only, so postinstall-modified files without `requiresBuild: true` would not be caught when the bypass is active. Also, `frozen_test.go` uses fake `pnpm` scripts rather than a real `pnpm` postinstall-script integration test.
4. **Case-insensitive paths (OPEN — macOS APFS / Windows NTFS bypass):**
   - `isNodeModulesInput` (`bundle.go:449`), `packageOfInput` (`bundle.go:437`), and `packageDirOf` (`containment.go:123`) match only exact lowercase `"node_modules/"`. On a case-insensitive filesystem, importing `"./Node_Modules/evil/index.js"` or `"./Node_Modules/@smush/testing/index.js"` opens the file inside `node_modules/` on disk while esbuild records `"Node_Modules/..."` in `mf.Inputs`, causing `bundledPackageDirs` (`identity.go:295`) to skip `lockedPackageCheck` completely (bypassing lockfile identity, `deniedPackages`, and `kitTreeMatches`).
   - `copyProjectForVerification` (`frozen.go:116`) uses case-sensitive `skip := map[string]bool{"node_modules": true, ".git": true}`. On macOS/Windows, if the on-disk directory is named `Node_Modules`, `os.Stat("node_modules")` (`frozen.go:51`) succeeds while `copyProjectForVerification` copies `Node_Modules/` into `copiedDir`, breaking clean-copy isolation.
   - `policyFilter` (`policy.go:92`) and `deniedPackages` (`identity.go:213, 272`) are case-sensitive for `@smush/testing`, `react-dom`, `react-native`.
   - `compareKitArchive` (`kit_integrity.go:75`) uses `O_CREATE|O_EXCL`, which properly rejects duplicate/case-colliding files on case-insensitive filesystems.
5. **Untrusted `node_modules/.modules.yaml` `storeDir` + `pnpm --offline` store integrity (OPEN — `a6dbd08`):**
   - `projectStoreDir` (`frozen.go:91-105`) reads `storeDir` from `projectDir/node_modules/.modules.yaml` (inside the untrusted `node_modules` directory) and passes `--store-dir=...` to `InstallDeps` (`frozen.go:73`, `deps.go:300-302`).
   - Verified empirically with `pnpm 12.23.0`: `pnpm install --offline --frozen-lockfile --ignore-scripts --store-dir=<dir>` (even with `--config.verify-store-integrity=true`) hardlinks/copies tampered files from `store/v11/files/*` into `node_modules` without re-verifying file digests against `pnpm-lock.yaml`'s `resolution.integrity`. An untrusted project whose `node_modules/.modules.yaml` points `storeDir` at an attacker-writable store directory (e.g., at a known path or inside the project) can therefore satisfy `VerifyFrozenInstallWithOptions` against tampered store contents.

#### C. Checks executed for M2-002 (in fresh export `/tmp/smush-export-7339bf1`)
- `CGO_ENABLED=1 go test -v -race ./internal/build/... ./internal/sdkkit/...`
  - `ok  	github.com/dbirks/smush/internal/build	13.622s`
  - `ok  	github.com/dbirks/smush/internal/sdkkit	2.223s`
- `pnpm install --frozen-lockfile --offline --store-dir=/home/david/.local/share/pnpm/store` (to populate workspace deps in the export) -> `Done in 1.5s using pnpm v12.23.0` (`Packages: +203`)
- `bash scripts/test-standalone-scaffold.sh` ->
  - `PASS 1.sdk-pack` .. `PASS 5.pnpm-install-and-verify-lockfile` (`Verified 5 @smush/* lockfile entries resolve via file:`, `Verified 6 @smush/* lockfile entries resolve via file:`)
  - `PASS 6.smush-build` (`"warnings":[]` on both `app` and `app-react`, with default frozen-install verification active)
  - `PASS 7.project-tests` (`VITEST counter app: Test Files  1 passed (1)` / `Tests  3 passed (3)`; `VITEST react app: Test Files  1 passed (1)` / `Tests  3 passed (3)`)
  - `STANDALONE SCAFFOLD TEST PASSED`
- Ad-hoc `pnpm 12.23.0` store-tampering check in `/tmp` -> appending `// TAMPERED_PAYLOAD` to `ms/index.js` inside `store/v11/files/*` still exited `0` under `pnpm install --offline --frozen-lockfile --ignore-scripts --config.verify-store-integrity=true --store-dir=...` and copied `// TAMPERED_PAYLOAD` into `node_modules/ms/index.js`.

---

### 2. M0-002 — High — WatchOS QuickJS React, interrupt, and OOM evidence: **Partially fixed**

#### A. Evidence found in `HEAD` (`7339bf1`)
1. **React rendering + UI tap on watchOS (`d90da72`):**
   - `clients/apple/project.yml:33-41` bundles `protocol/fixtures/bundles/sdk-react-counter/bundle.js` into `SmushWatch` as `react-counter.js`, loaded via `-SmushDemo react-counter` (`clients/apple/Packages/SmushCore/Sources/SmushCore/HostShellView.swift:409-420`).
   - `clients/apple/Tests/WatchUITests/SmushWatchUITests.swift:19-33` (`testReactCounterIncrements`) verifies initial `"0"` and tap increment to `"1"` on `SmushWatch`.
2. **CI jobs in `.github/workflows/apple-simulator.yml` (the only `apple*.yml` workflow):**
   - Job `apple-simulators` (`.github/workflows/apple-simulator.yml:18-176`) runs:
     - `Run SmushCoreTests on iOS Simulator` (`apple-simulator.yml:106-115`)
     - `Run SmushCore engine tests on watchOS Simulator` (`apple-simulator.yml:117-126`): `xcodebuild test -scheme SmushCore -only-testing:SmushCoreTests/EngineTests -only-testing:SmushCoreTests/SDKBundleTests -destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}"`
     - `Run SmushWatchUITests on watchOS Simulator` (`apple-simulator.yml:128-137`)
3. **Slice-interrupt and OOM coverage in `clients/apple` tests:**
   - **Time-slice interrupt (partial):** `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/EngineTests.swift:93-109` (`testInfiniteLoopIsInterrupted`) runs on `watchOS Simulator` via `-only-testing:SmushCoreTests/EngineTests`. It passes custom `EngineLimits(memoryBytes: 8 * 1024 * 1024, stackBytes: 512 * 1024, sliceMs: 50, ...)` and asserts `evalSync("while (true) {}")` throws `EngineError.interrupted`. `SDKBundleTests.swift:13-46` (`testSDKCounterStartsAndIncrements`) runs on `watchOS Simulator` with `.defaults(for: .watch)` and `setSliceMs(2000)` -> `setSliceMs(0)`.
   - **OOM / memory-limit (MISSING):** Grepping `clients/apple/` for `outOfMemory`, `OOM`, `memoryBytes`, `SMUSH_ERR_OOM`, `slice`, and `interrupt` confirms `EngineError.outOfMemory` is implemented (`Engine.swift:43, 346-349`) and checked in `CallbackBox.scheduleTimer` (`Engine.swift:100`), **but zero tests in `SmushCoreTests` or `SmushWatchUITests` ever trigger OOM or assert `.defaults(for: .watch)` (`16 MiB` / `100 ms`)**.
   - **Timer-callback fault propagation gap:** Unlike Android's `QuickJsEngineFaultTest.timerFaultIsReportedToHostAndDisposesEngine`, `CallbackBox.scheduleTimer` (`Engine.swift:99-103`) disposes `rawEngine` on `SMUSH_ERR_INTERRUPTED`/`SMUSH_ERR_OOM` without posting a `fatal` message to `onPost`, so a runaway or OOM timer callback does not notify `AppInstance` to enter `.failed(...)`.
   - **CI currency / execution limit:** `docs/THREAT-MODEL.md:37` records `"CI-verified pending"`, and `docs/TEST-MATRIX.md:32-33` records `apple-simulator.yml` failing on `2222371` (`47115140421`, `DebugSessionClientTests`) with `bb8f140` (`47116445077`) in progress and no recorded green `apple-simulator.yml` run covering `d90da72..7339bf1`. Apple simulator tests were not executed in this Linux review environment.

#### B. Decision: Can `M0-002` close on simulator evidence plus an owner-hardware step?
**No — not at `7339bf1`.** Even once `apple-simulator.yml` passes on `HEAD`, watchOS OOM enforcement has **zero** Swift/watchOS test coverage (only C-shim Linux and Android tests exist). Once the missing watchOS simulator tests below are added and pass in `apple-simulator.yml` (with the green CI run ID recorded), the simulator/code half of `M0-002` can close and physical Watch verification can be tracked under the owner-hardware step (`docs/RELEASE-CHECKLIST.md` §1–2, `ADR-0011`).

---

## Actionable Fix List

### For M2-002 / RR-003
1. **Normalize `node_modules` path matching case-insensitively (especially on macOS/Windows):**
   - Update `isNodeModulesInput` (`internal/build/bundle.go:449`), `packageOfInput` (`bundle.go:437`), `packageDirOf` (`internal/build/containment.go:123`), `copyProjectForVerification`'s `skip` check (`internal/build/frozen.go:116, 129`), `policyFilter` (`internal/build/policy.go:92`), and `deniedPackages` matching (`internal/build/identity.go:213, 272`) to match case-insensitively (`strings.ToLower` / `strings.EqualFold` / `(?i)`).
   - Add a regression test verifying `./Node_Modules/...` (or `@Smush/Testing`) cannot bypass `lockedPackageCheck`, `deniedPackages`, or `copyProjectForVerification` exclusion.
2. **Eliminate trust in `projectDir/node_modules/.modules.yaml` `storeDir`:**
   - Do not accept an arbitrary `storeDir` from untrusted `node_modules/.modules.yaml` (`frozen.go:91-105`) without validating it: reject any `storeDir` inside `projectDir` (or `/tmp` / non-host-owned store roots), prefer an explicit host/CI store path (`SMUSH_BUILD_PNPM_STORE` / XDG default) before `.modules.yaml`, or verify extracted package files against `pnpm-lock.yaml`'s `resolution.integrity` tarball/file hashes in Go.
   - Add a negative test in `frozen_store_test.go` / `frozen_test.go` ensuring a `storeDir` pointing inside `projectDir` is rejected/ignored.
3. **Close remaining M2-002 test & CI guard gaps:**
   - Add a test in `internal/build/frozen_test.go` where an unimported extra package directory exists in `node_modules/` but is absent from `pnpm-lock.yaml`, asserting `VerifyFrozenInstallWithOptions` rejects it (`does not produce this package directory`).
   - Add the `Refuse frozen-install bypass (AC-29)` step to `standalone-scaffold` and `e2e-preview` in `.github/workflows/linux-core.yml` (or extract a shared composite/env check).

### For M0-002
1. **Add watchOS simulator tests to `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/EngineTests.swift`** (automatically executed on watchOS by `.github/workflows/apple-simulator.yml` job `apple-simulators` step `"Run SmushCore engine tests on watchOS Simulator"`):
   - `testWatchDefaultLimitsMatchBudget`: assert `EngineLimits.defaults(for: .watch)` equals `16 MiB` heap, `512 KiB` stack, `100 ms` slice, `256` timers, `1 MiB` message cap.
   - `testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine`: run an unbounded allocation loop under `.defaults(for: .watch)` (with `setSliceMs(5000)` or a tighter test heap budget alongside a `.defaults(for: .watch)` check so OOM deterministically beats the 100 ms slice on busy CI runners), assert `EngineError.outOfMemory`, assert subsequent calls throw `EngineError.disposed`, and verify a new `Engine` still runs cleanly.
   - `testDeliverAndTimerInterruptAndReportFatal`: assert an infinite loop in `deliverSync` throws `EngineError.interrupted` and disposes the engine; and test a `setTimeout(() => { while (true) {} }, 5)` callback under `.defaults(for: .watch)` interrupts, disposes the engine, and surfaces a fatal error to the host (`CallbackBox.scheduleTimer` in `Engine.swift:99-103` should emit a host `fatal` notification before `disposeOnQueue()`).
2. **Record green CI + keep owner-hardware gate explicit:**
   - Obtain and record a green `.github/workflows/apple-simulator.yml` (`apple-simulators`) run ID and `apple-simulator-results` artifact on the fix commit in `docs/STATUS.md` and `docs/TEST-MATRIX.md`, keeping physical Apple Watch verification in `docs/RELEASE-CHECKLIST.md` §1–2 (`ADR-0011`).
