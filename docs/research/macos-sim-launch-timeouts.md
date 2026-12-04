# Reducing "Timed out while launching application via Xcode" on GitHub-hosted macOS runners

Worker `research-macos-sim-launch`. Web research only: no code and no workflow file was changed.
The proposed change is a fenced diff in §7 for the owner to apply. This worker runs on Linux with no
Xcode and no simulator, so nothing below was reproduced locally — every claim is a quotation from a
cited source, a reading of our own repo/CI logs, or an explicitly-labelled recommendation. The diff
was checked mechanically (§7): `git apply --check` accepts it, the patched workflow parses as YAML,
and the four touched `run:` blocks pass `bash -n`.

Scope: `.github/workflows/apple-simulator.yml`, step **Run SmushPhoneUITests** (and by symmetry
**Run SmushWatchUITests**), which today already pass `-retry-tests-on-failure -test-iterations 2`
and pre-boot the iPhone simulator (added in `6333799` and `8cfbc4c`).

## 0. What the failure looks like, and why our step is the one that eats it

The message comes from XCUITest, not from our assertions. Two independent reports show the exact
shape, at `app.launch()` / `launch(with:)`, with the test failing after a long launch wait:

```
t = 5.96s Launch com.megapdf.ios :68: error: Failed to launch <XCUIApplicationImpl …>:
          Timed out while launching application via Xcode.
t = 68.77s Tear Down … failed (79.182 seconds).
```
(<https://github.com/SlyWombat/MegaPDF/issues/487> — the maintainer measured the suite-level rate:
the affected suite failed in 6 of 43 CI attempts, and the *first* cause, 7.0 %, was "the run's first
`app.launch()` times out … and drags the next test down".) And in element-x-ios:
`Failed to launch <XCUIApplicationImpl … element-x …> via Xcode: Timed out while launching
application via Xcode.` with a 120 s run time
(<https://github.com/element-hq/element-x-ios/pull/5530>).

Two properties matter for us, both stated explicitly by people who chased this:

* **A failed `app.launch()` is recorded by XCTest, not thrown, so nothing inside the test file can
  catch and retry it** — the only lever on the test side is "make the launch not be cold"
  (<https://github.com/SlyWombat/MegaPDF/issues/487>, comment of 2026-09-30).
* **On Xcode 26 / iOS 26 the same lifecycle failure is recorded as an ordinary assertion failure**
  (`XCTIssueTypeAssertionFailure`, nil `associatedError`, nil source location), which is why it fails
  the run with `xcodebuild` exit 65 even when the app itself was fine; patrol's workaround overrides
  `recordIssue:` to suppress exactly those messages, and notes that no structured field separates
  them from a real failure
  (<https://github.com/Bdaya-Dev/patrol/commit/332ab76a65a09138b4babfecdbeee1b7776606c5>).
  We should not copy that (it swallows real failures); it is cited as evidence that this class is a
  known Xcode-26-era framework artefact.

## 1. The machine we are running on (this is the root enabler)

GitHub's `macos-26` / `macos-15` / `macos-latest` arm64 label is **3 vCPU (M1), 7 GB RAM, 14 GB SSD**
(<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>). Apple's own release
notes name exactly this situation as a known cause of launch failures:

> When running UI tests in a simulated device on a macOS host with slow hardware the test runner
> process may get killed by the CPU watchdog. (54136015) **Workaround**: Free up resources so the
> simulated device has faster I/O. You can also extend the watchdog timeouts by setting a user
> default in the relevant simulator. Boot the simulator, then run:
> `xcrun simctl spawn <device> defaults write com.apple.springboard FBLaunchWatchdogScale` …
> This must be set on each simulator. Erasing a simulator will reset this setting.
> (<https://developer.apple.com/documentation/xcode-release-notes/xcode-11-release-notes.md>)

And Bitrise's support docs make the same causal claim in general: "Xcode / the iOS Simulator has
issues in performance limited environments … VMs … UI tests fail to start"
(<https://support.bitrise.io/en/articles/9676562-xcode-the-ios-simulator-has-issues-in-performance-limited-environments>).

How much simulator load one run generates has been measured on a much bigger machine: a stock iOS 26
simulator boots **240 processes** and pushed a 16-core / 32 GB Mac to a 1-minute load average of 826
with 3 GB compressed memory; turning off unneeded simulator daemons plus the flags in §3 took the
same test from 1279 s to 632 s and peak load from 826 to 225
(<https://minuta.tools/docs/600-testing/605-test-run-load/>). On a 3-core / 7 GB runner the same
first-boot storm is what makes SpringBoard's launch of our host exceed XCUITest's internal patience.

## 2. Causes, ranked by how well they explain our symptom

1. **Cold boot / first-boot daemon storm racing the app launch.** `xcodebuild test` with a
   simulator destination boots the device itself, and the boot includes SpringBoard plus ~240
   daemons plus first-boot indexing of the installed host
   (<https://minuta.tools/docs/600-testing/605-test-run-load/>,
   <https://xcsteward.com/failures/xcodebuild-timed-out-waiting-for-simulator/>). A project that
   measured its own CI found the timeout lands on *the first launch of the job* — the alphabetically
   first suite, first test, which "owns the app's cold launch"
   (<https://github.com/SlyWombat/MegaPDF/issues/487>). Our phone UI step is also the first UI launch
   after the iPhone simulator has been re-booted, and it is the third simulator boot of the job.
2. **Third and later simulator boots inside one job are much slower than the first.** Measured over
   106 boots on `macos-26-arm64`: median 94 s overall, but the *third* boot in a job had median
   **221 s** and max **818 s**, and every boot ≥ 300 s was that third boot; `simctl shutdown all`
   between legs did not reclaim it
   (<https://github.com/kaeawc/auto-mobile/issues/4095>). Our job boots iOS (`SmushCoreTests`),
   watchOS (core + UI), then iOS again (phone UI) — so the step we care about is exactly the
   pattern that produced their tail.
3. **The simulator subsystem is slow to become usable at job start.** On `macos-15`/`macos-26` the
   *first* `xcrun simctl` command of a job starts `simdiskimaged`, which mounts the runtimes and on
   many VMs first walks one entire runtime tree (830 k `getattrlist` calls for watchOS 26.2, 2.2 M
   for iOS 26.4). The first `simctl list -j devices` then takes up to **2.5 minutes**; later calls
   take < 2.5 s. Waiting does not help, `xcodebuild -runFirstLaunch` does not help, and backgrounding
   the call only moves the cost earlier
   (<https://github.com/actions/runner-images/issues/15247>, write-up with the same measurements:
   <https://lesstep.com/github-actions/errors/simctl-first-call-slow/>). A maintainer workaround for
   the sibling symptom ("xcodebuild sees no simulators") is to run `xcrun simctl list` before the
   build so the service recaches — with reports that it only partly helps
   (<https://github.com/actions/runner-images/issues/12948>,
   <https://github.com/actions/runner-images/issues/12862>).
4. **Runtime / destination drift.** Unpinned destinations pick the highest installed runtime, which
   can be a beta whose XCUITest layer is slow (`kAXErrorIPCTimeout`, a 600 s diagnostics hang); a
   ~80 %-failing UI job was fixed by pinning to the newest *stable* runtime ≤ the selected Xcode's
   simulator SDK, creating a dedicated simulator and pre-booting it, and adding
   `-parallel-testing-enabled NO` (<https://github.com/cloudcaptainai/helium-swift/pull/300>). The
   same "OS:latest picked a runtime newer than the selected Xcode's SDK" finding appears in
   <https://github.com/guoyingtao/Mantis/pull/562>. Our discover step sorts runtime *strings* newest
   first and can therefore select a runtime newer than Xcode 26.6's SDK, or a future `26-10`
   (lexicographically older than `26-5`).
5. **Post-failure diagnostics make every failure expensive** (not a cause, an amplifier): on failure
   (or even on a runtime warning) `xcodebuild` runs `simctl diagnose` with a 600 s deadline, and on
   recent simulators the collection frequently burns all of it
   (<https://github.com/utmapp/UTM/commit/521fafed1fcb30001ddcbd61763cbd1f0bc805c4> — 606 s → 25 s
   with `-collect-test-diagnostics never`; same fix in
   <https://github.com/firebase/firebase-ios-sdk/blob/master/scripts/build.sh>; log line in
   <https://github.com/actions/runner-images/issues/13129>). Because our UI steps retry, a flake can
   cost two full launches *plus* one or two 600 s collection stalls, inside a job with **no
   `timeout-minutes`** — the default is 6 h, and a hung watch-simulator step with no bound is exactly
   what lost two hosted runners in another project
   (<https://github.com/openclaw/openclaw/issues/182566>).
6. **Two booted simulators at once on 7 GB.** Our steps mostly avoid this (the phone step shuts the
   watch down), but the watch core/UI steps run while the iPhone from the `SmushCoreTests` step may
   still be booted. Two booted devices ≈ 1 GB+ each plus the host build
   (<https://www.theodorehq.com/shiny/blog/xcode-memory-mac>).
7. **Simulator clones** if parallel testing is ever enabled: `-parallel-testing-enabled YES` clones
   the simulator once per worker, each clone a full process tree; oversubscribing produces
   "tests that pass locally time out in the job" and "Lost connection to the test manager"
   (<https://www.warpbuild.com/guides/ios-simulator-tests-github-actions>). Not our current shape
   (one destination, one test bundle), but worth pinning off explicitly — see §3.

## 3. Every knob in the brief, and what it actually does

Authoritative flag text is the `xcodebuild(1)` man page
(<https://keith.github.io/xcode-man-pages/xcodebuild.1.html>, a mirror of the man page shipped with
Xcode); test-plan equivalents are in Apple's test-plan docs
(<https://developer.apple.com/documentation/xcode/organizing-tests-to-improve-feedback>).

| Knob | Documented semantics | Verdict for our step |
|---|---|---|
| `xcrun simctl boot <udid>` + `xcrun simctl bootstatus <udid> -b` before `xcodebuild` | `-b` boots if needed and blocks until the device reports fully booted; safe when already booted. Puts the boot cost in its own named, bounded step instead of inside the test run's own deadlines (<https://macrun.dev/guides/ios-ui-testing-automation-xcuitest>, <https://xcsteward.com/failures/xcodebuild-timed-out-waiting-for-simulator/>, <https://www.warpbuild.com/solutions/ios-github-actions>) | **Keep — already there.** We already do exactly this (step added in `6333799`); it is necessary but not sufficient (cause 1, 2, 5). |
| `xcrun simctl shutdown <other udid>` before the run | Shut the *specific* other device down by UDID. Never `shutdown all` on a machine doing concurrent work; on a hosted runner each job owns its VM, so `shutdown all` is safe there (<https://www.cong-le.com/blog/mach-error-308-parallel-simulator-tests/>) | Keep as-is (we shut the watch down by UDID). Adding `shutdown all` is harmless on GitHub-hosted and one line simpler. |
| `-parallel-testing-enabled NO` | Overrides the per-target scheme setting; prevents simulator cloning (<https://keith.github.io/xcode-man-pages/xcodebuild.1.html>). Used on every invocation by at least two projects that fixed this exact flake class (<https://minuta.tools/docs/600-testing/605-test-run-load/>, <https://github.com/cloudcaptainai/helium-swift/pull/300>, <https://github.com/hackshare/cosign/blob/refs/heads/main/.github/workflows/ui-tests.yml>) | **Add.** Free: we already run one bundle on one destination, so it can only prevent clones. |
| `-test-timeouts-enabled YES` | Enables per-test enforcement; takes precedence over the test plan. Without it `executionTimeAllowance` is ignored (<https://developer.apple.com/tutorials/data/documentation/xctest/xctestcase/executiontimeallowance.json>, <https://augmentedcode.io/tag/testing/>). Default allowance is **600 s** and values are rounded **up to the next minute**; minimum settable 60 s (Apple docs above; test-plan doc gives 60 s minimum). | **Add, with an explicit allowance.** Turns a wedged test into a named failure in ≤ 3 min instead of ≤ 10 min, so the retry and the step budget actually work. |
| `-default-test-execution-time-allowance N` | The allowance for tests that do not set their own, when timeouts are enabled (man page). | Add `180`. Our own CI shows individual UI tests finishing in 17–26 s (`gh run view 47247948054`), so 180 s is ~7× the observed worst; and the reported launch hangs that cause this flake run 63–79 s (<https://github.com/SlyWombat/MegaPDF/issues/487>), so 180 s still lets a slow launch succeed. |
| `-maximum-test-execution-time-allowance N` | Hard cap *regardless* of a test's own preferred allowance (man page; note in Apple's `executionTimeAllowance` doc). | Add `300` so no single attempt can eat the step. Do **not** set it near 120 s — that is inside the window where a merely-slow launch would be killed. |
| `-collect-test-diagnostics never` | `on-failure` \| `never`; "verbose and long-running diagnostics, like sysdiagnoses or log archives" (man page). Measured: 600 s of dead time removed per run (<https://github.com/utmapp/UTM/commit/521fafed1fcb30001ddcbd61763cbd1f0bc805c4>; also <https://github.com/firebase/firebase-ios-sdk/blob/master/scripts/build.sh>, <https://git.samhuri.net/sjs/actions/commit/1aa937b717a13fa5d75061984928645df5f435e8>) | **Add — biggest cheap win.** It does **not** touch attachments: our screenshots are explicit `XCTAttachment(screenshot:)` with `lifetime = .keepAlways` (`clients/apple/Tests/PhoneUITests/SmushPhoneUITests.swift:289-295`, watch twin at `:228-234`), and the export step uses `xcresulttool export attachments`. The thing it removes is the sysdiagnose/log-archive collection. |
| `-destination-timeout N` | Timeout for *finding* a destination device; default **30 s** (man page) | **Add `120`.** With cause 3 (first `simctl` call costing minutes) the default is the number that turns a slow runtime mount into "Unable to find a device matching…". |
| `defaults write com.apple.iphonesimulator …` | Two documented-in-the-wild settings: `PasteboardAutomaticSync -bool false` ("for some people it will cause stalls when running a lot of UI tests", <https://recoursive.com/2020/02/12/obscure_simulator_settings/>) and `ConnectHardwareKeyboard -bool false` (<https://stackoverflow.com/questions/55845373/disable-ios-simulator-connect-hardware-keyboard-programmatically>; several CI jobs add it so `typeText` lands, e.g. <https://github.com/zodl-inc/zodl-ios/actions/runs/26646563445/workflow>) | `PasteboardAutomaticSync=false`: optional, harmless, we never touch the pasteboard. **`ConnectHardwareKeyboard=false`: do NOT add.** Our pairing tests do `linkInput.tap(); linkInput.typeText(…)` (`SmushPhoneUITests.swift:89-94`) and pass today with the hardware keyboard connected; forcing the software keyboard changes layout/occlusion and is a behaviour change in the graded path, not a launch-timeout fix. |
| Warm-up launch (`simctl install` + `launch` + `terminate`) so the first *graded* launch is warm | The MegaPDF maintainer's own measured conclusion: cause A "cold-start launch exceeding XCTest's own launch timeout on a loaded runner" did **not** reproduce locally (400 runs, longest 14.7 s) and their next idea is exactly this warm launch, flagged "unproven: only CI can measure whether it moves the 7 %" (<https://github.com/SlyWombat/MegaPDF/issues/487>). Anecdotally endorsed as a general mitigation ("Warm the device with a throwaway launch so the test run is not paying the cold-start cost", <https://xcsteward.com/failures/xcodebuild-timed-out-waiting-for-simulator/>) | Propose as Phase 3 (§8), not in the diff — it needs the built `.app` path, which means splitting the step into `build-for-testing` / `test-without-building`. |
| `xcrun simctl spawn <udid> defaults write com.apple.springboard FBLaunchWatchdogScale 2` | Apple's documented workaround for the *watchdog kill* variant of a slow launch (`0x8badf00d`) on slow hosts; must be set per simulator, and `simctl erase` resets it (<https://developer.apple.com/documentation/xcode-release-notes/xcode-11-release-notes.md>, <https://recoursive.com/2020/02/12/obscure_simulator_settings/>); it needs the device booted, so it goes after `bootstatus` | Optional (Phase 2). It raises SpringBoard's kill clock, not XCUITest's launch deadline, so it converts "killed during launch" into "still launching". |
| `-retry-tests-on-failure -test-iterations N` | See §4 | Already present; keep. |
| `-test-repetition-relaunch-enabled YES` | Each repetition runs in a fresh process (man page; Apple's test-plan doc calls it "Relaunch Tests for Each Repetition"). Caveat reported from Xcode 13: with it on, **all** selected tests re-run when one fails, not only the failed one, so a suite-length hit follows
   (<https://emptytheory.com/blog/retrying-failed-tests-with-xcode-13-and-continuous-integration>) | **Do not add** to the watch/phone UI steps without measuring; our whole graded sequence would run twice on any flake. |
| hardware keyboard / Simulator UI | Only affects keyboard presence and event synthesis, never app launch. Two operational notes from the sources: the host-level `defaults write com.apple.iphonesimulator ConnectHardwareKeyboard 0` "will not affect a simulator which is already running", so it has to precede the boot (<https://stackoverflow.com/questions/32184837/ui-testing-failure-neither-element-nor-any-descendant-has-keyboard-focus-on-se>); and the per-device form is a keyed entry in the same plist, which is how Chromium's iOS bots do it (<https://chromium.googlesource.com/chromium/src.git/+/d1680e3835143c619cedb1d3f3ec6380f2120bbe/ios/build/bots/scripts/iossim_util.py>) | Not a launch-timeout mitigation. Included to close the question; see the row above for why we should not add it. |

## 4. Retry flags: does a recovered retry turn the run green, and what lands in the `.xcresult`?

Short answer: **yes for the exit code, "both attempts are kept" for the bundle, and third-party
reporting disagrees about which one wins.**

* Flags are Xcode 13+ and are Apple-documented: `-test-iterations` = maximum iterations,
  `-retry-tests-on-failure` = "retry on failure … otherwise a maximum of 3 is assumed. May not be
  used with `-run-tests-until-failure`" (man page;
  <https://developer.apple.com/documentation/xcode-release-notes/xcode-13-release-notes.md>).
* **Measured exit behaviour:** a test that fails once and passes on the retry ends with
  `** TEST SUCCEEDED **`; the run summary counted *3 test runs for 2 tests*, i.e. the extra attempt
  is recorded but the run is green
  (<https://macrun.dev/guides/ios-ui-testing-automation-xcuitest>, run on Xcode 26.6 / iOS 26.5 — our
  exact toolchain generation). A how-to page shows the same transcript shape (`… failed (4.3 s)` then
  `… passed (3.9 s)` then `** TEST SUCCEEDED **`)
  (<https://www.simplified.guide/xcuitest/retry-failed-tests>). A runner-integration bug report states
  it from the other side: "**The exit code is 0** at the end of the entire run, but the `xcresult`
  still surfaces the test as a failure, and that failure cascades up through the test case, test
  suite, test bundle, and test plan"
  (<https://github.com/a7ex/xcresultparser/issues/67>, filed May 2026).
* **Representation:** the bundle keeps one result node per attempt — fastlane's parser models exactly
  that: "a test case that ran 3 times in total will be represented by 3 `Repetition` instances in the
  `xcresulttool` JSON output, one for the original run and one for the 2 retries"
  (<https://rubydoc.info/gems/fastlane/Trainer/XCResult/Repetition>). There is no first-class
  "flaky" status in the bundle; tools invent it (xcresultparser detects the mixed case from
  per-repetition results, labels it 🟠, and — its own policy choice — "flaky tests still count as
  failures for roll-up, counts, and `--failed-tests-only`", <https://github.com/a7ex/xcresultparser/>;
  a later release moved to "a recovered flaky test keeps its passed result",
  <https://github.com/a7ex/xcresultparser/releases>).
* **Consequences for CI glue:** converters disagree — `xcresulttool`-based consumers may show the test
  as failed even though the step passed ("you may need to trigger your pipeline result off
  `** TEST SUCCEEDED **`", <https://emptytheory.com/blog/retrying-failed-tests-with-xcode-13-and-continuous-integration>;
  the same complaint for XCTestHTMLReport, <https://github.com/XCTestHTMLReport/XCTestHTMLReport/issues/217>;
  and Bitrise once reported the *opposite* — green despite real failures, fixed on their side,
  <https://github.com/bitrise-steplib/steps-xcode-test/issues/195>). Our workflow only uploads the
  bundle and exports attachments, so we are immune today; we are **not** immune to silent flakes, so
  add the visibility step in §7.
* **Apple's own warning about the practice:** "it's important to remember retrying failures can hide
  problems in the actual product … it's best to use this mode temporarily to diagnose the failures"
  (<https://developer.apple.com/videos/play/wwdc2021/10296/>). WWDC21 also documents the same flags as
  a diagnostic tool. Our comment in the workflow already acknowledges this; keep the iteration count
  at 2 (one retry) so a persistent product failure cannot be retried into hiding.
* Note: `swift test --repeat-until pass` (SwiftPM, Xcode 27) behaves **differently** — there a pass
  after retries still exits failure (<https://ecorpit.com/xcode-27-swift-testing-repeat-until-pass-fail/>).
  Do not generalise that to `xcodebuild`.

## 5. Proven mitigations found in the wild (ordered by evidence quality)

1. `-collect-test-diagnostics never` (measured 606 s → 25 s; UTM, Firebase, several others) — §3.
2. Per-step/per-job `timeout-minutes` so a wedged simulator costs minutes, not the 6 h default
   (`45` in <https://github.com/guoyingtao/Mantis/pull/562>, `50` in
   <https://github.com/hackshare/cosign/blob/refs/heads/main/.github/workflows/ui-tests.yml>, `35`–`60`
   in <https://github.com/praxstack/manaflow-ai-cmux/blob/main/.github/workflows/test-ios.yml>; the
   cost of *not* having one: <https://github.com/openclaw/openclaw/issues/182566>).
3. Boot explicitly + `bootstatus -b` + target by **UDID** + `-parallel-testing-enabled NO`
   (helium-swift #300, Mantis #562, minuta, cosign, WarpBuild guidance).
4. Pin the runtime to the selected Xcode's simulator SDK rather than newest-installed
   (helium-swift #300, Mantis #562).
5. Give the first `simctl` call its own bounded step so the `simdiskimaged` cost is attributed and
   cannot be charged to a test timeout (<https://lesstep.com/github-actions/errors/simctl-first-call-slow/>,
   runner-images #15247).
6. `-destination-timeout 120` (man page default is 30 s; #15247 says the first call can take minutes).
7. Bounded infra-only retry at the *step* level: re-run once only when the log shows simulator
   trouble and no test case failed (`never began executing tests|Unable to boot` and no
   `Test Case '…' failed`), with a `::warning::` annotation — Mantis #562 implements exactly this.
8. Erase/recreate the device on the second boot failure, and prefer a *short per-attempt bound with
   retries* over one long ceiling (kaeawc #4095 resolution).
9. Split `build-for-testing` / `test-without-building` so the compile is not competing with the boot
   and the first launch (<https://circleci.com/blog/xcuitest-parallel-execution/>; and the older,
   related finding that `xcodebuild`'s own 120 s readiness deadline starts when the command is issued,
   which is fixed by splitting the two commands,
   <https://stackoverflow.com/questions/37922146/xctests-failing-on-physical-device-canceling-tests-due-to-timeout>).
10. Larger/faster macOS runner, or a self-hosted Mac, if the above is not enough: 3 vCPU / 7 GB is
    under-provisioned for a simulator suite
    (<https://www.warpbuild.com/guides/ios-simulator-tests-github-actions> gives the clone-per-worker
    arithmetic; the minuta measurement shows the same suite finishing in half the wall clock on a
    machine that is not saturated).

Our own CI confirms the retry mechanics from §4, in the latest hosted run of this workflow
(`gh run view 47247948054`, head `e7b3a91`): `testCrashedAppRecoversToLauncher` appears twice
(`failed (17.696 seconds)` then `failed (16.915 seconds)`) and
`testTwoInstalledAppsLauncherNavigation` twice (`failed (26.253 seconds)`, then again), because both
attempts of both tests failed — the step stayed red, as it must. That run contained **no**
`Timed out while launching application via Xcode` at all (0 matches in the 10 651-line log; the
failures are assertion errors at `Tests/WatchUITests/SmushWatchUITests.swift:166` and `:119`), so it
is a product/test bug to fix separately and it is not evidence about the mitigations in this list.

Things that **do not** help, per the same sources: `xcodebuild -runFirstLaunch`, doing the first
`simctl` call later, booting in the background early (runner-images #15247); raising a *test* timeout
(XCUITest's launch deadline is separate — no public knob was found; searches for
`XCTestConfigurationTimeoutLimit` / an `XCUIApplication` launch-timeout API returned only Appium's own
WebDriverAgent capabilities, <https://github.com/appium/WebDriverAgent/pull/877>).

## 6. Reading of our own step (repo evidence, `apple-simulator.yml`)

* The job has **no `timeout-minutes`** (default 6 h) and the two UI steps have none.
* `-collect-test-diagnostics` is unset, so every failed attempt may pay a 600 s `simctl diagnose`.
* `-test-timeouts-enabled` is unset → the 600 s default applies to any wedged test.
* `-destination-timeout` is unset → 30 s, against a first-`simctl` cost up to 150 s.
* No `-parallel-testing-enabled NO`.
* `-resultBundlePath build/…` is reused across runs; `xcodebuild` errors if the path already exists
  (<https://macrun.dev/guides/ios-ui-testing-automation-xcuitest> "Errors we hit"), so a step re-run
  in the same VM (retry-attempt semantics) can fail for a dumb reason — add `rm -rf`.
* The iPhone UI step is the **third** boot of the job (cause 2) — the structural fix is Phase 2/3 in
  §8, not a flag.
* Nothing in the job prints which tests needed a retry (§4), so a flake that becomes a habit is
  invisible until it becomes permanent.
* The retry plumbing is already observable in our own logs and behaves as §4 describes — see the run
  evidence in §5 (`gh run view 47247948054`). That run failed for assertion reasons with no launch
  timeout at all, so it neither validates nor invalidates the mitigations below; it only shows that a
  genuinely failing test stays red through the retry.

## 7. Recommended diff (apply as-is; changes the two UI steps, the job timeout, and adds two steps)

Not applied here — the brief says the workflow is not mine to edit. Mechanical checks run on this
patch as printed below: `git apply --check` against the file at HEAD succeeds; the patched file parses
with js-yaml 4.3.2 (job `timeout-minutes: 60`, 15 → 17 steps); the four touched `run:` blocks pass
`bash -n`. `actionlint` is not installed on this machine — run it before pushing.

```diff
--- a/.github/workflows/apple-simulator.yml
+++ b/.github/workflows/apple-simulator.yml
@@ -17,6 +17,11 @@
 jobs:
   apple-simulators:
     runs-on: macos-26
+    # A wedged simulator must not hold a hosted runner for the 6-hour default, and every failed
+    # UI attempt used to also pay a 600-second `simctl diagnose` wait. Budget: XcodeGen + build +
+    # two simulator suites with one retry each. If this is ever hit while the log shows real test
+    # failures, raise it deliberately instead of silently.
+    timeout-minutes: 60
     steps:
       - name: Checkout repository
         uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
@@ -27,6 +32,21 @@
           xcodebuild -version
           swift --version
 
+      # The first `xcrun simctl` call of a job starts simdiskimaged, which mounts the simulator
+      # runtime images and on many macos-15/macos-26 VMs first walks one runtime tree; that call
+      # then takes up to ~2.5 minutes (actions/runner-images#15247). Do it in its own bounded step
+      # so the wait is attributed here, with its timing in the log, instead of eating xcodebuild's
+      # 30-second destination timeout or a test runner's launch deadline later in the job.
+      - name: Warm the simulator subsystem (mount runtimes)
+        timeout-minutes: 5
+        run: |
+          xcrun simctl list runtimes
+          time xcrun simctl list -j devices > /dev/null
+          # Simulator stalls on automatic pasteboard sync have been reported to slow UI test runs
+          # (recoursive.com/2020/02/12/obscure_simulator_settings.html). We never touch the
+          # pasteboard; this only removes a host-side worker.
+          defaults write com.apple.iphonesimulator PasteboardAutomaticSync -bool false || true
+
       - name: Fetch QuickJS-NG and sync Apple engine sources
         run: |
           ./scripts/fetch-quickjs.sh
@@ -252,13 +272,28 @@
       - name: Run SmushWatchUITests on watchOS Simulator
         working-directory: clients/apple
         # UI steps retry a failed test once: hosted simulators intermittently time out launching the app
-        # ("Timed out while launching application via Xcode"). Every attempt stays in the .xcresult bundle.
+        # ("Timed out while launching application via Xcode"). Every attempt stays in the .xcresult bundle
+        # (a test that passes on its second attempt still makes xcodebuild exit 0 — see
+        # docs/research/macos-sim-launch-timeouts.md, and the "Report retried UI tests" step below).
         run: |
           mkdir -p build
+          rm -rf build/SmushWatchUITests.xcresult
+          # One booted device at a time on a 3 vCPU / 7 GB runner, and never clones: -parallel-testing-enabled
+          # would boot a full simulator per worker and that contention reads as a launch timeout.
+          xcrun simctl shutdown "${IOS_SIM_UDID}" || true
+          xcrun simctl boot "${WATCH_SIM_UDID}" || true
+          xcrun simctl bootstatus "${WATCH_SIM_UDID}" -b
           xcodebuild test \
             -project Smush.xcodeproj \
             -scheme SmushWatch -only-testing:SmushWatchUITests \
             -retry-tests-on-failure -test-iterations 2 \
+            -test-repetition-relaunch-enabled NO \
+            -parallel-testing-enabled NO \
+            -test-timeouts-enabled YES \
+            -default-test-execution-time-allowance 180 \
+            -maximum-test-execution-time-allowance 300 \
+            -collect-test-diagnostics never \
+            -destination-timeout 120 \
             -destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}" \
             -resultBundlePath build/SmushWatchUITests.xcresult \
             CODE_SIGNING_ALLOWED=NO
@@ -267,8 +302,11 @@
         working-directory: clients/apple
         run: |
           mkdir -p build
+          rm -rf build/SmushPhoneUITests.xcresult
           # Free runner resources and pre-boot the iPhone simulator: a cold boot inside xcodebuild
-          # times out launching the app on hosted runners.
+          # times out launching the app on hosted runners. This is the third simulator boot of the job,
+          # the position measured as slowest on macos-26 (kaeawc/auto-mobile#4095), so it is also the
+          # one that most needs an explicit, bounded boot.
           xcrun simctl shutdown "${WATCH_SIM_UDID}" || true
           xcrun simctl boot "${IOS_SIM_UDID}" || true
           xcrun simctl bootstatus "${IOS_SIM_UDID}" -b
@@ -276,10 +314,36 @@
             -project Smush.xcodeproj \
             -scheme SmushPhone -only-testing:SmushPhoneUITests \
             -retry-tests-on-failure -test-iterations 2 \
+            -test-repetition-relaunch-enabled NO \
+            -parallel-testing-enabled NO \
+            -test-timeouts-enabled YES \
+            -default-test-execution-time-allowance 180 \
+            -maximum-test-execution-time-allowance 300 \
+            -collect-test-diagnostics never \
+            -destination-timeout 120 \
             -destination "platform=iOS Simulator,id=${IOS_SIM_UDID}" \
             -resultBundlePath build/SmushPhoneUITests.xcresult \
             CODE_SIGNING_ALLOWED=NO
 
+      # A test that passes on its retry exits 0 and can therefore go unnoticed while it decays.
+      # xcresulttool keeps one node per attempt, so count them here and make flakes visible in the
+      # job log. (docs/research/macos-sim-launch-timeouts.md §4.)
+      - name: Report retried (flaky) UI tests
+        if: always()
+        working-directory: clients/apple
+        run: |
+          for bundle in build/SmushWatchUITests.xcresult build/SmushPhoneUITests.xcresult; do
+            [ -d "$bundle" ] || continue
+            json="$(xcrun xcresulttool get test-results tests --path "$bundle" 2>/dev/null || true)"
+            [ -n "$json" ] || continue
+            name="$(basename "$bundle" .xcresult)"
+            failed="$(printf '%s' "$json" | grep -c '"result" : "Failed"' || true)"
+            echo "$name: $failed failed attempt node(s) in the bundle"
+            if [ "$failed" -gt 0 ]; then
+              echo "::warning title=Flaky UI tests::${name} recorded ${failed} failed attempt(s); the step passed only because a later attempt succeeded."
+            fi
+          done
+
       - name: Export simulator screenshots from xcresult bundles
         if: always()
         working-directory: clients/apple
```

Notes on the diff, so nothing here reads as more certain than it is:

* `-test-repetition-relaunch-enabled NO` is written explicitly only to document the choice; the
  default is already NO (man page). Drop the line if you prefer fewer flags.
* `-test-timeouts-enabled YES` with a 180 s default allowance is a *behaviour change* for a test that
  legitimately takes longer than that; the `-maximum-test-execution-time-allowance 300` keeps the cap
  above the ~120 s launch window that these reports show, so a merely slow launch is still allowed to
  succeed. If a UI test ever starts timing out at 180 s, raise the default, do not delete the flags.
* `timeout-minutes: 60`: the last full run of this job took ~15 minutes (`gh run view 47247948054`:
  created 01:58:30Z, finished 02:13:51Z), so 60 is ~4× headroom over a healthy run and 6× below the
  default that let another project lose two hosted runners to one hung step (§2.5).
* The `grep -c '"result" : "Failed"'` pattern is the format `xcresulttool get test-results tests`
  emits in the versions the cited tools parse; confirm it on the first green run and adjust the
  pattern if the spacing differs (`"result":"Failed"`). A false `0` is a reporting gap, not a CI risk.
* `defaults write com.apple.iphonesimulator` writes the CI user's host-level defaults; it is
  job-scoped on a hosted runner and irrelevant on a shared Mac, where you would instead do it per
  device with `simctl spawn`.

## 8. Not in the diff (needs an owner decision / more CI data)

1. **Phase 2 — restructure the job so the phone UI launch is not the third boot.** Either move the
   two UI steps into a second job that runs after this one (fresh runner, one boot each — the fix
   kaeawc/auto-mobile#4095 landed on), or reorder so UI suites come first. Cost: a second macOS job
   re-runs XcodeGen + build unless the build is cached/shared.
2. **Phase 3 — split `build-for-testing` / `test-without-building` and warm-launch the app.**
   `xcrun simctl install <udid> <path>.app && xcrun simctl launch <udid> dev.smush.local.phone &&
   xcrun simctl terminate <udid> dev.smush.local.phone` between boot and test, so the first graded
   launch is warm. Flagged as unproven by the project that proposed it
   (<https://github.com/SlyWombat/MegaPDF/issues/487>); the `.app` path is read from the generated
   `.xctestrun`.
3. **Warm launch via `xcrun simctl launch --terminate-running-process <udid> <bundle-id>`** (flag
   name from `xcrun simctl help` in Xcode 26.4, <https://mobster.dev/blog/simctl-commands>): one call
   installs nothing but starts and can replace a running copy, so it is the shorter form of the
   Phase-3 warm-up.
4. **Runtime pinning ≤ the selected Xcode's SDK** in the discover step, replacing the lexicographic
   newest-first sort (which mis-orders `26-10` vs `26-5` and can pick a runtime newer than
   Xcode 26.6's SDK or a future beta). Pattern to copy: helium-swift #300, Mantis #562. Note this is
   a real correctness bug in our current step independent of the launch flake.
5. **Step-level infra retry with a `::warning::` annotation** (re-run the step once only when the log shows
   simulator trouble and no test failed) — Mantis #562's `run_tests`/`grep` pattern.
6. **Per-device `FBLaunchWatchdogScale`** after `bootstatus`, if we ever see `0x8badf00d` in the
   captured logs instead of the XCUITest launch timeout (§3).
7. Reduce what the first launch has to do (app-side): our UI tests install/launch a host that then
   loads QuickJS fixtures. Nothing was measured here; note only that MegaPDF's residual flake was
   purely "the first graded launch is cold", not product logic.

## Sources

Apple / official:
<https://developer.apple.com/documentation/xcode-release-notes/xcode-11-release-notes.md> (CPU
watchdog known issue 54136015 + `FBLaunchWatchdogScale`),
<https://developer.apple.com/documentation/xcode-release-notes/xcode-13-release-notes.md> (test
repetitions),
<https://developer.apple.com/documentation/xcode/organizing-tests-to-improve-feedback> (test-plan
options: Test Timeouts, default/max execution time allowance, Test Repetition Mode, Relaunch Tests
for Each Repetition, Collect Test Diagnostics on Failure),
<https://developer.apple.com/tutorials/data/documentation/xctest/xctestcase/executiontimeallowance.json>
(default 600 s, rounded up, needs `-test-timeouts-enabled YES`),
<https://developer.apple.com/videos/play/wwdc2021/10296/> (repetition modes; "retrying failures can
hide problems"),
<https://keith.github.io/xcode-man-pages/xcodebuild.1.html> (`xcodebuild(1)` man page mirror:
`-destination-timeout` 30 s default, `-parallel-testing-enabled`, `-test-timeouts-enabled`,
`-default-test-execution-time-allowance`, `-maximum-test-execution-time-allowance`,
`-test-iterations`, `-retry-tests-on-failure`, `-test-repetition-relaunch-enabled`,
`-collect-test-diagnostics`, `-resultBundlePath`),
<https://docs.github.com/en/actions/reference/runners/github-hosted-runners> (macos-26 / macos-15
arm64 = 3 vCPU M1, 7 GB RAM, 14 GB SSD).

Runner-image / infrastructure reports:
<https://github.com/actions/runner-images/issues/15247>,
<https://lesstep.com/github-actions/errors/simctl-first-call-slow/>,
<https://github.com/actions/runner-images/issues/12948>,
<https://github.com/actions/runner-images/issues/12862>,
<https://github.com/actions/runner-images/issues/12777>,
<https://github.com/actions/runner-images/issues/13129>.

Case studies with measurements (mitigations):
<https://github.com/SlyWombat/MegaPDF/issues/487> (cause-A cold-launch flake, 3/43 = 7 %, measured
63–79 s launch hangs, why test-side retry cannot catch it, warm-launch idea flagged unproven),
<https://github.com/cloudcaptainai/helium-swift/pull/300> (80 % → 0 %: stable-runtime pin, dedicated
pre-booted device by UDID, `-parallel-testing-enabled NO`; 600 s diagnostics hang),
<https://minuta.tools/docs/600-testing/605-test-run-load/> (240 processes, load 826 → 225, 1279 s →
632 s, exact flag list),
<https://github.com/kaeawc/auto-mobile/issues/4095> (106 boots on `macos-26-arm64`: median 94 s, p95
307 s, max 818 s; third boot in a job owns the tail; retry + erase + shorter bound with retries),
<https://github.com/guoyingtao/Mantis/pull/562> (+ diff: bounded boot, log-classified single retry,
`timeout-minutes: 45`),
<https://github.com/utmapp/UTM/commit/521fafed1fcb30001ddcbd61763cbd1f0bc805c4> (600 s → 25 s with
`-collect-test-diagnostics never`),
<https://github.com/firebase/firebase-ios-sdk/blob/master/scripts/build.sh>,
<https://git.samhuri.net/sjs/actions/commit/1aa937b717a13fa5d75061984928645df5f435e8>,
<https://github.com/openclaw/openclaw/issues/182566> (unbounded watch-sim step lost two hosted
runners),
<https://github.com/hackshare/cosign/blob/refs/heads/main/.github/workflows/ui-tests.yml> (precedent
workflow: `bootstatus -b`, `-parallel-testing-enabled NO`, `-retry-tests-on-failure -test-iterations
2`, `-test-timeouts-enabled YES`, `timeout-minutes: 50`),
<https://github.com/0xMiden/wallet/commit/6b4b8e23c055d9fd2114eb280a4edcd90bdb6bcc> (pre-boot in a
step that overlaps the build, boot retry, CoreSimulatorService restart, `-showdestinations` probe),
<https://github.com/tai2/aco/blob/main/.github/workflows/e2e-ios.yml> (120 s session-create boot
deadline; `bootstatus -b` rationale),
<https://github.com/element-hq/element-x-ios/pull/5530>,
<https://github.com/Bdaya-Dev/patrol/commit/332ab76a65a09138b4babfecdbeee1b7776606c5> (Xcode 26
records these as plain assertion failures),
<https://support.bitrise.io/en/articles/9676562-xcode-the-ios-simulator-has-issues-in-performance-limited-environments>,
<https://circleci.com/blog/xcodebuild-exit-code-65-what-it-is-and-how-to-solve-for-ios-and-macos-builds/>,
<https://www.warpbuild.com/guides/ios-simulator-tests-github-actions>,
<https://www.warpbuild.com/solutions/ios-github-actions>,
<https://xcsteward.com/failures/xcodebuild-timed-out-waiting-for-simulator/>,
<https://xcsteward.com/failures/github-actions-ios-simulator-hang/>,
<https://www.cong-le.com/blog/mach-error-308-parallel-simulator-tests/> (why `shutdown all` is wrong
on a shared Mac),
<https://stackoverflow.com/questions/37922146/xctests-failing-on-physical-device-canceling-tests-due-to-timeout>.

Retry-flag semantics:
<https://macrun.dev/guides/ios-ui-testing-automation-xcuitest> (measured on Xcode 26.6: `TEST
SUCCEEDED`, "3 test runs for 2 tests"; test-timeout flags; simulator hygiene; `resultBundlePath`
already-exists error),
<https://www.simplified.guide/xcuitest/retry-failed-tests>,
<https://www.simplified.guide/xcuitest/test-timeout-set>,
<https://emptytheory.com/blog/retrying-failed-tests-with-xcode-13-and-continuous-integration>,
<https://github.com/a7ex/xcresultparser/issues/67>,
<https://github.com/a7ex/xcresultparser/>,
<https://github.com/a7ex/xcresultparser/releases>,
<https://rubydoc.info/gems/fastlane/Trainer/XCResult/Repetition>,
<https://github.com/XCTestHTMLReport/XCTestHTMLReport/issues/217>,
<https://github.com/bitrise-steplib/steps-xcode-test/issues/187>,
<https://github.com/bitrise-steplib/steps-xcode-test/issues/195>,
<https://augmentedcode.io/tag/testing/> (allowance is inert unless timeouts are enabled),
<https://ecorpit.com/xcode-27-swift-testing-repeat-until-pass-fail/> (SwiftPM differs),
<https://github.com/getsentry/sentry-cocoa/pull/2086>.

Simulator user-default tricks and `simctl` reference:
<https://recoursive.com/2020/02/12/obscure_simulator_settings/> (`PasteboardAutomaticSync`,
`FBLaunchWatchdogScale`),
<https://stackoverflow.com/questions/32184837/ui-testing-failure-neither-element-nor-any-descendant-has-keyboard-focus-on-se>
(the setting does not apply to an already-running simulator),
<https://chromium.googlesource.com/chromium/src.git/+/d1680e3835143c619cedb1d3f3ec6380f2120bbe/ios/build/bots/scripts/iossim_util.py>
(Chromium bots toggling the keyboard pref per UDID),
<https://mobster.dev/blog/simctl-commands> (`simctl help` in Xcode 26.4: `install`,
`launch --terminate-running-process`, `spawn`, `ui`),
<https://showtake.app/blog/simctl> (Xcode 27.2 `simctl` cheat sheet, install/launch/debug),
<https://github.com/callstack/agent-device/pull/1024> (collapsing terminate+launch into one
`simctl launch` call).
<https://stackoverflow.com/questions/55845373/disable-ios-simulator-connect-hardware-keyboard-programmatically>,
<https://github.com/zodl-inc/zodl-ios/actions/runs/26646563445/workflow> (CI job that disables the
hardware keyboard so `typeText` lands — rejected for us, §3).
