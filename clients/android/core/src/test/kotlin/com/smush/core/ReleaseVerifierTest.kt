package com.smush.core

import java.security.KeyPairGenerator
import java.security.Signature
import java.util.Base64
import org.junit.Assert.*
import org.junit.Test

class ReleaseVerifierTest {
    @Test fun verifiesBeforeParsingAndRejectsChanges() {
        val pair = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val manifest = """{"schemaVersion":1,"appId":"test.app","appUuid":"00000000-0000-0000-0000-000000000000","generation":1,"runtimeRange":"*","sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script","entryObject":"sha256:0000000000000000000000000000000000000000000000000000000000000000","entryBytes":1,"assets":[],"requestedCapabilities":[],"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
        val signer = Signature.getInstance("Ed25519"); signer.initSign(pair.private); signer.update(manifest.toByteArray())
        val signed = SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519")
        val verifier = ReleaseVerifier(mapOf("key" to pair.public.encoded.takeLast(32).toByteArray()))
        assertEquals("test.app", verifier.verify(signed).appId)
        assertTrue(runCatching { verifier.verify(signed.copy(manifest = manifest.replace("test.app", "evil.app"))) }.isFailure)
        assertTrue(runCatching { verifier.verify(signed.copy(keyId = "unknown")) }.isFailure)
    }
}
