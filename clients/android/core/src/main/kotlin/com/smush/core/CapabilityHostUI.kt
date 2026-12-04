package com.smush.core

import java.nio.file.Path
import kotlinx.serialization.json.JsonObject

/** Result of a host-mediated voice recording session ([CapabilityHostUI.record]). */
data class RecordResult(
    val cancelled: Boolean,
    val durationMs: Int = 0,
    val bytes: Long = 0L,
)

/** In-app navigation stack mutation dispatched through [CapabilityHostUI.navigate]. */
sealed interface NavigationAction {
    data class Push(val screen: String, val params: JsonObject? = null) : NavigationAction
    data class Replace(val screen: String, val params: JsonObject? = null) : NavigationAction
    data object Pop : NavigationAction
}

/** One entry in an app's host-tracked navigation stack. */
data class NavigationRoute(
    val screen: String,
    val params: JsonObject? = null,
)

/** Summary of an installed app returned by [CapabilityHostUI.listInstalledApps]. */
data class InstalledAppSummary(
    val appId: String,
    val name: String,
    val generation: Long,
    val icon: String? = null,
)

/**
 * Host UI port for native consent prompts, OS notifications, in-app overlays, navigation, and
 * launcher app inventory (K-01, K-02).
 *
 * Kept UI-free in `:core` so [CapabilityBroker] remains pure JVM and can be tested with a fake
 * implementation; the Android app module supplies `AndroidHostUI`.
 */
interface CapabilityHostUI {
    /**
     * Whether a live navigation/app-switching host is attached. Defaults to `true` so test fakes
     * remain configured unless testing the unconfigured state.
     */
    val supportsNavigation: Boolean get() = true

    /**
     * Read the OS permission state for [kind] (`"notifications"` or `"microphone"`) without prompting.
     * Returns one of `"granted"`, `"denied"`, `"prompt"`, or `"unavailable"`.
     */
    fun permissionStatus(kind: String): String

    /**
     * Prompt the user or operating system for [kind] (`"notifications"` or `"microphone"`).
     * Returns one of `"granted"`, `"denied"`, `"prompt"`, or `"unavailable"`.
     */
    suspend fun requestPermission(kind: String): String

    /**
     * Post or schedule one app-attributed local notification after OS permission is confirmed.
     * [atMillis] is UTC epoch milliseconds when scheduled in the future, or null for immediate delivery.
     */
    suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long? = null)

    /** Show a brief non-blocking app-local toast describing an outcome. */
    suspend fun showToast(appId: String, message: String, kind: String? = null)

    /**
     * Show a short app-local alert with 1..3 [buttons] and return the chosen 0-based button index,
     * or null (or -1) when dismissed without selecting a button.
     */
    suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int?

    /** Apply an in-app navigation stack mutation and return the registry result object. */
    suspend fun navigate(appId: String, action: NavigationAction): JsonObject

    /** Hand off to another installed app ([targetAppId]), optionally targeting [screen] and [params]. */
    suspend fun openApp(appId: String, targetAppId: String, screen: String? = null, params: JsonObject? = null)

    /** List installed apps for the launcher inventory. */
    suspend fun listInstalledApps(): List<InstalledAppSummary>

    /**
     * Present the platform dictation UI for [appId] with optional [prompt] and [maxSeconds] cap.
     * Returns the recognized transcript, or null when the user cancels.
     */
    suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String?

    /**
     * Record microphone audio for [appId] into [destination] (.m4a), bounded by [maxSeconds] and
     * [maxBytes].
     */
    suspend fun record(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult
}
