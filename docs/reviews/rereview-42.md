# Re-review 42 — independent closure check: NATIVE-014, NATIVE-015, RR39-009, RR39-010

- Date: 2026-12-06
- HEAD under review: `747b34272e5268e75f6cae1e7a3d1fe983cb8ef6` (`747b342`)
- Reviewer: independent worker (wrote none of the fixes). Method: read the original findings, read the fix hunks,
  read the code at HEAD, attack it by reasoning, then bind each claim to a CI artifact or a locally reproduced run.
  No Gradle, no emulator, no Xcode run locally (shared locks, 15 GB RAM, near-full disk); everything device/simulator
  is CI evidence, read out of downloaded artifacts and run logs.
- Scope: `231ba25` + `90c6639` + `7b5d5f9` (NATIVE-014/015 residuals), `ebfcef4` + `c22f061` (RR39-009/010).
  None of the files under review changed after `ebfcef4`/`231ba25` except the `90c6639`/`7b5d5f9` test repairs:
  `git diff ebfcef4..HEAD -- AckConflictDisposition.kt SyncService.swift protocol/fixtures/ack-conflict-dispositions.json`
  is empty, and `git diff 7b5d5f9..HEAD` over the five NATIVE files touches only `ci-emulator-test.sh`.

## Verdict table

| ID | Original severity | Fix commit(s) | Verdict | Evidence (file:line at HEAD; CI run id + test result line) |
| --- | --- | --- | --- | --- |
| NATIVE-014 | Medium → Low (re-graded by `e0e7a28`) | `231ba25`, `90c6639`, `7b5d5f9` | **CLOSED** (one Info residual, RR42-001) | `clients/android/app/src/main/kotlin/com/smush/app/RendererImageAsset.kt:19,43-57,64-77`; `Renderer.kt:563-586`; `core/ReleaseCache.kt:142,145,161-186,189-206,214-223`; `HostRepository.kt:479-481`. CI `47518733586` (`2e7b9c2`, `Android` = build+emulator success): `ImageAssetMainThreadInstrumentedTest` tests=4 failures=0 errors=0 skipped=0 — `assetReadsNeverRunOnTheMainThread` time="0.508", `everyImageNodeLoadsOffTheMainThread` "0.673", `absentAssetRendersTheErrorPlaceholderWithoutCrashing` "0.483", `undecodableAssetRendersTheErrorPlaceholderWithoutCrashing` "0.513"; JVM lane of the same run `com.smush.core.ReleaseCacheAssetTest` 7 tests/0 failures, `com.smush.app.RendererAssetImageTest` 6/0 |
| NATIVE-015 | Medium → Low (re-graded by `e0e7a28`) | `231ba25` | **CLOSED** (one unclaimed `ignore` left, prose note) | `clients/android/scripts/ci-emulator-test.sh:102-110` (fallback pull reports, never `|| true`), `:116-133` (expected list from `captureScreenshot("…")`, `::error::` + `test_status=1` per missing file), `:134` `exit "$test_status"`; `.github/workflows/android.yml:145-153` (instrumentation reports, `if-no-files-found: warn`) and `:155-160` (`android-screenshots`, `if-no-files-found: error`). CI `47518733586` emulator log: `screenshot artifact: clients/android/build/screenshots/android-counter-incremented.png (6914 bytes)` (+`android-counter-initial` 7148, `android-safe-mode` 9867, `android-trusted-menu` 16207) |
| RR39-009 | Low | `ebfcef4`, `c22f061` | **CLOSED** | `AckConflictDisposition.kt:31-44,46,49,56-67`; `HostRepository.kt:645-662`; `SyncService.swift:102-117,120-121,126-142,897-906,1317-1327,1343-1364,1385`, callers `:332-343`, `:506-518`. All three copies of the vector file are `md5 e2b52fe8665c401c398ae20449a406da` (63 vectors = 7 sent × 9 live, incl. missing + unknown). Two independent Python models (one read off Kotlin, one off Swift) reproduce **all 63** `want` values identically. CI: `47518733731` (`2e7b9c2`) `Test Case '-[SmushCoreTests.AckConflictDispositionVectorsTests testSharedDispositionVectorsProduceTheContractedOutcomes]' passed (0.003 seconds)`; Simulator `47514041466` iOS lane `Test Suite 'AckConflictDispositionVectorsTests' passed` / `Executed 1 test, with 0 failures`; Android `47518733586` build lane `com.smush.app.AckConflictDispositionVectorsTest` 1/0; Go gate `internal/releases/ack_dispositions_copies_test.go:14-19,20-31,68,72-77` green at `cfdd4ae` `47514491704` (`ok github.com/dbirks/smush/internal/releases 41.255s`) and locally: `ok github.com/dbirks/smush/internal/releases 0.006s` |
| RR39-010 | Info | `ebfcef4` | **CLOSED** (one Info gap in the new reporter, RR42-002) | `ci-emulator-test.sh:51-94` (`return 0` at `:94`), `:96-101` (invoked only when `test_status != 0`, with `|| true`); `AckConflictBackoffInstrumentedTest.kt:327-345` + `flippedPin` `:354-358` + `credentialsJson` `:523`. CI `47518733586`: `com.smush.app.AckConflictBackoffInstrumentedTest.wrongRecordedPinFailsTheTlsHandshakeAndSendsNoRequestAtAll` pass, time="0.057" (suite tests=5 failures=0). Local reproduction of the reporter: against the downloaded green artifact → `no failed case found in the connected XML reports: the run died before writing results`, `rc=0`; against the real red artifact of `327b01c` run `47504921212` it named all four failures, e.g. `FAILED com.smush.app.AckConflictBackoffInstrumentedTest.conflictWithoutCurrentStatusKeepsTheAckAndRetriesItAfterTheJournaledWindow: java.lang.AssertionError: one ack attempt per un-suppressed sync: expected <1> but was <0>` + `4 failed instrumented case(s) named above`, `rc=0` |

## NATIVE-014 / NATIVE-015

### The three questions the brief asks, answered at HEAD

**1. Is the signature + bundle hash still checked on every load?** Yes. `ReleaseCache.verifiedAsset`
(`core/ReleaseCache.kt:214-223`) calls `active()` (`:189-206`) → `verifyCached(id)` (`:161-186`) on **every** call,
and `verifyCached` re-reads `release.json`, re-checks the content-addressed directory digest (`:165`),
re-runs `verifier.verify(...)` with the *current* verifier — i.e. the Ed25519 signature under the pin-rotated trust
root (`:166`) — re-checks `schemaVersion`/`appUuid`/`targets` and the duplicate-path rule (`:167-168`), and
re-hashes `bundle.js` against `manifest.entryObject` (`:169-170` → `checkFile` `:145-148`) **before** the memo
branch at `:171`. The memo (`:171-178`) skips only the *content* re-hash of the sibling assets; it still requires
every manifest asset to be a regular file of exactly its recorded size, so a truncated or swapped-out asset fails
the release cold. `HostRepository.asset` (`app/HostRepository.kt:479-481`) goes through this path only — the old
unguarded `readBytes()` is gone, and the release-verifier construction it performs per call (`pinnedVerifier()`)
is a credential read + key parse, not an I/O shortcut. Tests: `ReleaseCacheAssetTest.alteredBundleIsRefusedEvenAfterTheReleaseWasVerifiedOnce`
(`:141`) asserts both the no-extra-verification claim and that the tampered generation is quarantined;
`alteredReleaseJsonIsRefused` (`:155`) covers the signature/name check.

**2. Can a file outside the manifest be read?** No, in two independent ways.
`verifiedAsset:215` first runs `safeAssetPath` (`:142-143`: non-empty, not absolute, no backslash, no empty / `.` /
`..` segment), then `:217` requires an **exact `path` match against the verified manifest's own asset list** and
returns null without one — so the resolution base is always `dir/assets` (`:218`) of the release that just
verified, and the requested string must be one of the signed entries. Even a signed manifest with a hostile path
is refused: `verifyCached:173,180` re-checks every entry with the same predicate on both memo branches, so the
release would not verify at all. Finally `:220-222` stats the size before reading and hashes the bytes it read
against `entry.hash`, so a same-size content swap yields null rather than bytes. Tests:
`unknownAndUnsafeAssetPathsAreRefused` (`ReleaseCacheAssetTest.kt:115-125`) exercises `""`, `/img/a`, `../img/a`,
`img/../img/a`, `img//a`, `img\a` and `img/nope` — all null; `untamperedAssetIsReturnedAndTamperedAssetIsRefused`
(`:87`) covers the content swap, including that the sibling asset is unaffected and one refusal never triggers a
full re-verification.

**3. Is any asset read on the main thread?** No. `Renderer.kt:563-586` renders `Image` through
`rememberAssetImage` (`RendererImageAsset.kt:64-77`), which is `produceState(Loading, path)` whose body calls
`loadImageAsset` (`:43-57`), and the asset callback **and the bitmap decode** both run inside
`withContext(dispatcher)` (`:49`) with `AssetIoDispatcher = Dispatchers.IO` (`:19`). The callback identity is read
through `rememberUpdatedState` (`:70`) so the latest lambda runs without restarting the load, and every failure
shape (null, throw, undecodable) becomes `AssetImage.Missing` → the `Image unavailable` placeholder (`:584`)
instead of an exception in composition; `CancellationException` and `VirtualMachineError` deliberately propagate
(`:50-56`), which is what NATIVE-014's fatal-frame half wants. the isolated candidate surface at
`MainActivity.kt:475-486` (`BootHealth`'s `renderCandidate`, whose `RenderTree` call passes no asset callback) keeps the default `{ null }` callback — that default predates
`231ba25` (`231ba25^:Renderer.kt:249`), so the candidate surface behaves as before. The device test proves it
rather than asserting it into vacuity: `assetReadsNeverRunOnTheMainThread` blocks the callback on a latch, waits
up to 5 s for the tagged placeholder (`90c6639`), dumps the unmerged semantics tree on failure, then asserts
`Looper.myLooper() != getMainLooper()`, a thread name that is not `main`, exactly one invocation, and
`assertDoesNotExist()` on the tag after the image arrives — the tag placement being what `7b5d5f9` repaired
(the author's `testId` on the outer modifier wins over a second tag on the same node, which had made the
negative assertions vacuous).

The once-per-generation claim is real, and measured rather than asserted: `onFullVerify` (`ReleaseCache.kt:43,184`)
counts only full sweeps, and `assetReadsVerifyTheReleaseOncePerGeneration` (`:69-84`) shows 3 cache instances ×
10 reads staying at the activation count, with a new generation adding exactly one.

### NATIVE-015's residual, specifically

Both halves of the surviving claim are gone. The fallback pull no longer ends in `|| true`:
`ci-emulator-test.sh:102-110` tries both possible remote roots, deletes the local tree on failure and prints
`::warning::no screenshot directory could be pulled from the device`, and the decision is then made by the
expected-file check at `:116-133` — the list is derived from the tests themselves
(`grep -rhoE 'captureScreenshot\("[^"]+"\)' app/src/androidTest`), an empty list is itself an error (`:120-123`),
and every expected file that did not arrive (or arrived empty, `-size +0c`) sets `test_status=1` (`:124-132`) before
`exit "$test_status"` at `:134`. The upload is split the way the review proposed: instrumentation reports at
`android.yml:145-153` with `if-no-files-found: warn`, and a dedicated `android-screenshots` artifact at
`:155-160` with `if-no-files-found: error`. The two cannot desync silently: the only way the job goes green is if
the script already found every expected PNG non-empty, so the `error` on the upload is belt-and-braces rather than a
second gate — and the run log proves it fires, printing `screenshot artifact: … (N bytes)` for all four.

One `ignore` remains in the workflow, at `android.yml:86-91` (`android-build-reports`, the build job's HTML reports).
It is outside what NATIVE-015 named (that finding's paths were the emulator uploads) and it cannot mask a red lane —
`./gradlew :core:test :app:testDebugUnitTest` (`:67`) fails the job by itself, and the conformance upload above it
already uses `warn` — so it is recorded here as an observation, not as a residual of this finding.

### Attack attempts that did not break it

- *Replayed `release.json` + memo*: rejected, the directory-name digest and the signature run before the memo.
- *Same-size asset swap*: rejected at `:224` on read (the memo path never trusts content, only size).
- *Symlink planted at a manifest path*: `Files.isRegularFile` follows it, but the bytes behind it must hash to
  `entry.hash`, so it cannot disclose anything the manifest did not already commit to.
- *Unbounded allocation*: the size gate at `:221` uses the signed `entry.bytes` and runs before `readAllBytes`.
- *Path traversal / absolute / backslash*: two independent layers (caller predicate + manifest membership).
- *Renderer throwing on a bad asset*: cannot; every failure shape is a placeholder.
- *Journal side effects from a background read*: `active()` can `writeJournal` and quarantine (`:196,198-204`),
  so two `Image` nodes now race on `Dispatchers.IO`. Every entry point that reaches it is wrapped
  (`verifiedAsset:216`, `HostRepository.asset:480`, `HostRepository.bundle:472`), and `writeJournal` is an atomic
  replace-and-sync, so the outcome is a benign duplicate write. This shape is pre-existing (`current()` did the
  same from the main thread against the sync worker), not introduced.

## RR39-009

`AckConflictDisposition.kt:56-67` and `SyncService.swift:126-142` are the same function: unknown-or-missing live
status first (`ACK_KNOWN_STATUSES` = the four-rung ladder + `failed`, `blocked`, `rolled_back`, which is exactly
the raw-value set of `DeviceAckStatus`, `APIClient.swift:358-366`), then the sent-status split, terminal for
`failed`/`rolled_back` against a climbing device, superseded for a rung at or ahead of the sent one, superseded for
an owed `failed` overtaken by `healthy`/`rolled_back`, and `backoff` for everything else — including `blocked`,
which is the case the finding named. I modelled both implementations independently in Python from the source text
and ran all 63 shared vectors through both models: zero mismatches against each other and zero against `want`.
Distribution: 29 backoff / 14 unsupported / 12 superseded / 8 terminal; 7 sent × (7 known live + missing + unknown)
= 63, so the table is complete, and the Go gate enforces that completeness plus byte-identity of the three copies
(`internal/releases/ack_dispositions_copies_test.go:14-19,29-31,68,72-77`, including "an unusable currentStatus must be
unsupported"). The 63 vectors and both host suites are green in the runs cited in the table.

Apple's `.backoff` leg is fail-closed, which is the half the finding said pointed the unsafe way:
`SyncService.swift:1351-1361` re-queues the owed observation (`Self.enqueueAck(bounded, into: &remaining)`),
blocks the queue (`sendBlocked = true`), advances the retry ladder (`recordAckConflictBackoff`), records the
ambiguous-transition error, and after the retained queue is made durable (`:1376-1383`) throws it (`:1385`, and `:1492` in `flushPendingAcks`).
Both consumers turn that throw into `continue` **before** any install: `:332-343` (pre-boot `flushPendingAcks`)
and `:506-518` (around the boot call) each append a `.failed(reason:)` outcome and skip the sequence, so nothing is
installed and nothing is journalled as accepted. Android reads the same disposition at `HostRepository.kt:651-661`:
`TERMINAL` journals terminal + throws, `SUPERSEDED` proceeds, and `else` — `BACKOFF` **and** `UNSUPPORTED`
together, exactly as Apple's shared case arm — records the conflict window and throws, which lands in
`catch (e: Exception)` at `:789-794` → `errors.add(e); continue` → no download, no install, and the next sync is
parked by `progress.backoffActive` at `:667`. The disposition, the retained ack and the parked sequence now agree on
both hosts.

One residual worth recording without re-opening the finding: the *behavioural* Apple coverage of the new leg is
indirect — `SyncServicePendingAckReadErrorTests` drives missing (`:407`, `:456`) and unknown (`:490`) statuses, and
`AckConflictBackoffJournalTests:414` drives terminal `failed`, but no sync-level case answers `blocked`. It is
covered because `.backoff` shares the `.unsupportedServer` case arm (`:1351`) and the routing itself is pinned by
the vectors, so a re-regression of the routing goes red; the leg's handling is tested through its twin. The
Android side has the same shape (`AckRobustnessTest:68` runs `failed` and `activating`; the device class runs
missing/`failed`/unknown). Also note the asymmetry that survives in the *diagnostics*, not the disposition: Apple
names the live status in its error only when it is known (`SyncService.swift:161-183`, `:1344`), while Android's
surfaced message is the server's own error text, so the two hosts describe the same park differently in a log.

## RR39-010

`report_failed_tests` (`ci-emulator-test.sh:51-94`) never touches the exit status: it ends in `return 0` (`:94`),
it is called only inside `if [ "$test_status" -ne 0 ]` (`:96`) with `|| true` (`:100`), and it only ever writes to
stdout/stderr. I reproduced it rather than trusting that reading: sourcing the function alone and pointing it at
the downloaded green artifact of `47518733586` prints the fallback line and returns 0; pointed at the red artifact
of run `47504921212` (the four StrongBox failures that exposed the production `ebce7c6` bug) it names all four
cases with class, name and the first message line, i.e. exactly the output that was missing for five consecutive
reds, and still returns 0. The XML layout the parser assumes (self-closed passing cases, `<testcase>` joined to a
following `<failure>`/`<error>` tag, `&#10;` in the `message` attribute, `<error>` elements, an XML-escaped `<` in
the message) is the real Gradle layout — the escaping round-trips correctly (`expected <ok> but was <no>` printed
de-escaped).

The negative pin case exists and is meaningful, not decorative: `AckConflictBackoffInstrumentedTest.kt:327-345`
flips one byte of the test leaf's real SPKI digest (`flippedPin`, `:354-358`, XOR on the first digest byte so the
shape stays a 32-byte digest — and the case asserts exactly that, so the fixture cannot silently degrade),
injects it into the pairing record (`credentialsJson` `:523`), keeps the injected CA valid (so the *chain* would
verify) and goes through the production `ApiClient.pinnedClient` path (`:489-496`). It asserts the failure names
`ServerPinMismatchException`/`SSLPeerUnverifiedException`, that **zero** requests reached the server (both the test's
own log and `server.requestCount`), and that nothing was journalled or installed. A regression that dropped the pin
from `pinnedClient` makes the sync *succeed* here, which fails `assertSync(..., expectSuccess = false)` — the
coverage hole the finding described. It ran green: `47518733586`, suite
`com.smush.app.AckConflictBackoffInstrumentedTest` tests=5 failures=0 errors=0 skipped=0,
`wrongRecordedPinFailsTheTlsHandshakeAndSendsNoRequestAtAll` time="0.057"; the same suite is 5/0 in `47514041490`.

## New findings

### RR42-001 — Info — `Android`: the full per-asset re-hash is never re-armed by a trust-root change made inside the process

`forgetVerifiedReleases()` (`core/ReleaseCache.kt:248-258`) is the documented invalidation hook and its KDoc says
"Tests and a trust-root change use this" (`:256`), but the only callers in the tree are tests
(`core/src/test/.../ReleaseCacheAssetTest.kt:38,106`); no production call site exists. A trust root does rotate in
-process — `HostRepository.sync` writes `trustRoot` through `mergeCredentials` at `app/HostRepository.kt:597-606`
without restarting the process — and the `VerifiedReleases` key is the release directory path alone (`:238`), not
(dir, key id set). Consequence: after an in-process rotation or retirement, a release dir already in the memo is
never swept again in that process, and the `onFullVerify`-counted guarantee is "once per dir per process", not
"once per generation under each trust root". The impact is close to nil — the signature, the directory digest, the
bundle hash and the stat-size of every asset are still re-checked on every call, and each asset's content is
re-hashed when read, so a release that the new root no longer accepts cannot be served at all. Either call the hook
after a `trustRoot` write in `sync` (one line, next to `mergeCredentials`) or narrow the KDoc; the fix as written
is not a security regression, it is a claim the code does not keep.

### RR42-002 — Info — `Android`: the RR39-010 failure reporter cannot name a red `:quickjs` case and says the wrong thing when it happens

`ci-emulator-test.sh:98-100` passes exactly two result roots, `app/…` and `core/…`, but the script's line
`./gradlew connectedDebugAndroidTest` (`:5`) runs the task on every module, and the emulator lane really does
produce `clients/android/quickjs/build/outputs/androidTest-results/connected/debug/TEST-*.xml` —
11 cases in run `47518733586` (`CounterParityTest` 1, `QuickJsEngineFaultTest` 5, `QuickJsEngineTest` 4,
`SdkBundleTest` 1), while `core` has no `androidTest` source set at all
(`clients/android/core/src` = `main`, `test`). So a red QuickJS/engine case — the module most likely to die in a
fault-injection test — prints `no failed case found in the connected XML reports: the run died before writing
results`, i.e. the misleading diagnosis RR39-010 was raised to remove, and the case name is lost unless the
reviewer opens the artifact. I confirmed it by simulation rather than by reading only: with the failing testcase
injected into the quickjs file, the script's own two arguments yield the fallback message, and adding the quickjs
root yields `FAILED com.smush.quickjs.CounterParityTest.rendersSharedCounter: java.lang.AssertionError: parity
broke`. One-word fix: pass a module list, or glob `*/build/outputs/androidTest-results/connected`.

## Method notes

- Newest successful Android run at review time: `47518733586` (`2e7b9c2`, `Android`, build+emulator success;
  `gh run view … --json jobs`). Its artifacts carry every Android claim in this file; `HEAD` `747b342` never got an
  `Android` leg at all (only `Security` success + `Linux core` in progress at read time) and the newest push, `8147d88`
  · `47521138303`, was still running, so `2e7b9c2` is the newest Android evidence that exists — and the tree under
  review is byte-identical to `2e7b9c2` for every cited file
  (`git diff --stat 2e7b9c2..HEAD` = `docs/DECISIONS.md`, `docs/STATUS.md` only).
- Apple core evidence: `47518733731` (`2e7b9c2`, success) for the vectors suite and the backoff journal (16/0);
  `47514041466` (`c22f061`, success) for the iOS + watchOS lanes; `47514041479` was the run the brief named and is
  likewise green on `AckConflictDispositionVectorsTests`.
- Go gate reproduced locally under the shared lock:
  `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run 'TestAckDisposition' ./internal/releases/`
  → `ok github.com/dbirks/smush/internal/releases 0.006s`.
- `docs/THREAT-MODEL.md:134-135` still reads `PARTIALLY CLOSED` for both NATIVE rows and is now stale against this
  verdict; that file is outside this worker's ownership, so the register update is left to the orchestrator.
- Scratch: `.work-rr42/` (downloaded CI artifacts + the reporter simulation) is deleted at the end of this review.
