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

/** Test-signed counter bundles, derived from protocol/fixtures/bundles/counter. */
internal class InstalledFixture {
    val context: Context = InstrumentationRegistry.getInstrumentation().targetContext
    private val assets = InstrumentationRegistry.getInstrumentation().context.assets
    private val credentials = CredentialStore(context)
    private val previousCredentials = credentials.read()
    private val ids = mutableSetOf<String>()
    // Throwaway test signing key: its private half was discarded after signing assets/recovery/*.json. To change a
    // guest there, re-sign all three releases with a fresh Ed25519 key (keyId = base64url(sha256(pub)[:16])) and update
    // these two constants and the copy in LauncherCrashRecoveryTest.
    private val keyId = "f61sDfThDglWx5_JbjL60w"
    private val publicKey = "1CZt8pXs7SneIcj8CiumMUBiQjjRZSLscdpZfOfGHbw="
    private val verifier = ReleaseVerifier(mapOf(keyId to Base64.getDecoder().decode(publicKey)))

    fun prepare() {
        credentials.write("""{"server":"https://127.0.0.1:9","serverId":"fake-server","credentials":{"accessToken":"fake-access","refreshToken":"fake-refresh","deviceId":"fake-device","serverId":"fake-server","trustRoot":[{"keyId":"$keyId","publicKey":"$publicKey","status":"active"}]}}""")
    }

    fun install(name: String): java.nio.file.Path {
        val release = Json.decodeFromString<SignedRelease>(assets.open("recovery/$name.json").bufferedReader().use { it.readText() })
        val manifest = verifier.verify(release)
        ids.add(manifest.appUuid)
        val hash = MessageDigest.getInstance("SHA-256").digest(manifest.appUuid.toByteArray()).joinToString("") { "%02x".format(it) }
        val root = context.filesDir.toPath().resolve("releases").resolve(hash)
        val cache = ReleaseCache(root, verifier, appId = manifest.appUuid)
        cache.stage(release, assets.open("recovery/$name.js").use { it.readBytes() })
        val path = cache.beginBoot()
        cache.ready(manifest.generation, manifest.displayName)
        return path
    }

    fun clean() {
        ids.forEach { id ->
            val hash = MessageDigest.getInstance("SHA-256").digest(id.toByteArray()).joinToString("") { "%02x".format(it) }
            context.filesDir.toPath().resolve("releases").resolve(hash).toFile().deleteRecursively()
        }
        if (previousCredentials == null) credentials.wipe() else credentials.write(previousCredentials)
    }
}

@RunWith(AndroidJUnit4::class)
class ReleaseRecoveryTest {
    @get:Rule val compose = createEmptyComposeRule()
    private lateinit var fixture: InstalledFixture
    @Before fun setUp() { fixture = InstalledFixture(); fixture.prepare() }
    @After fun tearDown() { fixture.clean() }

    @Test fun corruptCurrentRendersPreviousWithoutServer() {
        fixture.install("a1")
        val current = fixture.install("a2")
        current.toFile().writeText("corrupt bundle")
        ActivityScenario.launch<MainActivity>(Intent(fixture.context, MainActivity::class.java)).use {
            compose.waitUntil(10000) { compose.onAllNodesWithText("Test App A").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("Test App A").performClick()
            compose.waitUntil(10000) { compose.onAllNodesWithTag("increment").fetchSemanticsNodes().isNotEmpty() }
            compose.onNodeWithText("0").assertExists()
        }
    }
}
