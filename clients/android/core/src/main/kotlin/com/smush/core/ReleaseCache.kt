package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.nio.channels.FileChannel
import java.nio.file.StandardOpenOption

/** Immutable release directories and atomically replaced pointer files. */
class ReleaseCache(private val root: Path, private val verifier: ReleaseVerifier, private val clock: () -> Long = System::currentTimeMillis, private val appId: String? = null) {
    init { Files.createDirectories(root) }
    private fun pointer(name: String): String? = root.resolve(name).takeIf(Files::exists)?.let(Files::readString)
    private fun setPointer(name: String, value: String) {
        val temp = Files.createTempFile(root, ".pointer-", ".tmp")
        Files.writeString(temp, value)
        Files.move(temp, root.resolve(name), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
    }
    fun stage(release: SignedRelease, bundle: ByteArray, assets: Map<String, ByteArray> = emptyMap()): Manifest {
        val manifest = verifier.verify(release)
        require(manifest.schemaVersion == 1 && manifest.entryBytes == bundle.size.toLong())
        val hash = MessageDigest.getInstance("SHA-256").digest(bundle).joinToString("") { "%02x".format(it) }
        require(manifest.entryObject == "sha256:$hash")
        require(manifest.assets.map { it.path }.distinct().size == manifest.assets.size)
        require(assets.keys == manifest.assets.map { it.path }.toSet())
        manifest.assets.forEach { asset ->
            require(asset.path.isNotEmpty() && !asset.path.startsWith("/") &&
                asset.path.split('/').none { it.isEmpty() || it == "." || it == ".." } && !asset.path.contains('\\'))
            val bytes = assets.getValue(asset.path)
            val digest = MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
            require(bytes.size.toLong() == asset.bytes && asset.hash == "sha256:$digest")
        }
        val releaseJson = Json.encodeToString(SignedRelease.serializer(), release)
        val releaseId = MessageDigest.getInstance("SHA-256").digest(releaseJson.toByteArray()).joinToString("") { "%02x".format(it) }
        val dir = root.resolve(releaseId)
        if (!Files.exists(dir)) {
            val temp = Files.createTempDirectory(root, ".stage-")
            Files.write(temp.resolve("bundle.js"), bundle)
            manifest.assets.forEach { asset ->
                val path = temp.resolve("assets").resolve(asset.path)
                Files.createDirectories(path.parent)
                Files.write(path, assets.getValue(asset.path))
            }
            Files.writeString(temp.resolve("release.json"), releaseJson)
            Files.move(temp, dir, StandardCopyOption.ATOMIC_MOVE)
        }
        setPointer("staged", releaseId)
        return manifest
    }
    @Serializable private data class Journal(val current: String? = null, val previous: String? = null, val sequence: Long = 0)
    private fun journal(): Journal = root.resolve("journal.json").takeIf(Files::exists)?.let {
        Json.decodeFromString<Journal>(Files.readString(it))
    } ?: Journal(pointer("current"), pointer("last-good"))
    private fun writeJournal(value: Journal) {
        val temp = Files.createTempFile(root, ".journal-", ".tmp")
        try {
            FileChannel.open(temp, StandardOpenOption.WRITE).use { channel ->
                val bytes = Json.encodeToString(Journal.serializer(), value).toByteArray(Charsets.UTF_8)
                val buffer = java.nio.ByteBuffer.wrap(bytes)
                while (buffer.hasRemaining()) channel.write(buffer)
                channel.force(true)
            }
            Files.move(temp, root.resolve("journal.json"), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
            FileChannel.open(root, StandardOpenOption.READ).use { it.force(true) }
        } finally { Files.deleteIfExists(temp) }
    }
    fun sequence(): Long = journal().sequence
    fun beginBoot(): Path {
        val candidate = requireNotNull(pointer("staged"))
        verifyCached(candidate)
        setPointer("boot", "$candidate\n${clock()}")
        return root.resolve(candidate).resolve("bundle.js")
    }
    fun ready(sequence: Long = journal().sequence + 1) {
        val parts = requireNotNull(pointer("boot")).split('\n'); require(parts.size == 2 && clock() - parts[1].toLong() in 0..2000)
        val old = journal()
        require(sequence > old.sequence) { "Stale deployment sequence" }
        writeJournal(Journal(parts[0], old.current, sequence))
        Files.deleteIfExists(root.resolve("boot")); Files.deleteIfExists(root.resolve("staged"))
    }
    private fun verifyCached(id: String): Path {
        require(id.matches(Regex("[0-9a-f]{64}")))
        val dir = root.resolve(id)
        val releaseText = Files.readString(dir.resolve("release.json"))
        val releaseId = MessageDigest.getInstance("SHA-256").digest(releaseText.toByteArray()).joinToString("") { "%02x".format(it) }
        require(id == releaseId)
        val manifest = verifier.verify(Json.decodeFromString<SignedRelease>(releaseText))
        require(manifest.schemaVersion == 1 && (appId == null || manifest.appUuid == appId) && "android" in manifest.targets)
        fun checkFile(path: Path, expected: String, size: Long) {
            require(Files.isRegularFile(path) && Files.size(path) == size)
            val hash = MessageDigest.getInstance("SHA-256").digest(Files.readAllBytes(path)).joinToString("") { "%02x".format(it) }
            require(expected == "sha256:$hash")
        }
        val bundle = dir.resolve("bundle.js")
        checkFile(bundle, manifest.entryObject, manifest.entryBytes)
        require(manifest.assets.map { it.path }.distinct().size == manifest.assets.size)
        manifest.assets.forEach {
            require(it.path.isNotEmpty() && !it.path.startsWith("/") && !it.path.contains('\\') && it.path.split('/').none { part -> part.isEmpty() || part == "." || part == ".." })
            checkFile(dir.resolve("assets").resolve(it.path), it.hash, it.bytes)
        }
        return bundle
    }
    fun current(): Path? {
        val state = journal()
        for (id in listOfNotNull(state.current, state.previous)) {
            val verified = runCatching { verifyCached(id) }.getOrNull()
            if (verified != null) return verified
            if (id.matches(Regex("[0-9a-f]{64}"))) {
                val dir = root.resolve(id)
                if (Files.exists(dir)) Files.move(dir, root.resolve(".quarantine-$id-${clock()}"))
            }
        }
        return null
    }
    fun recover(): Path? {
        if (Files.exists(root.resolve("boot"))) { Files.delete(root.resolve("boot")); Files.deleteIfExists(root.resolve("staged")) }
        return current()
    }
}
