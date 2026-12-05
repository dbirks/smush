package com.smush.core

import kotlinx.serialization.json.*
import kotlin.math.floor

/**
 * CFG-01 / AC-28 (`docs/ARCHITECTURE.md` §11): validate a cached per-install `config.values` object
 * against the `configSchema` of the release that is active for that install.
 *
 * This is a port of the server-side subset in `internal/appconfig/schema.go` (`parse`, `check`,
 * `validate`), so a host and the control plane agree on one install's configuration:
 *  - types `object`, `string`, `number`, `integer`, `boolean`;
 *  - object `properties` and `required`; undeclared value keys are rejected (the server hard-codes
 *    `additionalProperties: false` and does not accept the keyword itself);
 *  - `enum` (any type, compared like decoded JSON), `minLength`/`maxLength` (code points),
 *    `minimum`/`maximum` (inclusive), `default` (must itself validate), and `x-smush-secret`
 *    (string only, value must be an opaque alias matching the server's `aliasRE`);
 *  - `propertyNames` (every key of an object instance is validated as a string against the
 *    subschema) and `not` (a value that validates cleanly against the subschema is refused), each
 *    with the semantics of `packages/protocol/src/schema.ts`. Both subschemas must themselves be
 *    inside this subset, so a registry-shaped `not: {pattern: "\\.\\."}` still fails closed.
 *
 * No other JSON Schema keyword is supported — not `array`, not `items`, not `additionalProperties`,
 * not `$ref`/`$defs`. A schema that uses one is rejected by the server, so `matches` returns false
 * for it too (fail closed) rather than validating a weaker shape than the server will accept.
 *
 * Apple's counterpart is `ReleaseCache.configValue(_:matches:)`; the shape/size limits that wrap
 * this check live in [DeviceConfig].
 *
 * Callers must only call [matches] when the active manifest really declares a schema: an absent
 * `configSchema` or an explicit `"configSchema": null` means "this app has no per-install config"
 * (`hasConfigSchema` in `internal/releases/sync.go`), which is not a failed validation.
 *
 * Caveat shared with Apple: device sync separates `x-smush-secret` members out of `values` into
 * `aliases` (`separate` in `internal/appconfig/service.go`) after validating, and [matches] only
 * receives `values`. A manifest that puts a secret property in `required` therefore never validates
 * on the host, so its config cache stays at the last compatible revision. Manifest authors should
 * keep secret properties optional; a follow-up may teach both hosts to treat a required secret as
 * satisfied by its `aliases` entry.
 */
object ConfigSchema {

    /**
     * `maxNesting` bounds recursion; the server refuses at the same bound
     * (`maxSchemaDepth` in `internal/appconfig/schema.go`), so a schema this constant rejects can
     * never be stored and synced to a host, and one the server accepts is deep enough to check.
     */
    private const val MAX_NESTING = 64

    private val TYPES = setOf("object", "string", "number", "integer", "boolean")

    /** The `allowed` set in `check`: anything else makes the whole schema unsupported. */
    private val KEYWORDS = setOf(
        "type", "properties", "required", "default", "enum",
        "minLength", "maxLength", "minimum", "maximum", "x-smush-secret",
        "propertyNames", "not",
    )

    /** `aliasRE` in `internal/appconfig/schema.go`: the opaque form of a secret binding. */
    private val ALIAS = Regex("^[a-z0-9][a-z0-9_.-]{0,63}$")

    private val BOUND_KEYWORDS = listOf("minimum", "maximum", "minLength", "maxLength")

    /** Keywords whose value is one subschema rather than a scalar (mirrors `check` in the server). */
    private val SUBSCHEMA_KEYWORDS = listOf("propertyNames", "not")

    private val NO_PROPERTIES = JsonObject(emptyMap())

    /**
     * True when `values` satisfies `schema`. False when the values do not match, when the schema is
     * not the supported subset, or when either side is malformed — every failure drops the cached
     * config and keeps the previous compatible one.
     */
    fun matches(values: JsonObject, schema: JsonElement): Boolean {
        val root = schema as? JsonObject ?: return false
        if (!checkSchema(root, 1)) return false
        // `parse` rejects a root schema whose type is not exactly the string "object".
        if ((root["type"] as? JsonPrimitive)?.contentOrNull != "object") return false
        return valid(root, values, 1)
    }

    /** Schema validity (`check` in the server): false means the schema itself is unusable. */
    private fun checkSchema(m: JsonObject, depth: Int): Boolean {
        if (depth > MAX_NESTING) return false
        for (keyword in m.keys) if (keyword !in KEYWORDS) return false

        val type = (m["type"] as? JsonPrimitive)?.contentOrNull ?: return false
        if (type !in TYPES) return false

        val secret = m["x-smush-secret"]
        if (secret != null) {
            if (type != "string") return false
            if (secret !is JsonPrimitive || !secret.isString) return false
            if (!ALIAS.matches(secret.content)) return false
        }

        for (keyword in BOUND_KEYWORDS) {
            val value = m[keyword] ?: continue
            if (value !is JsonPrimitive || value.isString) return false
            val n = value.doubleOrNull ?: return false
            if (!n.isFinite()) return false
            if (keyword == "minLength" || keyword == "maxLength") {
                if (type != "string" || n < 0.0 || n != floor(n)) return false
            } else if (type != "number" && type != "integer") {
                return false
            }
        }

        val declared = m["enum"]
        if (declared != null) {
            val choices = declared as? JsonArray ?: return false
            if (choices.isEmpty()) return false
        }

        // `propertyNames` and `not` each carry one subschema, which must itself be inside the
        // subset; anything else (including an explicit null) rejects the whole schema.
        for (keyword in SUBSCHEMA_KEYWORDS) {
            if (!m.containsKey(keyword)) continue
            val subschema = m[keyword] as? JsonObject ?: return false
            if (!checkSchema(subschema, depth + 1)) return false
        }

        var properties = NO_PROPERTIES
        if (type == "object") {
            if (m.containsKey("properties")) {
                properties = m["properties"] as? JsonObject ?: return false
                for (child in properties.values) {
                    val childSchema = child as? JsonObject ?: return false
                    if (!checkSchema(childSchema, depth + 1)) return false
                }
            }
            if (m.containsKey("required")) {
                val required = m["required"] as? JsonArray ?: return false
                for (item in required) {
                    if (item !is JsonPrimitive || !item.isString) return false
                    if (!properties.containsKey(item.content)) return false
                }
            }
        } else if (presentNotNull(m["properties"]) || presentNotNull(m["required"])) {
            return false
        }

        if (m.containsKey("default") && !valid(m, m.getValue("default"), depth + 1)) return false
        return true
    }

    /** Instance validation (`validate` in the server): true when `v` satisfies schema `m`. */
    private fun valid(m: JsonObject, v: JsonElement, depth: Int): Boolean {
        if (depth > MAX_NESTING) return false
        val type = (m["type"] as? JsonPrimitive)?.contentOrNull
        when {
            type == "object" -> {
                val o = v as? JsonObject ?: return false
                val properties = m["properties"] as? JsonObject ?: NO_PROPERTIES
                for (key in o.keys) if (!properties.containsKey(key)) return false
                val required = m["required"]
                if (required is JsonArray) {
                    for (item in required) {
                        if (item is JsonPrimitive && item.isString && !o.containsKey(item.content)) return false
                    }
                }
                for ((key, child) in o) {
                    val childSchema = properties[key] as? JsonObject ?: return false
                    if (!valid(childSchema, child, depth + 1)) return false
                }
                // `propertyNames` in `packages/protocol/src/schema.ts`: each key is validated as a
                // string against the subschema, so the check never depends on map iteration order.
                val nameRules = m["propertyNames"] as? JsonObject
                if (nameRules != null) {
                    for (key in o.keys.sorted()) {
                        if (!valid(nameRules, JsonPrimitive(key), depth + 1)) return false
                    }
                }
            }
            type == "string" -> {
                val text = v as? JsonPrimitive ?: return false
                if (!text.isString) return false
                if (m.containsKey("x-smush-secret") && !ALIAS.matches(text.content)) return false
                val length = text.content.codePointCount(0, text.content.length).toDouble()
                bound(m, "minLength")?.let { if (length < it) return false }
                bound(m, "maxLength")?.let { if (length > it) return false }
            }
            type == "number" || type == "integer" -> {
                val number = v as? JsonPrimitive ?: return false
                if (number.isString) return false
                val n = number.doubleOrNull ?: return false
                if (!n.isFinite()) return false
                if (type == "integer" && n != floor(n)) return false
                bound(m, "minimum")?.let { if (n < it) return false }
                bound(m, "maximum")?.let { if (n > it) return false }
            }
            type == "boolean" -> {
                val flag = v as? JsonPrimitive ?: return false
                if (flag.isString || flag.booleanOrNull == null) return false
            }
        }

        // `not` in `packages/protocol/src/schema.ts`: the value must fail the subschema.
        (m["not"] as? JsonObject)?.let { negated ->
            if (valid(negated, v, depth + 1)) return false
        }

        val choices = m["enum"] as? JsonArray ?: return true
        return choices.any { deepEquals(it, v) }
    }

    /** A `minLength`-style bound, or null when the keyword is absent (the server ignores those). */
    private fun bound(m: JsonObject, keyword: String): Double? {
        val value = m[keyword] as? JsonPrimitive ?: return null
        if (value.isString) return null
        return value.doubleOrNull
    }

    /** `m[k] != nil` in Go: an explicit JSON null is treated as "keyword absent" there. */
    private fun presentNotNull(value: JsonElement?): Boolean = value != null && value !is JsonNull

    /** `reflect.DeepEqual` over decoded JSON: numbers compare by value, key order does not matter. */
    private fun deepEquals(a: JsonElement, b: JsonElement): Boolean {
        if (a is JsonNull || b is JsonNull) return a is JsonNull && b is JsonNull
        if (a is JsonObject && b is JsonObject) {
            if (a.size != b.size) return false
            return a.all { (key, value) -> b.containsKey(key) && deepEquals(value, b.getValue(key)) }
        }
        if (a is JsonArray && b is JsonArray) {
            if (a.size != b.size) return false
            return a.indices.all { deepEquals(a[it], b[it]) }
        }
        if (a is JsonPrimitive && b is JsonPrimitive) {
            if (a.isString != b.isString) return false
            if (a.isString) return a.content == b.content
            val x = a.doubleOrNull
            val y = b.doubleOrNull
            if (x != null && y != null) return x == y
            val flag = a.booleanOrNull
            return flag != null && flag == b.booleanOrNull
        }
        return false
    }
}
