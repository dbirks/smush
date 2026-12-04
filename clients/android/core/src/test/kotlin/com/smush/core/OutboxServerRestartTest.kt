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
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.tls.HandshakeCertificates
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test

/** Admin bearer call used for enrollment approval, deployment and outbox probes. */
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

/**
 * NATIVE-013: a real-server replay across a server RESTART between attempts. The first delivery
 * completes server-side but the response is lost; the testserver then restarts its API as a real
 * child OS process (the supervisor SIGTERMs the child and starts a new one on the same on-disk
 * paths, address and certificate; RR16-001); the outbox replays the same item and key and the
 * server-side effect must happen exactly once (the pre-restart idempotency receipt is durable).
 */
class OutboxServerRestartTest {
    // A durable JVM store used to exercise Outbox independently of Android's SQLite APIs
    // (same store RealServerReplayTest uses).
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

    /** Fresh enrolled, deployed, healthy device against the testserver from the descriptor. */
    private class Env(
        val base: String,
        val client: OkHttpClient,
        val api: ApiClient,
        val adminToken: String,
        val accessToken: String,
        val app: String,
    ) {
        fun admin(method: String, path: String, body: JsonObject? = null): JsonObject =
            doAdmin(client, base, adminToken, method, path, body)

        /**
         * The API child PID the testserver supervisor reports (GET /__testserver/counters),
         * or null while the server is restarting. The supervisor owns the listener, so the
         * child PID is stable evidence of which OS process serves the API.
         */
        fun childPid(): Int? {
            val request = Request.Builder().url("$base/__testserver/counters").build()
            try {
                client.newCall(request).execute().use { response ->
                    if (!response.isSuccessful) return null
                    val text = response.body.string()
                    return Json.parseToJsonElement(text).jsonObject["childPid"]?.jsonPrimitive?.intOrNull
                }
            } catch (_: IOException) {
                return null // still restarting
            }
        }

        /**
         * POST /__testserver/restart: the supervisor SIGTERMs the API child process and
         * starts a new one on the same data dir, address and certificate; the response
         * carries the old and new child PIDs (`{"ok":true,"oldPid":N,"newPid":M}`).
         * A fresh child recompiles the wasm engine before it reports ready, so the
         * trigger gets a read timeout longer than childStopGrace + childReadyTimeout
         * (10 s + 5 min = 310 s, using 330 s, RR17-002). If the trigger's response is
         * lost (IOException) or does not carry the new PID, recovery is still proven by
         * polling childPid() until it differs from the pre-restart PID — the supervisor
         * keeps the listener up throughout, so a changed PID is observed rather than
         * failing with -1.
         */
        fun restartServer(pidBefore: Int): Pair<Int, Int> {
            val restartClient = client.newBuilder()
                .readTimeout(330, TimeUnit.SECONDS)
                .build()
            var oldPid = -1
            var newPid = -1
            try {
                val trigger = Request.Builder().url("$base/__testserver/restart").post("".toRequestBody()).build()
                restartClient.newCall(trigger).execute().use { response ->
                    val text = response.body.string()
                    assertTrue("restart: ${response.code} $text", response.isSuccessful)
                    val json = Json.parseToJsonElement(text).jsonObject
                    oldPid = json["oldPid"]?.jsonPrimitive?.intOrNull ?: -1
                    newPid = json["newPid"]?.jsonPrimitive?.intOrNull ?: -1
                }
            } catch (_: IOException) {
                // expected when the trigger connection is torn down mid-request
            }
            if (oldPid == -1) oldPid = pidBefore
            // The counters endpoint reports the current child PID: while the new child warms
            // up it is still the (dead) pre-restart PID, and once ready it is the new one.
            // Poll until it differs from pidBefore; the budget covers childStopGrace +
            // childReadyTimeout with margin (RR17-002).
            val deadline = System.currentTimeMillis() + 330_000
            while (true) {
                val p = childPid()
                if (p != null && p != pidBefore) {
                    if (newPid == -1) {
                        newPid = p
                    } else {
                        assertEquals("supervisor reports child $p, restart reported $newPid", newPid, p)
                    }
                    break
                }
                if (System.currentTimeMillis() > deadline) error("server did not come back after restart")
                Thread.sleep(200)
            }
            return oldPid to newPid
        }
    }

    private fun env(): Env {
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
        val enrollment = api.enroll("restart test", "fake-restart-nonce")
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
        return Env(base, client, api, adminToken, accessToken, app)
    }

    @Test fun replayAfterServerRestartDeliversExactlyOnce() {
        val env = env()
        val pidBefore = env.childPid()
        assertTrue("supervisor did not report a child PID before restart", pidBefore != null && pidBefore > 0)
        val dir = Files.createTempDirectory("smush-restart-")
        try {
            val path = dir.resolve("outbox.bin")
            val pairing = OutboxPairing(env.base, "server")
            // Delta assertion: the shared testserver's app may already hold jobs from other
            // tests in this JVM or from an earlier run, so record the baseline job IDs.
            val jobsBefore = env.admin("GET", "/apps/${env.app}/jobs").getValue("items").jsonArray
                .map { it.jsonObject.getValue("id").jsonPrimitive.content }
            var clock = System.currentTimeMillis()
            Outbox(FileStore(path), { clock }, { 1.0 }).enqueue(env.app, pairing, 1, "jobs.submit",
                """{"type":"research","input":{"text":"fake"}}""", "fake-restart-key-001")
            val box = Outbox(FileStore(path), { clock }, { 1.0 })
            // Delivery 1 reaches the server (the job row is committed) but the response is lost.
            var deliveries = 0
            box.flush(pairing, { 1L }, { _, _ -> true }) { item ->
                env.api.replay(env.accessToken, item); deliveries++; throw IOException("simulated response loss")
            }
            assertEquals(1, deliveries)
            assertEquals("pending", box.items(env.app).single().status)
            // The server restarts between attempts: a real OS process restart (RR16-001) —
            // the supervisor kills the child process and starts a new one on the same on-disk data.
            val (oldPid, newPid) = env.restartServer(pidBefore!!)
            // The restart must have replaced the child process, not just rebuilt it in place.
            assertEquals("restart response carried the old child PID", pidBefore, oldPid)
            assertTrue("child PID must change across restart: old=$oldPid new=$newPid", newPid > 0 && newPid != oldPid)
            assertEquals("supervisor reports the new child after restart", newPid, env.childPid())
            clock += 10_000
            // Delivery 2 replays the same key; the receipt from before the restart answers it.
            box.flush(pairing, { 1L }, { _, _ -> true }) { item -> env.api.replay(env.accessToken, item); deliveries++ }
            assertEquals(2, deliveries)
            val item = box.items(env.app).single()
            assertEquals("sent", item.status)
            // Exactly one failed attempt: the lost response; the replay itself succeeded.
            assertEquals(1, item.attempts)
            // Exactly one server-side effect despite two deliveries across the restart.
            val jobs = env.admin("GET", "/apps/${env.app}/jobs").getValue("items").jsonArray
            assertEquals(jobsBefore.size + 1, jobs.size)
            // The list is newest first, so identify the fresh job by ID diff, not by position.
            val fresh = jobs.filter { it.jsonObject.getValue("id").jsonPrimitive.content !in jobsBefore }
            assertEquals(1, fresh.size)
            assertEquals("research", fresh.single().jsonObject.getValue("type").jsonPrimitive.content)
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir) }
    }
}
