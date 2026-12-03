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

    /** `config.get` is grant-free and offline (CFG-01): the dispatcher answers it from the install's cache. */
    @Test fun configGetIsGrantFreeAndScopedToItsInstall() {
        fun broker(values: String) = CapabilityBroker(
            object : KeyValueStorage {
                override fun get(key: String) = null
                override fun set(key: String, value: String) = Unit
                override fun delete(key: String) = Unit
            },
            emptySet(),
            { JsonNull },
            config = { Json.parseToJsonElement("""{"version":2,"values":$values,"aliases":{}}""") },
        )
        val responses = LinkedBlockingQueue<JsonObject>()
        fun dispatcher(b: CapabilityBroker) = BridgeDispatcher({ b }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }
        val a = dispatcher(broker("""{"units":"metric"}"""))
        val b = dispatcher(broker("""{"units":"imperial"}"""))
        try {
            val request = """{"type":"bridge.request","request":{"v":1,"requestId":"cfg-1","method":"config.get","methodVersion":1,"args":{}}}"""
            a.post(request); b.post(request)
            val results = listOf(responses.poll(2, TimeUnit.SECONDS), responses.poll(2, TimeUnit.SECONDS)).filterNotNull()
            assertEquals(2, results.size)
            assertTrue(results.all { it.getValue("ok").jsonPrimitive.boolean })
            assertTrue(results.any { it["result"]?.jsonObject?.getValue("values")?.jsonObject?.getValue("units")?.jsonPrimitive?.content == "metric" })
            assertTrue(results.any { it["result"]?.jsonObject?.getValue("values")?.jsonObject?.getValue("units")?.jsonPrimitive?.content == "imperial" })
            assertEquals(setOf("values", "aliases"), results.first().getValue("result").jsonObject.keys)
        } finally { a.close(); b.close() }
    }
}
