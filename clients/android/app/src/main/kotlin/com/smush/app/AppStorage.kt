package com.smush.app

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import com.smush.core.CapabilityException
import com.smush.core.KeyValueStorage
import java.security.MessageDigest

/** Each application gets an independent database and a 100 MiB payload quota. */
class AppStorage(context: Context, appId: String) : KeyValueStorage, AutoCloseable {
    private val name = MessageDigest.getInstance("SHA-256").digest(appId.toByteArray(Charsets.UTF_8))
        .joinToString("") { "%02x".format(it) }
    private val helper = object : SQLiteOpenHelper(context, "smush-$name.db", null, 1) {
        override fun onCreate(db: SQLiteDatabase) { db.execSQL("CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL)") }
        override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) = Unit
    }
    override fun get(key: String): String? = helper.readableDatabase.rawQuery("SELECT value FROM kv WHERE key = ?", arrayOf(key)).use {
        if (it.moveToFirst()) it.getString(0) else null
    }
    override fun set(key: String, value: String) {
        val db = helper.writableDatabase
        db.beginTransaction()
        try {
            val size = db.rawQuery("SELECT COALESCE(SUM(length(CAST(key AS BLOB)) + length(CAST(value AS BLOB))), 0) FROM kv WHERE key != ?", arrayOf(key)).use { it.moveToFirst(); it.getLong(0) }
            if (size + key.toByteArray().size + value.toByteArray().size > 100L * 1024 * 1024) throw CapabilityException("QUOTA")
            db.execSQL("INSERT OR REPLACE INTO kv (key, value) VALUES (?, ?)", arrayOf(key, value))
            db.setTransactionSuccessful()
        } finally { db.endTransaction() }
    }
    override fun delete(key: String) { helper.writableDatabase.delete("kv", "key = ?", arrayOf(key)) }
    fun wipe() { helper.writableDatabase.delete("kv", null, null) }
    override fun close() = helper.close()
}
