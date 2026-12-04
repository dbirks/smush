package com.smush.app

import com.smush.core.ApiException
import com.smush.core.CacheIo
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxStore
import com.smush.core.OutboxTransaction
import com.smush.core.RealCacheIo
import com.smush.core.SignedRelease
import java.io.IOException
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import kotlinx.serialization.json.*
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Android deployment-ack robustness (AND-ACK-001..005). Drives [HostRepository.sync] against
 * [StatefulAckApi], a fake that mirrors the server's `/device/ack` state machine (see
 * `checkTransition` and the stale-sequence check in `internal/releases/deploy.go`), including
 * `failed`, `rolled_back`, CONFLICT, STALE_REVISION and 404.
 */
class AckRobustnessTest {

    /**
     * Mirrors the server side of `/device/ack`: one status per sequence starting at `queued`,
     * the full `checkTransition` table (`failed` and `rolled_back` terminal), `STALE_REVISION`
     * for a sequence that is no longer the offered MAX, and 404 for an unknown sequence.
     */
    internal class StatefulAckApi : HostApi {
        val rows = mutableMapOf<Long, String>()
        var current = 0L
        var desiredGeneration = 0L
        var syncResponse = JsonObject(emptyMap())
        val objects = mutableMapOf<String, ByteArray>()
        val objectCalls = mutableListOf<String>()
        var objectHook: ((String) -> Unit)? = null
        /** Every ack attempt, including the ones the state machine rejects. */
        val attempts = mutableListOf<Pair<Long, String>>()
        /** The acks the state machine accepted, in order. */
        val acks = mutableListOf<Pair<Long, String>>()

        override fun refresh(refreshToken: String): JsonObject = buildJsonObject { put("accessToken", "refreshed-access-token") }

        override fun sync(accessToken: String): JsonObject = syncResponse

        override fun ack(accessToken: String, body: JsonObject): JsonObject {
            val sequence = body.getValue("sequence").jsonPrimitive.long
            val status = body.getValue("status").jsonPrimitive.content
            attempts.add(sequence to status)
            val from = rows[sequence]
                ?: throw ApiException(404, "NOT_FOUND", null, "device has no deployment sequence $sequence")
            if (sequence != current) {
                throw ApiException(409, "STALE_REVISION", null, "sequence $sequence is not current (current is $current)")
            }
            if (!transitionAllowed(from, status)) {
                throw ApiException(409, "CONFLICT", null, "deployment cannot move from $from to $status")
            }
            if (status == "healthy") {
                val observed = body["observedGeneration"]?.jsonPrimitive?.long
                if (observed == null) {
                    throw ApiException(400, "INVALID_ARGUMENT", null, "a healthy ack must report the observed generation")
                }
                if (observed != desiredGeneration) {
                    throw ApiException(415, "INCOMPATIBLE", null,
                        "device reported healthy on generation $observed but generation $desiredGeneration was staged")
                }
            }
            if (status == "rolled_back" && (body["detail"]?.jsonPrimitive?.content ?: "").isBlank()) {
                throw ApiException(400, "INVALID_ARGUMENT", null, "a rolled_back ack must explain the local fallback")
            }
            rows[sequence] = status
            acks.add(sequence to status)
            return buildJsonObject { put("ok", true) }
        }

        override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long): ByteArray {
            objectCalls.add(hash)
            objectHook?.invoke(hash)
            val bytes = objects[hash] ?: error("Missing object $hash")
            require(bytes.size.toLong() == expectedBytes) { "Size mismatch for $hash" }
            return bytes
        }

        override fun replay(accessToken: String, item: OutboxItem) {}

        private fun transitionAllowed(from: String, to: String): Boolean = when {
            from == to -> true
            from == "queued" -> to in setOf("downloading", "blocked", "failed")
            from == "downloading" -> to in setOf("activating", "blocked", "failed")
            from == "activating" -> to in setOf("healthy", "failed", "blocked")
            from == "blocked" -> to in setOf("downloading", "failed", "rolled_back")
            from == "healthy" || from == "failed" -> to == "rolled_back"
            else -> false // rolled_back is terminal
        }

        fun attemptsFor(sequence: Long): List<String> = attempts.filter { it.first == sequence }.map { it.second }

        fun statusesFor(sequence: Long): List<String> = acks.filter { it.first == sequence }.map { it.second }
    }

    private fun withStatus(app: JsonObject, status: String): JsonObject = JsonObject(app.toMutableMap().apply {
        val deployment = app.getValue("deployment").jsonObject
        put("deployment", JsonObject(deployment.toMutableMap().apply { put("status", JsonPrimitive(status)) }))
    })

    private fun releaseDir(fixture: HostRepositorySyncTest, id: String): Path =
        AppConfigCache.releaseDir(fixture.tempDir, id)

    private fun stateOf(dir: Path, sequence: Long): String? {
        val file = dir.resolve("ack-$sequence")
        return if (Files.exists(file)) Files.readString(file) else null
    }

    // ---- Self-contained wiring fakes (HostRepositorySyncTest.makeDeps takes its own FakeHostApi) ----

    private class MemoryCredentials(initial: String) : CredentialStorage {
        private var value: String = initial
        override fun read(): String? = value
        override fun write(value: String) { this.value = value }
    }

    private class MemoryAppStorage : AppKeyValueStorage {
        private val values = mutableMapOf<String, String>()
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) { values[key] = value }
        override fun delete(key: String) { values.remove(key) }
        override fun wipe() { values.clear() }
        override fun close() = Unit
    }

    private class InMemoryOutboxStore : OutboxStore {
        private val items = linkedMapOf<String, OutboxItem>()

        @Synchronized
        override fun <T> transaction(block: OutboxTransaction.() -> T): T {
            val working = LinkedHashMap(items)
            val tx = object : OutboxTransaction {
                override fun all(): List<OutboxItem> = working.values.toList()
                override fun put(item: OutboxItem) { working[item.id] = item }
                override fun delete(id: String) { working.remove(id) }
            }
            val result = tx.block()
            items.clear()
            items.putAll(working)
            return result
        }
    }

    /** Guest that renders one valid UI commit on start. */
    private class CommitEngine(private val onPost: (String) -> Unit, private val commit: String) : JsEngine {
        override fun eval(source: String): CompletableFuture<Unit> = CompletableFuture.completedFuture(Unit)
        override fun start(): CompletableFuture<Unit> = CompletableFuture.supplyAsync { onPost(commit) }
        override fun deliver(json: String): CompletableFuture<Unit> = CompletableFuture.completedFuture(Unit)
        override fun close() = Unit
    }

    private fun enrolledCredentialsJson(key: HostRepositorySyncTest.TestKeyFixture): String = buildJsonObject {
        put("server", "https://smush.test")
        put("serverId", "srv-test-1")
        put("credentials", buildJsonObject {
            put("accessToken", "fake-access-token")
            put("refreshToken", "fake-refresh-token")
            put("deviceId", "dev-test-1")
            put("serverId", "srv-test-1")
            put("pairingServerId", "srv-test-1")
            put("trustRoot", buildJsonArray {
                add(buildJsonObject {
                    put("keyId", key.keyId)
                    put("publicKey", key.publicKeyBase64)
                    put("status", "active")
                })
            })
        })
    }.toString()

    private fun makeDeps(fixture: HostRepositorySyncTest, key: HostRepositorySyncTest.TestKeyFixture, api: StatefulAckApi): HostDeps =
        HostDeps(
            credentials = MemoryCredentials(enrolledCredentialsJson(key)),
            prefs = HostRepositorySyncTest.FakeHostPrefs(),
            filesDir = { fixture.tempDir },
            apiFactory = { _, _ -> api },
            engineFactory = { onPost -> CommitEngine(onPost, fixture.validUiCommitMessage()) },
            storageFactory = { MemoryAppStorage() },
            outbox = { Outbox(InMemoryOutboxStore()) },
            generations = ConcurrentHashMap(),
            bootTimeoutMs = 200L,
        )

    /**
     * AND-ACK-001: the server closes sequence 1 at `failed`; the poisoned sequence must be
     * recorded terminal without failing the sync, repeated syncs must not re-download, re-ack or
     * throw, and a re-deploy (new sequence) must install normally.
     */
    @Test fun poisonedSequenceIsTerminalAndNewerSequenceInstalls() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "33333333-3333-4333-8333-333333333333"
            val one = "bundle-one".toByteArray()
            val two = "bundle-two".toByteArray()
            val r1 = fixture.signRelease(key, "test.app", id, 1, one)
            val r2 = fixture.signRelease(key, "test.app", id, 2, two)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(one)] = one
            api.objects[fixture.sha256Ref(two)] = two
            var downloads = 0
            api.objectHook = { if (downloads++ == 0) throw IOException("flaky first download") }
            fun offer(sequence: Long, generation: Long, release: SignedRelease) {
                api.rows.putIfAbsent(sequence, "queued")
                api.current = sequence
                api.desiredGeneration = generation
                api.syncResponse = fixture.syncResponseJson(listOf(withStatus(fixture.appEntry(id, sequence, generation, release), api.rows.getValue(sequence))))
            }
            val base = makeDeps(fixture, key, api)
            fun repo() = HostRepository(base.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }
            val dir = releaseDir(fixture, id)

            // Pass 1: the download flaps right after the accepted downloading ack; the client
            // reports the deployment failed and the server closes sequence 1 at `failed`.
            offer(1, 1, r1)
            val first = runCatching { repo().sync() }.exceptionOrNull()
            assertNotNull(first)
            assertEquals("failed", api.rows[1])
            assertEquals("downloading\ntrue", stateOf(dir, 1))

            // Pass 2: sync reports the failed sequence; it is recorded terminal without an ack.
            offer(1, 1, r1)
            val attemptsBefore = api.attempts.size
            repo().sync()
            assertEquals(emptyList<String>(), api.attempts.drop(attemptsBefore).map { it.second })
            assertEquals("failed", api.rows[1]) // the server row never left `failed`
            assertEquals("terminal\nfalse", stateOf(dir, 1))

            // Pass 3: the same closed sequence again — no download, no ack, no error.
            val attemptsAfter = api.attempts.size
            val downloadsAfter = api.objectCalls.size
            repo().sync()
            assertEquals(attemptsAfter, api.attempts.size)
            assertEquals(downloadsAfter, api.objectCalls.size)

            // Pass 4: the re-deploy opens a new sequence, which installs normally.
            offer(2, 2, r2)
            repo().sync()
            assertEquals("healthy", api.rows[2])
            assertEquals(listOf("downloading", "activating", "healthy"), api.statusesFor(2))
            assertEquals("bundle-two", repo().bundle(id))
        } finally {
            fixture.tearDown()
        }
    }

    @Test fun lostJournalResumesFromActivating() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "88888888-8888-4888-8888-888888888888"
            val bundle = "bundle-resume".toByteArray()
            val release = fixture.signRelease(key, "test.app", id, 1, bundle)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(bundle)] = bundle
            api.rows[1] = "activating"
            api.current = 1
            api.desiredGeneration = 1
            api.syncResponse = fixture.syncResponseJson(listOf(withStatus(fixture.appEntry(id, 1, 1, release), "activating")))
            val repo = HostRepository(makeDeps(fixture, key, api)) { _, rendered -> rendered() }
            repo.sync()
            assertEquals("healthy", api.rows[1])
            assertEquals(listOf("activating", "healthy"), api.attemptsFor(1))
            assertEquals("bundle-resume", repo.bundle(id))
        } finally { fixture.tearDown() }
    }

    @Test fun oldServerConflictSkipsOnlyThatAck() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "99999999-9999-4999-8999-999999999999"
            val bundle = "bundle-legacy".toByteArray()
            val release = fixture.signRelease(key, "test.app", id, 1, bundle)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(bundle)] = bundle
            api.rows[1] = "activating"
            api.current = 1
            api.desiredGeneration = 1
            api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, release)))
            val repo = HostRepository(makeDeps(fixture, key, api)) { _, rendered -> rendered() }
            repo.sync()
            assertEquals(listOf("downloading", "activating", "healthy"), api.attemptsFor(1))
            assertEquals("healthy", api.rows[1])
        } finally { fixture.tearDown() }
    }

    /**
     * STALE_REVISION and 404 close a sequence (AND-ACK-001), and a
     * newer/current sequence still installs.
     */
    @Test fun staleAndUnknownSequenceAcksAreTerminalAndNewerSequenceInstalls() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "77777777-7777-4777-8777-777777777777"
            val one = "bundle-one".toByteArray()
            val two = "bundle-two".toByteArray()
            val r1 = fixture.signRelease(key, "test.app", id, 1, one)
            val r2 = fixture.signRelease(key, "test.app", id, 2, two)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(one)] = one
            api.objects[fixture.sha256Ref(two)] = two
            fun offer(sequence: Long, generation: Long, release: SignedRelease) {
                api.rows.putIfAbsent(sequence, "queued")
                api.current = sequence
                api.desiredGeneration = generation
                api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, sequence, generation, release)))
            }
            val base = makeDeps(fixture, key, api)
            fun repo() = HostRepository(base.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }
            val dir = releaseDir(fixture, id)

            // A stale sync response still offers sequence 1 after the server moved to 2:
            // STALE_REVISION closes sequence 1 locally, and the sync does not fail.
            api.rows[1] = "queued"
            api.rows[2] = "queued"
            api.current = 2
            api.desiredGeneration = 2
            api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, r1)))
            repo().sync()
            assertEquals(listOf("downloading"), api.attemptsFor(1))
            assertEquals("terminal\nfalse", stateOf(dir, 1))

            // A fresh sync offers the current sequence; it installs normally.
            offer(2, 2, r2)
            repo().sync()
            assertEquals("healthy", api.rows[2])
            assertEquals("bundle-two", repo().bundle(id))

            // The server lost the row (e.g. re-enrolled device): an ack the client still owes
            // gets 404, the sequence closes locally, and the sync still succeeds.
            Files.writeString(dir.resolve("ack-2"), "healthy\nfalse")
            api.rows.clear()
            repo().sync()
            assertEquals("terminal\nfalse", stateOf(dir, 2))
        } finally {
            fixture.tearDown()
        }
    }

    /**
     * AND-ACK-002: a journal write failure after a successful delivery is best-effort — the sync
     * succeeds, no temp file leaks, and the next sync re-sends the same state, which the server
     * accepts idempotently.
     */
    @Test fun journalWriteFailureAfterDeliveryDoesNotFailSync() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "44444444-4444-4444-8444-444444444444"
            val one = "bundle-one".toByteArray()
            val release = fixture.signRelease(key, "test.app", id, 1, one)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(one)] = one
            api.rows[1] = "queued"
            api.current = 1
            api.desiredGeneration = 1
            api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, release)))
            // The disk fills up exactly on the accepted write of the healthy ack: the send has
            // already succeeded by then.
            val io = object : CacheIo by RealCacheIo {
                var armed = true

                override fun write(path: Path, bytes: ByteArray) {
                    val name = path.fileName.toString().removePrefix(".")
                    if (armed && name.startsWith("ack-") && String(bytes, Charsets.UTF_8) == "healthy\ntrue") {
                        armed = false
                        throw IOException("synthetic ENOSPC after the healthy delivery")
                    }
                    RealCacheIo.write(path, bytes)
                }
            }
            val base = makeDeps(fixture, key, api).copy(cacheIo = io)
            fun repo() = HostRepository(base.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }
            val dir = releaseDir(fixture, id)

            // The sync succeeds even though the accepted journal write was lost.
            repo().sync()
            assertEquals("healthy", api.rows[1])
            assertEquals(listOf("downloading", "activating", "healthy"), api.statusesFor(1))
            assertEquals("healthy\nfalse", stateOf(dir, 1)) // the acceptance was not durable
            assertTrue((dir.toFile().list() ?: emptyArray()).none { it.startsWith(".ack-") })

            // The next sync re-sends the same state, which the server accepts idempotently.
            val attemptsBefore = api.attempts.size
            repo().sync()
            assertEquals(listOf("healthy"), api.attempts.drop(attemptsBefore).map { it.second })
            assertEquals("healthy\ntrue", stateOf(dir, 1))
            assertEquals("bundle-one", repo().bundle(id))
        } finally {
            fixture.tearDown()
        }
    }

    /**
     * AND-ACK-003: a journal write failure before the send is a retryable local error — no ack
     * reaches the server (in particular no `failed`), nothing is downloaded, and once the disk
     * recovers the same transition is retried and the install completes.
     */
    @Test fun preSendJournalWriteFailureIsRetryableAndNeverReportsFailed() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "55555555-5555-4555-8555-555555555555"
            val one = "bundle-one".toByteArray()
            val release = fixture.signRelease(key, "test.app", id, 1, one)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(one)] = one
            api.rows[1] = "queued"
            api.current = 1
            api.desiredGeneration = 1
            api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, release)))
            // The disk cannot take any intent (pre-send) journal write.
            val broken = object : CacheIo by RealCacheIo {
                override fun write(path: Path, bytes: ByteArray) {
                    val name = path.fileName.toString().removePrefix(".")
                    if (name.startsWith("ack-") && String(bytes, Charsets.UTF_8).endsWith("\nfalse")) {
                        throw IOException("synthetic ENOSPC before the ack send")
                    }
                    RealCacheIo.write(path, bytes)
                }
            }
            val brokenDeps = makeDeps(fixture, key, api).copy(cacheIo = broken)
            val error = runCatching {
                HostRepository(brokenDeps.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }.sync()
            }.exceptionOrNull()
            assertNotNull(error)
            // A retryable journal error, not a deployment failure.
            assertTrue(error?.cause is AckProgress.AckJournalException)
            // Nothing reached the server and nothing was downloaded.
            assertTrue(api.attempts.isEmpty())
            assertTrue(api.objectCalls.isEmpty())
            assertEquals("queued", api.rows[1])

            // Once the disk recovers the same transition is retried and the install completes.
            val fixed = brokenDeps.copy(cacheIo = RealCacheIo)
            HostRepository(fixed.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }.sync()
            assertEquals("healthy", api.rows[1])
            assertEquals(listOf("downloading", "activating", "healthy"), api.statusesFor(1))
            assertEquals("bundle-one", HostRepository(fixed.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }.bundle(id))
        } finally {
            fixture.tearDown()
        }
    }

    /**
     * AND-ACK-005: after a committed ready() the leftover `.ack-*.tmp` temp files and the
     * journals of older sequences are deleted; the journals of newer sequences are kept.
     */
    @Test fun committedInstallSweepsOldAckJournalsAndTempFiles() {
        val fixture = HostRepositorySyncTest().also { it.setUp() }
        try {
            val key = fixture.loadTestSigningKey()
            val id = "66666666-6666-4666-8666-666666666666"
            val one = "bundle-one".toByteArray()
            val two = "bundle-two".toByteArray()
            val r1 = fixture.signRelease(key, "test.app", id, 1, one)
            val r2 = fixture.signRelease(key, "test.app", id, 2, two)
            val api = StatefulAckApi()
            api.objects[fixture.sha256Ref(one)] = one
            api.objects[fixture.sha256Ref(two)] = two
            fun offer(sequence: Long, generation: Long, release: SignedRelease) {
                api.rows.putIfAbsent(sequence, "queued")
                api.current = sequence
                api.desiredGeneration = generation
                api.syncResponse = fixture.syncResponseJson(listOf(fixture.appEntry(id, sequence, generation, release)))
            }
            val base = makeDeps(fixture, key, api)
            fun repo() = HostRepository(base.copy(generations = ConcurrentHashMap())) { _, rendered -> rendered() }
            val dir = releaseDir(fixture, id)
            Files.createDirectories(dir)
            Files.writeString(dir.resolve("ack-0"), "terminal\nfalse") // an older sequence
            Files.writeString(dir.resolve(".ack-leak-123.tmp"), "") // a leaked temp file
            Files.writeString(dir.resolve("ack-9"), "downloading\nfalse") // a future sequence: keep
            offer(1, 1, r1)
            repo().sync()
            assertTrue(Files.exists(dir.resolve("ack-1")))
            assertFalse(Files.exists(dir.resolve("ack-0")))
            assertFalse(Files.exists(dir.resolve(".ack-leak-123.tmp")))
            assertTrue(Files.exists(dir.resolve("ack-9")))
            offer(2, 2, r2)
            repo().sync()
            assertFalse(Files.exists(dir.resolve("ack-1")))
            assertTrue(Files.exists(dir.resolve("ack-2")))
            assertTrue(Files.exists(dir.resolve("ack-9")))
        } finally {
            fixture.tearDown()
        }
    }
}
