package com.smush.core

import java.nio.ByteBuffer
import java.nio.channels.Channels
import java.nio.file.StandardOpenOption.*
import java.nio.file.attribute.BasicFileAttributes
import java.time.Instant
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.nio.file.Files
import java.nio.file.LinkOption.NOFOLLOW_LINKS
import java.nio.file.Path
import java.nio.file.SecureDirectoryStream
import java.security.MessageDigest
import java.util.Base64
import kotlinx.serialization.json.*

/**
 * Helpers for opening and renaming the *final* component of sandbox paths without following links.
 *
 * When the platform returns a [SecureDirectoryStream] for the parent directory (Android API 26+ ships
 * `sun.nio.fs.UnixSecureDirectoryStream`, which is `openat`-backed), the final component is opened,
 * deleted and renamed relative to the held directory descriptor, so a concurrent writer cannot swap a
 * checked directory component for a symlink between our path check and the syscall that touches the file.
 * On a plain JVM the same provider is present on Linux/macOS, so unit tests exercise the same code.
 * The stream open itself uses `O_DIRECTORY | O_NOFOLLOW`, so a component that was replaced by a symlink
 * makes the open fail rather than redirect the operation.
 */
internal object AppFileSecureIo {

    /** Relative one-component path under [dirPath] (the stream API takes paths, not names). */
    private fun relative(dirPath: Path, name: String): Path = dirPath.fileSystem.getPath(name)

    /**
     * True when [path]'s filesystem hands out [SecureDirectoryStream]s. Probed by opening a stream rather
     * than by provider class name: the provider is `LinuxFileSystemProvider` on Linux and Android (a
     * subclass of the Unix provider), so a name check silently disabled the secure path. Cached per
     * filesystem; the probe directory is the sandbox anchor, which always exists when files are used.
     */
    fun supportsSecureDirs(path: Path): Boolean =
        secureSupport.getOrPut(path.fileSystem) {
            try {
                Files.newDirectoryStream(path).use { it is SecureDirectoryStream<*> }
            } catch (_: Exception) {
                // Cannot probe (directory missing): assume the platform default for Unix-like systems.
                java.io.File.separatorChar == '/'
            }
        }

    private val secureSupport = java.util.concurrent.ConcurrentHashMap<java.nio.file.FileSystem, Boolean>()

    /**
     * Open [name] below the directory held by [dir]. [beforeCreate] re-validates the full path just
     * before creation; the caller re-validates again right after the open.
     */
    fun createFinal(
        dir: SecureDirectoryStream<Path>,
        dirPath: Path,
        name: String,
        beforeCreate: () -> Unit,
    ): java.nio.channels.SeekableByteChannel {
        try {
            beforeCreate()
            val channel = dir.newByteChannel(
                relative(dirPath, name),
                setOf(CREATE_NEW, WRITE, NOFOLLOW_LINKS),
            )
            // Post-open verification: the entry we just created must still be there under that name at
            // the moment we return; if it vanished (component swapped mid-flight) remove what we created
            // — relative to the held directory descriptor, so inside the anchor only — and refuse.
            try {
                dirPath.resolve(name).toRealPath(NOFOLLOW_LINKS)
            } catch (_: Exception) {
                try { dir.deleteFile(relative(dirPath, name)) } catch (_: Exception) {}
                throw CapabilityException("DENIED", "symbolic link in file path")
            }
            return channel
        } catch (e: CapabilityException) {
            throw e
        } catch (_: java.nio.file.FileSystemAlreadyExistsException) {
            // The temp name is UUID-fresh, so a collision is not a symlink problem; report like call().
            throw CapabilityException("INTERNAL", "file operation failed")
        } catch (_: Exception) {
            throw CapabilityException("DENIED", "symbolic link in file path")
        }
    }

    /** Open [name] below [dirPath] for reading; null when the entry vanished mid-flight. */
    fun openFinal(dir: SecureDirectoryStream<Path>, dirPath: Path, name: String): java.nio.channels.SeekableByteChannel? {
        val channel = try {
            dir.newByteChannel(relative(dirPath, name), setOf(READ, NOFOLLOW_LINKS))
        } catch (_: NoSuchFileException) {
            return null
        } catch (_: java.nio.file.DirectoryNotEmptyException) {
            throw CapabilityException("NOT_FOUND")
        } catch (_: Exception) {
            // ELOOP / not a regular file / provider refusal: fail closed the same way the walk does.
            throw CapabilityException("DENIED", "symbolic link in file path")
        }
        return channel
    }

    /** Delete [name] relative to [dirPath]; false when it vanished mid-flight. */
    fun deleteFinal(dir: SecureDirectoryStream<Path>, dirPath: Path, name: String): Boolean {
        try {
            dir.deleteFile(relative(dirPath, name))
            return true
        } catch (_: NoSuchFileException) {
            return false
        } catch (_: Exception) {
            throw CapabilityException("DENIED", "symbolic link in file path")
        }
    }

    /**
     * rename [fromName] -> [toName] relative to [dirPath], both names inside the same held directory
     * descriptor. Per the [SecureDirectoryStream.move] contract this is an atomic rename that replaces
     * an existing target, resolved without following links in the two final components.
     */
    fun moveFinal(dir: SecureDirectoryStream<Path>, dirPath: Path, fromName: String, toName: String) {
        try {
            dir.move(relative(dirPath, fromName), dir, relative(dirPath, toName))
        } catch (_: Exception) {
            throw CapabilityException("DENIED", "symbolic link in file path")
        }
    }
}

/**
 * Create a fresh regular file at [path] and write [bytes] with an independent post-open verification:
 * the opened entry must still be a regular file (lstat, no link following) when the write is durable,
 * otherwise the file is removed and the call fails. Used as the fallback when the platform provider
 * cannot hand out a [SecureDirectoryStream] for the parent directory.
 */
internal fun writeNewAppFile(path: Path, bytes: ByteArray) {
    val channel = Files.newByteChannel(path, CREATE_NEW, WRITE, NOFOLLOW_LINKS)
    var verified = false
    try {
        channel.use {
            if (!Files.readAttributes(path, BasicFileAttributes::class.java, NOFOLLOW_LINKS).isRegularFile)
                throw CapabilityException("DENIED", "symbolic link in file path")
            val buffer = ByteBuffer.wrap(bytes)
            while (buffer.hasRemaining()) it.write(buffer)
            if (it is java.nio.channels.FileChannel) it.force(true)
            verified = true
        }
    } finally {
        if (!verified) Files.deleteIfExists(path)
    }
}

interface AppFileStorage {
    fun call(method: String, args: JsonObject): JsonElement
}

/**
 * Shared accounting and retention tracker for retained and in-progress voice recordings under
 * `apps/<hash>/voice` (RR12-002).
 *
 * Links are never followed and count as zero bytes, matching [JvmFileStorage.usedBytes]. Active
 * recording reservations are tracked per normalized voice directory so concurrent KV, DB, file,
 * and voice writes observe the reserved budget without holding a storage lock across user input.
 */
internal object VoiceStorageTracker {
    private val locks = ConcurrentHashMap<Path, Any>()
    private val reservationsLock = Any()
    private val reservations = HashMap<Path, MutableMap<Path, Long>>()

    fun lockFor(voiceDir: Path): Any =
        locks.computeIfAbsent(voiceDir.toAbsolutePath().normalize()) { Any() }

    fun reserve(voiceDir: Path, destination: Path, maxBytes: Long) {
        val dirKey = voiceDir.toAbsolutePath().normalize()
        val destKey = destination.toAbsolutePath().normalize()
        synchronized(reservationsLock) {
            reservations.getOrPut(dirKey) { HashMap() }[destKey] = maxBytes.coerceAtLeast(0L)
        }
    }

    fun release(voiceDir: Path, destination: Path) {
        val dirKey = voiceDir.toAbsolutePath().normalize()
        val destKey = destination.toAbsolutePath().normalize()
        synchronized(reservationsLock) {
            val map = reservations[dirKey] ?: return
            map.remove(destKey)
            if (map.isEmpty()) reservations.remove(dirKey)
        }
    }

    /** Total bytes used by retained regular files and active reservations in [voiceDir]. */
    fun usedBytes(voiceDir: Path): Long {
        val dirKey = voiceDir.toAbsolutePath().normalize()
        val reservedMap = synchronized(reservationsLock) {
            reservations[dirKey]?.toMap().orEmpty()
        }
        var total = 0L
        val seen = HashSet<Path>()
        if (Files.isDirectory(dirKey, NOFOLLOW_LINKS)) {
            Files.walk(dirKey).use { paths ->
                paths.forEach { path ->
                    if (Files.isRegularFile(path, NOFOLLOW_LINKS)) {
                        val size = runCatching { Files.size(path) }.getOrDefault(0L)
                        val norm = path.toAbsolutePath().normalize()
                        seen.add(norm)
                        val reserved = reservedMap[norm] ?: 0L
                        total += maxOf(size, reserved)
                    }
                }
            }
        }
        for ((path, reserved) in reservedMap) {
            if (path !in seen) {
                total += reserved
            }
        }
        return total
    }

    private data class RetainedRecording(
        val path: Path,
        val modifiedAt: Instant,
        val name: String,
    )

    /**
     * Prune completed `.m4a` recordings in [voiceDir]: delete any older than [maxAgeMs] relative
     * to [nowMs], and keep at most [maxKeep] newest among the remainder. Active recordings and
     * non-regular entries (including symbolic links) are untouched.
     */
    fun pruneRetention(voiceDir: Path, nowMs: Long, maxKeep: Int, maxAgeMs: Long) {
        val dirKey = voiceDir.toAbsolutePath().normalize()
        if (!Files.isDirectory(dirKey, NOFOLLOW_LINKS)) return
        val activePaths = synchronized(reservationsLock) {
            reservations[dirKey]?.keys?.toSet().orEmpty()
        }
        val survivors = ArrayList<RetainedRecording>()
        Files.list(dirKey).use { stream ->
            val iterator = stream.iterator()
            while (iterator.hasNext()) {
                val entry = iterator.next()
                val norm = entry.toAbsolutePath().normalize()
                if (norm in activePaths) continue
                val attrs = runCatching {
                    Files.readAttributes(entry, BasicFileAttributes::class.java, NOFOLLOW_LINKS)
                }.getOrNull() ?: continue
                if (!attrs.isRegularFile) continue
                val fileName = entry.fileName?.toString() ?: continue
                if (!fileName.endsWith(".m4a")) continue
                val mtime = attrs.lastModifiedTime().toInstant()
                if (nowMs - mtime.toEpochMilli() >= maxAgeMs) {
                    runCatching { Files.deleteIfExists(entry) }
                } else {
                    survivors.add(RetainedRecording(entry, mtime, fileName))
                }
            }
        }
        val limit = maxKeep.coerceAtLeast(0)
        if (survivors.size > limit) {
            survivors.sortWith(
                compareByDescending<RetainedRecording> { it.modifiedAt }
                    .thenByDescending { it.name },
            )
            for (index in limit until survivors.size) {
                runCatching { Files.deleteIfExists(survivors[index].path) }
            }
        }
    }
}

/**
 * File storage rooted in a hashed install directory. All operations refuse symbolic links.
 *
 * Symlink-swap TOCTOU hardening (RR9-003). Every path is first walked component-by-component from the
 * trusted anchor ([checked]), then the final component is created/opened/deleted/renamed relative to an
 * [SecureDirectoryStream] descriptor of the parent directory when the provider supports one (it does on
 * Android API 26+ and on the CI JVM), with a post-open re-walk and, for writes, a post-move
 * `toRealPath()` containment verification; any failed post-check deletes what was written (inside the
 * anchor only) and throws DENIED "symbolic link in file path". Residual risk that is deliberately
 * accepted: these remain separate syscalls, so a same-UID process or root — the only actors that can
 * reach this 0700, SELinux `app_data_file`-labelled directory at all — can still win a race in the window
 * between the stream open and the final verification, or replace an *intermediate* directory (streams
 * protect one level only). Guest APIs expose no symlink-creation call, and a planted symlink into another
 * package's storage still fails at that package's SELinux label, so the residual attacker already owns
 * this app's data. See docs/research/rr9-003-symlink-toctou.md §1 and §4.2 for the platform analysis and
 * for why the full per-component `openat` walk was promoted only on Apple.
 */
class JvmFileStorage(
    root: Path,
    appId: String,
    private val maxFileBytes: Long = 1024L * 1024,
    private val maxAppBytes: Long = 100L * 1024 * 1024,
    private val io: CacheIo = RealCacheIo,
    private val otherBytes: () -> Long = { 0L },
    private val lock: Any = Any(),
) : AppFileStorage {
    /** Trusted anchor: the host-owned directory (e.g. noBackupFilesDir). Its ancestors may be system symlinks
     *  (Android's /data/user/0 -> /data/data), so only components below it are checked for links. */
    private val anchor = root.toAbsolutePath().normalize()
    private val appDir = anchor.resolve("apps").resolve(
        MessageDigest.getInstance("SHA-256").digest(appId.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) },
    )
    private val base = appDir.resolve("files")
    internal val voiceDir: Path = appDir.resolve("voice")
    internal val quotaLock: Any get() = lock
    internal val quotaMaxBytes: Long get() = maxAppBytes

    internal fun matchesVoiceDir(dir: Path): Boolean =
        dir.toAbsolutePath().normalize() == voiceDir

    private fun validate(value: String, empty: Boolean = false): String {
        if (empty && value.isEmpty()) return value
        if (!Regex("^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$").matches(value) || ".." in value ||
            value.split('/').any { it.isEmpty() || it == "." }) throw CapabilityException("INVALID_ARGUMENT", "invalid file path")
        return value
    }

    /**
     * Parent-directory stream for the final-component helpers. On a provider that supports secure
     * streams (every platform we ship) a failure to obtain one is always a mid-flight component swap
     * or a vanished directory, so it fails closed instead of retrying through the racy path-based
     * fallback; null is returned only on providers that cannot give a stream at all.
     */
    private fun openSecureDir(dir: Path): SecureDirectoryStream<Path>? {
        if (!AppFileSecureIo.supportsSecureDirs(anchor)) return null
        // Walk from the trusted anchor one component at a time, each opened relative to its parent's
        // descriptor with NOFOLLOW_LINKS. Opening `dir` by path would follow a symlink swapped in at any
        // component between the check and the open (the concurrent swap test caught exactly that).
        @Suppress("UNCHECKED_CAST")
        var current: SecureDirectoryStream<Path> = try {
            Files.newDirectoryStream(anchor) as? SecureDirectoryStream<Path>
        } catch (_: Exception) {
            null
        } ?: throw CapabilityException("DENIED", "symbolic link in file path")
        try {
            for (part in anchor.relativize(dir.toAbsolutePath().normalize())) {
                if (part.toString().isEmpty()) continue
                val next = try {
                    current.newDirectoryStream(part, NOFOLLOW_LINKS)
                } catch (_: Exception) {
                    throw CapabilityException("DENIED", "symbolic link in file path")
                }
                current.close()
                current = next
            }
            return current
        } catch (e: Throwable) {
            current.close()
            throw e
        }
    }

    private fun checked(path: Path) {
        val absolute = path.toAbsolutePath().normalize()
        if (!absolute.startsWith(anchor)) throw CapabilityException("DENIED", "file path outside the sandbox")
        var current = anchor
        for (part in anchor.relativize(absolute)) {
            if (part.toString().isEmpty()) continue
            current = current.resolve(part)
            if (Files.isSymbolicLink(current)) throw CapabilityException("DENIED", "symbolic link in file path")
        }
    }

    /**
     * Count only regular files. Links are never followed (Files.walk does not follow them by default) and
     * count as zero, matching Apple's no-follow quota scan: a link planted in the sandbox must not turn
     * every quota-checked write (KV, db, files) into DENIED. files.* still refuse to open through links.
     */
    fun usedBytes(): Long = synchronized(lock) {
        checked(base)
        if (!Files.exists(base, NOFOLLOW_LINKS)) return@synchronized 0L
        Files.walk(base).use { paths ->
            paths.mapToLong { path ->
                if (Files.isRegularFile(path, NOFOLLOW_LINKS)) Files.size(path) else 0L
            }.sum()
        }
    }

    /** Bytes occupied by retained and in-progress recordings in this app's voice directory; links count zero. */
    fun voiceBytes(): Long = synchronized(lock) {
        VoiceStorageTracker.usedBytes(voiceDir)
    }

    /** Total bytes counted against this app's shared 100 MiB budget (files + voice + DB/KV). */
    fun appUsedBytes(): Long = synchronized(lock) {
        usedBytes() + voiceBytes() + otherBytes()
    }

    override fun call(method: String, args: JsonObject): JsonElement = synchronized(lock) {
        try { execute(method, args) } catch (e: CapabilityException) { throw e }
        catch (_: Exception) { throw CapabilityException("INTERNAL", "file operation failed") }
    }

    /** Post-write verification: dest must exist, be a regular file, and resolve inside the anchor. */
    private fun verifyMovedIntoPlace(dest: Path) {
        val key = try {
            Files.readAttributes(dest, BasicFileAttributes::class.java, NOFOLLOW_LINKS)
        } catch (_: Exception) {
            throw CapabilityException("DENIED", "symbolic link in file path")
        }
        if (!key.isRegularFile) throw CapabilityException("DENIED", "symbolic link in file path")
        val inside = try { dest.toRealPath().startsWith(anchor.toRealPath()) } catch (_: Exception) { false }
        if (!inside) throw CapabilityException("DENIED", "symbolic link in file path")
    }

    private fun execute(method: String, args: JsonObject): JsonElement {
        val allowed = when (method) {
            "files.read" -> setOf("path", "encoding")
            "files.write" -> setOf("path", "encoding", "data")
            "files.list" -> setOf("dir", "limit")
            "files.remove" -> setOf("path")
            else -> throw CapabilityException("UNAVAILABLE")
        }
        if ((args.keys - allowed).isNotEmpty()) throw CapabilityException("INVALID_ARGUMENT")
        fun string(key: String): String? = args[key]?.let { (it as? JsonPrimitive)?.takeIf { p -> p.isString }?.content ?: throw CapabilityException("INVALID_ARGUMENT") }
        val name = validate(if (method == "files.list") string("dir") ?: "" else string("path") ?: throw CapabilityException("INVALID_ARGUMENT"), method == "files.list")
        val path = base.resolve(name)
        checked(path)
        return when (method) {
            "files.read" -> {
                if (!Files.isRegularFile(path, NOFOLLOW_LINKS)) throw CapabilityException("NOT_FOUND")
                lateinit var attrs: BasicFileAttributes
                val bytes = openForRead(path) { opened ->
                    checked(opened)
                    attrs = Files.readAttributes(opened, BasicFileAttributes::class.java, NOFOLLOW_LINKS)
                    if (!attrs.isRegularFile) throw CapabilityException("DENIED")
                    if (attrs.size() > maxFileBytes) throw CapabilityException("QUOTA")
                }
                val encoding = string("encoding") ?: "utf8"
                val data = when (encoding) {
                    "utf8" -> try { Charsets.UTF_8.newDecoder().decode(java.nio.ByteBuffer.wrap(bytes)).toString() } catch (_: Exception) { throw CapabilityException("INVALID_ARGUMENT") }
                    "base64" -> Base64.getEncoder().encodeToString(bytes)
                    else -> throw CapabilityException("INVALID_ARGUMENT")
                }
                buildJsonObject { put("path", name); put("encoding", encoding); put("data", data); put("sizeBytes", bytes.size); put("modifiedAt", attrs.lastModifiedTime().toInstant().toString()) }
            }
            "files.write" -> {
                val data = string("data") ?: throw CapabilityException("INVALID_ARGUMENT")
                val bytes = when (string("encoding") ?: "utf8") {
                    "utf8" -> data.toByteArray(Charsets.UTF_8)
                    "base64" -> try { Base64.getDecoder().decode(data) } catch (_: IllegalArgumentException) { throw CapabilityException("INVALID_ARGUMENT") }
                    else -> throw CapabilityException("INVALID_ARGUMENT")
                }
                if (bytes.size > maxFileBytes) throw CapabilityException("QUOTA")
                val exists = Files.exists(path, NOFOLLOW_LINKS)
                if (exists && !Files.isRegularFile(path, NOFOLLOW_LINKS)) throw CapabilityException("CONFLICT")
                val old = if (exists) Files.size(path) else 0L
                if (appUsedBytes() - old + bytes.size > maxAppBytes) throw CapabilityException("QUOTA")
                io.directories(path.parent)
                checked(path.parent)
                val tempName = ".smush-${UUID.randomUUID()}.tmp"
                val temp = path.parent.resolve(tempName)
                // A failed write must never destroy the previous contents: only unlink the destination
                // when it did not exist before this call (the temp is always removed below).
                val removeDestOnFailure = !exists
                val dir = openSecureDir(path.parent)
                var moved = false
                try {
                    if (dir != null) {
                        AppFileSecureIo.createFinal(dir, path.parent, tempName) { checked(path.parent) }.use { channel ->
                            // Post-open re-walk of the full path.
                            checked(path)
                            val buffer = ByteBuffer.wrap(bytes)
                            while (buffer.hasRemaining()) channel.write(buffer)
                            if (channel is java.nio.channels.FileChannel) channel.force(true)
                        }
                        // Re-run the walk immediately before the rename.
                        checked(path.parent)
                        AppFileSecureIo.moveFinal(dir, path.parent, tempName, path.fileName.toString())
                    } else {
                        // Fallback for providers without SecureDirectoryStream: the pre/post walks around
                        // writeNewAppFile and the move below are the only guards available there.
                        writeNewAppFile(temp, bytes)
                        checked(path.parent)
                        io.move(temp, path, true)
                    }
                    // Post-move verification: the entry that ended up at the destination must be the
                    // regular file we renamed, resolved inside the anchor.
                    verifyMovedIntoPlace(path)
                    moved = true
                    checked(path)
                } finally {
                    // On any failure (including a failed post-check) remove the temp and, if it landed
                    // and is a regular file inside the anchor, the destination too.
                    if (dir != null) {
                        try {
                            dir.deleteFile(path.parent.fileSystem.getPath(tempName))
                        } catch (_: Exception) {}
                    } else {
                        try { io.delete(temp) } catch (_: Exception) {}
                    }
                    if (!moved && removeDestOnFailure) {
                        try {
                            if (Files.isRegularFile(path, NOFOLLOW_LINKS) && path.startsWith(base)) Files.deleteIfExists(path)
                        } catch (_: Exception) {}
                    }
                }
                buildJsonObject { put("path", name); put("sizeBytes", bytes.size); put("created", !exists) }
            }
            "files.list" -> {
                val limit = args["limit"]?.let { (it as? JsonPrimitive)?.takeIf { p -> !p.isString }?.intOrNull ?: throw CapabilityException("INVALID_ARGUMENT") } ?: 2000
                if (limit !in 1..2000) throw CapabilityException("INVALID_ARGUMENT")
                if (!Files.exists(path, NOFOLLOW_LINKS) && name.isEmpty()) return JsonArray(emptyList())
                if (!Files.isDirectory(path, NOFOLLOW_LINKS)) throw CapabilityException("NOT_FOUND")
                val rows = Files.list(path).use { stream -> stream.sorted().toArray().map { it as Path } }
                JsonArray(rows.take(limit).map { child ->
                    checked(child)
                    val childName = if (name.isEmpty()) child.fileName.toString() else "$name/${child.fileName}"
                    buildJsonObject { put("path", childName); put("kind", if (Files.isDirectory(child, NOFOLLOW_LINKS)) "dir" else "file"); if (Files.isRegularFile(child, NOFOLLOW_LINKS)) put("sizeBytes", Files.size(child)) }
                })
            }
            else -> {
                val exists = Files.exists(path, NOFOLLOW_LINKS)
                if (exists && !Files.isRegularFile(path, NOFOLLOW_LINKS)) throw CapabilityException("NOT_FOUND")
                if (exists) {
                    val dir = openSecureDir(path.parent)
                    if (dir != null) {
                        if (!AppFileSecureIo.deleteFinal(dir, path.parent, path.fileName.toString())) {
                            throw CapabilityException("NOT_FOUND")
                        }
                        // The walk again after the unlink: a swap right before delete is still DENIED.
                        checked(path)
                    } else {
                        io.delete(path)
                    }
                }
                buildJsonObject { put("path", name); put("deleted", exists) }
            }
        }
    }

    /** Read [path] with the final component opened via SecureDirectoryStream when available. */
    private fun openForRead(path: Path, verifyOpened: (Path) -> Unit): ByteArray {
        val dir = openSecureDir(path.parent)
        val output = java.io.ByteArrayOutputStream()
        val buffer = ByteArray(8192)
        if (dir != null) {
            val channel = AppFileSecureIo.openFinal(dir, path.parent, path.fileName.toString())
                ?: throw CapabilityException("NOT_FOUND")
            channel.use {
                verifyOpened(path)
                val input = Channels.newInputStream(it)
                while (true) {
                    val count = input.read(buffer)
                    if (count < 0) break
                    if (output.size().toLong() + count > maxFileBytes) throw CapabilityException("QUOTA")
                    output.write(buffer, 0, count)
                }
            }
        } else {
            Files.newByteChannel(path, READ, NOFOLLOW_LINKS).use { channel ->
                verifyOpened(path)
                val input = Channels.newInputStream(channel)
                while (true) {
                    val count = input.read(buffer)
                    if (count < 0) break
                    if (output.size().toLong() + count > maxFileBytes) throw CapabilityException("QUOTA")
                    output.write(buffer, 0, count)
                }
            }
        }
        return output.toByteArray()
    }
}
