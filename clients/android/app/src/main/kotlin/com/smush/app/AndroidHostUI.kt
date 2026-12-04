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
import com.smush.core.CapabilityException
import com.smush.core.CapabilityHostUI
import java.lang.ref.WeakReference
import java.nio.file.Files
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject

/**
 * Android implementation of [CapabilityHostUI] for runtime permissions (`POST_NOTIFICATIONS`,
 * `RECORD_AUDIO`) and app-attributed local notifications (K-01, K-02).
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
) : CapabilityHostUI {
    private val appContext: Context = context.applicationContext
    private val activityRef = AtomicReference<WeakReference<ComponentActivity>?>(activity?.let(::WeakReference))
    private val launcherRef = AtomicReference<WeakReference<ActivityResultLauncher<String>>?>(permissionLauncher?.let(::WeakReference))
    private val pendingPermission = AtomicReference<CompletableDeferred<Boolean?>?>(null)
    private val promptMutex = Mutex()
    private val nextNotificationId = AtomicInteger(1000)
    private val scheduler = Executors.newSingleThreadScheduledExecutor { runnable ->
        Thread(runnable, "smush-notifications").apply { isDaemon = true }
    }

    /** Detach the destroyed [activity] and cancel any pending prompt waiting on it. */
    fun clearActivity(activity: ComponentActivity) {
        val current = activityRef.get()?.get()
        if (current === activity || current == null) {
            activityRef.set(null)
            launcherRef.set(null)
            pendingPermission.getAndSet(null)?.complete(null)
        }
    }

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
