package com.smush.core

import org.junit.Assert.*
import org.junit.Test

class OutboxTest {
    private class MemoryStore : OutboxStore, OutboxTransaction {
        private val rows = linkedMapOf<String, OutboxItem>()
        override fun <T> transaction(block: OutboxTransaction.() -> T): T = synchronized(this) { block(this) }
        override fun all() = rows.values.toList()
        override fun put(item: OutboxItem) { rows[item.id] = item }
    }
    private val store = MemoryStore()
    private var clock = 1000L
    private val pair = OutboxPairing("server-a", "device-a")
    private fun box() = Outbox(store, { clock }, { 1.0 })
    private fun enqueue(box: Outbox, key: String = "fake-key-1") = box.enqueue("app", pair, 1, "jobs.submit", "{}", key)
    private fun flush(box: Outbox, pairing: OutboxPairing = pair, generation: Long = 1, allowed: Boolean = true, send: (OutboxItem) -> Unit = {}) =
        box.flush(pairing, { generation }, { _, _ -> allowed }, send)
    private fun code(expected: String, block: () -> Unit) {
        try { block(); fail("expected $expected") } catch (e: CapabilityException) { assertEquals(expected, e.code) }
    }
    @Test fun committedBeforeReturnAndNewInstanceResumes() {
        val item = enqueue(box())
        assertEquals(item, box().items("app").single())
        flush(box())
        assertEquals("sent", box().items("app").single().status)
    }
    @Test fun lostResponseRetriesSameKey() {
        val box = box(); enqueue(box)
        val committed = mutableSetOf<String>(); val keys = mutableListOf<String>()
        flush(box) { keys.add(it.idempotencyKey); committed.add(it.idempotencyKey); throw IllegalStateException() }
        assertEquals(3000L, box.items("app").single().nextAttemptAt)
        clock = 3000
        flush(box) { keys.add(it.idempotencyKey); committed.add(it.idempotencyKey) }
        assertEquals(listOf("fake-key-1", "fake-key-1"), keys)
        assertEquals(1, committed.size)
        assertEquals("sent", box.items("app").single().status)
    }
    @Test fun duplicateAndCancel() {
        val box = box(); val item = enqueue(box)
        assertEquals(item.id, enqueue(box).id)
        code("CONFLICT") { box.enqueue("app", pair, 1, "jobs.submit", "[]", item.idempotencyKey) }
        box.cancel("app", item.id)
        flush(box) { fail("cancelled item sent") }
        assertEquals("cancelled", box.items("app").single().status)
    }
    @Test fun pairingGrantAndGenerationBlockDelivery() {
        val box = box(); enqueue(box)
        flush(box, OutboxPairing("server-b", "device-a")) { fail("wrong server") }
        assertEquals("belongs to another server", box.items("app").single().lastError)
        flush(box, OutboxPairing("server-a", "device-b")) { fail("wrong account") }
        flush(box, generation = 2) { fail("wrong generation") }
        assertEquals("conflict", box.items("app").single().status)
        box.retry("app", box.items("app").single().id)
        flush(box, allowed = false) { fail("revoked") }
        assertEquals("DENIED", box.items("app").single().lastError)
    }
    @Test fun backoffAndAttemptLimit() {
        val box = box(); enqueue(box)
        repeat(8) { index ->
            flush(box) { throw IllegalStateException() }
            val item = box.items("app").single()
            assertEquals(index + 1, item.attempts)
            assertEquals(clock + (1L shl (index + 1)) * 1000, item.nextAttemptAt)
            clock = item.nextAttemptAt
        }
        assertEquals("failed", box.items("app").single().status)
    }
    @Test fun quotas() {
        val box = box()
        repeat(1000) { enqueue(box, "fake-key-$it") }
        code("QUOTA") { enqueue(box, "fake-key-over") }
        val other = Outbox(MemoryStore())
        repeat(20) { other.enqueue("app", pair, 1, "jobs.submit", "x".repeat(262144), "fake-key-$it") }
        code("QUOTA") { other.enqueue("app", pair, 1, "jobs.submit", "x", "fake-key-over") }
    }
}
