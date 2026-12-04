package com.smush.app

import android.content.Context
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import java.nio.file.Path
import java.security.MessageDigest
import java.time.Instant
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

private open class AckRequestException(cause: Exception) : Exception(cause.message, cause)

/**
 * A 409 CONFLICT on an ack whose sync response reported no status (an older server): the row may
 * be ahead in any state, so the transition must not be treated as delivered. A subclass of
 * [AckRequestException] — it is retryable on the next sync — but distinct so the rollback-report
 * replay can drop the conflicting observation instead of retrying it forever (RR26-002).
 */
private class AckConflictException(cause: Exception) : AckRequestException(cause)

/** The server closed this deployment sequence (409 STALE_REVISION or 404): terminal, re-deploy only. */
private class AckTerminalException(cause: Exception) : Exception("deployment sequence closed on the server: ${cause.message}", cause)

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
    /**
     * Client for one paired server. [spkiPin] is the pin the pairing record carries, normalised to the
     * `sha256/<base64>` form OkHttp requires, or null for a pairing that never carried one (NATIVE-002).
     */
    val apiFactory: (server: String, spkiPin: String?) -> HostApi,
    val engineFactory: (onPost: (String) -> Unit) -> JsEngine,
    val storageFactory: (appId: String) -> AppKeyValueStorage,
    val outbox: () -> Outbox,
    val generations: MutableMap<String, Long> = ConcurrentHashMap(),
    val bootTimeoutMs: Long = 2_000L,
    /** Host clock for grant expiry (NATIVE-001); tests inject a controllable one. */
    val clock: () -> Long = System::currentTimeMillis,
    /** Release journal IO, injectable for process-crash recovery tests. */
    val cacheIo: CacheIo = RealCacheIo,
    /** Process-death test hook after independently durable host writes. */
    val syncBoundary: (String) -> Unit = {},
    /**
     * Host-side diagnostics that must never depend on a guest (`log.*` is a guest capability). The
     * default tolerates a host with no logger — JVM unit tests leave `android.util.Log` as a throwing
     * stub — so refusing a config can never fail a sync by reporting itself.
     */
    val hostLog: (String) -> Unit = { message ->
        try {
            android.util.Log.w("SmushHost", message)
            Unit
        } catch (_: Exception) {
            Unit
        }
    },
    val serverCapabilityClient: () -> ServerCapabilityClient? = { null },
    val hostUI: () -> CapabilityHostUI? = { null },
)

/** One live grant row of a `device/sync` response, for one app (NATIVE-001). */
internal data class GrantRow(val capability: String, val denied: Boolean, val expiresAtMs: Long) {
    /** Prefs token of a live allow: the bare capability, or `capability#<expiry epoch millis>`. */
    fun token(): String =
        if (expiresAtMs == HostRepository.EXPIRES_NEVER) capability
        else "$capability${HostRepository.GRANT_EXPIRY_SEPARATOR}$expiresAtMs"
}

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

        /** Separator between a capability and its expiry instant in a persisted grant token. */
        internal const val GRANT_EXPIRY_SEPARATOR = '#'

        /** Sentinel for a grant with no expiry instant. */
        internal const val EXPIRES_NEVER = Long.MIN_VALUE

        /** Longest capability name accepted as a grant, per protocol/schemas/device-sync.v1.json. */
        private const val MAX_GRANT_NAME = 128

        /**
         * Reads one sync grant row against [nowMs] (P-01, SEC-03, NATIVE-001).
         *
         * Device-scoped rows only count for [deviceId]: a row naming another device never applies
         * here and a scoped row cannot be honoured when this device does not know its own id.
         * Revoked rows, unknown decisions and malformed or already-expired `expiresAt` values fail
         * closed; a live time-limited allow survives as a token that carries its expiry, so users
         * can re-check it later instead of trusting a decision frozen at sync time.
         */
        internal fun parseGrantRows(grants: JsonArray, deviceId: String?, nowMs: Long): Map<String, List<GrantRow>> {
            val rows = linkedMapOf<String, MutableList<GrantRow>>()
            grants.forEach { value ->
                val grant = value as? JsonObject ?: return@forEach
                val id = grant.stringOrNull("appId") ?: return@forEach
                val capability = grant.stringOrNull("capability") ?: return@forEach
                if (!isGrantName(capability)) return@forEach
                val scope = grant.stringOrNull("deviceId")
                if (scope != null && scope.isNotEmpty() && scope != deviceId) return@forEach
                if (grant.containsKey("revokedAt") && grant["revokedAt"] != JsonNull) return@forEach
                when (grant.stringOrNull("decision")) {
                    "allow" -> {
                        val expiry = grant["expiresAt"].expiryMillis() ?: return@forEach
                        if (expiry != EXPIRES_NEVER && expiry <= nowMs) return@forEach
                        rows.getOrPut(id) { mutableListOf() }.add(GrantRow(capability, false, expiry))
                    }
                    "deny" -> rows.getOrPut(id) { mutableListOf() }.add(GrantRow(capability, true, EXPIRES_NEVER))
                }
            }
            return rows
        }

        /**
         * Live allow grants per app of a sync response, as tokens persisted to the host prefs
         * (NATIVE-001): a permanent allow is the bare capability, a time-limited one is
         * `capability#<expiry epoch millis>`. Deny wins over any allow for the same capability.
         * [HostRepository.grants] re-checks the expiry carried by these tokens on every read.
         */
        internal fun parseGrants(
            grants: JsonArray,
            deviceId: String? = null,
            nowMs: Long = System.currentTimeMillis(),
        ): Map<String, Set<String>> = parseGrantRows(grants, deviceId, nowMs).mapValues { (id, rows) ->
            val denied = rows.filter { it.denied }.mapTo(mutableSetOf()) { it.capability }
            rows.filter { !it.denied && it.capability !in denied }.mapTo(linkedSetOf()) { it.token() }
        }

        /**
         * Allow grants still live at [nowMs] (NATIVE-001): entries that carry an expiry stop
         * applying the instant it passes, with no new sync in between. Blank, unknown or otherwise
         * malformed entries fail closed, as does an expiry that is not a finite instant.
         */
        internal fun liveGrants(tokens: Set<String>, nowMs: Long): Set<String> = tokens.mapNotNull { token ->
            val split = token.lastIndexOf(GRANT_EXPIRY_SEPARATOR)
            if (split < 0) token.takeIf { isGrantName(it) }
            else {
                val capability = token.substring(0, split)
                val expiry = token.substring(split + 1).toLongOrNull()
                capability.takeIf { isGrantName(it) && expiry != null && nowMs < expiry && expiry != EXPIRES_NEVER }
            }
        }.toSet()

        /** Grant names the host accepts: bounded ids with no token punctuation. */
        private fun isGrantName(value: String): Boolean =
            value.length in 1..MAX_GRANT_NAME && value.all { it.isLetterOrDigit() || it == '.' || it == '-' || it == '_' }

        private fun JsonPrimitive.stringOrNull(): String? = takeIf { it.isString }?.content

        private fun JsonObject.stringOrNull(name: String): String? = (this[name] as? JsonPrimitive)?.stringOrNull()

        /** `expiresAt` of a grant row: null when malformed, [EXPIRES_NEVER] when absent or null. */
        private fun JsonElement?.expiryMillis(): Long? = when {
            this == null || this is JsonNull -> EXPIRES_NEVER
            this is JsonPrimitive && isString -> runCatching { Instant.parse(content).toEpochMilli() }.getOrNull()
            else -> null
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
                apiFactory = { server, spkiPin ->
                    val client = ApiClient.create(server, DeviceKey.getOrCreate("smush.device").pair, spkiPin)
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
                serverCapabilityClient = { pairedServerCapabilityClient(context) },
                hostUI = { AndroidHostUI(context) },
            )
        }

        /**
         * The server SPKI pin of a pairing record (NATIVE-002), normalised for `ApiClient`, or null
         * when the device paired from a plain URL. The pin travels as a sibling of `server` in the one
         * record [CredentialStore] holds, so it can never outlive the server it belongs to: pairing
         * writes the record as a whole, and wiping credentials wipes the pin with it. A pin that will
         * not normalise (a hand-edited record) counts as no pin and the TLS handshake is judged by the
         * system trust store alone — never by a half-parsed one.
         */
        internal fun pinOf(record: JsonObject): String? = runCatching {
            ApiClient.normalizeSpkiPin((record["spkiPin"] as? JsonPrimitive)?.takeIf { it.isString }?.content)
        }.getOrNull()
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

    internal fun serverCapabilityClient(): ServerCapabilityClient? = deps.serverCapabilityClient()

    /** Cached `config.get` result for [id] (CFG-01): empty objects when no compatible config is cached. */
    fun cachedConfig(id: String): JsonObject {
        val gen = generation(id) ?: return DeviceConfig.EMPTY_RESULT
        return AppConfigCache.read(deps.filesDir(), id, gen)
    }
    private val prefs = deps.prefs
    private val credentials = deps.credentials
    private val generations = deps.generations
    /** Installs whose pushed config was refused; keeps the host log to one line per install. */
    private val rejectedConfigs = java.util.Collections.newSetFromMap(ConcurrentHashMap<String, Boolean>())
    private fun cache(app: String, verifier: ReleaseVerifier): ReleaseCache =
        ReleaseCache(AppConfigCache.releaseDir(deps.filesDir(), app), verifier, appId = app, io = deps.cacheIo)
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

    /** Read-only summary of each active installed app for `apps.listInstalled`. */
    internal fun installedAppSummaries(): List<InstalledAppSummary> {
        val verifier = runCatching { pinnedVerifier() }.getOrNull() ?: return emptyList()
        return installed().mapNotNull { (installId, fallbackName) ->
            runCatching {
                val bundle = cache(installId, verifier).current() ?: return@runCatching null
                val signed = Json.decodeFromString<SignedRelease>(bundle.parent.resolve("release.json").toFile().readText())
                val manifest = verifier.verify(signed)
                if (manifest.generation < 1) return@runCatching null
                val name = (manifest.displayName ?: fallbackName).trim()
                    .ifEmpty { manifest.appId }
                    .take(128)
                InstalledAppSummary(
                    appId = manifest.appId,
                    name = name,
                    generation = manifest.generation,
                )
            }.getOrNull()
        }
    }

    /** Read-only lookup mapping a logical [targetAppId] (or install id) to its internal install id. */
    internal fun resolveInstallId(targetAppId: String): String? {
        val verifier = runCatching { pinnedVerifier() }.getOrNull() ?: return null
        for ((installId, _) in installed()) {
            if (installId == targetAppId) return installId
            val matches = runCatching {
                val bundle = cache(installId, verifier).current() ?: return@runCatching false
                val signed = Json.decodeFromString<SignedRelease>(bundle.parent.resolve("release.json").toFile().readText())
                verifier.verify(signed).appId == targetAppId
            }.getOrDefault(false)
            if (matches) return installId
        }
        return null
    }

    private fun rolePath(id: String): Path =
        AppConfigCache.releaseDir(deps.filesDir(), id).resolve("launcher-journal.json")

    /**
     * Cache [config] for [id] when its `values` satisfy [schema], the `configSchema` of the release
     * that is active for that install (CFG-01, AC-28). A payload that fails the check leaves the
     * previous compatible cache in place: the release keeps running with the configuration it was
     * validated against, and the rejection is logged once per install rather than on every sync.
     *
     * [schema] null or JSON null means the active release declares no configuration at all, matching
     * Apple's `ReleaseCache.updateConfig` (`clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift`),
     * where a nil `manifest.configSchema` returns before the cache is touched: an empty `values`
     * object is all an app without a schema can ever be served, so that — and nothing else — may reach
     * the cache.
     */
    private fun cacheConfig(id: String, generation: Long, config: JsonElement?, schema: JsonElement?) {
        if (config == null || config is JsonNull) return
        if (!configMatchesSchema(config, schema)) {
            logRejectedConfig(id, schema)
            return
        }
        runCatching { AppConfigCache.write(deps.filesDir(), id, config, generation) }
    }

    /** `values` of a config payload against the active release's `configSchema` (see [cacheConfig]). */
    private fun configMatchesSchema(config: JsonElement, schema: JsonElement?): Boolean {
        val fields = config as? JsonObject ?: return false
        val values = fields["values"] as? JsonObject ?: return false
        if (schema == null || schema is JsonNull) {
            // No schema declared: an empty config is the only thing this install may serve, and a
            // payload that still carries connection aliases is not that.
            val aliases = fields["aliases"]
            return values.isEmpty() &&
                (aliases == null || aliases is JsonNull || (aliases as? JsonObject)?.isEmpty() == true)
        }
        return ConfigSchema.matches(values, schema)
    }

    /** First rejection per install only; the guest-facing symptom (the old config) repeats silently. */
    private fun logRejectedConfig(id: String, schema: JsonElement?) {
        if (!rejectedConfigs.add(id)) return
        val reason = if (schema == null || schema is JsonNull) {
            // Null also covers an active manifest that will not verify, which fails closed the same way.
            "the active release declares no configSchema of its own"
        } else {
            "its values violate the active release's configSchema"
        }
        try {
            deps.hostLog("Dropped the configuration pushed for install $id: $reason; keeping the previously cached one.")
        } catch (_: Exception) {
            // A diagnostic is never worth a failed sync.
        }
    }

    /**
     * `configSchema` of the release that is currently active for one install, or null when no release
     * is active, it cannot be verified, or it declares no configuration. `current()` is the pointer
     * the guest actually runs, so a push validated here can never be judged by a candidate's schema.
     */
    private fun activeConfigSchema(active: Path, verifier: ReleaseVerifier): JsonElement? = runCatching {
        val release = Json.decodeFromString<SignedRelease>(active.parent.resolve("release.json").toFile().readText())
        verifier.verify(release).configSchema
    }.getOrNull()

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
    /**
     * Live allow grants of install [id] at the current host clock (NATIVE-001). This is the supplier
     * every consumer is handed — the host bridge asks per dispatched request, the outbox flush asks
     * per queued item — so a time-limited grant stops applying the instant it lapses, with no new
     * sync and no restart.
     */
    fun grants(id: String): Set<String> {
        val gen = generation(id)
        val key = if (gen == null) "$id.grants" else "$id.$gen.grants"
        return liveGrants(prefs.getStringSet(key, emptySet()), deps.clock())
    }

    /** This device's enrolled id, or null before pairing; scopes a `device/sync` grant row (NATIVE-001). */
    private fun deviceId(): String? = runCatching {
        Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject
            .getValue("credentials").jsonObject.stringOrNull("deviceId")
    }.getOrNull()?.takeIf { it.isNotEmpty() }
    fun wipe(id: String) { deps.storageFactory(id).use { it.wipe() } }

    private fun sessionStoreAdapter(): DebugSessionStore = object : DebugSessionStore {
        override fun load(): DebugServerSession? {
            val raw = credentials.read() ?: return null
            val saved = runCatching { Json.parseToJsonElement(raw).jsonObject }.getOrNull() ?: return null
            val server = (saved["server"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val spkiPin = pinOf(saved)
            val creds = saved["credentials"] as? JsonObject ?: return null
            val accessToken = (creds["accessToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val refreshToken = (creds["refreshToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
            val deviceId = (creds["deviceId"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            val serverId = ((creds["serverId"] ?: creds["pairingServerId"] ?: saved["serverId"]) as? JsonPrimitive)
                ?.takeIf { it.isString }?.content
            return DebugServerSession(
                serverUrl = server,
                serverId = serverId,
                deviceId = deviceId,
                spkiPin = spkiPin,
                accessToken = accessToken,
                refreshToken = refreshToken,
            )
        }

        override fun updateTokens(accessToken: String, refreshToken: String?) {
            val raw = credentials.read() ?: return
            val saved = runCatching { Json.parseToJsonElement(raw).jsonObject }.getOrNull() ?: return
            val creds = saved["credentials"] as? JsonObject ?: return
            val updatedCreds = buildMap {
                putAll(creds)
                put("accessToken", JsonPrimitive(accessToken))
                if (refreshToken != null) {
                    put("refreshToken", JsonPrimitive(refreshToken))
                }
            }
            val updatedSaved = JsonObject(saved + ("credentials" to JsonObject(updatedCreds)))
            credentials.write(updatedSaved.toString())
        }
    }

    @Synchronized fun sync() {
        requireNotNull(renderCandidate) { "Sync requires a candidate renderer" }
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read()) { "Pair a server first" }).jsonObject
        val initial = saved.getValue("credentials").jsonObject
        val serverUrl = saved.getValue("server").jsonPrimitive.content
        val deviceId = (initial["deviceId"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        val refreshKey = RefreshCoordinator.keyFor(serverUrl, deviceId)
        val sessionStore = sessionStoreAdapter()
        // The pin the device was paired with, read from the same record as the server URL, so every
        // client this repository builds is bound to the paired certificate (NATIVE-002).
        val api = deps.apiFactory(serverUrl, pinOf(saved))
        fun currentTokens(): JsonObject =
            runCatching { Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject.getValue("credentials").jsonObject }
                .getOrDefault(initial)
        fun access() = currentTokens().getValue("accessToken").jsonPrimitive.content
        fun <T> authorized(call: (String) -> T): T {
            val usedToken = access()
            return try {
                call(usedToken)
            } catch (e: ApiException) {
                if (e.status != 401) throw e
                val freshToken = RefreshCoordinator.refresh(
                    sessionStore = sessionStore,
                    failedAccessToken = usedToken,
                    fallbackServerUrl = serverUrl,
                    fallbackDeviceId = deviceId,
                    fallbackRefreshToken = currentTokens().getValue("refreshToken").jsonPrimitive.content,
                ) { rt -> api.refresh(rt) } ?: throw e
                call(freshToken)
            }
        }
        fun mergeCredentials(updates: Map<String, JsonElement>) {
            synchronized(RefreshCoordinator.lockFor(refreshKey)) {
                val latestSaved = Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject
                val latestCreds = latestSaved.getValue("credentials").jsonObject
                val merged = JsonObject(latestCreds + updates)
                credentials.write(JsonObject(latestSaved + ("credentials" to merged)).toString())
            }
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
        mergeCredentials(mapOf("serverId" to serverId, "pairingServerId" to pairingServerId))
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
            mergeCredentials(mapOf("trustRoot" to roots))
        }
        val verifier = ReleaseVerifier(rotatedKeys)
        val grantsByApp = parseGrants(response["grants"]?.jsonArray ?: JsonArray(emptyList()), deviceId(), deps.clock())
        // Apps absent from the response must not retain formerly granted capabilities.
        val responseIds = response.getValue("apps").jsonArray.mapNotNull {
            runCatching { it.jsonObject.getValue("appUuid").jsonPrimitive.content }.getOrNull()
        }.toSet()
        val removedGrants = prefs.allKeys().filter { key ->
            key.endsWith(".grants") && responseIds.none { key.startsWith("$it.") }
        }
        if (removedGrants.isNotEmpty()) {
            val editor = prefs.edit()
            removedGrants.forEach { editor.remove(it) }
            check(editor.commit())
        }
        val errors = mutableListOf<Exception>()
        generations.clear()
        for (item in response.getValue("apps").jsonArray) {
          try {
            val app = item.jsonObject
            val id = app.getValue("appUuid").jsonPrimitive.content
            val deployment = app.getValue("deployment").jsonObject
            val sequence = deployment.getValue("sequence").jsonPrimitive.long
            val serverStatus = deployment["status"]?.jsonPrimitive?.content
            val releaseCache = cache(id, verifier)
            val isLauncher = app["isLauncher"]?.jsonPrimitive?.booleanOrNull ?: false
            val generation = deployment.getValue("desiredGeneration").jsonPrimitive.long
            val progress = AckProgress(AppConfigCache.releaseDir(deps.filesDir(), id), deps.cacheIo, deps.hostLog)
            fun ack(status: String, detail: String? = null) {
                fun send() = try { authorized { token -> api.ack(token, buildJsonObject {
                    put("appUuid", id); put("sequence", sequence); put("status", status)
                    if (status == "healthy") put("observedGeneration", generation)
                    if (detail != null) put("detail", detail.take(512))
                }) }.let { Unit } } catch (e: ApiException) {
                    if (e.status == 404 || (e.status == 409 && e.code == "STALE_REVISION")) {
                        progress.markTerminal(sequence, "${e.status} ${e.code}")
                        throw AckTerminalException(e)
                    }
                    // A conflict means the row is in a state that does not allow this transition.
                    if (e.status != 409 || e.code != "CONFLICT") throw AckRequestException(e)
                    if (serverStatus != null) {
                        // With a status, the server reports where the row stands and is ahead:
                        // skip this ack and continue (the current behavior for current servers).
                        Unit
                    } else {
                        // Without a status (an older server) a conflict tells us nothing about the
                        // row: it may be healthy, or it may be failed. Do not journal the transition
                        // as accepted and do not continue installing; a forward ack surfaces this as
                        // a retryable error, and a rollback observation is dropped by the replay.
                        throw AckConflictException(e)
                    }
                } catch (e: Exception) { throw AckRequestException(e) }
                val order = listOf("downloading", "activating", "healthy")
                if (status in order && order.indexOf(serverStatus) > order.indexOf(status)) return
                if (status in order) progress.send(sequence, status, ::send)
                else progress.sendRollback(sequence, status, ::send)
            }
            fun publishActiveData() {
                check(prefs.edit().putStringSet("$id.$generation.grants", grantsByApp[id] ?: emptySet()).commit())
                deps.syncBoundary("grants")
                val active = releaseCache.current() ?: return
                val schema = activeConfigSchema(active, verifier)
                // Preserve a compatible older configuration when the new payload is invalid or absent.
                val previous = AppConfigCache.readRaw(deps.filesDir(), id)
                if ((app["config"] == null || !configMatchesSchema(app["config"]!!, schema)) &&
                    previous != null && configMatchesSchema(previous, schema)) cacheConfig(id, generation, previous, schema)
                cacheConfig(id, generation, app["config"], schema)
                deps.syncBoundary("config")
            }
            if (serverStatus == "failed" || serverStatus == "rolled_back") {
                if (!progress.hasPendingRollback(sequence)) {
                    progress.markTerminal(sequence, "sync status $serverStatus")
                    continue
                }
                // The device still owes the server its journaled rollback reports: they are
                // replayed below before the sequence is treated as closed (RR26-001).
            }
            val activeRelease = releaseCache.current()
            if (sequence <= maxOf(releaseCache.sequence(), prefs.getLong("$id.sequence", 0))) {
                if (activeRelease != null && generation(id) == generation) {
                    publishActiveData()
                    saveLauncherRole(id, isLauncher)
                    deps.syncBoundary("launcher")
                    if (progress.journaled(sequence)) try { ack("healthy") }
                    catch (e: AckTerminalException) {
                        // The row closed after this install committed; nothing more to do for it.
                    }
                }
                continue
            }
            if (progress.isTerminal(sequence)) {
                // The server has closed this sequence (failed, rolled back, or superseded): nothing
                // can be installed or acked for it, so stop without an error — a re-deploy opens a
                // new sequence, which installs normally (AND-ACK-001).
                runCatching { deps.hostLog("Skipping deployment $sequence of app $id: the server has closed it; a new deploy opens a new sequence") }
                continue
            }
            // A locally fallen-back install still owes the server its failed / rolled_back reports:
            // replay the journaled observations in order (failed, then rolled_back — a legal
            // transition) until the server accepts them, and only then close the sequence
            // (RR26-001). A report the server row is already past — its status says so, or a
            // CONFLICT says so when an older server reports no status — is dropped, never retried
            // forever. This also guards an older server without a status field: the same release
            // is never re-downloaded while its rollback report is still owed.
            if (progress.hasPendingRollback(sequence)) {
                if (serverStatus == "rolled_back") {
                    // The row is in the terminal-most state: the fallback is fully reflected on the
                    // server and the reports are due no more — drop the journal and close the
                    // sequence without re-sending.
                    runCatching { deps.hostLog("Deployment $sequence of app $id: the server reports rolled_back; the rollback reports are due no more, dropping the journal and closing the sequence") }
                    progress.clearRollback(sequence)
                    progress.markTerminal(sequence, "sync status rolled_back")
                    continue
                }
                if (serverStatus == "failed") {
                    // The server already reports failed: a still-pending failed report is past; skip
                    // it and deliver only what remains (rolled_back).
                    runCatching { deps.hostLog("Deployment $sequence of app $id: the server reports failed; skipping the pending failed report") }
                    progress.discardRollback(sequence, "failed")
                }
                try {
                    for (state in progress.pendingRollback(sequence)) {
                        try {
                            ack(state, if (state == "rolled_back") "Retained previous release" else "Install failed")
                        } catch (e: AckConflictException) {
                            // No status (an older server): the row is already past this observation,
                            // so drop it and go on — a conflict on failed leads straight to
                            // rolled_back. If the rest also conflicts, the sequence closes below
                            // instead of retrying forever.
                            runCatching { deps.hostLog("The $state report for deployment $sequence of app $id conflicted with the server (no status reported); dropping it and going on") }
                            progress.discardRollback(sequence, state)
                        }
                    }
                } catch (e: AckTerminalException) {
                    runCatching { deps.hostLog("Deployment $sequence of app $id is closed on the server (${e.cause?.message ?: e.message}); its rollback report cannot be delivered") }
                    continue
                } catch (e: Exception) {
                    // Retryable: the observation is journaled and replayed on the next sync, and
                    // the sequence is not closed yet.
                    errors.add(e)
                    continue
                }
                // Every report was accepted or dropped as superseded; the sequence is closed.
                progress.markTerminal(sequence, "rollback reports delivered or superseded")
                continue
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
                dispatcher = HostBridge(
                    storage,
                    { grants(id) },
                    outboxBridge(id),
                    config = { cachedConfig(id) },
                    serverClient = deps.serverCapabilityClient(),
                    hostUI = deps.hostUI(),
                ) { response -> runCatching { engine.deliver(response) } }
                try {
                    val start = engine.eval(candidate.toFile().readText()).thenCompose { engine.start() }.exceptionally {
                        health.fail(); null
                    }
                    val deadline = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(deps.bootTimeoutMs)
                    start.get(deps.bootTimeoutMs, TimeUnit.MILLISECONDS)
                    check(health.await(deadline - System.nanoTime())) { "App did not render a valid UI within 2 seconds" }
                    releaseCache.ready(sequence, manifest.displayName ?: manifest.appId)
                    progress.sweep(sequence)
                saveLauncherRole(id, isLauncher)
                deps.syncBoundary("launcher")
                // Publish generation-bound data only after the activation journal is durable.
                generations[id] = generation
                publishActiveData()
                } finally { dispatcher.close(); engine.close(); storage.close() }
            } catch (e: Exception) {
                // A lost ack response is ambiguous; retry the recorded state on the next sync.
                if (e is AckRequestException) {
                    errors.add(e)
                    continue
                }
                // A journal I/O failure is a local retryable error, not a deployment failure: the
                // same transition is retried on the next sync and is never reported to the server
                // as a failed deployment (AND-ACK-003).
                if (e is AckProgress.AckJournalException) {
                    errors.add(e)
                    continue
                }
                // The server closed this sequence (409 STALE_REVISION or 404); it is
                // recorded as terminal in the journal. Stop installing it without an error; a newer
                // sequence installs normally (AND-ACK-001).
                if (e is AckTerminalException) {
                    runCatching { deps.hostLog("Deployment $sequence of app $id is closed on the server (${e.cause?.message ?: e.message}); waiting for a new deploy") }
                    continue
                }
                // ready() can fail during cleanup after the journal has already committed.
                // Never report a committed activation as a failed deployment.
                if (runCatching { releaseCache.sequence() >= sequence && releaseCache.current() != null }.getOrDefault(false)) {
                    errors.add(e)
                    continue
                }
                val previous = releaseCache.recover()
                // G-02: the failed / rolled_back reports are journaled before they are sent and
                // replayed until accepted, so a transient loss (or a restart) cannot strand the
                // server on `failed` (RR26-001).
                try {
                    ack("failed", e.message ?: "Install failed")
                    if (previous != null) ack("rolled_back", "Retained previous release")
                } catch (e2: Exception) {
                    runCatching { deps.hostLog("The rollback report for deployment $sequence of app $id is not fully delivered (${e2.message}); the journaled observation is replayed on the next sync") }
                }
                errors.add(e)
                continue
            }
            try { ack("healthy") }
            catch (e: AckTerminalException) {
                // The row closed between ready() and this ack (e.g. superseded by a re-deploy);
                // it is recorded as terminal and a newer sequence carries the install (AND-ACK-001).
            } catch (e: Exception) { errors.add(e) }
          } catch (e: Exception) { errors.add(e) }
        }
        deps.outbox().flush(pairing(), ::generation, { id, operation ->
            // An outbox operation needs the canonical grant of its registry record, not one named
            // after the method: `backend.request` is gated by `backend` (NATIVE-010). Operations the
            // canonical registry does not know stay denied (NATIVE-013), and `grants(id)` re-checks
            // every expiry against the host clock, so a grant that lapsed since sync is DENIED here.
            val grant = CapabilityRegistry.grantFor(operation) ?: return@flush false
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
    fun write(filesDir: Path, appId: String, config: JsonElement?, generation: Long? = null): Boolean {
        val validated = DeviceConfig.validate(config) ?: return false
        val path = generation?.let { releaseDir(filesDir, appId).resolve("config-$it.json") } ?: pathFor(filesDir, appId)
        java.nio.file.Files.createDirectories(path.parent)
        val temp = java.nio.file.Files.createTempFile(path.parent, ".config-", ".tmp")
        try {
            java.nio.channels.FileChannel.open(temp, java.nio.file.StandardOpenOption.WRITE).use { channel ->
                val buffer = java.nio.ByteBuffer.wrap(validated.toString().toByteArray(Charsets.UTF_8))
                while (buffer.hasRemaining()) channel.write(buffer)
                channel.force(true)
            }
            java.nio.file.Files.move(temp, path, java.nio.file.StandardCopyOption.ATOMIC_MOVE, java.nio.file.StandardCopyOption.REPLACE_EXISTING)
            if (generation != null) write(filesDir, appId, config)
        } finally {
            java.nio.file.Files.deleteIfExists(temp)
        }
        return true
    }

    fun readRaw(filesDir: Path, appId: String): JsonElement? = runCatching {
        Json.parseToJsonElement(String(java.nio.file.Files.readAllBytes(pathFor(filesDir, appId)), Charsets.UTF_8))
    }.getOrNull()

    /** Cached `config.get` result; a missing, unreadable or corrupt cache reads as an empty config. */
    fun read(filesDir: Path, appId: String, generation: Long? = null): JsonObject = runCatching {
        val file = generation?.let { releaseDir(filesDir, appId).resolve("config-$it.json") } ?: pathFor(filesDir, appId)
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
