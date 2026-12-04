package com.smush.core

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
            "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction",
            "files.read", "files.write", "files.list", "files.remove",
            "haptics.play",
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
