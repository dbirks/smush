package com.smush.core

import java.security.KeyPairGenerator
import java.security.Signature
import java.util.Base64
import org.junit.Assert.*
import org.junit.Test

class ReleaseVerifierTest {
    @Test fun restartAndCorruptionRecoverOnlyVerifiedReleases() {
        val pair = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val root = java.nio.file.Files.createTempDirectory("smush-recovery")
        val verifier = ReleaseVerifier(mapOf("key" to pair.public.encoded.takeLast(32).toByteArray()))
        fun cache() = ReleaseCache(root, verifier)
        fun stage(text: String): java.nio.file.Path {
            val bytes = text.toByteArray()
            val hash = java.security.MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
            val manifest = """{"schemaVersion":1,"appId":"test.app","appUuid":"00000000-0000-0000-0000-000000000000","generation":1,"runtimeRange":"*","sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script","entryObject":"sha256:$hash","entryBytes":${bytes.size},"assets":[],"requestedCapabilities":[],"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
            val signer = Signature.getInstance("Ed25519"); signer.initSign(pair.private); signer.update(manifest.toByteArray())
            cache().stage(SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519"), bytes)
            return cache().beginBoot()
        }
        val first = stage("first")
        cache().ready(1)
        val second = stage("second")
        assertEquals(first, cache().recover()) // process died before promotion
        assertEquals(1L, cache().sequence())
        stage("second")
        cache().ready(2)
        java.nio.file.Files.writeString(root.resolve("boot"), "interrupted") // death after journal rename
        assertEquals(second, cache().recover())
        assertEquals(2L, cache().sequence())
        stage("third")
        assertTrue(runCatching { cache().ready(2) }.isFailure)
        cache().recover()
        java.nio.file.Files.writeString(second, "corrupt")
        assertEquals(first, cache().current())
        assertEquals(first, cache().recover())
        assertTrue(java.nio.file.Files.readString(root.resolve("journal.json")).contains(first.parent.fileName.toString()))
        java.nio.file.Files.writeString(first.parent.resolve("release.json"), "corrupt")
        assertNull(cache().current())
        assertNull(cache().recover())
        assertFalse(java.nio.file.Files.readString(root.resolve("journal.json")).contains(first.parent.fileName.toString()))
    }
    @Test fun corruptJournalAndLegacyStateEnterSafeMode() {
        val pair = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val root = java.nio.file.Files.createTempDirectory("smush-bad-journal")
        val verifier = ReleaseVerifier(mapOf("key" to pair.public.encoded.takeLast(32).toByteArray()))
        java.nio.file.Files.writeString(root.resolve("journal.json"), "{")
        java.nio.file.Files.writeString(root.resolve("state.json"), "{")
        assertNull(ReleaseCache(root, verifier).recover())
        assertNull(ReleaseCache(root, verifier).recover())
        java.nio.file.Files.list(root).use { paths ->
            assertEquals(2, paths.filter { it.fileName.toString().startsWith(".quarantine-") }.count().toInt())
        }
    }
    @Test fun cacheRejectsModifiedAssetsAndTraversal() {
        val pair = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
        val asset = "image".toByteArray()
        fun hash(bytes: ByteArray) = "sha256:" + java.security.MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
        val bundle = "bundle".toByteArray()
        fun release(path: String): SignedRelease {
            val manifest = """{"schemaVersion":1,"appId":"test.app","appUuid":"00000000-0000-0000-0000-000000000000","generation":1,"runtimeRange":"*","sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script","entryObject":"${hash(bundle)}","entryBytes":${bundle.size},"assets":[{"path":"$path","hash":"${hash(asset)}","bytes":${asset.size}}],"requestedCapabilities":[],"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
            val signer = Signature.getInstance("Ed25519"); signer.initSign(pair.private); signer.update(manifest.toByteArray())
            return SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519")
        }
        val cache = ReleaseCache(java.nio.file.Files.createTempDirectory("smush-cache"), ReleaseVerifier(mapOf("key" to pair.public.encoded.takeLast(32).toByteArray())))
        assertTrue(runCatching { cache.stage(release("img/a"), bundle, mapOf("img/a" to "bad".toByteArray())) }.isFailure)
        assertTrue(runCatching { cache.stage(release("../escape"), bundle, mapOf("../escape" to asset)) }.isFailure)
        cache.stage(release("img/a"), bundle, mapOf("img/a" to asset))
        val bundlePath = cache.beginBoot()
        assertArrayEquals(asset, java.nio.file.Files.readAllBytes(bundlePath.parent.resolve("assets/img/a")))
        cache.ready(4)
        assertEquals(4L, cache.sequence())
        assertEquals(bundlePath, cache.recover())
        cache.stage(release("img/a"), bundle, mapOf("img/a" to asset))
        cache.beginBoot()
        assertTrue(runCatching { cache.ready(4) }.isFailure)
        assertEquals(bundlePath, cache.recover())
        assertEquals(4L, cache.sequence())
        java.nio.file.Files.writeString(bundlePath.parent.resolve("assets/img/a"), "corrupt")
        assertNull(cache.current())
        assertFalse(java.nio.file.Files.exists(bundlePath))
    }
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
