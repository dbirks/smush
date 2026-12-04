package com.smush.app

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith

/**
 * NATIVE-013: asserts via PRAGMA queries that the PRODUCTION outbox SQLite database
 * (outbox.db, opened through SqliteOutboxStore exactly as HostRepository opens it) is
 * configured durably: WAL journal mode with synchronous=FULL. WAL+FULL keeps the database
 * crash-consistent against a power loss. A genuine power cut is an owner hardware step
 * (RELEASE-CHECKLIST) and is not claimed here.
 */
@RunWith(AndroidJUnit4::class)
class OutboxDurabilityTest {
    private fun pragma(store: SqliteOutboxStore, sql: String): String? {
        val db = store.writableDatabase
        return db.rawQuery(sql, null).use { c -> if (c.moveToFirst()) c.getString(0) else null }
    }

    @Test fun productionOutboxOpensWithDurableSettings() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        // The production store: default name "outbox.db", same construction as HostRepository.
        val store = SqliteOutboxStore(context)
        try {
            // synchronous=FULL is reported as 2; 1=NORMAL, 0=OFF.
            assertEquals("2", pragma(store, "PRAGMA synchronous"))
            // WAL is the durable journal mode used by the production store.
            assertEquals("wal", pragma(store, "PRAGMA journal_mode"))
            // The database itself is intact.
            assertEquals("ok", pragma(store, "PRAGMA integrity_check"))
        } finally {
            store.close()
        }
        // journal_mode is persistent in the database file header: a fresh handle (as the app
        // process gets after a restart) must report the same durable mode.
        val reopened = SqliteOutboxStore(context)
        try {
            assertEquals("wal", pragma(reopened, "PRAGMA journal_mode"))
            assertEquals("2", pragma(reopened, "PRAGMA synchronous"))
        } finally {
            reopened.close()
        }
    }
}
