package com.smush.app

import java.io.File
import java.nio.file.Files
import org.junit.Assert.*
import org.junit.Test

class SqliteOutboxStoreTest {
    private class CliSqliteExecutor(private val dbPath: File) : SqliteOutboxStore.SqliteExecutor {
        private var keepWal = false
        private var keepSyncFull = false

        private fun run(sql: String): List<String> {
            val prefix = buildString {
                if (keepSyncFull) append("PRAGMA synchronous=FULL;\n")
            }
            val proc = ProcessBuilder("sqlite3", "-batch", "-noheader", dbPath.absolutePath)
                .redirectErrorStream(true)
                .start()
            proc.outputStream.bufferedWriter().use { w ->
                w.write(prefix)
                w.write(sql)
                if (!sql.endsWith("\n")) w.write("\n")
            }
            val output = proc.inputStream.bufferedReader().readText()
            val code = proc.waitFor()
            check(code == 0) { "sqlite3 failed ($code): $output" }
            return output.lines().filter { it.isNotEmpty() }
        }

        override fun exec(sql: String) {
            if (sql.equals("PRAGMA synchronous=FULL", ignoreCase = true)) {
                keepSyncFull = true
            }
            if (sql.contains("journal_mode=WAL", ignoreCase = true)) {
                keepWal = true
            }
            run("$sql;")
        }

        override fun queryScalar(sql: String): String? = run("$sql;").firstOrNull()?.trim()
    }

    private fun hasSqlite3Cli(): Boolean = runCatching {
        ProcessBuilder("sqlite3", "--version").start().waitFor() == 0
    }.getOrDefault(false)

    @Test fun pragmaValuesAndMigrationContract() {
        val log = mutableListOf<String>()
        val recorder = object : SqliteOutboxStore.SqliteExecutor {
            override fun exec(sql: String) { log += sql }
            override fun queryScalar(sql: String): String {
                log += sql
                return when {
                    sql.startsWith("PRAGMA journal_mode", ignoreCase = true) -> "wal"
                    sql.equals("PRAGMA synchronous", ignoreCase = true) -> "2"
                    else -> ""
                }
            }
        }
        val (journal, sync) = SqliteOutboxStore.configurePragmas(recorder)
        assertEquals("wal", journal)
        assertEquals("2", sync)
        assertTrue(log.contains("PRAGMA journal_mode=WAL"))
        assertTrue(log.contains("PRAGMA synchronous=FULL"))

        log.clear()
        SqliteOutboxStore.upgradeSchema(recorder, 1, 2)
        assertTrue(log.any { it.contains("CREATE UNIQUE INDEX") && it.contains("(appId, idem)") })
    }

    @Test fun sqlite3ReadBackPragmasAndV1MigrationPreservesRowsAndEnforcesUniqueIndex() {
        if (!hasSqlite3Cli()) return
        val dir = Files.createTempDirectory("smush-outbox-sqlite-test").toFile()
        try {
            val dbFile = File(dir, "outbox.db")
            val exec = CliSqliteExecutor(dbFile)

            // Create v1 schema without the unique index and insert an existing row.
            exec.exec("CREATE TABLE outbox (id TEXT PRIMARY KEY, appId TEXT NOT NULL, serverId TEXT NOT NULL, accountId TEXT NOT NULL, generation INTEGER NOT NULL, operation TEXT NOT NULL, payload TEXT NOT NULL, idem TEXT NOT NULL, target TEXT, createdAt INTEGER NOT NULL, attempts INTEGER NOT NULL, nextAttemptAt INTEGER NOT NULL, status TEXT NOT NULL, lastError TEXT)")
            exec.exec("INSERT INTO outbox VALUES ('row-1','app-1','srv-1','dev-1',1,'jobs.submit','{}','idem-1',NULL,1000,0,0,'pending',NULL)")

            // Configure pragmas and run v1 -> v2 migration.
            val (journal, sync) = SqliteOutboxStore.configurePragmas(exec)
            assertEquals("wal", journal)
            assertEquals("2", sync)
            assertEquals("wal", exec.queryScalar("PRAGMA journal_mode"))
            assertEquals("2", exec.queryScalar("PRAGMA synchronous"))

            SqliteOutboxStore.upgradeSchema(exec, 1, 2)

            // Existing row is preserved.
            assertEquals("1", exec.queryScalar("SELECT COUNT(*) FROM outbox WHERE id = 'row-1'"))

            // Unique index on (appId, idem) rejects duplicate insert with a different id.
            val dupError = runCatching {
                exec.exec("INSERT INTO outbox VALUES ('row-2','app-1','srv-1','dev-1',1,'jobs.submit','{}','idem-1',NULL,2000,0,0,'pending',NULL)")
            }.exceptionOrNull()
            assertNotNull(dupError)
            assertTrue(dupError!!.message!!.contains("UNIQUE", ignoreCase = true))

            // Different appId with same idem succeeds.
            exec.exec("INSERT INTO outbox VALUES ('row-3','app-2','srv-1','dev-1',1,'jobs.submit','{}','idem-1',NULL,2000,0,0,'pending',NULL)")
            assertEquals("2", exec.queryScalar("SELECT COUNT(*) FROM outbox"))
        } finally {
            dir.deleteRecursively()
        }
    }
}
