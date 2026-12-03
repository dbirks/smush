package com.smush.app

import android.content.Context
import android.content.Intent
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.ReleaseCache
import com.smush.core.ReleaseVerifier
import com.smush.core.SignedRelease
import java.security.MessageDigest
import java.util.Base64
import kotlinx.serialization.json.Json
import org.junit.After
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LauncherCrashRecoveryTest {
    @get:Rule val compose = createEmptyComposeRule()
    private val fixture = InstalledFixture()
    private val context get() = fixture.context
    private val assets get() = InstrumentationRegistry.getInstrumentation().context.assets
    private val id = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
    private val root get() = context.filesDir.toPath().resolve("releases").resolve(
        MessageDigest.getInstance("SHA-256").digest(id.toByteArray()).joinToString("") { "%02x".format(it) })
    private var oldCount = 0

    @Before fun setUp() {
        val prefs = context.getSharedPreferences("launcher-recovery", Context.MODE_PRIVATE)
        oldCount = prefs.getInt("failures", 0)
        prefs.edit().putInt("failures", 0).commit()
        fixture.prepare()
        fixture.install("b1")
        val key = assets.open("launcher/public.txt").bufferedReader().use { it.readText() }
        CredentialStore(context).write("""{"server":"https://127.0.0.1:9","serverId":"fake-server","credentials":{"accessToken":"fake-access","refreshToken":"fake-refresh","deviceId":"fake-device","serverId":"fake-server","trustRoot":[{"keyId":"SOf2RF7Qf0uxhi0DAzDVzQ","publicKey":"4Ry0YfM0Mbq/epICGG9BkHZdHiO0RYKpjdwyVvwYnRM=","status":"active"},{"keyId":"fake-launcher-key","publicKey":"$key","status":"active"}]}}""")
        val verifier = ReleaseVerifier(mapOf("fake-launcher-key" to Base64.getDecoder().decode(key)))
        val release = Json.decodeFromString<SignedRelease>(assets.open("launcher/crash.json").bufferedReader().use { it.readText() })
        val cache = ReleaseCache(root, verifier, appId = id)
        cache.stage(release, assets.open("launcher/crash.js").use { it.readBytes() })
        cache.beginBoot()
        cache.ready(1, "Crashing Launcher")
        root.resolve("launcher-journal.json").toFile().writeText("""{"isLauncher":true}""")
    }

    @After fun tearDown() {
        root.toFile().deleteRecursively()
        fixture.clean()
        context.getSharedPreferences("launcher-recovery", Context.MODE_PRIVATE).edit().putInt("failures", oldCount).commit()
    }

    @Test fun crashingLauncherFallsBackAndOtherAppOpens() {
        ActivityScenario.launch<MainActivity>(Intent(context, MainActivity::class.java)).use {
            compose.waitUntil(10000) {
                context.getSharedPreferences("launcher-recovery", Context.MODE_PRIVATE).getInt("failures", 0) == 2 &&
                    compose.onAllNodesWithText("Test App B").fetchSemanticsNodes().isNotEmpty()
            }
            compose.onNodeWithText("Test App B").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
        }
    }
}
