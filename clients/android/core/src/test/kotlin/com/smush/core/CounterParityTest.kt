package com.smush.core

import java.io.File
import java.nio.file.Files
import java.util.Base64
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Test

class CounterParityTest {
    @Test fun verifiesAndStagesSharedRelease() {
        val dir = File("../../../fixtures/parity/counter")
        val release = Json.decodeFromString<SignedRelease>(dir.resolve("signed-release.json").readText())
        val key = Base64.getDecoder().decode(dir.resolve("public-key.txt").readText().trim())
        val root = Files.createTempDirectory("counter-parity")
        try {
            val cache = ReleaseCache(root, ReleaseVerifier(mapOf(release.keyId to key)))
            val manifest = cache.stage(release, dir.resolve("bundle.js").readBytes())
            assertEquals("dev.smush.example.counter", manifest.appId)
        } finally {
            root.toFile().deleteRecursively()
        }
    }
}
