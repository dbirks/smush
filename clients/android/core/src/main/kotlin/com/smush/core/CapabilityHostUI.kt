package com.smush.core

/**
 * Host UI port for native consent prompts and OS notifications (K-01, K-02).
 *
 * Kept UI-free in `:core` so [CapabilityBroker] remains pure JVM and can be tested with a fake
 * implementation; the Android app module supplies `AndroidHostUI`.
 */
interface CapabilityHostUI {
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
}
