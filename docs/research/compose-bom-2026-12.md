# Research: bumping the Compose BOM from 2026.11.01 to 2026.12.00

Date: 2026-12 (research only — no build files were changed by this task).
Verdict: **low-risk patch bump; do it now** as an isolated one-line-per-site change.

## 1. Current pin and where it lives

| Item | Value | Location |
| --- | --- | --- |
| Compose BOM | `2026.11.01` | `clients/android/gradle/libs.versions.toml:4` (catalog key `compose-bom`) |
| BOM, implementation | hard-coded `2026.11.01` | `clients/android/app/build.gradle.kts:11` |
| BOM, androidTest | hard-coded `2026.11.01` | `clients/android/app/build.gradle.kts:17` |
| Kotlin / Compose compiler plugin | `2.5.0` | `gradle/libs.versions.toml:3`, plugin `org.jetbrains.kotlin.plugin.compose` (`:19`) |
| AGP | `9.5.3` | `gradle/libs.versions.toml:2` |
| compileSdk | `37` + `minorApiLevel = 1` (i.e. 37.1), build-tools 37.0.0 | `app/build.gradle.kts:4-5`, `quickjs/build.gradle.kts` |
| minSdk / targetSdk | 26 / 37 | `app/build.gradle.kts:6` |
| activity-compose | `1.13.0` (explicit, not BOM-managed) | `app/build.gradle.kts:12` |

The catalog key `compose-bom` is **decorative**: nothing references `libs.versions.compose.bom`;
both usages are literals in `app/build.gradle.kts`. Three sites must move together (or be wired to
the catalog). Only the `:app` module uses Compose. `:core` is a plain Kotlin/JVM module and
`:quickjs` is a native library module — neither pulls a Compose artifact.

### Compose artifacts we consume

* `androidx.compose.material3:material3`
* `androidx.compose.material:material-icons-core`
* `androidx.compose.ui:ui-test-junit4` (androidTest), `androidx.compose.ui:ui-test-manifest` (debug)
* transitively: `ui`, `ui-text`, `ui-graphics`, `ui-unit`, `ui-test`, `runtime`, `foundation`,
  `foundation-layout`, `animation-core`, `material-ripple`

**No Wear Compose anywhere.** `androidx.compose:compose-bom:2026.12.00` manages 252 artifacts and
none of them is a `androidx.wear.compose:*` coordinate (Wear Compose has its own BOM), and this
repo has no Wear Compose dependency in any Gradle file — there is no Wear side of the bump to
assess.

## 2. What the new BOM actually changes

Diffed the two published BOM POMs
(`https://dl.google.com/android/maven2/androidx/compose/compose-bom/<v>/compose-bom-<v>.pom`),
comparing every managed coordinate:

| Group / artifact | 2026.11.01 | 2026.12.00 |
| --- | --- | --- |
| `androidx.compose.runtime:runtime*` | 1.13.0 | **1.13.1** |
| `androidx.compose.ui:ui*` (incl. `ui-test`, `ui-test-junit4`, `ui-test-manifest`) | 1.13.0 | **1.13.1** |
| `androidx.compose.foundation:foundation*`, `foundation-layout*` | 1.13.0 | **1.13.1** |
| `androidx.compose.animation:animation*` | 1.13.0 | **1.13.1** |
| `androidx.compose.material:material`, `material-ripple*`, `material-navigation*` | 1.13.0 | **1.13.1** |
| `androidx.compose.material3:material3*` (and window-size-class, adaptive-nav-suite, ripple) | 1.5.0 | **1.5.0 (unchanged)** |
| `androidx.compose.material:material-icons-core` / `-extended` | 1.7.8 | **1.7.8 (unchanged)** |
| everything else in the BOM | — | patch-only moves inside the same minor |

There is **no** major/minor jump in this BOM: it is the December patch train for the 1.13 line
plus Material3 1.5.0, both of which we already resolve today. Every delta is `x.y.0 -> x.y.1`.

### Patch-note review for 1.13.1 (per group)

* **compose-ui 1.13.1** (Dec 02, 2026): release note lists no API changes and no bug fixes
  (commit range only).
  <https://developer.android.com/jetpack/androidx/releases/compose-ui.md.txt#1.13.1>
* **compose-runtime 1.13.1**: one fix — "Fixed a race in recomposition tracing where initial
  startup state reads and writes could be missed." No API change.
  <https://developer.android.com/jetpack/androidx/releases/compose-runtime.md.txt#1.13.1>
* **compose-foundation 1.13.1**: one fix — `LazyLayoutCacheWindow.isNonScrollCachingEnabled`
  changes now take effect (cache-window equality bug). We never construct a
  `LazyLayoutCacheWindow` (grep: no hits under `clients/android/app/src`), so no behaviour change
  for us beyond LazyColumn prefetch being more correct.
  <https://developer.android.com/jetpack/androidx/releases/compose-foundation.md.txt#1.13.1>
* **compose-material 1.13.1** (Material 2 — we import only `material-icons*`, pinned at 1.7.8):
  no listed changes. Material 2 itself is now formally deprecated with the note "Developers who
  cannot migrate immediately can stay on version `1.13.x`" — we do not use Material 2 composables.

## 3. Symbols we import vs. the 1.13 line

Distinct `androidx.*` imports under `clients/android/*/src` (counted): `compose.runtime.*`,
`compose.ui.*` (Modifier, Alignment, Color, dp/sp, TextStyle, FontWeight, TextAlign,
KeyboardType/ImeAction, `window.Dialog`, `layout.onGloballyPositioned`/`boundsInWindow`,
`semantics.*`, `input.pointer.pointerInput`/`PointerEventPass`, `platform.LocalLifecycleOwner`,
`platform.testTag`, `draw.alpha`/`clip`, `graphics.asImageBitmap`, `graphics.vector.ImageVector`,
test APIs `ui.test.*` + `ui.test.junit4.createComposeRule`/`createEmptyComposeRule`),
`compose.material3.*` (`MaterialTheme`, `Button`, `Text`, `OutlinedTextField`, `Slider`,
`Switch`…), `compose.foundation.*` (`layout.*`, `LazyColumn`, `rememberLazyListState`,
`Image`, `background`, `verticalScroll`/`rememberScrollState`/`horizontalScroll`,
`gestures.awaitEachGesture`, `shape.RoundedCornerShape`, `text.KeyboardOptions`/`KeyboardActions`),
`compose.material.icons` (`UiIcons.kt` only, all core set + `automirrored.*`), plus
`activity`, `activity.compose.setContent`, `lifecycle.*`.

Everything above compiles against 1.13.1 exactly as it does against 1.13.0; the patch contains no
signature removals. The 1.13.0 breaking set (already paid when we moved to 2026.11.01, restated so
it is not mistaken for new risk):

* `Slider`/`VerticalSlider`/`RangeSlider`: `onValueChange` is now a required parameter and the
  `DraggableState` implementation on `SliderState` is gone — our single call site
  (`Renderer.kt:525`) passes `onValueChange` by name and does not touch `SliderState`. ✔
* `MediaQuery.Posture` → `WindowPosture`, `Modifier.blur(radius=…)` → `blurRadiusSpec`,
  `PolygonShape` API reshuffle, `styleable()` → `styleResolver`, `derivedMediaQuery` deprecated —
  none of these symbols appear in our sources. ✔
* `compileSdk` 37.1 and Kotlin 2.2 minimums landed in 1.13.0 (see §4). ✔

## 4. Build-requirement matrix (ours vs. required)

| Requirement | Required by 2026.12.00 | Ours | Status |
| --- | --- | --- | --- |
| Kotlin compiler | ≥ 2.2 (1.13.0-beta01 note "Libraries now target Kotlin 2.2 and require kotlinc 2.2"); `ui-android-1.13.1.module` declares `kotlin-stdlib` requires **2.2.20** | 2.5.0 (KGP + `plugin.compose` both `2.5.0`) | ✔ |
| Compose compiler/runtime pairing | plugin ships with KGP since the compiler moved to the Kotlin repo | same 2.5.0 | ✔ |
| compileSdk | AAR metadata of `ui-android`, `foundation-android` 1.13.1: `minCompileSdk=37`, `minCompileMinorSdk=1` | `release(37) { minorApiLevel = 1 }` in `:app` and `:quickjs` | ✔ |
| AGP | AAR metadata `minAndroidGradlePluginVersion=9.1.0` (Compose lint needs ≥ 8.8.2) | 9.5.3 | ✔ |
| `androidx.lifecycle` | ui/foundation 1.13.x bumped `lifecycle-runtime` to **2.10.0** (needed for the bundled lifecycle lint checks on AGP ≥ 9.5.0-alpha04) | transitive only; we import `Lifecycle*` and `LocalLifecycleOwner` and declare nothing explicit | ✔ (watch: our `:app` lint relies on it) |
| material3 | `material3-android-1.5.0` metadata: `minCompileSdk=37`, `minCompileMinorSdk=0` | 37.1 | ✔ |

Identical AAR metadata for 1.13.0 and 1.13.1, so **no toolchain change is implied by this bump**.

## 5. Recommendation

**Bump now.** It is a patch-train BOM with no new API surface, no new minimums versus today, and
two small fixes (one in the Compose runtime tracer, one in LazyColumn cache-window equality) that
can only help a LazyColumn-heavy renderer like ours. Ship it as its own commit, separate from any
other toolchain churn, so a revert is trivial.

Exact edits (3 sites; keep them in sync):

```
clients/android/gradle/libs.versions.toml:4        compose-bom = "2026.12.00"
clients/android/app/build.gradle.kts:11            implementation(platform("androidx.compose:compose-bom:2026.12.00"))
clients/android/app/build.gradle.kts:17            androidTestImplementation(platform("androidx.compose:compose-bom:2026.12.00"))
```

Optional cleanup in the same commit: reference the catalog instead of duplicating the literal,
e.g. `implementation(platform(libs.compose.bom))` with
`compose-bom = { module = "androidx.compose:compose-bom", version.ref = "compose-bom" }` in
`[libraries]`, so the catalog key stops being dead weight. Do **not** fold `activity-compose`
(1.13.0) into this change — it is not BOM-managed.

Gradle tasks that prove it (run under the shared Gradle lock, from `clients/android/`):

1. `:app:dependencyInsight --configuration debugRuntimeClasspath --dependency androidx.compose.ui:ui`
   — must print `1.13.1` (proves resolution actually moved; a green build alone does not).
2. `:app:compileDebugKotlin` and `:app:compileDebugAndroidTestKotlin` — source compatibility for
   `main` + all `androidTest` Compose sources.
3. `:app:lintDebug` — catches Compose/material deprecation warnings on our call sites.
4. `:app:testDebugUnitTest` — the CI JVM gate.
5. `:app:assembleDebug` and `:app:assembleDebugAndroidTest` — the exact CI command from
   `.github/workflows/android.yml:46` (`:core:test :app:testDebugUnitTest :app:lintDebug
   :app:assembleDebug :app:assembleDebugAndroidTest :quickjs:assembleDebug`) and
   `Makefile:95` (`:core:test :app:assembleDebug`).
6. Only instrumentation actually exercises the Compose runtime: `:app:connectedDebugAndroidTest`,
   or `clients/android/scripts/ci-emulator-test.sh` for the process-death suite. Neither ran here
   (no emulator in this environment) — see NOTES.

Machine/verification caveats specific to this repo:

* The task brief mandates `gradle --offline`; the local Gradle cache
  (`~/.gradle/caches/modules-2/files-2.1/androidx.compose.ui/`) contains **only 1.13.0**, so the
  first offline run after the bump will fail with an unresolved-dependency error. The bump commit
  needs one online run to warm `~/.gradle` (patch artifacts, roughly ~100 MB), and the disk is at
  95 % (5.6 G free) — check free space first.
* `~/.cache/pi-orch/smush/e2e/sync-wt.sh` only provisions jwt/mwt/wt/awt/awt2; a Compose build
  overlay needs one of the Android worktrees (`awt`/`awt2`) or a new slot.

## 6. Forward look: the *next* BOM is the risky one

The bump that needs work is the one after this — the 1.14 line (`ui 1.14.0-alpha02`,
`material3 1.6.0-alpha02`, both Dec 02, 2026, not yet in a stable BOM):

* `TextField` / `OutlinedTextField` `value`/`onValueChange` overloads are **deprecated** in favour
  of `TextFieldState` + `decorator` (`Idb68b`, b/554049628). Our two call sites
  (`Renderer.kt:457`, `MainActivity.kt:526`) use the value/onValueChange form, and
  `Renderer.kt:457` relies on `maxLength` clamping plus `KeyboardOptions`/`KeyboardActions`
  (also value-based) — that is a real migration, not a reformat.
* `VisualTransformation` → `OutputTransformation`; `styleable()`/`Style`/`StyleScope` deprecated;
  `MutableVector` deprecated; `FontStyle(Int)` now validates; Material 2 going `@Deprecated`
  through the 1.14 alpha cycle.

Track those before accepting any 2027 BOM. Doing the 2026.12.00 bump now costs nothing and keeps
the pin one patch from current, which is the cheapest position to migrate from later.

## Sources

* BOM mapping page (drop-down 2026.12.00 / 2026.11.01):
  <https://developer.android.com/develop/ui/compose/bom/bom-mapping>
* BOM POMs (authoritative per-artifact table, diffed):
  `https://dl.google.com/android/maven2/androidx/compose/compose-bom/2026.12.00/compose-bom-2026.12.00.pom`
  and `…/2026.11.01/compose-bom-2026.11.01.pom`
* Release notes: <https://developer.android.com/jetpack/androidx/releases/compose-ui.md.txt>,
  `compose-runtime.md.txt`, `compose-foundation.md.txt`, `compose-material.md.txt`,
  `compose-material3.md.txt` (same URL pattern)
* AAR metadata (`minCompileSdk`, `minAndroidGradlePluginVersion`) read from
  `ui-android-1.13.0/1.13.1.aar`, `foundation-android-1.13.1.aar`,
  `material3-android-1.5.0.aar`; Gradle module metadata for `ui-android-1.13.1`
  (`kotlin-stdlib` 2.2.20, `lifecycle-*` 2.10.0).
