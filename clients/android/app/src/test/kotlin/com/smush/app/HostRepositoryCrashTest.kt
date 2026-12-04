package com.smush.app

import com.smush.core.CacheIo
import com.smush.core.RealCacheIo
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
        for (boundary in 1..103) {
            val fixture = HostRepositorySyncTest().also { it.setUp() }
            try {
                val key = fixture.loadTestSigningKey()
                val id = "11111111-1111-4111-8111-111111111111"
                val old = "old bundle".toByteArray()
                val new = "new bundle".toByteArray()
                val schema = Json.parseToJsonElement("""{"type":"object","properties":{"units":{"type":"string"}}}""")
                val r1 = fixture.signRelease(key, "test.app", id, 1, old, configSchema = schema)
                val r2 = fixture.signRelease(key, "test.app", id, 2, new, configSchema = schema)
                fun response(seq: Long) = fixture.syncResponseJson(listOf(fixture.appEntry(id, seq, seq,
                    if (seq == 1L) r1 else r2, fixture.appConfig(if (seq == 1L) """{"units":"old"}""" else """{"units":"new"}"""))),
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
                try {
                    repo(base.copy(cacheIo = io, generations = java.util.concurrent.ConcurrentHashMap(), syncBoundary = {
                        if ((boundary == 102 && it == "grants") || (boundary == 103 && it == "config")) throw ProcessDeath()
                    })).sync()
                } catch (_: ProcessDeath) { }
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
                assertEquals("healthy", state)
                if (boundary == 101) assertEquals(2, healthyCount)
            } finally { fixture.tearDown() }
        }
    }
}
