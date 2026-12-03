package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

/**
 * `CapabilityRegistry` is a generated mirror of the canonical capability registry under
 * `protocol/capabilities` (the server copy is `internal/permissions/registry.go`). The Android
 * broker refuses calls from this table (AC-27), so a drift in either direction is a security bug: a
 * dropped row would report a registered method as UNAVAILABLE instead of DENIED, a changed grant
 * would unlock the wrong one. This test re-reads the registry from the repository — walking up from
 * the test working directory like `CapabilityDenialTest` does — and fails on any difference.
 */
class CapabilityRegistryParityTest {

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

    /** id -> grant (null kept as null) from every per-namespace registry file; catalog.json is a derived index. */
    private fun canonicalRows(): Map<String, String?> {
        val dir = registryDir()
        val files = dir.listFiles { file: File -> file.extension == "json" && file.name != "catalog.json" }
            ?.toList().orEmpty().sortedBy { it.name }
        assumeTrue("canonical capability registry not found at ${dir.absolutePath}", files.isNotEmpty())
        val rows = linkedMapOf<String, String?>()
        for (file in files) {
            val document = Json.parseToJsonElement(file.readText()).jsonObject
            for (element in document.getValue("methods").jsonArray) {
                val method = element.jsonObject
                val id = method.getValue("id").jsonPrimitive.content
                val declared = method["grant"]
                val grant = if (declared == null || declared is JsonNull) null else declared.jsonPrimitive.content
                assertFalse("${file.name} registers duplicate method '$id'", rows.containsKey(id))
                rows[id] = grant
            }
        }
        return rows
    }

    @Test fun generatedTableMatchesCanonicalRegistryExactly() {
        val canonical = canonicalRows()
        val generated = CapabilityRegistry.ENTRIES.associate { it.id to it.grant }
        assertEquals(
            "generated table has ${generated.size} rows, canonical registry has ${canonical.size}",
            canonical.size, generated.size,
        )
        val missing = (canonical.keys - generated.keys).sorted()
        assertEquals("registry methods missing from CapabilityRegistry", emptyList<String>(), missing)
        val extra = (generated.keys - canonical.keys).sorted()
        assertEquals("CapabilityRegistry has rows the canonical registry does not", emptyList<String>(), extra)
        val drifted = canonical.keys.sorted().filter { canonical.getValue(it) != generated.getValue(it) }
            .map { "$it: canonical '${canonical.getValue(it)}' vs generated '${generated.getValue(it)}'" }
        assertEquals("method -> grant drift between CapabilityRegistry and protocol/capabilities", emptyList<String>(), drifted)
    }

    @Test fun generatedTableMatchesItsOwnSourceText() {
        // Catch hand edits to the generated rows even when the canonical files are not reachable.
        val source = File("src/main/kotlin/com/smush/core/CapabilityRegistry.kt")
            .takeIf { it.isFile } ?: File("../../core/src/main/kotlin/com/smush/core/CapabilityRegistry.kt")
        assumeTrue("generated source not found from ${File(".").absolutePath}", source.isFile)
        val pattern = Regex("""CapabilityEntry\("([^"]+)",\s*(?:"([^"]+)"|null)\)""")
        val fromText = pattern.findAll(source.readText()).associate { match ->
            match.groupValues[1] to match.groupValues[2].takeIf { it.isNotEmpty() }
        }
        val generated = CapabilityRegistry.ENTRIES.associate { it.id to it.grant }
        assertEquals("table literals and CapabilityRegistry.ENTRIES agree", generated, fromText)
    }

    @Test fun generatedTableIsSortedWithUniqueIdsAndLooksUpCorrectly() {
        val ids = CapabilityRegistry.NAMES
        assertEquals("method ids must be unique", ids.toSet().size, ids.size)
        assertEquals("ENTRIES must be sorted by id (binary search depends on it)", ids.sorted(), ids)
        assertEquals("NAMES must mirror ENTRIES", ids, CapabilityRegistry.ENTRIES.map { it.id })
        for (entry in CapabilityRegistry.ENTRIES) {
            assertSame("${entry.id} must look up by exact id", entry, CapabilityRegistry.entryFor(entry.id))
            assertEquals(entry.id, entry.grant, CapabilityRegistry.grantFor(entry.id))
            assertTrue(entry.id, CapabilityRegistry.isRegistered(entry.id))
        }
        for (nearMiss in listOf("nope.missing", "storage.getMethod", "storage", "Storage.Get", "camera.takePhoto")) {
            assertNull("$nearMiss must not resolve", CapabilityRegistry.entryFor(nearMiss))
            assertFalse("$nearMiss must not resolve", CapabilityRegistry.isRegistered(nearMiss))
        }
    }

    /** The task's invariant: storage.* is unlocked only by storage.local, outbox.* only by outbox. */
    @Test fun storageAndOutboxFamiliesKeepTheirGrants() {
        for (entry in CapabilityRegistry.ENTRIES.filter { it.id.startsWith("storage.") }) {
            assertEquals("${entry.id} requires storage.local", "storage.local", entry.grant)
        }
        for (entry in CapabilityRegistry.ENTRIES.filter { it.id.startsWith("outbox.") }) {
            assertEquals("${entry.id} requires outbox", "outbox", entry.grant)
        }
        assertTrue(CapabilityRegistry.ENTRIES.any { it.id.startsWith("storage.") })
        assertTrue(CapabilityRegistry.ENTRIES.any { it.id.startsWith("outbox.") })
    }

    /** Grant-free rows are exactly the device/log/haptics/config/UI-and-navigation family the host never denies. */
    @Test fun grantFreeRowsAreNeverDeniable() {
        val grantless = CapabilityRegistry.ENTRIES.filter { it.grant == null }.map { it.id }.sorted()
        for (prefix in listOf("device.", "log.")) {
            assertTrue("every $prefix method is grant-free",
                CapabilityRegistry.ENTRIES.filter { it.id.startsWith(prefix) }.all { it.grant == null })
        }
        for (id in listOf("config.get", "haptics.play", "navigation.push", "navigation.pop", "navigation.replace",
            "ui.alert", "ui.toast", "permissions.request", "permissions.status",
            "capabilities.describe", "capabilities.status")) {
            assertTrue("$id is registered grant-free", id in grantless)
            assertNull("$id carries no grant", CapabilityRegistry.grantFor(id))
        }
    }
}
