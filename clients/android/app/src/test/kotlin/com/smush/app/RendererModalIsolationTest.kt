package com.smush.app

import com.smush.core.UiNode
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

/**
 * NATIVE-003: a boot-health candidate is composed off screen, but a `Modal` rendered through
 * `androidx.compose.ui.window.Dialog` would open its own window and escape that isolation. The renderer
 * therefore decides the presentation of every `Modal` node from the schema `open` prop plus the host's
 * isolation flag ([LocalIsolatedRender]); [modalRender] is the whole decision, so it is tested here on
 * the JVM without a Compose host.
 */
class RendererModalIsolationTest {

    private fun props(json: String) = Json.parseToJsonElement(json) as kotlinx.serialization.json.JsonObject
    private fun modal(openJson: String, vararg childTexts: String) = UiNode(
        "m", "Modal", props("""{"open":$openJson,"title":"Candidate dialog"}"""),
        childTexts.map { UiNode("t$it", "Text", props("""{"text":"$it"}"""), emptyList()) }
    )

    @Test fun closedModalNeverPresentsInEitherHost() {
        assertEquals(ModalRender.Hidden, modalRender(open = false, isolated = false))
        assertEquals(ModalRender.Hidden, modalRender(open = false, isolated = true))
    }

    @Test fun openModalInAnOrdinaryHostStillOpensADialog() {
        assertEquals(ModalRender.Dialog, modalRender(open = true, isolated = false))
    }

    @Test fun openModalInAnIsolatedHostPresentsInline() {
        assertEquals(ModalRender.Inline, modalRender(open = true, isolated = true))
    }

    /** The branch reads `open` through the same schema mapping the rest of the renderer uses. */
    @Test fun decisionReadsTheSchemaOpenPropOfTheNode() {
        assertEquals(ModalRender.Dialog, modalRenderOf(modal("true", "CANDIDATE MODAL BODY"), isolated = false))
        assertEquals(ModalRender.Inline, modalRenderOf(modal("true", "CANDIDATE MODAL BODY"), isolated = true))
        // A string "true" is the schema's other spelling of an open modal; a missing prop is closed.
        assertEquals(ModalRender.Inline, modalRenderOf(modal("\"true\""), isolated = true))
        assertEquals(ModalRender.Hidden, modalRenderOf(modal("null"), isolated = true))
        assertEquals(ModalRender.Hidden, modalRenderOf(modal("false"), isolated = true))
    }

    @Test fun rendererDefaultsToNonIsolatedHosts() {
        assertFalse("only an isolating host may present modals inline", DefaultIsolatedRender)
    }

    /** The isolated branch must not send a dismiss event; it is only reachable through the dialog. */
    @Test fun modalNodeKeepsItsDismissHandlerTokenForDialogHostsOnly() {
        val node = UiNode("m", "Modal", buildJsonObject {
            put("open", true)
            put("onDismiss", "h9")
        }, emptyList())
        assertEquals("h9", RenderMaps.handlerToken(node, "onDismiss"))
        assertEquals(ModalRender.Inline, modalRenderOf(node, isolated = true))
    }
}
