package com.smush.core

import java.time.Instant
import kotlinx.serialization.json.*

class OutboxBridge(private val outbox: Outbox, private val appId: String, private val pairing: () -> OutboxPairing, private val generation: () -> Long) {
    private val uuidRegex = Regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
    private fun state(item: OutboxItem) = when (item.status) { "pending" -> "queued_local"; "sent" -> "delivered"; "conflict" -> "blocked"; else -> item.status }
    private fun result(item: OutboxItem) = buildJsonObject { put("id", item.id); put("status", state(item)) }
    private fun requiredString(element: JsonElement?): String =
        (element as? JsonPrimitive)?.takeIf { it.isString }?.content ?: throw CapabilityException("INVALID_ARGUMENT")
    private fun optionalString(element: JsonElement?): String? =
        if (element == null || element is JsonNull) null else requiredString(element)
    private fun validatedUuid(element: JsonElement?): String {
        val value = requiredString(element)
        if (!uuidRegex.matches(value)) throw CapabilityException("INVALID_ARGUMENT")
        return value
    }
    fun call(method: String, args: JsonObject): JsonElement {
        return when (method) {
            "outbox.enqueue" -> {
                val operation = requiredString(args["operation"])
                val payload = canonicalizeJsonElement(args["payload"] ?: throw CapabilityException("INVALID_ARGUMENT")).toString()
                val key = requiredString(args["idempotencyKey"])
                val target = optionalString(args["target"])
                result(outbox.enqueue(appId, pairing(), generation(), operation, payload, key, target))
            }
            "outbox.cancel" -> result(outbox.cancel(appId, validatedUuid(args["id"])))
            "outbox.retry" -> result(outbox.retry(appId, validatedUuid(args["id"])))
            "outbox.status" -> {
                val filterId = optionalString(args["id"])?.also {
                    if (!uuidRegex.matches(it)) throw CapabilityException("INVALID_ARGUMENT")
                }
                val all = outbox.items(appId)
                val selected = filterId?.let { id ->
                    all.filter { it.id == id }.also { if (it.isEmpty()) throw CapabilityException("NOT_FOUND") }
                } ?: all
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
