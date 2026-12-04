package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Ignore
import org.junit.Test

/**
 * Contract test for `capabilities.describe` / `capabilities.status` on the Android host
 * (SDK-03 / SDK-04, `docs/research/host-coverage.md` gap 6). It mirrors Apple's
 * `testCapabilitiesStatusAndDescribeContract` in
 * `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/CapabilityBrokerStorageTests.swift` case
 * for case: single-method describe, namespace describe, `NOT_FOUND` for unknown targets,
 * `INVALID_ARGUMENT` for bad arguments, the evaluated flags for granted / ungranted / unwired
 * methods, and the rule that discovery never reveals another install's state.
 *
 * Expected rows and versions come from the canonical registry under `protocol/capabilities` (same
 * loader style as `CapabilityRegistryParityTest`), so the generated `CAPABILITY_INFO` table is
 * checked against its source of truth rather than against itself. Where Android answers differently
 * from Apple, the test keeps asserting the registry contract and is `@Ignore`d with a comment
 * naming the difference.
 */
class CapabilityContractTest {

    // ---- fixtures ----

    private class ProbeStorage : KeyValueStorage {
        val values = sortedMapOf<String, String>()
        var writes = 0
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) { writes++; values[key] = value }
        override fun delete(key: String) { writes++; values.remove(key) }
    }

    /** Presence-only db port: the availability probe must read wiring, never touch the store. */
    private class UnusedCollections : AppCollectionStorage {
        private fun untouched(): Nothing =
            throw UnsupportedOperationException("capabilities probes must not touch the db port")

        override fun collections(): JsonElement = untouched()
        override fun createCollection(name: String, fields: JsonObject, primaryKey: String?): JsonElement = untouched()
        override fun query(
            collection: String,
            where: List<DbWhereClause>,
            orderBy: List<DbOrderByKey>,
            limit: Int,
            cursor: String?,
        ): JsonElement = untouched()

        override fun insert(collection: String, record: JsonObject): JsonElement = untouched()
        override fun update(collection: String, id: String, patch: JsonObject): JsonElement = untouched()
        override fun delete(collection: String, id: String): JsonElement = untouched()
        override fun transaction(ops: List<DbTransactionOp>): JsonElement = untouched()
    }

    /** Presence-only files port, same reasoning as [UnusedCollections]. */
    private object UnusedFiles : AppFileStorage {
        override fun call(method: String, args: JsonObject): JsonElement =
            throw UnsupportedOperationException("capabilities probes must not touch the file store")
    }

    private class MemoryOutboxStore : OutboxStore, OutboxTransaction {
        private val rows = linkedMapOf<String, OutboxItem>()
        override fun <T> transaction(block: OutboxTransaction.() -> T): T = synchronized(this) { block(this) }
        override fun all(): List<OutboxItem> = rows.values.toList()
        override fun put(item: OutboxItem) { rows[item.id] = item }
        override fun delete(id: String) { rows.remove(id) }
    }

    /** A paired, wired outbox: the Android stand-in for Apple's `serverId` context field. */
    private fun outboxBridge(): OutboxBridge = OutboxBridge(
        Outbox(MemoryOutboxStore(), { 1_000L }, { 1.0 }),
        "dev.smush.caps",
        { OutboxPairing("srv-1", "acct-1") },
        { 1L },
    )

    private fun info(): JsonElement = buildJsonObject {
        put("platform", "android"); put("screenClass", "compact")
        put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
    }

    /** Broker for one install holding exactly `grants`, with the requested ports wired. */
    private fun broker(
        grants: Set<String>,
        storage: KeyValueStorage = ProbeStorage(),
        outbox: OutboxBridge? = null,
        files: AppFileStorage? = null,
        collections: AppCollectionStorage? = null,
        serverClient: ServerCapabilityClient? = null,
    ) = CapabilityBroker(
        storage, grants, { info() }, outbox = outbox, files = files, collections = collections,
        serverClient = serverClient, appUuid = if (serverClient != null) WIRED_APP_UUID else null,
    )

    /** Server-located methods are configured once a paired client exists; these tests never call it. */
    private object UnusedServerClient : ServerCapabilityClient {
        override suspend fun call(method: String, args: JsonObject, appId: String, appUuid: String, idempotencyKey: String?): JsonElement =
            error("contract tests never reach the server")
    }

    /** Every registry grant held and every host port wired. */
    private fun fullyWired(grants: Set<String> = ALL_GRANTS) =
        broker(grants, outbox = outboxBridge(), files = UnusedFiles, collections = UnusedCollections(), serverClient = UnusedServerClient)

    private fun call(broker: CapabilityBroker, method: String, json: String): JsonElement =
        broker.call(method, Json.parseToJsonElement(json).jsonObject)

    /** Result of `capabilities.status` for one method id. */
    private fun status(broker: CapabilityBroker, method: String): JsonObject =
        call(broker, "capabilities.status", """{"method":"$method"}""").jsonObject

    /** Rows of `capabilities.describe` for one method-or-namespace filter. */
    private fun describe(broker: CapabilityBroker, filter: String): List<JsonObject> =
        call(broker, "capabilities.describe", """{"method":"$filter"}""")
            .jsonObject.getValue("methods").jsonArray.map { it.jsonObject }

    private fun code(block: () -> Any?): String =
        runCatching(block).exceptionOrNull()?.let { failure ->
            (failure as? CapabilityException)?.code ?: "CRASH:${failure::class.java.name}"
        } ?: "OK"

    private fun JsonObject.str(key: String): String? = (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content
    private fun JsonObject.flag(key: String): Boolean? = (this[key] as? JsonPrimitive)?.booleanOrNull
    private fun JsonObject.num(key: String): Long? = (this[key] as? JsonPrimitive)?.longOrNull
    private fun JsonObject.strList(key: String): List<String>? = (this[key] as? JsonArray)?.map { it.jsonPrimitive.content }

    // ---- canonical registry ----

    /** The twelve required `capabilities.describe` output fields plus optional `consent`. */
    private val safeFields = setOf(
        "id", "version", "grant", "targets", "location", "interaction", "offline",
        "timeoutMs", "errors", "sensitive", "consent", "idempotent", "description",
    )

    private val ALL_GRANTS = setOf(
        "ai.chat", "backend", "connections", "jobs.submit", "launcher", "notifications",
        "outbox", "storage.db", "storage.files", "storage.local", "voice",
    )

    private fun registryDir(): File {
        var dir: File? = File(System.getProperty("user.dir")).absoluteFile
        while (dir != null) {
            val candidate = File(dir, "protocol/capabilities")
            if (File(candidate, "capabilities.json").isFile) return candidate
            dir = dir.parentFile
        }
        return File("../../protocol/capabilities")
    }

    /** id -> canonical method object, read from every registry file (catalog.json is a derived index). */
    private fun canonicalMethods(): Map<String, JsonObject> {
        val dir = registryDir()
        val files = dir.listFiles { file: File -> file.extension == "json" && file.name != "catalog.json" }
            ?.toList().orEmpty().sortedBy { it.name }
        assumeTrue("canonical capability registry not found at ${dir.absolutePath}", files.isNotEmpty())
        val rows = linkedMapOf<String, JsonObject>()
        for (file in files) {
            val document = Json.parseToJsonElement(file.readText()).jsonObject
            for (element in document.getValue("methods").jsonArray) {
                val method = element.jsonObject
                val id = method.getValue("id").jsonPrimitive.content
                assertFalse("${file.name} registers duplicate method '$id'", rows.containsKey(id))
                rows[id] = method
            }
        }
        assertTrue("canonical registry is empty", rows.isNotEmpty())
        return rows
    }

    /**
     * Exactly the methods this Android host implements (the broker's private `SUPPORTED` set),
     * spelled out here so drift fails the build in either direction: a method that quietly stops
     * being implemented must stop being advertised as supported.
     */
    private val WIRED_APP_UUID = "00000000-0000-4000-8000-000000000001"

    private val androidSupported = setOf(
        "ai.chat", "backend.request",
        "capabilities.describe", "capabilities.status",
        "config.get", "connections.list", "connections.request",
        "db.collections", "db.createCollection", "db.delete", "db.insert", "db.query", "db.transaction", "db.update",
        "device.capabilities", "device.info",
        "files.list", "files.read", "files.remove", "files.write",
        "haptics.play",
        "jobs.cancel", "jobs.get", "jobs.list", "jobs.submit",
        "log.debug", "log.error", "log.info", "log.warn",
        "outbox.cancel", "outbox.enqueue", "outbox.retry", "outbox.status",
        "storage.delete", "storage.get", "storage.keys", "storage.set", "storage.transaction",
    )

    // ---- capabilities.status (Apple cases cs-1 .. cs-8) ----

    /** cs-1: registered and implemented but ungranted -> `not_granted` on a configured host. */
    @Test fun statusDbQueryWithoutGrantIsSupportedButNotGranted() {
        val result = status(broker(emptySet(), collections = UnusedCollections()), "db.query")
        assertEquals(true, result.flag("supported"))
        assertEquals(true, result.flag("configured"))
        assertEquals(false, result.flag("granted"))
        assertEquals(true, result.flag("online"))
        assertEquals(false, result.flag("available"))
        assertEquals("not_granted", result.str("reason"))
    }

    /** cs-2: grant held and port wired -> available, no reason. */
    @Test fun statusDbQueryWithGrantIsAvailable() {
        val result = status(broker(setOf("storage.db"), collections = UnusedCollections()), "db.query")
        assertEquals(true, result.flag("supported"))
        assertEquals(true, result.flag("configured"))
        assertEquals(true, result.flag("granted"))
        assertEquals(true, result.flag("online"))
        assertEquals(true, result.flag("available"))
        assertNull("an available capability carries no reason", result["reason"])
    }

    /** cs-3: no support on this host -> `not_supported` (Apple agrees). */
    @Test fun statusUnsupportedMethodReportsNotSupported() {
        val result = status(broker(emptySet()), "voice.dictate")
        assertEquals(false, result.flag("supported"))
        assertEquals(false, result.flag("granted"))
        assertEquals(false, result.flag("available"))
        assertEquals("not_supported", result.str("reason"))
    }

    /** cs-4: holding the grant does not make an unimplemented method supported. */
    @Test fun statusUnsupportedMethodWithGrantIsStillNotSupported() {
        val result = status(broker(setOf("voice")), "voice.dictate")
        assertEquals(false, result.flag("supported"))
        assertEquals(true, result.flag("granted"))
        assertEquals(false, result.flag("available"))
        assertEquals("not_supported", result.str("reason"))
    }

    /**
     * cs-5: `outbox` granted but no outbox wired (Apple's unpaired install) -> `not_configured`,
     * never `not_granted`.
     */
    @Test fun statusOutboxWithoutWiredPortReportsNotConfigured() {
        val result = status(broker(setOf("outbox")), "outbox.enqueue")
        assertEquals(true, result.flag("supported"))
        assertEquals(false, result.flag("configured"))
        assertEquals(true, result.flag("granted"))
        assertEquals(false, result.flag("available"))
        assertEquals("not_configured", result.str("reason"))
    }

    /** cs-6: wired and granted outbox -> available, no reason. */
    @Test fun statusOutboxWithWiredPortIsAvailable() {
        val result = status(broker(setOf("outbox"), outbox = outboxBridge()), "outbox.enqueue")
        assertEquals(true, result.flag("supported"))
        assertEquals(true, result.flag("configured"))
        assertEquals(true, result.flag("granted"))
        assertEquals(true, result.flag("available"))
        assertNull("an available capability carries no reason", result["reason"])
    }

    /** cs-8 and friends: `capabilities.status` takes exactly one full lowerCamel method id. */
    @Test fun statusRejectsInvalidArguments() {
        val subject = broker(setOf("storage.db"))
        for (json in listOf(
            """{"method":"db"}""",
            """{"method":"storage"}""",
            """{"method":"Storage.Get"}""",
            """{"method":"db.query.extra"}""",
            """{"method":"1bad.ok"}""",
            """{"method":"${"x".repeat(70)}"}""",
            """{"method":5}""",
            """{"method":null}""",
            """{}""",
            """{"method":"db.query","extra":true}""",
        )) {
            assertEquals("status $json", "INVALID_ARGUMENT", code { call(subject, "capabilities.status", json) })
        }
    }

    /**
     * cs-7: Apple answers `NOT_FOUND` for a well-formed id with no registry record; the Android
     * broker answers `ok` with `supported: false, reason: "not_supported"` instead (the shape the
     * preview provider uses too, see `packages/preview/src/providers/capabilities.ts`). The registry
     * lists `NOT_FOUND` among this method's errors, so Apple's answer is the contract.
     */
    @Ignore("Android reports ok{supported:false,reason:not_supported} for an unregistered method where Apple reports NOT_FOUND (host-coverage gap 6, CapabilityBroker.capabilitiesStatusResult)")
    @Test fun statusUnknownMethodReportsNotFound() {
        assertEquals("NOT_FOUND", code { call(broker(emptySet()), "capabilities.status", """{"method":"nope.missing"}""") })
    }

    /**
     * Apple forces `configured: false` for anything it does not implement; the Android broker
     * derives `configured` from port wiring alone, so `voice.dictate` reports
     * `configured: true, supported: false`.
     */
    @Ignore("Android reports configured:true for unimplemented methods (voice.dictate) where Apple forces configured:false when unsupported (host-coverage gap 6)")
    @Test fun statusUnsupportedMethodIsNotConfigured() {
        assertEquals(false, status(broker(emptySet()), "voice.dictate").flag("configured"))
    }

    /**
     * `CapabilityBroker.call` accepts a grant recorded under the method id itself
     * (`method in grants || grant in grants`) and Apple's `capabilities.status` applies the same
     * rule. The Android status path checks only the registry grant, so it reports `granted: false`
     * for a call that would actually be dispatched — an availability lie in the safe direction.
     */
    @Ignore("capabilities.status ignores the method-name grant form that CapabilityBroker.call accepts, so status.granted disagrees with dispatch (host-coverage gap 6)")
    @Test fun statusGrantFlagMatchesTheDispatchGrantRule() {
        val result = status(broker(setOf("db.query"), collections = UnusedCollections()), "db.query")
        assertEquals(true, result.flag("granted"))
        assertEquals(true, result.flag("available"))
        assertNull(result["reason"])
    }

    // ---- capabilities.describe (Apple cases cd-1 .. cd-3) ----

    /** cd-1: one namespace lists every method of that family with registry metadata. */
    @Test fun describeNamespaceListsEveryDbMethod() {
        val rows = describe(broker(emptySet()), "db")
        assertEquals(7, rows.size)
        assertEquals(
            setOf("db.collections", "db.createCollection", "db.delete", "db.insert", "db.query", "db.transaction", "db.update"),
            rows.mapNotNull { it.str("id") }.toSet(),
        )
        val query = rows.single { it.str("id") == "db.query" }
        assertEquals("storage.db", query.str("grant"))
        assertEquals(5000L, query.num("timeoutMs"))
        assertEquals(true, query.flag("idempotent"))
        assertEquals(1L, query.num("version"))
        assertEquals(listOf("watchos", "ios", "android", "preview"), query.strList("targets"))
        assertEquals("device", query.str("location"))
        assertEquals("works", query.str("offline"))
        assertEquals("query", query.str("interaction"))
    }

    /** cd-2: a single method id describes exactly that method, consent included. */
    @Test fun describeSingleMethodCarriesItsConsentRequirement() {
        val rows = describe(broker(emptySet()), "ai.chat")
        assertEquals(1, rows.size)
        val row = rows.single()
        assertEquals("ai-provider", row.str("consent"))
        assertEquals("ai.chat", row.str("grant"))
        assertEquals(30000L, row.num("timeoutMs"))
        assertEquals(true, row.flag("sensitive"))
        assertEquals(false, row.flag("idempotent"))
    }

    /** cd-3: no registry record -> `NOT_FOUND`, whatever the shape of a well-formed filter. */
    @Test fun describeUnknownTargetReportsNotFound() {
        val subject = broker(setOf("storage.local"))
        for (filter in listOf("nope", "camera", "camera.takePhoto", "storage.getMethod", "storage.getx", "db.queryx")) {
            assertEquals(filter, "NOT_FOUND", code { call(subject, "capabilities.describe", """{"method":"$filter"}""") })
        }
    }

    /** Argument validation for the describe filter (registry input schema and error list). */
    @Test fun describeRejectsInvalidArguments() {
        val subject = broker(setOf("storage.local"))
        for (json in listOf(
            """{"method":"Storage.Get"}""",
            """{"method":"db.query.extra"}""",
            """{"method":"${"x".repeat(70)}"}""",
            """{"method":5}""",
            """{"method":null}""",
            """{}""",
            """{"method":"db","unexpected":true}""",
        )) {
            assertEquals("describe $json", "INVALID_ARGUMENT", code { call(subject, "capabilities.describe", json) })
        }
    }

    /**
     * Every registered method describes back the safe subset of its canonical registry row —
     * `version`, `grant`, `targets`, `timeoutMs`, `errors` and the flags — so the generated
     * `CAPABILITY_INFO` table cannot drift from `protocol/capabilities`, and no
     * `input`/`output`/`limits`/`examples` schema detail leaks. Prose is covered separately by
     * [describeDescriptionsMatchTheCanonicalRegistryText].
     */
    @Test fun describeRowsMatchTheCanonicalRegistryIncludingVersions() {
        val canonical = canonicalMethods()
        val subject = fullyWired(emptySet())
        for ((id, row) in canonical.toSortedMap()) {
            val described = describe(subject, id).single()
            assertEquals("$id describes exactly one row", id, described.str("id"))
            for (field in (safeFields - "description").sorted()) {
                val expected = row[field]
                if (expected == null || expected is JsonNull) {
                    assertTrue("$id must not invent '$field'", described[field] == null || described[field] is JsonNull)
                    continue
                }
                assertNotNull("$id is missing '$field'", described[field])
                assertEquals("$id.$field", expected.toString(), described[field]!!.toString())
            }
            assertTrue("$id leaks non-registry fields: ${described.keys - safeFields}", (described.keys - safeFields).isEmpty())
        }
    }

    /**
     * Registry `description` prose, verbatim. Disabled because the generated mobile tables are stale
     * on one row: `files.remove` gained "Removing a directory path fails with NOT_FOUND." in d480505
     * (canonical `protocol/capabilities/files.json`), which neither the Android `CAPABILITY_INFO`
     * line nor Apple's `CapabilityMetadata` copy carries. That is generated-mirror drift on both
     * mobile hosts rather than an Android-only gap — regenerate both tables, then re-enable.
     */
    @Ignore("files.remove description is stale in the generated Android and Apple tables since d480505 (canonical adds 'Removing a directory path fails with NOT_FOUND.')")
    @Test fun describeDescriptionsMatchTheCanonicalRegistryText() {
        val subject = fullyWired(emptySet())
        for ((id, row) in canonicalMethods().toSortedMap()) {
            assertEquals("$id.description", row.getValue("description").jsonPrimitive.content, describe(subject, id).single().str("description"))
        }
    }

    // ---- supported-set advertisement ----

    /**
     * `capabilities.status` reports `supported: true` for exactly the methods this host implements,
     * so the SDK may branch on it; everything else in the registry answers `not_supported`.
     */
    @Test fun statusAdvertisesExactlyTheMethodsThisHostSupports() {
        val canonical = canonicalMethods()
        val subject = fullyWired(ALL_GRANTS)
        val advertised = linkedSetOf<String>()
        for (id in canonical.keys.sorted()) {
            val result = status(subject, id)
            val supported = result.flag("supported")
            assertNotNull("$id carries a supported flag", supported)
            if (supported == true) {
                advertised += id
                assertNull("$id is supported, so it carries no reason", result.str("reason"))
                assertEquals("$id is online", true, result.flag("online"))
            } else {
                assertEquals("$id reason", "not_supported", result.str("reason"))
                assertEquals("$id cannot be available", false, result.flag("available"))
            }
        }
        assertEquals("supported advertisement drifted from the implemented set", androidSupported, advertised)
        assertTrue("every advertised method has a registry record", advertised.all { it in canonical })
    }

    /** A fully granted, fully wired install sees every implemented method as available. */
    @Test fun statusReportsEverySupportedMethodAvailableWhenWiredAndGranted() {
        val subject = fullyWired(ALL_GRANTS)
        for (id in androidSupported.sorted()) {
            val result = status(subject, id)
            assertEquals("$id supported", true, result.flag("supported"))
            assertEquals("$id configured", true, result.flag("configured"))
            assertEquals("$id granted", true, result.flag("granted"))
            assertEquals("$id available", true, result.flag("available"))
            assertNull("$id carries no reason", result["reason"])
        }
    }

    /** Status results stay inside the `capabilities.status` output schema. */
    @Test fun statusResultsMatchTheRegistryOutputSchema() {
        val subject = broker(setOf("storage.local"))
        val required = setOf("supported", "configured", "granted", "online", "available")
        val reasons = setOf("not_supported", "not_configured", "not_granted", "offline", "user_denied",
            "os_denied", "rate_limited", "platform_unavailable")
        for (id in (androidSupported + setOf("voice.dictate", "ai.chat", "jobs.submit", "ui.alert")).sorted()) {
            val result = status(subject, id)
            val expected = if (result["reason"] == null) required else required + setOf("reason")
            assertEquals("$id status fields", expected, result.keys)
            for (flag in required) assertNotNull("$id.$flag is a boolean", result.flag(flag))
            result.str("reason")?.let { assertTrue("$id reason '$it' is outside the enum", it in reasons) }
        }
    }

    // ---- discovery never leaks another install's scope (SDK-03) ----

    /**
     * `capabilities.*` are grant-free and registry-only: the answer may not depend on what this
     * install holds, on data belonging to another app, or on which ports are wired — beyond the two
     * flags the registry ties to state (`configured` is host wiring, `granted` is this install's
     * grants), and no free-form field is allowed at all.
     */
    @Test fun describeIsIdenticalForEveryInstallAndCarriesNoInstallState() {
        val seeded = ProbeStorage().apply { values["other-app/token"] = "\"fake-secret\"" }
        val rowsByContext = listOf(
            describe(broker(emptySet(), storage = seeded), "storage"),
            describe(fullyWired(ALL_GRANTS), "storage"),
            describe(broker(setOf("storage.local")), "storage"),
        )
        assertEquals(5, rowsByContext.first().size)
        assertEquals("describe must not depend on wiring or grants", rowsByContext.first(), rowsByContext[1])
        assertEquals("describe must not depend on wiring or grants", rowsByContext.first(), rowsByContext[2])
        assertEquals("a discovery probe must not write app storage", 0, seeded.writes)
        for (row in rowsByContext.first()) {
            val id = row.str("id")
            assertTrue("$id carries only registry fields: ${row.keys}", (row.keys - safeFields).isEmpty())
            assertFalse("$id never mentions stored data", row.toString().contains("other-app"))
            assertFalse("$id never mentions stored data", row.toString().contains("fake-secret"))
        }

        // Discovery itself is never denied: the registry records no grant for either method.
        assertNull(CapabilityRegistry.grantFor("capabilities.describe"))
        assertNull(CapabilityRegistry.grantFor("capabilities.status"))
        assertEquals("capabilities.status is grant-free", "OK",
            code { call(broker(emptySet()), "capabilities.status", """{"method":"storage.get"}""") })
    }
}
