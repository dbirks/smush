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
        config: () -> JsonElement = { DeviceConfig.EMPTY_RESULT },
    ) = CapabilityBroker(storage, grants, { info() }, haptic, log, null, config)

    /** Stored cache form a host writes for one install (`apps[].config`, CFG-01). */
    private fun cached(
        version: Int = 3,
        values: String = """{"reminderHour":7,"units":"metric","enabled":true}""",
        aliases: String = """{"weather":"OpenWeather connection"}""",
    ): JsonElement = Json.parseToJsonElement("""{"version":$version,"values":$values,"aliases":$aliases}""")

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

    // ---- config ----

    @Test fun configGetServesOnlyValuesAndAliases() {
        val result = broker(config = { cached() }).call("config.get", args("""{}""")).jsonObject
        assertEquals(setOf("values", "aliases"), result.keys)
        assertEquals(7, result.getValue("values").jsonObject.getValue("reminderHour").jsonPrimitive.int)
        assertEquals("metric", result.getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
        assertTrue(result.getValue("values").jsonObject.getValue("enabled").jsonPrimitive.boolean)
        assertEquals("OpenWeather connection", result.getValue("aliases").jsonObject.getValue("weather").jsonPrimitive.content)
    }

    /** Registry parity (AC-27/AC-28): `config.get` carries `grant: null` and works with no grants. */
    @Test fun configGetNeedsNoGrantAndDefaultsToEmptyObjects() {
        val empty = broker(grants = emptySet()).call("config.get", args("""{}""")).jsonObject
        assertEquals(setOf("values", "aliases"), empty.keys)
        assertEquals(JsonObject(emptyMap()), empty.getValue("values"))
        assertEquals(JsonObject(emptyMap()), empty.getValue("aliases"))
        assertEquals("OK", code { broker(grants = emptySet(), config = { cached() }).call("config.get", args("""{}""")) })
        assertEquals("INVALID_ARGUMENT", code { broker(config = { cached() }).call("config.get", args("""{"appId":"other"}""")) })
    }

    @Test fun configGetFailsClosedOnContractViolatingCache() {
        assertEquals("INTERNAL", code { broker(config = { JsonNull }).call("config.get", args("""{}""")) })
        assertEquals("INTERNAL", code { broker(config = { Json.parseToJsonElement("""{"values":{},"aliases":{},"version":"v3"}""") })
            .call("config.get", args("""{}""")) })
        assertEquals("INTERNAL", code { broker(config = { Json.parseToJsonElement("""{"values":{},"aliases":{},"extra":1}""") })
            .call("config.get", args("""{}""")) })
        assertEquals("INTERNAL", code { broker(config = { Json.parseToJsonElement("""{"values":{"Bad Key":1},"aliases":{}}""") })
            .call("config.get", args("""{}""")) })
        assertEquals("INTERNAL", code { broker(config = { throw IllegalStateException("cache file gone") })
            .call("config.get", args("""{}""")) })
    }

    @Test fun configGetReadsTheCacheOnEveryCallSoSyncUpdatesApply() {
        var stored: JsonElement = DeviceConfig.EMPTY_RESULT
        val subject = broker(config = { stored })
        assertEquals(JsonObject(emptyMap()), subject.call("config.get", args("""{}""")).jsonObject.getValue("values"))
        stored = cached(version = 4, values = """{"units":"imperial"}""")
        assertEquals("imperial", subject.call("config.get", args("""{}""")).jsonObject.getValue("values")
            .jsonObject.getValue("units").jsonPrimitive.content)
    }

    // ---- DeviceConfig contract validation (CFG-01) ----

    private fun json(text: String): JsonElement = Json.parseToJsonElement(text)

    @Test fun deviceConfigValidatesCachedPayloads() {
        assertNotNull(DeviceConfig.validate(json("""{"version":0,"values":{},"aliases":{}}""")))
        assertNotNull(DeviceConfig.validate(json("""{"version":7,"values":{"a":[1,"s",null,{"b":false}]},"aliases":{"k-1":"v"}}""")))
        // shape and required members
        assertNull(DeviceConfig.validate(null))
        assertNull(DeviceConfig.validate(json("""{"values":{},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":{},"secrets":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":-1,"values":{},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":"1","values":{},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":[],"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":null}""")))
        assertNull(DeviceConfig.validate(json("""[1,2]""")))
    }

    @Test fun deviceConfigEnforcesRegistryLimits() {
        val tooManyValues = (1..129).joinToString(",") { "\"key$it\":1" }
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{$tooManyValues},"aliases":{}}""")))
        assertNotNull(DeviceConfig.validate(json("""{"version":1,"values":{"key1":1},"aliases":{}}""")))
        val tooManyAliases = (1..33).joinToString(",") { "\"alias$it\":\"x\"" }
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":{$tooManyAliases}}""")))
        // value names follow the config.get output schema
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"Upper":1},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"1bad":1},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"${"a" + "b".repeat(64)}":1},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":1e999},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":{"bad name":"x"}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":{"a":"${"x".repeat(257)}"}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{},"aliases":{"a":1}}""")))
        // jsonValue bounds
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":"${"x".repeat(262145)}"},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":[${List(1025) { "null" }.joinToString(",")}]},"aliases":{}}""")))
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":${"[".repeat(34)}${"]".repeat(34)}},"aliases":{}}""")))
        val manyProperties = (0..1024).joinToString(",") { "\"k$it\":$it" }
        assertNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":{$manyProperties}},"aliases":{}}""")))
        assertNotNull(DeviceConfig.validate(json("""{"version":1,"values":{"a":[1,{"b":null}]},"aliases":{}}""")))
    }

    @Test fun deviceConfigResultAcceptsBothStoredAndWireForms() {
        val stored = json("""{"version":4,"values":{"units":"metric"},"aliases":{}}""")
        val result = DeviceConfig.result(stored)
        assertEquals(setOf("values", "aliases"), result?.keys)
        assertEquals("metric", result!!.getValue("values").jsonObject.getValue("units").jsonPrimitive.content)
        assertNotNull(DeviceConfig.result(json("""{"values":{"units":"metric"},"aliases":{}}""")))
        assertNull(DeviceConfig.result(json("""{"version":4,"values":{"units":"metric"}}""")))
        assertNull(DeviceConfig.result(null))
        assertEquals(DeviceConfig.EMPTY_RESULT, DeviceConfig.result(json("""{"values":{},"aliases":{}}""")))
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
        for (method in listOf("device.info", "device.capabilities", "log.debug", "log.info", "log.warn", "log.error", "haptics.play", "config.get")) {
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
        // A registry method whose grant is missing is DENIED even if Android does not implement it (AC-27);
        // with the grant held, an unimplemented method is UNAVAILABLE; an unknown method is UNAVAILABLE.
        assertEquals("DENIED", code { broker().call("files.list", args("""{}""")) })
        val root = java.nio.file.Files.createTempDirectory("smush-files-broker")
        try {
            val files = JvmFileStorage(root, "test-app")
            val supported = CapabilityBroker(MapStorage(), setOf("storage.files"), { info() }, files = files)
            assertEquals("OK", code { supported.call("files.list", args("""{}""")) })
        } finally { root.toFile().deleteRecursively() }
        assertEquals("UNAVAILABLE", code { broker().call("nope.method", args("""{}""")) })
        assertEquals("UNAVAILABLE", code { broker(grants = setOf("outbox")).call("outbox.enqueue", args("""{}""")) })
    }

    // ---- db.* (K-03) and capabilities.* (SDK-04) ----

    private class FakeCollections(var badResultFor: String? = null) : AppCollectionStorage {
        var lastQuery: Triple<List<DbWhereClause>, List<DbOrderByKey>, Int>? = null
        override fun collections(): JsonElement =
            if (badResultFor == "db.collections") JsonPrimitive("not-an-array")
            else Json.parseToJsonElement("""[{"name":"notes","primaryKey":"id","fields":[{"name":"id","type":"string","indexed":false,"required":true}],"recordCount":1}]""")
        override fun createCollection(name: String, fields: JsonObject, primaryKey: String?): JsonElement =
            if (badResultFor == "db.createCollection") buildJsonObject { put("ok", true) }
            else buildJsonObject { put("name", name); put("created", true); put("version", 1) }
        override fun query(collection: String, where: List<DbWhereClause>, orderBy: List<DbOrderByKey>, limit: Int, cursor: String?): JsonElement {
            lastQuery = Triple(where, orderBy, limit)
            return if (badResultFor == "db.query") buildJsonObject { put("records", JsonArray(emptyList())) }
            else buildJsonObject {
                put("records", Json.parseToJsonElement("""[{"id":"n1","body":"hi"}]"""))
                put("truncated", false)
            }
        }
        override fun insert(collection: String, record: JsonObject): JsonElement =
            if (badResultFor == "db.insert") buildJsonObject { put("id", "bad id"); put("created", true) }
            else buildJsonObject { put("id", "n1"); put("created", true) }
        override fun update(collection: String, id: String, patch: JsonObject): JsonElement =
            buildJsonObject { put("id", id); put("updated", true) }
        override fun delete(collection: String, id: String): JsonElement =
            buildJsonObject { put("id", id); put("deleted", false) }
        override fun transaction(ops: List<DbTransactionOp>): JsonElement =
            buildJsonObject { put("applied", true); put("count", ops.size) }
    }

    @Test fun dbRequiresGrantThenPortAndValidatesArgsAndResults() {
        val sampleCalls = listOf(
            "db.collections" to """{}""",
            "db.createCollection" to """{"name":"notes","fields":{"id":{"type":"string"}}}""",
            "db.query" to """{"collection":"notes"}""",
            "db.insert" to """{"collection":"notes","record":{"id":"n1"}}""",
            "db.update" to """{"collection":"notes","id":"n1","patch":{"id":"n1"}}""",
            "db.delete" to """{"collection":"notes","id":"n1"}""",
            "db.transaction" to """{"ops":[{"op":"delete","collection":"notes","id":"n1"}]}""",
        )
        // Ungranted -> DENIED even when the port is null (AC-27).
        val ungranted = broker(grants = emptySet())
        for ((method, rawArgs) in sampleCalls) {
            assertEquals("$method without storage.db must be DENIED", "DENIED", code { ungranted.call(method, args(rawArgs)) })
        }
        // Granted with null port -> UNAVAILABLE.
        val nullPort = broker(grants = setOf("storage.db"))
        for ((method, rawArgs) in sampleCalls) {
            assertEquals("$method with null port must be UNAVAILABLE", "UNAVAILABLE", code { nullPort.call(method, args(rawArgs)) })
        }
        // Granted with fake port -> OK with validated registry shapes.
        val fake = FakeCollections()
        val wired = CapabilityBroker(MapStorage(), setOf("storage.db"), { info() }, collections = fake)
        for ((method, rawArgs) in sampleCalls) {
            assertEquals("$method with port must be OK", "OK", code { wired.call(method, args(rawArgs)) })
        }
        assertEquals(Triple(emptyList<DbWhereClause>(), emptyList<DbOrderByKey>(), DbArgs.MAX_LIMIT), fake.lastQuery)

        // Argument validation rejects bad identifiers, bounds, and malformed where/ops.
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.createCollection", args("""{"name":"Notes","fields":{"id":{"type":"string"}}}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","where":null}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","where":[]}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","where":[{"field":"a","op":"in","value":1}]}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","where":[{"field":"a","op":"prefix","value":1}]}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","orderBy":[]}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","limit":501}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.query", args("""{"collection":"notes","cursor":"${"c".repeat(257)}"}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.insert", args("""{"collection":"notes","record":{}}""")) })
        assertEquals("INVALID_ARGUMENT", code { wired.call("db.delete", args("""{"collection":"notes","id":"bad id"}""")) })

        // Contract violations from the port are caught as INTERNAL, never forwarded.
        for (method in listOf("db.collections", "db.createCollection", "db.query", "db.insert")) {
            fake.badResultFor = method
            assertEquals("$method malformed port output must fail as INTERNAL", "INTERNAL",
                code { wired.call(method, args(sampleCalls.first { it.first == method }.second)) })
        }
    }

    @Test fun capabilitiesDescribeAndStatusEvaluateGrantAndConfiguration() {
        val noGrantsNullPort = broker(grants = emptySet())
        val described = noGrantsNullPort.call("capabilities.describe", args("""{"method":"db"}""")).jsonObject
        val ids = described.getValue("methods").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content }.toSet()
        assertEquals(
            setOf("db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction"),
            ids,
        )
        assertEquals("NOT_FOUND", code { noGrantsNullPort.call("capabilities.describe", args("""{"method":"nope"}""")) })

        val ungrantedStatus = noGrantsNullPort.call("capabilities.status", args("""{"method":"db.query"}""")).jsonObject
        assertTrue(ungrantedStatus.getValue("supported").jsonPrimitive.boolean)
        assertFalse(ungrantedStatus.getValue("granted").jsonPrimitive.boolean)
        assertFalse(ungrantedStatus.getValue("configured").jsonPrimitive.boolean)
        assertFalse(ungrantedStatus.getValue("available").jsonPrimitive.boolean)
        assertEquals("not_granted", ungrantedStatus.getValue("reason").jsonPrimitive.content)

        val grantedNullPort = broker(grants = setOf("storage.db"))
        val unconfigured = grantedNullPort.call("capabilities.status", args("""{"method":"db.query"}""")).jsonObject
        assertTrue(unconfigured.getValue("supported").jsonPrimitive.boolean)
        assertTrue(unconfigured.getValue("granted").jsonPrimitive.boolean)
        assertFalse(unconfigured.getValue("configured").jsonPrimitive.boolean)
        assertEquals("not_configured", unconfigured.getValue("reason").jsonPrimitive.content)

        val wired = CapabilityBroker(MapStorage(), setOf("db.query"), { info() }, collections = FakeCollections())
        val ready = wired.call("capabilities.status", args("""{"method":"db.query"}""")).jsonObject
        assertTrue(ready.getValue("available").jsonPrimitive.boolean)
        assertNull(ready["reason"])

        val unsupported = wired.call("capabilities.status", args("""{"method":"ai.models"}""")).jsonObject
        assertFalse(unsupported.getValue("supported").jsonPrimitive.boolean)
        assertFalse(unsupported.getValue("available").jsonPrimitive.boolean)
        assertEquals("not_supported", unsupported.getValue("reason").jsonPrimitive.content)
    }
}
