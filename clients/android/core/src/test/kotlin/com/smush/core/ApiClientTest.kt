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
}
