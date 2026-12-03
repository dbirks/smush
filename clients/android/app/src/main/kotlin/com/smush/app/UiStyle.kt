package com.smush.app

import com.smush.core.UiNode
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.floatOrNull
import kotlinx.serialization.json.intOrNull

/** Point sizes for the schema fontSize enum, mirroring the Apple renderer scale. */
fun fontSizeSp(name: String?): Float = when (name) {
    "caption" -> 12f
    "footnote" -> 13f
    "body" -> 17f
    "headline" -> 20f
    "title" -> 24f
    "largeTitle" -> 30f
    else -> 17f
}

/**
 * Pure (JVM-testable) interpretation of ui-tree.v1 `props.style` and other
 * schema enums, per NATIVE-014. The renderer maps these plain values onto
 * Compose types; only the enum values the schema allows are recognized and
 * anything invalid falls back to the default.
 */
data class UiStyle(
    val colorToken: String? = null,
    val backgroundToken: String? = null,
    val paddingDp: Float = 0f,
    val paddingHorizontalDp: Float = 0f,
    val paddingVerticalDp: Float = 0f,
    val cornerRadiusDp: Float = 0f,
    /** One of the schema fontSize enum values, or null when absent/invalid. */
    val fontSize: String? = null,
    /** One of the schema fontWeight enum values, or null when absent/invalid. */
    val fontWeight: String? = null,
    /** One of the schema textAlign enum values, or null when absent/invalid. */
    val textAlign: String? = null,
    val flex: Float = 0f,
    /** One of the schema align enum values, or null when absent/invalid. */
    val align: String? = null,
    val opacity: Float = 1f
) {
    companion object {
        val FONT_SIZES = listOf("caption", "footnote", "body", "headline", "title", "largeTitle")
        val FONT_WEIGHTS = listOf("regular", "medium", "semibold", "bold")
        val TEXT_ALIGNMENTS = listOf("leading", "center", "trailing")
        val STACK_ALIGNMENTS = listOf("leading", "center", "trailing", "top", "bottom", "stretch")
        val STYLE_ALIGNMENTS = listOf("leading", "center", "trailing", "stretch")
        val BUTTON_ROLES = listOf("default", "primary", "destructive", "cancel")
        val COLOR_TOKENS =
            listOf("primary", "secondary", "accent", "danger", "success", "warning", "muted",
                "background", "surface", "text", "textSecondary")

        /** Schema Color pattern: portable token or #RRGGBB / #RRGGBBAA. */
        private val HEX_COLOR = Regex("^#([0-9a-fA-F]{6})([0-9a-fA-F]{2})?$")

        /** Returns the color token when it is a schema-allowed token or #RRGGBB[AA] literal. */
        fun normalizeColor(value: String?): String? {
            if (value == null) return null
            if (COLOR_TOKENS.contains(value)) return value
            return if (HEX_COLOR.matches(value)) value else null
        }

        /** ARGB for #RRGGBB / #RRGGBBAA literals (alpha defaults to opaque). */
        fun parseHexColor(token: String): Int? {
            val match = HEX_COLOR.matchEntire(token) ?: return null
            val rgb = match.groupValues[1].toInt(16)
            val alpha = match.groupValues[2].ifEmpty { "FF" }.toInt(16)
            return (alpha shl 24) or rgb
        }

        fun parse(props: JsonObject): UiStyle {
            val style = (props["style"] as? JsonObject) ?: return UiStyle()
            fun enumProp(key: String, allowed: List<String>, defaultWhenAbsent: String? = null): String? {
                val raw = (style[key] as? JsonPrimitive)?.contentOrNull ?: return defaultWhenAbsent
                return if (allowed.contains(raw)) raw else defaultWhenAbsent
            }
            fun space(key: String): Float =
                (style[key] as? JsonPrimitive)?.floatOrNull?.coerceIn(0f, 64f) ?: 0f
            return UiStyle(
                colorToken = normalizeColor((style["color"] as? JsonPrimitive)?.contentOrNull),
                backgroundToken = normalizeColor((style["background"] as? JsonPrimitive)?.contentOrNull),
                paddingDp = space("padding"),
                paddingHorizontalDp = space("paddingH"),
                paddingVerticalDp = space("paddingV"),
                cornerRadiusDp = space("cornerRadius"),
                fontSize = enumProp("fontSize", FONT_SIZES),
                fontWeight = enumProp("fontWeight", FONT_WEIGHTS),
                textAlign = enumProp("textAlign", TEXT_ALIGNMENTS),
                flex = (style["flex"] as? JsonPrimitive)?.floatOrNull?.coerceIn(0f, 12f) ?: 0f,
                align = enumProp("align", STYLE_ALIGNMENTS),
                opacity = (style["opacity"] as? JsonPrimitive)?.floatOrNull?.coerceIn(0f, 1f) ?: 1f
            )
        }
    }
}

/** Pure mappings for schema enums used by the renderer; unit-testable without Compose. */
object RenderMaps {
    /** Alignment enum -> Column horizontal alignment name (leading/center/trailing/stretch). */
    fun columnAlignment(raw: String?): String = when (raw) {
        "center" -> "center"
        "trailing" -> "trailing"
        "top", "bottom", "stretch", "leading", null -> "leading"
        else -> "leading"
    }

    /** Alignment enum -> Row vertical alignment name (top/center/bottom/stretch). */
    fun rowAlignment(raw: String?): String = when (raw) {
        "top" -> "top"
        "bottom" -> "bottom"
        "leading", "trailing", "stretch", "center", null -> "center"
        else -> "center"
    }

    /** Button role enum; anything outside the schema enum collapses to "default". */
    fun buttonRole(raw: String?): String =
        if (UiStyle.BUTTON_ROLES.contains(raw)) raw!! else "default"

    /** TextInput entry-mode mapping derived from the schema props. */
    fun textInputSpec(props: JsonObject): TextInputSpec {
        val multiline = (props["multiline"] as? JsonPrimitive)?.booleanOrNull == true
        val maxLength = (props["maxLength"] as? JsonPrimitive)?.intOrNull?.coerceIn(1, 4096)
        return TextInputSpec(
            multiline = multiline,
            maxLength = maxLength,
            imeAction = if (multiline) "None" else "Done"
        )
    }

    /** Common boolean props are JSON booleans; also tolerate the "true" string. */
    fun bool(node: UiNode, key: String): Boolean {
        val value = node.props[key] as? JsonPrimitive ?: return false
        return value.booleanOrNull ?: (value.contentOrNull == "true")
    }

    fun handlerToken(node: UiNode, key: String): String? =
        (node.props[key] as? JsonPrimitive)?.contentOrNull

    fun intProp(node: UiNode, key: String): Int? =
        (node.props[key] as? JsonPrimitive)?.intOrNull

    fun floatProp(node: UiNode, key: String, min: Float, max: Float): Float? =
        (node.props[key] as? JsonPrimitive)?.floatOrNull?.coerceIn(min, max)

    fun textProp(node: UiNode, key: String): String? = stringProp(node.props, key)

    /** Schema string property: null unless the primitive is actually a JSON string. */
    fun stringProp(props: JsonObject, key: String): String? =
        (props[key] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

    /** Picker option, null when the required value/label pair is not usable. */
    fun pickerOption(option: JsonElement, fallbackLabel: String? = null): PickerOption? {
        val item = (option as? JsonObject) ?: return null
        val value = stringProp(item, "value") ?: return null
        val label = stringProp(item, "label") ?: fallbackLabel ?: return null
        return PickerOption(value, label)
    }

    /** Coerce a schema lineLimit (1..100); invalid or absent means unlimited. */
    fun lineLimit(raw: Int?): Int? = raw?.coerceIn(1, 100)
}

/** Schema Color token or #RRGGBB[AA] literal. */
data class UiColor(val token: String)

/** Mapped TextInput entry-mode props. */
data class TextInputSpec(val multiline: Boolean, val maxLength: Int?, val imeAction: String)

/** A validated Picker option. */
data class PickerOption(val value: String, val label: String)
