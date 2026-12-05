# Android host-UI flake: `ui.alert` published off the main thread, `AlertDialog` built on a bridge worker (2026-12-05)

Fix: `clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt` (production), plus cause-preserving
test reporting in `clients/android/app/src/androidTest/kotlin/com/smush/app/HostUiInstrumentedTest.kt` and
`clients/android/app/src/test/kotlin/com/smush/app/HostUiMainThreadPublishTest.kt`.

## 1. Symptom

Android emulator lane, run `47480145438` at head `5f1c011` — no Android source changed versus the green
`abb0792` / `ea0980f` runs. Suite totals
(`android-instrumentation-reports/app/build/outputs/androidTest-results/connected/debug/TEST-test(AVD) - 15.xml`):
`<testsuites tests="44" failures="1" errors="0" skipped="3">`; inside `HostUiInstrumentedTest`
(`tests="5" failures="1"`):

```
49: <testcase name="toastIsComposedByTheHostAndThenCleared"                    time="2.878" />
50: <testcase name="permissionsStatusForNotificationsIsPromptWithoutAGrant"    time="0.338" />
51: <testcase name="alertResolvesWithTheClickedButtonAndDismissWithTheCancelResult" time="0.351">  <-- failed
62: <testcase name="pendingAlertDoesNotBlockStorageGetOnTheSameBridge"          time="0.507" />
63: <testcase name="notificationsRequestPostsUnderTheAppDisplayName"            time="0.289" />
```

```
java.lang.AssertionError: the alert dialog is open did not happen within 5000 ms:
  java.lang.RuntimeException: Can't create handler inside thread Thread[pool-42-thread-1,5,main] that has not called Looper.prepare()
    at com.smush.app.HostUiInstrumentedTest.waitUntil(HostUiInstrumentedTest.kt:275)
    at com.smush.app.HostUiInstrumentedTest.waitAlert(HostUiInstrumentedTest.kt:258)
    at com.smush.app.HostUiInstrumentedTest.alertResolves...$lambda$0(HostUiInstrumentedTest.kt:112)
```

Three things in that record already contradict the headline "did not happen within 5000 ms":

| Observation | Value from the artefacts |
|---|---|
| Wall time of the failing case | `time="0.351"` — **0.351 s**, not 5 s |
| Test start → failure (`TestRunner` logcat) | `04:46:07.991 started` → `04:46:08.338 TestRunner: failed` = 347 ms |
| `MainActivity` `RESUMED` → crash | `04:46:08.043` → `04:46:08.121` = 78 ms, i.e. inside the shell's first frames |
| `pool-42-thread-1` | pid 2382 tid **2607** — *not* the instrumentation thread (2394) and not the app main thread (2382) |
| Sibling case posting the same `ui.alert` | `pendingAlertDoesNotBlockStorageGetOnTheSameBridge` **passed** in the same run |

So the wait did not time out: it was aborted by an exception, and `waitUntil` reported that exception as
its `timeout` cause (the test harness wraps it in the message). Same production path, one failing and one
passing test in the same run ⇒ a race, not a deterministic break.

## 2. Who threw — production, not the test

The full stack is in logcat under `E ComposeInternal` (lines 54–136 of
`test(AVD) - 15/logcat-com.smush.app.HostUiInstrumentedTest-alertResolves...txt`), tagged
`Error was captured in composition.` at `04:46:08.121 2382 2607`. Reading it bottom-up, everything after
`Thread.run` happens on `pool-42-thread-1`:

```
  java.util.concurrent.ThreadPoolExecutor$Worker.run / runWorker        <- a BridgeDispatcher pool thread
  com.smush.core.BridgeDispatcher$$…run / post$lambda$1(BridgeDispatcher.kt:48)
  com.smush.core.CapabilityBroker.call(CapabilityBroker.kt:123)
  com.smush.core.CapabilityBroker.uiAlertResult(CapabilityBroker.kt:1409)
  com.smush.core.CapabilityBroker.runSuspend(CapabilityBroker.kt:233)     <- startCoroutine(EmptyCoroutineContext)
  …runHostUiCall$1.invokeSuspend(CapabilityBroker.kt:1364)
  com.smush.app.AndroidHostUI.showAlert(AndroidHostUI.kt:423)             <- _alertState.value = HostAlertState(…)
  kotlinx.coroutines.flow.StateFlowImpl.setValue / updateState / StateFlowSlot.makePending
  kotlinx.coroutines.CancellableContinuationImpl.resumeWith / dispatchResume
  androidx.compose.ui.test.ApplyingContinuationInterceptor$SendApplyContinuation.resumeWith(:52/:53)
  androidx.compose.runtime.snapshots.SnapshotKt.access$advanceGlobalSnapshot / advanceGlobalSnapshot / sendApplyNotifications
  androidx.compose.runtime.Recomposer$recompositionRunner / performRecompose(Recomposer.kt:1355)
  androidx.compose.runtime.GapComposer.skipCurrentGroup / recomposeToGroupEnd
  androidx.compose.runtime.RecomposeScopeImpl.compose(RecomposeScopeImpl.kt:205)
  com.smush.app.MainActivity.Shell(MainActivity.kt:393)                   <- pendingAlert?.let { AlertDialog( …
  androidx.compose.material3.AlertDialogKt.BasicAlertDialog(AlertDialog.kt:142)
  androidx.compose.ui.window.AndroidDialog_androidKt.Dialog(AndroidDialog.android.kt:366) / DialogWrapper.<init>(:616)
  androidx.activity.ComponentDialog.<init>(ComponentDialog.kt:41)
  android.app.Dialog.<init>(Dialog.java:138 → 190)
  android.os.Handler.<init>(Handler.java:130 → 228)
  java.lang.RuntimeException: Can't create handler inside thread Thread[pool-42-thread-1,5,main] …
```

That is production code, surfaced as the condition's cause — not a test-side Looper call. The chain in words:

1. `BridgeDispatcher.kt:42` routes `INTERACTIVE_METHODS` (which contains `ui.alert`) to
   `interactiveExecutor`, and `CapabilityBroker.runSuspend` starts the suspend call with
   `EmptyCoroutineContext`, so `AndroidHostUI.showAlert` really does execute on that pool thread.
2. `showAlert` line 423 wrote the `MutableStateFlow` that `MainActivity.kt:199` binds to the composition
   (`val pendingAlert by hostUI.alertState.collectAsState()`).
3. The collector continuation carried the compose-ui-test interceptors, so the emission resumed *inline on
   the emitting thread*: `ApplyingContinuationInterceptor` then called `Snapshot.sendApplyNotifications()`
   there, which ran the pending recomposition of `MainActivity.Shell` on that same worker (the trace shows
   `TestMonotonicFrameClock.performFrame` and `FrameDeferringContinuationInterceptor` inside the same frame).
4. The recomposition entered the `AlertDialog` branch for the first time, and `android.app.Dialog`'s
   constructor creates a `Handler` bound to the current thread's looper → `RuntimeException`.

Why it is rare: `createEmptyComposeRule` (v1) installs an `UnconfinedTestDispatcher`-style effect context, so
the recomposition happens on *whichever thread resumes the collector*. In production the shell's Recomposer
lives on `Dispatchers.Main.immediate`, so an off-main `MutableStateFlow` write is merely dispatched to the
main thread and nothing crashes; under the test rule the write only pulls in the recomposition when the
composition is mid-frame at that instant — here 78 ms after `RESUMED`, while the shell's first frames were
still being driven. Corroboration outside this repo:

* The AOSP change that added the v2 rules: "*On an `UnconfinedTestDispatcher`, all coroutines that are started
  or resumed … run immediately … On a `StandardTestDispatcher`, all coroutines … are held on the test
  scheduler*" — https://android.googlesource.com/platform/frameworks/support/+/6d22259adaa2c41fc0f344dbc507d7355099049e%5E%21/
* Known hazard of applying snapshots from a worker: "*Given a background thread that calls
  `Snapshot.sendApplyNotifications()`…*" — https://issuetracker.google.com/issues/418800424
* Our own compile output now warns at `HostUiInstrumentedTest.kt:61`:
  `'fun createEmptyComposeRule(...)' is deprecated. Use androidx.compose.ui.test.junit4.v2.createEmptyComposeRule
  instead. The v2 APIs use StandardTestDispatcher instead of UnconfinedTestDispatcher, which …
  Tests relying on immediate execution may require explicit synchronization.`

## 3. Fix

**Production** (`AndroidHostUI.kt`): every write to a `StateFlow` that the shell collects — `_toastState`,
`_alertState`, `_recordingState`, `_activeNavigationRoute` — now goes through one private seam,

```kotlin
private fun publishMain(write: () -> Unit): Unit = publishHostUiState(
    write = write,
    onMainThread = { Looper.myLooper() == Looper.getMainLooper() },
    post = { runnable -> mainHandler.post(runnable) },
)
```

i.e. inline when the caller already is the main thread (so the dialog clears in the same frame as the click),
posted otherwise. It *posts*, never blocks, so a bridge worker cannot deadlock against a busy main thread, and
main-looper FIFO ordering preserves the existing `set → clear` order of one alert (and `show` → 2.5 s
`clear` of a toast) even though the calls are serialised by `alertMutex` / `voiceMutex` / `navLock` before
posting. 19 state writes (in 17 `publishMain` blocks — `clearActivity` clears three flows in one) went through it: `showAlert`, `showToast` (+ its scheduler timeout), `record`
(+ its `MediaRecorder` error listener and `finally`), `resolvePendingAlert`, `resolvePendingRecording`,
`clearActivity`, `clearOverlays`, `clearNavigationHost`, `setActiveApp`, `resetNavigation`, `navigate`
(push/replace/pop). `HostBridge.kt` needed no change — running capability handlers on its own pool is correct;
publishing Compose-bound state from there was not.

The same reentrancy applied to `ui.toast` all along; it survived only because a `Snackbar` creates no
`Handler`. It is covered by the same fix.

**Test**: `waitUntil` now chains what `compose.waitUntil` surfaced as the `AssertionError` cause instead of
only interpolating its `toString()`, so the next such crash lands in the CI report with its stack instead of a
misleading timeout line. The assertions themselves are untouched, and a condition that eventually holds still
passes. Nothing was switched to `mainClock` or to the v2 rule: that would have masked the production bug.

**New JVM test** (`HostUiMainThreadPublishTest`, 3 cases, no Robolectric): drives
`AndroidHostUI.publishHostUiState` — the companion seam `publishMain` delegates to, exposed because the class
itself cannot be constructed on the JVM (its `Handler(Looper.getMainLooper())` field needs a real looper; same
reason `RecognizerIntentTimeoutTest` drives `awaitSpeechActivityResult` directly). It asserts the invariant with
a faked main thread (flag + FIFO queue + executor named `fake-main`): a write started on a `pool-fake-bridge-thread-1`
worker is queued and *only ever executed on the main thread*; a write started on main runs inline and is not queued;
the `showAlert` show→clear pair from a worker keeps main-only execution and FIFO order.

## 4. Verification and residual risk

* Local (`flock ~/.cache/pi-orch/smush/gradle.lock ./gradlew --offline --no-daemon -Pkotlin.compiler.execution.strategy=in-process`):
  `:app:compileDebugKotlin`, `:app:compileDebugAndroidTestKotlin`, `:app:assembleDebug` — `BUILD SUCCESSFUL`;
  `:app:testDebugUnitTest` — 154 tests, 0 failures (151 before + the 3 new); `:app:lintDebug` —
  `0 errors, 8 warnings` (unchanged).
* **Unverified**: no emulator is available on this machine (disk), so `HostUiInstrumentedTest` was compiled and
  never executed here, and the CI emulator lane is the first thing that can show the race is gone. A single green
  run would not prove much either way for a flake this sparse — treat the next few Android runs as the evidence.
* `HostUiInstrumentedTest.kt:61` still uses the deprecated v1 `createEmptyComposeRule`; migrating to the v2
  (`StandardTestDispatcher`) rule would make every Compose wait in this class queue-based instead of immediate and
  is a separate, wider change (it is also what the pending deprecation warning asks for).
* `AndroidHostUI.kt` grew to 885 lines, further past the < ~600-line guideline; splitting the notification,
  voice and overlay concerns into separate files is a follow-up, deliberately not mixed into this threading fix.
* Residual: the fix puts *this* class of write on the main looper. Any future Compose-observed state written from
  a capability handler must use `publishMain`; the JVM test guards the seam, not the call sites.
