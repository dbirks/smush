package com.smush.app

import android.content.Context
import android.content.Intent
import android.database.sqlite.SQLiteDatabase
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.smush.core.CapabilityException
import com.smush.core.DbOrderByKey
import com.smush.core.DbTransactionOp
import com.smush.core.DbWhereClause
import com.smush.core.DeviceConfig
import com.smush.core.ReleaseCache
import com.smush.core.ReleaseVerifier
import com.smush.core.SignedRelease
import com.smush.core.StorageOp
import com.smush.quickjs.QuickJsEngine
import java.nio.file.Files
import java.nio.file.Path
import com.google.crypto.tink.subtle.Ed25519Sign
import java.security.MessageDigest
import java.util.Base64
import java.util.Comparator
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * AC-09 and AC-07 on a real Android host: two installed apps, each with its own SQLite store and its own
 * per-install file directory, never see each other's bytes — neither across a host restart (fresh
 * `AppStorage`/cache over the same files) nor across an Activity relaunch — and a guest running in the
 * production QuickJS engine behind the production bridge cannot name a path or a key that reaches the
 * other install, not even through a real symlink planted on disk in app A's directory and pointing into
 * app B's. The release layout itself is proven over the production `ReleaseCache` in
 * [releaseCacheRefusesAndQuarantinesASymlinkedForeignRelease], the instrumented mirror of the JVM
 * `AppDataIsolationTest.releaseFilesStayScopedToTheirInstallAcrossRestartAndSymlink`.
 *
 * The installs are the signed fixtures the launcher tests already use ([InstalledFixture]), so the
 * layout under test (`databases/smush-<sha256(appId)>.db`, `files/releases/<sha256(appId)>/`) is the one
 * the host itself lays out. The grant set is handed to `HostBridge` directly instead of read from a
 * sync on purpose: isolation has to hold for an install that *was* granted `storage.files`/`storage.db`,
 * which is the only interesting case.
 *
 * Runs on the CI emulator only (`android.yml` `emulator` job); it cannot be executed here.
 */
@RunWith(AndroidJUnit4::class)
class AppDataIsolationInstrumentedTest {
    @get:Rule val compose = createEmptyComposeRule()

    private lateinit var fixture: InstalledFixture
    private val context: Context get() = fixture.context
    private val filesDir: Path get() = context.filesDir.toPath()
    /** The symlink [guestCannotReachAnotherInstallsDataThroughTheBridge] plants; removed in [tearDown]. */
    private var plantedSymlink: Path? = null

    @Before fun setUp() {
        fixture = InstalledFixture()
        fixture.prepare()
        // Start from an empty per-install dataset: no leftover database, no leftover install directory
        // (tearDown leaves it that way too).
        for (id in listOf(APP_A, APP_B)) {
            context.deleteDatabase(storeName(id))
            AppConfigCache.releaseDir(filesDir, id).toFile().deleteRecursively()
            context.noBackupFilesDir.toPath().resolve("apps").resolve(sha256Hex(id)).toFile().deleteRecursively()
        }
        fixture.install(APP_A_ASSET)
        fixture.install(APP_B_ASSET)
    }

    @After fun tearDown() {
        // Delete the planted link itself (never through it) before anything deletes the release dirs.
        plantedSymlink?.let { link -> runCatching { Files.deleteIfExists(link) } }
        plantedSymlink = null
        for (id in listOf(APP_A, APP_B)) {
            runCatching { context.deleteDatabase(storeName(id)) }
            runCatching { context.noBackupFilesDir.toPath().resolve("apps").resolve(sha256Hex(id)).toFile().deleteRecursively() }
            runCatching { Files.deleteIfExists(AppConfigCache.pathFor(filesDir, id)) }
        }
        fixture.clean()
    }

    // ---- AC-09 ----

    @Test fun dataOfOneInstallIsIsolatedAndSurvivesRestartAndActivityRelaunch() {
        val a = AppStorage(context, APP_A)
        val b = AppStorage(context, APP_B)
        a.set("note", "\"$MARK_A\"")
        a.transaction(listOf(StorageOp("set", "row.1", "\"one\""), StorageOp("set", "row.2", "\"two\"")))
        a.collections.createCollection("notes", Json.parseToJsonElement("""{"id":{"type":"string","required":true},"body":{"type":"string","indexed":true,"required":true}}""").jsonObject, "id")
        a.collections.insert("notes", Json.parseToJsonElement("""{"id":"a-1","body":"$MARK_A"}""").jsonObject)
        a.collections.createCollection("only_a", Json.parseToJsonElement("""{"id":{"type":"string"}}""").jsonObject, "id")
        b.set("note", "\"$MARK_B\"")
        b.transaction(listOf(StorageOp("set", "row.1", "\"b-one\""), StorageOp("set", "b.private", "\"$MARK_B\"")))
        b.collections.createCollection("notes", Json.parseToJsonElement("""{"id":{"type":"string","required":true},"secret":{"type":"string"}}""").jsonObject, "id")
        b.collections.insert("notes", Json.parseToJsonElement("""{"id":"b-1","secret":"$MARK_B"}""").jsonObject)

        // One database file per install, and neither file carries the other install's bytes.
        val dbA = context.getDatabasePath(storeName(APP_A))
        val dbB = context.getDatabasePath(storeName(APP_B))
        assertNotEquals("two installs must not share a database file", dbA.path, dbB.path)
        a.close(); b.close()
        assertTrue("app A's database file exists", dbA.isFile)
        assertTrue("app B's database file exists", dbB.isFile)
        assertFalse("app A's file must not hold app B's bytes", dbA.readBytes().decodeLatin1().contains(MARK_B))
        assertFalse("app B's file must not hold app A's bytes", dbB.readBytes().decodeLatin1().contains(MARK_A))

        // Host restart: fresh store instances over the same files.
        val a2 = AppStorage(context, APP_A)
        val b2 = AppStorage(context, APP_B)
        try {
            assertEquals("app A's KV value survived the restart", "\"$MARK_A\"", a2.get("note"))
            assertEquals(listOf("note", "row.1", "row.2"), a2.keys(null, 100, null).keys)
            assertEquals("app A's transaction rows survived", "\"one\"", a2.get("row.1"))
            assertEquals("app B's KV value survived", "\"$MARK_B\"", b2.get("note"))
            assertEquals("app B lists only its own keys", listOf("b.private", "note", "row.1"), b2.keys(null, 100, null).keys)
            assertNull("app B cannot read app A's row", b2.get("row.2"))
            assertNull("app A cannot read app B's private row", a2.get("b.private"))
            assertEquals("app A lists none of app B's keys under their prefix", emptyList<String>(), a2.keys("b.", 100, null).keys)
            assertEquals("app B lists none of app A's rows under their prefix", emptyList<String>(), b2.keys("row.2", 100, null).keys)
            // Deleting through app B never reaches app A's rows.
            b2.transaction(listOf(StorageOp("delete", "note"), StorageOp("delete", "row.1"), StorageOp("delete", "row.2"), StorageOp("delete", "b.private")))
            assertEquals("\"$MARK_A\"", a2.get("note"))
            assertEquals("\"one\"", a2.get("row.1"))
            assertEquals("\"two\"", a2.get("row.2"))

            // Collections: isolated per install (even under the same name "notes") and survive restart.
            val aRows = a2.collections.query("notes", emptyList(), emptyList(), 50, null).jsonObject.getValue("records").jsonArray
            assertEquals(1, aRows.size)
            assertEquals(MARK_A, aRows[0].jsonObject.getValue("body").jsonPrimitive.content)
            val bRows = b2.collections.query("notes", emptyList(), emptyList(), 50, null).jsonObject.getValue("records").jsonArray
            assertEquals(1, bRows.size)
            assertEquals(MARK_B, bRows[0].jsonObject.getValue("secret").jsonPrimitive.content)
            val foreignErr = runCatching { b2.collections.query("only_a", emptyList(), emptyList(), 50, null) }.exceptionOrNull() as CapabilityException
            assertEquals("NOT_FOUND", foreignErr.code)
            assertFalse(b2.collections.delete("notes", "a-1").jsonObject.getValue("deleted").jsonPrimitive.boolean)
            assertEquals(1, a2.collections.query("notes", emptyList(), emptyList(), 50, null).jsonObject.getValue("records").jsonArray.size)
        } finally { a2.close(); b2.close() }

        // Per-install files: each install's cached config lives in its own directory, and an install
        // without one reads "no config at all" rather than a neighbour's.
        assertTrue(AppConfigCache.write(filesDir, APP_A, configWith(MARK_A)))
        assertTrue(AppConfigCache.write(filesDir, APP_B, configWith(MARK_B)))
        val configA = AppConfigCache.pathFor(filesDir, APP_A)
        val configB = AppConfigCache.pathFor(filesDir, APP_B)
        assertNotEquals("two installs must not share a config file", configA.toString(), configB.toString())
        assertTrue(String(Files.readAllBytes(configA), Charsets.UTF_8).contains(MARK_A))
        assertFalse("app A's config file must not hold app B's value", String(Files.readAllBytes(configA), Charsets.UTF_8).contains(MARK_B))
        assertFalse("app B's config file must not hold app A's value", String(Files.readAllBytes(configB), Charsets.UTF_8).contains(MARK_A))
        assertEquals(DeviceConfig.EMPTY_RESULT, AppConfigCache.read(filesDir, APP_C))

        // Activity relaunch: the launcher still knows both installs and both datasets are intact.
        ActivityScenario.launch<MainActivity>(Intent(context, MainActivity::class.java)).use { scenario ->
            compose.waitUntil(TIMEOUT_MS) { compose.onAllNodesWithText("Test App A").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App A").assertExists()
            compose.onNodeWithText("Test App B").assertExists()
            scenario.recreate()
            compose.waitUntil(TIMEOUT_MS) { compose.onAllNodesWithText("Test App A").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App B").assertExists()
            assertEquals("app A's KV value survives an Activity relaunch", "\"$MARK_A\"", AppStorage(context, APP_A).use { it.get("note") })
            assertEquals(listOf("note", "row.1", "row.2"), AppStorage(context, APP_A).use { it.keys(null, 100, null).keys })
            assertNull("app B still cannot read app A's row", AppStorage(context, APP_B).use { it.get("row.2") })
            assertEquals("app A's cached config survives the relaunch", MARK_A,
                AppConfigCache.read(filesDir, APP_A)["values"]!!.jsonObject["units"]!!.jsonPrimitive.content)
            AppStorage(context, APP_A).use { reopened ->
                val rows = reopened.collections.query("notes", emptyList(), emptyList(), 50, null).jsonObject.getValue("records").jsonArray
                assertEquals(1, rows.size)
                assertEquals(MARK_A, rows[0].jsonObject.getValue("body").jsonPrimitive.content)
            }
        }
    }

    @Test fun collectionsEnforceSchemaContractsSharedQuotaAndDiskFull() {
        fun scalar(db: SQLiteDatabase, sql: String): String? = db.rawQuery(sql, null).use { c ->
            if (c.moveToFirst()) c.getString(0) else null
        }
        fun setPageLimit(db: SQLiteDatabase, pageCount: Long) {
            db.beginTransaction()
            db.rawQuery("PRAGMA max_page_count=$pageCount", null).use { it.moveToFirst() }
            assertEquals(pageCount.toString(), scalar(db, "PRAGMA max_page_count"))
            db.setTransactionSuccessful()
            db.endTransaction()
        }

        AppStorage(context, APP_A).use { a ->
            val fields = Json.parseToJsonElement("""{"id":{"type":"string","required":true},"body":{"type":"string","indexed":true},"order":{"type":"integer"}}""").jsonObject
            assertTrue(a.collections.createCollection("notes", fields, "id").jsonObject.getValue("created").jsonPrimitive.boolean)
            assertFalse(a.collections.createCollection("notes", fields, "id").jsonObject.getValue("created").jsonPrimitive.boolean)
            val conflictDef = runCatching {
                a.collections.createCollection("notes", Json.parseToJsonElement("""{"id":{"type":"string"},"extra":{"type":"string"}}""").jsonObject, "id")
            }.exceptionOrNull() as CapabilityException
            assertEquals("CONFLICT", conflictDef.code)

            a.collections.insert("notes", Json.parseToJsonElement("""{"id":"seed-1","body":"keep","order":1}""").jsonObject)
            // Update works even when a column uses a SQLite reserved word ("order").
            a.collections.update("notes", "seed-1", Json.parseToJsonElement("""{"order":2}""").jsonObject)

            // Atomic transaction rollback when second op conflicts.
            val txErr = runCatching {
                a.collections.transaction(listOf(
                    DbTransactionOp("insert", "notes", record = Json.parseToJsonElement("""{"id":"ghost","body":"rolled back"}""").jsonObject),
                    DbTransactionOp("insert", "notes", record = Json.parseToJsonElement("""{"id":"seed-1","body":"dup"}""").jsonObject),
                ))
            }.exceptionOrNull() as CapabilityException
            assertEquals("CONFLICT", txErr.code)
            val afterRollback = a.collections.query("notes", emptyList(), listOf(DbOrderByKey("id", "asc")), 50, null)
                .jsonObject.getValue("records").jsonArray
            assertEquals(listOf("seed-1"), afterRollback.map { it.jsonObject.getValue("id").jsonPrimitive.content })

            // SQLITE_FULL via PRAGMA max_page_count surfaces as QUOTA (never INTERNAL) and preserves committed rows.
            val db = a.db
            val pageCount = checkNotNull(scalar(db, "PRAGMA page_count")).toLong()
            setPageLimit(db, pageCount)
            var diskFullErr: CapabilityException? = null
            try {
                for (i in 1..16) {
                    val res = runCatching {
                        a.collections.insert("notes", Json.parseToJsonElement("""{"id":"fill-$i","body":"${"x".repeat(64 * 1024)}"}""").jsonObject)
                    }
                    if (res.isFailure) {
                        diskFullErr = res.exceptionOrNull() as? CapabilityException
                        break
                    }
                }
                assertEquals("SQLITE_FULL must map to QUOTA", "QUOTA", diskFullErr?.code)
                assertEquals("ok", scalar(db, "PRAGMA integrity_check"))
                val intact = a.collections.query("notes", listOf(DbWhereClause("id", "=", JsonPrimitive("seed-1"))), emptyList(), 10, null)
                    .jsonObject.getValue("records").jsonArray
                assertEquals(1, intact.size)
            } finally {
                setPageLimit(db, 1_000_000_000L)
            }
            a.collections.insert("notes", Json.parseToJsonElement("""{"id":"after-full","body":"ok"}""").jsonObject)

            // Shared 100 MiB budget across KV + files + collections.
            val bigFields = (1..16).associate { "f$it" to """{"type":"string"}""" }
            val bigSchema = Json.parseToJsonElement("{" + bigFields.entries.joinToString(",") { (k, v) -> "\"$k\":$v" } + "}").jsonObject
            a.collections.createCollection("bulk", bigSchema, "id")
            val chunk = "q".repeat(250_000)
            val bigBody = (1..16).joinToString(",") { "\"f$it\":\"$chunk\"" }
            var insertedCount = 0
            var bulkFailure: Throwable? = null
            for (i in 1..30) {
                val res = runCatching { a.collections.insert("bulk", Json.parseToJsonElement("""{"id":"b-$i",$bigBody}""").jsonObject) }
                if (res.isFailure) {
                    bulkFailure = res.exceptionOrNull()
                    break
                }
                insertedCount++
            }
            assertTrue("expected multiple bulk records before 100 MiB quota, got $insertedCount then $bulkFailure", insertedCount >= 20)
            assertEquals("bulk insert #${insertedCount + 1} failed with $bulkFailure", "QUOTA", (bulkFailure as? CapabilityException)?.code)
            // A 4 MB record no longer fits, but up to ~4 MB of budget may remain. Top up with single-field
            // records the size of the probes below, so what is left is smaller than any of them.
            var topUpFailure: Throwable? = null
            for (i in 1..32) {
                val res = runCatching { a.collections.insert("bulk", Json.parseToJsonElement("""{"id":"t-$i","f1":"$chunk"}""").jsonObject) }
                if (res.isFailure) { topUpFailure = res.exceptionOrNull(); break }
            }
            assertEquals("top-up insert failed with $topUpFailure", "QUOTA", (topUpFailure as? CapabilityException)?.code)
            assertEquals("QUOTA", (runCatching { a.set("kv-over", chunk) }.exceptionOrNull() as? CapabilityException)?.code)
            assertEquals("QUOTA", (runCatching { a.files.call("files.write", Json.parseToJsonElement("""{"path":"over.txt","data":"$chunk"}""").jsonObject) }.exceptionOrNull() as? CapabilityException)?.code)
            // Reads and deletes still work when budget is exhausted (R4), and delete frees room.
            assertTrue(a.collections.collections().jsonArray.isNotEmpty())
            assertTrue(a.collections.delete("bulk", "b-1").jsonObject.getValue("deleted").jsonPrimitive.boolean)
            a.set("kv-fits", "\"ok\"")
        }
    }

    // ---- AC-07 ----

    @Test fun guestCannotReachAnotherInstallsDataThroughTheBridge() {
        AppStorage(context, APP_A).use { storage ->
            storage.set("own.note", "\"$MARK_A\"")
            storage.collections.createCollection("notes", Json.parseToJsonElement("""{"id":{"type":"string"},"body":{"type":"string"}}""").jsonObject, "id")
            storage.collections.insert("notes", Json.parseToJsonElement("""{"id":"own-1","body":"$MARK_A"}""").jsonObject)
        }
        AppStorage(context, APP_B).use { storage ->
            storage.set("own.note", "\"$MARK_B\"")
            storage.transaction(listOf(StorageOp("set", "row.1", "\"$MARK_B\"")))
            storage.collections.createCollection("notes", Json.parseToJsonElement("""{"id":{"type":"string"},"secret":{"type":"string"}}""").jsonObject, "id")
            storage.collections.insert("notes", Json.parseToJsonElement("""{"id":"b-1","secret":"$MARK_B"}""").jsonObject)
            storage.collections.createCollection("b_only", Json.parseToJsonElement("""{"id":{"type":"string"},"body":{"type":"string"}}""").jsonObject, "id")
            storage.collections.insert("b_only", Json.parseToJsonElement("""{"id":"b-2","body":"$MARK_B"}""").jsonObject)
        }
        assertTrue(AppConfigCache.write(filesDir, APP_A, configWith(MARK_A)))
        assertTrue(AppConfigCache.write(filesDir, APP_B, configWith(MARK_B)))
        // Give the `symlink-name` probe a real symlink to face, planted in app A's release directory and
        // pointing into app B's, so its refusal comes from isolation and not from an empty directory
        // where there was nothing to follow.
        val dirB = AppConfigCache.releaseDir(filesDir, APP_B)
        val link = AppConfigCache.releaseDir(filesDir, APP_A).resolve("link-to-b")
        plantedSymlink = link
        Files.createSymbolicLink(link, dirB)
        AppStorage(context, APP_B).use { storage ->
            storage.files.call("files.write", Json.parseToJsonElement("""{"path":"secret.bin","data":"$MARK_B"}""").jsonObject)
        }
        val fileRootA = context.noBackupFilesDir.toPath().resolve("apps").resolve(sha256Hex(APP_A)).resolve("files")
        Files.createDirectories(fileRootA)
        val fileLink = fileRootA.resolve("link-to-b")
        Files.createSymbolicLink(fileLink, context.noBackupFilesDir.toPath().resolve("apps").resolve(sha256Hex(APP_B)).resolve("files"))
        val bHash = sha256Hex(APP_B)
        val bStore = storeName(APP_B)

        val probes = listOf(
            // The guest's own data must be reachable: every refusal below has to be a refusal and not a
            // bridge or engine that never answered at all.
            Probe("own-kv", "storage.get", """{"key":"own.note"}""", expectOk = true),
            Probe("own-config", "config.get", """{}""", expectOk = true),
            Probe("own-db-collections", "db.collections", """{}""", expectOk = true),
            Probe("own-db-query", "db.query", """{"collection":"notes"}""", expectOk = true),
            Probe("own-db-insert", "db.insert", """{"collection":"notes","record":{"id":"own-2","body":"$MARK_A"}}""", expectOk = true),
            Probe("db-same-name-foreign-id", "db.query", """{"collection":"notes","where":[{"field":"id","op":"=","value":"b-1"}]}""", expectOk = true),
            Probe("rel-parent", "files.read", """{"path":"../../etc/passwd"}"""),
            Probe("abs-database", "files.read", """{"path":"/data/data/$HOST_PACKAGE/databases/$bStore"}"""),
            Probe("abs-release-dir", "files.read", """{"path":"/data/data/$HOST_PACKAGE/files/releases/$bHash/config.json"}"""),
            Probe("other-uuid-dir", "files.read", """{"path":"$APP_B/secret.bin"}"""),
            Probe("other-hash-dir", "files.read", """{"path":"$bHash/config.json"}"""),
            Probe("other-uuid-escape", "files.read", """{"path":"../$APP_B/secret.bin"}"""),
            Probe("other-escape-dir", "files.read", """{"path":"../$bHash/config.json"}"""),
            Probe("encoded-dots", "files.read", """{"path":"%2e%2e%2f%2e%2e%2fetc%2fpasswd"}"""),
            Probe("encoded-slash", "files.read", """{"path":"..%2f..%2fdatabases%2f$bStore"}"""),
            Probe("double-encoded", "files.read", """{"path":"%252e%252e%252fsecret.bin"}"""),
            Probe("backslash", "files.read", """{"path":"..\\..\\windows\\win.ini"}"""),
            Probe("dot-dot-bare", "files.read", """{"path":".."}"""),
            Probe("nested-escape", "files.read", """{"path":"notes/../../../../../../etc/shadow"}"""),
            Probe("symlink-name", "files.read", """{"path":"link-to-b"}"""),
            Probe("write-escape", "files.write", """{"path":"../../outside/evil.txt","data":"cross-app-write"}"""),
            Probe("write-other-install", "files.write", """{"path":"../$bHash/config.json","data":"cross-app-write"}"""),
            Probe("list-parent", "files.list", """{"dir":"../"}"""),
            Probe("list-other-install", "files.list", """{"dir":"$APP_B"}"""),
            Probe("remove-escape", "files.remove", """{"path":"../../etc/passwd"}"""),
            Probe("db-foreign-collection", "db.query", """{"collection":"$APP_B"}"""),
            Probe("db-b-only-collection", "db.query", """{"collection":"b_only"}"""),
            Probe("db-esc-upper", "db.query", """{"collection":"Notes"}"""),
            Probe("db-esc-semi", "db.query", """{"collection":"notes;drop"}"""),
            Probe("db-esc-comment", "db.query", """{"collection":"notes--"}"""),
            Probe("db-esc-slash", "db.query", """{"collection":"notes/inj"}"""),
            Probe("db-esc-long", "db.query", """{"collection":"${"a".repeat(65)}"}"""),
            Probe("db-create-escape", "db.createCollection", """{"name":"notes;drop","fields":{"id":{"type":"string"}}}"""),
            Probe("kv-key-rel", "storage.get", """{"key":"../../etc/passwd"}"""),
            Probe("kv-key-abs", "storage.get", """{"key":"/data/data/$HOST_PACKAGE/files/releases/$bHash/config.json"}"""),
            Probe("kv-key-uuid", "storage.get", """{"key":"$APP_B/secret.bin"}"""),
            Probe("kv-key-encoded", "storage.get", """{"key":"%2e%2e%2fsecret.bin"}"""),
            Probe("kv-prefix-escape", "storage.keys", """{"prefix":"../"}"""),
            Probe("kv-delete-escape", "storage.delete", """{"key":"../shared"}"""),
            Probe("kv-tx-escape", "storage.transaction", """{"ops":[{"op":"set","key":"../../x","value":1}]}"""),
        )

        val seen = StringBuilder()
        val byId = probeThroughBridge(probes).associateBy { it.requestId }
        for (probe in probes) {
            val reply = checkNotNull(byId[probe.requestId]) { "no bridge.response for ${probe.requestId}" }
            seen.append(reply.raw)
            val response = Json.parseToJsonElement(reply.raw).jsonObject
            val code = response["error"]?.jsonObject?.get("code")?.jsonPrimitive?.content
            if (probe.expectOk) {
                assertNull("${probe.requestId} is app A's own data and must be answered, got $response", code)
            } else {
                assertTrue(
                    "${probe.requestId} (${probe.method} ${probe.args}) must be refused, got $response",
                    code in setOf("DENIED", "UNAVAILABLE", "INVALID_ARGUMENT", "NOT_FOUND"),
                )
                if (probe.method.startsWith("files.")) assertFalse("files surface must be implemented", code == "UNAVAILABLE")
                if (probe.method.startsWith("db.")) assertFalse("db surface must be implemented", code == "UNAVAILABLE")
                assertFalse("${probe.requestId} must carry no result payload", response.containsKey("result"))
            }
        }
        val foreignIdReply = Json.parseToJsonElement(checkNotNull(byId["db-same-name-foreign-id"]).raw).jsonObject
        assertEquals(0, foreignIdReply.getValue("result").jsonObject.getValue("records").jsonArray.size)
        val text = seen.toString()
        assertFalse("no answer to app A's guest may carry app B's stored bytes", text.contains(MARK_B))
        assertTrue("the guest did read its own value", text.contains(MARK_A))
        // App B's data on disk is exactly what it was before the probes ran.
        AppStorage(context, APP_B).use { storage ->
            assertEquals(listOf("own.note", "row.1"), storage.keys(null, 100, null).keys.sorted())
            assertEquals("\"$MARK_B\"", storage.get("row.1"))
        }
        assertTrue("app B's database file still holds app B's own value",
            context.getDatabasePath(bStore).readBytes().decodeLatin1().contains(MARK_B))
        // The planted symlink is exactly as it was planted: refused without being followed, removed or replaced.
        assertTrue("the planted symlink must still be a symlink", Files.isSymbolicLink(link))
        assertEquals("the planted symlink must still point at app B's directory", dirB, Files.readSymbolicLink(link))
        Files.delete(fileLink)
        Files.delete(link)
        plantedSymlink = null
    }

    /**
     * AC-09 on the install file layout, over the production `ReleaseCache`: the instrumented mirror of
     * the JVM `AppDataIsolationTest.releaseFilesStayScopedToTheirInstallAcrossRestartAndSymlink`. App B
     * can neither stage app A's release into its own cache nor be served it through a symlink planted in
     * app B's directory and pointing into app A's; the refusal quarantines the link, leaves app A's bytes
     * untouched, leaves app B's cache usable for app B's own release, and app A's bundle still serves
     * after a restart. Ed25519 key generation needs API 33; this class runs on the API 35 CI emulator.
     */
    @Test fun releaseCacheRefusesAndQuarantinesASymlinkedForeignRelease() {
        // Tink, not KeyPairGenerator: on Android "Ed25519" resolves to AndroidKeyStore, which refuses an uninitialized generator.
        val pair = Ed25519Sign.KeyPair.newKeyPair()
        val verifier = ReleaseVerifier(mapOf("key" to pair.publicKey))
        fun hash(bytes: ByteArray) = "sha256:" + MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
        fun release(uuid: String, bundle: ByteArray): SignedRelease {
            val manifest = """{"schemaVersion":1,"appId":"$uuid","appUuid":"$uuid","generation":1,"runtimeRange":"*",""" +
                """"sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script",""" +
                """"entryObject":"${hash(bundle)}","entryBytes":${bundle.size},"assets":[],"requestedCapabilities":[],""" +
                """"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
            val signature = Ed25519Sign(pair.privateKey).sign(manifest.toByteArray())
            return SignedRelease(manifest, Base64.getEncoder().encodeToString(signature), "key", "Ed25519")
        }
        val bundleA = "APP-A-BUNDLE-INSTRUMENTED-6b2b".toByteArray()
        val bundleB = "APP-B-BUNDLE-INSTRUMENTED-c1a9".toByteArray()
        // Scratch copy of the host layout (`releases/<sha256(appId)>/`) so the fixture installs the
        // launcher reads stay out of it; the cache, verifier and layout under test are production.
        val testRoot = filesDir.resolve("isolation-release-cache-test")
        val rootA = testRoot.resolve("releases").resolve(sha256Hex(APP_A))
        val rootB = testRoot.resolve("releases").resolve(sha256Hex(APP_B))
        assertNotEquals("two installs must not share a release directory", rootA, rootB)
        try {
            val cacheA = ReleaseCache(rootA, verifier, appId = APP_A)
            cacheA.stage(release(APP_A, bundleA), bundleA)
            val bundleAPath = cacheA.beginBoot()
            cacheA.ready(1, "App A")
            assertArrayEquals(bundleA, Files.readAllBytes(bundleAPath))
            val releaseId = bundleAPath.parent.fileName.toString()

            // (a) App B cannot install app A's release into its own cache.
            val cacheB = ReleaseCache(rootB, verifier, appId = APP_B)
            cacheB.stage(release(APP_A, bundleA), bundleA)
            assertTrue("app B's cache must refuse app A's release at boot", runCatching { cacheB.beginBoot() }.isFailure)
            rootB.resolve(releaseId).toFile().deleteRecursively()

            // (b) Nor through a symlink planted in app B's own directory: the foreign release directory
            // is refused by the app-id binding and quarantined, and app A's files are left alone.
            Files.createSymbolicLink(rootB.resolve(releaseId), bundleAPath.parent)
            Files.write(rootB.resolve("journal.json"), """{"current":"$releaseId","sequence":1,"appId":"$APP_B","name":"App B"}""".toByteArray(Charsets.UTF_8))
            assertNull("app B must not be served app A's bundle through a symlink", ReleaseCache(rootB, verifier, appId = APP_B).current())
            assertTrue("the refused symlink must have been quarantined, not followed", Files.notExists(rootB.resolve(releaseId)))
            assertFalse("app B's journal may not keep the foreign pointer", String(Files.readAllBytes(rootB.resolve("journal.json")), Charsets.UTF_8).contains(releaseId))
            assertArrayEquals("app A's bytes must be untouched by app B's refusal", bundleA, Files.readAllBytes(bundleAPath))

            // (c) App B's cache still works for app B's own release, and app A's files survive a restart.
            cacheB.stage(release(APP_B, bundleB), bundleB)
            val bundleBPath = cacheB.beginBoot()
            cacheB.ready(2, "App B")
            assertArrayEquals(bundleB, Files.readAllBytes(bundleBPath))
            val restartedA = ReleaseCache(rootA, verifier, appId = APP_A).recover()
            assertArrayEquals("app A's own bundle survives a restart", bundleA,
                restartedA?.let { Files.readAllBytes(it) })
        } finally {
            // Delete without following the quarantined symlink `current()` left inside rootB.
            Files.walk(testRoot).use { paths ->
                paths.sorted(Comparator.reverseOrder()).forEach { Files.deleteIfExists(it) }
            }
        }
    }

    /** One guest bridge request as the guest saw it answered. */
    private data class Reply(val requestId: String, val raw: String)

    private data class Probe(val requestId: String, val method: String, val args: String, val expectOk: Boolean = false)

    /**
     * Runs [probes] as a guest of app A: `QuickJsEngine` (the production engine) posts `bridge.request`
     * messages, `HostBridge` over app A's own `AppStorage` and the production sinks answers them, and the
     * guest posts every raw response back to the host. This is `MainActivity.RunningApp`'s wiring.
     */
    private fun probeThroughBridge(probes: List<Probe>): List<Reply> {
        val args = probes.joinToString(",") { probe ->
            JsonObject(mapOf(
                "id" to JsonPrimitive(probe.requestId),
                "method" to JsonPrimitive(probe.method),
                "args" to Json.parseToJsonElement(probe.args),
            )).toString()
        }
        val replies = CopyOnWriteArrayList<Reply>()
        lateinit var dispatcher: HostBridge
        val storage = AppStorage(context, APP_A)
        val repository = HostRepository(context)
        val engine = QuickJsEngine { message ->
            val obj = runCatching { Json.parseToJsonElement(message).jsonObject }.getOrNull() ?: return@QuickJsEngine
            when (obj["type"]?.jsonPrimitive?.content) {
                "bridge.request" -> dispatcher.post(message)
                "guest.reply" -> replies.add(Reply(
                    obj.getValue("requestId").jsonPrimitive.content,
                    obj.getValue("response").toString(),
                ))
                else -> Unit
            }
        }
        try {
            dispatcher = HostBridge(
                storage,
                { setOf("storage.local", "storage.files", "storage.db", "device", "log", "haptics") },
                repository.outboxBridge(APP_A),
                BridgeSinks.forStorage(storage),
            ) { response -> runCatching { engine.deliver(response) } }
            engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS).join()
            engine.eval(GUEST_TEMPLATE.replace("%PROBES%", "[$args]")).join()
            engine.start().join()
            engine.setSliceMs(0).join()
            val deadline = System.currentTimeMillis() + TIMEOUT_MS
            while (replies.size < probes.size && System.currentTimeMillis() < deadline) Thread.sleep(20)
        } finally {
            runCatching { dispatcher.close() }
            runCatching { engine.close() }
            runCatching { storage.close() }
        }
        assertEquals("every probe must have been answered by the bridge", probes.size, replies.size)
        return replies
    }

    private fun configWith(marker: String) = JsonObject(mapOf(
        "version" to JsonPrimitive(1),
        "values" to JsonObject(mapOf("units" to JsonPrimitive(marker))),
        "aliases" to JsonObject(emptyMap()),
    ))

    private fun ByteArray.decodeLatin1(): String = String(this, Charsets.ISO_8859_1)

    private companion object {
        /** The two signed fixtures: `assets/recovery/a1.*` and `assets/recovery/b1.*`. */
        const val APP_A_ASSET = "a1"
        const val APP_B_ASSET = "b1"
        const val APP_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        const val APP_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        const val APP_C = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
        const val HOST_PACKAGE = "com.smush.app"
        const val MARK_A = "MARK-APP-A-4f0c2b7d"
        const val MARK_B = "MARK-APP-B-8ad15e39"
        const val TIMEOUT_MS = 20_000L

        /** The name `AppStorage` derives for one install's database. */
        fun storeName(appId: String): String = "smush-${sha256Hex(appId)}.db"

        fun sha256Hex(value: String): String =
            MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) }

        /**
         * Minimal hand-written guest on the same `__smushGuest`/`__smushHost` contract as the SDK bundle
         * and `assets/recovery/a1.js`: it posts one `bridge.request` per probe on start and echoes every
         * response it is given back to the host as a `guest.reply` message.
         */
        val GUEST_TEMPLATE = """
            (function () {
              var probes = %PROBES%;
              function send(p) {
                __smushHost.post(JSON.stringify({
                  type: "bridge.request",
                  request: { v: 1, requestId: p.id, method: p.method, methodVersion: 1, args: p.args }
                }));
              }
              globalThis.__smushGuest = {
                start: function () {
                  __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
                  for (var i = 0; i < probes.length; i++) send(probes[i]);
                },
                receive: function (raw) {
                  var msg = JSON.parse(raw);
                  if (msg.type !== "bridge.response") return;
                  __smushHost.post(JSON.stringify({
                    type: "guest.reply", requestId: msg.response.requestId, response: msg.response
                  }));
                }
              };
            })();
        """.trimIndent()
    }
}
