package com.smush.core

import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/**
 * ADR-0037 — one db value contract for every host, checked on the Android side.
 *
 * The verdicts live in [DbValues]/[DbArgs] (core, pure JVM): the SQLite port in `:app` calls the same
 * functions and only decides the SQL shape, so covering them here covers the rules the device enforces.
 * Rule numbers refer to `docs/DECISIONS.md` ADR-0037.
 */
class DbValueContractTest {

    private class NullStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) {}
        override fun delete(key: String) {}
    }

    /** Records what the broker handed the port, and answers with registry-shaped results. */
    private class RecordingCollections : AppCollectionStorage {
        var lastWhere: List<DbWhereClause>? = null
        var lastLimit: Int? = null
        var lastRecord: JsonObject? = null
        var lastPatch: JsonObject? = null
        var lastOps: List<DbTransactionOp>? = null
        var queryResult: JsonElement = buildJsonObject {
            put("records", JsonArray(emptyList<JsonElement>()))
            put("truncated", false)
        }

        override fun collections(): JsonElement = JsonArray(emptyList())
        override fun createCollection(name: String, fields: JsonObject, primaryKey: String?): JsonElement =
            buildJsonObject { put("name", name); put("created", true); put("version", 1) }

        override fun query(
            collection: String,
            where: List<DbWhereClause>,
            orderBy: List<DbOrderByKey>,
            limit: Int,
            cursor: String?,
        ): JsonElement {
            lastWhere = where
            lastLimit = limit
            return queryResult
        }

        override fun insert(collection: String, record: JsonObject): JsonElement {
            lastRecord = record
            return buildJsonObject { put("id", "n1"); put("created", true) }
        }

        override fun update(collection: String, id: String, patch: JsonObject): JsonElement {
            lastPatch = patch
            return buildJsonObject { put("id", id); put("updated", true) }
        }

        override fun delete(collection: String, id: String): JsonElement =
            buildJsonObject { put("id", id); put("deleted", false) }

        override fun transaction(ops: List<DbTransactionOp>): JsonElement {
            lastOps = ops
            return buildJsonObject { put("applied", true); put("count", ops.size) }
        }
    }

    private val port = RecordingCollections()

    private val broker = CapabilityBroker(NullStorage(), setOf("storage.db"), {
        buildJsonObject {
            put("platform", "android"); put("screenClass", "compact")
            put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
        }
    }, collections = port)

    private fun args(json: String) = Json.parseToJsonElement(json).jsonObject
    private fun element(json: String): JsonElement = Json.parseToJsonElement(json)

    /** Registry error code of a broker call or a direct contract check, `OK` when it passed. */
    private fun code(block: () -> Any?): String =
        runCatching { block() }.exceptionOrNull()?.let { (it as CapabilityException).code } ?: "OK"

    private fun nested(depth: Int): String = "[".repeat(depth) + "1" + "]".repeat(depth)

    // ---- rule 1: the datetime grammar ----

    private val goodDateTimes = listOf(
        "2026-12-05T10:00:00Z",
        "2026-12-05T10:00:00+02:00",
        "2026-12-05T10:00:00-05:30",
        "2026-12-05T10:00:00.1Z",
        "2026-12-05T10:00:00.123456789Z",
        "2026-12-31T23:59:60Z",
        "2024-02-29T00:00:00Z",
        "2000-02-29T12:00:00.5+23:59",
        "0001-01-01T00:00:00Z",
    )

    private val badDateTimes = listOf(
        "today",
        "",
        "2026-13-05T10:00:00Z", // month 13
        "2026-00-05T10:00:00Z", // month 00
        "2026-12-00T10:00:00Z", // day 00
        "2026-12-32T10:00:00Z", // day 32
        "2026-02-30T10:00:00Z", // day invalid for the month
        "2025-02-29T10:00:00Z", // common year, no leap day
        "1900-02-29T10:00:00Z", // century year that is not a leap year
        "2026-12-05T24:00:00Z", // hour 24
        "2026-12-05T10:60:00Z", // minute 60
        "2026-12-05T10:00:61Z", // second 61
        "2026-12-05T10:00:00+24:00", // offset hour 24
        "2026-12-05T10:00:00+02:60", // offset minute 60
        "2026-12-05T10:00:00", // missing offset
        "2026-12-05T10:00:00+0200", // offset without a colon
        "2026-12-05t10:00:00Z", // lowercase t
        "2026-12-05T10:00:00z", // lowercase z
        "2026-12-05 10:00:00Z", // space separator
        "2026-12-05T10:00:00.1234567890Z", // 10 fraction digits
        "2026-12-05T10:00Z", // missing seconds
        "26-12-05T10:00:00Z", // two-digit year
    )

    @Test fun datetimeAcceptsExplicitOffsetsFractionsAndLeapSeconds() {
        for (text in goodDateTimes) assertTrue("$text must be accepted", DbValues.isValidDatetime(text))
    }

    @Test fun datetimeRefusesBrokenCalendarCaseAndMissingOffset() {
        for (text in badDateTimes) assertFalse("$text must be refused", DbValues.isValidDatetime(text))
    }

    @Test fun calendarChecksOnlyNarrowTheRegistryGrammar() {
        // A value that fails the published shape must never be rescued by the calendar pass.
        for (text in goodDateTimes + badDateTimes) {
            if (!DbValues.DATETIME_RE.matches(text)) assertFalse("$text", DbValues.isValidDatetime(text))
        }
    }

    @Test fun leapSecondAndOffsetBoundsFollowTheRegistrySentence() {
        assertTrue(DbValues.isValidDatetime("2026-12-31T23:59:60Z")) // second 60 accepted
        assertFalse(DbValues.isValidDatetime("2026-12-31T23:59:61Z"))
        assertTrue(DbValues.isValidDatetime("2026-06-30T23:59:60+23:59")) // widest accepted offset
        assertFalse(DbValues.isValidDatetime("2026-06-30T23:59:60+24:00"))
    }

    // ---- rule 2: typed values ----

    @Test fun integerValuesAcceptWholeNumbersWithinTheSafeRange() {
        val accepted = mapOf(
            "3" to 3L, "3.0" to 3L, "-3.0" to -3L, "0" to 0L, "0.0" to 0L, "-0.0" to 0L, "3e2" to 300L,
            "9007199254740991" to 9007199254740991L, "9007199254740991.0" to 9007199254740991L,
            "-9007199254740991" to -9007199254740991L,
        )
        for ((json, expected) in accepted) assertEquals(json, expected, DbValues.integerValue(element(json)))
    }

    @Test fun integerValuesRefuseFractionsNonNumbersAndTheUnsafeRange() {
        for (json in listOf(
            "3.5", "-3.5", "1e30", "1.7976931348623157e308", "9007199254740992", "9007199254740993",
            "9.007199254740992e15", "\"3\"", "true", "false", "null", "[]", "{}",
        )) {
            assertNull("$json is not an integer value", DbValues.integerValue(element(json)))
        }
    }

    @Test fun declaredFieldTypesGateEveryWriteValue() {
        val cases = listOf(
            Triple("\"s\"", "string", true),
            Triple("7", "string", false),
            Triple("true", "string", false),
            Triple("null", "string", false),
            Triple("\"2026-12-05T10:00:00Z\"", "datetime", true),
            Triple("\"2026-13-05T10:00:00Z\"", "datetime", false),
            Triple("\"today\"", "datetime", false),
            Triple("7", "datetime", false),
            Triple("3", "integer", true),
            Triple("3.0", "integer", true),
            Triple("3.5", "integer", false),
            Triple("\"3\"", "integer", false),
            Triple("1e30", "integer", false),
            Triple("7", "number", true),
            Triple("7.5", "number", true),
            Triple("-7", "number", true),
            Triple("1e999", "number", false), // parses to Infinity, which is not finite
            Triple("\"7\"", "number", false),
            Triple("true", "number", false),
            Triple("true", "boolean", true),
            Triple("false", "boolean", true),
            Triple("\"true\"", "boolean", false),
            Triple("1", "boolean", false),
            Triple("null", "boolean", false),
            Triple("null", "json", true),
            Triple("[1,{\"a\":2}]", "json", true),
            Triple("\"text\"", "json", true),
            Triple("7", "json", true),
            Triple("7", "nonsense", false),
        )
        for ((json, type, expected) in cases) {
            assertEquals("$json on a $type field", expected, DbValues.matchesFieldType(type, element(json)))
        }
    }

    // ---- rule 5: primary keys ----

    @Test fun insertPrimaryKeyAbsentOrNullGeneratesOtherStringsAreRefused() {
        assertNull(DbValues.insertPrimaryKey(null, "id"))
        assertNull(DbValues.insertPrimaryKey(JsonNull, "id"))
        assertEquals("n1", DbValues.insertPrimaryKey(element("\"n1\""), "id"))
        assertEquals("a.b:c-d:e", DbValues.insertPrimaryKey(element("\"a.b:c-d:e\""), "id"))
        val refused = listOf("\"\"", "5", "5.0", "true", "[]", "{}", "\"bad id\"", "\"é\"", "\"" + "x".repeat(129) + "\"")
        for (json in refused) assertEquals("$json", "INVALID_ARGUMENT", code { DbValues.insertPrimaryKey(element(json), "id") })
    }

    @Test fun patchPrimaryKeyRules() {
        DbValues.checkPatchPrimaryKey(element("\"n1\""), "n1", "id") // same value is a no-op
        assertEquals("INVALID_ARGUMENT", code { DbValues.checkPatchPrimaryKey(element("5"), "n1", "id") })
        assertEquals("INVALID_ARGUMENT", code { DbValues.checkPatchPrimaryKey(JsonNull, "n1", "id") })
        assertEquals("CONFLICT", code { DbValues.checkPatchPrimaryKey(element("\"n2\""), "n1", "id") })
        // Rule 5 reserves INVALID_ARGUMENT for a non-string patch value; "" is a different string, so CONFLICT.
        assertEquals("CONFLICT", code { DbValues.checkPatchPrimaryKey(element("\"\""), "n1", "id") })
    }

    // ---- rule 3: bounds on writes and every where value ----

    @Test fun depthCapCountsAScalarAtDepthZero() {
        DbArgs.valueBounds(element("3"))
        DbArgs.valueBounds(element("null"))
        DbArgs.valueBounds(element(nested(32))) // a scalar at depth 32 sits inside the cap
        DbArgs.valueBounds(element("{\"a\":" + nested(31) + "}"))
        assertEquals("INVALID_ARGUMENT", code { DbArgs.valueBounds(element(nested(33))) })
        assertEquals("INVALID_ARGUMENT", code { DbArgs.valueBounds(element("{\"a\":" + nested(32) + "}")) })
    }

    @Test fun writeAndWhereValuesShareEveryBound() {
        val bigArray = "[" + (1..1024).joinToString(",") + "]"
        val biggerArray = "[" + (1..1025).joinToString(",") + "]"
        val bigObject = "{" + (1..1024).joinToString(",") { "\"k$it\":1" } + "}"
        val biggerObject = "{" + (1..1025).joinToString(",") { "\"k$it\":1" } + "}"
        val boundaries = listOf(
            "\"" + "x".repeat(262144) + "\"" to true,
            "\"" + "x".repeat(262145) + "\"" to false,
            bigArray to true,
            biggerArray to false,
            bigObject to true,
            biggerObject to false,
            "{\"" + "k".repeat(256) + "\":1}" to true,
            "{\"" + "k".repeat(257) + "\":1}" to false,
            nested(32) to true,
            nested(33) to false,
        )
        for ((json, accepted) in boundaries) {
            val label = json.take(24) + " (${json.length} chars)"
            assertEquals("db.insert $label", accepted, code {
                broker.call("db.insert", args("""{"collection":"notes","record":{"a":$json}}"""))
            } == "OK")
            assertEquals("db.update $label", accepted, code {
                broker.call("db.update", args("""{"collection":"notes","id":"n1","patch":{"a":$json}}"""))
            } == "OK")
            assertEquals("db.query where $label", accepted, code {
                broker.call("db.query", args("""{"collection":"notes","where":[{"field":"a","op":"=","value":$json}]}"""))
            } == "OK")
            assertEquals("db.transaction $label", accepted, code {
                broker.call("db.transaction", args("""{"ops":[{"op":"insert","collection":"notes","record":{"a":$json}}]}"""))
            } == "OK")
        }
    }

    @Test fun overLongWhereStringIsRefusedEvenOnAnIntegerField() {
        // Rule 3 bounds every where value; the field type only decides matching, never the bound.
        assertEquals("INVALID_ARGUMENT", code {
            broker.call("db.query", args("""{"collection":"notes","where":[{"field":"n","op":"prefix","value":"${"x".repeat(262145)}"}]}"""))
        })
    }

    // ---- rule 6: limit ----

    @Test fun limitDefaultsWhenAbsentAndRefusesNull() {
        assertEquals("OK", code { broker.call("db.query", args("""{"collection":"notes"}""")) })
        assertEquals(DbArgs.MAX_LIMIT, port.lastLimit)
        assertEquals("INVALID_ARGUMENT", code { broker.call("db.query", args("""{"collection":"notes","limit":null}""")) })
    }

    @Test fun limitAcceptsIntegralDoublesAndRefusesTheRest() {
        assertEquals("OK", code { broker.call("db.query", args("""{"collection":"notes","limit":2.0}""")) })
        assertEquals(2, port.lastLimit)
        assertEquals("OK", code { broker.call("db.query", args("""{"collection":"notes","limit":500}""")) })
        assertEquals(500, port.lastLimit)
        for (json in listOf("0", "-1", "501", "2.5", "\"5\"", "true", "null", "[]", "1e30", "1e999")) {
            assertEquals("limit $json", "INVALID_ARGUMENT", code {
                broker.call("db.query", args("""{"collection":"notes","limit":$json}"""))
            })
        }
    }

    // ---- rules 1-2 at the argument layer: a wrong where value is not an error ----

    @Test fun whereValueOfTheWrongTypeIsNotRejectedByTheArgumentLayer() {
        // The broker cannot see the declared field type, so it forwards these; the port answers an empty
        // page (ADR-0037 rules 1-2), which the `:app` side of neverMatches decides.
        for (json in listOf("7", "true", "{\"a\":1}", "[1]", "\"today\"", "\"2026-13-05T10:00:00Z\"", "3.5")) {
            assertEquals("where value $json", "OK", code {
                broker.call("db.query", args("""{"collection":"notes","where":[{"field":"a","op":"=","value":$json}]}"""))
            })
            assertEquals("where value $json", 1, port.lastWhere?.size)
            assertEquals("where value $json", json, port.lastWhere?.single()?.value?.toString())
        }
    }

    // ---- rule 4: results never carry explicit nulls ----

    @Test fun queryResultsWithAnExplicitNullAreAnInternalFault() {
        port.queryResult = buildJsonObject {
            put("records", JsonArray(listOf(args("""{"id":"n1","body":null}"""))))
            put("truncated", false)
        }
        assertEquals("INTERNAL", code { broker.call("db.query", args("""{"collection":"notes"}""")) })
        port.queryResult = buildJsonObject {
            put("records", JsonArray(listOf(args("""{"id":"n1","body":"x"}"""))))
            put("truncated", false)
        }
        assertEquals("OK", code { broker.call("db.query", args("""{"collection":"notes"}""")) })
    }
}
