# Android instrumented-test CI on GitHub Actions: emulator stability and flake handling

Researched 2026-12-06 from public sources (`reactivecircus/android-emulator-runner` README, `action.yml`,
its own CI workflow and issue tracker; Android developer docs for `AndroidJUnitRunner`, AGP `TestOptions`,
emulator command line, command-line test execution, build-managed devices, AndroidX Test releases; GitHub
Actions docs and changelog; Gradle test-retry plugin repo/issues) plus one local, read-only
`sdkmanager --list` against the real SDK repository, plus one `curl` of `action.yml` at the pinned tag
`v2.38.0` (not just `main`) to confirm every input name and default quoted below exists at that tag.
Research only — **no workflow, Gradle or script file in
the repo was changed, and no emulator was started**; every "expected" number below is a prediction, not an
observation. The proposed patches in §8 were validated offline only: both blocks were extracted back out of
this file and applied with `patch`, the result linted with `actionlint` v1.7.7, the script checked with
`bash -n`, and its failure extractor exercised against synthetic JUnit XML (§9).

Scope: the `emulator` job of `.github/workflows/android.yml` and
`clients/android/scripts/ci-emulator-test.sh`. Related: `docs/research/actions-pins.md` (pinning policy this
doc follows), `docs/research/android-diskfull-test.md` (the disk-full instrumented test), and the Apple job's
existing retry choice (`.github/workflows/apple-simulator.yml:254-262`).

## 1. What we do today (read from the files)

`.github/workflows/android.yml:29-60`, `clients/android/scripts/ci-emulator-test.sh`:

| Aspect | Current setting | Effective value |
| --- | --- | --- |
| Action | `reactivecircus/android-emulator-runner@a421e43` = v2.38.0 | latest release (verified: tag `v2.38.0` → tag object `c9c93e6…` → commit `a421e43…`; `releases/latest` = `v2.38.0`) |
| Runner | `ubuntu-latest` | 4 vCPU / 16 GB / **14 GB SSD** for public repos; `ubuntu-latest` moves to Ubuntu 26.04 (runner-images release notes, Nov 2026) |
| Device | `api-level: 35`, `arch: x86_64`, no `target` | AOSP (`default`) system image, x86_64 |
| `emulator-options` | not set | action default `-no-window -gpu swiftshader_indirect -no-snapshot -noaudio -no-boot-anim` (cold boot, camera unset) |
| `disable-animations` | not set | action default `true` |
| `cores` / `ram-size` / `heap-size` / `disk-size` / `sdcard-path-or-size` / `profile` | not set | action defaults (`cores: 2`, the rest left to `avdmanager`/image defaults) |
| `emulator-boot-timeout` | not set | `600` s |
| KVM | udev-rule step, same snippet GitHub documents | enabled, but never asserted |
| Caching | none — no `actions/cache`, no `gradle/actions/setup-gradle` anywhere in `.github/workflows/` | Gradle re-downloads and the AVD cold-boots on every run |
| Job timeout | none | GitHub default (360 min) — a wedged emulator burns quota instead of failing |
| Isolation | `AndroidJUnitRunner`, no Orchestrator, no `clearPackageData` | all tests of a module share one `Instrumentation` run and one app-data state |
| Retry | none in the Android job (the Apple job uses `-retry-tests-on-failure -test-iterations 2` for UI tests) | first infra hiccup turns the job red |
| Evidence | `upload-artifact` with `if-no-files-found: ignore` over reports + `androidTest-results/` + `build/screenshots/` | a run that produced *no* screenshots is silently green |
| Script | single `./gradlew connectedDebugAndroidTest`, exit code forwarded, `adb pull` of `/sdcard/Android/data/com.smush.app/files/screenshots` | — |

So the pin is current and the KVM step already matches upstream guidance. The gaps are: no acceleration
assertion, no AVD/Gradle caching, no resource sizing, no boot timeout ceiling, no isolated-test infrastructure,
no flake retry, and evidence loss that cannot fail the job.

## 2. Emulator configuration: current upstream recommendations

Upstream = the action's README + `action.yml` + the action's *own* CI workflow
([`main.yml`](https://github.com/ReactiveCircus/android-emulator-runner/blob/main/.github/workflows/main.yml)),
which is the closest thing to a "recommended" config that exists.

* **Version.** v2.38.0 is current (released 2026-07-05, adds build-tools 37.0.0). No upgrade needed; keep the
  SHA pin and the exact `# v2.38.0` comment.
* **`api-level` / `target` / `arch`.** `x86_64` + `target: default` (AOSP, no Google apps) is right for CI on
  Linux KVM runners. Ground truth from a local `sdkmanager --list` (2026-12-06, `cmdline-tools` 24.0.0):
  | api-level | `default` (AOSP) x86_64 | `aosp_atd` x86_64 | `google_apis` x86_64 |
  | --- | --- | --- | --- |
  | 35 | yes | yes | yes |
  | 36 | yes | yes | yes |
  | 37.0 | yes | yes | yes |
  | 37.1 (our `compileSdk`) | **no** | **no** | no — only `google_apis_ps16k` / `google_apis_playstore_ps16k` |
  | 37.2 | no | no | ps16k only |

  Consequence: "run on the exact SDK we compile against" (37.1) is *not* available as an AOSP image; the only
  37.1 x86_64 images are the 16 KB-page `*_ps16k` variants, and whether those boot correctly on GitHub's 4 KB-page
  Linux hosts is not something I can verify from here (the 16 KB doc covers devices/apps, not hosted-runner
  guests: <https://developer.android.com/guide/practices/page-sizes>). Recommendation: keep **API 35** for the
  gating job (it is the config we have green evidence for) and, if broader coverage is wanted, add API 36 or
  37.0 with `target: default` as a separate matrix entry rather than replacing 35.
* **ATD images (`aosp_atd`).** Stripped, headless, boot faster and use less RAM; used by the action's own CI
  matrix (API 34 `aosp_atd`). Measured ~20 % faster by emulator.wtf
  (<https://blog.emulator.wtf/posts/2022-04-15-atd-images>), but *hardware rendering is disabled* and System UI
  is stripped, and AGP's own doc warns screenshot tests that depend on hardware rendering are not supported on
  ATDs (<https://developer.android.com/studio/test/managed-devices>). Our suite *is* screenshot-based
  (`UiAutomation.takeScreenshot()` in `ShellTest.captureScreenshot`, `app/src/androidTest/kotlin/com/smush/app/ShellTest.kt:47-70`),
  so ATD is a follow-up experiment on a branch, not a drive-by change.
* **`disable-animations`** already defaults to `true` in the action; setting it explicitly documents intent, and
  the recommended caching pattern needs it `false` for the snapshot-generating boot and `true` for the test boot.
* **`disable-spellchecker: true`** (action input, default `false`) — the `action.yml` description calls the
  spell checker "a common source of flakiness in text fields". Cheap, harmless for us today (we type no text),
  protects future IME tests.
* **`emulator-options`.** Keep `-no-window -gpu swiftshader_indirect -noaudio -no-boot-anim`; add
  `-camera-back none` (`none` is a documented mode; a camera we never use is one less service) and, once AVD
  snapshot caching is on, replace `-no-snapshot` with `-no-snapshot-save -no-snapshot-update-time`. Semantics
  from the emulator CLI table (<https://developer.android.com/studio/run/emulator-commandline>):
  `-no-snapshot` = full cold boot, load nothing, save nothing; `-no-snapshot-save` = quick boot from the
  snapshot, discard changes on exit; `-no-snapshot-update-time` = avoid the clock jump on restore (explicitly
  recommended "during testing"). `-gpu host` is *not* an option: standard GitHub-hosted Linux runners have no
  GPU (the runners reference lists no GPU under "Standard GitHub-hosted runners";
  <https://docs.github.com/en/actions/reference/runners/github-hosted-runners>).
* **`ram-size` / `cores` / `heap-size`.** The action passes them to `avdmanager`; the action's own CI uses
  `cores: 2, ram-size: 2048M`. 2 048 MB is well inside a 16 GB runner and takes the suite further from the
  low-memory-killer path that turns a Compose test into an intermittent "app died" failure; `-memory` accepts
  1536–8192 MB. No `heap-size` (dalvik heap) change is needed at 2 048 MB RAM. Don't shrink `disk-size`:
  `OutboxDiskFullTest` fakes ENOSPC with `PRAGMA max_page_count` (`docs/research/android-diskfull-test.md`), so a
  small data partition would only add real pressure for other tests.

## 3. KVM: same rule, plus an assertion

Our udev snippet is verbatim what GitHub recommends
(<https://github.blog/changelog/2024-04-02-github-actions-hardware-accelerated-android-virtualization-now-available/>)
and what `architecture-samples` uses. Two additions:

1. **Assert it.** `disable-linux-hw-accel` defaults to `auto`, so if the runner stops exposing a usable
   `/dev/kvm` the emulator silently degrades to software emulation, and the symptom is not "KVM missing" but a
   boot timeout at 600 s or timing-sensitive tests — i.e. it looks exactly like flakiness. `ls -l /dev/kvm` plus
   `"$ANDROID_HOME/emulator/emulator" -accel-check` (documented: "Checks whether a required hypervisor … is
   installed (KVM, WHPX, or HVF)") converts that class of failure into an obvious, non-flaky red step. A hosted
   runner has changed `/dev/kvm` permissions underneath a workflow before
   ([actions/runner-images#8670](https://github.com/actions/runner-images/issues/8670)).
2. **Install `emulator` explicitly** in the sdkmanager step, so the assertion does not depend on the image's
   preinstalled copy at some path that AER is about to update.

## 4. Caching: the two-step AVD snapshot pattern (biggest single win)

The action's documented pattern (<https://github.com/ReactiveCircus/android-emulator-runner/blob/main/README.md#usage--examples>)
is: `gradle/actions/setup-gradle` → `actions/cache` on `~/.android/avd/*` + `~/.android/adb*` → one AER run that
*creates* the snapshot (`force-avd-creation: false`, no `-no-snapshot`, `disable-animations: false`, dummy
script, only on cache miss) → the test AER run with `-no-snapshot-save`. The action's own CI is exactly this,
adding `~/.android/debug.keystore` to the cache paths and `force-avd-creation: false`.

Why this is a *stability* change and not only a speed change: boot time is our dominant infra risk (open
"Timeout waiting for emulator to boot" reports at
[#324](https://github.com/ReactiveCircus/android-emulator-runner/issues/324)), a warm boot leaves less wall
clock inside `timeout-minutes`, and restoring a pristine snapshot per run is more deterministic than a full cold
boot of a freshly created AVD.

Caveats, all documented: caches are capped at 10 GB per repository with 7-day LRU eviction by default
(<https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching>), a system image plus
AVD is multi-GB, and the runner disk is 14 GB — so cache *only* the AVD (not `$ANDROID_HOME`), key it on
api-level + target + arch + action version + OS, and expect cold-boot runs whenever the entry is evicted (the
design must stay correct on a cache miss, which the two-step structure guarantees). A cached AVD that boots
badly has been reported before (<https://github.com/actions/cache/issues/844>), which is why the pattern keeps
the snapshot-creating boot separate from the test boot instead of trusting an arbitrary snapshot.

## 5. Isolation: Android Test Orchestrator, and why *not* `clearPackageData` yet

Android Test Orchestrator runs each test in its own `Instrumentation` invocation: minimal shared state and, most
importantly for us, **a crash takes down only that test's instance, so the rest of the suite still reports**
(<https://developer.android.com/training/testing/instrumented-tests/androidx-test-libraries/runner#use-android-test-orchestrator>).
Enabling it is three lines: `testOptions { execution = "ANDROIDX_TEST_ORCHESTRATOR" }`,
`testInstrumentationRunnerArguments["clearPackageData"] = "true"` (optional), and
`androidTestUtil("androidx.test:orchestrator:<ver>")`; current stable versions are orchestrator 1.6.1 with
runner 1.7.0 — we already pin runner 1.7.0 in `clients/android/gradle/libs.versions.toml`
(<https://developer.android.com/jetpack/androidx/releases/test>). The AGP 9.5 DSL still exposes `execution`,
`animationsDisabled` and `managedDevices`
(<https://developer.android.com/reference/tools/gradle-api/9.5/com/android/build/api/dsl/TestOptions>), and the
property has been settable from the command line since AGP 1.3
(<https://developer.android.com/build/releases/agp-1-3-0-release-notes>).

**Do not turn on `clearPackageData` in the same change.** Orchestrator with that flag runs `pm clear` after
every test — "`pm clear`: deletes all data associated with a package"
(<https://developer.android.com/tools/adb>) — and `ShellTest.captureScreenshot` writes its evidence to
`getExternalFilesDir(null)/screenshots`, i.e. the app-private external directory, which `pm clear` normally
treats as part of that data set (the app-specific-storage doc only promises deletion on uninstall,
<https://developer.android.com/training/data-storage/app-specific>, so the exact behaviour on API 35 must be
confirmed by one CI run before relying on it). Our current pull step runs *after* the whole suite, so if data is
cleared per test we would upload nothing — and with `if-no-files-found: ignore` the job would still be green.
That is precisely the "retry hides a real failure" failure mode, reached from the other direction.

Two clean options, in order of preference:

* **A (recommended now):** enable Orchestrator **without** `clearPackageData`. We get crash isolation and a
  per-test app restart, screenshots keep working, and cross-test data isolation stays the test's own job (the
  suite already does explicit cleanup — `OutboxDiskFullTest` restores the page limit and `deleteDatabase`s).
* **B (prerequisite for `clearPackageData`):** write screenshots through `PlatformTestStorage.openOutputFile()`
  / the `additionalTestOutputDir` mechanism, which AGP collects into
  `module/build/outputs/connected_android_test_additional_output/` for you
  (<https://developer.android.com/reference/androidx/test/platform/io/PlatformTestStorage>), then flip the flag.
  Same change also fixes today's fragility: no `adb pull`, no dependence on the device still being there.

Cost to expect: Orchestrator restarts the app per test, which the Android docs flag as "a possible increase in
test execution time"; the `Outbox*`, `Launcher*` and `Release*` tests (kill/process-restart based) are exactly
the ones that benefit.

## 6. Retrying only the flaky tests, without hiding anything

The suite is where flake is defined, so retry belongs there; the Android docs' own stability page prescribes
retries "at multiple levels" (device reconnect, single test) with the standing rule "*always fix flaky tests*"
(<https://developer.android.com/training/testing/instrumented-tests/stability>).

Ruled out, with reasons:

| Option | Verdict |
| --- | --- |
| `org.gradle.test-retry` | **Does not work for instrumented tests** — it hooks Gradle `Test` tasks; Android connected tasks are not `Test`. Closed as won't-fix upstream ([issue #17](https://github.com/gradle/test-retry-gradle-plugin/issues/17)); latest plugin is 1.6.6 (<https://plugins.gradle.org/plugin/org.gradle.test-retry>). |
| `-e listener` `RunListener` | The runner documents `-e listener` (<https://developer.android.com/reference/androidx/test/runner/AndroidJUnitRunner>) but a listener only *observes*; it cannot re-run a test. Good for flake *metrics*, not for retry. |
| `-e timeout_msec` | Documented as deprecated ("use JUnit's Timeout rule"). |
| JUnit4 `RetryRule` in `@Rule` | Works per test and would even help under Orchestrator, but every attempt collapses into one reported result, so a flake looks like a pass unless the rule also reports it; it cannot help a hung `Instrumentation` (the whole run dies). Deferred: adopt together with B in §5 so the rule can log to test storage. |
| Whole-step retry (`nick-fields/retry` v4.0.0, `retry_on: timeout`, `retry_on_exit_code`; <https://github.com/nick-fields/retry/releases>) | Re-runs the entire suite, so a genuine regression costs a full suite again and a 5-failure signal looks like one. Useful only as an outer guard around *boot/install* failures — which the script can already detect ("no test results produced"). |
| `continue-on-error: true` on the job / `-retry-tests-on-failure`-style blanket retry | Rejected: it is the definition of hiding failures, and it is inconsistent with AC-19's evidence posture (the Apple job's `-retry-tests-on-failure -test-iterations 2` at least keeps every attempt in the `.xcresult`). |
| Build-managed devices (GMD/UTP) | The strategic answer: AGP creates/tears down the device, uses snapshots "to improve device startup time … and restore devices to a clean state between tests", "handles device-related issues", and can snapshot on failure (`testOptions.emulatorSnapshots`, `enableForTestFailures`); needs `-Pandroid.testoptions.manageddevices.emulator.gpu=swiftshader_indirect` on GPU-less runners and `android.experimental.androidTest.numManagedDeviceShards` for sharding (<https://developer.android.com/studio/test/managed-devices>). Out of scope for a flake patch: it replaces the AER step and the manual `adb pull`, and API 35 AOSP/ATD via GMD needs its own soak. Note GMD's retries are *device-level*, and the AGP 9.5 `TestOptions` page lists no `testRetrieval` entry — do not write config for a flag that page does not list. |

**Recommended shape** (§8 patch): two passes inside the existing script.

1. Pass 1 runs the whole suite, unfiltered; its XMLs are archived to `build/android-test-attempt-1/<mod>/`.
2. Retry happens **only if** pass 1 failed **and** the XMLs exist with ≥ 1 executed testcase **and** the number
   of distinct failures ≤ `MAX_RETRY` (12). Zero results ⇒ infra (boot, install, `adb`, task failure with no
   reported test) ⇒ exit with the original status; too many failures ⇒ treat as a regression, not a flake.
3. Pass 2 re-runs exactly the failed `class#method` entries, per module, via
   `-Pandroid.testInstrumentationRunnerArguments.class=A#x,B#y` (the runner's `class` key accepts a
   comma-separated list of `Class#method` entries; AGP has forwarded `-Pandroid.testInstrumentationRunnerArguments.*`
   since 1.3). Per-module tasks are used on purpose: a run-list containing another module's classes would be
   filtered against the wrong test APK.
4. Anything that fails again keeps the job red. Anything that goes red → green is written to
   `build/flaky-reports/flaky-retries.txt`, echoed to the log, and uploaded, so the flake is *recorded* — that
   file is the queue to fix, and the diff of that file between runs is the trend.
5. Green-with-no-screenshots is turned into a failure, closing the `if-no-files-found: ignore` hole.

Properties this keeps honest: at most one retry per test; no retry when the infrastructure never got to run a
test; every attempt's XML preserved; no `continue-on-error`; a passing-on-retry test still prints a loud
`FLAKY:` block and leaves an artifact behind.

## 7. Flake sources in our own tests (found while reading; out of patch scope)

* `ShellTest.captureScreenshot` uses `SystemClock.sleep(150)` and a second `sleep(250)` retry around
  `uiAutomation.takeScreenshot()` — the stability guidance explicitly warns that fixed sleeps make tests
  "unnecessarily slow or flaky" and prescribes `waitUntil`-style conditions instead.
* `app/build.gradle.kts:19` has `androidTestImplementation(libs.androidx.test.ext)` but no explicit
  `libs.androidx.test.runner` (the `:quickjs` module pins it); the runner arrives transitively via
  `ui-test-junit4`. Fine today, one BOM bump away from a runner-version surprise in the flakiest job we have.
* No instrumentation argument sets a per-test timeout, so a wedged Compose test consumes the whole job timeout
  (currently unlimited) instead of failing. A `timeout-minutes: 45` job ceiling is the cheap guard in §8; a real
  per-test ceiling is a `Timeout` rule discussion.
* `-Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true` is already there and is what makes the
  post-run `adb pull` work; keep it.

## 8. Recommended diff (proposal only — not applied)

`.github/workflows/android.yml` (generated with `diff -u` against the file as it stands; verified to apply with
`patch --dry-run` and lint with `actionlint`, §9):

```diff
--- a/.github/workflows/android.yml
+++ b/.github/workflows/android.yml
@@ -29,6 +29,11 @@
           if-no-files-found: ignore
   emulator:
     runs-on: ubuntu-latest
+    timeout-minutes: 45
+    env:
+      AVD_API_LEVEL: '35'
+      AVD_TARGET: default
+      AVD_ARCH: x86_64
     steps:
       - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
       - uses: actions/setup-java@d1374f8ac74474200d16ef8ecee22c7ae7a51880 # v6.3.0
@@ -40,14 +45,55 @@
           echo 'KERNEL=="kvm", GROUP="kvm", MODE="0666", OPTIONS+="static_node=kvm"' | sudo tee /etc/udev/rules.d/99-kvm4all.rules
           sudo udevadm control --reload-rules
           sudo udevadm trigger --name-match=kvm
+      # A silent fallback to software emulation shows up as a boot timeout or as slow, timing-sensitive
+      # tests, i.e. as a flake. Fail here, loudly, instead.
+      - name: Assert KVM acceleration is usable
+        run: |
+          ls -l /dev/kvm
+          "$ANDROID_HOME/emulator/emulator" -accel-check
       - name: Install Android build tools
         run: |
-          "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" 'platforms;android-37.1' 'build-tools;37.0.0' 'ndk;30.0.16248370' 'cmake;4.1.2'
+          "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" 'platforms;android-37.1' 'build-tools;37.0.0' 'ndk;30.0.16248370' 'cmake;4.1.2' 'emulator'
       - run: scripts/fetch-quickjs.sh
-      - uses: reactivecircus/android-emulator-runner@a421e43855164a8197daf9d8d40fe71c6996bb0d # v2.38.0
+      - name: Gradle cache
+        uses: gradle/actions/setup-gradle@8da46b539cd8fe6ab27ca75128919a18d757604c # v6.4.1
+        with:
+          cache-read-only: ${{ github.ref != 'refs/heads/main' }}
+      - name: AVD cache
+        uses: actions/cache@55cc8345863c7cc4c66a329aec7e433d2c1c52a9 # v6.1.0
+        id: avd-cache
+        with:
+          path: |
+            ~/.android/avd/*
+            ~/.android/adb*
+          key: avd-${{ env.AVD_API_LEVEL }}-${{ env.AVD_TARGET }}-${{ env.AVD_ARCH }}-aer2.38.0-${{ runner.os }}
+      # Cold-boot once, on a cache miss only, so the snapshot the test run boots from is clean.
+      - name: Create AVD and snapshot (cache miss)
+        if: steps.avd-cache.outputs.cache-hit != 'true'
+        uses: reactivecircus/android-emulator-runner@a421e43855164a8197daf9d8d40fe71c6996bb0d # v2.38.0
+        with:
+          api-level: ${{ env.AVD_API_LEVEL }}
+          target: ${{ env.AVD_TARGET }}
+          arch: ${{ env.AVD_ARCH }}
+          cores: 2
+          ram-size: 2048M
+          force-avd-creation: false
+          emulator-boot-timeout: 900
+          emulator-options: -no-window -gpu swiftshader_indirect -noaudio -no-boot-anim -camera-back none
+          disable-animations: false
+          script: echo "Generated AVD snapshot for caching."
+      - name: Run instrumented tests
+        uses: reactivecircus/android-emulator-runner@a421e43855164a8197daf9d8d40fe71c6996bb0d # v2.38.0
         with:
-          api-level: 35
-          arch: x86_64
+          api-level: ${{ env.AVD_API_LEVEL }}
+          target: ${{ env.AVD_TARGET }}
+          arch: ${{ env.AVD_ARCH }}
+          cores: 2
+          ram-size: 2048M
+          force-avd-creation: false
+          emulator-options: -no-snapshot-save -no-window -gpu swiftshader_indirect -noaudio -no-boot-anim -camera-back none -no-snapshot-update-time
+          disable-animations: true
+          disable-spellchecker: true
           script: ./clients/android/scripts/ci-emulator-test.sh
       - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
         if: always()
@@ -57,4 +103,6 @@
             clients/android/**/build/reports/
             clients/android/**/build/outputs/androidTest-results/
             clients/android/build/screenshots/
+            clients/android/build/android-test-attempt-1/
+            clients/android/build/flaky-reports/
           if-no-files-found: ignore
```

The three new action dependencies are pinned the way `docs/research/actions-pins.md` requires (annotated tag →
tag object → commit; verified 2026-12-06 with `gh api`): `actions/cache` `v6.1.0` →
`55cc8345863c7cc4c66a329aec7e433d2c1c52a9`, `gradle/actions` `v6.4.1` →
`8da46b539cd8fe6ab27ca75128919a18d757604c` (`setup-gradle` is a subdirectory of that repo), and the AER pin is
already `v2.38.0` = `a421e43855164a8197daf9d8d40fe71c6996bb0d`.

`clients/android/scripts/ci-emulator-test.sh`:

```diff
--- a/clients/android/scripts/ci-emulator-test.sh
+++ b/clients/android/scripts/ci-emulator-test.sh
@@ -1,14 +1,116 @@
 #!/usr/bin/env bash
 # Runs instrumented tests on the CI emulator and pulls screenshot evidence; exits with the test status.
+#
+# A failed test is retried exactly once, in isolation, and only when the first pass actually
+# executed tests: a second attempt that also fails keeps the job red, and everything that went
+# red then green is written to build/flaky-reports/flaky-retries.txt so a flake is visible in the
+# artefacts instead of hidden. Missing results or missing screenshots are failures, not skips.
 set -u
 cd "$(dirname "$0")/.."
-./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true
-test_status=$?
+
+# More first-pass failures than this is a broken build or a dead emulator, not a flake: don't retry.
+MAX_RETRY=12
+MODULES=(app quickjs)
+
+# Failing "class#method" entries in the JUnit XMLs AGP writes for a connected test run.
+failed_tests() { # $1 = directory of connected XML results
+  [ -d "$1" ] || return 0
+  find "$1" -name '*.xml' -print0 | xargs -0 cat 2>/dev/null | awk '
+    {
+      if (match($0, /<testcase[ \t]/)) {
+        tag = $0
+        n = "-"; c = "-"
+        if (match(tag, /name=["][^"]*["]/))      { n = substr(tag, RSTART + 6, RLENGTH - 7) }
+        if (match(tag, /classname=["][^"]*["]/))  { c = substr(tag, RSTART + 11, RLENGTH - 12) }
+        pending = c "#" n
+        if (tag ~ /\/>[ \t]*$/) { pending = "" }   # self-closed: no <failure> child possible
+      } else if (pending != "" && ($0 ~ /<failure/ || $0 ~ /<error/)) {
+        print pending; pending = ""
+      } else if ($0 ~ /<\/testcase>/) {
+        pending = ""
+      }
+    }' | sort -u
+}
+
+testcase_count() { # $1 = directory of connected XML results
+  [ -d "$1" ] || { echo 0; return 0; }
+  find "$1" -name '*.xml' -print0 | xargs -0 cat 2>/dev/null | grep -c '<testcase[ \t]' || true
+}
+
 mkdir -p build
-rm -rf build/screenshots
-if ! adb pull /sdcard/Android/data/com.smush.app/files/screenshots build/screenshots; then
-  rm -rf build/screenshots
-  adb pull /storage/emulated/0/Android/data/com.smush.app/files/screenshots build/screenshots || true
+rm -rf build/screenshots build/flaky-reports build/android-test-attempt-1
+mkdir -p build/flaky-reports
+
+pull_screenshots() { # $1 = destination directory
+  mkdir -p "$1"
+  adb pull /sdcard/Android/data/com.smush.app/files/screenshots "$1" >/dev/null 2>&1 \
+    || adb pull /storage/emulated/0/Android/data/com.smush.app/files/screenshots "$1" >/dev/null 2>&1 \
+    || true
+}
+
+# ---- attempt 1: the whole suite, no filters ------------------------------------------------------
+./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true
+status=$?
+pull_screenshots build/screenshots
+
+executed=0
+failed_all=""
+for mod in "${MODULES[@]}"; do
+  dir="$mod/build/outputs/androidTest-results/connected"
+  executed=$((executed + $(testcase_count "$dir")))
+  if [ -d "$dir" ]; then
+    mkdir -p "build/android-test-attempt-1/$mod"
+    cp -r "$dir" "build/android-test-attempt-1/$mod/" 2>/dev/null || true
+  fi
+  f="$(failed_tests "$dir")"
+  [ -n "$f" ] && failed_all="$failed_all$f
+"
+done
+
+if [ "$status" -eq 0 ]; then
+  :
+elif [ "$executed" -eq 0 ]; then
+  echo "instrumented run produced no test results: treating as infrastructure failure, not retrying" >&2
+  exit "$status"
+elif [ "$(printf '%s\n' "$failed_all" | grep -c . )" -gt "$MAX_RETRY" ]; then
+  echo "$(printf '%s\n' "$failed_all" | grep -c . ) tests failed on the first pass (> $MAX_RETRY): not a flake, not retrying" >&2
+  exit "$status"
+else
+  # ---- attempt 2: only the tests that failed, per module, one pass, results kept separate --------
+  retried=0
+  for mod in "${MODULES[@]}"; do
+    f="$(failed_tests "$mod/build/outputs/androidTest-results/connected")"
+    [ -n "$f" ] || continue
+    list="$(printf '%s\n' "$f" | paste -sd, -)"
+    echo "retrying $(printf '%s\n' "$f" | wc -l) failed test(s) in :$mod once: $list"
+    retried=1
+    ./gradlew ":$mod:connectedDebugAndroidTest" \
+      "-Pandroid.testInstrumentationRunnerArguments.class=$list" \
+      -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true
+    retry_status=$?
+    if [ "$retry_status" -ne 0 ]; then
+      echo "test(s) failed again on retry in :$mod -> staying red" >&2
+      status=$retry_status
+    else
+      printf '%s\n' "$f" | sed "s|^|$mod: |" >> build/flaky-reports/flaky-retries.txt
+    fi
+  done
+  if [ "$retried" -eq 0 ]; then
+    # non-zero exit with no failing testcase in the XMLs: the task itself failed (install, adb, boot)
+    echo "instrumented run failed without reporting a failing test: not retrying" >&2
+  fi
+  pull_screenshots build/screenshots
+fi
+
+if [ -n "$(cat build/flaky-reports/flaky-retries.txt 2>/dev/null)" ]; then
+  echo "FLAKY: $(wc -l < build/flaky-reports/flaky-retries.txt) test(s) passed only after a retry:" >&2
+  sed 's/^/  /' build/flaky-reports/flaky-retries.txt >&2
+fi
+
+if [ "$status" -eq 0 ] && [ -z "$(find build/screenshots -name '*.png' -print -quit 2>/dev/null)" ]; then
+  echo "instrumented run is green but no screenshot evidence was pulled" >&2
+  status=1
 fi
+
 ls -la build/screenshots || true
-exit "$test_status"
+exit "$status"
```

Deliberately *not* in the patch: `target: aosp_atd`, `profile:` (changes the screen our Compose matchers see —
verify with `avdmanager list device` first), Orchestrator, sharding, a matrix, and `api-level` changes. Add
those one at a time, each with its own CI run, or the flake signal becomes unattributable.

## 9. Validation actually performed here (and what still needs a CI run)

Done locally, in `.work-research-android-emu-flake/` (scratch, gitignored):

* Both fenced blocks in §8 were extracted back out of this document and applied with `patch` to pristine copies
  of the two real files → exit 0; the checks below were then run on those applied results.
* `actionlint` v1.7.7 (`go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7 <applied workflow>`) → exit 0,
  no findings. The workflow was also written out in full, not only as a patch, and linted that way.
* `bash -n` on the applied script → clean.
* The failure extractor was run against synthetic JUnit XML (a passing self-closed testcase, a `<skipped/>`
  testcase, a multi-line `<failure>` with a stack trace, an `<error>` testcase, an empty suite, a missing
  directory, and a duplicated file): output was exactly
  `com.smush.app.LauncherTwoAppsTest#bothInstalledAppsRemainReachable` and
  `com.smush.app.OutboxPersistenceTest#survivesReopen`, deduplicated, and the executed-test count was 5 / 0 / 0.
  No real test data or device was involved.
* `gh api` tag → commit resolution for the three pins above; `sdkmanager --list` for the image table in §2.

Still needs one real CI run each (do not claim them in `docs/STATUS.md` before then):

1. Snapshot cache hit *and* miss, and the wall-clock/boot-time delta (`-no-snapshot` vs `-no-snapshot-save`).
2. `class#method` run-list retry accepted by AGP 9.5 for two modules, including that attempt-1 XMLs survive.
3. That `-camera-back none` and `-no-snapshot-update-time` are accepted by emulator 37.x on API 35 AOSP.
4. Whether the QuickJS fault tests still behave identically at an explicit `ram-size: 2048M` — that is an
   increase over the unset default we run today, and `QuickJsEngineFaultTest` is exactly the memory-exhaustion
   sensitive case, so the first run must confirm it rather than assume it.
5. `aosp_atd` only if screenshots still come out non-empty (`ShellTest` PNGs > 0 bytes) — the ATD caveats in §2.
6. Orchestrator-without-`clearPackageData`: suite duration delta and that every test class still passes when the
   app restarts between tests (`OutboxKillTest` in particular).
7. Whether `pm clear` really removes `/sdcard/Android/data/<pkg>/files` on API 35 — prerequisite for option B.

## 10. Sources

* AER README (KVM snippet, AVD-snapshot caching pattern, config table, default `emulator-options`):
  <https://github.com/ReactiveCircus/android-emulator-runner/blob/main/README.md>
* AER `action.yml` (input defaults: `target: default`, `arch: x86`, `cores: 2`, `force-avd-creation: true`,
  `emulator-boot-timeout: 600`, `disable-animations: true`, `disable-spellchecker: false`,
  `disable-linux-hw-accel: auto`, node24 runtime):
  <https://github.com/ReactiveCircus/android-emulator-runner/blob/main/action.yml>
* AER releases / pin verification: <https://github.com/reactivecircus/android-emulator-runner/releases>
* AER's own CI (AVD cache paths incl. `debug.keystore`, `aosp_atd` matrix entry, `-no-snapshot-save`,
  `ram-size: 2048M`, `channel: canary`):
  <https://github.com/ReactiveCircus/android-emulator-runner/blob/main/.github/workflows/main.yml>
* AER boot-timeout and device-offline flake reports:
  <https://github.com/ReactiveCircus/android-emulator-runner/issues/324>,
  <https://github.com/ReactiveCircus/android-emulator-runner/issues/55>
* GitHub changelog, hardware-accelerated Android virtualisation + udev snippet:
  <https://github.blog/changelog/2024-04-02-github-actions-hardware-accelerated-android-virtualization-now-available/>
* GitHub-hosted runners reference (4 vCPU / 16 GB / 14 GB SSD on standard Linux; nested virt on Linux only; no
  GPU on standard runners): <https://docs.github.com/en/actions/reference/runners/github-hosted-runners>
* `/dev/kvm` permission change under workflows: <https://github.com/actions/runner-images/issues/8670>;
  image-movement notes (`ubuntu-latest` → Ubuntu 26.04): <https://github.com/actions/runner-images/releases>
* Emulator command-line semantics (`-no-snapshot`, `-no-snapshot-save`, `-no-snapshot-update-time`,
  `-camera-back none`, `-memory`, `-gpu`, `-accel-check`):
  <https://developer.android.com/studio/run/emulator-commandline>
* AndroidJUnitRunner execution options (`-e class` list, `-e listener`, `numShards`/`shardIndex`,
  `timeout_msec` deprecated): <https://developer.android.com/reference/androidx/test/runner/AndroidJUnitRunner>
* Android Test Orchestrator (`execution`, `clearPackageData`, per-test `Instrumentation`, crash isolation, cost):
  <https://developer.android.com/training/testing/instrumented-tests/androidx-test-libraries/runner>
* Big-test stability guidance (no sleeps, wait-until, retries at multiple levels, GMD):
  <https://developer.android.com/training/testing/instrumented-tests/stability>
* AGP `TestOptions` DSL 9.5 (`execution`, `animationsDisabled`, `managedDevices`; no `testRetrieval`):
  <https://developer.android.com/reference/tools/gradle-api/9.5/com/android/build/api/dsl/TestOptions>
* Build-managed devices (snapshots, device-issue handling, ATD + hardware-rendering warning,
  `-Pandroid.testoptions.manageddevices.emulator.gpu=swiftshader_indirect`, sharding flag):
  <https://developer.android.com/studio/test/managed-devices>
* Command-line test running + XML results location:
  <https://developer.android.com/studio/test/command-line>; `-Pandroid.testInstrumentationRunnerArguments.*`
  since AGP 1.3: <https://developer.android.com/build/releases/agp-1-3-0-release-notes>
* AndroidX Test versions (orchestrator 1.6.1, runner 1.7.0 stable):
  <https://developer.android.com/jetpack/androidx/releases/test>
* Test storage / `additionalTestOutputDir` collection:
  <https://developer.android.com/reference/androidx/test/platform/io/PlatformTestStorage>
* `adb shell pm clear` semantics: <https://developer.android.com/tools/adb>; app-specific storage removal
  semantics: <https://developer.android.com/training/data-storage/app-specific>
* Gradle test-retry plugin and its instrumented-test limitation (issue #17, closed as won't-fix):
  <https://github.com/gradle/test-retry-gradle-plugin/>,
  <https://github.com/gradle/test-retry-gradle-plugin/issues/17>,
  <https://plugins.gradle.org/plugin/org.gradle.test-retry>
* `nick-fields/retry` v4.0.0 (step-level retry, `retry_on: timeout|error`):
  <https://github.com/nick-fields/retry/releases>
* Actions/cache limits and the cached-AVD boot issue:
  <https://github.com/actions/cache/blob/main/README.md>,
  <https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching>,
  <https://github.com/actions/cache/issues/844>
* ATD image characteristics and measurement:
  <https://android-developers.googleblog.com/2021/10/whats-new-in-scalable-automated-testing.html>,
  <https://blog.emulator.wtf/posts/2022-04-15-atd-images>,
  <https://stackoverflow.com/questions/79040976/difference-between-aosp-atd-and-default-android-system-image>
* 16 KB page sizes (why the only API 37.1 x86_64 images are `*_ps16k`):
  <https://developer.android.com/guide/practices/page-sizes>
