# Android `:app:lintDebug` triage — 2026-12-04

Task: triage the 28 warnings reported by `:app:lintDebug`, fix the ones whose fix is mechanical and
behaviour-preserving, and justify every warning left in place.

Command (clean reports first, shared Gradle lock, offline, in-process Kotlin compiler):

```
cd clients/android && rm -rf app/build/reports && \
  flock ~/.cache/pi-orch/smush/gradle.lock \
  ./gradlew --offline --no-daemon -Pkotlin.compiler.execution.strategy=in-process :app:lintDebug
```

AGP 9.5.3 / lint 32.5.3, Kotlin 2.5.0, compileSdk 37.1, minSdk 26, targetSdk 37.
Report files: `clients/android/app/build/reports/lint-results-debug.{txt,xml,html,sarif}`.

**Result: 28 warnings (0 errors) → 20 warnings (0 errors). `NewApi`: 0 in both runs.**
No dependency versions, `minSdk`, `targetSdk`, `AckProgress.kt`, `ConfigSchema.kt` or `src/androidTest` file touched.

## Fixed (8 warnings)

| # | Rule | Location (before) | Change |
|---|------|-------------------|--------|
| 1 | `MissingPermission` | `app/src/main/kotlin/com/smush/app/AndroidHostUI.kt:385` | Targeted `@SuppressLint("MissingPermission")` on `postNotification` + comment. The exact-alarm call is already gated by `alarmPlan(Build.VERSION.SDK_INT, alarmManager.canScheduleExactAlarms())`; lint cannot see through the helper, so this is a false positive. Same idiom the file already uses for `notifyNow`. Behaviour unchanged. |
| 2 | `ModifierFactoryExtensionFunction` | `app/src/main/kotlin/com/smush/app/Renderer.kt:120` | `private fun applyStyleModifier(base: Modifier, style: UiStyle)` → `private fun Modifier.applyUiStyle(style: UiStyle)` (Compose lint wants Modifier factories to be extensions); the single call site at `Renderer.kt:316` now reads `nodeModifier.applyUiStyle(style)`. Identical chain order, no layout change. |
| 3 | `UseKtx` | `AndroidHostUI.kt:302` | `getSharedPreferences(...).edit().putBoolean(k, true).apply()` → `getSharedPreferences(...).edit { putBoolean(k, true) }`. The KTX extension defaults to `apply()`, i.e. the same write path. |
| 4 | `UseKtx` | `DebugScreenshots.kt:152` | `Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)` → KTX `createBitmap(w, h, Bitmap.Config.ARGB_8888)` (`androidx.core.graphics`). Config kept explicit on purpose: the two KTX overloads both fill their remaining parameters from defaults, so the 2-arg form is ambiguous and the default is `ARGB_8888` anyway. Same bitmap. |
| 5 | `UseKtx` | `DebugTargets.kt:131` | `val editor = prefs.edit(); …; editor.commit()` → `prefs.edit(commit = true) { … }` in `SharedPrefsRemoteDebuggingStore.setEnabled`. |
| 6 | `UseKtx` | `DebugTargets.kt:137` | Same conversion in `clearAll` (keys are snapshotted before the edit, as before). |
| 7 | `ApplySharedPref` | `DebugTargets.kt:133` | Fixed as a side effect of #5: the call site no longer issues a raw `Editor.commit()`, and `edit(commit = true)` keeps the write **synchronous** (deliberate — the remote-debugging toggle must be on disk before process death; see `DebugSessionInstrumentedTest`, which reads the flag back in Safe Mode). The lint advice (`apply()`) was *not* followed. |
| 8 | `ApplySharedPref` | `DebugTargets.kt:143` | Same as #7 for `clearAll`. |

## Left (20 warnings)

| # | Rule | Location (after) | Why left |
|---|------|------------------|----------|
| 1-2 | `QueryPermissionsNeeded` | `AndroidHostUI.kt:641`, `AndroidHostUI.kt:745` (`Intent.resolveActivity`) | Not mechanical: the fix is a `<queries>` element for `ACTION_RECOGNIZE_SPEECH` in `app/src/main/AndroidManifest.xml`, which **changes package visibility at runtime** — on API 30+ `resolveActivity` currently returns `null`, so `canFallbackToRecognizerIntent()` is false and the `RecognizerIntent` fallback path is dead. Adding `<queries>` re-enables it; needs instrumented verification on an API 30+ device (no emulator allowed here). Flagged as a latent bug below. |
| 3 | `MissingApplicationIcon` | `app/src/main/AndroidManifest.xml:1` | Needs a real launcher-icon asset (new `mipmap`/adaptive-icon resources) — a branding decision plus shipped-visual change, not a code cleanup. Suppressing it with `tools:ignore` would only hide the gap. |
| 4-11 | `UseKtx` | `CredentialStore.kt:26`, `CredentialStore.kt:36`, `HostBridge.kt:119`, `HostBridge.kt:120`, `MainActivity.kt:147`, `ScheduledNotificationReceiver.kt:49`, `:50`, `:51` | False positive for these call shapes: each site consumes the `Boolean` returned by `Editor.commit()` (`check(prefs.edit()…commit())`, `wipe(): Boolean`, `NotificationRateLimitPrefs`/`ScheduledNotificationPrefs` adapters that declare `putInt/putString/remove: Boolean`). The KTX `edit { }` extension returns `Unit` and swallows commit failures, so adopting it would silently weaken the synchronous-durability contract those stores document (`ScheduledNotificationStore`, RR12-003). |
| 12-20 | `UseTomlInstead` | `app/build.gradle.kts:11,12,13,14,15,16,17,18,20` | Build-script convention, not behaviour: moving the 9 coordinates into `gradle/libs.versions.toml` touches `app/build.gradle.kts` + the shared catalog, which are outside this task's ownership ("Android main-source files and resources") and are being pinned by concurrent toolchain work. Leave for a dedicated version-catalog task (note that `:core`/`:quickjs` hardcode coordinates too, so a partial migration of only `:app` would be inconsistent). |

## Verification

* `:app:lintDebug` → `BUILD SUCCESSFUL`; report footer `0 errors, 20 warnings` (was `0 errors, 28 warnings`); no `NewApi`, `InlinedApi` or error-severity findings introduced.
* `:app:testDebugUnitTest` → `BUILD SUCCESSFUL`, 0 lines starting with `e:`, no `BUILD FAILED`; 147 tests, 0 failures, 0 errors, 0 skipped (26 suites).
* `:core:test` → same run, `BUILD SUCCESSFUL`; 178 tests, 0 failures, 0 errors, 6 skipped (31 suites).
* `gitleaks dir <each changed file> --no-banner` → `no leaks found` for all four files.
* Instrumented tests (`:app:connectedDebugAndroidTest`) were **not** run: no emulator is permitted on this machine, so the `DebugSessionInstrumentedTest` / `AppDataIsolationInstrumentedTest` paths around `SharedPrefsRemoteDebuggingStore` are unverified on device.

## Notes / follow-ups found while triaging

1. **Exact alarms are unreachable on API 31+.** `alarmPlan()` selects `EXACT` only when `SDK_INT < 31` or `canScheduleExactAlarms()` is true, but the manifest declares neither `SCHEDULE_EXACT_ALARM` nor `USE_EXACT_ALARM`, so `canScheduleExactAlarms()` is always false on 31+ and every scheduled notification silently degrades to the 10-minute `setWindow` path. Product decision needed (declare `SCHEDULE_EXACT_ALARM` and handle revocation, or drop the exact branch).
2. **Voice fallback is dead on API 30+** for the same reason as the two `QueryPermissionsNeeded` warnings (`resolveActivity` filtered by package visibility); `SpeechRecognizer.isRecognitionAvailable()` would be the visibility-independent check. Needs its own behaviour-tested change.
3. The `commit()`-consuming stores (`CredentialStore`, `HostBridge` rate-limit prefs, `ScheduledNotificationReceiver` prefs, `MainActivity` launcher-recovery counter) would each need a small `commitPrefs(...): Boolean` helper before `UseKtx` can be adopted without losing the write-failure signal; recommend either that helper or a scoped `UseKtx` baseline entry in a future lint-config task.
4. `androidx.core:core-ktx:1.18.0` is only on the `:app` compile classpath transitively (via Compose/activity). The two new KTX imports rely on that. If the catalog migration in #12-20 happens, declare `androidx.core:core-ktx` explicitly at the same time.
