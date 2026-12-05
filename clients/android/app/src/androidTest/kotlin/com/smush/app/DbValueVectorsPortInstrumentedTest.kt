package com.smush.app

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.AppCollectionStorage
import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.KeyValueStorage
import java.security.MessageDigest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith

/** One broker call: `db.<method>` with already-expanded arguments. */
private typealias Call = (String, JsonObject) -> JsonElement

/**
 * ADR-0037 on the shipping SQLite port: the shared `db-value-vectors.json` run through
 * [AppCollectionsSqlite] on a device, once per vector, each against its own fresh install database
 * (rereview-39 RR39-001).
 *
 * `core/src/test/kotlin/com/smush/core/DbValueVectorsTest.kt` — the fast JVM layer over the same file —
 * answers the vectors from a hand-written mirror (`VectorCollections`) that matches rows in memory, so
 * its green says nothing about the SQL the host really emits: the rule-2 `where` fragments, the
 * `IS NULL OR col != ?` fragments, the `LIKE` patterns and the canonical-JSON compare all live only in
 * [AppCollectionsSqlite]. This class is the device leg of that claim. The model stays: it runs on every
 * `:core:test` where an emulator cannot, and it is where a divergence found here is reproduced first.
 *
 * The bytes come from the androidTest asset copy `src/androidTest/assets/db-value-vectors.json`, which
 * `TestSharedDbValueVectorsCopiesAreIdentical` (`internal/appconfig/db_value_vectors_test.go`) keeps
 * byte-identical to `protocol/fixtures/db-value-vectors.json`, so this runner cannot quietly read a
 * different contract than the preview fake, the `@smush/testing` fakes and the Apple store read.
 *
 * Shape of a run, per vector, mirroring the file's own `note` and the JVM model's `run`:
 *  1. a synthetic install id per vector slot, its database file and its app directory deleted before
 *     and after, so every vector starts from an empty store as the contract requires;
 *  2. the vector's `collection` declared with an ordinary `db.createCollection` (skipped when the call
 *     under test *is* that declaration), then every `setup` step applied in order — a step that does not
 *     succeed is a failure of this runner, never an expected outcome;
 *  3. `db.<op>` with the expanded `args`, compared to `expect`: `{"code":…}` against the registry error
 *     code, otherwise success plus every key `expect.result` names, with `{"$match":…}` as "any string
 *     matching this pattern" and `records` compared element-wise and in full;
 *  4. every entry of the optional `after` list, in order, as an ordinary follow-up call on the same fresh
 *     install, judged by its own `expect` exactly as the call under test is. `after` is what pins what a
 *     call left behind — e.g. that a refused `db.transaction` applied none of its ops — so a leg that
 *     skips it pins less, and this leg, the leg that runs the real SQL, is the one place its rollback
 *     claim is worth anything (`RR39-006` added the shape; the JVM model reads it in `DbValueVectorsTest`).
 *
 * The call goes through [CapabilityBroker], the shipping dispatch: the grant check, the `DbArgs` bound
 * layer of rule 3 and the registry output-schema validation are the same code a guest reaches, and below
 * them sits the port over a real `SQLiteDatabase`, which is the part under test. The `$repeat` /
 * `$props` / `$depth` expansion and the `$match` matcher are ported from `DbValueVectorsTest`, not
 * re-invented here — including its rule that a marker's container kind comes from the destination
 * (`in` values and `json` fields hold an array, every other field a string).
 *
 * Every vector is run even after one diverges and all divergences are reported together, so one CI leg
 * names every port gap instead of only the first. Every failure message carries the vector id, its rule,
 * the op, the arguments, and the expected and actual verdicts.
 *
 * Device result: CI only. No emulator exists in this tree — the Android `emulator` lane
 * (`clients/android/scripts/ci-emulator-test.sh` → `connectedDebugAndroidTest`) is the only executor.
 */
@RunWith(AndroidJUnit4::class)
class DbValueVectorsPortInstrumentedTest {

    private val context: Context get() = InstrumentationRegistry.getInstrumentation().targetContext

    /** A storage that holds nothing: every byte under test has to live in the port's own database. */
    private class NullStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) {}
        override fun delete(key: String) {}
    }

    @Test fun everySharedVectorAnswersAsPinnedThroughTheSqlitePort() {
        val vectors = readAssetVectors()
        val ids = HashSet<String>(vectors.size)
        val failures = ArrayList<String>()
        for ((index, element) in vectors.withIndex()) {
            val vector = element.jsonObject
            val id = vector.getValue("id").jsonPrimitive.content
            assertTrue("$ASSET: vector id '$id' appears twice", ids.add(id))
            run(vector, index)?.let { failures += it }
        }
        if (failures.isEmpty()) return
        val listed = failures.take(MAX_REPORTED).joinToString("\n\n")
        val rest = if (failures.size > MAX_REPORTED) {
            "\n\n… and ${failures.size - MAX_REPORTED} more vector(s) diverged"
        } else {
            ""
        }
        fail(
            "${failures.size} of ${vectors.size} vectors of $ASSET did not answer as ADR-0037 pins them " +
                "through AppCollectionsSqlite:\n\n$listed$rest",
        )
    }

    // ---- RR45-001 / RR45-002: the `in` chunk split and the temp-table name it owns ----

    /**
     * RR45-002: the shared table's largest `in` list is 2 items and 1025 is refused at the bound, so the
     * 500-item chunk split in [AppCollectionsSqlite]'s `buildWhere` — the line the production `VALUES ?, ?`
     * bug lived on (RR39-001) and the part no JVM model executes — was exercised by nothing on any leg. 501
     * values split 500 + 1 and the only matching value sits in the second chunk, so this answers correctly
     * only when the second `INSERT` lands too.
     */
    @Test fun inListOverTheChunkBoundaryMatchesRowsFromEveryChunk() {
        val hit = 4242
        val values = JsonArray((1..500).map { JsonPrimitive(hit + it) } + JsonPrimitive(hit))
        withFreshInstall(CHUNK_SLOT) { call ->
            declareAndSeed(call) { id -> if (id == "a") hit else hit - 1 }
            val page = call("db.query", queryArgs(inClause("score", values))).jsonObject
            assertEquals(listOf("a"), recordIds(page))
            assertEquals(JsonPrimitive(false), page.getValue("truncated"))
        }
    }

    /**
     * RR45-001: a `buildWhere` that throws after its first `CREATE TEMP TABLE` escapes before the caller's
     * cleanup, and `wipe()` drops only `c_*` tables, so `dbinN` stays held on the pooled connection and every
     * later query with an `in` at that clause index fails on `CREATE TEMP TABLE dbinN` for the life of the
     * connection. No device-reachable failure injects a SQLITE_FULL mid-build, so the leftover is created
     * directly here: `buildWhere` now drops the name before its own `CREATE`, and the query that follows the
     * fixed one still answers, which is what its own cleanup on the throw path is for.
     */
    @Test fun aTempTableNameLeftHeldByAnInterruptedBuildDoesNotBreakTheNextInQuery() {
        withFreshInstallAndDatabase(LEFTOVER_SLOT) { call, db ->
            declareAndSeed(call) { id -> if (id == "a") 7 else 8 }
            // The leftovers an interrupted build would have left behind, at both clause indexes the query
            // below uses and with a column type its own CREATE would never have chosen.
            db.execSQL("CREATE TEMP TABLE dbin0 (v TEXT)")
            db.execSQL("CREATE TEMP TABLE dbin1 (v TEXT)")
            val args = queryArgs(
                inClause("score", JsonArray(listOf(JsonPrimitive(7)))),
                inClause("title", JsonArray(listOf(JsonPrimitive("row-a")))),
            )
            // Before the fix this threw SQLiteException("table dbin0 already exists"); the run has to answer.
            assertEquals(listOf("a"), recordIds(call("db.query", args).jsonObject))
            // And the fixed run cleaned up after itself: the same query answers a second time, so the name
            // it owns is free again rather than held by the query that just ran.
            assertEquals(listOf("a"), recordIds(call("db.query", args).jsonObject))
        }
    }

    /** The two hand-written tests' collection: a required id and title plus an optional indexed-free score. */
    private fun declareAndSeed(call: Call, scoreOf: (String) -> Int) {
        requireSuccess(call, "db.createCollection", "$EXTRA_COLLECTION declaration", buildJsonObject {
            put("name", EXTRA_COLLECTION)
            put("primaryKey", "id")
            put("fields", buildJsonObject {
                put("id", buildJsonObject { put("type", "string"); put("required", true) })
                put("title", buildJsonObject { put("type", "string"); put("required", true) })
                put("score", buildJsonObject { put("type", "integer") })
            })
        })
        for (id in listOf("a", "b")) {
            requireSuccess(
                call, "db.insert", "$EXTRA_COLLECTION record $id", buildJsonObject {
                    put("collection", EXTRA_COLLECTION)
                    put("record", buildJsonObject {
                        put("id", id)
                        put("title", "row-$id")
                        put("score", scoreOf(id))
                    })
                },
            )
        }
    }

    private fun inClause(field: String, values: JsonElement): JsonObject =
        JsonObject(mapOf("field" to JsonPrimitive(field), "op" to JsonPrimitive("in"), "value" to values))

    /** A `db.query` argument object over [clauses], ordered by the primary key so the id list is stable. */
    private fun queryArgs(vararg clauses: JsonObject): JsonObject = buildJsonObject {
        put("collection", EXTRA_COLLECTION)
        put("where", JsonArray(clauses.toList()))
        put("orderBy", buildJsonArray { add(buildJsonObject { put("field", "id") }) })
        put("limit", 10)
    }

    private fun recordIds(page: JsonElement): List<String> =
        page.jsonObject.getValue("records").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content }

    // ---- one vector, one install ----

    /**
     * Runs [vector] against a fresh install of this host and returns null when the port answered exactly
     * as the vector pins, or the one-line divergence message when it did not. A throw from the harness
     * itself (a database that would not open) is reported as that vector's failure too.
     */
    private fun run(vector: JsonObject, index: Int): String? {
        val id = vector.getValue("id").jsonPrimitive.content
        val op = vector.getValue("op").jsonPrimitive.content
        val rule = vector.getValue("rule").jsonPrimitive.int
        val definition = vector.getValue("collection").jsonObject
        val expected = vector.getValue("expect").jsonObject
        val rawArgs = vector.getValue("args").jsonObject
        val args = expandArgs(rawArgs, definition)
        val label = "vector '$id' (rule $rule, db.$op)"
        // Both spellings of the arguments: the file's shorthand and what the port actually received.
        val trace = "$label args=${brief(rawArgs.toString())} expandedArgs=${brief(args.toString())}"
        return try {
            withFreshInstall(index) { call ->
                if (op != "createCollection") {
                    // The declaration the contract requires before anything else, through the real path.
                    requireSuccess(
                        call, "db.createCollection",
                        "$trace step=db.createCollection(the vector's collection)", definition,
                    )
                }
                for (step in (vector["setup"] as? JsonArray).orEmpty()) {
                    val item = step.jsonObject
                    val stepOp = item.getValue("op").jsonPrimitive.content
                    val stepArgs = item.getValue("args").jsonObject
                    requireSuccess(
                        call, "db.$stepOp",
                        "$trace step=db.$stepOp(setup) args=${brief(stepArgs.toString())}",
                        expandArgs(stepArgs, definition),
                    )
                }
                compare(trace, expected, runCatching { call("db.$op", args) })
                // An `after` entry is an ordinary follow-up call on the same store, judged by its own
                // `expect`: the shape the file uses to pin state the call under test left behind. The
                // message keeps the vector's label and adds the step, so one line names both.
                for ((position, element) in (vector["after"] as? JsonArray).orEmpty().withIndex()) {
                    val step = element.jsonObject
                    val stepOp = step.getValue("op").jsonPrimitive.content
                    val stepArgs = step.getValue("args").jsonObject
                    compare(
                        "$trace step=after[$position] db.$stepOp args=${brief(stepArgs.toString())}",
                        step.getValue("expect").jsonObject,
                        runCatching { call("db.$stepOp", expandArgs(stepArgs, definition)) },
                    )
                }
            }
            null
        } catch (diverged: AssertionError) {
            diverged.message ?: "$label: an assertion failed without a message"
        } catch (broke: Throwable) {
            "$label: the run itself broke with ${broke.javaClass.name}: ${broke.message}"
        }
    }

    /**
     * One broker call whose outcome has to be compared to `expect`. Returns nothing when the port
     * answered exactly as pinned; throws [AssertionError] carrying the vector, the op, its arguments and
     * both sides of the verdict when it did not.
     */
    private fun compare(context: String, expected: JsonObject, produced: Result<JsonElement>) {
        val failure = produced.exceptionOrNull()
        val wantCode = (expected["code"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        if (wantCode != null) {
            val actual = failure?.let { describeFailure(it) } ?: "OK result=${brief(produced.getOrThrow().toString())}"
            if (actual != wantCode) failWith("$context expected=code $wantCode actual=${brief(actual)}")
            return
        }
        if (failure != null) failWith("$context expected=ok actual=${brief(describeFailure(failure))}")
        val result = produced.getOrThrow().jsonObject
        for ((key, want) in (expected["result"] as? JsonObject ?: JsonObject(emptyMap()))) {
            val actual = result[key]
            val pattern = (want as? JsonObject)?.takeIf { it.size == 1 }
                ?.let { (it["\$match"] as? JsonPrimitive)?.takeIf { part -> part.isString }?.content }
            if (pattern != null) {
                val text = (actual as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (text == null || !Regex(pattern).matches(text)) {
                    failWith("$context result.$key expected=a string matching /$pattern/ actual=${brief(actual.toString())}")
                }
            } else if (want != actual) {
                failWith("$context result.$key expected=${brief(want.toString())} actual=${brief(actual.toString())}")
            }
        }
    }

    /** One divergence, in the shape every failure message of this class uses. */
    private fun failWith(message: String): Nothing = throw AssertionError(message)

    /** The registry code of [failure], or the exception's own name when it never reached a code. */
    private fun describeFailure(failure: Throwable): String = when (failure) {
        is CapabilityException -> failure.code
        else -> "${failure.javaClass.name}: ${failure.message}"
    }

    /** Makes one mandatory call (`db.<method>` with [args]); a setup step that throws fails this vector. */
    private fun requireSuccess(call: Call, method: String, context: String, args: JsonObject) {
        val failure = runCatching { call(method, args) }.exceptionOrNull() ?: return
        failWith("$context expected=success actual=${brief(describeFailure(failure))}")
    }

    /**
     * One install per vector slot: [appIdFor] keeps the ids apart and [purge] guarantees the store starts
     * empty and leaves nothing behind. The broker is the shipping dispatch; the port below it is
     * [AppStorage.collections], the one every guest `db.*` call reaches.
     */
    private fun withFreshInstall(index: Int, block: (Call) -> Unit) =
        withFreshInstallAndDatabase(index) { call, _ -> block(call) }

    /**
     * [withFreshInstall] plus the install's own [SQLiteDatabase], for a test that has to touch the
     * connection itself (a temp-table leftover lives on the connection, not in any collection table).
     */
    private fun withFreshInstallAndDatabase(index: Int, block: (Call, SQLiteDatabase) -> Unit) {
        val appId = appIdFor(index)
        purge(appId)
        val storage = AppStorage(context, appId)
        try {
            val broker = broker(storage.collections)
            block({ method, args -> broker.call(method, args) }, storage.db)
        } finally {
            discard { storage.close() }
            purge(appId)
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

    /** Deletes one install's database and per-install directory, whatever state a vector left them in. */
    private fun purge(appId: String) {
        discard { context.deleteDatabase(storeName(appId)) }
        discard {
            context.noBackupFilesDir.toPath().resolve("apps").resolve(sha256Hex(appId)).toFile().deleteRecursively()
        }
    }

    /** Best-effort cleanup only: a store that will not close or a file that will not go cannot decide a verdict. */
    private fun discard(block: () -> Unit) {
        try {
            block()
        } catch (_: RuntimeException) {
            // A vanished file or a refused close is a purge that has effectively happened; the runtime
            // exceptions are all this cleanup can produce, and none of them may decide a vector's verdict.
        }
    }

    // ---- the vector file ----

    private fun readAssetVectors(): JsonArray {
        val bytes = InstrumentationRegistry.getInstrumentation().context.assets.open(ASSET).use { it.readBytes() }
        val document = Json.parseToJsonElement(String(bytes, Charsets.UTF_8)).jsonObject
        val note = (document["note"] as? JsonPrimitive)?.content.orEmpty()
        assertTrue("$ASSET lost the note that documents the expansion convention", note.isNotBlank())
        val vectors = document.getValue("vectors").jsonArray
        // The same anti-vacuity floor the TypeScript legs of this file assert: a truncated copy must not
        // be able to pass by simply carrying no vectors.
        assertTrue("$ASSET carries only ${vectors.size} vectors; the shared file has more", vectors.size > 40)
        return vectors
    }

    /** A synthetic install id for one vector slot; no vector shares a store with another. */
    private fun appIdFor(index: Int): String = "00000000-0000-4000-8000-%012d".format(index)

    /** The database name [AppStorage] derives from an install id (the AC-09 layout). */
    private fun storeName(appId: String): String = "smush-${sha256Hex(appId)}.db"

    private fun sha256Hex(value: String): String = MessageDigest
        .getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
        .joinToString("") { "%02x".format(it) }

    /** Keeps one message readable: a `$repeat`-expanded argument is 262 144 characters long. */
    private fun brief(value: String): String =
        if (value.length <= MAX_MESSAGE_CHARS) value
        else value.take(MAX_MESSAGE_CHARS) + "… (+${value.length - MAX_MESSAGE_CHARS} chars)"

    // ---- the vector file's expansion shorthand, as DbValueVectorsTest expands it ----

    /** A shorthand marker and the container kind its destination expects. */
    private enum class Marker { ARRAY, TEXT }

    /**
     * Expands the three size shorthands inside the arguments of one call. `record`/`patch` entries and
     * `where` clause values are typed by the vector's own collection declaration, and the kind decides
     * whether `{"$repeat":[x,n]}` becomes text or an array. `db.transaction` carries nested
     * `record`/`patch` bodies, so its `ops` entries are expanded by the same rule against the same
     * declaration.
     */
    private fun expandArgs(args: JsonObject, definition: JsonObject): JsonObject {
        val expanded = LinkedHashMap<String, JsonElement>(args)
        for (key in listOf("record", "patch")) {
            val body = args[key] as? JsonObject ?: continue
            expanded[key] = JsonObject(
                body.mapValues { (field, value) -> expand(value, kindOf(declaredType(definition, field))) },
            )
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

    private companion object {
        /** The androidTest copy of `protocol/fixtures/db-value-vectors.json`; the Go gate pins identity. */
        const val ASSET = "db-value-vectors.json"
        const val MAX_MESSAGE_CHARS = 400
        const val MAX_REPORTED = 12

        /** The collection the two hand-written tests above declare; names are per install, so slots may share it. */
        const val EXTRA_COLLECTION = "t"

        /** Install slots for those tests: vector slots are 0 until the vector count, which is far below this. */
        const val CHUNK_SLOT = 900_001
        const val LEFTOVER_SLOT = 900_002
    }
}
