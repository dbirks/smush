package com.smush.core

import java.time.Instant
import kotlinx.serialization.json.*

class OutboxBridge(private val outbox: Outbox, private val appId: String, private val pairing: () -> OutboxPairing, private val generation: () -> Long) {
    private fun state(item: OutboxItem) = when (item.status) { "pending" -> "queued_local"; "sent" -> "delivered"; "conflict" -> "blocked"; else -> item.status }
    private fun result(item: OutboxItem) = buildJsonObject { put("id", item.id); put("status", state(item)) }
    fun call(method: String, args: JsonObject): JsonElement {
        fun id() = args["id"]?.jsonPrimitive?.contentOrNull ?: throw CapabilityException("INVALID_ARGUMENT")
        return when (method) {
            "outbox.enqueue" -> result(outbox.enqueue(appId, pairing(), generation(), args["operation"]?.jsonPrimitive?.contentOrNull ?: throw CapabilityException("INVALID_ARGUMENT"), (args["payload"] ?: throw CapabilityException("INVALID_ARGUMENT")).toString(), args["idempotencyKey"]?.jsonPrimitive?.contentOrNull ?: throw CapabilityException("INVALID_ARGUMENT"), args["target"]?.jsonPrimitive?.contentOrNull))
            "outbox.cancel" -> result(outbox.cancel(appId, id()))
            "outbox.retry" -> result(outbox.retry(appId, id()))
            "outbox.status" -> {
                val all = outbox.items(appId); val selected = args["id"]?.let { value -> all.filter { it.id == value.jsonPrimitive.content }.also { if (it.isEmpty()) throw CapabilityException("NOT_FOUND") } } ?: all
                buildJsonObject {
                    put("pending", all.count { it.status == "pending" || it.status == "sending" })
                    put("items", buildJsonArray { selected.take(512).forEach { item -> add(buildJsonObject {
                        put("id", item.id); put("operation", item.operation); put("status", state(item)); put("attempts", item.attempts)
                        put("capturedAt", Instant.ofEpochMilli(item.createdAt).toString()); item.target?.let { put("target", it) }
                        if (item.nextAttemptAt > 0) put("nextAttemptAt", Instant.ofEpochMilli(item.nextAttemptAt).toString())
                        item.lastError?.let { put("error", it) }
                    }) } })
                }
            }
            else -> throw CapabilityException("UNAVAILABLE")
        }
    }
}
