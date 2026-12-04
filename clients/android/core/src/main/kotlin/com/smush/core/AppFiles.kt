package com.smush.core

import java.nio.ByteBuffer
import java.nio.channels.Channels
import java.nio.file.StandardOpenOption.*
import java.nio.file.attribute.BasicFileAttributes
import java.util.UUID
import java.nio.file.Files
import java.nio.file.LinkOption.NOFOLLOW_LINKS
import java.nio.file.Path
import java.security.MessageDigest
import java.util.Base64
import kotlinx.serialization.json.*

internal fun writeNewAppFile(path: Path, bytes: ByteArray) {
    val channel = Files.newByteChannel(path, CREATE_NEW, WRITE, NOFOLLOW_LINKS)
    try {
        channel.use {
            if (!Files.readAttributes(path, BasicFileAttributes::class.java, NOFOLLOW_LINKS).isRegularFile)
                throw CapabilityException("DENIED", "not a regular file")
            val buffer = ByteBuffer.wrap(bytes)
            while (buffer.hasRemaining()) it.write(buffer)
            if (it is java.nio.channels.FileChannel) it.force(true)
        }
    } catch (e: Exception) {
        Files.deleteIfExists(path)
        throw e
    }
}

interface AppFileStorage {
    fun call(method: String, args: JsonObject): JsonElement
}

/** File storage rooted in a hashed install directory. All operations refuse symbolic links. */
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
    private val base = anchor.resolve("apps").resolve(
        MessageDigest.getInstance("SHA-256").digest(appId.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) },
    ).resolve("files")

    private fun validate(value: String, empty: Boolean = false): String {
        if (empty && value.isEmpty()) return value
        if (!Regex("^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$").matches(value) || ".." in value ||
            value.split('/').any { it.isEmpty() || it == "." }) throw CapabilityException("INVALID_ARGUMENT", "invalid file path")
        return value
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

    /** Count only regular files and refuse links rather than following them. */
    fun usedBytes(): Long = synchronized(lock) {
        checked(base)
        if (!Files.exists(base, NOFOLLOW_LINKS)) return@synchronized 0L
        Files.walk(base).use { paths ->
            paths.mapToLong { path ->
                if (Files.isSymbolicLink(path)) throw CapabilityException("DENIED", "symbolic link in file sandbox")
                if (Files.isRegularFile(path, NOFOLLOW_LINKS)) Files.size(path) else 0L
            }.sum()
        }
    }

    override fun call(method: String, args: JsonObject): JsonElement = synchronized(lock) {
        try { execute(method, args) } catch (e: CapabilityException) { throw e }
        catch (_: Exception) { throw CapabilityException("INTERNAL", "file operation failed") }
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
                val bytes = Files.newByteChannel(path, READ, NOFOLLOW_LINKS).use { channel ->
                    attrs = Files.readAttributes(path, BasicFileAttributes::class.java, NOFOLLOW_LINKS)
                    if (!attrs.isRegularFile) throw CapabilityException("DENIED")
                    if (attrs.size() > maxFileBytes) throw CapabilityException("QUOTA")
                    val output = java.io.ByteArrayOutputStream()
                    val buffer = ByteArray(8192)
                    val input = Channels.newInputStream(channel)
                    while (true) {
                        val count = input.read(buffer)
                        if (count < 0) break
                        if (output.size().toLong() + count > maxFileBytes) throw CapabilityException("QUOTA")
                        output.write(buffer, 0, count)
                    }
                    output.toByteArray()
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
                if (usedBytes() - old + bytes.size + otherBytes() > maxAppBytes) throw CapabilityException("QUOTA")
                io.directories(path.parent)
                checked(path.parent)
                val temp = path.parent.resolve(".smush-${UUID.randomUUID()}.tmp")
                var createdTemp = false
                try {
                    writeNewAppFile(temp, bytes)
                    createdTemp = true
                    // A parent swap between this check and move still requires openat-style APIs,
                    // unavailable here; an attacker must already write inside the private container.
                    checked(path.parent)
                    io.move(temp, path, true)
                } finally { if (createdTemp) io.delete(temp) }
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
                if (exists) io.delete(path)
                buildJsonObject { put("path", name); put("deleted", exists) }
            }
        }
    }
}
