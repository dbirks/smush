# Android toolchain pin currency (2026-12-05)

Read-only research: **nothing in `clients/android/**` or `.github/workflows/**` was modified**.
Date of check: 2026-12-05. Only `docs/research/android-toolchain-2026-12-05.md` was written.

Method (all commands run locally, no CI re-run, no emulator started, no build executed):

- Pins read from `clients/android/gradle/libs.versions.toml`,
  `clients/android/gradle/wrapper/gradle-wrapper.properties`,
  `clients/android/{app,core,quickjs}/build.gradle.kts`,
  `clients/android/quickjs/src/main/cpp/CMakeLists.txt`,
  `.github/workflows/android.yml`, `clients/android/README.md`.
- Latest Maven versions: `maven-metadata.xml` from
  `https://dl.google.com/dl/android/maven2/<group path>/maven-metadata.xml` (AGP, Compose, androidx)
  and `https://repo1.maven.org/maven2/<group path>/maven-metadata.xml` (Kotlin, kotlinx, okhttp, tink, junit).
  Release dates from `Last-Modified` of the artifact `.pom` (`curl -sSI`) where that header exists,
  otherwise from GitHub release/tag `published_at` (`gh api repos/<o>/<r>/releases`) or the official
  androidx release-notes page.
- Gradle: `https://services.gradle.org/versions/current`.
- SDK repo metadata (platform / build-tools / NDK / CMake / cmdline-tools / emulator / system images):
  `https://dl.google.com/android/repository/repository2-3.xml` and
  `https://dl.google.com/android/repository/sys-img/google_apis/sys-img2-3.xml`, filtered on
  `channel_ref`/`<preview>` so "stable" means the stable channel, not an rc/beta whose path contains no marker.
- Actions / NDK / runner images / Temurin: `gh api repos/<o>/<r>/releases/latest`, GitHub contents API,
  `https://api.adoptium.net/v3/assets/latest/<feature>/hotspot`.
- Vulnerabilities: OSV query API
  (`curl -s https://api.osv.dev/v1/query -d '{"package":{"name":"<g>:<a>","ecosystem":"Maven"},"version":"<v>"}'`).
- Local tool versions: `~/.local/share/smush-tools/{jdk,android-sdk}`, `sdkmanager --version`.

## Verdict

**Nothing is behind, and nothing in the Android dependency set has a known vulnerability at its pinned
version.** The pins are the current stable releases almost everywhere; Kotlin 2.5.0 and Compose BOM
2026.12.00 are 3 days old (published 2026-12-02, i.e. the same day as the adjacent
`docs/research/actions-pins-2026-12-05.md` audit cycle), which means they are *current* but very
freshly cut — see "Freshness risk" below.

The only genuine currency gaps are deliberate/structural, not dependency drift:

1. `targetSdk = 37` while `compileSdk = 37.1` (SDK-level gap in our own DSL, not a version pin).
2. CI emulator `api-level: 35` while we compile against 37.1 — already analysed and *intentionally*
   kept in `docs/research/android-emulator-ci.md` §"api-level / target / arch"; re-confirmed below.
3. CI runs on `ubuntu-24.04`; an `ubuntu-26.04` image now exists (image bump = whole-repo decision).
4. `androidx.compose.material:material-icons-core` is a **frozen** artifact (last release ever: 1.7.8,
   Feb 2025); it will stay "behind" forever and should be replaced rather than bumped.

## Security first

OSV (Maven ecosystem, pinned version) returned `{}` — **no known advisories** — for every pinned coordinate:

| Coordinate (pinned) | OSV `/v1/query` at pinned version |
|---|---|
| `com.android.tools.build:gradle:9.5.3` | `{}` |
| `com.android.tools.lint:lint-gradle:9.5.3` | `{}` |
| `org.jetbrains.kotlin:kotlin-gradle-plugin:2.5.0` | `{}` |
| `org.jetbrains.kotlin:kotlin-stdlib:2.5.0` | `{}` |
| `androidx.compose:compose-bom:2026.12.00` | `{}` |
| `androidx.compose.ui:ui:1.13.1` (BOM-resolved) | `{}` |
| `androidx.activity:activity:1.13.0` | `{}` |
| `androidx.test:runner:1.7.0`, `androidx.test.ext:junit:1.3.0` | `{}` |
| `org.jetbrains.kotlinx:kotlinx-serialization-json:1.13.0` | `{}` |
| `com.squareup.okhttp3:okhttp:5.5.1` | `{}` |
| `com.google.crypto.tink:tink:1.24.0` | `{}` |
| `junit:junit:4.13.2` | `{}` |
| `dev.gradleplugins:gradle-api:9.9.3` | `{}` |

Querying OSV *without* a version shows the historical advisories and that they are all fixed long ago —
e.g. `GHSA-3cqm-mf7h-prrj` / CVE-2021-0341 (OkHttp `OkHostnameVerifier` accepts the wrong certificate,
Android 8.1–11) and `GHSA-g5vf-v6wf-7w2r` (Tink < 1.5 ciphertext malleability). Both are far below our pins,
so they are not actionable. Source: `https://api.osv.dev/v1/query`.

Side note that *is* worth a line: JetBrains states Kotlin 2.5.0 "fixes four security issues and updates
seven third-party dependencies" (<https://blog.jetbrains.com/kotlin/2026/12/kotlin-2-5-0-released/>), so
staying on 2.4.x would have been the insecure choice; we are on 2.5.0 already.

## Table

"Behind?" is judged against the latest **stable** release. Alpha/beta/rc rows are listed as awareness only.

| Component | Pinned | Latest stable | Released | Behind? | Breaking / notes worth knowing |
|---|---|---|---|---|---|
| AGP (`agp`) | 9.5.3 | 9.5.3 (9.6.0-alpha08 in dev) | pom `Last-Modified` 2026-11-25; 9.5.0 2026-10-28, 9.5.1 2026-11-05, 9.5.2 2026-11-20 | **No** | AGP 9.5 compatibility table: Gradle **9.6.0 min/default**, JDK **17 min/default**, SDK Build Tools **36.0.0 min/default**, NDK default 28.2.13676358, max API level **37**. Our Gradle 9.9.3 and JDK 21 satisfy it. 9.5.1/9.5.3 fixed no public issues; 9.5.2 fixed fat-aar resource merge (#581925548) and Isolated-projects failure (#582417470). <https://developer.android.com/build/releases/past-releases/agp-9-5-0-release-notes> |
| Gradle wrapper | 9.9.3 (+sha256) | 9.9.3 | 2026-11-27 (`versions/current`) | **No** | Wrapper `distributionSha256Sum` matches the published checksum byte-for-byte (`4f2135b741f272acc8…1e4b`). 9.10 exists only as a nightly snapshot as of today. 9.9.2 (11-19) and 9.9.1 (11-10) are superseded patch releases, so do not downgrade. <https://services.gradle.org/versions/current> |
| Kotlin (`kotlin`) | 2.5.0 | 2.5.0 | 2026-12-02 | **No** (3 days old) | New in 2.5.0 that touches us: compiler now **requires JDK 17+ to run** (we use 21 → fine); **`kotlin-android` plugin integration deprecated** in favour of AGP's built-in Kotlin — we only use `kotlin.jvm`/`kotlin.jvm`-side plugins, so unaffected; `-language-version 2.0/2.1` removed; unused-return-value checker **on by default** (new warnings possible in `:core`); Kotlin declares full support for Gradle **8.14–9.8.1** and says newer Gradle works "with possible deprecation warnings" — we are on 9.9.3, above the documented range. <https://blog.jetbrains.com/kotlin/2026/12/kotlin-2-5-0-released/>, <https://github.com/JetBrains/kotlin/releases/tag/v2.5.0> |
| Compose BOM (`compose-bom`) | 2026.12.00 | 2026.12.00 | pom 2026-12-02 | **No** | Maps to Compose UI/foundation/runtime **1.13.1** (patch over the 1.13.0 that BOM 2026.11.01 carried, released 2026-11-19) and Material3 **1.5.0**; 1.14.0-alpha02 / material3 1.6.0-alpha02 exist. Deps are BOM-managed, so `ui-test-junit4`/`material3` versions are not independently pinned — do not add explicit versions. <https://developer.android.com/jetpack/androidx/releases/compose>, <https://dl.google.com/dl/android/maven2/androidx/compose/compose-bom/2026.12.00/compose-bom-2026.12.00.pom> |
| `androidx.activity:activity-compose` (`activity`) | 1.13.0 | 1.13.0 | 2026-09-23 (release notes table) | **No** | 1.14.0-alpha03 is the only newer channel; `maven-metadata.xml` `lastUpdated` (2026-09-23) for this group is stale relative to the alpha listings, so trust the release-notes page for dates. <https://developer.android.com/jetpack/androidx/releases/activity> |
| `androidx.compose.material3:material3` | via BOM | 1.5.0 | 2026-12-02 | **No** (BOM gives it) | — |
| `androidx.compose.material:material-icons-core` | via BOM → 1.7.8 | **1.7.8 (artifact frozen)** | 2025-02-12 (metadata `lastUpdated`) | N/A — cannot be bumped | Compose Material (M2) group is deprecated in favour of Material 3; `material-icons-core` has had no release since 1.7.8 and BOM 2026.12.00 still pins it to 1.7.8. Replace with the Material 3 icon artifact/`material-icons-extended` (or hand-rolled `ImageVector`s) in a code change; currency tooling will otherwise report it permanently stale. <https://dl.google.com/dl/android/maven2/androidx/compose/material/material-icons-core/maven-metadata.xml> |
| `kotlinx-serialization-json` | 1.13.0 | 1.13.0 | 2026-11-11 (`v1.13.0` tag) | **No** | — | <https://github.com/Kotlin/kotlinx.serialization/releases> |
| `com.squareup.okhttp3:okhttp` (+ `mockwebserver`, `okhttp-tls`) | 5.5.1 | 5.5.1 | pom 2026-10-22 | **No** | Same `okhttp` version ref drives all three artifacts — keep them in lockstep. No 5.6 line exists yet. |
| `com.google.crypto.tink:tink` | 1.24.0 | 1.24.0 | pom 2026-10-16 | **No** | `:core` exposes it as `api(...)`, so a bump is a compile-visible change for consumers of `:core`; nothing to do today. |
| `junit:junit` | 4.13.2 | 4.13.2 | 2021-02-13 (final) | **No** | JUnit 4 is in maintenance; there will be no 4.13.3. Migration to JUnit 5/JUnit+Robolectric or `androidx.test` is a code decision, not a pin bump. |
| `androidx.test.ext:junit` | 1.3.0 | 1.3.0 | group last updated 2026-11-09/11 | **No** | 1.4.0-alpha04 exists. Same androidx.test train as `runner`. <https://developer.android.com/jetpack/androidx/releases/test> |
| `androidx.test:runner` | 1.7.0 | 1.7.0 | group last updated 2026-11-09/11 | **No** | 1.8.0-alpha04 exists. Note the docs page example block also lists `truth:1.7.0`, confirming 1.7.0 is the current stable train. |
| `compileSdk` | `release(37) { minorApiLevel = 1 }` (platform `android-37.1`) | **platform `android-37.2`** | stable channel (`repository2-3.xml`, `channel-0`, no `<preview>`) | **Yes, one minor behind** | Newest stable platform is 37.2 (37.0 and 37.1 also stable; `android-38.0-beta1` and `37.2-beta1..3` are preview). Whether AGP 9.5.3 accepts `minorApiLevel = 2` was **not verified** (no build run); AGP 9.5 documents "maximum API level 37". Do not bump on paper — try `:app:assembleDebug` first. |
| `targetSdk` | 37 (major only) | 37 / platform 37.2 | — | Gap, not a stale pin | We compile against 37.1 and target 37. Intentional; worth a comment in the two modules so a future auditor does not "fix" it into an accidental behaviour change (targetSdk changes runtime behaviour). |
| `buildToolsVersion` | 37.0.0 | 37.0.0 | — | **No** | `build-tools;38.0.0-rc1` is pre-release; AGP 9.5 minimum is 36.0.0. Latest listed stable is exactly 37.0.0. |
| `ndkVersion` | 30.0.16248370 | 30.0.16248370 (NDK r30 LTS) | r30 stable 2026-09-08 | **No** | r31 (`ndk;31.0.16996043`) is **beta** (`channel-1`, `<preview>1`, archive `android-ndk-r31-beta1-*.zip`). r30 = clang-r574158c, sysroot max API 37, LTO/exception-handler segfault and AArch64 codegen fixes. <https://github.com/android/ndk/releases>, <https://en.wikipedia.org/wiki/Android_NDK> |
| CMake (Gradle-specified `version`) | 4.1.2 | 4.1.2 (Android SDK repo) | — | **No** | The Android SDK repo offers no stable cmake newer than 4.1.2 (`4.0.3/4.1.0/4.1.1/4.1.2`); upstream Kitware is at **4.5.1** (2026-11-19) but only what Google ships under `cmake;<v>` is installable on the runner. `CMakeLists.txt` requires only `cmake_minimum_required(VERSION 3.22)`, so 4.1.2 is comfortably in range. <https://api.github.com/repos/Kitware/CMake/releases/latest> |
| CI JDK (`actions/setup-java`) | temurin `'21'` | 21 → `jdk-21.0.13.1+2`; JDK 25 LTS available (`25.0.5.1+2`) | 21.0.13.1 patch is current for the LTS line | **No** (line still supported) | AGP 9.5 defaults to JDK 17, min 17; `:core` sets `jvmToolchain(21)`, so moving the *CI* JDK to 25 also requires the toolchain and CI image to agree. AGP 9.5.0-alpha08 fixed the JDK 25 `generateReleaseRFile` warning (#550220873), i.e. JDK 25 is workable but is a deliberate migration, not a pin fix. <https://api.adoptium.net/v3/assets/latest/21/hotspot?image_type=jdk&os=linux&architecture=x64> |
| CI OS (`runs-on`) | `ubuntu-24.04` | `ubuntu-26.04` image exists (`ubuntu26/20261129.15`) | 24.04 image refreshed 2026-11-29 | **No (deliberate)** | The pin is explained in-file (WF-07: the rolling label changes the preinstalled SDK/KVM stack). If 26.04 is ever adopted note it ships **command-line tools 20.0** and **JDK 25 as default**, vs 24.04's cmdline-tools 12.0 / default JDK 17.0.21; both still ship build-tools 37.0.0, CMake 3.31.5+4.1.2 and NDK 30.0.16248370, so our explicit `sdkmanager` install list stays correct. <https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md>, `…/Ubuntu2604-Readme.md` |
| CI `sdkmanager` bootstrap (`cmdline-tools/latest`) | image-preinstalled `latest` alias (24.0 on the current 24.04 image; README records "Command Line Tools 12.0") | repo currently serves `cmdline-tools;24.0` behind `latest` | — | **No (by design)** | Both jobs call `"$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager"` rather than installing a pinned `cmdline-tools;<v>` — that alias is **not** pinned (currently 24.0). Accepted for bootstrapping only: everything actually used is explicitly pinned. Local SDK's `sdkmanager --version` is `1.1.16919734` (CTS 21.0), so CI and laptop already resolve different `latest` builds; harmless. |
| CI emulator `api-level` | 35 (x86_64, `target` unset → `default`) | newer bootable stable option is **37.0** | — | **Behind on purpose** | System-image availability from `sys-img2-3.xml`: `android-35`, `android-36`, `android-36.1`, `android-37.0` each have `google_apis;x86_64`; **`android-37.1` and `android-37.2` have only `*_ps16k` variants for x86_64** — so an AOSP/`default` image on our exact `compileSdk` does not exist. This matches the prior conclusion in `docs/research/android-emulator-ci.md` (keep 35 as the green-gated config; add 36/37.0 as an extra matrix entry if coverage is wanted, don't replace). |
| `reactivecircus/android-emulator-runner` | `a421e43…` # v2.38.0 | v2.38.0 | 2026-07-05 | **No** | v2.38.0 = build-tools 37.0.0. `api-level` accepts dotted/arbitrary values (`35-ext15`, `Baklava`, `android-desktop` target) and `system-image-api-level` lets image ≠ platform; `google_apis_ps16k` is a valid `target` since v2.35.0, so a 16 KB-page experiment is *possible* with this action version. <https://github.com/ReactiveCircus/android-emulator-runner/releases/tag/v2.38.0> |
| Other CI actions | `checkout` v7.0.1, `setup-go` v7.1.0, `setup-java` v6.3.0, `setup-node` v7.2.0, `upload-artifact` v7.0.2, `gradle/actions/setup-gradle` v6.4.1 | all of these **are** `releases/latest` | checkout 2026-07-20, setup-go 2026-11-17, setup-java 2026-11-14, setup-node 2026-12-02, upload-artifact 2026-10-07, setup-gradle 2026-10-28 | **No** | SHA pins match the tags (covered in detail in `docs/research/actions-pins-2026-12-05.md`). `setup-node` v7.2.0 is 3 days old. |
| Node for the conformance report | `'26'` | — | — | Not assessed here | Out of scope for the Android toolchain; noted only because the same workflow sets it. |
| `go-version-file: go.mod` | from `go.mod` | — | — | Not assessed here | Go toolchain is covered by `docs/research/toolchain-2026-12-04.md`. |
| Local toolchain (`~/.local/share/smush-tools`) | jdk = Temurin **21.0.13.1+2**; SDK `platforms: android-37.0, android-37.1`; `build-tools: 36.0.0, 37.0.0`; `ndk: 30.0.16248370`; `cmake: 4.1.2`; `cmdline-tools/latest` (CTS 21.0); `system-images/` empty | — | — | **In parity** | Local set matches README (`platform 37.1, build-tools 37.0.0, NDK 30.0.16248370, CMake 4.1.2`, JDK 21) and matches CI's install list. `platforms;android-37.2` is **not installed locally** — required before any 37.2 experiment (disk is tight; uninstall `android-37.0`/`36.0.0` first if needed). No local emulator image, so instrumented tests only ever run in CI here. |

## Recommendations (do not apply — this file is the deliverable)

Ordered by value; each is written so it can be executed later without re-research.

1. **No security-driven action.** No pinned Android coordinate has an open advisory. Skip any
   "urgent dependency bump" work in this area.
2. **Leave the catalog alone.** Every `libs.versions.toml` entry is at latest stable; a
   `versions-update` PR here would be pure churn. If you want drift detection, add a scheduled
   job that re-runs the maven-metadata/OSV queries above and opens an issue, rather than bumping
   anything now.
3. **Freshness risk — Kotlin 2.5.0 + Compose BOM 2026.12.00 (age 3 days), and `setup-node` v7.2.0 (age 3 days).**
   These were adopted essentially on release day. Risk is not "out of date", it is "first stable of a
   minor line". Concrete watch items for the next `:core:test`/`:app:assembleDebug` run:
   (a) Kotlin's new *unused return value* default-on checker can emit warnings that become errors under
   `-Werror`; (b) Kotlin documents Gradle support only up to **9.8.1** while we run **9.9.3** — expect
   deprecation warnings, not breakage; (c) Compose 1.13.1 is a patch on a 7-week-old minor line.
   Keep the pins (older = the four fixed Kotlin security issues) but do not layer further upgrades on top
   until a green CI cycle is recorded in `docs/STATUS.md`.
4. **`compileSdk 37.1 → 37.2` is the only real currency gap.** Low value, low-medium risk:
   it needs `sdkmanager 'platforms;android-37.2'` locally **and** in both CI jobs, a README line change,
   and AGP acceptance of `minorApiLevel = 2` is unverified (AGP 9.5 says "max API level 37").
   Verify with `flock … ./gradlew --offline :app:assembleDebug :app:lintDebug` before believing it.
   Deferred is fine — nothing depends on 37.2 APIs.
5. **Emulator coverage: prefer adding over replacing.** If broader instrumentation coverage is wanted,
   add a matrix entry at `api-level: 37.0` (has `google_apis`/`default` x86_64 images) — *not* 37.1/37.2,
   which are ps16k-only for x86_64 and need a 16 KB-page guest we cannot confirm on GitHub runners.
   Keep `api-level: 35` as the gating job (that is the config with green evidence).
   Risk: a second emulator job roughly doubles the emulator lane's runtime/quota (~90 min timeout already).
6. **Replace, don't bump, `material-icons-core`.** The artifact is frozen at 1.7.8 (Feb 2025) and is part
   of the deprecated Compose Material (M2) group. Code change required (Material 3 icons or hand-rolled
   `ImageVector`); until then, suppress/whitelist it in any version-currency check so it does not
   generate a permanent false positive.
7. **`targetSdk 37` vs `compileSdk 37.1`** — add a one-line comment in `app/build.gradle.kts` and
   `quickjs/build.gradle.kts` stating the split is intentional (targetSdk changes runtime behaviour;
   compileSdk only exposes APIs). This prevents a future currency sweep from silently shipping a
   behaviour change.
8. **JDK 21 → 25 is a migration, not a bump.** It requires: `jvmToolchain(25)` in `core`, CI
   `java-version: '25'`, and ideally the `ubuntu-26.04` image (which already defaults to 25).
   Defer; nothing in AGP 9.5 asks for it.
9. **Consider adding an explicit `'cmdline-tools;24.0'` install (or invoking a versioned path) instead of
   relying on the image's `cmdline-tools/latest` alias.** The `latest` alias currently resolves to 24.0 in
   the SDK repo while our laptop copy reports CTS 21.0 (`sdkmanager --version 1.1.16919734`), so the
   bootstrap tool itself floats in a workflow that otherwise pins everything (WF-07 reasoning applies to
   the tool that installs the pins too). Very low risk, small consistency win; it changes only the
   bootstrap binary, not any build artifact. Note the `ubuntu-26.04` image carries 20.0 under the same
   alias, so this is also insurance if the CI-OS row ("Other CI images") is ever acted on.

## Not verified (explicitly)

- No Gradle command was executed (shared `gradle.lock` budget), so nothing here was confirmed by an
  actual build; no AGP/Kotlin/Compose deprecation warnings were observed.
- No emulator was started (prohibited by the brief and by project rules); the ps16k-on-4K-runner claim
  is taken from Google's page-size guidance cited in `docs/research/android-emulator-ci.md`, not observed.
- `AGP 9.5.3` + `compileSdk 37.2` compatibility, and Kotlin 2.5.0 + Gradle 9.9.3 warning behaviour,
  are inference from published compatibility tables and need a real build to confirm.
- Maven `Last-Modified` is the artifact-publish time on Google's CDN, which can lag the announcement date
  by hours/days; where both were available I noted the release-notes/announcement date instead.
