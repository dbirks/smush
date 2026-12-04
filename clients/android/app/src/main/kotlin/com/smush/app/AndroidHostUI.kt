package com.smush.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import androidx.activity.ComponentActivity
import androidx.activity.result.ActivityResultLauncher
import androidx.core.app.ActivityCompat
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.CapabilityHostUI
import com.smush.core.InstalledAppSummary
import com.smush.core.NavigationAction
import com.smush.core.NavigationRoute
import java.lang.ref.WeakReference
import java.nio.file.Files
import java.util.concurrent.CancellationException
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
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

    private val appContext: Context = context.applicationContext
    private val activityRef = AtomicReference<WeakReference<ComponentActivity>?>(activity?.let(::WeakReference))
    private val launcherRef = AtomicReference<WeakReference<ActivityResultLauncher<String>>?>(permissionLauncher?.let(::WeakReference))
    private val pendingPermission = AtomicReference<CompletableDeferred<Boolean?>?>(null)
    private val pendingAlert = AtomicReference<PendingAlert?>(null)
    private val navigationCallbacksRef = AtomicReference<NavigationHostCallbacks?>(null)
    private val activeAppIdRef = AtomicReference<String?>(null)
    private val promptMutex = Mutex()
    private val alertMutex = Mutex()
    private val navLock = Any()
    private val navigationStacks = mutableMapOf<String, MutableList<NavigationRoute>>()
    private val nextNotificationId = AtomicInteger(1000)
    private val nextToastId = AtomicLong(0)
    private val nextAlertId = AtomicLong(0)
    private val _toastState = MutableStateFlow<HostToastState?>(null)
    private val _alertState = MutableStateFlow<HostAlertState?>(null)
    private val _activeNavigationRoute = MutableStateFlow<NavigationRoute?>(null)
    private val scheduler = Executors.newSingleThreadScheduledExecutor { runnable ->
        Thread(runnable, "smush-notifications").apply { isDaemon = true }
    }

    val toastState: StateFlow<HostToastState?> = _toastState.asStateFlow()
    val alertState: StateFlow<HostAlertState?> = _alertState.asStateFlow()
    val activeNavigationRoute: StateFlow<NavigationRoute?> = _activeNavigationRoute.asStateFlow()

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
        _activeNavigationRoute.value = null
    }

    /** Track which app is currently displayed so [activeNavigationRoute] reflects its stack top. */
    fun setActiveApp(appId: String?) {
        activeAppIdRef.set(appId)
        _activeNavigationRoute.value = if (appId == null) {
            null
        } else {
            synchronized(navLock) {
                navigationStacks.getOrPut(appId) { mutableListOf(NavigationRoute("root")) }.lastOrNull()
            }
        }
    }

    /** Initialize or reset [appId]'s navigation stack to a single route. */
    fun resetNavigation(appId: String, screen: String = "root", params: JsonObject? = null) {
        val route = NavigationRoute(screen, params)
        synchronized(navLock) {
            navigationStacks[appId] = mutableListOf(route)
            if (activeAppIdRef.get() == appId) {
                _activeNavigationRoute.value = route
            }
        }
    }

    fun navigationStack(appId: String): List<NavigationRoute> = synchronized(navLock) {
        navigationStacks[appId]?.toList().orEmpty()
    }

    /** Dismiss any transient toast or pending alert overlay (e.g. on app hand-off). */
    fun clearOverlays() {
        _toastState.value = null
        resolvePendingAlert(null)
    }

    /** Resolve the currently shown [AlertDialog] from the UI thread with [index] or `null` if dismissed. */
    fun resolvePendingAlert(index: Int?) {
        val current = pendingAlert.getAndSet(null) ?: return
        _alertState.value = null
        val validIndex = index?.takeIf { it in 0 until current.buttonCount }
        current.deferred.complete(validIndex)
    }

    /** Detach the destroyed [activity] and cancel any pending prompt or alert waiting on it. */
    fun clearActivity(activity: ComponentActivity) {
        val current = activityRef.get()?.get()
        if (current === activity || current == null) {
            activityRef.set(null)
            launcherRef.set(null)
            pendingPermission.getAndSet(null)?.complete(null)
            _toastState.value = null
            _alertState.value = null
            pendingAlert.getAndSet(null)?.deferred?.cancel(CancellationException("Host activity destroyed"))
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
            .edit()
            .putBoolean(askedKey(androidPermission), true)
            .apply()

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

    override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) {
        val status = permissionStatus("notifications")
        if (status == "denied") throw CapabilityException("DENIED", "Notification permission denied")
        if (status != "granted") throw CapabilityException("UNAVAILABLE", "Notifications are unavailable")

        val displayName = appDisplayName(appId).takeIf { it.isNotBlank() } ?: appId.ifBlank { "Smush" }
        val channelId = "smush.app.${appId.ifBlank { "default" }}"
        val manager = appContext.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager
            ?: throw CapabilityException("UNAVAILABLE", "Notification service unavailable")
        manager.createNotificationChannel(
            NotificationChannel(channelId, displayName, NotificationManager.IMPORTANCE_DEFAULT),
        )

        val notification = NotificationCompat.Builder(appContext, channelId)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle("$displayName: $title")
            .setContentText(body ?: "")
            .setGroup(channelId)
            .setAutoCancel(true)
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .build()

        val notificationId = nextNotificationId.incrementAndGet()
        val delayMs = if (atMillis == null) 0L else (atMillis - System.currentTimeMillis()).coerceAtLeast(0L)
        if (delayMs == 0L) {
            notifySafely(notificationId, notification)
        } else {
            scheduler.schedule(
                { runCatching { notifySafely(notificationId, notification) } },
                delayMs,
                TimeUnit.MILLISECONDS,
            )
        }
    }

    override suspend fun showToast(appId: String, message: String, kind: String?) {
        activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for ui.toast")
        val id = nextToastId.incrementAndGet()
        val toast = HostToastState(id = id, appId = appId, message = message, kind = kind)
        _toastState.value = toast
        scheduler.schedule(
            {
                if (_toastState.value?.id == id) {
                    _toastState.compareAndSet(toast, null)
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
            _alertState.value = HostAlertState(
                id = id,
                appId = appId,
                title = title,
                message = message,
                buttons = effectiveButtons,
            )
            try {
                deferred.await()
            } finally {
                val current = pendingAlert.get()
                if (current?.id == id) {
                    pendingAlert.compareAndSet(current, null)
                    _alertState.value = null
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
                        _activeNavigationRoute.value = route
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
                        _activeNavigationRoute.value = route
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
                        _activeNavigationRoute.value = top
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

    @SuppressLint("MissingPermission")
    private fun notifySafely(notificationId: Int, notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(appContext, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        NotificationManagerCompat.from(appContext).notify(notificationId, notification)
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
        private fun askedKey(permission: String): String = "asked:$permission"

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
