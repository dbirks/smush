package com.smush.core

import com.google.crypto.tink.subtle.Ed25519Verify
import java.security.MessageDigest
import java.time.Instant
import java.util.Base64
import kotlinx.serialization.json.*

/** Verify the complete signed chain before returning any new trust anchors. */
object TrustRotations {
    fun verify(pinned: Map<String, ByteArray>, rotations: JsonArray, now: Instant = Instant.now()): Map<String, ByteArray> {
        val keys = pinned.toMutableMap()
        val seen = mutableSetOf<String>()
        for (item in rotations) {
            val entry = item.jsonObject
            require(entry.keys == setOf("statement", "signature"))
            val statementBytes = entry.getValue("statement").jsonPrimitive.content
            val statement = Json.parseToJsonElement(statementBytes).jsonObject
            require(statement.keys == setOf("type", "newKeyId", "newPublicKey", "previousKeyId", "notBefore"))
            require(statement.getValue("type").jsonPrimitive.content == "smush.key-rotation")
            val previous = statement.getValue("previousKeyId").jsonPrimitive.content
            val id = statement.getValue("newKeyId").jsonPrimitive.content
            require(seen.add(id) && id != previous)
            val old = requireNotNull(keys[previous]) { "Untrusted rotation predecessor" }
            val publicKey = Base64.getDecoder().decode(statement.getValue("newPublicKey").jsonPrimitive.content)
            require(publicKey.size == 32)
            val digest = MessageDigest.getInstance("SHA-256").digest(publicKey)
            require(id == Base64.getUrlEncoder().withoutPadding().encodeToString(digest.copyOf(16)))
            require(!Instant.parse(statement.getValue("notBefore").jsonPrimitive.content).isAfter(now))
            val canonical = statementBytes.toByteArray(Charsets.UTF_8)
            Ed25519Verify(old).verify(Base64.getDecoder().decode(entry.getValue("signature").jsonPrimitive.content), canonical)
            keys[id]?.let { require(it.contentEquals(publicKey)) }
            keys[id] = publicKey
        }
        return keys
    }
}
