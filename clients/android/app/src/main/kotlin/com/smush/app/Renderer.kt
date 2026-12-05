package com.smush.app

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.hintText
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import com.smush.core.UiNode
import com.smush.core.UiTree
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.filter
import kotlinx.serialization.json.*
import java.util.concurrent.atomic.AtomicBoolean

private val RootHorizontalPadding = 16.dp
private val DefaultStackSpacing = 8.dp

/** Test tag of the `Image` placeholder shown while an asset loads off the main thread (NATIVE-014). */
internal const val ImageLoadingTag = "smush-image-loading"

/** Default of [LocalIsolatedRender]: an ordinary host shows modals in their own window. */
internal const val DefaultIsolatedRender = false

/**
 * NATIVE-003: hosts that compose a tree in an isolated, off-screen surface (the boot-health candidate in
 * `MainActivity.HealthCandidateSurface`) provide `true`. Isolation only holds for what stays inside that
 * surface, and `Dialog` opens its own window: it would ignore the container's offset, its `alpha(0f)`, its
 * cleared semantics and its input blocker, turning an open `Modal` in a candidate into a real, touchable
 * dialog over the running app. While this is `true` the renderer composes an open `Modal`'s content inline,
 * so the four guards keep covering it (this supersedes the `Modal` caveat in that surface's doc comment).
 */
val LocalIsolatedRender = compositionLocalOf { DefaultIsolatedRender }

/** How a `Modal` node must present itself (NATIVE-003). */
internal enum class ModalRender { Hidden, Inline, Dialog }

/** Pure decision behind the `Modal` branch, so it is unit-testable without Compose. */
internal fun modalRender(open: Boolean, isolated: Boolean): ModalRender = when {
    !open -> ModalRender.Hidden
    isolated -> ModalRender.Inline
    else -> ModalRender.Dialog
}

/** [modalRender] for a node: reads the schema `open` prop and combines it with the host's isolation. */
internal fun modalRenderOf(node: UiNode, isolated: Boolean): ModalRender =
    modalRender(RenderMaps.bool(node, "open"), isolated)

/** Resolve a schema Color token (or #RRGGBB[AA] literal) against the active theme. */
@Composable
fun uiColor(token: String?): Color? {
    val normalized = UiStyle.normalizeColor(token) ?: return null
    return when (normalized) {
        "primary" -> MaterialTheme.colorScheme.primary
        "danger" -> MaterialTheme.colorScheme.error
        "success", "warning", "accent" -> MaterialTheme.colorScheme.primary
        "secondary", "textSecondary", "muted" -> MaterialTheme.colorScheme.onSurfaceVariant
        "text" -> MaterialTheme.colorScheme.onSurface
        "background" -> MaterialTheme.colorScheme.background
        "surface" -> MaterialTheme.colorScheme.surface
        else -> argbColor(UiStyle.parseHexColor(normalized) ?: return null)
    }
}

internal fun argbColor(argb: Int): Color = Color(argb)

private fun fontWeightOf(name: String?): FontWeight? = when (name) {
    "regular" -> FontWeight.Normal
    "medium" -> FontWeight.Medium
    "semibold" -> FontWeight.SemiBold
    "bold" -> FontWeight.Bold
    else -> null
}

private fun textAlignOf(name: String?): TextAlign? = when (name) {
    "leading" -> TextAlign.Start
    "center" -> TextAlign.Center
    "trailing" -> TextAlign.End
    else -> null
}

/** Combine the mapped style enums into a Compose text style. */
@Composable
fun TextStyle.withUiStyle(style: UiStyle, color: Color? = uiColor(style.colorToken)): TextStyle {
    var t = this
    if (style.fontSize != null) t = t.copy(fontSize = fontSizeSp(style.fontSize).sp)
    fontWeightOf(style.fontWeight)?.let { t = t.copy(fontWeight = it) }
    textAlignOf(style.textAlign)?.let { t = t.copy(textAlign = it) }
    if (color != null) t = t.copy(color = color)
    return t
}

/** Non-layout style props (background, corner radius, padding, opacity). */
@Composable
private fun Modifier.applyUiStyle(style: UiStyle): Modifier {
    var m: Modifier = this
    val shape = if (style.cornerRadiusDp > 0f) RoundedCornerShape(style.cornerRadiusDp.dp) else null
    if (shape != null) m = m.clip(shape)
    uiColor(style.backgroundToken)?.let { background ->
        m = if (shape != null) m.background(background, shape) else m.background(background)
    }
    if (style.paddingDp > 0f) m = m.padding(style.paddingDp.dp)
    if (style.paddingHorizontalDp > 0f) m = m.padding(horizontal = style.paddingHorizontalDp.dp)
    if (style.paddingVerticalDp > 0f) m = m.padding(vertical = style.paddingVerticalDp.dp)
    if (style.opacity < 1f) m = m.alpha(style.opacity)
    return m
}

private fun flexOf(node: UiNode): Float = UiStyle.parse(node.props).flex
private fun alignOf(node: UiNode): String? = UiStyle.parse(node.props).align

@Composable
private fun ColumnScope.ColumnChildren(
    node: UiNode,
    asset: (String) -> ByteArray?,
    event: (UiNode, String, String, JsonObject?) -> Unit,
    inVerticalScroll: Boolean
) {
    node.children.forEach { child ->
        val modifier = when (alignOf(child)) {
            "center" -> Modifier.align(Alignment.CenterHorizontally)
            "trailing", "stretch" -> Modifier.align(Alignment.End)
            else -> Modifier
        }.let { base ->
            val f = flexOf(child)
            if (f > 0f) base.weight(f) else base
        }
        RenderNode(child, asset, event, modifier, inVerticalScroll, isRoot = false)
    }
}

@Composable
private fun RowScope.RowChildren(
    node: UiNode,
    asset: (String) -> ByteArray?,
    event: (UiNode, String, String, JsonObject?) -> Unit,
    inVerticalScroll: Boolean
) {
    node.children.forEach { child ->
        val modifier = when (alignOf(child)) {
            "center" -> Modifier.align(Alignment.CenterVertically)
            "trailing" -> Modifier.align(Alignment.Bottom)
            "leading" -> Modifier.align(Alignment.Top)
            "stretch" -> Modifier.fillMaxHeight()
            else -> Modifier
        }.let { base ->
            val f = flexOf(child)
            if (f > 0f) base.weight(f) else base
        }
        RenderNode(child, asset, event, modifier, inVerticalScroll, isRoot = false)
    }
}

@Composable
private fun PlainChildren(
    node: UiNode,
    asset: (String) -> ByteArray?,
    event: (UiNode, String, String, JsonObject?) -> Unit,
    inVerticalScroll: Boolean
) {
    node.children.forEach { RenderNode(it, asset, event, Modifier, inVerticalScroll, isRoot = false) }
}

/**
 * Fatal boot/runtime error screen (NATIVE-014): shows the message the guest
 * reported and offers Retry (when the host can relaunch) and Back.
 */
@Composable
fun FatalErrorView(
    message: String,
    onRetry: (() -> Unit)? = null,
    onBack: () -> Unit
) {
    Column(
        modifier = Modifier.fillMaxSize().padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp, Alignment.CenterVertically),
        horizontalAlignment = Alignment.CenterHorizontally
    ) {
        Text("Failed to launch", style = MaterialTheme.typography.headlineSmall)
        Text(
            message.ifEmpty { "No healthy release" },
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.error
        )
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            if (onRetry != null) {
                Button(onClick = onRetry, modifier = Modifier.testTag("smush.retry")) { Text("Retry") }
            }
            Button(onClick = onBack, modifier = Modifier.testTag("smush.back")) { Text("Back") }
        }
    }
}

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

/** Screen title bar, mirroring the iOS large title. */
@Composable
fun ScreenTitle(title: String, modifier: Modifier = Modifier) {
    Text(
        title,
        style = MaterialTheme.typography.headlineMedium,
        maxLines = 2,
        modifier = modifier.fillMaxWidth().padding(top = 8.dp, bottom = 8.dp)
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
    val style = UiStyle.parse(p)
    fun text(key: String) = RenderMaps.stringProp(p, key)
    fun spacingDp() = RenderMaps.floatProp(node, "spacing", 0f, 64f)?.dp ?: DefaultStackSpacing
    fun send(prop: String, type: String, value: JsonElement? = null) {
        val token = RenderMaps.handlerToken(node, prop) ?: return
        event(node, type, token, value?.let { v -> buildJsonObject { put("value", v) } })
    }
    if (RenderMaps.bool(node, "hidden")) return
    var nodeModifier: Modifier = modifier
    text("testId")?.let { nodeModifier = nodeModifier.testTag(it) }
    text("accessibilityLabel")?.let { label -> nodeModifier = nodeModifier.semantics { contentDescription = label } }
    text("accessibilityHint")?.let { hint -> nodeModifier = nodeModifier.semantics { hintText = hint } }
    val styled = nodeModifier.applyUiStyle(style)
    when (node.type) {
        "Screen" -> Column(modifier = styled) {
            text("title")?.takeIf { it.isNotEmpty() }?.let { ScreenTitle(it) }
            Column(
                modifier = Modifier.fillMaxWidth().verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing, Alignment.Top),
                horizontalAlignment = Alignment.Start
            ) { ColumnChildren(node, asset, event, inVerticalScroll = true) }
        }
        "VStack" -> Column(
            modifier = styled,
            verticalArrangement = Arrangement.spacedBy(spacingDp(), Alignment.Top),
            horizontalAlignment = when (RenderMaps.columnAlignment(text("alignment"))) {
                "center" -> Alignment.CenterHorizontally
                "trailing" -> Alignment.End
                else -> Alignment.Start
            }
        ) { ColumnChildren(node, asset, event, inVerticalScroll) }
        "List" -> {
            val listState = rememberLazyListState()
            val endHandler = RenderMaps.handlerToken(node, "onEndReached")
            val endFired = remember(node.id) { AtomicBoolean(false) }
            if (endHandler != null) {
                LaunchedEffect(node.id) {
                    snapshotFlow {
                        val info = listState.layoutInfo
                        (info.visibleItemsInfo.lastOrNull()?.index ?: -1) to (info.totalItemsCount - 1)
                    }
                        .distinctUntilChanged()
                        .filter { (last, total) ->
                            if (last in 0 until total) {
                                endFired.set(false); false
                            } else {
                                last >= total && total > 0 && !endFired.getAndSet(true)
                            }
                        }
                        .collect { event(node, "endReached", endHandler, null) }
                }
            }
            LazyColumn(
                state = listState,
                modifier = if (inVerticalScroll) styled.heightIn(max = 2000.dp) else styled,
                contentPadding = if (isRoot) PaddingValues(horizontal = RootHorizontalPadding) else PaddingValues(0.dp),
                verticalArrangement = Arrangement.spacedBy(spacingDp())
            ) {
                items(node.children, key = { it.id }) {
                    RenderNode(it, asset, event, Modifier, inVerticalScroll = true, isRoot = false)
                }
            }
        }
        "HStack" -> Row(
            modifier = styled,
            horizontalArrangement = Arrangement.spacedBy(spacingDp()),
            verticalAlignment = when (RenderMaps.rowAlignment(text("alignment"))) {
                "top" -> Alignment.Top
                "bottom" -> Alignment.Bottom
                else -> Alignment.CenterVertically
            }
        ) { RowChildren(node, asset, event, inVerticalScroll) }
        "ZStack" -> {
            val boxAlignment = when (text("alignment")) {
                "leading" -> Alignment.CenterStart
                "trailing" -> Alignment.CenterEnd
                "top" -> Alignment.TopCenter
                "bottom" -> Alignment.BottomCenter
                "stretch" -> Alignment.Center
                else -> Alignment.Center
            }
            Box(modifier = styled, contentAlignment = boxAlignment) {
                PlainChildren(node, asset, event, inVerticalScroll)
            }
        }
        "ScrollView" -> if (text("axis") == "horizontal") {
            Row(
                modifier = styled.horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(spacingDp()),
                verticalAlignment = Alignment.CenterVertically
            ) { RowChildren(node, asset, event, inVerticalScroll) }
        } else {
            Column(
                modifier = styled.verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(spacingDp(), Alignment.Top),
                horizontalAlignment = Alignment.Start
            ) { ColumnChildren(node, asset, event, inVerticalScroll = true) }
        }
        "Text" -> Text(
            text("text") ?: "",
            style = (textStyleForFontSize(style.fontSize) ?: LocalTextStyle.current)
                .withUiStyle(style),
            maxLines = RenderMaps.lineLimit(RenderMaps.intProp(node, "lineLimit")) ?: Int.MAX_VALUE,
            modifier = styled
        )
        "Button" -> {
            val disabled = RenderMaps.bool(node, "disabled") ||
                RenderMaps.handlerToken(node, "onPress") == null
            val role = RenderMaps.buttonRole(text("role"))
            val label = text("label")
            val icon = buttonIcon(text("icon"))
            val content: @Composable RowScope.() -> Unit = {
                if (icon != null) {
                    Icon(icon, contentDescription = label, modifier = Modifier.size(18.dp))
                    if (!label.isNullOrEmpty()) Spacer(Modifier.width(8.dp))
                }
                if (!label.isNullOrEmpty()) Text(label)
                if (node.children.isNotEmpty())
                    Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                        RowChildren(node, asset, event, inVerticalScroll = false)
                    }
            }
            when (role) {
                "destructive" -> OutlinedButton(
                    onClick = { send("onPress", "press") }, enabled = !disabled, modifier = styled
                ) {
                    CompositionLocalProvider(LocalContentColor provides MaterialTheme.colorScheme.error) { content() }
                }
                "primary" -> FilledTonalButton(
                    onClick = { send("onPress", "press") }, enabled = !disabled, modifier = styled, content = content
                )
                else -> Button(
                    onClick = { send("onPress", "press") }, enabled = !disabled, modifier = styled, content = content
                )
            }
        }
        "Toggle" -> Row(
            modifier = styled,
            horizontalArrangement = Arrangement.spacedBy(DefaultStackSpacing),
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text(text("label") ?: "")
            Switch(
                checked = RenderMaps.bool(node, "value"),
                onCheckedChange = { send("onToggle", "toggle", JsonPrimitive(it)) },
                enabled = !RenderMaps.bool(node, "disabled")
            )
        }
        "TextInput" -> {
            val spec = RenderMaps.textInputSpec(p)
            var draft by remember(node.id) { mutableStateOf(text("value") ?: "") }
            val external = text("value") ?: ""
            LaunchedEffect(external) { draft = external }
            OutlinedTextField(
                value = draft,
                onValueChange = { input ->
                    val next = spec.maxLength?.let { input.take(it) } ?: input
                    if (next != draft) {
                        draft = next
                        send("onChange", "change", JsonPrimitive(next))
                    }
                },
                modifier = styled,
                placeholder = { Text(text("placeholder") ?: "") },
                minLines = if (spec.multiline) 3 else 1,
                maxLines = if (spec.multiline) 8 else 1,
                singleLine = !spec.multiline,
                enabled = RenderMaps.handlerToken(node, "onChange") != null ||
                    RenderMaps.handlerToken(node, "onSubmit") != null,
                keyboardOptions = KeyboardOptions(
                    keyboardType = KeyboardType.Text, imeAction = imeActionOf(spec.imeAction)
                ),
                keyboardActions = KeyboardActions(
                    onDone = { send("onSubmit", "submit", JsonPrimitive(draft)) }
                )
            )
        }
        "NavigationLink" -> Button(
            onClick = { send("onPress", "press") },
            enabled = RenderMaps.handlerToken(node, "onPress") != null,
            modifier = styled
        ) {
            text("label")?.takeIf { it.isNotEmpty() || node.children.isEmpty() }?.let { Text(it) }
            RowChildren(node, asset, event, inVerticalScroll = false)
        }
        "Modal" -> when (modalRenderOf(node, LocalIsolatedRender.current)) {
            ModalRender.Hidden -> Unit
            // Normal host: the modal is a real dialog in its own window.
            ModalRender.Dialog -> Dialog(onDismissRequest = { send("onDismiss", "dismiss") }) {
                Surface { ModalBody(node, asset, event) }
            }
            // Isolated host (NATIVE-003): same content, no Dialog and no window, so it stays inside the
            // off-screen, alpha-0, semantics-cleared, input-consuming container. Nothing can tap it, so
            // there is no dismiss affordance to wire to `onDismiss`.
            ModalRender.Inline -> Box(styled) { ModalBody(node, asset, event) }
        }
        "Picker" -> {
            var expanded by remember(node.id) { mutableStateOf(false) }
            val options = (p["options"] as? JsonArray) ?: JsonArray(emptyList())
            val items = options.mapNotNull { RenderMaps.pickerOption(it) }
            val selected = text("value")
            Box(styled) {
                Button(onClick = { expanded = true }) {
                    Text(items.firstOrNull { it.value == selected }?.label
                        ?: text("label") ?: selected?.takeIf { it.isNotEmpty() } ?: "Choose")
                }
                DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
                    items.forEach { item ->
                        DropdownMenuItem(
                            text = { Text(item.label) },
                            onClick = { expanded = false; send("onChange", "change", JsonPrimitive(item.value)) }
                        )
                    }
                }
            }
        }
        "Slider" -> {
            val min = (p["min"] as? JsonPrimitive)?.floatOrNull ?: 0f
            val max = (p["max"] as? JsonPrimitive)?.floatOrNull ?: 1f
            if (min < max) Column(styled, verticalArrangement = Arrangement.spacedBy(4.dp)) {
                text("label")?.let { Text(it) }
                Slider(
                    value = (RenderMaps.floatProp(node, "value", min, max) ?: min).coerceIn(min, max),
                    valueRange = min..max,
                    enabled = RenderMaps.handlerToken(node, "onChange") != null,
                    onValueChange = { value ->
                        val step = RenderMaps.floatProp(node, "step", 0.000001f, Float.MAX_VALUE)
                        val v = if (step == null) value else
                            (min + kotlin.math.round((value - min) / step) * step).coerceIn(min, max)
                        send("onChange", "change", JsonPrimitive(v))
                    }
                )
            }
        }
        "Progress" -> {
            val label = text("label")
            val bar: @Composable (Modifier) -> Unit = { m ->
                val value = RenderMaps.floatProp(node, "value", 0f, 1f)
                if (value != null) LinearProgressIndicator(progress = { value }, modifier = m)
                else LinearProgressIndicator(modifier = m)
            }
            if (label.isNullOrEmpty()) bar(styled)
            else Column(styled, verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(label)
                bar(Modifier.fillMaxWidth())
            }
        }
        "Divider" -> HorizontalDivider(styled)
        "Spacer" -> Spacer(styled.size(DefaultStackSpacing))
        "EmptyState" -> Column(
            modifier = styled.fillMaxWidth().padding(DefaultStackSpacing),
            verticalArrangement = Arrangement.spacedBy(6.dp),
            horizontalAlignment = Alignment.CenterHorizontally
        ) {
            emptyStateIcon(text("icon"))?.let { Text(it, style = MaterialTheme.typography.titleLarge) }
            Text(text("title") ?: "", style = MaterialTheme.typography.titleMedium)
            text("message")?.let { Text(it, style = MaterialTheme.typography.bodyMedium) }
        }
        "Image" -> {
            // NATIVE-014: the asset read (release verification, disk I/O) and the bitmap decode run on
            // Dispatchers.IO behind a placeholder. A host whose `asset` callback blocks still never
            // verifies or reads a release on the main thread, and a missing or tampered asset renders the
            // placeholder below instead of throwing.
            val path = text("asset") ?: ""
            val width = (RenderMaps.floatProp(node, "width", 1f, 2048f) ?: 128f).dp
            val height = (RenderMaps.floatProp(node, "height", 1f, 2048f) ?: 128f).dp
            when (val image = rememberAssetImage(path, asset)) {
                is AssetImage.Ready -> Image(
                    image.bitmap,
                    contentDescription = text("accessibilityLabel"),
                    modifier = styled.size(width, height),
                    contentScale = if (text("fit") == "cover") ContentScale.Crop else ContentScale.Fit
                )
                // The tag sits on the placeholder's own child: `styled` already carries the author's testId
                // as the outer testTag, which would win over a second tag on the same node.
                AssetImage.Loading -> Box(
                    styled.size(width, height),
                    contentAlignment = Alignment.Center
                ) { Text("Image loading", Modifier.testTag(ImageLoadingTag), style = MaterialTheme.typography.bodySmall) }
                AssetImage.Missing -> Text("Image unavailable", styled)
            }
        }
        "Icon" -> {
            val name = text("name")
            val size = (RenderMaps.floatProp(node, "size", 8f, 96f) ?: 24f).dp
            val color = uiColor(style.colorToken)
            val vector = UiIcons.vector(name)
            if (vector != null) {
                Icon(
                    vector,
                    contentDescription = text("accessibilityLabel") ?: name,
                    tint = color ?: LocalContentColor.current,
                    modifier = styled.size(size)
                )
            } else {
                Text(
                    UiIcons.glyph(name),
                    style = (textStyleForFontSize(style.fontSize) ?: LocalTextStyle.current)
                        .withUiStyle(style)
                        .copy(fontSize = size.value.sp),
                    modifier = styled
                )
            }
        }
        else -> Text("Unsupported: ${node.type}", styled)
    }
}

/** The body shared by both presentations of a `Modal` node: optional title, then the children. */
@Composable
private fun ModalBody(
    node: UiNode,
    asset: (String) -> ByteArray?,
    event: (UiNode, String, String, JsonObject?) -> Unit
) {
    Column(
        modifier = Modifier.padding(RootHorizontalPadding),
        verticalArrangement = Arrangement.spacedBy(DefaultStackSpacing)
    ) {
        RenderMaps.stringProp(node.props, "title")?.let { Text(it, style = MaterialTheme.typography.titleMedium) }
        PlainChildren(node, asset, event, inVerticalScroll = false)
    }
}

@Composable
private fun textStyleForFontSize(name: String?): TextStyle? = when (name) {
    "caption" -> MaterialTheme.typography.bodySmall
    "footnote" -> MaterialTheme.typography.labelMedium
    "body" -> MaterialTheme.typography.bodyLarge
    "headline" -> MaterialTheme.typography.titleMedium
    "title" -> MaterialTheme.typography.titleLarge
    "largeTitle" -> MaterialTheme.typography.headlineMedium
    else -> null
}

private fun imeActionOf(name: String) = when (name) {
    "Done" -> ImeAction.Done
    else -> ImeAction.Default
}
