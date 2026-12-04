package com.smush.core

import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import java.util.Collections
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

class DebugSessionClientTest {
    private lateinit var server: MockWebServer
    private lateinit var clientTls: HandshakeCertificates
    private lateinit var deviceKey: KeyPair

    private val nextPollCount = AtomicInteger(0)
    private val forceOne401 = AtomicBoolean(false)
    private val force413OnResultOnce = AtomicBoolean(false)
    private val expectedAccessToken = AtomicReference("smush_dat_1")
    private val expectedRefreshToken = AtomicReference("smush_drt_1")
    private val queuedCommands = Collections.synchronizedList(mutableListOf<DebugCommandEnvelope>())
    private val postedBodies = CopyOnWriteArrayList<Pair<String, String>>()
    private val postedPayloads = CopyOnWriteArrayList<Pair<String, DebugCommandResultPayload>>()

    @Before
    fun setUp() {
        deviceKey = KeyPairGenerator.getInstance("EC").apply {
            initialize(ECGenParameterSpec("secp256r1"))
        }.generateKeyPair()

        val leaf = HeldCertificate.Builder()
            .commonName("smush-debug-test")
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName("127.0.0.1")
            .ecdsa256()
            .build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()

        server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.requestUrl?.encodedPath ?: ""
                if (request.method == "POST" && path == "/api/v1/auth/refresh") {
                    val body = Json.parseToJsonElement(request.body.readUtf8()).jsonObject
                    val rt = body["refreshToken"]?.jsonPrimitive?.content
                    if (rt != expectedRefreshToken.get()) {
                        return jsonResp(401, """{"error":{"code":"UNAUTHENTICATED","message":"bad refresh"}}""")
                    }
                    expectedAccessToken.set("smush_dat_rotated")
                    expectedRefreshToken.set("smush_drt_rotated")
                    return jsonResp(
                        200,
                        """{"accessToken":"smush_dat_rotated","refreshToken":"smush_drt_rotated","tokenType":"DPoP","expiresIn":900}""",
                    )
                }

                val auth = request.getHeader("Authorization") ?: ""
                val dpop = request.getHeader("DPoP") ?: ""
                if (!auth.startsWith("DPoP ") || dpop.isBlank()) {
                    return jsonResp(401, """{"error":{"code":"UNAUTHENTICATED","message":"missing dpop"}}""")
                }
                if (forceOne401.compareAndSet(true, false)) {
                    return jsonResp(401, """{"error":{"code":"UNAUTHENTICATED","message":"expired"}}""")
                }
                val token = auth.removePrefix("DPoP ")
                if (token != expectedAccessToken.get()) {
                    return jsonResp(401, """{"error":{"code":"UNAUTHENTICATED","message":"stale token"}}""")
                }

                if (request.method == "GET" && path == "/api/v1/device/debug/next") {
                    nextPollCount.incrementAndGet()
                    val cmd = synchronized(queuedCommands) {
                        if (queuedCommands.isEmpty()) null else queuedCommands.removeAt(0)
                    } ?: return jsonResp(404, """{"error":{"code":"NOT_FOUND","message":"no command available"}}""")
                    return jsonResp(200, DebugJson.encodeToString(DebugCommandEnvelope.serializer(), cmd))
                }

                if (request.method == "POST" && path.startsWith("/api/v1/debug/sessions/") && path.endsWith("/results")) {
                    val sessionId = path.removePrefix("/api/v1/debug/sessions/").removeSuffix("/results")
                    val rawBody = request.body.readUtf8()
                    if (force413OnResultOnce.compareAndSet(true, false)) {
                        return jsonResp(413, """{"error":{"code":"QUOTA","message":"result too large"}}""")
                    }
                    val decoded = DebugJson.decodeFromString(DebugCommandResultPayload.serializer(), rawBody)
                    postedBodies.add(sessionId to rawBody)
                    postedPayloads.add(sessionId to decoded)
                    return jsonResp(200, """{"accepted":true}""")
                }

                return jsonResp(404, """{"error":{"code":"NOT_FOUND","message":"unknown"}}""")
            }
        }
        server.start()
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    private fun jsonResp(code: Int, body: String): MockResponse =
        MockResponse().setResponseCode(code).setHeader("Content-Type", "application/json").setBody(body)

    private fun baseUrl(): String = "https://localhost:${server.port}"

    private fun testOkHttpClient(): OkHttpClient = OkHttpClient.Builder()
        .followRedirects(false)
        .followSslRedirects(false)
        .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
        .build()

    private class InMemorySessionStore(initial: DebugServerSession?) : DebugSessionStore {
        @Volatile var current: DebugServerSession? = initial
        override fun load(): DebugServerSession? = current
        override fun updateTokens(accessToken: String, refreshToken: String?) {
            val prev = current ?: return
            current = prev.copy(
                accessToken = accessToken,
                refreshToken = refreshToken ?: prev.refreshToken,
            )
        }
    }

    private fun newSession(serverId: String? = "srv-alpha"): DebugServerSession = DebugServerSession(
        serverUrl = baseUrl(),
        serverId = serverId,
        deviceId = "dev-1",
        accessToken = expectedAccessToken.get(),
        refreshToken = expectedRefreshToken.get(),
    )

    private fun makeClient(
        sessionStore: DebugSessionStore,
        targetProvider: DebugTargetProvider,
        screenshotSource: AppScreenshotSource? = null,
        logSource: LogSource? = null,
    ): DebugSessionClient {
        val http = testOkHttpClient()
        return DebugSessionClient(
            sessionStore = sessionStore,
            deviceKeyProvider = { deviceKey },
            targetProvider = targetProvider,
            screenshotSource = screenshotSource,
            logSource = logSource,
            configuration = DebugSessionClient.Configuration(
                pollWaitSeconds = 0,
                idleDelaysMs = listOf(15L, 30L),
                errorDelaysMs = listOf(15L, 30L),
            ),
            apiFactory = { session, key ->
                ApiClient(session.serverUrl, key, ApiClient.pinnedClient(session.serverUrl, session.spkiPin, http)) {
                    System.currentTimeMillis() / 1000
                }
            },
        )
    }

    private fun waitUntil(timeoutMs: Long = 5_000L, condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (condition()) return
            Thread.sleep(20L)
        }
        fail("Timed out waiting for condition")
    }

    private fun waitForResult(commandId: String, timeoutMs: Long = 5_000L): Pair<String, DebugCommandResultPayload> {
        waitUntil(timeoutMs) { postedPayloads.any { it.second.commandId == commandId } }
        return postedPayloads.first { it.second.commandId == commandId }
    }

    private class FakeCounterTarget(override val appId: String = "dev.smush.counter") : DebugTarget {
        @Volatile var count = 0
        @Volatile var rev = 1L
        @Volatile override var tree: UiTree? = buildTree(0, 1L)
        val dispatched = CopyOnWriteArrayList<UiEvent>()

        override fun dispatch(event: UiEvent) {
            dispatched.add(event)
            if (event.handlerId == "h1") {
                count++
                rev++
                tree = buildTree(count, rev)
            }
        }

        private fun buildTree(c: Int, r: Long) = UiTree(
            protocol = 1,
            instanceId = "counter-inst",
            revision = r,
            root = UiNode(
                id = "root",
                type = "VStack",
                props = JsonObject(emptyMap()),
                children = listOf(
                    UiNode(
                        id = "count-label",
                        type = "Text",
                        props = buildJsonObject {
                            put("text", c.toString())
                            put("testId", "count-value")
                        },
                        children = emptyList(),
                    ),
                    UiNode(
                        id = "inc-btn",
                        type = "Button",
                        props = buildJsonObject {
                            put("label", "Increment")
                            put("testId", "increment")
                            put("onPress", "h1")
                        },
                        children = emptyList(),
                    ),
                ),
            ),
        )
    }

    // 1. disabledByDefaultDoesNotPoll
    @Test
    fun disabledByDefaultDoesNotPoll() {
        val store = InMemoryRemoteDebuggingStore()
        val session = newSession()
        val key = DebugSessionClient.serverKey(session)
        assertFalse(store.isEnabled(key))

        val client = makeClient(
            sessionStore = InMemorySessionStore(session),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = "dev.smush.counter", target = FakeCounterTarget()) },
        )
        try {
            if (store.isEnabled(key)) {
                client.resumeAfterForeground()
            }
            Thread.sleep(150L)
            assertFalse(client.isEnabled)
            assertFalse(client.isPolling)
            assertEquals(0, nextPollCount.get())
        } finally {
            client.setEnabled(false)
        }
    }

    // 2. persistencePerServerAndSafeModeSuppression
    @Test
    fun persistencePerServerAndSafeModeSuppression() {
        val store = InMemoryRemoteDebuggingStore()
        val sessionA = newSession("srv-alpha")
        val sessionB = DebugServerSession("https://other.smush.invalid:8443", "srv-beta", "dev-1", null, "t", "r")
        val keyA = DebugSessionClient.serverKey(sessionA)
        val keyB = DebugSessionClient.serverKey(sessionB)
        assertEquals("serverId:srv-alpha", keyA)
        assertEquals("serverId:srv-beta", keyB)
        assertTrue(RemoteDebuggingStore.storageKey(keyA).startsWith("smush.remoteDebugging."))

        // Origin fallback normalization when serverId is absent.
        val originKey = DebugSessionClient.serverKey(
            DebugServerSession("HTTPS://Example.COM/path", null, null, null, "t", "r"),
        )
        assertEquals("origin:https://example.com:443", originKey)

        val safeMode = AtomicBoolean(false)
        val sessionStore = InMemorySessionStore(sessionA)
        val client = makeClient(
            sessionStore = sessionStore,
            targetProvider = { DebugTargetState(isSafeMode = safeMode.get(), appId = "dev.smush.counter", target = FakeCounterTarget()) },
        )
        try {
            assertFalse(store.isEnabled(keyA))
            assertFalse(store.isEnabled(keyB))

            store.setEnabled(true, keyA)
            assertTrue(client.startSession(explicit = true))
            waitUntil { client.isPolling }

            // Safe mode stops active debugging without clearing saved preference.
            safeMode.set(true)
            client.setEnabled(false)
            assertFalse(client.startSession(explicit = true))
            assertFalse(client.isEnabled)
            assertFalse(client.isPolling)
            assertTrue(store.isEnabled(keyA))
            assertFalse(store.isEnabled(keyB))

            // Exiting safe mode restores Server A when saved flag is true.
            safeMode.set(false)
            assertTrue(client.resumeAfterForeground())
            waitUntil { client.isPolling }

            // Clear on unpair resets all servers.
            store.clearAll()
            assertFalse(store.isEnabled(keyA))
            assertFalse(store.isEnabled(keyB))
        } finally {
            client.setEnabled(false)
        }
    }

    // 3. snapshotThenTapIncrementsCounter
    @Test
    fun snapshotThenTapIncrementsCounter() {
        val target = FakeCounterTarget()
        val sessionStore = InMemorySessionStore(newSession())
        val client = makeClient(
            sessionStore = sessionStore,
            targetProvider = { DebugTargetState(isSafeMode = false, appId = target.appId, target = target) },
        )
        try {
            forceOne401.set(true)
            queuedCommands.add(DebugCommandEnvelope("cmd-snap-1", "sess-1", "snapshot"))
            assertTrue(client.startSession(explicit = true))

            val (snapSid, snapPayload) = waitForResult("cmd-snap-1")
            assertEquals("sess-1", snapSid)
            assertTrue(snapPayload.ok)
            assertEquals("smush_dat_rotated", sessionStore.load()?.accessToken)

            val elements = snapPayload.result!!.jsonObject.getValue("elements").jsonArray
            val incElem = elements.first { it.jsonObject["testId"]?.jsonPrimitive?.content == "increment" }.jsonObject
            val buttonRef = incElem.getValue("ref").jsonPrimitive.content

            queuedCommands.add(
                DebugCommandEnvelope("cmd-inspect-1", "sess-1", "inspect", buildJsonObject { put("ref", buttonRef) }),
            )
            val (_, inspectPayload) = waitForResult("cmd-inspect-1")
            assertTrue(inspectPayload.ok)
            assertEquals("inc-btn", inspectPayload.result!!.jsonObject.getValue("id").jsonPrimitive.content)

            queuedCommands.add(
                DebugCommandEnvelope("cmd-tap-1", "sess-1", "tap", buildJsonObject { put("ref", buttonRef) }),
            )
            val (_, tapPayload) = waitForResult("cmd-tap-1")
            assertTrue(tapPayload.ok)
            assertTrue(tapPayload.result!!.jsonObject.getValue("tapped").jsonPrimitive.boolean)
            assertEquals(1, target.count)
            assertEquals(2L, target.tree!!.revision)

            // Snapshot after tap sees updated counter value "1".
            queuedCommands.add(DebugCommandEnvelope("cmd-snap-2", "sess-1", "snapshot"))
            val (_, snap2Payload) = waitForResult("cmd-snap-2")
            assertTrue(snap2Payload.ok)
            val elems2 = snap2Payload.result!!.jsonObject.getValue("elements").jsonArray
            val valElem = elems2.first { it.jsonObject["testId"]?.jsonPrimitive?.content == "count-value" }.jsonObject
            assertEquals("1", valElem.getValue("text").jsonPrimitive.content)
        } finally {
            client.setEnabled(false)
        }
    }

    // 4. unknownKindAndEvalAreRejected
    @Test
    fun unknownKindAndEvalAreRejected() {
        val noTreeTarget = object : DebugTarget {
            override val appId = "dev.smush.counter"
            override val tree: UiTree? = null
            override fun dispatch(event: UiEvent) {}
        }
        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = "dev.smush.counter", target = noTreeTarget) },
        )

        val evalRes = client.execute(
            DebugCommandEnvelope("cmd-eval", "sess-1", "eval", buildJsonObject { put("code", "1+1") }),
        )
        assertFalse(evalRes.ok)
        assertEquals(DebugErrorCode.INVALID_ARGUMENT, evalRes.error?.code)

        val unknownRes = client.execute(DebugCommandEnvelope("cmd-unk", "sess-1", "dumpStorage"))
        assertFalse(unknownRes.ok)
        assertEquals(DebugErrorCode.INVALID_ARGUMENT, unknownRes.error?.code)

        val shotRes = client.execute(DebugCommandEnvelope("cmd-shot", "sess-1", "screenshot"))
        assertFalse(shotRes.ok)
        assertEquals(DebugErrorCode.UNAVAILABLE, shotRes.error?.code)
    }

    // 5. crossAppRefIsRejected & staleRefIsRejected
    @Test
    fun crossAppRefAndStaleRefAreRejected() {
        val targetA = FakeCounterTarget("dev.smush.counter")
        val targetB = FakeCounterTarget("dev.smush.hello")
        val currentTarget = AtomicReference<DebugTarget>(targetA)

        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = {
                val t = currentTarget.get()
                DebugTargetState(isSafeMode = false, appId = t.appId, target = t)
            },
        )

        val snapA = client.execute(DebugCommandEnvelope("s1", "sess-1", "snapshot"))
        assertTrue(snapA.ok)
        val incRefA = snapA.result!!.jsonObject.getValue("elements").jsonArray
            .first { it.jsonObject["testId"]?.jsonPrimitive?.content == "increment" }
            .jsonObject.getValue("ref").jsonPrimitive.content

        // Bump revision via tap; old ref is now stale.
        assertTrue(client.execute(DebugCommandEnvelope("t1", "sess-1", "tap", buildJsonObject { put("ref", incRefA) })).ok)
        val staleTap = client.execute(DebugCommandEnvelope("t2", "sess-1", "tap", buildJsonObject { put("ref", incRefA) }))
        assertFalse(staleTap.ok)
        assertEquals(DebugErrorCode.STALE_REVISION, staleTap.error?.code)

        // Fresh snapshot on A, then switch active app to B.
        val snapA2 = client.execute(DebugCommandEnvelope("s2", "sess-1", "snapshot"))
        val incRefA2 = snapA2.result!!.jsonObject.getValue("elements").jsonArray
            .first { it.jsonObject["testId"]?.jsonPrimitive?.content == "increment" }
            .jsonObject.getValue("ref").jsonPrimitive.content

        currentTarget.set(targetB)

        val crossTap = client.execute(DebugCommandEnvelope("ct1", "sess-1", "tap", buildJsonObject { put("ref", incRefA2) }))
        assertFalse(crossTap.ok)
        assertEquals(DebugErrorCode.STALE_REVISION, crossTap.error?.code)

        val crossInspect = client.execute(DebugCommandEnvelope("ci1", "sess-1", "inspect", buildJsonObject { put("ref", incRefA2) }))
        assertFalse(crossInspect.ok)
        assertEquals(DebugErrorCode.STALE_REVISION, crossInspect.error?.code)

        val crossAppSnap = client.execute(
            DebugCommandEnvelope("cs1", "sess-1", "snapshot", buildJsonObject { put("appId", "dev.smush.counter") }),
        )
        assertFalse(crossAppSnap.ok)
        assertEquals(DebugErrorCode.DENIED, crossAppSnap.error?.code)
    }

    // 6. inputScrollAndWaitAreBounded
    @Test
    fun inputScrollAndWaitAreBounded() {
        assertEquals(3_000, DebugSessionClient.clampWaitTimeoutMs(null))
        assertEquals(10_000, DebugSessionClient.clampWaitTimeoutMs(50_000.0))
        assertEquals(10, DebugSessionClient.clampWaitTimeoutMs(1.0))
        for (bad in listOf(-5.0, Double.NaN, Double.POSITIVE_INFINITY)) {
            try {
                DebugSessionClient.clampWaitTimeoutMs(bad)
                fail("Expected DebugCommandException for $bad")
            } catch (e: DebugCommandException) {
                assertEquals(DebugErrorCode.INVALID_ARGUMENT, e.code)
            }
        }

        val interactiveTarget = object : DebugTarget {
            override val appId = "dev.smush.interactive"
            @Volatile var rev = 1L
            @Volatile var note = ""
            @Volatile var endReached = false
            @Volatile override var tree: UiTree? = buildTree()

            override fun dispatch(event: UiEvent) {
                when (event.handlerId) {
                    "h1" -> note = event.payload?.get("value")?.jsonPrimitive?.content ?: ""
                    "h2" -> note = (event.payload?.get("value")?.jsonPrimitive?.content ?: "") + "!"
                    "h3" -> endReached = true
                }
                rev++
                tree = buildTree()
            }

            private fun buildTree() = UiTree(
                protocol = 1,
                instanceId = "interactive-1",
                revision = rev,
                root = UiNode(
                    id = "screen",
                    type = "Screen",
                    props = buildJsonObject { put("title", "Form") },
                    children = listOf(
                        UiNode(
                            id = "input-1",
                            type = "TextInput",
                            props = buildJsonObject {
                                put("value", note)
                                put("testId", "note-input")
                                put("onChange", "h1")
                                put("onSubmit", "h2")
                            },
                            children = emptyList(),
                        ),
                        UiNode(
                            id = "list-1",
                            type = "List",
                            props = buildJsonObject {
                                put("testId", "items-list")
                                put("onEndReached", "h3")
                            },
                            children = listOf(
                                UiNode(
                                    id = "status-txt",
                                    type = "Text",
                                    props = buildJsonObject {
                                        put("text", note + if (endReached) "|end" else "")
                                        put("testId", "status-txt")
                                    },
                                    children = emptyList(),
                                ),
                            ),
                        ),
                    ),
                ),
            )
        }

        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = interactiveTarget.appId, target = interactiveTarget) },
        )

        val snap1 = client.execute(DebugCommandEnvelope("s1", "sess-1", "snapshot"))
        val elems1 = snap1.result!!.jsonObject.getValue("elements").jsonArray
        val inputRef = elems1.first { it.jsonObject["testId"]?.jsonPrimitive?.content == "note-input" }
            .jsonObject.getValue("ref").jsonPrimitive.content

        // Oversized input (> 4096 B) rejected.
        val oversized = "a".repeat(DebugProtocol.MAX_INPUT_BYTES + 1)
        val tooBig = client.execute(
            DebugCommandEnvelope("in-big", "sess-1", "input", buildJsonObject {
                put("ref", inputRef)
                put("text", oversized)
            }),
        )
        assertFalse(tooBig.ok)
        assertEquals(DebugErrorCode.INVALID_ARGUMENT, tooBig.error?.code)

        // Valid input + submit.
        val inOk = client.execute(
            DebugCommandEnvelope("in-ok", "sess-1", "input", buildJsonObject {
                put("ref", inputRef)
                put("text", "hello")
                put("submit", true)
            }),
        )
        assertTrue(inOk.ok)

        val waitOk = client.execute(
            DebugCommandEnvelope("w-ok", "sess-1", "wait", buildJsonObject {
                put("text", "hello!")
                put("timeoutMs", 1_000)
            }),
        )
        assertTrue(waitOk.ok)
        assertTrue(waitOk.result!!.jsonObject.getValue("found").jsonPrimitive.boolean)

        // Fresh snapshot for scroll.
        val snap2 = client.execute(DebugCommandEnvelope("s2", "sess-1", "snapshot"))
        val elems2 = snap2.result!!.jsonObject.getValue("elements").jsonArray
        val listRef = elems2.first { it.jsonObject["testId"]?.jsonPrimitive?.content == "items-list" }
            .jsonObject.getValue("ref").jsonPrimitive.content

        val badScroll = client.execute(
            DebugCommandEnvelope("sc-bad", "sess-1", "scroll", buildJsonObject {
                put("ref", listRef)
                put("direction", "diagonal")
            }),
        )
        assertFalse(badScroll.ok)
        assertEquals(DebugErrorCode.INVALID_ARGUMENT, badScroll.error?.code)

        val scrollOk = client.execute(
            DebugCommandEnvelope("sc-ok", "sess-1", "scroll", buildJsonObject {
                put("ref", listRef)
                put("direction", "down")
            }),
        )
        assertTrue(scrollOk.ok)

        val waitEnd = client.execute(
            DebugCommandEnvelope("w-end", "sess-1", "wait", buildJsonObject {
                put("text", "hello!|end")
                put("timeoutMs", 1_000)
            }),
        )
        assertTrue(waitEnd.ok)

        val waitMiss = client.execute(
            DebugCommandEnvelope("w-miss", "sess-1", "wait", buildJsonObject {
                put("text", "never-appears")
                put("timeoutMs", 40)
            }),
        )
        assertFalse(waitMiss.ok)
        assertEquals(DebugErrorCode.TIMEOUT, waitMiss.error?.code)
    }

    // 7. logsAreScopedAndCapped
    @Test
    fun logsAreScopedAndCapped() {
        val entries = mutableListOf<DebugLogEntry>()
        for (i in 1..250) {
            entries.add(DebugLogEntry("2026-12-04T00:00:00Z", "info", "appB-$i", "dev.smush.other"))
            entries.add(DebugLogEntry("2026-12-04T00:00:00Z", "info", "appA-$i", "dev.smush.counter"))
        }
        val logSource = object : LogSource {
            override fun recentLogs(appId: String?, limit: Int): List<DebugLogEntry> = entries
        }
        val target = FakeCounterTarget("dev.smush.counter")
        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = target.appId, target = target) },
            logSource = logSource,
        )

        val res = client.execute(
            DebugCommandEnvelope("logs-1", "sess-1", "logs", buildJsonObject { put("limit", 500) }),
        )
        assertTrue(res.ok)
        val logs = res.result!!.jsonObject.getValue("logs").jsonArray
        assertEquals(200, logs.size)
        assertTrue(logs.all { it.jsonObject.getValue("message").jsonPrimitive.content.startsWith("appA-") })
        assertEquals("appA-250", logs.last().jsonObject.getValue("message").jsonPrimitive.content)
        assertEquals("appA-51", logs.first().jsonObject.getValue("message").jsonPrimitive.content)

        val zeroRes = client.execute(
            DebugCommandEnvelope("logs-0", "sess-1", "logs", buildJsonObject { put("limit", 0) }),
        )
        assertTrue(zeroRes.ok)
        assertEquals(0, zeroRes.result!!.jsonObject.getValue("logs").jsonArray.size)
    }

    // 8. screenshotHonoursEnvelopeBudget
    @Test
    fun screenshotHonoursEnvelopeBudget() {
        val widthsTried = mutableListOf<Int>()
        val downscaled = DebugSessionClient.downscaleToFit(
            initialWidth = 1000,
            initialHeight = 1000,
            maxBytes = DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES,
        ) { w, _ ->
            widthsTried.add(w)
            if (w >= 600) {
                ByteArray(DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES + 100_000)
            } else {
                DebugProtocol.PNG_MAGIC + ByteArray(32_000)
            }
        }
        assertTrue(widthsTried.size >= 2)
        assertTrue(downscaled.width < 600)
        assertTrue(downscaled.pngBytes.size <= DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES)

        try {
            DebugSessionClient.downscaleToFit(512, 512, maxBytes = 24_000) { _, _ -> ByteArray(30_000) }
            fail("Expected QUOTA exception when image cannot fit")
        } catch (e: DebugCommandException) {
            assertEquals(DebugErrorCode.QUOTA, e.code)
        }

        // Server 413 on result upload must trigger a QUOTA failure re-post.
        val target = FakeCounterTarget()
        val pngBytes = DebugProtocol.PNG_MAGIC + ByteArray(64) { 0x42 }
        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = target.appId, target = target) },
            screenshotSource = object : AppScreenshotSource {
                override fun capture(maxBytes: Int) = RenderedScreenshot(pngBytes, 200, 300)
            },
        )
        try {
            force413OnResultOnce.set(true)
            queuedCommands.add(DebugCommandEnvelope("shot-413", "sess-413", "screenshot"))
            assertTrue(client.startSession(explicit = true))

            val (_, posted) = waitForResult("shot-413")
            assertFalse(posted.ok)
            assertEquals(DebugErrorCode.QUOTA, posted.error?.code)
        } finally {
            client.setEnabled(false)
        }
    }

    // 9. backgroundCloseIsLatched
    @Test
    fun backgroundCloseIsLatched() {
        val target = FakeCounterTarget()
        val sessionStore = InMemorySessionStore(newSession("srv-bg-alpha"))
        val client = makeClient(
            sessionStore = sessionStore,
            targetProvider = { DebugTargetState(isSafeMode = false, appId = target.appId, target = target) },
        )
        try {
            queuedCommands.add(DebugCommandEnvelope("bg-snap-1", "sess-bg", "snapshot"))
            assertTrue(client.startSession(explicit = true))
            val (_, snap) = waitForResult("bg-snap-1")
            assertTrue(snap.ok)

            client.closeForBackground()

            assertFalse(client.isEnabled)
            assertFalse(client.isPolling)
            assertTrue(client.isClosedForBackground)

            val execAfter = client.execute(DebugCommandEnvelope("bg-exec", "sess-bg", "snapshot"))
            assertFalse(execAfter.ok)
            assertEquals(DebugErrorCode.UNAVAILABLE, execAfter.error?.code)

            Thread.sleep(80L)
            val pollsAtClose = nextPollCount.get()
            queuedCommands.add(DebugCommandEnvelope("bg-queued", "sess-bg", "snapshot"))
            Thread.sleep(160L)
            assertTrue(nextPollCount.get() - pollsAtClose <= 1)
            assertTrue(queuedCommands.any { it.id == "bg-queued" })
            assertFalse(postedPayloads.any { it.second.commandId == "bg-queued" })

            // Non-explicit restore and same-pairing foreground resume stay refused.
            assertFalse(client.startSession(explicit = false))
            assertFalse(client.resumeAfterForeground())
            assertFalse(client.isPolling)

            // Explicit start reopens and drains the queued command.
            assertTrue(client.startSession(explicit = true))
            assertFalse(client.isClosedForBackground)
            val (_, drained) = waitForResult("bg-queued")
            assertTrue(drained.ok)

            // Close again, then re-pair to a different server key -> resumeAfterForeground un-latches.
            client.closeForBackground()
            assertTrue(client.isClosedForBackground)
            sessionStore.current = newSession("srv-bg-beta")
            assertTrue(client.resumeAfterForeground())
            assertFalse(client.isClosedForBackground)
            assertTrue(client.isEnabled)
        } finally {
            client.setEnabled(false)
        }
    }

    // 10. clientEncodesEnvelopeShape
    @Test
    fun clientEncodesEnvelopeShape() {
        val target = FakeCounterTarget()
        val pngBytes = DebugProtocol.PNG_MAGIC + byteArrayOf(1, 2, 3, 4, 5, 6, 7, 8)
        val client = makeClient(
            sessionStore = InMemorySessionStore(newSession()),
            targetProvider = { DebugTargetState(isSafeMode = false, appId = target.appId, target = target) },
            screenshotSource = object : AppScreenshotSource {
                override fun capture(maxBytes: Int) = RenderedScreenshot(pngBytes, 320, 480)
            },
        )
        try {
            queuedCommands.add(DebugCommandEnvelope("cmd-shape", "sess-shape", "screenshot"))
            assertTrue(client.startSession(explicit = true))
            waitUntil { postedBodies.any { it.first == "sess-shape" } }

            val rawJson = postedBodies.first { it.first == "sess-shape" }.second
            val obj = Json.parseToJsonElement(rawJson).jsonObject
            assertEquals("cmd-shape", obj.getValue("commandId").jsonPrimitive.content)
            assertTrue(obj.getValue("ok").jsonPrimitive.boolean)
            assertFalse(obj.containsKey("error"))

            val resObj = obj.getValue("result").jsonObject
            assertEquals(setOf("png", "mimeType", "bytes", "width", "height"), resObj.keys)
            assertEquals("image/png", resObj.getValue("mimeType").jsonPrimitive.content)
            assertEquals(pngBytes.size, resObj.getValue("bytes").jsonPrimitive.int)
            assertEquals(320, resObj.getValue("width").jsonPrimitive.int)
            assertEquals(480, resObj.getValue("height").jsonPrimitive.int)
            val decoded = Base64.getDecoder().decode(resObj.getValue("png").jsonPrimitive.content)
            assertArrayEquals(pngBytes, decoded)
        } finally {
            client.setEnabled(false)
        }
    }
}
