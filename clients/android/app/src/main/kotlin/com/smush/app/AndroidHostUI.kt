package com.smush.app

import android.Manifest
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import androidx.activity.ComponentActivity
import androidx.activity.result.ActivityResultLauncher
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.core.content.edit
import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.CapabilityHostUI
import com.smush.core.InstalledAppSummary
import com.smush.core.NavigationAction
import com.smush.core.NavigationRoute
import com.smush.core.RecordResult
import java.lang.ref.WeakReference
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.CancellationException
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject

/**
 * Android implementation of [CapabilityHostUI] for runtime permissions (`POST_NOTIFICATIONS`,
 * `RECORD_AUDIO`), app-attributed local notifications (K-01, K-02), in-app toast/alert overlays,
 * navigation stacks, and launcher app inventory.
 *
 * Holds only `applicationContext` strongly plus [WeakReference]s to the active [ComponentActivity]
 * and its [ActivityResultLauncher], cleared on `onDestroy`, so an in-flight bridge call can never
 * leak an Activity.
 *
 * The implementation is split across sibling files in this package for size: `AndroidHostUiNavigation.kt`
 * (per-app navigation stacks), `AndroidHostUiSpeech.kt` (dictation), `AndroidHostUiRecording.kt`
 * (`voice.record`), `AndroidHostUiNotifications.kt` (notification delivery and the prompt-vs-denied
 * probe) and `HostUiModels.kt` (the state snapshots and callbacks below). All state stays on this
 * class, so the members those extension functions touch are `internal` rather than `private` — with one
 * exception: every backing `MutableStateFlow` stays `private`, and the extracted files write them through
 * the `internal` publishing/teardown members below ([publishNavigationRoute], [publishRecording],
 * [clearPendingRecordingState], [failPendingRecording]), all [publishMain]-bounded.
 */
internal class AndroidHostUI(
    context: Context,
    activity: ComponentActivity? = null,
    permissionLauncher: ActivityResultLauncher<String>? = null,
    speechLauncher: ActivityResultLauncher<Intent>? = null,
    internal val appDisplayName: (String) -> String = { appId ->
        defaultDisplayName(context.applicationContext, appId)
    },
    private val installedAppsProvider: () -> List<InstalledAppSummary> = {
        HostRepository(context.applicationContext).installedAppSummaries()
    },
) : CapabilityHostUI {
    // `internal`, not `private`, only so HostUiMainThreadPublishTest can drive the seams below on the JVM.
    internal data class PendingAlert(
        val id: Long,
        val buttonCount: Int,
        val deferred: CompletableDeferred<Int?>,
    )

    internal data class PendingRecording(
        val id: Long,
        val deferred: CompletableDeferred<Boolean>,
    )

    internal class FallbackToIntentException : Exception()

    internal val appContext: Context = context.applicationContext
    internal val activityRef = AtomicReference<WeakReference<ComponentActivity>?>(activity?.let(::WeakReference))
    private val launcherRef = AtomicReference<WeakReference<ActivityResultLauncher<String>>?>(permissionLauncher?.let(::WeakReference))
    internal val speechLauncherRef = AtomicReference<WeakReference<ActivityResultLauncher<Intent>>?>(speechLauncher?.let(::WeakReference))
    private val pendingPermission = AtomicReference<CompletableDeferred<Boolean?>?>(null)
    internal val pendingSpeechActivity = AtomicReference<CompletableDeferred<String?>?>(null)
    internal val activeSpeechCancel = AtomicReference<(() -> Unit)?>(null)
    private val pendingAlert = AtomicReference<PendingAlert?>(null)
    // Private again after RR38-003: `voice.record` reaches the slot only through the four members below,
    // so nothing can take it out without retiring the visible overlay in the same step.
    private val pendingRecording = AtomicReference<PendingRecording?>(null)
    private val navigationCallbacksRef = AtomicReference<NavigationHostCallbacks?>(null)
    internal val activeAppIdRef = AtomicReference<String?>(null)
    private val promptMutex = Mutex()
    private val alertMutex = Mutex()
    internal val voiceMutex = Mutex()
    internal val navLock = Any()
    internal val navigationStacks = mutableMapOf<String, MutableList<NavigationRoute>>()
    private val nextToastId = AtomicLong(0)
    private val nextAlertId = AtomicLong(0)
    internal val nextRecordingId = AtomicLong(0)
    private val _toastState = MutableStateFlow<HostToastState?>(null)
    private val _alertState = MutableStateFlow<HostAlertState?>(null)
    private val _recordingState = MutableStateFlow<HostRecordingState?>(null)
    private val _activeNavigationRoute = MutableStateFlow<NavigationRoute?>(null)
    internal val mainHandler = Handler(Looper.getMainLooper())
    internal val scheduler = Executors.newSingleThreadScheduledExecutor { runnable ->
        Thread(runnable, "smush-notifications").apply { isDaemon = true }
    }

    val toastState: StateFlow<HostToastState?> = _toastState.asStateFlow()
    val alertState: StateFlow<HostAlertState?> = _alertState.asStateFlow()
    val recordingState: StateFlow<HostRecordingState?> = _recordingState.asStateFlow()
    val activeNavigationRoute: StateFlow<NavigationRoute?> = _activeNavigationRoute.asStateFlow()

    /**
     * Run [write] where the Compose shell observes these overlay/navigation flows: inline when the
     * caller already is the main thread, otherwise posted to the main looper (never blocking, so a
     * bridge worker stays free and the writes keep FIFO order). Capability calls are served on
     * `BridgeDispatcher`'s pool threads, and a `MutableStateFlow` write there can resume the
     * collecting composition synchronously on that worker — which recomposes [MainActivity]'s
     * `AlertDialog` off the main looper and dies in `Dialog`'s `Handler` constructor. See
     * `docs/research/android-hostui-alert-flake.md`.
     */
    internal fun publishMain(write: () -> Unit): Unit = publishHostUiState(
        write = write,
        onMainThread = { Looper.myLooper() == Looper.getMainLooper() },
        post = { runnable -> mainHandler.post(runnable) },
    )

    /**
     * Publish [route] as the shell's active navigation route. The backing flow is `private`, so this
     * member (and the three writers in this file) is the only way anything — including
     * `AndroidHostUiNavigation.kt` — can change it, which keeps [publishMain] unavoidable.
     */
    internal fun publishNavigationRoute(route: NavigationRoute?) {
        publishMain { _activeNavigationRoute.value = route }
    }

    override val supportsNavigation: Boolean
        get() = navigationCallbacksRef.get() != null && activeActivity() != null

    /** Wire the live Compose navigation/app-switching callbacks from [MainActivity]. */
    fun attachNavigationHost(callbacks: NavigationHostCallbacks) {
        navigationCallbacksRef.set(callbacks)
    }

    /** Detach the live navigation callbacks when the shell leaves composition. */
    fun clearNavigationHost() {
        navigationCallbacksRef.set(null)
        activeAppIdRef.set(null)
        publishMain { _activeNavigationRoute.value = null }
    }

    /** Track which app is currently displayed so [activeNavigationRoute] reflects its stack top. */
    fun setActiveApp(appId: String?) {
        activeAppIdRef.set(appId)
        val top = if (appId == null) {
            null
        } else {
            synchronized(navLock) {
                navigationStacks.getOrPut(appId) { mutableListOf(NavigationRoute("root")) }.lastOrNull()
            }
        }
        publishMain { _activeNavigationRoute.value = top }
    }

    /** Initialize or reset [appId]'s navigation stack to a single route. */
    fun resetNavigation(appId: String, screen: String = "root", params: JsonObject? = null) {
        val route = NavigationRoute(screen, params)
        synchronized(navLock) {
            navigationStacks[appId] = mutableListOf(route)
            if (activeAppIdRef.get() == appId) {
                publishMain { _activeNavigationRoute.value = route }
            }
        }
    }

    fun navigationStack(appId: String): List<NavigationRoute> = synchronized(navLock) {
        navigationStacks[appId]?.toList().orEmpty()
    }

    /** Dismiss any transient toast or pending alert overlay (e.g. on app hand-off). */
    fun clearOverlays() {
        publishMain { _toastState.value = null }
        resolvePendingAlert(null)
    }

    /**
     * Install [pending] and show [state] as one UI-visible step (see [publishPending]); a dialog that was
     * already open is settled with `null`, i.e. superseded, only after the new pair is in place.
     */
    private fun publishAlert(pending: PendingAlert, state: HostAlertState) = publishPending(
        slot = pendingAlert,
        flow = _alertState,
        publish = ::publishMain,
        pending = pending,
        newState = state,
        settleSuperseded = { it.deferred.complete(null) },
    )

    /** Hide the alert dialog if [id] is still the pending alert; used by [showAlert]'s teardown. */
    private fun clearAlertStateIfCurrent(id: Long) = resolvePending(
        slot = pendingAlert,
        flow = _alertState,
        publish = ::publishMain,
        identity = { it.id },
        expectedId = id,
        settle = {},
    )

    /**
     * Resolve the currently shown [AlertDialog] with [index] or `null` if dismissed. Safe from any
     * thread (the compose `onClick` wires it on the UI thread, the bridge tests from theirs); the slot
     * and the visible state are retired together inside one [publishMain] block, so no tap can observe
     * a dialog whose pending call is gone, and the waiting call resolves when that block runs.
     *
     * [alertId] is the id the composable was rendered for: when non-null it must still be the pending
     * alert, so a stale tap on a dialog that a later `ui.alert` already replaced cannot answer (or
     * clear) its successor. A null id means "whatever is showing" (`clearOverlays`, a test hook).
     */
    fun resolvePendingAlert(index: Int?, alertId: Long? = null) = resolvePending(
        slot = pendingAlert,
        flow = _alertState,
        publish = ::publishMain,
        identity = { it.id },
        expectedId = alertId,
    ) { current ->
        current.deferred.complete(index?.takeIf { i -> i in 0 until current.buttonCount })
    }

    /** Deliver the result from [ActivityResultContracts.StartActivityForResult] for [RecognizerIntent]. */
    fun onSpeechActivityResult(resultCode: Int, data: Intent?) {
        val text = if (resultCode == Activity.RESULT_OK) {
            data?.getStringArrayListExtra(RecognizerIntent.EXTRA_RESULTS)
                ?.firstOrNull()
                ?.takeIf { it.isNotEmpty() }
        } else {
            null
        }
        pendingSpeechActivity.getAndSet(null)?.complete(text)
    }

    /**
     * Show the recording overlay for [pending] as one UI-visible step; supersedes any live recording,
     * whose call is cancelled only after the new pair is published. Used by `AndroidHostUiRecording.kt`.
     */
    internal fun publishRecording(pending: PendingRecording, state: HostRecordingState) = publishPending(
        slot = pendingRecording,
        flow = _recordingState,
        publish = ::publishMain,
        pending = pending,
        newState = state,
        settleSuperseded = { it.deferred.cancel(CancellationException("Superseded by another recording")) },
    )

    /** Hide the recording overlay if [recordingId] is still the pending recording; teardown path. */
    internal fun clearPendingRecordingState(recordingId: Long) = resolvePending(
        slot = pendingRecording,
        flow = _recordingState,
        publish = ::publishMain,
        identity = { it.id },
        expectedId = recordingId,
        settle = {},
    )

    /** Hide the overlay and fail the call for [recordingId] if it is still the pending recording. */
    internal fun failPendingRecording(recordingId: Long, message: String) = resolvePending(
        slot = pendingRecording,
        flow = _recordingState,
        publish = ::publishMain,
        identity = { it.id },
        expectedId = recordingId,
        settle = { it.deferred.completeExceptionally(CapabilityException("INTERNAL", message)) },
    )

    /**
     * Complete or cancel the active audio recording from the host recording overlay; any thread. Slot
     * and visible state are retired together as in [resolvePendingAlert], and [recordingId] (the id the
     * overlay was composed with) makes a stale Cancel/Stop tap on a superseded overlay a no-op.
     */
    fun resolvePendingRecording(cancelled: Boolean, recordingId: Long? = null) = resolvePending(
        slot = pendingRecording,
        flow = _recordingState,
        publish = ::publishMain,
        identity = { it.id },
        expectedId = recordingId,
        settle = { it.deferred.complete(cancelled) },
    )

    /** Detach the destroyed [activity] and cancel any pending prompt or alert waiting on it. */
    fun clearActivity(activity: ComponentActivity) {
        val current = activityRef.get()?.get()
        if (current === activity || current == null) {
            activityRef.set(null)
            launcherRef.set(null)
            speechLauncherRef.set(null)
            pendingPermission.getAndSet(null)?.complete(null)
            pendingSpeechActivity.getAndSet(null)?.cancel(CancellationException("Host activity destroyed"))
            activeSpeechCancel.getAndSet(null)?.invoke()
            publishMain {
                _toastState.value = null
                _alertState.value = null
                _recordingState.value = null
                val alert = pendingAlert.getAndSet(null)
                val recording = pendingRecording.getAndSet(null)
                alert?.deferred?.cancel(CancellationException("Host activity destroyed"))
                recording?.deferred?.cancel(CancellationException("Host activity destroyed"))
            }
            clearNavigationHost()
        }
    }

    internal fun activeActivity(): ComponentActivity? =
        activityRef.get()?.get()?.takeIf { !it.isFinishing && !it.isDestroyed }

    /** Deliver the result from [ActivityResultContracts.RequestPermission] registered on [MainActivity]. */
    fun onPermissionResult(granted: Boolean) {
        pendingPermission.getAndSet(null)?.complete(granted)
    }

    override fun permissionStatus(kind: String): String = when (kind) {
        "notifications" -> {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
                if (NotificationManagerCompat.from(appContext).areNotificationsEnabled()) "granted" else "denied"
            } else {
                val perm = Manifest.permission.POST_NOTIFICATIONS
                if (ContextCompat.checkSelfPermission(appContext, perm) == PackageManager.PERMISSION_GRANTED) {
                    if (NotificationManagerCompat.from(appContext).areNotificationsEnabled()) "granted" else "denied"
                } else {
                    checkPromptOrDenied(perm)
                }
            }
        }
        "microphone" -> {
            val perm = Manifest.permission.RECORD_AUDIO
            if (ContextCompat.checkSelfPermission(appContext, perm) == PackageManager.PERMISSION_GRANTED) {
                "granted"
            } else {
                checkPromptOrDenied(perm)
            }
        }
        else -> "unavailable"
    }

    override suspend fun requestPermission(kind: String): String = promptMutex.withLock {
        val current = permissionStatus(kind)
        if (current != "prompt") return@withLock current

        val androidPermission = when (kind) {
            "notifications" -> {
                if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
                    return@withLock if (NotificationManagerCompat.from(appContext).areNotificationsEnabled()) "granted" else "denied"
                }
                Manifest.permission.POST_NOTIFICATIONS
            }
            "microphone" -> Manifest.permission.RECORD_AUDIO
            else -> return@withLock "unavailable"
        }

        val activity = activityRef.get()?.get()?.takeIf { !it.isFinishing && !it.isDestroyed }
            ?: return@withLock "unavailable"
        val launcher = launcherRef.get()?.get() ?: return@withLock "unavailable"

        val deferred = CompletableDeferred<Boolean?>()
        pendingPermission.getAndSet(deferred)?.complete(null)
        appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit { putBoolean(askedKey(androidPermission), true) }

        activity.runOnUiThread {
            runCatching { launcher.launch(androidPermission) }
                .onFailure { pendingPermission.getAndSet(null)?.complete(null) }
        }

        val granted = deferred.await() ?: return@withLock "unavailable"
        if (!granted) return@withLock "denied"
        if (kind == "notifications" && !NotificationManagerCompat.from(appContext).areNotificationsEnabled()) {
            return@withLock "denied"
        }
        "granted"
    }

    // Docs and behaviour live in AndroidHostUiNotifications.kt with the implementation.
    override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) =
        postNotificationAt(appId, title, body, atMillis)

    override suspend fun showToast(appId: String, message: String, kind: String?) {
        activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for ui.toast")
        val id = nextToastId.incrementAndGet()
        val toast = HostToastState(id = id, appId = appId, message = message, kind = kind)
        publishMain { _toastState.value = toast }
        scheduler.schedule(
            {
                publishMain {
                    if (_toastState.value?.id == id) {
                        _toastState.compareAndSet(toast, null)
                    }
                }
            },
            TOAST_DURATION_MS,
            TimeUnit.MILLISECONDS,
        )
    }

    override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? =
        alertMutex.withLock {
            activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for ui.alert")
            val effectiveButtons = if (buttons.isEmpty()) listOf("OK") else buttons.take(CapabilityBroker.MAX_ALERT_BUTTONS)
            val id = nextAlertId.incrementAndGet()
            val deferred = CompletableDeferred<Int?>()
            publishAlert(
                PendingAlert(id, effectiveButtons.size, deferred),
                HostAlertState(
                    id = id,
                    appId = appId,
                    title = title,
                    message = message,
                    buttons = effectiveButtons,
                ),
            )
            try {
                deferred.await()
            } finally {
                clearAlertStateIfCurrent(id)
            }
        }

    override suspend fun navigate(appId: String, action: NavigationAction): JsonObject =
        navigateOnStack(appId, action)

    override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) {
        val callbacks = navigationCallbacksRef.get()
            ?: throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable for navigation.openApp")
        val activity = activeActivity()
            ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for navigation.openApp")
        if (callbacks.isSafeMode()) {
            throw CapabilityException("UNAVAILABLE", "Cannot open apps in Safe Mode")
        }
        val done = CompletableDeferred<Unit>()
        activity.runOnUiThread {
            runCatching {
                callbacks.openApp(targetAppId, screen, params)
            }.fold(
                onSuccess = { done.complete(Unit) },
                onFailure = { done.completeExceptionally(it) },
            )
        }
        done.await()
    }

    override suspend fun listInstalledApps(): List<InstalledAppSummary> =
        installedAppsProvider().take(CapabilityBroker.MAX_INSTALLED_APPS)

    override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? {
        activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.dictate")
        ensureMicrophonePermission()
        return voiceMutex.withLock {
            activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.dictate")
            val boundedSeconds = maxSeconds.coerceIn(1, CapabilityBroker.MAX_VOICE_SECONDS)
            if (SpeechRecognizer.isRecognitionAvailable(appContext)) {
                try {
                    dictateWithSpeechRecognizer(prompt, boundedSeconds)
                } catch (_: FallbackToIntentException) {
                    dictateWithRecognizerIntent(prompt, boundedSeconds)
                }
            } else {
                dictateWithRecognizerIntent(prompt, boundedSeconds)
            }
        }
    }

    override suspend fun record(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult =
        recordToDestination(appId, destination, maxSeconds, maxBytes)

    internal suspend fun ensureMicrophonePermission() {
        val current = permissionStatus("microphone")
        val resolved = if (current == "prompt") requestPermission("microphone") else current
        when (resolved) {
            "granted" -> Unit
            "denied" -> throw CapabilityException("DENIED", "Microphone permission denied")
            else -> throw CapabilityException("UNAVAILABLE", "Microphone is unavailable")
        }
    }

    companion object {
        internal const val PREFS_NAME = "smush-os-permissions"
        private const val TOAST_DURATION_MS = 2500L
        internal const val RECORD_SAMPLE_RATE_HZ = 22_050
        internal const val RECORD_BIT_RATE = 64_000
        internal fun askedKey(permission: String): String = "asked:$permission"

        /**
         * Publish one Compose-bound host-UI state write: run [write] inline when [onMainThread]
         * reports the caller already is the UI thread, otherwise enqueue it on [post] so only the UI
         * thread ever mutates state a composition observes. Exposed for the JVM unit test, which has no
         * looper to inject into [AndroidHostUI]'s constructor.
         */
        internal fun publishHostUiState(
            write: () -> Unit,
            onMainThread: () -> Boolean,
            post: (() -> Unit) -> Unit,
        ) {
            if (onMainThread()) write() else post(write)
        }

        /**
         * Take [slot] and publish [flow] together, i.e. inside a single [publish] block, so the pair
         * (pending call, visible overlay) changes on the UI thread as one step, in FIFO order with the
         * dismissals queued around it. `showAlert` used to swap the slot first and publish on the next
         * looper turn, and a tap landing in that window answered the *new* call for a dialog the user had
         * never seen, then left that dialog on screen with nothing pending (RR38-001). [settleSuperseded]
         * runs last, so the displaced call's teardown sees its successor and cannot clear this state.
         */
        internal fun <P : Any, S : Any> publishPending(
            slot: AtomicReference<P?>,
            flow: MutableStateFlow<S?>,
            publish: (() -> Unit) -> Unit,
            pending: P,
            newState: S,
            settleSuperseded: (P) -> Unit,
        ) {
            publish {
                val superseded = slot.getAndSet(pending)
                flow.value = newState
                superseded?.let(settleSuperseded)
            }
        }

        /**
         * Clear [slot] and [flow] together inside one [publish] block, then hand the removed entry to
         * [settle]. With a non-null [expectedId] the slot must still hold that id (compared through
         * [identity]), which makes a stale tap on a replaced overlay do nothing at all; [settle] as `{}`
         * is the "hide it, someone else answers the call" form used by the teardown paths.
         */
        internal fun <P : Any, S : Any> resolvePending(
            slot: AtomicReference<P?>,
            flow: MutableStateFlow<S?>,
            publish: (() -> Unit) -> Unit,
            identity: (P) -> Long,
            expectedId: Long?,
            settle: (P) -> Unit,
        ) {
            publish {
                val current = slot.get() ?: return@publish
                if (expectedId != null && identity(current) != expectedId) return@publish
                slot.set(null)
                flow.value = null
                settle(current)
            }
        }

        /**
         * Await a launched `RecognizerIntent` result bounded by [timeoutMs]; expiry completes the
         * pending slot with `null` so [CapabilityBroker] returns the registry cancel result.
         */
        internal suspend fun awaitSpeechActivityResult(
            pending: AtomicReference<CompletableDeferred<String?>?>,
            deferred: CompletableDeferred<String?>,
            scheduler: ScheduledExecutorService,
            timeoutMs: Long,
            launch: () -> Unit,
        ): String? {
            pending.getAndSet(deferred)?.cancel(CancellationException("Superseded by another dictation"))
            val timeoutFuture = scheduler.schedule(
                {
                    if (pending.compareAndSet(deferred, null)) {
                        deferred.complete(null)
                    }
                },
                timeoutMs.coerceAtLeast(1L),
                TimeUnit.MILLISECONDS,
            )
            launch()
            return try {
                deferred.await()
            } finally {
                timeoutFuture.cancel(false)
                pending.compareAndSet(deferred, null)
            }
        }

        private fun defaultDisplayName(context: Context, appId: String): String {
            if (appId.isBlank()) return "Smush"
            return runCatching {
                val journal = AppConfigCache.releaseDir(context.filesDir.toPath(), appId).resolve("journal.json")
                if (!Files.isRegularFile(journal)) return@runCatching appId
                val obj = Json.parseToJsonElement(String(Files.readAllBytes(journal), Charsets.UTF_8)).jsonObject
                (obj["name"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf { it.isNotBlank() } ?: appId
            }.getOrDefault(appId)
        }
    }
}
