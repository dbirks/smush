package com.smush.app

import android.content.Context
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*

/** The trust root is pinned at enrollment, never replaced by the sync response. */
class HostRepository(private val context: Context) {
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
        val verifier = ReleaseVerifier(keys)
        val response = authorized { api.sync(it) }
        // Rotation hook: process authenticated trustRotations here once the sync contract supplies them.
        require(response.getValue("protocol").jsonPrimitive.int == 1)
        require(response.getValue("serverId") == initial.getValue("serverId")) { "Server identity changed" }
        for (item in response.getValue("apps").jsonArray) {
            val app = item.jsonObject
            val id = app.getValue("appUuid").jsonPrimitive.content
            val deployment = app.getValue("deployment").jsonObject
            val sequence = deployment.getValue("sequence").jsonPrimitive.long
            if (sequence <= prefs.getLong("$id.sequence", 0)) continue
            val generation = deployment.getValue("desiredGeneration").jsonPrimitive.long
            fun ack(status: String, detail: String? = null) {
                authorized { token -> api.ack(token, buildJsonObject {
                    put("appUuid", id); put("sequence", sequence); put("status", status)
                    if (status == "healthy") put("observedGeneration", generation)
                    if (detail != null) put("detail", detail.take(512))
                }) }
            }
            val releaseCache = cache(id, verifier)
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
                val ready = CountDownLatch(1)
                var fatal = false
                val engine = QuickJsEngine { message ->
                    runCatching { Json.parseToJsonElement(message).jsonObject["type"]?.jsonPrimitive?.content }.getOrNull().let {
                        if (it == "ready") ready.countDown()
                        if (it == "fatal") { fatal = true; ready.countDown() }
                    }
                }
                try {
                    engine.eval(candidate.toFile().readText()).thenCompose { engine.start() }
                    check(ready.await(2, TimeUnit.SECONDS) && !fatal) { "App did not become ready within 2 seconds" }
                    releaseCache.ready()
                } finally { engine.close() }
                check(prefs.edit().putString("$id.name", manifest.displayName ?: manifest.appId).putLong("$id.sequence", sequence).commit())
            } catch (e: Exception) {
                val previous = releaseCache.recover()
                runCatching { ack("failed", e.message ?: "Install failed") }
                if (previous != null) runCatching { ack("rolled_back", "Retained previous release") }
                throw e
            }
            ack("healthy")
        }
    }
}
