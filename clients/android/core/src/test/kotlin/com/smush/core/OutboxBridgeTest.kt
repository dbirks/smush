package com.smush.core

import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class OutboxBridgeTest {
    private class MemoryStore : OutboxStore, OutboxTransaction {
        private val rows = linkedMapOf<String, OutboxItem>()
        override fun <T> transaction(block: OutboxTransaction.() -> T): T = synchronized(this) { block(this) }
        override fun all() = rows.values.toList()
        override fun put(item: OutboxItem) { rows[item.id] = item }
        override fun delete(id: String) { rows.remove(id) }
    }

    private fun newBridge(): Pair<Outbox, OutboxBridge> {
        val outbox = Outbox(MemoryStore(), { 1_000L }, { 1.0 })
        val bridge = OutboxBridge(outbox, "app-1", { OutboxPairing("srv-1", "dev-1") }, { 1L })
        return outbox to bridge
    }

    private fun expectError(expected: String, block: () -> Unit) {
        try {
            block()
            fail("Expected CapabilityException($expected)")
        } catch (e: CapabilityException) {
            assertEquals(expected, e.code)
        }
    }

    @Test fun nullIdTreatedAsAbsentAndNonUuidRejected() {
        val (_, bridge) = newBridge()
        val enqueued = bridge.call("outbox.enqueue", buildJsonObject {
            put("operation", "jobs.submit")
            put("payload", buildJsonObject { put("type", "sync"); put("input", buildJsonObject {}) })
            put("idempotencyKey", "fake-key-0001")
        }).jsonObject
        val id = enqueued.getValue("id").jsonPrimitive.content

        val allWithNull = bridge.call("outbox.status", buildJsonObject { put("id", JsonNull) }).jsonObject
        assertEquals(1, allWithNull.getValue("items").jsonArray.size)
        assertEquals(id, allWithNull.getValue("items").jsonArray[0].jsonObject.getValue("id").jsonPrimitive.content)

        expectError("INVALID_ARGUMENT") { bridge.call("outbox.status", buildJsonObject { put("id", "not-a-uuid") }) }
        expectError("INVALID_ARGUMENT") { bridge.call("outbox.status", buildJsonObject { put("id", 123) }) }
        expectError("INVALID_ARGUMENT") { bridge.call("outbox.cancel", buildJsonObject { put("id", "bad-id") }) }
        expectError("INVALID_ARGUMENT") { bridge.call("outbox.cancel", buildJsonObject { put("id", JsonNull) }) }
        expectError("INVALID_ARGUMENT") { bridge.call("outbox.retry", buildJsonObject { put("id", "bad-id") }) }

        val cancelled = bridge.call("outbox.cancel", buildJsonObject { put("id", id) }).jsonObject
        assertEquals("cancelled", cancelled.getValue("status").jsonPrimitive.content)
        val retried = bridge.call("outbox.retry", buildJsonObject { put("id", id) }).jsonObject
        assertEquals("queued_local", retried.getValue("status").jsonPrimitive.content)
    }

    @Test fun canonicalizesPayloadJsonBeforeIdempotencyComparison() {
        val (outbox, bridge) = newBridge()
        val first = bridge.call("outbox.enqueue", Json.parseToJsonElement("""{
            "operation": "backend.request",
            "payload": {"path": "/v1/notes", "method": "POST", "body": {"z": 2, "a": {"d": 4, "c": 3}}},
            "idempotencyKey": "fake-key-canon-1"
        }""").jsonObject).jsonObject

        val second = bridge.call("outbox.enqueue", Json.parseToJsonElement("""{
            "operation": "backend.request",
            "payload": {"body": {"a": {"c": 3, "d": 4}, "z": 2}, "method": "POST", "path": "/v1/notes"},
            "idempotencyKey": "fake-key-canon-1"
        }""").jsonObject).jsonObject

        assertEquals(first.getValue("id"), second.getValue("id"))
        assertEquals("""{"body":{"a":{"c":3,"d":4},"z":2},"method":"POST","path":"/v1/notes"}""", outbox.items("app-1").single().payload)

        expectError("CONFLICT") {
            bridge.call("outbox.enqueue", Json.parseToJsonElement("""{
                "operation": "backend.request",
                "payload": {"path": "/v1/notes", "method": "POST", "body": {"z": 9, "a": {"c": 3, "d": 4}}},
                "idempotencyKey": "fake-key-canon-1"
            }""").jsonObject)
        }
    }
}
