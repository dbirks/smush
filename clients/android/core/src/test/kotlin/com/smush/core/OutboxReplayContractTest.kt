package com.smush.core

import java.io.File
import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.*
import org.junit.Test

class OutboxReplayContractTest {
    @Test fun replayMatchesSharedRequests() {
        val dir = File("../../../protocol/fixtures/outbox-replay")
        val fixtures = dir.listFiles { f -> f.extension == "json" }?.sortedBy { it.name }
            ?: error("Missing shared fixtures: $dir")
        assertEquals(4, fixtures.size)
        val server = MockWebServer()
        val leaf = HeldCertificate.Builder().addSubjectAlternativeName("localhost").ecdsa256().build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        val clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.start()
        try {
            val key = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()
            val api = ApiClient("https://localhost:${server.port}", key, OkHttpClient.Builder().sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager).build(), { System.currentTimeMillis() / 1000 })
            for (file in fixtures) {
                val fixture = Json.parseToJsonElement(file.readText()).jsonObject
                val obj = fixture.getValue("outboxItem").jsonObject
                fun str(name: String) = obj.getValue(name).jsonPrimitive.content
                val item = OutboxItem(str("id"), str("appId"), str("serverId"), str("accountId"),
                    obj.getValue("targetGeneration").jsonPrimitive.long, str("operation"), str("payload"),
                    str("idempotencyKey"), obj["target"]?.jsonPrimitive?.contentOrNull, obj.getValue("createdAt").jsonPrimitive.long)
                val app = fixture.getValue("appUuid").jsonPrimitive.content
                val expected = fixture.getValue("request").jsonObject
                server.enqueue(MockResponse().setResponseCode(200).setBody("{}"))
                api.replay("fake-access-token", item, app)
                val actual = server.takeRequest(5, TimeUnit.SECONDS) ?: error("No request for ${file.name}")
                assertEquals(file.name, expected.getValue("method").jsonPrimitive.content, actual.method)
                assertEquals(file.name, expected.getValue("path").jsonPrimitive.content.replace("{{appUuid}}", app), actual.requestUrl!!.encodedPath)
                val query = expected.getValue("query").jsonObject.mapValues { it.value.jsonPrimitive.content.replace("{{appUuid}}", app) }
                assertEquals(file.name, query, actual.requestUrl!!.queryParameterNames.associateWith { actual.requestUrl!!.queryParameter(it) })
                for ((name, value) in expected.getValue("headers").jsonObject) assertEquals(file.name, value.jsonPrimitive.content, actual.getHeader(name))
                assertEquals(file.name, expected.getValue("body"), Json.parseToJsonElement(actual.body.readUtf8()))
            }
        } finally {
            server.shutdown()
        }
    }
}
