package com.smush.core

import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class BridgeDispatcherTest {
    @Test fun requestsUseTheirOwnBrokerAndDefaultDeny() {
        fun broker(grants: Set<String>, value: String) = CapabilityBroker(object : KeyValueStorage {
            override fun get(key: String) = "\"$value\""
            override fun set(key: String, value: String) = Unit
            override fun delete(key: String) = Unit
        }, grants, { JsonNull })
        val responses = LinkedBlockingQueue<JsonObject>()
        fun dispatcher(b: CapabilityBroker) = BridgeDispatcher({ b }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }
        val a = dispatcher(broker(setOf("storage.local"), "app-a"))
        val b = dispatcher(broker(emptySet(), "app-b"))
        try {
            val request = """{"type":"bridge.request","request":{"v":1,"requestId":"1","method":"storage.get","methodVersion":1,"args":{"key":"x"}}}"""
            a.post(request); b.post(request)
            val results = listOf(responses.poll(2, TimeUnit.SECONDS), responses.poll(2, TimeUnit.SECONDS)).filterNotNull()
            assertEquals(2, results.size)
            assertTrue(results.any { it["result"]?.jsonObject?.get("value")?.jsonPrimitive?.content == "app-a" })
            assertTrue(results.any { it["error"]?.jsonObject?.get("code")?.jsonPrimitive?.content == "DENIED" })
        } finally { a.close(); b.close() }
    }
}
