package com.smush.app

import android.graphics.Bitmap
import android.os.Looper
import androidx.compose.material3.MaterialTheme
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.printToString
import com.smush.core.UiNode
import com.smush.core.UiTree
import java.io.ByteArrayOutputStream
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import androidx.test.ext.junit.runners.AndroidJUnit4

/**
 * NATIVE-014 on the renderer itself: an `Image` node must read its asset (release verification, disk I/O)
 * and decode the bitmap off the main thread, show a placeholder meanwhile, and render the error placeholder
 * rather than crash when the asset is absent or does not decode.
 */
@RunWith(AndroidJUnit4::class)
class ImageAssetMainThreadInstrumentedTest {
    @get:Rule val compose = createComposeRule()

    /** Where each asset callback ran: (on the main looper, thread name). */
    private val invocations = CopyOnWriteArrayList<Pair<Boolean, String>>()

    private fun png(): ByteArray {
        val bitmap = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888)
        val out = ByteArrayOutputStream()
        check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, out))
        bitmap.recycle()
        return out.toByteArray()
    }

    private fun imageNode(id: String, assetPath: String = "img/a") = UiNode(
        id, "Image",
        Json.parseToJsonElement("""{"asset":"$assetPath","accessibilityLabel":"logo","width":32,"height":32,"testId":"$id"}""") as JsonObject,
        emptyList()
    )

    private fun show(children: List<UiNode>, asset: (String) -> ByteArray?) {
        val root = UiNode("root", "Screen", Json.parseToJsonElement("""{"title":"Images"}""") as JsonObject, children)
        compose.setContent { MaterialTheme { RenderTree(UiTree(1, "instance", 1, root), asset) { _, _, _, _ -> } } }
    }

    private fun record(): Boolean {
        invocations.add(Pair(Looper.myLooper() == Looper.getMainLooper(), Thread.currentThread().name))
        return false
    }

    @Test fun assetReadsNeverRunOnTheMainThread() {
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val image = png()
        show(listOf(imageNode("pic"))) { path ->
            record()
            assertEquals("img/a", path)
            entered.countDown()
            release.await(5, TimeUnit.SECONDS)
            image
        }
        assertTrue("the renderer never started loading the asset", entered.await(5, TimeUnit.SECONDS))
        // The read is blocked on a background thread, so the UI thread is free to show the placeholder.
        // The callback can enter before the first frame is laid out and attached, so wait for the
        // placeholder to be displayed instead of asserting once; dump the tree if it never is.
        val shown = runCatching {
            compose.waitUntil(5_000) { runCatching { compose.onNodeWithTag(ImageLoadingTag).assertIsDisplayed() }.isSuccess }
        }.isSuccess
        assertTrue("placeholder never displayed while the read was blocked:\n" + compose.onRoot(useUnmergedTree = true).printToString(), shown)
        release.countDown()
        compose.waitUntil(5_000) { compose.onAllNodes(hasContentDescription("logo")).fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag(ImageLoadingTag).assertDoesNotExist()
        assertEquals(1, invocations.size)
        assertFalse("asset callback ran on the main thread: $invocations", invocations.single().first)
        assertNotEquals("main", invocations.single().second.substringBefore(" @"))
    }

    @Test fun everyImageNodeLoadsOffTheMainThread() {
        show(listOf(imageNode("one"), imageNode("two"))) { path ->
            record()
            if (path == "img/a") png() else null
        }
        compose.waitUntil(10_000) { compose.onAllNodes(hasContentDescription("logo")).fetchSemanticsNodes().size >= 2 }
        assertTrue("expected one read per Image node, got $invocations", invocations.size >= 2)
        assertFalse("an asset callback ran on the main thread: $invocations", invocations.any { it.first })
    }

    @Test fun absentAssetRendersTheErrorPlaceholderWithoutCrashing() {
        show(listOf(imageNode("pic"))) { path -> record(); null }
        compose.onNodeWithText("Image unavailable").assertIsDisplayed()
        compose.onNodeWithTag(ImageLoadingTag).assertDoesNotExist()
        assertFalse("an asset callback ran on the main thread: $invocations", invocations.any { it.first })
    }

    /** A host that hands the renderer bytes which fail verification-or-decode must not crash it. */
    @Test fun undecodableAssetRendersTheErrorPlaceholderWithoutCrashing() {
        show(listOf(imageNode("pic"))) { path -> record(); ByteArray(16) { 3 } }
        compose.onNodeWithText("Image unavailable").assertIsDisplayed()
        assertFalse("an asset callback ran on the main thread: $invocations", invocations.any { it.first })
    }
}
