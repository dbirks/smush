package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import kotlinx.serialization.json.Json

/** Immutable release directories and atomically replaced pointer files. */
class ReleaseCache(private val root: Path, private val verifier: ReleaseVerifier, private val clock: () -> Long = System::currentTimeMillis) {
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
    fun beginBoot(): Path {
        val candidate = requireNotNull(pointer("staged"))
        setPointer("boot", "$candidate\n${clock()}")
        return root.resolve(candidate).resolve("bundle.js")
    }
    fun ready() {
        val parts = requireNotNull(pointer("boot")).split('\n'); require(parts.size == 2 && clock() - parts[1].toLong() in 0..2000)
        pointer("current")?.let { setPointer("last-good", it) }
        setPointer("current", parts[0]); Files.deleteIfExists(root.resolve("boot")); Files.deleteIfExists(root.resolve("staged"))
    }
    fun current(): Path? = (pointer("current") ?: pointer("last-good"))?.let { root.resolve(it).resolve("bundle.js") }
    fun recover(): Path? {
        if (Files.exists(root.resolve("boot"))) { Files.delete(root.resolve("boot")); Files.deleteIfExists(root.resolve("staged")) }
        return current()
    }
}
