package com.smush.core

import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlin.coroutines.Continuation
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RefreshCoordinatorTest {
    private fun startTlsServer(): Pair<MockWebServer, HandshakeCertificates> {
        val leaf = HeldCertificate.Builder().addSubjectAlternativeName("localhost").ecdsa256().build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        val clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        val server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.start()
        return server to clientTls
    }

    private fun newKeyPair() =
        KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()

    private fun <T> runSuspend(block: suspend () -> T): T {
        val future = java.util.concurrent.CompletableFuture<T>()
        block.startCoroutine(object : Continuation<T> {
            override val context: CoroutineContext get() = EmptyCoroutineContext
            override fun resumeWith(result: Result<T>) {
                result.fold(onSuccess = { future.complete(it) }, onFailure = { future.completeExceptionally(it) })
            }
        })
        return future.get(10, TimeUnit.SECONDS)
    }

    /**
     * Two concurrent callers (two independent [ApiServerCapabilityClient] instances + a
     * [DebugSessionClient]-style refresh sharing the same [DebugSessionStore]) hit an expired
     * access token at the same moment against an endpoint that revokes the entire token family on
     * refresh-token reuse. Exactly one `/auth/refresh` must occur and both callers must succeed.
     */
    @Test fun concurrentClientsSerializeRefreshAndAvoidReuseRevocation() {
        val (server, clientTls) = startTlsServer()
        val pool = Executors.newFixedThreadPool(2)
        try {
            val activeAccess = AtomicReference("access-1")
            val activeRefresh = AtomicReference("refresh-1")
            val familyRevoked = AtomicBoolean(false)
            val refreshCalls = AtomicInteger(0)
            val bothSaw401 = CountDownLatch(2)
            val tokenLock = Any()

            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse {
                    val path = request.requestUrl?.encodedPath ?: ""
                    if (path == "/api/v1/auth/refresh") {
                        // Hold a brief delay so any unserialized concurrent caller would race in.
                        Thread.sleep(60L)
                        synchronized(tokenLock) {
                            refreshCalls.incrementAndGet()
                            val body = Json.parseToJsonElement(request.body.readUtf8()).jsonObject
                            val rt = body["refreshToken"]?.jsonPrimitive?.content
                            if (familyRevoked.get() || rt != activeRefresh.get()) {
                                // Simulate server token-family revocation on refresh token reuse.
                                familyRevoked.set(true)
                                return MockResponse().setResponseCode(401).setBody(
                                    """{"error":{"code":"UNAUTHENTICATED","message":"refresh token reused; family revoked"}}""",
                                )
                            }
                            activeAccess.set("access-2")
                            activeRefresh.set("refresh-2")
                            return MockResponse().setResponseCode(200).setBody(
                                """{"accessToken":"access-2","refreshToken":"refresh-2"}""",
                            )
                        }
                    }
                    if (familyRevoked.get()) {
                        return MockResponse().setResponseCode(401).setBody(
                            """{"error":{"code":"UNAUTHENTICATED","message":"family revoked"}}""",
                        )
                    }
                    val auth = request.getHeader("Authorization")
                    if (auth != "DPoP ${activeAccess.get()}" || auth == "DPoP access-1") {
                        if (auth == "DPoP access-1") {
                            bothSaw401.countDown()
                            bothSaw401.await(2, TimeUnit.SECONDS)
                        }
                        return MockResponse().setResponseCode(401).setBody(
                            """{"error":{"code":"UNAUTHENTICATED","message":"expired"}}""",
                        )
                    }
                    return MockResponse().setResponseCode(200).setBody("""{"items":[]}""")
                }
            }

            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .build()
            val store = object : DebugSessionStore {
                @Volatile
                var session: DebugServerSession? = DebugServerSession(
                    serverUrl = "https://localhost:${server.port}",
                    serverId = "srv-1",
                    deviceId = "dev-1",
                    accessToken = "access-1",
                    refreshToken = "refresh-1",
                )

                @Synchronized
                override fun load(): DebugServerSession? = session

                @Synchronized
                override fun updateTokens(accessToken: String, refreshToken: String?) {
                    val prev = session ?: return
                    session = prev.copy(
                        accessToken = accessToken,
                        refreshToken = refreshToken ?: prev.refreshToken,
                    )
                }
            }

            val clientA = ApiServerCapabilityClient(
                sessionStore = store,
                deviceKeyProvider = { key },
                apiFactory = { s, k -> ApiClient(s.serverUrl, k, okClient) { System.currentTimeMillis() / 1000 } },
            )
            val clientB = ApiServerCapabilityClient(
                sessionStore = store,
                deviceKeyProvider = { key },
                apiFactory = { s, k -> ApiClient(s.serverUrl, k, okClient) { System.currentTimeMillis() / 1000 } },
            )

            val appUuid = "11111111-2222-4333-8444-555555555555"
            val f1 = pool.submit<JsonArray> {
                runSuspend {
                    clientA.call("connections.list", Json.parseToJsonElement("{}").jsonObject, "app.a", appUuid, null)
                }.jsonArray
            }
            val f2 = pool.submit<JsonArray> {
                runSuspend {
                    clientB.call("connections.list", Json.parseToJsonElement("{}").jsonObject, "app.b", appUuid, null)
                }.jsonArray
            }

            assertEquals(0, f1.get(10, TimeUnit.SECONDS).size)
            assertEquals(0, f2.get(10, TimeUnit.SECONDS).size)
            assertFalse(familyRevoked.get())
            assertEquals(1, refreshCalls.get())
            assertEquals("access-2", store.load()?.accessToken)
            assertEquals("refresh-2", store.load()?.refreshToken)
            assertTrue(RefreshCoordinator.keyFor("https://localhost:${server.port}/", "dev-1") ==
                RefreshCoordinator.keyFor("https://LOCALHOST:${server.port}", "dev-1"))
        } finally {
            pool.shutdownNow()
            server.shutdown()
        }
    }
}
