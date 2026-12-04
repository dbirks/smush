package com.smush.core

/** Per-server persistence for the explicit remote-debugging toggle (AC-23, disabled by default). */
interface RemoteDebuggingStore {
    fun isEnabled(serverKey: String): Boolean
    fun setEnabled(enabled: Boolean, serverKey: String)
    fun clearAll()

    companion object {
        const val KEY_PREFIX = "smush.remoteDebugging."

        /** Byte-compatible preference key with Apple's `UserDefaultsRemoteDebuggingStore`. */
        fun storageKey(serverKey: String): String =
            KEY_PREFIX + DebugProtocol.sha256Hex(serverKey.toByteArray(Charsets.UTF_8))
    }
}

class InMemoryRemoteDebuggingStore : RemoteDebuggingStore {
    private val lock = Any()
    private val flags = mutableMapOf<String, Boolean>()

    override fun isEnabled(serverKey: String): Boolean = synchronized(lock) {
        flags[serverKey] ?: false
    }

    override fun setEnabled(enabled: Boolean, serverKey: String) {
        synchronized(lock) {
            flags[serverKey] = enabled
        }
    }

    override fun clearAll() {
        synchronized(lock) {
            flags.clear()
        }
    }
}
