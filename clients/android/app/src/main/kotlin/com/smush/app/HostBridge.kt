package com.smush.app

import android.app.Activity
import android.content.Context
import android.content.pm.ApplicationInfo
import android.os.Build
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.util.Log
import android.view.HapticFeedbackConstants
import com.smush.core.ApiServerCapabilityClient
import com.smush.core.BridgeDispatcher
import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.CapabilityHostUI
import com.smush.core.DeviceConfig
import com.smush.core.InMemoryNotificationRateLimiter
import com.smush.core.KeyValueStorage
import com.smush.core.NotificationRateLimitPrefs
import com.smush.core.NotificationRateLimiter
import com.smush.core.OutboxBridge
import com.smush.core.PersistentNotificationRateLimiter
import com.smush.core.ServerCapabilityClient
import java.nio.file.Path
import java.util.Locale
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

/**
 * Platform side effects a guest may ask the host for. Kept behind one injectable holder so JVM
 * tests never touch Android services; production uses [BridgeSinks.forStorage].
 */
internal class BridgeSinks(
    val context: Context? = null,
    val haptic: (String) -> Boolean = AndroidHaptics(context),
    val log: (String, String, JsonElement?) -> Unit = AndroidLogSink(context = context),
    val deviceInfo: () -> JsonElement = AndroidDeviceInfo(context),
    val hostUI: CapabilityHostUI? = context?.let { AndroidHostUI(it) },
) {
    companion object {
        /** App-scoped storage created by the host carries the host [Context] (NATIVE-006). */
        fun forStorage(storage: KeyValueStorage): BridgeSinks =
            BridgeSinks((storage as? HostContextSource)?.context)
    }
}

/** Wiring point between the bridge and the platform; see [HostContextSource]. */
interface HostContextSource {
    val context: Context
}

/**
 * Bounded asynchronous bridge for one trusted app instance (NATIVE-006). Grants are read per
 * request so revocations apply to the next call, and every response goes back through [deliver].
 *
 * `config` backs `config.get` (CFG-01). Callers that know their app id pass one; the default reads
 * the cache of whichever install this bridge's outbox bridge was issued for, so an app never sees
 * another app's configuration.
 *
 * `appId` additionally scopes this bridge's guest `log.*` calls into the debug log ring (AC-23).
 * Passing null is not a way to log across apps: the id is then taken from the same outbox bridge
 * `config.get` uses, and calls from a bridge that names no install reach logcat only.
 */
internal class HostBridge(
    storage: KeyValueStorage,
    grants: () -> Set<String>,
    outbox: OutboxBridge? = null,
    sinks: BridgeSinks = BridgeSinks.forStorage(storage),
    config: () -> JsonElement = { InstallScopedConfig.forBridge(outbox, storage) },
    appId: String? = HostRepository.installScope(outbox),
    serverClient: ServerCapabilityClient? = sinks.context?.let(::pairedServerCapabilityClient),
    hostUI: CapabilityHostUI? = sinks.hostUI,
    voiceRoot: Path? = (sinks.context ?: (storage as? HostContextSource)?.context)?.noBackupFilesDir?.toPath(),
    notificationLimiter: NotificationRateLimiter = defaultNotificationLimiter(sinks.context ?: (storage as? HostContextSource)?.context),
    nowProvider: () -> Long = System::currentTimeMillis,
    deliver: (String) -> Unit,
) : AutoCloseable {
    private val toastTimes = mutableListOf<Long>()
    /**
     * The sink the broker is given: the platform sink first, then the same line in this install's
     * debug ring when the install is known (AC-23). Guest text is sanitized before either write
     * (log-privacy audit F-1/F-5) and the ring clamps the text itself.
     */
    private val logWithRing: (String, String, JsonElement?) -> Unit = { level, message, data ->
        sinks.log(level, message, data)
        recordGuestLog(appId, level, AndroidLogSink.sanitize(AndroidLogSink.lineOf(message, data)))
    }
    private val dispatcher = BridgeDispatcher({
        CapabilityBroker(
            storage,
            grants(),
            sinks.deviceInfo,
            sinks.haptic,
            logWithRing,
            outbox,
            config,
            (storage as? AppStorage)?.files,
            (storage as? AppStorage)?.collections,
            serverClient = serverClient,
            appId = appId ?: "",
            hostUI = hostUI,
            nowProvider = nowProvider,
            toastTimes = toastTimes,
            voiceRoot = voiceRoot,
            notificationLimiter = notificationLimiter,
        )
    }, deliver)

    fun post(message: String) = dispatcher.post(message)
    override fun close() = dispatcher.close()
}

private class SharedPrefsNotificationRateLimitPrefs(context: Context) : NotificationRateLimitPrefs {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    override fun getString(key: String): String? = prefs.getString(key, null)
    override fun putString(key: String, value: String): Boolean = prefs.edit().putString(key, value).commit()
    override fun remove(key: String): Boolean = prefs.edit().remove(key).commit()

    companion object {
        const val PREFS_NAME = "smush-notification-rate-limits"
    }
}

private fun defaultNotificationLimiter(context: Context?): NotificationRateLimiter =
    if (context != null) PersistentNotificationRateLimiter(SharedPrefsNotificationRateLimitPrefs(context))
    else InMemoryNotificationRateLimiter()

internal fun pairedServerCapabilityClient(context: Context): ServerCapabilityClient? {
    val store = CredentialDebugSessionStore(context)
    if (store.load()?.isPaired != true) return null
    return ApiServerCapabilityClient(
        sessionStore = store,
        deviceKeyProvider = { runCatching { DeviceKey.getOrCreate("smush.device").pair }.getOrNull() },
    )
}

/**
 * Default `config.get` source for a host bridge: the cached config of the install this bridge
 * belongs to, read from `<filesDir>/releases/<app>/config.json` (CFG-01). Both halves of the
 * location come from objects the bridge already has — the app id from the outbox bridge its
 * repository issued, the files directory from the app-scoped storage's host context — and anything
 * unresolved reads as an empty config rather than another app's.
 */
internal object InstallScopedConfig {
    fun forBridge(outbox: OutboxBridge?, storage: KeyValueStorage): JsonElement {
        val appId = HostRepository.installScope(outbox) ?: return DeviceConfig.EMPTY_RESULT
        val context = (storage as? HostContextSource)?.context ?: return DeviceConfig.EMPTY_RESULT
        val filesDir = runCatching { context.filesDir.toPath() }.getOrNull() ?: return DeviceConfig.EMPTY_RESULT
        return AppConfigCache.read(filesDir, appId)
    }
}

/** `haptics.play` via `View.performHapticFeedback`, falling back to the [Vibrator] service. */
internal class AndroidHaptics(private val context: Context?) : (String) -> Boolean {
    private val recent = ArrayList<Long>(MAX_PER_SECOND)

    override fun invoke(pattern: String): Boolean {
        val feedback = FEEDBACK[pattern] ?: return false
        if (!acquireSlot()) throw CapabilityException("QUOTA", "haptics are limited to $MAX_PER_SECOND per second")
        val host = context ?: return false
        if (host is Activity) {
            host.runOnUiThread {
                val view = runCatching { host.window.decorView }.getOrNull()
                val performed = runCatching { view?.performHapticFeedback(feedback) == true }.getOrDefault(false)
                if (!performed) vibrate(host, pattern)
            }
            return true
        }
        return vibrate(host, pattern)
    }

    @Suppress("DEPRECATION")
    private fun vibrate(host: Context, pattern: String): Boolean = try {
        val vibrator = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            (host.getSystemService(Context.VIBRATOR_MANAGER_SERVICE) as? VibratorManager)?.defaultVibrator
        } else {
            host.getSystemService(Context.VIBRATOR_SERVICE) as? Vibrator
        }
        if (vibrator == null || !vibrator.hasVibrator()) false else {
            vibrator.vibrate(VibrationEffect.createOneShot(DURATIONS[pattern] ?: 20L, VibrationEffect.DEFAULT_AMPLITUDE))
            true
        }
    } catch (_: Exception) {
        false
    }

    /** Sliding-window bound for the `maxPerSecond` limit in protocol/capabilities/haptics.json. */
    private fun acquireSlot(): Boolean = synchronized(recent) {
        val now = System.nanoTime()
        recent.removeAll { it < now - 1_000_000_000L }
        if (recent.size >= MAX_PER_SECOND) false else recent.add(now).let { true }
    }

    companion object {
        const val MAX_PER_SECOND = 5

        private val FEEDBACK = mapOf(
            "success" to HapticFeedbackConstants.KEYBOARD_TAP,
            "failure" to HapticFeedbackConstants.LONG_PRESS,
            "warning" to HapticFeedbackConstants.LONG_PRESS,
            "click" to HapticFeedbackConstants.CONTEXT_CLICK,
            "start" to HapticFeedbackConstants.VIRTUAL_KEY,
            "stop" to HapticFeedbackConstants.VIRTUAL_KEY,
        )

        private val DURATIONS = mapOf(
            "success" to 40L, "failure" to 90L, "warning" to 70L,
            "click" to 20L, "start" to 30L, "stop" to 20L,
        )
    }
}

/**
 * `log.*` into `android.util.Log` under one fixed tag, bounded by protocol/capabilities/log.json.
 *
 * Guest text is arbitrary app payload, so it is [sanitize]d before it is written, and it is mirrored
 * to Logcat only on debuggable builds (per [debuggableOf]: the module has no `BuildConfig`, so the
 * flag comes from `ApplicationInfo.FLAG_DEBUGGABLE`):
 * release builds keep guest `log.*` in the in-memory ring via [recordGuestLog] alone, matching the
 * Apple hosts (log-privacy audit F-1).
 */
internal class AndroidLogSink(
    private val maxMessageBytes: Int = MAX_MESSAGE_BYTES,
    private val maxDataBytes: Int = MAX_DATA_BYTES,
    private val context: Context? = null,
    private val debugMirror: () -> Boolean = { debuggableOf(context) },
) : (String, String, JsonElement?) -> Unit {
    override fun invoke(level: String, message: String, data: JsonElement?) {
        if (!debugMirror()) return
        val text = sanitize(lineOf(message, data, maxMessageBytes, maxDataBytes))
        when (level) {
            "debug" -> Log.d(TAG, text)
            "warn" -> Log.w(TAG, text)
            "error" -> Log.e(TAG, text)
            else -> Log.i(TAG, text)
        }
    }

    companion object {
        const val TAG = "SmushGuest"
        const val MAX_MESSAGE_BYTES = 4096
        const val MAX_DATA_BYTES = 8192
        const val REDACTED = "[redacted]"

        /**
         * Whether the hosting app is debuggable, the runtime equivalent of `BuildConfig.DEBUG`. The
         * app module does not enable `buildFeatures.buildConfig`, so the flag is read from the
         * [ApplicationInfo]; a missing context mirrors nothing.
         */
        fun debuggableOf(context: Context?): Boolean = context != null &&
            context.applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE != 0

        // Client mirror of the server rules (internal/obs/log.go secretValue): platform token
        // prefixes (smush_adm_, smush_dat_, smush_drt_; any smush_<word>_<43-char body) plus
        // Authorization schemes, and a JWT-shaped header.payload.signature run.
        private val SECRET_TOKEN = Regex("(?i)(?<![A-Za-z0-9_-])(smush_[a-z]++_)[A-Za-z0-9_-]{16,}+")
        // Separator class = the scalars ICU counts as `\s` (ASCII whitespace plus U+0085, U+00A0,
        // U+1680, U+2000-U+200A, U+2028, U+2029, U+202F, U+205F, U+3000), so a credential behind a
        // Unicode space redacts here, on the Go server and on Apple alike (RR31-001: U+0085/U+2028/
        // U+2029 were the three this class used to drop, which left `Bearer\u2028<token>` readable in
        // the debug ring while the Apple host redacted it). Byte-identical with the server's
        // internal/obs and internal/audit sepClass.
        private val SECRET_SCHEME = Regex("(?i)(?<![A-Za-z0-9_-])(Bearer|DPoP)[ \\t\\n\\x0B\\f\\r\\x{0085}\\x{00A0}\\x{1680}\\x{2000}-\\x{200A}\\x{2028}\\x{2029}\\x{202F}\\x{205F}\\x{3000}]++[^ \\t\\n\\x0B\\f\\r\\x{0085}\\x{00A0}\\x{1680}\\x{2000}-\\x{200A}\\x{2028}\\x{2029}\\x{202F}\\x{205F}\\x{3000}]++")
        // Second branch: a dotless eyJ run of 16+ chars (real JWT headers are longer) is redacted
        // too, so a header cut by the bounding window below fails closed. Possessive runs plus the
        // lookbehind keep every branch linear (RR29-001).
        private val JWT = Regex("(?<![A-Za-z0-9_-])(?:eyJ[A-Za-z0-9_-]{4,}+\\.[A-Za-z0-9._+/=-]{4,}+|eyJ[A-Za-z0-9_-]{13,}+)")

        /**
         * Redacts platform tokens, Bearer/DPoP credentials and JWT-shaped strings in guest text,
         * keeping the token prefix so a reader can tell which kind was hidden (as the server's
         * internal/obs does).
         */
        fun sanitize(text: String): String {
            // Only the first ring limit bytes can survive the final cut. The extra 1024 bytes
            // let patterns recognize ordinary credentials crossing that cut before truncation.
            // A JWT header cut by this window is still redacted by the dotless JWT branch.
            val bounded = truncateUtf8(text, MAX_MESSAGE_BYTES + 1024)
            return JWT.replace(SECRET_SCHEME.replace(SECRET_TOKEN.replace(bounded, "$1$REDACTED"), REDACTED), REDACTED)
        }

        /** The one line a `log.*` call produces: bounded message plus optional bounded data. */
        fun lineOf(
            message: String,
            data: JsonElement?,
            maxMessageBytes: Int = MAX_MESSAGE_BYTES,
            maxDataBytes: Int = MAX_DATA_BYTES,
        ): String {
            val line = StringBuilder(truncateUtf8(sanitize(message), maxMessageBytes))
            if (data != null) line.append(' ').append(truncateUtf8(sanitize(data.toString()), maxDataBytes))
            return line.toString()
        }

        /** Byte-bounded truncation that never splits a UTF-16 surrogate pair. */
        fun truncateUtf8(value: String, maxBytes: Int): String {
            if (value.isEmpty() || maxBytes <= 0) return ""
            var bytes = 0
            var index = 0
            while (index < value.length) {
                val width = utf8Width(value[index])
                if (bytes + width > maxBytes) break
                bytes += width
                index++
                if (value[index - 1].isHighSurrogate() && index < value.length && value[index].isLowSurrogate()) index++
            }
            return value.substring(0, index)
        }

        private fun utf8Width(char: Char): Int = when {
            char.code < 0x80 -> 1
            char.code < 0x800 -> 2
            char.isHighSurrogate() || char.isLowSurrogate() -> 4
            else -> 3
        }
    }
}

/** `device.info` for the Android host: platform, screen class, versions and locale (K-01). */
internal class AndroidDeviceInfo(private val context: Context? = null) : () -> JsonElement {
    override fun invoke(): JsonElement = buildInfo(context, Locale.getDefault().toLanguageTag())

    companion object {
        const val PLATFORM = "android"
        const val RUNTIME_VERSION = "1.0.0"
        const val SDK_VERSION = "1.0.0"
        const val REGULAR_MIN_WIDTH_DP = 600
        const val FALLBACK_LOCALE = "en-US"

        private val LOCALE_TAG = Regex("^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*$")

        /** `smallestScreenWidthDp` is 0 before a configuration is attached; unknown stays compact. */
        fun screenClassOf(smallestWidthDp: Int): String =
            if (smallestWidthDp >= REGULAR_MIN_WIDTH_DP) "regular" else "compact"

        fun localeOf(tag: String): String =
            if (tag.length <= 35 && LOCALE_TAG.matches(tag)) tag else FALLBACK_LOCALE

        fun buildInfo(context: Context?, localeTag: String): JsonElement {
            val smallestWidth = context?.resources?.configuration?.smallestScreenWidthDp ?: 0
            return buildJsonObject {
                put("platform", PLATFORM)
                put("screenClass", screenClassOf(smallestWidth))
                put("runtimeVersion", RUNTIME_VERSION)
                put("sdkVersion", SDK_VERSION)
                put("locale", localeOf(localeTag))
            }
        }
    }
}
