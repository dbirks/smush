package com.smush.app

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import com.smush.core.*

class SqliteOutboxStore(context: Context, name: String = "outbox.db") : SQLiteOpenHelper(context, name, null, SCHEMA_VERSION), OutboxStore {
    internal interface SqliteExecutor {
        fun exec(sql: String)
        fun queryScalar(sql: String): String?
    }

    companion object {
        internal const val SCHEMA_VERSION = 2
        internal const val CREATE_TABLE_SQL =
            "CREATE TABLE outbox (id TEXT PRIMARY KEY, appId TEXT NOT NULL, serverId TEXT NOT NULL, accountId TEXT NOT NULL, generation INTEGER NOT NULL, operation TEXT NOT NULL, payload TEXT NOT NULL, idem TEXT NOT NULL, target TEXT, createdAt INTEGER NOT NULL, attempts INTEGER NOT NULL, nextAttemptAt INTEGER NOT NULL, status TEXT NOT NULL, lastError TEXT)"
        internal const val DEDUP_APP_IDEM_SQL =
            "DELETE FROM outbox WHERE rowid NOT IN (SELECT MIN(rowid) FROM outbox GROUP BY appId, idem)"
        internal const val CREATE_UNIQUE_INDEX_SQL =
            "CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_app_idem ON outbox(appId, idem)"

        internal fun configurePragmas(exec: SqliteExecutor): Pair<String?, String?> {
            val journalMode = exec.queryScalar("PRAGMA journal_mode=WAL")
            exec.exec("PRAGMA synchronous=FULL")
            val syncMode = exec.queryScalar("PRAGMA synchronous")
            return journalMode to syncMode
        }

        internal fun createSchema(exec: SqliteExecutor) {
            exec.exec(CREATE_TABLE_SQL)
            exec.exec(CREATE_UNIQUE_INDEX_SQL)
        }

        internal fun upgradeSchema(exec: SqliteExecutor, oldVersion: Int, newVersion: Int) {
            if (oldVersion > newVersion || newVersion > SCHEMA_VERSION) {
                error("Unsupported outbox upgrade from $oldVersion to $newVersion")
            }
            if (oldVersion < 2) {
                exec.exec(DEDUP_APP_IDEM_SQL)
                exec.exec(CREATE_UNIQUE_INDEX_SQL)
            }
        }
    }

    private fun executor(db: SQLiteDatabase) = object : SqliteExecutor {
        override fun exec(sql: String) { db.execSQL(sql) }
        override fun queryScalar(sql: String): String? = db.rawQuery(sql, null).use { c ->
            if (c.moveToFirst()) c.getString(0) else null
        }
    }

    override fun onConfigure(db: SQLiteDatabase) {
        super.onConfigure(db)
        if (!db.isReadOnly) {
            db.enableWriteAheadLogging()
            configurePragmas(executor(db))
        }
    }

    override fun onOpen(db: SQLiteDatabase) {
        super.onOpen(db)
        if (!db.isReadOnly) {
            configurePragmas(executor(db))
        }
    }

    override fun onCreate(db: SQLiteDatabase) {
        createSchema(executor(db))
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        upgradeSchema(executor(db), oldVersion, newVersion)
    }

    @Synchronized override fun <T> transaction(block: OutboxTransaction.() -> T): T {
        val db = writableDatabase
        db.beginTransaction()
        try {
            val tx = object : OutboxTransaction {
                override fun all(): List<OutboxItem> = db.rawQuery("SELECT id,appId,serverId,accountId,generation,operation,payload,idem,target,createdAt,attempts,nextAttemptAt,status,lastError FROM outbox ORDER BY createdAt,id", null).use { c ->
                    buildList { while (c.moveToNext()) add(OutboxItem(c.getString(0), c.getString(1), c.getString(2), c.getString(3), c.getLong(4), c.getString(5), c.getString(6), c.getString(7), c.getString(8), c.getLong(9), c.getInt(10), c.getLong(11), c.getString(12), c.getString(13))) }
                }
                override fun put(item: OutboxItem) {
                    val values = ContentValues().apply {
                        put("id", item.id); put("appId", item.appId); put("serverId", item.serverId); put("accountId", item.accountId)
                        put("generation", item.targetGeneration); put("operation", item.operation); put("payload", item.payload); put("idem", item.idempotencyKey)
                        put("target", item.target); put("createdAt", item.createdAt); put("attempts", item.attempts); put("nextAttemptAt", item.nextAttemptAt)
                        put("status", item.status); put("lastError", item.lastError)
                    }
                    check(db.insertWithOnConflict("outbox", null, values, SQLiteDatabase.CONFLICT_REPLACE) != -1L)
                }
                override fun delete(id: String) {
                    db.delete("outbox", "id = ?", arrayOf(id))
                }
            }
            val result = tx.block()
            db.setTransactionSuccessful()
            return result
        } finally { db.endTransaction() }
    }
}
