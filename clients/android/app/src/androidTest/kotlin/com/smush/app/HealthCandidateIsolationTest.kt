package com.smush.app

import android.content.Intent
import android.os.SystemClock
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.isRoot
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.lifecycle.Lifecycle
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.smush.core.TreeValidator
import com.smush.core.UiNode
import com.smush.core.UiTree
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * NATIVE-003: a boot-health candidate must compose without ever becoming the screen the user is on.
 *
 * The candidate is published through `MainActivity.healthCandidateSink`, the exact lambda
 * `HostRepository.sync` receives and `BootHealth` calls for a validated `ui.commit`, so the surface
 * under test is the production one. The credentials in [InstalledFixture] point at a dead port, so
 * the resume sync that starts at `ON_RESUME` fails fast and keeps the installed release (asset
 * `recovery/a1`, the counter) active; it also clears any candidate, which is why publishing is retried
 * until the surface has composed.
 */
@RunWith(AndroidJUnit4::class)
class HealthCandidateIsolationTest {
    @get:Rule val compose = createEmptyComposeRule()
    private lateinit var fixture: InstalledFixture

    @Before fun setUp() {
        fixture = InstalledFixture()
        fixture.prepare()
        fixture.install("a1")
    }

    @After fun tearDown() { fixture.clean() }

    /** A candidate that looks like an app: heading plus a button the user must never be able to hit. */
    private fun candidateTree() = UiTree(1, "candidate-instance", 7,
        UiNode("scr", "Screen", buildJsonObject { put("title", "Candidate headline") }, listOf(
            UiNode("stack", "VStack", buildJsonObject { put("spacing", 8) }, listOf(
                UiNode("probe", "Text", buildJsonObject { put("text", CANDIDATE_TEXT); put("testId", CANDIDATE_TAG) }, emptyList()),
                UiNode("cta", "Button", buildJsonObject {
                    put("label", CANDIDATE_TEXT); put("onPress", "h1"); put("testId", CANDIDATE_TAG)
                }, emptyList())
            ))
        )))

    @Test fun activeAppStaysVisibleAndUsableWhileCandidateComposes() {
        val tree = candidateTree()
        assertTrue("candidate must be a tree BootHealth would accept", TreeValidator.validate(tree))
        val composed = AtomicInteger(0)
        ActivityScenario.launch<MainActivity>(Intent(fixture.context, MainActivity::class.java)).use { scenario ->
            compose.waitUntil(10000) { compose.onAllNodesWithText("Test App A").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App A").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("0").assertIsDisplayed()
            compose.onNodeWithText("Counter").assertIsDisplayed()

            // Let the resume sync triggered at ON_RESUME finish against the dead port first, then publish.
            compose.waitForIdle()
            SystemClock.sleep(500)
            assertTrue("candidate must compose", publishUntilComposed(scenario, tree, composed))
            assertEquals("the host must learn about composition exactly once", 1, composed.get())

            // The candidate composed (its container is there) but is not part of what is shown:
            // it is laid out outside the window and its content is absent from the semantics tree.
            val surface = compose.onNodeWithTag(MainActivity.HEALTH_CANDIDATE_TAG).fetchSemanticsNode()
            assertTrue("candidate surface must be off screen, was ${surface.boundsInWindow}",
                surface.boundsInWindow.bottom <= 0f)
            compose.onNodeWithText(CANDIDATE_TEXT).assertDoesNotExist()
            compose.onNodeWithTag(CANDIDATE_TAG).assertDoesNotExist()
            assertEquals("candidate content must stay out of the semantics tree",
                0, compose.onAllNodesWithText(CANDIDATE_TEXT).fetchSemanticsNodes().size)
            assertFalse("surface must expose no text", surface.config.contains(SemanticsProperties.Text))
            assertFalse("surface must expose no content description",
                surface.config.contains(SemanticsProperties.ContentDescription))
            assertFalse("the isolated surface must expose no click action",
                surface.config.contains(SemanticsActions.OnClick))

            // The active app is still on screen and still takes input while the candidate composes.
            compose.onNodeWithText("0").assertIsDisplayed()
            compose.onNodeWithTag("increment").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("1").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("1").assertIsDisplayed()
            assertEquals(1, composed.get())

            // A second resume sync (still failing, so no promotion) must discard the candidate and
            // leave the running app untouched: same instance, same count, still interactive.
            scenario.moveToState(Lifecycle.State.STARTED)
            scenario.moveToState(Lifecycle.State.RESUMED)
            compose.waitUntil(10000) { compose.onAllNodesWithTag(MainActivity.HEALTH_CANDIDATE_TAG).fetchSemanticsNodes().isEmpty() }
            compose.onNodeWithText("1").assertIsDisplayed()
            compose.onNodeWithText("Test App A").assertDoesNotExist()
            compose.onNodeWithTag("increment").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("2").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("2").assertIsDisplayed()
            assertEquals("a discarded candidate must never complete", 1, composed.get())
        }
    }

    /**
     * NATIVE-003: the same candidate with an open `Modal`. `Dialog` opens its own window, so rendering it
     * that way here would put a real, touchable dialog over the running app, outside the off-screen,
     * alpha-0, semantics-cleared, input-consuming container. The renderer must compose it inline instead.
     */
    private fun modalCandidateTree() = UiTree(1, "candidate-modal-instance", 7,
        UiNode("scr", "Screen", buildJsonObject { put("title", "Candidate headline") }, listOf(
            UiNode("stack", "VStack", buildJsonObject { put("spacing", 8) }, listOf(
                UiNode("probe", "Text", buildJsonObject { put("text", CANDIDATE_TEXT); put("testId", CANDIDATE_TAG) }, emptyList()),
                UiNode("modal", "Modal", buildJsonObject {
                    put("open", true); put("title", MODAL_TITLE); put("onDismiss", "h1")
                }, listOf(
                    UiNode("body", "Text", buildJsonObject { put("text", MODAL_BODY) }, emptyList()),
                    UiNode("cta", "Button", buildJsonObject {
                        put("label", MODAL_BODY); put("onPress", "h2")
                    }, emptyList())
                ))
            ))
        )))

    @Test fun openModalInCandidateNeverOpensAWindowsOverTheActiveApp() {
        val tree = modalCandidateTree()
        assertTrue("candidate must be a tree BootHealth would accept", TreeValidator.validate(tree))
        val composed = AtomicInteger(0)
        ActivityScenario.launch<MainActivity>(Intent(fixture.context, MainActivity::class.java)).use { scenario ->
            compose.waitUntil(10000) { compose.onAllNodesWithText("Test App A").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App A").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("0").assertIsDisplayed()

            compose.waitForIdle()
            SystemClock.sleep(500)
            assertTrue("candidate with a modal must compose", publishUntilComposed(scenario, tree, composed))
            assertEquals("the host must learn about composition exactly once", 1, composed.get())

            // No dialog window anywhere: a `Dialog` adds its own compose root, so the rule must still see
            // exactly one. The unmerged tree keeps nodes below `clearAndSetSemantics` (only the merged tree
            // drops them), so the inline modal's text may appear there, but only inside the off-screen
            // candidate surface. Poll across idle cycles in case a window is added late.
            repeat(5) {
                compose.waitForIdle()
                SystemClock.sleep(100)
                val roots = compose.onAllNodes(isRoot(), useUnmergedTree = true).fetchSemanticsNodes()
                assertEquals("an open modal in a candidate must not open a window root", 1, roots.size)
                for (text in listOf(MODAL_TITLE, MODAL_BODY)) {
                    compose.onAllNodesWithText(text, useUnmergedTree = true).fetchSemanticsNodes().forEach {
                        assertTrue("'$text' must stay inside the off-screen candidate, was ${it.boundsInWindow}",
                            it.boundsInWindow.bottom <= 0f)
                    }
                }
                compose.onNodeWithText(MODAL_TITLE).assertDoesNotExist()
                compose.onNodeWithText(MODAL_BODY).assertDoesNotExist()
                compose.onNodeWithTag(CANDIDATE_TAG).assertDoesNotExist()
                assertEquals("candidate content must stay out of the semantics tree",
                    0, compose.onAllNodesWithText(CANDIDATE_TEXT).fetchSemanticsNodes().size)
            }

            // The candidate still composed inside the isolated container, and that container is still off screen.
            val surface = compose.onNodeWithTag(MainActivity.HEALTH_CANDIDATE_TAG).fetchSemanticsNode()
            assertTrue("candidate surface must be off screen, was ${surface.boundsInWindow}",
                surface.boundsInWindow.bottom <= 0f)

            // The active app is neither covered nor blocked: it is drawn and still takes input.
            compose.onNodeWithText("0").assertIsDisplayed()
            compose.onNodeWithText("Counter").assertIsDisplayed()
            compose.onNodeWithTag("increment").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("1").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("1").assertIsDisplayed()
            assertEquals(1, composed.get())
        }
    }

    /**
     * Publishes through the production sink until one candidate has composed. Publishing is retried
     * because the resume sync clears the slot when it finishes, and that background failure can land
     * between publishing and composition; a publish that is cleared before composing never fires the
     * callback, so at most one publish can ever report composed here.
     */
    private fun publishUntilComposed(scenario: ActivityScenario<MainActivity>, tree: UiTree, composed: AtomicInteger): Boolean {
        repeat(10) {
            scenario.onActivity { it.healthCandidateSink(tree) { composed.incrementAndGet() } }
            compose.waitForIdle()
            SystemClock.sleep(150)
            if (composed.get() > 0) return true
        }
        return false
    }

    private companion object {
        const val CANDIDATE_TEXT = "CANDIDATE MUST NOT BE VISIBLE"
        const val CANDIDATE_TAG = "candidate-must-not-be-tappable"
        const val MODAL_TITLE = "CANDIDATE MODAL TITLE"
        const val MODAL_BODY = "CANDIDATE MODAL MUST NOT BE TOUCHABLE"
    }
}
