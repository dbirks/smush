package com.smush.app

import com.smush.core.ApiException
import com.smush.core.DebugServerSession
import com.smush.core.DebugSessionStore
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxStore
import com.smush.core.OutboxTransaction
import com.smush.core.RefreshCoordinator
import java.nio.file.Files
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class HostRepositoryRefreshCoordinationTest {
    @Test fun syncAndConcurrentDebugOrCapabilityRefreshShareDeviceLockAndNeverReuseToken() {
        val tempDir = Files.createTempDirectory("smush-repo-refresh")
        val pool = Executors.newFixedThreadPool(2)
        try {
            val serverUrl = "https://smush.test:8443"
            val deviceId = "dev-shared-1"
            val serverId = "srv-shared-1"
            val initialJson = buildJsonObject {
                put("server", serverUrl)
                put("serverId", serverId)
                put("credentials", buildJsonObject {
                    put("accessToken", "access-1")
                    put("refreshToken", "refresh-1")
                    put("deviceId", deviceId)
                    put("serverId", serverId)
                    put("pairingServerId", serverId)
                    put("trustRoot", buildJsonArray {
                        add(buildJsonObject {
                            put("keyId", "k1")
                            put("publicKey", "4Ry0YfM0Mbq/epICGG9BkHZdHiO0RYKpjdwyVvwYnRM=")
                            put("status", "active")
                        })
                    })
                })
            }.toString()

            val credLock = Any()
            val storedCreds = AtomicReference(initialJson)
            val creds = object : CredentialStorage {
                override fun read(): String? = synchronized(credLock) { storedCreds.get() }
                override fun write(value: String) { synchronized(credLock) { storedCreds.set(value) } }
            }
            val sessionStore = object : DebugSessionStore {
                override fun load(): DebugServerSession? = synchronized(credLock) {
                    val saved = Json.parseToJsonElement(storedCreds.get()).jsonObject
                    val c = saved.getValue("credentials").jsonObject
                    DebugServerSession(
                        serverUrl = saved.getValue("server").jsonPrimitive.content,
                        serverId = c["serverId"]?.jsonPrimitive?.contentOrNull,
                        deviceId = c["deviceId"]?.jsonPrimitive?.contentOrNull,
                        accessToken = c.getValue("accessToken").jsonPrimitive.content,
                        refreshToken = c.getValue("refreshToken").jsonPrimitive.content,
                    )
                }

                override fun updateTokens(accessToken: String, refreshToken: String?) {
                    synchronized(credLock) {
                        val saved = Json.parseToJsonElement(storedCreds.get()).jsonObject
                        val c = saved.getValue("credentials").jsonObject
                        val updated = JsonObject(c + buildMap {
                            put("accessToken", kotlinx.serialization.json.JsonPrimitive(accessToken))
                            if (refreshToken != null) {
                                put("refreshToken", kotlinx.serialization.json.JsonPrimitive(refreshToken))
                            }
                        })
                        storedCreds.set(JsonObject(saved + ("credentials" to updated)).toString())
                    }
                }
            }

            // Fake auth server that revokes the entire token family if a refresh token is ever reused.
            val activeAccess = AtomicReference("access-1")
            val activeRefresh = AtomicReference("refresh-1")
            val familyRevoked = AtomicBoolean(false)
            val refreshCalls = AtomicInteger(0)
            val bothSawExpired = CountDownLatch(2)
            val endpointLock = Any()

            fun handleRefresh(refreshToken: String): JsonObject {
                Thread.sleep(60L)
                synchronized(endpointLock) {
                    refreshCalls.incrementAndGet()
                    if (familyRevoked.get() || refreshToken != activeRefresh.get()) {
                        familyRevoked.set(true)
                        throw ApiException(401, "UNAUTHENTICATED", null, "refresh token reused")
                    }
                    activeAccess.set("access-2")
                    activeRefresh.set("refresh-2")
                    return buildJsonObject {
                        put("accessToken", "access-2")
                        put("refreshToken", "refresh-2")
                    }
                }
            }

            fun checkAccessOrThrow401(token: String) {
                if (familyRevoked.get()) throw ApiException(401, "UNAUTHENTICATED", null, "revoked")
                if (token == "access-1" || token != activeAccess.get()) {
                    if (token == "access-1") {
                        bothSawExpired.countDown()
                        bothSawExpired.await(2, TimeUnit.SECONDS)
                    }
                    throw ApiException(401, "UNAUTHENTICATED", null, "expired")
                }
            }

            val prefs = HostRepositorySyncTest.FakeHostPrefs()
            val outboxStore = object : OutboxStore, OutboxTransaction {
                override fun <T> transaction(block: OutboxTransaction.() -> T): T = block(this)
                override fun all(): List<OutboxItem> = emptyList()
                override fun put(item: OutboxItem) = Unit
                override fun delete(id: String) = Unit
            }
            val api = object : HostApi {
                override fun refresh(refreshToken: String): JsonObject = handleRefresh(refreshToken)
                override fun sync(accessToken: String): JsonObject {
                    checkAccessOrThrow401(accessToken)
                    return buildJsonObject {
                        put("protocol", 1)
                        put("serverId", serverId)
                        put("apps", buildJsonArray {})
                        put("grants", buildJsonArray {})
                    }
                }
                override fun ack(accessToken: String, body: JsonObject) = buildJsonObject { put("ok", true) }
                override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long) = ByteArray(0)
                override fun replay(accessToken: String, item: OutboxItem) = Unit
            }
            val repo = HostRepository(
                HostDeps(
                    credentials = creds,
                    prefs = prefs,
                    filesDir = { tempDir },
                    apiFactory = { _, _ -> api },
                    engineFactory = { error("unused") },
                    storageFactory = { error("unused") },
                    outbox = { Outbox(outboxStore) },
                ),
                renderCandidate = { _, done -> done() },
            )

            // Concurrent caller 1: HostRepository.sync()
            val syncFuture = pool.submit<Unit> {
                repo.sync()
            }
            // Concurrent caller 2: capability/debug caller using RefreshCoordinator on the same store
            val capFuture = pool.submit<String> {
                val initial = sessionStore.load()!!
                try {
                    checkAccessOrThrow401(initial.accessToken)
                    initial.accessToken
                } catch (e: ApiException) {
                    assertEquals(401, e.status)
                    val fresh = RefreshCoordinator.refresh(
                        sessionStore = sessionStore,
                        failedAccessToken = initial.accessToken,
                        fallbackServerUrl = initial.serverUrl,
                        fallbackDeviceId = initial.deviceId,
                        fallbackRefreshToken = initial.refreshToken,
                    ) { rt -> handleRefresh(rt) }!!
                    checkAccessOrThrow401(fresh)
                    fresh
                }
            }

            syncFuture.get(10, TimeUnit.SECONDS)
            val capToken = capFuture.get(10, TimeUnit.SECONDS)

            assertFalse(familyRevoked.get())
            assertEquals(1, refreshCalls.get())
            assertEquals("access-2", capToken)
            val finalCreds = sessionStore.load()!!
            assertEquals("access-2", finalCreds.accessToken)
            assertEquals("refresh-2", finalCreds.refreshToken)
            assertTrue(finalCreds.isPaired)
        } finally {
            pool.shutdownNow()
            tempDir.toFile().deleteRecursively()
        }
    }
}
