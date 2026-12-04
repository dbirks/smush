package com.smush.core

import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.net.ConnectException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.util.concurrent.CancellationException
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlin.coroutines.Continuation
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.SocketPolicy
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.*
import org.junit.Test

class ServerCapabilityMethodsTest {
    private val appId = "dev.smush.servercaps"
    private val appUuid = "11111111-2222-4333-8444-555555555555"
    private val sampleJobId = "3f2a1b6c-0d0e-4a5b-8c9d-000000000001"
    private val allServerGrants = setOf("jobs.submit", "connections", "ai.chat", "backend")

    private data class RecordedCall(
        val method: String,
        val args: JsonObject,
        val appId: String,
        val appUuid: String,
        val idempotencyKey: String?,
    )

    private class FakeServerCapabilityClient(
        var handler: (RecordedCall) -> JsonElement = { buildJsonObject { put("ok", true) } },
    ) : ServerCapabilityClient {
        val calls = mutableListOf<RecordedCall>()

        override suspend fun call(
            method: String,
            args: JsonObject,
            appId: String,
            appUuid: String,
            idempotencyKey: String?,
        ): JsonElement {
            val recorded = RecordedCall(method, args, appId, appUuid, idempotencyKey)
            calls += recorded
            return handler(recorded)
        }
    }

    private class MemoryStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) = Unit
        override fun delete(key: String) = Unit
    }

    private fun androidInfo() = buildJsonObject {
        put("platform", "android")
        put("screenClass", "compact")
        put("runtimeVersion", "1.0.0")
        put("sdkVersion", "1.0.0")
        put("locale", "en-US")
    }

    private fun broker(
        grants: Set<String> = allServerGrants,
        serverClient: ServerCapabilityClient? = null,
        appId: String = this.appId,
        appUuid: String? = this.appUuid,
    ) = CapabilityBroker(
        storage = MemoryStorage(),
        grants = grants,
        deviceInfo = { androidInfo() },
        serverClient = serverClient,
        appId = appId,
        appUuid = appUuid,
    )

    private fun args(raw: String): JsonObject = Json.parseToJsonElement(raw).jsonObject

    private fun codeOf(block: () -> Any?): String =
        runCatching(block).exceptionOrNull()?.let { (it as? CapabilityException)?.code ?: "OTHER:${it::class.java.simpleName}" }
            ?: "OK"

    private fun <T> runSuspend(block: suspend () -> T): T {
        var result: Result<T>? = null
        block.startCoroutine(object : Continuation<T> {
            override val context: CoroutineContext get() = EmptyCoroutineContext
            override fun resumeWith(outcome: Result<T>) {
                result = outcome
            }
        })
        return result!!.getOrThrow()
    }

    private fun newKeyPair() =
        KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()

    private fun startTlsServer(): Triple<MockWebServer, HandshakeCertificates, HeldCertificate> {
        val leaf = HeldCertificate.Builder().addSubjectAlternativeName("localhost").ecdsa256().build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        val clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        val server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.start()
        return Triple(server, clientTls, leaf)
    }

    // ---- Fake Client Broker Tests ----

    @Test fun deniedWithoutGrantAndUnavailableWhenServerClientIsNull() {
        val sampleCalls = listOf(
            "jobs.submit" to """{"type":"work.run","input":{"a":1},"idempotencyKey":"idem-0001"}""",
            "jobs.get" to """{"id":"$sampleJobId"}""",
            "jobs.list" to """{}""",
            "jobs.cancel" to """{"id":"$sampleJobId"}""",
            "connections.list" to """{}""",
            "connections.request" to """{"alias":"weather","method":"GET","path":"/v1/forecast"}""",
            "ai.chat" to """{"messages":[{"role":"user","content":"hi"}]}""",
            "backend.request" to """{"method":"GET","path":"/v1/items"}""",
        )

        val ungranted = broker(grants = emptySet(), serverClient = null)
        val grantedNullClient = broker(grants = allServerGrants, serverClient = null)

        for ((method, rawArgs) in sampleCalls) {
            assertEquals("$method without grant must fail with DENIED", "DENIED", codeOf { ungranted.call(method, args(rawArgs)) })
            assertEquals("$method with grant and null client must fail with UNAVAILABLE", "UNAVAILABLE", codeOf { grantedNullClient.call(method, args(rawArgs)) })
        }
        // Grant check runs before argument validation so ungranted invalid calls still fail with DENIED.
        assertEquals("DENIED", codeOf { ungranted.call("jobs.get", args("""{"id":"bad"}""")) })
    }

    @Test fun fakeClientDispatchesAllEightMethodsAndResolvesIdempotencyKeys() {
        val fake = FakeServerCapabilityClient { call ->
            when (call.method) {
                "jobs.submit" -> Json.parseToJsonElement("""{"id":"$sampleJobId","state":"queued"}""")
                "jobs.get" -> Json.parseToJsonElement("""{"id":"$sampleJobId","type":"work.run","state":"succeeded","attempts":1,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:05Z"}""")
                "jobs.list" -> Json.parseToJsonElement("""{"jobs":[]}""")
                "jobs.cancel" -> Json.parseToJsonElement("""{"id":"$sampleJobId","state":"cancelled"}""")
                "connections.list" -> Json.parseToJsonElement("""[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1/forecast"]}]""")
                "connections.request" -> Json.parseToJsonElement("""{"status":200,"headers":{},"body":{"tempC":4},"truncated":false}""")
                "ai.chat" -> Json.parseToJsonElement("""{"content":"ok","model":"fake-1","finishReason":"stop"}""")
                "backend.request" -> Json.parseToJsonElement("""{"status":201,"headers":{},"body":{"id":"1"}}""")
                else -> throw CapabilityException("UNAVAILABLE", "unexpected")
            }
        }
        val b = broker(serverClient = fake, appUuid = appUuid.uppercase())

        val r1 = b.call("jobs.submit", args("""{"type":"work.run","input":{"day":"2026-02-03"},"idempotencyKey":"idem-0001"}""")).jsonObject
        assertEquals("queued", r1.getValue("state").jsonPrimitive.content)

        val r2 = b.call("jobs.get", args("""{"id":"$sampleJobId"}""")).jsonObject
        assertEquals(1, r2.getValue("attempts").jsonPrimitive.int)

        val r3 = b.call("jobs.list", args("""{"state":"running","limit":10}""")).jsonObject
        assertEquals(0, r3.getValue("jobs").jsonArray.size)

        val r4 = b.call("jobs.cancel", args("""{"id":"$sampleJobId"}""")).jsonObject
        assertEquals("cancelled", r4.getValue("state").jsonPrimitive.content)

        val r5 = b.call("connections.list", args("""{}""")).jsonArray
        assertEquals("weather", r5.first().jsonObject.getValue("alias").jsonPrimitive.content)

        val r6 = b.call("connections.request", args("""{"alias":"weather","method":"GET","path":"/v1/forecast"}""")).jsonObject
        assertEquals(200, r6.getValue("status").jsonPrimitive.int)

        val r7 = b.call("ai.chat", args("""{"messages":[{"role":"user","content":"Hello"}]}""")).jsonObject
        assertEquals("ok", r7.getValue("content").jsonPrimitive.content)

        val r8 = b.call("backend.request", args("""{"method":"POST","path":"/v1/entries","body":{"body":"idea"},"idempotencyKey":"idem-back-1"}""")).jsonObject
        assertEquals(201, r8.getValue("status").jsonPrimitive.int)

        assertEquals(8, fake.calls.size)
        assertTrue(fake.calls.all { it.appId == appId && it.appUuid == appUuid })
        assertEquals("idem-0001", fake.calls[0].idempotencyKey)
        assertNull(fake.calls[1].idempotencyKey)
        assertNull(fake.calls[2].idempotencyKey)
        assertFalse(fake.calls[3].idempotencyKey.isNullOrBlank())
        assertNull(fake.calls[4].idempotencyKey)
        assertFalse(fake.calls[5].idempotencyKey.isNullOrBlank())
        assertFalse(fake.calls[6].idempotencyKey.isNullOrBlank())
        assertEquals("idem-back-1", fake.calls[7].idempotencyKey)

        // ai.models stays unsupported -> UNAVAILABLE
        assertEquals("UNAVAILABLE", codeOf { b.call("ai.models", args("""{}""")) })
    }

    @Test fun invalidArgumentsAreRejectedBeforeCallingServerClient() {
        val fake = FakeServerCapabilityClient()
        val b = broker(serverClient = fake)

        val invalid = listOf(
            "jobs.submit" to """{"type":"BAD","input":1,"idempotencyKey":"idem-0001"}""",
            "jobs.submit" to """{"type":"work.run","input":1,"idempotencyKey":"short"}""",
            "jobs.submit" to """{"type":"work.run","idempotencyKey":"idem-0001"}""",
            "jobs.submit" to """{"type":"work.run","input":1,"idempotencyKey":"idem-0001","extra":true}""",
            "jobs.get" to """{"id":"not-a-uuid"}""",
            "jobs.get" to """{"id":"${sampleJobId.uppercase()}"}""",
            "jobs.list" to """{"limit":201}""",
            "jobs.list" to """{"limit":"10"}""",
            "jobs.list" to """{"state":"bogus"}""",
            "jobs.list" to """{"cursor":"${"x".repeat(257)}"}""",
            "jobs.cancel" to """{"id":"not-a-uuid"}""",
            "connections.list" to """{"unexpected":1}""",
            "connections.request" to """{"alias":"weather","method":"TRACE","path":"/v1"}""",
            "connections.request" to """{"alias":"weather","method":"GET","path":"no-leading-slash"}""",
            "connections.request" to """{"alias":"weather","method":"GET","path":"/../secret"}""",
            "connections.request" to """{"alias":"weather","method":"GET","path":"/v1","query":{"bad key":"1"}}""",
            "ai.chat" to """{"messages":[]}""",
            "ai.chat" to """{"messages":[{"role":"tool","content":"hi"}]}""",
            "ai.chat" to """{"messages":[{"role":"user","content":""}]}""",
            "ai.chat" to """{"messages":[{"role":"user","content":"hi"}],"maxTokens":5000}""",
            "backend.request" to """{"method":"GET","path":"/../secret"}""",
            "backend.request" to """{"method":"POST","path":"/v1","idempotencyKey":"bad"}""",
        )

        for ((method, rawArgs) in invalid) {
            assertEquals("$method $rawArgs", "INVALID_ARGUMENT", codeOf { b.call(method, args(rawArgs)) })
        }
        assertEquals(0, fake.calls.size)
    }

    @Test fun missingOrNonUuidAppUuidReturnsUnavailableWithoutCallingClient() {
        val fake = FakeServerCapabilityClient()
        val noUuid = broker(serverClient = fake, appId = "demo:counter", appUuid = null)
        assertEquals("UNAVAILABLE", codeOf { noUuid.call("connections.list", args("""{}""")) })
        val emptyUuid = broker(serverClient = fake, appId = appUuid, appUuid = "")
        assertEquals("UNAVAILABLE", codeOf { emptyUuid.call("connections.list", args("""{}""")) })
        assertEquals(0, fake.calls.size)
    }

    @Test fun capabilitiesStatusReflectsServerClientAndAppUuid() {
        val fake = FakeServerCapabilityClient()

        val unconfigured = broker(serverClient = null).call("capabilities.status", args("""{"method":"ai.chat"}""")).jsonObject
        assertEquals(true, unconfigured["supported"]?.jsonPrimitive?.boolean)
        assertEquals(false, unconfigured["configured"]?.jsonPrimitive?.boolean)
        assertEquals(true, unconfigured["granted"]?.jsonPrimitive?.boolean)
        assertEquals(false, unconfigured["available"]?.jsonPrimitive?.boolean)
        assertEquals("not_configured", unconfigured["reason"]?.jsonPrimitive?.content)

        val missingUuid = broker(serverClient = fake, appId = "demo:counter", appUuid = null)
            .call("capabilities.status", args("""{"method":"ai.chat"}""")).jsonObject
        assertEquals(false, missingUuid["configured"]?.jsonPrimitive?.boolean)
        assertEquals("not_configured", missingUuid["reason"]?.jsonPrimitive?.content)

        val ready = broker(serverClient = fake).call("capabilities.status", args("""{"method":"ai.chat"}""")).jsonObject
        assertEquals(true, ready["supported"]?.jsonPrimitive?.boolean)
        assertEquals(true, ready["configured"]?.jsonPrimitive?.boolean)
        assertEquals(true, ready["granted"]?.jsonPrimitive?.boolean)
        assertEquals(true, ready["available"]?.jsonPrimitive?.boolean)
        assertNull(ready["reason"])

        val ungranted = broker(grants = emptySet(), serverClient = fake)
            .call("capabilities.status", args("""{"method":"ai.chat"}""")).jsonObject
        assertEquals(true, ungranted["supported"]?.jsonPrimitive?.boolean)
        assertEquals(false, ungranted["granted"]?.jsonPrimitive?.boolean)
        assertEquals("not_granted", ungranted["reason"]?.jsonPrimitive?.content)
    }

    @Test fun brokerMapsThrownErrorsFromServerClient() {
        var nextError: Throwable = RuntimeException("unset")
        val fake = FakeServerCapabilityClient { throw nextError }
        val b = broker(serverClient = fake)

        val cases = listOf(
            ApiException(400, "INVALID_ARGUMENT", null, "bad") to "INVALID_ARGUMENT",
            ApiException(401, "UNAUTHENTICATED", null, "unauth") to "DENIED",
            ApiException(403, "FORBIDDEN", null, "forbidden") to "DENIED",
            ApiException(404, "NOT_FOUND", null, "missing") to "NOT_FOUND",
            ApiException(408, "TIMEOUT", null, "timeout") to "TIMEOUT",
            ApiException(409, "CONFLICT", null, "conflict") to "CONFLICT",
            ApiException(413, "HTTP_413", null, "too large") to "QUOTA",
            ApiException(422, "INCOMPATIBLE", null, "incompatible") to "INCOMPATIBLE",
            ApiException(422, "VALIDATION", null, "unprocessable") to "INVALID_ARGUMENT",
            ApiException(429, "QUOTA", null, "rate limit") to "QUOTA",
            ApiException(500, "HTTP_500", null, "server") to "INTERNAL",
            ApiException(503, "UNAVAILABLE", null, "down") to "UNAVAILABLE",
            ApiException(503, "OFFLINE", null, "offline") to "OFFLINE",
            ApiException(504, "TIMEOUT", null, "gw timeout") to "TIMEOUT",
            SocketTimeoutException("read timed out") to "TIMEOUT",
            UnknownHostException("dns") to "OFFLINE",
            ConnectException("refused") to "OFFLINE",
            ServerPinMismatchException("example.invalid", "pin mismatch", null) to "UNAVAILABLE",
            CancellationException("cancelled") to "CANCELLED",
        )

        for ((thrown, expected) in cases) {
            nextError = thrown
            assertEquals("$thrown -> $expected", expected, codeOf { b.call("jobs.get", args("""{"id":"$sampleJobId"}""")) })
        }
    }

    @Test fun bridgeDispatcherBridgesServerCallsOffCallingThread() {
        val fake = FakeServerCapabilityClient { call ->
            assertEquals("connections.list", call.method)
            Json.parseToJsonElement("""[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1"]}]""")
        }
        val responses = LinkedBlockingQueue<JsonObject>()
        val dispatcher = BridgeDispatcher({ broker(serverClient = fake) }) { raw ->
            responses.put(Json.parseToJsonElement(raw).jsonObject.getValue("response").jsonObject)
        }
        try {
            dispatcher.post("""{"type":"bridge.request","request":{"v":1,"requestId":"srv-1","method":"connections.list","methodVersion":1,"args":{}}}""")
            val resp = responses.poll(2, TimeUnit.SECONDS)!!
            assertTrue(resp.getValue("ok").jsonPrimitive.boolean)
            assertEquals("weather", resp.getValue("result").jsonArray.first().jsonObject.getValue("alias").jsonPrimitive.content)
        } finally {
            dispatcher.close()
        }
    }

    // ---- MockWebServer HTTP Tests ----

    @Test fun apiServerCapabilityClientRoutesHeadersAndMappings() {
        val (server, clientTls, _) = startTlsServer()
        try {
            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .build()
            val api = ApiClient("https://localhost:${server.port}", key, okClient) { System.currentTimeMillis() / 1000 }
            val client = ApiServerCapabilityClient(api) { "fake-access-token" }

            // 1. jobs.submit
            server.enqueue(MockResponse().setResponseCode(201).setBody(
                """{"id":"$sampleJobId","appId":"$appUuid","type":"entries.summarize","state":"queued","attempt":0}"""
            ))
            val submitResult = runSuspend {
                client.call(
                    "jobs.submit",
                    args("""{"type":"entries.summarize","input":{"day":"2026-02-03"},"idempotencyKey":"idem-0002"}"""),
                    appId,
                    appUuid,
                    "idem-0002",
                )
            }.jsonObject
            assertEquals(Json.parseToJsonElement("""{"id":"$sampleJobId","state":"queued"}"""), submitResult)
            val submitReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", submitReq.method)
            assertEquals("/api/v1/apps/$appUuid/jobs", submitReq.requestUrl!!.encodedPath)
            assertNull(submitReq.requestUrl!!.encodedQuery)
            assertEquals("DPoP fake-access-token", submitReq.getHeader("Authorization"))
            assertFalse(submitReq.getHeader("DPoP").isNullOrEmpty())
            assertEquals("idem-0002", submitReq.getHeader("Idempotency-Key"))
            assertEquals(
                Json.parseToJsonElement("""{"type":"entries.summarize","payload":{"day":"2026-02-03"},"idempotencyKey":"idem-0002"}"""),
                Json.parseToJsonElement(submitReq.body.readUtf8()),
            )

            // 2. jobs.get
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"id":"$sampleJobId","appId":"$appUuid","type":"entries.summarize","state":"failed","attempt":2,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:12Z","error":{"code":"INTERNAL","message":"boom"}}"""
            ))
            val getResult = runSuspend {
                client.call("jobs.get", args("""{"id":"$sampleJobId"}"""), appId, appUuid, null)
            }.jsonObject
            assertEquals(
                Json.parseToJsonElement("""{"id":"$sampleJobId","type":"entries.summarize","state":"failed","attempts":2,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:12Z","error":"INTERNAL: boom"}"""),
                getResult,
            )
            val getReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("GET", getReq.method)
            assertEquals("/api/v1/jobs/$sampleJobId", getReq.requestUrl!!.encodedPath)
            assertEquals(appUuid, getReq.requestUrl!!.queryParameter("app"))
            assertNull(getReq.getHeader("Idempotency-Key"))

            // 3. jobs.list
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"items":[{"id":"$sampleJobId","type":"entries.summarize","state":"running","attempt":1,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:02Z"}],"nextCursor":"cur+1"}"""
            ))
            val listResult = runSuspend {
                client.call("jobs.list", args("""{"state":"running","limit":10,"cursor":"a b+c"}"""), appId, appUuid, null)
            }.jsonObject
            assertEquals("cur+1", listResult.getValue("nextCursor").jsonPrimitive.content)
            assertEquals(1, listResult.getValue("jobs").jsonArray.size)
            val listReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("GET", listReq.method)
            assertEquals("/api/v1/apps/$appUuid/jobs", listReq.requestUrl!!.encodedPath)
            assertEquals("running", listReq.requestUrl!!.queryParameter("state"))
            assertEquals("10", listReq.requestUrl!!.queryParameter("limit"))
            assertEquals("a b+c", listReq.requestUrl!!.queryParameter("cursor"))
            assertNull(listReq.getHeader("Idempotency-Key"))

            // 4. jobs.cancel
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"id":"$sampleJobId","type":"entries.summarize","state":"cancel_requested"}"""
            ))
            val cancelResult = runSuspend {
                client.call("jobs.cancel", args("""{"id":"$sampleJobId"}"""), appId, appUuid, null)
            }.jsonObject
            assertEquals(Json.parseToJsonElement("""{"id":"$sampleJobId","state":"running"}"""), cancelResult)
            val cancelReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", cancelReq.method)
            assertEquals("/api/v1/jobs/$sampleJobId/cancel", cancelReq.requestUrl!!.encodedPath)
            assertEquals(appUuid, cancelReq.requestUrl!!.queryParameter("app"))
            assertFalse(cancelReq.getHeader("Idempotency-Key").isNullOrEmpty())

            // 5. connections.list
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"items":[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1/forecast"]}]}"""
            ))
            val connListResult = runSuspend {
                client.call("connections.list", args("""{}"""), appId, appUuid, null)
            }.jsonArray
            assertEquals(
                Json.parseToJsonElement("""[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1/forecast"]}]"""),
                connListResult,
            )
            val connListReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("GET", connListReq.method)
            assertEquals("/api/v1/apps/$appUuid/connections", connListReq.requestUrl!!.encodedPath)
            assertNull(connListReq.getHeader("Idempotency-Key"))

            // 6. connections.request
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"status":200,"headers":{"content-type":"application/json"},"body":{"tempC":4},"truncated":false}"""
            ))
            val connReqResult = runSuspend {
                client.call(
                    "connections.request",
                    args("""{"alias":"weather","method":"GET","path":"/v1/forecast","query":{"city":"Boston"}}"""),
                    appId,
                    appUuid,
                    null,
                )
            }.jsonObject
            assertEquals(200, connReqResult.getValue("status").jsonPrimitive.int)
            val connReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", connReq.method)
            assertEquals("/api/v1/apps/$appUuid/connections/weather/request", connReq.requestUrl!!.encodedPath)
            assertFalse(connReq.getHeader("Idempotency-Key").isNullOrEmpty())
            assertEquals(
                Json.parseToJsonElement("""{"method":"GET","path":"/v1/forecast","query":{"city":"Boston"}}"""),
                Json.parseToJsonElement(connReq.body.readUtf8()),
            )

            // 7. ai.chat
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"content":"Hello back","model":"fake-chat-1","finishReason":"stop","usage":{"totalTokens":12}}"""
            ))
            val chatResult = runSuspend {
                client.call(
                    "ai.chat",
                    args("""{"messages":[{"role":"user","content":"Hello"}],"maxTokens":100}"""),
                    appId,
                    appUuid,
                    null,
                )
            }.jsonObject
            assertEquals(
                Json.parseToJsonElement("""{"content":"Hello back","model":"fake-chat-1","finishReason":"stop"}"""),
                chatResult,
            )
            val chatReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", chatReq.method)
            assertEquals("/api/v1/providers/default/chat", chatReq.requestUrl!!.encodedPath)
            assertEquals(appUuid, chatReq.requestUrl!!.queryParameter("app"))
            assertFalse(chatReq.getHeader("Idempotency-Key").isNullOrEmpty())
            assertEquals(
                Json.parseToJsonElement("""{"messages":[{"role":"user","content":"Hello"}],"maxTokens":100}"""),
                Json.parseToJsonElement(chatReq.body.readUtf8()),
            )

            // 8a. backend.request POST with caller key
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"status":204}"""))
            val bePostResult = runSuspend {
                client.call(
                    "backend.request",
                    args("""{"method":"POST","path":"/v1/entries","body":{"text":"idea"},"idempotencyKey":"idem-be-01"}"""),
                    appId,
                    appUuid,
                    "idem-be-01",
                )
            }.jsonObject
            assertEquals(Json.parseToJsonElement("""{"status":204,"headers":{},"body":null}"""), bePostResult)
            val bePostReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", bePostReq.method)
            assertEquals("/api/v1/apps/$appUuid/backend/v1/entries", bePostReq.requestUrl!!.encodedPath)
            assertEquals("idem-be-01", bePostReq.getHeader("Idempotency-Key"))
            assertEquals(Json.parseToJsonElement("""{"text":"idea"}"""), Json.parseToJsonElement(bePostReq.body.readUtf8()))

            // 8b. backend.request GET (no body, no Idempotency-Key)
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"status":200,"headers":{},"body":[]}"""))
            runSuspend {
                client.call("backend.request", args("""{"method":"GET","path":"/v1/entries"}"""), appId, appUuid, null)
            }
            val beGetReq = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("GET", beGetReq.method)
            assertEquals("/api/v1/apps/$appUuid/backend/v1/entries", beGetReq.requestUrl!!.encodedPath)
            assertEquals(0L, beGetReq.bodySize)
            assertNull(beGetReq.getHeader("Idempotency-Key"))
        } finally {
            server.shutdown()
        }
    }

    @Test fun apiServerCapabilityClientMapsHttpAndTransportErrorsOverWire() {
        val (server, clientTls, _) = startTlsServer()
        try {
            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .readTimeout(200, TimeUnit.MILLISECONDS)
                .build()
            val api = ApiClient("https://localhost:${server.port}", key, okClient) { System.currentTimeMillis() / 1000 }
            val client = ApiServerCapabilityClient(api) { "fake-access-token" }

            val httpCases = listOf(
                Triple(401, """{"error":{"code":"UNAUTHENTICATED","message":"unauthorized"}}""", "DENIED"),
                Triple(403, """{"error":{"code":"FORBIDDEN","message":"forbidden"}}""", "DENIED"),
                Triple(404, """{"error":{"code":"NOT_FOUND","message":"not found"}}""", "NOT_FOUND"),
                Triple(409, """{"error":{"code":"CONFLICT","message":"conflict"}}""", "CONFLICT"),
                Triple(413, "", "QUOTA"),
                Triple(422, """{"error":{"code":"INCOMPATIBLE","message":"incompatible"}}""", "INCOMPATIBLE"),
                Triple(429, """{"error":{"code":"QUOTA","message":"rate limited"}}""", "QUOTA"),
                Triple(500, "", "INTERNAL"),
                Triple(503, """{"error":{"code":"UNAVAILABLE","message":"down"}}""", "UNAVAILABLE"),
            )
            for ((status, body, expected) in httpCases) {
                server.enqueue(MockResponse().setResponseCode(status).setBody(body))
                assertEquals(
                    "HTTP $status -> $expected",
                    expected,
                    codeOf { runSuspend { client.call("connections.list", args("""{}"""), appId, appUuid, null) } },
                )
            }

            server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            assertEquals(
                "TIMEOUT",
                codeOf { runSuspend { client.call("connections.list", args("""{}"""), appId, appUuid, null) } },
            )
        } finally {
            server.shutdown()
        }
    }

    @Test fun sessionBackedClientRefreshesTokenOnceOn401() {
        val (server, clientTls, _) = startTlsServer()
        try {
            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .build()
            val store = object : DebugSessionStore {
                var current: DebugServerSession? = DebugServerSession(
                    serverUrl = "https://localhost:${server.port}",
                    accessToken = "old-access",
                    refreshToken = "old-refresh",
                )
                override fun load(): DebugServerSession? = current
                override fun updateTokens(accessToken: String, refreshToken: String?) {
                    current = current?.copy(
                        accessToken = accessToken,
                        refreshToken = refreshToken ?: current!!.refreshToken,
                    )
                }
            }
            val client = ApiServerCapabilityClient(
                sessionStore = store,
                deviceKeyProvider = { key },
                apiFactory = { session, k ->
                    ApiClient(session.serverUrl, k, okClient) { System.currentTimeMillis() / 1000 }
                },
            )

            server.enqueue(MockResponse().setResponseCode(401).setBody("""{"error":{"code":"UNAUTHENTICATED","message":"expired"}}"""))
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"accessToken":"new-access","refreshToken":"new-refresh"}"""))
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"items":[]}"""))

            val result = runSuspend {
                client.call("connections.list", args("""{}"""), appId, appUuid, null)
            }.jsonArray
            assertEquals(0, result.size)
            assertEquals("new-access", store.current?.accessToken)
            assertEquals("new-refresh", store.current?.refreshToken)

            val r1 = server.takeRequest(5, TimeUnit.SECONDS)!!
            val r2 = server.takeRequest(5, TimeUnit.SECONDS)!!
            val r3 = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("DPoP old-access", r1.getHeader("Authorization"))
            assertEquals("/api/v1/auth/refresh", r2.requestUrl!!.encodedPath)
            assertEquals("DPoP new-access", r3.getHeader("Authorization"))
        } finally {
            server.shutdown()
        }
    }

    @Test fun apiServerCapabilityClientTranscribeMultipartRequestAndErrors() {
        val (server, clientTls, _) = startTlsServer()
        try {
            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .build()
            val api = ApiClient("https://localhost:${server.port}", key, okClient) { System.currentTimeMillis() / 1000 }
            val client = ApiServerCapabilityClient(api) { "fake-access-token" }

            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"text":"hello","durationMs":23}"""))
            val result = runSuspend {
                client.transcribe("fake-audio".toByteArray(Charsets.UTF_8), "default", appUuid)
            }.jsonObject
            assertEquals("hello", result["text"]?.jsonPrimitive?.content)
            assertEquals(23L, result["durationMs"]?.jsonPrimitive?.long)
            assertNull(result["language"])

            val req = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", req.method)
            assertEquals("/api/v1/providers/default/transcribe", req.requestUrl!!.encodedPath)
            assertEquals(appUuid, req.requestUrl!!.queryParameter("app"))
            assertEquals("DPoP fake-access-token", req.getHeader("Authorization"))
            assertFalse(req.getHeader("DPoP").isNullOrEmpty())
            val contentType = req.getHeader("Content-Type")!!
            assertTrue(contentType.startsWith("multipart/form-data; boundary="))
            val body = req.body.readUtf8()
            assertTrue(body.contains("""name="file"; filename="recording.m4a""""))
            assertTrue(body.contains("Content-Type: audio/mp4"))
            assertTrue(body.contains("fake-audio"))

            assertEquals("INVALID_ARGUMENT", codeOf { runSuspend { client.transcribe(byteArrayOf(1), "BAD", appUuid) } })
            assertEquals("INVALID_ARGUMENT", codeOf { runSuspend { client.transcribe(byteArrayOf(1), "default", "not-a-uuid") } })
            assertEquals("QUOTA", codeOf { runSuspend { client.transcribe(ByteArray(10_485_761), "default", appUuid) } })

            server.enqueue(MockResponse().setResponseCode(429).setBody("""{"error":{"code":"QUOTA","message":"rate limited"}}"""))
            assertEquals("QUOTA", codeOf { runSuspend { client.transcribe(byteArrayOf(1, 2), "default", appUuid) } })
        } finally {
            server.shutdown()
        }
    }
}
