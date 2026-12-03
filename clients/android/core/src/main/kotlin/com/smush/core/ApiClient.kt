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
class ApiClient(private val base: String, private val key: KeyPair) {
    private val client = OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build()
    init {
        val uri = java.net.URI(base)
        require(uri.scheme == "https" && uri.host != null && uri.userInfo == null && uri.query == null && uri.fragment == null && (uri.path.isNullOrEmpty() || uri.path == "/"))
    }
    private fun request(path: String, body: JsonObject? = null, token: String? = null, proof: Boolean = true): JsonObject {
        val url = base.trimEnd('/') + "/api/v1" + path
        val method = if (body == null) "GET" else "POST"
        val builder = Request.Builder().url(url)
        if (body != null) builder.post(body.toString().toRequestBody("application/json".toMediaType()))
        if (proof) builder.header("DPoP", Dpop.proof(key, method, url, token))
        if (token != null) builder.header("Authorization", "DPoP $token")
        client.newCall(builder.build()).execute().use { response ->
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
    fun objectBytes(accessToken: String, hash: String, expectedBytes: Long): ByteArray {
        require(hash.matches(Regex("sha256:[0-9a-f]{64}")))
        require(expectedBytes in 0..100L * 1024 * 1024)
        val url = base.trimEnd('/') + "/api/v1/objects/" + hash
        val request = Request.Builder().url(url)
            .header("DPoP", Dpop.proof(key, "GET", url, accessToken))
            .header("Authorization", "DPoP $accessToken").build()
        client.newCall(request).execute().use { response ->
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
