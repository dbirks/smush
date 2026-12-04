package com.smush.core

import java.io.IOException
import java.net.IDN
import java.net.URI
import java.security.KeyPair
import java.security.MessageDigest
import java.security.interfaces.ECPublicKey
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import java.util.Base64
import java.util.Locale
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import javax.net.ssl.SSLPeerUnverifiedException
import kotlin.math.abs
import kotlinx.serialization.json.*
import okhttp3.Call
import okhttp3.CertificatePinner
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody

class ApiException(val status: Int, val code: String, val state: String?, message: String, val currentStatus: String? = null) : Exception(message)

/**
 * The server's TLS certificate chain contains no certificate whose SubjectPublicKeyInfo matches the
 * SPKI pin learned at pairing (NATIVE-002). Not an [ApiException]: there is no trustworthy response
 * body, and the host must stop using this origin until the device is paired again against a QR that
 * carries the new pin.
 */
class ServerPinMismatchException(val hostname: String, message: String, cause: Throwable?) : Exception(message, cause)

/** Validates the HTTPS origin and returns the host OkHttp matches pins against. */
private fun parseServerHost(base: String): String {
    val uri = URI(base)
    require(
        uri.scheme == "https" &&
            uri.host != null &&
            uri.userInfo == null &&
            uri.query == null &&
            uri.fragment == null &&
            (uri.path.isNullOrEmpty() || uri.path == "/")
    ) { "Invalid base URL" }
    val host = uri.host!!.lowercase(Locale.ROOT)
    // OkHttp compares pins against the ASCII host it puts on the wire, so international hosts are punycoded.
    return if (host.all { it.code < 0x80 }) host else IDN.toASCII(host, IDN.USE_STD3_ASCII_RULES)
}

/** A client is bound to one HTTPS origin, one device key, and optionally one pinned server SPKI. */
class ApiClient internal constructor(private val base: String, private val key: KeyPair, private val client: OkHttpClient, private val nowSeconds: () -> Long) {
    constructor(base: String, key: KeyPair) : this(base, key, defaultClient(base, null), { System.currentTimeMillis() / 1000 })

    /** Bind to [base] and require its certificate chain to present the SPKI [spkiPin] (see [normalizeSpkiPin]). */
    constructor(base: String, key: KeyPair, spkiPin: String?) : this(base, key, defaultClient(base, spkiPin), { System.currentTimeMillis() / 1000 })

    /** Validated host of [base]; also the CertificatePinner pattern when the client is pinned. */
    private val host: String = parseServerHost(base)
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

    /**
     * OkHttp reports a pin mismatch as an SSLPeerUnverifiedException, but on a dual-stack host the
     * per-route failures are aggregated into a ConnectException with the TLS failure attached as a
     * suppressed exception, so both the cause chain and the suppressed list are searched.
     */
    private fun pinMismatch(failure: Throwable): Throwable? {
        val pending = ArrayDeque(listOf(failure))
        var seen = 0
        while (pending.isNotEmpty() && seen < 16) {
            val node = pending.removeFirst()
            seen++
            if (node is SSLPeerUnverifiedException) {
                return ServerPinMismatchException(host, "Server certificate does not match the pinned server SPKI for $host", failure)
            }
            node.cause?.let { if (it !== node) pending.add(it) }
            node.suppressed.forEach { pending.add(it) }
        }
        return null
    }

    private fun execute(
        builder: Request.Builder,
        method: String,
        url: String,
        token: String?,
        proof: Boolean,
        httpClient: OkHttpClient = client,
        activeCall: AtomicReference<Call?>? = null,
    ): okhttp3.Response {
        fun send(nonce: String?): okhttp3.Response {
            if (proof) builder.header("DPoP", Dpop.proof(key, method, url, token, nowSeconds() + clockOffsetSeconds, nonce))
            val call = httpClient.newCall(builder.build())
            activeCall?.set(call)
            if (activeCall != null && Thread.currentThread().isInterrupted) call.cancel()
            return try {
                call.execute()
            } catch (failure: IOException) {
                throw (pinMismatch(failure) ?: failure)
            }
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
    private fun executeJson(
        path: String,
        body: JsonElement? = null,
        token: String? = null,
        proof: Boolean = true,
        method: String = if (body == null) "GET" else "POST",
        headers: Map<String, String> = emptyMap(),
        httpClient: OkHttpClient = client,
        activeCall: AtomicReference<Call?>? = null,
        strictJson: Boolean = false,
    ): JsonElement? {
        val upperMethod = method.uppercase()
        val reqBody = when {
            upperMethod == "GET" -> null
            body != null -> body.toString().toRequestBody("application/json".toMediaType())
            upperMethod == "DELETE" -> null
            else -> "".toRequestBody("application/json".toMediaType())
        }
        return executeRequestJson(
            path = path,
            reqBody = reqBody,
            token = token,
            proof = proof,
            method = upperMethod,
            headers = headers,
            httpClient = httpClient,
            activeCall = activeCall,
            strictJson = strictJson,
        )
    }

    private fun executeRequestJson(
        path: String,
        reqBody: RequestBody?,
        token: String?,
        proof: Boolean,
        method: String,
        headers: Map<String, String> = emptyMap(),
        httpClient: OkHttpClient = client,
        activeCall: AtomicReference<Call?>? = null,
        strictJson: Boolean = false,
    ): JsonElement? {
        val url = base.trimEnd('/') + "/api/v1" + path
        val upperMethod = method.uppercase()
        val builder = Request.Builder().url(url)
        builder.method(upperMethod, reqBody)
        if (token != null) builder.header("Authorization", "DPoP $token")
        headers.forEach { (k, v) -> builder.header(k, v) }
        execute(builder, upperMethod, url, token, proof, httpClient, activeCall).use { response ->
            val text = response.body.string()
            val parsed = if (text.isBlank()) {
                null
            } else {
                runCatching { Json.parseToJsonElement(text) }.getOrElse { failure ->
                    if (response.isSuccessful && strictJson) throw failure else null
                }
            }
            if (!response.isSuccessful) {
                val error = (parsed as? JsonObject)?.get("error")?.jsonObject
                throw ApiException(
                    response.code,
                    error?.get("code")?.jsonPrimitive?.contentOrNull ?: "HTTP_${response.code}",
                    error?.get("details")?.jsonObject?.get("state")?.jsonPrimitive?.contentOrNull,
                    error?.get("message")?.jsonPrimitive?.contentOrNull ?: "Request failed (${response.code})",
                    (error?.get("details") as? JsonObject)?.get("currentStatus")?.let { (it as? JsonPrimitive)?.contentOrNull }
                )
            }
            return parsed
        }
    }

    private fun request(
        path: String,
        body: JsonElement? = null,
        token: String? = null,
        proof: Boolean = true,
        method: String = if (body == null) "GET" else "POST",
        headers: Map<String, String> = emptyMap(),
        httpClient: OkHttpClient = client,
        activeCall: AtomicReference<Call?>? = null,
    ): JsonObject = executeJson(path, body, token, proof, method, headers, httpClient, activeCall) as? JsonObject
        ?: JsonObject(emptyMap())

    /** Send an authenticated DPoP API request and return the parsed JSON response element. */
    @JvmOverloads
    fun requestJson(
        path: String,
        body: JsonElement? = null,
        token: String? = null,
        method: String = if (body == null) "GET" else "POST",
        headers: Map<String, String> = emptyMap(),
    ): JsonElement = executeJson(path, body, token, proof = true, method = method, headers = headers, strictJson = true)
        ?: JsonObject(emptyMap())

    /** Send an authenticated DPoP multipart/form-data POST request and return the parsed JSON response. */
    @JvmOverloads
    fun requestMultipartJson(
        path: String,
        body: MultipartBody,
        token: String,
        headers: Map<String, String> = emptyMap(),
    ): JsonElement = executeRequestJson(
        path = path,
        reqBody = body,
        token = token,
        proof = true,
        method = "POST",
        headers = headers,
        strictJson = true,
    ) ?: JsonObject(emptyMap())
    fun enroll(label: String, nonce: String): JsonObject = request("/enrollments", buildJsonObject {
        put("publicJwk", Dpop.jwk(key.public as ECPublicKey)); put("label", label); put("platform", "android"); put("runtimeVersion", "0.1"); put("nonce", nonce)
    }, proof = false)
    fun poll(deviceCode: String): JsonObject = request("/enrollments/poll", buildJsonObject { put("deviceCode", deviceCode) })
    fun refresh(refreshToken: String): JsonObject = request("/auth/refresh", buildJsonObject { put("refreshToken", refreshToken) })
    internal fun refresh(refreshToken: String, activeCall: AtomicReference<Call?>): JsonObject =
        request("/auth/refresh", buildJsonObject { put("refreshToken", refreshToken) }, activeCall = activeCall)
    fun sync(accessToken: String): JsonObject = request("/device/sync", token = accessToken)
    fun ack(accessToken: String, body: JsonObject): JsonObject = request("/device/ack", body, accessToken)

    @JvmOverloads
    fun nextDebugCommand(
        accessToken: String,
        waitSeconds: Int? = null,
    ): DebugCommandEnvelope? = nextDebugCommand(accessToken, waitSeconds, activeCall = null)

    internal fun nextDebugCommand(
        accessToken: String,
        waitSeconds: Int? = null,
        activeCall: AtomicReference<Call?>? = null,
    ): DebugCommandEnvelope? {
        val bounded = waitSeconds?.coerceIn(0, 25)
        val path = if (bounded != null) "/device/debug/next?wait=$bounded" else "/device/debug/next"
        val minReadTimeoutMs = ((bounded ?: 0) + 10L) * 1000L
        val pollClient = if (client.readTimeoutMillis.toLong() >= minReadTimeoutMs) {
            client
        } else {
            client.newBuilder().readTimeout(minReadTimeoutMs, TimeUnit.MILLISECONDS).build()
        }
        val json = try {
            request(path, token = accessToken, httpClient = pollClient, activeCall = activeCall)
        } catch (e: ApiException) {
            if (e.status == 404) return null
            throw e
        }
        return DebugJson.decodeFromJsonElement<DebugCommandEnvelope>(json)
    }

    fun postDebugCommandResult(
        accessToken: String,
        sessionId: String,
        payload: DebugCommandResultPayload,
        activeCall: AtomicReference<Call?>? = null,
    ): DebugResultAcceptedResponse {
        require(
            sessionId.isNotEmpty() &&
                sessionId.length <= 128 &&
                !sessionId.contains("..") &&
                sessionId.matches(Regex("[A-Za-z0-9._-]+"))
        ) { "Invalid sessionId" }
        val body = DebugJson.encodeToJsonElement(payload).jsonObject
        val encodedBytes = body.toString().toByteArray(Charsets.UTF_8)
        if (encodedBytes.size > DebugProtocol.MAX_RESULT_BODY_BYTES) {
            throw ApiException(413, DebugErrorCode.QUOTA, null, "Debug result exceeds 2 MiB limit")
        }
        val json = request("/debug/sessions/$sessionId/results", body = body, token = accessToken, method = "POST", activeCall = activeCall)
        return DebugJson.decodeFromJsonElement<DebugResultAcceptedResponse>(json)
    }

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
                // The jobs route reads the key from the body; the header is sent too so every outbox
                // replay carries Idempotency-Key, as on Apple (protocol/fixtures/outbox-replay).
                request(
                    "/apps/$app/jobs",
                    body = body,
                    token = accessToken,
                    method = "POST",
                    headers = mapOf("Idempotency-Key" to item.idempotencyKey),
                )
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

    companion object {
        /**
         * Factory for the host app. Same client as `ApiClient(base, key)`, plus server SPKI pinning when
         * the pairing record carries a pin: every request to [base]'s host then fails with
         * [ServerPinMismatchException] unless the presented chain matches [spkiPin]. A null or blank pin
         * keeps today's behaviour (platform trust only, HTTPS still required).
         */
        @JvmStatic
        @JvmOverloads
        fun create(base: String, key: KeyPair, spkiPin: String? = null): ApiClient =
            ApiClient(base, key, defaultClient(base, spkiPin), { System.currentTimeMillis() / 1000 })

        /**
         * [client] reconfigured with OkHttp's `CertificatePinner` for [base]'s host. Returned unchanged
         * when [spkiPin] is null or blank, so a caller that configured its own client (timeouts, proxy,
         * test trust manager) keeps everything else it set. Redirects are never re-enabled here.
         */
        @JvmStatic
        @JvmOverloads
        fun pinnedClient(base: String, spkiPin: String?, client: OkHttpClient = defaultClient(base, null)): OkHttpClient {
            val pin = normalizeSpkiPin(spkiPin) ?: return client
            return client.newBuilder()
                .certificatePinner(CertificatePinner.Builder().add(parseServerHost(base), pin).build())
                .build()
        }

        /**
         * Normalise a server SPKI pin to the `sha256/<base64>` form OkHttp requires. Accepts the pin as it
         * travels in the pairing QR `spki=` field (unpadded base64url of the SHA-256 of the leaf's
         * SubjectPublicKeyInfo, see internal/pairing/qr.go), padded standard base64, an optional `sha256:`
         * or `sha256/` prefix, and 64 hex digits - the same inputs Apple's `CertificateSPKI.digest(fromPin:)`
         * takes. Null or blank input means "no pin" and returns null; anything that is not 32 bytes throws.
         */
        @JvmStatic
        fun normalizeSpkiPin(raw: String?): String? {
            var value = raw?.trim()?.takeIf { it.isNotEmpty() } ?: return null
            for (prefix in listOf("sha256:", "sha256/")) {
                if (value.length > prefix.length && value.substring(0, prefix.length).equals(prefix, ignoreCase = true)) {
                    value = value.substring(prefix.length).trim()
                }
            }
            val bytes = decodeHex32(value) ?: decodeBase64Variants(value)
                ?: throw IllegalArgumentException("SPKI pin must be the base64, base64url, or hex SHA-256 of the server's SubjectPublicKeyInfo")
            require(bytes.size == 32) { "SPKI pin must be 32 bytes (SHA-256 of the server's SubjectPublicKeyInfo)" }
            return "sha256/" + Base64.getEncoder().encodeToString(bytes)
        }

        private fun decodeHex32(value: String): ByteArray? {
            if (value.length != 64 || !value.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }) return null
            return ByteArray(32) { value.substring(it * 2, it * 2 + 2).toInt(16).toByte() }
        }

        private fun decodeBase64Variants(value: String): ByteArray? {
            val unpadded = value.trimEnd('=')
            return runCatching { Base64.getUrlDecoder().decode(unpadded) }.getOrNull()
                ?: runCatching { Base64.getDecoder().decode(unpadded) }.getOrNull()
        }

        private fun defaultClient(base: String, spkiPin: String?): OkHttpClient = pinnedClient(
            base,
            spkiPin,
            OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build(),
        )
    }
}
