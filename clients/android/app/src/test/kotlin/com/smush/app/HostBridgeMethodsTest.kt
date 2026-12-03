package com.smush.app

import com.smush.core.CapabilityException
import com.smush.core.DeviceConfig
import com.smush.core.KeyValueStorage
import com.smush.core.StorageOp
import com.smush.core.StoragePage
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/**
 * Guest-visible behaviour of the host bridge (NATIVE-006): every method is answered through the
 * real dispatcher with the contract result shape, denied without a grant, and scoped to one app.
 */
class HostBridgeMethodsTest {

    /** In-memory stand-in for the app-scoped [AppStorage]; `failing` forces one write to fail. */
    private class MemoryStorage(failOn: String? = null) : KeyValueStorage {
        val values = sortedMapOf<String, String>()
        var failing: String? = failOn
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) {
            if (key == failing) throw CapabilityException("QUOTA", "synthetic quota failure")
            values[key] = value
        }
        override fun delete(key: String) { values.remove(key) }
        override fun keys(prefix: String?, limit: Int, cursor: String?): StoragePage {
            val matching = values.keys
                .filter { (prefix == null || it.startsWith(prefix)) && (cursor == null || it > cursor) }
                .sorted()
            val page = matching.take(limit)
            val truncated = matching.size > page.size
            return StoragePage(page, truncated, if (truncated) page.lastOrNull() else null)
        }
        override fun transaction(ops: List<StorageOp>) = com.smush.core.applyStorageTransaction(this, ops)
    }

    private val responses = LinkedBlockingQueue<JsonObject>()

    private fun bridge(
        storage: KeyValueStorage,
        grants: Set<String>,
        sinks: BridgeSinks = BridgeSinks(
            haptic = { true },
            log = { _, _, _ -> },
            deviceInfo = { buildJsonObject {
                put("platform", "android"); put("screenClass", "compact")
                put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
            } },
        ),
        config: () -> JsonElement = { DeviceConfig.EMPTY_RESULT },
    ) = HostBridge(storage, { grants }, sinks = sinks, config = config) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }

    private fun call(host: HostBridge, method: String, args: String): JsonObject {
        host.post("""{"type":"bridge.request","request":{"v":1,"requestId":"$method-${System.nanoTime()}","method":"$method","methodVersion":1,"args":$args}}""")
        return responses.poll(3, TimeUnit.SECONDS) ?: throw AssertionError("no bridge.response for $method")
    }

    private fun JsonObject.errorCode(): String? = this["error"]?.jsonObject?.get("code")?.jsonPrimitive?.content

    private fun JsonObject.result(): JsonObject = getValue("result").jsonObject

    @Test fun newStorageMethodsAreAllowedWithGrantAndDeniedWithout() {
        val cases = mapOf(
            "storage.keys" to """{"prefix":"a."}""",
            "storage.transaction" to """{"ops":[{"op":"set","key":"a","value":1}]}""",
        )
        for ((method, args) in cases) {
            bridge(MemoryStorage(), setOf("storage.local")).use { allowed ->
                val response = call(allowed, method, args)
                assertNull("$method denied despite grant 'storage.local': $response", response.errorCode())
            }
            bridge(MemoryStorage(), emptySet()).use { denied ->
                assertEquals("$method must default deny", "DENIED", call(denied, method, args).errorCode())
            }
        }
    }

    /** The registry marks `device.capabilities` grant-free, so it works with no grants at all (AC-27/AC-30). */
    @Test fun newGrantlessMethodIsAllowedWithoutAnyGrant() {
        bridge(MemoryStorage(), emptySet()).use { host ->
            val response = call(host, "device.capabilities", """{}""")
            assertNull("device.capabilities must not need a grant: $response", response.errorCode())
            assertEquals(listOf("android"), response.result().getValue("targets").jsonArray.map { it.jsonPrimitive.content })
        }
    }

    @Test fun storageKeysPagesThroughTheBridgeAndStaysPerApp() {
        val appA = MemoryStorage().apply { values["a.one"] = "\"1\""; values["a.two"] = "\"2\"" }
        val appB = MemoryStorage().apply { values["b.one"] = "\"1\"" }
        bridge(appA, setOf("storage.local")).use { a ->
            bridge(appB, setOf("storage.local")).use { b ->
                val keysA = call(a, "storage.keys", """{}""").result()
                assertEquals(listOf("a.one", "a.two"), keysA.getValue("keys").jsonArray.map { it.jsonPrimitive.content })
                assertFalse(keysA.getValue("truncated").jsonPrimitive.boolean)
                val keysB = call(b, "storage.keys", """{}""").result()
                assertEquals("b must not see a's keys", listOf("b.one"), keysB.getValue("keys").jsonArray.map { it.jsonPrimitive.content })
                val foreign = call(b, "storage.get", """{"key":"a.two"}""").result()
                assertFalse(foreign.getValue("found").jsonPrimitive.boolean)
                val page = MemoryStorage().apply { for (i in 1..4) values["k$i"] = "\"v\"" }
                bridge(page, setOf("storage.local")).use { paged ->
                    val first = call(paged, "storage.keys", """{"limit":2}""").result()
                    assertEquals(listOf("k1", "k2"), first.getValue("keys").jsonArray.map { it.jsonPrimitive.content })
                    assertTrue(first.getValue("truncated").jsonPrimitive.boolean)
                    assertEquals("k2", first.getValue("cursor").jsonPrimitive.content)
                }
            }
        }
    }

    @Test fun transactionAppliesAtomicallyAndRollsBackThroughTheBridge() {
        val storage = MemoryStorage(failOn = "boom").apply { values["keep"] = "\"before\"" }
        bridge(storage, setOf("storage.local")).use { host ->
            val response = call(host, "storage.transaction",
                """{"ops":[{"op":"set","key":"first","value":1},{"op":"delete","key":"keep"},{"op":"set","key":"boom","value":2}]}""")
            assertEquals("QUOTA", response.errorCode())
            assertFalse("no op may survive", storage.values.containsKey("first"))
            assertEquals("\"before\"", storage.values["keep"])

            val applied = call(host, "storage.transaction",
                """{"ops":[{"op":"set","key":"good","value":"ok"},{"op":"delete","key":"keep"}]}""").result()
            assertTrue(applied.getValue("applied").jsonPrimitive.boolean)
            assertEquals(2, applied.getValue("count").jsonPrimitive.int)
            assertEquals("\"ok\"", storage.values["good"])
            assertFalse(storage.values.containsKey("keep"))
        }
    }

    @Test fun deviceInfoCarriesEveryRequiredField() {
        // Production sinks (no Android context attached): the contract fields must still be complete.
        HostBridge(MemoryStorage(), { emptySet() }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }.use { host ->
            val info = call(host, "device.info", """{}""").result()
            assertEquals(setOf("platform", "screenClass", "runtimeVersion", "sdkVersion", "locale"), info.keys)
            assertEquals("android", info.getValue("platform").jsonPrimitive.content)
            assertTrue(info.getValue("screenClass").jsonPrimitive.content in setOf("compact", "regular"))
            assertTrue(Regex("""^\d+\.\d+\.\d+$""").matches(info.getValue("runtimeVersion").jsonPrimitive.content))
            assertTrue(Regex("""^\d+\.\d+\.\d+$""").matches(info.getValue("sdkVersion").jsonPrimitive.content))
            assertTrue(Regex("""^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*$""").matches(info.getValue("locale").jsonPrimitive.content))
            val caps = call(host, "device.capabilities", """{}""").result()
            assertEquals(listOf("android"), caps.getValue("targets").jsonArray.map { it.jsonPrimitive.content })
            assertEquals(1, caps.getValue("protocolVersion").jsonPrimitive.int)
        }
    }

    @Test fun hapticsAndLogReachPlatformSinksInsteadOfBeingDropped() {
        val played = mutableListOf<String>()
        val logged = mutableListOf<Triple<String, String, JsonElement?>>()
        val sinks = BridgeSinks(haptic = { pattern -> played.add(pattern); true }, log = { level, message, data -> logged.add(Triple(level, message, data)) })
        bridge(MemoryStorage(), emptySet(), sinks = sinks).use { host ->
            assertTrue(call(host, "haptics.play", """{"pattern":"success"}""").result().getValue("played").jsonPrimitive.boolean)
            assertEquals(listOf("success"), played)
            assertEquals("INVALID_ARGUMENT", call(host, "haptics.play", """{"pattern":"tap"}""").errorCode())
            assertTrue(call(host, "log.warn", """{"message":"low battery","data":{"level":2}}""").result().getValue("accepted").jsonPrimitive.boolean)
            assertEquals("warn", logged[0].first)
            assertEquals("low battery", logged[0].second)
            assertEquals(2, logged[0].third!!.jsonObject.getValue("level").jsonPrimitive.int)
        }
        BridgeSinks(haptic = { throw CapabilityException("QUOTA", "too fast") }, log = { _, _, _ -> }).let { rateLimited ->
            bridge(MemoryStorage(), emptySet(), sinks = rateLimited).use { host ->
                assertEquals("QUOTA", call(host, "haptics.play", """{"pattern":"click"}""").errorCode())
            }
        }
        // Grants are only required for the families the registry names: storage.* and outbox.*.
        bridge(MemoryStorage(), emptySet()).use { denied ->
            assertEquals("DENIED", call(denied, "storage.set", """{"key":"k","value":1}""").errorCode())
            assertEquals("DENIED", call(denied, "outbox.status", """{"id":"00000000-0000-0000-0000-000000000000"}""").errorCode())
        }
    }

    @Test fun realPlatformSinksBoundWorkWithoutAndroidServices() {
        assertEquals("compact", AndroidDeviceInfo.screenClassOf(0))
        assertEquals("compact", AndroidDeviceInfo.screenClassOf(360))
        assertEquals("regular", AndroidDeviceInfo.screenClassOf(600))
        assertEquals("regular", AndroidDeviceInfo.screenClassOf(840))
        assertEquals("en-US", AndroidDeviceInfo.localeOf("en-US"))
        assertEquals("de-DE", AndroidDeviceInfo.localeOf("de-DE"))
        assertEquals(AndroidDeviceInfo.FALLBACK_LOCALE, AndroidDeviceInfo.localeOf("150"))
        assertEquals(AndroidDeviceInfo.FALLBACK_LOCALE, AndroidDeviceInfo.localeOf("x".repeat(40)))
        val produced = AndroidDeviceInfo.buildInfo(null, "en-US") as JsonObject
        assertEquals(5, produced.size)
        assertEquals(AndroidDeviceInfo.PLATFORM, produced.getValue("platform").jsonPrimitive.content)
        assertEquals("abc", AndroidLogSink.truncateUtf8("abc", 10))
        assertEquals("", AndroidLogSink.truncateUtf8("abc", 0))
        assertEquals("ab", AndroidLogSink.truncateUtf8("ab", 2))
        assertEquals("日本", AndroidLogSink.truncateUtf8("日本語", 7))
        assertEquals("😀ab", AndroidLogSink.truncateUtf8("😀ab", 6))
        assertEquals("😀a", AndroidLogSink.truncateUtf8("😀ab", 5))
        assertEquals("", AndroidLogSink.truncateUtf8("😀ab", 3))
        val limited = AndroidLogSink.truncateUtf8("x".repeat(5000), AndroidLogSink.MAX_MESSAGE_BYTES)
        assertTrue(limited.length <= AndroidLogSink.MAX_MESSAGE_BYTES)
    }

    @Test fun responsesAlwaysCarryRequestIdAndContractEnvelope() {
        bridge(MemoryStorage(), setOf("storage.local")).use { host ->
            val response = call(host, "storage.delete", """{"key":"absent"}""")
            assertEquals(1, response.getValue("v").jsonPrimitive.int)
            assertTrue(response.getValue("requestId").jsonPrimitive.content.startsWith("storage.delete-"))
            assertTrue(response.getValue("ok").jsonPrimitive.boolean)
            assertFalse(response.result().getValue("deleted").jsonPrimitive.boolean)
            val denied = call(HostBridge(MemoryStorage(), { emptySet() }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }, "storage.set", """{"key":"k","value":1}""")
            assertEquals("DENIED", denied.errorCode())
            val error = denied.getValue("error").jsonObject
            assertEquals("DENIED", error.getValue("code").jsonPrimitive.content)
            assertTrue(error.getValue("message").jsonPrimitive.content.contains("storage.local"))
            assertFalse(error.getValue("retryable").jsonPrimitive.boolean)
        }
    }

    // ---- config.get (CFG-01) ----

    /** Registry parity: `config.get` carries `grant: null`, so no grant is needed (AC-27/AC-28). */
    @Test fun configGetIsGrantFreeAndScopedToTheInstallCache() {
        val cached = Json.parseToJsonElement(
            """{"version":2,"values":{"units":"metric","enabled":true,"nested":{"list":[1,"two",null]}},"aliases":{"weather":"OpenWeather connection"}}"""
        )
        bridge(MemoryStorage(), emptySet(), config = { cached }).use { host ->
            val response = call(host, "config.get", """{}""")
            assertNull("config.get must not need a grant: $response", response.errorCode())
            val result = response.result()
            assertEquals(setOf("values", "aliases"), result.keys)
            assertEquals("metric", result.getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
            assertTrue(result.getValue("values").jsonObject.getValue("enabled").jsonPrimitive.boolean)
            assertEquals(3, result.getValue("values").jsonObject.getValue("nested").jsonObject.getValue("list").jsonArray.size)
            assertEquals("OpenWeather connection", result.getValue("aliases").jsonObject.getValue("weather").jsonPrimitive.content)
            assertEquals("INVALID_ARGUMENT", call(host, "config.get", """{"appId":"other"}""").errorCode())
        }
    }

    /** A bridge with no resolvable install answers the empty config rather than another app's cache. */
    @Test fun configGetWithoutInstallScopeAnswersEmptyObjects() {
        bridge(MemoryStorage(), setOf("storage.local")).use { host ->
            val result = call(host, "config.get", """{}""").result()
            assertEquals(setOf("values", "aliases"), result.keys)
            assertEquals(JsonObject(emptyMap()), result.getValue("values"))
            assertEquals(JsonObject(emptyMap()), result.getValue("aliases"))
        }
        // A cache that violates the contract fails closed instead of leaking raw bytes to the guest.
        bridge(MemoryStorage(), emptySet(), config = { Json.parseToJsonElement("""{"values":{"Bad Name":1},"aliases":{}}""") })
            .use { host -> assertEquals("INTERNAL", call(host, "config.get", """{}""").errorCode()) }
        bridge(MemoryStorage(), emptySet(), config = { throw IllegalStateException("cache unreadable") })
            .use { host -> assertEquals("INTERNAL", call(host, "config.get", """{}""").errorCode()) }
    }

    /**
     * The host-side cache itself: atomic file per install, contract-validated on write, unreadable
     * files read as no config at all, and one install never sees another's values (CFG-01/AC-28).
     */
    @Test fun appConfigCacheIsValidatedAndScopedPerInstall() {
        val temp = java.nio.file.Files.createTempDirectory("smush-install-config")
        try {
            assertTrue(AppConfigCache.write(temp, "com.example.scoped",
                Json.parseToJsonElement("""{"version":1,"values":{"units":"metric"},"aliases":{}}""")))
            assertTrue(AppConfigCache.write(temp, "com.example.other",
                Json.parseToJsonElement("""{"version":1,"values":{"units":"imperial"},"aliases":{}}""")))
            val scoped = AppConfigCache.pathFor(temp, "com.example.scoped")
            assertTrue(scoped.startsWith(temp.resolve("releases")))
            assertEquals("metric", AppConfigCache.read(temp, "com.example.scoped").getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
            assertEquals("imperial", AppConfigCache.read(temp, "com.example.other").getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
            // Invalid payloads never displace the compatible cache.
            assertFalse(AppConfigCache.write(temp, "com.example.scoped",
                Json.parseToJsonElement("""{"version":1,"values":{"BAD":1},"aliases":{}}""")))
            assertFalse(AppConfigCache.write(temp, "com.example.scoped",
                Json.parseToJsonElement("""{"values":{},"aliases":{},"secrets":{"token":"hunter2"}}""")))
            assertFalse(AppConfigCache.write(temp, "com.example.scoped", JsonNull))
            assertEquals("metric", AppConfigCache.read(temp, "com.example.scoped").getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
            java.nio.file.Files.write(scoped, "{not json".toByteArray(Charsets.UTF_8))
            assertEquals(JsonObject(emptyMap()), AppConfigCache.read(temp, "com.example.scoped").getValue("values"))
            java.nio.file.Files.delete(scoped)
            assertEquals(JsonObject(emptyMap()), AppConfigCache.read(temp, "com.example.scoped").getValue("values"))
            // Unresolved install scope reads as an empty config, never as another app's cache.
            assertEquals(DeviceConfig.EMPTY_RESULT, InstallScopedConfig.forBridge(null, MemoryStorage()))
        } finally {
            temp.toFile().deleteRecursively()
        }
    }
}
