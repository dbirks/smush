package com.smush.app

import com.smush.core.CacheIo
import com.smush.core.RealCacheIo
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxPairing
import com.smush.core.OutboxStore
import com.smush.core.OutboxTransaction
import java.nio.file.Path
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class HostRepositoryCrashTest {
    private class ProcessDeath : Error()

    private class FaultIo(private val target: Int) : CacheIo {
        var count = 0
        private inline fun <T> step(block: () -> T): T {
            val result = block()
            if (++count == target) throw ProcessDeath()
            return result
        }
        override fun directories(path: Path) = step { RealCacheIo.directories(path) }
        override fun tempFile(root: Path, prefix: String) = step { RealCacheIo.tempFile(root, prefix) }
        override fun tempDirectory(root: Path, prefix: String) = step { RealCacheIo.tempDirectory(root, prefix) }
        override fun write(path: Path, bytes: ByteArray) = step { RealCacheIo.write(path, bytes) }
        override fun sync(path: Path, directory: Boolean) = step { RealCacheIo.sync(path, directory) }
        override fun move(from: Path, to: Path, replace: Boolean) = step { RealCacheIo.move(from, to, replace) }
        override fun delete(path: Path) = step { RealCacheIo.delete(path) }
    }

    @Test fun restartAfterCacheWritesNeverRegressesAckAndConverges() {
        for (boundary in 1..105) {
            val fixture = HostRepositorySyncTest().also { it.setUp() }
            try {
                val key = fixture.loadTestSigningKey()
                val id = "11111111-1111-4111-8111-111111111111"
                val old = "old bundle".toByteArray()
                val new = "new bundle".toByteArray()
                val schema = Json.parseToJsonElement("""{"type":"object","properties":{"units":{"type":"string"}}}""")
                val r1 = fixture.signRelease(key, "test.app", id, 1, old, configSchema = schema)
                val r2 = fixture.signRelease(key, "test.app", id, 2, new, configSchema = schema)
                fun response(seq: Long) = fixture.syncResponseJson(listOf(JsonObject(fixture.appEntry(id, seq, seq,
                    if (seq == 1L) r1 else r2, fixture.appConfig(if (seq == 1L) """{"units":"old"}""" else """{"units":"new"}""")) + ("isLauncher" to JsonPrimitive(seq == 2L)))),
                    listOf(buildJsonObject { put("appId", id); put("capability", if (seq == 1L) "old" else "new"); put("decision", "allow") }))
                val api = HostRepositorySyncTest.FakeHostApi(response(1))
                api.objects[fixture.sha256Ref(old)] = old
                api.objects[fixture.sha256Ref(new)] = new
                val prefs = HostRepositorySyncTest.FakeHostPrefs()
                val base = fixture.makeDeps(key, api, prefs = prefs) { _, post -> post(fixture.validUiCommitMessage()) }
                fun repo(deps: HostDeps) = HostRepository(deps) { _, rendered -> rendered() }
                repo(base).sync()
                api.syncResponse = response(2)
                var state = "queued"
                var lostHealthy = false
                var healthyCount = 0
                api.ackHook = { body ->
                    val next = body.getValue("status").jsonPrimitive.content
                    assertTrue("backwards $state -> $next at $boundary", next == state ||
                        (state == "queued" && next == "downloading") ||
                        (state == "downloading" && next == "activating") ||
                        (state == "activating" && next == "healthy"))
                    if (next == "healthy") assertEquals("new bundle", repo(base.copy(generations = java.util.concurrent.ConcurrentHashMap())).bundle(id))
                    state = next
                    if (next == "healthy") {
                        healthyCount++
                        if (boundary == 101 && !lostHealthy) {
                            lostHealthy = true
                            throw ProcessDeath() // Server accepted it, but the client lost the response.
                        }
                    }
                }
                val io = FaultIo(if (boundary >= 101) Int.MAX_VALUE else boundary)
                val crashingCredentials = object : CredentialStorage {
                    override fun read() = base.credentials.read()
                    override fun write(value: String) {
                        base.credentials.write(value)
                        if (boundary == 104) throw ProcessDeath()
                    }
                }
                var died = false
                try {
                    repo(base.copy(cacheIo = io, credentials = crashingCredentials, generations = java.util.concurrent.ConcurrentHashMap(), syncBoundary = {
                        if ((boundary == 102 && it == "grants") || (boundary == 103 && it == "config") ||
                            (boundary == 105 && it == "launcher")) throw ProcessDeath()
                    })).sync()
                } catch (_: ProcessDeath) { died = true }
                if (boundary >= 101) assertTrue("missed boundary $boundary", died)
                val restarted = repo(base.copy(generations = java.util.concurrent.ConcurrentHashMap()))
                val active = restarted.bundle(id)
                assertTrue(active == "old bundle" || active == "new bundle")
                val grants = restarted.grants(id)
                assertFalse(if (active == "old bundle") "new" in grants else "old" in grants)
                val config = restarted.cachedConfig(id)["values"]!!.jsonObject["units"]?.jsonPrimitive?.content
                assertFalse(if (active == "old bundle") config == "new" else config == "old")
                restarted.sync()
                assertEquals("new bundle", restarted.bundle(id))
                assertEquals(setOf("new"), restarted.grants(id))
                assertEquals("new", restarted.cachedConfig(id).getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
                assertTrue(restarted.installedWithRoles().single().isLauncher)
                assertEquals("healthy", state)
                if (boundary == 101) assertEquals(2, healthyCount)
            } finally { fixture.tearDown() }
        }
    }

    @Test fun transientAckFailureRetriesSameStateWithoutFailingDeployment() {
        for (failed in listOf("downloading", "activating", "healthy")) {
            val fixture = HostRepositorySyncTest().also { it.setUp() }
            try {
                val key = fixture.loadTestSigningKey()
                val id = "11111111-1111-4111-8111-111111111111"
                val bundle = "new bundle".toByteArray()
                val release = fixture.signRelease(key, "test.app", id, 1, bundle)
                val api = HostRepositorySyncTest.FakeHostApi(fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, release))))
                api.objects[fixture.sha256Ref(bundle)] = bundle
                val deps = fixture.makeDeps(key, api) { _, post -> post(fixture.validUiCommitMessage()) }
                var state = "queued"
                var failedOnce = false
                api.ackHook = { body ->
                    val next = body.getValue("status").jsonPrimitive.content
                    assertTrue("$state -> $next", next == state ||
                        (state == "queued" && next == "downloading") ||
                        (state == "downloading" && next == "activating") ||
                        (state == "activating" && next == "healthy"))
                    if (next == failed && !failedOnce) {
                        failedOnce = true
                        throw java.io.IOException("synthetic network failure")
                    }
                    state = next
                }
                fun repo() = HostRepository(deps.copy(generations = java.util.concurrent.ConcurrentHashMap())) { _, rendered -> rendered() }
                assertNotNull(runCatching { repo().sync() }.exceptionOrNull())
                repo().sync()
                assertTrue(failedOnce)
                assertEquals("healthy", state)
                assertEquals("new bundle", repo().bundle(id))
            } finally { fixture.tearDown() }
        }
    }

    private class CrashOutboxStore : OutboxStore {
        val items = linkedMapOf<String, OutboxItem>()
        var crashOn: String? = null
        override fun <T> transaction(block: OutboxTransaction.() -> T): T {
            val working = LinkedHashMap(items)
            val tx = object : OutboxTransaction {
                override fun all() = working.values.toList()
                override fun put(item: OutboxItem) { working[item.id] = item }
                override fun delete(id: String) { working.remove(id) }
            }
            val result = tx.block()
            val changed = working.values.firstOrNull { items[it.id] != it }
            items.clear(); items.putAll(working)
            if (crashOn != null && changed?.status == crashOn) { crashOn = null; throw ProcessDeath() }
            return result
        }
    }

    @Test fun restartAfterOutboxCommitRetainsReplayIdentity() {
        for (boundary in listOf("sending", "sent")) {
            val fixture = HostRepositorySyncTest().also { it.setUp() }
            try {
                val key = fixture.loadTestSigningKey()
                val id = "11111111-1111-4111-8111-111111111111"
                val bundle = "new bundle".toByteArray()
                val release = fixture.signRelease(key, "test.app", id, 1, bundle)
                val grants = listOf("outbox", "jobs.submit").map { capability ->
                    buildJsonObject { put("appId", id); put("capability", capability); put("decision", "allow") }
                }
                val api = HostRepositorySyncTest.FakeHostApi(fixture.syncResponseJson(listOf(fixture.appEntry(id, 1, 1, release)), grants))
                api.objects[fixture.sha256Ref(bundle)] = bundle
                val store = CrashOutboxStore()
                val outbox = Outbox(store)
                val item = outbox.enqueue(id, OutboxPairing("srv-test-1", "dev-test-1"), 1, "jobs.submit", "{}", "fake-key-1234")
                val deps = fixture.makeDeps(key, api, outbox = outbox) { _, post -> post(fixture.validUiCommitMessage()) }
                store.crashOn = boundary
                try { HostRepository(deps) { _, rendered -> rendered() }.sync(); fail("missed $boundary") } catch (_: ProcessDeath) { }
                val restarted = HostRepository(deps.copy(outbox = { Outbox(store) }, generations = java.util.concurrent.ConcurrentHashMap())) { _, rendered -> rendered() }
                restarted.sync()
                assertEquals("new bundle", restarted.bundle(id))
                assertEquals("sent", Outbox(store).items(id).single().status)
                assertTrue(api.replayed.isNotEmpty())
                assertTrue(api.replayed.all { it.idempotencyKey == item.idempotencyKey })
            } finally { fixture.tearDown() }
        }
    }
}
