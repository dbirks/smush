package com.smush.core

import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import kotlinx.serialization.json.*
import okhttp3.*
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.*
import org.junit.Test

class ApiClientTest {
    @Test fun exposesConflictCurrentStatus() {
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(409).message("Conflict")
                .body("""{"error":{"code":"CONFLICT","message":"conflict","details":{"currentStatus":"failed"}}}""".toResponseBody()).build()
        }.build()
        val error = runCatching { ApiClient("https://example.invalid", pair(), client) { 100 }.sync("fake-token") }.exceptionOrNull() as ApiException
        assertEquals("failed", error.currentStatus)
    }
    private fun pair() = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
    private fun claims(proof: String) = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(proof.split('.')[1]))).jsonObject
    @Test fun nonceChallengeRetriesOnceWithFreshProofAndClockOffset() {
        val proofs = mutableListOf<JsonObject>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            proofs += claims(chain.request().header("DPoP")!!)
            val first = proofs.size == 1
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(if (first) 401 else 200).message("test")
                .header("Date", "Thu, 01 Jan 1970 00:01:40 GMT")
                .apply { if (first) header("DPoP-Nonce", "nonce-test") }
                .body((if (first) """{"error":{"code":"use_dpop_nonce"}}""" else "{}").toResponseBody()).build()
        }.build()
        ApiClient("https://example.invalid", pair(), client) { 90 }.sync("fake-token")
        assertEquals(2, proofs.size)
        assertEquals("nonce-test", proofs[1].getValue("nonce").jsonPrimitive.content)
        assertEquals(100L, proofs[1].getValue("iat").jsonPrimitive.long)
        assertNotEquals(proofs[0].getValue("jti"), proofs[1].getValue("jti"))
    }
    @Test fun excessiveClockSkewFails() {
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(200).message("test")
                .header("Date", "Thu, 01 Jan 1970 00:10:00 GMT").body("{}".toResponseBody()).build()
        }.build()
        assertTrue(runCatching { ApiClient("https://example.invalid", pair(), client) { 0 }.sync("fake-token") }.isFailure)
    }

    @Test fun nonceCachedAcrossRequestsAndWwwAuthenticateRetriesOnce() {
        val proofs = mutableListOf<JsonObject>()
        var callIndex = 0
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            callIndex++
            proofs += claims(chain.request().header("DPoP")!!)
            when (callIndex) {
                1 -> Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(401).message("Unauthorized")
                    .header("WWW-Authenticate", """DPoP error="use_dpop_nonce"""")
                    .header("DPoP-Nonce", "nonce-1")
                    .body("""{"error":{"code":"UNAUTHENTICATED","details":{"error":"use_dpop_nonce"}}}""".toResponseBody()).build()
                2 -> Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .header("DPoP-Nonce", "nonce-2")
                    .body("""{"protocol":1}""".toResponseBody()).build()
                3 -> Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .body("{}".toResponseBody()).build()
                else -> Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(401).message("Unauthorized")
                    .header("WWW-Authenticate", """DPoP error="use_dpop_nonce"""")
                    .header("DPoP-Nonce", "nonce-forever-$callIndex")
                    .body("""{"error":{"code":"UNAUTHENTICATED"}}""".toResponseBody()).build()
            }
        }.build()
        val api = ApiClient("https://example.invalid", pair(), client) { 100 }
        api.sync("fake-token")
        api.ack("fake-token", buildJsonObject { put("status", "healthy") })
        assertEquals(3, proofs.size)
        assertNull(proofs[0]["nonce"])
        assertEquals("nonce-1", proofs[1].getValue("nonce").jsonPrimitive.content)
        assertEquals("nonce-2", proofs[2].getValue("nonce").jsonPrimitive.content)

        val err = runCatching { api.sync("fake-token") }.exceptionOrNull() as ApiException
        assertEquals(401, err.status)
        assertEquals(5, proofs.size)
    }

    @Test fun clockSkew401WithoutNonceRetriesOnce() {
        val proofs = mutableListOf<JsonObject>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            proofs += claims(chain.request().header("DPoP")!!)
            val first = proofs.size == 1
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).code(if (first) 401 else 200).message("test")
                .header("Date", "Thu, 01 Jan 1970 00:02:00 GMT")
                .body((if (first) """{"error":{"code":"UNAUTHENTICATED","message":"iat skew"}}""" else "{}").toResponseBody()).build()
        }.build()
        ApiClient("https://example.invalid", pair(), client) { 0 }.sync("fake-token")
        assertEquals(2, proofs.size)
        assertEquals(0L, proofs[0].getValue("iat").jsonPrimitive.long)
        assertEquals(120L, proofs[1].getValue("iat").jsonPrimitive.long)
    }

    @Test fun replayUsesExpectedUrlsMethodsAndIdempotencyHeaders() {
        data class Recorded(val method: String, val url: String, val idempotencyKey: String?, val body: String)
        val recorded = mutableListOf<Recorded>()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            val buf = okio.Buffer()
            req.body?.writeTo(buf)
            recorded += Recorded(req.method, req.url.toString(), req.header("Idempotency-Key"), buf.readUtf8())
            Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("{}".toResponseBody()).build()
        }.build()
        val api = ApiClient("https://example.invalid", pair(), client) { 100 }
        val appUuid = "11111111-2222-4333-8444-555555555555"

        api.replay("tok", OutboxItem("id-1", appUuid, "s", "d", 1, "connections.request", """{"alias":"slack","path":"/chat.postMessage","body":{"text":"hi"}}""", "idem-conn-01", null, 1000))
        api.replay("tok", OutboxItem("id-2", appUuid, "s", "d", 1, "ai.chat", """{"provider":"openai","messages":[{"role":"user","content":"hi"}]}""", "idem-ai-0002", null, 1000))
        api.replay("tok", OutboxItem("id-3", appUuid, "s", "d", 1, "backend.request", """{"method":"PUT","path":"/v1/notes","body":{"title":"hello"}}""", "idem-back-03", null, 1000))
        api.replay("tok", OutboxItem("id-4", appUuid, "s", "d", 1, "backend.request", """{"method":"GET","path":"/v1/notes"}""", "idem-back-04", null, 1000))

        assertEquals(4, recorded.size)
        assertEquals(Recorded("POST", "https://example.invalid/api/v1/apps/$appUuid/connections/slack/request", "idem-conn-01", """{"path":"/chat.postMessage","body":{"text":"hi"}}"""), recorded[0])
        assertEquals(Recorded("POST", "https://example.invalid/api/v1/providers/openai/chat?app=$appUuid", "idem-ai-0002", """{"messages":[{"role":"user","content":"hi"}]}"""), recorded[1])
        assertEquals(Recorded("PUT", "https://example.invalid/api/v1/apps/$appUuid/backend/v1/notes", "idem-back-03", """{"title":"hello"}"""), recorded[2])
        assertEquals(Recorded("GET", "https://example.invalid/api/v1/apps/$appUuid/backend/v1/notes", "idem-back-04", ""), recorded[3])
    }
}
