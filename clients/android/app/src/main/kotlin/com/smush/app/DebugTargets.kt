package com.smush.app

import android.app.Activity
import android.content.Context
import android.graphics.Rect
import com.smush.core.DebugLogEntry
import com.smush.core.DebugProtocol
import com.smush.core.DebugServerSession
import com.smush.core.DebugSessionStore
import com.smush.core.DebugTarget
import com.smush.core.DebugTargetState
import com.smush.core.LogSource
import com.smush.core.RemoteDebuggingStore
import com.smush.core.UiEvent
import com.smush.core.UiTree
import java.lang.ref.WeakReference
import java.time.Instant
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject

/**
 * Bounded per-app log ring (200 entries per app id) supplying the `logs` debug command (AC-23).
 *
 * HostBridge's log sink can call `DebugTargets.logRing.append(appId, level, message)` to record
 * guest logs alongside logcat.
 */
class LogRing(private val maxEntriesPerApp: Int = DebugProtocol.LOG_LIMIT) : LogSource {
    private val lock = Any()
    private val byApp = mutableMapOf<String, ArrayDeque<DebugLogEntry>>()

    @JvmOverloads
    fun append(
        appId: String,
        level: String,
        message: String,
        timestampIso: String = Instant.now().toString(),
    ) {
        synchronized(lock) {
            val deque = byApp.getOrPut(appId) { ArrayDeque() }
            deque.addLast(
                DebugLogEntry(
                    timestampIso = timestampIso,
                    level = level,
                    message = message,
                    appId = appId,
                ),
            )
            while (deque.size > maxEntriesPerApp) {
                deque.removeFirst()
            }
        }
    }

    override fun recentLogs(appId: String?, limit: Int): List<DebugLogEntry> {
        if (limit <= 0) return emptyList()
        val capped = limit.coerceAtMost(maxEntriesPerApp)
        synchronized(lock) {
            if (appId == null) return emptyList()
            val deque = byApp[appId] ?: return emptyList()
            val start = (deque.size - capped).coerceAtLeast(0)
            return deque.drop(start)
        }
    }

    fun clear(appId: String? = null) {
        synchronized(lock) {
            if (appId == null) byApp.clear() else byApp.remove(appId)
        }
    }
}

class AppDebugTarget(
    override val appId: String,
    override val instanceToken: Any,
    private val treeProvider: () -> UiTree?,
    private val dispatcher: (UiEvent) -> Unit,
) : DebugTarget {
    override val tree: UiTree?
        get() = treeProvider()

    override fun dispatch(event: UiEvent) {
        dispatcher(event)
    }
}

/** SharedPreferences-backed per-server toggle store (`remote-debugging`), compatible with Apple's SHA-256 keys. */
class SharedPrefsRemoteDebuggingStore(context: Context) : RemoteDebuggingStore {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    override fun isEnabled(serverKey: String): Boolean =
        prefs.getBoolean(RemoteDebuggingStore.storageKey(serverKey), false)

    override fun setEnabled(enabled: Boolean, serverKey: String) {
        val key = RemoteDebuggingStore.storageKey(serverKey)
        val editor = prefs.edit()
        if (enabled) editor.putBoolean(key, true) else editor.remove(key)
        editor.commit()
    }

    override fun clearAll() {
        val editor = prefs.edit()
        for (key in prefs.all.keys) {
            if (key.startsWith(RemoteDebuggingStore.KEY_PREFIX)) {
                editor.remove(key)
            }
        }
        editor.commit()
    }

    companion object {
        const val PREFS_NAME = "remote-debugging"
    }
}

/** Reads paired session tokens and persists rotated tokens back into [CredentialStore]. */
class CredentialDebugSessionStore(context: Context) : DebugSessionStore {
    private val store = CredentialStore(context.applicationContext)

    override fun load(): DebugServerSession? = synchronized(credLock) {
        val raw = runCatching { store.read() }.getOrNull() ?: return null
        val saved = runCatching { Json.parseToJsonElement(raw).jsonObject }.getOrNull() ?: return null
        val server = (saved["server"] as? JsonPrimitive)?.contentOrNull ?: return null
        val spkiPin = HostRepository.pinOf(saved)
        val creds = saved["credentials"] as? JsonObject ?: return null
        val accessToken = (creds["accessToken"] as? JsonPrimitive)?.contentOrNull ?: return null
        val refreshToken = (creds["refreshToken"] as? JsonPrimitive)?.contentOrNull ?: return null
        val deviceId = (creds["deviceId"] as? JsonPrimitive)?.contentOrNull
        val serverId = ((creds["serverId"] ?: creds["pairingServerId"] ?: saved["serverId"]) as? JsonPrimitive)
            ?.contentOrNull
        DebugServerSession(
            serverUrl = server,
            serverId = serverId,
            deviceId = deviceId,
            spkiPin = spkiPin,
            accessToken = accessToken,
            refreshToken = refreshToken,
        )
    }

    override fun updateTokens(accessToken: String, refreshToken: String?) {
        synchronized(credLock) {
            val raw = runCatching { store.read() }.getOrNull() ?: return
            val saved = runCatching { Json.parseToJsonElement(raw).jsonObject }.getOrNull() ?: return
            val creds = saved["credentials"] as? JsonObject ?: return
            val updatedCreds = buildMap {
                putAll(creds)
                put("accessToken", JsonPrimitive(accessToken))
                if (refreshToken != null) {
                    put("refreshToken", JsonPrimitive(refreshToken))
                }
            }
            val updatedSaved = JsonObject(saved + ("credentials" to JsonObject(updatedCreds)))
            store.write(updatedSaved.toString())
        }
    }

    companion object {
        private val credLock = Any()
    }
}

/** Host-wide registry connecting the active [RunningApp] and [MainActivity] surface to [com.smush.core.DebugSessionClient]. */
object DebugTargets {
    val logRing = LogRing()

    @Volatile var isSafeMode: Boolean = false
    @Volatile var activeTarget: DebugTarget? = null
    @Volatile var activityRef: WeakReference<Activity>? = null
    @Volatile var surfaceRectInWindow: Rect? = null

    fun targetState(): DebugTargetState {
        val target = activeTarget
        return DebugTargetState(
            isSafeMode = isSafeMode,
            profile = "phone",
            appId = target?.appId,
            target = target,
        )
    }
}
