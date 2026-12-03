package com.smush.app

import androidx.compose.material3.MaterialTheme
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.assertCountEquals
import com.smush.core.UiNode
import com.smush.core.UiTree
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import androidx.test.ext.junit.runners.AndroidJUnit4

/**
 * NATIVE-014 rendering parity: screen title, style props, control states and
 * the fatal-error screen as actually composed by the host renderer.
 */
@RunWith(AndroidJUnit4::class)
class RendererComposeTest {
    @get:Rule val compose = createComposeRule()

    private fun tree(root: UiNode) = UiTree(1, "instance", 1, root)

    private fun node(id: String, type: String, props: String, children: List<UiNode> = emptyList()) =
        UiNode(id, type, Json.parseToJsonElement(props) as JsonObject, children)

    private fun show(uiTree: UiTree) {
        compose.setContent { MaterialTheme { RenderTree(uiTree) { _, _, _, _ -> } } }
    }

    @Test fun screenTitleRendersAboveContent() {
        show(
            tree(
                node(
                    "root", "Screen", """{"title":"Inbox"}""",
                    listOf(node("body", "Text", """{"text":"Messages"}"""))
                )
            )
        )
        compose.onNodeWithText("Inbox").assertIsDisplayed()
        compose.onNodeWithText("Messages").assertIsDisplayed()
    }

    @Test fun hiddenNodeIsNotComposed() {
        show(
            tree(
                node(
                    "root", "Screen", """{"title":"Feed"}""",
                    listOf(node("gone", "Text", """{"text":"secret","hidden":true}"""))
                )
            )
        )
        compose.onNodeWithText("secret").assertDoesNotExist()
    }

    @Test fun styledTextNodesRenderWithTheirTextAndTag() {
        show(
            tree(
                node(
                    "root", "Screen", """{"title":"Styles"}""",
                    listOf(
                        node("cap", "Text", """{"text":"caption text","testId":"cap","style":{"fontSize":"caption"}}"""),
                        node(
                            "big", "Text",
                            """{"text":"title text","testId":"big","lineLimit":1,"style":{"fontSize":"largeTitle","fontWeight":"bold","textAlign":"center","color":"#112233"}}"""
                        )
                    )
                )
            )
        )
        compose.onNodeWithTag("cap").assertIsDisplayed().assertTextEquals("caption text")
        compose.onNodeWithTag("big").assertIsDisplayed().assertTextEquals("title text")
    }

    @Test fun buttonDisabledAndMissingHandlerStatesAreApplied() {
        var presses = 0
        compose.setContent {
            MaterialTheme {
                RenderTree(
                    tree(
                        node(
                            "root", "Screen", "{}",
                            listOf(
                                node("off", "Button", """{"label":"Off","disabled":true,"onPress":"h1","testId":"off"}"""),
                                node("na", "Button", """{"label":"No handler","testId":"na"}"""),
                                node("go", "Button", """{"label":"Go","onPress":"h2","testId":"go"}""")
                            )
                        )
                    )
                ) { _, _, _, _ -> presses++ }
            }
        }
        compose.onNodeWithTag("off").assertIsNotEnabled()
        compose.onNodeWithTag("na").assertIsNotEnabled()
        compose.onNodeWithTag("go").assertIsEnabled().performClick()
        assertEquals(1, presses)
    }

    @Test fun destructiveButtonRoleStillRendersAndFires() {
        var presses = 0
        compose.setContent {
            MaterialTheme {
                RenderTree(
                    tree(node("root", "Button", """{"label":"Delete","role":"destructive","onPress":"h1","testId":"del"}"""))
                ) { _, _, _, _ -> presses++ }
            }
        }
        compose.onNodeWithTag("del").performClick()
        assertEquals(1, presses)
    }

    @Test fun textInputHonoursMaxLength() {
        var last: String? = null
        compose.setContent {
            MaterialTheme {
                RenderTree(
                    tree(node("root", "TextInput", """{"value":"","maxLength":3,"multiline":true,"testId":"in","onChange":"h1"}"""))
                ) { _, _, _, payload -> last = payload?.get("value")?.jsonPrimitive?.contentOrNull }
            }
        }
        compose.onNodeWithTag("in").performTextInput("abcdef")
        assertEquals("abc", last)
    }

    @Test fun iconNodeDrawsMappedIconInsteadOfRawName() {
        show(tree(node("root", "Screen", "{}", listOf(node("i", "Icon", """{"name":"check","testId":"i"}""")))))
        compose.onAllNodes(hasContentDescription("check")).assertCountEquals(1)
        compose.onNodeWithText("check").assertDoesNotExist()
    }

    @Test fun fatalErrorViewShowsMessageWithRetryAndBack() {
        var retried = 0
        var backed = 0
        compose.setContent {
            MaterialTheme {
                FatalErrorView(message = "guest threw: boom", onRetry = { retried++ }, onBack = { backed++ })
            }
        }
        compose.onNodeWithText("guest threw: boom").assertIsDisplayed()
        compose.onNodeWithTag("smush.retry").performClick()
        compose.onNodeWithTag("smush.back").performClick()
        assertEquals(1, retried)
        assertEquals(1, backed)
    }

    @Test fun fatalErrorViewWithoutRetryStillOffersBack() {
        var backed = 0
        compose.setContent {
            MaterialTheme { FatalErrorView(message = "no retry here", onBack = { backed++ }) }
        }
        compose.onNodeWithTag("smush.retry").assertDoesNotExist()
        compose.onNodeWithTag("smush.back").performClick()
        assertEquals(1, backed)
    }
}
