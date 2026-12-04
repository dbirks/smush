package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.Signature
import java.util.Base64
import java.util.Comparator
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * AC-09 (per-app local data isolated and surviving restart) and AC-07 (no cross-app reads) on the two
 * seams the `core` module owns:
 *
 *  - guest capability dispatch — one [CapabilityBroker] per install over that install's own store,
 *    reached through the production [BridgeDispatcher] the QuickJS guest posts to, and
 *  - the on-disk install layout — one [ReleaseCache] directory per install, bound to its app id.
 *
 * `AppStorage` is the app module's SQLite-backed store and needs an Android `Context`, so its own
 * isolation and restart survival are proven instrumented
 * (`clients/android/app/src/androidTest/kotlin/com/smush/app/AppDataIsolationInstrumentedTest.kt`).
 * The store used here is a file-backed [KeyValueStorage] with the same per-install naming discipline
 * (`smush-<sha256(appId)>.*`), so a fresh instance over the same path really is the same install
 * after a restart, and the two installs really do not share a file.
 */
class AppDataIsolationTest {

    /**
     * Per-install persistent key/value store over one file: the JVM stand-in for `AppStorage`'s
     * database. Same contract (`get`/`set`/`delete`, sorted `keys` paging, atomic `transaction`), same
     * one-file-per-install layout, and the file is replaced atomically so a restart sees either the
     * whole store or its previous content.
     */
    private class FileStore(root: Path, appId: String) : KeyValueStorage {
        private val file = root.resolve("smush-" + sha256Hex(appId) + ".json")
        private val values = LinkedHashMap<String, String>()

        init {
            Files.createDirectories(root)
            if (Files.exists(file)) {
                for ((key, value) in Json.parseToJsonElement(Files.readString(file)).jsonObject) {
                    values[key] = value.jsonPrimitive.content
                }
            }
        }

        override fun get(key: String): String? = synchronized(values) { values[key] }

        override fun set(key: String, value: String) = synchronized(values) { values[key] = value; flush() }

        override fun delete(key: String) = synchronized(values) { if (values.remove(key) != null) flush() }

        override fun keys(prefix: String?, limit: Int, cursor: String?): StoragePage = synchronized(values) {
            val matching = values.keys
                .filter { (prefix == null || it.startsWith(prefix)) && (cursor == null || it > cursor) }
                .sorted()
            val page = matching.take(limit)
            val truncated = matching.size > page.size
            StoragePage(page, truncated, if (truncated) page.lastOrNull() else null)
        }

        override fun transaction(ops: List<StorageOp>) = synchronized(values) {
            applyStorageTransaction(this, ops)
            flush()
        }

        /** One file per install, named after the install: what `AppStorage` does with its database. */
        fun path(): Path = file

        /** Values are stored as the canonical JSON text the broker handed us, exactly like AppStorage. */
        private fun flush() {
            val text = JsonObject(values.entries.associate { (key, value) -> key to JsonPrimitive(value) }).toString()
            val temp = Files.createTempFile(file.parent, ".store-", ".tmp")
            Files.writeString(temp, text)
            Files.move(temp, file, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE)
        }

        /** Keys currently on disk, read straight from the file: what a restart starts from. */
        fun persistedKeys(): List<String> =
            if (Files.exists(file)) Json.parseToJsonElement(Files.readString(file)).jsonObject.keys.sorted() else emptyList()

        fun bytes(): String = if (Files.exists(file)) Files.readString(file) else ""
    }

    private val root = Files.createTempDirectory("smush-iso-core")
    private val appA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
    private val appB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

    /** Bytes only app B ever holds; nothing app A sees may contain them. */
    private val secretB = "app-b-private-marker"

    private val responses = LinkedBlockingQueue<String>()

    private fun info() = JsonObject(
        mapOf(
            "platform" to JsonPrimitive("android"), "screenClass" to JsonPrimitive("compact"),
            "runtimeVersion" to JsonPrimitive("1.0.0"), "sdkVersion" to JsonPrimitive("1.0.0"),
            "locale" to JsonPrimitive("en-US"),
        ),
    )

    /** The seam a guest uses: one dispatcher, one broker, one install's own store. */
    private fun guest(grants: Set<String>, store: KeyValueStorage, files: AppFileStorage? = null) = BridgeDispatcher(
        { CapabilityBroker(store, grants, { info() }, files = files) },
    ) { responses.add(it) }

    private fun call(dispatcher: BridgeDispatcher, method: String, argsJson: String, requestId: String): Pair<JsonObject, String> {
        dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"$requestId","method":"$method","methodVersion":1,"args":$argsJson}}""")
        val raw = responses.poll(5, TimeUnit.SECONDS) ?: throw AssertionError("no bridge.response for $requestId")
        return Json.parseToJsonElement(raw).jsonObject.getValue("response").jsonObject to raw
    }

    private fun result(method: String, argsJson: String, requestId: String, dispatcher: BridgeDispatcher): JsonObject =
        call(dispatcher, method, argsJson, requestId).first.getValue("result").jsonObject

    private fun JsonObject.code(): String? = this["error"]?.jsonObject?.get("code")?.jsonPrimitive?.contentOrNull

    private fun json(value: String): String = Json.encodeToString(JsonElement.serializer(), JsonPrimitive(value))

    /**
     * Deletes the temp dir every test was handed. Deleted without following symbolic links
     * (`java.nio.file.Files.walk` default), because the symlink-quarantine test leaves a quarantined
     * symlink inside `root` pointing at a directory inside `root` as well.
     */
    @After fun deleteTempRoot() {
        if (!Files.exists(root)) return
        Files.walk(root).use { paths ->
            paths.sorted(Comparator.reverseOrder()).forEach { Files.deleteIfExists(it) }
        }
    }

    @Test fun perInstallDataIsIsolatedAndSurvivesAHostRestart() {
        val storeA = FileStore(root, appA)
        val storeB = FileStore(root, appB)
        assertFalse("two installs must not share a store file", storeA.path() == storeB.path())

        val a = guest(setOf("storage.local"), storeA)
        val aResult = result("storage.set", """{"key":"note","value":{"text":"written by app A"}}""", "a-set", a)
        assertTrue(aResult.getValue("applied").jsonPrimitive.boolean)
        result("storage.transaction", """{"ops":[{"op":"set","key":"row.1","value":1},{"op":"set","key":"row.2","value":"two"}]}""", "a-tx", a)
        storeB.set("only.b", json(secretB))

        val b = guest(setOf("storage.local"), storeB)
        assertFalse("app B must not resolve one of app A's keys",
            result("storage.get", """{"key":"note"}""", "b-get", b).getValue("found").jsonPrimitive.boolean)
        assertEquals("app B lists only its own keys", listOf("only.b"),
            result("storage.keys", """{}""", "b-keys", b).getValue("keys").jsonArray.map { it.jsonPrimitive.content })
        assertEquals("app A lists only its own keys", listOf("note", "row.1", "row.2"),
            result("storage.keys", """{}""", "a-keys", a).getValue("keys").jsonArray.map { it.jsonPrimitive.content })
        assertFalse("app A's store file must not hold app B's secret", storeA.bytes().contains(secretB))
        assertFalse("app B's store file must not hold app A's value", storeB.bytes().contains("written by app A"))

        // Host restart: fresh stores over the same files, fresh dispatchers and fresh brokers.
        a.close(); b.close()
        val a2 = guest(setOf("storage.local"), FileStore(root, appA))
        val b2 = guest(setOf("storage.local"), FileStore(root, appB))
        val note = result("storage.get", """{"key":"note"}""", "a-reopen", a2)
        assertTrue("app A's KV value survived the restart", note.getValue("found").jsonPrimitive.boolean)
        assertEquals("written by app A", note.getValue("value").jsonObject.getValue("text").jsonPrimitive.content)
        assertEquals("app A's transaction rows survived the restart", listOf("row.1", "row.2"),
            result("storage.keys", """{"prefix":"row."}""", "a-reopen-keys", a2).getValue("keys").jsonArray.map { it.jsonPrimitive.content })
        assertFalse("a restart must not make another install's data readable",
            result("storage.get", """{"key":"note"}""", "b-reopen", b2).getValue("found").jsonPrimitive.boolean)
        assertEquals("app B's own value survived too", secretB,
            result("storage.get", """{"key":"only.b"}""", "b-reown", b2).getValue("value").jsonPrimitive.content)
        a2.close(); b2.close()
    }

    /**
     * Every escaping path or key a guest can name is refused, and no refusal ever carries bytes that
     * belong to another install. Files use the app-scoped sandbox; on the KV surface a path is
     * simply not a legal key.
     */
    @Test fun escapingGuestPathsAreRefusedAndNeverLeakAnotherInstall() {
        val storeA = FileStore(root, appA)
        val storeB = FileStore(root, appB)
        storeB.set("smash-bro", json(secretB))
        val bHash = sha256Hex(appB)
        val escapes = listOf(
            "../../etc/passwd",
            "/data/data/com.smush.app/files/releases/$bHash/config.json",
            "../$appB/secret.bin",
            "notes/../../../etc/passwd",
            "%2e%2e%2f%2e%2e%2fetc%2fpasswd",
            "..%2f..%2fsecret.bin",
            "....//....//etc/passwd",
            ".\\..\\..\\windows\\win.ini",
            "release/../../current",
        )
        // On the KV surface only arguments that actually carry a separator or an encoding can try to
        // become a path; `link-then-escape` is a legal key and is asserted separately below.
        val escapingKeys = escapes.filter { '/' in it || '\\' in it || '%' in it }
        val granted = guest(setOf("storage.local", "storage.files", "storage.db", "device", "log", "haptics"), storeA, JvmFileStorage(root, appA))
        val ungranted = guest(setOf("storage.local"), storeA)
        val seen = StringBuilder()
        var index = 0
        for (path in escapes) {
            index++
            val refused = setOf("DENIED", "NOT_FOUND", "INVALID_ARGUMENT")
            for ((method, args) in listOf(
                "files.read" to """{"path":${json(path)}}""",
                "files.write" to """{"path":${json(path)},"data":"cross-app-write"}""",
                "files.list" to """{"dir":${json(path)}}""",
                "files.remove" to """{"path":${json(path)}}""",
            )) {
                val (response, raw) = call(granted, method, args, "esc-$method-$index")
                seen.append(raw)
                assertTrue("$method '$path' must be refused, got $response", response.code() in refused)
                assertFalse("$method '$path' must carry no result", response.containsKey("result"))
            }
            val (noGrant, noGrantRaw) = call(ungranted, "files.read", """{"path":${json(path)}}""", "esc-nogrant-$index")
            seen.append(noGrantRaw)
            assertEquals("files.read '$path' without the grant must be DENIED, never UNAVAILABLE", "DENIED", noGrant.code())
        }
        var keyIndex = 0
        for (key in escapingKeys) {
            keyIndex++
            for (method in listOf("storage.get", "storage.delete", "storage.keys")) {
                val args = if (method == "storage.keys") """{"prefix":${json(key)}}""" else """{"key":${json(key)}}"""
                val (response, raw) = call(granted, method, args, "esc-key-$method-$keyIndex")
                seen.append(raw)
                assertEquals("$method with '$key' must be INVALID_ARGUMENT", "INVALID_ARGUMENT", response.code())
            }
            val (tx, txRaw) = call(granted, "storage.transaction",
                """{"ops":[{"op":"set","key":${json(key)},"value":1}]}""", "esc-key-tx-$keyIndex")
            seen.append(txRaw)
            assertEquals("storage.transaction with key '$key' must be INVALID_ARGUMENT", "INVALID_ARGUMENT", tx.code())
        }
        // Keys that merely *mention* another install, or that read like a relative path, are legal key
        // names and still resolve inside app A alone: a key addresses a row of this install's store,
        // never a file, so there is nothing for it to escape into.
        for ((at, name) in listOf(appB, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.secret", secretB, "link-then-escape", "..", "row.1").withIndex()) {
            val response = result("storage.get", """{"key":${json(name)}}""", "plain-$at", granted)
            assertFalse("'$name' must not resolve to another install's data", response.getValue("found").jsonPrimitive.boolean)
        }
        assertFalse("no response to app A may carry app B's bytes", seen.contains(secretB))
        assertEquals("no escape attempt wrote anything into app A's store", emptyList<String>(), storeA.persistedKeys())
        assertEquals("app B's own data is untouched", json(secretB), storeB.get("smash-bro"))
        granted.close(); ungranted.close()
    }

    @Test fun fileStorageSurvivesRestartAndEnforcesQuotaAndIsolation() {
        val a = JvmFileStorage(root, appA, maxFileBytes = 4, maxAppBytes = 6)
        fun args(text: String) = Json.parseToJsonElement(text).jsonObject
        a.call("files.write", args("""{"path":"notes/a","data":"abcd"}"""))
        assertEquals("abcd", JvmFileStorage(root, appA).call("files.read", args("""{"path":"notes/a"}""")).jsonObject.getValue("data").jsonPrimitive.content)
        assertEquals("NOT_FOUND", (runCatching { JvmFileStorage(root, appB).call("files.read", args("""{"path":"notes/a"}""")) }.exceptionOrNull() as CapabilityException).code)
        assertEquals("QUOTA", (runCatching { a.call("files.write", args("""{"path":"notes/b","data":"abc"}""")) }.exceptionOrNull() as CapabilityException).code)
        assertEquals("QUOTA", (runCatching { a.call("files.write", args("""{"path":"notes/a","data":"abcde"}""")) }.exceptionOrNull() as CapabilityException).code)
        assertEquals("abcd", a.call("files.read", args("""{"path":"notes/a"}""")).jsonObject.getValue("data").jsonPrimitive.content)
        val base = root.resolve("apps").resolve(sha256Hex(appA)).resolve("files")
        Files.createSymbolicLink(base.resolve("link"), root)
        assertEquals("DENIED", (runCatching { a.call("files.read", args("""{"path":"link/secret"}""")) }.exceptionOrNull() as CapabilityException).code)
    }

    /**
     * The install-scoped file layout: app B can neither install app A's release bytes into its own
     * cache nor be handed them through a symlink planted in that cache; the refusal leaves app A's
     * files intact, leaves app B's cache usable for app B's own release, and a restart of app A still
     * serves app A's own bundle.
     */
    @Test fun releaseFilesStayScopedToTheirInstallAcrossRestartAndSymlink() {
        val pair = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val verifier = ReleaseVerifier(mapOf("key" to pair.public.encoded.takeLast(32).toByteArray()))
        fun hash(bytes: ByteArray) = "sha256:" + MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
        fun release(uuid: String, bundle: ByteArray): SignedRelease {
            val manifest = """{"schemaVersion":1,"appId":"$uuid","appUuid":"$uuid","generation":1,"runtimeRange":"*",""" +
                """"sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script",""" +
                """"entryObject":"${hash(bundle)}","entryBytes":${bundle.size},"assets":[],"requestedCapabilities":[],""" +
                """"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
            val signer = Signature.getInstance("Ed25519")
            signer.initSign(pair.private)
            signer.update(manifest.toByteArray())
            return SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519")
        }
        val bundleA = "APP-A-BUNDLE-ONLY".toByteArray()
        val bundleB = "APP-B-BUNDLE-ONLY".toByteArray()
        val rootA = root.resolve("releases").resolve(sha256Hex(appA))
        val rootB = root.resolve("releases").resolve(sha256Hex(appB))
        assertFalse("two installs must not share a release directory", rootA == rootB)

        val cacheA = ReleaseCache(rootA, verifier, appId = appA)
        cacheA.stage(release(appA, bundleA), bundleA)
        val bundleAPath = cacheA.beginBoot()
        cacheA.ready(1, "App A")
        assertArrayEquals(bundleA, Files.readAllBytes(bundleAPath))
        val releaseId = bundleAPath.parent.fileName.toString()

        // (a) App B cannot install app A's release into its own cache.
        val cacheB = ReleaseCache(rootB, verifier, appId = appB)
        cacheB.stage(release(appA, bundleA), bundleA)
        assertTrue("app B's cache must refuse app A's release at boot", runCatching { cacheB.beginBoot() }.isFailure)
        rootB.resolve(releaseId).toFile().deleteRecursively()

        // (b) Nor through a symlink: the foreign release directory is refused by the app-id binding
        // and quarantined, and app A's own files are left alone.
        Files.createSymbolicLink(rootB.resolve(releaseId), bundleAPath.parent)
        Files.writeString(rootB.resolve("journal.json"), """{"current":"$releaseId","sequence":1,"appId":"$appB","name":"App B"}""")
        assertNull("app B must not be served app A's bundle through a symlink", ReleaseCache(rootB, verifier, appId = appB).current())
        assertTrue("the refused symlink must have been quarantined, not followed", Files.notExists(rootB.resolve(releaseId)))
        assertFalse("app B's journal may not keep the foreign pointer", Files.readString(rootB.resolve("journal.json")).contains(releaseId))
        assertArrayEquals("app A's bytes must be untouched by app B's refusal", bundleA, Files.readAllBytes(bundleAPath))

        // (c) App B's cache still works for app B's own release, and app A's files survive a restart.
        cacheB.stage(release(appB, bundleB), bundleB)
        val bundleBPath = cacheB.beginBoot()
        cacheB.ready(2, "App B")
        assertArrayEquals(bundleB, Files.readAllBytes(bundleBPath))
        assertArrayEquals("app A's own bundle survives a restart", bundleA,
            Files.readAllBytes(ReleaseCache(rootA, verifier, appId = appA).recover()!!))
    }

    private companion object {
        fun sha256Hex(value: String): String =
            MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) }
    }
}
