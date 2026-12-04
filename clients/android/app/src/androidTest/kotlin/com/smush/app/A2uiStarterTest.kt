package com.smush.app

import android.os.Handler
import android.os.Looper
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.TreeValidator
import com.smush.core.UiEvent
import com.smush.core.UiNode
import com.smush.core.UiTree
import com.smush.quickjs.QuickJsEngine
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * AC-24 on a real Android host: the a2ui starter bundle boots in the app's QuickJS engine and
 * renders through the production Compose renderer.
 *
 * `assets/a2ui/bundle.js` is the `smush build --target android` output for `examples/a2ui`
 * (built and diffed by `scripts/regen-a2ui-android-fixture.sh`), so this is the same byte stream a
 * device boots, not a hand-written stand-in. The starter declares `capabilities = []`, and every
 * guest message is recorded at the host's own routing seam: one `bridge.request` fails AC-24,
 * which asks for the supported subset "without widening privileges".
 *
 * The assistant's payload is `examples/a2ui/fixtures/agent-ui.json`, inlined into the bundle by the
 * build. `@smush/testing`'s mock host covers the same starter in `examples/a2ui/tests`; this is the
 * Android half of AC-24 and runs on the CI emulator only.
 */
@RunWith(AndroidJUnit4::class)
class A2uiStarterTest {
    @get:Rule
    val compose = createComposeRule()

    /** What the renderer shows; swapped on every accepted commit, as [MainActivity] does. */
    private val shown = mutableStateOf<UiTree?>(null)

    private val main = Handler(Looper.getMainLooper())
    private val latest = AtomicReference<UiTree?>()
    private val posted = CopyOnWriteArrayList<String>()
    private val bridgeRequests = CopyOnWriteArrayList<String>()
    private val acceptedCommits = AtomicInteger()
    private val rejectedCommit = AtomicReference<String?>()
    private val guestFatal = AtomicReference<String?>()

    /** Boot the committed bundle the way the host does: startup slice, eval, start, restore slice. */
    private fun startGuest(): QuickJsEngine {
        val source = InstrumentationRegistry.getInstrumentation().context.assets
            .open(ASSET).bufferedReader().use { it.readText() }
        val engine = QuickJsEngine { message -> route(message) }
        engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS).join()
        engine.eval(source).join()
        engine.start().join()
        engine.setSliceMs(0).join()
        return engine
    }

    /**
     * Host routing, mirroring `MainActivity.RunningApp`: bridge requests go to the dispatcher seam,
     * commits are validated before they reach the renderer, a fatal fails the app. No `HostBridge`
     * is constructed at all — the starter declares no capabilities, so touching that seam is itself
     * the thing AC-24 forbids, and [bridgeRequests] is the count of times it happened.
     */
    private fun route(message: String) {
        posted.add(message)
        val obj = runCatching { Json.parseToJsonElement(message).jsonObject }.getOrNull()
        when (obj?.get("type")?.jsonPrimitive?.contentOrNull) {
            "bridge.request" -> bridgeRequests.add(message)
            "fatal" -> guestFatal.set(obj["message"]?.jsonPrimitive?.contentOrNull ?: "fatal without a message")
            "ui.commit" -> {
                val tree = runCatching { decodeUiCommit(obj) }.getOrNull()
                    ?.takeIf { TreeValidator.validate(it) }
                if (tree == null) rejectedCommit.set("ui.commit rejected by the decoder or TreeValidator")
                else {
                    latest.set(tree)
                    acceptedCommits.incrementAndGet()
                    main.post { shown.value = tree }
                }
            }
            else -> Unit // `ready` and `log` stay in [posted] and are asserted by content
        }
    }

    /** Wait for `wanted` accepted commits, then let the recomposition land. */
    private fun awaitCommits(wanted: Int): UiTree {
        val deadline = System.currentTimeMillis() + COMMIT_TIMEOUT_MS
        while (acceptedCommits.get() < wanted) {
            rejectedCommit.get()?.let { fail("the guest tree was rejected: $it") }
            guestFatal.get()?.let { fail("the guest reported a fatal: $it") }
            if (System.currentTimeMillis() > deadline) {
                fail("no ui.commit within ${COMMIT_TIMEOUT_MS}ms; posted ${types()}")
            }
            Thread.sleep(20)
        }
        assertNull(rejectedCommit.get())
        compose.waitForIdle()
        return requireNotNull(latest.get()) { "an accepted commit carried no tree" }
    }

    private fun types() = posted.mapNotNull {
        runCatching { Json.parseToJsonElement(it).jsonObject["type"]?.jsonPrimitive?.contentOrNull }.getOrNull()
    }

    private fun show(engine: QuickJsEngine) = compose.setContent {
        MaterialTheme {
            shown.value?.let { tree ->
                RenderTree(tree) { node, type, handler, payload -> send(engine, tree, node, type, handler, payload) }
            }
        }
    }

    /** Hand one renderer event back to the guest; never blocks the UI thread on the engine. */
    private fun send(engine: QuickJsEngine, tree: UiTree, node: UiNode, type: String, handler: String, payload: JsonObject?) {
        engine.deliver(encodeUiEvent(UiEvent(tree.instanceId, tree.revision, node.id, type, handler, payload)).toString())
    }

    @Test
    fun agentChosenLayoutRendersThroughTheRealRenderer() {
        val engine = startGuest()
        try {
            val tree = awaitCommits(1)
            assertNull(guestFatal.get())
            show(engine)

            // (a) The supported subset the assistant asked for, as actually composed on screen.
            compose.onNodeWithTag("prompt").assertIsDisplayed()
                .assertTextEquals("Pick the next thing to do, then press Submit.")
            compose.onNodeWithTag("answer-label").assertIsDisplayed().assertTextEquals("Your answer")
            compose.onNodeWithTag("answer-field").assertIsDisplayed().assertIsEnabled()
            compose.onNodeWithTag("submit-button").assertIsDisplayed().assertIsEnabled()
            compose.onNodeWithText("Submit").assertIsDisplayed()
            compose.onNodeWithTag("echo").assertExists().assertTextEquals("Nothing submitted yet.")
            compose.onNodeWithTag("topics").assertExists()
            compose.onNodeWithText("Water the plants").assertExists()
            compose.onNodeWithTag("screen").assertExists()

            // The payload's data model reached the widgets the assistant chose for it.
            assertEquals("One line", node(tree, "answer-field").props["placeholder"]?.jsonPrimitive?.contentOrNull)
            assertEquals(3, node(tree, "topics").children.size)
        } finally {
            engine.close()
        }
    }

    @Test
    fun unsupportedComponentBecomesAnExplicitPlaceholder() {
        val engine = startGuest()
        try {
            val tree = awaitCommits(1)
            show(engine)

            // (b) The assistant asked for a `Tabs` component; the starter names the refusal on screen
            // instead of quietly dropping it (examples/a2ui/src/a2ui.ts, rule 3).
            compose.onNodeWithTag("about-tabs").assertExists()
                .assertTextEquals("Unsupported component: Tabs")

            // It is the only refusal, and nothing of the unsupported subtree was rendered.
            assertEquals(listOf("Unsupported component: Tabs"), texts(tree).filter { it.startsWith("Unsupported component: ") })
            compose.onNodeWithText("Your text stays in this app's memory.").assertDoesNotExist()
        } finally {
            engine.close()
        }
    }

    @Test
    fun guestAsksTheBridgeForNothingAtAll() {
        val engine = startGuest()
        try {
            awaitCommits(1)
            assertNull(guestFatal.get())
            // (c) Zero bridge requests: the dispatcher seam never saw one.
            assertEquals("the a2ui starter must request no capability", emptyList<String>(), bridgeRequests)
            assertTrue("expected ready and ui.commit, posted ${types()}", types().containsAll(listOf("ready", "ui.commit")))
            assertTrue("unexpected guest messages ${types() - ALLOWED_GUEST_MESSAGES}",
                (types() - ALLOWED_GUEST_MESSAGES).isEmpty())
        } finally {
            engine.close()
        }
    }

    @Test
    fun theAgentsOnlyActionRunsInsideTheGuest() {
        val engine = startGuest()
        try {
            awaitCommits(1)
            show(engine)
            // The payload's single action is `submit`, which the app implements in local memory.
            compose.onNodeWithTag("submit-button").performClick()
            val second = awaitCommits(2)
            assertEquals("the re-render is the next revision", 2L, second.revision)
            compose.onNodeWithText("Nothing to submit.").assertExists()
            assertEquals("an agent-supplied action must not widen privileges", emptyList<String>(), bridgeRequests)
        } finally {
            engine.close()
        }
    }

    companion object {
        /** Built from examples/a2ui by scripts/regen-a2ui-android-fixture.sh; never edit by hand. */
        private const val ASSET = "a2ui/bundle.js"
        private const val COMMIT_TIMEOUT_MS = 20_000L

        /** Everything the starter is allowed to post: no bridge traffic, ever. */
        private val ALLOWED_GUEST_MESSAGES = setOf("ready", "ui.commit", "log")

        private fun UiNode.flatten(): List<UiNode> = listOf(this) + children.flatMap { it.flatten() }

        private fun node(tree: UiTree, testId: String): UiNode =
            tree.root.flatten().firstOrNull { it.props["testId"]?.jsonPrimitive?.contentOrNull == testId }
                ?: error("no committed node with testId $testId")

        private fun texts(tree: UiTree): List<String> =
            tree.root.flatten().filter { it.type == "Text" }
                .map { it.props["text"]?.jsonPrimitive?.contentOrNull ?: "" }
    }
}
