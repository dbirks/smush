package com.smush.app

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import android.database.sqlite.SQLiteStatement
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

        // FIFO replay order: createdAt, then SQLite rowid (insertion order). `id` is a random
        // UUID, so ordering by it would sort same-millisecond bursts lexicographically; rowid is
        // stable because put() updates existing rows in place (see UPDATE_SQL). Matches the Apple
        // store (OutboxStore.swift ORDER BY created_at_ms ASC, rowid ASC).
        internal const val SELECT_ALL_SQL =
            "SELECT id,appId,serverId,accountId,generation,operation,payload,idem,target,createdAt,attempts,nextAttemptAt,status,lastError FROM outbox ORDER BY createdAt,rowid"

        // Write path is UPDATE-then-INSERT rather than INSERT OR REPLACE: REPLACE deletes and
        // re-appends the row, which would move a mid-flight item to the tail of the FIFO queue on
        // every attempts/status write. UPDATE keeps the rowid (and so the enqueue position).
        internal const val UPDATE_SQL =
            "UPDATE outbox SET appId=?,serverId=?,accountId=?,generation=?,operation=?,payload=?,idem=?,target=?,createdAt=?,attempts=?,nextAttemptAt=?,status=?,lastError=? WHERE id=?"
        internal const val INSERT_SQL =
            "INSERT INTO outbox (id,appId,serverId,accountId,generation,operation,payload,idem,target,createdAt,attempts,nextAttemptAt,status,lastError) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)"

        /** Bound values for [UPDATE_SQL], ending with the WHERE id=? argument. */
        internal fun updateArgs(item: OutboxItem): List<Any?> = listOf(
            item.appId, item.serverId, item.accountId, item.targetGeneration, item.operation,
            item.payload, item.idempotencyKey, item.target, item.createdAt, item.attempts,
            item.nextAttemptAt, item.status, item.lastError, item.id,
        )

        /** Bound values for [INSERT_SQL]. */
        internal fun insertArgs(item: OutboxItem): List<Any?> = listOf(item.id) + updateArgs(item).dropLast(1)

        /** Bind [updateArgs] / [insertArgs] positionally onto a prepared statement. */
        internal fun bindArgs(stmt: SQLiteStatement, args: List<Any?>) {
            args.forEachIndexed { index, value ->
                when (value) {
                    null -> stmt.bindNull(index + 1)
                    is Long -> stmt.bindLong(index + 1, value)
                    is Int -> stmt.bindLong(index + 1, value.toLong())
                    is Boolean -> stmt.bindLong(index + 1, if (value) 1L else 0L)
                    else -> stmt.bindString(index + 1, value.toString())
                }
            }
        }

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
        return db.inTransactionKeepingCause {
            val tx = object : OutboxTransaction {
                override fun all(): List<OutboxItem> = db.rawQuery(SELECT_ALL_SQL, null).use { c ->
                    buildList { while (c.moveToNext()) add(OutboxItem(c.getString(0), c.getString(1), c.getString(2), c.getString(3), c.getLong(4), c.getString(5), c.getString(6), c.getString(7), c.getString(8), c.getLong(9), c.getInt(10), c.getLong(11), c.getString(12), c.getString(13))) }
                }
                override fun put(item: OutboxItem) {
                    // In-place update when the id already exists (rowid preserved => FIFO kept),
                    // plain INSERT otherwise (throws like replaceOrThrow did on any constraint or
                    // IO failure). INSERT OR REPLACE is deliberately not used: it deletes and
                    // re-appends the row, relocating it to the tail of the FIFO on every write.
                    val matched = db.compileStatement(UPDATE_SQL).use { stmt ->
                        bindArgs(stmt, updateArgs(item)); stmt.executeUpdateDelete()
                    }
                    if (matched == 0) db.compileStatement(INSERT_SQL).use { stmt ->
                        bindArgs(stmt, insertArgs(item)); stmt.executeInsert()
                    }
                }
                override fun delete(id: String) {
                    db.delete("outbox", "id = ?", arrayOf(id))
                }
            }
            tx.block()
        }
    }
}
