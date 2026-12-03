package com.smush.app

import androidx.compose.foundation.layout.*
import androidx.compose.foundation.Image
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import android.graphics.BitmapFactory
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.ui.window.Dialog
import androidx.compose.runtime.*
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

@Composable fun RenderNode(node: UiNode, asset: (String) -> ByteArray? = { null }, event: (UiNode, String, String, JsonObject?) -> Unit) {
    val p = node.props
    fun text(key: String) = (p[key] as? JsonPrimitive)?.contentOrNull
    fun send(prop: String, type: String, value: JsonElement? = null) { text(prop)?.let { event(node, type, it, value?.let { v -> buildJsonObject { put("value", v) } }) } }
    if (text("hidden") == "true") return
    var modifier: Modifier = Modifier
    text("testId")?.let { modifier = modifier.testTag(it) }
    text("accessibilityLabel")?.let { label -> modifier = modifier.semantics { contentDescription = label } }
    @Composable fun children() { node.children.forEach { RenderNode(it, asset, event) } }
    when (node.type) {
        "Screen", "VStack" -> Column(modifier) { children() }
        "List" -> LazyColumn(modifier) { items(node.children, key = { it.id }) { RenderNode(it, asset, event) } }
        "HStack" -> Row(modifier) { children() }
        "ZStack" -> Box(modifier) { children() }
        "ScrollView" -> Column(modifier.verticalScroll(rememberScrollState())) { children() }
        "Text" -> Text(text("text") ?: "", modifier)
        "Button" -> Button(onClick = { send("onPress", "press") }, enabled = text("disabled") != "true", modifier = modifier) { Text(text("label") ?: ""); children() }
        "Toggle" -> Row(modifier) { Text(text("label") ?: ""); Switch(checked = text("value") == "true", onCheckedChange = { send("onToggle", "toggle", JsonPrimitive(it)) }, enabled = text("disabled") != "true") }
        "TextInput" -> OutlinedTextField(value = text("value") ?: "", onValueChange = { send("onChange", "change", JsonPrimitive(it)) }, modifier = modifier, placeholder = { Text(text("placeholder") ?: "") })
        "NavigationLink" -> Button(onClick = { send("onPress", "press") }, modifier = modifier) { Text(text("label") ?: ""); children() }
        "Modal" -> if (text("open") == "true") Dialog(onDismissRequest = { send("onDismiss", "dismiss") }) { Surface { Column { text("title")?.let { Text(it) }; children() } } }
        "Picker" -> {
            var expanded by remember(node.id) { mutableStateOf(false) }
            Box(modifier) {
                Button(onClick = { expanded = true }) { Text(text("label") ?: text("value") ?: "Choose") }
                DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
                    (p["options"] as? JsonArray)?.forEach { option ->
                        val item = option.jsonObject
                        DropdownMenuItem(text = { Text(item["label"]?.jsonPrimitive?.content ?: "") }, onClick = { expanded = false; item["value"]?.let { send("onChange", "change", it) } })
                    }
                }
            }
        }
        "Slider" -> {
            val min = text("min")?.toFloatOrNull() ?: 0f
            val max = text("max")?.toFloatOrNull() ?: 1f
            if (min < max) Column(modifier) {
                text("label")?.let { Text(it) }
                Slider(value = (text("value")?.toFloatOrNull() ?: min).coerceIn(min, max), valueRange = min..max, onValueChange = { value ->
                    val step = text("step")?.toFloatOrNull()?.takeIf { it > 0 }
                    val v = if (step == null) value else (min + kotlin.math.round((value - min) / step) * step).coerceIn(min, max)
                    send("onChange", "change", JsonPrimitive(v))
                })
            }
        }
        "Progress" -> text("value")?.toFloatOrNull()?.let { value -> LinearProgressIndicator(progress = { value.coerceIn(0f, 1f) }, modifier = modifier) } ?: LinearProgressIndicator(modifier = modifier)
        "Divider" -> HorizontalDivider(modifier)
        "Spacer" -> Spacer(modifier.height(8.dp))
        "EmptyState" -> Column(modifier) { Text(text("title") ?: ""); text("message")?.let { Text(it) } }
        "Image" -> {
            val path = text("asset") ?: ""
            val bytes = remember(path) { asset(path) }
            val bitmap = remember(bytes) { bytes?.let { BitmapFactory.decodeByteArray(it, 0, it.size) } }
            if (bitmap == null) Text("Image unavailable", modifier) else {
                val width = text("width")?.toFloatOrNull()?.coerceIn(1f, 2048f) ?: 128f
                val height = text("height")?.toFloatOrNull()?.coerceIn(1f, 2048f) ?: 128f
                Image(bitmap.asImageBitmap(), contentDescription = text("accessibilityLabel"), modifier = modifier.size(width.dp, height.dp), contentScale = if (text("fit") == "cover") ContentScale.Crop else ContentScale.Fit)
            }
        }
        "Icon" -> Text(text("name") ?: "Icon", modifier)
        else -> Text("Unsupported: ${node.type}", modifier)
    }
}
