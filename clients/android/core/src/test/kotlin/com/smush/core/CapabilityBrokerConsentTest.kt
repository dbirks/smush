package com.smush.core

import java.util.concurrent.CancellationException
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/** Unit tests for `permissions.*` and `notifications.*` in [CapabilityBroker] using a fake [CapabilityHostUI]. */
class CapabilityBrokerConsentTest {

    private class MemoryStorage : KeyValueStorage {
        private val data = mutableMapOf<String, String>()
        override fun get(key: String): String? = data[key]
        override fun set(key: String, value: String) { data[key] = value }
        override fun delete(key: String) { data.remove(key) }
    }

    private data class PostedNotification(
        val appId: String,
        val title: String,
        val body: String?,
        val atMillis: Long?,
    )

    private class FakeHostUI(
        var notificationStatus: String = "prompt",
        var microphoneStatus: String = "prompt",
        var notificationPromptResult: () -> String = { "granted" },
        var microphonePromptResult: () -> String = { "granted" },
        var postError: Throwable? = null,
    ) : CapabilityHostUI {
        val statusQueries = mutableListOf<String>()
        val permissionRequests = mutableListOf<String>()
        val posted = mutableListOf<PostedNotification>()

        override fun permissionStatus(kind: String): String {
            statusQueries += kind
            return when (kind) {
                "notifications" -> notificationStatus
                "microphone" -> microphoneStatus
                else -> "unavailable"
            }
        }

        override suspend fun requestPermission(kind: String): String {
            permissionRequests += kind
            return when (kind) {
                "notifications" -> notificationPromptResult().also { notificationStatus = it }
                "microphone" -> microphonePromptResult().also { microphoneStatus = it }
                else -> "unavailable"
            }
        }

        override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) {
            postError?.let { throw it }
            posted += PostedNotification(appId, title, body, atMillis)
        }

        override suspend fun showToast(appId: String, message: String, kind: String?) = Unit
        override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? = null
        override suspend fun navigate(appId: String, action: NavigationAction): JsonObject = JsonObject(emptyMap())
        override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) = Unit
        override suspend fun listInstalledApps(): List<InstalledAppSummary> = emptyList()
        override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? = null
        override suspend fun record(appId: String, destination: java.nio.file.Path, maxSeconds: Int, maxBytes: Long): RecordResult =
            RecordResult(cancelled = true)
    }

    private fun androidInfo() = buildJsonObject {
        put("platform", "android")
        put("screenClass", "compact")
        put("runtimeVersion", "1.0.0")
        put("sdkVersion", "1.0.0")
        put("locale", "en-US")
    }

    private var clockMs = 1_770_000_000_000L // 2026-02-02T02:40:00Z

    private fun broker(
        grants: Set<String> = emptySet(),
        hostUI: CapabilityHostUI? = null,
        appId: String = "dev.smush.testapp",
    ) = CapabilityBroker(
        storage = MemoryStorage(),
        grants = grants,
        deviceInfo = { androidInfo() },
        appId = appId,
        hostUI = hostUI,
        nowProvider = { clockMs },
    )

    private fun args(raw: String): JsonObject = Json.parseToJsonElement(raw).jsonObject

    private fun codeOf(block: () -> Any?): String =
        runCatching(block).exceptionOrNull()?.let { (it as? CapabilityException)?.code ?: "OTHER:${it::class.java.simpleName}" }
            ?: "OK"

    // ---- capabilities.status configuration gating ----

    @Test fun capabilitiesStatusReportsNotConfiguredWhenHostUiIsNull() {
        val unconfigured = broker(grants = setOf("notifications"), hostUI = null)
        for (method in listOf("permissions.status", "permissions.request", "notifications.permission", "notifications.request")) {
            val status = unconfigured.call("capabilities.status", args("""{"method":"$method"}""")).jsonObject
            assertEquals(true, status["supported"]?.jsonPrimitive?.boolean)
            assertEquals(false, status["configured"]?.jsonPrimitive?.boolean)
            assertEquals(true, status["granted"]?.jsonPrimitive?.boolean)
            assertEquals(false, status["available"]?.jsonPrimitive?.boolean)
            assertEquals("not_configured", status["reason"]?.jsonPrimitive?.content)
        }

        val ungranted = broker(grants = emptySet(), hostUI = null)
        val notif = ungranted.call("capabilities.status", args("""{"method":"notifications.request"}""")).jsonObject
        assertEquals(false, notif["granted"]?.jsonPrimitive?.boolean)
        assertEquals("not_granted", notif["reason"]?.jsonPrimitive?.content)

        val wired = broker(grants = setOf("notifications"), hostUI = FakeHostUI())
        for (method in listOf("permissions.status", "permissions.request", "notifications.permission", "notifications.request")) {
            val status = wired.call("capabilities.status", args("""{"method":"$method"}""")).jsonObject
            assertEquals(true, status["supported"]?.jsonPrimitive?.boolean)
            assertEquals(true, status["configured"]?.jsonPrimitive?.boolean)
            assertEquals(true, status["granted"]?.jsonPrimitive?.boolean)
            assertEquals(true, status["available"]?.jsonPrimitive?.boolean)
            assertNull(status["reason"])
        }
    }

    // ---- permissions.status ----

    @Test fun permissionsStatusQueriesOsKindsWithoutPrompting() {
        val ui = FakeHostUI(notificationStatus = "prompt", microphoneStatus = "granted")
        val subject = broker(grants = emptySet(), hostUI = ui)

        for (cap in listOf("notifications", "notifications.request", "notifications.permission")) {
            val res = subject.call("permissions.status", args("""{"capability":"$cap"}""")).jsonObject
            assertEquals(cap, res["capability"]?.jsonPrimitive?.content)
            assertEquals("prompt", res["state"]?.jsonPrimitive?.content)
        }
        for (cap in listOf("microphone", "voice", "voice.record", "voice.dictate")) {
            val res = subject.call("permissions.status", args("""{"capability":"$cap"}""")).jsonObject
            assertEquals(cap, res["capability"]?.jsonPrimitive?.content)
            assertEquals("granted", res["state"]?.jsonPrimitive?.content)
        }
        assertEquals(emptyList<String>(), ui.permissionRequests)
        assertEquals(
            listOf("notifications", "notifications", "notifications", "microphone", "microphone", "microphone", "microphone"),
            ui.statusQueries,
        )
    }

    @Test fun permissionsStatusEvaluatesRegistryGrantsAndRejectsUnknownOrInvalid() {
        val ui = FakeHostUI()
        val subject = broker(grants = setOf("ai.chat", "storage.local"), hostUI = ui)

        assertEquals("granted", subject.call("permissions.status", args("""{"capability":"ai.chat"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("granted", subject.call("permissions.status", args("""{"capability":"ai.models"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("granted", subject.call("permissions.status", args("""{"capability":"storage.local"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("granted", subject.call("permissions.status", args("""{"capability":"device.info"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("denied", subject.call("permissions.status", args("""{"capability":"db.query"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("denied", subject.call("permissions.status", args("""{"capability":"permissions"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("denied", subject.call("permissions.status", args("""{"capability":"permissions.request"}""")).jsonObject["state"]?.jsonPrimitive?.content)

        for (unknown in listOf("nope", "camera.takePhoto", "permissions.nope")) {
            assertEquals("NOT_FOUND", codeOf { subject.call("permissions.status", args("""{"capability":"$unknown"}""")) })
        }
        for (bad in listOf("""{}""", """{"capability":"Bad"}""", """{"capability":"a.b.c"}""", """{"capability":"voice","extra":1}""", """{"capability":5}""")) {
            assertEquals("INVALID_ARGUMENT", codeOf { subject.call("permissions.status", args(bad)) })
        }
        assertEquals("UNAVAILABLE", codeOf { broker(hostUI = null).call("permissions.status", args("""{"capability":"voice"}""")) })
    }

    // ---- permissions.request ----

    @Test fun permissionsRequestPromptsViaHostUiAndRefusesSelfEscalation() {
        val ui = FakeHostUI(
            notificationStatus = "prompt",
            microphoneStatus = "prompt",
            notificationPromptResult = { "granted" },
            microphonePromptResult = { "denied" },
        )
        val subject = broker(grants = setOf("ai.chat"), hostUI = ui)

        val notif = subject.call("permissions.request", args("""{"capability":"notifications"}""")).jsonObject
        assertEquals("notifications", notif["capability"]?.jsonPrimitive?.content)
        assertEquals("granted", notif["state"]?.jsonPrimitive?.content)

        val mic = subject.call("permissions.request", args("""{"capability":"voice"}""")).jsonObject
        assertEquals("voice", mic["capability"]?.jsonPrimitive?.content)
        assertEquals("denied", mic["state"]?.jsonPrimitive?.content)
        assertEquals(listOf("notifications", "microphone"), ui.permissionRequests)

        for (selfCap in listOf("permissions", "permissions.status", "permissions.request")) {
            assertEquals("DENIED", codeOf { subject.call("permissions.request", args("""{"capability":"$selfCap"}""")) })
        }
        assertEquals("granted", subject.call("permissions.request", args("""{"capability":"ai.models"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("denied", subject.call("permissions.request", args("""{"capability":"db.query"}""")).jsonObject["state"]?.jsonPrimitive?.content)
        assertEquals("NOT_FOUND", codeOf { subject.call("permissions.request", args("""{"capability":"nope.missing"}""")) })
        assertEquals("INVALID_ARGUMENT", codeOf { subject.call("permissions.request", args("""{}""")) })
        assertEquals("UNAVAILABLE", codeOf { broker(hostUI = null).call("permissions.request", args("""{"capability":"voice"}""")) })
    }

    @Test fun permissionsRequestMapsCancellationToCancelled() {
        val ui = FakeHostUI(microphonePromptResult = { throw CancellationException("dismissed") })
        val subject = broker(hostUI = ui)
        assertEquals("CANCELLED", codeOf { subject.call("permissions.request", args("""{"capability":"microphone"}""")) })
    }

    // ---- notifications.permission ----

    @Test fun notificationsPermissionRequiresGrantAndPromptsOnlyWhenUndetermined() {
        val ui = FakeHostUI(notificationStatus = "prompt", notificationPromptResult = { "granted" })

        assertEquals("DENIED", codeOf { broker(grants = emptySet(), hostUI = ui).call("notifications.permission", args("""{}""")) })
        assertTrue(ui.statusQueries.isEmpty())

        val grantedBroker = broker(grants = setOf("notifications"), hostUI = ui)
        assertEquals("INVALID_ARGUMENT", codeOf { grantedBroker.call("notifications.permission", args("""{"extra":true}""")) })
        assertEquals("UNAVAILABLE", codeOf { broker(grants = setOf("notifications"), hostUI = null).call("notifications.permission", args("""{}""")) })

        val prompted = grantedBroker.call("notifications.permission", args("""{}""")).jsonObject
        assertEquals("granted", prompted["status"]?.jsonPrimitive?.content)
        assertEquals(listOf("notifications"), ui.permissionRequests)

        // Second call sees "granted" without re-prompting.
        val cached = grantedBroker.call("notifications.permission", args("""{}""")).jsonObject
        assertEquals("granted", cached["status"]?.jsonPrimitive?.content)
        assertEquals(1, ui.permissionRequests.size)

        ui.notificationStatus = "denied"
        assertEquals("denied", grantedBroker.call("notifications.permission", args("""{}""")).jsonObject["status"]?.jsonPrimitive?.content)
        assertEquals(1, ui.permissionRequests.size)
    }

    // ---- notifications.request ----

    @Test fun notificationsRequestValidatesArgsAndHandlesPermissionStates() {
        val ungranted = broker(grants = emptySet(), hostUI = FakeHostUI(notificationStatus = "granted"))
        assertEquals("DENIED", codeOf { ungranted.call("notifications.request", args("""{"title":"Hi","body":"There"}""")) })

        // Argument validation runs even when hostUI is null.
        val noUi = broker(grants = setOf("notifications"), hostUI = null)
        val tooLongTitle = "é".repeat(97) // 194 UTF-8 bytes > 192
        val tooLongBody = "b".repeat(1025)
        for (bad in listOf(
            """{}""",
            """{"title":"","body":"ok"}""",
            """{"title":"ok","body":""}""",
            """{"title":"$tooLongTitle","body":"ok"}""",
            """{"title":"ok","body":"$tooLongBody"}""",
            """{"title":"ok","body":"ok","extra":true}""",
            """{"title":"ok","body":"ok","at":null}""",
            """{"title":"ok","body":"ok","at":"2026-02-02T02:40:00+00:00"}""",
            """{"title":"ok","body":"ok","at":"2026-02-02T02:40:00Z"}""", // equal to now, not future
            """{"title":"ok","body":"ok","at":"2020-01-01T00:00:00Z"}""", // past
        )) {
            assertEquals("bad args $bad", "INVALID_ARGUMENT", codeOf { noUi.call("notifications.request", args(bad)) })
        }
        assertEquals("UNAVAILABLE", codeOf { noUi.call("notifications.request", args("""{"title":"Hi","body":"There"}""")) })

        // Denied OS permission -> DENIED without posting.
        val deniedUi = FakeHostUI(notificationStatus = "denied")
        assertEquals("DENIED", codeOf {
            broker(grants = setOf("notifications"), hostUI = deniedUi).call("notifications.request", args("""{"title":"Hi","body":"There"}"""))
        })
        assertTrue(deniedUi.posted.isEmpty())

        // Unavailable OS permission -> UNAVAILABLE without posting.
        val unavailUi = FakeHostUI(notificationStatus = "unavailable")
        assertEquals("UNAVAILABLE", codeOf {
            broker(grants = setOf("notifications"), hostUI = unavailUi).call("notifications.request", args("""{"title":"Hi","body":"There"}"""))
        })

        // Prompt -> user grants -> posts immediately.
        val promptUi = FakeHostUI(notificationStatus = "prompt", notificationPromptResult = { "granted" })
        val subject = broker(grants = setOf("notifications"), hostUI = promptUi, appId = "app-123")
        val immediate = subject.call("notifications.request", args("""{"title":"Reminder","body":"Take a break"}""")).jsonObject
        val uuidPattern = Regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
        val isoPattern = Regex("^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$")
        assertTrue(uuidPattern.matches(immediate.getValue("id").jsonPrimitive.content))
        assertTrue(isoPattern.matches(immediate.getValue("scheduledAt").jsonPrimitive.content))
        assertEquals(listOf(PostedNotification("app-123", "Reminder", "Take a break", null)), promptUi.posted)

        // Scheduled future notification passes scheduled epoch millis.
        val future = subject.call(
            "notifications.request",
            args("""{"title":"Later","body":"Check in","at":"2026-02-02T03:00:00Z"}"""),
        ).jsonObject
        assertEquals("2026-02-02T03:00:00Z", future.getValue("scheduledAt").jsonPrimitive.content)
        assertNotNull(promptUi.posted.last().atMillis)
    }

    @Test fun notificationsRequestEnforcesHourlyRateLimit() {
        val ui = FakeHostUI(notificationStatus = "granted")
        val subject = broker(grants = setOf("notifications"), hostUI = ui)
        repeat(10) { idx ->
            assertEquals("OK", codeOf { subject.call("notifications.request", args("""{"title":"N$idx","body":"Body"}""")) })
        }
        assertEquals("QUOTA", codeOf { subject.call("notifications.request", args("""{"title":"N11","body":"Body"}""")) })
        assertEquals(10, ui.posted.size)

        // Advancing 60 minutes clears the sliding window.
        clockMs += 3_600_000L
        assertEquals("OK", codeOf { subject.call("notifications.request", args("""{"title":"After","body":"Body"}""")) })
        assertEquals(11, ui.posted.size)
    }

    @Test fun persistentNotificationRateLimitSurvivesBrokerRestartsAndScopesPerApp() {
        val prefsData = java.util.concurrent.ConcurrentHashMap<String, String>()
        val prefs = object : NotificationRateLimitPrefs {
            override fun getString(key: String): String? = prefsData[key]
            override fun putString(key: String, value: String): Boolean {
                prefsData[key] = value
                return true
            }
            override fun remove(key: String): Boolean {
                prefsData.remove(key)
                return true
            }
        }
        fun newBroker(appId: String, ui: FakeHostUI) = CapabilityBroker(
            storage = MemoryStorage(),
            grants = setOf("notifications"),
            deviceInfo = { androidInfo() },
            appId = appId,
            hostUI = ui,
            nowProvider = { clockMs },
            notificationLimiter = PersistentNotificationRateLimiter(prefs),
        )

        val ui = FakeHostUI(notificationStatus = "granted")
        val broker1 = newBroker("dev.smush.alpha", ui)
        repeat(6) { idx ->
            assertEquals("OK", codeOf { broker1.call("notifications.request", args("""{"title":"A$idx","body":"B"}""")) })
        }

        // Simulate bridge / process restart with a brand-new broker and limiter over the same prefs.
        clockMs += 60_000L
        val broker2 = newBroker("dev.smush.alpha", ui)
        repeat(4) { idx ->
            assertEquals("OK", codeOf { broker2.call("notifications.request", args("""{"title":"B$idx","body":"B"}""")) })
        }
        assertEquals("QUOTA", codeOf { broker2.call("notifications.request", args("""{"title":"Over","body":"B"}""")) })
        assertEquals(10, ui.posted.size)

        // Different app has an independent rolling quota.
        val otherApp = newBroker("dev.smush.beta", ui)
        assertEquals("OK", codeOf { otherApp.call("notifications.request", args("""{"title":"Other","body":"B"}""")) })
        assertEquals(11, ui.posted.size)

        // Failed postNotification does not consume a slot.
        clockMs += 3_600_000L
        ui.postError = CapabilityException("INTERNAL", "alarm failure")
        assertEquals("INTERNAL", codeOf { broker2.call("notifications.request", args("""{"title":"Fail","body":"B"}""")) })
        ui.postError = null
        repeat(10) { idx ->
            assertEquals("OK", codeOf { broker2.call("notifications.request", args("""{"title":"C$idx","body":"B"}""")) })
        }
        assertEquals("QUOTA", codeOf { broker2.call("notifications.request", args("""{"title":"C11","body":"B"}""")) })
    }
}
