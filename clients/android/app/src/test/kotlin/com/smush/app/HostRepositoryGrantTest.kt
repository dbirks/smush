package com.smush.app

import com.smush.core.KeyValueStorage
import java.nio.file.Files
import java.nio.file.Path
import java.time.Instant
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Grant parsing and use-time expiry of the Android host (NATIVE-001, NATIVE-013). Every case runs on
 * a fake clock, so a time-limited allow is judged by its instant instead of by "does it expire".
 */
class HostRepositoryGrantTest {
    private val tempDir: Path = Files.createTempDirectory("smush-grants-test")

    /** Host clock the tests move forward; stands in for an instance that simply keeps running. */
    private class FakeClock(var nowMs: Long) {
        fun advance(millis: Long) { nowMs += millis }
    }

    private class FakeCredentials(initial: String? = null) : CredentialStorage {
        private var value: String? = initial
        override fun read(): String? = value
        override fun write(value: String) { this.value = value }
    }

    private class FakeHostPrefs : HostPrefs {
        private val data = ConcurrentHashMap<String, Any>()
        fun seed(key: String, value: Set<String>) { data[key] = value }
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
                    puts.forEach { (key, value) -> data[key] = value }
                    return true
                }
            }
        }
    }

    private class FakeStorage : KeyValueStorage {
        private val values = mutableMapOf<String, String>()
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) { values[key] = value }
        override fun delete(key: String) { values.remove(key) }
    }

    private fun deps(prefs: HostPrefs, credentials: CredentialStorage, clock: FakeClock) = HostDeps(
        credentials = credentials,
        prefs = prefs,
        filesDir = { tempDir },
        apiFactory = { _, _ -> error("no api in a grant test") },
        engineFactory = { error("no engine in a grant test") },
        storageFactory = { error("no storage in a grant test") },
        outbox = { error("no outbox in a grant test") },
        generations = ConcurrentHashMap(),
        clock = { clock.nowMs },
    )

    private fun credentialsOf(deviceId: String?): String = if (deviceId == null) {
        """{"server":"https://smush.test","credentials":{}}"""
    } else {
        """{"server":"https://smush.test","credentials":{"deviceId":"$deviceId"}}"""
    }

    /**
     * Hosts the [grantJson] the way `sync` does — parsed at the current clock and persisted — so the
     * assertions below read what the running broker and outbox would read.
     */
    private fun syncedRepository(grantJson: String, clock: FakeClock, deviceId: String?): HostRepository {
        val prefs = FakeHostPrefs()
        val tokens = HostRepository.parseGrants(Json.parseToJsonElement(grantJson).jsonArray, deviceId, clock.nowMs)
        val editor = prefs.edit()
        tokens.forEach { (id, capabilities) -> editor.putStringSet("$id.grants", capabilities) }
        assertTrue("grant store must commit", editor.commit())
        return HostRepository(deps(prefs, FakeCredentials(credentialsOf(deviceId)), clock))
    }

    @Test fun permanentGrantsMatchAppIdAndDenyWins() {
        val grants = Json.parseToJsonElement("""[
            {"appId":"a","capability":"outbox","decision":"allow"},
            {"appId":"a","capability":"connections","decision":"allow"},
            {"appId":"a","capability":"connections","decision":"deny"},
            {"appId":"b","capability":"connections","decision":"allow"},
            {"appUuid":"a","capability":"ignored","decision":"allow"},
            {"appId":"a","capability":"ignored","decision":"granted"}
        ]""").jsonArray
        assertEquals(
            mapOf("a" to setOf("outbox"), "b" to setOf("connections")),
            HostRepository.parseGrants(grants, "dev-1", 1_700_000_000_000L),
        )
    }

    @Test fun unexpiredTimeLimitedAllowApplies() {
        val clock = FakeClock(1_700_000_000_000L)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"jobs.submit","decision":"allow","expiresAt":"2026-12-31T00:00:00Z"},
            {"appId":"a","capability":"outbox","decision":"allow"}
        ]""", clock, "dev-1")
        assertEquals(setOf("jobs.submit", "outbox"), repo.grants("a"))
    }

    @Test fun expiredMalformedScopedAndRevokedRowsNeverApply() {
        val clock = FakeClock(1_700_000_000_000L)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"gone","decision":"allow","expiresAt":"2001-01-01T00:00:00Z"},
            {"appId":"a","capability":"broken","decision":"allow","expiresAt":"tomorrow"},
            {"appId":"a","capability":"numbered","decision":"allow","expiresAt":17},
            {"appId":"a","capability":"blank","decision":"allow","expiresAt":""},
            {"appId":"a","capability":"otherdevice","decision":"allow","deviceId":"dev-2"},
            {"appId":"a","capability":"revoked","decision":"allow","revokedAt":"2026-12-01T00:00:00Z"},
            {"appId":"a","capability":"kept","decision":"allow","expiresAt":null},
            {"appId":"a","capability":"scopetome","decision":"allow","deviceId":"dev-1","expiresAt":"2026-12-31T00:00:00Z"}
        ]""", clock, "dev-1")
        assertEquals(setOf("kept", "scopetome"), repo.grants("a"))
    }

    @Test fun deviceScopedRowNeedsAKnownDeviceId() {
        // A grant scoped to a device this host cannot prove it is stays denied.
        val clock = FakeClock(1_700_000_000_000L)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"jobs.submit","decision":"allow","deviceId":"dev-1"}
        ]""", clock, null)
        assertEquals(emptySet<String>(), repo.grants("a"))
    }

    @Test fun denyWinsOverATimeLimitedAllow() {
        val clock = FakeClock(1_700_000_000_000L)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"jobs.submit","decision":"allow","expiresAt":"2026-12-31T00:00:00Z"},
            {"appId":"a","capability":"jobs.submit","decision":"deny"}
        ]""", clock, "dev-1")
        assertEquals(emptySet<String>(), repo.grants("a"))
    }

    @Test fun grantsStopApplyingWhenTheRunningClockCrossesTheirExpiry() {
        val expiry = "2026-12-31T00:00:00Z"
        val instant = Instant.parse(expiry).toEpochMilli()
        val clock = FakeClock(1_700_000_000_000L)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"jobs.submit","decision":"allow","expiresAt":"$expiry"},
            {"appId":"a","capability":"outbox","decision":"allow"}
        ]""", clock, "dev-1")

        assertEquals(setOf("jobs.submit", "outbox"), repo.grants("a"))
        clock.advance(instant - clock.nowMs - 1)
        assertEquals("one millisecond before the instant the grant still applies",
            setOf("jobs.submit", "outbox"), repo.grants("a"))
        clock.advance(1)
        assertEquals("at the instant the grant is denied with no new sync", setOf("outbox"), repo.grants("a"))

        // A host restarted after the instant reads the same answer from the stored expiry.
        val prefs = FakeHostPrefs()
        prefs.seed("a.grants", setOf("jobs.submit#$instant", "outbox"))
        assertEquals(setOf("outbox"), HostRepository(deps(prefs, FakeCredentials(), clock)).grants("a"))
    }

    @Test fun brokerDispatchIsRefusedOnceTheRunningClockPassesTheExpiry() {
        val expiry = "2026-12-31T00:00:00Z"
        val clock = FakeClock(Instant.parse(expiry).toEpochMilli() - 60_000)
        val repo = syncedRepository("""[
            {"appId":"a","capability":"storage.local","decision":"allow","expiresAt":"$expiry"}
        ]""", clock, "dev-1")

        val responses = LinkedBlockingQueue<JsonObject>()
        val request = """{"type":"bridge.request","request":{"v":1,"requestId":"g-1","method":"storage.set","methodVersion":1,"args":{"key":"k","value":"v"}}}"""
        HostBridge(FakeStorage(), { repo.grants("a") }) {
            responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject)
        }.use { host ->
            host.post(request)
            val before = responses.poll(3, TimeUnit.SECONDS) ?: error("no bridge.response while the grant was live")
            assertTrue("storage.set denied while the grant was live: $before", before.getValue("ok").jsonPrimitive.boolean)

            clock.advance(60_001)
            host.post(request)
            val after = responses.poll(3, TimeUnit.SECONDS) ?: error("no bridge.response after the grant expired")
            assertFalse("storage.set accepted after the grant expired: $after", after.getValue("ok").jsonPrimitive.boolean)
            assertEquals("DENIED", after.getValue("error").jsonObject.getValue("code").jsonPrimitive.content)
        }
    }

    @Test fun storedTokensAreOnlyHonouredWhenWellFormed() {
        val clock = FakeClock(1_700_000_000_000L)
        val future = clock.nowMs + 60_000
        val prefs = FakeHostPrefs()
        prefs.seed("a.grants", setOf(
            "good", "late#not-a-number", "future#$future", "broken#", "", "#$future", "has space", "x".repeat(129),
        ))
        assertEquals(setOf("good", "future"), HostRepository(deps(prefs, FakeCredentials(), clock)).grants("a"))
        assertEquals(emptySet<String>(), HostRepository.liveGrants(setOf("a#b#c#17"), clock.nowMs))
    }
}
