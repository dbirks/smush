package com.smush.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.AlarmManager
import android.app.Notification
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.ActivityCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.smush.core.CapabilityException

// Split out of AndroidHostUI.kt as a pure move refactor; AndroidHostUI.kt holds the owning
// class and all of its state.
// Split out of AndroidHostUI.kt as a pure move refactor; see that file for the owning class.
// Notification delivery (immediate and AlarmManager-scheduled, RR12-003) plus the
// prompt-vs-denied permission probe shared with AndroidHostUI.permissionStatus.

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
internal suspend fun AndroidHostUI.postNotificationAt(appId: String, title: String, body: String?, atMillis: Long?) {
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

@SuppressLint("MissingPermission")
internal fun AndroidHostUI.notifyNow(notificationId: Int, notification: Notification) {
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

internal fun AndroidHostUI.checkPromptOrDenied(permission: String): String {
    val asked = appContext.getSharedPreferences(AndroidHostUI.PREFS_NAME, Context.MODE_PRIVATE)
        .getBoolean(AndroidHostUI.askedKey(permission), false)
    if (!asked) return "prompt"
    val activity = activityRef.get()?.get()?.takeIf { !it.isFinishing && !it.isDestroyed }
    if (activity != null && ActivityCompat.shouldShowRequestPermissionRationale(activity, permission)) {
        return "prompt"
    }
    return "denied"
}
