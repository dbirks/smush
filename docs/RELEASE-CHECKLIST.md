# Smush Release Checklist (Local / Private Only — P-18)

> [!WARNING]
> **Release classification: prototype, not production-ready.** Spec M9 requires physical watch evidence or this
> classification. Physical watchOS, iOS and Android tests and signing remain owner-run and unchecked. Open
> Critical/High trust-boundary findings also block release under SEC-04. Nothing in this file publishes anything:
> no package registry, no container registry, no GitHub Release, no App Store / Play submission and no public
> disclosure happens without separate authorization (P-18). CI and these steps only build, test, sign locally and
> install onto the owner's own devices.

Commands and references were audited against the working tree based on `c891b97` and re-checked in the owner-step
pass recorded in `docs/research/release-checklist-owner-audit.md` (working tree `c748f56`): Makefile targets from
`make help` and the `Makefile`, script paths on disk, CLI subcommands and flags from a locally built
`smush <cmd> --help`, workflow job names, action pins and permissions from the files under
`.github/workflows/`, and ADR references from `docs/DECISIONS.md`. Apple and Android tooling commands
(`xcodebuild`, `xcrun`, `keytool`, `zipalign`, `apksigner`, `adb`, `sdkmanager`) are listed as the supported form and
matched to the repo's pinned versions (`clients/android/app/build.gradle.kts`, `clients/apple/project.yml`, the CI
setup steps); they were not executed on this Linux host. Refresh this file whenever a cited command changes. A second
read-only audit re-checked this file at `3bbd619` and is recorded in `docs/research/release-checklist-audit-2.md`;
every stale item it found is applied in this refresh, with each pointer re-verified against the tree at the head
named in the CI snapshot below. The Apple CI parts were refreshed again after the lane split: `ae345bd` replaced the
single `apple-simulators` job of `apple-simulator.yml` with the `iOS simulator`, `watchOS simulator` and
`Release build and static audit` lanes plus an `Apple conformance report` follower (shared setup moved to
`.github/actions/apple-setup/action.yml`), and `5d83afb` added the `apple-core-macos.yml` fast lane; every Apple
`file:line` pointer below was re-resolved against both files and the composite action.

The refresh before this one (observed 2026-12-05T00:5x–01:1xZ, local `HEAD` `555ebc2` / `origin/main` `960b1fc`; the
branch moved under the writer twice while it was written, so re-read `gh run list` before quoting anything below) re-resolved every
gate against `scripts/verify.sh` and the files under `.github/workflows/` as they are today, and re-ran the
`file:line` pointers, which had drifted ~8 lines in `apple-simulator.yml`. Three gates are now listed where they
actually run: **`actionlint`** (`c8dc196`, today: sha256-pinned actionlint v1.7.12 via `scripts/actionlint.sh`, both a
`make verify` step and a Linux core step; ADR-0034), the **console page tour** inside `make e2e-preview` (`0788468`,
today: 10 pages, 84 checks, the same run that must report no Node child), and **`license-selftest`** — not new today
(`d14bf0e`, before this cycle's range: `node --test scripts/test-license-audit.mjs`, giving the audit's own tests a
runner) but absent from this file's step list until now. Nothing listed below was removed; `js-deps` is re-described (it now always installs frozen, RR13-006),
and every run ID in this file was read today, not remembered. The current set comes from
`gh run list --branch main --limit 20 --json databaseId,headSha,name,conclusion` (at this read it covers
`960b1fc`, `1fd9eca`, `f4fb3c9`, `b30f6b7` and `492760b` only), with `gh run view <id> --json jobs` for job rows and
`gh run view <id> --log` for quoted step lines. IDs outside that window — the older Linux/Android/Apple rows
(`47403968008`, `47402497138`, `47394782013`, `47406583311`, `47394781950`, `47388840755`, `47136995654`,
`47339597610`, `47342286359`, `47357428389`), the five OCI greens (`47438477450` and before it, from
`gh run list --workflow=oci-integration.yml --branch main --limit 5` because the `main` window contains no OCI run at
all), and §8's engine-build dispatches (`47412474178`, `47419801487`, `47422370594`, `47427268762`, `47430179380`,
`47417624230`, `47437193475`) — were each re-checked with `gh run view <id>` in this pass and all still resolve to the
workflow and conclusion stated next to them. Three ADRs recorded
today are referenced below: **ADR-0034** (the sha256-pinned actionlint gate), **ADR-0035** (wazero held at v1.11.0 until
a release carries upstream `236c2458`) and **ADR-0036** (`propertyNames`/`not` in the TS protocol validator subset — the
change whose regenerated fixtures the red `sdk-fixture` step is about).

The previous refresh (observed 2026-12-05T05:40–05:55Z, local `HEAD` `b81c195`, `origin/main` `b2b5114`; the four newest
local commits `38de1d7` (ADR-0037), `7638049`, `c942465` and `b81c195` had **no workflow run** at read time) covers
`31d2d9b..HEAD` — the range that file had not yet absorbed. What moved: every recorded CI run ID (newest green Linux core
`47484975627`, Android `47484975635`, Apple Simulator CI `47483920594`, Apple core macOS `47484975548`, Security
`47484975546` — all at `b2b5114`, whose Simulator run `47484975559` was still `in_progress` at read time); the
`apple-simulator.yml` pointers (the two `Dump live TLS server log on failure` steps added by `8887a4c` pushed the
lane bodies ~24–49 lines: ad-hoc signing is now `:261`, `:303`, `:390`, `:885`, the watch skip list `:751-758`, the
Release-build gate `:1051`, the follower job `:1102-1163`); the `android.yml` install step replaced by
`scripts/install-android-sdk.sh` (`c942465`, pushing that file's step pointers +4); §3 step 1's local
`cmdline-tools/latest` recording pointer; the G-02 storage-schema downgrade approval an owner can now grant
(`2fb98c2`, `abb0792`, `5f1c011`, `f6c87df`; §2 step 4); the Android launcher icon, which now exists (`50b8e10`); and
the two pin-currency audits of 2026-12-05 (`docs/research/android-toolchain-2026-12-05.md`, `b2b5114`;
`docs/research/actions-pins-2026-12-05.md`, `f196cb4`). Every `android.yml` line below (§3 step 1, the CI table, the
M9 section) is quoted from that file **as of `c942465`** — still local at this read — so line numbers after the
install step are 4 higher there than at `origin/main`. The §1–§7 owner/hardware steps are unchanged in state: no
hardware or signing step is done or closable from CI.

This refresh (observed 2026-12-05T09:20–11:00Z; local `HEAD` **`29df88f`**, two commits **ahead of** `origin/main`
= `90c6639` — the shared branch moved under the writer (`327b01c` → `ebce7c6` → `231ba25` → `90c6639`, then the
local `292aa96`/`29df88f`), so re-read `git rev-parse HEAD`, `git ls-remote origin main` and `gh run list` before quoting
anything here) covers `12f1a09..29df88f`, **32 commits**. What moved here:

* **`make verify` gained one step**: `android-sdk-cache-test` (`79adb53`, RR38-002 — `bash scripts/test-install-android-sdk.sh`,
  `scripts/verify.sh:141`), so the run list is **22 unconditional steps + the conditional `smoke`** (23 `==> ` lines in a
  default run, 22 with `SKIP_SMOKE=1`) and `third-party`/`license-selftest` shifted to `scripts/verify.sh:142`/`:143`.
  Only one workflow file changed in the range: `android.yml` at `231ba25` split its post-test upload into
  `Upload instrumentation reports` (`android.yml:145-153`, `if-no-files-found: warn`) and a new
  `Upload emulator screenshots` (`:154-160`, artifact `android-screenshots`, `if-no-files-found: **error**`), so a lane
  that promises a screenshot and produces none now fails instead of uploading nothing. **Job names and every `file:line`
  pointer in the CI tables below are otherwise unchanged** (that edit lands after them, at `:138`+), and the other four
  workflows are byte-identical to the last refresh — only the run IDs and the `verify.sh` pointers moved.
* **Newest concluded green per lane** (`gh run list -L 40 --json headSha,workflowName,conclusion,databaseId`): Linux core
  `47505797547` (`ebce7c6`, 10/10 jobs, verify log prints `==> android-sdk-cache-test` / `android-sdk-cache-test: ok` and
  ends `verify: all steps passed`), Apple Simulator CI `47502862731` (`0550959`, 4/4), Apple core macOS `47502862717`
  (`0550959`, `Executed 273 tests, with 2 tests skipped and 0 failures`), Security `47508585723` (`90c6639`, 4/4), Android
  `47505797480` (`ebce7c6`, `build` + `emulator`). The **newest concluded Android run is red**: `47508585813` (`90c6639`),
  `build` success / `emulator` failure, JUnit `52 tests / 1 failure / 3 skipped` — the one failure is the *new*
  `com.smush.app.ImageAssetMainThreadInstrumentedTest` from `231ba25` (`assetReadsNeverRunOnTheMainThread`: “placeholder
  never displayed while the read was blocked”), not the ack test, which is `tests=4 failures=0` in that same run. Linux core
  `47508585760` (`90c6639`) had not concluded and `47507685046` (`231ba25`) was `cancelled`; no Apple run exists for any of
  these heads (path filters); and the two unpushed local heads `292aa96` (release-watch research) and `29df88f`
  (rereview-39) have **no run of any kind**. OCI integration is path-filtered and still has no run in the newest 40: newest green remains
  `47438477450` (`0442e08`), so it is still always an explicit dispatch for the release SHA.
* **The Android emulator lane, stated exactly**: `47504921212` (`327b01c`) was **red** — `build` success, `emulator`
  failure — and its `android-instrumentation-reports` JUnit (`TEST-test(AVD) - 15.xml`: 48 tests / 4 failures / 3 skipped)
  attributes all four failures to `com.smush.app.AckConflictBackoffInstrumentedTest`, every one of them
  `android.security.keystore.StrongBoxUnavailableException: Failed to generated key pair` →
  `HARDWARE_TYPE_UNAVAILABLE` (no StrongBox security level on that API-35 system image), so
  `requests answered: []` — the new diagnostics from `327b01c` are what named it, and `ebce7c6` fixed the **production**
  half: `DeviceKey.kt` caught only `GeneralSecurityException`, but `StrongBoxUnavailableException` is a
  `ProviderException`/`RuntimeException`, so the TEE fallback never ran and *pairing/sync on any non-StrongBox device*
  threw. `47505797480` (`ebce7c6`) is **green** — `build` + `emulator`, `BUILD SUCCESSFUL in 1m 59s`, and the same JUnit
  now reports `com.smush.app.AckConflictBackoffInstrumentedTest` **4/4** inside app `48 tests / 0 failures / 3 skipped`
  (still `tests=4 failures=0` in the two newer red runs, whose single failure is the `231ba25` image test). The four
  earlier reds (`47492808397`/`9bf55d0`, `47493780283`/`e72db62`, `47494633158`/`846a9cb`,
  `47502488735`/`9a41d4f`) were the same class failing as `expected:<1> but was:<0>` (the ack request never left the
  instrumentation process); `327b01c` repaired the harness. The prior green `47490939442` (`0cee251`) **predates**
  `d66873e`, so this lane had never executed that test before this window.
* **Gates added or rewritten by recent work**, all software gates recorded in detail below: **ADR-0037**'s one db value
  contract with the shared vector fixture (`af618ab` registry + TS hosts, `cbc8f07` Android, `cc9e1c1` Apple,
  `e973712`/`9bf55d0`/`fa9c8ad` rule-2 parity — `protocol/fixtures/db-value-vectors.json` now **109** vectors, copies
  byte-identical and guarded by `TestSharedDbValueVectorsCopiesAreIdentical` in
  `internal/appconfig/db_value_vectors_test.go`); the **OpenAPI body pins** `TestOpenAPIRequestSchemasMatchGoTypes` /
  `TestOpenAPIResponseSchemasMatchGoTypes` (`0523c27`, `9a41d4f`, `79adb53`); **AC-11** conflict **fail-closed + journalled
  backoff** on both native hosts (`32d3f92` Apple fail-closed, `d66873e`/`327b01c` Android device test, `f24f37f` Apple
  journal, `ebce7c6` Keystore fallback); the **rereview-38** fixes (`5c4d650` filed RR38-001..007, 0 Critical/High/Medium;
  `1f153fc` RR38-001/003, `79adb53` RR38-002/004/005, `ce8eb38` RR38-007); and the **mediums re-review**
  (`e0e7a28`, `docs/reviews/mediums-rereview-2026-12-05.md`), which independently CLOSED NATIVE-006/007/008/009/012,
  M0-003, M9-001 and RR19-002 and re-graded NATIVE-014/015 to Low — whose open residuals `231ba25` then closed (Android
  `Image` loads its asset off the main thread through a new `ReleaseCache.verifiedAsset`, and a missing expected emulator
  screenshot now fails the emulator job instead of uploading an empty artifact). Its new
  `ImageAssetMainThreadInstrumentedTest` is then **red on the emulator** in both `47507685059` (`231ba25`, “the component
  with TestTag = `smush-image-loading` is not displayed”) and `47508585813` (`90c6639`, which added a 5 s wait and still
  reports “placeholder never displayed while the read was blocked”) — so that half of NATIVE-014 is landed, executed and
  **failing**, with an open device-lane verdict to fix. `292aa96` adds `docs/research/release-watch-2026-12-05b.md`: every
  pin is current **except** pnpm `12.26.0` → `12.27.0` (carries `GHSA-7c32-79xj-j3jp`) and `golang.org/x/crypto`
  `v0.59.0` → `v0.60.0`, with `govulncheck`, `pnpm audit` and OSV clean at the current pins.
* **A newer independent verdict exists and it does not flatter the new work**: `docs/reviews/rereview-39.md` (`29df88f`,
  reviewed `5c4d650..ebce7c6`) reports **0 Critical / 0 High / 3 Medium / 4 Low / 3 Info**, and its three Mediums land on
  the ADR-0037 contract this refresh just celebrated — `RR39-001` (the Android vector suite exercises a JVM mirror of the
  SQL, not `AppCollectionsSqlite`, so the shipped Android path is unpinned by those vectors), `RR39-002` (a `prefix` on a
  `json` field is unmatched on Apple but not on Android) and `RR39-003` (json ordering compares numerically in the TS
  hosts and as text in SQLite). So ADR-0037 is landed, CI-green and **under open re-review**, and `SEC-04` cannot be
  ticked from this file.
* **New local evidence recorded in `docs/STATUS.md`** at `9e768a4` (`c214089`, `065b19d`): a **fresh-clone
  `make verify`** returning **EXIT 0** over all 23 steps, and the **Node-less `smush serve` e2e-preview 84/84 with no Node
  child process**, plus a manual Playwright CLI pass on that same build (watch counter 0→2, iPhone Hello, Android dictated
  capture, 0 child processes). Both are orchestrator-local observations, kept out of the tree at
  `~/.cache/pi-orch/smush/evidence-*`: browser/simulator-shaped, **never** hardware, and no CI run ID.

The §1–§7 owner steps, Apple signing, the `P-02` redistribution sign-off and the `AC-12` opt-in live provider run are
**unchanged in state and still unchecked**: nothing in this range is a hardware, signing or live-provider observation.

## Release gates

- [x] **Recorded Linux core verification (historical)** — newest completed green `linux-core.yml` run at this
  refresh: `47505797547` (`ebce7c6`) with all **10** jobs green (`verify (linux/amd64)`,
  `standalone scaffold (AC-25)`, `e2e preview (AC-01)`, `console assets`, `binary linux/amd64`,
  `binary linux/arm64`, `binary darwin/amd64`, `binary darwin/arm64`, `binary windows/amd64`,
  `agent workflow (AC-18)`); also green in this window: `47504921227` (`327b01c`), `47502862785` (`0550959`),
  `47500705496` (`f24f37f`), `47498324719` (`cc1a754`) and `47495503181` (`9e768a4`). At read
  time the newest head's Linux core run `47507685046` (`231ba25`) had **not concluded**. That `verify` job's log is the
  CI evidence for the newest local gate: it prints `==> android-sdk-cache-test` /
  `android-sdk-cache-test: ok` (the RR38-002 step, `79adb53`) and ends `verify: all steps passed` over **23** steps, and
  the `e2e preview (AC-01)` job of the same run prints `e2e-preview.mjs: 84/84 checks passed` plus
  `PASS server (pid 8027) has no Node child process (children: none)` — both lines re-read from `47505797547`'s own log
  at this refresh. Three core reds inside the window, all explained and all repaired: `47492808528` (`9bf55d0`,
  `third-party`: the `d66873e` androidTest `okhttp` line made `docs/THIRD-PARTY.md` stale, dropped as a duplicate by
  `e72db62`), `47493780284` (`e72db62`, the new `android-sdk-cache-test` itself — hosted runners export
  `ANDROID_SDK_ROOT`, which the installer falls back to, so the "relative `ANDROID_HOME` refused" case had passed a real
  SDK; `846a9cb` unsets it and uses a genuinely relative path) and `47490211214` (`cbc8f07`, the
  `TestSealAndOpenEnvelopePinsIdentity` flake, fixed by `0cee251`). A green run of the current job set is therefore
  **not** outstanding; it has been delivered repeatedly. None of this is a green run on the release commit: `docs/STATUS.md`
  must record one for the release SHA, and the newest head (`231ba25`) was not core-green **at read time**.
  Independently of CI, `docs/STATUS.md` records an orchestrator **fresh-clone `make verify` → EXIT 0** over all 23 steps at
  `9e768a4` (log at `~/.cache/pi-orch/smush/evidence-freshclone-9e768a4-verify.log`, not committed) — local evidence, not CI
  evidence, and not a release-SHA claim.
- [x] **Recorded Android build + emulator tests (historical, emulator only)** — newest completed green
  `android.yml` run at this refresh: `47505797480` (`ebce7c6`), `build` + `emulator` both `success`, artifact
  `android-instrumentation-reports`. The run before it, `47504921212` (`327b01c`), was **red**: `build` success,
  `emulator` failure, and its JUnit (`TEST-test(AVD) - 15.xml`, app suite 48 tests / **4 failures** / 3 skipped) puts all
  four in `com.smush.app.AckConflictBackoffInstrumentedTest` — `StrongBoxUnavailableException: Failed to generated key
  pair` / `HARDWARE_TYPE_UNAVAILABLE`, `requests answered: []`. `ebce7c6` fixed the production half (`DeviceKey.kt`
  caught only `GeneralSecurityException`; `StrongBoxUnavailableException` is a `RuntimeException`, so the TEE fallback was
  unreachable on every non-StrongBox device) and `47505797480`'s JUnit then reports that class **4/4** inside
  `48 tests / 0 failures / 3 skipped`. The four earlier reds (`47492808397`/`9bf55d0`, `47493780283`/`e72db62`,
  `47494633158`/`846a9cb`, `47502488735`/`9a41d4f`) were the same class with `expected:<1> but was:<0>` — the ack request
  never left the instrumentation process — repaired by the test-side fix `327b01c`. Since that green the lane has gone red
  twice more on a **different** new test: `47507685059` (`231ba25`) and `47508585813` (`90c6639`), each
  `52 tests / 1 failure / 3 skipped` with the only failure in
  `com.smush.app.ImageAssetMainThreadInstrumentedTest.assetReadsNeverRunOnTheMainThread` (NATIVE-014's off-main-thread
  asset load; `90c6639` added a 5 s wait for the loading `TestTag` and it still reports “placeholder never displayed while
  the read was blocked”) — so `231ba25`'s NATIVE-014 half is landed-but-device-red and owed a fix. The previous newest green, `47490939442`
  (`0cee251`), and `47490210983` (`cbc8f07`) both **predate** `d66873e`, so neither executed that test. So: the AC-11(a)
  instrumented conflict/backoff gate now has one green device-lane verdict at `ebce7c6`, and `AC-11`'s
  power-loss half stays an owner step (§6/§7). Emulator evidence only — never hardware.
- [x] **Recorded hosted Apple simulator tests (historical, simulator only)** — `apple-simulator.yml` runs as three
  parallel lanes plus a follower job (see [CI gates](#ci-gates-three-required-workflows)). Newest completed green
  run at this refresh: `47502862731` (`0550959`), all **four** jobs `success`
  (`iOS simulator`, `watchOS simulator`, `Release build and static audit`, `Apple conformance report`); before it `47495503149` (`9e768a4`),
  `47490211018` (`cbc8f07`) and `47485883783` (`eb8b8ae`). The red pair `47502488663` (`9a41d4f`) and `47500705333`
  (`f24f37f`) was one Swift **test-compile** break — `AckConflictBackoffJournalTests` called `plantJournal` without its
  root argument (`error: missing argument for parameter #1 in call`), fixed by `0550959`, whose run is the green above.
  The streak before that was test-side too: `47492808415`/`47493780265`/`47494633177` failed
  `SmushCoreTests.AckDetailBoundsTests` (`AckConflictUnsupportedServerError`) until `9e768a4` made the fake server model
  ADR-0032, and `47491859188` failed to compile the `cc9e1c1` DbValue tests until `a205d4c`. `47490939495` (`0cee251`) was
  `cancelled`. **No Apple run exists at `327b01c`, `ebce7c6` or `231ba25`** — `android.yml` and
  `apple-simulator.yml` are path-filtered and those heads touch only Android. Artifacts: `apple-simulator-results-ios`,
  `apple-simulator-results-watch`, `conformance-apple-ios`, `conformance-apple-watch` and the follower's
  `conformance-apple`. The workflow runs the whole `SmushCoreTests` suite on iOS, and on watchOS runs it minus
  **eight** classes (`DebugSessionClientTests`, `OutboxTests`, `OutboxReplayContractTests`,
  `SecurityHardeningTests`, `SyncAndMockServerTests`, `DPoPRecoveryTests`, `OutboxLostResponseTests`,
  `RealServerReplayTests`; `.github/workflows/apple-simulator.yml:751-758`). The first seven cannot intercept
  `URLSession` on watchOS; the eighth, `RealServerReplayTests`, is skipped because the watch package-test step
  supplies only the TLS descriptor in its `env` and no real-server descriptor
  (`apple-simulator.yml:741-742`), not because of `URLProtocol`. All eight run on iOS, and on the macOS host of
  the fast lane below (URLProtocol works there). The last green of the pre-split single job was `47388840755`
  (`32182f6`). Simulator evidence only.
- [x] **Recorded Apple core macOS fast signal (historical; NOT simulator, device or release-gate evidence)** —
  `.github/workflows/apple-core-macos.yml` (`Apple core (macOS swift test)`) runs the whole `SmushCoreTests` suite
  with `swift test` on the macOS host: no simulator boot, no signing, no host apps, no UI tests, no process-kill
  orchestration. It is triggered by `pull_request` and by pushes to **all** branches, passes
  `xcodegen: false` to `.github/actions/apple-setup` (SwiftPM builds the package directly), uploads
  `apple-core-macos-results` (test log + xunit XML, 7-day retention; job `SmushCore swift test (macOS host)`,
  `macos-26`, `timeout-minutes: 25`, `apple-core-macos.yml:55-57`) and since `05c4c45` dumps the live TLS server log
  on failure (`apple-core-macos.yml:218`). Newest green run `47502862717` (`0550959`); also green in this window at
  `47495503163`/`9e768a4`, `47490939460`/`0cee251` and `47490210988`/`cbc8f07`; red at `9a41d4f` (`47502488670`) and
  `f24f37f` (`47500705263`) on the same `AckConflictBackoffJournalTests` compile break (`0550959` fixed it) and at
  `846a9cb`/`e72db62`/`9bf55d0`/`32d3f92` on the AC-11(b) test failures `9e768a4` repaired. The **233**-test line the
  previous refresh quoted has grown with the ADR-0037 and AC-11 suites: the lane now reads
  `Executed 273 tests, with 2 tests skipped and 0 failures (0 unexpected)`
  (`gh run view 47502862717 --log | grep Executed`). This is a cheap pre-merge signal and **never substitutes**
  the simulator lanes' evidence for a release.
- [x] **Recorded AC-11 ack-conflict fail-closed + journalled backoff on both native hosts (CI lanes; NOT the
  power-loss half)** — ADR-0032's rule is that an ack `409 CONFLICT` whose `error.details.currentStatus` is missing or
  unrecognised **fails closed**: the ack is retained, the sequence is neither installed nor closed, and the retry waits
  behind a journalled ladder (1 s doubling to 1 h). Apple: `32d3f92` (fail-closed) + `f24f37f` (the ladder is now
  journalled per app in `ack-backoff.json` beside the pending-ack store, with the `ReleaseCache` size cap + quarantine, so
  a relaunch keeps waiting like Android's `AckProgress` journal); tests `AckDetailBoundsTests`,
  `SyncServicePendingAckReadErrorTests` and `AckConflictBackoffJournalTests`, green in Apple Simulator CI `47502862731`
  (`0550959`; `Test Suite 'AckConflictBackoffJournalTests' passed` and `Test Suite 'DbValueVectorsTests' passed` in its
  lane logs, suite total `Executed 273 tests … 0 failures` in `47502862717`). Android: the production side already journalled via `AckProgress`;
  `d66873e` added `AckConflictBackoffInstrumentedTest` (four cases driving `HostRepository.sync`/`AckProgress`/`ApiClient`
  against an in-process TLS `MockWebServer`), `327b01c` fixed its harness (numeric loopback URL, worker-thread sync, full
  diagnostics) and `ebce7c6` fixed a **production** bug it surfaced (the StrongBox→TEE Keystore fallback). It is green on
  the emulator in `47505797480` (`ebce7c6`, `com.smush.app.AckConflictBackoffInstrumentedTest` tests=4 failures=0) —
  **one** executed device-lane run after five reds, and emulator-only. What this gate does **not** cover: the NATIVE-013
  power-loss half (§6/§7, owner hardware) and ADR-0032's accepted older-server residual (a server that sends no
  `currentStatus` needs a re-deploy to unblock the sequence).
- [ ] **Current revision and full CI gates on the release commit** — rerun Linux core, Android and Apple on the
  exact release SHA and record the run IDs in `docs/STATUS.md`; obtain green Security and OCI integration runs for
  the same SHA (see [CI snapshot](#ci-snapshot-observed-for-this-refresh): OCI integration has **no** run in the
  newest-40 `main` window at all, so it is always an explicit dispatch). Note `android.yml` and
  `apple-simulator.yml` are path-filtered, so dispatch them explicitly on the
  release SHA (`gh api -X POST repos/dbirks/smush/actions/workflows/android.yml/dispatches -f ref=<release-sha>`).
  See [CI gates](#ci-gates-three-required-workflows).
- [ ] **Server completion and acceptance** — pairing, devices, backend WASM, jobs, permissions, snapshots and
  releases are wired (`internal/api/wire.go`, `24e0392`, `2f9dcb8`) and integration-tested; what remains for
  release is the open `docs/THREAT-MODEL.md` findings and the `open:` gaps recorded per row in `docs/STATUS.md`.
- [ ] **Threat model: zero open Critical/High findings and independent re-review** — see the
  `docs/THREAT-MODEL.md` findings register (SEC-04: open Highs block release; a fix commit alone is not re-review
  evidence). Two independent verdicts landed in this range and both have to be read as part of this gate, not as a tick:
  **`docs/reviews/rereview-38.md` (rereview-38)** (`5c4d650`, over `5f1c011..ba7fb4c`) — **0 Critical / 0 High / 0 Medium**,
  RR36/RR37 fixes verified closed, findings **RR38-001..007** (2 Low, 5 Info) with RR38-001/003 fixed by `1f153fc`,
  RR38-002/004/005 by `79adb53` and RR38-007 documented/closed by `ce8eb38`; and **`docs/reviews/mediums-rereview-2026-12-05.md` (mediums re-review)** (`e0e7a28`, at `9bf55d0`), which independently **CLOSED**
  NATIVE-006/007/008/009/012, M0-003, M9-001 and RR19-002 and re-graded NATIVE-014/015 Medium → Low after partial
  closure. **Newest of the three**: `docs/reviews/rereview-39.md` (`29df88f`, over `5c4d650..ebce7c6`) — 0 Critical/High,
  **3 Medium** (`RR39-001..003`, all on the ADR-0037 db value contract) + 4 Low + 3 Info, none dispositioned yet.
  `docs/STATUS.md`'s `AC-20` row accordingly reads "no unresolved Critical/High"; it stays **unchecked here**
  because the gate is a release-commit observation, the RR38 fixes are still fixing-worker self-verdicts with no
  independent re-review of their own, and the RR38-002 cache gate only became CI-enforced in the newest head's
  `android-sdk-cache-test` step.
- [x] **License and notice files present** — `LICENSE`, `NOTICE`, `docs/THIRD-PARTY.md` (`5958979`); freshness is
  enforced by the `third-party` step of `scripts/verify.sh:142`, by the audit's own `license-selftest` step
  (`scripts/verify.sh:143`, `node --test scripts/test-license-audit.mjs`, wired in `d14bf0e` — before that the audit's
  tests had no runner and went stale unnoticed) and by the `license audit + SBOM` job. This range re-proved the gate bites:
  `d66873e`'s explicit androidTest `okhttp` line made `docs/THIRD-PARTY.md` stale and turned Security `47492808373` and
  Linux core `47492808528` red until `e72db62` dropped the duplicate (okhttp arrives transitively).
  `M0-004` (the
  Unicode Terms-of-Use notice for the fetched QuickJS-NG source) is **fixed and re-reviewed** — register row
  `M0-004` of `docs/THREAT-MODEL.md` (`7428929`, `f8b77fc`, `e4bec6d`; re-reviewed in `docs/reviews/rereview-8.md`
  and `rereview-10.md`), with the verbatim Unicode-3.0 notice at `NOTICE:703-752` (+ `scripts/notices/unicode-3.0.txt`)
  and a row in `docs/THIRD-PARTY.md:374`. What remains open on that register row is the `P-02` owner
  **redistribution sign-off**, an owner governance record rather than a missing notice.
- [ ] **License audit, `govulncheck`, and `pnpm audit` pass in the Security workflow** — run the commands in
  [Automated pre-release gates](#automated-pre-release-gates-local-linux-tooling),
  obtain a green Security run for the release commit and record its run ID. Newest green at this refresh:
  `47508585723` (`90c6639`), all four jobs (`secret scan (full history)`, `Go vulnerability scan`, `pnpm advisory audit`,
  `license audit + SBOM`) `success`; also green at `47507685041`/`231ba25`, `47505797540`/`ebce7c6`,
  `47504921230`/`327b01c`, `47502862733`/`0550959`, `47502488710`/`9a41d4f` and `47500705358`/`f24f37f`. One red inside the
  window — `47492808373` (`9bf55d0`),
  `license audit + SBOM` on the stale `docs/THIRD-PARTY.md` described above, green again from `e72db62` on.
- [ ] **`gitleaks` clean on full history** — `make secret-scan` locally (`scripts/secret-scan.sh`: gitleaks over
  `origin/main..HEAD` plus the working tree), `SCAN_TREE=head make secret-scan` for the
  committed tree, plus the `secret scan (full history)` job, which runs the sha256-pinned
  `v8.30.1` binary over the whole history with `.gitleaks.toml` (`security.yml:31-54`). `M9-001`/`M9-002` are fixed (`3bd92ec`, `379f573`)
  per `docs/THREAT-MODEL.md`; the *pending re-review* caveat on `M9-001` is now **CLOSED** — `docs/reviews/mediums-rereview-2026-12-05.md` (mediums re-review) (`e0e7a28`) probed the allowlist with planted secrets and the
  register row reads CLOSED at `9bf55d0`. The gate itself still needs the release commit's own scan and run ID.
- [x] **One db value contract on every host (ADR-0037), pinned by a shared vector file** — `docs/DECISIONS.md:1043`
  (ADR-0037) states the datetime grammar, typed verdicts, bounds (depth 32, every `where` value), null/primary-key/limit
  rules and the rule-2 "wrong-typed never matches" table. Read this together with `RR39-001..003` of
  `docs/reviews/rereview-39.md` (`29df88f`, 3 Medium, open): the vectors are real and shared, but on Android they run against a
  JVM mirror of the SQL rather than `AppCollectionsSqlite`, `prefix` over a `json` field is unmatched on Apple and not on
  Android, and json ordering is numeric in the TS hosts versus textual in SQLite. `protocol/fixtures/db-value-vectors.json` now carries **109**
  vectors (`af618ab` registry + preview + `@smush/testing`, `cbc8f07` Android, `cc9e1c1` Apple, `e973712`/`9bf55d0`/`fa9c8ad`
  rule-2 parity). The Android and Apple copies (`clients/android/core/src/test/resources/`,
  `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/`) must stay **byte-identical** to the protocol copy —
  that is asserted by `TestSharedDbValueVectorsCopiesAreIdentical` in `internal/appconfig/db_value_vectors_test.go`, so a
  per-host edit cannot silently fork the contract. The four executors of the same file are `packages/preview/test/
  db-value-vectors.test.ts`, `packages/testing/test/db-value-vectors.test.ts`, the Android core's `DbValueVectorsTest` and
  the Apple `DbValueVectorsTests`. Lane verdicts re-read at this refresh: Apple ran `DbValueVectorsTests`
  + `DbValueContractTests` green in `47495503163`/`47495503149` (`9e768a4`) and again in `47502862717`/`47502862731`
  (`0550959`, 273 tests / 0 failures); Android unit `DbValueVectorsTest` is inside green `build` jobs and, at `ebce7c6`,
  inside the green emulator run `47505797480`; the TS hosts run every vector inside `make verify` (`e2e-preview 84/84` in
  `47504921227`). Simulator/unit evidence only — the hardware half of ADR-0037 stays §1–§3/§6/§7 owner steps.
- [x] **OpenAPI request and response bodies pinned to the Go types** — `internal/api/openapi_request_bodies_test.go`
  (`TestOpenAPIRequestSchemasMatchGoTypes`, `TestOpenAPIDeploymentCreateContract`, `TestOpenAPIEnrollmentCreateContract`;
  `0523c27` + `79adb53`) and `internal/api/openapi_response_bodies_test.go` (`TestOpenAPIResponseSchemasMatchGoTypes`,
  `TestOpenAPISchemaRefsResolve`; `9a41d4f`, 30 response schemas pinned field-for-field, required ⇔ non-`omitempty`, with
  negative probes). Both run in the `verify (linux/amd64)` job's `test-go` step (green in `47504921227`), so an
  `api/openapi.json`/handler drift fails the required gate rather than shipping. This closes the RR38-005 finding shape.
- [ ] **`AC-12` opt-in live provider run (owner-only, owner's protected key)** — the mock-adapter half is CI-covered
  (`docs/STATUS.md` `AC-12` row), but the real STT/LLM leg is **never** run by CI: the owner follows
  `docs/PROVIDERS-LIVE-TEST.md` (`SMUSH_LIVE_PROVIDER=1` with `SMUSH_LIVE_STT_URL` / `SMUSH_LIVE_LLM_URL` /
  `SMUSH_LIVE_LLM_MODEL` / `SMUSH_LIVE_API_KEY`, §4 step 4 above) with their own key and records the model, the alias and
  the transcript/capture result here. No CI run ID substitutes for this; nobody observed it, so it stays unchecked.
- [ ] **SBOM and binary checksums archived** — from the release-commit runs collect artifact `sbom`
  (`dist/sbom.json`, `dist/license-audit.json`) from the `license audit + SBOM` job and artifact
  `smush-<goos>-<goarch>` (which contains `out/SHA256SUMS.txt`) from each `binary <os>/<arch>` job; record run IDs.
  Archive only — do not publish.
- [ ] **`P-02` redistribution sign-off (owner governance record)** — `P-02` is spec line 27 (“Apache-2.0 open source.
  Retain third-party notices and license compatibility”). The notices themselves are in place (see **License and notice
  files present** above: `NOTICE` incl. the verbatim Unicode-3.0 text, `docs/THIRD-PARTY.md:374`, and the `M0-004`
  re-reviews in `rereview-8`/`rereview-10`), but the `docs/THREAT-MODEL.md` `M0-004` row ends “**Owner redistribution
  sign-off (P-02) remains an owner governance record, not a code gap**” — i.e. the owner's own decision that this
  distribution is approved is still unrecorded. Only the owner can supply it; no CI job, review file or notice text stands
  in for it, so this box stays empty until they do.
- [ ] **QR pairing (`AC-22`) on a TLS server with a physical iPhone** — owner follows step 3 of
  [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) and records the
  pin-match and pairing result; watch pairing stays phrase-only.
- [ ] **Apple signed archives and physical watchOS/iOS verification** — owner follows
  [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) and
  [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) (plus §4 for
  capture and §5 for debug sessions) and records commit SHA, device model/OS and the evidence fields listed there.
- [ ] **Android signed APK and physical Android verification** — owner follows
  [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) (plus §4/§5) and records commit SHA,
  device model/OS and the evidence fields listed there. Note `ebce7c6` is a **production** Android fix discovered only on
  the emulator (Keystore StrongBox fallback), so the physical-device run should confirm pairing/sync on a device whose
  keystore has no StrongBox — which emulator CI cannot prove.

## CI gates (three required workflows)

Three workflows are required for a release commit (AC-19, T-01, P-08). All three are read-only, all actions are
pinned to full commit SHAs with the human-readable tag in a trailing comment, and every workflow declares
`permissions: contents: read` (no `contents: write`, no id-token, no secrets material to any job). **CI never
signs with an identity and never publishes**: Apple jobs build and test unsigned
(`CODE_SIGNING_ALLOWED=NO`) on simulators only (the watchOS `SmushCore` package-test step cannot even be ad-hoc
signed — SwiftPM resource bundles — `apple-simulator.yml:761`), with one exception — the four host-app simulator
**test** steps (`apple-simulator.yml:261`, `:303`, `:390`, `:885`) are ad-hoc signed
(`CODE_SIGN_IDENTITY=-`, `DEVELOPMENT_TEAM=""`: no certificate, no team, no secret, and the result
cannot run on a device) so the test host gets keychain access (ADR-0011 as amended by ADR-0025), and no workflow
pushes packages, container images or release assets — the only uploads are
`actions/upload-artifact` of test results and screenshots, SBOM/audit JSON and cross-compiled binaries for
local installation. That pin sentence was itself audited on 2026-12-05 (`f196cb4`,
`docs/research/actions-pins-2026-12-05.md`): all **80** external `uses:` lines (84 `uses:` matches less the 4
in-repo `./.github/actions/apple-setup` composites — the count grew by one because `231ba25` added a fourth
`actions/upload-artifact` line with the *same* pinned SHA) equal their upstream latest release
commits (9 distinct actions; annotated-tag pins peeled to commits before comparing), `actions/checkout` runs with
`persist-credentials: false` at **20/20** occurrences, top-level permissions are `contents: read` only, and there is
no `secrets:` reference or `pull_request_target` trigger anywhere — re-run that audit's method when a pin is next
touched.

| Workflow | Jobs to be green | Evidence artifact |
|---|---|---|
| `.github/workflows/linux-core.yml` (`Linux core`) | `verify (linux/amd64)`, `standalone scaffold (AC-25)`, `e2e preview (AC-01)`, `console assets`, `binary linux/amd64`, `binary linux/arm64`, `binary darwin/amd64`, `binary darwin/arm64`, `binary windows/amd64`, `agent workflow (AC-18)`. Steps that produce gate verdicts: `Lint GitHub Actions workflows` = `bash scripts/actionlint.sh` (`linux-core.yml:50-53`; sha256-pinned actionlint v1.7.12, ADR-0034 — this runs **before** the JS install, so a workflow syntax/shell finding is the first thing the job reports), `Refuse frozen-install bypass (AC-29)` (`:64-80`, `:183-199`, `:229-245` in the `verify`, `standalone scaffold` and `e2e preview` jobs), `make verify` (`:82-83`, the whole local step list below — **23** steps at this refresh, including `android-sdk-cache-test` added by `79adb53`), the three `Conformance results (…)` steps plus `Generate Linux conformance report (AC-30)` (`:90-131`, all `if: always()` + `continue-on-error` so a red test still yields the `conformance-linux` artifact — the gate verdict is `make verify` alone), `Standalone scaffold test` = `bash scripts/test-standalone-scaffold.sh` (`:201-203`), `make e2e-preview` (`:253-254`, which since `0788468` also tours all 10 console pages; screenshots upload as `e2e-preview-screenshots-<attempt>`) and `Agent workflow walkthrough (AC-18)` = `bash scripts/test-agent-workflow.sh` (`:386-387`) | `conformance-linux`, `linux-core-failure-<attempt>` (only on failure), `e2e-preview-screenshots-<attempt>`, `web-dist`, `smush-<os>-<arch>` + `out/SHA256SUMS.txt`, `agent-workflow-evidence-<attempt>` (only on failure) |
| `.github/workflows/android.yml` (`Android`, includes the emulator job) | `build` (unit + lint + debug/androidTest APKs + `:quickjs` NDK module; since `c942465` both jobs first install the SDK packages through `scripts/install-android-sdk.sh` (`android.yml:38` build, `:111` emulator) — a **pinned** cmdline-tools 24.0 verified by size/sha1/sha256, not the image's floating `cmdline-tools/latest` alias — and the Gradle run is wrapped in the step `Test Android with real replay server`, `android.yml:45-66`, which builds `scripts/testserver`, waits the bounded 420 s descriptor budget and exports `SMUSH_TESTSERVER_DESCRIPTOR` — that is why RR16-001/NATIVE-010 real-server evidence appears in this job's log) and `emulator` (KVM, API 35 x86_64, `clients/android/scripts/ci-emulator-test.sh`) | `android-build-reports`, `android-instrumentation-reports`, `android-screenshots` (new in `231ba25`; the upload fails the job when an expected screenshot is missing), `conformance-android-build`, `conformance-android-emulator` |
| `.github/workflows/apple-simulator.yml` (`Apple Simulator CI`) | three `macos-26` lanes plus one `ubuntu-24.04` follower; every lane runs the composite `.github/actions/apple-setup/action.yml` (pinned Xcode 26.6, QuickJS-NG fetch + `sync-engine.sh`, and with the default `xcodegen: true` pinned XcodeGen 2.49.0 + `xcodegen generate`). `iOS simulator` (whole `SmushCoreTests`, phone kill half, `SmushPhoneUITests`; 45 min), `watchOS simulator` (`SmushCoreTests` minus the eight classes, watch kill half, `SmushWatchUITests`; 45 min), `Release build and static audit` (Release builds + fixture/flag strip audit; 25 min), `Apple conformance report` (`needs: [ios, watch]`, `if: always()`, merges the per-lane JSONs; `:1102-1163`). The package tests and Release builds are unsigned `CODE_SIGNING_ALLOWED=NO`; the four host-app simulator test steps are ad-hoc signed `CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""` (`:261`, `:303`, `:390`, `:885`, ADR-0025). The evidence-producing steps are `Verify outbox recovery after process kill on Phone` (`:291`) and `… on Watch` (`:791` — the split `OutboxProcessKillTests` gate behind `AC-23`/NATIVE-011, ad-hoc-signed on the Phone half), `Build Release apps and verify test-only fixtures and flags are excluded` (`:1051` — the RR7-001/RR8-003 fixture-strip gate), `Report retried (flaky) UI tests` (`:396`, `:888` — reporting only, feeds failure triage) and, since `8887a4c`, `Dump live TLS server log on failure` (`:267`, `:766`; also on the macOS fast lane at `apple-core-macos.yml:218` since `05c4c45`) — the server half of the watchOS LiveTLS flake evidence: the live TLS test server now enforces its own bounded TLS handshake budget (`scripts/livetls/main.go:64`: default 60 s per connection, `-tls-handshake-timeout`, cap 5 min) instead of net/http's derived 5 s, which had been severing cold watchOS `ClientHello`s (`8887a4c`; `docs/research/watchos-livetls-flake.md`) | `apple-simulator-results-ios`, `apple-simulator-results-watch`, `conformance-apple-ios`, `conformance-apple-watch`, `conformance-apple` |

Fast signal, **not** a fourth required gate: `.github/workflows/apple-core-macos.yml` (`Apple core (macOS swift
test)`) runs the same `SmushCoreTests` suite with `swift test` on `macos-26` (no simulator, no signing, no host
apps, no UI tests, no kill orchestration; artifact `apple-core-macos-results`, 7-day retention). It is the only
pre-merge Swift signal (`apple-simulator.yml` itself is push-to-main + dispatch only, so nothing Apple runs on a
PR without it — `apple-core-macos.yml:13`, `pull_request` paths `:14-35`, push to every branch `:36-40`,
`workflow_dispatch` `:41`), and a green run there explicitly does **not** stand in for simulator
evidence on a release commit. Like the simulator lanes it now dumps the live TLS server log on failure
(`apple-core-macos.yml:218`, `05c4c45`), so a LiveTLS red there is diagnosable from the run log alone.

Supporting gates that must also be green for the release commit: `.github/workflows/security.yml`
(`secret scan (full history)` — pinned gitleaks `v8.30.1` by sha256, `security.yml:31-54`, then
`gitleaks git --config .gitleaks.toml --redact --no-banner .`; `Go vulnerability scan` —
`go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` (`:69`); `pnpm advisory audit` —
`pnpm audit --prod --audit-level high` (`:85`, report uploaded as `pnpm-audit-report`); `license audit + SBOM` —
`node scripts/license-audit.mjs --require-engine-source`, then `--sbom dist/sbom.json` and
`--json > dist/license-audit.json`, then the `docs/THIRD-PARTY.md` freshness diff (`:114-158`; the job is
`license-and-sbom`, its notice check `:142-149`) and
`.github/workflows/oci-integration.yml` (`oci`, rootless Podman; the `Check rootless Podman` step prints `BLOCKED`
and fails if rootless Podman is unavailable, `oci-integration.yml:30-35`). Two further workflows exist but are **not**
release gates: `qjs-wasm-build.yml` and `preview-engine-build.yml` are `workflow_dispatch`-only engine builds, with no
push/PR trigger, and CI never downloads their artifacts — see
[§8](#8-quickjs-ng-engine-bump-server-wasm-browser-preview-native).

Record the run IDs with:

```bash
gh run list --repo dbirks/smush --workflow=linux-core.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=android.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=apple-simulator.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=security.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=oci-integration.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=apple-core-macos.yml --limit 5    # fast signal only, not a gate
gh run view <run-id> --repo dbirks/smush --json name,headSha,status,conclusion,jobs
gh api -X POST repos/dbirks/smush/actions/workflows/android.yml/dispatches -f ref=<release-sha>
gh api -X POST repos/dbirks/smush/actions/workflows/apple-simulator.yml/dispatches -f ref=<release-sha>
# OCI integration is path-filtered (`internal/backend/**`, `examples/oci-demo/**`, its own file) and typically has
# no run at a docs/app release SHA; dispatch it too, then read the artifact-free job conclusion
gh api -X POST repos/dbirks/smush/actions/workflows/oci-integration.yml/dispatches -f ref=<release-sha>
# optional, not release evidence: the macOS fast lane also accepts workflow_dispatch
gh api -X POST repos/dbirks/smush/actions/workflows/apple-core-macos.yml/dispatches -f ref=<release-sha>
```

(`gh workflow run <file>.yml --repo dbirks/smush --ref <branch-or-tag>` can select a branch or tag;
the `gh api ... /dispatches -f ref=…` form above selects the release SHA.)

`android.yml` triggers automatically only on `clients/android/**`, `engines/**`, `protocol/**`,
`scripts/testserver/**`, `internal/**`, `scripts/conformance-report.mjs`, `fixtures/conformance/**` or its own file
(`android.yml:5`), and `apple-simulator.yml` only on `clients/apple/**`, `engines/**`, `protocol/**`,
`scripts/testserver/**`, `internal/**`, `go.mod`, `go.sum`, `third_party/fastschema-qjs/**`,
`third_party/qjs-wasm/**`, `scripts/conformance-report.mjs`, `fixtures/conformance/**`, `.github/actions/**` or
its own file (`apple-simulator.yml:8-32`, which also lists `scripts/livetls/**` and
`scripts/fetch-quickjs.sh`; the `go.mod`/`go.sum` entries cover the Go test servers the simulator
tests talk to and the `third_party/**` entries the vendored engine sources, `.github/actions/**` the shared
composite setup). The fast lane `apple-core-macos.yml` instead triggers on `pull_request` (`:13-35`) and on
pushes to **every** branch with the same duplicated path list (`:36-40`), plus `workflow_dispatch` (`:41`); its
own paths (`:17-35`) swap `protocol/**` for `protocol/fixtures/**`, `engines/**` for `engines/quickjs/**`, add
`cmd/**`, `scripts/livetls/**`, `scripts/fetch-quickjs.sh` and `.github/actions/apple-setup/**`, and drop
`scripts/conformance-report.mjs` / `fixtures/conformance/**`. So a docs-only
release commit needs the explicit dispatch above to produce release evidence. Emulator and simulator runs are
**not** hardware evidence: they are recorded in separate `docs/STATUS.md` rows from the physical-device rows below.

### CI snapshot observed for this refresh

Observed 2026-12-05T09:20–10:40Z with `gh run list -L 40 --json headSha,workflowName,conclusion,databaseId`
plus `gh run view <id> --json jobs`, `gh run view --log --job <id>` where a step line is quoted, and
`gh run download <id> -n android-instrumentation-reports` for the two JUnit claims below; every `file:line` in this
file was re-verified against this working tree at `292aa96` (`origin/main` = `292aa96`; the branch moved five times while
the refresh ran, so `HEAD` may already be ahead — trust `git rev-parse HEAD` and a fresh `gh run list` over this sentence,
and grep the quoted text when a pointer misses). Re-run the commands for the
release commit and paste the results into `docs/STATUS.md` rather than trusting this list — these run IDs are a dated
observation of a moving branch, not release evidence. A release commit needs all of these green on **its own** SHA, so
what follows is a to-do list.

- `Linux core`: newest **concluded** green is `47505797547` (`ebce7c6`), all **10** jobs (`gh run view 47505797547
  --json jobs`); green also at `47504921227` (`327b01c`), `47502862785` (`0550959`), `47500705496` (`f24f37f`) and
  `47498324719` (`cc1a754`). Since then `47507685046` (`231ba25`) was `cancelled` and the newest run `47508585760`
  (`90c6639`) had **not concluded** at read time, and the two local heads above it (`292aa96`, `29df88f`) are unpushed
  with no run of any kind. Three concluded failures in the
  window, each with a named cause and a repair: `47493780284` (`e72db62`) — the new `android-sdk-cache-test` step itself,
  whose "relative `ANDROID_HOME` refused" case passed a real SDK because hosted runners export `ANDROID_SDK_ROOT`
  (fixed by `846a9cb`); `47492808528` (`9bf55d0`) — `third-party`, `docs/THIRD-PARTY.md` stale after `d66873e`'s explicit
  androidTest `okhttp` line (fixed by `e72db62`); and `47490211214` (`cbc8f07`) — the
  `TestSealAndOpenEnvelopePinsIdentity` AEAD-tag flake (fixed by `0cee251`, 50/50 local runs). Three more were
  `cancelled` under `cancel-in-progress` before finishing (`47502488727`/`9a41d4f`, `47497544270`/`065b19d`,
  `47497257172`/`c214089`). The claim that a green run of the current job set is "still outstanding" stays withdrawn.
- `Android`: the newest **concluded** run is `47508585813` (`90c6639`) and it is **red** — `build` success, `emulator`
  failure, JUnit `52 tests / 1 failure / 3 skipped`, the single failure
  `com.smush.app.ImageAssetMainThreadInstrumentedTest.assetReadsNeverRunOnTheMainThread` (“placeholder never displayed
  while the read was blocked”, the `231ba25` NATIVE-014 asset test; `90c6639` added a 5 s wait for the loading `TestTag`
  after `47507685059` saw the node not yet displayed, and it is still red). `AckConflictBackoffInstrumentedTest` is
  `tests=4 failures=0` in that run. Newest **concluded green** is therefore still `47505797480` (`ebce7c6`), `build` +
  `emulator` both `success`, log prints
  `> Task :app:connectedDebugAndroidTest` … `BUILD SUCCESSFUL in 1m 59s`, and its `android-instrumentation-reports` JUnit
  (`TEST-test(AVD) - 15.xml`) reports **48 tests / 0 failures / 3 skipped** with
  `com.smush.app.AckConflictBackoffInstrumentedTest` **tests=4 failures=0** — the AC-11(a) conflict/backoff device test
  has now actually executed on a device (an emulator, never hardware). Before that green, the lane was red on **five**
  consecutive
  runs: `47504921212` (`327b01c`) — same class, 4 failures, each `StrongBoxUnavailableException: Failed to generated key
  pair` → `KeystoreException … HARDWARE_TYPE_UNAVAILABLE` (internal code -68) with `requests answered: []`, i.e. no
  StrongBox on that API-35 x86_64 image and (per `ebce7c6`) a production catch that could not see it; and
  `47502488735` (`9a41d4f`), `47494633158` (`846a9cb`), `47493780283` (`e72db62`), `47492808397` (`9bf55d0`) — the same
  four cases failing `expected:<1> but was:<0>` because the ack request never left the instrumentation process, the
  harness bug `327b01c` fixed. In every one of those runs `build` was `success`, so the unit/lint/APK half stayed green
  and only `Run reactivecircus/android-emulator-runner@…` (`:app:connectedDebugAndroidTest`) went red; the Gradle log
  names no failing class (`> There were failing tests` only), which is why the JUnit artifact is quoted here.
  `231ba25` (red on the same image test, `47507685059`) and `90c6639` (red) produced no green; `292aa96` has no run at
  read time. Previous greens: `47490939442` (`0cee251`),
  `47490210983` (`cbc8f07`) and `47485883861` (`eb8b8ae`) — all **predate**
  `d66873e`, so none of them ran that test.
- `Apple Simulator CI`: newest **concluded** green is `47502862731` (`0550959`) — all four jobs `success` (`iOS simulator`,
  `watchOS simulator`, `Release build and static audit`, `Apple conformance report`); before it `47495503149` (`9e768a4`),
  `47490211018` (`cbc8f07`) and `47485883783` (`eb8b8ae`). The red pair `47502488663` (`9a41d4f`) and `47500705333`
  (`f24f37f`) was one Swift **test-compile** break — `AckConflictBackoffJournalTests` called `plantJournal` without its
  root argument — fixed by `0550959`, whose run is the green above (`Test Suite 'AckConflictBackoffJournalTests' passed`
  in that job's log; the lane's own error line was `error: missing argument for parameter #1 in call`). The earlier red
  streak is two distinct test-side causes: `47494633177` (`846a9cb`), `47493780265` (`e72db62`) and `47492808415`
  (`9bf55d0`) failed `SmushCoreTests.AckDetailBoundsTests` (`error: "AckConflictUnsupportedServerError(appId:
  dev.smush.ackbounds, sequence: 1)"` — the AC-11(b) `32d3f92` fail-closed rule against a fake server that did not model
  ADR-0032, repaired by `9e768a4`), and `47491859188` (`32d3f92`) failed both simulator lanes on the `cc9e1c1` DbValue
  compile errors (`type '[String : JSONValue]' has no member 'object'`, `'?' pattern cannot match values of type
  'JSONValue'`), repaired by `a205d4c`. `47490939495` (`0cee251`) was `cancelled`. **No Apple run exists at `327b01c`
  or `ebce7c6`** — `apple-simulator.yml` is path-filtered and those heads touch only Android.
  Before the lane split, `47388840755` (`32182f6`) was the newest green single-job run; `47136995654` (`d9f6017`)
  is confirmed `completed/failure` — the AC-24 watch UI test.
- `Apple core (macOS swift test)` (fast signal, not a gate): newest green is `47502862717` (`0550959`) —
  `Executed 273 tests, with 2 tests skipped and 0 failures (0 unexpected)` (`gh run view 47502862717 --log | grep
  Executed`), up from the 233 the previous snapshot quoted, because ADR-0037 (`cc9e1c1`) and the AC-11 Apple work
  (`32d3f92`, `f24f37f`) added suites. Green also at `47495503163` (`9e768a4`, 257 tests), `47490939460` (`0cee251`) and
  `47490210988` (`cbc8f07`); red at `47502488670` (`9a41d4f`) and `47500705263` (`f24f37f`) on the `plantJournal` compile
  break and at `47494633208`/`47493780275`/`47492808336`/`47491859197` on the AC-11(b) test failures — same two causes as
  the simulator lane, same two repairs. Re-check the same way at the release SHA.
- `Security`: newest **concluded** green is `47508585723` (`90c6639`), all four jobs (`secret scan (full history)`,
  `Go vulnerability scan`, `pnpm advisory audit`, `license audit + SBOM`) `success`; green at every concluded head of the
  window (`47505797540`/`ebce7c6`, `47504921230`/`327b01c`, `47502862733`/`0550959`, `47502488710`/`9a41d4f`,
  `47500705358`/`f24f37f`) except the one red below.
  `47492808373` (`9bf55d0`), failed the `license audit + SBOM` job with `[freshness] docs/THIRD-PARTY.md is stale` — the
  same `d66873e` transitive-okhttp shape as the Linux core failure above, green again from `e72db62`.
- `OCI integration`: **absent from the 40-run window entirely** — the newest 40 `main` runs cover only Linux core,
  Android, Apple Simulator CI, Apple core macOS and Security, because `oci-integration.yml` is path-filtered
  (`oci-integration.yml:3-8`) and none of these commits touches its paths. The newest green seen via the
  workflow-filtered form `gh run list --workflow=oci-integration.yml --branch main --limit 3` is still
  `47438477450` (`0442e08`), with `47436406013` and `47434857182` green before it. So there is no OCI run for `ebce7c6` or
  any head of this window: dispatch it explicitly for the release SHA.

So **no head in this window has all five lanes concluded green on its own SHA**. The closest is `ebce7c6`
(`47505797547` Linux core + `47505797480` Android + `47505797540` Security: three of five — an Android-only head gets no
Apple run through those path filters, and its own `47505797547`/`47505797480` are the first green pair since `0cee251`
that contains the AC-11 device test); the two four-green heads are `0550959`
(`47502862785`/`47502862731`/`47502862717`/`47502862733`, no Android run) and `9e768a4`
(`47495503181`/`47495503149`/`47495503163`/`47495503168`, again no Android run). `cbc8f07`
(`47490210983`/`47490211018`/`47490210988`/`47490211143`) is four-green too, red on the flake that `0cee251` fixed. The
release commit needs its own runs of all **six** workflows (Android and Apple dispatched explicitly), the OCI dispatch
included, before any of this is evidence, and `docs/STATUS.md` copied numbers must come from the release SHA's own runs.
The `SEC-04` gate stays unchecked for the separate reason that a fix commit is not re-review evidence, and every
§1–§7 owner/hardware step stays open: none of the runs above is a device, signing or live-provider observation.

### M9 non-hardware gates that ride on the blocked milestone rows

These are software/documentation gates. They belong to rows whose status cell says `blocked`, so they must be
closed separately and recorded separately; never fold them into a hardware blocker.

1. **`AC-30` conformance matrix** — one table across runtimes, produced by `scripts/conformance-report.mjs`
   (usage and exit codes in its own header: `0` fine, `1` a failed/missing test or a required runtime column that is
   missing/not-run, `2` usage/IO error). On the release commit:
   ```bash
   mkdir -p .work-ac30
   pnpm --filter @smush/testing  exec vitest run --reporter=junit --outputFile=.work-ac30/mock.xml
   pnpm --filter @smush/preview  exec vitest run --reporter=json --outputFile=.work-ac30/preview.json
   go test -p 1 -count=1 -json ./internal/backend/wasm/ > .work-ac30/go.json
   node scripts/conformance-report.mjs --cases fixtures/conformance/cases.json \
     --mock .work-ac30/mock.xml --preview .work-ac30/preview.json --go .work-ac30/go.json \
     --android 'clients/android/**/build/test-results/**/*.xml' \
     --apple clients/apple/build/conformance/*.json \
     --require mock,preview,go,android,apple --out docs/CONFORMANCE.md; echo "exit=$?"
   ```
   The Android glob needs the Gradle XML of a real `:app:connectedDebugAndroidTest`/unit run and the `--apple` file
   needs `xcrun xcresulttool get test-results tests --path <bundle>.xcresult` output (both are the CI jobs' own
   inputs — the `Generate Android conformance report` steps at `.github/workflows/android.yml:72-77` (`build`) and
   `.github/workflows/android.yml:127-132` (`emulator`), and the two per-lane `Export xcresult test results to
   JSON` steps at `.github/workflows/apple-simulator.yml:502-527` (iOS lane; the
   `xcrun xcresulttool get test-results tests` call is `:519`) and `.github/workflows/apple-simulator.yml:993-1018`
   (watch lane; call `:1010`; output dir `clients/apple/build/conformance/` in both). The lane JSONs upload as
   `conformance-apple-ios` / `conformance-apple-watch` and the `Apple conformance report` follower
   (`.github/workflows/apple-simulator.yml:1102-1163`) reassembles them into the `conformance-apple` artifact).
   `mock` and `preview` are labelled non-native evidence classes and never stand in for a device column; a runtime
   with no input file is `not-run`, never `pass`. Expect: the command's exit code, `docs/CONFORMANCE.md`, and one
   `not-run`/`pass` cell per case × runtime, copied into the `M9` / `AC-30` rows of `docs/STATUS.md` with the SHA.
2. **CI run IDs on the release SHA (`AC-19` / `T-01` / `P-08` duty; the `M0-005` pattern)** — the
   `gh run list` / `gh run view` / `gh api … /dispatches` commands
   under [CI gates](#ci-gates-three-required-workflows); paste run ID + `headSha` + `conclusion` per workflow.
   Path filters mean a docs-only release commit needs the explicit dispatch. `M0-005` itself is no longer an open
   finding — `docs/STATUS.md` records it closed by the `docs/TEST-MATRIX.md` refresh `8b945eb` (“CI run-ID refresh
   item done for this cycle”) — so this item is the standing per-release-commit duty, not an outstanding gap.
3. **`SEC-04` threat-model refresh** — `docs/THREAT-MODEL.md` findings register: zero open Critical/High and a
   recorded independent re-review per fix (a fix commit is not re-review evidence). Record the register revision
   and the `docs/reviews/rereview-NN.md` file used. Newest independent verdicts to cite: `docs/reviews/rereview-38.md`
   (rereview-38, `5c4d650`, **0 Critical/High/Medium**, RR38-001..007), `docs/reviews/mediums-rereview-2026-12-05.md`
   (mediums re-review, `e0e7a28`, which CLOSED NATIVE-006/007/008/009/012, M0-003, M9-001 and RR19-002 and re-graded
   NATIVE-014/015 to Low), and newest of them `docs/reviews/rereview-39.md` (`29df88f`, over `5c4d650..ebce7c6`:
   0 Critical/High, **3 Medium** `RR39-001..003` on the ADR-0037 db value contract, 4 Low, 3 Info). The RR38 fixes
   (`1f153fc`, `79adb53`, `ce8eb38`) are still fixing-worker self-verdicts under T-03 and the RR39 Mediums are
   undispositioned, so this item is **not** closed.
4. **`RR5-002` and the other pending re-reviews** — named in the `open:` list of the `M9` row in `docs/STATUS.md`;
   each needs a `docs/reviews/` artifact for the exact fix commit, then the `M9` row's `open:` text updated.

## Automated pre-release gates (local Linux tooling)

Run every gate below on the release commit and record the results; none of them is physical-device or
signing evidence, and none is a CI-green claim until its run ID is recorded in `docs/STATUS.md`.

- `make verify` (`scripts/verify.sh`) — the single Linux entry point; exports `CGO_ENABLED=0`, first failing step
  aborts. **23 steps** on the default path — **22 unconditional** `step` calls (`scripts/verify.sh:131-152`) plus the
  conditional `smoke` (`:153-157`, skipped by `SKIP_SMOKE=1`) — so a `SKIP_SMOKE=1` run prints 22 `==> ` lines and a
  default run 23, which is what the fresh-clone evidence in `docs/STATUS.md` counts. Steps in order:
  `fmt` (`gofmt -l cmd internal` must print nothing), `test-redaction` (`bash scripts/test-verify-redaction.sh`),
  `test-e2e-redaction` (`bash scripts/test-e2e-redact.sh`), `python-lock` (`bash scripts/check-python-lock.sh`),
  `js-deps` (`pnpm install --frozen-lockfile --prefer-offline` — RR13-006: it always installs, so a lockfile/manifest
  mismatch fails here exactly as in a clean CI install; the CI jobs run the same install in their own
  `Install JS dependencies (locked)` step), `workflows` (`node --test scripts/check-workflows.test.mjs && node scripts/check-workflows.mjs --quiet`,
  ADR-0022), **`actionlint`** (`bash scripts/actionlint.sh` — added `c8dc196`; downloads actionlint **v1.7.12** over
  HTTPS and refuses to run unless the tarball's sha256 equals the pin copied from that release's own
  `checksums.txt` (`8aca8db9…` linux/amd64, `aba9ced2…` darwin/arm64 at `c8dc196`; the in-flight `RR33-002` hardening
  adds an install-time hash of the extracted binary and the remaining platform digests — read `scripts/actionlint.sh`
  rather than this line for the current pin list), then lints `.github/workflows/*.yml` and the
  composite actions; embedded `run:` bodies are additionally shellcheck-analysed only when that binary is on `PATH`,
  so local and CI differ just by runner tooling — ADR-0034. The same command is the Linux core step
  **`Lint GitHub Actions workflows`**, `linux-core.yml:50-53`), `engine-versions`
  (`node --test scripts/check-engine-versions.test.mjs && node scripts/check-engine-versions.mjs`),
  `engine-source` (`bash scripts/fetch-quickjs.sh`; sha256-pinned, fetches only when missing),
  `quickjs-cache-test` (`bash scripts/test-fetch-quickjs.sh`, RR14-002), **`android-sdk-cache-test`** (`bash
  scripts/test-install-android-sdk.sh` — added `79adb53` for RR38-002: it plants a fake `cmdline-tools` install and
  requires the installer to refuse to execute it and republish a pinned one; note `846a9cb` had to unset
  `ANDROID_SDK_ROOT` in that test, because hosted runners export it and the installer falls back to it, which had made
  the "relative `ANDROID_HOME` refused" case pass a real SDK), `third-party`
  (`node scripts/license-audit.mjs --markdown` diffed against `docs/THIRD-PARTY.md`), **`license-selftest`**
  (`node --test scripts/test-license-audit.mjs` — the license audit's own unit tests, wired `d14bf0e` so the audit
  cannot rot unnoticed; it also proves the engine license-text and Unicode-3.0 notice checks behind `M0-004`),
  `test-go` (`make test-go`: vet, tests and race tests when a C compiler exists), `test-ts` (`make test-ts`: build,
  typecheck, lint, tests, `pnpm sdk:check`), `target-matrix`
  (`node --test scripts/check-target-matrix.test.mjs && node scripts/check-target-matrix.mjs`), `conformance-selftest`
  (`node --test scripts/conformance-report.test.mjs`), `sdk-fixture` (`bash scripts/regen-sdk-fixture.sh --check`),
  `a2ui-android-fixture` (`bash scripts/regen-a2ui-android-fixture.sh --check`), `test-engine` (`make test-engine`),
  `build` (`make build`), `test-e2e` (`make test-e2e` = `pnpm test:e2e`), then `smoke` (starts `./bin/smush serve` on
  two randomly chosen loopback ports in 9000-9999 and requires `/healthz` 200 plus console HTML containing
  `<div id="root">`).
  `engine-source` precedes `third-party` because the license check reads the fetched engine source. Skip smoke with
  `SKIP_SMOKE=1 make verify`; select steps with `ONLY_STEPS=<step,step> make verify`. Where it runs: locally, and as
  the `make verify` step of the Linux core `verify (linux/amd64)` job (`linux-core.yml:82-83`).
- `make e2e-preview` (`scripts/e2e-preview.sh` + `scripts/e2e-preview.mjs`, `6242f26`) — out-of-repo evidence for
  AC-01/AC-03/W-02: packs the SDK kit, installs and deploys Hello/Counter/Idea Inbox into a temp dir outside the
  repo, serves them from a `smush serve` whose `PATH` has no `node`/`npm`/`npx`/`pnpm`/`corepack`, and drives the
  console preview in Chromium across the watch, iPhone and Android profiles (taps and simulated dictation capture
  included). Since `0788468` the same Node-free driver first **tours all 10 console pages** (Overview, Apps, Devices,
  Backends & jobs, Connections & providers, Secrets, Permissions, Logs & audit, SDK, Settings): per page it clicks the
  sidebar link from a neutral baseline route and requires the `<h1>` to equal the label, the clicked item to carry
  `aria-current="page"`, and the navigation to produce no console error and no failed (≥ 400) same-origin `/api`
  request (the documented pre-login `GET /auth/me` 401 excepted), then writes a full-page `console-<slug>.png`; that
  takes the run from 34 to **84** checks. A green run prints `e2e-preview.mjs: 84/84 checks passed` and
  `PASS server (pid …) has no Node child process (children: none)` — both re-read in the `e2e preview (AC-01)` job of
  Linux core run `47505797547` (`ebce7c6`, pid 8027). Out of band, `docs/STATUS.md` records the same script run by the
  orchestrator against a fresh clone at `9e768a4` (**84/84, no Node child process, rc=0**, 19 screenshots read, evidence
  at `~/.cache/pi-orch/smush/evidence-9e768a4/`) plus a **manual `pnpx @playwright/cli` session against that same
  Node-less `smush serve`** (watch counter 0→2, iPhone Hello, Android dictated Idea Inbox capture, **0 child processes**;
  7 screenshots at `…/manual-playwright-cli/`), and notes the gap it surfaced: the console Overview "Recent activity"
  stayed empty after logins/deploys, i.e. the audit log does not yet record admin login, app create or release publish
  (spec "audit administrative changes") — reported, not closed here. `E2E_INBOX_CAPTURE=0` skips the dictation step (and 3 of those 84 checks),
  `E2E_OUT=DIR` moves the screenshots (default `.work-e2e-preview/`, uncommitted). Where it runs: locally, and as the
  `make e2e-preview` step of the Linux core `e2e preview (AC-01)` job (`linux-core.yml:253-254`). Browser evidence
  only — it emulates device viewports, it is not hardware.
- `bash scripts/actionlint.sh` on its own (the same pinned binary `make verify` runs; exit 0 = clean, 1 = findings;
  cache root `SMUSH_TOOLS_DIR`, default `~/.cache/smush-tools`). Where it runs: as `make verify` step `actionlint` and
  as the Linux core step `Lint GitHub Actions workflows` (`linux-core.yml:50-53`) — the only gate that checks
  workflow *syntax and shell*, the ADR-0022 lint checking workflow *policy*.
- `bash scripts/test-standalone-scaffold.sh` (AC-25/PKG-03; Linux core step `Standalone scaffold test`,
  `linux-core.yml:201-203`) and `bash scripts/test-agent-workflow.sh` (AC-18/M8-003; Linux core step
  `Agent workflow walkthrough (AC-18)`, `linux-core.yml:386-387`; the latter executes every `$ ` command in
  `docs/AGENT-WORKFLOW.md` against a throwaway instance and writes
  evidence to `.work-agent-workflow/`).
- `make license-audit` / `make secret-scan` — `node scripts/license-audit.mjs` classifies every dependency license
  (Go, pnpm, Android Gradle and Apple dependencies via the POM-verified map in `scripts/license-map-native.json`,
  plus the MIT text inside the fetched QuickJS-NG source); `scripts/secret-scan.sh [range]` runs gitleaks over the
  push range plus the working tree, and `SCAN_TREE=head make secret-scan` scans the committed HEAD tree instead.
  Where they run: locally; the Security `license audit + SBOM` job adds `node scripts/license-audit.mjs
  --require-engine-source`, `--sbom dist/sbom.json` and `--json > dist/license-audit.json`
  (`security.yml:114-158`), the Security `secret scan (full history)` job runs
  `gitleaks git --config .gitleaks.toml --redact --no-banner .` with gitleaks `v8.30.1` verified by sha256 before it
  executes (`security.yml:31-54`), and the `make verify` steps `third-party` + `license-selftest` cover the same
  ground locally. `make license-audit`'s plain run is also what enforces `NOTICE` freshness
  (`scripts/license-audit.mjs:532-551`); the Security job only diffs `docs/THIRD-PARTY.md`.
- Advisory and vulnerability gates that are **not** in `make verify` (both need network): `make vuln` =
  `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` (`Makefile:122-123`, the same command and pin as the
  Security `Go vulnerability scan` job, `security.yml:68-69`) and `pnpm audit --prod --audit-level high`
  (Security `pnpm advisory audit`, `security.yml:85`).
- Platform gates that cannot run in the Linux `verify` entry point: `make test-oci` (needs rootless Podman; the CI
  job prints `BLOCKED` and fails when it is unavailable), `make test-apple` (macOS only; prints a skip notice
  elsewhere and never downgrades to build-only), and the Android gate. `make test-android` is the short local form;
  the CI `build` job instead runs `scripts/fetch-quickjs.sh` and then, in `clients/android`:
  `./gradlew :core:test :app:testDebugUnitTest :app:lintDebug :app:assembleDebug`
  `:app:assembleDebugAndroidTest :quickjs:assembleDebug`.

---

## Blocked items → owner procedure

| Blocked `docs/STATUS.md` row | Procedure |
|---|---|
| Apple signing (`P-09`, `N-04`, `M6` Apple half, `AC-04` Apple half) | [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) |
| Physical Apple Watch + iPhone LAN (`AC-04`, `AC-05`, `AC-22`, `S-04`, `P-08`, `N-01`, `N-02`, `M3`, `M9`) | [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) |
| Physical Android (`AC-04`, `P-08`, `N-03`, `M6` Android half) | [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) |
| Voice / capture measurement (`AC-10`, `AC-21`, `V-01`, `V-02`, `M5`) | [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) |
| Physical-device debug session (`AC-23`) | [§5](#5-physical-device-debug-session-and-screenshot-ac-23) |
| Outbox power-loss durability, Android (`NATIVE-013`, `AC-11` power-loss half) | [§6](#6-android-outbox-power-loss-durability-native-013) |
| Outbox power-loss durability, Apple (`NATIVE-013`, `AC-11` power-loss half) | [§7](#7-apple-outbox-power-loss-durability-native-013) |
| QuickJS-NG engine bump / re-vendor, all three surfaces (`R-01`, ADR-0033; the advisory position on the `THREAT-MODEL` engine row) | [§8](#8-quickjs-ng-engine-bump-server-wasm-browser-preview-native) |
| Power-loss evidence rows that `docs/STATUS.md` records as blocked for other reasons (`M3`, `M6`, `N-01`, `N-02`, `N-03`, `P-08`) | [§6](#6-android-outbox-power-loss-durability-native-013) / [§7](#7-apple-outbox-power-loss-durability-native-013) (both name these rows in their evidence step) |
| Signed build + install on all three hosts (`P-01`) | [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011), [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012), [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) |
| CI matrix on the release commit (`AC-19`, `T-01`; the `M0-005` run-ID pattern) | [CI gates](#ci-gates-three-required-workflows) |

**Milestone rows are `blocked` for hardware/signing only.** `M3`, `M5`, `M6`, `M9`, `N-01`, `N-02` and `AC-23` also
carry non-hardware work, so hardware evidence alone cannot raise them. That work has its own procedure, never a
`blocked` excuse: `AC-30` conformance report ([M9 non-hardware gates](#m9-non-hardware-gates-that-ride-on-the-blocked-milestone-rows)),
`AC-19`-pattern CI run IDs for the release SHA
([CI snapshot observed for this refresh](#ci-snapshot-observed-for-this-refresh)),
`SEC-04` threat-model refresh (`docs/THREAT-MODEL.md` findings register), `RR5-002` re-review
(`docs/reviews/`). `NATIVE-010`/`NATIVE-011` are **not** pending test work any more: `docs/THREAT-MODEL.md:125-126`
(HEAD) records both as fixed and CI-delivered (`0930cf9`; `929b72e` + `b65bba1` + `7007624`, green Apple
`47339597610`, `47342286359`, `47357428389`), and the mentions of them in `docs/STATUS.md` (the `M5`, `AC-11`, `P-06`
and `J-02` rows and its “Native items still open” note) are delivery records rather than unwritten tests. What those
records keep open are the reviewer's own residuals: Android's real-server test uses a `FileStore` rather than the
production SQLite store, and Apple's kill test runs against a file-backed keychain stand-in — neither is closed by
hardware evidence alone.

### 1. Apple Code Signing & Archive (Hosted macOS or Owner Mac — `P-09`, ADR-0011)
No signing team, certificates, or provisioning profiles exist in this environment. Never commit `.p12`,
`.mobileprovision`, or API keys to git.
Per `docs/DECISIONS.md` **ADR-0011** as amended by **ADR-0025**, CI never signs with an identity: hosted macOS runs
build with `CODE_SIGNING_ALLOWED=NO` on simulators only, and the only signature CI produces anywhere is the ad-hoc
("Sign to Run Locally") signature on the four host-app simulator *test* steps
(`apple-simulator.yml:261`, `:303`, `:390`, `:885`)
(`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`), which exists so the
test host can reach the keychain (unsigned builds fail `SecItemAdd` with -34018), uses no certificate, no team and no
secret, and cannot run on a device. Device signing happens on the owner's own Mac, and no certificate, profile or App
Store Connect key is ever stored in the repo or in Actions secrets. Simulator results are recorded separately and never
presented as device evidence.

1. Record the exact release SHA you are signing: `git rev-parse HEAD`. Everything you paste into `docs/STATUS.md`
   must name this SHA.
2. Choose your Apple Developer Program Team ID (`<TEAM_ID>`) and make sure automatic signing can provision
   `dev.smush.local.phone` and `dev.smush.local.watch` (bundle ids from `clients/apple/project.yml`), or override
   `PRODUCT_BUNDLE_IDENTIFIER` locally. Register the two physical devices in your developer account first.
3. Fetch the pinned QuickJS-NG amalgamation, sync it into `SmushCore`, and generate the Xcode project (XcodeGen
   2.49.0, the version CI pins):
   ```bash
   ./scripts/fetch-quickjs.sh
   ./clients/apple/scripts/sync-engine.sh
   (cd clients/apple && xcodegen generate)
   ```
4. Run the unsigned simulator gate on your Mac first so the same sources you sign are known to pass, and list the
   destinations your Xcode actually offers (N-04: never assume simulator names):
   ```bash
   make test-apple
   (cd clients/apple && xcodebuild -showdestinations -project Smush.xcodeproj -scheme SmushPhone)
   ```
5. From `clients/apple`, archive signed builds (pass `DEVELOPMENT_TEAM=<TEAM_ID>` and allow code signing):
   ```bash
   xcodebuild archive \
     -project Smush.xcodeproj \
     -scheme SmushPhone \
     -destination 'generic/platform=iOS' \
     -archivePath build/SmushPhone.xcarchive \
     CODE_SIGN_STYLE=Automatic \
     DEVELOPMENT_TEAM=<TEAM_ID> \
     CODE_SIGNING_ALLOWED=YES

   xcodebuild archive \
     -project Smush.xcodeproj \
     -scheme SmushWatch \
     -destination 'generic/platform=watchOS' \
     -archivePath build/SmushWatch.xcarchive \
     CODE_SIGN_STYLE=Automatic \
     DEVELOPMENT_TEAM=<TEAM_ID> \
     CODE_SIGNING_ALLOWED=YES
   ```
   Expected on success: the line `** ARCHIVE SUCCEEDED **` for each scheme and an `.xcarchive` at the
   `-archivePath`. A signing failure ends with `** ARCHIVE FAILED **` plus a `no profiles found`/`No signing
   certificate` line — record it verbatim; do not switch the build back to `CODE_SIGNING_ALLOWED=NO`, which would
   make the archive unsigned and is exactly the state §1 exists to exclude. Then verify each built app bundle and
   record the exit status:
   ```bash
   codesign --verify --deep --strict --verbose=2 \
     build/SmushPhone.xcarchive/Products/Applications/SmushPhone.app; echo "exit=$?"
   codesign -dvv build/SmushPhone.xcarchive/Products/Applications/SmushPhone.app 2>&1 | \
     grep -E '^(Authority|TeamIdentifier|Identifier)='
   ```
   Expected: `exit=0` with no complaint lines, and `Identifier=dev.smush.local.phone`, a `TeamIdentifier=` value
   ending in your Team ID last four and at least one `Authority=Apple Development:` line (bundle ids from
   `clients/apple/project.yml`). Repeat for `SmushWatch.app` (`dev.smush.local.watch`).
6. Export the archives and install onto your own paired devices only (personal development / internal-only per
   P-18): Xcode Organizer → Distribute App → *Development*, or export first with an explicit options plist, which is
   the branch to use when your Xcode's Organizer offers a different export label (record which route you took):
   ```xml
   <!-- build/export-options-dev.plist -->
   <?xml version="1.0" encoding="UTF-8"?>
   <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
   <plist version="1.0"><dict>
     <key>method</key><string>development</string>
     <key>signingStyle</key><string>automatic</string>
     <key>teamID</key><string><TEAM_ID></string>
     <key>compileBitcode</key><false/>
     <key>uploadSymbols</key><false/>
   </dict></plist>
   ```
   ```bash
   xcodebuild -exportArchive -archivePath build/SmushPhone.xcarchive \
     -exportOptionsPlist build/export-options-dev.plist -exportPath build/export
   xcrun devicectl list devices          # copy the iPhone/Watch identifiers it prints
   xcrun devicectl device install app --device <iPhone-UDID> build/export/SmushPhone.ipa
   ```
   Expected: the export writes `build/export/SmushPhone.ipa` (plus `DistributionSummary.plist`, `ExportOptions.plist`
   and `Packaging.log`) and prints `** EXPORT SUCCEEDED **`; `devicectl list devices` shows the device as connected;
   the install command reports the app bundle as installed. Then launch Smush on the device and record the first
   screen you actually see: the host opens on its app list (**Apps** title on both hosts; iOS shows the ⓢ trusted-menu
   button in the toolbar, watchOS shows the same shared host shell), and the pairing screen
   (`Pair server`) is reachable from that menu — that launch is the observation `P-09` asks for, because an archive
   that installs but never launches is a failure. If the launch itself is refused by the platform, record the exact
   error line rather than the archive success line.
   Return to the repository root after installation. Do not run App Store Connect upload, TestFlight distribution or any notarization step: that would be external
   distribution and needs separate authorization (P-18).
7. Evidence to paste into the `P-09` / `N-04` / `AC-04` rows of `docs/STATUS.md`: release SHA, Xcode version
   (`xcodebuild -version`), Team ID last four characters only, both bundle ids, both archive paths and their
   `codesign --verify --deep --strict` results, device models + OS versions installed (`Settings → General → About`),
   install command and its output. Never paste a certificate, profile or key material.

### 2. Physical Apple Watch & iPhone LAN Verification (`AC-04`, `AC-05`, `AC-10`, `AC-21`, `AC-22`; ADR-0012)
Follow the plan in `docs/DECISIONS.md` **ADR-0012** (LAN HTTPS with a locally trusted CA) and **ADR-0015** (device
TLS trust comes from the pairing QR's leaf SPKI pin; a plain URL never acquires a pin). ATS and Android cleartext
policies stay disabled (both Apple plists set `NSAllowsArbitraryLoads = false`; Android sets
`cleartextTrafficPermitted="false"`), with no relay or public exposure in V1. Results are owner-recorded; nothing
below has been executed. Begin by recording the release SHA (`git rev-parse HEAD`), the host machine, and the LAN
address/port you will serve on.

1. Provision a LAN HTTPS certificate with a SAN matching the address devices will use. If you do not already have
   one, this is the smallest self-contained way to make the CA, the leaf and the pin input in the same place (the
   pin command below reads `host.pem`, so keep the paths or update them):
   ```bash
   mkdir -p /etc/smush && cd /etc/smush
   openssl req -x509 -newkey rsa:3072 -sha256 -days 825 -nodes \
     -addext 'basicConstraints=critical,CA:TRUE' \
     -keyout ca.key -out ca.pem -subj '/CN=Smush LAN Test CA/O=Smush local/'
   printf '[req]\ndistinguished_name=dn\nreq_extensions=v3\n[dn]\n[v3]\n' > san.cnf
   printf 'subjectAltName=DNS:smush.lan,IP:192.168.1.20\n' >> san.cnf
   printf 'keyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\n' >> san.cnf
   openssl req -newkey rsa:3072 -sha256 -nodes -keyout host.key -out host.csr \
     -subj '/CN=smush.lan/O=Smush local/' -config san.cnf
   openssl x509 -req -in host.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 398 \
     -extfile san.cnf -extensions v3 -out host.pem
   chmod 600 ca.key host.key
   openssl x509 -in host.pem -noout -text | grep -A1 'Subject Alternative Name'
   ```
   Expected: the last command prints the SAN you will serve on (`DNS:smush.lan` and/or the LAN IP), and that exact
   string is what goes in `public_url` and in the `--server`/`SMUSH_SERVER` value. Serve `host.pem` + `host.key`;
   `ca.pem` is the root you trust. Trust it on the iPhone (`Settings → General → About → Certificate Trust
   Settings`, enable full trust for the profile you install). The Watch inherits
   trust from its paired iPhone. Compute the pin out-of-band so you can compare it with what the device sees. The
   QR's `spki=` value is the SHA-256 of the leaf certificate's SubjectPublicKeyInfo in unpadded base64url
   (`internal/pairing/qr.go`); the padded standard base64 printed below is the same digest in another encoding, and
   both native hosts normalize the two forms to one pin:
   ```bash
   openssl x509 -in /etc/smush/host.pem -pubkey -noout \
     | openssl pkey -pubin -outform der \
     | openssl dgst -sha256 -binary | openssl enc -base64 -A; echo
   ```
2. Start the server on your LAN host. `smush serve` has no `--public-url` flag (`smush serve --help` lists
   `--listen`, `--preview-listen`, `--tls-cert`, `--tls-key`, `--data-dir`, `--dev-insecure-http`, `--no-open`);
   the URL devices use is the `public_url` key in `<config>/server.toml` (under `$SMUSH_HOME`, or the platform
   default when unset). `public_url` must be an https URL with no credentials, and it is validated at startup:
   ```toml
   # <home>/config/server.toml
   listen = "<LAN_IP>:8443"
   tls_cert = "/etc/smush/host.pem"
   tls_key = "/etc/smush/host.key"
   public_url = "https://<LAN_HOST>:8443"
   ```
   ```bash
   smush serve --listen <LAN_IP>:8443 --tls-cert /etc/smush/host.pem --tls-key /etc/smush/host.key
   ```
   Check what the server itself concludes about that setup and keep the output: `smush doctor network --json
   --server https://<LAN_HOST>:8443` (**S-04 pass criterion**). Add `--server` explicitly, or `tls-connect` and
   `health` judge whatever origin the CLI would talk to, and a `http://` or empty value makes `tls-connect` report
   `skip` instead of testing your TLS. `doctor` reports one record per check id — for this step read
   `health`, `tls-connect`, `listen`, `port`, `dns`, `interfaces`, `providers` — each with `status`
   `ok|warn|fail|skip`, `detail` and `remedy` (`internal/doctor/doctor.go:22-37`).
   - Expected for a satisfying run: exit status **0** and `status: "ok"` on `health`, `tls-connect`, `listen`,
     `port`, `interfaces`; `tls-connect`'s detail must name your address, the leaf expiry and `TLSv1.3`/`TLSv1.2`.
   - `warn` and `skip` do not fail the run (`oci`, `engine`, `assets`, `providers` are routinely one of those on a
     laptop): record them, do not chase them.
   - Any `fail` makes the command exit **7** with the message
     `N doctor check(s) failed: <ids>` and the full check set under `error.details.checks`
     (`internal/cli/cmd_doctor.go:24-36,77-93`, `internal/cli/exit.go:71-96`). A `dns` failure with remedy
     "mDNS names are resolved by the device platform, not here" is expected for a `.local` `public_url`: for S-04
     either serve a unicast name/IP, or record the `dns: fail` line and the device-side reachability you measured
     instead of claiming the check passed.
   This LAN setup has not been executed by the documentation pass that fixed
   `M9-003`; the commands above are the supported form, not recorded evidence. Do not mark this gate satisfied
   until the owner runs it on a test host and records the observed results. To give the CLI a session against that
   origin, follow the documented first-run order (see `docs/AGENT-WORKFLOW.md`): start the server once, capture the
   one-time `Token:` line it prints, stop it, set the admin password
   (`smush admin set-password --username admin` — it takes the instance lock, so the server must be down), restart
   it, then redeem the bootstrap token and reuse the stored token afterwards:
   ```bash
   printf '%s\n' "$BOOTSTRAP_TOKEN" \
     | smush login --server https://<LAN_HOST>:8443 --bootstrap
   printf '%s\n' "$(cat "$SMUSH_HOME/config/admin-token")" \
     | smush login --server https://<LAN_HOST>:8443 --token-stdin
   ```
3. **QR pairing (`AC-22`)** — sign in to the console over HTTPS, open **Pair a device** (`https://<LAN_HOST>:8443/#/devices/pair`,
   `0322a80`), which renders `GET /api/v1/admin/pairing/qr` (admin-scoped; the server refuses a non-https
   `public_url`, and the `spki` field is absent when TLS is not configured). The QR carries
   `smush://pair?v=1&url=…&spki=…` — discovery URL plus leaf SPKI pin only, no long-lived credential. In the iPhone
   app use **Scan QR** (or paste the link into **Paste pairing link** → **Apply Pairing Link**, the fallback path),
   confirm the `Server Cert SPKI:` value the device shows equals the pin from step 1, then approve the device from
   the console **Devices** page (`Pending enrollments` → Approve) or on the server host:
   ```bash
   smush pair "<phrase shown by the device>"
   ```
   Expected console state after approval (`docs/STATUS.md` `AC-22` records exactly this): the **Pending enrollments**
   table loses that row — with none left it reads `No pending enrollments.` — and the **Devices** table gains a row
   whose Label is the device's own label: Apple hosts send `iPhone` / `Apple Watch`
   (`clients/apple/Packages/SmushCore/Sources/SmushCore/HostShellView.swift:951-952`), the Android host sends
   `ro.product.model` (`clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:542`); platform
   `ios`/`watchos`/`android`, status `active`. On the device the Apple host's **Status** section changes from
   `Verify phrase and server certificate fingerprint, polling…` (the hint
   `Run: smush pair <phrase> or approve in the console` is the server's own `verificationHint`,
   `internal/pairing/pairing.go:71-72`) to `Paired: https://<LAN_HOST>:8443`; the Android host prints
   `Paired successfully` under the button.
   In the CLI, `smush pair` replies with the approved enrollment (pretty JSON with `id`, `label`, `platform`,
   `fingerprint`, `expiresAt`), and `smush devices list --json` now returns that device with an `id`, `status:
   "active"` and a `lastSeenAt` that advances as the device talks (written at most once per minute,
   `internal/devices/devices.go:102,171-184`).
   **Stale-phrase check (run it, it is part of `AC-22`).** Enrollments expire after 5 minutes
   (`internal/pairing/pairing.go:47-48`) and the console counts the time down in the **Expires in** column. Let a
   phrase lapse without approving it, then run `smush pair "<that phrase>"`: expect
   `NOT_FOUND: no pending enrollment matches this phrase` and exit status **5** (expired rows are excluded from the
   phrase lookup, `internal/pairing/pairing.go:736`; `internal/cli/exit.go:71-96`), with the device's own status
   line reading `Enrollment expired; try again` on Apple
   (`clients/apple/Packages/SmushCore/Sources/SmushCore/HostShellView.swift:1010-1011`) and
   `Pairing expired. Start again.` on Android (`MainActivity.kt:568`). Approving the same phrase twice must fail the
   same way, and denying from the console (**Deny**, confirm dialog) must leave the device unpaired.
   Record iPhone model, iOS version, watch model, watchOS version, the pin as the device reported it, whether the
   pin matched, and any refusal (`pair-server-spki` / `pair-link-error` text; the Android refusal text is
   `Server certificate does not match the paired server`, `PairingLink.kt:29`). The watch stays phrase-only: the
   **QR Pairing** section (Scan QR / Paste pairing link) is built only for the phone profile
   (`HostShellView.swift:1981-2018`), so on the Watch you enter the server URL and the optional
   `Server SPKI sha256 (optional)` field by hand and press **Start Pairing**. No physical QR pairing evidence exists
   yet, so `AC-22` and `NATIVE-002` owner evidence stay open.
4. Deploy the release examples to both devices and confirm the console agrees:
   ```bash
   smush devices list --json
   smush deploy examples/hello --device <device-id> --json
   smush deploy examples/counter --device <device-id> --json
   smush deploy status dev.smush.example.counter --device <device-id> --json
   smush apps inspect dev.smush.example.counter --json
   ```
   Expected per deploy (text mode): `deployed generation N to 1 device(s) (bundle <bytes>, <pct>% of the <limit>
   limit)`; with `--json` the same record carries `generation`, `deployments[]` and `size`. `smush deploy status`
   returns one row per (device, app) with `sequence` (the anti-replay counter, strictly increasing),
   `desiredGeneration`, `observedGeneration` and `status` (`queued` → `downloading` → `activating` → `healthy`, or
   `failed`/`blocked`/`rolled_back`; every value but `queued` is the device's own ack —
   `internal/releases/deploy.go:18-51`). Nothing reaches the device until it syncs: press the host menu
   (**Sync Now** on Apple, **Sync now** on Android) and wait for the row to read `healthy` with
   `observedGeneration == desiredGeneration`; the console shows the same pair on the device detail page.
   (`AC-04`: `dev.smush.example.hello`, `dev.smush.example.counter` and `dev.smush.example.idea-inbox` are the app
   ids in `examples/*/smush.toml`; the same signed generation goes to all three hosts.)

   **Storage-schema downgrade: the G-02 operator gate.** If the release you are deploying lowers an app's storage
   schema version for that (device, app), the server refuses the deployment — CLI **or** console, deploy **or**
   rollback — with `409 CONFLICT` whose `details.reason` is `migration_approval_required`, naming the device and both
   schema versions under `details.migrations` (`internal/releases/deploy.go:214-223`; the refusal and the
   `approveMigration` request field are documented in the shipped openapi since `f6c87df`). The CLI exits **6**
   (conflict; `--json` stdout unchanged) and prints on stderr
   `deployment needs your approval: it migrates app storage from schema version X down to Y, which can lose data.`
   followed by `Take a backup of the server data first, then re-run the same command with --approve-migration.`
   (`internal/cli/cmd_deploy.go:190-201`, `2fb98c2`; since `5a863f9` the echoed versions are decimal-only, a
   compromised server cannot steer terminal text). The operator route, in order: **back up the server data first**
   (this is the whole reason the gate exists — §6/§7 store evidence shows what an interrupted migration can cost),
   then either re-run the identical command with `--approve-migration` — it needs `--device <id>` or `--all`, because
   the approval is per deployment and a flag that would approve nothing is refused as a usage error, exit 2
   (`abb0792`) — or, in the console, approve from the **Storage migration approval required** panel that the app's
   detail page renders in place of the bare conflict banner (`web/src/components/MigrationApproval.tsx`, `2fb98c2`): it names both
   versions and offers **Cancel** (sends nothing) or **Approve migration and deploy** (resends the frozen request
   with `approveMigration: true`, deploy and rollback alike, pinned by `web/e2e/migration-approval.spec.ts`,
   `5f1c011`). Each approval writes one `deployment.migration_approved` audit row whose context names the device
   (`5a863f9`). Nothing is deployed while the refusal stands, so this step never half-applies.
5. Verify on the devices and record each result. Name the controls exactly as the app renders them, so an Apple run
   and an Android run can be compared:
   - **Counter (`dev.smush.example.counter`)** — a `Text` with `testId: 'count'` showing the number and a
     `Button` labelled **Increment** (`testId: 'increment'`, `examples/counter/src/main.ts:22-23`). Press
     **Increment** on the Watch, on the iPhone and on Android, and compare the three `count` values. For the browser
     number, open a preview session on the same generation and read its count after pressing the same number of
     times:
     ```bash
     smush preview start dev.smush.example.counter --profile watch    # prints session id + console URL
     smush preview start dev.smush.example.counter --profile iphone
     make e2e-preview                                                 # scripted preview drive, screenshots in .work-e2e-preview/
     ```
     Expected: each host's `count` rises by exactly the presses made on that host and survives a host-app restart
     (the value lives in that device's own `storage.local`, so a fresh install starts at 0 and two devices are
     expected to differ once you have pressed a different number of times on each — parity means "each device's own
     value + my presses", not "one shared number"). Record the four numbers and the restart value, not "matches".
   - **Hello (`dev.smush.example.hello`)** has no interactive control at all: it renders **Hello from Smush** and a
     `Platform: <platform>` line (`examples/hello/src/main.ts:15-17`). The `Platform:` value is the on-device engine
     proof (`P-03`): it must read `watchos` on the Watch, `ios` on the iPhone and `android` on Android — the host
     reports its own platform (`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:46-54`,
     `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:320` (`AndroidDeviceInfo.PLATFORM`, emitted at
     `:338`)). Anything else (or a blank screen) is a
     failure of on-device execution, not a cosmetic difference.
   - Watch connectivity with the iPhone nearby, then independently over Watch Wi-Fi (`AC-05`). Precondition to
     record before you claim the second half: the Watch must be able to reach the LAN origin by itself — this
     checklist makes no claim about which models/versions expose a network picker, so write down what your
     watchOS build actually offered (joined SSID name, or "no Wi-Fi picker; relied on the paired iPhone"). The
     server-side proof that the *Watch* (not the phone) talked to the server is `smush devices list --json` for the
     Watch's own `id`: its `lastSeenAt` must advance during the trial while the iPhone is off, and a
     `smush deploy examples/counter --device <watch-id>` issued in that state must ack a new `sequence` on the
     Watch's own deployment row.
     Record routing, VLAN/relay limitations and what failed when the iPhone was unavailable.
   - Offline durability: kill the server (or airplane-mode the phone), keep interacting, restart, and confirm the
     queued work replayed exactly once (`AC-11` client half). Use **Idea Inbox** for this, not Counter: Counter only
     writes device-local `storage.local` (`internal/permissions/capabilities/storage.json` — every `storage.*`
     method is `location: device`), so the server can never see its increments. Idea Inbox enqueues
     `jobs.submit` durably (`examples/idea-inbox/src/main.tsx:123-128`) and one job per capture must appear on the
     console **Backends & jobs** page (`/#/jobs`). See [§6](#6-android-outbox-power-loss-durability-native-013)/
     [§7](#7-apple-outbox-power-loss-durability-native-013) for the power-loss half of the same gate.
   - Launcher and recovery on Apple (`AC-08`, `P-12`): with the server stopped, open the host from its icon and
     confirm the ⓢ trusted menu still opens and the cached app list still renders (the native list, titled **Apps**,
     or `No installed apps`), and that a cached app launches offline. Then **Menu** → **Safe Mode** and confirm
     opening an app is refused with `Cannot open apps in Safe Mode` (`HostShellView.swift:1448`), that the menu
     button now reads **Exit Safe Mode** (`HostShellView.swift:1722-1730`, id `menu-safe-mode`), and that remote
     debugging is dead in that state (`UNAVAILABLE: Remote debugging is disabled in Safe Mode`,
     `DebugSessionClient.swift:756`; the same refusal is returned at `:1164` and `:1192`). Recovery must not depend
     on the server or on app UI.
   - Capture flow: run [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) on this pairing.
   - Debug session: run [§5](#5-physical-device-debug-session-and-screenshot-ac-23) on this pairing (`AC-23`).
6. Evidence to paste into the `AC-04` / `AC-05` / `AC-22` / `S-04` / `P-08` / `N-01` / `N-02` / `M3` rows of
   `docs/STATUS.md`: release SHA, server command line, `public_url`, certificate issuer/SAN and the SPKI pin,
   `smush doctor network --json` output **with its exit status and the S-04 verdict line** (`S-04: doctor network
   exit 0, health/tls-connect/listen/port/interfaces ok`), device models + OS versions, pairing route used (QR scan
   vs paste vs phrase) and the enrollment **label** the console showed, pin match/mismatch plus the stale-phrase
   refusal line and its exit status, device ids and `lastSeenAt` values from `smush devices list --json`, deployed
   generations + deployment sequences and ack status from `smush deploy status`, the Hello `Platform:` line per host,
   counter values before/after on each host and in the preview, the offline/online routing
   observations, and the §4/§5 blocks. Still no signing material, no tokens, no personal data.

### 3. Android Signed Release APK (Local Keystore — Never Commit Keys)
`clients/android/app/src/main/res/xml/network_security_config.xml` enforces `cleartextTrafficPermitted="false"` and
the manifest sets `usesCleartextTraffic="false"`. The config declares no `<trust-anchors>` override, so a
user-installed CA is **not** trusted by the release build: the release-APK LAN test therefore depends on the
leaf SPKI pin that comes from the pairing QR (ADR-0015) against a certificate the platform trust store also
accepts, or on a CA installed in the system trust store (rooted device). Record whichever you used and the exact
failure text if the handshake is refused — do not weaken the config to make the step pass. Keep keystores outside
the repository directory.

1. Record the release SHA you are building (`git rev-parse HEAD`) and the installed Android SDK packages. Take the
   version list from the **pinned** sdkmanager — `"$ANDROID_HOME/cmdline-tools/24.0/bin/sdkmanager"
   --list_installed` — because since `c942465` that is what both `android.yml` jobs install and call (the commit is
   still local — see the CI snapshot, so no CI run has used it yet):
   `scripts/install-android-sdk.sh` downloads the exact `cmdline-tools;24.0` archive and refuses to execute it unless
   the size, the metadata sha1 and the script's sha256 pin all match (both Android jobs call it: `android.yml:38`
   and `:111`), so the image's floating `cmdline-tools/latest` alias (ubuntu-24.04's README records 12.0, the repo
   currently serves 24.0, ubuntu-26.04 would ship 20.0) is deliberately **not** the install path any more; match that
   or record the difference. CI installs `platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`,
   `cmake;4.1.2` and uses Java 21 (`android.yml:38`, `:31`); the Gradle-side pins to record alongside are AGP 9.5.3,
   the Gradle 9.9.3 wrapper (with its `distributionSha256Sum`), Kotlin 2.5.0, Compose BOM 2026.12.00 and
   `compileSdk 37.1`/`targetSdk 37` — all of them verified current-stable, OSV-clean and listed with sources in
   `docs/research/android-toolchain-2026-12-05.md` (`b2b5114`).
2. Create or locate your local keystore outside the repo:
   ```bash
   keytool -genkeypair -v -keystore ~/.smush/android-release.jks \
     -keyalg RSA -keysize 2048 -validity 10000 -alias smush-release
   ```
3. Fetch QuickJS-NG and build the release APK (no signing config exists in `clients/android/app/build.gradle.kts`,
   so the output is the unsigned artifact):
   ```bash
   ./scripts/fetch-quickjs.sh
   (cd clients/android && ./gradlew :app:assembleRelease)
   ```
4. Sign and align the APK locally with the pinned build-tools (37.0.0, matching
   `buildToolsVersion = "37.0.0"`):
   ```bash
   "$ANDROID_HOME/build-tools/37.0.0/zipalign" -v -p 4 \
     clients/android/app/build/outputs/apk/release/app-release-unsigned.apk \
     /tmp/smush-app-aligned.apk

   "$ANDROID_HOME/build-tools/37.0.0/apksigner" sign \
     --ks ~/.smush/android-release.jks \
     --ks-key-alias smush-release \
     --out /tmp/smush-app-release-signed.apk \
     /tmp/smush-app-aligned.apk

   "$ANDROID_HOME/build-tools/37.0.0/apksigner" verify --print-certs \
     /tmp/smush-app-release-signed.apk
   ```
5. Install on your own physical device (local install only, never Play Store upload — P-18):
   ```bash
   adb devices
   adb install -r /tmp/smush-app-release-signed.apk
   ```
6. Pair over LAN HTTPS: press **Menu** → **Pair server**, then paste the `smush://pair?v=1&url=…&spki=…` link
   from the console **Pair a device** page (§2 step 3) into the field labelled **HTTPS server URL** and press
   **Start pairing** (`clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:285,518-526`).
   There is no `smush://` intent filter in `clients/android/app/src/main/AndroidManifest.xml`, so
   tapping the link does nothing on this host — pasting is the only route, and the parser also accepts a bare HTTPS
   URL, which pairs with **no** pin (`PairingLink.kt:43`, documented at `:34-38`); that is a finding to record, not a shortcut.
   Expected on-screen: `Phrase: <four words>` (`pairing.PhraseWords = 4`,
   `internal/pairing/words.go:24-25`), `Fingerprint: <first 16 thumbprint chars in 4-groups>`,
   `Approve this device on the server.`; then `Paired successfully`, or the exact refusal
   (`Pairing expired. Start again.`, `Pairing failed: <code>`,
   `Server certificate does not match the paired server`). Approve the phrase
   (`smush pair "<phrase>"`, or Approve on the console **Devices** page — the pending row's label is the device
   model, `MainActivity.kt:542`), then deploy:
   ```bash
   smush devices list --json
   smush deploy examples/hello --device <device-id> --json
   smush deploy examples/counter --device <device-id> --json
   smush deploy examples/counter-react --device <device-id> --json
   ```
   For the on-device observation and the expected deploy/ack lines, follow §2 steps 4–5 (same controls, same
   expected `Platform: android` line from Hello). Press **Menu** → **Sync** → **Sync now** first if the app list
   stays empty.
7. Verify and record:
   - Counter state matches the Apple devices and the preview (`AC-04`): press **Increment**, read the `count` text.
     Deploy `dev.smush.example.counter-react` too — it is the React twin of the raw-TypeScript counter with the same
     `testId`s and the same `storage.local` key name (`examples/counter-react/src/main.tsx:8,44-47`). `storage.local`
     is app-scoped (`…/apps/<appId>/storage.sqlite`, `CapabilityBroker.swift:2037-2046,2048-2052`), so the two app
     ids hold independent numbers: parity here means the same **behaviour** — N presses raise each app's own count by
     N, both survive a host-app restart, and the React build's `status` error line stays empty — not the same number.
     That pair is the on-device engine-parity observation for `P-17`.
   - Force-stop the app mid-action (`adb shell am force-stop com.smush.app`), relaunch with the server unreachable,
     restore connectivity, and confirm the queued work replayed exactly once (`AC-11` client half). Queue it through
     Idea Inbox (§2 step 5): Counter's `storage.local` writes never reach the server, so a Counter-only run proves
     nothing here.
   - Launcher and recovery (`AC-08`, `P-12`): with the server stopped, open the app from the icon and confirm the
     trusted menu still opens (**Apps**, **Safe mode**, **Pair server**, **Sync**, **Wipe app data**,
     **Diagnostics**, **Version**), that **Apps** lists the installed apps from cache (or `No installed apps`), and
     that a cached app still launches offline. The home-screen tile is now the app's own adaptive Smush icon — an
     adaptive vector icon was added in `50b8e10` (`android:icon="@mipmap/ic_launcher"`,
     `clients/android/app/src/main/res/mipmap-anydpi/ic_launcher.xml`), closing lint
     `MissingApplicationIcon`; record which icon the launcher actually renders (a system-default tile means the
     install predates that commit). Then enter **Safe mode** and confirm opening an app is refused with
     `Cannot open apps in Safe Mode` (`MainActivity.kt:219`, Apple `HostShellView.swift:1448`) and that the menu
     itself stays reachable — recovery must not depend on the server or on app UI.
   - Run [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) (Android dictation/recording
     branch) and [§5](#5-physical-device-debug-session-and-screenshot-ac-23) (`AC-23`), and note any SDK/API
     restriction you hit.
8. Evidence to paste into the `AC-04` / `P-08` / `N-03` / `M6` rows of `docs/STATUS.md`: release SHA, device model
   (`adb shell getprop ro.product.model`) and `ro.build.version.release`/`sdk`, keystore path + key alias (never the
   keystore contents), `apksigner verify --print-certs` output, APK SHA-256
   (`sha256sum /tmp/smush-app-release-signed.apk`), install command output, pin source and match result, the exact
   pairing text the device printed (phrase line + refusal line), the `Platform: android` line from Hello, deployed
   generations + ack `status`/`sequence`, the counter-react parity numbers, the offline launcher/safe-mode
   observations, offline outbox results and the exact error text for anything that failed.

### 4. Watch capture and dictation measurement (`AC-10`, `AC-21`, `V-01`, `V-02`)
The sheet to fill in is `docs/hardware/watch-capture.md` (owner edits it in the same commit as the `STATUS.md`
update): it has the run header, the per-trial table, the offline block, the Android branch and the two latency
methods, all as empty fields. Nothing has been measured on real hardware; simulator, emulator and
`make e2e-preview` results must never be entered there.

1. Complete §1 and §2 first (signed Watch build installed, paired over LAN HTTPS), then deploy the capture app, give
   it its grants, and confirm it opens to the **Capture idea** button with the status line reading `Ready`:
   ```bash
   smush deploy examples/idea-inbox --device <watch-or-iphone-device-id> --json
   ```
   In the console open **Permissions** (`/#/permissions`), **Create grant** for this app, and allow
   `voice`, `storage.db`, `outbox` and `jobs.submit` — the grant names behind the four strings the manifest declares,
   `capabilities = ["storage.db", "voice.dictate", "outbox", "jobs.submit"]` (`examples/idea-inbox/smush.toml:10`;
   `voice.dictate` needs the `voice` grant, `internal/permissions/capabilities/voice.json:8`, which is what the
   **Grants** table lists);
   the **Grants** table must then show them with decision `allow`. Press the host menu's **Sync Now** (Apple) /
   **Sync** → **Sync now** (Android) so the device caches it, and open it from the app list. The button is
   `testId: 'capture'`, label **Capture idea**, and the status line is `testId: 'status'`
   (`examples/idea-inbox/src/main.tsx:78-84`); expected states are `Loading` → `Ready`, then `Dictating…` and finally
   `Saved; submitted` (server reachable) or `Saved; queued` (offline), `Cancelled`, `Nothing heard`,
   `Not saved: CODE` or `Saved; sync failed: CODE` (`examples/idea-inbox/src/main.tsx:9-13`). If the entry point fires
   while the app is not installed, the Watch host shows **Idea Inbox is not installed**
   (`clients/apple/Watch/SmushWatchApp.swift:16-21`) — that prompt is evidence too, record it.
2. Choose and record the entry point. `AC-21` says "complication **or** supported shortcut", and this checkout ships
   no complication: `grep -rl 'WidgetKit\|WidgetExtension' clients/apple` prints nothing, so the only capture entry
   point is the App Intent / App Shortcut **Capture idea** (`clients/apple/Watch/CaptureIntent.swift:14-33`,
   `smush://capture`, `9539ce6`). Measure the shortcut route and write that decision into the sheet's
   *Complication branch* block. In Shortcuts on the Watch or the paired iPhone, find Smush's **Capture idea** action
   and add it to the Smart Stack, or assign it to the Action button on a supported Watch; availability and setup
   depend on model and watchOS version, so record what your device actually offered (including "not offered").
3. Run at least five trials from a wrist-down, asleep display: raise wrist → invoke the shortcut → reach text
   entry or dictation. Count every tap or button press, including opening the Smart Stack and starting capture, and
   record the route and the tap count per trial (spec V-02 targets ≤2 intentional actions — report the real number,
   never the target). For the delay, use the two methods named in the sheet, both of which are reproducible after
   the fact: **wake-to-capture** from a ≥60 fps recording (frames ÷ frame rate), and **capture-to-server** from the
   server host's own clock at press time minus the job's server-stamped `createdAt`. Write down which you used, the
   frame rate or the clock source, and the file's SHA-256 if you used video. A stopwatch number is acceptable only
   if you label it as a stopwatch number.
4. Record the capture path and its consent state (`V-01`: dictation and recorded-audio upload are different paths).
   The path is whatever `voice.dictate` reports in its `source` field (`native|remote|typed`,
   `internal/permissions/capabilities/voice.json`), and the shipped hosts differ today: the Apple host presents a
   text-entry sheet and always answers `typed` (`HostShellView.swift:1573-1587`,
   `CapabilityBroker.swift:1495`), while the Android host runs the system recognizer and answers `native`
   (`AndroidHostUI.kt:513-528`, `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:655-665`).
   `examples/idea-inbox` calls only `voice.dictate`, so with the shipped example no audio ever reaches an STT provider
   (`voice.record` + `voice.transcribe` is the remote path, `packages/sdk/src/facades.ts:138-140`; its consent is
   `ai-provider`). If you test the remote leg with another app, configure the endpoint first on the console
   **Connections & providers** page (`/#/connections`) under **Add provider**: Kind `stt`, Driver `openai`
   (Base URL required) or `fake` (returns fixed text, no network), plus Model, optional Credential alias and
   Timeout; the **Providers** table (caption "AI and speech providers") must list the alias, and
   `smush doctor network --json` reports the `providers` check as ok/`N configured …; every base URL answered`.
   The opt-in real-endpoint check is separate and owner-only: `docs/PROVIDERS-LIVE-TEST.md`
   (`SMUSH_LIVE_PROVIDER=1`, `SMUSH_LIVE_STT_URL=…`). Record the microphone prompt outcome and, for a remote
   transcription, the explicit consent you gave.
5. Capture one idea online, then one with the server unreachable (airplane mode or stop the server), and confirm
   exactly one effect per capture on the **server**. Count jobs, not logs: open the console **Backends & jobs** page
   (`/#/jobs`, App = Idea Inbox, Kind `research`) or call the same endpoint the page reads
   (`GET /api/v1/apps/dev.smush.example.idea-inbox/jobs`) and compare `Created` with your press time. The offline
   capture must show `Saved; queued` on the device and then produce exactly one job when connectivity returns — the
   idempotency key is the idea's own id (`examples/idea-inbox/src/main.tsx:123-128`), so a replay cannot duplicate
   it. `smush logs --app dev.smush.example.idea-inbox --device <id> --json` is **not** the way to count here: no
   native host uploads app logs to `POST /device/logs` today (only `internal/obs` tests call it), so the expected
   result on a physical device is an empty page — record that as the observed gap rather than as a failed capture.
   On Android, repeat steps 3–5 with the system speech recognizer where supported and the recorder fallback, and
   record which path your device took and the refusal text if it fell back.
6. Evidence to paste into the `AC-10` / `AC-21` / `V-01` / `V-02` / `M5` rows of `docs/STATUS.md` (and the Run block
   of `docs/hardware/watch-capture.md`): release SHA, watch model + watchOS version (and Android model + API level
   for the Android branch), the entry-point decision line from the sheet's complication block, the four grants in
   force, per-trial route / tap count / wake-to-capture ms / capture-to-server ms with the method named, the
   `voice.dictate` source per trial, the app's own status text per trial, online vs offline job counts with the
   job ids, the STT provider alias + driver or `none configured`, and the consent state.

### 5. Physical-device debug session and screenshot (`AC-23`)
Server-side debug sessions are tested (`internal/debugsess`, `DebugSessionClientTests` on the iOS simulator); no
authorized physical-device evidence exists. The `dev` scope is required and sessions expire.

1. With the device paired and online (§2 or §3), start a session and keep its id:
   ```bash
   smush debug start --app <deployed-app-id> --device <device-id> --ttl 15m --json
   ```
   Expected: the session id on stdout (text mode) or `id`/`appId`/`deviceId`/`status`/`createdAt`/`expiresAt` with
   `--json` (`internal/debugsess/debug.go:39-46,109`).
   `--app`, `--device` and a whole-second TTL from 1 s to 1 h are required; anything else fails locally with
   `INVALID_ARGUMENT: app, device and a whole-second TTL up to one hour are required` and exit 2
   (`internal/cli/cmd_debug.go:34-54`, `internal/cli/exit.go:71-96`). The server applies the same bound (`ttlSeconds` 1…3600, default 900 —
   `internal/debugsess/debug.go:64-76`).
   (The console **Devices** page offers the same controls: select the device, pick **TTL** — 5 / 15 / 60 minutes —
   and press **Start debug session**; while a session is live the device panel shows a `Debug session active` pill
   with an **Expires in** countdown and a **Close** button, and that pill is the second observer for step 4.)
   Remote debugging must also be switched on **on the device**, or nothing polls the session: the CLI sits until its
   `--wait` deadline and reports `TIMEOUT` (exit 8), and in Safe mode the device answers `UNAVAILABLE` instead.
   Apple — ⓢ trusted menu (accessibility label **Smush Trusted Menu**) → **Developer** → **Remote debugging**
   (`HostShellView.swift:1545-1553,1753-1766`; the toggle is disabled while unpaired or in Safe mode, and the
   **Diagnostics** sheet echoes the state as `Remote Debugging: On|Off`, `HostShellView.swift:2137`);
   Android — **Menu** → **Remote debugging** (`MainActivity.kt:299`).
2. Queue a screenshot and save it (the CLI posts the command and polls for the device's result):
   ```bash
   smush debug list
   mkdir -p .work-ac23   # the CLI writes the PNG over a temp file in this directory; it never creates it
   smush debug command <session-id> screenshot --output .work-ac23/ac23-screenshot.png --wait 30s
   smush debug command <session-id> snapshot --json
   smush debug command <session-id> tap --args-json '{"ref":"e3"}'
   ```
   Valid `kind` values are `snapshot`, `tap`, `input`, `scroll`, `wait`, `screenshot`, `inspect`, `logs`, checked
   client-side before any request (`internal/cli/cmd_debug.go:23,93-101`); `tap`/`input` resolve the `ref` from the
   preceding `snapshot` (`DebugSessionClient.swift:563` dispatches `case "tap"`, `:778-795` reads `activeRefs[ref]`
   and refuses a stale one with `ref is stale or belongs to another app; take a new snapshot`,
   `DebugSessionClient.kt:543`). `--wait` bounds the whole
   exchange and must be 1 ms…10 m (default 30 s); overrunning it is
   `TIMEOUT: command <id> did not finish within --wait 30s (last status "pending")`, exit 8
   (`internal/cli/cmd_debug.go:96,148-160`, `internal/cli/exit.go:71-96`). `--output` is accepted only for `screenshot`.
   `smush debug list` prints tab-separated `id  appId  deviceId  expiresAt  status` rows. A finished `screenshot`
   with `--output` prints `screenshot <path> <bytes> bytes <W>x<H>` and then the result view; that line is the
   dimension evidence for step 3, and the file lands with 0600 mode (`internal/cli/cmd_debug.go:231-237,243-266`).
3. Record whether the screenshot was app-owned (never a system/other-app surface), whether the session closed when
   the app was backgrounded, and every SDK/platform restriction that blocked a command; `AC-23` is explicitly
   "if the SDK permits", so a documented refusal is valid evidence and a silent skip is not. On Android the PNG is a
   real `PixelCopy` of the app window; on Apple it is a **re-render of the app's own UI tree** at the profile
   viewport (`DebugSessionClient.swift:87-135`), so the expected size is 396×484 px on the Watch profile
   (198×242 @2×) and 780×1688 px on the iPhone profile (390×844 @2×) — smaller only if the PNG exceeded the
   1.45 MB envelope limit and was downscaled — and the result payload reports `bytes`, `width`, `height`,
   `mimeType`. Record those numbers: they prove which path produced the image.
4. **Apple physical-device sub-steps** (in addition to steps 1–3):
   - Indicator to observe: while remote debugging is on and the device is paired, the host shows an orange bar
     reading **Remote debugging on** with an `ant.fill` symbol above the app surface, accessibility identifier
     `remote-debugging-banner` (`HostShellView.swift:1523-1525,2221-2237`). It is the Apple counterpart of the
     Android `debug-session-active` banner: record that it appears when you flip the toggle and disappears when you
     flip it off or enter Safe mode.
   - Background close: send the app to the background, confirm the banner disappears, then issue a command and record
     `UNAVAILABLE: Debug session closed for background`; the client's own diagnostics line is
     **Debug session closed for background; start a new session to resume remote debugging**
     (`DebugSessionClient.swift:512-513,536-543`). Return to the foreground and confirm the session does **not**
     silently reopen for the same server (`DebugSessionClient.swift:484-503`) — only an explicit toggle press
     reopens it (`HostShellView.swift:476-492`). That is the Apple twin of the Android check in step 5 and the
     `open:` item on the `AC-23` row asks for exactly this on-device observation.
   - **TTL expiry check**: start a second session with `--ttl 60s`, wait past 60 s, then run
     `smush debug command <session-id> snapshot --wait 2s`. Expect
     `NOT_FOUND: session not found`, exit 5 (`internal/debugsess/debug.go:49-55`, `internal/cli/exit.go:71-96`) —
     the same answer comes from a second `smush debug stop`. Note the honest quirk while recording it:
     `smush debug list` still shows the row (status `active`) with an `expiresAt` in the past, because expiry is
     enforced by the query, not by a status rewrite; only `smush debug stop` on a live session flips it to
     `revoked` (`internal/debugsess/debug.go:143-146`) and prints `Debug session closed`. The console pill must have
     vanished before you call the command expired.
   - **Watch branch**: the Watch host runs the same shared controller (`SmushHostController(profile: .watch)`), so
     the **Developer** → **Remote debugging** toggle, the orange banner, the background-close rule and the
     `screenshot` re-render all exist there too — there is no watchOS gate in that code path. Two Watch-specific
     facts to record: the Watch cannot scan the QR (pair it by hand as in §2 step 3), and its screenshot must come
     back at the 198×242 watch viewport, not the phone one. If watchOS refuses the menu, the toggle or any command
     on your device/watchOS version, record the refusal text verbatim — `AC-23` accepts a documented refusal and
     this is the branch where "if the SDK permits" is most likely to bite.
5. **Android physical-device sub-steps** (in addition to steps 1–4 above):
   - Confirm remote debugging is disabled by default (`Menu` → `Remote debugging` is off and no indicator banner is
     shown), and verify that **Safe mode** disables the toggle and hides the banner (`debug-session-active`).
   - Enable `Menu` → `Remote debugging` and record that the orange `Remote debugging on` banner appears above the
     app surface while the session is active, and disappears when toggled off.
   - Issue `snapshot`, `tap`, `screenshot`, and `logs` commands against a deployed app and confirm the `PixelCopy`
     PNG captures only the app surface (excluding the `Menu` bar, other apps, and system status/navigation bars).
   - Background the app (`Home` or `Recents`), verify queued/in-flight commands are refused with `UNAVAILABLE`, and
     confirm returning to the foreground does **not** silently resume the session until the user toggles it again
     (or pairs with a different server).
   - Record platform-boundary findings explicitly: confirm whether an open `Modal` (`Dialog` window) was absent from
     the activity-window `PixelCopy` capture (expected first-cut limitation), and whether `FLAG_SECURE` or a
     managed-profile `DevicePolicyManager.setScreenCaptureDisabled` policy blocked capture with `UNAVAILABLE`.
6. Close the session with `smush debug stop <session-id>` (expected output: `Debug session closed`, and the row
   flips to `revoked` in `smush debug list`). Evidence to paste into the `AC-23` rows of `docs/STATUS.md`: release
   SHA, device model + OS (Watch, iPhone and Android each need their own block), app id + deployed
   generation, session id + TTL, each command kind issued with its status and latency, the screenshot's SHA-256,
   its reported `width`/`height` and where it was saved (do not attach screenshots containing personal data), the
   banner/toggle observations on-device, the background-close refusal text, the expired-session refusal line with its
   exit status, and the permission/modal/`FLAG_SECURE`/device-policy findings observed.

### 6. Android outbox power-loss durability (`NATIVE-013`)
The automated gates prove less than this step and none of them is a power cut: `OutboxInFlightKillTest` and
`OutboxProcessDeathTest` are force-stops, `OutboxDurabilityTest` only reads back `PRAGMA journal_mode` = wal,
`synchronous` = FULL and `integrity_check` = ok, and `OutboxServerRestartTest` restarts the server as a real child
process (`fd46fcb` — RR16-001's objection to the earlier in-process version is closed; the test now POSTs
`/__testserver/restart` and polls until `childPid()` differs,
`clients/android/core/src/test/kotlin/com/smush/core/OutboxServerRestartTest.kt:111-156`, verdict in the `NATIVE-013`
register row of `docs/THREAT-MODEL.md`) — which still is not a power cut. WAL + `synchronous=FULL` in
`clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt:63-64` is the configuration this step is meant
to stress-test, not evidence that it survives a cut. Nothing below has been executed and no result is claimed here;
run it on your own physical device and never enter an emulator result.

1. Complete [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) first (release APK installed on the
   device, paired over LAN HTTPS, examples deployed). Record the release SHA (`git rev-parse HEAD`) and the device:
   ```bash
   adb shell getprop ro.product.model
   adb shell getprop ro.build.version.release   # Android version
   adb shell getprop ro.build.version.sdk
   ```
2. Decide in advance how you will cut power on this model and write it down: pull the battery (only possible with a
   removable back), or force a hardware power-off by holding Power + Volume Down (on some devices Power + Volume Up)
   for 10–30 s until the screen dies with no boot animation. Sealed devices have no battery to pull, so the held-key
   power-off is the closest available equivalent — record which you used, because a forced power-off is a weaker
   claim than a battery pull while a write is in flight.
3. Build an offline backlog: take the device offline (airplane mode, or stop the server). The queued unit of work
   must be something the server can see, so use **Idea Inbox** (`dev.smush.example.idea-inbox`): each capture
   inserts a local row and enqueues one durable `jobs.submit` outbox entry keyed by that row's id
   (`examples/idea-inbox/src/main.tsx:123-128`), and the app's own status line reads `Saved; queued` while it is
   offline — that text is your on-device proof the entry is durable. Perform at least five captures one at a time,
   waiting for `Saved; queued` each time, and write down the expected result (for example: 5 offline captures →
   expect exactly 5 `research` jobs after replay, none duplicated). Then press **Increment** a few times in
   `dev.smush.example.counter` and write that number down as the negative control: Counter only writes device-local
   `storage.local` (`internal/permissions/capabilities/storage.json`), so its server-side effect is always zero, and
   a Counter action showing up on the server would be a finding, not a pass.
4. Cut power while a write is in flight: trigger one more Idea Inbox capture and perform the step-2 power-off within
   that same second. Confirm the device is really off — black screen, no charging animation or LED, and `adb devices`
   no longer lists it. Record the wall-clock time of the cut and which action was in flight.
5. Leave it off for at least two minutes, then boot normally (not Safe mode), unlock, and open Smush while the
   device is still offline. Record whether the app launched, whether any storage/DB error, retry banner or crash
   appeared, and what the app showed as pending.
6. Verify the outbox database. On a **debug** build you can check it directly (the release build is not debuggable,
   so `run-as` fails — record that you could not check it there rather than skipping the line):
   ```bash
   adb exec-out run-as com.smush.app ls databases
   for f in outbox.db outbox.db-wal outbox.db-shm; do
     adb exec-out run-as com.smush.app cat "databases/$f" > "/tmp/smush-outbox-after-powercut-$f" 2>/dev/null
   done
   sha256sum /tmp/smush-outbox-after-powercut-outbox.db*
   sqlite3 /tmp/smush-outbox-after-powercut-outbox.db \
     'PRAGMA integrity_check;' \
     'SELECT status, COUNT(*) FROM outbox GROUP BY status;'
   ```
   Copy the `-wal`/`-shm` sidecars too (they may not exist) and open the copy, so you are judging the recovered
   database rather than a truncated main file (schema: table `outbox` with `id, appId, serverId, accountId,
   generation, operation, payload, idem, target, createdAt, attempts, nextAttemptAt, status, lastError` —
   `clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt:9,18`). Expect `ok` and a pending-row
   count matching step 3, with one row per capture and a distinct `idem`:
   ```bash
   sqlite3 /tmp/smush-outbox-after-powercut-outbox.db \
     'SELECT operation, status, COUNT(*) FROM outbox GROUP BY operation, status;' \
     'SELECT COUNT(DISTINCT idem) FROM outbox;'
   ```
   A missing row
   whose action never reached the server is a lost action, and one replayed twice is a duplicate effect — record
   either as a failure of this gate.
7. Restore connectivity (airplane mode off / server back up), keep Smush in the foreground, and confirm the backlog
   replayed **exactly once**: one `research` job per step-3 capture, nothing missing or doubled. Read it from the
   console **Backends & jobs** page (`/#/jobs`, App = Idea Inbox, columns Kind / Status / Attempts / Created), which
   is the same `GET /api/v1/apps/dev.smush.example.idea-inbox/jobs` the page calls; `smush logs` is not an
   alternative here, because no native host uploads app logs today. The counter number from step 3 must have
   survived unchanged on the device (it is never mirrored to the server):
   ```bash
   smush apps inspect dev.smush.example.counter --json
   ```
8. Repeat steps 3–7 at least three times, moving the cut to just before, during and just after a capture. One
   pass is not the gate.
9. Evidence to paste into the `NATIVE-013` / `AC-11` / `N-03` / `M6` rows of `docs/STATUS.md`: release SHA, device
   model + Android version + SDK level, the power-cut method actually used, per attempt the in-flight action and cut
   time, boot result, any error text, the `PRAGMA integrity_check` output and outbox row counts, the server-side
   job counts from the console **Backends & jobs** page (job ids + `Created` times, never a `smush logs` line —
   that table stays empty from a physical host), and the pass/fail verdict per attempt. If you are not going to run
   this, do not leave it silently unexecuted: record an explicit acceptance — “NATIVE-013 power-loss durability:
   accepted owner gate, not executed” — in `docs/STATUS.md` and on the `NATIVE-013` row of `docs/THREAT-MODEL.md`,
   and leave the power-loss half of `AC-11` unchecked.

### 7. Apple outbox power-loss durability (`NATIVE-013`)
The Apple half of the same gate. The host app's outbox is the shared `CapabilityBroker` SQLite store
(`baseDirectory/outbox.sqlite`, `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1768`,
with `baseDirectory` = `…/Application Support/Smush`, same file :105-109;
class `SQLiteOutboxStore`, `OutboxStore.swift:211`) and has no integrity-check surface, so the evidence here is
behavioural: the app must open after the reboot and the server must show exactly one effect per queued action.
Simulator and Watch-simulator results do not count (`OutboxProcessKillTests` in CI is a simulator process kill, not a
power cut). Nothing below has been executed and no result is claimed.

1. Complete [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) and
   [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) first. Record the
   release SHA, iPhone model + iOS version (`Settings → General → About`, or `xcrun devicectl list devices`) and, for
   the Watch branch, watch model + watchOS version.
2. Look up and write down the forced power-off for your hardware — no iPhone or Watch has a removable battery, so a
   forced restart is the closest available equivalent and the record must say so: iPhone 8 and later, quickly press
   Volume Up, quickly press Volume Down, then hold Side until the Apple logo appears; iPhone 7 / 6s, hold Side +
   Volume Down; Apple Watch, hold Side + Digital Crown.
3. Take the device offline (iPhone: airplane mode, or stop the server), then perform at least five **Idea Inbox
   captures** in `dev.smush.example.idea-inbox`, one at a time, waiting for `Saved; queued` each time, and write down
   the expected job count (§6 step 3 explains why Idea Inbox and not Counter; Counter is the negative control here
   too, and its `storage.local` value must never appear on the server).
4. Cut power while a write is in flight: trigger one more capture and perform the step-2 forced power-off within
   that same second. Confirm the screen is black with no Apple logo, and leave it off at least two minutes.
5. Boot, unlock, and open Smush while still offline; record whether it launched, what it showed as pending, and any
   storage error or crash it surfaced. Then restore connectivity with the app in the foreground and confirm exactly
   once per queued action: open the console **Backends & jobs** page (`/#/jobs`, App = Idea Inbox) and count
   `research` jobs with their `Created` times — there is no CLI job listing and no device log upload, so
   `smush logs` stays empty and is not evidence either way. To judge the recovered store itself, download the app
   container (Xcode → Window → Devices and Simulators → the device → the Smush app → Download Container) and open
   `Library/Application Support/Smush/outbox.sqlite` from the copy, plus the app's own
   `Library/Application Support/Smush/apps/<appId>/storage.sqlite` (`CapabilityBroker.swift:2048-2052`) and its
   `voice/` sibling directory (`CapabilityBroker.swift:1396`, built beside `storage.sqlite` at `:1953`/`:1955`).
   If a debug build is installed, the host's DEBUG-only
   probe screen prints the persisted pending count as `outbox-pending: N`
   (`HostShellView.swift:2202-2217`, id `outbox-probe`); on a release build record that no such surface exists:
6. Repeat steps 3–5 at least three times, moving the cut to just before, during and just after a capture. Then
   repeat on the Apple Watch with the iPhone powered off (the Watch uses the same shared `CapabilityBroker` outbox
   store), recording what its connectivity actually was.
7. Evidence to paste into the `NATIVE-013` / `AC-11` / `AC-04` / `N-01` / `N-02` / `M3` rows of `docs/STATUS.md`:
   release SHA, device models + OS versions, the forced-power-off method used and the fact that it is not a battery
   disconnect, per attempt the in-flight action, boot result, app-side error text if any, the server-side job counts
   read from the console **Backends & jobs** page (job ids + `Created`) or the container's `outbox.sqlite` row
   counts, and the verdict per attempt. Same acceptance rule as §6 step 9: if the owner
   declines to run it, record “NATIVE-013 power-loss durability: accepted owner gate, not executed” in `STATUS.md`
   and on the `NATIVE-013` row of `docs/THREAT-MODEL.md` instead of leaving it silently unexecuted.
### 8. QuickJS-NG engine bump (server wasm, browser preview, native)

ADR-0033 (`docs/DECISIONS.md:751`) decides **how** the two WebAssembly engines are produced: Smush builds
both of them itself, in two manual `workflow_dispatch`-only workflows
(`.github/workflows/qjs-wasm-build.yml`, `.github/workflows/preview-engine-build.yml`), and a human
vendors the reviewed bytes in an ordinary commit. CI never dispatches them, never downloads their artifacts,
never commits anything and gets no secret (`permissions: contents: read`, `persist-credentials: false`, both
trigger blocks say only `workflow_dispatch` — `qjs-wasm-build.yml:2-3`, `preview-engine-build.yml:10-11`).
So steps 1–5 are **manual**; CI's half is the R-01 enforcement in steps 6–7: the `engine-versions` and
`third-party` steps of `scripts/verify.sh:138`/`:142` (plus the audit's own `license-selftest` at `:143`) inside the
`linux-core.yml` `verify` job,
`TestEnginePin*` inside `test-go`, and the `license audit + SBOM` job of `.github/workflows/security.yml:114`.
The Go runtime under the server engine is a separate pin with its own gate: wazero stays at **v1.11.0** until some
tagged release contains upstream commit `236c2458` (v1.12.0 breaks instantiation across runtimes with
`signature mismatch`), per **ADR-0035** — an engine bump does not unblock that bump.
Bytes that move without their pin, or a pin that moves without its fixture, are CI-red — but a pin that was
never vendored is invisible to CI, which is why this section exists. It is the operator half of
`docs/ENGINE-VERSIONS.md:130` ("Bumping an engine") and follows `third_party/qjs-wasm/README.md:3-6`,
`third_party/preview-engine/README.md:13-16` and `docs/research/quickjs-ng-post-0.18.md`; it does not
replace them.

All three surfaces move together, and native leads: `preview-engine-build.yml:66-68` greps
`engines/quickjs/VERSION` for `tag=`/`sha256=` and **fails the build** unless they equal its own
`QJS_TAG`/`QJS_ZIP_SHA256` env (`:31-32`), so the preview engine cannot be rebuilt ahead of the native pin.

**Position as observed on 2026-12-04 (HEAD moved repeatedly while this was written; last checked `e57a503`): all
three surfaces read **0.18.0**, so the version drift R-01 tracked for a year is closed.** The brief for this section
said "in progress at HEAD" — true at `a0a542c` — and the engine was then re-adopted three times in one hour while the
OOM-flag review iterated, so no artifact hash is quoted here on purpose. What to read instead, every time: the run
named by `third_party/qjs-wasm/README.md:39` (server) and the tarball/manifest pair under
`packages/preview/vendor/quickjs-emscripten/` (preview), plus `internal/backend/wasm/engine.go:32-36`,
`fixtures/engine-versions.json` and `node scripts/check-engine-versions.mjs` — the last printed
`check-engine-versions: 3/3 engine pins match fixtures/engine-versions.json` at rc 0, and `acceptedDrift` now reads
"None". Both switches landed as reviewed commits (`afee43c` + `a4f9e6e` + `e57a503` server, `dd7d5f4` preview, with
`docs/reviews/qjs-server-switch-review.md` and `docs/reviews/qjs-preview-switch-review.md`), and the preview tarball
was byte-checked against its CI artifact here as well. What is **not** done is this checklist's own evidence: CI on a
pin-current head, the parity/conformance re-check of step 7, and `docs/STATUS.md:162`, which still prints the
superseded `0.18.0`/`0.12.1`/`0.10.1` triple — plus the `QJS-SW-*` OOM-path findings and their dispositions, which
run 01..12 across `docs/reviews/qjs-server-switch-review.md` (its re-review added 10..12) while
`docs/THREAT-MODEL.md:239` records only 01..03 as fixed. The run history behind that state, with what was checked
here:

| Surface | Run | What was verified here on 2026-12-04 |
|---|---|---|
| Server wasm | [`47412474178`](https://github.com/dbirks/smush/actions/runs/47412474178) (`main` @ `403cff2`, `build` success) | The reproducibility proof ADR-0033 records (`docs/DECISIONS.md:807-810`): double build byte-identical, engine sha256 `babead2a6e908781922b23c470d41d4989d73ea35e379bddc0686f04c96194e9` (1,075,514 B); that page is also the source of the **zip digest ≠ engine digest** rule (`62e96857…` for the zip, `babead2a…` for the wasm). Re-downloaded and re-hashed here: it now **fails** `third_party/qjs-wasm/exports-target.txt` (127 entries) because it predates the `Smush_TakeOutOfMemory` export (`06-export-oom-flag.patch` + `engine-patches/01-oom-flag.patch`, `de02347`). Not a vendorable artifact any more. |
| Server wasm | [`47419801487`](https://github.com/dbirks/smush/actions/runs/47419801487) (`engine-build` @ `db9b322`, `build` success, all 5 steps green incl. `Verify final export ABI`) | First server run whose ABI satisfies the current 127-entry target (`de02347` is an ancestor of `db9b322`); superseded by the dispatch below. |
| Server wasm | [`47422370594`](https://github.com/dbirks/smush/actions/runs/47422370594) → [`47427268762`](https://github.com/dbirks/smush/actions/runs/47427268762) → [`47430179380`](https://github.com/dbirks/smush/actions/runs/47430179380) (all `engine-build`, all `success`) | Adopted in sequence at `afee43c`, `a4f9e6e`, `e57a503` as the sticky-OOM flag review (QJS-SW-01..03, then 10..12) iterated; `third_party/qjs-wasm/README.md:39` names the current one (patches 02+03; **already superseded at this refresh** — `0442e08` adopted run
[`47437193475`](https://github.com/dbirks/smush/actions/runs/47437193475) (`Build QuickJS wasm`, `completed/success`,
re-read here by `gh run view`) and README:39 names that run, so re-read the README rather than this row). Each adoption moved `internal/backend/wasm/engine.go:36`, the duplicate literal at `internal/backend/wasm/engine_pin_test.go:39`, `third_party/qjs-wasm/dist/` and the notices. 47422370594 and 47427268762 were re-downloaded and re-hashed here and `check-exports.go` re-run against the committed copy each time (`ABI OK: 127 manifest entries`). |
| Browser preview | [`47417624230`](https://github.com/dbirks/smush/actions/runs/47417624230) (`main` @ `2acb369f`, 20:20:44Z, **17/17 steps green** — newest successful `preview-engine-build`) | First green run of that workflow, including `Rebuild and compare the packed variant` (`preview-engine-build.yml:172`) and `Verify and attest the packed artifact` (`:187`). Artifact `preview-engine-0.18.0-2acb369f…` (291,723 B zip) re-downloaded and re-hashed here: tarball sha256 `1204b0054005c2bfda76aee511b8c659b49421f34af5d647524ffa1beea2d41a`, inner `dist/emscripten-module.wasm` 572,415 B / `57079d16f3917aea40d5a5cbde54b6972f04691c38bff65fdbe960b121e81ac0`, version literal `0.18.0`, 67-symbol FFI hash `d55c2a49a2d924192d9821b59ecd163a74ec687b440bfc2074a6378aec0cf2be` — all four equal the committed vendor copy at `dd7d5f4`, whose review (`docs/reviews/qjs-preview-switch-review.md`) re-checked the same byte-identity and a rejected tamper. |

Steps are marked **[manual]** or **[CI R-01]**; **[manual → CI R-01]** means you do it and a gate fails if
you forget it.

1. **[manual] Check for a new release and a new advisory before touching anything.** The method is
   `docs/research/quickjs-ng-post-0.18.md` (advisory table at `:39`, the sweep at `:65`, re-check triggers at
   `:219-231`). These commands were run here on 2026-12-04; the results follow them:

   ```bash
   gh api 'repos/quickjs-ng/quickjs/releases?per_page=5' \
     --jq '.[] | "\(.tag_name) \(.published_at) prerelease=\(.prerelease)"'
   gh api 'repos/quickjs-ng/quickjs/tags?per_page=5' --jq '.[].name'
   gh api repos/quickjs-ng/quickjs/compare/v0.18.0...master --jq '"ahead=\(.ahead_by) behind=\(.behind_by)"'
   gh api repos/quickjs-ng/quickjs/security-advisories \
     --jq '.[] | [.ghsa_id, .severity, (.vulnerabilities[] | "\(.package.name) \(.vulnerable_version_range) -> \(.first_patched_version)")] | @tsv'
   curl -sS -o /dev/null -w '%{http_code}\n' https://api.osv.dev/v1/vulns/GHSA-m53g-qx47-3h38
   gh pr view 287 --repo justjake/quickjs-emscripten --json state,mergeable,headRefOid,updatedAt
   gh api repos/DilankaAsiri/quickjs-emscripten/commits/quickjs-ng-v0.18.0 --jq .sha
   curl -fsSL -o /tmp/quickjs-amalgam.zip \
     https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip && sha256sum /tmp/quickjs-amalgam.zip
   ```

   Observed: newest release and newest tag are both `v0.18.0` (2026-11-01, not a prerelease); `master` is
   **57 ahead / 0 behind**; exactly **10** advisories exist and none reaches 0.18.0; the critical
   `GHSA-m53g-qx47-3h38` returns **404** from OSV — `pnpm audit`, osv-scanner and Dependabot cannot see any
   of these, so this sweep, not a package audit, is the gate; PR #287 is `OPEN`/`MERGEABLE` at head
   `0479295d1853367a226fc597dd644b41dcfc6dfd`, still that fork branch's head and still equal to
   `preview-engine-build.yml:24`; the v0.18.0 amalgam ZIP hashes
   `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e` = `engines/quickjs/VERSION:4` =
   `preview-engine-build.yml:32`. Repeat the comparison for **every** pin you carry, and note that unreleased
   `master` commits are not a bump — §6 of the research doc argues for staying on the tag for provenance.

2. **[manual] Bump the pins in the build recipe and the workflow env, one surface at a time.**

   - Native first: edit `engines/quickjs/VERSION` (`tag=`, `url=`, `sha256=`), then fetch with
     `bash scripts/fetch-quickjs.sh` and regenerate the committed trust anchor exactly as
     `scripts/fetch-quickjs.sh:9-11` instructs
     (`manifest engines/quickjs/src > engines/quickjs/files.sha256`) — the script deliberately never rewrites
     that file itself (RR14-002, `docs/THREAT-MODEL.md:191`).
   - Server: the four literals at the top of `third_party/qjs-wasm/build.sh` (`wrapper=`, `engine=`,
     `wasi_sha=`, `binaryen_sha=` at `:13-16`) **plus the two download URLs below them** (`:18`, `:20` —
     `wasi-sdk-29/…29.0-x86_64-linux.tar.gz`, `version_133/…`): a toolchain bump that moves a URL without its
     `*_sha` fails loudly, which is the point. Engine-side patches go in `third_party/qjs-wasm/engine-patches/`
     (applied at `:37-40`), wrapper patches in the numbered files at that package root (applied at `:29-33`);
     keep `third_party/qjs-wasm/exports-target.txt` honest about the new export set and bump the
     version-tagged artifact name `qjs-wasm-0.18.0` (`qjs-wasm-build.yml:34`). The vendored Go binding under
     `third_party/fastschema-qjs/` (patched per its `PATCHES/` dir, `replace` at `go.mod:33`) is a separate
     pin: a binding bump changes those sources, the audit input at `scripts/license-audit.mjs:72` and
     `docs/THIRD-PARTY.md`.
   - Preview: `UPSTREAM_REPO`/`UPSTREAM_BRANCH`/`UPSTREAM_COMMIT`/`UPSTREAM_PR`
     (`preview-engine-build.yml:22-25`), `EMSDK_IMAGE`/`EMSDK_TAG`/`EMSDK_DIGEST` (`:27-29`),
     `QJS_TAG`/`QJS_ZIP_SHA256` (`:31-32`), `VARIANT`/`VARIANT_DIR`/`PNPM_VERSION` (`:34-36`), the expected
     version literal handed to the R-01 reader at `:193`, the uploaded artifact name at `:200`, and — only if
     the loader surface changed — the fingerprint gate in `third_party/preview-engine/inspect.mjs:20`
     (67 symbols, hash `d55c2a49…`). A moved fork branch head fails the job on purpose
     (`preview-engine-build.yml:81`); do not relax that check.
   - Re-read the five numbered wrapper patches and `third_party/qjs-wasm/README.md:46-54` either way: that
     note is written against the pre-`Smush_TakeOutOfMemory` artifact.

3. **[manual] Dispatch both workflows and let them double-build.** They build the checked-out commit, so
   dispatch a ref that carries step 2. Push the recipe to a side branch first. Only the fast
   `apple-core-macos.yml` lane runs there, because it alone pushes on every branch and only when its path filter
   matches; every other push trigger is filtered to `branches: [main]` (`android.yml:4`,
   `apple-simulator.yml:5-6`, `linux-core.yml:11`, `oci-integration.yml:4`, `security.yml:7-8`), and both engine
   workflows are dispatch-only. Opening a PR from that branch *would* start `linux-core.yml` (its
   `pull_request` trigger at `:12`), so do not open one yet:

   ```bash
   git push origin HEAD:refs/heads/engine-build   # only apple-core-macos.yml may run on it (path-filtered)
   gh workflow list --repo dbirks/smush | grep -i 'quickjs\|preview-engine'   # both active
   gh api -X POST repos/dbirks/smush/actions/workflows/qjs-wasm-build.yml/dispatches -f ref=engine-build
   gh api -X POST repos/dbirks/smush/actions/workflows/preview-engine-build.yml/dispatches -f ref=engine-build
   gh run list --repo dbirks/smush --workflow=qjs-wasm-build.yml --limit 5
   gh run list --repo dbirks/smush --workflow=preview-engine-build.yml --limit 5
   gh run view <run-id> --repo dbirks/smush --json name,headSha,status,conclusion,jobs
   ```

   `cancel-in-progress: true` retires an in-flight server build (`qjs-wasm-build.yml:8-10`); the preview
   workflow sets it `false` on purpose, because a finished link is evidence, not noise
   (`preview-engine-build.yml:18`). Each job must build twice and `cmp` the bytes
   (`qjs-wasm-build.yml:24-29`, `preview-engine-build.yml:172-186`) — a failure at a double-build or
   attestation step is a finding, not a flake. Budget 45 and 60 minutes (`qjs-wasm-build.yml:15`,
   `preview-engine-build.yml:42`); the server build wants several GB of scratch
   (`third_party/qjs-wasm/README.md:9-11`).

4. **[manual] Download the artifacts and verify them yourself — the green checkmark is not your evidence.**
   They expire (90 days server, `qjs-wasm-build.yml:40`; 30 days preview, `preview-engine-build.yml:204`):

   ```bash
   gh api repos/dbirks/smush/actions/runs/<run-id>/artifacts --jq '.artifacts[] | "\(.id) \(.name)"'
   gh api repos/dbirks/smush/actions/artifacts/<artifact-id>/zip > /tmp/engine-artifact.zip
   mkdir -p /tmp/engine-artifact
   python3 -c "import zipfile,sys; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])" \
     /tmp/engine-artifact.zip /tmp/engine-artifact
   cd /tmp/engine-artifact && sha256sum *         # server: qjs.wasm must equal its own SHA256SUMS
   cat build-manifest.txt                         # two commits, two toolchain hashes, tool versions
   go run third_party/qjs-wasm/check-exports.go /tmp/engine-artifact/qjs.wasm \
     third_party/qjs-wasm/exports-target.txt      # must print "ABI OK: N manifest entries"
   ```

   - **sha256** — the `qjs.wasm` line of the artifact's `SHA256SUMS` and your own hash must agree, and that
     is the hash that goes into `enginePinnedSHA256`. The zip digest is a container digest, never the engine
     digest (ADR-0033 makes exactly that distinction for `62e96857…` vs `babead2a…`).
   - **ABI** — `third_party/qjs-wasm/check-exports.go` is dependency-free Go.
     `third_party/qjs-wasm/README.md:25-31` documents shipped baseline (`exports.txt`, passed with
     `--shipped`) versus target (`exports-target.txt`: 20 pages, 1 MiB stack-first region, `random_get`
     imported, `Smush_TakeOutOfMemory` at `:94`). Do the `--shipped` validation once whenever you touch the
     wrapper patches.
   - **version literal** — for the server, the readers are `engineVersionFromBytes`
     (`internal/backend/wasm/engine.go:120`) and the live probe behind `TestEnginePinVersion`
     (`internal/backend/wasm/engine_pin_test.go:66`); for the preview the workflow already printed
     `wasm_engine_version=` into `PREVIEW-BUILD.json` via `third_party/preview-engine/inspect.mjs`, which
     uses the same R-01 reader (`scripts/check-engine-versions.mjs:150`). Read it out of the artifact
     independently, and remember the preview variant's package **version** is not its engine version: the
     0.18.0 engine above ships in a tarball still labelled `0.32.0`.
   - **manifest** — `build-manifest.txt` / `PREVIEW-BUILD.json` are committed next to the bytes. If the
     toolchain lines moved without step 2 saying so, stop.

5. **[manual] Vendor the bytes — ADR-0033 calls this commit load-bearing.** Bytes plus metadata, one
   reviewable commit per concern:

   - Server: `qjs-<version>.wasm`, `SHA256SUMS` and `build-manifest.txt` under `third_party/qjs-wasm/dist/`,
     **and** the byte-identical embedded copy at `internal/backend/wasm/qjs-<version>.wasm` (the
     `//go:embed` at `internal/backend/wasm/engine.go:88` names that path; `engineModuleBytes` returns it at
     `:101`). `third_party/qjs-wasm/.gitignore:1-4` un-ignores `dist/` file by file, so its second line must
     carry the new filename or the artifact silently stays out of the commit. `afee43c` is the shape to copy,
     including the vendored binding and its `go.mod` `replace`.
   - Preview: the reviewed tarball plus `SHA256SUMS` and `PREVIEW-BUILD.json` under
     `packages/preview/vendor/quickjs-emscripten/`; `packages/preview/package.json` points at
     `file:./vendor/quickjs-emscripten/<tarball>` (as `:21` now does) and keeps
     `quickjs-emscripten-core` at the matching release (`:22`); `pnpm install` from the repo root; then
     prove the lockfile binds the file — the resolved entry and its `integrity:` line in `pnpm-lock.yaml`
     name the tarball you hashed (`:768-769`, importer `:399-400` at HEAD),
     `pnpm install --frozen-lockfile` passes, and a one-byte tamper of a copy makes a frozen install fail.
     `third_party/preview-engine/README.md:14` settles the filename question: vendor the tarball under the
     artifact name its own `SHA256SUMS` lists (upstream's name, whose `0.32.0` label is the *package*
     version, not the engine version), and record that choice in the commit message and in
     `docs/ENGINE-VERSIONS.md`. Review the run first, per `third_party/preview-engine/README.md:13`.
   - Licensing is part of vendoring, not a later cleanup: engine, binding, wasi-libc and compiler-rt each
     need a verbatim notice file and an audit input entry (`scripts/license-audit.mjs:72-74`, rows
     `docs/THIRD-PARTY.md:371-373`), plus the preview package's MIT and the Unicode-3.0 notice
     (`third_party/preview-engine/README.md:9`, `docs/THREAT-MODEL.md:55`).

6. **[manual → CI R-01] Re-pin every consumer of the version, in the same commit.** `enginePinnedVersion` and
   `enginePinnedSHA256` in `internal/backend/wasm/engine.go:32-36`, and the duplicate literal inside
   `TestEnginePinSHA256` (`internal/backend/wasm/engine_pin_test.go:39`) — the test hard-codes the hash
   precisely so a one-sided edit fails, as its own comment at `:95-96` says; `TestEnginePinMatchesFixture`
   (`:97`) then compares that pin against `fixtures/engine-versions.json`, whose
   `native`/`preview`/`wasm`/`acceptedDrift` keys (`scripts/check-engine-versions.mjs:25`) all move,
   including the drift **text**. Then `docs/ENGINE-VERSIONS.md`: the table rows, the sample
   `check-engine-versions` output, "What differs…" and the parity gaps (`:95-128`); never delete
   `acceptedDrift` (`:143`) — if the three converge, say so in it. Also the prose pins in
   `third_party/qjs-wasm/README.md:15-20`, `third_party/preview-engine/README.md`, the ADR-0033 evidence
   block, and a fresh run of the survey `docs/research/quickjs-ng-post-0.18.md` if the trigger was a new tag.

7. **[CI R-01] Run the gates on the vendoring commit; each one is the same check CI runs.**

   ```bash
   make test-engine                                       # C shim, ASan+UBSan (Makefile:88-90)
   node --test scripts/check-engine-versions.test.mjs
   node scripts/check-engine-versions.mjs
   go test -count=1 ./internal/backend/wasm/    # engine_pin_test.go:38, :66, :97
   node scripts/license-audit.mjs --require-engine-source   # .github/workflows/security.yml:134
   node scripts/license-audit.mjs --markdown > docs/THIRD-PARTY.md
   node scripts/license-audit.mjs --notice --write          # NOTICE freshness is enforced by the audit itself (scripts/license-audit.mjs:532-551), run by `make license-audit`
   make license-audit                                       # Makefile:128-129
   pnpm install --frozen-lockfile && pnpm --filter @smush/preview test
   make verify                                              # scripts/verify.sh:131-152 (+ smoke :153-157)
   ```

   `make verify` must pass including `engine-versions` (`scripts/verify.sh:138`), `engine-source` (`:139`),
   `quickjs-cache-test` (`:140`), `android-sdk-cache-test` (`:141`) and `third-party` (`:142`) — a stale
   `docs/THIRD-PARTY.md`/`NOTICE` fails
   there, not in step 8. If the engine changes anything the shared fixture records, re-record the counter
   parity fixture and the Apple copy exactly as `docs/TEST-MATRIX.md:165` prescribes
   (`SMUSH_UPDATE_PARITY=1 go test -count=1 -run TestCounterParity ./internal/releases/`; the gate is
   `internal/releases/parity_test.go:69`, the copy check is `TestAppleCounterParityFixtureCopy` at `:74`),
   and re-run the conformance cases that name engine semantics (`fixtures/conformance/cases.json`,
   `docs/CONFORMANCE.md`). Then get the three required workflows green on that commit
   ([CI gates](#ci-gates-three-required-workflows)); Android and Apple are path-filtered, so dispatch them
   explicitly as that section says. The preview workflow's own double-build evidence exists only in its
   dispatch run — no PR CI reproduces it.

8. **[manual] Record what you observed.** `docs/STATUS.md`: the `R-01` row (`docs/STATUS.md:162`), the
   `P-03`/`AC-07`/`AC-20` rows that restate the drift and the advisory exposure, plus the new run IDs,
   hashes and which surfaces moved. `docs/THIRD-PARTY.md`/`NOTICE` only through the generators in step 7.
   Never claim an engine result you did not run; emulator, simulator and container evidence is exactly what
   its label says.

9. **[manual → CI R-01] Update the `docs/THREAT-MODEL.md` engine row and the position it states.** Rewrite
   the *QuickJS-NG engine pins and their advisories* row (`docs/THREAT-MODEL.md:19`) with the new versions,
   per-surface artifact provenance (run ID + sha256), the pin/reader gates that now cover it, and whatever
   advisory exposure is left on any surface still behind. That row is what the `R-01`/`AC-20` rows cite,
   and it is not the only line that goes stale: the summary note at `docs/THREAT-MODEL.md:239` now says both
   WASM surfaces run self-built 0.18.0 and disposes of QJS-SW-01..03 as fixed, while `docs/STATUS.md:162` still
   reports the superseded `0.18.0`/`0.12.1`/`0.10.1` triple and the re-review's QJS-SW-10..12 dispositions live
   only in `docs/reviews/`. Re-read all of them by hand on every bump and rewrite whatever still describes the
   old position. If the bump closes the exposure everywhere, say so there **and** in
   `acceptedDrift`; if any surface stays behind, keep the row loud — none of the ten GHSAs is in OSV or
   carries a CVE, so no gate of ours flags this class of advisory
   (`docs/research/quickjs-ng-post-0.18.md:59-66`).
