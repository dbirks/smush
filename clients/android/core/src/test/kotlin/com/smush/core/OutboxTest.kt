package com.smush.core

import org.junit.Assert.*
import org.junit.Test

class OutboxTest {
    private class MemoryStore : OutboxStore, OutboxTransaction {
        private val rows = linkedMapOf<String, OutboxItem>()
        override fun <T> transaction(block: OutboxTransaction.() -> T): T = synchronized(this) { block(this) }
        override fun all() = rows.values.toList()
        override fun put(item: OutboxItem) { rows[item.id] = item }
        override fun delete(id: String) { rows.remove(id) }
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
        repeat(512) { enqueue(box, "fake-key-$it") }
        code("QUOTA") { enqueue(box, "fake-key-over") }
        // Terminal rows (cancelled/sent/failed) do not count toward the 512 active item quota.
        val firstId = box.items("app").first().id
        box.cancel("app", firstId)
        enqueue(box, "fake-key-after-cancel")
        flush(box) { }
        enqueue(box, "fake-key-after-sent")

        val other = Outbox(MemoryStore(), { clock }, { 1.0 })
        repeat(20) { other.enqueue("app", pair, 1, "jobs.submit", "x".repeat(262144), "fake-key-$it") }
        code("QUOTA") { other.enqueue("app", pair, 1, "jobs.submit", "x", "fake-key-over") }
        flush(other) { }
        other.enqueue("app", pair, 1, "jobs.submit", "x".repeat(262144), "fake-key-after-sent")
    }

    @Test fun prunesExpiredAndExcessTerminalRows() {
        clock = 1_000_000_000L
        val box = box()
        val sentItem = enqueue(box, "fake-key-sent")
        flush(box) { }
        assertEquals("sent", box.items("app").single().status)
        val pendingItem = enqueue(box, "fake-key-pending")

        clock += Outbox.TERMINAL_RETENTION_MS + 1
        val freshItem = enqueue(box, "fake-key-fresh")
        val ids = box.items("app").map { it.id }.toSet()
        assertFalse(sentItem.id in ids)
        assertTrue(pendingItem.id in ids)
        assertTrue(freshItem.id in ids)

        // Bounded retention caps terminal rows per app even within retention window.
        repeat(520) { i ->
            val item = enqueue(box, "fake-term-$i")
            box.cancel("app", item.id)
        }
        val terminalCount = box.items("app").count { Outbox.isTerminal(it.status) }
        assertTrue(terminalCount <= Outbox.MAX_TERMINAL_ITEMS_PER_APP)
    }

    @Test fun terminal4xxFailsFastWhile401408429Retry() {
        val box = box()
        val perm = enqueue(box, "fake-key-400")
        val denied = enqueue(box, "fake-key-403")
        val nonce401 = enqueue(box, "fake-key-401")
        val timeout408 = enqueue(box, "fake-key-408")
        val rate429 = enqueue(box, "fake-key-429")
        val calls = mutableListOf<String>()

        flush(box) { item ->
            calls += item.idempotencyKey
            when (item.id) {
                perm.id -> throw ApiException(400, "INVALID_ARGUMENT", null, "bad payload")
                denied.id -> throw ApiException(403, "DENIED", null, "forbidden")
                nonce401.id -> throw ApiException(401, "use_dpop_nonce", null, "nonce")
                timeout408.id -> throw ApiException(408, "TIMEOUT", null, "timeout")
                rate429.id -> throw ApiException(429, "QUOTA", null, "rate limit")
            }
        }

        val byId = box.items("app").associateBy { it.id }
        assertEquals("failed", byId.getValue(perm.id).status)
        assertEquals(1, byId.getValue(perm.id).attempts)
        assertEquals("INVALID_ARGUMENT", byId.getValue(perm.id).lastError)
        assertEquals("failed", byId.getValue(denied.id).status)
        assertEquals(1, byId.getValue(denied.id).attempts)
        assertEquals("DENIED", byId.getValue(denied.id).lastError)

        for (id in listOf(nonce401.id, timeout408.id, rate429.id)) {
            assertEquals("pending", byId.getValue(id).status)
            assertEquals(1, byId.getValue(id).attempts)
            assertEquals("delivery failed", byId.getValue(id).lastError)
        }

        clock += 10_000L
        flush(box) { calls += it.idempotencyKey }
        assertEquals(listOf("fake-key-400", "fake-key-403", "fake-key-401", "fake-key-408", "fake-key-429", "fake-key-401", "fake-key-408", "fake-key-429"), calls)
    }
}
