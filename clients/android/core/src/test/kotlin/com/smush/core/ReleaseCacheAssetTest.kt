package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.Signature
import java.util.Base64
import java.util.concurrent.atomic.AtomicInteger
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * NATIVE-014: the per-asset read path of [ReleaseCache]. A release directory is fully verified (bundle plus
 * every manifest asset) once per process; after that a read checks the requested asset's SHA-256 against the
 * verified manifest, so an altered asset file is still refused. [ReleaseCache]'s `onFullVerify` hook counts
 * the full verifications that actually ran.
 */
class ReleaseCacheAssetTest {
    private val keys = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
    private val verifier = ReleaseVerifier(mapOf("key" to keys.public.encoded.takeLast(32).toByteArray()))
    private val appUuid = "00000000-0000-0000-0000-000000000000"
    private val bundle = "console.log('counter')".toByteArray()
    private val firstAsset = "aaaaaaaaaaaaaaaa".toByteArray()
    private val secondAsset = "bbbbbbbbbbbbbbbb".toByteArray()
    private val assets = mapOf("img/a" to firstAsset, "img/b" to secondAsset)
    private val fullVerifications = AtomicInteger(0)

    @Before
    fun forgetPreviousVerifications() {
        forgetVerifiedReleases()
        fullVerifications.set(0)
    }

    private fun sha(bytes: ByteArray) = "sha256:" + MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

    private fun release(generation: Long, bundle: ByteArray, assets: Map<String, ByteArray>): SignedRelease {
        val entries = assets.entries.joinToString(",") {
            """{"path":"${it.key}","hash":"${sha(it.value)}","bytes":${it.value.size}}"""
        }
        val manifest = "{\"schemaVersion\":1,\"appId\":\"test.app\",\"appUuid\":\"$appUuid\",\"generation\":$generation," +
            "\"runtimeRange\":\"*\",\"sdkVersion\":\"1.0.0\",\"uiProtocolVersion\":1,\"targets\":[\"android\"]," +
            "\"entryKind\":\"script\",\"entryObject\":\"${sha(bundle)}\",\"entryBytes\":${bundle.size}," +
            "\"assets\":[$entries],\"requestedCapabilities\":[],\"storageSchemaVersion\":0,\"createdAt\":\"2026-12-05T00:00:00Z\"}"
        val signer = Signature.getInstance("Ed25519")
        signer.initSign(keys.private)
        signer.update(manifest.toByteArray(Charsets.UTF_8))
        return SignedRelease(manifest, Base64.getEncoder().encodeToString(signer.sign()), "key", "Ed25519")
    }

    private fun cache(root: Path) = ReleaseCache(root, verifier, appId = appUuid, onFullVerify = { fullVerifications.incrementAndGet() })

    /** Stage, boot and activate a two-asset release; returns its release directory. */
    private fun activate(root: Path, generation: Long, sequence: Long, bundle: ByteArray = this.bundle): Path {
        val cache = cache(root)
        cache.stage(release(generation, bundle, assets), bundle, assets)
        cache.beginBoot()
        cache.ready(sequence)
        return requireNotNull(cache.current()).parent
    }

    @Test fun assetReadsVerifyTheReleaseOncePerGeneration() {
        val root = Files.createTempDirectory("smush-asset-once")
        activate(root, 1, 1)
        val afterActivation = fullVerifications.get()
        assertEquals("activation verifies the release exactly once", 1, afterActivation)
        repeat(5) {
            assertArrayEquals(firstAsset, cache(root).verifiedAsset("img/a"))
            assertArrayEquals(secondAsset, cache(root).verifiedAsset("img/b"))
        }
        assertEquals("ten asset reads over three cache instances must not re-verify the release",
            afterActivation, fullVerifications.get())

        activate(root, 2, 2)
        assertEquals("a new generation is verified exactly once too", afterActivation + 1, fullVerifications.get())
        repeat(3) { assertArrayEquals(firstAsset, cache(root).verifiedAsset("img/a")) }
        assertEquals(afterActivation + 1, fullVerifications.get())
    }

    @Test fun untamperedAssetIsReturnedAndTamperedAssetIsRefused() {
        val root = Files.createTempDirectory("smush-asset-tamper")
        val dir = activate(root, 1, 1)
        assertArrayEquals(firstAsset, cache(root).verifiedAsset("img/a"))

        // Same length, altered content: a size check alone would not notice.
        Files.write(dir.resolve("assets/img/a"), "aaaaaaaaaaaaaaab".toByteArray())
        assertNull("tampered asset must be refused", cache(root).verifiedAsset("img/a"))
        assertArrayEquals("the sibling asset is unaffected", secondAsset, cache(root).verifiedAsset("img/b"))
        assertNull("the tampered asset stays refused on a later read", cache(root).verifiedAsset("img/a"))
        assertEquals("refusing one asset never triggers a full re-verification", 1, fullVerifications.get())
    }

    @Test fun coldFullVerificationRefusesATamperedAssetAndQuarantinesTheRelease() {
        val root = Files.createTempDirectory("smush-asset-cold")
        val dir = activate(root, 1, 1)
        Files.write(dir.resolve("assets/img/b"), "bbbbbbbbbbbbbbba".toByteArray())
        assertNull(cache(root).verifiedAsset("img/b"))
        // Simulate a fresh process: the full verification path must refuse the release, not serve it.
        forgetVerifiedReleases()
        fullVerifications.set(0)
        val cache = cache(root)
        assertNull("a release with a tampered asset must not verify", cache.current())
        assertEquals("a failed verification never counts as verified", 0, fullVerifications.get())
        assertFalse("the refused release directory is quarantined", Files.exists(dir))
        assertNull(cache.verifiedAsset("img/a"))
    }

    @Test fun unknownAndUnsafeAssetPathsAreRefused() {
        val root = Files.createTempDirectory("smush-asset-shape")
        activate(root, 1, 1)
        assertArrayEquals(firstAsset, cache(root).verifiedAsset("img/a"))
        assertNull(cache(root).verifiedAsset("img/nope"))
        assertNull(cache(root).verifiedAsset(""))
        assertNull(cache(root).verifiedAsset("/img/a"))
        assertNull(cache(root).verifiedAsset("../img/a"))
        assertNull(cache(root).verifiedAsset("img/../img/a"))
        assertNull(cache(root).verifiedAsset("img//a"))
        assertNull(cache(root).verifiedAsset("img\\a"))
    }

    /** A file whose size no longer matches the manifest is refused, and the release that lost it too. */
    @Test fun replacedAndDeletedAssetsAreRefusedAndQuarantined() {
        for (write in listOf(true, false)) {
            val root = Files.createTempDirectory("smush-asset-${if (write) "oversize" else "deleted"}")
            val dir = activate(root, 1, 1)
            if (write) Files.write(dir.resolve("assets/img/a"), ByteArray(firstAsset.size + 7) { 7 })
            else Files.delete(dir.resolve("assets/img/a"))
            assertNull(cache(root).verifiedAsset("img/a"))
            assertNull("the whole release must stop verifying", cache(root).current())
            assertFalse("the refused release directory is quarantined", Files.exists(dir))
        }
    }

    @Test fun alteredBundleIsRefusedEvenAfterTheReleaseWasVerifiedOnce() {
        val root = Files.createTempDirectory("smush-asset-bundle")
        activate(root, 1, 1)
        val dir = activate(root, 2, 2)
        val warm = fullVerifications.get()
        assertArrayEquals(firstAsset, cache(root).verifiedAsset("img/a"))
        assertEquals("an asset read on a verified release does not re-verify it", warm, fullVerifications.get())

        Files.write(dir.resolve("bundle.js"), "console.log('attacker')".toByteArray())
        val after = cache(root).current()
        assertNotNull("the host still renders the previous verified release", after)
        assertNotEquals("the tampered generation must not be served", dir, after!!.parent)
        assertFalse("the tampered release directory is quarantined", Files.exists(dir))
    }

    @Test fun alteredReleaseJsonIsRefused() {
        val root = Files.createTempDirectory("smush-asset-release")
        val dir = activate(root, 1, 1)
        val text = String(Files.readAllBytes(dir.resolve("release.json")), Charsets.UTF_8)
        // A one-character edit outside the signed manifest string: the manifest still verifies, the
        // content-addressed directory name no longer matches.
        val tampered = text.replace("\"alg\":\"Ed25519\"", "\"alg\":\"Ed25520\"")
        assertNotEquals("the fixture must contain the field being tampered", text, tampered)
        Files.write(dir.resolve("release.json"), tampered.toByteArray())
        assertNull(cache(root).current())
        assertNull(cache(root).verifiedAsset("img/a"))
    }
}
