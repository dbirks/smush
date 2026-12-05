package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.nio.channels.FileChannel
import java.nio.file.StandardOpenOption

interface CacheIo {
    fun directories(path: Path)
    fun tempFile(root: Path, prefix: String): Path
    fun tempDirectory(root: Path, prefix: String): Path
    fun write(path: Path, bytes: ByteArray)
    fun sync(path: Path, directory: Boolean = false)
    fun move(from: Path, to: Path, replace: Boolean = false)
    fun delete(path: Path)
}

object RealCacheIo : CacheIo {
    override fun directories(path: Path) { Files.createDirectories(path) }
    override fun tempFile(root: Path, prefix: String): Path = Files.createTempFile(root, prefix, ".tmp")
    override fun tempDirectory(root: Path, prefix: String): Path = Files.createTempDirectory(root, prefix)
    override fun write(path: Path, bytes: ByteArray) { Files.write(path, bytes) }
    override fun sync(path: Path, directory: Boolean) {
        FileChannel.open(path, if (directory) StandardOpenOption.READ else StandardOpenOption.WRITE).use { it.force(true) }
    }
    override fun move(from: Path, to: Path, replace: Boolean) {
        if (replace) Files.move(from, to, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
        else Files.move(from, to, StandardCopyOption.ATOMIC_MOVE)
    }
    override fun delete(path: Path) { Files.deleteIfExists(path) }
}

/**
 * Immutable release directories and atomically replaced pointer files.
 *
 * NATIVE-014: [onFullVerify] is a test seam counting the expensive verifications (bundle plus every
 * manifest asset) this process actually performed; it fires once per fully checked release directory.
 */
class ReleaseCache(private val root: Path, private val verifier: ReleaseVerifier, private val clock: () -> Long = System::currentTimeMillis, private val appId: String? = null, private val io: CacheIo = RealCacheIo, private val onFullVerify: (String) -> Unit = {}) {
    internal constructor(root: Path, verifier: ReleaseVerifier, io: CacheIo) : this(root, verifier, System::currentTimeMillis, null, io, {})
    init { io.directories(root) }
    private fun pointer(name: String): String? = root.resolve(name).takeIf(Files::exists)?.let { String(Files.readAllBytes(it), Charsets.UTF_8) }
    private fun setPointer(name: String, value: String) {
        val temp = io.tempFile(root, ".pointer-")
        io.write(temp, value.toByteArray(Charsets.UTF_8))
        io.sync(temp)
        io.move(temp, root.resolve(name), replace = true)
        io.sync(root, directory = true)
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
            val temp = io.tempDirectory(root, ".stage-")
            io.write(temp.resolve("bundle.js"), bundle)
            io.sync(temp.resolve("bundle.js"))
            manifest.assets.forEach { asset ->
                val path = temp.resolve("assets").resolve(asset.path)
                io.directories(path.parent)
                io.write(path, assets.getValue(asset.path))
                io.sync(path)
                var parent = path.parent
                while (parent != temp) { io.sync(parent, directory = true); parent = parent.parent }
            }
            io.write(temp.resolve("release.json"), releaseJson.toByteArray(Charsets.UTF_8))
            io.sync(temp.resolve("release.json"))
            io.sync(temp, directory = true)
            io.move(temp, dir)
            io.sync(root, directory = true)
        }
        setPointer("staged", releaseId)
        return manifest
    }
    @Serializable private data class Journal(val current: String? = null, val previous: String? = null, val sequence: Long = 0, val appId: String? = null, val name: String? = null)
    private fun quarantine(path: Path) {
        if (Files.exists(path)) {
            io.move(path, root.resolve(".quarantine-${path.fileName}-${java.util.UUID.randomUUID()}"))
            io.sync(root, directory = true)
        }
    }
    private fun journal(): Journal {
        val legacyState = root.resolve("state.json")
        if (Files.exists(legacyState) && runCatching { Json.parseToJsonElement(String(Files.readAllBytes(legacyState), Charsets.UTF_8)) }.isFailure) quarantine(legacyState)
        val file = root.resolve("journal.json")
        if (!Files.exists(file)) return Journal(pointer("current"), pointer("last-good"))
        return try { Json.decodeFromString<Journal>(String(Files.readAllBytes(file), Charsets.UTF_8)) } catch (_: Exception) {
            quarantine(file)
            Journal().also { writeJournal(it) }
        }
    }
    fun metadata(): Pair<String, String>? = journal().let { j ->
        if (j.current != null && j.appId != null && j.name != null) j.appId to j.name else null
    }
    private fun writeJournal(value: Journal) {
        val temp = io.tempFile(root, ".journal-")
        io.write(temp, Json.encodeToString(Journal.serializer(), value).toByteArray(Charsets.UTF_8))
        io.sync(temp)
        io.move(temp, root.resolve("journal.json"), replace = true)
        io.sync(root, directory = true)
    }

    fun migrateMetadata(id: String, name: String) {
        val state = journal()
        if (state.appId == null && current() != null) {
            val verified = journal()
            writeJournal(verified.copy(appId = id, name = name))
        }
    }
    fun sequence(): Long = journal().sequence
    fun beginBoot(): Path {
        val candidate = requireNotNull(pointer("staged"))
        verifyCached(candidate)
        setPointer("boot", "$candidate\n${clock()}")
        return root.resolve(candidate).resolve("bundle.js")
    }
    fun ready(sequence: Long = journal().sequence + 1, name: String? = null) {
        val parts = requireNotNull(pointer("boot")).split('\n'); require(parts.size == 2 && clock() - parts[1].toLong() in 0..2000)
        val old = journal()
        require(sequence > old.sequence) { "Stale deployment sequence" }
        writeJournal(Journal(parts[0], old.current, sequence, appId ?: old.appId, name ?: old.name))
        io.delete(root.resolve("boot")); io.delete(root.resolve("staged"))
    }
    /** Manifest asset paths are relative, backslash-free and carry no empty, `.` or `..` segment. */
    private fun safeAssetPath(path: String) = path.isNotEmpty() && !path.startsWith("/") && !path.contains('\\') &&
        path.split('/').none { it.isEmpty() || it == "." || it == ".." }

    private fun checkFile(path: Path, expected: String, size: Long) {
        require(Files.isRegularFile(path) && Files.size(path) == size)
        require(expected == "sha256:${sha256Hex(Files.readAllBytes(path))}")
    }

    /**
     * Verify release directory [id]: the content-addressed directory name, the signature over the
     * manifest, the manifest's binding to this install and target, the bundle and every asset.
     *
     * NATIVE-014: the expensive sweep over every asset's content runs once per (directory, release id) per
     * process ([VerifiedReleases]). Every call — memoised or not — re-reads `release.json`, re-checks its
     * digest against the directory name, re-verifies the signature with the current [verifier], re-hashes
     * `bundle.js` and stat-checks every manifest asset's recorded size, so an altered executable, an altered
     * trust root and a truncated or replaced asset are never accepted from the memo. An asset's content is
     * hashed against the verified manifest when it is read, see [verifiedAsset].
     */
    private fun verifyCached(id: String): Pair<Path, Manifest> {
        require(id.matches(HEX64))
        val dir = root.resolve(id)
        val releaseText = String(Files.readAllBytes(dir.resolve("release.json")), Charsets.UTF_8)
        require(id == sha256Hex(releaseText.toByteArray(Charsets.UTF_8)))
        val manifest = verifier.verify(Json.decodeFromString<SignedRelease>(releaseText))
        require(manifest.schemaVersion == 1 && (appId == null || manifest.appUuid == appId) && "android" in manifest.targets)
        require(manifest.assets.map { it.path }.distinct().size == manifest.assets.size)
        val bundle = dir.resolve("bundle.js")
        checkFile(bundle, manifest.entryObject, manifest.entryBytes)
        if (VerifiedReleases.checked(dir)) {
            manifest.assets.forEach {
                require(safeAssetPath(it.path))
                val asset = dir.resolve("assets").resolve(it.path)
                require(Files.isRegularFile(asset) && Files.size(asset) == it.bytes)
            }
            return bundle to manifest
        }
        manifest.assets.forEach {
            require(safeAssetPath(it.path))
            checkFile(dir.resolve("assets").resolve(it.path), it.hash, it.bytes)
        }
        VerifiedReleases.remember(dir)
        onFullVerify(id)
        return bundle to manifest
    }

    /** The activated release after verification, with the manifest it verified against (null when none verifies). */
    private fun active(): Pair<Path, Manifest>? {
        val state = journal()
        var selected: String? = null
        var verified: Pair<Path, Manifest>? = null
        for (id in listOfNotNull(state.current, state.previous).distinct()) {
            verified = runCatching { verifyCached(id) }.getOrNull()
            if (verified != null) { selected = id; break }
            if (id.matches(HEX64)) quarantine(root.resolve(id))
        }
        if (selected != state.current) {
            val name = selected?.let {
                val release = Json.decodeFromString<SignedRelease>(String(Files.readAllBytes(root.resolve(it).resolve("release.json")), Charsets.UTF_8))
                verifier.verify(release).let { manifest -> manifest.displayName ?: manifest.appId }
            }
            writeJournal(state.copy(current = selected, previous = null, name = name))
        }
        return verified
    }

    /**
     * Bytes of asset [path] of the activated release, checked against the hash recorded in the verified
     * manifest (NATIVE-014). Returns null instead of throwing when no release verifies, [path] is not in
     * the verified manifest, or the file on disk no longer matches it — a tampered asset is refused here
     * even after the release's one full verification. The bundle and the other assets are not re-read.
     */
    fun verifiedAsset(path: String): ByteArray? {
        if (!safeAssetPath(path)) return null
        val active = runCatching { active() }.getOrNull() ?: return null
        val entry = active.second.assets.firstOrNull { it.path == path } ?: return null
        val file = active.first.parent.resolve("assets").resolve(path)
        // Size is checked before the read so an altered file cannot make the host allocate without bound.
        if (!Files.isRegularFile(file) || Files.size(file) != entry.bytes) return null
        val bytes = runCatching { Files.readAllBytes(file) }.getOrNull() ?: return null
        return bytes.takeIf { entry.hash == "sha256:${sha256Hex(it)}" }
    }

    /** Path of the activated release's bundle, or null when no release verifies (NATIVE-014: see `verifyCached`). */
    fun current(): Path? = active()?.first
    fun recover(): Path? {
        if (Files.exists(root.resolve("boot"))) { io.delete(root.resolve("boot")); io.delete(root.resolve("staged")) }
        return current()
    }

    private companion object {
        val HEX64 = Regex("[0-9a-f]{64}")
    }
}

/** Absolute, normalised path of a release directory — the key of [VerifiedReleases]. */
private fun memoKey(dir: Path): String = dir.toAbsolutePath().normalize().toString()

private fun sha256Hex(bytes: ByteArray): String =
    MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

/**
 * Release directories whose full verification (bundle plus every manifest asset, NATIVE-014) already ran
 * in this process. Content-addressed directory names make a new generation a new key, so an entry stands
 * for "verified once per generation"; [forgetVerifiedReleases] simulates a fresh process.
 */
private object VerifiedReleases {
    val done = java.util.concurrent.ConcurrentHashMap<String, Boolean>()
    fun checked(dir: Path): Boolean = done.containsKey(memoKey(dir))
    fun remember(dir: Path) { done[memoKey(dir)] = true }
}

/**
 * Forget every memoised full verification (NATIVE-014): the next read of each release re-hashes its bundle
 * and all of its assets, as a fresh process would. Tests and a trust-root change use this.
 */
fun forgetVerifiedReleases() { VerifiedReleases.done.clear() }
