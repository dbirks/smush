package com.smush.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

/**
 * NATIVE-013 (core half): `Outbox` behavior when the store refuses writes, as SQLite does on a
 * full disk (SQLITE_FULL). The store boundary is faked with atomic transactions that can fail at
 * statement level (a refused INSERT) or commit level (a refused COMMIT); the real-SQLite
 * instrumented counterpart is OutboxDiskFullTest in :app androidTest.
 */
class OutboxDiskFullTest {
    /**
     * Atomic fake store: block changes become visible only if the commit succeeds. A statement
     * fault escapes before the commit; a commit fault leaves the store exactly as it was.
     */
    private class AtomicStore : OutboxStore {
        private val live = linkedMapOf<String, OutboxItem>()
        /** Thrown from put(); models a statement-level SQLITE_FULL (refused INSERT). */
        var statementFault: Exception? = null
        /** Called at commit with the working state; returning non-null refuses the commit (models a refused COMMIT). */
        var commitFault: (Map<String, OutboxItem>) -> Exception? = { null }
        val rows: Map<String, OutboxItem> get() = live

        override fun <T> transaction(block: OutboxTransaction.() -> T): T = synchronized(this) {
            val working = LinkedHashMap(live)
            val tx = object : OutboxTransaction {
                override fun all() = working.values.toList()
                override fun put(item: OutboxItem) {
                    statementFault?.let { throw it }
                    working[item.id] = item
                }
                override fun delete(id: String) { working.remove(id) }
            }
            val result = tx.block()
            commitFault(working)?.let { throw it }
            live.clear()
            live.putAll(working)
            result
        }
    }

    private var clock = 1000L
    private val pair = OutboxPairing("server-df", "device-df")
    private fun box(store: AtomicStore) = Outbox(store, { clock }, { 1.0 })
    private fun fullDisk() = RuntimeException("database or disk is full (7)")

    @Test fun statementFullEscapesEnqueueWithNoPartialRow() {
        val store = AtomicStore()
        val outbox = box(store)
        val a = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-stmt-1")
        clock += 1000
        val b = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-stmt-2")

        store.statementFault = fullDisk()
        try {
            outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-stmt-3")
            fail("expected the disk-full error to escape Outbox.enqueue")
        } catch (e: RuntimeException) {
            assertEquals("database or disk is full (7)", e.message)
        }

        // Committed items intact, no partial row for the failed key.
        assertEquals(listOf(a.id, b.id), store.rows.keys.toList())
        assertEquals("pending", store.rows.values.first().status)

        // The failure is surfaced (not swallowed as success) and the store recovers: the same key lands once.
        store.statementFault = null
        clock += 1000
        val c = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-stmt-3")
        assertEquals(listOf(a.id, b.id, c.id), store.rows.keys.toList())
        assertEquals(listOf(a, b, c), outbox.items("app"))
    }

    @Test fun commitFullEscapesEnqueueWithNoPartialRow() {
        val store = AtomicStore()
        val outbox = box(store)
        val a = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-cmt-1")

        store.commitFault = { fullDisk() }
        try {
            outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-cmt-2")
            fail("expected the refused commit to escape Outbox.enqueue")
        } catch (e: RuntimeException) {
            assertEquals("database or disk is full (7)", e.message)
        }

        // A refused COMMIT publishes nothing: the store is exactly as it was before the enqueue.
        assertEquals(1, store.rows.size)
        assertEquals(a.id, store.rows.keys.single())
        assertEquals("fake-df-cmt-1", store.rows.values.single().idempotencyKey)

        store.commitFault = { null }
        clock += 1000
        outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-cmt-2")
        assertEquals(2, store.rows.size)
    }

    @Test fun flushRefusedCommitBeforeDeliveryEscapesWithoutPartialState() {
        val store = AtomicStore()
        val outbox = box(store)
        val item = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-flush-0")

        // A full disk before the delivery: the error escapes flush, nothing changes.
        store.commitFault = { fullDisk() }
        try {
            outbox.flush(pair, { 1L }, { _, _ -> true }, { fail("must not deliver") })
            fail("expected the refused commit to escape Outbox.flush")
        } catch (e: RuntimeException) {
            assertEquals("database or disk is full (7)", e.message)
        }
        assertEquals(item.copy(), store.rows.getValue(item.id))
    }

    @Test fun flushDeliverySurvivesRefusedMarkSentCommitAndReplaysSameKey() {
        val store = AtomicStore()
        val outbox = box(store)
        val item = outbox.enqueue("app", pair, 1, "jobs.submit", "{}", "fake-df-flush-1")

        // Refuse only the commit that would mark the delivered item sent: the delivery succeeded
        // but the state update hit a full disk. The retry-update commit (status pending) succeeds.
        var delivered = false
        store.commitFault = { working -> if (delivered && working[item.id]?.status == "sent") fullDisk() else null }
        val sentKeys = mutableListOf<String>()
        outbox.flush(pair, { 1L }, { _, _ -> true }, { sentKeys += it.idempotencyKey; delivered = true })

        // Error isolation: nothing marked sent, the item stays retryable (non-terminal).
        val afterFault = store.rows.getValue(item.id)
        assertEquals("pending", afterFault.status)
        assertEquals(1, afterFault.attempts)
        assertTrue(afterFault.nextAttemptAt > clock)
        assertEquals("delivery failed", afterFault.lastError)
        assertEquals(listOf("fake-df-flush-1"), sentKeys)

        // After space is freed, replay re-sends the same idempotency key and the item completes.
        store.commitFault = { null }
        clock = afterFault.nextAttemptAt
        outbox.flush(pair, { 1L }, { _, _ -> true }, { sentKeys += it.idempotencyKey })
        assertEquals("sent", store.rows.getValue(item.id).status)
        assertEquals(listOf("fake-df-flush-1", "fake-df-flush-1"), sentKeys)
    }
}
