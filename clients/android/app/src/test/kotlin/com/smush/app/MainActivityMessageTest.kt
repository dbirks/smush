package com.smush.app

import com.smush.core.TreeValidator
import com.smush.core.UiEvent
import com.smush.core.UiNode
import com.smush.core.UiTree
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class MainActivityMessageTest {
    @Test fun decodeUiCommitAcceptsTheCanonicalWrappedShape() {
        val node = UiNode("root", "Text", buildJsonObject { put("text", "hi") }, emptyList())
        val wrapped = Json.parseToJsonElement(
            """{"type":"ui.commit","tree":{"protocol":1,"instanceId":"raw-counter-1","revision":0,"root":{"id":"root","type":"Text","props":{"text":"hi"},"children":[]}}}"""
        ).jsonObject
        val tree = decodeUiCommit(wrapped)
        assertEquals(UiTree(1, "raw-counter-1", 0, node), tree)
        assertTrue(TreeValidator.validate(tree))
    }

    @Test(expected = IllegalArgumentException::class)
    fun decodeUiCommitRejectsTheFlatShape() {
        // Guests post {"type":"ui.commit","tree":{...}} (packages/runtime wire.ts); a flat commit is a protocol error.
        decodeUiCommit(Json.parseToJsonElement(
            """{"type":"ui.commit","protocol":1,"instanceId":"i","revision":0,"root":{"id":"root","type":"Text","props":{"text":"hi"},"children":[]}}"""
        ).jsonObject)
    }

    @Test(expected = IllegalArgumentException::class)
    fun decodeUiCommitRejectsMissingTree() {
        decodeUiCommit(Json.parseToJsonElement("""{"type":"ui.commit"}""").jsonObject)
    }

    @Test fun encodeUiEventProvidesBothNestedAndFlatFields() {
        val payload = buildJsonObject { put("value", "abc") }
        val encoded = encodeUiEvent(UiEvent("inst-1", 4, "inc-btn", "press", "h1", payload))

        assertEquals("ui.event", encoded["type"]?.jsonPrimitive?.content)
        assertEquals("h1", encoded["handlerId"]?.jsonPrimitive?.content)
        assertEquals("inc-btn", encoded["nodeId"]?.jsonPrimitive?.content)
        assertEquals("press", encoded["eventType"]?.jsonPrimitive?.content)
        assertEquals("inst-1", encoded["instanceId"]?.jsonPrimitive?.content)
        assertEquals(4, encoded["revision"]?.jsonPrimitive?.int)
        assertEquals(payload, encoded["payload"]?.jsonObject)

        val nested = encoded.getValue("event").jsonObject
        assertEquals("h1", nested["handlerId"]?.jsonPrimitive?.content)
        assertEquals("inc-btn", nested["nodeId"]?.jsonPrimitive?.content)
        assertEquals(payload, nested["payload"]?.jsonObject)
    }

    @Test fun argbColorPreservesAlphaRedGreenBlueChannels() {
        val color = argbColor(UiStyle.parseHexColor("#112233")!!)
        assertEquals(1.0f, color.alpha, 0.001f)
        assertEquals(0x11 / 255f, color.red, 0.001f)
        assertEquals(0x22 / 255f, color.green, 0.001f)
        assertEquals(0x33 / 255f, color.blue, 0.001f)

        val semi = argbColor(UiStyle.parseHexColor("#FF000080")!!)
        assertEquals(0x80 / 255f, semi.alpha, 0.001f)
        assertEquals(1.0f, semi.red, 0.001f)
        assertEquals(0.0f, semi.green, 0.001f)
        assertEquals(0.0f, semi.blue, 0.001f)
    }
}
