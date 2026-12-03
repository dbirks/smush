package com.smush.app

import androidx.compose.foundation.Image
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import android.graphics.BitmapFactory
import com.smush.core.UiNode
import com.smush.core.UiTree
import kotlinx.serialization.json.*

private val RootHorizontalPadding = 16.dp
private val DefaultStackSpacing = 8.dp

@Composable
private fun RootScrollContainer(
    modifier: Modifier = Modifier,
    content: @Composable ColumnScope.() -> Unit
) {
    Column(
        modifier = modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(horizontal = RootHorizontalPadding),
        verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing, Alignment.Top),
        horizontalAlignment = Alignment.Start,
        content = content
    )
}

@Composable
fun RenderTree(
    tree: UiTree,
    asset: (String) -> ByteArray? = { null },
    event: (UiNode, String, String, JsonObject?) -> Unit
) {
    val root = tree.root
    val safeRootModifier = Modifier
        .fillMaxSize()
        .windowInsetsPadding(WindowInsets.safeDrawing)
    when (root.type) {
        "Screen", "List" -> RenderNode(
            node = root,
            asset = asset,
            event = event,
            modifier = safeRootModifier,
            inVerticalScroll = false,
            isRoot = true
        )
        else -> RootScrollContainer(modifier = safeRootModifier) {
            RenderNode(
                node = root,
                asset = asset,
                event = event,
                modifier = Modifier.fillMaxWidth(),
                inVerticalScroll = true,
                isRoot = false
            )
        }
    }
}

@Composable
fun RenderNode(
    node: UiNode,
    asset: (String) -> ByteArray? = { null },
    event: (UiNode, String, String, JsonObject?) -> Unit
) {
    RenderNode(
        node = node,
        asset = asset,
        event = event,
        modifier = Modifier,
        inVerticalScroll = false,
        isRoot = false
    )
}

@Composable
private fun RenderNode(
    node: UiNode,
    asset: (String) -> ByteArray?,
    event: (UiNode, String, String, JsonObject?) -> Unit,
    modifier: Modifier,
    inVerticalScroll: Boolean,
    isRoot: Boolean
) {
    val p = node.props
    fun text(key: String) = (p[key] as? JsonPrimitive)?.contentOrNull
    fun spacingDp() = (p["spacing"] as? JsonPrimitive)?.floatOrNull?.coerceAtLeast(0f)?.dp ?: DefaultStackSpacing
    fun send(prop: String, type: String, value: JsonElement? = null) { text(prop)?.let { event(node, type, it, value?.let { v -> buildJsonObject { put("value", v) } }) } }
    if (text("hidden") == "true") return
    var nodeModifier: Modifier = modifier
    text("testId")?.let { nodeModifier = nodeModifier.testTag(it) }
    text("accessibilityLabel")?.let { label -> nodeModifier = nodeModifier.semantics { contentDescription = label } }
    @Composable fun children(childInVerticalScroll: Boolean = inVerticalScroll) {
        node.children.forEach { RenderNode(it, asset, event, Modifier, childInVerticalScroll, isRoot = false) }
    }
    when (node.type) {
        "Screen" -> RootScrollContainer(modifier = nodeModifier) {
            text("title")?.takeIf { it.isNotEmpty() }?.let {
                Text(it, style = MaterialTheme.typography.headlineMedium)
            }
            children(childInVerticalScroll = true)
        }
        "VStack" -> {
            val horizontalAlignment = when (text("alignment")) {
                "center" -> Alignment.CenterHorizontally
                "trailing" -> Alignment.End
                else -> Alignment.Start
            }
            Column(
                modifier = nodeModifier,
                verticalArrangement = Arrangement.spacedBy(spacingDp(), Alignment.Top),
                horizontalAlignment = horizontalAlignment
            ) { children() }
        }
        "List" -> LazyColumn(
            modifier = if (inVerticalScroll) nodeModifier.heightIn(max = 2000.dp) else nodeModifier,
            contentPadding = if (isRoot) PaddingValues(horizontal = RootHorizontalPadding) else PaddingValues(0.dp),
            verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing)
        ) {
            items(node.children, key = { it.id }) {
                RenderNode(it, asset, event, Modifier, inVerticalScroll = true, isRoot = false)
            }
        }
        "HStack" -> {
            val verticalAlignment = when (text("alignment")) {
                "top" -> Alignment.Top
                "bottom" -> Alignment.Bottom
                else -> Alignment.CenterVertically
            }
            Row(
                modifier = nodeModifier,
                horizontalArrangement = Arrangement.spacedBy(spacingDp()),
                verticalAlignment = verticalAlignment
            ) { children() }
        }
        "ZStack" -> {
            val boxAlignment = when (text("alignment")) {
                "leading" -> Alignment.CenterStart
                "trailing" -> Alignment.CenterEnd
                "top" -> Alignment.TopCenter
                "bottom" -> Alignment.BottomCenter
                else -> Alignment.Center
            }
            Box(modifier = nodeModifier, contentAlignment = boxAlignment) { children() }
        }
        "ScrollView" -> if (text("axis") == "horizontal") {
            Row(
                modifier = nodeModifier.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(DefaultStackSpacing),
                verticalAlignment = Alignment.CenterVertically
            ) { children() }
        } else {
            Column(
                modifier = nodeModifier.verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing, Alignment.Top),
                horizontalAlignment = Alignment.Start
            ) { children(childInVerticalScroll = true) }
        }
        "Text" -> Text(text("text") ?: "", nodeModifier)
        "Button" -> Button(onClick = { send("onPress", "press") }, enabled = text("disabled") != "true", modifier = nodeModifier) {
            text("label")?.takeIf { it.isNotEmpty() || node.children.isEmpty() }?.let { Text(it) }
            children(childInVerticalScroll = false)
        }
        "Toggle" -> Row(
            modifier = nodeModifier,
            horizontalArrangement = Arrangement.spacedBy(DefaultStackSpacing),
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text(text("label") ?: "")
            Switch(checked = text("value") == "true", onCheckedChange = { send("onToggle", "toggle", JsonPrimitive(it)) }, enabled = text("disabled") != "true")
        }
        "TextInput" -> OutlinedTextField(value = text("value") ?: "", onValueChange = { send("onChange", "change", JsonPrimitive(it)) }, modifier = nodeModifier, placeholder = { Text(text("placeholder") ?: "") })
        "NavigationLink" -> Button(onClick = { send("onPress", "press") }, modifier = nodeModifier) {
            text("label")?.takeIf { it.isNotEmpty() || node.children.isEmpty() }?.let { Text(it) }
            children(childInVerticalScroll = false)
        }
        "Modal" -> if (text("open") == "true") Dialog(onDismissRequest = { send("onDismiss", "dismiss") }) {
            Surface {
                Column(
                    modifier = Modifier.padding(RootHorizontalPadding),
                    verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing)
                ) {
                    text("title")?.let { Text(it, style = MaterialTheme.typography.titleMedium) }
                    children(childInVerticalScroll = false)
                }
            }
        }
        "Picker" -> {
            var expanded by remember(node.id) { mutableStateOf(false) }
            Box(nodeModifier) {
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
            if (min < max) Column(nodeModifier, verticalArrangement = Arrangement.spacedBy(4.dp)) {
                text("label")?.let { Text(it) }
                Slider(value = (text("value")?.toFloatOrNull() ?: min).coerceIn(min, max), valueRange = min..max, onValueChange = { value ->
                    val step = text("step")?.toFloatOrNull()?.takeIf { it > 0 }
                    val v = if (step == null) value else (min + kotlin.math.round((value - min) / step) * step).coerceIn(min, max)
                    send("onChange", "change", JsonPrimitive(v))
                })
            }
        }
        "Progress" -> text("value")?.toFloatOrNull()?.let { value -> LinearProgressIndicator(progress = { value.coerceIn(0f, 1f) }, modifier = nodeModifier) } ?: LinearProgressIndicator(modifier = nodeModifier)
        "Divider" -> HorizontalDivider(nodeModifier)
        "Spacer" -> Spacer(nodeModifier.size(DefaultStackSpacing))
        "EmptyState" -> Column(
            modifier = nodeModifier.fillMaxWidth().padding(DefaultStackSpacing),
            verticalArrangement = Arrangement.spacedBy(6.dp),
            horizontalAlignment = Alignment.CenterHorizontally
        ) { Text(text("title") ?: ""); text("message")?.let { Text(it) } }
        "Image" -> {
            val path = text("asset") ?: ""
            val bytes = remember(path) { asset(path) }
            val bitmap = remember(bytes) { bytes?.let { BitmapFactory.decodeByteArray(it, 0, it.size) } }
            if (bitmap == null) Text("Image unavailable", nodeModifier) else {
                val width = text("width")?.toFloatOrNull()?.coerceIn(1f, 2048f) ?: 128f
                val height = text("height")?.toFloatOrNull()?.coerceIn(1f, 2048f) ?: 128f
                Image(bitmap.asImageBitmap(), contentDescription = text("accessibilityLabel"), modifier = nodeModifier.size(width.dp, height.dp), contentScale = if (text("fit") == "cover") ContentScale.Crop else ContentScale.Fit)
            }
        }
        "Icon" -> Text(text("name") ?: "Icon", nodeModifier)
        else -> Text("Unsupported: ${node.type}", nodeModifier)
    }
}
