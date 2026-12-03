package com.smush.app

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.smush.core.UiNode
import kotlinx.serialization.json.*

@Composable fun RenderNode(node: UiNode, event: (UiNode, String, String, JsonObject?) -> Unit) {
    val p = node.props
    fun text(key: String) = (p[key] as? JsonPrimitive)?.contentOrNull
    fun send(prop: String, type: String, value: JsonElement? = null) { text(prop)?.let { event(node, type, it, value?.let { v -> buildJsonObject { put("value", v) } }) } }
    if (text("hidden") == "true") return
    var modifier: Modifier = Modifier
    text("testId")?.let { modifier = modifier.testTag(it) }
    text("accessibilityLabel")?.let { label -> modifier = modifier.semantics { contentDescription = label } }
    @Composable fun children() { node.children.forEach { RenderNode(it, event) } }
    when (node.type) {
        "Screen", "VStack", "List" -> Column(modifier) { children() }
        "HStack" -> Row(modifier) { children() }
        "ZStack" -> Box(modifier) { children() }
        "ScrollView" -> Column(modifier.verticalScroll(rememberScrollState())) { children() }
        "Text" -> Text(text("text") ?: "", modifier)
        "Button" -> Button(onClick = { send("onPress", "press") }, enabled = text("disabled") != "true", modifier = modifier) { Text(text("label") ?: ""); children() }
        "Toggle" -> Row(modifier) { Text(text("label") ?: ""); Switch(checked = text("value") == "true", onCheckedChange = { send("onToggle", "toggle", JsonPrimitive(it)) }, enabled = text("disabled") != "true") }
        "TextInput" -> OutlinedTextField(value = text("value") ?: "", onValueChange = { send("onChange", "change", JsonPrimitive(it)) }, modifier = modifier, placeholder = { Text(text("placeholder") ?: "") })
        "Progress" -> LinearProgressIndicator(modifier = modifier)
        "Divider" -> HorizontalDivider(modifier)
        "Spacer" -> Spacer(modifier.height(8.dp))
        "EmptyState" -> Column(modifier) { Text(text("title") ?: ""); text("message")?.let { Text(it) } }
        "Icon" -> Text(text("name") ?: "Icon", modifier)
        else -> Text("Unsupported: ${node.type}", modifier)
    }
}
