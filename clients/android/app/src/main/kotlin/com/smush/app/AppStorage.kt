package com.smush.app

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import com.smush.core.CapabilityException
import com.smush.core.JvmFileStorage
import com.smush.core.KeyValueStorage
import com.smush.core.StorageOp
import com.smush.core.StoragePage
import java.security.MessageDigest

/** Each application gets an independent database and a 100 MiB payload quota (K-03). */
class AppStorage(context: Context, appId: String) : KeyValueStorage, HostContextSource, AutoCloseable {
    private val hostContext: Context = context
    override val context: Context get() = hostContext
    private val name = MessageDigest.getInstance("SHA-256").digest(appId.toByteArray(Charsets.UTF_8))
        .joinToString("") { "%02x".format(it) }
    private val quotaLock = lockFor(name)
    val files = JvmFileStorage(context.noBackupFilesDir.toPath(), appId, maxAppBytes = QUOTA_BYTES, otherBytes = { kvBytes() }, lock = quotaLock)
    private val helper = object : SQLiteOpenHelper(context, "smush-$name.db", null, 1) {
        override fun onCreate(db: SQLiteDatabase) { db.execSQL("CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL)") }
        override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) = Unit
    }

    override fun get(key: String): String? = helper.readableDatabase.rawQuery("SELECT value FROM kv WHERE key = ?", arrayOf(key)).use {
        if (it.moveToFirst()) it.getString(0) else null
    }

    override fun set(key: String, value: String) = synchronized(quotaLock) {
        val db = helper.writableDatabase
        db.inTransactionKeepingCause {
            if (projectedBytes(db, mapOf(key to value)) + files.usedBytes() > QUOTA_BYTES) throw CapabilityException("QUOTA")
            db.execSQL("INSERT OR REPLACE INTO kv (key, value) VALUES (?, ?)", arrayOf(key, value))
        }
    }

    override fun delete(key: String) { helper.writableDatabase.delete("kv", "key = ?", arrayOf(key)) }

    /** Sorted keys under `prefix`, resuming after `cursor`; at most `limit` entries per page. */
    override fun keys(prefix: String?, limit: Int, cursor: String?): StoragePage {
        val cap = limit.coerceIn(1, MAX_KEYS_PAGE)
        val like = StringBuilder()
        for (char in prefix.orEmpty()) {
            if (char == '\\' || char == '%' || char == '_') like.append('\\')
            like.append(char)
        }
        val rows = ArrayList<String>(cap + 1)
        helper.readableDatabase.rawQuery(
            "SELECT key FROM kv WHERE key LIKE ? ESCAPE '\\' AND key > ? ORDER BY key ASC LIMIT ${cap + 1}",
            arrayOf("$like%", cursor ?: ""),
        ).use { found -> while (found.moveToNext()) rows.add(found.getString(0)) }
        val truncated = rows.size > cap
        val keys = if (truncated) rows.subList(0, cap).toList() else rows
        return StoragePage(keys, truncated, if (truncated) keys.lastOrNull() else null)
    }

    /** Single SQLite transaction: every op is durable or none is, quota checked before writing. */
    override fun transaction(ops: List<StorageOp>) = synchronized(quotaLock) {
        val staged = LinkedHashMap<String, String?>()
        val db = helper.writableDatabase
        db.inTransactionKeepingCause {
            for (op in ops) when (op.op) {
                "set" -> staged[op.key] = op.value ?: throw CapabilityException("INVALID_ARGUMENT", "storage set requires a value")
                "delete" -> staged[op.key] = null
                else -> throw CapabilityException("INVALID_ARGUMENT", "unsupported storage op '${op.op}'")
            }
            if (projectedBytes(db, staged) + files.usedBytes() > QUOTA_BYTES) throw CapabilityException("QUOTA", "app storage quota exceeded")
            for ((key, value) in staged) {
                if (value == null) db.delete("kv", "key = ?", arrayOf(key))
                else db.execSQL("INSERT OR REPLACE INTO kv (key, value) VALUES (?, ?)", arrayOf(key, value))
            }
        }
    }

    /** Total stored bytes if `staged` (null value = deleted) were applied. */
    private fun projectedBytes(db: SQLiteDatabase, staged: Map<String, String?>): Long {
        val keys = staged.keys.toList()
        val untouched = if (keys.isEmpty()) 0L else db.rawQuery(
            "SELECT COALESCE(SUM(length(CAST(key AS BLOB)) + length(CAST(value AS BLOB))), 0) FROM kv " +
                "WHERE key NOT IN (${keys.joinToString(",") { "?" }})",
            keys.toTypedArray(),
        ).use { if (it.moveToFirst()) it.getLong(0) else 0L }
        return untouched + staged.entries.sumOf { (key, value) -> rowBytes(key, value) }
    }

    private fun kvBytes(): Long = helper.readableDatabase.rawQuery(
        "SELECT COALESCE(SUM(length(CAST(key AS BLOB)) + length(CAST(value AS BLOB))), 0) FROM kv", null,
    ).use { if (it.moveToFirst()) it.getLong(0) else 0L }

    private fun rowBytes(key: String, value: String?): Long =
        if (value == null) 0L
        else key.toByteArray(Charsets.UTF_8).size.toLong() + value.toByteArray(Charsets.UTF_8).size.toLong()

    fun wipe() { helper.writableDatabase.delete("kv", null, null) }
    override fun close() = helper.close()

    companion object {
        private val locks = mutableMapOf<String, Any>()
        private fun lockFor(name: String): Any = synchronized(locks) { locks.getOrPut(name) { Any() } }
        const val QUOTA_BYTES = 100L * 1024 * 1024
        const val MAX_KEYS_PAGE = 1000
    }
}
