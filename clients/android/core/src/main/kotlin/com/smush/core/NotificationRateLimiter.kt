package com.smush.core

import java.security.MessageDigest
import java.util.concurrent.atomic.AtomicLong

/**
 * Rolling-window rate limiter for `notifications.request` (RR12-006).
 *
 * Implementations must serialize pruning, quota checking, and recording atomically so concurrent
 * calls or multiple bridge instances cannot exceed [maxCount] within [windowMs].
 */
interface NotificationRateLimiter {
    /**
     * Prune entries older than [windowMs] relative to [nowMs]; if fewer than [maxCount] remain,
     * record [nowMs] and return a non-null token. Returns null when the quota is exhausted.
     */
    fun tryAcquire(appId: String, nowMs: Long, windowMs: Long, maxCount: Int): Long?

    /** Roll back a previously acquired [token] if notification delivery/scheduling failed. */
    fun release(appId: String, token: Long)
}

/** In-memory [NotificationRateLimiter] backed by a caller-supplied list of epoch timestamps. */
class InMemoryNotificationRateLimiter(
    private val times: MutableList<Long> = mutableListOf(),
) : NotificationRateLimiter {
    override fun tryAcquire(appId: String, nowMs: Long, windowMs: Long, maxCount: Int): Long? =
        synchronized(times) {
            times.removeAll { nowMs - it >= windowMs }
            if (times.size >= maxCount) return null
            times.add(nowMs)
            nowMs
        }

    override fun release(appId: String, token: Long) {
        synchronized(times) {
            val index = times.indexOfLast { it == token }
            if (index >= 0) times.removeAt(index)
        }
    }
}

/** Persistence adapter for [PersistentNotificationRateLimiter], abstracting `SharedPreferences`. */
interface NotificationRateLimitPrefs {
    fun getString(key: String): String?
    fun putString(key: String, value: String): Boolean
    fun remove(key: String): Boolean
}

/**
 * Persistent per-app rolling-window rate limiter (RR12-006).
 *
 * Stores pruned `(timestampMs, token)` pairs synchronously per hashed `appId` under a process-wide
 * lock so the 10/app/hour cap holds atomically across concurrent calls, bridge restarts, and
 * host process restarts.
 */
class PersistentNotificationRateLimiter(
    private val prefs: NotificationRateLimitPrefs,
    private val lock: Any = sharedLock,
) : NotificationRateLimiter {
    private data class Entry(val timestampMs: Long, val token: Long)

    override fun tryAcquire(appId: String, nowMs: Long, windowMs: Long, maxCount: Int): Long? =
        synchronized(lock) {
            val key = keyFor(appId)
            val existing = decode(prefs.getString(key))
            val pruned = existing.filter { nowMs - it.timestampMs < windowMs }
            if (pruned.size >= maxCount) {
                if (pruned.size != existing.size) {
                    save(key, pruned)
                }
                return@synchronized null
            }
            val token = nextToken.incrementAndGet()
            val updated = pruned + Entry(nowMs, token)
            if (!save(key, updated)) {
                throw CapabilityException("INTERNAL", "Unable to persist notification rate limit")
            }
            token
        }

    override fun release(appId: String, token: Long) {
        synchronized(lock) {
            val key = keyFor(appId)
            val existing = decode(prefs.getString(key))
            val updated = existing.filterNot { it.token == token }
            if (updated.size != existing.size) {
                save(key, updated)
            }
        }
    }

    private fun save(key: String, entries: List<Entry>): Boolean =
        if (entries.isEmpty()) prefs.remove(key) else prefs.putString(key, encode(entries))

    companion object {
        private val sharedLock = Any()
        private val nextToken = AtomicLong(0L)

        internal fun keyFor(appId: String): String {
            val digest = MessageDigest.getInstance("SHA-256")
                .digest(appId.toByteArray(Charsets.UTF_8))
                .joinToString("") { "%02x".format(it) }
            return "notif_rate_$digest"
        }

        private fun encode(entries: List<Entry>): String =
            entries.joinToString(",") { "${it.timestampMs}:${it.token}" }

        private fun decode(raw: String?): List<Entry> {
            if (raw.isNullOrBlank()) return emptyList()
            return raw.split(',').mapNotNull { part ->
                val colon = part.indexOf(':')
                if (colon <= 0) return@mapNotNull null
                val ts = part.substring(0, colon).toLongOrNull() ?: return@mapNotNull null
                val token = part.substring(colon + 1).toLongOrNull() ?: return@mapNotNull null
                Entry(ts, token)
            }
        }
    }
}
