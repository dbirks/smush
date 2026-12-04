package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * RR9-003 regression tests: a concurrent (or earlier) writer that replaces a *directory component* of a
 * sandbox path with a symlink to an outside directory must never redirect reads, writes, removes or
 * renames outside the anchor. On a real device the only actors able to plant such a link are same-UID or
 * root (0700 + SELinux app_data_file); these tests simulate that attacker from the JVM side.
 */
class AppFilesToctouTest {

    private fun deleteTree(path: Path) {
        if (!Files.exists(path, java.nio.file.LinkOption.NOFOLLOW_LINKS)) return
        Files.walk(path).use { paths ->
            paths.sorted(Comparator.reverseOrder()).forEach { Files.deleteIfExists(it) }
        }
    }

    private fun namesIn(dir: Path): List<String> =
        Files.list(dir).use { stream -> stream.map { it.fileName.toString() }.sorted().toList() }

    private fun write(storage: JvmFileStorage, path: String, data: String) =
        storage.call("files.write", buildJsonObject {
            put("path", JsonPrimitive(path)); put("data", JsonPrimitive(data))
        })

    @Test
    fun parentDirectorySwappedForSymlinkBeforeEachOperationIsDeniedAndOutsideIsUntouched() {
        val tmp = Files.createTempDirectory("smush-toctou-static")
        try {
            val storage = JvmFileStorage(tmp, "app-a")
            write(storage, "notes/seed.txt", "seed")
            val files = Files.list(tmp.resolve("apps")).use { it.findFirst().get() }.resolve("files")
            val outside = tmp.resolve("outside")
            Files.createDirectories(outside)
            Files.write(outside.resolve("victim.txt"), "victim".toByteArray())
            Files.write(outside.resolve("seed.txt"), "victim-seed".toByteArray())
            val before = namesIn(outside)

            // Swap the real notes/ dir for a symlink to the outside dir.
            Files.delete(files.resolve("notes/seed.txt"))
            Files.delete(files.resolve("notes"))
            Files.createSymbolicLink(files.resolve("notes"), outside)

            val operations: List<Pair<String, kotlinx.serialization.json.JsonObject>> = listOf(
                "files.read" to buildJsonObject { put("path", JsonPrimitive("notes/victim.txt")) },
                "files.write" to buildJsonObject {
                    put("path", JsonPrimitive("notes/new.txt")); put("data", JsonPrimitive("bad"))
                },
                "files.remove" to buildJsonObject { put("path", JsonPrimitive("notes/victim.txt")) },
                "files.list" to buildJsonObject { put("dir", JsonPrimitive("notes")) },
            )
            for ((method, args) in operations) {
                val error = assertThrows(CapabilityException::class.java) {
                    storage.call(method, args)
                }
                assertEquals("DENIED must be raised by $method", "DENIED", error.code)
            }
            // Quota accounting never follows the planted link: the 17 bytes outside are not counted, and the
            // link itself does not make quota-checked writes fail (it counts as zero, like Apple's scan).
            assertEquals(0L, storage.usedBytes())

            assertEquals(before, namesIn(outside))
            assertEquals("victim", String(Files.readAllBytes(outside.resolve("victim.txt"))))
            assertEquals("victim-seed", String(Files.readAllBytes(outside.resolve("seed.txt"))))
            assertTrue(Files.isSymbolicLink(files.resolve("notes")))
        } finally {
            deleteTree(tmp)
        }
    }

    @Test
    fun concurrentDirSymlinkSwapDuringWritesNeverLeaksFilesOutsideTheAnchor() {
        val tmp = Files.createTempDirectory("smush-toctou-race")
        val stop = AtomicBoolean(false)
        val swaps = AtomicInteger()
        try {
            val storage = JvmFileStorage(tmp, "app-a")
            write(storage, "notes/seed.txt", "seed")
            val files = Files.list(tmp.resolve("apps")).use { it.findFirst().get() }.resolve("files")
            val outside = Files.createDirectories(tmp.resolve("outside"))
            Files.write(outside.resolve("victim.txt"), "victim".toByteArray())
            Files.write(outside.resolve("seed.txt"), "victim-seed".toByteArray())
            val notes = files.resolve("notes")
            val aside = files.resolve("notes-aside")

            // Background "attacker": flip notes/ between a real directory and a symlink to outside/.
            // The real directory is renamed aside (atomic, works even while the victim keeps writing into
            // it), so the swap can win against in-flight createDirectories calls.
            val attacker = Thread {
                while (!stop.get()) {
                    try {
                        if (Files.isDirectory(notes, java.nio.file.LinkOption.NOFOLLOW_LINKS)) {
                            Files.move(notes, aside)
                            Files.createSymbolicLink(notes, outside)
                            swaps.incrementAndGet()
                        } else if (Files.isSymbolicLink(notes)) {
                            Files.delete(notes)
                            try {
                                Files.move(aside, notes)
                            } catch (_: java.nio.file.DirectoryNotEmptyException) {
                                // The victim's createDirectories raced us and recreated notes/; its
                                // content is only our renamed dir, merged back is unnecessary.
                                deleteTree(aside)
                            }
                        }
                    } catch (_: Exception) {
                        // Lost one race (e.g. createSymbolicLink/FileAlreadyExists against the victim);
                        // the next iteration re-reads the state, so the invariant recovers.
                    }
                }
            }
            attacker.isDaemon = true
            attacker.start()

            var failures = 0
            for (i in 0 until 200) {
                try {
                    write(storage, "notes/f$i.txt", "payload-$i")
                } catch (_: Exception) {
                    failures++ // A lost race may fail; it must never escape.
                }
            }
            stop.set(true)
            attacker.join(10_000)
            assertTrue("attacker thread did not stop", !attacker.isAlive)

            // The swap loop really did race the victim.
            assertTrue("the swap loop must actually race", swaps.get() > 0)
            // Nothing was ever written into the outside directory, no matter how many swaps ran:
            // it still holds exactly the two files the attacker planted before the test.
            assertEquals(listOf("seed.txt", "victim.txt"), namesIn(outside))
            assertEquals("victim", String(Files.readAllBytes(outside.resolve("victim.txt"))))
            // With the directory restored, the sandbox still behaves normally.
            storage.call("files.list", buildJsonObject { put("dir", JsonPrimitive("notes")) })
            storage.usedBytes()
        } finally {
            stop.set(true)
            deleteTree(tmp)
        }
    }
}
