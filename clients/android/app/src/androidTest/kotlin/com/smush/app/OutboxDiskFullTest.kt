package com.smush.app

import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteException
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.Outbox
import com.smush.core.OutboxPairing
import java.io.File
import java.util.UUID
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

/**
 * NATIVE-013: `Outbox.enqueue` durability when the outbox database cannot accept new pages
 * (storage-full / SQLite SQLITE_FULL).
 *
 * The fault is armed deterministically with `PRAGMA max_page_count` set to the current
 * `page_count`, which makes the next page allocation return `SQLITE_FULL` (the same result code
 * a genuine full disk produces) without root or gigabytes of filler. The pragma is a
 * per-connection property, so it is applied inside a write transaction on the store's
 * `writableDatabase`: while a transaction is active, the framework's per-thread session pins
 * the single writer connection, the same connection every `SqliteOutboxStore` write transaction
 * runs on (see docs/research/android-diskfull-test.md, option A).
 */
@RunWith(AndroidJUnit4::class)
class OutboxDiskFullTest {
    private companion object {
        const val APP_ID = "app-diskfull"
        const val SEED_PAYLOAD_BYTES = 192 * 1024
        const val SEED_KEY_1 = "fake-df-seed-1"
        const val SEED_KEY_2 = "fake-df-seed-2"
        // SQLite's default maximum page count: "freeing the space".
        const val RESTORED_PAGE_COUNT = 1_000_000_000L

        fun scalar(db: SQLiteDatabase, sql: String): String? = db.rawQuery(sql, null).use { c ->
            if (c.moveToFirst()) c.getString(0) else null
        }
    }

    /**
     * Sets the per-connection page limit inside a write transaction and reads it back on the same
     * (writer) connection, so a silently rejected pragma fails the test instead of passing it.
     */
    private fun setPageLimit(db: SQLiteDatabase, pageCount: Long) {
        db.beginTransaction()
        // The pragma returns the new limit as a row, which execSQL refuses; run it as a query on the
        // transaction's (writer) connection and step it.
        db.rawQuery("PRAGMA max_page_count=$pageCount", null).use { it.moveToFirst() }
        assertEquals(pageCount.toString(), scalar(db, "PRAGMA max_page_count"))
        db.setTransactionSuccessful()
        db.endTransaction()
    }

    @Test fun enqueueFailsCleanlyWhenDbIsFullAndRecoveryReplaysCommits() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val name = "outbox-diskfull-${UUID.randomUUID()}.db"
        val pairing = OutboxPairing("server-df", "device-df")
        val store = SqliteOutboxStore(context, name)
        var clock = System.currentTimeMillis()
        try {
            val box = Outbox(store, now = { clock }, jitter = { 1.0 })

            // 1. Commit some outbox items before the fault.
            val a = box.enqueue(APP_ID, pairing, 1, "jobs.submit", "a".repeat(SEED_PAYLOAD_BYTES), SEED_KEY_1)
            clock += 1000
            val b = box.enqueue(APP_ID, pairing, 1, "jobs.submit", "b".repeat(SEED_PAYLOAD_BYTES), SEED_KEY_2)
            assertEquals(listOf(a.id, b.id).sorted(), box.items(APP_ID).map { it.id }.sorted())

            val db = store.writableDatabase
            // 2. Force the storage-full condition: no new page may be allocated.
            val rawPageCount = scalar(db, "PRAGMA page_count")
            assertNotNull(rawPageCount)
            val pageCount = rawPageCount!!.toLong()
            assertTrue("unexpected page_count: $pageCount", pageCount > 0)
            setPageLimit(db, pageCount)

            // 3. Enqueue must report a clean failure: no crash, no partial row.
            var failure: Throwable? = null
            val succeededKeys = mutableListOf<String>()
            for (i in 1..8) {
                val key = "fake-df-full-$i"
                val result = runCatching { box.enqueue(APP_ID, pairing, 1, "jobs.submit", "c".repeat(SEED_PAYLOAD_BYTES), key) }
                if (result.isFailure) {
                    failure = result.exceptionOrNull()
                    break
                }
                succeededKeys += key
            }
            assertNotNull(
                "No storage-full failure observed (keys that unexpectedly succeeded: $succeededKeys); " +
                    "the max_page_count arm may not have applied",
                failure,
            )
            val thrown = failure ?: error("unreachable: failure asserted non-null")
            assertTrue(
                "Expected a SQLite disk-full exception, got ${thrown::class.java.name}: ${thrown.message}",
                thrown is SQLiteException,
            )
            assertTrue(
                "Expected a 'full' error, got: ${thrown.message}",
                thrown.message?.contains("full", ignoreCase = true) == true,
            )

            // No partial row and committed items untouched: exactly the seeds plus anything that
            // legitimately committed before the first observed failure.
            val expectedKeys = listOf(SEED_KEY_1, SEED_KEY_2) + succeededKeys
            assertEquals(expectedKeys.sorted(), box.items(APP_ID).map { it.idempotencyKey }.sorted())

            // The database stays consistent while it is full.
            assertEquals("ok", scalar(db, "PRAGMA integrity_check"))

            // 4. Free the space.
            setPageLimit(db, RESTORED_PAGE_COUNT)

            // 5. Previously committed items are intact and replay in createdAt order.
            val replayedKeys = mutableListOf<String>()
            box.flush(pairing, { 1L }, { _, _ -> true }, { replayedKeys += it.idempotencyKey })
            assertEquals(listOf(SEED_KEY_1, SEED_KEY_2), replayedKeys.filter { it.startsWith("fake-df-seed") })
            val afterReplay = box.items(APP_ID)
            val aAfter = afterReplay.first { it.idempotencyKey == SEED_KEY_1 }
            val bAfter = afterReplay.first { it.idempotencyKey == SEED_KEY_2 }
            assertEquals(a.id, aAfter.id)
            assertEquals(b.id, bAfter.id)
            assertEquals("a".repeat(SEED_PAYLOAD_BYTES), aAfter.payload)
            assertEquals("b".repeat(SEED_PAYLOAD_BYTES), bAfter.payload)
            assertTrue(afterReplay.filter { it.idempotencyKey in listOf(SEED_KEY_1, SEED_KEY_2) }.all { it.status == "sent" })

            // 6. A new enqueue now succeeds.
            val c = box.enqueue(APP_ID, pairing, 1, "notes.add", "c".repeat(SEED_PAYLOAD_BYTES), "fake-df-after")
            assertEquals("pending", c.status)
            assertEquals((expectedKeys + "fake-df-after").sorted(), box.items(APP_ID).map { it.idempotencyKey }.sorted())

            // 7. Integrity holds after the space is freed too.
            assertEquals("ok", scalar(db, "PRAGMA integrity_check"))
        } finally {
            // Release the page limit (in case the test failed with it armed), then remove the filler database.
            try {
                val db = store.writableDatabase
                db.beginTransaction()
                db.rawQuery("PRAGMA max_page_count=$RESTORED_PAGE_COUNT", null).use { it.moveToFirst() }
                db.setTransactionSuccessful()
                db.endTransaction()
            } catch (_: Throwable) {
                // Best effort; the database files are deleted below.
            }
            try {
                store.close()
            } catch (_: Throwable) {
                // Best effort.
            }
            context.deleteDatabase(name)
            File(context.filesDir, name).delete()
            File(context.filesDir, "$name-wal").delete()
            File(context.filesDir, "$name-shm").delete()
        }
    }
}
