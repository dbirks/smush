package com.smush.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.AlarmManager
import android.app.Notification
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.MediaRecorder
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.speech.RecognitionListener
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import androidx.activity.ComponentActivity
import androidx.activity.result.ActivityResultLauncher
import androidx.core.app.ActivityCompat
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
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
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
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put

internal enum class AlarmPlan { EXACT, WINDOW }

internal fun alarmPlan(apiLevel: Int, canExact: Boolean): AlarmPlan =
    if (apiLevel < 31 || canExact) AlarmPlan.EXACT else AlarmPlan.WINDOW

internal data class HostToastState(
    val id: Long,
    val appId: String,
    val message: String,
    val kind: String? = null,
)

internal data class HostAlertState(
    val id: Long,
    val appId: String,
    val title: String,
    val message: String?,
    val buttons: List<String>,
)

internal data class HostRecordingState(
    val id: Long,
    val appId: String,
    val maxSeconds: Int,
)

internal data class NavigationHostCallbacks(
    val isSafeMode: () -> Boolean,
    val openApp: (targetAppId: String, screen: String?, params: JsonObject?) -> Unit,
)

/**
 * Android implementation of [CapabilityHostUI] for runtime permissions (`POST_NOTIFICATIONS`,
 * `RECORD_AUDIO`), app-attributed local notifications (K-01, K-02), in-app toast/alert overlays,
 * navigation stacks, and launcher app inventory.
 *
 * Holds only `applicationContext` strongly plus [WeakReference]s to the active [ComponentActivity]
 * and its [ActivityResultLauncher], cleared on `onDestroy`, so an in-flight bridge call can never
 * leak an Activity.
 */
internal class AndroidHostUI(
    context: Context,
    activity: ComponentActivity? = null,
    permissionLauncher: ActivityResultLauncher<String>? = null,
    speechLauncher: ActivityResultLauncher<Intent>? = null,
    private val appDisplayName: (String) -> String = { appId ->
        defaultDisplayName(context.applicationContext, appId)
    },
    private val installedAppsProvider: () -> List<InstalledAppSummary> = {
        HostRepository(context.applicationContext).installedAppSummaries()
    },
) : CapabilityHostUI {
    private data class PendingAlert(
        val id: Long,
        val buttonCount: Int,
        val deferred: CompletableDeferred<Int?>,
    )

    private data class PendingRecording(
        val id: Long,
        val deferred: CompletableDeferred<Boolean>,
    )

    private class FallbackToIntentException : Exception()

    private val appContext: Context = context.applicationContext
    private val activityRef = AtomicReference<WeakReference<ComponentActivity>?>(activity?.let(::WeakReference))
    private val launcherRef = AtomicReference<WeakReference<ActivityResultLauncher<String>>?>(permissionLauncher?.let(::WeakReference))
    private val speechLauncherRef = AtomicReference<WeakReference<ActivityResultLauncher<Intent>>?>(speechLauncher?.let(::WeakReference))
    private val pendingPermission = AtomicReference<CompletableDeferred<Boolean?>?>(null)
    private val pendingSpeechActivity = AtomicReference<CompletableDeferred<String?>?>(null)
    private val activeSpeechCancel = AtomicReference<(() -> Unit)?>(null)
    private val pendingAlert = AtomicReference<PendingAlert?>(null)
    private val pendingRecording = AtomicReference<PendingRecording?>(null)
    private val navigationCallbacksRef = AtomicReference<NavigationHostCallbacks?>(null)
    private val activeAppIdRef = AtomicReference<String?>(null)
    private val promptMutex = Mutex()
    private val alertMutex = Mutex()
    private val voiceMutex = Mutex()
    private val navLock = Any()
    private val navigationStacks = mutableMapOf<String, MutableList<NavigationRoute>>()
    private val nextToastId = AtomicLong(0)
    private val nextAlertId = AtomicLong(0)
    private val nextRecordingId = AtomicLong(0)
    private val _toastState = MutableStateFlow<HostToastState?>(null)
    private val _alertState = MutableStateFlow<HostAlertState?>(null)
    private val _recordingState = MutableStateFlow<HostRecordingState?>(null)
    private val _activeNavigationRoute = MutableStateFlow<NavigationRoute?>(null)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val scheduler = Executors.newSingleThreadScheduledExecutor { runnable ->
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
    private fun publishMain(write: () -> Unit): Unit = publishHostUiState(
        write = write,
        onMainThread = { Looper.myLooper() == Looper.getMainLooper() },
        post = { runnable -> mainHandler.post(runnable) },
    )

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
     * Resolve the currently shown [AlertDialog] with [index] or `null` if dismissed. Safe from any
     * thread (the compose `onClick` wires it on the UI thread, the bridge tests from theirs); the
     * visible state is cleared on the main thread and the waiting call resolves immediately.
     */
    fun resolvePendingAlert(index: Int?) {
        val current = pendingAlert.getAndSet(null) ?: return
        publishMain { _alertState.value = null }
        val validIndex = index?.takeIf { it in 0 until current.buttonCount }
        current.deferred.complete(validIndex)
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

    /** Complete or cancel the active audio recording from the host recording overlay; any thread. */
    fun resolvePendingRecording(cancelled: Boolean) {
        val current = pendingRecording.getAndSet(null) ?: return
        publishMain { _recordingState.value = null }
        current.deferred.complete(cancelled)
    }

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
            }
            pendingAlert.getAndSet(null)?.deferred?.cancel(CancellationException("Host activity destroyed"))
            pendingRecording.getAndSet(null)?.deferred?.cancel(CancellationException("Host activity destroyed"))
            clearNavigationHost()
        }
    }

    private fun activeActivity(): ComponentActivity? =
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

    /**
     * Post an immediate notification or schedule a future one via [AlarmManager] and
     * [ScheduledNotificationReceiver] so it survives process death (RR12-003).
     * Scheduled delivery is no earlier than the requested time and normally within ten minutes.
     *
     * Limitation: [AlarmManager] alarms do not survive device reboot; re-arming on `BOOT_COMPLETED`
     * is intentionally not implemented. The manifest declares neither SCHEDULE_EXACT_ALARM nor
     * USE_EXACT_ALARM, so on API 31+ `canScheduleExactAlarms()` is false and scheduled notifications
     * use an inexact `setWindow` (delivery may be deferred by minutes); exact delivery is API < 31 only.
     */
    // The exact-alarm branch is reached only when alarmPlan() allows exact alarms, i.e. on API < 31
    // (no permission required) or after canScheduleExactAlarms() returned true. Lint cannot see
    // through alarmPlan(), hence the targeted suppression.
    @SuppressLint("MissingPermission")
    override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) {
        val status = permissionStatus("notifications")
        if (status == "denied") throw CapabilityException("DENIED", "Notification permission denied")
        if (status != "granted") throw CapabilityException("UNAVAILABLE", "Notifications are unavailable")

        val displayName = appDisplayName(appId).takeIf { it.isNotBlank() } ?: appId.ifBlank { "Smush" }
        val manager = appContext.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager
            ?: throw CapabilityException("UNAVAILABLE", "Notification service unavailable")
        val store = ScheduledNotificationStore(appContext)
        val notificationId = try {
            store.allocateId()
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "Unable to allocate notification id")
        }

        if (atMillis == null || atMillis <= System.currentTimeMillis()) {
            val notification = buildAppNotification(appContext, manager, appId, displayName, title, body)
            notifyNow(notificationId, notification)
            return
        }

        val record = ScheduledNotificationRecord(
            requestId = notificationId,
            appId = appId,
            displayName = displayName,
            title = title,
            body = body,
            atMillis = atMillis,
        )
        try {
            store.save(record)
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "Unable to persist scheduled notification")
        }

        val alarmManager = appContext.getSystemService(Context.ALARM_SERVICE) as? AlarmManager
        if (alarmManager == null) {
            runCatching { store.remove(notificationId) }
            throw CapabilityException("UNAVAILABLE", "Alarm service unavailable")
        }
        val intent = Intent(appContext, ScheduledNotificationReceiver::class.java).apply {
            putExtra(ScheduledNotificationReceiver.EXTRA_NOTIFICATION_ID, notificationId)
        }
        val pendingIntent = try {
            PendingIntent.getBroadcast(
                appContext,
                notificationId,
                intent,
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
        } catch (_: Exception) {
            runCatching { store.remove(notificationId) }
            throw CapabilityException("INTERNAL", "Unable to schedule notification")
        }
        try {
            val canExact = Build.VERSION.SDK_INT < 31 || alarmManager.canScheduleExactAlarms()
            when (alarmPlan(Build.VERSION.SDK_INT, canExact)) {
                AlarmPlan.EXACT -> alarmManager.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, atMillis, pendingIntent)
                AlarmPlan.WINDOW -> alarmManager.setWindow(AlarmManager.RTC_WAKEUP, atMillis, 10 * 60_000L, pendingIntent)
            }
        } catch (_: Exception) {
            runCatching { pendingIntent.cancel() }
            runCatching { store.remove(notificationId) }
            throw CapabilityException("INTERNAL", "Unable to schedule notification")
        }
    }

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
            pendingAlert.getAndSet(PendingAlert(id, effectiveButtons.size, deferred))?.deferred?.complete(null)
            publishMain {
                _alertState.value = HostAlertState(
                    id = id,
                    appId = appId,
                    title = title,
                    message = message,
                    buttons = effectiveButtons,
                )
            }
            try {
                deferred.await()
            } finally {
                val current = pendingAlert.get()
                if (current?.id == id) {
                    pendingAlert.compareAndSet(current, null)
                    publishMain { _alertState.value = null }
                }
            }
        }

    override suspend fun navigate(appId: String, action: NavigationAction): JsonObject {
        if (!supportsNavigation) {
            throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable")
        }
        return synchronized(navLock) {
            val stack = navigationStacks.getOrPut(appId) { mutableListOf(NavigationRoute("root")) }
            if (stack.isEmpty()) stack.add(NavigationRoute("root"))
            when (action) {
                is NavigationAction.Push -> {
                    if (stack.size >= CapabilityBroker.MAX_NAVIGATION_DEPTH) {
                        throw CapabilityException(
                            "INVALID_ARGUMENT",
                            "Navigation stack depth cannot exceed ${CapabilityBroker.MAX_NAVIGATION_DEPTH}",
                        )
                    }
                    val route = NavigationRoute(action.screen, action.params)
                    stack.add(route)
                    if (activeAppIdRef.get() == appId) {
                        publishMain { _activeNavigationRoute.value = route }
                    }
                    buildJsonObject {
                        put("screen", action.screen)
                        put("depth", stack.size)
                    }
                }
                is NavigationAction.Replace -> {
                    val route = NavigationRoute(action.screen, action.params)
                    stack[stack.lastIndex] = route
                    if (activeAppIdRef.get() == appId) {
                        publishMain { _activeNavigationRoute.value = route }
                    }
                    buildJsonObject {
                        put("screen", action.screen)
                        put("depth", stack.size)
                    }
                }
                NavigationAction.Pop -> {
                    val canPop = stack.size > 1
                    if (canPop) {
                        stack.removeAt(stack.lastIndex)
                    }
                    val top = stack.last()
                    if (activeAppIdRef.get() == appId) {
                        publishMain { _activeNavigationRoute.value = top }
                    }
                    buildJsonObject {
                        put("canPop", canPop)
                        put("screen", top.screen)
                    }
                }
            }
        }
    }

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

    override suspend fun record(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult {
        activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.record")
        ensureMicrophonePermission()
        return voiceMutex.withLock {
            activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.record")
            val boundedSeconds = maxSeconds.coerceIn(1, CapabilityBroker.MAX_VOICE_SECONDS)
            val boundedBytes = maxBytes.coerceIn(1L, CapabilityBroker.MAX_VOICE_BYTES)
            destination.parent?.let { Files.createDirectories(it) }
            val recorder = createMediaRecorder()
            val id = nextRecordingId.incrementAndGet()
            val deferred = CompletableDeferred<Boolean>()
            val pending = PendingRecording(id, deferred)
            var timeoutFuture: ScheduledFuture<*>? = null
            var startedAtMs = System.currentTimeMillis()
            var started = false
            try {
                recorder.setAudioSource(MediaRecorder.AudioSource.MIC)
                recorder.setOutputFormat(MediaRecorder.OutputFormat.MPEG_4)
                recorder.setAudioEncoder(MediaRecorder.AudioEncoder.AAC)
                recorder.setAudioSamplingRate(RECORD_SAMPLE_RATE_HZ)
                recorder.setAudioChannels(1)
                recorder.setAudioEncodingBitRate(RECORD_BIT_RATE)
                recorder.setMaxDuration(boundedSeconds * 1000)
                recorder.setMaxFileSize(boundedBytes)
                recorder.setOutputFile(destination.toAbsolutePath().toString())
                recorder.setOnInfoListener { _, what, _ ->
                    if (what == MediaRecorder.MEDIA_RECORDER_INFO_MAX_DURATION_REACHED ||
                        what == MediaRecorder.MEDIA_RECORDER_INFO_MAX_FILESIZE_REACHED
                    ) {
                        resolvePendingRecording(cancelled = false)
                    }
                }
                recorder.setOnErrorListener { _, what, _ ->
                    pendingRecording.getAndSet(null)?.let {
                        publishMain { _recordingState.value = null }
                        it.deferred.completeExceptionally(CapabilityException("INTERNAL", "Audio recording failed ($what)"))
                    }
                }
                recorder.prepare()
                recorder.start()
                started = true
                startedAtMs = System.currentTimeMillis()
                pendingRecording.getAndSet(pending)?.deferred?.cancel(CancellationException("Superseded by another recording"))
                publishMain { _recordingState.value = HostRecordingState(id = id, appId = appId, maxSeconds = boundedSeconds) }
                timeoutFuture = scheduler.schedule(
                    { resolvePendingRecording(cancelled = false) },
                    boundedSeconds * 1000L + 500L,
                    TimeUnit.MILLISECONDS,
                )
                val cancelled = deferred.await()
                val durationMs = (System.currentTimeMillis() - startedAtMs)
                    .coerceIn(0L, CapabilityBroker.MAX_VOICE_DURATION_MS.toLong())
                    .toInt()
                runCatching { recorder.stop() }
                if (cancelled) {
                    runCatching { Files.deleteIfExists(destination) }
                    return@withLock RecordResult(cancelled = true)
                }
                val bytes = if (Files.isRegularFile(destination)) Files.size(destination) else 0L
                RecordResult(cancelled = false, durationMs = durationMs, bytes = bytes)
            } catch (e: CapabilityException) {
                runCatching { Files.deleteIfExists(destination) }
                throw e
            } catch (e: CancellationException) {
                runCatching { Files.deleteIfExists(destination) }
                throw e
            } catch (_: SecurityException) {
                runCatching { Files.deleteIfExists(destination) }
                throw CapabilityException("DENIED", "Microphone permission denied")
            } catch (_: Exception) {
                runCatching { Files.deleteIfExists(destination) }
                throw CapabilityException(
                    if (started) "INTERNAL" else "UNAVAILABLE",
                    "Audio recording failed",
                )
            } finally {
                timeoutFuture?.cancel(false)
                val current = pendingRecording.get()
                if (current?.id == id) {
                    pendingRecording.compareAndSet(current, null)
                    publishMain { _recordingState.value = null }
                }
                if (started) runCatching { recorder.stop() }
                runCatching { recorder.release() }
            }
        }
    }

    private suspend fun ensureMicrophonePermission() {
        val current = permissionStatus("microphone")
        val resolved = if (current == "prompt") requestPermission("microphone") else current
        when (resolved) {
            "granted" -> Unit
            "denied" -> throw CapabilityException("DENIED", "Microphone permission denied")
            else -> throw CapabilityException("UNAVAILABLE", "Microphone is unavailable")
        }
    }

    private fun buildSpeechIntent(prompt: String?): Intent = Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH).apply {
        putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
        putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
        putExtra(RecognizerIntent.EXTRA_MAX_RESULTS, 1)
        if (!prompt.isNullOrBlank()) putExtra(RecognizerIntent.EXTRA_PROMPT, prompt)
    }

    private fun canFallbackToRecognizerIntent(): Boolean =
        speechLauncherRef.get()?.get() != null &&
            buildSpeechIntent(null).resolveActivity(appContext.packageManager) != null

    private suspend fun dictateWithSpeechRecognizer(prompt: String?, maxSeconds: Int): String? {
        val deferred = CompletableDeferred<String?>()
        val recognizerRef = AtomicReference<SpeechRecognizer?>(null)
        val speechStarted = AtomicBoolean(false)
        val latestPartial = AtomicReference<String?>(null)
        var stopFuture: ScheduledFuture<*>? = null
        var graceFuture: ScheduledFuture<*>? = null

        val cancelAction: () -> Unit = {
            mainHandler.post {
                runCatching { recognizerRef.get()?.cancel() }
                deferred.cancel(CancellationException("Host activity destroyed"))
            }
        }
        activeSpeechCancel.getAndSet(cancelAction)?.invoke()

        mainHandler.post {
            try {
                val recognizer = SpeechRecognizer.createSpeechRecognizer(appContext)
                recognizerRef.set(recognizer)
                recognizer.setRecognitionListener(object : RecognitionListener {
                    override fun onReadyForSpeech(params: Bundle?) = Unit
                    override fun onBeginningOfSpeech() {
                        speechStarted.set(true)
                    }
                    override fun onRmsChanged(rmsdB: Float) = Unit
                    override fun onBufferReceived(buffer: ByteArray?) = Unit
                    override fun onEndOfSpeech() = Unit
                    override fun onEvent(eventType: Int, params: Bundle?) = Unit
                    override fun onPartialResults(partialResults: Bundle?) {
                        partialResults?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                            ?.firstOrNull()
                            ?.takeIf { it.isNotEmpty() }
                            ?.let { latestPartial.set(it) }
                    }
                    override fun onResults(results: Bundle?) {
                        val text = results?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                            ?.firstOrNull()
                            ?.takeIf { it.isNotEmpty() }
                            ?: latestPartial.get()
                        deferred.complete(text)
                    }
                    override fun onError(error: Int) {
                        when (error) {
                            SpeechRecognizer.ERROR_INSUFFICIENT_PERMISSIONS ->
                                deferred.completeExceptionally(CapabilityException("DENIED", "Microphone permission denied"))
                            SpeechRecognizer.ERROR_NO_MATCH,
                            SpeechRecognizer.ERROR_SPEECH_TIMEOUT ->
                                deferred.complete(latestPartial.get())
                            else -> if (!speechStarted.get() && canFallbackToRecognizerIntent()) {
                                deferred.completeExceptionally(FallbackToIntentException())
                            } else {
                                deferred.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition failed ($error)"))
                            }
                        }
                    }
                })
                recognizer.startListening(buildSpeechIntent(prompt))
            } catch (_: SecurityException) {
                deferred.completeExceptionally(CapabilityException("DENIED", "Microphone permission denied"))
            } catch (_: Exception) {
                if (canFallbackToRecognizerIntent()) {
                    deferred.completeExceptionally(FallbackToIntentException())
                } else {
                    deferred.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition is unavailable"))
                }
            }
        }

        stopFuture = scheduler.schedule(
            { mainHandler.post { runCatching { recognizerRef.get()?.stopListening() } } },
            maxSeconds * 1000L,
            TimeUnit.MILLISECONDS,
        )
        graceFuture = scheduler.schedule(
            {
                mainHandler.post {
                    runCatching { recognizerRef.get()?.cancel() }
                    deferred.complete(latestPartial.get())
                }
            },
            maxSeconds * 1000L + 1500L,
            TimeUnit.MILLISECONDS,
        )

        return try {
            deferred.await()
        } finally {
            stopFuture.cancel(false)
            graceFuture.cancel(false)
            activeSpeechCancel.compareAndSet(cancelAction, null)
            mainHandler.post {
                runCatching { recognizerRef.getAndSet(null)?.destroy() }
            }
        }
    }

    private suspend fun dictateWithRecognizerIntent(prompt: String?, maxSeconds: Int): String? {
        val activity = activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.dictate")
        val launcher = speechLauncherRef.get()?.get()
            ?: throw CapabilityException("UNAVAILABLE", "Speech recognition is unavailable")
        val intent = buildSpeechIntent(prompt)
        if (intent.resolveActivity(appContext.packageManager) == null) {
            throw CapabilityException("UNAVAILABLE", "Speech recognition is unavailable")
        }
        val deferred = CompletableDeferred<String?>()
        return awaitSpeechActivityResult(
            pending = pendingSpeechActivity,
            deferred = deferred,
            scheduler = scheduler,
            timeoutMs = maxSeconds * 1000L,
        ) {
            activity.runOnUiThread {
                runCatching { launcher.launch(intent) }
                    .onFailure {
                        pendingSpeechActivity.getAndSet(null)
                            ?.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition is unavailable"))
                    }
            }
        }
    }

    @Suppress("DEPRECATION")
    private fun createMediaRecorder(): MediaRecorder =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) MediaRecorder(appContext) else MediaRecorder()

    @SuppressLint("MissingPermission")
    private fun notifyNow(notificationId: Int, notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(appContext, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            throw CapabilityException("DENIED", "Notification permission denied")
        }
        try {
            NotificationManagerCompat.from(appContext).notify(notificationId, notification)
        } catch (_: SecurityException) {
            throw CapabilityException("DENIED", "Notification permission denied")
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "Unable to post notification")
        }
    }

    private fun checkPromptOrDenied(permission: String): String {
        val asked = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(askedKey(permission), false)
        if (!asked) return "prompt"
        val activity = activityRef.get()?.get()?.takeIf { !it.isFinishing && !it.isDestroyed }
        if (activity != null && ActivityCompat.shouldShowRequestPermissionRationale(activity, permission)) {
            return "prompt"
        }
        return "denied"
    }

    companion object {
        private const val PREFS_NAME = "smush-os-permissions"
        private const val TOAST_DURATION_MS = 2500L
        private const val RECORD_SAMPLE_RATE_HZ = 22_050
        private const val RECORD_BIT_RATE = 64_000
        private fun askedKey(permission: String): String = "asked:$permission"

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
