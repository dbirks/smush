package com.smush.core

import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File

/**
 * ADR-0037 shared value vectors: the same `db-value-vectors.json` the preview fake, the
 * `@smush/testing` fakes and the Apple store read, run through the Android host.
 *
 * The module copy (`core/src/test/resources/db-value-vectors.json`) is the CI artifact and a Go test
 * asserts it is byte-identical to `protocol/fixtures/db-value-vectors.json`; while that copy is absent
 * this suite falls back to the protocol file, so the Android verdicts stay pinned either way.
 *
 * THIS RUNNER IS A MODEL OF THE PORT, NOT THE PORT. `VectorCollections` below is a hand-written JVM
 * mirror of `app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt`: it applies the same core
 * verdicts (`DbValues`, `DbArgs`) at the same call sites and then matches in memory where the port
 * binds a SQL parameter and lets SQLite compare. A green run here therefore evidences the core
 * contract plus this transcription, not the shipping SQLite port - rereview-39 RR39-001 says so in
 * print, and the follow-up it asked for now exists: `app/src/androidTest/kotlin/com/smush/app/
 * DbValueVectorsPortInstrumentedTest.kt` runs these same bytes (a Go-gated identical copy shipped as an
 * androidTest asset) through `AppCollectionsSqlite` on the emulator lane, where a green run is a device
 * verdict and this file's green is not. When the port changes, this mirror has to change with it: the two json read paths below
 * (prefix over canonical text, ordering over canonical text) and the update precedence order exist
 * because the port has them.
 *
 * What is exercised is everything the JVM can reach: the broker's argument layer ([DbArgs]), then the
 * [VectorCollections] mirror applying the core verdicts ([DbValues]) at the same points
 * `app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt` does - the device port differs only in
 * turning an accepted value into a bound SQL parameter instead of a map entry. Since `RR39-006` the file
 * also carries `db.transaction` vectors, so the mirror's `transaction` has to hold the port's
 * all-or-nothing contract by hand: it snapshots the row map and puts it back when any op is refused,
 * which is what `inWriteTx` gets from SQLite.
 */
class DbValueVectorsTest {

    private class NullStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) {}
        override fun delete(key: String) {}
    }

    /** One vector's collection in memory, guarded by the same core contract functions the port calls. */
    private inner class VectorCollections(def: JsonObject) : AppCollectionStorage {
        private val collectionName = def.getValue("name").jsonPrimitive.content
        private val primaryKey = (def["primaryKey"] as? JsonPrimitive)?.content ?: "id"
        private val fields = def.getValue("fields").jsonObject
        private val rows = LinkedHashMap<String, JsonObject>()

        /** Declared fields plus the implicit string primary key, in a stable order. */
        private val columns: List<String> = (fields.keys + primaryKey).sorted()

        private fun definition(field: String) = fields[field] as? JsonObject

        private fun typeOf(field: String) = definition(field)?.get("type")?.jsonPrimitive?.content ?: "string"

        private fun required(field: String) = definition(field)?.get("required")?.jsonPrimitive?.booleanOrNull == true

        /** Rules 2 and 4 for one record value; null means "store nothing", i.e. an absent property. */
        private fun checked(field: String, element: JsonElement): JsonElement? {
            val type = typeOf(field)
            if (element is JsonNull) {
                if (required(field)) throw CapabilityException("INVALID_ARGUMENT", "missing required field '$field'")
                return null
            }
            if (!DbValues.matchesFieldType(type, element)) {
                throw CapabilityException("INVALID_ARGUMENT", "field '$field' does not match type '$type'")
            }
            return if (type == "integer") JsonPrimitive(requireNotNull(DbValues.integerValue(element))) else element
        }

        private fun missing(field: String, element: JsonElement?): JsonElement? {
            if (element == null || element is JsonNull) {
                if (required(field)) throw CapabilityException("INVALID_ARGUMENT", "missing required field '$field'")
                return null
            }
            return checked(field, element)
        }

        override fun collections(): JsonElement = JsonArray(
            listOf(buildJsonObject {
                put("name", collectionName)
                put("primaryKey", primaryKey)
                put("fields", JsonArray(columns.map { field ->
                    buildJsonObject {
                        put("name", field)
                        put("type", typeOf(field))
                        put("indexed", false)
                        put("required", required(field))
                    }
                }))
                put("recordCount", rows.size)
            }),
        )

        override fun createCollection(collection: String, fields: JsonObject, primaryKey: String?): JsonElement {
            if (collection != collectionName) throw CapabilityException("NOT_FOUND", "collection '$collection' not found")
            return buildJsonObject {
                put("name", collection)
                put("created", true)
                put("version", 1)
            }
        }

        override fun insert(collection: String, record: JsonObject): JsonElement {
            rejectUnknown(record)
            val id = DbValues.insertPrimaryKey(record[primaryKey], primaryKey) ?: "generated-${rows.size + 1}"
            if (rows.containsKey(id)) throw CapabilityException("CONFLICT", "record '$id' exists")
            val stored = LinkedHashMap<String, JsonElement>()
            for (field in columns) {
                if (field == primaryKey) continue
                missing(field, record[field])?.let { stored[field] = it }
            }
            rows[id] = canonical(stored + (primaryKey to JsonPrimitive(id)))
            return buildJsonObject {
                put("id", id)
                put("created", true)
            }
        }

        override fun update(collection: String, id: String, patch: JsonObject): JsonElement {
            // ADR-0037 rule 5 / RR39-005, as the port answers it: the unknown-field and primary-key
            // verdicts are argument verdicts and precede the row lookup.
            rejectUnknown(patch)
            if (primaryKey in patch) DbValues.checkPatchPrimaryKey(patch[primaryKey], id, primaryKey)
            val existing = rows[id] ?: throw CapabilityException("NOT_FOUND", "record '$id' not found")
            val merged = LinkedHashMap(existing)
            for (field in columns) {
                if (field == primaryKey || field !in patch) continue
                val element = patch[field]
                val value = if (element == null || element is JsonNull) {
                    if (required(field)) throw CapabilityException("INVALID_ARGUMENT", "missing required field '$field'")
                    merged.remove(field)
                    continue
                } else {
                    checked(field, element)
                }
                if (value == null) merged.remove(field) else merged[field] = value
            }
            rows[id] = canonical(merged + (primaryKey to JsonPrimitive(id)))
            return buildJsonObject {
                put("id", id)
                put("updated", true)
            }
        }

        override fun delete(collection: String, id: String): JsonElement {
            val deleted = rows.remove(id) != null
            return buildJsonObject {
                put("id", id)
                put("deleted", deleted)
            }
        }

        override fun query(
            collection: String,
            where: List<DbWhereClause>,
            orderBy: List<DbOrderByKey>,
            limit: Int,
            cursor: String?,
        ): JsonElement {
            for (clause in where) {
                if (clause.field !in columns) throw CapabilityException("INVALID_ARGUMENT", "unknown field '${clause.field}'")
            }
            var matched = rows.values.toList()
            for (clause in where) {
                if (neverMatches(typeOf(clause.field), clause)) return emptyPage()
                matched = matched.filter { matches(it, clause) }
            }
            val keys = orderBy.map { it.field to it.dir } + (primaryKey to "asc")
            matched = matched.sortedWith { left, right ->
                for ((field, dir) in keys) {
                    val order = compareForOrder(typeOf(field), left[field], right[field]) *
                        (if (dir == "desc") -1 else 1)
                    if (order != 0) return@sortedWith order
                }
                0
            }
            val offset = (cursor?.toLongOrNull() ?: 0L).toInt()
            val page = matched.drop(offset).take(limit)
            val truncated = matched.size > offset + page.size
            return buildJsonObject {
                put("records", JsonArray(page))
                put("truncated", truncated)
                if (truncated) put("nextCursor", (offset + limit).toString())
            }
        }

        /**
         * All-or-nothing, the way the port's `inWriteTx` wrapper is: the row map is snapshotted and put
         * back verbatim when any op is refused, so a refused batch leaves nothing applied. The port gets
         * this from SQLite; the model has to hold it by hand, and `txn-rollback-*` vectors are what prove
         * the model and the port agree on it.
         */
        override fun transaction(ops: List<DbTransactionOp>): JsonElement {
            val saved = LinkedHashMap(rows)
            try {
                for (op in ops) {
                    when (op.op) {
                        "insert" -> insert(op.collection, requireNotNull(op.record))
                        "update" -> update(op.collection, requireNotNull(op.id), requireNotNull(op.patch))
                        else -> delete(op.collection, requireNotNull(op.id))
                    }
                }
            } catch (refused: CapabilityException) {
                rows.clear()
                rows.putAll(saved)
                throw refused
            }
            return buildJsonObject {
                put("applied", true)
                put("count", ops.size)
            }
        }

        private fun rejectUnknown(record: JsonObject) {
            for (unknown in record.keys - columns) {
                throw CapabilityException("INVALID_ARGUMENT", "unknown field '$unknown'")
            }
        }

        private fun canonical(record: Map<String, JsonElement>): JsonObject =
            JsonObject(record.entries.sortedBy { it.key }.associate { it.toPair() })

        /** Rules 1-2 on a `where` value: a violation is not an error, it only never matches. */
        private fun neverMatches(type: String, clause: DbWhereClause): Boolean {
            val value = clause.value
            if (value is JsonNull) return clause.op in setOf("<", "<=", ">", ">=", "in", "prefix")
            if (clause.op == "in") {
                val items = value as? JsonArray ?: return true
                return items.none { it is JsonNull || compatible(type, it) }
            }
            if (clause.op == "prefix") {
                val text = (value as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return true
                return type !in setOf("string", "datetime", "json") ||
                    (type == "datetime" && !DbValues.isValidDatetime(text))
            }
            return !compatible(type, value) ||
                (type == "json" && clause.op in setOf("<", "<=", ">", ">=") && value !is JsonPrimitive)
        }

        private fun compatible(type: String, value: JsonElement) =
            value !is JsonNull && DbValues.matchesFieldType(type, value)

        /**
         * SQL three-valued matching over a stored row, mirroring the fragments
         * `AppCollectionsSqlite.buildWhere` emits: absent property = SQL NULL, so `in` with a null item
         * and `!=` against a non-null value both match it, everything else except `= null` does not.
         */
        private fun matches(row: JsonObject, clause: DbWhereClause): Boolean {
            val stored = row[clause.field]
            val value = clause.value
            if (value is JsonNull) {
                return if (clause.op == "=") stored == null else stored != null
            }
            if (clause.op == "in") {
                // SQLite port (`AppCollectionsSqlite.buildWhere`): a null item contributes
                // `col IS NULL` beside the value list, so the fragment is
                // `(col IS NULL OR col IN (…))`, or plain `col IS NULL` when nothing else in the list is
                // usable — `in [null]` matches the row that has no value for the field.
                val items = value.jsonArray.filter { compatible(typeOf(clause.field), it) }
                val hasNull = value.jsonArray.any { it is JsonNull }
                return if (stored == null) hasNull else items.any { sameValue(typeOf(clause.field), stored, it) }
            }
            if (stored == null) {
                // Rule 4 under SQL NULL semantics: an absent property matches nothing but `= null`, plus
                // `!= <non-null>`, which the port builds as `(col IS NULL OR col != ?)` (and which
                // `neverMatches` has already limited to a declaration-compatible value).
                return clause.op == "!="
            }
            if (clause.op == "prefix") {
                val text = value.jsonPrimitive.content
                // A model of the port's LIKE fragment: on a `json` column the port matches the stored
                // canonical text against the pattern `"<prefix>%` (AppCollectionsSqlite.buildWhere),
                // so the leading quote is part of the needle and only a json *string* can match;
                // elsewhere the needle is the prefix itself.
                val candidate = if (typeOf(clause.field) == "json") stored.toString() else stored.jsonPrimitive.content
                return candidate.startsWith(if (typeOf(clause.field) == "json") "\"$text" else text)
            }
            if (clause.op == "=" || clause.op == "!=") {
                val equal = sameValue(typeOf(clause.field), stored, value)
                return if (clause.op == "=") equal else !equal
            }
            val order = compareForOrder(typeOf(clause.field), stored, value)
            return when (clause.op) {
                ">" -> order > 0
                ">=" -> order >= 0
                "<" -> order < 0
                "<=" -> order <= 0
                else -> false
            }
        }

        /** Equality under the declared type: `3.0` is the same integer as `3`, text is compared as stored. */
        private fun sameValue(type: String, stored: JsonElement, value: JsonElement): Boolean {
            if (type == "integer") {
                val first = DbValues.integerValue(stored)
                val second = DbValues.integerValue(value)
                return first != null && first == second
            }
            if (type == "number") {
                val first = numeric(stored)
                val second = numeric(value)
                return first != null && first == second
            }
            if (type == "boolean") {
                val first = (stored as? JsonPrimitive)?.booleanOrNull
                val second = (value as? JsonPrimitive)?.booleanOrNull
                return first != null && first == second
            }
            if (stored is JsonPrimitive && value is JsonPrimitive) {
                return stored.isString == value.isString && stored.content == value.content
            }
            return stored.toString() == value.toString()
        }

        /**
         * Ordering compare as the port performs it. A `json` column is TEXT and the port binds the
         * operand through `canonicalJson(...).toString()`, so the pair compares as canonical TEXT -
         * `10` sorts before `6` (ADR-0037 rule 2, rereview-39 RR39-003). Every other column keeps the
         * SQL numeric-or-text compare.
         */
        private fun compareForOrder(type: String, left: JsonElement?, right: JsonElement?): Int {
            if (type != "json") return compareValues(left, right)
            if (left == null && right == null) return 0
            if (left == null) return -1
            if (right == null) return 1
            return canonicalValue(left).toString().compareTo(canonicalValue(right).toString())
        }

        /** A model of the port's `canonicalJson`: object keys sorted, so the text form is stable. */
        private fun canonicalValue(element: JsonElement): JsonElement = when (element) {
            is JsonObject -> JsonObject(element.entries.sortedBy { it.key }.associate { (key, value) ->
                key to canonicalValue(value)
            })
            is JsonArray -> JsonArray(element.map { canonicalValue(it) })
            else -> element
        }

        /** Numbers compare numerically, everything else by stored text: values are never normalised. */
        private fun compareValues(left: JsonElement?, right: JsonElement?): Int {
            if (left == null && right == null) return 0
            if (left == null) return -1
            if (right == null) return 1
            val first = numeric(left)
            val second = numeric(right)
            if (first != null && second != null) return first.compareTo(second)
            return text(left).compareTo(text(right))
        }

        private fun numeric(element: JsonElement): Double? {
            val primitive = element as? JsonPrimitive ?: return null
            if (primitive.isString) return null
            return primitive.longOrNull?.toDouble() ?: primitive.doubleOrNull
        }

        private fun text(element: JsonElement): String =
            (element as? JsonPrimitive)?.content ?: element.toString()

        private fun emptyPage(): JsonElement = buildJsonObject {
            put("records", JsonArray(emptyList<JsonElement>()))
            put("truncated", false)
        }
    }

    private fun broker(port: AppCollectionStorage) = CapabilityBroker(
        NullStorage(), setOf("storage.db"),
        {
            buildJsonObject {
                put("platform", "android"); put("screenClass", "compact")
                put("runtimeVersion", "1.0.0"); put("sdkVersion", "1.0.0"); put("locale", "en-US")
            }
        },
        collections = port,
    )

    // ---- the vector file ----

    private val copies = listOf(
        "core/src/test/resources/db-value-vectors.json",
        "src/test/resources/db-value-vectors.json",
        "clients/android/core/src/test/resources/db-value-vectors.json",
    )

    private val upstream = listOf(
        "protocol/fixtures/db-value-vectors.json",
        "../../../protocol/fixtures/db-value-vectors.json",
    )

    /** The module copy when it exists, otherwise the protocol file the copy is taken from. */
    private fun vectorsFile(): File? {
        var dir: File? = File(System.getProperty("user.dir")).absoluteFile
        while (dir != null) {
            for (name in copies + upstream) {
                val candidate = File(dir, name)
                if (candidate.isFile) return candidate
            }
            dir = dir.parentFile
        }
        return (copies + upstream).map(::File).firstOrNull { it.isFile }
    }

    @Test fun sharedValueVectorsProduceTheContractedVerdicts() {
        val file = vectorsFile()
        assumeTrue("db-value-vectors.json is not in the tree yet", file != null)
        val document = Json.parseToJsonElement(file!!.readText()).jsonObject
        val vectors = document.getValue("vectors").jsonArray
        assertTrue("the vector file holds no vectors", vectors.isNotEmpty())
        val ids = mutableSetOf<String>()
        for (element in vectors) {
            val vector = element.jsonObject
            val id = vector.getValue("id").jsonPrimitive.content
            assertTrue("duplicate vector '$id'", ids.add(id))
            run(vector, id)
        }
    }

    /**
     * The two SQL NULL shapes this oracle used to read as a flat "an absent property matches nothing":
     * `in [null]`, which the SQLite port emits as `col IS NULL`, and `!= <non-null>`, which it emits as
     * `(col IS NULL OR col != ?)`. Both shapes select the row that has no value for the field on every
     * port — the device SQLite port, the Apple store (`AppCollections.buildWhereFragment`), the preview
     * fake and the `@smush/testing` fake — so the oracle answers the same way. These vectors are what the
     * shared file needs next; `protocol/fixtures/db-value-vectors.json` is another worker's this round.
     */
    @Test fun absentFieldMatchesInNullAndNotNullComparison() {
        for (vector in sqlNullShapeVectors) run(vector, vector.getValue("id").jsonPrimitive.content)
    }

    /** The collection every vector in the shared file uses. */
    private val sharedCollection: JsonObject
        get() = Json.parseToJsonElement(
            """
            {"name": "t", "primaryKey": "id", "fields": {
              "id": {"type": "string", "required": true},
              "title": {"type": "string", "required": true},
              "score": {"type": "integer"},
              "amount": {"type": "number"},
              "done": {"type": "boolean"},
              "at": {"type": "datetime"},
              "payload": {"type": "json"}}}
            """.trimIndent(),
        ).jsonObject

    /** A query vector over [sharedCollection]: row `a` has no `score`, row `b` has `score` 5. */
    private fun sqlNullShapeVector(id: String, clause: String, records: String, note: String): JsonObject =
        Json.parseToJsonElement(
            """
            {
              "id": "$id",
              "rule": 2,
              "op": "query",
              "collection": @@COLLECTION@@,
              "setup": [
                {"op": "insert", "args": {"collection": "t", "record": {"id": "a", "title": "row-a"}}},
                {"op": "insert", "args": {"collection": "t", "record": {"id": "b", "title": "row-b", "score": 5}}}
              ],
              "args": {"collection": "t", "where": [$clause]},
              "expect": {"ok": true, "result": {"records": $records}},
              "note": "$note"
            }
            """.trimIndent().replace("@@COLLECTION@@", sharedCollection.toString()),
        ).jsonObject

    private val sqlNullShapeVectors: List<JsonObject> by lazy {
        listOf(
            sqlNullShapeVector(
                "in-null-matches-absent-field",
                """{"field": "score", "op": "in", "value": [null]}""",
                """[{"id": "a", "title": "row-a"}]""",
                "rule 2 + rule 4: an in-list whose only usable item is null is IS NULL, so the row without the property matches",
            ),
            sqlNullShapeVector(
                "neq-non-null-matches-absent-field",
                """{"field": "score", "op": "!=", "value": 5}""",
                """[{"id": "a", "title": "row-a"}]""",
                "rule 4: != a declaration-compatible value is (col IS NULL OR col != ?), so the row without the property matches",
            ),
            sqlNullShapeVector(
                "in-null-plus-value-matches-both-rows",
                """{"field": "score", "op": "in", "value": [null, 5]}""",
                """[{"id": "a", "title": "row-a"}, {"id": "b", "title": "row-b", "score": 5}]""",
                "rule 2 + rule 4: a null item joins the value list as (col IS NULL OR col IN (...)), so both rows match",
            ),
        )
    }

    private fun run(vector: JsonObject, label: String) {
        val definition = vector.getValue("collection").jsonObject
        val subject = broker(VectorCollections(definition))
        for (step in (vector["setup"] as? JsonArray).orEmpty()) {
            val item = step.jsonObject
            subject.call(
                "db." + item.getValue("op").jsonPrimitive.content,
                expandArgs(item.getValue("args").jsonObject, definition),
            )
        }
        val args = expandArgs(vector.getValue("args").jsonObject, definition)
        val produced = runCatching { subject.call("db." + vector.getValue("op").jsonPrimitive.content, args) }
        verdict(label, vector.getValue("expect").jsonObject, produced)
        // An `after` entry is an ordinary follow-up call judged by its own `expect` — the shape the file
        // uses to pin state the call under test left behind (a refused db.transaction applies nothing).
        for (element in (vector["after"] as? JsonArray).orEmpty()) {
            val item = element.jsonObject
            val stepOp = item.getValue("op").jsonPrimitive.content
            val follow = runCatching {
                subject.call("db.$stepOp", expandArgs(item.getValue("args").jsonObject, definition))
            }
            verdict("$label: after db.$stepOp", item.getValue("expect").jsonObject, follow)
        }
    }

    /** Asserts one call's [produced] outcome against a vector's (or an `after` step's) `expect`. */
    private fun verdict(label: String, expected: JsonObject, produced: Result<JsonElement>) {
        val failure = produced.exceptionOrNull()
        if ("code" in expected) {
            assertEquals(
                "$label code", expected.getValue("code").jsonPrimitive.content,
                (failure as? CapabilityException)?.code ?: "OK",
            )
            return
        }
        assertNull("$label must succeed, got $failure", failure)
        val result = produced.getOrThrow().jsonObject
        for ((key, want) in expected.getValue("result").jsonObject) {
            val pattern = (want as? JsonObject)?.takeIf { it.size == 1 }
                ?.let { (it["\$match"] as? JsonPrimitive)?.takeIf { part -> part.isString }?.content }
            if (pattern != null) {
                val text = result[key]?.jsonPrimitive?.content
                assertNotNull("$label result.$key", text)
                assertTrue("$label result.$key = $text vs $pattern", Regex(pattern).matches(text!!))
            } else {
                assertEquals("$label result.$key", want, result[key])
            }
        }
    }

    /**
     * Expands the three size shorthands the vector file documents, with the container kind taken from the
     * value's destination: an `in` value and a `json` field hold an array, every other field a string.
     * `{"$props":1025}` is an object of 1025 properties `k0..k1024` each the integer 1, `{"$depth":33}` an
     * object nested 33 levels deep (`{"k":{"k":…1}}`), whose leaf sits at depth 33 counting a scalar as 0.
     * `db.transaction` carries nested `record`/`patch` bodies, so its `ops` entries are expanded by the
     * same rule against the same declaration — as `DbValueVectorsPortInstrumentedTest` expands them too.
     */
    private fun expandArgs(args: JsonObject, definition: JsonObject): JsonObject {
        val expanded = LinkedHashMap<String, JsonElement>(args)
        for (key in listOf("record", "patch")) {
            val body = args[key] as? JsonObject ?: continue
            expanded[key] = JsonObject(body.mapValues { (field, value) -> expand(value, kindOf(declaredType(definition, field))) })
        }
        (args["where"] as? JsonArray)?.let { clauses ->
            expanded["where"] = JsonArray(clauses.map { clause ->
                val item = clause.jsonObject
                val field = (item["field"] as? JsonPrimitive)?.content.orEmpty()
                val op = (item["op"] as? JsonPrimitive)?.content
                JsonObject(item.mapValues { (name, value) ->
                    if (name == "value") expand(value, kindOf(declaredType(definition, field), op)) else value
                })
            })
        }
        (args["ops"] as? JsonArray)?.let { ops ->
            expanded["ops"] = JsonArray(ops.map { op -> if (op is JsonObject) expandArgs(op, definition) else op })
        }
        return JsonObject(expanded)
    }

    private fun declaredType(definition: JsonObject, field: String): String {
        val fields = definition.getValue("fields").jsonObject
        val primaryKey = (definition["primaryKey"] as? JsonPrimitive)?.content ?: "id"
        if (field == primaryKey && field !in fields) return "string"
        return (fields[field] as? JsonObject)?.get("type")?.jsonPrimitive?.content ?: "string"
    }

    private fun kindOf(type: String, op: String? = null): Marker =
        if (op == "in" || type == "json") Marker.ARRAY else Marker.TEXT

    /** A shorthand marker and the container kind its destination expects. */
    private enum class Marker { ARRAY, TEXT }

    private fun expand(element: JsonElement, kind: Marker): JsonElement = when (element) {
        is JsonArray -> JsonArray(element.map { expand(it, kind) })
        is JsonObject -> when {
            element.size == 1 && "\$repeat" in element -> {
                val parts = element.getValue("\$repeat").jsonArray
                val count = parts[1].jsonPrimitive.int
                if (kind == Marker.ARRAY) JsonArray(List(count) { parts[0] })
                else JsonPrimitive(parts[0].jsonPrimitive.content.repeat(count))
            }
            element.size == 1 && "\$props" in element -> {
                val count = element.getValue("\$props").jsonPrimitive.int
                JsonObject((0 until count).associate { "k$it" to JsonPrimitive(1) })
            }
            element.size == 1 && "\$depth" in element -> {
                var value: JsonElement = JsonPrimitive(1) // a scalar is depth 0
                repeat(element.getValue("\$depth").jsonPrimitive.int) { value = buildJsonObject { put("k", value) } }
                value
            }
            else -> JsonObject(element.mapValues { (key, value) -> if (key == "\$match") value else expand(value, kind) })
        }
        else -> element
    }
}
