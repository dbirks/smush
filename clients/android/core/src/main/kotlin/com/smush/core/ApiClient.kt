package com.smush.core

import java.security.KeyPair
import java.security.interfaces.ECPublicKey
import kotlinx.serialization.json.*
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody

class ApiException(val status: Int, val code: String, val state: String?, message: String) : Exception(message)

/** A client is bound to one HTTPS origin and one device key. */
class ApiClient internal constructor(private val base: String, private val key: KeyPair, private val client: OkHttpClient, private val nowSeconds: () -> Long) {
    constructor(base: String, key: KeyPair) : this(base, key, OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build(), { System.currentTimeMillis() / 1000 })
    @Volatile private var clockOffsetSeconds = 0L
    private fun updateClock(date: String?) {
        if (date == null) return
        val server = runCatching { java.time.ZonedDateTime.parse(date, java.time.format.DateTimeFormatter.RFC_1123_DATE_TIME).toEpochSecond() }.getOrNull() ?: return
        val offset = server - nowSeconds()
        require(offset in -300..300) { "Server clock differs by more than five minutes" }
        clockOffsetSeconds = offset
    }
    private fun execute(builder: Request.Builder, method: String, url: String, token: String?, proof: Boolean): okhttp3.Response {
        fun send(nonce: String?): okhttp3.Response {
            if (proof) builder.header("DPoP", Dpop.proof(key, method, url, token, nowSeconds() + clockOffsetSeconds, nonce))
            return client.newCall(builder.build()).execute()
        }
        val first = send(null)
        try {
            updateClock(first.header("Date"))
            val nonce = first.header("DPoP-Nonce")
            val code = if (first.code == 401 && nonce != null) runCatching {
                Json.parseToJsonElement(first.peekBody(65536).string()).jsonObject["error"]?.jsonObject?.get("code")?.jsonPrimitive?.content
            }.getOrNull() else null
            if (proof && !nonce.isNullOrBlank() && code.equals("use_dpop_nonce", ignoreCase = true)) {
                first.close()
                return send(nonce).also { response -> try { updateClock(response.header("Date")) } catch (e: Exception) { response.close(); throw e } }
            }
            return first
        } catch (e: Exception) { first.close(); throw e }
    }
    init {
        val uri = java.net.URI(base)
        require(uri.scheme == "https" && uri.host != null && uri.userInfo == null && uri.query == null && uri.fragment == null && (uri.path.isNullOrEmpty() || uri.path == "/"))
    }
    private fun request(path: String, body: JsonObject? = null, token: String? = null, proof: Boolean = true): JsonObject {
        val url = base.trimEnd('/') + "/api/v1" + path
        val method = if (body == null) "GET" else "POST"
        val builder = Request.Builder().url(url)
        if (body != null) builder.post(body.toString().toRequestBody("application/json".toMediaType()))
        if (token != null) builder.header("Authorization", "DPoP $token")
        execute(builder, method, url, token, proof).use { response ->
            val text = response.body.string()
            val json = Json.parseToJsonElement(text).jsonObject
            if (!response.isSuccessful) {
                val error = json["error"]?.jsonObject
                throw ApiException(response.code, error?.get("code")?.jsonPrimitive?.contentOrNull ?: "INTERNAL", error?.get("details")?.jsonObject?.get("state")?.jsonPrimitive?.contentOrNull, error?.get("message")?.jsonPrimitive?.contentOrNull ?: "Request failed")
            }
            return json
        }
    }
    fun enroll(label: String, nonce: String): JsonObject = request("/enrollments", buildJsonObject {
        put("publicJwk", Dpop.jwk(key.public as ECPublicKey)); put("label", label); put("platform", "android"); put("runtimeVersion", "0.1"); put("nonce", nonce)
    }, proof = false)
    fun poll(deviceCode: String): JsonObject = request("/enrollments/poll", buildJsonObject { put("deviceCode", deviceCode) })
    fun refresh(refreshToken: String): JsonObject = request("/auth/refresh", buildJsonObject { put("refreshToken", refreshToken) })
    fun sync(accessToken: String): JsonObject = request("/device/sync", token = accessToken)
    fun ack(accessToken: String, body: JsonObject): JsonObject = request("/device/ack", body, accessToken)
    fun replay(accessToken: String, item: OutboxItem) {
        val payload = Json.parseToJsonElement(item.payload).jsonObject
        fun segment(value: String): String { require(value.matches(Regex("[A-Za-z0-9_-]{1,128}"))); return value }
        val app = segment(item.appId)
        val (path, body) = when (item.operation) {
            "jobs.submit" -> "/apps/$app/jobs" to buildJsonObject {
                put("type", payload.getValue("type")); put("payload", payload.getValue("input")); put("idempotencyKey", item.idempotencyKey)
            }
            "connections.request" -> "/apps/$app/connections/${segment(payload.getValue("alias").jsonPrimitive.content)}/request" to JsonObject(payload - "alias")
            "ai.chat" -> "/providers/${segment(payload["provider"]?.jsonPrimitive?.contentOrNull ?: item.target ?: throw IllegalArgumentException("provider required"))}/chat" to JsonObject(payload - "provider")
            else -> throw IllegalArgumentException("Unsupported outbox operation")
        }
        request(path, body, accessToken)
    }
    fun objectBytes(accessToken: String, hash: String, expectedBytes: Long): ByteArray {
        require(hash.matches(Regex("sha256:[0-9a-f]{64}")))
        require(expectedBytes in 0..100L * 1024 * 1024)
        val url = base.trimEnd('/') + "/api/v1/objects/" + hash
        val request = Request.Builder().url(url).header("Authorization", "DPoP $accessToken")
        execute(request, "GET", url, accessToken, true).use { response ->
            check(response.isSuccessful) { "Object download failed: ${response.code}" }
            val stream = response.body.byteStream()
            val output = java.io.ByteArrayOutputStream()
            val buffer = ByteArray(8192)
            while (true) {
                val count = stream.read(buffer)
                if (count < 0) break
                require(output.size().toLong() + count <= expectedBytes) { "Object exceeds declared size" }
                output.write(buffer, 0, count)
            }
            val bytes = output.toByteArray()
            val digest = java.security.MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
            require(bytes.size.toLong() == expectedBytes && hash == "sha256:$digest") { "Object integrity check failed" }
            return bytes
        }
    }
}
