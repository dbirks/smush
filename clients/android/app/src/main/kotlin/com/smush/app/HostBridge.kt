package com.smush.app

import com.smush.core.BridgeDispatcher
import com.smush.core.CapabilityBroker
import com.smush.core.KeyValueStorage
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

internal class HostBridge(storage: KeyValueStorage, grants: () -> Set<String>, deliver: (String) -> Unit) : AutoCloseable {
    private val dispatcher = BridgeDispatcher({
        CapabilityBroker(storage, grants(), { buildJsonObject { put("platform", "android") } }, {}, {})
    }, deliver)
    fun post(message: String) = dispatcher.post(message)
    override fun close() = dispatcher.close()
}
