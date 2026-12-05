package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/**
 * CFG-01: the active release manifest's `configSchema` must gate which cached per-install config a
 * host keeps. [ConfigSchema] ports `internal/appconfig/schema.go`, so the vectors below are checked
 * against the server's own verdicts (`appconfig.Validate`) rather than against an independent guess:
 * a host that accepted what the server would reject would serve a config the console never approved,
 * and one that rejected it would silently pin a device to a stale config.
 *
 * `DeviceConfig` (in `CapabilityBroker.kt`) still owns the envelope: member set, key syntax, size and
 * depth limits. This test only covers the schema layer, which `DeviceConfig` does not consult.
 */
class ConfigSchemaTest {

    private fun schema(text: String): JsonElement = Json.parseToJsonElement(text)
    private fun values(text: String): JsonObject = Json.parseToJsonElement(text).jsonObject

    /** One `{name, valid, schema, values}` case, checked against `ConfigSchema.matches`. */
    private data class Case(val name: String, val valid: Boolean, val schema: String, val values: String)

    /** Subset rules that are worth reading next to the code; the JSON file carries the Go vectors. */
    private fun localCases(): List<Case> = listOf(
        // object / required / unknown property (the server hard-codes additionalProperties: false)
        Case("empty object against bare object schema", true, """{"type":"object"}""", """{}"""),
        Case("any key against bare object schema", false, """{"type":"object"}""", """{"a":1}"""),
        Case("declared key only", true, """{"type":"object","properties":{"a":{"type":"integer"}}}""", """{"a":1}"""),
        Case("required missing", false, """{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}""", """{}"""),
        Case("required present", true, """{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}""", """{"a":1}"""),
        Case("required list empty", true, """{"type":"object","properties":{"a":{"type":"integer"}},"required":[]}""", """{}"""),
        Case("unknown property rejected", false, """{"type":"object","properties":{"a":{"type":"integer"}}}""", """{"a":1,"b":2}"""),

        // nested groups
        Case(
            "nested group satisfied", true,
            """{"type":"object","properties":{"g":{"type":"object","properties":{"h":{"type":"string"},"p":{"type":"integer"}},"required":["p"]}},"required":["g"]}""",
            """{"g":{"p":8080,"h":"a.example"}}""",
        ),
        Case(
            "nested group missing inner required", false,
            """{"type":"object","properties":{"g":{"type":"object","properties":{"p":{"type":"integer"}},"required":["p"]}}}""",
            """{"g":{}}""",
        ),
        Case(
            "nested group inner unknown key", false,
            """{"type":"object","properties":{"g":{"type":"object","properties":{"p":{"type":"integer"}}}}}""",
            """{"g":{"q":1}}""",
        ),
        Case(
            "nested group wrong type", false,
            """{"type":"object","properties":{"g":{"type":"object","properties":{}}}}""",
            """{"g":"nope"}""",
        ),

        // string / number / integer / boolean
        Case("string ok", true, """{"type":"object","properties":{"s":{"type":"string"}}}""", """{"s":""}"""),
        Case("string given a number", false, """{"type":"object","properties":{"s":{"type":"string"}}}""", """{"s":1}"""),
        Case("string given null", false, """{"type":"object","properties":{"s":{"type":"string"}}}""", """{"s":null}"""),
        Case("minLength inclusive", true, """{"type":"object","properties":{"s":{"type":"string","minLength":2}}}""", """{"s":"ab"}"""),
        Case("minLength exclusive", false, """{"type":"object","properties":{"s":{"type":"string","minLength":2}}}""", """{"s":"a"}"""),
        Case("maxLength exclusive", false, """{"type":"object","properties":{"s":{"type":"string","maxLength":2}}}""", """{"s":"abc"}"""),
        // Go counts runes (utf8.RuneCountInString), so an astral character is one character, not two.
        Case("length counts code points", true, """{"type":"object","properties":{"s":{"type":"string","maxLength":1}}}""", """{"s":"😀"}"""),
        Case("number in range", true, """{"type":"object","properties":{"n":{"type":"number","minimum":1.5,"maximum":2.5}}}""", """{"n":2.5}"""),
        Case("number below minimum", false, """{"type":"object","properties":{"n":{"type":"number","minimum":1.5}}}""", """{"n":1.25}"""),
        Case("integer integral double accepted", true, """{"type":"object","properties":{"i":{"type":"integer"}}}""", """{"i":4.0}"""),
        Case("integer fraction rejected", false, """{"type":"object","properties":{"i":{"type":"integer"}}}""", """{"i":4.5}"""),
        Case("integer given a numeric string", false, """{"type":"object","properties":{"i":{"type":"integer"}}}""", """{"i":"4"}"""),
        Case("integer given a bool", false, """{"type":"object","properties":{"i":{"type":"integer"}}}""", """{"i":true}"""),
        Case("number given a bool", false, """{"type":"object","properties":{"n":{"type":"number"}}}""", """{"n":true}"""),
        Case("boolean false accepted", true, """{"type":"object","properties":{"b":{"type":"boolean"}}}""", """{"b":false}"""),
        Case("boolean as a string rejected", false, """{"type":"object","properties":{"b":{"type":"boolean"}}}""", """{"b":"false"}"""),

        // enum (checked for every type, compared like decoded JSON)
        Case("enum match", true, """{"type":"object","properties":{"s":{"type":"string","enum":["a","b"]}}}""", """{"s":"b"}"""),
        Case("enum mismatch", false, """{"type":"object","properties":{"s":{"type":"string","enum":["a","b"]}}}""", """{"s":"c"}"""),
        Case("enum absent optional accepted", true, """{"type":"object","properties":{"s":{"type":"string","enum":["a"]}}}""", """{}"""),
        Case("enum compares numbers by value", true, """{"type":"object","properties":{"n":{"type":"number","enum":[1,2]}}}""", """{"n":1.0}"""),
        Case("enum compares objects structurally", true, """{"type":"object","properties":{"o":{"type":"object","properties":{"j":{"type":"string"},"k":{"type":"string"}},"enum":[{"j":"b","k":"a"}]}}}""", """{"o":{"k":"a","j":"b"}}"""),
        Case("enum object entry not deep-equal", false, """{"type":"object","properties":{"o":{"type":"object","properties":{"j":{"type":"string"}},"enum":[{"j":"b"}]}}}""", """{"o":{"j":"other"}}"""),

        // x-smush-secret: the value is an opaque alias, never plaintext
        Case("secret binding alias", true, """{"type":"object","properties":{"k":{"type":"string","x-smush-secret":"vault"}}}""", """{"k":"conn-1.alias"}"""),
        Case("secret binding plaintext", false, """{"type":"object","properties":{"k":{"type":"string","x-smush-secret":"vault"}}}""", """{"k":"Bearer 12345"}"""),
        // Server-confirmed quirk shared with Apple: `separate` moves secret members out of `values`
        // into `aliases` after validating, so a *required* secret is never present on the host.
        Case("required secret absent from values", false, """{"type":"object","properties":{"k":{"type":"string","x-smush-secret":"vault"}},"required":["k"]}""", """{}"""),

        // schema the server refuses -> fail closed, whatever the values are
        Case("unknown keyword", false, """{"type":"object","${'$'}ref":"x"}""", """{}"""),
        Case("additionalProperties keyword", false, """{"type":"object","additionalProperties":false,"properties":{"s":{"type":"string"}}}""", """{"s":"a"}"""),
        Case("array type keyword", false, """{"type":"object","properties":{"l":{"type":"array"}}}""", """{"l":["a"]}"""),
        Case("root not an object schema", false, """{"type":"string"}""", """{}"""),
        Case("root schema is a JSON array", false, """[{"type":"object"}]""", """{}"""),
        Case("root schema is null", false, """null""", """{}"""),
        Case("root schema is a number", false, """7""", """{}"""),
        Case("root missing type", false, """{"properties":{}}""", """{}"""),
        Case("unsupported type value", false, """{"type":"nothing"}""", """{}"""),
        Case("type is not a string", false, """{"type":7}""", """{}"""),
        Case("property schema missing type", false, """{"type":"object","properties":{"s":{}}}""", """{}"""),
        Case("property schema not an object", false, """{"type":"object","properties":{"s":"string"}}""", """{}"""),
        Case("properties is null", false, """{"type":"object","properties":null}""", """{}"""),
        Case("required is not a list", false, """{"type":"object","properties":{"s":{"type":"string"}},"required":"s"}""", """{"s":"a"}"""),
        Case("required names an undeclared property", false, """{"type":"object","properties":{"s":{"type":"string"}},"required":["other"]}""", """{"s":"a"}"""),
        Case("required list holds a number", false, """{"type":"object","properties":{"s":{"type":"string"}},"required":[1]}""", """{"s":"a"}"""),
        Case("empty enum", false, """{"type":"object","properties":{"s":{"type":"string","enum":[]}}}""", """{}"""),
        Case("enum is not a list", false, """{"type":"object","properties":{"s":{"type":"string","enum":"a"}}}""", """{"s":"a"}"""),
        Case("minLength on an integer", false, """{"type":"object","properties":{"i":{"type":"integer","minLength":1}}}""", """{"i":1}"""),
        Case("minLength negative", false, """{"type":"object","properties":{"s":{"type":"string","minLength":-1}}}""", """{"s":"a"}"""),
        Case("minLength fractional", false, """{"type":"object","properties":{"s":{"type":"string","minLength":1.5}}}""", """{"s":"ab"}"""),
        Case("minLength as a string", false, """{"type":"object","properties":{"s":{"type":"string","minLength":"1"}}}""", """{"s":"a"}"""),
        Case("minimum on a string", false, """{"type":"object","properties":{"s":{"type":"string","minimum":1}}}""", """{"s":"a"}"""),
        Case("object keyword on a string schema", false, """{"type":"object","properties":{"s":{"type":"string","required":[]}}}""", """{"s":"a"}"""),
        Case("secret annotation on an integer", false, """{"type":"object","properties":{"i":{"type":"integer","x-smush-secret":"vault"}}}""", """{"i":1}"""),
        Case("secret annotation is not an alias", false, """{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"Bad Name"}}}""", """{"s":"a"}"""),
        Case("default violates its own minLength", false, """{"type":"object","properties":{"s":{"type":"string","minLength":3,"default":"ab"}}}""", """{}"""),
        Case("default satisfies its constraints", true, """{"type":"object","properties":{"s":{"type":"string","minLength":3,"default":"abc"}}}""", """{}"""),
        Case("nested default violates its constraints", false, """{"type":"object","properties":{"g":{"type":"object","properties":{"n":{"type":"integer","maximum":5,"default":9}}}}}""", """{}"""),
    )

    @Test fun localSubsetCases() {
        for (case in localCases()) {
            assertEquals(case.name, case.valid, ConfigSchema.matches(values(case.values), schema(case.schema)))
        }
    }

    /**
     * `propertyNames` and `not` — the two keywords the protocol validator
     * (`packages/protocol/src/schema.ts`, SDK-01) enforces and the canonical capability registry
     * schemas use: `db.insert`/`db.update` records and `db.createCollection` fields key their names
     * by `propertyNames`, `navigation.*` params cap a param name at 64 characters the same way, and
     * every `files.*` path carries a `not`. The registry states both as `pattern`, which is outside
     * the per-install config subset, so the in-subset spellings below are checked against the
     * verdicts `internal/appconfig/keywords_test.go` records for the identical pairs; the pairs are
     * mirrored in `config-schema-vectors.json` too.
     *
     * The `db.insert` cases declare `BAD NAME` under `properties` as well, so the rejection can only
     * come from `propertyNames`: the server hard-codes `additionalProperties: false`, and an
     * undeclared key would trip that rule first on every platform.
     */
    private fun keywordCases(): List<Case> {
        val longKey = "k".repeat(65)
        val dbRecordSchema =
            """{"type":"object","properties":{"record":{"type":"object","properties":{"name":{"type":"string"},"count":{"type":"integer"},"BAD NAME":{"type":"string"}},"propertyNames":{"type":"string","enum":["name","count"]}}}}"""
        val navigationParamsSchema =
            """{"type":"object","properties":{"params":{"type":"object","propertyNames":{"type":"string","maxLength":64},"properties":{"a":{"type":"string"},"$longKey":{"type":"string"}}}}}"""
        val filesPathSchema =
            """{"type":"object","properties":{"path":{"type":"string","not":{"type":"string","enum":[".."]}}}}"""
        val groupSchema =
            """{"type":"object","properties":{"group":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"not":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"required":["token"]}}}}"""
        val combinedSchema =
            """{"type":"object","properties":{"fields":{"type":"object","properties":{"a":{"type":"string"},"BAD NAME":{"type":"string"}},"propertyNames":{"type":"string","enum":["a"]},"not":{"type":"object","properties":{"a":{"type":"string"},"BAD NAME":{"type":"string"}},"required":["BAD NAME"]}}}}"""
        return listOf(
            Case("db.insert record field name with a space", false, dbRecordSchema, """{"record":{"BAD NAME":"x"}}"""),
            Case("db.insert record with declared field names", true, dbRecordSchema, """{"record":{"name":"a","count":1}}"""),
            Case("navigation params with a declared short key", true, navigationParamsSchema, """{"params":{"a":"v"}}"""),
            Case("navigation params key over maxLength 64", false, navigationParamsSchema, """{"params":{"$longKey":"v"}}"""),
            Case("files path matching its not-schema", false, filesPathSchema, """{"path":".."}"""),
            Case("files path not matching its not-schema", true, filesPathSchema, """{"path":"notes/a.md"}"""),
            Case("object matching its not-schema", false, groupSchema, """{"group":{"host":"h","token":"t"}}"""),
            Case("object not matching its not-schema", true, groupSchema, """{"group":{"host":"h"}}"""),
            Case("propertyNames and not refuse the same object", false, combinedSchema, """{"fields":{"BAD NAME":"x"}}"""),
            Case("propertyNames on a scalar schema constrains nothing", true, """{"type":"object","properties":{"s":{"type":"string","propertyNames":{"type":"string","maxLength":1}}}}""", """{"s":"abc"}"""),
            Case("default violates its own propertyNames", false, """{"type":"object","properties":{"record":{"type":"object","properties":{"name":{"type":"string"},"BAD NAME":{"type":"string"}},"propertyNames":{"type":"string","enum":["name"]},"default":{"BAD NAME":"x"}}}}""", """{}"""),
            // A malformed or out-of-subset subschema rejects the whole schema, on every platform.
            Case("propertyNames is not an object", false, """{"type":"object","propertyNames":"name"}""", """{}"""),
            Case("propertyNames is null", false, """{"type":"object","propertyNames":null}""", """{}"""),
            Case("propertyNames has no type", false, """{"type":"object","propertyNames":{"maxLength":64}}""", """{}"""),
            Case("propertyNames uses the registry pattern keyword", false, """{"type":"object","propertyNames":{"type":"string","pattern":"^[a-z][A-Za-z0-9_]{0,63}$"}}""", """{}"""),
            Case("not is not an object", false, """{"type":"object","not":true}""", """{}"""),
            // Exactly the files.json `not` subschema: no `type`, so this subset refuses the schema
            // rather than half-enforcing a rule the host would then leak to the guest.
            Case("not uses the registry pattern keyword", false, """{"type":"object","properties":{"path":{"type":"string","not":{"pattern":"\\.\\."}}}}""", """{"path":"notes/a.md"}"""),
        )
    }

    @Test fun propertyNamesAndNotFollowTheProtocolSubset() {
        for (case in keywordCases()) {
            assertEquals(case.name, case.valid, ConfigSchema.matches(values(case.values), schema(case.schema)))
        }
    }

    /**
     * Parity with the control plane: every case in `config-schema-vectors.json` is a schema/values
     * pair mirrored from the Go suite (`TestConfigVersions`, `TestConfigAuditSetAndRollback`,
     * `internal/releases/sync_test.go:TestDeviceSyncPerInstallConfig`,
     * `internal/api/connections_wire_test.go:TestSecretNeverReachesJSOrLogsOrSnapshot`,
     * `internal/api/integration_test.go:TestWiredServicesIntegration`,
     * `internal/releases/canonical_test.go:TestCanonicalNilAndConfigSchema`, and the Apple
     * `ConfigCacheTests`), each with the verdict `appconfig.Validate` produces for it today.
     */
    @Test fun serverVectorsAgreeWithControlPlane() {
        val text = vectorsJson() ?: error("config-schema-vectors.json is not on the test classpath")
        val document = Json.parseToJsonElement(text).jsonObject
        val cases = document.getValue("cases").jsonArray
        assertTrue("vector file holds no cases", cases.isNotEmpty())
        val names = mutableSetOf<String>()
        for (element in cases) {
            val vector = element.jsonObject
            val name = vector.getValue("name").jsonPrimitive.content
            assertTrue("duplicate vector '$name'", names.add(name))
            val expected = vector.getValue("valid").jsonPrimitive.boolean
            val actual = ConfigSchema.matches(vector.getValue("values").jsonObject, vector.getValue("schema"))
            assertEquals(name, expected, actual)
        }
    }

    /** Reads the vectors from the classpath, falling back to the module directory. */
    private fun vectorsJson(): String? {
        javaClass.getResourceAsStream("/config-schema-vectors.json")?.let { stream ->
            return stream.bufferedReader(Charsets.UTF_8).use { it.readText() }
        }
        val candidates = listOf(
            File("src/test/resources/config-schema-vectors.json"),
            File("core/src/test/resources/config-schema-vectors.json"),
            File("../../core/src/test/resources/config-schema-vectors.json"),
        )
        return candidates.firstOrNull { it.isFile }?.readText()
    }

    @Test fun malformedSchemasFailClosedInsteadOfThrowing() {
        val empty = values("{}")
        for (bad in listOf("null", "7", "\"text\"", "[]", "[{}]", "true")) {
            assertFalse("schema $bad must not validate anything", ConfigSchema.matches(empty, schema(bad)))
        }
    }

    /** Values are only ever validated as an object; a non-object never reaches `matches` from the broker. */
    @Test fun nonObjectValuesNeverMatchAnObjectSchema() {
        val declared = """{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}"""
        assertFalse(ConfigSchema.matches(values("""{}"""), schema(declared)))
        assertFalse(ConfigSchema.matches(values("""{"a":1,"b":2}"""), schema(declared)))
    }

    /** A deeper nesting than the guard allows is refused, not a StackOverflowError on the host. */
    @Test fun pathologicallyDeepSchemaIsRefused() {
        val depth = 100
        val sb = StringBuilder()
        repeat(depth) { sb.append("""{"type":"object","properties":{"n":""") }
        sb.append("""{"type":"string"}""")
        repeat(depth) { sb.append("}}") }
        val deep = schema(sb.toString())
        assertFalse(ConfigSchema.matches(values("""{"n":{}}"""), deep))
        // A realistic nested group (well inside the bound) still validates.
        assertTrue(ConfigSchema.matches(
            values("""{"a":{"b":{"c":"x"}}}"""),
            schema("""{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"object","properties":{"c":{"type":"string"}}}}}}}"""),
        ))
    }

    /** The server ignores bounds it did not get, so neither may the host invent one. */
    @Test fun absentBoundsConstrainNothing() {
        assertTrue(ConfigSchema.matches(values("""{"n":-1e308,"s":""}"""),
            schema("""{"type":"object","properties":{"n":{"type":"number"},"s":{"type":"string"}}}""")))
    }
}
