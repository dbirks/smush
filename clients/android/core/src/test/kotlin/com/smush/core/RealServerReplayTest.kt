package com.smush.core

import java.io.DataInputStream
import java.io.DataOutputStream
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

    @Test fun persistedOutboxReplaysAgainstRealServer() {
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
        fun admin(method: String, path: String, body: JsonObject? = null): JsonObject {
            val req = Request.Builder().url("$base/api/v1$path").header("Authorization", "Bearer ${field("adminToken")}")
                .method(method, body?.toString()?.toRequestBody("application/json".toMediaType())).build()
            client.newCall(req).execute().use { response ->
                val text = response.body.string()
                check(response.isSuccessful) { "$method $path: ${response.code} $text" }
                return Json.parseToJsonElement(text).jsonObject
            }
        }
        val enrollment = api.enroll("replay test", "fake-replay-nonce")
        admin("POST", "/admin/enrollments/approve-phrase", buildJsonObject { put("phrase", enrollment.getValue("userPhrase")) })
        val device = api.poll(enrollment.getValue("deviceCode").jsonPrimitive.content)
        val deviceId = device.getValue("deviceId").jsonPrimitive.content
        val token = device.getValue("accessToken").jsonPrimitive.content
        val app = field("appUuid")
        val deployment = admin("POST", "/apps/$app/deployments", buildJsonObject { put("deviceId", deviceId); put("generation", 1) })
        val sequence = deployment.getValue("sequence")
        for (status in listOf("downloading", "activating", "healthy")) api.ack(token, buildJsonObject {
            put("appUuid", app); put("sequence", sequence); put("status", status)
            if (status == "healthy") put("observedGeneration", 1)
        })
        val dir = Files.createTempDirectory("smush-replay-")
        try {
            val path = dir.resolve("outbox.bin")
            val pairing = OutboxPairing(base, deviceId)
            var clock = System.currentTimeMillis()
            val initial = Outbox(FileStore(path), { clock }, { 1.0 })
            initial.enqueue(app, pairing, 1, "jobs.submit", """{"type":"research","input":{"text":"fake"}}""", "fake-replay-key-001")
            val reopened = Outbox(FileStore(path), { clock }, { 1.0 })
            var deliveries = 0
            reopened.flush(pairing, { 1L }, { _, _ -> true }) { item ->
                api.replay(token, item); deliveries++; throw java.io.IOException("simulated response loss")
            }
            assertEquals("pending", reopened.items(app).single().status)
            clock += 10_000
            reopened.flush(pairing, { 1L }, { _, _ -> true }) { item -> api.replay(token, item); deliveries++ }
            assertEquals(2, deliveries)
            assertEquals("sent", reopened.items(app).single().status)
            val jobs = admin("GET", "/apps/$app/jobs").getValue("items").jsonArray
            assertEquals(1, jobs.size)
            assertEquals("research", jobs.single().jsonObject.getValue("type").jsonPrimitive.content)
        } finally { Files.deleteIfExists(dir.resolve("outbox.bin")); Files.deleteIfExists(dir) }
    }
}
