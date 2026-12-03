package com.smush.core

import kotlinx.serialization.json.*

object TreeValidator {
    private val id = Regex("[A-Za-z0-9_.:-]{1,64}")
    private val handler = Regex("h[0-9]{1,15}")
    private val common = setOf("key", "accessibilityLabel", "accessibilityHint", "testId", "hidden", "style")
    private val properties = mapOf(
        "Screen" to "title", "VStack" to "spacing alignment", "HStack" to "spacing alignment", "ZStack" to "spacing alignment", "ScrollView" to "axis", "Text" to "text lineLimit", "Button" to "label icon role disabled onPress", "Icon" to "name size", "Image" to "asset width height fit", "List" to "onEndReached", "Divider" to "", "Spacer" to "", "TextInput" to "value placeholder multiline maxLength dictation onChange onSubmit", "Toggle" to "label value disabled onToggle", "Picker" to "label value options onChange", "Slider" to "value min max step label onChange", "Progress" to "value label", "NavigationLink" to "label onPress", "Modal" to "open title onDismiss", "EmptyState" to "title message icon"
    )
    fun validate(tree: UiTree): Boolean {
        if (tree.protocol != 1 || tree.instanceId.isEmpty() || tree.instanceId.length > 64 || tree.revision < 0) return false
        val ids = mutableSetOf<String>()
        fun visit(n: UiNode, depth: Int): Boolean {
            val allowed = properties[n.type] ?: return false
            if (depth > 32 || !id.matches(n.id) || !ids.add(n.id) || ids.size > 2000 || n.children.size > 500) return false
            if (n.props.keys.any { it !in common && it !in allowed.split(' ') }) return false
            if (n.props.any { (k, v) -> k.startsWith("on") && (v !is JsonPrimitive || !v.isString || !handler.matches(v.content)) }) return false
            val required = when (n.type) { "Text" -> "text"; "Icon" -> "name"; "Toggle", "Slider" -> "value"; "Picker" -> "options"; "NavigationLink" -> "label"; "Modal" -> "open"; "EmptyState" -> "title"; else -> null }
            if (required != null && required !in n.props) return false
            if (n.type in setOf("Text", "Icon", "Image", "Divider", "Spacer", "TextInput", "Toggle", "Picker", "Slider", "Progress", "EmptyState") && n.children.isNotEmpty()) return false
            return n.children.all { visit(it, depth + 1) }
        }
        return visit(tree.root, 1)
    }
}
