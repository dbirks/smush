package com.smush.core

import java.util.UUID
import kotlin.random.Random

/** Durable stores must make each transaction atomic and commit before returning. */
interface OutboxStore {
    fun <T> transaction(block: OutboxTransaction.() -> T): T
}

interface OutboxTransaction {
    fun all(): List<OutboxItem>
    fun put(item: OutboxItem)
}

data class OutboxItem(
    val id: String, val appId: String, val serverId: String, val accountId: String,
    val targetGeneration: Long, val operation: String, val payload: String,
    val idempotencyKey: String, val target: String?, val createdAt: Long,
    val attempts: Int = 0, val nextAttemptAt: Long = 0, val status: String = "pending",
    val lastError: String? = null,
)

data class OutboxPairing(val serverId: String, val accountId: String)

/** The sender must use the stored idempotency key for every attempt. */
class Outbox(
    private val store: OutboxStore,
    private val now: () -> Long = System::currentTimeMillis,
    private val jitter: () -> Double = { Random.nextDouble(0.8, 1.2) },
) {
    fun enqueue(appId: String, pairing: OutboxPairing, generation: Long, operation: String,
                payload: String, key: String, target: String? = null): OutboxItem = store.transaction {
        if (!operation.matches(Regex("[a-z][a-zA-Z]*(\\.[a-zA-Z][a-zA-Z]*){1,2}")) ||
            operation.length > 64 || !key.matches(Regex("[A-Za-z0-9_-]{8,64}")) ||
            (target != null && target.length > 128) || payload.toByteArray(Charsets.UTF_8).size > 262144)
            throw CapabilityException("INVALID_ARGUMENT")
        val items = all().filter { it.appId == appId }
        val existing = items.find { it.idempotencyKey == key }
        if (existing != null) {
            if (existing.serverId != pairing.serverId || existing.accountId != pairing.accountId ||
                existing.targetGeneration != generation || existing.operation != operation ||
                existing.payload != payload || existing.target != target) throw CapabilityException("CONFLICT")
            return@transaction existing
        }
        if (items.size >= 1000 || items.sumOf { it.payload.toByteArray(Charsets.UTF_8).size.toLong() } +
            payload.toByteArray(Charsets.UTF_8).size > 5L * 1024 * 1024) throw CapabilityException("QUOTA")
        OutboxItem(UUID.randomUUID().toString(), appId, pairing.serverId, pairing.accountId, generation,
            operation, payload, key, target, now()).also { put(it) }
    }

    fun items(appId: String): List<OutboxItem> = store.transaction { all().filter { it.appId == appId } }

    fun cancel(appId: String, id: String): OutboxItem = change(appId, id) {
        if (it.status == "sent" || it.status == "sending") throw CapabilityException("CONFLICT")
        it.copy(status = "cancelled", lastError = null)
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
        val ids = store.transaction { all().filter { it.status == "pending" || it.status == "sending" }.map { it.id } }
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
                change(item.appId, item.id) {
                    val attempts = it.attempts + 1
                    val delay = (minOf(900_000L, (1L shl attempts.coerceAtMost(20)) * 1000L) * jitter().coerceIn(0.8, 1.2)).toLong().coerceAtMost(900_000L)
                    it.copy(attempts = attempts, status = if (attempts >= 8) "failed" else "pending",
                        nextAttemptAt = now() + delay, lastError = "delivery failed")
                }
            }
        }
    }
}
