package com.smush.core

import java.nio.file.Files
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

/**
 * The host-owned root may sit under a symlinked system ancestor (Android: /data/user/0 -> /data/data,
 * seen on the CI emulator), so links above the root must not refuse every call; links inside it still must.
 */
class AppFilesAnchorTest {
    @Test
    fun symlinkedAncestorOfTheHostRootIsAllowedButLinksInsideTheSandboxAreRefused() {
        val tmp = Files.createTempDirectory("smush-anchor")
        try {
            val real = Files.createDirectories(tmp.resolve("data/data/com.smush.app/no_backup"))
            val alias = Files.createSymbolicLink(tmp.resolve("user0"), tmp.resolve("data/data"))
            val storage = JvmFileStorage(alias.resolve("com.smush.app/no_backup"), "app-a")
            val written = storage.call("files.write", buildJsonObject {
                put("path", JsonPrimitive("notes/a.txt")); put("data", JsonPrimitive("hi"))
            }).jsonObject
            assertEquals("true", written["created"]?.jsonPrimitive?.content)
            assertEquals(2L, storage.usedBytes())

            val filesDir = Files.list(real.resolve("apps")).use { it.findFirst().get() }.resolve("files")
            Files.createSymbolicLink(filesDir.resolve("escape"), tmp)
            val e = assertThrows(CapabilityException::class.java) {
                storage.call("files.read", buildJsonObject { put("path", JsonPrimitive("escape/x")) })
            }
            assertEquals("DENIED", e.code)
        } finally {
            Files.walk(tmp).use { paths -> paths.sorted(Comparator.reverseOrder()).forEach { Files.deleteIfExists(it) } }
        }
    }
    @Test
    fun finalAndTemporarySymlinksAreRefused() {
        val tmp = Files.createTempDirectory("smush-links")
        try {
            val storage = JvmFileStorage(tmp, "app-a")
            storage.call("files.write", buildJsonObject {
                put("path", JsonPrimitive("seed")); put("data", JsonPrimitive("seed"))
            })
            val files = Files.list(tmp.resolve("apps")).use { it.findFirst().get() }.resolve("files")
            val outside = tmp.resolve("outside")
            Files.write(outside, "safe".toByteArray())
            val link = Files.createSymbolicLink(files.resolve("link"), outside)
            for (method in listOf("files.read", "files.write")) {
                val error = assertThrows(CapabilityException::class.java) {
                    storage.call(method, buildJsonObject {
                        put("path", JsonPrimitive("link")); if (method == "files.write") put("data", JsonPrimitive("bad"))
                    })
                }
                assertEquals("DENIED", error.code)
            }
            assertThrows(Exception::class.java) { writeNewAppFile(link, "bad".toByteArray()) }
            assertEquals("safe", String(Files.readAllBytes(outside)))
            assertEquals(true, Files.isSymbolicLink(link))
        } finally {
            Files.walk(tmp).use { paths -> paths.sorted(Comparator.reverseOrder()).forEach { Files.deleteIfExists(it) } }
        }
    }

}
