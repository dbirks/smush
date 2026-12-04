package com.smush.core

import java.net.URI
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

/**
 * Process-wide serialization of rotating refresh-token exchanges per paired server/device (RR12-001).
 *
 * All refresh callers ([ApiServerCapabilityClient], [DebugSessionClient], and `HostRepository.sync`)
 * share this coordinator so concurrent 401s on the same expired access token never submit the same
 * rotating refresh token twice.
 */
object RefreshCoordinator {
    private val locks = ConcurrentHashMap<String, Any>()

    /** Canonical lock key for a paired device/server tuple across all client implementations. */
    fun keyFor(serverUrl: String, deviceId: String? = null): String {
        val origin = runCatching {
            val uri = URI(serverUrl.trim())
            val scheme = uri.scheme?.lowercase(Locale.ROOT)
            val host = uri.host?.lowercase(Locale.ROOT)
            if (!scheme.isNullOrEmpty() && !host.isNullOrEmpty()) {
                val port = if (uri.port >= 0) uri.port else 443
                "$scheme://$host:$port"
            } else {
                serverUrl.trim()
            }
        }.getOrElse { serverUrl.trim() }
        val dev = deviceId?.trim()?.takeIf { it.isNotEmpty() }
        return if (dev != null) "$dev@$origin" else origin
    }

    /** Process-wide monitor for [key]; callers updating non-token credential fields may share it. */
    fun lockFor(key: String): Any = locks.computeIfAbsent(key) { Any() }

    /**
     * Refresh the access token in [sessionStore] unless another caller already rotated past
     * [failedAccessToken] before this caller entered the lock.
     *
     * Persists the rotated token pair before releasing the lock. Returns the fresh access token, or
     * null when no refresh token is available or the refresh response omitted `accessToken`.
     */
    fun refresh(
        sessionStore: DebugSessionStore,
        failedAccessToken: String,
        fallbackServerUrl: String,
        fallbackDeviceId: String?,
        fallbackRefreshToken: String,
        refreshCall: (refreshToken: String) -> JsonObject,
    ): String? {
        val initialLatest = sessionStore.load()
        val key = keyFor(
            serverUrl = initialLatest?.serverUrl ?: fallbackServerUrl,
            deviceId = initialLatest?.deviceId ?: fallbackDeviceId,
        )
        return synchronized(lockFor(key)) {
            val latest = sessionStore.load()
            if (latest != null && latest.isPaired && latest.accessToken != failedAccessToken) {
                return@synchronized latest.accessToken
            }
            val refreshToken = latest?.refreshToken?.takeIf { it.isNotBlank() } ?: fallbackRefreshToken
            if (refreshToken.isBlank()) return@synchronized null
            val rotated = refreshCall(refreshToken)
            val newAccess = (rotated["accessToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: return@synchronized null
            val newRefresh = (rotated["refreshToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            sessionStore.updateTokens(newAccess, newRefresh)
            newAccess
        }
    }
}
