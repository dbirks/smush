package com.smush.app

import com.smush.core.KeyValueStorage
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxStore
import com.smush.core.OutboxTransaction
import com.smush.core.ServerCapabilityClient
import java.nio.file.Files
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class ServerCapabilityWiringTest {
    private class MemoryStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) = Unit
        override fun delete(key: String) = Unit
    }

    private fun testSinks() = BridgeSinks(
        haptic = { false },
        log = { _, _, _ -> },
        deviceInfo = {
            buildJsonObject {
                put("platform", "android")
                put("screenClass", "compact")
                put("runtimeVersion", "1.0.0")
                put("sdkVersion", "1.0.0")
                put("locale", "en-US")
            }
        },
    )

    @Test fun hostBridgeWiresServerClientAndRespectsAppUuidAndGrants() {
        val appUuid = "11111111-2222-4333-8444-555555555555"
        val recorded = mutableListOf<Triple<String, String, String?>>()
        val fakeClient = object : ServerCapabilityClient {
            override suspend fun call(
                method: String,
                args: JsonObject,
                appId: String,
                appUuid: String,
                idempotencyKey: String?,
            ): JsonElement {
                recorded += Triple(method, appUuid, idempotencyKey)
                return Json.parseToJsonElement("""[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1"]}]""")
            }
        }
        val responses = LinkedBlockingQueue<JsonObject>()
        var grants = setOf("connections")

        HostBridge(
            storage = MemoryStorage(),
            grants = { grants },
            sinks = testSinks(),
            appId = appUuid,
            serverClient = fakeClient,
        ) { raw ->
            responses.put(Json.parseToJsonElement(raw).jsonObject.getValue("response").jsonObject)
        }.use { bridge ->
            bridge.post("""{"type":"bridge.request","request":{"v":1,"requestId":"req-1","method":"connections.list","methodVersion":1,"args":{}}}""")
            val okResp = responses.poll(2, TimeUnit.SECONDS)!!
            assertTrue(okResp.getValue("ok").jsonPrimitive.boolean)
            assertEquals("weather", okResp.getValue("result").jsonArray.first().jsonObject.getValue("alias").jsonPrimitive.content)
            assertEquals(listOf(Triple("connections.list", appUuid, null)), recorded)

            grants = emptySet()
            bridge.post("""{"type":"bridge.request","request":{"v":1,"requestId":"req-2","method":"connections.list","methodVersion":1,"args":{}}}""")
            val deniedResp = responses.poll(2, TimeUnit.SECONDS)!!
            assertFalse(deniedResp.getValue("ok").jsonPrimitive.boolean)
            assertEquals("DENIED", deniedResp.getValue("error").jsonObject.getValue("code").jsonPrimitive.content)
        }
    }

    @Test fun hostRepositoryExposesConfiguredServerCapabilityClient() {
        val tempDir = Files.createTempDirectory("smush-wiring-test")
        try {
            var wired: ServerCapabilityClient? = null
            val creds = object : CredentialStorage {
                override fun read(): String? = null
                override fun write(value: String) = Unit
            }
            val prefs = object : HostPrefs {
                override fun allKeys(): Set<String> = emptySet()
                override fun getString(key: String, default: String?): String? = default
                override fun getStringSet(key: String, default: Set<String>): Set<String> = default
                override fun getLong(key: String, default: Long): Long = default
                override fun edit(): HostPrefs.Editor = error("unused")
            }
            val outboxStore = object : OutboxStore, OutboxTransaction {
                override fun <T> transaction(block: OutboxTransaction.() -> T): T = block(this)
                override fun all(): List<OutboxItem> = emptyList()
                override fun put(item: OutboxItem) = Unit
                override fun delete(id: String) = Unit
            }
            val repo = HostRepository(
                HostDeps(
                    credentials = creds,
                    prefs = prefs,
                    filesDir = { tempDir },
                    apiFactory = { _, _ -> error("unused") },
                    engineFactory = { error("unused") },
                    storageFactory = { error("unused") },
                    outbox = { Outbox(outboxStore) },
                    serverCapabilityClient = { wired },
                ),
            )
            assertNull(repo.serverCapabilityClient())
            val fake = object : ServerCapabilityClient {
                override suspend fun call(
                    method: String,
                    args: JsonObject,
                    appId: String,
                    appUuid: String,
                    idempotencyKey: String?,
                ): JsonElement = buildJsonObject { put("ok", true) }
            }
            wired = fake
            assertSame(fake, repo.serverCapabilityClient())
        } finally {
            tempDir.toFile().deleteRecursively()
        }
    }
}
