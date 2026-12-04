package com.smush.app

import com.smush.core.CapabilityHostUI
import com.smush.core.InstalledAppSummary
import com.smush.core.KeyValueStorage
import com.smush.core.NavigationAction
import com.smush.core.NotificationRateLimitPrefs
import com.smush.core.PersistentNotificationRateLimiter
import com.smush.core.RecordResult
import java.nio.file.Path
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class HostBridgeNotificationQuotaTest {
    private class MemoryStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) = Unit
        override fun delete(key: String) = Unit
    }

    private class FakeNotificationUI : CapabilityHostUI {
        val postedCount = AtomicInteger(0)
        override fun permissionStatus(kind: String): String = if (kind == "notifications") "granted" else "unavailable"
        override suspend fun requestPermission(kind: String): String = "granted"
        override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) {
            postedCount.incrementAndGet()
        }
        override suspend fun showToast(appId: String, message: String, kind: String?) = Unit
        override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? = null
        override suspend fun navigate(appId: String, action: NavigationAction): JsonObject = JsonObject(emptyMap())
        override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) = Unit
        override suspend fun listInstalledApps(): List<InstalledAppSummary> = emptyList()
        override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? = null
        override suspend fun record(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult =
            RecordResult(cancelled = true)
    }

    private class SharedMapPrefs : NotificationRateLimitPrefs {
        private val data = ConcurrentHashMap<String, String>()
        override fun getString(key: String): String? = data[key]
        override fun putString(key: String, value: String): Boolean {
            data[key] = value
            return true
        }
        override fun remove(key: String): Boolean {
            data.remove(key)
            return true
        }
    }

    @Test fun hourlyLimitPersistsAcrossBridgeRestartsAndConcurrentBridges() {
        val prefs = SharedMapPrefs()
        val clockMs = AtomicLong(1_770_000_000_000L)
        val ui = FakeNotificationUI()
        val sinks = BridgeSinks(
            haptic = { false },
            log = { _, _, _ -> },
            deviceInfo = { JsonObject(emptyMap()) },
            hostUI = ui,
        )

        fun newBridge(appId: String, queue: LinkedBlockingQueue<JsonObject>) = HostBridge(
            storage = MemoryStorage(),
            grants = { setOf("notifications") },
            sinks = sinks,
            appId = appId,
            hostUI = ui,
            notificationLimiter = PersistentNotificationRateLimiter(prefs),
            nowProvider = { clockMs.get() },
        ) { raw ->
            queue.add(Json.parseToJsonElement(raw).jsonObject.getValue("response").jsonObject)
        }

        fun sendRequest(bridge: HostBridge, queue: LinkedBlockingQueue<JsonObject>, title: String): JsonObject {
            bridge.post(
                """{"type":"bridge.request","request":{"v":1,"requestId":"n-${System.nanoTime()}","method":"notifications.request","methodVersion":1,"args":{"title":"$title","body":"Body"}}}""",
            )
            return queue.poll(3, TimeUnit.SECONDS)!!
        }

        val q1 = LinkedBlockingQueue<JsonObject>()
        newBridge("dev.smush.notify", q1).use { bridge1 ->
            repeat(6) { i ->
                assertTrue(sendRequest(bridge1, q1, "First-$i").getValue("ok").jsonPrimitive.boolean)
            }
        }

        // Restart bridge (new HostBridge + new PersistentNotificationRateLimiter over the same prefs).
        clockMs.addAndGet(30_000L)
        val q2 = LinkedBlockingQueue<JsonObject>()
        newBridge("dev.smush.notify", q2).use { bridge2 ->
            repeat(4) { i ->
                assertTrue(sendRequest(bridge2, q2, "Second-$i").getValue("ok").jsonPrimitive.boolean)
            }
            val over = sendRequest(bridge2, q2, "Eleventh")
            assertFalse(over.getValue("ok").jsonPrimitive.boolean)
            assertEquals("QUOTA", over.getValue("error").jsonObject.getValue("code").jsonPrimitive.content)
        }
        assertEquals(10, ui.postedCount.get())

        // Advance past the first hour -> all 10 expire; two concurrent bridges share the 10-slot limit atomically.
        clockMs.addAndGet(3_600_000L)
        val qa = LinkedBlockingQueue<JsonObject>()
        val qb = LinkedBlockingQueue<JsonObject>()
        val bridgeA = newBridge("dev.smush.notify", qa)
        val bridgeB = newBridge("dev.smush.notify", qb)
        val pool = Executors.newFixedThreadPool(2)
        try {
            val fA = pool.submit<List<JsonObject>> { (0 until 8).map { sendRequest(bridgeA, qa, "ConcA-$it") } }
            val fB = pool.submit<List<JsonObject>> { (0 until 8).map { sendRequest(bridgeB, qb, "ConcB-$it") } }
            val all = fA.get(10, TimeUnit.SECONDS) + fB.get(10, TimeUnit.SECONDS)
            val okCount = all.count { it.getValue("ok").jsonPrimitive.boolean }
            val quotaCount = all.count {
                !it.getValue("ok").jsonPrimitive.boolean &&
                    it.getValue("error").jsonObject.getValue("code").jsonPrimitive.content == "QUOTA"
            }
            assertEquals(10, okCount)
            assertEquals(6, quotaCount)
            assertEquals(20, ui.postedCount.get())
        } finally {
            pool.shutdownNow()
            bridgeA.close()
            bridgeB.close()
        }
    }
}
