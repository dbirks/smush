package com.smush.core

import kotlinx.serialization.json.*

/**
 * Typed local collections (K-03) — the `db.*` surface of `protocol/capabilities/db.json`.
 *
 * [CapabilityBroker] takes this port instead of a SQLite dependency: the broker validates every
 * argument against the registry bounds with the pure helpers in [DbArgs] and every result against
 * the registry output shapes with [DbResults] (both JVM-testable, no Android types). The port does
 * the device work — one physical database per app namespace, per-collection tables created only
 * from regex-checked identifiers, all values bound — and throws [CapabilityException] with the
 * registry error codes (INVALID_ARGUMENT, NOT_FOUND, CONFLICT, QUOTA). Any other exception is
 * reported as INTERNAL by the broker; a port that cannot run must stay null so the broker answers
 * UNAVAILABLE (AC-27).
 */
interface AppCollectionStorage {
    /** `db.collections`: a JSON array of `{name, fields, primaryKey?, recordCount}`. */
    fun collections(): JsonElement

    /** `db.createCollection`: `{name, created, version}`; same definition replays `created: false`. */
    fun createCollection(name: String, fields: JsonObject, primaryKey: String?): JsonElement

    /** `db.query`: `{records, truncated, nextCursor?}`; [where] and [orderBy] are already bounded. */
    fun query(
        collection: String,
        where: List<DbWhereClause>,
        orderBy: List<DbOrderByKey>,
        limit: Int,
        cursor: String?,
    ): JsonElement

    /** `db.insert`: `{id, created}`. */
    fun insert(collection: String, record: JsonObject): JsonElement

    /** `db.update`: `{id, updated}`. */
    fun update(collection: String, id: String, patch: JsonObject): JsonElement

    /** `db.delete`: `{id, deleted}`; deleting an absent id succeeds with `deleted: false`. */
    fun delete(collection: String, id: String): JsonElement

    /** `db.transaction`: `{applied, count}`; all-or-nothing, first failing op's error propagates. */
    fun transaction(ops: List<DbTransactionOp>): JsonElement
}

/** One validated `db.query` filter clause; all clauses AND together. */
data class DbWhereClause(val field: String, val op: String, val value: JsonElement)

/** One validated `db.query` sort key; `dir` is `asc` or `desc`. */
data class DbOrderByKey(val field: String, val dir: String)

/** One validated `db.transaction` operation (`op` is `insert`, `update` or `delete`). */
data class DbTransactionOp(
    val op: String,
    val collection: String,
    val id: String? = null,
    val record: JsonObject? = null,
    val patch: JsonObject? = null,
)

/**
 * The ADR-0037 value contract, in one place: the `datetime` grammar of rule 1, the declared-field-type
 * rule of rule 2 and the primary-key rule of rule 5. [DbArgs] and every port share these verdicts, so
 * the broker, the device port and the JVM tests can never disagree about the same value; the port
 * stays responsible only for turning an accepted value into a bound statement.
 *
 * Bounds (rule 3) are [DbArgs.valueBounds]; the registry text in `protocol/capabilities/db.json` is
 * the source this object transcribes.
 */
object DbValues {
    /** ADR-0037 rule 2: `integer` values must sit inside the IEEE-754 safe-integer range `±(2^53-1)`. */
    const val MAX_SAFE_INTEGER = 9007199254740991L

    /**
     * ADR-0037 rule 1 grammar, copied from the registry description of `db.createCollection`: an
     * RFC 3339 `date-time` with an explicit offset, 1-9 fraction digits, uppercase `T`/`Z`. Shape
     * only — [isValidDatetime] adds the calendar validity the registry sentence demands.
     */
    val DATETIME_RE: Regex =
        Regex("^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,9})?(Z|[+-]\\d{2}:\\d{2})$")

    /** The same grammar with capture groups, for the calendar checks. */
    private val DATETIME_PARTS: Regex = Regex(
        """^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?""" +
            """(Z|([+-])(\d{2}):(\d{2}))$""",
    )

    /** Whether [text] is a legal `datetime` write (rule 1): grammar, calendar and offset ranges. */
    fun isValidDatetime(text: String): Boolean {
        if (!DATETIME_RE.matches(text)) return false
        val parts = DATETIME_PARTS.matchEntire(text) ?: return false
        val year = parts.groupValues[1].toInt()
        val month = parts.groupValues[2].toInt()
        val day = parts.groupValues[3].toInt()
        val hour = parts.groupValues[4].toInt()
        val minute = parts.groupValues[5].toInt()
        val second = parts.groupValues[6].toInt()
        val utc = parts.groupValues[8] == "Z"
        val offsetHour = if (utc) 0 else parts.groupValues[10].toInt()
        val offsetMinute = if (utc) 0 else parts.groupValues[11].toInt()
        if (month !in 1..12) return false
        if (day !in 1..daysInMonth(year, month)) return false
        if (hour > 23 || minute > 59 || second > 60) return false // second 60 is an accepted leap second
        return offsetHour <= 23 && offsetMinute <= 59
    }

    private fun daysInMonth(year: Int, month: Int): Int = when (month) {
        1, 3, 5, 7, 8, 10, 12 -> 31
        4, 6, 9, 11 -> 30
        else -> if (isLeapYear(year)) 29 else 28
    }

    private fun isLeapYear(year: Int): Boolean = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)

    /**
     * Rule 2 for an `integer` field: a JSON number with no fractional part inside the safe-integer
     * range. `3` and `3.0` (and `3e2`) are integers, `3.5`, `1e30`, `9007199254740992`, a JSON string
     * and a JSON boolean are not; null when the value must be refused.
     */
    fun integerValue(element: JsonElement): Long? {
        val primitive = element as? JsonPrimitive ?: return null
        if (primitive.isString) return null
        primitive.longOrNull?.let { return it.takeIf { value -> value in -MAX_SAFE_INTEGER..MAX_SAFE_INTEGER } }
        val double = primitive.doubleOrNull ?: return null // "true", "NaN", garbage
        if (!double.isFinite()) return null
        if (double < -MAX_SAFE_INTEGER.toDouble() || double > MAX_SAFE_INTEGER.toDouble()) return null
        val whole = double.toLong()
        if (whole.toDouble() != double) return null
        return whole
    }

    /**
     * Rule 2: whether [element] may be written to a field of declared type [type]. A `datetime` field
     * requires the rule 1 grammar, an `integer` field the integral number above, a `number` field any
     * finite JSON number, a `json` field any `jsonValue` (null included). Used for writes (violation is
     * INVALID_ARGUMENT) and for `where` values (violation is not an error, it only never matches).
     */
    fun matchesFieldType(type: String, element: JsonElement): Boolean = when (type) {
        "string" -> element is JsonPrimitive && element.isString
        "datetime" -> element is JsonPrimitive && element.isString && isValidDatetime(element.content)
        "integer" -> integerValue(element) != null
        "number" -> element is JsonPrimitive && !element.isString && element.doubleOrNull?.isFinite() == true
        // `booleanOrNull` reads the primitive's text, so a quoted `"true"` must be excluded by hand.
        "boolean" -> element is JsonPrimitive && !element.isString && element.booleanOrNull != null
        "json" -> true
        else -> false
    }

    /**
     * Rule 5 on insert: absent or `null` returns null (the port generates a UUID), `""` or a value
     * outside the registry id pattern answers INVALID_ARGUMENT, as does a non-string.
     */
    fun insertPrimaryKey(element: JsonElement?, fieldName: String): String? {
        if (element == null || element is JsonNull) return null
        val text = (element as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?: throw CapabilityException("INVALID_ARGUMENT", "primary key '$fieldName' must be a string")
        if (text.isEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "primary key '$fieldName' must not be empty")
        }
        if (!DbArgs.ID.matches(text)) {
            throw CapabilityException("INVALID_ARGUMENT", "invalid primary key value")
        }
        return text
    }

    /**
     * Rule 5 on update: a patch that names the primary key with a non-string (including `null`) answers
     * INVALID_ARGUMENT, with a different string answers CONFLICT, with the same value is a no-op.
     */
    fun checkPatchPrimaryKey(element: JsonElement?, currentId: String, fieldName: String) {
        val text = (element as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?: throw CapabilityException("INVALID_ARGUMENT", "primary key '$fieldName' must be a string")
        if (text != currentId) {
            throw CapabilityException("CONFLICT", "primary key '$fieldName' cannot be changed")
        }
    }
}

/**
 * Pure argument validation for `db.*` against the registry limits (protocol/capabilities/db.json).
 * Every host must re-check names before using them as identifiers and bind every value (K-03:
 * "no untrusted SQL identifiers without validation").
 */
object DbArgs {
    const val MAX_COLLECTIONS = 64
    const val MAX_FIELDS = 64
    const val MAX_WHERE_CLAUSES = 32
    const val MAX_ORDER_KEYS = 8
    const val MAX_LIMIT = 500
    const val MAX_CURSOR_CHARS = 256
    const val MAX_TRANSACTION_OPS = 200
    const val MAX_RECORD_PROPERTIES = 64
    const val MAX_VALUE_STRING_CHARS = 262144
    const val MAX_VALUE_ARRAY_ITEMS = 1024
    const val MAX_VALUE_OBJECT_PROPERTIES = 1024
    const val MAX_VALUE_KEY_CHARS = 256

    /** ADR-0037 rule 3: nesting depth cap, counting a scalar as depth 0 and `[1]` as depth 1. */
    const val MAX_VALUE_DEPTH = 32

    val NAME: Regex = Regex("^[a-z][A-Za-z0-9_]{0,63}$")
    val ID: Regex = Regex("^[A-Za-z0-9_.:-]{1,128}$")
    val FIELD_TYPES = setOf("string", "number", "integer", "boolean", "json", "datetime")
    val WHERE_OPS = setOf("=", "!=", "<", "<=", ">", ">=", "in", "prefix")

    private fun invalid(reason: String) = CapabilityException("INVALID_ARGUMENT", reason)

    /** Collection / field / primaryKey name (`^[a-z][A-Za-z0-9_]{0,63}$`). */
    fun name(value: String?, what: String): String =
        value?.takeIf { NAME.matches(it) } ?: throw invalid("invalid $what")

    /** Record id (`^[A-Za-z0-9_.:-]{1,128}$`). */
    fun id(value: String?, what: String = "record id"): String =
        value?.takeIf { ID.matches(it) } ?: throw invalid("invalid $what")

    /** `db.createCollection` `fields`: 1..64 `{type, indexed?, required?}` entries keyed by field name. */
    fun fields(value: JsonElement?): JsonObject {
        val fields = value as? JsonObject ?: throw invalid("fields must be an object")
        if (fields.isEmpty() || fields.size > MAX_FIELDS) throw invalid("fields must have 1..$MAX_FIELDS properties")
        for ((fieldName, definition) in fields) {
            if (!NAME.matches(fieldName)) throw invalid("invalid field name '$fieldName'")
            fieldDefinition(definition)
        }
        return fields
    }

    private fun fieldDefinition(value: JsonElement) {
        val definition = value as? JsonObject ?: throw invalid("field definition must be an object")
        if (definition.keys.any { it !in setOf("type", "indexed", "required") }) {
            throw invalid("unexpected field definition property")
        }
        val type = (definition["type"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?: throw invalid("field type must be a string")
        if (type !in FIELD_TYPES) throw invalid("unsupported field type '$type'")
        for (flag in listOf("indexed", "required")) {
            val element = definition[flag]
            if (element != null && !(element is JsonPrimitive && element.booleanOrNull != null)) {
                throw invalid("field '$flag' must be a boolean")
            }
        }
    }

    /** `db.query` `where`: 1..32 `{field, op, value}` clauses. */
    fun where(value: JsonElement?): List<DbWhereClause> {
        val clauses = value as? JsonArray ?: throw invalid("where must be an array")
        if (clauses.size !in 1..MAX_WHERE_CLAUSES) throw invalid("where must have 1..$MAX_WHERE_CLAUSES clauses")
        return clauses.map { element ->
            val clause = element as? JsonObject ?: throw invalid("where clause must be an object")
            if (clause.keys.any { it !in setOf("field", "op", "value") }) {
                throw invalid("unexpected where clause property")
            }
            val field = (clause["field"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw invalid("where clause requires 'field'")
            if (!NAME.matches(field)) throw invalid("invalid where field '$field'")
            val op = (clause["op"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw invalid("where clause requires 'op'")
            if (op !in WHERE_OPS) throw invalid("unsupported where op '$op'")
            val rawValue = clause["value"] ?: throw invalid("where clause requires 'value'")
            if (op == "in" && rawValue !is JsonArray) throw invalid("where op 'in' requires an array value")
            if (op == "prefix" && (rawValue as? JsonPrimitive)?.isString != true) {
                throw invalid("where op 'prefix' requires a string value")
            }
            valueBounds(rawValue)
            DbWhereClause(field, op, rawValue)
        }
    }

    /** `db.query` `orderBy`: 1..8 `{field, dir?}` keys. */
    fun orderBy(value: JsonElement?): List<DbOrderByKey> {
        val keys = value as? JsonArray ?: throw invalid("orderBy must be an array")
        if (keys.size !in 1..MAX_ORDER_KEYS) throw invalid("orderBy must have 1..$MAX_ORDER_KEYS keys")
        return keys.map { element ->
            val key = element as? JsonObject ?: throw invalid("orderBy key must be an object")
            if (key.keys.any { it !in setOf("field", "dir") }) throw invalid("unexpected orderBy key property")
            val field = (key["field"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw invalid("orderBy key requires 'field'")
            if (!NAME.matches(field)) throw invalid("invalid orderBy field '$field'")
            val dir = (key["dir"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: "asc"
            if (dir !in setOf("asc", "desc")) throw invalid("unsupported orderBy direction '$dir'")
            DbOrderByKey(field, dir)
        }
    }

    /**
     * `db.query` `limit`: an integer 1..500, default 500 when absent. An explicit `null` answers
     * INVALID_ARGUMENT rather than defaulting (ADR-0037 rule 6), and so does a fractional or
     * non-numeric value; `2.0` is an integer, as the registry's `"type": "integer"` counts it.
     */
    fun limit(value: JsonElement?): Int = when {
        value == null -> MAX_LIMIT
        value !is JsonPrimitive || value.isString -> throw invalid("limit must be an integer")
        else -> {
            val number = DbValues.integerValue(value) ?: throw invalid("limit must be an integer")
            if (number !in 1L..MAX_LIMIT.toLong()) throw invalid("limit must be 1..$MAX_LIMIT")
            number.toInt()
        }
    }

    /** `db.query` `cursor`: at most 256 characters; the port decides the format. */
    fun cursor(value: JsonElement?): String? = when (value) {
        null, JsonNull -> null
        is JsonPrimitive -> {
            val text = if (value.isString) value.content else throw invalid("cursor must be a string")
            if (text.length > MAX_CURSOR_CHARS) throw invalid("cursor exceeds $MAX_CURSOR_CHARS characters")
            text
        }
        else -> throw invalid("cursor must be a string")
    }

    /** `db.insert` `record` / `db.update` `patch` / transaction `record`/`patch`: 1..64 typed properties. */
    fun record(value: JsonElement?, what: String): JsonObject {
        val record = value as? JsonObject ?: throw invalid("$what must be an object")
        if (record.isEmpty() || record.size > MAX_RECORD_PROPERTIES) {
            throw invalid("$what must have 1..$MAX_RECORD_PROPERTIES properties")
        }
        for ((name, element) in record) {
            if (!NAME.matches(name)) throw invalid("invalid $what property '$name'")
            valueBounds(element)
        }
        return record
    }

    /** `db.transaction` `ops`: 1..200 insert/update/delete operations. */
    fun ops(value: JsonElement?): List<DbTransactionOp> {
        val rawOps = value as? JsonArray ?: throw invalid("ops must be an array")
        if (rawOps.size !in 1..MAX_TRANSACTION_OPS) {
            throw invalid("ops must contain 1..$MAX_TRANSACTION_OPS operations")
        }
        return rawOps.map { element ->
            val item = element as? JsonObject ?: throw invalid("transaction op must be an object")
            val op = (item["op"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw invalid("transaction op is missing 'op'")
            if (op !in setOf("insert", "update", "delete")) throw invalid("unsupported transaction op '$op'")
            val collection = (item["collection"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: throw invalid("transaction op is missing 'collection'")
            if (!NAME.matches(collection)) throw invalid("invalid transaction op collection")
            val allowed = when (op) {
                "insert" -> setOf("op", "collection", "record")
                "update" -> setOf("op", "collection", "id", "patch")
                else -> setOf("op", "collection", "id")
            }
            if (item.keys.any { it !in allowed }) throw invalid("unexpected transaction op property for '$op'")
            val id = (item["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            val record = item["record"]?.let { record(it, "record") }
            val patch = item["patch"]?.let { record(it, "patch") }
            when (op) {
                "insert" -> if (record == null) throw invalid("transaction insert requires a record")
                "update" -> if (id == null || patch == null) throw invalid("transaction update requires an id and a patch")
                else -> if (id == null) throw invalid("transaction delete requires an id")
            }
            id?.let { id(it) }
            DbTransactionOp(op, collection, id, record, patch)
        }
    }

    /**
     * Bounds of the registry `jsonValue` plus the ADR-0037 rule 3 depth cap: string length, array
     * items, object properties, key length and nesting depth, counting a scalar as depth 0 and `[1]`
     * as depth 1. Applied to writes and to every `where` value alike. A container is a level of its
     * own, so the cap is checked on the container before its children are looked at: an empty object
     * or array at level 33 is over the cap, which is also how the two TypeScript hosts count.
     */
    fun valueBounds(value: JsonElement, depth: Int = 0) {
        if (depth > MAX_VALUE_DEPTH) throw invalid("value nesting exceeds $MAX_VALUE_DEPTH levels")
        when (value) {
            is JsonArray -> {
                if (depth >= MAX_VALUE_DEPTH) throw invalid("value nesting exceeds $MAX_VALUE_DEPTH levels")
                if (value.size > MAX_VALUE_ARRAY_ITEMS) throw invalid("value array exceeds $MAX_VALUE_ARRAY_ITEMS items")
                value.forEach { valueBounds(it, depth + 1) }
            }
            is JsonObject -> {
                if (depth >= MAX_VALUE_DEPTH) throw invalid("value nesting exceeds $MAX_VALUE_DEPTH levels")
                if (value.size > MAX_VALUE_OBJECT_PROPERTIES) {
                    throw invalid("value object exceeds $MAX_VALUE_OBJECT_PROPERTIES properties")
                }
                for ((key, element) in value) {
                    if (key.length > MAX_VALUE_KEY_CHARS) throw invalid("value object key exceeds $MAX_VALUE_KEY_CHARS characters")
                    valueBounds(element, depth + 1)
                }
            }
            is JsonPrimitive -> {
                if (value.isString && value.content.length > MAX_VALUE_STRING_CHARS) {
                    throw invalid("value string exceeds $MAX_VALUE_STRING_CHARS characters")
                }
            }
            else -> Unit
        }
    }
}

/**
 * Result validation for `db.*`: the broker trusts a port only as far as the registry output
 * schemas (protocol/capabilities/db.json). A port result that violates its shape is an INTERNAL
 * host fault, never forwarded to the guest.
 */
object DbResults {
    private fun internal(reason: String) = CapabilityException("INTERNAL", reason)

    private fun obj(element: JsonElement, method: String): JsonObject =
        element as? JsonObject ?: throw internal("$method result is not an object")

    private fun string(element: JsonElement?, pattern: Regex, what: String): String {
        val text = (element as? JsonPrimitive)?.takeIf { it.isString }?.content
        if (text == null || !pattern.matches(text)) throw internal("result $what violates its contract")
        return text
    }

    private fun bool(element: JsonElement?, what: String): Boolean {
        val value = (element as? JsonPrimitive)?.booleanOrNull
            ?: throw internal("result $what violates its contract")
        return value
    }

    private fun long(element: JsonElement?, minimum: Long, maximum: Long, what: String): Long {
        val value = (element as? JsonPrimitive)?.longOrNull
        if (value == null || value < minimum || value > maximum) {
            throw internal("result $what violates its contract")
        }
        return value
    }

    fun collections(element: JsonElement): JsonElement {
        val items = element as? JsonArray
            ?: throw internal("db.collections result is not an array")
        if (items.size > DbArgs.MAX_COLLECTIONS) {
            throw internal("db.collections result exceeds ${DbArgs.MAX_COLLECTIONS} items")
        }
        for (item in items) {
            val description = item as? JsonObject
                ?: throw internal("collection description is not an object")
            if (description.keys.any { it !in setOf("name", "fields", "primaryKey", "recordCount") }) {
                throw internal("collection description violates its contract")
            }
            string(description["name"], DbArgs.NAME, "collection name")
            val fields = description["fields"] as? JsonArray
                ?: throw internal("collection fields is not an array")
            if (fields.size > DbArgs.MAX_FIELDS) throw internal("collection fields exceed ${DbArgs.MAX_FIELDS}")
            for (field in fields) {
                val definition = field as? JsonObject
                    ?: throw internal("collection field is not an object")
                if (definition.keys.any { it !in setOf("name", "type", "indexed", "required") }) {
                    throw internal("collection field violates its contract")
                }
                string(definition["name"], DbArgs.NAME, "field name")
                val type = (definition["type"] as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (type == null || type !in DbArgs.FIELD_TYPES) {
                    throw internal("collection field type violates its contract")
                }
                if (definition["indexed"] != null) bool(definition["indexed"], "field indexed")
                if (definition["required"] != null) bool(definition["required"], "field required")
            }
            if (description["primaryKey"] != null) string(description["primaryKey"], DbArgs.NAME, "primary key")
            if (description["recordCount"] != null) long(description["recordCount"], 0, Long.MAX_VALUE, "recordCount")
        }
        return items
    }

    fun createCollection(element: JsonElement): JsonObject {
        val result = obj(element, "db.createCollection")
        if (result.keys.any { it !in setOf("name", "created", "version") }) {
            throw internal("db.createCollection result violates its contract")
        }
        string(result["name"], DbArgs.NAME, "collection name")
        bool(result["created"], "created")
        if (result["version"] != null) long(result["version"], 1, Long.MAX_VALUE, "version")
        return result
    }

    fun query(element: JsonElement): JsonObject {
        val result = obj(element, "db.query")
        if (result.keys.any { it !in setOf("records", "truncated", "nextCursor") }) {
            throw internal("db.query result violates its contract")
        }
        val records = result["records"] as? JsonArray
            ?: throw internal("db.query records is not an array")
        if (records.size > DbArgs.MAX_LIMIT) throw internal("db.query records exceed ${DbArgs.MAX_LIMIT}")
        for (record in records) {
            val body = record as? JsonObject
                ?: throw internal("db.query record is not an object")
            if (body.size > DbArgs.MAX_RECORD_PROPERTIES) {
                throw internal("db.query record exceeds ${DbArgs.MAX_RECORD_PROPERTIES} properties")
            }
            for ((key, value) in body) {
                if (!DbArgs.NAME.matches(key)) throw internal("db.query record property violates its contract")
                // ADR-0037 rule 4: a stored `null` is an absent property, so results never carry one.
                if (value is JsonNull) throw internal("db.query record carries an explicit null")
                DbArgs.valueBounds(value)
            }
        }
        bool(result["truncated"], "truncated")
        if (result["nextCursor"] != null) {
            val cursor = (result["nextCursor"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            if (cursor == null || cursor.length > DbArgs.MAX_CURSOR_CHARS) {
                throw internal("db.query cursor violates its contract")
            }
        }
        return result
    }

    private fun idResult(element: JsonElement, method: String, flag: String): JsonObject {
        val result = obj(element, method)
        if (result.keys != setOf("id", flag)) throw internal("$method result violates its contract")
        string(result["id"], DbArgs.ID, "id")
        bool(result[flag], flag)
        return result
    }

    fun insert(element: JsonElement): JsonObject = idResult(element, "db.insert", "created")

    fun update(element: JsonElement): JsonObject = idResult(element, "db.update", "updated")

    fun delete(element: JsonElement): JsonObject = idResult(element, "db.delete", "deleted")

    fun transaction(element: JsonElement): JsonObject {
        val result = obj(element, "db.transaction")
        if (result.keys != setOf("applied", "count")) throw internal("db.transaction result violates its contract")
        bool(result["applied"], "applied")
        long(result["count"], 1L, DbArgs.MAX_TRANSACTION_OPS.toLong(), "count")
        return result
    }
}
