package com.smush.core

import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/** Contract-level tests for guest capability dispatch (NATIVE-006): grants, shapes, atomicity, isolation. */
class CapabilityBrokerTest {

    /** App-scoped in-memory store; `failing` makes one write fail so rollback can be observed. */
    private class MapStorage(failOn: String? = null) : KeyValueStorage {
        val values = sortedMapOf<String, String>()
        var failing: String? = failOn
        var transactions = 0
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
        override fun transaction(ops: List<StorageOp>) {
            transactions++
            applyStorageTransaction(this, ops)
        }
    }

    private fun info(platform: String = "android") = buildJsonObject {
        put("platform", platform); put("screenClass", "compact")
        put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
    }

    private fun broker(
        storage: KeyValueStorage = MapStorage(),
        grants: Set<String> = setOf("storage.local", "device", "log", "haptics"),
        haptic: (String) -> Boolean = { true },
        log: (String, String, JsonElement?) -> Unit = { _, _, _ -> },
    ) = CapabilityBroker(storage, grants, { info() }, haptic, log)

    private fun args(json: String) = Json.parseToJsonElement(json).jsonObject

    private fun code(block: () -> Any?): String? =
        runCatching { block() }.exceptionOrNull()?.let { (it as CapabilityException).code } ?: "OK"

    private fun keysOf(element: JsonElement) = element.jsonObject.getValue("keys").jsonArray.map { it.jsonPrimitive.content }

    // ---- storage.keys ----

    @Test fun storageKeysListsSortedKeysWithGrant() {
        val storage = MapStorage().apply { values["b.key"] = "2"; values["a.key"] = "1"; values["other"] = "3" }
        val result = broker(storage).call("storage.keys", args("""{"prefix":"a."}""")).jsonObject
        assertEquals(listOf("a.key"), keysOf(result))
        assertFalse(result.getValue("truncated").jsonPrimitive.boolean)
        assertNull(result["cursor"])
    }

    @Test fun storageKeysPagesAndReportsTruncation() {
        val storage = MapStorage().apply { for (index in 1..5) values["k$index"] = "\"v\"" }
        val page = broker(storage).call("storage.keys", args("""{"limit":2}""")).jsonObject
        assertEquals(listOf("k1", "k2"), keysOf(page))
        assertTrue(page.getValue("truncated").jsonPrimitive.boolean)
        assertEquals("k2", page.getValue("cursor").jsonPrimitive.content)
        val next = broker(storage).call("storage.keys", args("""{"limit":2,"cursor":"k2"}""")).jsonObject
        assertEquals(listOf("k3", "k4"), keysOf(next))
        assertTrue(next.getValue("truncated").jsonPrimitive.boolean)
        assertEquals("k4", next.getValue("cursor").jsonPrimitive.content)
        val last = broker(storage).call("storage.keys", args("""{"limit":2,"cursor":"k4"}""")).jsonObject
        assertEquals(listOf("k5"), keysOf(last))
        assertFalse(last.getValue("truncated").jsonPrimitive.boolean)
        assertNull(last["cursor"])
    }

    @Test fun storageKeysDeniedWithoutGrantAndValidatesArgs() {
        assertEquals("DENIED", code { broker(grants = emptySet()).call("storage.keys", args("""{}""")) })
        assertEquals("DENIED", code { broker(grants = setOf("storage")).call("storage.keys", args("""{}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.keys", args("""{"prefix":"bad prefix"}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.keys", args("""{"limit":0}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.keys", args("""{"limit":"5"}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.keys", args("""{"cursor":"${"x".repeat(300)}"}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.keys", args("""{"unexpected":true}""")) })
    }

    // ---- storage.transaction ----

    @Test fun storageTransactionAppliesEveryOp() {
        val storage = MapStorage().apply { values["gone"] = "\"1\"" }
        val result = broker(storage).call("storage.transaction", args(
            """{"ops":[{"op":"set","key":"a","value":1},{"op":"set","key":"b","value":{"n":[1,2]}},{"op":"delete","key":"gone"}]}""",
        )).jsonObject
        assertTrue(result.getValue("applied").jsonPrimitive.boolean)
        assertEquals(3, result.getValue("count").jsonPrimitive.int)
        assertEquals(setOf("applied", "count"), result.keys)
        assertEquals("1", storage.values["a"])
        assertEquals("""{"n":[1,2]}""", storage.values["b"])
        assertFalse(storage.values.containsKey("gone"))
        assertEquals(1, storage.transactions)
    }

    @Test fun storageTransactionRollsBackEveryOpWhenOneFails() {
        val storage = MapStorage(failOn = "boom").apply { values["keep"] = "\"before\"" }
        assertEquals("QUOTA", code {
            broker(storage).call("storage.transaction", args(
                """{"ops":[{"op":"set","key":"first","value":1},{"op":"set","key":"boom","value":2},{"op":"delete","key":"keep"}]}""",
            ))
        })
        assertFalse("earlier op must not survive", storage.values.containsKey("first"))
        assertEquals("\"before\"", storage.values["keep"])
    }

    @Test fun storageTransactionDeniedWithoutGrantAndValidatesOps() {
        val oneOp = """{"ops":[{"op":"set","key":"a","value":1}]}"""
        assertEquals("DENIED", code { broker(grants = setOf("device")).call("storage.transaction", args(oneOp)) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":[]}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":{}}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":[{"op":"set","key":"a"}]}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":[{"op":"nope","key":"a"}]}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":[{"op":"set","key":"bad key","value":1}]}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("storage.transaction", args("""{"ops":[{"op":"set","key":"a","value":1,"extra":1}]}""")) })
    }

    @Test fun storageTransactionHonoursDeleteWithoutValue() {
        val storage = MapStorage()
        assertEquals("OK", code { broker(storage).call("storage.transaction", args("""{"ops":[{"op":"delete","key":"absent"}]}""")) })
        assertEquals(1, broker(storage).call("storage.transaction", args("""{"ops":[{"op":"delete","key":"absent"}]}""")).jsonObject.getValue("count").jsonPrimitive.int)
    }

    // ---- cross-app isolation ----

    @Test fun storageKeysNeverCrossAppBoundaries() {
        val a = MapStorage().apply { values["a.shared"] = "\"a\""; values["a.secret"] = "\"a-secret\"" }
        val b = MapStorage().apply { values["b.shared"] = "\"b\"" }
        assertEquals(listOf("a.secret", "a.shared"), keysOf(broker(a).call("storage.keys", args("""{}"""))))
        assertEquals(listOf("b.shared"), keysOf(broker(b).call("storage.keys", args("""{}"""))))
        val absent = broker(b).call("storage.get", args("""{"key":"a.secret"}""")).jsonObject
        assertFalse(absent.getValue("found").jsonPrimitive.boolean)
        assertNull(absent["value"])
    }

    @Test fun storageTransactionIsAppScoped() {
        val a = MapStorage().apply { values["a.key"] = "\"1\"" }
        val b = MapStorage()
        broker(b).call("storage.transaction", args("""{"ops":[{"op":"set","key":"a.key","value":2}]}"""))
        assertEquals("\"1\"", a.values["a.key"])
        assertEquals("2", b.values["a.key"])
    }

    // ---- device ----

    @Test fun deviceCapabilitiesAdvertisesHostTargetAndVersions() {
        val result = broker().call("device.capabilities", args("""{}""")).jsonObject
        assertEquals(listOf("android"), result.getValue("targets").jsonArray.map { it.jsonPrimitive.content })
        assertEquals(1, result.getValue("protocolVersion").jsonPrimitive.int)
        assertEquals("1.0.0", result.getValue("runtimeVersion").jsonPrimitive.content)
        assertEquals("1.0.0", result.getValue("sdkVersion").jsonPrimitive.content)
        assertEquals(setOf("targets", "protocolVersion", "runtimeVersion", "sdkVersion"), result.keys)
    }

    @Test fun deviceCapabilitiesNeedsNoGrantBecauseRegistrySaysSo() {
        assertEquals("OK", code { broker(grants = emptySet()).call("device.capabilities", args("""{}""")) })
        assertEquals("OK", code { broker(grants = setOf("storage.local")).call("device.capabilities", args("""{}""")) })
    }

    @Test fun deviceInfoReturnsEveryRequiredFieldOnly() {
        val result = broker().call("device.info", args("""{}""")).jsonObject
        assertEquals(setOf("platform", "screenClass", "runtimeVersion", "sdkVersion", "locale"), result.keys)
        assertEquals("android", result.getValue("platform").jsonPrimitive.content)
    }

    @Test fun deviceInfoRejectsContractViolations() {
        val missing = CapabilityBroker(MapStorage(), setOf("device"), { buildJsonObject { put("platform", "android") } })
        assertEquals("INTERNAL", code { missing.call("device.info", args("""{}""")) })
        val malformed = CapabilityBroker(MapStorage(), setOf("device"), { buildJsonObject {
            put("platform", "android"); put("screenClass", "wide")
            put("runtimeVersion", "14"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
        } })
        assertEquals("INTERNAL", code { malformed.call("device.info", args("""{}""")) })
        val notAnObject = CapabilityBroker(MapStorage(), setOf("device"), { JsonNull })
        assertEquals("INTERNAL", code { notAnObject.call("device.capabilities", args("""{}""")) })
    }

    // ---- haptics and log ----

    @Test fun hapticsPlaysContractPatterns() {
        val played = mutableListOf<String>()
        val result = broker(haptic = { pattern -> played.add(pattern); true }).call("haptics.play", args("""{"pattern":"success"}""")).jsonObject
        assertEquals(listOf("success"), played)
        assertTrue(result.getValue("played").jsonPrimitive.boolean)
        assertEquals(setOf("played"), result.keys)
        val silent = broker(haptic = { false }).call("haptics.play", args("""{"pattern":"click"}""")).jsonObject
        assertFalse(silent.getValue("played").jsonPrimitive.boolean)
        assertTrue(silent.getValue("simulated").jsonPrimitive.boolean)
        assertEquals("INVALID_ARGUMENT", code { broker().call("haptics.play", args("""{"pattern":"tap"}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("haptics.play", args("""{}""")) })
        assertEquals("OK", code { broker(grants = emptySet(), haptic = { true }).call("haptics.play", args("""{"pattern":"click"}""")) })
    }

    @Test fun hapticsSurfacesHostQuotaAndSwallowsCrashes() {
        assertEquals("QUOTA", code { broker(haptic = { throw CapabilityException("QUOTA", "too fast") })
            .call("haptics.play", args("""{"pattern":"click"}""")) })
        assertFalse(broker(haptic = { throw IllegalStateException("service gone") })
            .call("haptics.play", args("""{"pattern":"click"}""")).jsonObject.getValue("played").jsonPrimitive.boolean)
    }

    @Test fun logAcceptsBoundedMessagesAndReturnsAccepted() {
        val seen = mutableListOf<Triple<String, String, JsonElement?>>()
        val call = broker(log = { level, message, data -> seen.add(Triple(level, message, data)) })
            .call("log.info", args("""{"message":"app started","data":{"count":3}}""")).jsonObject
        assertEquals("info", seen[0].first)
        assertEquals("app started", seen[0].second)
        assertEquals(3, seen[0].third!!.jsonObject.getValue("count").jsonPrimitive.int)
        assertTrue(call.getValue("accepted").jsonPrimitive.boolean)
        assertEquals(setOf("accepted"), call.keys)
    }

    @Test fun logNeedsNoGrantAndValidatesMessage() {
        assertEquals("INVALID_ARGUMENT", code { broker().call("log.debug", args("""{"message":""}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("log.debug", args("""{}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("log.debug", args("""{"message":42}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker().call("log.debug", args("""{"message":"${"x".repeat(4097)}"}""")) })
        assertEquals("OK", code { broker().call("log.debug", args("""{"message":"${"x".repeat(4096)}"}""")) })
        assertEquals("OK", code { broker(grants = emptySet()).call("log.warn", args("""{"message":"hi"}""")) })
    }

    // ---- existing storage methods keep contract shapes ----

    @Test fun storageMethodsReturnContractShapes() {
        val storage = MapStorage()
        val missing = broker(storage).call("storage.get", args("""{"key":"miss"}""")).jsonObject
        assertEquals(setOf("found"), missing.keys)
        assertFalse(missing.getValue("found").jsonPrimitive.boolean)
        val set = broker(storage).call("storage.set", args("""{"key":"k","value":{"a":1}}""")).jsonObject
        assertTrue(set.getValue("applied").jsonPrimitive.boolean)
        assertEquals(7, set.getValue("sizeBytes").jsonPrimitive.int)
        val got = broker(storage).call("storage.get", args("""{"key":"k"}""")).jsonObject
        assertTrue(got.getValue("found").jsonPrimitive.boolean)
        assertEquals(1, got.getValue("value").jsonObject.getValue("a").jsonPrimitive.int)
        assertTrue(broker(storage).call("storage.delete", args("""{"key":"k"}""")).jsonObject.getValue("deleted").jsonPrimitive.boolean)
        assertFalse(broker(storage).call("storage.delete", args("""{"key":"k"}""")).jsonObject.getValue("deleted").jsonPrimitive.boolean)
        assertEquals("INVALID_ARGUMENT", code { broker(storage).call("storage.get", args("""{"key":"bad key"}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker(storage).call("storage.set", args("""{"key":"k"}""")) })
    }

    /** Registry parity (AC-27/AC-30): `grant: null` methods work with no grants at all. */
    @Test fun grantlessMethodsAreAllowedWithAnEmptyGrantSet() {
        val bare = broker(grants = emptySet(), haptic = { true })
        for (method in listOf("device.info", "device.capabilities", "log.debug", "log.info", "log.warn", "log.error", "haptics.play")) {
            val argsFor = when {
                method.startsWith("log.") -> """{"message":"hello"}"""
                method == "haptics.play" -> """{"pattern":"click"}"""
                else -> """{}"""
            }
            assertEquals("$method must be allowed without a grant", "OK", code { bare.call(method, args(argsFor)) })
        }
    }

    @Test fun grantIsPerMethodFamilyAndDefaultDenyHolds() {
        assertEquals("DENIED", code { broker(grants = emptySet()).call("storage.get", args("""{"key":"k"}""")) })
        assertEquals("DENIED", code { broker(grants = setOf("device", "log", "haptics")).call("storage.set", args("""{"key":"k","value":1}""")) })
        assertEquals("DENIED", code { broker(grants = emptySet()).call("storage.keys", args("""{}""")) })
        assertEquals("DENIED", code { broker(grants = emptySet()).call("storage.transaction", args("""{"ops":[{"op":"delete","key":"k"}]}""")) })
        assertEquals("DENIED", code { broker(grants = emptySet()).call("outbox.status", args("""{"id":"00000000-0000-0000-0000-000000000000"}""")) })
        assertEquals("OK", code { broker(grants = setOf("storage.get")).call("storage.get", args("""{"key":"k"}""")) })
        assertEquals("OK", code { broker(grants = setOf("storage.local")).call("storage.get", args("""{"key":"k"}""")) })
    }

    @Test fun unsupportedMethodsAndMissingOutboxFailClosed() {
        assertEquals("UNAVAILABLE", code { broker().call("files.list", args("""{}""")) })
        assertEquals("UNAVAILABLE", code { broker(grants = setOf("outbox")).call("outbox.enqueue", args("""{}""")) })
    }
}
