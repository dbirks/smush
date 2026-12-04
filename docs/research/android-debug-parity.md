# AC-23 Android app-owned screenshot / remote-debug parity (research only)

Researched 2026-12-09 by the `research-android-debug-parity` worker from public Android/X/androidx sources
(links in §8) plus the pinned tooling in this repo. **Research only: no Android, Go or TS file was changed, no
Gradle build, emulator or device was run.** Everything marked *(verified locally)* was read from the repo or
from the pinned platform jar on this machine; everything else is a documentation/source conclusion and the
physical-device question in §7 stays open until the owner runs
[RELEASE-CHECKLIST §5](../RELEASE-CHECKLIST.md#5-physical-device-debug-session-and-screenshot-ac-23).

Purpose: `docs/STATUS.md` `AC-23` is `blocked` with the open text *"Android app-owned screenshot/remote debug
parity if SDK permits"*. This file decides what that clause resolves to and specifies the implementation and
test plan, so the AC-23 row can become `implemented` + `simulator/emulator-tested` with the hardware half left
to the owner.

## 1. What AC-23 actually requires

* `SMUSH_IMPLEMENTATION_SPEC.md:622` — `AC-23 | P1 | Native app-owned screenshot/remote debug on authorized
  physical device, if SDK permits.`
* `SMUSH_IMPLEMENTATION_SPEC.md:479` (**W-03**) is the binding detail: screenshots on a *physical* device are
  "limited to owned app-rendering surface if technically supported and consented, otherwise return
  `UNAVAILABLE`"; native debug event dispatch is "only for Smush-rendered controls, never system dialogs or
  other apps"; devices "poll/long-poll commands while foreground in authorized session"; sessions are
  "time-limited, app-scoped, visible indicator, revocable, disabled by default; no arbitrary JS eval"; and
  tests must show debug "cannot cross device/app, invoke hidden handler, bypass native grant or persist after
  expiry".
* `SMUSH_IMPLEMENTATION_SPEC.md:487` (**N-03**): Android V1 = phones (no Wear), Compose host, same protocol,
  no product fork — so parity is judged against the Apple client, not against a new Android-only contract.
* Server half is already done and CI-tested: `internal/debugsess/debug.go:23-36` (`POST /debug/sessions`,
  `GET /device/debug/next?wait=`, `POST /debug/sessions/{id}/results` with
  `MaxBody: (2 << 20) + (64 << 10)`), the 8-kind allowlist at `internal/debugsess/debug.go:167`, and the
  `dev`-scope/TTL/expiry/device-isolation tests named in the AC-23 row of `docs/STATUS.md`.
* Consequence: the Android *client* half of AC-23 does not exist yet, and the screenshot is the only command
  whose feasibility was in question — hence "if SDK permits".

## 2. What Apple does today (the parity bar)

`clients/apple/Packages/SmushCore/Sources/SmushCore/DebugSessionClient.swift` (1319 lines) +
`HostShellView.swift` + `Tests/SmushCoreTests/DebugSessionClientTests.swift` (10 tests):

| Behaviour | Apple implementation (file:line) |
| --- | --- |
| Long poll, foreground-only, revocable | `runPollingLoop()` with `Configuration(pollWaitSeconds: 10, idleDelays: 250 ms…5 s, errorDelays: 1 s…15 s)`, `DebugSessionClient.swift:309-336`, `:587-673`; stop on unauthenticated, backoff on error |
| Disabled by default, per-server persistence | `RemoteDebuggingStore` / `UserDefaultsRemoteDebuggingStore` keyed by SHA-256 of the server key, `:9-79`; restore suppressed in Safe Mode in `HostShellView.swift:369-403` |
| Command allowlist; `eval` refused | `allowlistedCommands` = snapshot/tap/input/scroll/wait/screenshot/inspect/logs, `:331` |
| Ref binding + stale refs | `handleSnapshot` records `(appId, instance object, instanceId, revision)` and mints `e<n>` refs `:780-836`; `resolveRef` fails `STALE_REVISION` on any change `:753-777` |
| Cross-app refusal | `currentTargetApp` compares `command.appId`/`args.appId` with the active app → `DENIED` `:729-752` |
| Bounds | wait clamped to 10 s (`:334`, `:525-531`), input text ≤ 4096 B (`:336`, `:945`), logs limit clamped to 200 and scoped to the active app (`:1187-1195`) |
| **Screenshot source** | **Not a framebuffer capture.** `AppScreenshotRenderer.render` re-renders the committed `UiTree` offscreen with SwiftUI `ImageRenderer` at the profile viewport (watch 198×242, phone 390×844, scale 2.0) — `:88-137`, `:103-108`, `:124-125` |
| Size budget | `maxPNGBytes = 1_572_864` (1.5 MiB), `maxEnvelopeSafePNGBytes = 1_450_000`; downscale ×0.7 up to 12 attempts; `QUOTA` failure over budget — `:88-89`, `:140-170`, `:1214-1221` |
| Result shape / 413 handling | `{"png": base64, "mimeType": "image/png", "bytes", "width", "height"}` `:1222-1232`; a 413 from the server is re-posted as a `QUOTA` failure `:693-706` |
| Background close, latched | `closeForBackground()` `:435-447` + `isClosedForBackground` guards in the poll loop, `execute` and `resumeAfterForeground()` `:452-503`, `:535`, `:610`; explicit start or a *changed pairing* is required to reopen |
| Visible indicator | orange `RemoteDebuggingBannerView` while `isRemoteDebuggingActive` — `HostShellView.swift:1116-1117`, `:1669`; menu `Toggle("Remote debugging")` disabled in Safe Mode / unpaired `:1287-1299` |
| Tests | `DebugSessionClientTests`: `testDisabledByDefaultDoesNotPoll`, `testPersistencePerServerAndSafeModeSuppression`, `testEnabledSnapshotAndTapIncrementCounterDemoWithTokenRefresh`, `testScreenshotReturnsPNGBytesUnderLimitAndDownscalesOversizedImages`, `testUnknownKindAndEvalReturnErrorResult`, `testCrossAppRefRejectedAndLogsAreScopedToCurrentApp`, `testInputScrollAndWaitBoundedToTenSeconds`, and the three background-close tests (`:86`, `:110`, `:195`, `:292`, `:340`, `:373`, `:452`, `:601`, `:679`, `:722`) |

The important asymmetry: Apple's PNG is a **re-render of the app's own tree**, so it never contains host
chrome, never needs a live window and cannot leak another app. Android has no equivalent public API for a
Compose tree (§3/§4), which is exactly what "if SDK permits" has to resolve.

## 3. What Android has today

*(verified locally by grep over `clients/android`)*

* No debug session anywhere: `debug session` / `DebugSession` / `screenshot` match nothing in `:core` main
  sources, and `ApiClient.kt` exposes only `/enrollments`, `/enrollments/poll`, `/auth/refresh`,
  `/device/sync`, `/device/ack`, `/objects/{hash}` (`ApiClient.kt:181-266`) — no `/device/debug/next`,
  no `/debug/sessions/{id}/results`.
* No remote-debugging preference, no indicator, no Safe Mode suppression, no log ring: `AndroidLogSink`
  forwards guest logs to `android.util.Log` only (`HostBridge.kt:145-179`), so there is nothing to answer a
  `logs` command.
* The only Android screenshots in the repo are **test-harness** ones: `ShellTest.captureScreenshot()` calls
  `instrumentation.uiAutomation.takeScreenshot()` — the whole device display, from instrumentation, written to
  the app's external files dir (`clients/android/app/src/androidTest/kotlin/com/smush/app/ShellTest.kt:47-68`).
  That satisfies "simulator/test harness" in W-03 but not "app-owned … on authorized physical device".
* Build facts that constrain the options *(verified locally)*: `clients/android/app/build.gradle.kts` sets
  `minSdk = 26`, `targetSdk = 37`, `compileSdk = 37.1`, Compose BOM `2026.11.01` (which pins
  `androidx.compose.ui:ui` to **1.13.0** — read from the BOM pom in the Gradle cache) and
  `androidTestImplementation("androidx.compose.ui:ui-test-junit4")`. `:core` is a plain `kotlin("jvm")` module
  (no Android types) with `okhttp 5.5.1`, `kotlinx-serialization-json`, Tink, and `mockwebserver` as test deps
  — so a session client belongs in `:core` and the capture in `:app`.
* Manifest *(verified locally)*: `clients/android/app/src/main/AndroidManifest.xml` declares `INTERNET` and
  `VIBRATE` only, and no `FLAG_SECURE` is set anywhere in `clients/android` — relevant in §4/§6.

## 4. Can an Android app capture its own UI without MediaProjection consent?

| Mechanism | What it captures | Consent / permission | API levels (this app: minSdk 26, targetSdk 37) | Verdict for AC-23 |
| --- | --- | --- | --- | --- |
| **`PixelCopy.request(Window, [Rect,] Bitmap, listener, Handler)`** | The window's **own surface buffer** — AOSP resolves `Window.peekDecorView().getViewRootImpl().mSurface` and calls `HardwareRenderer.copySurfaceInto`, so no other app and no system bar is in the image; host chrome *of the same window* is included; `srcRect` crops (and PixelCopy scales `srcRect` into the destination bitmap) | None: same-process copy of your own surface, no runtime permission, no system dialog | Window overloads **added in API 26** *(verified locally: `platforms/android-37.1/data/api-versions.xml`)* — available on every device this app supports, no version gate. `PixelCopy.Request` + `request(Request, Executor, Consumer<Result>)` are API 34 | **Chosen.** Matches W-03 "owned app-rendering surface" |
| `androidx.core.view.drawToBitmap()` (i.e. `View.draw(softwareCanvas)`) | The view tree, re-drawn into a **software** canvas | None | androidx.core (present transitively; not declared in `app/build.gradle.kts`) | Fallback only: androidx docs state the software pipeline "may result with different drawing to what is rendered on a hardware accelerated canvas"; Compose layers are `RenderNode`-backed when hardware-accelerated (`AndroidComposeView.createLayer` prefers `RenderNodeLayer` for `SDK_INT >= M`) and `SurfaceView`/interop GL content does not appear |
| `androidx.compose.ui.test` `SemanticsNodeInteraction.captureToImage()` | Node/window surface via PixelCopy, but multi-root/popup/dialog cases fall back to `InstrumentationRegistry.getInstrumentation().uiAutomation.takeScreenshot()` = **whole-device** screenshot, cropped | Instrumentation only | `@RequiresApi(26)`; dialog capture needs API 28+ | **Not usable in the host.** It is the proof that even Google's own capture helper needs a non-app-owned fallback for popups |
| `GraphicsLayer.record{} + toImageBitmap()` (`androidx.compose.ui:ui-graphics` 1.7+) | Offscreen image of *recorded draw commands* | None | minSdk-agnostic *(verified locally: `toImageBitmap` and `record` are present in the pinned `ui-graphics` 1.13.0 aar)* | Would need a second, hand-written `DrawScope` painter over `UiNode`/`UiStyle` — a parallel renderer, rejected (N-03 "no Android-specific fork of product logic") |
| `UiAutomation.takeScreenshot()` / `takeScreenshot(Window)` | Whole display (API 18+) / one window (API 34) | Instrumentation / shell identity | — | Test-harness evidence path only (already used by `ShellTest`) |
| `adb exec-out screencap` / console screenshot | Whole display | Shell over USB/Wi-Fi debug | — | Not app-owned; also black under `FLAG_SECURE` |
| `AccessibilityService.takeScreenshot(displayId|windowId, …)` | Any window on the display | **Requires a user-enabled accessibility service** (Settings grant) | `takeScreenshot` API 30, `takeScreenshotOfWindow` API 34 *(verified locally: `javap` on `platforms/android-37.1/android.jar`)*. Failure codes include `ERROR_TAKE_SCREENSHOT_SECURE_WINDOW` (=6), `ERROR_TAKE_SCREENSHOT_NO_ACCESSIBILITY_ACCESS` (=2) and `ERROR_TAKE_SCREENSHOT_INTERVAL_TIME_SHORT` (=3, i.e. platform-throttled) | Rejected: needs a privilege grant that contradicts "disabled by default, app-scoped, no bypass of native approvals", can see other apps, and is rate-limited |
| `MediaProjection` + virtual display | Whole display (Android 15 QPR1+ shows a status-bar chip and stops projection at lock) | **Explicit per-session user consent**; Android 14+ throws `SecurityException` if the capture `Intent` or `MediaProjection` instance is reused, and needs `FOREGROUND_SERVICE_TYPE_MEDIA_PROJECTION` + a callback | 21+, hardened in 34/35 | Rejected: consent churn contradicts "authorized session, disabled by default, no native-approval bypass", and a display-wide image violates "never system dialogs or other apps" |

`FLAG_SECURE` interaction: the flag "treat[s] the content of the window as secure, preventing it from
appearing in screenshots or from being viewed on non-secure displays" and Google's fraud-prevention guidance
states the resulting image "is blank". The Smush host does not set it (§3) and this plan keeps it that way.
Whether a *secure* window's own `PixelCopy` succeeds is **not documented** and was not testable here (no
device); the AOSP implementation copies the caller's own window surface, so it is not the SurfaceFlinger
screen-capture path that enforces the flag. Treat this as an explicit §5/§7 measurement, and make the client
fail loudly instead of shipping a black PNG: read `window.attributes.flags` and refuse with
`UNAVAILABLE` whenever `FLAG_SECURE` is set, so an unverifiable case can never be reported as success.
(Device-policy `DevicePolicyManager.setScreenCaptureDisabled` on managed profiles is the same class of
externally-imposed restriction to record.)

## 5. Other Android constraints that shape the session (not the pixels)

* **Foreground-only polling.** PixelCopy requires an attached decor view with a valid backing surface and
  throws `IllegalArgumentException` / returns `ERROR_SOURCE_NO_DATA` before the first frame — the same
  lifecycle window W-03 already demands. Android 14 "enforces cached-app resource usage" and Android 15
  refuses network requests made outside a valid lifecycle, so a backgrounded session is both pointless and
  hostile to the platform.
* **Result envelope.** `POST /debug/sessions/{id}/results` caps the body at 2 MiB + 64 KiB and the server
  rejects `result`/`error` over 2 MiB with `QUOTA` (`internal/debugsess/debug.go:35`, `:307`). Base64
  inflates by 4/3, so Apple's 1.5 MB hard cap / 1.45 MB envelope-safe target is the right budget for Android
  too. A 1080×2400 `ARGB_8888` window is ~10 MB in RAM, so downscale *during* the copy (PixelCopy scales
  `srcRect` into the destination bitmap) instead of copying full size and re-encoding.
* **Separate windows.** The renderer presents an open `Modal` in a Compose `Dialog`, i.e. its own window
  (`clients/android/app/src/main/kotlin/com/smush/app/Renderer.kt:61-68`, `:492`), and the boot-health
  candidate is deliberately isolated and invisible (`MainActivity.kt:121-124`, `:194+`). A single
  activity-window PixelCopy therefore cannot see an open modal. Options: (a) document `screenshot` as
  activity-window-only and let `snapshot` carry modal state, or (b) composite the dialog window too, via
  `androidx.compose.ui.window.DialogWindowProvider` *(verified present in the pinned `ui` 1.13.0 aar)* + a
  second `PixelCopy.request`. Ship (a) first, with an
  instrumented test that records the behaviour, and file (b) as a follow-up — this is a real, citable parity
  gap versus Apple rather than a silent difference.
* **`logs` needs a ring.** Apple answers `logs` from `AppInstance.logs` (200-entry ring); Android currently
  drops straight into logcat. A `LogRing` in `:app` (bounded, per app id, ISO-8601 timestamps) is required to
  answer `logs` at all.
* **CLI.** `smush debug` has only `start`/`stop` (`internal/cli/cmd_debug.go:15-49`) and
  `smush ui screenshot --session` posts to `/preview/sessions/…` (`internal/cli/cmd_ui.go:64-83`, `:150`), so
  today a device screenshot must be issued over HTTP as RELEASE-CHECKLIST §5 shows. A
  `smush debug command <session> <kind> [--args-json]` (+ `--output` for `screenshot`) verb is a small,
  in-scope follow-up that makes the owner evidence step one command.

## 6. What "if SDK permits" resolves to

**It permits.** On every SDK level this app supports (26–37) the Android SDK offers a consent-free,
permission-free, app-owned capture of the host's own window (`PixelCopy`), which satisfies W-03's "owned
app-rendering surface". Three qualifications must be written into the AC-23 evidence, not hidden:

1. Android's screenshot is a **capture of the real surface**, not a re-render of the tree: the image is the
   device's actual window (real density, real insets, host chrome, IME-hidden state), at the device's
   dimensions rather than a fixed 390×844 logical viewport. Determinism across devices is therefore weaker
   than Apple's, and cross-platform pixel diffing must stay off the critical path.
2. It only works while the app is **foreground with a committed frame**, and the SDK says so with
   `ERROR_SOURCE_NO_DATA` / `IllegalArgumentException`. `UNAVAILABLE` is the specified answer when it cannot —
   which is a valid AC-23 outcome, not a failure.
3. The window boundary is the app-owned boundary: **separate windows (open `Modal` dialogs) and secure
   surfaces are out of scope** of the first implementation and are reported, not faked.

So `AC-23` should move from `blocked` to `implemented` + emulator-tested once §7's code and tests exist, and
stay dependent on the owner's §5 run for the physical-device claim — with the note that "SDK permits" is now
answered with a citation instead of a shrug.

## 7. Implementation plan (for the worker who takes this)

Files (all new except the three marked edit):

| File | Contents |
| --- | --- |
| `clients/android/core/src/main/kotlin/com/smush/core/DebugProtocol.kt` | `DebugCommandEnvelope(id, sessionId, kind, args)` + `DebugCommandResultPayload(commandId, ok, result, error)` (`kotlinx.serialization`, mirroring `APIClient.swift:390-470`), `ALLOWLIST`, `MAX_WAIT_MS = 10_000`, `MAX_INPUT_BYTES = 4096`, `LOG_LIMIT = 200`, `MAX_PNG_BYTES = 1_572_864`, `MAX_ENVELOPE_SAFE_PNG_BYTES = 1_450_000`, `PNG_MAGIC`, and the `AppScreenshotSource` / `LogSource` / `DebugTarget` interfaces + `DebugTargetProvider` (`isSafeMode`, `profile`, `appId`, current `UiTree`, `dispatch(UiEvent)`) — no Android types, so `:core` tests stay JVM |
| `clients/android/core/src/main/kotlin/com/smush/core/DebugSessionClient.kt` | Poll loop (OkHttp call with `wait=10`, 250 ms…5 s idle backoff, 1 s…15 s error backoff), `startSession(explicit)` / `setEnabled` / `closeForBackground()` with the latched `closedForBackground` + `closedForBackgroundServerKey` semantics, `resumeAfterForeground()`, `invalidateRefs()`, the eight handlers with Apple's exact refusal codes (`INVALID_ARGUMENT` for unknown kinds incl. `eval`, `DENIED` cross-app and disabled nodes, `STALE_REVISION` for refs whose `(appId, instanceId, revision)` moved, `UNAVAILABLE` in Safe Mode / no tree / capture refused, `TIMEOUT` for `wait`, `QUOTA` over budget), a pure `downscaleToFit(pngProducer, maxBytes)` loop (×0.7, ≤12 tries) and the 413 → `QUOTA` re-post. `serverKey(session)` = `serverId:` or normalised `origin:` then SHA-256, byte-compatible with Apple's so both hosts share the preference key |
| `clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt` *(edit)* | `nextDebugCommand(accessToken, waitSeconds)` → `GET /device/debug/next?wait=` (404 ⇒ null) and `postDebugCommandResult(accessToken, sessionId, payload)` → `POST /debug/sessions/{id}/results`, using the existing `request(...)` DPoP/nonce-retry helper (`ApiClient.kt:114-180`) and a client whose `readTimeout` exceeds the long-poll wait |
| `clients/android/core/src/main/kotlin/com/smush/core/RemoteDebuggingStore.kt` | `interface RemoteDebuggingStore { isEnabled(serverKey) / setEnabled / clearAll }` + in-memory impl for tests (mirrors `DebugSessionClient.swift:4-76`) |
| `clients/android/app/src/main/kotlin/com/smush/app/DebugScreenshots.kt` | `class WindowScreenshotCapture(activityProvider) : AppScreenshotSource` — main-thread `PixelCopy.request(window, srcRect, bitmap, listener, handler)` after `ViewTreeObserver` first-draw, `ERROR_SOURCE_NO_DATA` retry (≤3, matching the androidx test helper's retry shape), `srcRect` from `Modifier.onGloballyPositioned` bounds of the app surface (excluding the `Menu` bar so the image is the app surface, cf. `MainActivity.kt:124-131`), scale-to-fit destination, `Bitmap.compress(PNG)`, refuse on `FLAG_SECURE`, refuse when not resumed, `recycle()` in `finally` |
| `clients/android/app/src/main/kotlin/com/smush/app/DebugTargets.kt` | Registry that publishes the running app's `DebugTarget` (appId, tree, revision, `dispatch` via the existing `engine.deliver(encodeUiEvent(...))` path at `MainActivity.kt:366-371`) and a 200-entry `LogRing` fed from `HostBridge`'s log sink |
| `clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt` *(edit)* | Menu item `Remote debugging` in the existing dropdown (`MainActivity.kt:126-129`) backed by `SharedPreferences("remote-debugging")` keyed per server id, orange `DebugSessionBanner` composable + `testTag("debug-session-active")` while active, hidden in Safe Mode, and `LifecycleEventObserver` `ON_STOP → closeForBackground()` / `ON_START → resumeAfterForeground()` next to the existing observer (`MainActivity.kt:114-119`) |
| `clients/android/core/src/test/kotlin/com/smush/core/DebugSessionClientTest.kt` | JVM/MockWebServer port of the Apple list (§8 below) |
| `clients/android/app/src/androidTest/kotlin/com/smush/app/DebugSessionInstrumentedTest.kt` | Emulator tests, §8 |
| `docs/RELEASE-CHECKLIST.md` *(edit)* | §5 Android sub-steps: banner observed, backgrounded refusal, modal/`FLAG_SECURE`/device-policy findings recorded |
| Follow-up (Go, separate task) | `smush debug command … [--args-json] [--output]` so §5 evidence needs no `curl` |

Design rules to keep it reviewable: the client never touches capability grants and never dispatches to a
handler id absent from the current tree (same refusal codes as Apple); nothing is persisted except the
per-server on/off flag; the session is opened only by an explicit user toggle; the indicator is a view, not a
notification; no `eval`, no `runtime eval`, ever.

## 8. Test plan

Unit (JVM, `:core`, no emulator — `flock ~/.cache/pi-orch/smush/go.lock`-style discipline does not apply;
run `./gradlew :core:test`):

1. `disabledByDefaultDoesNotPoll` — no request recorded against MockWebServer.
2. `persistencePerServerAndSafeModeSuppression` — flag stored per server key; Safe Mode restores it as
   inactive; `clearAll` on unpair.
3. `snapshotThenTapIncrementsCounter` — refs `e1..eN`, one `/device/debug/next` per command, result posted
   with the right `sessionId`/`commandId`, DPoP refresh on 401.
4. `unknownKindAndEvalAreRejected` → `INVALID_ARGUMENT`; `screenshot` with no tree → `UNAVAILABLE`.
5. `crossAppRefIsRejected` (`DENIED`) and `staleRefIsRejected` (`STALE_REVISION`) after a revision bump.
6. `inputScrollAndWaitAreBounded` (text > 4096 B refused; `timeoutMs` clamped to 10 s; `TIMEOUT` on miss).
7. `logsAreScopedAndCapped` (`limit` ≤ 200, other apps' lines absent).
8. `screenshotHonoursEnvelopeBudget` — a synthetic > budget PNG forces downscale until `bytes ≤ 1_450_000`,
   `QUOTA` when it cannot; 413 from the server becomes a `QUOTA` failure result.
9. `backgroundCloseIsLatched` — after `closeForBackground()`: poll stops, queued commands are answered
   `UNAVAILABLE`, a non-explicit restore is refused, an explicit start works, and re-pairing to a different
   server key un-latches it.
10. `clientEncodesEnvelopeShape` — byte-shape assertion that the result JSON carries
    `{"png","mimeType","bytes","width","height"}` like Apple (`DebugSessionClient.swift:1222-1232`).

Instrumented (`:app`, run through the existing `./clients/android/scripts/ci-emulator-test.sh` and
`flock ~/.cache/pi-orch/smush/gradle.lock ./gradlew --offline --no-daemon
-Pkotlin.compiler.execution.strategy=in-process :app:connectedDebugAndroidTest`; API 35 emulator, the version
CI already pins in `.github/workflows/android.yml:83`):

11. `windowCaptureProducesPngOfAppSurface` — launch `MainActivity` with `smush.demo=counter`, wait for
    tag `increment` (as `ShellTest.kt:22-24` does), call the production `WindowScreenshotCapture`, decode the
    PNG and assert the magic bytes, `width/height == srcRect`, `bytes ≤ MAX_ENVELOPE_SAFE_PNG_BYTES`, and that
    sampled pixels are neither uniform nor all-opaque-black (catches a secure/blank capture). Then cross-check
    against the harness path: crop `instrumentation.uiAutomation.takeScreenshot(Window)` (API 34 on the API 35
    emulator) to the same rect and require a mean per-channel difference below a threshold — proving the
    app-owned path is the real surface, not an approximation.
12. `windowCaptureRefusedWhileBackgrounded` — `ActivityScenario.moveToState(STARTED)`, expect
    `UNAVAILABLE`, no bitmap allocated, and no crash.
13. `modalIsNotInActivityWindowCapture` — open a `Modal` (dialog window, `Renderer.kt:492`) and assert the
    documented limitation explicitly, so the behaviour is pinned rather than discovered later.
14. `sessionIndicatorAndToggleAreVisibleAndRevocable` — `TestTags`/semantics assertions that the banner appears
    only while active and the toggle is disabled in Safe Mode.
15. `crossAppAndStaleRefHoldOnDevice` — drive `DebugSessionClient` against MockWebServer on-device with the
    real dispatcher and assert a counter increment through `tap` reaches the guest.

Device (owner only, RELEASE-CHECKLIST §5): record the model/OS, the banner screenshot's SHA-256, that the
image contained no other app or system surface, whether `FLAG_SECURE` or a managed-profile
`setScreenCaptureDisabled` policy blocked a capture, and the background-close behaviour — then paste the block
into the AC-23 row of `docs/STATUS.md`. Until that run exists the row may claim `implemented` + emulator
evidence only.

## 9. Sources

* PixelCopy reference (API levels, error codes, decor-view/surface requirement):
  <https://developer.android.com/reference/android/view/PixelCopy>
* PixelCopy AOSP source (window → own surface, `HardwareRenderer.copySurfaceInto`):
  <https://android.googlesource.com/platform/frameworks/base.git/+/master/graphics/java/android/view/PixelCopy.java>
* `FLAG_SECURE` definition:
  <https://developer.android.com/reference/android/view/WindowManager.LayoutParams#FLAG_SECURE> and
  <https://developer.android.com/security/fraud-prevention/activities>
* `drawToBitmap` software-pipeline caveat:
  <https://developer.android.com/reference/kotlin/androidx/core/view/package-summary> (same text in
  <https://android.googlesource.com/platform/frameworks/support/+/android-room-release/core/ktx/src/main/java/androidx/core/view/View.kt>);
  Compose layer choice (`RenderNodeLayer` when hardware-accelerated):
  <https://android.googlesource.com/platform/frameworks/support/+/refs/heads/androidx-main/compose/ui/ui/src/androidMain/kotlin/androidx/compose/ui/platform/AndroidComposeView.android.kt>
* Compose test capture internals (API 26 gate, API 28 dialog gate, `UiAutomation` whole-screen fallback,
  `ERROR_SOURCE_NO_DATA` retry, transparent-frame guard):
  <https://android.googlesource.com/platform/frameworks/support/+/refs/heads/androidx-main/compose/ui/ui-test/src/androidMain/kotlin/androidx/compose/ui/test/AndroidImageHelpers.android.kt>
  and `.../ui/test/android/WindowCapture.android.kt`; public doc
  <https://developer.android.com/reference/kotlin/androidx/compose/ui/test/SemanticsNodeInteraction>
* SurfaceView content is a separate surface (why software capture goes black):
  <https://stackoverflow.com/questions/25086263/take-screenshot-of-surfaceview>
* `GraphicsLayer` offscreen capture (`toImageBitmap`, since Compose UI 1.7):
  <https://developer.android.com/reference/kotlin/androidx/compose/ui/graphics/layer/GraphicsLayer>
* Accessibility screenshot (API 30 / 34 and the secure-window, no-access and throttling failure codes — also
  confirmed locally with `javap` against `platforms/android-37.1/android.jar`) and `UiAutomation`
  (API 18 / API 34 window overload):
  <https://developer.android.com/reference/android/app/UiAutomation>
* MediaProjection consent per capture session (Android 14+) and the virtual-display reuse `SecurityException`:
  <https://developer.android.com/about/versions/14/behavior-changes-14>; screen-projection status chip and
  auto-stop (Android 15 QPR1+), cached-app/background-network rules:
  <https://developer.android.com/about/versions/15/behavior-changes-all>;
  Android 14 cached-app enforcement: <https://developer.android.com/about/versions/14/behavior-changes-all>
* Repo anchors: `SMUSH_IMPLEMENTATION_SPEC.md:479,487,622`; `docs/STATUS.md:89,168,189`;
  `docs/RELEASE-CHECKLIST.md` §5; `internal/debugsess/debug.go`; `internal/cli/cmd_ui.go`, `cmd_debug.go`;
  `clients/apple/Packages/SmushCore/Sources/SmushCore/DebugSessionClient.swift`, `HostShellView.swift`,
  `APIClient.swift:1255-1320`, `Tests/SmushCoreTests/DebugSessionClientTests.swift`;
  `clients/android/{core/src/main/kotlin/com/smush/core/ApiClient.kt, app/build.gradle.kts,
  app/src/main/kotlin/com/smush/app/{MainActivity,Renderer,HostBridge}.kt,
  app/src/androidTest/kotlin/com/smush/app/ShellTest.kt, scripts/ci-emulator-test.sh}`;
  `.github/workflows/android.yml`.
