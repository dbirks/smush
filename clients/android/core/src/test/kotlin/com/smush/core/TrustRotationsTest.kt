package com.smush.core

import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.Signature
import java.util.Base64
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class TrustRotationsTest {
    @Test fun acceptsSignedChainAndRejectsTampering() {
        val a = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val b = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val raw = b.public.encoded.takeLast(32).toByteArray()
        val id = Base64.getUrlEncoder().withoutPadding().encodeToString(MessageDigest.getInstance("SHA-256").digest(raw).copyOf(16))
        val statement = buildJsonObject {
            put("newKeyId", id); put("newPublicKey", Base64.getEncoder().encodeToString(raw)); put("notBefore", "2020-01-01T00:00:00Z")
            put("previousKeyId", "original"); put("type", "smush.key-rotation")
        }
        val signer = Signature.getInstance("Ed25519"); signer.initSign(a.private); signer.update(statement.toString().toByteArray())
        val record = buildJsonObject { put("statement", statement.toString()); put("signature", Base64.getEncoder().encodeToString(signer.sign())) }
        val pinned = mapOf("original" to a.public.encoded.takeLast(32).toByteArray())
        assertArrayEquals(raw, TrustRotations.verify(pinned, JsonArray(listOf(record))).getValue(id))
        val bad = JsonObject(record + ("statement" to JsonPrimitive(JsonObject(statement + ("notBefore" to JsonPrimitive("2021-01-01T00:00:00Z"))).toString())))
        assertTrue(runCatching { TrustRotations.verify(pinned, JsonArray(listOf(bad))) }.isFailure)
        assertEquals(1, pinned.size)
    }
}
