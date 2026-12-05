package com.smush.app

import android.app.Activity
import android.content.Context
import android.graphics.Rect
import androidx.core.content.edit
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
 * Bounded per-app log ring supplying the `logs` debug command (AC-23): at most
 * [DebugProtocol.LOG_LIMIT] entries and [LogRing.MAX_ENTRY_BYTES] bytes per entry per app id.
 *
 * Everything the ring keeps comes from one install: [HostBridge]'s `log.*` sink records guest
 * capability calls, [recordGuestLog] records guest console output, and `MainActivity` records
 * host-side failures. [append] clamps the text, so no writer has to.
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
        // Guest text is unbounded before it gets here, so one entry never costs more than the cap.
        val text = AndroidLogSink.truncateUtf8(message, MAX_ENTRY_BYTES)
        synchronized(lock) {
            val deque = byApp.getOrPut(appId) { ArrayDeque() }
            deque.addLast(
                DebugLogEntry(
                    timestampIso = timestampIso,
                    level = level,
                    message = text,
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

    companion object {
        /** Longest text one entry keeps, in UTF-8 bytes; longer guest output is cut, never dropped. */
        const val MAX_ENTRY_BYTES = 2048
    }
}

/**
 * Records one guest log line for [appId] in [DebugTargets.logRing] so the `logs` debug command can
 * read it back (AC-23, `RR11-003`).
 *
 * Both guest paths land here: the bridge's `log.*` sink, whose level is the method's suffix, and the
 * QuickJS `type == "log"` message `console.log` produces, whose level is guest-chosen. A guest
 * controls both fields, so an unknown level records as `info`, an empty line records nothing, and
 * the text is clamped by [LogRing.append].
 *
 * Recording is unconditional: the ring is bounded and is the only place a debug session reads from,
 * so a host with no session active simply holds the last window of its own logs.
 */
internal fun recordGuestLog(appId: String?, level: String?, text: String?) {
    val install = appId ?: return
    val line = text ?: return
    if (line.isEmpty()) return
    val normalised = when (level) {
        "debug", "warn", "error" -> level
        else -> "info"
    }
    // Guest console text can carry credentials; sanitize like the bridge log.* path (R30-004).
    DebugTargets.logRing.append(install, normalised, AndroidLogSink.sanitize(line))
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
        // commit = true: the toggle has to reach disk before a possible process death.
        prefs.edit(commit = true) {
            if (enabled) putBoolean(key, true) else remove(key)
        }
    }

    override fun clearAll() {
        val stale = prefs.all.keys.filter { it.startsWith(RemoteDebuggingStore.KEY_PREFIX) }
        prefs.edit(commit = true) {
            stale.forEach { remove(it) }
        }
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
