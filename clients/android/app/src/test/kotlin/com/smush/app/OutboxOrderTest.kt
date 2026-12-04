package com.smush.app

import com.smush.core.OutboxItem
import java.io.File
import java.nio.file.Files
import org.junit.Assert.*
import org.junit.Test

/**
 * FIFO tie-break coverage for the production SQLite outbox (audit finding 1: the store used to sort
 * `ORDER BY createdAt,id`, where `id` is a random UUID, so same-millisecond bursts replayed in
 * UUID order instead of enqueue order).
 *
 * Runs against the real sqlite3 CLI (like SqliteOutboxStoreTest) because the JVM unit-test build has
 * no Android framework; the statements and bind orders exercised here are the production constants
 * in [SqliteOutboxStore], including the UPDATE-then-INSERT write path that keeps rowids stable.
 */
class OutboxOrderTest {
    private class CliStore(private val dbPath: File) {
        private fun run(sqlBatch: String): List<String> {
            val proc = ProcessBuilder("sqlite3", "-batch", "-noheader", dbPath.absolutePath)
                .redirectErrorStream(true)
                .start()
            proc.outputStream.bufferedWriter().use { it.write(sqlBatch) }
            val output = proc.inputStream.bufferedReader().readText()
            val code = proc.waitFor()
            check(code == 0) { "sqlite3 failed ($code): $output" }
            return output.lines().filter { it.isNotEmpty() }
        }

        private fun literal(value: Any?): String = when (value) {
            null -> "NULL"
            is Number, is Boolean -> value.toString()
            else -> "'" + value.toString().replace("'", "''") + "'"
        }

        /** Bind positional `?` placeholders in a production SQL constant with literals. */
        private fun bind(sql: String, args: List<Any?>): String {
            val parts = sql.split("?")
            check(parts.size - 1 == args.size) { "placeholder/arg mismatch in $sql" }
            return buildString {
                append(parts.first())
                args.forEachIndexed { i, arg -> append(literal(arg)); append(parts[i + 1]) }
            }
        }

        fun exec(sql: String) { run("$sql;\n") }

        fun rows(sql: String): List<List<String>> = run("$sql;\n").map { it.split("|") }

        fun scalar(sql: String): String? = rows(sql).firstOrNull()?.firstOrNull()

        fun create() { SqliteOutboxStore.createSchema(object : SqliteOutboxStore.SqliteExecutor {
            override fun exec(sql: String) = this@CliStore.exec(sql)
            override fun queryScalar(sql: String): String? = this@CliStore.scalar(sql)
        }) }

        /** Mirror of SqliteOutboxStore.put(): in-place UPDATE, INSERT only when nothing matched. */
        fun put(item: OutboxItem): Int {
            val batch = bind(SqliteOutboxStore.UPDATE_SQL, SqliteOutboxStore.updateArgs(item)) +
                ";\nSELECT changes();\n"
            val matched = scalar(batch)?.trim()?.toIntOrNull() ?: 0
            if (matched == 0) exec(bind(SqliteOutboxStore.INSERT_SQL, SqliteOutboxStore.insertArgs(item)))
            return matched
        }

        fun order(): List<String> = rows(SqliteOutboxStore.SELECT_ALL_SQL).map { it.first() }

        fun rowid(id: String): Long? =
            scalar("SELECT rowid FROM outbox WHERE id='${id.replace("'", "''")}'")?.trim()?.toLongOrNull()
    }

    private fun hasSqlite3Cli(): Boolean = runCatching {
        ProcessBuilder("sqlite3", "--version").start().waitFor() == 0
    }.getOrDefault(false)

    private fun cliStore(): Pair<CliStore, File>? {
        if (!hasSqlite3Cli()) return null
        val dir = Files.createTempDirectory("smush-outbox-order").toFile()
        return CliStore(File(dir, "outbox.db")) to dir
    }

    /** Ids deliberately sort reverse-lexicographically vs. enqueue order (A < C < B would hide bugs). */
    private fun item(id: String, key: String, createdAt: Long, status: String = "pending",
                     attempts: Int = 0, lastError: String? = null) = OutboxItem(
        id, "app-1", "srv-1", "dev-1", 1L, "orders.create", """{"n":$attempts}""", key, null,
        createdAt, attempts, 0L, status, lastError,
    )

    private val a get() = item("zzz-aaaa", "idem-aaa", 1_000L)
    private val b get() = item("mmm-bbbb", "idem-bbb", 1_000L)
    private val c get() = item("aaa-cccc", "idem-ccc", 1_000L)

    @Test fun writeAndReadSqlUseStableRowidOrdering() {
        assertTrue(SqliteOutboxStore.SELECT_ALL_SQL.endsWith("ORDER BY createdAt,rowid"))
        assertFalse(SqliteOutboxStore.SELECT_ALL_SQL.contains("ORDER BY createdAt,id"))
        assertTrue(SqliteOutboxStore.UPDATE_SQL.startsWith("UPDATE outbox SET "))
        assertTrue(SqliteOutboxStore.UPDATE_SQL.endsWith(" WHERE id=?"))
        assertFalse(SqliteOutboxStore.INSERT_SQL.contains("REPLACE", ignoreCase = true))
        assertTrue(SqliteOutboxStore.INSERT_SQL.startsWith("INSERT INTO outbox ("))
        // The 13 SET columns plus the WHERE id argument, and id plus those 13 for the insert.
        assertEquals(14, SqliteOutboxStore.updateArgs(a).size)
        assertEquals(14, SqliteOutboxStore.insertArgs(a).size)
        assertEquals(a.id, SqliteOutboxStore.insertArgs(a).first())
        assertEquals(a.id, SqliteOutboxStore.updateArgs(a).last())
    }

    @Test fun sameCreatedAtBurstReplaysInEnqueueOrder() {
        val (store, dir) = cliStore() ?: return
        try {
            store.create()
            listOf(a, b, c).forEach { store.put(it) }
            // UUID order (aaa, mmm, zzz) would be C, B, A; the old query returned exactly that.
            assertEquals(listOf("zzz-aaaa", "mmm-bbbb", "aaa-cccc"), store.order())
        } finally { dir.deleteRecursively() }
    }

    @Test fun statusUpdateOfMiddleItemKeepsItsQueuePosition() {
        val (store, dir) = cliStore() ?: return
        try {
            store.create()
            listOf(a, b, c).forEach { store.put(it) }
            val rowidBefore = store.rowid("mmm-bbbb")

            // The claim write flush does before sending (attempts/status/lastError churn).
            assertEquals(1, store.put(b.copy(status = "sending", attempts = 1, lastError = "delivery failed")))
            assertEquals(listOf("zzz-aaaa", "mmm-bbbb", "aaa-cccc"), store.order())
            assertEquals("put() must update in place, not delete+re-insert", rowidBefore, store.rowid("mmm-bbbb"))

            // And the settle/requeue writes afterwards keep it there too.
            store.put(b.copy(status = "sent", attempts = 1, lastError = null))
            store.put(a.copy(status = "failed", attempts = 8, lastError = "DENIED"))
            store.put(c.copy(status = "pending", attempts = 2, lastError = "delivery failed"))
            assertEquals(listOf("zzz-aaaa", "mmm-bbbb", "aaa-cccc"), store.order())
        } finally { dir.deleteRecursively() }
    }

    @Test fun matchedUpdateWithoutChangesDoesNotDuplicateOrReorder() {
        val (store, dir) = cliStore() ?: return
        try {
            store.create()
            store.put(a)
            assertEquals("identical rewrite must match the existing row", 1, store.put(a))
            assertEquals(listOf("zzz-aaaa"), store.order())
            assertEquals(1, store.scalar("SELECT COUNT(*) FROM outbox")?.trim()?.toInt() ?: 0)
        } finally { dir.deleteRecursively() }
    }

    @Test fun newerSameMillisecondAndLaterItemsAppendBehindOlderOnes() {
        val (store, dir) = cliStore() ?: return
        try {
            store.create()
            listOf(a, b, c).forEach { store.put(it) }
            val d = item("ddd-dddd", "idem-ddd", 1_000L) // same millisecond, enqueued last
            store.put(d)
            val e = item("eee-eeee", "idem-eee", 2_000L) // later createdAt, earliest id
            store.put(e)
            store.put(b.copy(status = "sent"))
            assertEquals(listOf("zzz-aaaa", "mmm-bbbb", "aaa-cccc", "ddd-dddd", "eee-eeee"), store.order())
        } finally { dir.deleteRecursively() }
    }
}
