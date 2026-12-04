package com.smush.app

import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color as AndroidColor
import android.graphics.Rect
import android.os.Build
import android.os.SystemClock
import android.view.Window
import androidx.activity.compose.setContent
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.MaterialTheme
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.boundsInWindow
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.lifecycle.Lifecycle
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.DebugCommandEnvelope
import com.smush.core.DebugCommandException
import com.smush.core.DebugErrorCode
import com.smush.core.DebugProtocol
import com.smush.core.DebugSessionClient
import com.smush.core.UiNode
import com.smush.core.UiTree
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.abs
import kotlin.math.roundToInt
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class DebugSessionInstrumentedTest {
    @get:Rule val compose = createEmptyComposeRule()

    private lateinit var context: Context
    private lateinit var credentials: CredentialStore
    private var previousCredentials: String? = null

    @Before
    fun setUp() {
        context = InstrumentationRegistry.getInstrumentation().targetContext
        credentials = CredentialStore(context)
        previousCredentials = credentials.read()
        SharedPrefsRemoteDebuggingStore(context).clearAll()
    }

    @After
    fun tearDown() {
        SharedPrefsRemoteDebuggingStore(context).clearAll()
        val prev = previousCredentials
        if (prev == null) credentials.wipe() else credentials.write(prev)
    }

    private fun seedPairedCredentials() {
        credentials.write(
            """{"server":"https://127.0.0.1:9","serverId":"srv-test","credentials":{"accessToken":"fake-access","refreshToken":"fake-refresh","deviceId":"dev-1","serverId":"srv-test","trustRoot":[{"keyId":"k1","publicKey":"1CZt8pXs7SneIcj8CiumMUBiQjjRZSLscdpZfOfGHbw=","status":"active"}]}}""",
        )
    }

    @Test
    fun windowCaptureRefusesMissingSurfaceBounds() {
        ActivityScenario.launch<MainActivity>(Intent(context, MainActivity::class.java)).use { scenario ->
            val capture = AtomicReference<WindowScreenshotCapture>()
            scenario.onActivity { activity ->
                capture.set(WindowScreenshotCapture({ activity }, { null }))
            }
            try {
                capture.get().capture()
                fail("Expected missing bounds to be refused")
            } catch (error: DebugCommandException) {
                assertEquals(DebugErrorCode.UNAVAILABLE, error.code)
                assertEquals(0, capture.get().bitmapAllocations.get())
            }
        }
    }

    // 11. windowCaptureProducesPngOfAppSurface
    @Test
    fun windowCaptureProducesPngOfAppSurface() {
        val intent = Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")
        ActivityScenario.launch<MainActivity>(intent).use { scenario ->
            compose.waitUntil(10_000) {
                compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty()
            }
            compose.waitForIdle()
            val instrumentation = InstrumentationRegistry.getInstrumentation()
            instrumentation.waitForIdleSync()
            SystemClock.sleep(150)

            val captureRef = AtomicReference<WindowScreenshotCapture>()
            val windowRef = AtomicReference<Window>()
            scenario.onActivity { activity ->
                captureRef.set(activity.screenshotCapture)
                windowRef.set(activity.window)
            }
            val capture = captureRef.get()
            val window = windowRef.get()

            val rendered = capture.capture()
            assertTrue(rendered.pngBytes.size > DebugProtocol.PNG_MAGIC.size)
            assertTrue(rendered.pngBytes.size <= DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES)
            assertArrayEquals(DebugProtocol.PNG_MAGIC, rendered.pngBytes.copyOfRange(0, 8))

            val srcRect = capture.lastCaptureRect.get()
            assertNotNull(srcRect)
            assertEquals(srcRect!!.width(), rendered.width)
            assertEquals(srcRect.height(), rendered.height)

            val capturedBitmap = BitmapFactory.decodeByteArray(rendered.pngBytes, 0, rendered.pngBytes.size)
                ?: error("Failed to decode captured PNG")
            val harnessBitmap = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                instrumentation.uiAutomation.takeScreenshot(window)
            } else {
                instrumentation.uiAutomation.takeScreenshot()
            } ?: error("Failed to capture harness screenshot")

            try {
                assertEquals(srcRect.width(), capturedBitmap.width)
                assertEquals(srcRect.height(), capturedBitmap.height)

                val distinctColors = mutableSetOf<Int>()
                var nonBlack = false
                val stepX = (capturedBitmap.width / 16).coerceAtLeast(1)
                val stepY = (capturedBitmap.height / 16).coerceAtLeast(1)
                for (y in 0 until capturedBitmap.height step stepY) {
                    for (x in 0 until capturedBitmap.width step stepX) {
                        val px = capturedBitmap.getPixel(x, y)
                        distinctColors.add(px)
                        if (px != AndroidColor.BLACK) nonBlack = true
                    }
                }
                assertTrue("Captured surface must not be uniform", distinctColors.size > 1)
                assertTrue("Captured surface must not be all-opaque-black", nonBlack)

                // Compare against cropped UiAutomation screenshot of the same rect.
                val cropRect = Rect(
                    srcRect.left.coerceIn(0, harnessBitmap.width - 1),
                    srcRect.top.coerceIn(0, harnessBitmap.height - 1),
                    srcRect.right.coerceIn(1, harnessBitmap.width),
                    srcRect.bottom.coerceIn(1, harnessBitmap.height),
                )
                val w = minOf(capturedBitmap.width, cropRect.width())
                val h = minOf(capturedBitmap.height, cropRect.height())
                assertTrue(w > 0 && h > 0)

                var totalDiff = 0L
                var samples = 0L
                for (y in 0 until h step 4) {
                    for (x in 0 until w step 4) {
                        val a = capturedBitmap.getPixel(x, y)
                        val b = harnessBitmap.getPixel(cropRect.left + x, cropRect.top + y)
                        totalDiff += abs(AndroidColor.red(a) - AndroidColor.red(b))
                        totalDiff += abs(AndroidColor.green(a) - AndroidColor.green(b))
                        totalDiff += abs(AndroidColor.blue(a) - AndroidColor.blue(b))
                        samples += 3L
                    }
                }
                val meanDiff = totalDiff.toDouble() / samples.toDouble()
                assertTrue("Expected mean channel diff <= 15.0, was $meanDiff", meanDiff <= 15.0)
            } finally {
                capturedBitmap.recycle()
                harnessBitmap.recycle()
            }
        }
    }

    // 12. windowCaptureRefusedWhileBackgrounded
    @Test
    fun windowCaptureRefusedWhileBackgrounded() {
        val intent = Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")
        ActivityScenario.launch<MainActivity>(intent).use { scenario ->
            compose.waitUntil(10_000) {
                compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty()
            }
            val captureRef = AtomicReference<WindowScreenshotCapture>()
            scenario.onActivity { captureRef.set(it.screenshotCapture) }
            val capture = captureRef.get()
            val allocsBefore = capture.bitmapAllocations.get()

            scenario.moveToState(Lifecycle.State.STARTED)

            try {
                capture.capture()
                fail("Expected UNAVAILABLE when backgrounded")
            } catch (e: DebugCommandException) {
                assertEquals(DebugErrorCode.UNAVAILABLE, e.code)
            }
            assertEquals(allocsBefore, capture.bitmapAllocations.get())
        }
    }

    // 13. modalIsNotInActivityWindowCapture
    @Test
    fun modalIsNotInActivityWindowCapture() {
        val intent = Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")
        ActivityScenario.launch<MainActivity>(intent).use { scenario ->
            compose.waitUntil(10_000) {
                compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty()
            }
            val modalTree = UiTree(
                protocol = 1,
                instanceId = "modal-inst",
                revision = 1L,
                root = UiNode(
                    id = "scr",
                    type = "Screen",
                    props = buildJsonObject { put("title", "") },
                    children = listOf(
                        UiNode(
                            id = "dlg",
                            type = "Modal",
                            props = buildJsonObject {
                                put("open", true)
                                put("title", "Dialog Window")
                            },
                            children = listOf(
                                UiNode(
                                    id = "dlg-box",
                                    type = "VStack",
                                    props = buildJsonObject {
                                        put(
                                            "style",
                                            buildJsonObject {
                                                put("background", "#00FF00")
                                                put("padding", 48)
                                            },
                                        )
                                    },
                                    children = listOf(
                                        UiNode(
                                            id = "dlg-txt",
                                            type = "Text",
                                            props = buildJsonObject { put("text", "Modal Body") },
                                            children = emptyList(),
                                        ),
                                    ),
                                ),
                            ),
                        ),
                    ),
                ),
            )

            val captureRef = AtomicReference<WindowScreenshotCapture>()
            scenario.onActivity { activity ->
                captureRef.set(activity.screenshotCapture)
                activity.setContent {
                    MaterialTheme {
                        Box(
                            Modifier
                                .fillMaxSize()
                                .background(Color(0xFF0000FF))
                                .onGloballyPositioned { coords ->
                                    val b = coords.boundsInWindow()
                                    DebugTargets.surfaceRectInWindow = Rect(
                                        b.left.roundToInt(),
                                        b.top.roundToInt(),
                                        b.right.roundToInt(),
                                        b.bottom.roundToInt(),
                                    )
                                },
                        ) {
                            RenderTree(modalTree) { _, _, _, _ -> }
                        }
                    }
                }
            }

            compose.waitUntil(10_000) {
                compose.onAllNodesWithText("Modal Body").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithText("Modal Body").assertIsDisplayed()
            val instrumentation = InstrumentationRegistry.getInstrumentation()
            instrumentation.waitForIdleSync()
            SystemClock.sleep(150)

            val rendered = captureRef.get().capture()
            val activityBitmap = BitmapFactory.decodeByteArray(rendered.pngBytes, 0, rendered.pngBytes.size)
                ?: error("Failed to decode activity window screenshot")
            val displayBitmap = instrumentation.uiAutomation.takeScreenshot()
                ?: error("Failed to capture display screenshot")
            try {
                // Activity window center stays pure blue (#0000FF): the Modal Dialog is in its own window.
                val centerPx = activityBitmap.getPixel(activityBitmap.width / 2, activityBitmap.height / 2)
                assertTrue(
                    "Expected activity window pixel to be blue (modal excluded), got #${Integer.toHexString(centerPx)}",
                    AndroidColor.blue(centerPx) > 200 && AndroidColor.green(centerPx) < 40,
                )

                // Whole-display screenshot sees the green modal surface on screen.
                var sawGreenDialog = false
                for (y in 0 until displayBitmap.height step 8) {
                    for (x in 0 until displayBitmap.width step 8) {
                        val px = displayBitmap.getPixel(x, y)
                        if (AndroidColor.green(px) > 200 && AndroidColor.blue(px) < 40 && AndroidColor.red(px) < 40) {
                            sawGreenDialog = true
                            break
                        }
                    }
                    if (sawGreenDialog) break
                }
                assertTrue("Whole-display screenshot should show the open Modal dialog", sawGreenDialog)
            } finally {
                activityBitmap.recycle()
                displayBitmap.recycle()
            }
        }
    }

    // 14. sessionIndicatorAndToggleAreVisibleAndRevocable
    @Test
    fun sessionIndicatorAndToggleAreVisibleAndRevocable() {
        seedPairedCredentials()
        val intent = Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")
        ActivityScenario.launch<MainActivity>(intent).use {
            compose.waitUntil(10_000) {
                compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("debug-session-active").assertDoesNotExist()

            compose.onNodeWithText("Menu").performClick()
            compose.waitUntil(5_000) {
                compose.onAllNodesWithTag("menu-remote-debugging").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("menu-remote-debugging").assertIsEnabled().performClick()

            compose.waitUntil(5_000) {
                compose.onAllNodesWithTag("debug-session-active").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("debug-session-active").assertIsDisplayed()

            // Toggle back off revokes the active session and hides the indicator.
            compose.onNodeWithText("Menu").performClick()
            compose.waitUntil(5_000) {
                compose.onAllNodesWithTag("menu-remote-debugging").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("menu-remote-debugging").performClick()
            compose.waitUntil(5_000) {
                compose.onAllNodesWithTag("debug-session-active").fetchSemanticsNodes().isEmpty()
            }
            compose.onNodeWithTag("debug-session-active").assertDoesNotExist()
        }

        // Safe Mode suppresses active sessions and disables the toggle even if preference is saved.
        val store = SharedPrefsRemoteDebuggingStore(context)
        val session = CredentialDebugSessionStore(context).load()!!
        store.setEnabled(true, DebugSessionClient.serverKey(session))

        val safeIntent = Intent(context, MainActivity::class.java).putExtra("smush.safeMode", true)
        ActivityScenario.launch<MainActivity>(safeIntent).use {
            compose.waitUntil(10_000) {
                compose.onAllNodesWithText("No installed apps").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("debug-session-active").assertDoesNotExist()

            compose.onNodeWithText("Menu").performClick()
            compose.waitUntil(5_000) {
                compose.onAllNodesWithTag("menu-remote-debugging").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithTag("menu-remote-debugging").assertIsNotEnabled()
        }
    }

    // 15. crossAppAndStaleRefHoldOnDevice
    @Test
    fun crossAppAndStaleRefHoldOnDevice() {
        val intent = Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")
        ActivityScenario.launch<MainActivity>(intent).use { scenario ->
            compose.waitUntil(10_000) {
                compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithText("0").assertIsDisplayed()

            val clientRef = AtomicReference<DebugSessionClient>()
            scenario.onActivity { clientRef.set(it.debugSessionClient) }
            val client = clientRef.get()

            val snap = client.execute(DebugCommandEnvelope("ondev-snap", "sess-dev", "snapshot"))
            assertTrue(snap.ok)
            val incRef = snap.result!!.jsonObject.getValue("elements").jsonArray
                .first { it.jsonObject["testId"]?.jsonPrimitive?.content == "increment" }
                .jsonObject.getValue("ref").jsonPrimitive.content

            val crossApp = client.execute(
                DebugCommandEnvelope(
                    "ondev-cross",
                    "sess-dev",
                    "snapshot",
                    buildJsonObject { put("appId", "dev.smush.other") },
                ),
            )
            assertFalse(crossApp.ok)
            assertEquals(DebugErrorCode.DENIED, crossApp.error?.code)

            val tap = client.execute(
                DebugCommandEnvelope("ondev-tap", "sess-dev", "tap", buildJsonObject { put("ref", incRef) }),
            )
            assertTrue(tap.ok)

            compose.waitUntil(5_000) {
                compose.onAllNodesWithText("1").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithText("1").assertIsDisplayed()

            val stale = client.execute(
                DebugCommandEnvelope("ondev-stale", "sess-dev", "tap", buildJsonObject { put("ref", incRef) }),
            )
            assertFalse(stale.ok)
            assertEquals(DebugErrorCode.STALE_REVISION, stale.error?.code)
        }
    }
}
