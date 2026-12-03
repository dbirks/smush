package com.smush.app

import com.smush.core.KeyValueStorage
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class HostBridgeTest {
    private class Storage : KeyValueStorage {
        val values = mutableMapOf<String, String>()
        override fun get(key: String) = values[key]
        override fun set(key: String, value: String) { values[key] = value }
        override fun delete(key: String) { values.remove(key) }
    }
    @Test fun routesDeniedAndIsolatesApps() {
        val responses = LinkedBlockingQueue<JsonObject>()
        fun bridge(storage: Storage, grants: Set<String>) = HostBridge(storage, { grants }) { responses.put(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }
        fun call(host: HostBridge, method: String, args: String): JsonObject {
            host.post("""{"type":"bridge.request","request":{"v":1,"requestId":"request","method":"$method","methodVersion":1,"args":$args}}""")
            return responses.poll(2, TimeUnit.SECONDS)!!
        }
        bridge(Storage(), setOf("storage.local")).use { a ->
            bridge(Storage(), setOf("storage.local")).use { b ->
                bridge(Storage(), emptySet()).use { denied ->
                    assertEquals("DENIED", call(denied, "storage.get", """{"key":"k"}""").getValue("error").jsonObject.getValue("code").jsonPrimitive.content)
                    assertTrue(call(a, "storage.set", """{"key":"k","value":"private"}""").getValue("ok").jsonPrimitive.boolean)
                    val foreign = call(b, "storage.get", """{"key":"k"}""").getValue("result").jsonObject
                    assertFalse(foreign.getValue("found").jsonPrimitive.boolean)
                    assertNull(foreign["value"])
                }
            }
        }
    }
}
