package com.smush.app

import android.content.Context
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*

/** The trust root is pinned at enrollment, never replaced by the sync response. */
class HostRepository(private val context: Context, private val renderCandidate: ((UiTree, () -> Unit) -> Unit)? = null) {
    companion object {
        @Volatile private var sharedOutbox: Outbox? = null
        private fun outbox(context: Context): Outbox = sharedOutbox ?: synchronized(this) {
            sharedOutbox ?: Outbox(SqliteOutboxStore(context.applicationContext)).also { sharedOutbox = it }
        }
    }
    private fun pairing(): OutboxPairing {
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject.getValue("credentials").jsonObject
        return OutboxPairing(saved.getValue("serverId").jsonPrimitive.content, saved.getValue("deviceId").jsonPrimitive.content)
    }
    private fun generation(id: String): Long? = runCatching {
        val release = cache(id, pinnedVerifier()).current() ?: return null
        val signed = Json.decodeFromString<SignedRelease>(release.parent.resolve("release.json").toFile().readText())
        pinnedVerifier().verify(signed).generation
    }.getOrNull()
    fun outboxBridge(id: String) = OutboxBridge(outbox(context), id, ::pairing) { generation(id) ?: throw CapabilityException("UNAVAILABLE") }
    private val prefs = context.getSharedPreferences("installed-apps", Context.MODE_PRIVATE)
    private val credentials = CredentialStore(context)
    private fun cache(app: String, verifier: ReleaseVerifier): ReleaseCache {
        val name = MessageDigest.getInstance("SHA-256").digest(app.toByteArray()).joinToString("") { "%02x".format(it) }
        return ReleaseCache(context.filesDir.toPath().resolve("releases").resolve(name), verifier, appId = app)
    }
    private fun pinnedVerifier(): ReleaseVerifier {
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read())).jsonObject
        val keys = saved.getValue("credentials").jsonObject.getValue("trustRoot").jsonArray.associate {
            val key = it.jsonObject
            key.getValue("keyId").jsonPrimitive.content to Base64.getDecoder().decode(key.getValue("publicKey").jsonPrimitive.content)
        }
        require(keys.isNotEmpty())
        return ReleaseVerifier(keys)
    }
    fun installed(): List<Pair<String, String>> = prefs.all.keys.filter { it.endsWith(".name") }.map { it.removeSuffix(".name").let { id -> id to (prefs.getString(it, id) ?: id) } }.sortedBy { it.second }
    fun recoverOnStartup() {
        val verifier = runCatching { pinnedVerifier() }.getOrNull() ?: return
        val root = context.filesDir.toPath().resolve("releases")
        if (java.nio.file.Files.isDirectory(root)) java.nio.file.Files.list(root).use { dirs ->
            dirs.filter { java.nio.file.Files.isDirectory(it) }.forEach { runCatching { ReleaseCache(it, verifier).recover() } }
        }
    }
    fun bundle(id: String): String? = runCatching { cache(id, pinnedVerifier()).current()?.toFile()?.readText() }.getOrNull()
    fun asset(id: String, path: String): ByteArray? {
        if (path.isEmpty() || path.startsWith("/") || path.contains('\\') || path.split('/').any { it.isEmpty() || it == "." || it == ".." }) return null
        val bundle = runCatching { cache(id, pinnedVerifier()).current() }.getOrNull() ?: return null
        return bundle.parent.resolve("assets").resolve(path).toFile().takeIf { it.isFile }?.readBytes()
    }
    fun grants(id: String): Set<String> = prefs.getStringSet("$id.grants", emptySet()) ?: emptySet()
    fun wipe(id: String) { AppStorage(context, id).use { it.wipe() } }

    @Synchronized fun sync() {
        val saved = Json.parseToJsonElement(requireNotNull(credentials.read()) { "Pair a server first" }).jsonObject
        val initial = saved.getValue("credentials").jsonObject
        var tokens = initial
        val api = ApiClient(saved.getValue("server").jsonPrimitive.content, DeviceKey.getOrCreate("smush.device").pair)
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
        require(response.getValue("serverId") == initial.getValue("serverId")) { "Server identity changed" }
        val rotatedKeys = TrustRotations.verify(keys, response["trustRotations"]?.jsonArray ?: JsonArray(emptyList()))
        if (rotatedKeys.size != keys.size) {
            val roots = JsonArray(rotatedKeys.map { (id, key) -> buildJsonObject {
                put("keyId", id); put("publicKey", Base64.getEncoder().encodeToString(key))
            } })
            tokens = JsonObject(tokens + ("trustRoot" to roots))
            credentials.write(JsonObject(saved + ("credentials" to tokens)).toString())
        }
        val verifier = ReleaseVerifier(rotatedKeys)
        val grantsByApp = mutableMapOf<String, MutableSet<String>>()
        val deniedByApp = mutableMapOf<String, MutableSet<String>>()
        response["grants"]?.jsonArray?.forEach { value ->
            val grant = value.jsonObject
            val id = grant["appUuid"]?.jsonPrimitive?.contentOrNull
            val capability = grant["capability"]?.jsonPrimitive?.contentOrNull
            val decision = grant["decision"]?.jsonPrimitive?.contentOrNull
            val expires = grant["expiresAt"]?.jsonPrimitive?.contentOrNull
            val valid = expires == null
            if (id != null && capability != null) {
                // Until device-scoped and expiring grants can be evaluated at call time,
                // only timeless app-wide allows are accepted. Any deny wins.
                if (decision == "allow" && valid && grant["deviceId"]?.jsonPrimitive?.contentOrNull == null)
                    grantsByApp.getOrPut(id) { mutableSetOf() }.add(capability)
                if (decision == "deny") deniedByApp.getOrPut(id) { mutableSetOf() }.add(capability)
            }
        }
        val grantEditor = prefs.edit()
        prefs.all.keys.filter { it.endsWith(".grants") }.forEach { grantEditor.remove(it) }
        for (item in response.getValue("apps").jsonArray) {
            val id = item.jsonObject.getValue("appUuid").jsonPrimitive.content
            grantEditor.putStringSet("$id.grants", (grantsByApp[id] ?: emptySet()) - (deniedByApp[id] ?: emptySet()))
        }
        check(grantEditor.commit())
        for (item in response.getValue("apps").jsonArray) {
            val app = item.jsonObject
            val id = app.getValue("appUuid").jsonPrimitive.content
            val deployment = app.getValue("deployment").jsonObject
            val sequence = deployment.getValue("sequence").jsonPrimitive.long
            val releaseCache = cache(id, verifier)
            if (sequence <= maxOf(releaseCache.sequence(), prefs.getLong("$id.sequence", 0))) continue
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
                val storage = AppStorage(context, id)
                lateinit var dispatcher: HostBridge
                val engine = QuickJsEngine { message ->
                    try {
                        val obj = Json.parseToJsonElement(message).jsonObject
                        if (obj["type"]?.jsonPrimitive?.content == "bridge.request") dispatcher.post(message)
                        else health.message(message)
                    } catch (_: Exception) { /* Invalid guest messages never count as health. */ }
                }
                dispatcher = HostBridge(storage, { grants(id) }, outboxBridge(id)) { response -> runCatching { engine.deliver(response) } }
                try {
                    val start = engine.eval(candidate.toFile().readText()).thenCompose { engine.start() }.exceptionally {
                        health.fail(); null
                    }
                    val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(2)
                    start.get(2, TimeUnit.SECONDS)
                    check(health.await(deadline - System.nanoTime())) { "App did not render a valid UI within 2 seconds" }
                    releaseCache.ready(sequence)
                } finally { dispatcher.close(); engine.close(); storage.close() }
                check(prefs.edit().putString("$id.name", manifest.displayName ?: manifest.appId).commit())
            } catch (e: Exception) {
                val previous = releaseCache.recover()
                runCatching { ack("failed", e.message ?: "Install failed") }
                if (previous != null) runCatching { ack("rolled_back", "Retained previous release") }
                throw e
            }
            ack("healthy")
        }
        outbox(context).flush(pairing(), ::generation, { id, operation ->
            val grant = when (operation) { "connections.request" -> "connections"; else -> operation }
            grant in grants(id)
        }) { item -> authorized { api.replay(it, item) } }
    }
}
