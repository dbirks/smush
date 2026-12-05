package com.smush.app

import android.database.Cursor
import android.database.sqlite.SQLiteConstraintException
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteDiskIOException
import android.database.sqlite.SQLiteFullException
import com.smush.core.AppCollectionStorage
import com.smush.core.CapabilityException
import com.smush.core.DbArgs
import com.smush.core.DbOrderByKey
import com.smush.core.DbTransactionOp
import com.smush.core.DbValues
import com.smush.core.DbWhereClause
import java.security.MessageDigest
import java.util.UUID
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put

/**
 * Version-2 schema for the per-install database (K-03, one physical DB per app namespace): the
 * version-1 `kv` table plus the collection catalog. Per-collection tables are created on demand
 * by [AppCollectionsSqlite].
 */
internal object CollectionsSchema {
    const val VERSION = 2

    fun create(db: SQLiteDatabase) {
        db.execSQL(
            "CREATE TABLE IF NOT EXISTS smush_collections (" +
                "name TEXT PRIMARY KEY, definition_hash TEXT NOT NULL, version INTEGER NOT NULL, " +
                "fields_json TEXT NOT NULL, primary_key TEXT NOT NULL)",
        )
    }
}

/**
 * K-03 collections over the install's own database — the same physical file as the KV table, so
 * deleting the file (uninstall, wipe) removes the collections with it. Table and column names
 * come only from regex-checked identifiers the host itself stored in `smush_collections`; every
 * value is bound as a parameter (K-03: "no untrusted SQL identifiers without validation").
 *
 * The install's shared byte budget (KV + files + collections, [AppStorage.QUOTA_BYTES]) is
 * enforced before each write, and a genuinely full disk — `SQLITE_FULL`, which auto-rolls the
 * transaction back — is reported as QUOTA, never INTERNAL (AC-09 "full disk reported"; RR2
 * precedent: [inTransactionKeepingCause] keeps the cause, `execSQL` never swallows errors like
 * `insertWithOnConflict` does).
 */
class AppCollectionsSqlite(private val storage: AppStorage) : AppCollectionStorage {

    /** A collection definition read from `smush_collections`; [fields] holds the declared fields. */
    private class CollectionDef(
        val name: String,
        val primaryKey: String,
        val fields: LinkedHashMap<String, String>,
        val indexed: Set<String>,
        val required: Set<String>,
        val version: Int,
    ) {
        val table: String get() = "c_$name"

        /** Physical columns in `c_<name>`: all declared fields plus an implicit string primary key if omitted. */
        val columns: LinkedHashMap<String, String> = if (primaryKey in fields) {
            fields
        } else {
            LinkedHashMap<String, String>(fields.size + 1).apply {
                put(primaryKey, "string")
                putAll(fields)
            }
        }
    }

    private class ReadRow(val record: LinkedHashMap<String, JsonElement?>, val rowBytes: Long)

    private class Bound(val value: Any?, val bytes: Long)

    // ---- schema ----

    private fun parseDefinition(name: String, primaryKey: String, fieldsJson: String, version: Int): CollectionDef {
        if (!DbArgs.NAME.matches(name)) throw IllegalStateException("corrupt collection name: $name")
        if (!DbArgs.NAME.matches(primaryKey)) throw IllegalStateException("corrupt primaryKey: $primaryKey")
        val fields = LinkedHashMap<String, String>()
        val indexed = HashSet<String>()
        val required = HashSet<String>()
        for (element in Json.parseToJsonElement(fieldsJson).jsonArray) {
            val field = element.jsonObject
            val fieldName = field.getValue("name").jsonPrimitive.content
            if (!DbArgs.NAME.matches(fieldName)) throw IllegalStateException("corrupt field name: $fieldName")
            val type = field.getValue("type").jsonPrimitive.content
            if (type !in DbArgs.FIELD_TYPES) throw IllegalStateException("corrupt field type: $type")
            fields[fieldName] = type
            if (field["indexed"]?.jsonPrimitive?.booleanOrNull == true) indexed.add(fieldName)
            if (field["required"]?.jsonPrimitive?.booleanOrNull == true) required.add(fieldName)
        }
        return CollectionDef(name, primaryKey, fields, indexed, required, version)
    }

    private fun loadDefinition(db: SQLiteDatabase, name: String): CollectionDef? {
        db.rawQuery("SELECT primary_key, fields_json, version FROM smush_collections WHERE name = ?", arrayOf(name)).use { c ->
            if (!c.moveToFirst()) return null
            return parseDefinition(name, c.getString(0), c.getString(1), c.getInt(2))
        }
    }

    /** The catalog's byte share of the shared budget: definition rows plus every stored record row. */
    fun collectionsBytes(db: SQLiteDatabase): Long {
        var total = 0L
        db.rawQuery("SELECT name, definition_hash, fields_json, primary_key, version FROM smush_collections", null).use { c ->
            while (c.moveToNext()) {
                val name = c.getString(0)
                val hash = c.getString(1)
                val fieldsJson = c.getString(2)
                val primaryKey = c.getString(3)
                val def = parseDefinition(name, primaryKey, fieldsJson, c.getInt(4))
                total += (utf8Bytes(name) + utf8Bytes(hash) + utf8Bytes(fieldsJson) + utf8Bytes(primaryKey))
                val expression = def.columns.keys.joinToString(" + ") { "COALESCE(length(CAST(\"$it\" AS BLOB)), 0)" }
                db.rawQuery("SELECT COALESCE(SUM($expression), 0) FROM ${def.table}", null).use { s ->
                    if (s.moveToFirst()) total += s.getLong(0)
                }
            }
        }
        return total
    }

    private fun sqlType(type: String): String = when (type) {
        "string", "datetime", "json" -> "TEXT"
        "integer", "boolean" -> "INTEGER"
        "number" -> "REAL"
        else -> error("unreachable: field type validated before storage")
    }

    private fun createTable(db: SQLiteDatabase, def: CollectionDef) {
        val columns = def.columns.entries.joinToString(", ") { (fieldName, type) ->
            "\"$fieldName\" ${sqlType(type)}${if (fieldName == def.primaryKey) " PRIMARY KEY" else ""}"
        }
        db.execSQL("CREATE TABLE ${def.table} ($columns)")
        for (fieldName in def.indexed - def.primaryKey) {
            db.execSQL("CREATE INDEX idx_${def.table}_$fieldName ON ${def.table} (\"$fieldName\")")
        }
    }

    /**
     * Validate the declared fields: if the primary key is declared explicitly, it must be a string
     * field since record ids are strings (`^[A-Za-z0-9_.:-]{1,128}$`).
     */
    private fun validateFields(fields: JsonObject, primaryKey: String): LinkedHashMap<String, JsonObject> {
        val validated = LinkedHashMap<String, JsonObject>()
        for ((fieldName, definition) in fields) {
            val def = definition.jsonObject
            if (fieldName == primaryKey && def.getValue("type").jsonPrimitive.content != "string") {
                throw CapabilityException("INVALID_ARGUMENT", "primary key '$primaryKey' must be a string field")
            }
            validated[fieldName] = def
        }
        return validated
    }

    /** Canonical `{name, type, indexed, required}` array (sorted by field name) as stored JSON text. */
    private fun canonicalFields(validated: LinkedHashMap<String, JsonObject>): String = buildJsonArray {
        validated.keys.sorted().forEach { fieldName ->
            val def = validated.getValue(fieldName).jsonObject
            add(buildJsonObject {
                put("name", fieldName)
                put("type", def.getValue("type"))
                put("indexed", def["indexed"]?.jsonPrimitive?.booleanOrNull ?: false)
                put("required", def["required"]?.jsonPrimitive?.booleanOrNull ?: false)
            })
        }
    }.toString()

    private fun sha256Hex(text: String): String =
        MessageDigest.getInstance("SHA-256").digest(text.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) }

    private fun utf8Bytes(text: String): Long = text.toByteArray(Charsets.UTF_8).size.toLong()

    private inline fun <T> inWriteTx(db: SQLiteDatabase, block: () -> T): T = try {
        db.inTransactionKeepingCause(block)
    } catch (_: SQLiteFullException) {
        throw CapabilityException("QUOTA", "app storage quota exceeded")
    } catch (_: SQLiteDiskIOException) {
        throw CapabilityException("QUOTA", "app storage quota exceeded")
    }

    // ---- db.collections ----

    override fun collections(): JsonElement = synchronized(storage.quotaLock) {
        val db = storage.db
        val items = ArrayList<JsonElement>()
        db.rawQuery("SELECT name, primary_key, fields_json FROM smush_collections ORDER BY name", null).use { c ->
            while (c.moveToNext()) {
                val name = c.getString(0)
                if (!DbArgs.NAME.matches(name)) throw IllegalStateException("corrupt collection catalog: $name")
                val count = db.rawQuery("SELECT COUNT(*) FROM c_$name", null).use { s -> if (s.moveToFirst()) s.getInt(0) else 0 }
                items.add(buildJsonObject {
                    put("name", name)
                    put("primaryKey", c.getString(1))
                    put("fields", Json.parseToJsonElement(c.getString(2)))
                    put("recordCount", count)
                })
            }
        }
        JsonArray(items)
    }

    // ---- db.createCollection ----

    override fun createCollection(name: String, fields: JsonObject, primaryKey: String?): JsonElement =
        synchronized(storage.quotaLock) {
            val pk = primaryKey ?: "id"
            val canonical = canonicalFields(validateFields(fields, pk))
            val hash = sha256Hex("$pk|$canonical")
            val db = storage.db
            inWriteTx(db) {
                val existing = db.rawQuery("SELECT definition_hash, version FROM smush_collections WHERE name = ?", arrayOf(name)).use { c ->
                    if (c.moveToFirst()) c.getString(0) to c.getInt(1) else null
                }
                if (existing != null) {
                    if (existing.first != hash) {
                        throw CapabilityException("CONFLICT", "collection '$name' already exists with a different definition")
                    }
                    buildJsonObject {
                        put("name", name)
                        put("created", false)
                        put("version", existing.second)
                    }
                } else {
                    val count = db.rawQuery("SELECT COUNT(*) FROM smush_collections", null).use { c -> if (c.moveToFirst()) c.getInt(0) else 0 }
                    if (count >= DbArgs.MAX_COLLECTIONS) {
                        throw CapabilityException("QUOTA", "at most ${DbArgs.MAX_COLLECTIONS} collections per app")
                    }
                    val metaBytes = utf8Bytes(canonical) + utf8Bytes(name) + utf8Bytes(hash) + utf8Bytes(pk)
                    if (storage.storedBytes(db) + metaBytes > AppStorage.QUOTA_BYTES) {
                        throw CapabilityException("QUOTA", "app storage quota exceeded")
                    }
                    createTable(db, parseDefinition(name, pk, canonical, 1))
                    db.execSQL(
                        "INSERT INTO smush_collections (name, definition_hash, version, fields_json, primary_key) VALUES (?, ?, 1, ?, ?)",
                        arrayOf(name, hash, canonical, pk),
                    )
                    buildJsonObject {
                        put("name", name)
                        put("created", true)
                        put("version", 1)
                    }
                }
            }
        }

    // ---- db.query ----

    override fun query(collection: String, where: List<DbWhereClause>, orderBy: List<DbOrderByKey>, limit: Int, cursor: String?): JsonElement =
        synchronized(storage.quotaLock) {
            val db = storage.db
            val def = loadDefinition(db, collection) ?: throw CapabilityException("NOT_FOUND", "collection '$collection' not found")
            val offset = cursor?.let { text ->
                if (!CURSOR.matches(text)) throw CapabilityException("INVALID_ARGUMENT", "invalid cursor")
                text.toLong()
            } ?: 0L
            for (clause in where) {
                if (clause.field !in def.columns) {
                    throw CapabilityException("INVALID_ARGUMENT", "unknown field '${clause.field}' in collection '${def.name}'")
                }
            }
            for (key in orderBy) {
                if (key.field !in def.columns) {
                    throw CapabilityException("INVALID_ARGUMENT", "unknown field '${key.field}' in collection '${def.name}'")
                }
            }
            for (clause in where) {
                if (neverMatches(def.columns.getValue(clause.field), clause)) return emptyPage()
            }
            val (whereSql, args, tempTables) = buildWhere(db, def, where)
            val orderParts = orderBy.map { key ->
                "\"${key.field}\" ${key.dir.uppercase()}"
            }.toMutableList()
            // The primary key is unique, so it makes ties deterministic across pages (a no-op when it
            // already is the last sort key).
            if (orderParts.lastOrNull() != "\"${def.primaryKey}\" ASC") orderParts += "\"${def.primaryKey}\" ASC"
            val columns = def.columns.keys.joinToString(", ") { "\"$it\"" }
            val sql = "SELECT $columns FROM ${def.table}" +
                (if (whereSql.isNotEmpty()) " WHERE $whereSql" else "") +
                " ORDER BY ${orderParts.joinToString(", ")}" +
                " LIMIT ? OFFSET ?"
            val rows = ArrayList<JsonElement>(limit + 1)
            try {
                db.rawQuery(sql, (args + (limit + 1).toString() + offset.toString()).toTypedArray()).use { c ->
                    while (c.moveToNext()) rows += rowToJson(def, c)
                }
            } finally {
                // Temp tables are per-connection and host-named; drop them on every exit path.
                for (table in tempTables) dropTempTable(db, table)
            }
            val truncated = rows.size > limit
            buildJsonObject {
                put("records", JsonArray(rows.subList(0, minOf(limit, rows.size))))
                put("truncated", truncated)
                if (truncated) put("nextCursor", (offset + limit).toString())
            }
        }

    private fun emptyPage(): JsonObject = buildJsonObject {
        put("records", JsonArray(emptyList<JsonElement>()))
        put("truncated", false)
    }

    /** Whether [clause] can match no row at all, per the declared field type and value (ADR-0037 rules 1-2). */
    private fun neverMatches(fieldType: String, clause: DbWhereClause): Boolean {
        val value = clause.value
        if (value is JsonNull) return clause.op in setOf("<", "<=", ">", ">=", "in", "prefix")
        if (clause.op == "in") {
            val items = value as? JsonArray ?: return true
            return items.none { it is JsonNull || isCompatibleValue(fieldType, it) }
        }
        if (clause.op == "prefix") {
            val text = (value as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return true
            // A prefix on a datetime field that breaks the rule 1 grammar cannot equal any stored text.
            return fieldType !in setOf("string", "datetime", "json") ||
                (fieldType == "datetime" && !DbValues.isValidDatetime(text))
        }
        // A value of the wrong type for the declared field — including a `datetime` value that violates
        // the rule 1 grammar — is never an error and never matches, for any operator (rule 2). Objects
        // and arrays in an ordering comparison on a `json` field are likewise incomparable.
        return !isCompatibleValue(fieldType, value) ||
            (fieldType == "json" && clause.op in setOf("<", "<=", ">", ">=") && value !is JsonPrimitive)
    }

    /** Rule 2 verdict for a non-null `where` value; a violation only means the clause never matches. */
    private fun isCompatibleValue(fieldType: String, value: JsonElement): Boolean =
        value !is JsonNull && DbValues.matchesFieldType(fieldType, value)

    /**
     * Builds the ANDed WHERE clause plus the bound values and the temp tables it created. `in`
     * values are materialized in per-clause temp tables so a 1024-element list never exceeds
     * SQLite's bound-parameter limit; temp table names are host-generated, values are bound.
     *
     * Every temp table is dropped again before this function throws (RR45-001) as well as by the caller's
     * `finally`: a name left held by an interrupted build would make the next query's `CREATE TEMP TABLE`
     * fail for the life of the connection, and each `CREATE` is preceded by a `DROP TABLE IF EXISTS` for
     * the same reason.
     */
    private fun buildWhere(db: SQLiteDatabase, def: CollectionDef, clauses: List<DbWhereClause>): Triple<String, ArrayList<String>, ArrayList<String>> {
        val parts = ArrayList<String>()
        val args = ArrayList<String>()
        val tempTables = ArrayList<String>()
        try {
            clauses.forEachIndexed { index, clause ->
                val fieldType = def.columns.getValue(clause.field)
                val value = clause.value
                when {
                    value is JsonNull -> parts += when (clause.op) {
                        "=" -> "\"${clause.field}\" IS NULL"
                        else -> "\"${clause.field}\" IS NOT NULL" // `!=` with null target
                    }
                    clause.op == "in" -> {
                        val items = value as? JsonArray ?: error("unreachable: filtered by neverMatches")
                        val hasNull = items.any { it is JsonNull }
                        val compatible = items.filter { it !is JsonNull && isCompatibleValue(fieldType, it) }
                        if (compatible.isEmpty()) {
                            if (hasNull) parts += "\"${clause.field}\" IS NULL"
                        } else {
                            val table = "dbin$index"
                            // RR45-001: an earlier query that threw mid-build could leave this name held;
                            // drop it first so the CREATE cannot fail on a leftover of the same name.
                            dropTempTable(db, table)
                            db.execSQL("CREATE TEMP TABLE $table (v ${sqlType(fieldType)})")
                            tempTables += table
                            var start = 0
                            while (start < compatible.size) {
                                // One chunk of the value list at a time, so the statement never asks for more
                                // bound parameters than SQLite allows.
                                val end = minOf(start + 500, compatible.size)
                                val chunk = compatible.subList(start, end)
                                // RR39-001: a multi-row INSERT needs one parenthesised row per value
                                // (`VALUES (?), (?)`); the bare `VALUES ?, ?` SQLite rejects made every non-empty
                                // `in` query fail with INTERNAL (DbValueVectorsPortInstrumentedTest). Values bind.
                                db.execSQL(
                                    "INSERT INTO $table (v) VALUES " + valuesPlaceholders(chunk.size),
                                    chunk.map { bindForSql(fieldType, it) }.toTypedArray(),
                                )
                                start = end
                            }
                            val inClause = "\"${clause.field}\" IN (SELECT v FROM $table)"
                            parts += if (hasNull) "(\"${clause.field}\" IS NULL OR $inClause)" else inClause
                        }
                    }
                    clause.op == "prefix" -> {
                        val text = (value as? JsonPrimitive)?.takeIf { it.isString }?.content
                            ?: error("unreachable: filtered by neverMatches")
                        parts += "\"${clause.field}\" LIKE ? ESCAPE '\\'"
                        args += if (fieldType == "json") "\"${escapeLike(text)}%" else "${escapeLike(text)}%"
                    }
                    clause.op == "!=" -> {
                        // Preview semantics: a null field differs from any non-null value. An incompatible
                        // value is short-circuited by neverMatches (ADR-0037 rule 2), so it never binds here.
                        parts += "(\"${clause.field}\" IS NULL OR \"${clause.field}\" != ?)"
                        args += bindForQuery(fieldType, value)
                    }
                    else -> {
                        parts += "\"${clause.field}\" ${clause.op} ?"
                        args += bindForQuery(fieldType, value)
                    }
                }
            }
        } catch (failure: Throwable) {
            // RR45-001: a throw from a later clause (a SQLITE_FULL/SQLITE_BUSY on the next
            // `CREATE TEMP TABLE`, or one of the `error("unreachable")` branches) escapes before the caller
            // gets a chance to clean up, so this call drops the temp tables it had already made. Drop errors
            // are swallowed (the connection is already failing) and the original exception is rethrown.
            for (table in tempTables) {
                try {
                    dropTempTable(db, table)
                } catch (_: RuntimeException) {
                    // Best effort: the failure rethrown below decides this query, and the next `buildWhere`
                    // drops the name itself before its own CREATE, so an undropped leftover cannot outlive it.
                }
            }
            throw failure
        }
        return Triple(parts.joinToString(" AND "), args, tempTables)
    }

    /**
     * Drops one of the `in`-materialisation temp tables, naming its schema explicitly: the temp tables
     * live in `temp`, and an unqualified `DROP TABLE` would resolve the name against the connection's
     * current schema first. Every drop site (the pre-`CREATE` drop, the catch path in [buildWhere] and
     * the caller's `finally`) goes through here so the qualification cannot be forgotten.
     */
    private fun dropTempTable(db: SQLiteDatabase, name: String) {
        db.execSQL("DROP TABLE IF EXISTS temp.$name")
    }

    /** `(?)` repeated [count] times, comma-separated: one parenthesised row per value of a chunked INSERT. */
    private fun valuesPlaceholders(count: Int): String = buildString {
        for (row in 0 until count) {
            if (row > 0) append(", ")
            append("(?)")
        }
    }

    /** Typed SQL parameter for `execSQL` (temp-table inserts). */
    private fun bindForSql(fieldType: String, element: JsonElement): Any = when (fieldType) {
        "json" -> canonicalJson(element).toString()
        "boolean" -> if ((element as JsonPrimitive).booleanOrNull == true) 1L else 0L
        "integer" -> DbValues.integerValue(element) ?: (element as JsonPrimitive).content
        "number" -> {
            val primitive = element as JsonPrimitive
            primitive.longOrNull ?: primitive.doubleOrNull ?: primitive.content
        }
        else -> (element as JsonPrimitive).content
    }

    /** String parameter for `SQLiteDatabase.rawQuery` (`Array<String>`). */
    private fun bindForQuery(fieldType: String, element: JsonElement): String = when (fieldType) {
        "json" -> canonicalJson(element).toString()
        "boolean" -> if ((element as JsonPrimitive).booleanOrNull == true) "1" else "0"
        // `3.0` binds as `3`: an integer field stores whole numbers (ADR-0037 rule 2).
        "integer" -> (DbValues.integerValue(element) ?: (element as JsonPrimitive).content).toString()
        "number" -> {
            val primitive = element as JsonPrimitive
            (primitive.longOrNull ?: primitive.doubleOrNull)?.toString() ?: primitive.content
        }
        else -> (element as JsonPrimitive).content
    }

    private fun escapeLike(text: String): String {
        val out = StringBuilder(text.length)
        for (char in text) {
            if (char == '\\' || char == '%' || char == '_') out.append('\\')
            out.append(char)
        }
        return out.toString()
    }

    private fun rowToJson(def: CollectionDef, c: Cursor): JsonObject = buildJsonObject {
        for ((index, entry) in def.columns.entries.withIndex()) {
            if (c.isNull(index)) continue
            val (fieldName, type) = entry
            val element: JsonElement = when (type) {
                "string", "datetime" -> JsonPrimitive(c.getString(index))
                "integer" -> JsonPrimitive(c.getLong(index))
                "number" -> JsonPrimitive(c.getDouble(index))
                "boolean" -> JsonPrimitive(c.getInt(index) != 0)
                "json" -> Json.parseToJsonElement(c.getString(index))
                else -> error("unreachable: field type validated before storage")
            }
            put(fieldName, element)
        }
    }

    // ---- db.insert ----

    override fun insert(collection: String, record: JsonObject): JsonElement =
        synchronized(storage.quotaLock) {
            val db = storage.db
            val def = loadDefinition(db, collection) ?: throw CapabilityException("NOT_FOUND", "collection '$collection' not found")
            val id = inWriteTx(db) { insertInto(db, def, record, storage.storedBytes(db)).first }
            buildJsonObject {
                put("id", id)
                put("created", true)
            }
        }

    /**
     * Validates and writes one record, checking the shared budget against [currentBytes]. Returns
     * the record id and its byte size; CONFLICT on a duplicate primary key, QUOTA on the budget or
     * a full disk, INVALID_ARGUMENT on a wrong field value.
     */
    private fun insertInto(db: SQLiteDatabase, def: CollectionDef, record: JsonObject, currentBytes: Long): Pair<String, Long> {
        for (unknown in record.keys - def.columns.keys) {
            throw CapabilityException("INVALID_ARGUMENT", "unknown field '$unknown' in collection '${def.name}'")
        }
        val values = ArrayList<Any?>(def.columns.size)
        var rowBytes = 0L
        var resolvedId = ""
        for ((fieldName, type) in def.columns) {
            val element = record[fieldName]
            if (fieldName == def.primaryKey) {
                // ADR-0037 rule 5: an absent or `null` key generates a UUID, `""` or a non-string is
                // INVALID_ARGUMENT; the verdict itself is core code (`DbValues.insertPrimaryKey`).
                resolvedId = DbValues.insertPrimaryKey(element, def.primaryKey) ?: UUID.randomUUID().toString()
                values += resolvedId
                rowBytes += utf8Bytes(resolvedId)
            } else if (element == null || element is JsonNull) {
                if (fieldName in def.required) {
                    throw CapabilityException("INVALID_ARGUMENT", "missing required field '$fieldName'")
                }
                values += null
            } else {
                val bound = bindValue(type, element, fieldName)
                values += bound.value
                rowBytes += bound.bytes
            }
        }
        if (currentBytes + rowBytes > AppStorage.QUOTA_BYTES) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        }
        val columns = def.columns.keys.joinToString(", ") { "\"$it\"" }
        val placeholders = def.columns.keys.joinToString(", ") { "?" }
        try {
            db.execSQL("INSERT INTO ${def.table} ($columns) VALUES ($placeholders)", values.toTypedArray())
        } catch (_: SQLiteFullException) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        } catch (_: SQLiteDiskIOException) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        } catch (_: SQLiteConstraintException) {
            throw CapabilityException("CONFLICT", "record already exists in collection '${def.name}'")
        }
        return resolvedId to rowBytes
    }

    /**
     * Turns one accepted record value into a bound SQL parameter (ADR-0037 rule 2). The verdict lives in
     * core (`DbValues.matchesFieldType`), so the datetime grammar of rule 1 and the integral-number rule
     * are the same code the JVM tests and the shared vectors exercise; only the SQL shape is decided here.
     */
    private fun bindValue(type: String, element: JsonElement, fieldName: String): Bound {
        if (!DbValues.matchesFieldType(type, element)) {
            throw CapabilityException("INVALID_ARGUMENT", "field '$fieldName' must be ${expectedForm(type)}")
        }
        return when (type) {
            "string", "datetime" -> {
                val text = (element as JsonPrimitive).content
                Bound(text, utf8Bytes(text))
            }
            "integer" -> {
                val number = DbValues.integerValue(element) ?: error("unreachable: type checked above")
                Bound(number, number.toString().length.toLong())
            }
            "number" -> {
                val number = (element as JsonPrimitive).doubleOrNull ?: error("unreachable: type checked above")
                Bound(number, number.toString().length.toLong())
            }
            "boolean" -> Bound(if ((element as JsonPrimitive).booleanOrNull == true) 1L else 0L, 1L)
            "json" -> {
                val text = canonicalJson(element).toString()
                Bound(text, utf8Bytes(text))
            }
            else -> error("unreachable: field type validated before storage")
        }
    }

    private fun expectedForm(type: String): String = when (type) {
        "string" -> "a string"
        "datetime" -> "an RFC 3339 datetime"
        "integer" -> "an integer"
        "number" -> "a finite number"
        "boolean" -> "a boolean"
        else -> "a json value"
    }

    private fun canonicalJson(element: JsonElement): JsonElement = when (element) {
        is JsonObject -> JsonObject(element.entries.sortedBy { it.key }.associate { (k, v) -> k to canonicalJson(v) })
        is JsonArray -> JsonArray(element.map { canonicalJson(it) })
        else -> element
    }

    // ---- db.update ----

    override fun update(collection: String, id: String, patch: JsonObject): JsonElement =
        synchronized(storage.quotaLock) {
            val db = storage.db
            val def = loadDefinition(db, collection) ?: throw CapabilityException("NOT_FOUND", "collection '$collection' not found")
            inWriteTx(db) { updateIn(db, def, id, patch, storage.storedBytes(db)) }
            buildJsonObject {
                put("id", id)
                put("updated", true)
            }
        }

    /** Applies [patch] to the record [id]; returns its byte delta. NOT_FOUND, CONFLICT, INVALID_ARGUMENT, QUOTA. */
    private fun updateIn(db: SQLiteDatabase, def: CollectionDef, id: String, patch: JsonObject, currentBytes: Long): Long {
        // ADR-0037 rule 5 (rereview-39 RR39-005): the patch verdicts are argument verdicts, so they are
        // answered before the row is looked at, as Apple and both TypeScript hosts already answer them.
        // A missing record must not downgrade CONFLICT or INVALID_ARGUMENT to NOT_FOUND. With a row that
        // does exist the answers are unchanged - `pk-update-other-string-conflict` guards that.
        for (unknown in patch.keys - def.columns.keys) {
            throw CapabilityException("INVALID_ARGUMENT", "unknown field '$unknown' in collection '${def.name}'")
        }
        if (def.primaryKey in patch) {
            // ADR-0037 rule 5: non-string (null included) is INVALID_ARGUMENT, a different string is
            // CONFLICT, the same value is a no-op.
            DbValues.checkPatchPrimaryKey(patch[def.primaryKey], id, def.primaryKey)
        }
        val existing = readRow(db, def, id)
            ?: throw CapabilityException("NOT_FOUND", "record '$id' not found in collection '${def.name}'")
        val assignments = ArrayList<String>(def.columns.size)
        val values = ArrayList<Any?>(def.columns.size + 1)
        var rowBytes = 0L
        for ((fieldName, type) in def.columns) {
            val element = patch[fieldName] ?: existing.record[fieldName]
            assignments += "\"$fieldName\" = ?"
            if (element == null || element is JsonNull) {
                if (fieldName in def.required) {
                    throw CapabilityException("INVALID_ARGUMENT", "missing required field '$fieldName'")
                }
                values += null
            } else {
                val bound = bindValue(type, element, fieldName)
                values += bound.value
                rowBytes += bound.bytes
            }
        }
        val delta = rowBytes - existing.rowBytes
        if (currentBytes + delta > AppStorage.QUOTA_BYTES) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        }
        values += id
        try {
            // Parameterized UPDATE with quoted identifiers handles reserved column names safely and
            // throws SQLiteFullException instead of swallowing errors like insertWithOnConflict.
            db.execSQL(
                "UPDATE ${def.table} SET ${assignments.joinToString(", ")} WHERE \"${def.primaryKey}\" = ?",
                values.toTypedArray(),
            )
        } catch (_: SQLiteFullException) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        } catch (_: SQLiteDiskIOException) {
            throw CapabilityException("QUOTA", "app storage quota exceeded")
        }
        return delta
    }

    private fun readRow(db: SQLiteDatabase, def: CollectionDef, id: String): ReadRow? {
        val columns = def.columns.keys.joinToString(", ") { "\"$it\"" }
        db.rawQuery("SELECT $columns FROM ${def.table} WHERE \"${def.primaryKey}\" = ?", arrayOf(id)).use { c ->
            if (!c.moveToFirst()) return null
            val record = LinkedHashMap<String, JsonElement?>()
            var rowBytes = 0L
            for ((index, entry) in def.columns.entries.withIndex()) {
                val (fieldName, type) = entry
                val element: JsonElement? = if (c.isNull(index)) {
                    null
                } else {
                    when (type) {
                        "string", "datetime" -> JsonPrimitive(c.getString(index))
                        "integer" -> JsonPrimitive(c.getLong(index))
                        "number" -> JsonPrimitive(c.getDouble(index))
                        "boolean" -> JsonPrimitive(c.getInt(index) != 0)
                        "json" -> Json.parseToJsonElement(c.getString(index))
                        else -> error("unreachable: field type validated before storage")
                    }
                }
                record[fieldName] = element
                rowBytes += storedBytesOf(type, element)
            }
            return ReadRow(record, rowBytes)
        }
    }

    /** Byte size of one stored value, the same measure `collectionsBytes` sums in SQL. */
    private fun storedBytesOf(type: String, element: JsonElement?): Long = when {
        element == null || element is JsonNull -> 0L
        type == "string" || type == "datetime" -> utf8Bytes((element as JsonPrimitive).content)
        type == "integer" -> (element as JsonPrimitive).longOrNull?.toString()?.length?.toLong() ?: 0L
        type == "number" -> (element as JsonPrimitive).doubleOrNull?.toString()?.length?.toLong() ?: 0L
        type == "boolean" -> 1L
        else -> utf8Bytes(canonicalJson(element).toString())
    }

    // ---- db.delete ----

    override fun delete(collection: String, id: String): JsonElement = synchronized(storage.quotaLock) {
        val db = storage.db
        val def = loadDefinition(db, collection) ?: throw CapabilityException("NOT_FOUND", "collection '$collection' not found")
        val deleted = db.inTransactionKeepingCause {
            db.delete(def.table, "\"${def.primaryKey}\" = ?", arrayOf(id)) > 0
        }
        buildJsonObject {
            put("id", id)
            put("deleted", deleted)
        }
    }

    /** Deletes record [id] inside an active transaction; returns its byte size (0 when absent). */
    private fun deleteIn(db: SQLiteDatabase, def: CollectionDef, id: String): Long {
        val existing = readRow(db, def, id) ?: return 0L
        db.delete(def.table, "\"${def.primaryKey}\" = ?", arrayOf(id))
        return existing.rowBytes
    }

    // ---- db.transaction ----

    override fun transaction(ops: List<DbTransactionOp>): JsonElement =
        synchronized(storage.quotaLock) {
            val db = storage.db
            val count = inWriteTx(db) {
                var current = storage.storedBytes(db)
                for (op in ops) {
                    val def = loadDefinition(db, op.collection)
                        ?: throw CapabilityException("NOT_FOUND", "collection '${op.collection}' not found")
                    when (op.op) {
                        "insert" -> {
                            val (_, rowBytes) = insertInto(db, def, requireNotNull(op.record), current)
                            current += rowBytes
                        }
                        "update" -> {
                            current += updateIn(db, def, requireNotNull(op.id), requireNotNull(op.patch), current)
                        }
                        "delete" -> {
                            current -= deleteIn(db, def, requireNotNull(op.id))
                        }
                    }
                }
                ops.size
            }
            buildJsonObject {
                put("applied", true)
                put("count", count)
            }
        }

    // ---- host maintenance ----

    /** Removes every collection and its rows; called from [AppStorage.wipe]. */
    fun wipe() = synchronized(storage.quotaLock) {
        val db = storage.db
        db.inTransactionKeepingCause {
            db.rawQuery("SELECT name FROM smush_collections", null).use { c ->
                while (c.moveToNext()) {
                    val name = c.getString(0)
                    if (DbArgs.NAME.matches(name)) db.execSQL("DROP TABLE IF EXISTS c_$name")
                }
            }
            db.delete("smush_collections", null, null)
        }
    }

    private companion object {
        val CURSOR: Regex = Regex("^(?:0|[1-9][0-9]{0,17})$")
    }
}
