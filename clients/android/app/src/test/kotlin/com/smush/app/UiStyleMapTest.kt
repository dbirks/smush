package com.smush.app

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import org.junit.Assert.*
import org.junit.Test

/** NATIVE-014: schema-conformant mapping of ui-tree style/enum props (pure mapping tests). */
class UiStyleMapTest {

    private fun obj(json: String) = Json.parseToJsonElement(json) as JsonObject
    private fun styleWith(json: String) = UiStyle.parse(obj("""{"style":$json}"""))
    private fun node(type: String, props: String) =
        com.smush.core.UiNode("n", type, obj(props), emptyList())

    private fun same(expected: Float, actual: Float) =
        assertEquals(expected.toDouble(), actual.toDouble(), 0.0001)

    @Test fun fontSizeEnumMapsToEverySchemaValue() {
        for (name in listOf("caption", "footnote", "body", "headline", "title", "largeTitle")) {
            assertTrue("$name maps to a size", fontSizeSp(name) > 0f)
            assertEquals(name, styleWith("""{"fontSize":"$name"}""").fontSize)
        }
        assertTrue(fontSizeSp("caption") < fontSizeSp("footnote"))
        assertTrue(fontSizeSp("footnote") < fontSizeSp("body"))
        assertTrue(fontSizeSp("body") < fontSizeSp("headline"))
        assertTrue(fontSizeSp("headline") < fontSizeSp("title"))
        assertTrue(fontSizeSp("title") < fontSizeSp("largeTitle"))
        same(17f, fontSizeSp(null))
    }

    @Test fun invalidEnumsFallBackToDefaults() {
        val style = styleWith(
            """{"fontSize":"huge","fontWeight":"black","textAlign":"justify","align":"middle","opacity":4}"""
        )
        assertNull(style.fontSize)
        assertNull(style.fontWeight)
        assertNull(style.textAlign)
        assertNull(style.align)
        same(1f, style.opacity)
    }

    @Test fun missingStyleObjectIsDefaultStyle() {
        val style = UiStyle.parse(buildJsonObject { })
        assertEquals(UiStyle(), style)
        same(1f, style.opacity)
        same(0f, style.paddingDp)
    }

    @Test fun weightsAndAlignmentsMapAllowedValuesOnly() {
        assertEquals(listOf("regular", "medium", "semibold", "bold"), UiStyle.FONT_WEIGHTS)
        assertEquals(listOf("leading", "center", "trailing"), UiStyle.TEXT_ALIGNMENTS)
        assertEquals("center", styleWith("""{"textAlign":"center"}""").textAlign)
        assertEquals("semibold", styleWith("""{"fontWeight":"semibold"}""").fontWeight)
        assertEquals("stretch", styleWith("""{"align":"stretch"}""").align)
    }

    @Test fun spacePropsAreClampedToSchemaRange() {
        val style = styleWith(
            """{"padding":120,"paddingH":8,"paddingV":10,"cornerRadius":-4,"flex":99,"opacity":0.5}"""
        )
        same(64f, style.paddingDp)
        same(8f, style.paddingHorizontalDp)
        same(10f, style.paddingVerticalDp)
        same(0f, style.cornerRadiusDp)
        same(12f, style.flex)
        same(0.5f, style.opacity)
    }

    @Test fun colorTokensAndHexLiteralsAccepted() {
        for (token in UiStyle.COLOR_TOKENS) assertEquals(token, UiStyle.normalizeColor(token))
        assertEquals("#0a1b2c", UiStyle.normalizeColor("#0a1b2c"))
        assertEquals("#0A1B2CFF", UiStyle.normalizeColor("#0A1B2CFF"))
        assertNull(UiStyle.normalizeColor("hotpink"))
        assertNull(UiStyle.normalizeColor("#0a1b2"))
        assertNull(UiStyle.normalizeColor("0a1b2c"))
        assertEquals(0xFF0A1B2C.toInt(), UiStyle.parseHexColor("#0a1b2c")!!.toInt())
        assertEquals(0x800A1B2C.toInt(), UiStyle.parseHexColor("#0a1b2c80")!!.toInt())
        assertNull(UiStyle.parseHexColor("accent"))
        val style = styleWith("""{"color":"#0a1b2c","background":"accent"}""")
        assertEquals("#0a1b2c", style.colorToken)
        assertEquals("accent", style.backgroundToken)
    }

    @Test fun stackAlignmentEnumsMapPerAxis() {
        assertEquals(listOf("leading", "center", "trailing", "top", "bottom", "stretch"), UiStyle.STACK_ALIGNMENTS)
        assertEquals("leading", RenderMaps.columnAlignment("leading"))
        assertEquals("center", RenderMaps.columnAlignment("center"))
        assertEquals("trailing", RenderMaps.columnAlignment("trailing"))
        assertEquals("leading", RenderMaps.columnAlignment("stretch"))
        assertEquals("leading", RenderMaps.columnAlignment("top"))
        assertEquals("leading", RenderMaps.columnAlignment(null))
        assertEquals("top", RenderMaps.rowAlignment("top"))
        assertEquals("bottom", RenderMaps.rowAlignment("bottom"))
        assertEquals("center", RenderMaps.rowAlignment("center"))
        assertEquals("center", RenderMaps.rowAlignment("leading"))
        assertEquals("center", RenderMaps.rowAlignment("nonsense"))
    }

    @Test fun buttonRolesMapOnlySchemaValues() {
        assertEquals("primary", RenderMaps.buttonRole("primary"))
        assertEquals("destructive", RenderMaps.buttonRole("destructive"))
        assertEquals("cancel", RenderMaps.buttonRole("cancel"))
        assertEquals("default", RenderMaps.buttonRole("default"))
        assertEquals("default", RenderMaps.buttonRole("emergency"))
        assertEquals("default", RenderMaps.buttonRole(null))
    }

    @Test fun booleanPropsAcceptJsonBooleans() {
        val toggle = node("Toggle", """{"value":true,"disabled":"true","hidden":"no"}""")
        assertTrue(RenderMaps.bool(toggle, "value"))
        assertTrue(RenderMaps.bool(toggle, "disabled"))
        assertFalse(RenderMaps.bool(toggle, "hidden"))
        assertFalse(RenderMaps.bool(toggle, "missing"))
        assertTrue(RenderMaps.bool(node("Modal", """{"open":true}"""), "open"))
        assertFalse(RenderMaps.bool(node("Toggle", """{"value":false}"""), "value"))
    }

    @Test fun textInputSpecMapsMultilineMaxLengthAndImeAction() {
        val single = RenderMaps.textInputSpec(obj("""{"value":"a","maxLength":20}"""))
        assertFalse(single.multiline)
        assertEquals(20, single.maxLength!!.toInt())
        assertEquals("Done", single.imeAction)
        val multi = RenderMaps.textInputSpec(obj("""{"multiline":true,"maxLength":99999}"""))
        assertTrue(multi.multiline)
        assertEquals(4096, multi.maxLength!!.toInt())
        assertEquals("None", multi.imeAction)
        assertNull(RenderMaps.textInputSpec(buildJsonObject { }).maxLength)
        assertEquals(100, RenderMaps.lineLimit(4000)!!.toInt())
        assertEquals(3, RenderMaps.lineLimit(3)!!.toInt())
        assertNull(RenderMaps.lineLimit(null))
    }

    @Test fun pickerOptionRequiresValueAndLabel() {
        val ok = RenderMaps.pickerOption(obj("""{"value":"v","label":"L"}"""))
        assertEquals("v", ok?.value)
        assertEquals("L", ok?.label)
        assertNull(RenderMaps.pickerOption(obj("""{"value":"v"}""")))
        assertNull(RenderMaps.pickerOption(obj("""{"label":"L"}""")))
        assertNull(RenderMaps.pickerOption(obj("""{"value":"v","label":5}""")))
        assertEquals("fallback", RenderMaps.pickerOption(obj("""{"value":"v"}"""), fallbackLabel = "fallback")?.label)
    }

    @Test fun handlerTokensAndPropsComeFromProps() {
        val list = node("List", """{"onEndReached":"h12","spacing":4,"testId":"tid"}""")
        assertEquals("h12", RenderMaps.handlerToken(list, "onEndReached"))
        assertNull(RenderMaps.handlerToken(list, "onMissing"))
        same(4f, RenderMaps.floatProp(list, "spacing", 0f, 64f)!!)
        same(2f, RenderMaps.floatProp(list, "spacing", 0f, 2f)!!)
        assertNull(RenderMaps.floatProp(list, "absent", 0f, 64f))
        assertEquals("tid", RenderMaps.textProp(list, "testId"))
    }

    @Test fun screenTitleAndStyleParseFromScreenProps() {
        val screen = node("Screen", """{"title":"Inbox","style":{"padding":12,"background":"surface","opacity":0.75}}""")
        assertEquals("Inbox", RenderMaps.textProp(screen, "title"))
        val style = UiStyle.parse(screen.props)
        same(12f, style.paddingDp)
        assertEquals("surface", style.backgroundToken)
        same(0.75f, style.opacity)
    }

    @Test fun everySchemaIconNameHasAMapping() {
        // Mirrors the IconProps.name enum in protocol/schemas/ui-tree.v1.json.
        val schemaNames = listOf(
            "mic", "check", "close", "plus", "minus", "trash", "gear", "back", "forward", "home",
            "list", "star", "heart", "info", "warning", "error", "refresh", "send", "search",
            "play", "pause", "stop", "cloud", "cloud-off", "lock", "unlock", "user", "bolt", "clock"
        )
        assertEquals(schemaNames, UiIcons.schemaNames)
        for (name in schemaNames) {
            assertTrue("$name unmapped", UiIcons.isFullyMapped(name))
            assertTrue("$name has no drawn fallback", UiIcons.glyph(name).isNotEmpty())
        }
        assertTrue(UiIcons.vectorNames.containsAll(UiIcons.schemaNames.filter { !UiIcons.fallbackGlyphs.containsKey(it) }))
        assertEquals("🎙", UiIcons.glyph("mic"))
        assertEquals("?", UiIcons.glyph(null))
    }
}
