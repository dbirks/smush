package com.smush.app

import com.smush.core.UiNode
import com.smush.core.UiTree
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class BootHealthTest {
    @Test fun readyWithoutCommitAndFatalAfterReadyFail() {
        val health = BootHealth { _, done -> done() }
        health.message("""{"type":"ready","entryKind":"script"}""")
        assertFalse(health.await(TimeUnit.MILLISECONDS.toNanos(1)))
        health.message("""{"type":"fatal","message":"failed"}""")
        assertFalse(health.await(0))
    }
    @Test fun validCommitRequiresCompositionCallback() {
        var composed: (() -> Unit)? = null
        val health = BootHealth { _, done -> composed = done }
        val tree = UiTree(1, "instance", 1, UiNode("root", "Text", buildJsonObject { put("text", "hello") }, emptyList()))
        health.message(buildJsonObject { put("type", "ui.commit"); put("tree", Json.encodeToJsonElement(tree)) }.toString())
        assertFalse(health.await(0))
        composed!!()
        assertTrue(health.await(0))
    }
    @Test fun fatalAfterComposedCommitFailsHealth() {
        val health = BootHealth { _, done -> done() }
        val tree = UiTree(1, "instance", 1, UiNode("root", "Text", buildJsonObject { put("text", "hello") }, emptyList()))
        health.message(buildJsonObject { put("type", "ui.commit"); put("tree", Json.encodeToJsonElement(tree)) }.toString())
        health.message("""{"type":"fatal","message":"failed"}""")
        assertFalse(health.await(0))
    }
}
