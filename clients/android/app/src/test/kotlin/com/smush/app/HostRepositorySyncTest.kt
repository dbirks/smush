package com.smush.app

import com.smush.core.Asset
import com.smush.core.Manifest
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxPairing
import com.smush.core.OutboxStore
import com.smush.core.OutboxTransaction
import com.smush.core.ReleaseVerifier
import com.smush.core.SignedRelease
import com.smush.core.UiNode
import com.smush.core.UiTree
import java.io.File
import java.nio.file.Files
import java.nio.file.Path
import java.security.KeyFactory
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.Signature
import java.security.spec.PKCS8EncodedKeySpec
import java.util.Base64
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

class HostRepositorySyncTest {
    internal lateinit var tempDir: Path

    @Before
    fun setUp() {
        tempDir = Files.createTempDirectory("smush-sync-test")
    }

    @After
    fun tearDown() {
        tempDir.toFile().deleteRecursively()
    }

    // ---- Shared fixture helpers ----

    internal data class TestKeyFixture(
        val keyId: String,
        val publicKeyBytes: ByteArray,
        val publicKeyBase64: String,
        val privateKey: PrivateKey,
    )

    private fun locateFixturesDir(): File {
        var dir = File(".").canonicalFile
        while (true) {
            val candidate = File(dir, "protocol/fixtures")
            if (candidate.isDirectory) return candidate
            dir = dir.parentFile ?: error("Unable to locate protocol/fixtures from ${File(".").canonicalPath}")
        }
    }

    internal fun loadTestSigningKey(): TestKeyFixture {
        val fixturesDir = locateFixturesDir()
        val seedHex = File(fixturesDir, "releases/test-signing-key.txt").readText().trim()
        val seed = hexToBytes(seedHex)
        require(seed.size == 32) { "Expected 32-byte Ed25519 seed" }
        val pkcs8Prefix = hexToBytes("302e020100300506032b657004220420")
        val privateKey = KeyFactory.getInstance("Ed25519").generatePrivate(PKCS8EncodedKeySpec(pkcs8Prefix + seed))
        val publicKeyBase64 = "4Ry0YfM0Mbq/epICGG9BkHZdHiO0RYKpjdwyVvwYnRM="
        val publicKeyBytes = Base64.getDecoder().decode(publicKeyBase64)
        val keyIdBytes = MessageDigest.getInstance("SHA-256").digest(publicKeyBytes).copyOf(16)
        val keyId = Base64.getUrlEncoder().withoutPadding().encodeToString(keyIdBytes)
        return TestKeyFixture(keyId, publicKeyBytes, publicKeyBase64, privateKey)
    }

    private fun loadReleaseFixture(name: String): SignedRelease =
        Json.decodeFromString(File(locateFixturesDir(), "releases/$name").readText())

    private fun loadCounterBundleFixture(): Pair<SignedRelease, ByteArray> {
        val dir = File(locateFixturesDir(), "bundles/counter")
        val release = Json.decodeFromString<SignedRelease>(File(dir, "release.signed.json").readText())
        val bundle = File(dir, "bundle.js").readBytes()
        return release to bundle
    }

    internal fun signRelease(
        key: TestKeyFixture,
        appId: String,
        appUuid: String,
        generation: Long,
        bundle: ByteArray,
        displayName: String = appId,
        assets: List<Pair<String, ByteArray>> = emptyList(),
        configSchema: JsonElement? = null,
    ): SignedRelease {
        val manifest = Manifest(
            schemaVersion = 1,
            appId = appId,
            appUuid = appUuid,
            displayName = displayName,
            generation = generation,
            parentGeneration = if (generation > 1) generation - 1 else null,
            runtimeRange = ">=1.0.0 <2.0.0",
            sdkVersion = "1.0.0",
            uiProtocolVersion = 1,
            targets = listOf("android"),
            entryKind = "script",
            entryObject = sha256Ref(bundle),
            entryBytes = bundle.size.toLong(),
            assets = assets.map { (path, bytes) -> Asset(path, sha256Ref(bytes), bytes.size.toLong()) },
            requestedCapabilities = emptyList(),
            storageSchemaVersion = 0,
            configSchema = configSchema,
            createdAt = "2026-12-03T00:00:00Z",
        )
        val manifestJson = Json.encodeToString(Manifest.serializer(), manifest)
        val signer = Signature.getInstance("Ed25519")
        signer.initSign(key.privateKey)
        signer.update(manifestJson.toByteArray(Charsets.UTF_8))
        val signature = Base64.getEncoder().encodeToString(signer.sign())
        return SignedRelease(manifestJson, signature, key.keyId, "Ed25519")
    }

    internal fun sha256Ref(bytes: ByteArray): String =
        "sha256:" + MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

    private fun hexToBytes(hex: String): ByteArray {
        require(hex.length % 2 == 0)
        return ByteArray(hex.length / 2) { i ->
            hex.substring(i * 2, i * 2 + 2).toInt(16).toByte()
        }
    }

    // ---- Fakes ----

    private class FakeCredentials(initial: String?) : CredentialStorage {
        private var value: String? = initial
        override fun read(): String? = value
        override fun write(value: String) {
            this.value = value
        }
    }

    internal class FakeHostPrefs : HostPrefs {
        private val data = ConcurrentHashMap<String, Any>()

        override fun allKeys(): Set<String> = data.keys.toSet()

        override fun getString(key: String, default: String?): String? = data[key] as? String ?: default

        @Suppress("UNCHECKED_CAST")
        override fun getStringSet(key: String, default: Set<String>): Set<String> =
            (data[key] as? Set<String>)?.toSet() ?: default

        override fun getLong(key: String, default: Long): Long = (data[key] as? Number)?.toLong() ?: default

        override fun edit(): HostPrefs.Editor {
            val removals = mutableListOf<String>()
            val puts = mutableMapOf<String, Set<String>>()
            return object : HostPrefs.Editor {
                override fun remove(key: String) = apply { removals.add(key) }
                override fun putStringSet(key: String, values: Set<String>) = apply { puts[key] = values.toSet() }
                override fun commit(): Boolean {
                    removals.forEach { data.remove(it) }
                    puts.forEach { (k, v) -> data[k] = v }
                    return true
                }
            }
        }
    }

    private class FakeAppStorage : AppKeyValueStorage {
        private val values = mutableMapOf<String, String>()
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) {
            values[key] = value
        }
        override fun delete(key: String) {
            values.remove(key)
        }
        override fun wipe() {
            values.clear()
        }
        override fun close() = Unit
    }

    private class InMemoryOutboxStore : OutboxStore {
        private val items = linkedMapOf<String, OutboxItem>()

        @Synchronized
        override fun <T> transaction(block: OutboxTransaction.() -> T): T {
            val working = LinkedHashMap(items)
            val tx = object : OutboxTransaction {
                override fun all(): List<OutboxItem> = working.values.toList()
                override fun put(item: OutboxItem) {
                    working[item.id] = item
                }
                override fun delete(id: String) {
                    working.remove(id)
                }
            }
            val result = tx.block()
            items.clear()
            items.putAll(working)
            return result
        }
    }

    internal class FakeHostApi(
        var syncResponse: JsonObject,
    ) : HostApi {
        val objects = mutableMapOf<String, ByteArray>()
        val acks = mutableListOf<JsonObject>()
        var ackHook: (JsonObject) -> Unit = {}
        val replayed = mutableListOf<OutboxItem>()

        override fun refresh(refreshToken: String): JsonObject = buildJsonObject {
            put("accessToken", "refreshed-access-token")
        }

        var syncCalls = 0

        override fun sync(accessToken: String): JsonObject {
            syncCalls++
            return syncResponse
        }

        override fun ack(accessToken: String, body: JsonObject): JsonObject {
            ackHook(body)
            acks.add(body)
            return buildJsonObject { put("ok", true) }
        }

        override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long): ByteArray {
            val bytes = objects[hash] ?: error("Missing object $hash")
            require(bytes.size.toLong() == expectedBytes) { "Size mismatch for $hash" }
            return bytes
        }

        override fun replay(accessToken: String, item: OutboxItem) {
            replayed.add(item)
        }
    }

    internal class FakeJsEngine(
        private val onPost: (String) -> Unit,
        private val onStart: (source: String, post: (String) -> Unit) -> Unit,
    ) : JsEngine {
        private var evaluatedSource: String = ""

        /** Every message the host delivered back to this guest, in order. */
        val delivered = mutableListOf<String>()

        override fun eval(source: String): CompletableFuture<Unit> {
            evaluatedSource = source
            return CompletableFuture.completedFuture(Unit)
        }

        override fun start(): CompletableFuture<Unit> = CompletableFuture.supplyAsync {
            onStart(evaluatedSource, onPost)
        }

        override fun deliver(json: String): CompletableFuture<Unit> {
            synchronized(delivered) { delivered.add(json) }
            return CompletableFuture.completedFuture(Unit)
        }

        override fun close() = Unit
    }

    private fun enrolledCredentialsJson(
        key: TestKeyFixture,
        serverId: String = "srv-test-1",
        deviceId: String = "dev-test-1",
        spkiPin: String? = null,
    ): String =
        buildJsonObject {
            put("server", "https://smush.test")
            put("serverId", serverId)
            if (spkiPin != null) put("spkiPin", spkiPin)
            put("credentials", buildJsonObject {
                put("accessToken", "fake-access-token")
                put("refreshToken", "fake-refresh-token")
                put("deviceId", deviceId)
                put("serverId", serverId)
                put("pairingServerId", serverId)
                put("trustRoot", buildJsonArray {
                    add(buildJsonObject {
                        put("keyId", key.keyId)
                        put("publicKey", key.publicKeyBase64)
                        put("status", "active")
                    })
                })
            })
        }.toString()

    internal fun validUiCommitMessage(text: String = "hello"): String {
        val tree = UiTree(1, "inst-1", 1, UiNode("root", "Text", buildJsonObject { put("text", text) }, emptyList()))
        return buildJsonObject {
            put("type", "ui.commit")
            put("tree", Json.encodeToJsonElement(UiTree.serializer(), tree))
        }.toString()
    }

    internal fun syncResponseJson(
        apps: List<JsonObject>,
        grants: List<JsonObject> = emptyList(),
        serverId: String = "srv-test-1",
    ): JsonObject = buildJsonObject {
        put("protocol", 1)
        put("serverId", serverId)
        put("apps", buildJsonArray { apps.forEach { add(it) } })
        put("grants", buildJsonArray { grants.forEach { add(it) } })
    }

    internal fun appEntry(
        appUuid: String,
        sequence: Long,
        desiredGeneration: Long,
        release: SignedRelease,
        config: JsonElement? = null,
    ): JsonObject = buildJsonObject {
        put("appUuid", appUuid)
        put("deployment", buildJsonObject {
            put("sequence", sequence)
            put("desiredGeneration", desiredGeneration)
        })
        put("release", Json.encodeToJsonElement(SignedRelease.serializer(), release))
        if (config != null) put("config", config)
    }

    /** `apps[].config` payload: the effective per-install config a device caches (CFG-01). */
    internal fun appConfig(values: String, aliases: String = "{}", version: Int = 3): JsonElement =
        Json.parseToJsonElement("""{"version":$version,"values":$values,"aliases":$aliases}""")

    /** A release's `configSchema` (CFG-01) as a signed manifest carries it. */
    private fun schema(json: String): JsonElement = Json.parseToJsonElement(json)

    /** Test schema: a required string `units` and an optional integer `reminderHour`. */
    private fun unitsSchema(): JsonElement =
        schema("""{"type":"object","properties":{"units":{"type":"string"},"reminderHour":{"type":"integer"}},"required":["units"]}""")

    /** Guest-side `config.get` request; the host answers it from the install's cache, no grant needed. */
    private fun configGetRequest(id: String = "cfg-boot"): String =
        """{"type":"bridge.request","request":{"v":1,"requestId":"$id","method":"config.get","methodVersion":1,"args":{}}}"""

    /** `values` of the first `config.get` response the host delivered to a guest, or null for none. */
    private fun deliveredConfigValues(engine: FakeJsEngine): JsonObject? {
        val snapshot = synchronized(engine.delivered) { engine.delivered.toList() }
        return snapshot.firstNotNullOfOrNull { json ->
            val message = runCatching { Json.parseToJsonElement(json).jsonObject }.getOrNull()
            val response = message?.get("response")?.jsonObject ?: return@firstNotNullOfOrNull null
            if (response["ok"]?.jsonPrimitive?.booleanOrNull != true) return@firstNotNullOfOrNull null
            response["result"]?.jsonObject?.get("values")?.jsonObject
        }
    }

    /** Waits for the guest's `config.get` to be answered, so a boot-time read is not a race. */
    private fun awaitDeliveredConfigValues(engine: FakeJsEngine, timeoutMs: Long = 2_000): JsonObject {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            deliveredConfigValues(engine)?.let { return it }
            Thread.sleep(5)
        }
        error("guest received no config.get response within ${timeoutMs}ms")
    }

    private fun configPath(appUuid: String): Path {
        val slug = MessageDigest.getInstance("SHA-256").digest(appUuid.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }
        return tempDir.resolve("releases").resolve(slug).resolve("config.json")
    }

    /** Guest-visible `config.get` for one install, answered by the host bridge with no grants. */
    private fun configGet(repo: HostRepository, appUuid: String): JsonObject {
        val responses = LinkedBlockingQueue<JsonObject>()
        val request = """{"type":"bridge.request","request":{"v":1,"requestId":"cfg-1","method":"config.get","methodVersion":1,"args":{}}}"""
        HostBridge(FakeAppStorage(), { emptySet() }, config = { repo.cachedConfig(appUuid) }) {
            responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject)
        }.use { host ->
            host.post(request)
            val response = responses.poll(3, TimeUnit.SECONDS) ?: error("no bridge.response for config.get")
            assertTrue("config.get failed: $response", response.getValue("ok").jsonPrimitive.boolean)
            return response.getValue("result").jsonObject
        }
    }

    private fun ackStatusesFor(acks: List<JsonObject>, appUuid: String): List<String> =
        acks.filter { it["appUuid"]?.jsonPrimitive?.content == appUuid }
            .map { it.getValue("status").jsonPrimitive.content }

    internal fun makeDeps(
        key: TestKeyFixture,
        api: FakeHostApi,
        prefs: FakeHostPrefs = FakeHostPrefs(),
        outbox: Outbox = Outbox(InMemoryOutboxStore()),
        bootTimeoutMs: Long = 200L,
        clock: () -> Long = System::currentTimeMillis,
        apiPins: MutableList<String?> = mutableListOf(),
        credentials: String = enrolledCredentialsJson(key),
        engines: MutableList<FakeJsEngine> = mutableListOf(),
        hostLog: (String) -> Unit = {},
        engineBehavior: (source: String, post: (String) -> Unit) -> Unit,
    ): HostDeps = HostDeps(
        credentials = FakeCredentials(credentials),
        prefs = prefs,
        filesDir = { tempDir },
        apiFactory = { _, pin -> api.also { apiPins.add(pin) } },
        engineFactory = { onPost -> FakeJsEngine(onPost, engineBehavior).also { engines.add(it) } },
        storageFactory = { FakeAppStorage() },
        outbox = { outbox },
        generations = ConcurrentHashMap(),
        bootTimeoutMs = bootTimeoutMs,
        clock = clock,
        hostLog = hostLog,
    )

    // ---- Tests ----

    @Test
    fun releaseFixturesVerifyWithTestSigningKey() {
        val key = loadTestSigningKey()
        val verifier = ReleaseVerifier(mapOf(key.keyId to key.publicKeyBytes))
        val valid = loadReleaseFixture("manifest-valid.signed.json")
        val tampered = loadReleaseFixture("manifest-tampered.signed.json")

        val manifest = verifier.verify(valid)
        assertEquals("com.example.idea-inbox", manifest.appId)
        assertEquals(12L, manifest.generation)
        assertTrue(runCatching { verifier.verify(tampered) }.isFailure)
    }

    @Test
    fun healthyDeployCommitsReleaseAndAcksHealthy() {
        val key = loadTestSigningKey()
        val (counterRelease, counterBundle) = loadCounterBundleFixture()
        val counterManifest = ReleaseVerifier(mapOf(key.keyId to key.publicKeyBytes)).verify(counterRelease)

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(appEntry(counterManifest.appUuid, sequence = 1, desiredGeneration = counterManifest.generation, release = counterRelease))
            )
        ).apply {
            objects[counterManifest.entryObject] = counterBundle
        }
        val renderedTrees = mutableListOf<UiTree>()
        val repo = HostRepository(
            makeDeps(key, api) { _, post -> post(validUiCommitMessage("Counter")) }
        ) { tree, rendered ->
            renderedTrees.add(tree)
            rendered()
        }

        repo.sync()

        assertEquals(1, renderedTrees.size)
        assertEquals(listOf("downloading", "activating", "healthy"), ackStatusesFor(api.acks, counterManifest.appUuid))
        val healthyAck = api.acks.last()
        assertEquals(counterManifest.generation, healthyAck["observedGeneration"]?.jsonPrimitive?.long)
        assertEquals(counterBundle.toString(Charsets.UTF_8), repo.bundle(counterManifest.appUuid))
        assertEquals(listOf(counterManifest.appUuid to "Counter"), repo.installed())
    }

    @Test
    fun noUiCandidateWithoutPreviousFailsAndLeavesNoCurrentRelease() {
        val key = loadTestSigningKey()
        val (counterRelease, counterBundle) = loadCounterBundleFixture()
        val counterManifest = ReleaseVerifier(mapOf(key.keyId to key.publicKeyBytes)).verify(counterRelease)

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(appEntry(counterManifest.appUuid, sequence = 1, desiredGeneration = 1, release = counterRelease))
            )
        ).apply {
            objects[counterManifest.entryObject] = counterBundle
        }
        var renderCalled = 0
        val repo = HostRepository(
            makeDeps(key, api, bootTimeoutMs = 100L) { _, post -> post(validUiCommitMessage("Never rendered")) }
        ) { _, _ ->
            // Deliberately never invoke rendered()
            renderCalled++
        }

        val err = runCatching { repo.sync() }.exceptionOrNull()
        assertNotNull(err)
        assertEquals(1, renderCalled)
        assertEquals(listOf("downloading", "activating", "failed"), ackStatusesFor(api.acks, counterManifest.appUuid))
        assertNull(repo.bundle(counterManifest.appUuid))
        assertTrue(repo.installed().isEmpty())
    }

    @Test
    fun noUiCandidateWithPreviousReleaseAcksFailedAndRolledBackAndRetainsPrevious() {
        val key = loadTestSigningKey()
        val appId = "com.example.counter"
        val appUuid = "11111111-1111-4111-8111-111111111111"
        val bundleV1 = "// v1".toByteArray()
        val releaseV1 = signRelease(key, appId, appUuid, generation = 1, bundle = bundleV1, displayName = "App V1")
        val bundleV2 = "// v2".toByteArray()
        val releaseV2 = signRelease(key, appId, appUuid, generation = 2, bundle = bundleV2, displayName = "App V2")

        val api = FakeHostApi(
            syncResponseJson(apps = listOf(appEntry(appUuid, sequence = 1, desiredGeneration = 1, release = releaseV1)))
        ).apply {
            objects[sha256Ref(bundleV1)] = bundleV1
            objects[sha256Ref(bundleV2)] = bundleV2
        }

        var allowRendered = true
        val repo = HostRepository(
            makeDeps(key, api, bootTimeoutMs = 100L) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered ->
            if (allowRendered) rendered()
        }

        repo.sync()
        assertEquals("// v1", repo.bundle(appUuid))

        api.acks.clear()
        allowRendered = false
        api.syncResponse = syncResponseJson(apps = listOf(appEntry(appUuid, sequence = 2, desiredGeneration = 2, release = releaseV2)))

        val err = runCatching { repo.sync() }.exceptionOrNull()
        assertNotNull(err)
        assertEquals(
            listOf("downloading", "activating", "failed", "rolled_back"),
            ackStatusesFor(api.acks, appUuid),
        )
        assertEquals("// v1", repo.bundle(appUuid))
        assertEquals(listOf(appUuid to "App V1"), repo.installed())
    }

    @Test
    fun fatalAfterCommitFailsAndRetainsPreviousRelease() {
        val key = loadTestSigningKey()
        val appId = "com.example.fatal"
        val appUuid = "22222222-2222-4222-8222-222222222222"
        val bundleV1 = "// v1-good".toByteArray()
        val releaseV1 = signRelease(key, appId, appUuid, generation = 1, bundle = bundleV1, displayName = "Good V1")
        val bundleV2 = "// v2-fatal".toByteArray()
        val releaseV2 = signRelease(key, appId, appUuid, generation = 2, bundle = bundleV2, displayName = "Fatal V2")

        val api = FakeHostApi(
            syncResponseJson(apps = listOf(appEntry(appUuid, sequence = 1, desiredGeneration = 1, release = releaseV1)))
        ).apply {
            objects[sha256Ref(bundleV1)] = bundleV1
            objects[sha256Ref(bundleV2)] = bundleV2
        }

        val repo = HostRepository(
            makeDeps(key, api) { source, post ->
                post(validUiCommitMessage())
                if (source == "// v2-fatal") {
                    post("""{"type":"fatal","message":"crash after commit"}""")
                }
            }
        ) { _, rendered -> rendered() }

        repo.sync()
        assertEquals("// v1-good", repo.bundle(appUuid))

        api.acks.clear()
        api.syncResponse = syncResponseJson(apps = listOf(appEntry(appUuid, sequence = 2, desiredGeneration = 2, release = releaseV2)))

        val err = runCatching { repo.sync() }.exceptionOrNull()
        assertNotNull(err)
        assertEquals(
            listOf("downloading", "activating", "failed", "rolled_back"),
            ackStatusesFor(api.acks, appUuid),
        )
        assertEquals("// v1-good", repo.bundle(appUuid))
        assertEquals(listOf(appUuid to "Good V1"), repo.installed())
    }

    @Test
    fun twoAppsFirstFailsSecondSucceedsOutboxStillFlushedAndSyncThrowsAggregate() {
        val key = loadTestSigningKey()
        val tamperedRelease = loadReleaseFixture("manifest-tampered.signed.json")
        val tamperedAppUuid = "0a1b2c3d-0e0f-4111-8111-0d1e2f304152"

        val (counterRelease, counterBundle) = loadCounterBundleFixture()
        val counterManifest = ReleaseVerifier(mapOf(key.keyId to key.publicKeyBytes)).verify(counterRelease)

        val outboxStore = InMemoryOutboxStore()
        val outbox = Outbox(outboxStore)
        val pendingItem = outbox.enqueue(
            appId = counterManifest.appUuid,
            pairing = OutboxPairing("srv-test-1", "dev-test-1"),
            generation = counterManifest.generation,
            operation = "jobs.submit",
            payload = """{"type":"digest","input":{}}""",
            key = "idem-key-1234",
        )

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(
                    appEntry(tamperedAppUuid, sequence = 1, desiredGeneration = 12, release = tamperedRelease),
                    appEntry(counterManifest.appUuid, sequence = 1, desiredGeneration = counterManifest.generation, release = counterRelease),
                ),
                grants = listOf(
                    buildJsonObject { put("appId", counterManifest.appUuid); put("capability", "outbox"); put("decision", "allow") },
                    buildJsonObject { put("appId", counterManifest.appUuid); put("capability", "jobs.submit"); put("decision", "allow") },
                ),
            )
        ).apply {
            objects[counterManifest.entryObject] = counterBundle
        }

        val repo = HostRepository(
            makeDeps(key, api, outbox = outbox) { _, post -> post(validUiCommitMessage("Counter")) }
        ) { _, rendered -> rendered() }

        val err = runCatching { repo.sync() }.exceptionOrNull()
        assertNotNull(err)
        assertTrue(err is IllegalStateException)
        assertTrue(err!!.message!!.startsWith("1 app deployment(s) failed:"))

        assertEquals(listOf("downloading", "failed"), ackStatusesFor(api.acks, tamperedAppUuid))
        assertNull(repo.bundle(tamperedAppUuid))

        assertEquals(listOf("downloading", "activating", "healthy"), ackStatusesFor(api.acks, counterManifest.appUuid))
        assertEquals(counterBundle.toString(Charsets.UTF_8), repo.bundle(counterManifest.appUuid))
        assertEquals(listOf(counterManifest.appUuid to "Counter"), repo.installed())

        assertEquals(listOf(pendingItem.id), api.replayed.map { it.id })
        assertEquals("sent", outbox.items(counterManifest.appUuid).single().status)
    }

    @Test
    fun outboxFlushRequiresOutboxAndOperationGrant() {
        val key = loadTestSigningKey()
        val appNoOutbox = "33333333-3333-4333-8333-333333333333"
        val appAllowed = "44444444-4444-4444-8444-444444444444"
        val appNoOperation = "55555555-5555-4555-8555-555555555555"
        val appDeniedOutbox = "66666666-6666-4666-8666-666666666666"

        val bundleA = "// app A".toByteArray()
        val bundleB = "// app B".toByteArray()
        val bundleC = "// app C".toByteArray()
        val bundleD = "// app D".toByteArray()

        val releaseA = signRelease(key, "app.a", appNoOutbox, 1, bundleA)
        val releaseB = signRelease(key, "app.b", appAllowed, 1, bundleB)
        val releaseC = signRelease(key, "app.c", appNoOperation, 1, bundleC)
        val releaseD = signRelease(key, "app.d", appDeniedOutbox, 1, bundleD)

        val outbox = Outbox(InMemoryOutboxStore())
        val pairing = OutboxPairing("srv-test-1", "dev-test-1")
        outbox.enqueue(appNoOutbox, pairing, 1, "jobs.submit", """{"type":"t","input":{}}""", "idem-app-a-1")
        val allowedItem = outbox.enqueue(appAllowed, pairing, 1, "jobs.submit", """{"type":"t","input":{}}""", "idem-app-b-1")
        outbox.enqueue(appNoOperation, pairing, 1, "jobs.submit", """{"type":"t","input":{}}""", "idem-app-c-1")
        outbox.enqueue(appDeniedOutbox, pairing, 1, "connections.request", """{"alias":"gh"}""", "idem-app-d-1")

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(
                    appEntry(appNoOutbox, 1, 1, releaseA),
                    appEntry(appAllowed, 1, 1, releaseB),
                    appEntry(appNoOperation, 1, 1, releaseC),
                    appEntry(appDeniedOutbox, 1, 1, releaseD),
                ),
                grants = listOf(
                    // appNoOutbox: operation grant only, missing "outbox"
                    buildJsonObject { put("appId", appNoOutbox); put("capability", "jobs.submit"); put("decision", "allow") },
                    // appAllowed: both "outbox" and operation grant
                    buildJsonObject { put("appId", appAllowed); put("capability", "outbox"); put("decision", "allow") },
                    buildJsonObject { put("appId", appAllowed); put("capability", "jobs.submit"); put("decision", "allow") },
                    // appNoOperation: "outbox" only, missing "jobs.submit"
                    buildJsonObject { put("appId", appNoOperation); put("capability", "outbox"); put("decision", "allow") },
                    // appDeniedOutbox: "outbox" allow overridden by deny
                    buildJsonObject { put("appId", appDeniedOutbox); put("capability", "outbox"); put("decision", "allow") },
                    buildJsonObject { put("appId", appDeniedOutbox); put("capability", "connections"); put("decision", "allow") },
                    buildJsonObject { put("appId", appDeniedOutbox); put("capability", "outbox"); put("decision", "deny") },
                ),
            )
        ).apply {
            objects[sha256Ref(bundleA)] = bundleA
            objects[sha256Ref(bundleB)] = bundleB
            objects[sha256Ref(bundleC)] = bundleC
            objects[sha256Ref(bundleD)] = bundleD
        }

        val repo = HostRepository(
            makeDeps(key, api, outbox = outbox) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }

        repo.sync()

        assertEquals(listOf(allowedItem.id), api.replayed.map { it.id })
        assertEquals("sent", outbox.items(appAllowed).single().status)

        val deniedA = outbox.items(appNoOutbox).single()
        assertEquals("failed", deniedA.status)
        assertEquals("DENIED", deniedA.lastError)

        val deniedC = outbox.items(appNoOperation).single()
        assertEquals("failed", deniedC.status)
        assertEquals("DENIED", deniedC.lastError)

        val deniedD = outbox.items(appDeniedOutbox).single()
        assertEquals("failed", deniedD.status)
        assertEquals("DENIED", deniedD.lastError)
    }

    @Test
    fun outboxFlushAllowsConnectionsRequestWithOutboxAndConnectionsGrants() {
        val key = loadTestSigningKey()
        val appUuid = "77777777-7777-4777-8777-777777777777"
        val bundle = "// conn app".toByteArray()
        val release = signRelease(key, "app.conn", appUuid, 1, bundle)

        val outbox = Outbox(InMemoryOutboxStore())
        val item = outbox.enqueue(appUuid, OutboxPairing("srv-test-1", "dev-test-1"), 1, "connections.request", """{"alias":"gh"}""", "idem-conn-1")

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(appEntry(appUuid, 1, 1, release)),
                grants = listOf(
                    buildJsonObject { put("appId", appUuid); put("capability", "outbox"); put("decision", "allow") },
                    buildJsonObject { put("appId", appUuid); put("capability", "connections"); put("decision", "allow") },
                ),
            )
        ).apply {
            objects[sha256Ref(bundle)] = bundle
        }

        val repo = HostRepository(
            makeDeps(key, api, outbox = outbox) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }

        repo.sync()

        assertEquals(listOf(item.id), api.replayed.map { it.id })
        assertEquals("sent", outbox.items(appUuid).single().status)
    }

    // ---- outbox replay grants (NATIVE-010, NATIVE-013) ----

    /** Host clock the grant tests move forward; stands in for time passing on a running device. */
    private class SyncClock(startMs: Long = 1_764_000_000_000L) {
        private val millis = java.util.concurrent.atomic.AtomicLong(startMs)
        val nowMs: Long get() = millis.get()
        fun advance(delta: Long) { millis.addAndGet(delta) }
    }

    /** One `device/sync` grant row, as the server sends it (appId, capability, decision, expiresAt). */
    private fun grantRow(appId: String, capability: String, decision: String, expiresAt: String? = null): JsonObject =
        buildJsonObject {
            put("appId", appId)
            put("capability", capability)
            put("decision", decision)
            if (expiresAt != null) put("expiresAt", expiresAt)
        }

    /** One app install with one queued operation and the grant rows its sync carries. */
    private data class QueuedOperation(
        val appUuid: String,
        val operation: String,
        val grants: List<JsonObject>,
    )

    private class FlushFixture(val api: FakeHostApi, val outbox: Outbox, val repo: HostRepository)

    /**
     * Deploys one healthy app per case and queues exactly one operation for each; the returned host
     * is ready to sync, which is when the outbox flush happens.
     */
    private fun flushFixture(
        clock: SyncClock,
        advanceMsDuringBoot: Long,
        cases: List<QueuedOperation>,
    ): FlushFixture {
        val key = loadTestSigningKey()
        val outbox = Outbox(InMemoryOutboxStore())
        val pairing = OutboxPairing("srv-test-1", "dev-test-1")
        val api = FakeHostApi(syncResponseJson(emptyList()))
        val apps = mutableListOf<JsonObject>()
        val grants = mutableListOf<JsonObject>()
        cases.forEachIndexed { index, case ->
            val bundle = "// queued $index".toByteArray()
            val release = signRelease(key, "app.queue$index", case.appUuid, 1, bundle)
            api.objects[sha256Ref(bundle)] = bundle
            apps.add(appEntry(case.appUuid, 1, 1, release))
            outbox.enqueue(case.appUuid, pairing, 1, case.operation, """{"type":"t","input":{}}""", "idem-queue-$index")
            grants.addAll(case.grants)
        }
        api.syncResponse = syncResponseJson(apps, grants)
        val repo = HostRepository(makeDeps(key, api, outbox = outbox, clock = { clock.nowMs }) { _, post ->
            if (advanceMsDuringBoot > 0) clock.advance(advanceMsDuringBoot)
            post(validUiCommitMessage())
        }) { _, rendered -> rendered() }
        return FlushFixture(api, outbox, repo)
    }

    /** Status of the single queued item of one case after a flush; "failed" carries `DENIED`. */
    private fun FlushFixture.statusOf(appUuid: String): String = outbox.items(appUuid).single().status

    /** Allow rows for one install: the outbox grant plus the operation's canonical grant. */
    private fun allowRows(appId: String, vararg capabilities: String): List<JsonObject> =
        capabilities.map { grantRow(appId, it, "allow") }

    @Test
    fun outboxFlushMapsEveryQueuedOperationToItsCanonicalRegistryGrant() {
        val clock = SyncClock()
        val cases = listOf(
            QueuedOperation("cccc1111-1111-4111-8111-111111111111", "backend.request", allowRows("cccc1111-1111-4111-8111-111111111111", "outbox", "backend")),
            QueuedOperation("cccc2222-2222-4222-8222-222222222222", "connections.request", allowRows("cccc2222-2222-4222-8222-222222222222", "outbox", "connections")),
            QueuedOperation("cccc3333-3333-4333-8333-333333333333", "ai.chat", allowRows("cccc3333-3333-4333-8333-333333333333", "outbox", "ai.chat")),
            QueuedOperation("cccc4444-4444-4444-8444-444444444444", "jobs.submit", allowRows("cccc4444-4444-4444-8444-444444444444", "outbox", "jobs.submit")),
        )
        val fixture = flushFixture(clock, 0, cases)
        fixture.repo.sync()

        assertEquals(4, fixture.api.replayed.size)
        assertTrue("every canonical grant must replay: " + cases.map { it.appUuid to fixture.statusOf(it.appUuid) },
            cases.all { fixture.statusOf(it.appUuid) == "sent" })
    }

    @Test
    fun outboxFlushDeniesGrantsNamedAfterTheMethodAndUnregisteredOperations() {
        val clock = SyncClock()
        val cases = listOf(
            // The pre-fix host gated `backend.request` on a grant named after the method; that name
            // is not the canonical grant of the registry record (protocol/capabilities/backend.json).
            QueuedOperation("ddd11111-1111-4111-8111-111111111111", "backend.request", allowRows("ddd11111-1111-4111-8111-111111111111", "outbox", "backend.request")),
            QueuedOperation("ddd22222-2222-4222-8222-222222222222", "connections.request", allowRows("ddd22222-2222-4222-8222-222222222222", "outbox", "connections.request")),
            QueuedOperation("ddd33333-3333-4333-8333-333333333333", "ai.chat", allowRows("ddd33333-3333-4333-8333-333333333333", "outbox", "ai")),
            QueuedOperation("ddd44444-4444-4444-8444-444444444444", "nope.submit", allowRows("ddd44444-4444-4444-8444-444444444444", "outbox", "nope.submit")),
            // The outbox grant alone never authorises the operation itself.
            QueuedOperation("ddd55555-5555-5555-8555-555555555555", "backend.request", allowRows("ddd55555-5555-5555-8555-555555555555", "outbox")),
        )
        val fixture = flushFixture(clock, 0, cases)
        fixture.repo.sync()

        assertEquals(0, fixture.api.replayed.size)
        assertTrue("uncanonical grants must not replay: " + cases.map { it.appUuid to fixture.statusOf(it.appUuid) },
            cases.all { fixture.statusOf(it.appUuid) == "failed" })
        assertTrue(cases.all { fixture.outbox.items(it.appUuid).single().lastError == "DENIED" })
    }

    @Test
    fun outboxFlushDeniesAGrantThatExpiresWhileTheHostRuns() {
        val clock = SyncClock()
        val appUuid = "fff11111-1111-4111-8111-111111111111"
        val expiry = java.time.Instant.ofEpochMilli(clock.nowMs + 1_000).toString()
        // The grant is live at sync time and carries its instant; the boot step of the same sync
        // crosses that instant, so the flush at the end of that sync must refuse the item.
        val fixture = flushFixture(clock, advanceMsDuringBoot = 2_000, cases = listOf(
            QueuedOperation(appUuid, "backend.request",
                listOf(grantRow(appUuid, "outbox", "allow"), grantRow(appUuid, "backend", "allow", expiresAt = expiry))),
        ))
        fixture.repo.sync()

        assertEquals(0, fixture.api.replayed.size)
        assertEquals("failed", fixture.statusOf(appUuid))
        assertEquals("DENIED", fixture.outbox.items(appUuid).single().lastError)
    }

    @Test
    fun outboxFlushReplaysAGrantThatIsStillLiveAtFlushTime() {
        val clock = SyncClock()
        val appUuid = "fff22222-2222-4222-8222-222222222222"
        val expiry = java.time.Instant.ofEpochMilli(clock.nowMs + 60_000).toString()
        val fixture = flushFixture(clock, advanceMsDuringBoot = 1_000, cases = listOf(
            QueuedOperation(appUuid, "backend.request",
                listOf(grantRow(appUuid, "outbox", "allow"), grantRow(appUuid, "backend", "allow", expiresAt = expiry))),
        ))
        fixture.repo.sync()

        assertEquals(1, fixture.api.replayed.size)
        assertEquals("sent", fixture.statusOf(appUuid))
    }

    @Test
    fun outboxFlushDeniesAnOperationWhoseGrantWasRevokedByTheNextSync() {
        val clock = SyncClock()
        val appUuid = "eee11111-1111-4111-8111-111111111111"
        val fixture = flushFixture(clock, advanceMsDuringBoot = 0, cases = listOf(
            QueuedOperation(appUuid, "jobs.submit",
                listOf(grantRow(appUuid, "outbox", "allow"), grantRow(appUuid, "jobs.submit", "allow"))),
        ))
        fixture.repo.sync()
        assertEquals("sent", fixture.statusOf(appUuid))

        // Revocation: the next sync replaces the allow with a deny, and a freshly queued item of the
        // same operation is refused even though nothing else about the install changed.
        fixture.outbox.enqueue(appUuid, OutboxPairing("srv-test-1", "dev-test-1"), 1, "jobs.submit",
            """{"type":"t","input":{}}""", "idem-queue-revoked")
        fixture.api.syncResponse = syncResponseJson(
            listOf(appEntry(appUuid, 1, 1, signRelease(loadTestSigningKey(), "app.queue0", appUuid, 1, "// queued 0".toByteArray()))),
            listOf(grantRow(appUuid, "outbox", "allow"), grantRow(appUuid, "jobs.submit", "deny")),
        )
        fixture.repo.sync()

        assertEquals(1, fixture.api.replayed.size)
        assertEquals(listOf("failed", "sent"), fixture.outbox.items(appUuid).map { it.status }.sorted())
        assertEquals("DENIED", fixture.outbox.items(appUuid).single { it.status == "failed" }.lastError)
    }

    // ---- per-install config cache (CFG-01, AC-28) ----


    @Test
    fun syncCachesAppConfigAndServesItToTheGuestOffline() {
        val key = loadTestSigningKey()
        val appUuid = "77777777-7777-4777-8777-777777777777"
        val bundle = "// config cache".toByteArray()
        val release = signRelease(
            key, "com.example.config.cache", appUuid, generation = 1, bundle = bundle,
            displayName = "Config Cache", configSchema = unitsSchema(),
        )

        val api = FakeHostApi(
            syncResponseJson(
                apps = listOf(
                    appEntry(
                        appUuid,
                        sequence = 1,
                        desiredGeneration = 1,
                        release = release,
                        config = appConfig("""{"reminderHour":7,"units":"metric"}""", """{"weather":"OpenWeather connection"}"""),
                    )
                )
            )
        ).apply { objects[sha256Ref(bundle)] = bundle }

        val repo = HostRepository(
            makeDeps(key, api) { _, post -> post(validUiCommitMessage("Config Cache")) }
        ) { _, rendered -> rendered() }

        repo.sync()

        val file = configPath(appUuid)
        assertTrue("cached config written next to the release journal", Files.isRegularFile(file))
        val stored = Json.parseToJsonElement(String(Files.readAllBytes(file), Charsets.UTF_8)).jsonObject
        assertEquals(3, stored.getValue("version").jsonPrimitive.int)
        assertEquals("metric", stored.getValue("values").jsonObject.getValue("units").jsonPrimitive.content)

        // Offline: the guest is answered from the cache, with no grant and no second sync.
        val syncs = api.syncCalls
        val result = configGet(repo, appUuid)
        assertEquals(setOf("values", "aliases"), result.keys)
        assertEquals(7, result.getValue("values").jsonObject.getValue("reminderHour").jsonPrimitive.int)
        assertEquals("OpenWeather connection", result.getValue("aliases").jsonObject.getValue("weather").jsonPrimitive.content)
        assertEquals(syncs, api.syncCalls)
    }

    @Test
    fun invalidAndMissingAppConfigKeepPreviousCompatibleConfig() {
        val key = loadTestSigningKey()
        val appId = "com.example.config"
        val appUuid = "88888888-8888-4888-8888-888888888888"
        val bundleV1 = "// config v1".toByteArray()
        val releaseV1 = signRelease(key, appId, appUuid, generation = 1, bundle = bundleV1, displayName = "Config V1", configSchema = unitsSchema())
        val bundleV2 = "// config v2".toByteArray()
        val releaseV2 = signRelease(key, appId, appUuid, generation = 2, bundle = bundleV2, displayName = "Config V2", configSchema = unitsSchema())

        val api = FakeHostApi(
            syncResponseJson(apps = listOf(
                appEntry(appUuid, 1, 1, releaseV1, appConfig("""{"units":"metric"}""", """{"weather":"OpenWeather connection"}"""))
            ))
        ).apply {
            objects[sha256Ref(bundleV1)] = bundleV1
            objects[sha256Ref(bundleV2)] = bundleV2
        }
        val repo = HostRepository(
            makeDeps(key, api) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }

        repo.sync()
        assertEquals("metric", repo.cachedConfig(appUuid).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)

        // Malformed payload (value name outside the registry pattern) must not displace the cache.
        api.syncResponse = syncResponseJson(apps = listOf(
            appEntry(appUuid, 2, 2, releaseV2, appConfig("""{"UNITS":"imperial"}"""))
        ))
        repo.sync()
        assertEquals("metric", repo.cachedConfig(appUuid).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
        assertEquals(setOf("units"), repo.cachedConfig(appUuid).getValue("values").jsonObject.keys)
        assertEquals(setOf("weather"), repo.cachedConfig(appUuid).getValue("aliases").jsonObject.keys)

        // Out-of-contract payloads are rejected too: over-long alias, array of 1025 items, string version.
        val oversizedArray = List(1025) { "null" }.joinToString(",")
        for (invalid in listOf(
            """{"version":9,"values":{"a":{"b":[1,2]}},"aliases":{"bad name":"x"}}""",
            """{"version":9,"values":{"a":[$oversizedArray]},"aliases":{}}""",
            """{"version":"nine","values":{"a":1},"aliases":{}}""",
            """{"values":{"a":1},"aliases":{},"extra":true}""",
            """{"version":9,"values":{"a":1},"aliases":{"too long a name":"${"y".repeat(257)}"}}""",
        )) {
            api.acks.clear()
            api.syncResponse = syncResponseJson(apps = listOf(
                appEntry(appUuid, 3, 2, releaseV2, Json.parseToJsonElement(invalid))
            ))
            repo.sync()
            assertEquals("metric", repo.cachedConfig(appUuid).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
        }

        // A response that carries no config (release without configSchema) keeps the last one.
        api.syncResponse = syncResponseJson(apps = listOf(appEntry(appUuid, 4, 2, releaseV2)))
        repo.sync()
        assertEquals("metric", repo.cachedConfig(appUuid).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
    }
    @Test
    fun appConfigIsServedOnlyToItsOwnInstall() {
        val key = loadTestSigningKey()
        val appA = "99999999-9999-4999-8999-999999999999"
        val appB = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        val bundleA = "// config app A".toByteArray()
        val bundleB = "// config app B".toByteArray()
        val releaseA = signRelease(key, "app.config.a", appA, 1, bundleA, configSchema = schema("""{"type":"object","properties":{"shared":{"type":"string"},"units":{"type":"string"}}}"""))
        val releaseB = signRelease(key, "app.config.b", appB, 1, bundleB, configSchema = schema("""{"type":"object","properties":{"shared":{"type":"string"}}}"""))

        val api = FakeHostApi(
            syncResponseJson(apps = listOf(
                appEntry(appA, 1, 1, releaseA, appConfig("""{"shared":"a-only","units":"metric"}""")),
                appEntry(appB, 1, 1, releaseB, appConfig("""{"shared":"b-only"}""")),
            ))
        ).apply {
            objects[sha256Ref(bundleA)] = bundleA
            objects[sha256Ref(bundleB)] = bundleB
        }
        val repo = HostRepository(
            makeDeps(key, api) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }

        repo.sync()

        assertEquals("a-only", configGet(repo, appA).getValue("values").jsonObject.getValue("shared").jsonPrimitive.content)
        assertEquals("metric", configGet(repo, appA).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
        assertEquals("b-only", configGet(repo, appB).getValue("values").jsonObject.getValue("shared").jsonPrimitive.content)
        assertFalse(configGet(repo, appB).getValue("values").jsonObject.containsKey("units"))
        assertEquals(listOf("99999999-9999-4999-8999-999999999999", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
            repo.installed().map { it.first }.sorted())

        // An app that never received a config reads empty objects, not its neighbour's.
        val outsider = configGet(repo, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
        assertEquals(JsonObject(emptyMap()), outsider.getValue("values"))
        assertEquals(JsonObject(emptyMap()), outsider.getValue("aliases"))
        assertEquals(JsonObject(emptyMap()), repo.cachedConfig("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb").getValue("values"))
    }

    // ---- config judged by the active release's configSchema (AC-28, CFG-01) ----

    /** Single string value of a cached config, or null when the install caches none. */
    private fun cachedUnits(repo: HostRepository, appUuid: String): String? =
        repo.cachedConfig(appUuid).getValue("values").jsonObject["units"]?.jsonPrimitive?.content

    @Test
    fun appConfigMatchingTheActiveSchemaIsCachedAndAViolationKeepsTheOldOne() {
        val key = loadTestSigningKey()
        val appUuid = "66666666-6666-4666-8666-666666666666"
        val bundle = "// schema checked config".toByteArray()
        val release = signRelease(key, "com.example.schema", appUuid, 1, bundle, configSchema = unitsSchema())
        val api = FakeHostApi(
            syncResponseJson(apps = listOf(appEntry(appUuid, 1, 1, release, appConfig("""{"units":"metric"}"""))))
        ).apply { objects[sha256Ref(bundle)] = bundle }
        val logs = mutableListOf<String>()
        val repo = HostRepository(
            makeDeps(key, api, hostLog = { logs.add(it) }) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }
        repo.sync()
        assertEquals("metric", cachedUnits(repo, appUuid))

        // The config travels with every app entry; this one satisfies the active release's schema, so
        // the cache follows it even though nothing new deploys.
        api.syncResponse = syncResponseJson(
            apps = listOf(appEntry(appUuid, 1, 1, release, appConfig("""{"units":"imperial","reminderHour":7}""")))
        )
        repo.sync()
        assertEquals("imperial", cachedUnits(repo, appUuid))

        // Values the schema rejects: wrong type, undeclared key, missing required key. Each is a
        // contract-valid `config.get` result, so only the release schema can refuse it.
        for (values in listOf("""{"units":7}""", """{"units":"metric","volume":"loud"}""", """{"reminderHour":7}""")) {
            api.syncResponse = syncResponseJson(apps = listOf(appEntry(appUuid, 1, 1, release, appConfig(values))))
            repo.sync()
            assertEquals("$values must not displace the cache", "imperial", cachedUnits(repo, appUuid))
        }
        assertEquals("one host log line per install: $logs", 1, logs.size)
        assertTrue(logs.single().contains(appUuid))
    }

    @Test
    fun firstBootHoldsThePushedConfigUntilTheReleaseActivates() {
        val key = loadTestSigningKey()
        val appUuid = "55555555-5555-4555-8555-555555555555"
        val bundle = "// first boot config".toByteArray()
        val release = signRelease(key, "com.example.firstboot", appUuid, 1, bundle, configSchema = unitsSchema())
        val api = FakeHostApi(
            syncResponseJson(apps = listOf(appEntry(appUuid, 1, 1, release, appConfig("""{"units":"metric"}"""))))
        ).apply { objects[sha256Ref(bundle)] = bundle }
        val engines = mutableListOf<FakeJsEngine>()
        val valuesDuringBoot = mutableListOf<JsonObject>()
        val repo = HostRepository(
            makeDeps(key, api, bootTimeoutMs = 2_000, engines = engines) { _, post ->
                post(configGetRequest("boot-read"))
                valuesDuringBoot.add(awaitDeliveredConfigValues(engines.last()))
                post(validUiCommitMessage("First boot"))
            }
        ) { _, rendered -> rendered() }

        repo.sync()

        assertEquals(
            "the candidate must not see a config of a release that is not active yet",
            JsonObject(emptyMap()), valuesDuringBoot.single(),
        )
        assertEquals("metric", cachedUnits(repo, appUuid))
    }

    @Test
    fun appConfigForAReleaseWithoutASchemaIsNotCached() {
        val key = loadTestSigningKey()
        val appUuid = "44444444-4444-4444-8444-444444444444"
        val bundle = "// release without configSchema".toByteArray()
        val release = signRelease(key, "com.example.noschema", appUuid, 1, bundle)
        val api = FakeHostApi(
            syncResponseJson(apps = listOf(
                appEntry(appUuid, 1, 1, release, appConfig("""{"units":"metric"}""", """{"weather":"connection"}""")),
            ))
        ).apply { objects[sha256Ref(bundle)] = bundle }
        val logs = mutableListOf<String>()
        val repo = HostRepository(
            makeDeps(key, api, hostLog = { logs.add(it) }) { _, post -> post(validUiCommitMessage()) }
        ) { _, rendered -> rendered() }

        repo.sync()

        assertEquals(JsonObject(emptyMap()), repo.cachedConfig(appUuid).getValue("values"))
        assertEquals(JsonObject(emptyMap()), repo.cachedConfig(appUuid).getValue("aliases"))
        assertFalse("a refused payload never reaches the cache file", Files.isRegularFile(configPath(appUuid)))
        assertEquals(1, logs.size)

        // An empty config is all such an install may hold; writing it changes nothing the guest sees.
        api.syncResponse = syncResponseJson(apps = listOf(appEntry(appUuid, 2, 1, release, appConfig("{}"))))
        repo.sync()
        assertTrue(Files.isRegularFile(configPath(appUuid)))
        assertEquals(JsonObject(emptyMap()), repo.cachedConfig(appUuid).getValue("values"))
        assertEquals(1, logs.size)
    }

    // ---- pairing SPKI pin reaches the client (NATIVE-002) ----

    @Test
    fun theStoredPairingPinReachesTheClientTheRepositoryBuilds() {
        val key = loadTestSigningKey()
        val pinBytes = ByteArray(32) { it.toByte() }
        // The QR carries unpadded base64url; the client is handed OkHttp's `sha256/<base64>` form.
        val qrPin = Base64.getUrlEncoder().withoutPadding().encodeToString(pinBytes)
        val normalised = "sha256/" + Base64.getEncoder().encodeToString(pinBytes)
        val api = FakeHostApi(syncResponseJson(emptyList()))

        val pins = mutableListOf<String?>()
        HostRepository(
            makeDeps(key, api, apiPins = pins, credentials = enrolledCredentialsJson(key, spkiPin = qrPin)) { _, post ->
                post(validUiCommitMessage())
            }
        ) { _, rendered -> rendered() }.sync()
        assertEquals(listOf<String?>(normalised), pins)

        // A pairing record without a pin keeps the unpinned client: TOFU is out of scope, so it must
        // not silently become one.
        val plain = mutableListOf<String?>()
        HostRepository(makeDeps(key, api, apiPins = plain) { _, post -> post(validUiCommitMessage()) }) { _, rendered -> rendered() }.sync()
        assertEquals(listOf<String?>(null), plain)
    }

    @Test
    fun pairingRecordPinIsNormalisedOrIgnored() {
        fun record(value: String) = Json.parseToJsonElement("""{"server":"https://smush.test","spkiPin":$value}""").jsonObject
        val pin = ByteArray(32) { (it * 7).toByte() }
        val normalised = "sha256/" + Base64.getEncoder().encodeToString(pin)
        assertEquals(normalised, HostRepository.pinOf(record("\"${Base64.getUrlEncoder().withoutPadding().encodeToString(pin)}\"")))
        assertEquals(normalised, HostRepository.pinOf(record("\"${Base64.getEncoder().encodeToString(pin)}\"")))
        assertEquals(normalised, HostRepository.pinOf(record("\"sha256:${pin.joinToString("") { "%02x".format(it) }}\"")))
        assertNull(HostRepository.pinOf(Json.parseToJsonElement("""{"server":"https://smush.test"}""").jsonObject))
        assertNull(HostRepository.pinOf(record("null")))
        assertNull(HostRepository.pinOf(record("7")))
        assertNull(HostRepository.pinOf(record("\"not a pin\"")))
    }
}
