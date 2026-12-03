package com.smush.core

import java.util.UUID
import kotlin.random.Random
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

/** Durable stores must make each transaction atomic and commit before returning. */
interface OutboxStore {
    fun <T> transaction(block: OutboxTransaction.() -> T): T
}

interface OutboxTransaction {
    fun all(): List<OutboxItem>
    fun put(item: OutboxItem)
    fun delete(id: String)
}

data class OutboxItem(
    val id: String, val appId: String, val serverId: String, val accountId: String,
    val targetGeneration: Long, val operation: String, val payload: String,
    val idempotencyKey: String, val target: String?, val createdAt: Long,
    val attempts: Int = 0, val nextAttemptAt: Long = 0, val status: String = "pending",
    val lastError: String? = null,
)

data class OutboxPairing(val serverId: String, val accountId: String)

internal fun canonicalizeJsonElement(element: JsonElement): JsonElement = when (element) {
    is JsonObject -> JsonObject(element.entries.sortedBy { it.key }.associate { it.key to canonicalizeJsonElement(it.value) })
    is JsonArray -> JsonArray(element.map(::canonicalizeJsonElement))
    else -> element
}

internal fun canonicalizePayloadIfJson(payload: String): String =
    runCatching { canonicalizeJsonElement(Json.parseToJsonElement(payload)).toString() }.getOrDefault(payload)

/** The sender must use the stored idempotency key for every attempt. */
class Outbox(
    private val store: OutboxStore,
    private val now: () -> Long = System::currentTimeMillis,
    private val jitter: () -> Double = { Random.nextDouble(0.8, 1.2) },
) {
    companion object {
        const val MAX_ITEMS_PER_APP = 512
        const val MAX_PAYLOAD_BYTES = 262_144
        const val MAX_TOTAL_BYTES_PER_APP = 5L * 1024 * 1024
        const val MAX_ATTEMPTS = 8
        const val MAX_BACKOFF_MS = 900_000L
        const val TERMINAL_RETENTION_MS = 7L * 24 * 60 * 60 * 1000
        const val MAX_TERMINAL_ITEMS_PER_APP = 512
        private val TERMINAL_STATUSES = setOf("sent", "cancelled", "failed")

        internal fun isTerminal(status: String): Boolean = status in TERMINAL_STATUSES
    }

    private fun pruneTerminalItems(tx: OutboxTransaction, nowMs: Long, preserveId: String? = null) {
        val cutoffMs = nowMs - TERMINAL_RETENTION_MS
        val remaining = mutableListOf<OutboxItem>()
        for (item in tx.all()) {
            if (item.id != preserveId && isTerminal(item.status) && item.createdAt < cutoffMs) {
                tx.delete(item.id)
            } else {
                remaining += item
            }
        }
        remaining.filter { isTerminal(it.status) && it.id != preserveId }
            .groupBy { it.appId }
            .values
            .forEach { appTerminal ->
                val hasPreserved = remaining.any { it.id == preserveId && isTerminal(it.status) && it.appId == appTerminal.first().appId }
                val cap = if (hasPreserved) MAX_TERMINAL_ITEMS_PER_APP - 1 else MAX_TERMINAL_ITEMS_PER_APP
                val excess = appTerminal.size - cap
                if (excess > 0) {
                    appTerminal.sortedWith(compareBy<OutboxItem> { it.createdAt }.thenBy { it.id })
                        .take(excess)
                        .forEach { tx.delete(it.id) }
                }
            }
    }

    private fun terminalFailureCode(e: Exception): String? = when (e) {
        is ApiException -> {
            if (e.status !in 400..499) null
            else if (e.status == 401 || e.status == 408 || e.status == 425 || e.status == 429) null
            else e.code.ifBlank { "HTTP_${e.status}" }
        }
        is CapabilityException -> e.code
        is IllegalArgumentException -> "INVALID_ARGUMENT"
        else -> null
    }

    fun enqueue(appId: String, pairing: OutboxPairing, generation: Long, operation: String,
                payload: String, key: String, target: String? = null): OutboxItem = store.transaction {
        val createdAt = now()
        if (!operation.matches(Regex("[a-z][a-zA-Z]*(\\.[a-zA-Z][a-zA-Z]*){1,2}")) ||
            operation.length > 64 || !key.matches(Regex("[A-Za-z0-9_-]{8,64}")) ||
            (target != null && target.length > 128) || payload.toByteArray(Charsets.UTF_8).size > MAX_PAYLOAD_BYTES)
            throw CapabilityException("INVALID_ARGUMENT")
        val canonicalPayload = canonicalizePayloadIfJson(payload)
        val payloadBytes = canonicalPayload.toByteArray(Charsets.UTF_8).size
        if (payloadBytes > MAX_PAYLOAD_BYTES) throw CapabilityException("INVALID_ARGUMENT")
        pruneTerminalItems(this, createdAt)
        val items = all().filter { it.appId == appId }
        val existing = items.find { it.idempotencyKey == key }
        if (existing != null) {
            if (existing.serverId != pairing.serverId || existing.accountId != pairing.accountId ||
                existing.targetGeneration != generation || existing.operation != operation ||
                canonicalizePayloadIfJson(existing.payload) != canonicalPayload || existing.target != target) {
                throw CapabilityException("CONFLICT")
            }
            return@transaction existing
        }
        val activeItems = items.filter { !isTerminal(it.status) }
        if (activeItems.size >= MAX_ITEMS_PER_APP || activeItems.sumOf { it.payload.toByteArray(Charsets.UTF_8).size.toLong() } +
            payloadBytes > MAX_TOTAL_BYTES_PER_APP) throw CapabilityException("QUOTA")
        OutboxItem(UUID.randomUUID().toString(), appId, pairing.serverId, pairing.accountId, generation,
            operation, canonicalPayload, key, target, createdAt).also { put(it) }
    }

    fun items(appId: String): List<OutboxItem> = store.transaction { all().filter { it.appId == appId } }

    fun cancel(appId: String, id: String): OutboxItem = store.transaction {
        val item = all().find { it.id == id && it.appId == appId } ?: throw CapabilityException("NOT_FOUND")
        if (item.status == "sent" || item.status == "sending") throw CapabilityException("CONFLICT")
        val updated = item.copy(status = "cancelled", lastError = null)
        put(updated)
        pruneTerminalItems(this, now(), preserveId = updated.id)
        updated
    }

    fun retry(appId: String, id: String): OutboxItem = change(appId, id) {
        if (it.status == "sent" || it.status == "sending") throw CapabilityException("CONFLICT")
        it.copy(status = "pending", attempts = 0, nextAttemptAt = 0, lastError = null)
    }

    private fun change(appId: String, id: String, update: (OutboxItem) -> OutboxItem): OutboxItem = store.transaction {
        val item = all().find { it.id == id && it.appId == appId } ?: throw CapabilityException("NOT_FOUND")
        update(item).also { put(it) }
    }

    /** Call only from a single flush worker; sending entries are retried after process restart. */
    @Synchronized fun flush(pairing: OutboxPairing, generation: (String) -> Long?,
                            allowed: (String, String) -> Boolean, send: (OutboxItem) -> Unit) {
        val ids = store.transaction {
            pruneTerminalItems(this, now())
            all().filter { it.status == "pending" || it.status == "sending" }.map { it.id }
        }
        for (id in ids) {
            val item = store.transaction {
                val current = all().find { it.id == id } ?: return@transaction null
                if (current.status !in setOf("pending", "sending") || current.nextAttemptAt > now()) return@transaction null
                if (current.serverId != pairing.serverId || current.accountId != pairing.accountId) {
                    put(current.copy(lastError = "belongs to another server")); return@transaction null
                }
                if (!allowed(current.appId, current.operation)) {
                    put(current.copy(status = "failed", lastError = "DENIED")); return@transaction null
                }
                if (generation(current.appId) != current.targetGeneration) {
                    put(current.copy(status = "conflict", lastError = "generation mismatch")); return@transaction null
                }
                current.copy(status = "sending").also { put(it) }
            } ?: continue
            try {
                send(item)
                change(item.appId, item.id) { it.copy(status = "sent", lastError = null) }
            } catch (e: Exception) {
                val terminalCode = terminalFailureCode(e)
                if (terminalCode != null) {
                    change(item.appId, item.id) {
                        it.copy(attempts = it.attempts + 1, status = "failed", nextAttemptAt = 0, lastError = terminalCode)
                    }
                } else {
                    change(item.appId, item.id) {
                        val attempts = it.attempts + 1
                        val delay = (minOf(MAX_BACKOFF_MS, (1L shl attempts.coerceAtMost(20)) * 1000L) * jitter().coerceIn(0.8, 1.2)).toLong().coerceAtMost(MAX_BACKOFF_MS)
                        it.copy(attempts = attempts, status = if (attempts >= MAX_ATTEMPTS) "failed" else "pending",
                            nextAttemptAt = now() + delay, lastError = "delivery failed")
                    }
                }
            }
        }
    }
}
