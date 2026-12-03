package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

/**
 * AC-27 / NATIVE-006 denial semantics for the Android host. The canonical registry in
 * `protocol/capabilities` decides which grant a method needs, and the two refusal codes are distinct
 * (`protocol/capabilities/README.md` "Field semantics", `internal/httpx` CodeDenied/CodeUnavailable):
 * `DENIED` = this install does not hold the grant, `UNAVAILABLE` = the method cannot run on this host.
 * A missing grant must never be reported as `UNAVAILABLE`, and an unavailable method must never be
 * reported as `DENIED`.
 *
 * Rows are read from the canonical registry (like `FixtureTest` reads the shared fixtures), so a new
 * grant method is covered without editing this file. Call arguments come from each method's own golden
 * example, so an ungranted call can legitimately be refused on the grant rather than on arguments.
 */
class CapabilityDenialTest {

    /** One canonical registry row, flattened to what the denial policy needs. */
    private data class Row(
        val file: String,
        val id: String,
        val grant: String?,
        val targets: List<String>,
        val errors: List<String>,
        val args: JsonObject,
    )

    /** Fail-closed probe: counts writes so a refused call must leave app storage untouched. */
    private class ProbeStorage : KeyValueStorage {
        val values = sortedMapOf<String, String>()
        var writes = 0
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) { writes++; values[key] = value }
        override fun delete(key: String) { writes++; values.remove(key) }
    }

    private fun androidInfo() = buildJsonObject {
        put("platform", "android"); put("screenClass", "compact")
        put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
    }

    /** Broker for one install holding exactly `grants`, over a fresh probe store. */
    private fun brokerWith(grants: Set<String>, storage: ProbeStorage = ProbeStorage()) =
        CapabilityBroker(storage, grants, { androidInfo() })

    private fun codeOf(broker: CapabilityBroker, id: String, args: JsonObject): String =
        runCatching { broker.call(id, args) }
            .exceptionOrNull()
            ?.let { failure -> (failure as? CapabilityException)?.code ?: "CRASH:${failure::class.java.simpleName}" }
            ?: "OK"

    /** Ungranted call for one row: the refusal code, with fail-closed storage asserted. */
    private fun ungrantedCode(row: Row): String {
        val storage = ProbeStorage()
        val code = codeOf(brokerWith(emptySet(), storage), row.id, row.args)
        assertEquals("a refused call must not write app storage: ${row.id}", 0, storage.writes)
        return code
    }

    // ---- registry loading ----

    private val registry: List<Row> by lazy { loadRegistry() }
    private val grantRows: List<Row> get() = registry.filter { it.grant != null }.sortedBy { it.id }

    /** Locates `protocol/capabilities` by walking up from the test working directory. */
    private fun registryDir(): File {
        var dir: File? = File(System.getProperty("user.dir")).absoluteFile
        while (dir != null) {
            val candidate = File(dir, "protocol/capabilities")
            if (File(candidate, "capabilities.json").isFile) return candidate
            dir = dir.parentFile
        }
        return File("../../protocol/capabilities")
    }

    private fun loadRegistry(): List<Row> {
        val dir = registryDir()
        val files = dir.listFiles { file: File -> file.extension == "json" && file.name != "catalog.json" }
            ?.toList().orEmpty().sortedBy { it.name }
        assumeTrue("canonical capability registry not found at ${dir.absolutePath}", files.isNotEmpty())
        return files.flatMap { file ->
            val document = Json.parseToJsonElement(file.readText()).jsonObject
            val namespace = document.getValue("namespace").jsonPrimitive.content
            document.getValue("methods").jsonArray.map { element ->
                val method = element.jsonObject
                val id = method.getValue("id").jsonPrimitive.content
                assertEquals("${file.name} declares a method outside its own namespace", namespace, id.substringBefore('.'))
                val declared = method["grant"]
                val example = method.getValue("examples").jsonArray.first().jsonObject
                Row(
                    file = file.name,
                    id = id,
                    grant = if (declared == null || declared is JsonNull) null else declared.jsonPrimitive.content,
                    targets = method.getValue("targets").jsonArray.map { it.jsonPrimitive.content },
                    errors = method.getValue("errors").jsonArray.map { it.jsonPrimitive.content },
                    args = example["args"] as? JsonObject ?: buildJsonObject { },
                )
            }
        }
    }

    @Test fun registryRowsAreWellFormedEnoughToDriveTheseTests() {
        assertTrue("no registry methods found under ${registryDir().absolutePath}", registry.isNotEmpty())
        assertEquals("method ids must be unique across the registry",
            registry.map { it.id }.toSet().size, registry.map { it.id }.size)
        assertTrue("expected grant-carrying methods", grantRows.isNotEmpty())
        assertTrue("expected grant-free methods", registry.any { it.grant == null })
        assertTrue("every row carries at least one target", registry.all { it.targets.isNotEmpty() })
    }

    // ---- missing grant => DENIED ----

    /**
     * AC-27: every registered method with a non-null grant answers an ungranted call with `DENIED`.
     * Device-local rows make this unambiguous: their declared `errors` carry `DENIED` but never
     * `UNAVAILABLE`, so "not available here" is not a legal refusal for them.
     */
    @Test fun everyGrantMethodWithoutItsGrantReturnsDenied() {
        val mismatches = grantRows.map { row -> row to ungrantedCode(row) }
            .filter { (_, code) -> code != "DENIED" }
            .map { (row, code) -> "${row.id} (grant '${row.grant}', errors ${row.errors}) -> $code [${row.file}]" }
        assertEquals(
            "ungranted calls must fail with DENIED, never UNAVAILABLE/another code/exception " +
                "(${grantRows.size} grant methods checked):\n" + mismatches.joinToString("\n"),
            emptyList<String>(), mismatches,
        )
    }

    /** Same calls with the grant held are not refused as DENIED, so the test above is not vacuous. */
    @Test fun grantMethodWithItsOwnGrantIsNotDenied() {
        val wronglyDenied = grantRows.map { row ->
            codeOf(brokerWith(setOf(row.grant!!)), row.id, row.args)
        }.filter { it == "DENIED" }.size
        assertEquals("no method called with its own grant may come back DENIED", 0, wronglyDenied)
    }

    /** Denial is per grant identity, not "some grant exists". */
    @Test fun unrelatedGrantDoesNotUnlockAGrantMethod() {
        val rows = grantRows.filter { it.id.startsWith("storage.") || it.id.startsWith("outbox.") }
        assumeTrue("no storage/outbox rows to probe", rows.isNotEmpty())
        for (row in rows) {
            val other = if (row.grant == "storage.local") "outbox" else "storage.local"
            assertTrue("$other must not unlock ${row.id}", other != row.grant)
            assertEquals("grant '$other' must not unlock ${row.id}", "DENIED", codeOf(brokerWith(setOf(other)), row.id, row.args))
        }
    }

    // ---- not runnable here => UNAVAILABLE, and never a disguised denial ----

    /**
     * Contract code for a method with no registry record: UNAVAILABLE. The server refuses unknown
     * capabilities the same way (`internal/permissions/registry.go`, `routes.go`) and the TS mock host in
     * `packages/testing` answers `unknown-method` with UNAVAILABLE; the broker must mirror it and fail
     * closed rather than crash.
     */
    @Test fun unknownMethodFailsClosedAsUnavailable() {
        val storage = ProbeStorage()
        val broker = brokerWith(setOf("storage.local", "outbox", "device", "log", "haptics"), storage)
        for (method in listOf("nope.missing", "storage.getMethod", "storage.getx", "camera.takePhoto", "Storage.Get", "storage")) {
            assertEquals("unknown method '$method' must fail closed as UNAVAILABLE",
                "UNAVAILABLE", codeOf(broker, method, buildJsonObject { }))
        }
        assertEquals("unknown methods must not touch app storage", 0, storage.writes)
    }

    /** Grant-free methods need no permission, so DENIED is never a legal answer for them. */
    @Test fun grantlessMethodsAreNeverDenied() {
        val rows = registry.filter { it.grant == null }.sortedBy { it.id }
        assumeTrue("registry has no grant-free methods", rows.isNotEmpty())
        val broker = brokerWith(emptySet())
        for (row in rows) {
            val code = codeOf(broker, row.id, row.args)
            assertNotEquals("${row.id} carries no grant, so DENIED is never correct", "DENIED", code)
            assertTrue("${row.id} returned unexpected code '$code'",
                code in setOf("OK", "UNAVAILABLE", "INVALID_ARGUMENT", "INTERNAL"))
        }
    }

    /**
     * A method whose canonical `targets` exclude `android` is UNAVAILABLE on this host even when every
     * grant is held. No V1 row excludes android, which is asserted first so the loop cannot pass vacuously.
     */
    @Test fun methodNotTargetingAndroidIsUnavailable() {
        val offTarget = registry.filter { "android" !in it.targets }.sortedBy { it.id }
        assertEquals("V1 registers every method for android; update this test if a row drops it",
            emptyList<String>(), offTarget.map { it.id })
        assumeTrue("no registry method excludes android", offTarget.isNotEmpty())
        val allGrants = registry.mapNotNull { it.grant }.toSet()
        for (row in offTarget) {
            assertEquals("${row.id} is not an android target", "UNAVAILABLE", codeOf(brokerWith(allGrants), row.id, row.args))
        }
    }
}
