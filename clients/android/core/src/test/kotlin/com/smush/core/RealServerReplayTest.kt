package com.smush.core

import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException
import java.net.URI
import java.net.URLDecoder
import java.nio.file.Files
import java.nio.file.Path
import java.security.KeyPairGenerator
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import kotlinx.serialization.json.*
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.tls.HandshakeCertificates
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

/** Admin bearer call used for enrollment approval, deployment and counter probes. */
private fun doAdmin(client: OkHttpClient, base: String, adminToken: String,
                    method: String, path: String, body: JsonObject? = null): JsonObject {
    val request = Request.Builder().url("$base/api/v1$path").header("Authorization", "Bearer $adminToken")
        .method(method, body?.toString()?.toRequestBody("application/json".toMediaType())).build()
    client.newCall(request).execute().use { response ->
        val text = response.body.string()
        check(response.isSuccessful) { "$method $path: ${response.code} $text" }
        return Json.parseToJsonElement(text).jsonObject
    }
}

/** Find the handle route's "count" field wherever the API wraps the backend response. */
private fun count(body: JsonObject): Int {
    fun find(e: JsonElement): Int? = when (e) {
        is JsonObject -> (e["count"] as? JsonPrimitive)?.int ?: e.values.mapNotNull { find(it) }.firstOrNull()
        else -> null
    }
    return checkNotNull(find(body)) { "no count in $body" }
}

class RealServerReplayTest {
    // A durable JVM store used to exercise Outbox independently of Android's SQLite APIs.
    private class FileStore(private val path: Path) : OutboxStore {
        override fun <T> transaction(block: OutboxTransaction.() -> T): T {
            val rows = linkedMapOf<String, OutboxItem>()
            if (Files.exists(path)) DataInputStream(Files.newInputStream(path)).use { input ->
                repeat(input.readInt()) {
                    val item = OutboxItem(input.readUTF(), input.readUTF(), input.readUTF(), input.readUTF(),
                        input.readLong(), input.readUTF(), input.readUTF(), input.readUTF(),
                        if (input.readBoolean()) input.readUTF() else null, input.readLong(), input.readInt(),
                        input.readLong(), input.readUTF(), if (input.readBoolean()) input.readUTF() else null)
                    rows[item.id] = item
                }
            }
            val tx = object : OutboxTransaction {
                override fun all() = rows.values.toList()
                override fun put(item: OutboxItem) { rows[item.id] = item }
                override fun delete(id: String) { rows.remove(id) }
            }
            val result = tx.block()
            DataOutputStream(Files.newOutputStream(path)).use { output ->
                output.writeInt(rows.size)
                rows.values.forEach { item ->
                    output.writeUTF(item.id); output.writeUTF(item.appId); output.writeUTF(item.serverId); output.writeUTF(item.accountId)
                    output.writeLong(item.targetGeneration); output.writeUTF(item.operation); output.writeUTF(item.payload); output.writeUTF(item.idempotencyKey)
                    output.writeBoolean(item.target != null); item.target?.let(output::writeUTF)
                    output.writeLong(item.createdAt); output.writeInt(item.attempts); output.writeLong(item.nextAttemptAt); output.writeUTF(item.status)
                    output.writeBoolean(item.lastError != null); item.lastError?.let(output::writeUTF)
                }
            }
            return result
        }
    }

    /** Shared descriptor state plus a fresh enrolled, deployed, healthy device. */
    private class ReplayEnv(
        val base: String,
        val client: OkHttpClient,
        val api: ApiClient,
        val adminToken: String,
        val deviceId: String,
        val accessToken: String,
        val app: String,
        val providerAlias: String,
        val connectionAlias: String,
    ) {
        fun admin(method: String, path: String, body: JsonObject? = null): JsonObject =
            doAdmin(client, base, adminToken, method, path, body)

        /** Upstream hit counters seeded by scripts/testserver (GET /__testserver/counters). */
        fun counters(): JsonObject {
            val request = Request.Builder().url("$base/__testserver/counters").build()
            client.newCall(request).execute().use { response ->
                val text = response.body.string()
                check(response.isSuccessful) { "counters: ${response.code} $text" }
                return Json.parseToJsonElement(text).jsonObject
            }
        }
    }

    private fun env(): ReplayEnv {
        val descriptorPath = System.getenv("SMUSH_TESTSERVER_DESCRIPTOR")
        assumeTrue("SMUSH_TESTSERVER_DESCRIPTOR is unset", !descriptorPath.isNullOrBlank())
        val desc = Json.parseToJsonElement(Files.readString(Path.of(descriptorPath!!))).jsonObject
        fun field(name: String) = desc.getValue(name).jsonPrimitive.content
        val qr = URI(field("pairingCode"))
        val params = qr.rawQuery.split('&').associate { val p = it.split('=', limit = 2); p[0] to URLDecoder.decode(p[1], "UTF-8") }
        val base = params.getValue("url")
        assertEquals(field("baseURL"), base)
        val cert = CertificateFactory.getInstance("X.509").generateCertificate(field("certificate").byteInputStream()) as X509Certificate
        val tls = HandshakeCertificates.Builder().addTrustedCertificate(cert).build()
        val client = ApiClient.pinnedClient(base, params.getValue("spki"),
            OkHttpClient.Builder().sslSocketFactory(tls.sslSocketFactory(), tls.trustManager).build())
        val key = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
        val api = ApiClient(base, key, client) { System.currentTimeMillis() / 1000 }
        val adminToken = field("adminToken")
        val enrollment = api.enroll("replay test", "fake-replay-nonce")
        doAdmin(client, base, adminToken, "POST", "/admin/enrollments/approve-phrase", buildJsonObject { put("phrase", enrollment.getValue("userPhrase")) })
        val device = api.poll(enrollment.getValue("deviceCode").jsonPrimitive.content)
        val deviceId = device.getValue("deviceId").jsonPrimitive.content
        val accessToken = device.getValue("accessToken").jsonPrimitive.content
        val app = field("appUuid")
        val deployment = doAdmin(client, base, adminToken, "POST", "/apps/$app/deployments", buildJsonObject { put("deviceId", deviceId); put("generation", 1) })
        val sequence = deployment.getValue("sequence")
        for (status in listOf("downloading", "activating", "healthy")) api.ack(accessToken, buildJsonObject {
            put("appUuid", app); put("sequence", sequence); put("status", status)
            if (status == "healthy") put("observedGeneration", 1)
        })
        return ReplayEnv(base, client, api, adminToken, deviceId, accessToken, app, field("providerAlias"), field("connectionAlias"))
    }

    /**
     * Enqueue [operation] into a durable outbox, deliver it once with the response lost (the
     * server-side effect is already complete), then retry after the backoff and require the item
     * to settle as "sent" with exactly two delivery attempts.
     */
    private fun flushLostAndRetry(env: ReplayEnv, dir: Path, operation: String, payload: String, key: String) {
        val path = dir.resolve("outbox.bin")
        val pairing = OutboxPairing(env.base, env.deviceId)
        var clock = System.currentTimeMillis()
        Outbox(FileStore(path), { clock }, { 1.0 }).enqueue(env.app, pairing, 1, operation, payload, key)
        val box = Outbox(FileStore(path), { clock }, { 1.0 })
        var deliveries = 0
        box.flush(pairing, { 1L }, { _, _ -> true }) { item ->
            env.api.replay(env.accessToken, item); deliveries++; throw IOException("simulated response loss")
        }
        assertEquals("pending", box.items(env.app).single().status)
        clock += 10_000
        box.flush(pairing, { 1L }, { _, _ -> true }) { item -> env.api.replay(env.accessToken, item); deliveries++ }
        assertEquals(2, deliveries)
        assertEquals("sent", box.items(env.app).single().status)

        // A second outbox models another installation holding the same key with a changed body.
        val conflictBox = Outbox(FileStore(dir.resolve("conflict.bin")), { clock }, { 1.0 })
        conflictBox.enqueue(env.app, pairing, 1, operation, payload.replace("\"fake\"", "\"changed\""), key)
        var status: Int? = null
        var code: String? = null
        conflictBox.flush(pairing, { 1L }, { _, _ -> true }) { item ->
            try {
                env.api.replay(env.accessToken, item)
            } catch (e: ApiException) {
                status = e.status
                code = e.code
                throw e
            }
        }
        assertEquals(409, status)
        assertEquals("CONFLICT", code)
        val conflict = conflictBox.items(env.app).single()
        assertEquals("failed", conflict.status)
        assertEquals("CONFLICT", conflict.lastError)
    }

    @Test fun persistedOutboxReplaysAgainstRealServer() {
        val env = env()
        val dir = Files.createTempDirectory("smush-replay-")
        try {
            // Delta assertions: the shared testserver's app may already hold jobs from other
            // tests in this JVM (e.g. OutboxServerRestartTest) or from an earlier run, so
            // record the baseline job IDs and require exactly one new job.
            val jobsBefore = env.admin("GET", "/apps/${env.app}/jobs").getValue("items").jsonArray
                .map { it.jsonObject.getValue("id").jsonPrimitive.content }
            flushLostAndRetry(env, dir, "jobs.submit", """{"type":"research","input":{"text":"fake"}}""", "fake-replay-key-001")
            val jobs = env.admin("GET", "/apps/${env.app}/jobs").getValue("items").jsonArray
            assertEquals(jobsBefore.size + 1, jobs.size)
            val fresh = jobs.filter { it.jsonObject.getValue("id").jsonPrimitive.content !in jobsBefore }
            assertEquals(1, fresh.size)
            assertEquals("research", fresh.single().jsonObject.getValue("type").jsonPrimitive.content)
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir.resolve("conflict.bin")); Files.deleteIfExists(dir) }
    }

    @Test fun connectionsRequestReplaysWithoutDuplicateEffect() {
        val env = env()
        val dir = Files.createTempDirectory("smush-replay-")
        try {
            // Delta assertion: other tests may already have hit the echo path, so the replay
            // must add exactly one upstream hit on top of the baseline.
            val echoBefore = env.counters().getValue("paths").jsonObject["POST /api/echo"]?.jsonPrimitive?.int ?: 0
            // Without the Idempotency-Key the device route would answer 400, so delivery plus the
            // single upstream hit below proves the key was sent and the retry hit the receipt.
            flushLostAndRetry(
                env, dir, "connections.request",
                """{"alias":"${env.connectionAlias}","method":"POST","path":"/api/echo","body":{"text":"fake"}}""",
                "fake-rr11-conn-0001")
            val paths = env.counters().getValue("paths").jsonObject
            assertEquals(echoBefore + 1, paths.getValue("POST /api/echo").jsonPrimitive.int)
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir.resolve("conflict.bin")); Files.deleteIfExists(dir) }
    }

    @Test fun aiChatReplaysWithAppQuery() {
        val env = env()
        val dir = Files.createTempDirectory("smush-replay-")
        try {
            // The chat route requires ?app= and authorizes it against the device's deployment,
            // so a delivered retry proves ?app=<appUuid> and the Idempotency-Key were sent.
            flushLostAndRetry(
                env, dir, "ai.chat",
                """{"provider":"${env.providerAlias}","messages":[{"role":"user","content":"fake"}]}""",
                "fake-rr11-ai-0001")
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir.resolve("conflict.bin")); Files.deleteIfExists(dir) }
    }

    @Test fun backendRequestReplaysWithoutDuplicateEffect() {
        val env = env()
        val dir = Files.createTempDirectory("smush-replay-")
        try {
            // The seeded handle route counts invocations in the app DB, which survives other
            // tests and server restarts, so probe it before and after: the before-probe, the
            // single device effect, and the after-probe must raise it by exactly 2 (the
            // lost-response retry was answered from the idempotency receipt, not re-executed).
            val before = count(env.admin("POST", "/apps/${env.app}/backend/echo", buildJsonObject { put("text", "probe") }))
            flushLostAndRetry(
                env, dir, "backend.request",
                """{"method":"POST","path":"/echo","body":{"text":"fake"}}""",
                "fake-rr11-be-0001")
            val probe = env.admin("POST", "/apps/${env.app}/backend/echo", buildJsonObject { put("text", "probe") })
            assertEquals("expected backend counter $before + 2 in $probe", before + 2, count(probe))
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir.resolve("conflict.bin")); Files.deleteIfExists(dir) }
    }
}
