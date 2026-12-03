package com.smush.core

import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class CoreTest {
    @Test fun treeRoundTrip() {
        val tree = UiTree(1, "instance", 0, UiNode("root", "Text", buildJsonObject { put("text", "hello") }, emptyList()))
        assertEquals(tree, Json.decodeFromString<UiTree>(Json.encodeToString(UiTree.serializer(), tree)))
        assertTrue(TreeValidator.validate(tree))
        assertFalse(TreeValidator.validate(tree.copy(root = tree.root.copy(id = "bad id"))))
    }
    @Test fun proofContainsExpectedClaims() {
        val generator = KeyPairGenerator.getInstance("EC"); generator.initialize(ECGenParameterSpec("secp256r1"))
        val parts = Dpop.proof(generator.generateKeyPair(), "get", "https://example.invalid/a?secret=x", now = 42).split('.')
        assertEquals(64, Base64.getUrlDecoder().decode(parts[2]).size)
        val claims = Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(parts[1]))).jsonObject
        assertEquals("GET", claims["htm"]!!.jsonPrimitive.content); assertEquals("https://example.invalid/a", claims["htu"]!!.jsonPrimitive.content)
    }
}
