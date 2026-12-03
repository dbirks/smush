package com.smush.app

import android.content.Intent
import android.graphics.Bitmap
import android.os.SystemClock
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File

@RunWith(AndroidJUnit4::class)
class ShellTest {
    @get:Rule val compose = createEmptyComposeRule()
    @Test fun counter() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        ActivityScenario.launch<MainActivity>(Intent(context, MainActivity::class.java).putExtra("smush.demo", "counter")).use {
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("0").assertExists()
            captureScreenshot("android-counter-initial")

            compose.onNodeWithTag("increment").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("1").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("1").assertExists()
            captureScreenshot("android-counter-incremented")

            compose.onNodeWithText("Menu").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("Safe mode").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Safe mode").assertExists()
            captureScreenshot("android-trusted-menu")
        }
    }
    @Test fun safeMode() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        ActivityScenario.launch<MainActivity>(Intent(context, MainActivity::class.java).putExtra("smush.safeMode", true)).use {
            compose.waitUntil(10000) { compose.onAllNodesWithText("No installed apps").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("No installed apps").assertExists()
            captureScreenshot("android-safe-mode")
        }
    }

    private fun captureScreenshot(name: String) {
        compose.waitForIdle()
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        instrumentation.waitForIdleSync()
        SystemClock.sleep(150)
        val dir = File(instrumentation.targetContext.getExternalFilesDir(null), "screenshots").apply { mkdirs() }
        var bitmap = instrumentation.uiAutomation.takeScreenshot()
        if (bitmap == null) {
            SystemClock.sleep(250)
            bitmap = instrumentation.uiAutomation.takeScreenshot()
        }
        checkNotNull(bitmap) { "Failed to capture screenshot $name" }
        val outFile = File(dir, "$name.png")
        try {
            outFile.outputStream().use { out ->
                check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)) { "Failed to write screenshot $name" }
            }
        } finally {
            bitmap.recycle()
        }
        assertTrue("Screenshot $name should be non-empty", outFile.exists() && outFile.length() > 0)
    }
}
