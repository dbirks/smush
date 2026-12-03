package com.smush.core

import java.io.IOException
import java.nio.file.Files
import java.nio.file.Path
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.Signature
import java.util.Base64
import kotlinx.serialization.json.Json
import org.junit.Assert.*
import org.junit.Test

class ReleaseCacheCrashTest {
    private val keys = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
    private val verifier = ReleaseVerifier(mapOf("key" to keys.public.encoded.takeLast(32).toByteArray()))
    private fun bytes(gen: Int) = "bundle-$gen".toByteArray()
    private fun asset(gen: Int) = "asset-$gen".toByteArray()
    private fun hash(bytes: ByteArray) = "sha256:" + MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
    private fun release(gen: Int): SignedRelease {
        val b = bytes(gen); val a = asset(gen)
        val manifest = """{"schemaVersion":1,"appId":"test.app","appUuid":"00000000-0000-0000-0000-000000000000","generation":$gen,"runtimeRange":"*","sdkVersion":"1.0.0","uiProtocolVersion":1,"targets":["android"],"entryKind":"script","entryObject":"${hash(b)}","entryBytes":${b.size},"assets":[{"path":"img/a","hash":"${hash(a)}","bytes":${a.size}}],"requestedCapabilities":[],"storageSchemaVersion":0,"createdAt":"2026-01-01T00:00:00Z"}"""
        val signer = Signature.getInstance("Ed25519"); signer.initSign(keys.private); signer.update(manifest.toByteArray())
        return SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519")
    }
    private val releases = (1..2).associateWith { release(it) }
    private fun cache(root: Path) = ReleaseCache(root, verifier)
    private fun stage(c: ReleaseCache, gen: Int) = c.stage(releases.getValue(gen), bytes(gen), mapOf("img/a" to asset(gen)))
    private fun activate(c: ReleaseCache, gen: Int, sequence: Long) { stage(c, gen); c.beginBoot(); c.ready(sequence) }
    private class FaultIo : CacheIo by RealCacheIo {
        var count = 0; var failAt = Int.MAX_VALUE; var failBundle = false
        private fun step(path: Path? = null) { count++; if (count == failAt || (failBundle && path?.fileName?.toString() == "bundle.js")) throw IOException("No space left on device") }
        override fun directories(path: Path) { step(); RealCacheIo.directories(path) }
        override fun tempFile(root: Path, prefix: String): Path { step(); return RealCacheIo.tempFile(root, prefix) }
        override fun tempDirectory(root: Path, prefix: String): Path { step(); return RealCacheIo.tempDirectory(root, prefix) }
        override fun write(path: Path, bytes: ByteArray) { step(path); RealCacheIo.write(path, bytes) }
        override fun sync(path: Path, directory: Boolean) { step(); RealCacheIo.sync(path, directory) }
        override fun move(from: Path, to: Path, replace: Boolean) { step(); RealCacheIo.move(from, to, replace) }
        override fun delete(path: Path) { step(); RealCacheIo.delete(path) }
    }
    private fun verified(root: Path, allowed: Set<Int>): Int {
        val path = cache(root).recover(); assertNotNull(path); path!!
        val gen = allowed.single { Files.readAllBytes(path).contentEquals(bytes(it)) }
        assertArrayEquals(asset(gen), Files.readAllBytes(path.parent.resolve("assets/img/a")))
        val signed = Json.decodeFromString<SignedRelease>(String(Files.readAllBytes(path.parent.resolve("release.json"))))
        assertEquals(gen.toLong(), verifier.verify(signed).generation)
        assertNotNull(Json.parseToJsonElement(String(Files.readAllBytes(root.resolve("journal.json")))))
        return gen
    }
    private fun exercise(setup: (Path) -> Unit, operation: (ReleaseCache) -> Unit, allowed: Set<Int>, converge: (Path) -> Unit) {
        fun attempt(failAt: Int): Int {
            val root = Files.createTempDirectory("smush-crash"); setup(root)
            val io = FaultIo(); val subject = ReleaseCache(root, verifier, io); io.count = 0; io.failAt = failAt
            try { operation(subject) } catch (_: IOException) { }
            val count = io.count
            verified(root, allowed); converge(root)
            return count
        }
        val count = attempt(Int.MAX_VALUE)
        for (i in 1..count) attempt(i)
    }
    @Test fun stageAndActivateSurviveEveryIoFailure() {
        exercise({ activate(cache(it), 1, 1) }, { activate(it, 2, 2) }, setOf(1, 2)) { root ->
            val c = cache(root); if (c.sequence() < 2) activate(c, 2, 2)
            assertEquals(2, verified(root, setOf(2))); assertEquals(2L, cache(root).sequence())
        }
    }
    @Test fun rollbackSurvivesEveryIoFailure() {
        exercise({ activate(cache(it), 1, 1); activate(cache(it), 2, 2) }, { activate(it, 1, 3) }, setOf(1, 2)) { root ->
            val c = cache(root); if (c.sequence() < 3) activate(c, 1, 3)
            assertEquals(1, verified(root, setOf(1))); assertEquals(3L, cache(root).sequence())
        }
    }
    @Test fun quarantineSurvivesEveryIoFailure() {
        exercise({ root -> activate(cache(root), 1, 1); activate(cache(root), 2, 2); Files.write(cache(root).current()!!, "bad".toByteArray()) },
            { it.current() }, setOf(1)) { root ->
            assertEquals(1, verified(root, setOf(1))); activate(cache(root), 2, 3)
            assertEquals(2, verified(root, setOf(2))); assertEquals(3L, cache(root).sequence())
        }
    }
    @Test fun unsignedPointersCannotRestoreCorruptReleases() {
        val root = Files.createTempDirectory("smush-untrusted")
        activate(cache(root), 1, 1); val first = cache(root).current()!!
        activate(cache(root), 2, 2); val second = cache(root).current()!!
        Files.write(first, "bad".toByteArray()); Files.write(second, "bad".toByteArray())
        Files.write(root.resolve("current"), first.parent.fileName.toString().toByteArray())
        Files.write(root.resolve("journal.json"), "{".toByteArray())
        assertNull(cache(root).recover()); assertNull(cache(root).recover())
    }
    @Test fun fullDiskOnBundleWriteLeavesPreviousRelease() {
        val root = Files.createTempDirectory("smush-full"); activate(cache(root), 1, 1)
        val io = FaultIo(); val c = ReleaseCache(root, verifier, io); io.failBundle = true
        val error = runCatching { stage(c, 2) }.exceptionOrNull()
        assertTrue(error is IOException); assertEquals("No space left on device", error?.message)
        assertEquals(1, verified(root, setOf(1))); assertEquals(1L, cache(root).sequence())
    }
}
