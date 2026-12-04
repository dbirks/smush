package com.smush.core

import java.util.concurrent.CancellationException
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

/** Unit tests for `ui.*`, `navigation.*`, and `apps.listInstalled` in [CapabilityBroker]. */
class CapabilityBrokerHostUITest {

    private class MemoryStorage : KeyValueStorage {
        private val data = mutableMapOf<String, String>()
        override fun get(key: String): String? = data[key]
        override fun set(key: String, value: String) { data[key] = value }
        override fun delete(key: String) { data.remove(key) }
    }

    private data class ToastCall(val appId: String, val message: String, val kind: String?)
    private data class AlertCall(val appId: String, val title: String, val message: String?, val buttons: List<String>)
    private data class OpenAppCall(val appId: String, val targetAppId: String, val screen: String?, val params: JsonObject?)

    private class FakeHostUI(
        override var supportsNavigation: Boolean = true,
        var nextAlertResult: () -> Int? = { 0 },
        var installedApps: List<InstalledAppSummary> = emptyList(),
        var openAppError: Throwable? = null,
    ) : CapabilityHostUI {
        val toastCalls = mutableListOf<ToastCall>()
        val alertCalls = mutableListOf<AlertCall>()
        val openAppCalls = mutableListOf<OpenAppCall>()
        var listInstalledCalls = 0
        private val stacks = mutableMapOf<String, MutableList<NavigationRoute>>()

        override fun permissionStatus(kind: String): String = "unavailable"
        override suspend fun requestPermission(kind: String): String = "unavailable"
        override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) = Unit

        override suspend fun showToast(appId: String, message: String, kind: String?) {
            toastCalls += ToastCall(appId, message, kind)
        }

        override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? {
            alertCalls += AlertCall(appId, title, message, buttons)
            return nextAlertResult()
        }

        override suspend fun navigate(appId: String, action: NavigationAction): JsonObject {
            val stack = stacks.getOrPut(appId) { mutableListOf(NavigationRoute("root")) }
            return when (action) {
                is NavigationAction.Push -> {
                    if (stack.size >= CapabilityBroker.MAX_NAVIGATION_DEPTH) {
                        throw CapabilityException("INVALID_ARGUMENT", "Navigation stack depth cannot exceed 16")
                    }
                    stack.add(NavigationRoute(action.screen, action.params))
                    buildJsonObject { put("screen", action.screen); put("depth", stack.size) }
                }
                is NavigationAction.Replace -> {
                    stack[stack.lastIndex] = NavigationRoute(action.screen, action.params)
                    buildJsonObject { put("screen", action.screen); put("depth", stack.size) }
                }
                NavigationAction.Pop -> {
                    val canPop = stack.size > 1
                    if (canPop) stack.removeAt(stack.lastIndex)
                    buildJsonObject { put("canPop", canPop); put("screen", stack.last().screen) }
                }
            }
        }

        override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) {
            openAppError?.let { throw it }
            openAppCalls += OpenAppCall(appId, targetAppId, screen, params)
        }

        override suspend fun listInstalledApps(): List<InstalledAppSummary> {
            listInstalledCalls++
            return installedApps
        }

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

    private var clockMs = 1_770_000_000_000L
    private val sharedToastTimes = mutableListOf<Long>()

    private fun broker(
        grants: Set<String> = emptySet(),
        hostUI: CapabilityHostUI? = null,
        appId: String = "dev.smush.testapp",
        toastTimes: MutableList<Long> = mutableListOf(),
    ) = CapabilityBroker(
        storage = MemoryStorage(),
        grants = grants,
        deviceInfo = { androidInfo() },
        appId = appId,
        hostUI = hostUI,
        nowProvider = { clockMs },
        toastTimes = toastTimes,
    )

    private fun args(raw: String): JsonObject = Json.parseToJsonElement(raw).jsonObject

    private fun codeOf(block: () -> Any?): String =
        runCatching(block).exceptionOrNull()?.let { (it as? CapabilityException)?.code ?: "OTHER:${it::class.java.simpleName}" }
            ?: "OK"

    // ---- configuration & not_configured gating ----

    @Test fun unconfiguredHostUiReturnsUnavailableAndReportsStatusCorrectly() {
        val ungrantedNullUi = broker(grants = emptySet(), hostUI = null)
        for ((method, rawArgs) in listOf(
            "ui.toast" to """{"message":"Saved"}""",
            "ui.alert" to """{"title":"Confirm"}""",
            "navigation.push" to """{"screen":"detail"}""",
            "navigation.replace" to """{"screen":"done"}""",
            "navigation.pop" to """{}""",
        )) {
            assertEquals("$method without hostUI", "UNAVAILABLE", codeOf { ungrantedNullUi.call(method, args(rawArgs)) })
            val st = ungrantedNullUi.call("capabilities.status", args("""{"method":"$method"}""")).jsonObject
            assertEquals(true, st["supported"]?.jsonPrimitive?.boolean)
            assertEquals(false, st["configured"]?.jsonPrimitive?.boolean)
            assertEquals("not_configured", st["reason"]?.jsonPrimitive?.content)
        }

        // AC-27: missing grant returns DENIED even when hostUI is null.
        assertEquals("DENIED", codeOf { ungrantedNullUi.call("apps.listInstalled", args("{}")) })
        assertEquals("DENIED", codeOf { ungrantedNullUi.call("navigation.openApp", args("""{"appId":"com.example.timer"}""")) })

        val launcherNullUi = broker(grants = setOf("launcher"), hostUI = null)
        assertEquals("UNAVAILABLE", codeOf { launcherNullUi.call("apps.listInstalled", args("{}")) })
        assertEquals("UNAVAILABLE", codeOf { launcherNullUi.call("navigation.openApp", args("""{"appId":"com.example.timer"}""")) })

        // hostUI present without navigation host gates navigation.* only.
        val noNavUi = FakeHostUI(supportsNavigation = false)
        val noNavBroker = broker(grants = setOf("launcher"), hostUI = noNavUi)
        for (navMethod in listOf("navigation.push", "navigation.replace", "navigation.pop", "navigation.openApp")) {
            val st = noNavBroker.call("capabilities.status", args("""{"method":"$navMethod"}""")).jsonObject
            assertEquals(false, st["configured"]?.jsonPrimitive?.boolean)
            assertEquals("not_configured", st["reason"]?.jsonPrimitive?.content)
        }
        assertEquals("UNAVAILABLE", codeOf { noNavBroker.call("navigation.push", args("""{"screen":"detail"}""")) })
        assertEquals("UNAVAILABLE", codeOf { noNavBroker.call("navigation.pop", args("{}")) })
        assertEquals("UNAVAILABLE", codeOf { noNavBroker.call("navigation.openApp", args("""{"appId":"com.example.timer"}""")) })

        for (uiMethod in listOf("ui.toast", "ui.alert", "apps.listInstalled")) {
            val st = noNavBroker.call("capabilities.status", args("""{"method":"$uiMethod"}""")).jsonObject
            assertEquals(true, st["configured"]?.jsonPrimitive?.boolean)
            assertEquals(true, st["available"]?.jsonPrimitive?.boolean)
        }
    }

    // ---- ui.toast ----

    @Test fun toastDispatchValidationAndRateLimit() {
        val ui = FakeHostUI()
        val subject = broker(hostUI = ui, appId = "dev.smush.toast", toastTimes = sharedToastTimes)

        val ok = subject.call("ui.toast", args("""{"message":"Saved","kind":"success"}""")).jsonObject
        assertEquals(true, ok["shown"]?.jsonPrimitive?.boolean)
        assertEquals(listOf(ToastCall("dev.smush.toast", "Saved", "success")), ui.toastCalls)

        val multiByte513 = "é".repeat(257) // 514 UTF-8 bytes > 512
        for (bad in listOf(
            """{}""",
            """{"message":""}""",
            """{"message":"${"a".repeat(513)}"}""",
            """{"message":"$multiByte513"}""",
            """{"message":"Hi","kind":"urgent"}""",
            """{"message":"Hi","kind":null}""",
            """{"message":"Hi","extra":true}""",
        )) {
            assertEquals("bad toast $bad", "INVALID_ARGUMENT", codeOf { subject.call("ui.toast", args(bad)) })
        }
        assertEquals(1, ui.toastCalls.size)

        // 11 more to reach 12/min, 13th hits QUOTA, +60s clears window.
        repeat(11) { idx ->
            assertEquals("OK", codeOf { subject.call("ui.toast", args("""{"message":"msg-$idx"}""")) })
        }
        assertEquals("QUOTA", codeOf { subject.call("ui.toast", args("""{"message":"over"}""")) })
        clockMs += 60_000L
        assertEquals("OK", codeOf { subject.call("ui.toast", args("""{"message":"after-window"}""")) })
    }

    // ---- ui.alert ----

    @Test fun alertDispatchCancelDismissAndValidation() {
        val ui = FakeHostUI()
        val subject = broker(hostUI = ui, appId = "dev.smush.alert")

        ui.nextAlertResult = { 1 }
        val chosen = subject.call(
            "ui.alert",
            args("""{"title":"Delete entry?","message":"Cannot undo","buttons":["Cancel","Delete"]}"""),
        ).jsonObject
        assertEquals(1, chosen["index"]?.jsonPrimitive?.int)
        assertEquals("Delete", chosen["label"]?.jsonPrimitive?.content)
        assertEquals(false, chosen["dismissed"]?.jsonPrimitive?.boolean)
        assertEquals(AlertCall("dev.smush.alert", "Delete entry?", "Cannot undo", listOf("Cancel", "Delete")), ui.alertCalls.last())

        ui.nextAlertResult = { 0 }
        val defaultButtons = subject.call("ui.alert", args("""{"title":"Notice"}""")).jsonObject
        assertEquals(0, defaultButtons["index"]?.jsonPrimitive?.int)
        assertEquals("OK", defaultButtons["label"]?.jsonPrimitive?.content)
        assertEquals(false, defaultButtons["dismissed"]?.jsonPrimitive?.boolean)
        assertEquals(listOf("OK"), ui.alertCalls.last().buttons)

        // User dismissal -> index -1, dismissed true, no label.
        ui.nextAlertResult = { null }
        val dismissed = subject.call("ui.alert", args("""{"title":"Confirm?","buttons":["Yes","No"]}""")).jsonObject
        assertEquals(-1, dismissed["index"]?.jsonPrimitive?.int)
        assertEquals(true, dismissed["dismissed"]?.jsonPrimitive?.boolean)
        assertNull(dismissed["label"])

        // Coroutine cancellation -> CANCELLED.
        ui.nextAlertResult = { throw CancellationException("activity closed") }
        assertEquals("CANCELLED", codeOf { subject.call("ui.alert", args("""{"title":"Cancelled"}""")) })

        // Invalid button index from host -> INTERNAL.
        ui.nextAlertResult = { 5 }
        assertEquals("INTERNAL", codeOf { subject.call("ui.alert", args("""{"title":"Broken"}""")) })

        for (bad in listOf(
            """{}""",
            """{"title":""}""",
            """{"title":"${"t".repeat(257)}"}""",
            """{"title":"Bad","message":"${"m".repeat(4097)}"}""",
            """{"title":"Bad","message":null}""",
            """{"title":"Bad","buttons":[]}""",
            """{"title":"Bad","buttons":["One","Two","Three","Four"]}""",
            """{"title":"Bad","buttons":[""]}""",
            """{"title":"Bad","buttons":["${"b".repeat(65)}"]}""",
            """{"title":"Bad","buttons":null}""",
            """{"title":"Bad","extra":1}""",
        )) {
            assertEquals("bad alert $bad", "INVALID_ARGUMENT", codeOf { subject.call("ui.alert", args(bad)) })
        }
    }

    // ---- navigation.* ----

    @Test fun navigationStackGrantsAndValidation() {
        val ui = FakeHostUI()
        val regular = broker(grants = setOf("storage.local"), hostUI = ui, appId = "dev.smush.notes")
        val launcher = broker(grants = setOf("launcher"), hostUI = ui, appId = "dev.smush.launcher")

        val pushed = regular.call("navigation.push", args("""{"screen":"detail","params":{"entryId":"3f2a"}}""")).jsonObject
        assertEquals("detail", pushed["screen"]?.jsonPrimitive?.content)
        assertEquals(2, pushed["depth"]?.jsonPrimitive?.int)

        val replaced = regular.call("navigation.replace", args("""{"screen":"done"}""")).jsonObject
        assertEquals("done", replaced["screen"]?.jsonPrimitive?.content)
        assertEquals(2, replaced["depth"]?.jsonPrimitive?.int)

        val popped = regular.call("navigation.pop", args("{}")).jsonObject
        assertEquals(true, popped["canPop"]?.jsonPrimitive?.boolean)
        assertEquals("root", popped["screen"]?.jsonPrimitive?.content)

        val atRoot = regular.call("navigation.pop", args("{}")).jsonObject
        assertEquals(false, atRoot["canPop"]?.jsonPrimitive?.boolean)
        assertEquals("root", atRoot["screen"]?.jsonPrimitive?.content)

        // Stack depth max 16 (already at depth 1).
        repeat(15) { i ->
            val res = regular.call("navigation.push", args("""{"screen":"step$i"}""")).jsonObject
            assertEquals(i + 2, res["depth"]?.jsonPrimitive?.int)
        }
        assertEquals("INVALID_ARGUMENT", codeOf { regular.call("navigation.push", args("""{"screen":"overflow"}""")) })

        // Invalid screen / params / extra args.
        val tooManyParams = buildJsonObject {
            put("screen", "detail")
            put("params", buildJsonObject { for (i in 0..64) put("k$i", i) })
        }
        assertEquals("INVALID_ARGUMENT", codeOf { regular.call("navigation.push", tooManyParams) })
        for (bad in listOf(
            """{"screen":"DetailScreen"}""",
            """{"screen":""}""",
            """{"screen":"detail","params":null}""",
            """{"screen":"detail","extra":true}""",
        )) {
            assertEquals("bad push $bad", "INVALID_ARGUMENT", codeOf { regular.call("navigation.push", args(bad)) })
        }
        assertEquals("INVALID_ARGUMENT", codeOf { regular.call("navigation.pop", args("""{"extra":1}""")) })

        // navigation.openApp requires launcher grant.
        assertEquals("DENIED", codeOf { regular.call("navigation.openApp", args("""{"appId":"com.example.timer"}""")) })

        val opened = launcher.call(
            "navigation.openApp",
            args("""{"appId":"com.example.idea-inbox","screen":"compose","params":{"draft":"hi"}}"""),
        ).jsonObject
        assertEquals(true, opened["opened"]?.jsonPrimitive?.boolean)
        assertEquals("com.example.idea-inbox", ui.openAppCalls.last().targetAppId)
        assertEquals("compose", ui.openAppCalls.last().screen)

        assertEquals("INVALID_ARGUMENT", codeOf { launcher.call("navigation.openApp", args("""{"appId":"NotValid"}""")) })
        assertEquals("INVALID_ARGUMENT", codeOf { launcher.call("navigation.openApp", args("""{"appId":"com.example.timer","screen":"BadScreen"}""")) })

        ui.openAppError = CapabilityException("NOT_FOUND", "Missing app")
        assertEquals("NOT_FOUND", codeOf { launcher.call("navigation.openApp", args("""{"appId":"com.example.missing"}""")) })
    }

    // ---- apps.listInstalled ----

    @Test fun appsListInstalledRequiresLauncherGrantAndReturnsRegistryFields() {
        val ui = FakeHostUI(
            installedApps = listOf(
                InstalledAppSummary(appId = "com.example.idea-inbox", name = "  Idea Inbox  ", generation = 14),
                InstalledAppSummary(appId = "com.example.timer", name = "Timer", generation = 3, icon = "assets/timer.png"),
                InstalledAppSummary(appId = "invalid_id", name = "Bad", generation = 1),
                InstalledAppSummary(appId = "com.example.zero", name = "Zero", generation = 0),
            ),
        )
        val regular = broker(grants = setOf("storage.local"), hostUI = ui)
        val launcher = broker(grants = setOf("launcher"), hostUI = ui)

        assertEquals("DENIED", codeOf { regular.call("apps.listInstalled", args("{}")) })
        assertEquals(0, ui.listInstalledCalls)

        assertEquals("INVALID_ARGUMENT", codeOf { launcher.call("apps.listInstalled", args("""{"filter":"all"}""")) })
        assertEquals(0, ui.listInstalledCalls)

        val list = launcher.call("apps.listInstalled", args("{}")).jsonArray
        assertEquals(1, ui.listInstalledCalls)
        assertEquals(2, list.size)

        val first = list[0].jsonObject
        assertEquals(setOf("appId", "name", "generation"), first.keys)
        assertEquals("com.example.idea-inbox", first["appId"]?.jsonPrimitive?.content)
        assertEquals("Idea Inbox", first["name"]?.jsonPrimitive?.content)
        assertEquals(14L, first["generation"]?.jsonPrimitive?.long)

        val second = list[1].jsonObject
        assertEquals(setOf("appId", "name", "generation", "icon"), second.keys)
        assertEquals("assets/timer.png", second["icon"]?.jsonPrimitive?.content)
    }
}
