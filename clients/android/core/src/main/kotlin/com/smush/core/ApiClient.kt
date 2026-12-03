package com.smush.core

import java.security.KeyPair
import java.security.MessageDigest
import java.security.interfaces.ECPublicKey
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import kotlin.math.abs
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
    @Volatile private var dpopNonce: String? = null

    private fun updateClock(date: String?): Boolean {
        if (date.isNullOrBlank()) return false
        val server = runCatching {
            ZonedDateTime.parse(date.trim(), DateTimeFormatter.RFC_1123_DATE_TIME).toEpochSecond()
        }.getOrNull() ?: return false
        val offset = server - nowSeconds()
        require(offset in -300..300) { "Server clock differs by more than five minutes" }
        val previous = clockOffsetSeconds
        clockOffsetSeconds = offset
        return abs(offset - previous) > 5
    }

    private fun cacheNonce(response: okhttp3.Response) {
        val nonce = response.header("DPoP-Nonce")?.trim()
        if (!nonce.isNullOrEmpty()) {
            dpopNonce = nonce
        }
    }

    private fun isNonceChallenge(response: okhttp3.Response): Boolean {
        if (response.headers("WWW-Authenticate").any { it.contains("use_dpop_nonce", ignoreCase = true) }) {
            return true
        }
        val error = runCatching {
            Json.parseToJsonElement(response.peekBody(65536).string()).jsonObject["error"]?.jsonObject
        }.getOrNull() ?: return false
        if (error["code"]?.jsonPrimitive?.contentOrNull.equals("use_dpop_nonce", ignoreCase = true)) {
            return true
        }
        val details = error["details"]?.jsonObject ?: return false
        return details["error"]?.jsonPrimitive?.contentOrNull.equals("use_dpop_nonce", ignoreCase = true) ||
            details["reason"]?.jsonPrimitive?.contentOrNull.equals("use_dpop_nonce", ignoreCase = true)
    }

    private fun execute(builder: Request.Builder, method: String, url: String, token: String?, proof: Boolean): okhttp3.Response {
        fun send(nonce: String?): okhttp3.Response {
            if (proof) builder.header("DPoP", Dpop.proof(key, method, url, token, nowSeconds() + clockOffsetSeconds, nonce))
            return client.newCall(builder.build()).execute()
        }
        val first = send(dpopNonce)
        try {
            val clockAdjusted = updateClock(first.header("Date"))
            cacheNonce(first)
            if (proof && first.code == 401) {
                val challengeNonce = first.header("DPoP-Nonce")?.trim()?.takeIf { it.isNotEmpty() }
                val nonceChallenge = challengeNonce != null && isNonceChallenge(first)
                if (nonceChallenge || clockAdjusted) {
                    first.close()
                    val second = send(challengeNonce ?: dpopNonce)
                    try {
                        updateClock(second.header("Date"))
                        cacheNonce(second)
                        return second
                    } catch (e: Exception) {
                        second.close()
                        throw e
                    }
                }
            }
            return first
        } catch (e: Exception) { first.close(); throw e }
    }
    init {
        val uri = java.net.URI(base)
        require(uri.scheme == "https" && uri.host != null && uri.userInfo == null && uri.query == null && uri.fragment == null && (uri.path.isNullOrEmpty() || uri.path == "/"))
    }
    private fun request(
        path: String,
        body: JsonElement? = null,
        token: String? = null,
        proof: Boolean = true,
        method: String = if (body == null) "GET" else "POST",
        headers: Map<String, String> = emptyMap(),
    ): JsonObject {
        val url = base.trimEnd('/') + "/api/v1" + path
        val upperMethod = method.uppercase()
        val builder = Request.Builder().url(url)
        val reqBody = when {
            upperMethod == "GET" -> null
            body != null -> body.toString().toRequestBody("application/json".toMediaType())
            upperMethod == "DELETE" -> null
            else -> "".toRequestBody("application/json".toMediaType())
        }
        builder.method(upperMethod, reqBody)
        if (token != null) builder.header("Authorization", "DPoP $token")
        headers.forEach { (k, v) -> builder.header(k, v) }
        execute(builder, upperMethod, url, token, proof).use { response ->
            val text = response.body.string()
            val json = if (text.isBlank()) null else runCatching { Json.parseToJsonElement(text).jsonObject }.getOrNull()
            if (!response.isSuccessful) {
                val error = json?.get("error")?.jsonObject
                throw ApiException(
                    response.code,
                    error?.get("code")?.jsonPrimitive?.contentOrNull ?: "HTTP_${response.code}",
                    error?.get("details")?.jsonObject?.get("state")?.jsonPrimitive?.contentOrNull,
                    error?.get("message")?.jsonPrimitive?.contentOrNull ?: "Request failed (${response.code})"
                )
            }
            return json ?: JsonObject(emptyMap())
        }
    }
    fun enroll(label: String, nonce: String): JsonObject = request("/enrollments", buildJsonObject {
        put("publicJwk", Dpop.jwk(key.public as ECPublicKey)); put("label", label); put("platform", "android"); put("runtimeVersion", "0.1"); put("nonce", nonce)
    }, proof = false)
    fun poll(deviceCode: String): JsonObject = request("/enrollments/poll", buildJsonObject { put("deviceCode", deviceCode) })
    fun refresh(refreshToken: String): JsonObject = request("/auth/refresh", buildJsonObject { put("refreshToken", refreshToken) })
    fun sync(accessToken: String): JsonObject = request("/device/sync", token = accessToken)
    fun ack(accessToken: String, body: JsonObject): JsonObject = request("/device/ack", body, accessToken)

    @JvmOverloads
    fun replay(accessToken: String, item: OutboxItem, appUuid: String? = null) {
        val payload = Json.parseToJsonElement(item.payload).jsonObject
        fun segment(value: String): String {
            require(value.isNotEmpty() && value.length <= 128 && !value.contains("..") && value.matches(Regex("[A-Za-z0-9._-]+")))
            return value
        }
        fun stringField(obj: JsonObject, key: String): String? =
            (obj[key] as? JsonPrimitive)?.takeIf { it.isString }?.content
        val app = segment(appUuid ?: item.appId)
        when (item.operation) {
            "jobs.submit" -> {
                val jobType = payload["type"] ?: throw IllegalArgumentException("type required")
                val jobInput = payload["input"] ?: payload["payload"] ?: throw IllegalArgumentException("input required")
                val body = buildJsonObject {
                    put("type", jobType)
                    put("payload", jobInput)
                    put("idempotencyKey", item.idempotencyKey)
                }
                request("/apps/$app/jobs", body, accessToken)
            }
            "connections.request" -> {
                val alias = segment(stringField(payload, "alias") ?: throw IllegalArgumentException("alias required"))
                val body = JsonObject(payload - "alias")
                request(
                    "/apps/$app/connections/$alias/request",
                    body = body,
                    token = accessToken,
                    method = "POST",
                    headers = mapOf("Idempotency-Key" to item.idempotencyKey),
                )
            }
            "ai.chat" -> {
                val provider = segment(stringField(payload, "provider") ?: item.target ?: throw IllegalArgumentException("provider required"))
                val body = JsonObject(payload - "provider")
                request(
                    "/providers/$provider/chat?app=$app",
                    body = body,
                    token = accessToken,
                    method = "POST",
                    headers = mapOf("Idempotency-Key" to item.idempotencyKey),
                )
            }
            "backend.request" -> {
                val subPath = stringField(payload, "path") ?: throw IllegalArgumentException("path required")
                require(
                    subPath.startsWith("/") &&
                        subPath.length <= 256 &&
                        !subPath.contains("..") &&
                        !subPath.contains("?") &&
                        !subPath.contains("#") &&
                        !subPath.contains("\\") &&
                        !subPath.any { it.isWhitespace() }
                ) { "Invalid backend path" }
                val method = (stringField(payload, "method") ?: "POST").uppercase()
                require(method in setOf("GET", "POST", "PUT", "PATCH", "DELETE")) { "Unsupported backend method: $method" }
                val body = if (method == "GET") null else payload["body"]
                request(
                    "/apps/$app/backend$subPath",
                    body = body,
                    token = accessToken,
                    method = method,
                    headers = mapOf("Idempotency-Key" to item.idempotencyKey),
                )
            }
            else -> throw IllegalArgumentException("Unsupported outbox operation")
        }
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
            val digest = MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
            require(bytes.size.toLong() == expectedBytes && hash == "sha256:$digest") { "Object integrity check failed" }
            return bytes
        }
    }
}
