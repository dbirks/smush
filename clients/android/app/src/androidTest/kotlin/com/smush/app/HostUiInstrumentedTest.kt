package com.smush.app

import android.Manifest
import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.os.Build
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.InMemoryNotificationRateLimiter
import java.nio.file.Files
import java.nio.file.Path
import java.security.MessageDigest
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * K-01, K-02 and RR12-004 on the host UI that ships: every call below goes through the production
 * [HostBridge] (and therefore [com.smush.core.CapabilityBroker] + `protocol/capabilities`) against
 * the [AndroidHostUI] instance a real [MainActivity] installed for itself, so the assertions are about
 * what a guest sees — a composed snackbar / `AlertDialog`, a registry permission state, a real
 * system-tray entry — and not about a JVM fake.
 *
 * The shell is launched in Safe Mode (like `ShellTest.safeMode`) so no server and no installed release
 * are needed; the toast/alert overlays live in [MainActivity]'s top-level `Box`, outside the screen
 * switch, so they are composed there too. The app under test is a synthetic install: app-scoped
 * [AppStorage] plus a seeded `journal.json`, which lets the notification test prove the tray entry is
 * attributed to the install's *display name* rather than to its app id.
 *
 * Every wait is bounded by [TIMEOUT_MS] (5 s); nothing here sleeps longer. Runs on the CI emulator job
 * only (API 35, `android.yml` → `emulator`): locally it is compiled with
 * `:app:compileDebugAndroidTestKotlin`, but no emulator is available, so it was never executed.
 */
@RunWith(AndroidJUnit4::class)
class HostUiInstrumentedTest {
    @get:Rule val compose = createEmptyComposeRule()

    private val instrumentation = InstrumentationRegistry.getInstrumentation()
    private val target: Context = instrumentation.targetContext

    /** Synthetic install under test; unique per run so no other test's data is touched. */
    private val appId = "instr-hostui-" + UUID.randomUUID().toString().take(8)
    private val responses = CopyOnWriteArrayList<JsonObject>()
    private var requestSeq = 0
    private lateinit var hostUI: AndroidHostUI
    private var bridge: HostBridge? = null
    private var storage: AppStorage? = null
    private var seededReleaseDir: Path? = null

    @After fun cleanUpHostState() {
        ignoringFailure { bridge?.close() }
        bridge = null
        ignoringFailure { storage?.close() }
        storage = null
        ignoringFailure {
            val manager = notifications()
            manager.activeNotifications.filter { it.packageName == target.packageName }
                .forEach { manager.cancel(it.id) }
            manager.deleteNotificationChannel("smush.app.$appId")
        }
        seededReleaseDir?.toFile()?.deleteRecursively()
        seededReleaseDir = null
        ignoringFailure { target.getDatabasePath("smush-${sha256Hex(appId)}.db").delete() }
        // Never revoke POST_NOTIFICATIONS here: Android kills the app process on a runtime-permission revoke, and the
        // app process is the instrumentation process (CI 47305582092 "Process crashed").
        responses.clear()
    }

    @Test fun toastIsComposedByTheHostAndThenCleared() {
        withShell {
            val response = await(post("ui.toast", """{"message":"Saved by instrumentation","kind":"success"}"""))
            assertTrue("ui.toast must succeed, got $response", response.isOk())
            assertTrue(response.result().bool("shown"))

            compose.onNodeWithText("Saved by instrumentation").assertIsDisplayed()
            compose.onNodeWithTag("smush-host-toast").assertExists()

            // ui.toast is transient: the host clears the snackbar itself after 2.5 s.
            waitUntil("the host toast disappears on its own") { toastNodes().isEmpty() }
            compose.onNodeWithTag("smush-host-toast").assertDoesNotExist()
        }
    }

    @Test fun alertResolvesWithTheClickedButtonAndDismissWithTheCancelResult() {
        withShell {
            val requestId = post("ui.alert", """{"title":"Delete entry?","message":"This cannot be undone.","buttons":["Cancel","Delete"]}""")
            waitAlert(true)
            compose.onNodeWithText("Delete entry?").assertExists()
            compose.onNodeWithText("This cannot be undone.").assertExists()

            compose.onNodeWithTag("smush-host-alert-button-1").performClick()
            val response = await(requestId)
            assertTrue("ui.alert must succeed, got $response", response.isOk())
            // protocol/capabilities/ui.json: the chosen button comes back by index and by label.
            assertEquals(1, response.result().int("index"))
            assertEquals("Delete", response.result().str("label"))
            assertFalse(response.result().bool("dismissed"))
            waitAlert(false)

            // Dismissal: [MainActivity] wires the dialog's `onDismissRequest` to this host call (with the
            // id it composed, which the test cannot see), so resolving with no id is the same dismiss path
            // for "whatever is showing". It has to map onto the
            // registry cancel result {index:-1,dismissed:true} rather than an error.
            val dismissedId = post("ui.alert", """{"title":"Dismiss me?","buttons":["Keep"]}""")
            waitAlert(true)
            hostUI.resolvePendingAlert(null)
            val dismissed = await(dismissedId)
            assertTrue("dismissing ui.alert must resolve, got $dismissed", dismissed.isOk())
            assertEquals(-1, dismissed.result().int("index"))
            assertFalse("the cancel result carries no button label", "label" in dismissed.result())
            assertTrue(dismissed.result().bool("dismissed"))
            waitAlert(false)
        }
    }

    @Test fun permissionsStatusForNotificationsIsPromptWithoutAGrant() {
        withShell {
            // A previous permissions.request would flip the host's own "asked" flag towards "denied".
            target.getSharedPreferences(HOST_PERMISSION_PREFS, Context.MODE_PRIVATE).edit()
                .remove("asked:" + Manifest.permission.POST_NOTIFICATIONS)
                .commit()

            val response = await(post("permissions.status", """{"capability":"notifications"}"""))
            assertTrue("permissions.status must succeed, got $response", response.isOk())
            val state = response.result().str("state")
            assertEquals("notifications", response.result().str("capability"))
            assertTrue("$state is not a registry state", state in setOf("granted", "denied", "prompt", "unavailable"))
            // API 33+ puts notifications behind a runtime permission: "prompt" on a fresh install, "granted" if the
            // post test already granted it in this run (it is never revoked: a revoke kills the process). Below 33
            // notifications are enabled with the install.
            if (runtimeNotificationPermission) assertTrue("unexpected state $state", state in setOf("prompt", "granted"))
            else assertEquals("granted", state)

            // Reading a status must not prompt: no dialog, no snackbar.
            assertEquals("permissions.status may not open a dialog", 0, alertNodes().size)
            assertEquals("permissions.status may not open a snackbar", 0, toastNodes().size)
        }
    }

    @Test fun notificationsRequestPostsUnderTheAppDisplayName() {
        withShell {
            instrumentation.uiAutomation.grantRuntimePermission(target.packageName, Manifest.permission.POST_NOTIFICATIONS)
            // The grant does not reach the host process instantaneously.
            waitUntil("the host observes POST_NOTIFICATIONS") { hostUI.permissionStatus("notifications") == "granted" }

            seedDisplayName(DISPLAY_NAME)
            val response = await(post("notifications.request", """{"title":"Ping from instrumentation","body":"host ui instrumented test"}"""))
            assertTrue("notifications.request must succeed, got $response", response.isOk())
            assertNotNull("the result must carry the posted notification id", response.result()["id"])

            var titles = emptyList<String>()
            waitUntil("the notification reaches the tray") {
                titles = postedTitles()
                titles.any { it.startsWith(DISPLAY_NAME) }
            }
            val title = titles.first { it.startsWith(DISPLAY_NAME) }
            assertTrue("$title must carry the guest title", title.contains("Ping from instrumentation"))
            assertFalse("$title must be attributed to the display name, not the app id", title.startsWith(appId))
        }
    }

    @Test fun pendingAlertDoesNotBlockStorageGetOnTheSameBridge() {
        withShell {
            val seed = await(post("storage.set", """{"key":"hostui.rr12-004","value":"kept"}"""))
            assertTrue("storage.set must succeed, got $seed", seed.isOk())

            val alertId = post("ui.alert", """{"title":"Blocked?","buttons":["Later"]}""")
            waitAlert(true)

            // RR12-004: an unanswered ui.alert may not hold up unrelated requests on this bridge.
            val response = await(post("storage.get", """{"key":"hostui.rr12-004"}"""))
            assertTrue("storage.get must not be blocked by the open alert, got $response", response.isOk())
            assertTrue(response.result().bool("found"))
            assertEquals("kept", response.result().str("value"))

            // ... and it completed while the dialog was still on screen.
            compose.onNodeWithTag("smush-host-alert").assertExists()
            compose.onNodeWithTag("smush-host-alert-button-0").performClick()
            val alert = await(alertId)
            assertTrue("ui.alert must resolve, got $alert", alert.isOk())
            assertEquals(0, alert.result().int("index"))
            waitAlert(false)
        }
    }

    // ---- harness ----

    /** Launches the real shell in Safe Mode and wires one [HostBridge] to the activity's own host UI. */
    private fun withShell(body: () -> Unit) {
        val scenario = ActivityScenario.launch<MainActivity>(
            Intent(target, MainActivity::class.java).putExtra("smush.safeMode", true),
        )
        scenario.use {
            waitUntil("the Safe Mode shell composes") { shellNodes().isNotEmpty() }
            scenario.onActivity { activity -> hostUI = activity.hostUI }
            val store = AppStorage(target, appId)
            storage = store
            bridge = HostBridge(
                store,
                { GRANTS },
                appId = appId,
                serverClient = null,
                hostUI = hostUI,
                // The production limiter keeps its hourly window in shared prefs; this test needs a
                // fresh one, so a repeated run can never trip QUOTA.
                notificationLimiter = InMemoryNotificationRateLimiter(),
            ) { message ->
                responses.add(Json.parseToJsonElement(message).jsonObject.getValue("response").jsonObject)
            }
            body()
        }
    }

    /** Queue one capability request on the open bridge; returns its request id. */
    private fun post(method: String, args: String): String {
        val open = checkNotNull(bridge) { "no bridge is open" }
        val requestId = "instr-${++requestSeq}"
        open.post(
            """{"type":"bridge.request","request":{"v":1,"requestId":"$requestId",""" +
                """"method":"$method","methodVersion":1,"args":$args}}""",
        )
        return requestId
    }

    /** The `bridge.response` for [requestId]; fails with the request id if it never arrives. */
    private fun await(requestId: String): JsonObject {
        waitUntil("a bridge.response for request $requestId") { responseFor(requestId) != null }
        return checkNotNull(responseFor(requestId)) { "no bridge.response for request $requestId" }
    }

    private fun responseFor(requestId: String): JsonObject? =
        responses.firstOrNull { (it["requestId"] as? JsonPrimitive)?.content == requestId }

    private fun waitAlert(open: Boolean) = waitUntil("the alert dialog is ${if (open) "open" else "gone"}") {
        alertNodes().isNotEmpty() == open
    }

    private fun alertNodes() = compose.onAllNodesWithTag("smush-host-alert").fetchSemanticsNodes()

    private fun toastNodes() = compose.onAllNodesWithTag("smush-host-toast").fetchSemanticsNodes()

    private fun shellNodes() = compose.onAllNodesWithText("No installed apps").fetchSemanticsNodes()

    /**
     * [compose.waitUntil] with the timeout blamed on [what] instead of a bare WaitException, and one
     * last unbounded probe so a response that landed during the failure path is still counted.
     *
     * Whatever `waitUntil` surfaced is chained as the cause: it rethrows anything the condition (or the
     * composition it inspects) throws that is not a wait timeout, and run 47480145438 proved a bare
     * `": $it"` line is not enough — a production `RuntimeException: Can't create handler … that has not
     * called Looper.prepare()` came back as a misleading "did not happen within 5000 ms" for a wait that
     * aborted in 0.351 s. The report now carries the stack (`docs/research/android-hostui-alert-flake.md`).
     */
    private fun waitUntil(what: String, condition: () -> Boolean) {
        val surfaced = runCatching { compose.waitUntil(TIMEOUT_MS, condition) }.exceptionOrNull()
        if (condition()) return
        val message = "$what did not happen within $TIMEOUT_MS ms${surfaced?.let { ": $it" } ?: ""}"
        if (surfaced == null) fail(message) else throw AssertionError(message, surfaced)
    }

    /** Give [appId] a cached release journal, so its display name differs from its app id. */
    private fun seedDisplayName(name: String) {
        val dir = target.filesDir.toPath().resolve("releases").resolve(sha256Hex(appId))
        Files.createDirectories(dir)
        seededReleaseDir = dir
        Files.write(dir.resolve("journal.json"), """{"name":"$name"}""".toByteArray(Charsets.UTF_8))
    }

    private fun notifications(): NotificationManager =
        target.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager

    private fun postedTitles(): List<String> = notifications().activeNotifications
        .filter { it.packageName == target.packageName }
        .mapNotNull { it.notification.extras.getString(Notification.EXTRA_TITLE) }

    /** Teardown and revocation are best effort: they must never turn an otherwise green test red. */
    private inline fun ignoringFailure(block: () -> Unit) {
        try {
            block()
        } catch (_: Exception) {
            // Intentionally swallowed: the assertions already state what the host must do.
        }
    }

    private fun sha256Hex(value: String): String =
        MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }

    private fun JsonObject.isOk(): Boolean = getValue("ok").jsonPrimitive.boolean

    private fun JsonObject.result(): JsonObject = getValue("result").jsonObject

    private fun JsonObject.int(key: String): Int = getValue(key).jsonPrimitive.int

    private fun JsonObject.str(key: String): String = getValue(key).jsonPrimitive.content

    private fun JsonObject.bool(key: String): Boolean = getValue(key).jsonPrimitive.boolean

    companion object {
        private const val TIMEOUT_MS = 5_000L
        private const val DISPLAY_NAME = "HostUi Instrumented App"

        /** `storage.local` for `storage.*`, `notifications` for `notifications.request`. */
        private val GRANTS = setOf("storage.local", "notifications")

        /** Mirrors [AndroidHostUI]'s private prefs name and "asked:" key prefix; cleared, never read. */
        private const val HOST_PERMISSION_PREFS = "smush-os-permissions"

        /** On API 33+ notifications are a runtime permission; below that they are on by default. */
        private val runtimeNotificationPermission: Boolean
            get() = Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU
    }
}
