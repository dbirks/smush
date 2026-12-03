package com.smush.app

import android.content.Context
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import java.nio.file.Path
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*

internal interface CredentialStorage {
    fun read(): String?
    fun write(value: String)
}

internal interface HostPrefs {
    fun allKeys(): Set<String>
    fun getString(key: String, default: String?): String?
    fun getStringSet(key: String, default: Set<String>): Set<String>
    fun getLong(key: String, default: Long): Long
    fun edit(): Editor
    interface Editor {
        fun remove(key: String): Editor
        fun putStringSet(key: String, values: Set<String>): Editor
        fun commit(): Boolean
    }
}

internal interface HostApi {
    fun refresh(refreshToken: String): JsonObject
    fun sync(accessToken: String): JsonObject
    fun ack(accessToken: String, body: JsonObject): JsonObject
    fun objectBytes(accessToken: String, hash: String, expectedBytes: Long): ByteArray
    fun replay(accessToken: String, item: OutboxItem)
}

internal interface JsEngine : AutoCloseable {
    fun eval(source: String): CompletableFuture<Unit>
    fun start(): CompletableFuture<Unit>
    fun deliver(json: String): CompletableFuture<Unit>
}

internal interface AppKeyValueStorage : KeyValueStorage, AutoCloseable {
    fun wipe()
}

internal data class HostDeps(
    val credentials: CredentialStorage,
    val prefs: HostPrefs,
    val filesDir: () -> Path,
    val apiFactory: (server: String) -> HostApi,
    val engineFactory: (onPost: (String) -> Unit) -> JsEngine,
    val storageFactory: (appId: String) -> AppKeyValueStorage,
    val outbox: () -> Outbox,
    val generations: MutableMap<String, Long> = ConcurrentHashMap(),
    val bootTimeoutMs: Long = 2_000L,
)

/** The trust root is pinned at enrollment, never replaced by the sync response. */
class HostRepository internal constructor(
    private val deps: HostDeps,
    private val renderCandidate: ((UiTree, () -> Unit) -> Unit)? = null,
) {
    constructor(context: Context, renderCandidate: ((UiTree, () -> Unit) -> Unit)? = null) :
        this(defaultDeps(context), renderCandidate)
    companion object {
        /**
         * Which app install an outbox bridge was issued for. The bridge is the only per-install
         * handle a caller passes to [HostBridge], so it lets the default `config.get` source find
         * its own cache without the caller wiring an app id (CFG-01).
         */
        private val installScopes = java.util.Collections.synchronizedMap(java.util.WeakHashMap<OutboxBridge, String>())

        /** App id an outbox bridge belongs to, or null when it came from somewhere else. */
        internal fun installScope(bridge: OutboxBridge?): String? = bridge?.let { installScopes[it] }

        internal fun parseGrants(grants: JsonArray): Map<String, Set<String>> {
            val allowed = mutableMapOf<String, MutableSet<String>>()
            val denied = mutableMapOf<String, MutableSet<String>>()
            grants.forEach { value ->
                val grant = value.jsonObject
                val id = grant["appId"]?.jsonPrimitive?.contentOrNull ?: return@forEach
                val capability = grant["capability"]?.jsonPrimitive?.contentOrNull ?: return@forEach
                when (grant["decision"]?.jsonPrimitive?.contentOrNull) {
                    "allow" -> if (grant["expiresAt"]?.jsonPrimitive?.contentOrNull == null && grant["deviceId"]?.jsonPrimitive?.contentOrNull == null)
                        allowed.getOrPut(id) { mutableSetOf() }.add(capability)
                    "deny" -> denied.getOrPut(id) { mutableSetOf() }.add(capability)
                }
            }
            return allowed.mapValues { (id, capabilities) -> capabilities - denied[id].orEmpty() }
        }
        @Volatile private var sharedOutbox: Outbox? = null
        private val generations = ConcurrentHashMap<String, Long>()
        private fun outbox(context: Context): Outbox = sharedOutbox ?: synchronized(this) {
            sharedOutbox ?: Outbox(SqliteOutboxStore(context.applicationContext)).also { sharedOutbox = it }
        }
        internal fun defaultDeps(context: Context): HostDeps {
            val prefs = context.getSharedPreferences("installed-apps", Context.MODE_PRIVATE)
            val credentialStore = CredentialStore(context)
            return HostDeps(
                credentials = object : CredentialStorage {
                    override fun read() = credentialStore.read()
                    override fun write(value: String) = credentialStore.write(value)
                },
                prefs = object : HostPrefs {
                    override fun allKeys(): Set<String> = prefs.all.keys
                    override fun getString(key: String, default: String?): String? = prefs.getString(key, default)
                    override fun getStringSet(key: String, default: Set<String>): Set<String> =
                        prefs.getStringSet(key, default) ?: default
                    override fun getLong(key: String, default: Long): Long = prefs.getLong(key, default)
                    override fun edit(): HostPrefs.Editor {
                        val editor = prefs.edit()
                        return object : HostPrefs.Editor {
                            override fun remove(key: String) = apply { editor.remove(key) }
                            override fun putStringSet(key: String, values: Set<String>) =
                                apply { editor.putStringSet(key, values) }
                            override fun commit(): Boolean = editor.commit()
                        }
                    }
                },
                filesDir = { context.filesDir.toPath() },
                apiFactory = { server ->
                    val client = ApiClient(server, DeviceKey.getOrCreate("smush.device").pair)
                    object : HostApi {
                        override fun refresh(refreshToken: String) = client.refresh(refreshToken)
                        override fun sync(accessToken: String) = client.sync(accessToken)
                        override fun ack(accessToken: String, body: JsonObject) = client.ack(accessToken, body)
                        override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long) =
                            client.objectBytes(accessToken, hash, expectedBytes)
                        override fun replay(accessToken: String, item: OutboxItem) = client.replay(accessToken, item)
                    }
                },
                engineFactory = { onPost ->
                    val qjs = QuickJsEngine(onPost)
                    object : JsEngine {
                        override fun eval(source: String) = qjs.eval(source)
                        override fun start() = qjs.start()
                        override fun deliver(json: String) = qjs.deliver(json)
                        override fun close() = qjs.close()
                    }
                },
                storageFactory = { id ->
                    val storage = AppStorage(context, id)
                    object : AppKeyValueStorage, KeyValueStorage by storage {
                        override fun wipe() = storage.wipe()
                        override fun close() = storage.close()
                    }
                },
                outbox = { outbox(context) },
                generations = generations,
            )
        }
    }
    private fun pairing(): OutboxPairing {
        val stored = Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject
        val saved = stored.getValue("credentials").jsonObject
        val serverId = saved["pairingServerId"] ?: saved["serverId"] ?: stored["serverId"] ?: stored.getValue("server")
        return OutboxPairing(serverId.jsonPrimitive.content, saved.getValue("deviceId").jsonPrimitive.content)
    }
    private fun generation(id: String): Long? = generations[id] ?: runCatching {
        val release = cache(id, pinnedVerifier()).current() ?: return null
        val signed = Json.decodeFromString<SignedRelease>(release.parent.resolve("release.json").toFile().readText())
        pinnedVerifier().verify(signed).generation.also { generations[id] = it }
    }.getOrNull()
    fun outboxBridge(id: String) = OutboxBridge(deps.outbox(), id, ::pairing) { generation(id) ?: throw CapabilityException("UNAVAILABLE") }
        .also { installScopes.put(it, id) }

    /** Cached `config.get` result for [id] (CFG-01): empty objects when no compatible config is cached. */
    fun cachedConfig(id: String): JsonObject = AppConfigCache.read(deps.filesDir(), id)
    private val prefs = deps.prefs
    private val credentials = deps.credentials
    private val generations = deps.generations
    private fun cache(app: String, verifier: ReleaseVerifier): ReleaseCache =
        ReleaseCache(AppConfigCache.releaseDir(deps.filesDir(), app), verifier, appId = app)
    private fun pinnedVerifier(): ReleaseVerifier {
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject
        val keys = saved.getValue("credentials").jsonObject.getValue("trustRoot").jsonArray.associate {
            val key = it.jsonObject
            key.getValue("keyId").jsonPrimitive.content to Base64.getDecoder().decode(key.getValue("publicKey").jsonPrimitive.content)
        }
        require(keys.isNotEmpty())
        return ReleaseVerifier(keys)
    }
    fun installed(): List<Pair<String, String>> {
        val verifier = runCatching { pinnedVerifier() }.getOrNull() ?: return emptyList()
        val root = deps.filesDir().resolve("releases")
        if (!java.nio.file.Files.isDirectory(root)) return emptyList()
        return java.nio.file.Files.list(root).use { dirs ->
            dirs.iterator().asSequence().filter { java.nio.file.Files.isDirectory(it) }.map { dir ->
                runCatching {
                    val metadata = ReleaseCache(dir, verifier).metadata() ?: return@runCatching null
                    val checked = ReleaseCache(dir, verifier, appId = metadata.first)
                    if (checked.current() != null) checked.metadata() else null
                }.getOrNull()
            }.filterNotNull().toList()
        }.sortedBy { it.second }
    }
    data class InstalledApp(val id: String, val name: String, val isLauncher: Boolean)

    fun installedWithRoles(): List<InstalledApp> = installed().map { (id, name) ->
        val roleFile = rolePath(id)
        val launcher = runCatching { Json.parseToJsonElement(String(java.nio.file.Files.readAllBytes(roleFile), Charsets.UTF_8)).jsonObject["isLauncher"]?.jsonPrimitive?.boolean ?: false }.getOrDefault(false)
        InstalledApp(id, name, launcher)
    }
    private fun rolePath(id: String): Path =
        AppConfigCache.releaseDir(deps.filesDir(), id).resolve("launcher-journal.json")

    /** Cache [config] for [id]; an invalid payload is ignored and the previous compatible file stays. */
    private fun cacheConfig(id: String, config: JsonElement?) {
        if (config == null || config is JsonNull) return
        runCatching { AppConfigCache.write(deps.filesDir(), id, config) }
    }
    private fun saveLauncherRole(id: String, isLauncher: Boolean) {
        val path = rolePath(id)
        java.nio.file.Files.createDirectories(path.parent)
        val temp = java.nio.file.Files.createTempFile(path.parent, ".launcher-", ".tmp")
        try {
            java.nio.channels.FileChannel.open(temp, java.nio.file.StandardOpenOption.WRITE).use { channel ->
                val bytes = buildJsonObject { put("isLauncher", isLauncher) }.toString().toByteArray()
                val buffer = java.nio.ByteBuffer.wrap(bytes)
                while (buffer.hasRemaining()) channel.write(buffer)
                channel.force(true)
            }
            java.nio.file.Files.move(temp, path, java.nio.file.StandardCopyOption.ATOMIC_MOVE, java.nio.file.StandardCopyOption.REPLACE_EXISTING)
        } finally { java.nio.file.Files.deleteIfExists(temp) }
    }
    fun recoverOnStartup() {
        val verifier = runCatching { pinnedVerifier() }.getOrNull() ?: return
        val root = deps.filesDir().resolve("releases")
        prefs.allKeys().filter { it.endsWith(".name") }.forEach { key ->
            val id = key.removeSuffix(".name")
            runCatching { cache(id, verifier).migrateMetadata(id, prefs.getString(key, id) ?: id) }
        }
        if (java.nio.file.Files.isDirectory(root)) java.nio.file.Files.list(root).use { dirs ->
            dirs.filter { java.nio.file.Files.isDirectory(it) }.forEach { dir ->
                runCatching {
                    val id = ReleaseCache(dir, verifier).metadata()?.first ?: return@runCatching
                    ReleaseCache(dir, verifier, appId = id).recover()
                }
            }
        }
        generations.clear()
    }
    fun bundle(id: String): String? = runCatching { cache(id, pinnedVerifier()).current()?.toFile()?.readText() }.getOrNull()
    fun asset(id: String, path: String): ByteArray? {
        if (path.isEmpty() || path.startsWith("/") || path.contains('\\') || path.split('/').any { it.isEmpty() || it == "." || it == ".." }) return null
        val bundle = runCatching { cache(id, pinnedVerifier()).current() }.getOrNull() ?: return null
        return bundle.parent.resolve("assets").resolve(path).toFile().takeIf { it.isFile }?.readBytes()
    }
    fun grants(id: String): Set<String> = prefs.getStringSet("$id.grants", emptySet())
    fun wipe(id: String) { deps.storageFactory(id).use { it.wipe() } }

    @Synchronized fun sync() {
        requireNotNull(renderCandidate) { "Sync requires a candidate renderer" }
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read()) { "Pair a server first" }).jsonObject
        val initial = saved.getValue("credentials").jsonObject
        var tokens = initial
        val api = deps.apiFactory(saved.getValue("server").jsonPrimitive.content)
        fun access() = tokens.getValue("accessToken").jsonPrimitive.content
        fun <T> authorized(call: (String) -> T): T = try { call(access()) } catch (e: ApiException) {
            if (e.status != 401) throw e
            val rotated = api.refresh(tokens.getValue("refreshToken").jsonPrimitive.content)
            tokens = JsonObject(tokens + rotated)
            credentials.write(JsonObject(saved + ("credentials" to tokens)).toString())
            call(access())
        }
        val keys = initial.getValue("trustRoot").jsonArray.associate { item ->
            val key = item.jsonObject
            key.getValue("keyId").jsonPrimitive.content to Base64.getDecoder().decode(key.getValue("publicKey").jsonPrimitive.content)
        }
        require(keys.isNotEmpty()) { "Enrollment has no pinned trust root" }
        val response = authorized { api.sync(it) }
        require(response.getValue("protocol").jsonPrimitive.int == 1)
        val serverId = response.getValue("serverId")
        val storedServerId = initial["serverId"] ?: saved["serverId"]
        require(storedServerId == null || serverId == storedServerId) { "Server identity changed" }
        val pairingServerId = initial["pairingServerId"] ?: initial["serverId"] ?: saved["serverId"] ?: saved.getValue("server")
        tokens = JsonObject(tokens + mapOf("serverId" to serverId, "pairingServerId" to pairingServerId))
        credentials.write(JsonObject(saved + ("credentials" to tokens)).toString())
        val rotatedKeys = TrustRotations.verify(keys, response["trustRotations"]?.jsonArray ?: JsonArray(emptyList()))
        val retired = response["trustRotations"]?.jsonArray.orEmpty().map {
                Json.parseToJsonElement(it.jsonObject.getValue("statement").jsonPrimitive.content).jsonObject.getValue("previousKeyId").jsonPrimitive.content
            }.toSet() + initial.getValue("trustRoot").jsonArray.mapNotNull {
                val key = it.jsonObject
                if (key["status"]?.jsonPrimitive?.contentOrNull == "retired") key.getValue("keyId").jsonPrimitive.content else null
            }
        val needsRetirement = initial.getValue("trustRoot").jsonArray.any {
            val key = it.jsonObject
            key.getValue("keyId").jsonPrimitive.content in retired && key["status"]?.jsonPrimitive?.contentOrNull != "retired"
        }
        if (needsRetirement || rotatedKeys.size != keys.size || rotatedKeys.any { (id, key) -> keys[id]?.contentEquals(key) != true }) {
            val roots = JsonArray(rotatedKeys.map { (id, key) -> buildJsonObject {
                put("keyId", id); put("publicKey", Base64.getEncoder().encodeToString(key)); put("status", if (id in retired) "retired" else "active")
            } })
            tokens = JsonObject(tokens + ("trustRoot" to roots))
            credentials.write(JsonObject(saved + ("credentials" to tokens)).toString())
        }
        val verifier = ReleaseVerifier(rotatedKeys)
        val grantsByApp = parseGrants(response["grants"]?.jsonArray ?: JsonArray(emptyList()))
        val grantEditor = prefs.edit()
        prefs.allKeys().filter { it.endsWith(".grants") }.forEach { grantEditor.remove(it) }
        for (item in response.getValue("apps").jsonArray) {
            val id = runCatching { item.jsonObject.getValue("appUuid").jsonPrimitive.content }.getOrNull() ?: continue
            grantEditor.putStringSet("$id.grants", grantsByApp[id] ?: emptySet())
        }
        check(grantEditor.commit())
        val errors = mutableListOf<Exception>()
        generations.clear()
        for (item in response.getValue("apps").jsonArray) {
          try {
            val app = item.jsonObject
            val id = app.getValue("appUuid").jsonPrimitive.content
            val deployment = app.getValue("deployment").jsonObject
            val sequence = deployment.getValue("sequence").jsonPrimitive.long
            val releaseCache = cache(id, verifier)
            val isLauncher = app["isLauncher"]?.jsonPrimitive?.booleanOrNull ?: false
            // Config travels with every app entry (CFG-01): cache it on receipt so `config.get`
            // answers offline, and only for an install that already has an active release.
            if (releaseCache.current() != null) cacheConfig(id, app["config"])
            if (sequence <= maxOf(releaseCache.sequence(), prefs.getLong("$id.sequence", 0))) {
                if (releaseCache.current() != null) saveLauncherRole(id, isLauncher)
                continue
            }
            val generation = deployment.getValue("desiredGeneration").jsonPrimitive.long
            fun ack(status: String, detail: String? = null) {
                authorized { token -> api.ack(token, buildJsonObject {
                    put("appUuid", id); put("sequence", sequence); put("status", status)
                    if (status == "healthy") put("observedGeneration", generation)
                    if (detail != null) put("detail", detail.take(512))
                }) }
            }
            try {
                ack("downloading")
                val release = Json.decodeFromJsonElement<SignedRelease>(app.getValue("release"))
                val manifest = verifier.verify(release)
                require(manifest.appUuid == id && manifest.generation == generation && "android" in manifest.targets)
                val bundle = authorized { api.objectBytes(it, manifest.entryObject, manifest.entryBytes) }
                val assets = manifest.assets.associate { asset -> asset.path to authorized { api.objectBytes(it, asset.hash, asset.bytes) } }
                releaseCache.stage(release, bundle, assets)
                ack("activating")
                val candidate = releaseCache.beginBoot()
                val health = BootHealth(renderCandidate)
                val storage = deps.storageFactory(id)
                lateinit var dispatcher: HostBridge
                val engine = deps.engineFactory { message ->
                    try {
                        val obj = Json.parseToJsonElement(message).jsonObject
                        if (obj["type"]?.jsonPrimitive?.content == "bridge.request") dispatcher.post(message)
                        else health.message(message)
                    } catch (_: Exception) { /* Invalid guest messages never count as health. */ }
                }
                dispatcher = HostBridge(storage, { grants(id) }, outboxBridge(id), config = { cachedConfig(id) }) { response -> runCatching { engine.deliver(response) } }
                try {
                    val start = engine.eval(candidate.toFile().readText()).thenCompose { engine.start() }.exceptionally {
                        health.fail(); null
                    }
                    val deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(deps.bootTimeoutMs)
                    start.get(deps.bootTimeoutMs, TimeUnit.MILLISECONDS)
                    check(health.await(deadline - System.nanoTime())) { "App did not render a valid UI within 2 seconds" }
                    releaseCache.ready(sequence, manifest.displayName ?: manifest.appId)
                saveLauncherRole(id, isLauncher)
                    cacheConfig(id, app["config"])
                    generations[id] = generation
                } finally { dispatcher.close(); engine.close(); storage.close() }
            } catch (e: Exception) {
                val previous = releaseCache.recover()
                runCatching { ack("failed", e.message ?: "Install failed") }
                if (previous != null) runCatching { ack("rolled_back", "Retained previous release") }
                errors.add(e)
                continue
            }
            try { ack("healthy") } catch (e: Exception) { errors.add(e) }
          } catch (e: Exception) { errors.add(e) }
        }
        deps.outbox().flush(pairing(), ::generation, { id, operation ->
            val grant = when (operation) { "connections.request" -> "connections"; else -> operation }
            val allowed = grants(id)
            "outbox" in allowed && grant in allowed
        }) { item -> authorized { api.replay(it, item) } }
        if (errors.isNotEmpty()) throw IllegalStateException("${errors.size} app deployment(s) failed: ${errors.joinToString { it.message ?: "unknown error" }}", errors.first())
    }
}

/**
 * Host cache of the last validated per-install configuration (CFG-01, AC-28): one atomic
 * `config.json` beside the app's release journal, re-read on every `config.get` so the value
 * survives restarts and works with no network. Invalid payloads are rejected on write, which keeps
 * the previous compatible file in use.
 */
internal object AppConfigCache {
    /** Release directory of one install; holds its journal, releases and cached config. */
    fun releaseDir(filesDir: Path, appId: String): Path =
        filesDir.resolve("releases").resolve(sha256Hex(appId))

    fun pathFor(filesDir: Path, appId: String): Path = releaseDir(filesDir, appId).resolve("config.json")

    /** Atomically replace the cached config; returns false and keeps the old file when invalid. */
    fun write(filesDir: Path, appId: String, config: JsonElement?): Boolean {
        val validated = DeviceConfig.validate(config) ?: return false
        val path = pathFor(filesDir, appId)
        java.nio.file.Files.createDirectories(path.parent)
        val temp = java.nio.file.Files.createTempFile(path.parent, ".config-", ".tmp")
        try {
            java.nio.channels.FileChannel.open(temp, java.nio.file.StandardOpenOption.WRITE).use { channel ->
                val buffer = java.nio.ByteBuffer.wrap(validated.toString().toByteArray(Charsets.UTF_8))
                while (buffer.hasRemaining()) channel.write(buffer)
                channel.force(true)
            }
            java.nio.file.Files.move(temp, path, java.nio.file.StandardCopyOption.ATOMIC_MOVE, java.nio.file.StandardCopyOption.REPLACE_EXISTING)
        } finally {
            java.nio.file.Files.deleteIfExists(temp)
        }
        return true
    }

    /** Cached `config.get` result; a missing, unreadable or corrupt cache reads as an empty config. */
    fun read(filesDir: Path, appId: String): JsonObject = runCatching {
        val file = pathFor(filesDir, appId)
        if (!java.nio.file.Files.isRegularFile(file) || java.nio.file.Files.size(file) > DeviceConfig.MAX_TOTAL_BYTES.toLong()) {
            DeviceConfig.EMPTY_RESULT
        } else {
            DeviceConfig.result(Json.parseToJsonElement(String(java.nio.file.Files.readAllBytes(file), Charsets.UTF_8)))
                ?: DeviceConfig.EMPTY_RESULT
        }
    }.getOrDefault(DeviceConfig.EMPTY_RESULT)

    private fun sha256Hex(value: String): String =
        MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) }
}
