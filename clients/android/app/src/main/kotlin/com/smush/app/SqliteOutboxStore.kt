package com.smush.app

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import com.smush.core.*

class SqliteOutboxStore(context: Context, name: String = "outbox.db") : SQLiteOpenHelper(context, name, null, 1), OutboxStore {
    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL("CREATE TABLE outbox (id TEXT PRIMARY KEY, appId TEXT NOT NULL, serverId TEXT NOT NULL, accountId TEXT NOT NULL, generation INTEGER NOT NULL, operation TEXT NOT NULL, payload TEXT NOT NULL, idem TEXT NOT NULL, target TEXT, createdAt INTEGER NOT NULL, attempts INTEGER NOT NULL, nextAttemptAt INTEGER NOT NULL, status TEXT NOT NULL, lastError TEXT)")
    }
    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) = error("Unsupported outbox upgrade")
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
            }
            val result = tx.block()
            db.setTransactionSuccessful()
            return result
        } finally { db.endTransaction() }
    }
}
