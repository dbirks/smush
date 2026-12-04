package com.smush.core

import java.util.concurrent.CountDownLatch
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class BridgeDispatcherTest {
    @Test fun requestsUseTheirOwnBrokerAndDefaultDeny() {
        fun broker(grants: Set<String>, value: String) = CapabilityBroker(object : KeyValueStorage {
            override fun get(key: String) = "\"$value\""
            override fun set(key: String, value: String) = Unit
            override fun delete(key: String) = Unit
        }, grants, { JsonNull })
        val responses = LinkedBlockingQueue<JsonObject>()
        fun dispatcher(b: CapabilityBroker) = BridgeDispatcher({ b }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }
        val a = dispatcher(broker(setOf("storage.local"), "app-a"))
        val b = dispatcher(broker(emptySet(), "app-b"))
        try {
            val request = """{"type":"bridge.request","request":{"v":1,"requestId":"1","method":"storage.get","methodVersion":1,"args":{"key":"x"}}}"""
            a.post(request); b.post(request)
            val results = listOf(responses.poll(2, TimeUnit.SECONDS), responses.poll(2, TimeUnit.SECONDS)).filterNotNull()
            assertEquals(2, results.size)
            assertTrue(results.any { it["result"]?.jsonObject?.get("value")?.jsonPrimitive?.content == "app-a" })
            assertTrue(results.any { it["error"]?.jsonObject?.get("code")?.jsonPrimitive?.content == "DENIED" })
        } finally { a.close(); b.close() }
    }

    /** `config.get` is grant-free and offline (CFG-01): the dispatcher answers it from the install's cache. */
    @Test fun configGetIsGrantFreeAndScopedToItsInstall() {
        fun broker(values: String) = CapabilityBroker(
            object : KeyValueStorage {
                override fun get(key: String) = null
                override fun set(key: String, value: String) = Unit
                override fun delete(key: String) = Unit
            },
            emptySet(),
            { JsonNull },
            config = { Json.parseToJsonElement("""{"version":2,"values":$values,"aliases":{}}""") },
        )
        val responses = LinkedBlockingQueue<JsonObject>()
        fun dispatcher(b: CapabilityBroker) = BridgeDispatcher({ b }) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }
        val a = dispatcher(broker("""{"units":"metric"}"""))
        val b = dispatcher(broker("""{"units":"imperial"}"""))
        try {
            val request = """{"type":"bridge.request","request":{"v":1,"requestId":"cfg-1","method":"config.get","methodVersion":1,"args":{}}}"""
            a.post(request); b.post(request)
            val results = listOf(responses.poll(2, TimeUnit.SECONDS), responses.poll(2, TimeUnit.SECONDS)).filterNotNull()
            assertEquals(2, results.size)
            assertTrue(results.all { it.getValue("ok").jsonPrimitive.boolean })
            assertTrue(results.any { it["result"]?.jsonObject?.getValue("values")?.jsonObject?.getValue("units")?.jsonPrimitive?.content == "metric" })
            assertTrue(results.any { it["result"]?.jsonObject?.getValue("values")?.jsonObject?.getValue("units")?.jsonPrimitive?.content == "imperial" })
            assertEquals(setOf("values", "aliases"), results.first().getValue("result").jsonObject.keys)
        } finally { a.close(); b.close() }
    }

    @Test fun blockedAlertDoesNotDelayStorageGetAndNonInteractiveOrderingIsPreserved() {
        val alertEntered = CountDownLatch(1)
        val releaseAlert = CountDownLatch(1)
        val ui = object : CapabilityHostUI {
            override fun permissionStatus(kind: String) = "granted"
            override suspend fun requestPermission(kind: String) = "granted"
            override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) = Unit
            override suspend fun showToast(appId: String, message: String, kind: String?) = Unit
            override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? {
                alertEntered.countDown()
                releaseAlert.await(5, TimeUnit.SECONDS)
                return 0
            }
            override suspend fun navigate(appId: String, action: NavigationAction) = JsonObject(emptyMap())
            override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) = Unit
            override suspend fun listInstalledApps() = emptyList<InstalledAppSummary>()
            override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? = null
            override suspend fun record(appId: String, destination: java.nio.file.Path, maxSeconds: Int, maxBytes: Long) =
                RecordResult(cancelled = true)
        }
        val storage = object : KeyValueStorage {
            private val map = java.util.concurrent.ConcurrentHashMap<String, String>(mapOf("k" to "\"v\""))
            override fun get(key: String): String? = map[key]
            override fun set(key: String, value: String) { map[key] = value }
            override fun delete(key: String) { map.remove(key) }
        }
        val sharedBroker = CapabilityBroker(
            storage = storage,
            grants = setOf("storage.local"),
            deviceInfo = { JsonNull },
            hostUI = ui,
        )
        val responses = LinkedBlockingQueue<JsonObject>()
        val dispatcher = BridgeDispatcher({ sharedBroker }) {
            responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject)
        }
        try {
            dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"alert-1","method":"ui.alert","methodVersion":1,"args":{"title":"Wait"}}}""")
            assertTrue(alertEntered.await(2, TimeUnit.SECONDS))

            dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"set-1","method":"storage.set","methodVersion":1,"args":{"key":"ordered","value":"first"}}}""")
            dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"get-1","method":"storage.get","methodVersion":1,"args":{"key":"ordered"}}}""")

            val r1 = responses.poll(2, TimeUnit.SECONDS)!!
            val r2 = responses.poll(2, TimeUnit.SECONDS)!!
            assertEquals("set-1", r1.getValue("requestId").jsonPrimitive.content)
            assertEquals("get-1", r2.getValue("requestId").jsonPrimitive.content)
            assertTrue(r2.getValue("ok").jsonPrimitive.boolean)
            assertEquals("first", r2.getValue("result").jsonObject.getValue("value").jsonPrimitive.content)

            releaseAlert.countDown()
            val alertResp = responses.poll(2, TimeUnit.SECONDS)!!
            assertEquals("alert-1", alertResp.getValue("requestId").jsonPrimitive.content)
            assertTrue(alertResp.getValue("ok").jsonPrimitive.boolean)
            assertEquals(0, alertResp.getValue("result").jsonObject.getValue("index").jsonPrimitive.int)
        } finally {
            releaseAlert.countDown()
            dispatcher.close()
        }
    }

    @Test fun interactiveMethodsDoNotBlockStorageGet() {
        val methods = listOf(
            "voice.dictate" to """{}""",
            "voice.record" to """{}""",
            "permissions.request" to """{"capability":"notifications"}""",
            "notifications.permission" to """{}""",
        )
        for ((method, rawArgs) in methods) {
            val entered = CountDownLatch(1)
            val release = CountDownLatch(1)
            val calls = AtomicInteger(0)
            val ui = object : CapabilityHostUI {
                override fun permissionStatus(kind: String) = "prompt"
                override suspend fun requestPermission(kind: String): String {
                    entered.countDown(); release.await(5, TimeUnit.SECONDS); return "granted"
                }
                override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) = Unit
                override suspend fun showToast(appId: String, message: String, kind: String?) = Unit
                override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? = null
                override suspend fun navigate(appId: String, action: NavigationAction) = JsonObject(emptyMap())
                override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) = Unit
                override suspend fun listInstalledApps() = emptyList<InstalledAppSummary>()
                override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? {
                    entered.countDown(); release.await(5, TimeUnit.SECONDS); return null
                }
                override suspend fun record(appId: String, destination: java.nio.file.Path, maxSeconds: Int, maxBytes: Long): RecordResult {
                    entered.countDown(); release.await(5, TimeUnit.SECONDS); return RecordResult(cancelled = true)
                }
            }
            val tmpRoot = java.nio.file.Files.createTempDirectory("smush-disp-$method")
            try {
                val sharedBroker = CapabilityBroker(
                    storage = object : KeyValueStorage {
                        override fun get(key: String) = "\"ok\""
                        override fun set(key: String, value: String) = Unit
                        override fun delete(key: String) = Unit
                    },
                    grants = setOf("storage.local", "voice", "notifications"),
                    deviceInfo = { JsonNull },
                    appId = "dev.smush.test",
                    hostUI = ui,
                    voiceRoot = tmpRoot,
                )
                val responses = LinkedBlockingQueue<JsonObject>()
                val dispatcher = BridgeDispatcher({ sharedBroker }) {
                    calls.incrementAndGet()
                    responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject)
                }
                try {
                    dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"inter-1","method":"$method","methodVersion":1,"args":$rawArgs}}""")
                    assertTrue("$method did not start", entered.await(2, TimeUnit.SECONDS))
                    dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"get-fast","method":"storage.get","methodVersion":1,"args":{"key":"x"}}}""")
                    val fast = responses.poll(2, TimeUnit.SECONDS)
                    assertNotNull("storage.get blocked behind $method", fast)
                    assertEquals("get-fast", fast!!.getValue("requestId").jsonPrimitive.content)
                    release.countDown()
                    assertNotNull(responses.poll(2, TimeUnit.SECONDS))
                } finally {
                    release.countDown()
                    dispatcher.close()
                }
            } finally {
                tmpRoot.toFile().deleteRecursively()
            }
        }
    }
}
