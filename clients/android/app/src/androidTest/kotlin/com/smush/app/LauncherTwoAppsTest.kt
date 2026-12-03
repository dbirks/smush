package com.smush.app

import android.content.Intent
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LauncherTwoAppsTest {
    @get:Rule val compose = createEmptyComposeRule()
    private lateinit var fixture: InstalledFixture
    @Before fun setUp() { fixture = InstalledFixture(); fixture.prepare() }
    @After fun tearDown() { fixture.clean() }

    @Test fun bothInstalledAppsRemainReachable() {
        fixture.install("a1")
        fixture.install("b1")
        ActivityScenario.launch<MainActivity>(Intent(fixture.context, MainActivity::class.java)).use {
            compose.waitUntil(10000) { compose.onAllNodesWithText("Test App B").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App A").assertExists()
            compose.onNodeWithText("Test App B").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithTag("increment").performClick()
            compose.waitUntil(5000) { compose.onAllNodesWithText("1").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("1").assertExists()
            compose.onNodeWithText("Menu").performClick()
            compose.onNode(hasText("Apps") and hasClickAction()).performClick()
            compose.onNodeWithText("Test App A").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("0").assertExists()
        }
    }
}
