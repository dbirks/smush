package com.smush.core

import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class DpopClaimsTest {
    @Test fun proofBindsMethodUrlAndAccessToken() {
        val key = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
        val token = "test-only-access-token"
        val parts = Dpop.proof(key, "post", "https://example.invalid:8443/api/v1/device/ack?ignored=1", token, 42).split('.')
        val header = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(parts[0]))).jsonObject
        val claims = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(parts[1]))).jsonObject
        assertEquals("dpop+jwt", header.getValue("typ").jsonPrimitive.content)
        assertEquals("ES256", header.getValue("alg").jsonPrimitive.content)
        assertEquals("POST", claims.getValue("htm").jsonPrimitive.content)
        assertEquals("https://example.invalid:8443/api/v1/device/ack", claims.getValue("htu").jsonPrimitive.content)
        assertEquals(42L, claims.getValue("iat").jsonPrimitive.long)
        val expected = Base64.getUrlEncoder().withoutPadding().encodeToString(MessageDigest.getInstance("SHA-256").digest(token.toByteArray()))
        assertEquals(expected, claims.getValue("ath").jsonPrimitive.content)
        assertTrue(claims.getValue("jti").jsonPrimitive.content.isNotEmpty())
    }
}
