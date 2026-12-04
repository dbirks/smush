package com.smush.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put

internal data class ScheduledNotificationRecord(
    val requestId: Int,
    val appId: String,
    val displayName: String,
    val title: String,
    val body: String? = null,
    val atMillis: Long,
)

/** Persistence adapter for [ScheduledNotificationStore], abstracting `SharedPreferences` for JVM tests. */
internal interface ScheduledNotificationPrefs {
    fun getInt(key: String, default: Int): Int
    fun getString(key: String): String?
    fun putInt(key: String, value: Int): Boolean
    fun putString(key: String, value: String): Boolean
    fun remove(key: String): Boolean
}

internal class SharedPrefsScheduledNotificationPrefs(context: Context) : ScheduledNotificationPrefs {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    override fun getInt(key: String, default: Int): Int = prefs.getInt(key, default)
    override fun getString(key: String): String? = prefs.getString(key, null)
    override fun putInt(key: String, value: Int): Boolean = prefs.edit().putInt(key, value).commit()
    override fun putString(key: String, value: String): Boolean = prefs.edit().putString(key, value).commit()
    override fun remove(key: String): Boolean = prefs.edit().remove(key).commit()

    companion object {
        const val PREFS_NAME = "smush-scheduled-notifications"
    }
}

/**
 * Durable store for future `notifications.request` payloads and unique alarm request IDs (RR12-003).
 *
 * Uses synchronous `commit()` writes under a process-wide lock so scheduled payloads and IDs survive
 * immediate process death without colliding across restarts.
 */
internal class ScheduledNotificationStore(private val prefs: ScheduledNotificationPrefs) {
    constructor(context: Context) : this(SharedPrefsScheduledNotificationPrefs(context))

    fun allocateId(): Int = synchronized(storeLock) {
        val current = prefs.getInt(KEY_NEXT_ID, INITIAL_NOTIFICATION_ID).coerceAtLeast(INITIAL_NOTIFICATION_ID)
        val next = if (current >= Int.MAX_VALUE - 1) INITIAL_NOTIFICATION_ID else current + 1
        check(prefs.putInt(KEY_NEXT_ID, next)) { "Failed to persist notification id" }
        current
    }

    fun save(record: ScheduledNotificationRecord) {
        synchronized(storeLock) {
            check(prefs.putString(recordKey(record.requestId), encode(record))) {
                "Failed to persist scheduled notification"
            }
        }
    }

    fun load(requestId: Int): ScheduledNotificationRecord? = synchronized(storeLock) {
        val raw = prefs.getString(recordKey(requestId)) ?: return@synchronized null
        decode(raw)
    }

    fun take(requestId: Int): ScheduledNotificationRecord? = synchronized(storeLock) {
        val key = recordKey(requestId)
        val raw = prefs.getString(key) ?: return@synchronized null
        prefs.remove(key)
        decode(raw)
    }

    fun remove(requestId: Int) {
        synchronized(storeLock) {
            prefs.remove(recordKey(requestId))
        }
    }

    companion object {
        private const val INITIAL_NOTIFICATION_ID = 1000
        private const val KEY_NEXT_ID = "next_id"
        private const val KEY_RECORD_PREFIX = "notif_"
        private val storeLock = Any()

        internal fun recordKey(requestId: Int): String = "$KEY_RECORD_PREFIX$requestId"

        internal fun encode(record: ScheduledNotificationRecord): String = buildJsonObject {
            put("requestId", record.requestId)
            put("appId", record.appId)
            put("displayName", record.displayName)
            put("title", record.title)
            if (record.body != null) put("body", record.body)
            put("atMillis", record.atMillis)
        }.toString()

        internal fun decode(raw: String): ScheduledNotificationRecord? = runCatching {
            val obj = Json.parseToJsonElement(raw).jsonObject
            val requestId = (obj["requestId"] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull ?: return null
            val appId = (obj["appId"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val displayName = (obj["displayName"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val title = (obj["title"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val bodyElem = obj["body"]
            val body = when (bodyElem) {
                null, JsonNull -> null
                is JsonPrimitive -> if (bodyElem.isString) bodyElem.contentOrNull else return null
                else -> return null
            }
            val atMillis = (obj["atMillis"] as? JsonPrimitive)?.takeIf { !it.isString }?.longOrNull ?: return null
            ScheduledNotificationRecord(
                requestId = requestId,
                appId = appId,
                displayName = displayName,
                title = title,
                body = body,
                atMillis = atMillis,
            )
        }.getOrNull()
    }
}

internal fun buildAppNotification(
    context: Context,
    manager: NotificationManager,
    appId: String,
    displayName: String,
    title: String,
    body: String?,
): Notification {
    val resolvedName = displayName.takeIf { it.isNotBlank() } ?: appId.ifBlank { "Smush" }
    val channelId = "smush.app.${appId.ifBlank { "default" }}"
    manager.createNotificationChannel(
        NotificationChannel(channelId, resolvedName, NotificationManager.IMPORTANCE_DEFAULT),
    )
    return NotificationCompat.Builder(context, channelId)
        .setSmallIcon(android.R.drawable.ic_dialog_info)
        .setContentTitle("$resolvedName: $title")
        .setContentText(body ?: "")
        .setGroup(channelId)
        .setAutoCancel(true)
        .setPriority(NotificationCompat.PRIORITY_DEFAULT)
        .build()
}

/**
 * BroadcastReceiver invoked by [android.app.AlarmManager] to deliver scheduled local notifications
 * after process death (RR12-003).
 *
 * Limitation: [android.app.AlarmManager] schedules are cleared by the OS across device reboots;
 * re-arming pending alarms on `BOOT_COMPLETED` is intentionally not implemented.
 */
class ScheduledNotificationReceiver : BroadcastReceiver() {
    @SuppressLint("MissingPermission")
    override fun onReceive(context: Context, intent: Intent?) {
        val requestId = intent?.getIntExtra(EXTRA_NOTIFICATION_ID, -1) ?: -1
        if (requestId < 0) return
        val appContext = context.applicationContext
        val record = ScheduledNotificationStore(appContext).take(requestId) ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(appContext, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        if (!NotificationManagerCompat.from(appContext).areNotificationsEnabled()) {
            return
        }
        val manager = appContext.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        val notification = buildAppNotification(
            context = appContext,
            manager = manager,
            appId = record.appId,
            displayName = record.displayName,
            title = record.title,
            body = record.body,
        )
        runCatching {
            NotificationManagerCompat.from(appContext).notify(record.requestId, notification)
        }
    }

    companion object {
        const val EXTRA_NOTIFICATION_ID = "smush.notification.requestId"
    }
}
