package com.smush.core

import java.util.concurrent.CompletableFuture
import java.util.concurrent.ExecutionException
import kotlin.coroutines.Continuation
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine
import kotlinx.serialization.json.*

class CapabilityException(val code: String, message: String = code) : Exception(message)

/** One `storage.transaction` operation (`op` is `set` or `delete`; `value` is canonical JSON text). */
data class StorageOp(val op: String, val key: String, val value: String? = null)

/** One page of `storage.keys` results; `cursor` is only present when more keys remain. */
data class StoragePage(val keys: List<String>, val truncated: Boolean, val cursor: String? = null)

interface KeyValueStorage {
    fun get(key: String): String?
    fun set(key: String, value: String)
    fun delete(key: String)

    /** Keys matching `prefix`, sorted, after `cursor`, at most `limit` (protocol/capabilities/storage.json). */
    fun keys(prefix: String? = null, limit: Int = 1000, cursor: String? = null): StoragePage =
        throw CapabilityException("UNAVAILABLE", "storage.keys is not supported by this storage backend")

    /**
     * Apply `ops` atomically: either every operation is durable or none is. Transaction-capable
     * backends override this; the default replays an undo log, which is atomic against single
     * failures but cannot survive process death.
     */
    fun transaction(ops: List<StorageOp>) = applyStorageTransaction(this, ops)
}

/**
 * Atomicity emulation for key/value backends without a transaction primitive: capture the prior
 * value of every touched key, apply in order, and restore the captured values if any op fails.
 */
fun applyStorageTransaction(storage: KeyValueStorage, ops: List<StorageOp>) {
    val undo = ops.map { it.key to storage.get(it.key) }
    try {
        for (op in ops) applyStorageOp(storage, op)
    } catch (failure: Exception) {
        for ((key, previous) in undo.asReversed()) if (previous == null) storage.delete(key) else storage.set(key, previous)
        throw failure
    }
}

private fun applyStorageOp(storage: KeyValueStorage, op: StorageOp) {
    when (op.op) {
        "set" -> storage.set(op.key, op.value ?: throw CapabilityException("INVALID_ARGUMENT", "storage set requires a value"))
        "delete" -> storage.delete(op.key)
        else -> throw CapabilityException("INVALID_ARGUMENT", "unsupported storage op '${op.op}'")
    }
}

/**
 * Guest capability dispatch for exactly one app install (K-01, K-03). Results follow the canonical
 * contracts in `protocol/capabilities` exactly; methods with no registry record and missing grants
 * fail closed (UNAVAILABLE and DENIED respectively, per AC-27).
 *
 * `config` answers `config.get` from the host's per-install cache (CFG-01); it is read on every call
 * so a sync that lands while the app runs takes effect on the next read, and the default serves the
 * empty result, exactly like an install that never received a config.
 */
class CapabilityBroker(
    private val storage: KeyValueStorage,
    private val grants: Set<String>,
    private val deviceInfo: () -> JsonElement,
    private val haptic: (String) -> Boolean = { false },
    private val log: (String, String, JsonElement?) -> Unit = { _, _, _ -> },
    private val outbox: OutboxBridge? = null,
    private val config: () -> JsonElement = { DeviceConfig.EMPTY_RESULT },
    private val files: AppFileStorage? = null,
    private val collections: AppCollectionStorage? = null,
    private val serverClient: ServerCapabilityClient? = null,
    private val appId: String = "",
    private val appUuid: String? = null,
) {
    @Synchronized
    fun call(method: String, args: JsonObject): JsonElement {
        // AC-27 refusal order: (a) no registry record -> UNAVAILABLE, (b) registered but the grant is
        // not held -> DENIED, (c) registered and permitted but not implemented on this host ->
        // UNAVAILABLE, (d) otherwise dispatch. A missing grant is never reported as UNAVAILABLE.
        if (!CapabilityRegistry.isRegistered(method)) {
            throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available")
        }
        val grant = CapabilityRegistry.grantFor(method)
        if (grant != null && method !in grants && grant !in grants) {
            throw CapabilityException("DENIED", "Capability '$method' requires grant '$grant'")
        }
        if (method !in SUPPORTED) throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available on this host")
        return when {
            method.startsWith("files.") -> (files ?: throw CapabilityException("UNAVAILABLE", "files are unavailable")).call(method, args)
            method.startsWith("outbox.") -> (outbox ?: throw CapabilityException("UNAVAILABLE", "outbox is unavailable")).call(method, args)
            method.startsWith("db.") -> dbResult(method, args)
            method in ServerCapabilityProtocol.METHODS -> serverResult(method, args)
            method == "capabilities.describe" -> capabilitiesDescribeResult(args)
            method == "capabilities.status" -> capabilitiesStatusResult(args)
            method.startsWith("log.") -> logResult(method, args)
            method == "device.info" -> deviceInfoResult()
            method == "device.capabilities" -> deviceCapabilitiesResult()
            method == "config.get" -> configResult(args)
            method == "haptics.play" -> hapticsResult(args)
            method == "storage.keys" -> storageKeysResult(args).toJson()
            method == "storage.transaction" -> storageTransactionResult(args)
            else -> storageResult(method, args)
        }
    }

    // ---- db (K-03) ----

    /**
     * `db.*` dispatch after the grant check: a null port keeps the AC-27 UNAVAILABLE answer for a
     * granted-but-unwired surface, port exceptions keep their registry codes, and every result is
     * validated against the registry output schema before it reaches the guest.
     */
    private fun dbResult(method: String, args: JsonObject): JsonElement {
        val port = collections ?: throw CapabilityException("UNAVAILABLE", "db collections are not available on this host")
        val produced = try {
            when (method) {
                "db.collections" -> {
                    rejectUnexpected(args, emptySet())
                    port.collections()
                }
                "db.createCollection" -> {
                    rejectUnexpected(args, setOf("name", "fields", "primaryKey"))
                    val primaryKey = args["primaryKey"]?.let { element ->
                        DbArgs.name((element as? JsonPrimitive)?.takeIf { it.isString }?.content, "primaryKey")
                    }
                    port.createCollection(DbArgs.name(args.stringValue("name"), "collection name"), DbArgs.fields(args["fields"]), primaryKey)
                }
                "db.query" -> {
                    rejectUnexpected(args, setOf("collection", "where", "orderBy", "limit", "cursor"))
                    port.query(
                        DbArgs.name(args.stringValue("collection"), "collection name"),
                        args["where"]?.let { DbArgs.where(it) } ?: emptyList(),
                        args["orderBy"]?.let { DbArgs.orderBy(it) } ?: emptyList(),
                        DbArgs.limit(args["limit"]),
                        DbArgs.cursor(args["cursor"]),
                    )
                }
                "db.insert" -> {
                    rejectUnexpected(args, setOf("collection", "record"))
                    port.insert(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.record(args["record"], "record"))
                }
                "db.update" -> {
                    rejectUnexpected(args, setOf("collection", "id", "patch"))
                    port.update(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.id(args.stringValue("id")), DbArgs.record(args["patch"], "patch"))
                }
                "db.delete" -> {
                    rejectUnexpected(args, setOf("collection", "id"))
                    port.delete(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.id(args.stringValue("id")))
                }
                "db.transaction" -> {
                    rejectUnexpected(args, setOf("ops"))
                    port.transaction(DbArgs.ops(args["ops"]))
                }
                else -> throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available on this host")
            }
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "db operation failed")
        }
        return when (method) {
            "db.collections" -> DbResults.collections(produced)
            "db.createCollection" -> DbResults.createCollection(produced)
            "db.query" -> DbResults.query(produced)
            "db.insert" -> DbResults.insert(produced)
            "db.update" -> DbResults.update(produced)
            "db.delete" -> DbResults.delete(produced)
            else -> DbResults.transaction(produced)
        }
    }

    // ---- server capabilities ----

    private fun resolveAppUuid(): String? {
        val candidate = if (appUuid != null) appUuid else appId
        return ServerCapabilityProtocol.normalizeUuid(candidate)
    }

    private fun serverResult(method: String, args: JsonObject): JsonElement {
        val client = serverClient
            ?: throw CapabilityException("UNAVAILABLE", "Server capability client is unavailable for $method")
        ServerCapabilityProtocol.validateArgs(method, args)
        val resolvedUuid = resolveAppUuid()
            ?: throw CapabilityException("UNAVAILABLE", "App server UUID is unavailable for $method")
        val idempotencyKey = ServerCapabilityProtocol.resolvedIdempotencyKey(method, args, explicit = null)
        return try {
            runSuspend {
                client.call(method, args, appId, resolvedUuid, idempotencyKey)
            }
        } catch (t: Throwable) {
            throw ServerCapabilityProtocol.mapError(t)
        }
    }

    private fun <T> runSuspend(block: suspend () -> T): T {
        val future = CompletableFuture<T>()
        block.startCoroutine(object : Continuation<T> {
            override val context: CoroutineContext get() = EmptyCoroutineContext
            override fun resumeWith(result: Result<T>) {
                result.fold(
                    onSuccess = { future.complete(it) },
                    onFailure = { future.completeExceptionally(it) },
                )
            }
        })
        return try {
            future.get()
        } catch (e: ExecutionException) {
            throw (e.cause ?: e)
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            throw CapabilityException("CANCELLED", "Request cancelled")
        }
    }

    private fun rejectUnexpected(args: JsonObject, allowed: Set<String>) {
        for (unknown in args.keys - allowed) {
            throw CapabilityException("INVALID_ARGUMENT", "unexpected argument '$unknown'")
        }
    }

    // ---- capabilities (SDK-04: availability is evaluated by the trusted host) ----

    private fun capabilitiesDescribeResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("method"))
        val filter = capabilitiesMethodArg(args, allowNamespace = true)
        val matched = if (CAPABILITY_NAMESPACE.matches(filter)) {
            CAPABILITY_INFO.filter { row -> row["id"]!!.jsonPrimitive.content == filter || row["id"]!!.jsonPrimitive.content.startsWith("$filter.") }
        } else CAPABILITY_INFO.filter { row -> row["id"]!!.jsonPrimitive.content == filter }
        if (matched.isEmpty()) throw CapabilityException("NOT_FOUND", "capability '$filter' is not in the registry")
        return buildJsonObject { put("methods", JsonArray(matched)) }
    }

    private fun capabilitiesStatusResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("method"))
        val method = capabilitiesMethodArg(args, allowNamespace = false)
        val entry = CapabilityRegistry.entryFor(method)
        val supported = entry != null && method in SUPPORTED
        val granted = entry == null || entry.grant == null || entry.grant in grants || method in grants
        val configured = when {
            method.startsWith("db.") -> collections != null
            method.startsWith("files.") -> files != null
            method.startsWith("outbox.") -> outbox != null
            method in ServerCapabilityProtocol.METHODS -> serverClient != null && resolveAppUuid() != null
            else -> true
        }
        // Every method this host implements is device-local and offline: works; server-located
        // methods are not implemented here, so not_supported is their answer instead of a
        // connectivity claim.
        val online = true
        val available = supported && granted && configured && online
        return buildJsonObject {
            put("supported", supported)
            put("configured", configured)
            put("granted", granted)
            put("online", online)
            put("available", available)
            if (!available) {
                val reason = when {
                    !supported -> "not_supported"
                    !granted -> "not_granted"
                    !online -> "offline"
                    else -> "not_configured"
                }
                put("reason", reason)
            }
        }
    }

    private fun capabilitiesMethodArg(args: JsonObject, allowNamespace: Boolean): String {
        val method = (args["method"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?: throw CapabilityException("INVALID_ARGUMENT", "method must be a string")
        val pattern = if (allowNamespace) CAPABILITY_NAMESPACE_OR_METHOD else CAPABILITY_METHOD_ID
        if (!pattern.matches(method) || method.length > 64) {
            throw CapabilityException("INVALID_ARGUMENT", "invalid capability method '$method'")
        }
        return method
    }

    // ---- log ----

    private fun logResult(method: String, args: JsonObject): JsonElement {
        val message = args.stringValue("message") ?: throw CapabilityException("INVALID_ARGUMENT", "log message must be a string")
        if (message.isEmpty() || message.length > MAX_LOG_MESSAGE_CHARS) {
            throw CapabilityException("INVALID_ARGUMENT", "log message must be 1..$MAX_LOG_MESSAGE_CHARS characters")
        }
        log(method.substringAfter("log."), message, args["data"])
        return buildJsonObject { put("accepted", true) }
    }

    // ---- device ----

    private fun deviceInfoResult(): JsonObject {
        val produced = deviceInfo() as? JsonObject ?: throw CapabilityException("INTERNAL", "device.info did not produce an object")
        val info = buildJsonObject {
            for (field in DEVICE_INFO_FIELDS) {
                val value = produced.stringValue(field) ?: throw CapabilityException("INTERNAL", "device.info is missing '$field'")
                if (!value.matchesField(field)) throw CapabilityException("INTERNAL", "device.info field '$field' violates its contract")
                put(field, value)
            }
        }
        return info
    }

    private fun deviceCapabilitiesResult(): JsonObject {
        val info = deviceInfoResult()
        return buildJsonObject {
            put("targets", JsonArray(listOf(JsonPrimitive(info.getValue("platform").jsonPrimitive.content))))
            put("protocolVersion", PROTOCOL_VERSION)
            put("runtimeVersion", info.getValue("runtimeVersion"))
            put("sdkVersion", info.getValue("sdkVersion"))
        }
    }

    // ---- config ----

    /** Cached per-install config for the calling app only (CFG-01); the registry input is empty. */
    private fun configResult(args: JsonObject): JsonObject {
        if (args.isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "config.get takes no arguments, got ${args.keys}")
        }
        val produced = try {
            config()
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "cached configuration is unreadable")
        }
        return DeviceConfig.result(produced)
            ?: throw CapabilityException("INTERNAL", "cached configuration violates its contract")
    }

    // ---- haptics ----

    private fun hapticsResult(args: JsonObject): JsonElement {
        val pattern = args.stringValue("pattern") ?: throw CapabilityException("INVALID_ARGUMENT", "haptics pattern must be a string")
        if (pattern !in HAPTIC_PATTERNS) throw CapabilityException("INVALID_ARGUMENT", "unsupported haptic pattern '$pattern'")
        val played = try {
            haptic(pattern)
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            false
        }
        return buildJsonObject {
            put("played", played)
            if (!played) put("simulated", true)
        }
    }

    // ---- storage ----

    private fun storageResult(method: String, args: JsonObject): JsonElement {
        val key = args.stringValue("key") ?: throw CapabilityException("INVALID_ARGUMENT", "storage key must be a string")
        if (!STORAGE_KEY.matches(key)) throw CapabilityException("INVALID_ARGUMENT", "invalid storage key")
        return when (method) {
            "storage.get" -> storage.get(key)?.let { raw ->
                buildJsonObject {
                    put("found", true)
                    put("value", parseStoredJson(raw))
                }
            } ?: buildJsonObject { put("found", false) }

            "storage.set" -> {
                val value = args["value"] ?: throw CapabilityException("INVALID_ARGUMENT", "storage.set requires a value")
                val text = value.toString()
                if (text.toByteArray(Charsets.UTF_8).size > MAX_STORAGE_VALUE_BYTES) {
                    throw CapabilityException("QUOTA", "storage value exceeds $MAX_STORAGE_VALUE_BYTES bytes")
                }
                storage.set(key, text)
                buildJsonObject { put("applied", true); put("sizeBytes", text.toByteArray(Charsets.UTF_8).size) }
            }

            else -> {
                val deleted = storage.get(key) != null
                storage.delete(key)
                buildJsonObject { put("deleted", deleted) }
            }
        }
    }

    private fun storageKeysResult(args: JsonObject): StoragePage {
        fun invalid(reason: String) = CapabilityException("INVALID_ARGUMENT", reason)
        for (unknown in args.keys - setOf("prefix", "limit", "cursor")) {
            throw CapabilityException("INVALID_ARGUMENT", "unexpected storage.keys argument '$unknown'")
        }
        val prefix = args.stringValue("prefix") ?: ""
        if (prefix.isNotEmpty() && !STORAGE_PREFIX.matches(prefix)) throw invalid("invalid storage key prefix")
        val limit = when (val raw = args["limit"]) {
            null, JsonNull -> 1000
            else -> {
                val number = raw as? JsonPrimitive ?: throw invalid("limit must be an integer")
                if (number.isString) throw invalid("limit must be an integer")
                number.intOrNull ?: throw invalid("limit must be an integer")
            }
        }
        if (limit !in 1..1000) throw invalid("limit must be 1..1000")
        val cursor = args.stringValue("cursor")
        if (cursor != null && cursor.length > 256) throw invalid("cursor exceeds 256 characters")
        val page = storage.keys(prefix.ifEmpty { null }, limit, cursor)
        val keys = page.keys.asSequence().filter { prefix.isEmpty() || it.startsWith(prefix) }.distinct().sorted().take(limit).toList()
        val truncated = page.truncated || page.keys.size > limit
        return StoragePage(keys, truncated, if (truncated) page.cursor ?: keys.lastOrNull() else null)
    }

    private fun StoragePage.toJson(): JsonObject = buildJsonObject {
        put("keys", JsonArray(keys.map { JsonPrimitive(it) }))
        put("truncated", truncated)
        cursor?.let { put("cursor", it) }
    }

    private fun storageTransactionResult(args: JsonObject): JsonElement {
        val rawOps = args["ops"] as? JsonArray ?: throw CapabilityException("INVALID_ARGUMENT", "storage.transaction requires ops")
        if (rawOps.size !in 1..MAX_TRANSACTION_OPS) {
            throw CapabilityException("INVALID_ARGUMENT", "ops must contain 1..$MAX_TRANSACTION_OPS operations")
        }
        val ops = rawOps.map { element ->
            val item = element as? JsonObject ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op must be an object")
            val op = item.stringValue("op") ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op is missing 'op'")
            val key = item.stringValue("key") ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op is missing 'key'")
            if (op !in setOf("set", "delete")) throw CapabilityException("INVALID_ARGUMENT", "unsupported transaction op '$op'")
            if (!STORAGE_KEY.matches(key)) throw CapabilityException("INVALID_ARGUMENT", "invalid storage key")
            if ((item.keys - setOf("op", "key", "value")).isNotEmpty()) {
                throw CapabilityException("INVALID_ARGUMENT", "unexpected transaction op argument")
            }
            val value = item["value"]
            if (op == "set" && value == null) throw CapabilityException("INVALID_ARGUMENT", "set requires a value")
            if (value != null && value.toString().toByteArray(Charsets.UTF_8).size > MAX_STORAGE_VALUE_BYTES) {
                throw CapabilityException("QUOTA", "storage value exceeds $MAX_STORAGE_VALUE_BYTES bytes")
            }
            StorageOp(op, key, value?.toString())
        }
        storage.transaction(ops)
        return buildJsonObject { put("applied", true); put("count", ops.size) }
    }

    companion object {
        /** Wire contract version implemented by this broker. */
        const val PROTOCOL_VERSION = 1
        const val MAX_LOG_MESSAGE_CHARS = 4096
        const val MAX_STORAGE_VALUE_BYTES = 262144
        const val MAX_TRANSACTION_OPS = 100

        val STORAGE_KEY: Regex = Regex("^[A-Za-z0-9_.:-]{1,256}$")
        val STORAGE_PREFIX: Regex = Regex("^[A-Za-z0-9_.:-]{0,256}$")
        val HAPTIC_PATTERNS = setOf("success", "failure", "warning", "click", "start", "stop")
        val DEVICE_INFO_FIELDS = listOf("platform", "screenClass", "runtimeVersion", "sdkVersion", "locale")

        private val SUPPORTED = setOf(
            "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry",
            "log.debug", "log.info", "log.warn", "log.error",
            "device.info", "device.capabilities",
            "config.get",
            "capabilities.describe", "capabilities.status",
            "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction",
            "files.read", "files.write", "files.list", "files.remove",
            "db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction",
            "haptics.play",
            "ai.chat",
            "backend.request",
            "connections.list", "connections.request",
            "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
        )

        /** `capabilities.status` method id (full id) and `capabilities.describe` filter shapes. */
        private val CAPABILITY_METHOD_ID: Regex = Regex("^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$")
        private val CAPABILITY_NAMESPACE: Regex = Regex("^[a-z][a-zA-Z]*$")
        private val CAPABILITY_NAMESPACE_OR_METHOD: Regex = Regex("^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$")

        /**
         * Safe registry rows for `capabilities.describe` (SDK-03): the twelve output fields of
         * `protocol/capabilities/capabilities.json` for every registered method, regenerated from
         * the canonical registry. `CapabilityDescribeParityTest` re-reads the registry and fails
         * on drift, the same way `CapabilityRegistryParityTest` does for the grant table.
         */
        internal val CAPABILITY_INFO: List<JsonObject> by lazy {
            CAPABILITY_INFO_LINES.map { line -> Json.parseToJsonElement(line).jsonObject }
        }

        private val CAPABILITY_INFO_LINES = listOf(
        "{\"id\":\"ai.chat\",\"version\":1,\"grant\":\"ai.chat\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"INCOMPATIBLE\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Send a bounded message list to a configured provider alias and return one assistant reply.\",\"consent\":\"ai-provider\"}",
        "{\"id\":\"ai.models\",\"version\":1,\"grant\":\"ai.chat\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List configured provider aliases with the capability flags this app may rely on.\"}",
        "{\"id\":\"apps.listInstalled\",\"version\":1,\"grant\":\"launcher\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List installed apps with id, display name, active generation and optional icon reference.\"}",
        "{\"id\":\"backend.request\",\"version\":1,\"grant\":\"backend\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Send one request to this app's own backend route, optionally idempotent via a caller key.\"}",
        "{\"id\":\"capabilities.describe\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Return the safe registry subset for one method or one namespace; never leaks other apps' scope.\"}",
        "{\"id\":\"capabilities.status\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report evaluated availability as separate supported/configured/granted/online/available flags.\"}",
        "{\"id\":\"config.get\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read validated nonsecret configuration values for this app install, served from cache offline.\"}",
        "{\"id\":\"connections.list\",\"version\":1,\"grant\":\"connections\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List safe connection aliases, allowed methods and path prefixes granted to this app.\"}",
        "{\"id\":\"connections.request\",\"version\":1,\"grant\":\"connections\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Issue one brokered HTTP request to a granted connection alias; credentials never reach the device.\"}",
        "{\"id\":\"db.collections\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Describe every collection this app declared, with fields, types, indexes and primary key.\"}",
        "{\"id\":\"db.createCollection\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Declare a new versioned collection with typed fields, optional indexes and a primary key.\"}",
        "{\"id\":\"db.delete\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Delete one record by primary key; deleting an absent record succeeds.\"}",
        "{\"id\":\"db.insert\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Insert one validated record into a collection and return its primary key.\"}",
        "{\"id\":\"db.query\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Run a validated, parameterized selection with filters, ordering, limit and cursor pagination.\"}",
        "{\"id\":\"db.transaction\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a batch of insert/update/delete operations atomically in one SQLite transaction.\"}",
        "{\"id\":\"db.update\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a partial patch to one record by primary key.\"}",
        "{\"id\":\"device.capabilities\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List the capability targets and protocol versions this host advertises for the running app.\"}",
        "{\"id\":\"device.info\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report minimal non-identifying platform and device-class information for the active host.\"}",
        "{\"id\":\"files.list\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List entries under one app-relative directory, defaulting to the sandbox root.\"}",
        "{\"id\":\"files.read\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read one app-relative file as UTF-8 text or base64.\"}",
        "{\"id\":\"files.remove\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Delete one app-relative file; removing an absent file succeeds.\"}",
        "{\"id\":\"files.write\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Write or replace one app-relative file atomically from UTF-8 text or base64 data.\"}",
        "{\"id\":\"haptics.play\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Play one bounded haptic pattern; preview hosts return a simulated acknowledgement.\"}",
        "{\"id\":\"jobs.cancel\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Request cancellation of a queued or running job owned by this app.\"}",
        "{\"id\":\"jobs.get\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Fetch one job's state, attempt count and result metadata by id.\"}",
        "{\"id\":\"jobs.list\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List this app's jobs, optionally filtered by state, newest first with a cursor.\"}",
        "{\"id\":\"jobs.submit\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"queued\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Submit a job of a declared type with an idempotency key so retries never duplicate work.\"}",
        "{\"id\":\"log.debug\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append a debug-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.error\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append an error-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.info\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append an info-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.warn\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append a warning-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"navigation.openApp\",\"version\":1,\"grant\":\"launcher\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Hand off to another installed app through the launcher (requires the launcher grant).\"}",
        "{\"id\":\"navigation.pop\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Pop the top screen of this app's navigation stack.\"}",
        "{\"id\":\"navigation.push\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Push one declared screen of this app onto the navigation stack.\"}",
        "{\"id\":\"navigation.replace\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Replace the top screen of this app's navigation stack with another declared screen.\"}",
        "{\"id\":\"notifications.permission\",\"version\":1,\"grant\":\"notifications\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Ask the operating system for notification permission and report the resulting state.\",\"consent\":\"os-notifications\"}",
        "{\"id\":\"notifications.request\",\"version\":1,\"grant\":\"notifications\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Request one local notification now or at a future time after OS permission is granted.\",\"consent\":\"os-notifications\"}",
        "{\"id\":\"outbox.cancel\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Cancel an unsent outbox item; delivered items cannot be recalled.\"}",
        "{\"id\":\"outbox.enqueue\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Persist an operation and payload in the local outbox before returning, replaying it online.\"}",
        "{\"id\":\"outbox.retry\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"OFFLINE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Retry one outbox item now without rewriting its captured payload.\"}",
        "{\"id\":\"outbox.status\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report outbox items, all or one, with attempts and next retry time.\"}",
        "{\"id\":\"permissions.request\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Prompt the user or operating system for one capability; requests for permissions itself are denied.\"}",
        "{\"id\":\"permissions.status\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report the OS/user approval state for one capability without prompting.\"}",
        "{\"id\":\"storage.delete\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Remove one app-scoped key; deleting an absent key succeeds.\"}",
        "{\"id\":\"storage.get\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read one app-scoped value by key, reporting absence rather than erroring.\"}",
        "{\"id\":\"storage.keys\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List app-scoped keys, optionally filtered by prefix, in ascending order with a cursor.\"}",
        "{\"id\":\"storage.set\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Store one JSON value under an app-scoped key, overwriting any previous value.\"}",
        "{\"id\":\"storage.transaction\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a batch of set/delete operations atomically, all committing or none.\"}",
        "{\"id\":\"ui.alert\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Show a short app-local alert with up to three buttons and resolve with the chosen index.\"}",
        "{\"id\":\"ui.toast\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Show a brief non-blocking app-local toast describing an outcome.\"}",
        "{\"id\":\"voice.dictate\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"platform-dependent\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Present the platform dictation UI and return the transcript, typed fallback, or a cancellation.\",\"consent\":\"os-microphone\"}",
        "{\"id\":\"voice.record\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"platform-dependent\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Capture microphone audio to an app-owned opaque handle for later server transcription.\",\"consent\":\"os-microphone\"}",
        "{\"id\":\"voice.transcribe\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"queued\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Transcribe a recorded handle on the server via a configured STT adapter, queueing while offline.\",\"consent\":\"ai-provider\"}",
        )
        /**
         * Methods this Android host implements; everything else in the registry is permitted (when its
         * grant is held) but answered UNAVAILABLE. Grant requirements themselves come from
         * [CapabilityRegistry], the generated mirror of `protocol/capabilities`.
         */
        private fun String.matchesField(field: String): Boolean = when (field) {
            "platform" -> this in setOf("watchos", "ios", "android", "preview")
            "screenClass" -> this in setOf("compact", "regular")
            "runtimeVersion", "sdkVersion" -> length <= 32 && Regex("^\\d+\\.\\d+\\.\\d+\$").matches(this)
            "locale" -> length <= 35 && Regex("^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*\$").matches(this)
            else -> false
        }

        internal fun parseStoredJson(text: String): JsonElement =
            runCatching { Json.parseToJsonElement(text) }.getOrDefault(JsonPrimitive(text))
    }
}

private fun JsonObject.stringValue(key: String): String? =
    (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content

/**
 * The per-install configuration a device caches and serves for one app install (CFG-01, AC-28).
 *
 * On the wire `apps[].config` is `{version, values, aliases}` (`protocol/schemas/device-sync.v1.json`
 * `$defs.AppConfig`) and `config.get` returns `{values, aliases}` (`protocol/capabilities/config.json`
 * output schema). Hosts validate what they receive against these shapes and the registry limits
 * before caching it, keep the previous compatible config when a payload fails, and answer offline.
 */
object DeviceConfig {
    const val MAX_VALUES = 128
    const val MAX_ALIASES = 32
    const val MAX_VALUE_BYTES = 262144
    const val MAX_ALIAS_CHARS = 256
    const val MAX_ARRAY_ITEMS = 1024
    const val MAX_OBJECT_PROPERTIES = 1024
    const val MAX_KEY_CHARS = 256
    const val MAX_DEPTH = 32
    const val MAX_TOTAL_BYTES = 4 * 1024 * 1024

    val VALUE_KEY: Regex = Regex("^[a-z][a-zA-Z0-9_]{0,63}$")
    val ALIAS_KEY: Regex = Regex("^[a-z][a-zA-Z0-9_-]{0,63}$")

    /** `config.get` result for an install that has no cached configuration. */
    val EMPTY_RESULT: JsonObject = buildJsonObject {
        put("values", JsonObject(emptyMap()))
        put("aliases", JsonObject(emptyMap()))
    }

    /**
     * Validate a sync `apps[].config` member: `{version, values, aliases}` with no extra fields.
     * Returns the payload unchanged, or null when it violates the contract or the registry limits.
     */
    fun validate(element: JsonElement?): JsonObject? {
        val payload = element as? JsonObject ?: return null
        if (payload.keys.any { it !in FIELDS }) return null
        if (!isVersion(payload["version"] ?: return null)) return null
        return result(payload)?.let { payload }
    }

    /**
     * Normalize a cached config into the `config.get` result `{values, aliases}`. Accepts both the
     * stored `{version, values, aliases}` form and the bare result form; null when either fails
     * validation, so callers keep the previous compatible config instead of serving a bad one.
     */
    fun result(element: JsonElement?): JsonObject? {
        val payload = element as? JsonObject ?: return null
        if (payload.keys.any { it !in FIELDS }) return null
        val version = payload["version"]
        if (version != null && !isVersion(version)) return null
        val values = payload["values"] as? JsonObject ?: return null
        val aliases = payload["aliases"] as? JsonObject ?: return null
        if (values.size > MAX_VALUES || aliases.size > MAX_ALIASES) return null
        if (payload.toString().toByteArray(Charsets.UTF_8).size > MAX_TOTAL_BYTES) return null
        for ((key, value) in values) {
            if (!VALUE_KEY.matches(key)) return null
            if (!validValue(value, 1)) return null
            if (value.toString().toByteArray(Charsets.UTF_8).size > MAX_VALUE_BYTES) return null
        }
        for ((key, value) in aliases) {
            if (!ALIAS_KEY.matches(key)) return null
            if (value !is JsonPrimitive || !value.isString || value.content.length > MAX_ALIAS_CHARS) return null
        }
        return buildJsonObject {
            put("values", values)
            put("aliases", aliases)
        }
    }

    /** Only these members may appear, in either the stored or the wire form. */
    private val FIELDS = setOf("version", "values", "aliases")

    private fun isVersion(element: JsonElement): Boolean =
        element is JsonPrimitive && !element.isString && element.longOrNull != null && element.long >= 0

    /** `jsonValue` from the `config.get` output schema, bounded by depth to keep validation cheap. */
    private fun validValue(element: JsonElement, depth: Int): Boolean = when {
        element is JsonNull -> true
        element is JsonPrimitive -> element.isString ||
            (element.booleanOrNull != null) ||
            (element.doubleOrNull?.isFinite() == true) ||
            (element.longOrNull != null)
        depth >= MAX_DEPTH -> false
        element is JsonArray -> element.size <= MAX_ARRAY_ITEMS &&
            element.all { validValue(it, depth + 1) && it.toString().toByteArray(Charsets.UTF_8).size <= MAX_VALUE_BYTES }
        element is JsonObject -> element.size <= MAX_OBJECT_PROPERTIES &&
            element.keys.all { it.isNotEmpty() && it.length <= MAX_KEY_CHARS } &&
            element.values.all { validValue(it, depth + 1) && it.toString().toByteArray(Charsets.UTF_8).size <= MAX_VALUE_BYTES }
        else -> false
    }
}
