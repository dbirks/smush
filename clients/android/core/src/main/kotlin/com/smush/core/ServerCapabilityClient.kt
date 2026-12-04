package com.smush.core

import java.io.IOException
import java.io.InterruptedIOException
import java.net.ConnectException
import java.net.NoRouteToHostException
import java.net.SocketException
import java.net.SocketTimeoutException
import java.net.URLEncoder
import java.net.UnknownHostException
import java.security.KeyPair
import java.util.Locale
import java.util.UUID
import java.util.concurrent.CancellationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody

/**
 * Direct (online) server-backed capability client for methods whose source of truth lives on the
 * paired control plane (`ai.chat`, `backend.request`, `connections.*`, `jobs.*`, `voice.transcribe`).
 */
interface ServerCapabilityClient {
    suspend fun call(
        method: String,
        args: JsonObject,
        appId: String,
        appUuid: String,
        idempotencyKey: String?,
    ): JsonElement

    suspend fun transcribe(
        audio: ByteArray,
        provider: String,
        appUuid: String,
    ): JsonElement {
        throw CapabilityException("UNAVAILABLE", "Transcription is unavailable")
    }
}

/** Authenticated DPoP HTTP implementation of [ServerCapabilityClient] backed by [ApiClient]. */
class ApiServerCapabilityClient private constructor(
    private val directClient: ApiClient?,
    private val directTokenProvider: (() -> String)?,
    private val sessionStore: DebugSessionStore?,
    private val deviceKeyProvider: (() -> KeyPair?)?,
    private val apiFactory: (DebugServerSession, KeyPair) -> ApiClient,
) : ServerCapabilityClient {
    constructor(
        apiClient: ApiClient,
        accessTokenProvider: () -> String,
    ) : this(
        directClient = apiClient,
        directTokenProvider = accessTokenProvider,
        sessionStore = null,
        deviceKeyProvider = null,
        apiFactory = { _, _ -> apiClient },
    )

    constructor(
        sessionStore: DebugSessionStore,
        deviceKeyProvider: () -> KeyPair?,
        apiFactory: (DebugServerSession, KeyPair) -> ApiClient = { session, key ->
            ApiClient.create(session.serverUrl, key, session.spkiPin)
        },
    ) : this(
        directClient = null,
        directTokenProvider = null,
        sessionStore = sessionStore,
        deviceKeyProvider = deviceKeyProvider,
        apiFactory = apiFactory,
    )

    private val clientLock = Any()
    private val refreshLock = Any()
    private var cachedKey: Triple<String, String?, KeyPair>? = null
    private var cachedApiClient: ApiClient? = null

    override suspend fun call(
        method: String,
        args: JsonObject,
        appId: String,
        appUuid: String,
        idempotencyKey: String?,
    ): JsonElement {
        return try {
            val spec = ServerCapabilityProtocol.buildRequestSpec(
                method = method,
                args = args,
                appUuid = appUuid,
                idempotencyKey = idempotencyKey,
            )
            val headers = if (spec.idempotencyKey != null) {
                mapOf("Idempotency-Key" to spec.idempotencyKey)
            } else {
                emptyMap()
            }
            val rawResponse = sendAuthenticated { api, token ->
                api.requestJson(
                    path = spec.pathWithQuery,
                    body = spec.body,
                    token = token,
                    method = spec.method,
                    headers = headers,
                )
            }
            ServerCapabilityProtocol.mapResponse(method, rawResponse)
        } catch (t: Throwable) {
            throw ServerCapabilityProtocol.mapError(t)
        }
    }

    override suspend fun transcribe(
        audio: ByteArray,
        provider: String,
        appUuid: String,
    ): JsonElement {
        return try {
            val normalizedUuid = ServerCapabilityProtocol.normalizeUuid(appUuid)
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid app UUID")
            if (!ServerCapabilityProtocol.isValidProviderAlias(provider)) {
                throw CapabilityException("INVALID_ARGUMENT", "Invalid provider")
            }
            if (audio.size > MAX_TRANSCRIBE_AUDIO_BYTES) {
                throw CapabilityException("QUOTA", "Audio exceeds transcription limit")
            }
            val multipart = MultipartBody.Builder()
                .setType(MultipartBody.FORM)
                .addFormDataPart(
                    "file",
                    "recording.m4a",
                    audio.toRequestBody("audio/mp4".toMediaType()),
                )
                .build()
            val path = "/providers/$provider/transcribe?app=$normalizedUuid"
            val rawResponse = sendAuthenticated { api, token ->
                api.requestMultipartJson(path = path, body = multipart, token = token)
            }
            ServerCapabilityProtocol.mapTranscribeResponse(rawResponse)
        } catch (t: Throwable) {
            throw ServerCapabilityProtocol.mapError(t)
        }
    }

    private inline fun sendAuthenticated(crossinline block: (ApiClient, String) -> JsonElement): JsonElement {
        val direct = directClient
        val tokenProvider = directTokenProvider
        if (direct != null && tokenProvider != null) {
            val token = tokenProvider()
            if (token.isBlank()) throw CapabilityException("DENIED", "Access token is unavailable")
            return block(direct, token)
        }

        val store = sessionStore ?: throw CapabilityException("UNAVAILABLE", "Server session is unavailable")
        val session = store.load()?.takeIf { it.isPaired }
            ?: throw CapabilityException("UNAVAILABLE", "Not paired with a server")
        val key = deviceKeyProvider?.invoke()
            ?: throw CapabilityException("UNAVAILABLE", "Persistent device identity key is unavailable")
        val api = clientFor(session, key)

        return try {
            block(api, session.accessToken)
        } catch (e: ApiException) {
            if (e.status != 401) throw e
            val freshToken = refreshAccessToken(store, api, session.accessToken, session.refreshToken) ?: throw e
            block(api, freshToken)
        }
    }

    companion object {
        const val MAX_TRANSCRIBE_AUDIO_BYTES = 10_485_760
    }

    private fun refreshAccessToken(
        store: DebugSessionStore,
        api: ApiClient,
        failedToken: String,
        fallbackRefreshToken: String,
    ): String? = synchronized(refreshLock) {
        val latest = store.load()
        if (latest != null && latest.isPaired && latest.accessToken != failedToken) {
            return latest.accessToken
        }
        val refreshToken = latest?.refreshToken?.takeIf { it.isNotBlank() } ?: fallbackRefreshToken
        if (refreshToken.isBlank()) return null
        val rotated = api.refresh(refreshToken)
        val newAccess = (rotated["accessToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null
        val newRefresh = (rotated["refreshToken"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        store.updateTokens(newAccess, newRefresh)
        return newAccess
    }

    private fun clientFor(session: DebugServerSession, key: KeyPair): ApiClient = synchronized(clientLock) {
        val cacheKey = Triple(session.serverUrl, session.spkiPin, key)
        val existing = cachedApiClient
        if (existing != null && cachedKey == cacheKey) {
            return existing
        }
        return apiFactory(session, key).also {
            cachedKey = cacheKey
            cachedApiClient = it
        }
    }
}

/** Shared validation, route building, response shaping, and error mapping matching Apple's DPoPServerCapabilityClient. */
internal object ServerCapabilityProtocol {
    val METHODS: Set<String> = setOf(
        "ai.chat",
        "backend.request",
        "connections.list",
        "connections.request",
        "jobs.cancel",
        "jobs.get",
        "jobs.list",
        "jobs.submit",
    )

    data class RequestSpec(
        val method: String,
        val pathWithQuery: String,
        val idempotencyKey: String?,
        val body: JsonElement?,
    )

    private sealed class ParsedArgs {
        class JobsSubmit(val type: String, val input: JsonElement, val idempotencyKey: String) : ParsedArgs()
        class JobsGet(val id: String) : ParsedArgs()
        class JobsList(val state: String?, val limit: Int?, val cursor: String?) : ParsedArgs()
        class JobsCancel(val id: String) : ParsedArgs()
        object ConnectionsList : ParsedArgs()
        class ConnectionsRequest(val alias: String, val forwardBody: JsonObject) : ParsedArgs()
        class AiChat(val provider: String, val forwardBody: JsonObject) : ParsedArgs()
        class BackendRequest(
            val method: String,
            val path: String,
            val body: JsonElement?,
            val idempotencyKey: String?,
        ) : ParsedArgs()
    }

    private val UUID_ANY_CASE = Regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
    private val UUID_LOWERCASE = Regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
    private val JOB_TYPE = Regex("^[a-z][a-z0-9_.:-]{0,63}$")
    private val IDEMPOTENCY_KEY = Regex("^[A-Za-z0-9_-]{8,64}$")
    private val ALIAS_PATTERN = Regex("^[a-z][a-z0-9-]{0,63}$")
    private val CONNECTION_PATH = Regex("^/[A-Za-z0-9._~%:@+/]{0,512}$")
    private val BACKEND_PATH = Regex("^/[A-Za-z0-9._~%:@+/]{0,256}$")
    private val QUERY_KEY = Regex("^[A-Za-z0-9_.-]{1,64}$")

    private val ALLOWED_HTTP_METHODS = setOf("GET", "POST", "PUT", "PATCH", "DELETE")
    private val ALLOWED_JOB_STATES = setOf("queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked")
    private val ALLOWED_CHAT_ROLES = setOf("system", "user", "assistant")
    private val ALLOWED_FINISH_REASONS = setOf("stop", "length", "content_filter", "error")
    private val REGISTRY_ERROR_CODES = setOf(
        "INVALID_ARGUMENT", "INCOMPATIBLE", "DENIED", "UNAVAILABLE", "OFFLINE",
        "QUOTA", "TIMEOUT", "NOT_FOUND", "CONFLICT", "CANCELLED", "INTERNAL",
    )

    fun isValidProviderAlias(value: String?): Boolean =
        value != null && matchesFullRegex(value, ALIAS_PATTERN)

    fun mapTranscribeResponse(raw: JsonElement): JsonObject {
        val obj = raw as? JsonObject
            ?: throw CapabilityException("INTERNAL", "Malformed server response for voice.transcribe")
        val text = obj.stringValue("text")?.takeIf { it.length <= 262_144 }
            ?: throw CapabilityException("INTERNAL", "Malformed server response for voice.transcribe")
        val durationMs = (obj["durationMs"] as? JsonPrimitive)?.takeIf { !it.isString }?.longOrNull
            ?.takeIf { it >= 0L }
        val language = obj.stringValue("language")?.takeIf { it.length <= 35 }
        return buildJsonObject {
            put("text", text)
            if (durationMs != null) put("durationMs", durationMs)
            if (language != null) put("language", language)
        }
    }

    fun normalizeUuid(value: String?): String? {
        if (value.isNullOrEmpty()) return null
        if (!matchesFullRegex(value, UUID_ANY_CASE)) return null
        return value.lowercase(Locale.ROOT)
    }

    fun validateArgs(method: String, args: JsonObject) {
        parseArgs(method, args)
    }

    fun resolvedIdempotencyKey(method: String, args: JsonObject, explicit: String?): String? = when (method) {
        "jobs.submit" -> explicit?.takeIf { it.isNotEmpty() } ?: args.stringValue("idempotencyKey")
        "backend.request" -> {
            val fromArgs = args.stringValue("idempotencyKey")?.takeIf { it.isNotEmpty() }
            if (fromArgs != null) fromArgs
            else if (!explicit.isNullOrEmpty()) explicit
            else {
                val httpMethod = args.stringValue("method") ?: "POST"
                if (httpMethod == "GET") null else UUID.randomUUID().toString().lowercase(Locale.ROOT)
            }
        }
        "jobs.cancel", "connections.request", "ai.chat" ->
            explicit?.takeIf { it.isNotEmpty() } ?: UUID.randomUUID().toString().lowercase(Locale.ROOT)
        else -> null
    }

    fun buildRequestSpec(
        method: String,
        args: JsonObject,
        appUuid: String,
        idempotencyKey: String?,
    ): RequestSpec {
        val app = normalizeUuid(appUuid)
            ?: throw CapabilityException("INVALID_ARGUMENT", "Missing or invalid appUuid")
        return when (val parsed = parseArgs(method, args)) {
            is ParsedArgs.JobsSubmit -> {
                val effectiveKey = idempotencyKey?.takeIf { it.isNotEmpty() } ?: parsed.idempotencyKey
                val body = buildJsonObject {
                    put("type", parsed.type)
                    put("payload", parsed.input)
                    put("idempotencyKey", parsed.idempotencyKey)
                }
                RequestSpec(
                    method = "POST",
                    pathWithQuery = "/apps/$app/jobs",
                    idempotencyKey = effectiveKey,
                    body = body,
                )
            }
            is ParsedArgs.JobsGet -> RequestSpec(
                method = "GET",
                pathWithQuery = "/jobs/${parsed.id}?app=$app",
                idempotencyKey = null,
                body = null,
            )
            is ParsedArgs.JobsList -> {
                val queryParts = buildList {
                    parsed.state?.let { add("state=${encodeQuery(it)}") }
                    parsed.limit?.let { add("limit=$it") }
                    parsed.cursor?.let { add("cursor=${encodeQuery(it)}") }
                }
                val suffix = if (queryParts.isEmpty()) "" else "?" + queryParts.joinToString("&")
                RequestSpec(
                    method = "GET",
                    pathWithQuery = "/apps/$app/jobs$suffix",
                    idempotencyKey = null,
                    body = null,
                )
            }
            is ParsedArgs.JobsCancel -> {
                val effectiveKey = idempotencyKey?.takeIf { it.isNotEmpty() }
                    ?: UUID.randomUUID().toString().lowercase(Locale.ROOT)
                RequestSpec(
                    method = "POST",
                    pathWithQuery = "/jobs/${parsed.id}/cancel?app=$app",
                    idempotencyKey = effectiveKey,
                    body = null,
                )
            }
            ParsedArgs.ConnectionsList -> RequestSpec(
                method = "GET",
                pathWithQuery = "/apps/$app/connections",
                idempotencyKey = null,
                body = null,
            )
            is ParsedArgs.ConnectionsRequest -> {
                val effectiveKey = idempotencyKey?.takeIf { it.isNotEmpty() }
                    ?: UUID.randomUUID().toString().lowercase(Locale.ROOT)
                RequestSpec(
                    method = "POST",
                    pathWithQuery = "/apps/$app/connections/${parsed.alias}/request",
                    idempotencyKey = effectiveKey,
                    body = parsed.forwardBody,
                )
            }
            is ParsedArgs.AiChat -> {
                val effectiveKey = idempotencyKey?.takeIf { it.isNotEmpty() }
                    ?: UUID.randomUUID().toString().lowercase(Locale.ROOT)
                RequestSpec(
                    method = "POST",
                    pathWithQuery = "/providers/${parsed.provider}/chat?app=$app",
                    idempotencyKey = effectiveKey,
                    body = parsed.forwardBody,
                )
            }
            is ParsedArgs.BackendRequest -> {
                val effectiveKey = when {
                    parsed.idempotencyKey != null -> parsed.idempotencyKey
                    !idempotencyKey.isNullOrEmpty() -> idempotencyKey
                    parsed.method != "GET" -> UUID.randomUUID().toString().lowercase(Locale.ROOT)
                    else -> null
                }
                RequestSpec(
                    method = parsed.method,
                    pathWithQuery = "/apps/$app/backend${parsed.path}",
                    idempotencyKey = effectiveKey,
                    body = if (parsed.method != "GET") parsed.body else null,
                )
            }
        }
    }

    fun mapResponse(method: String, raw: JsonElement): JsonElement = when (method) {
        "jobs.submit" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.submit")
            val id = obj.stringValue("id") ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.submit")
            val rawState = obj.stringValue("state") ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.submit")
            val duplicate = (obj["duplicate"] as? JsonPrimitive)?.booleanOrNull
            buildJsonObject {
                put("id", id)
                put("state", mapJobState(rawState))
                if (duplicate != null) put("duplicate", duplicate)
            }
        }
        "jobs.get" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.get")
            mapJobRecord(obj)
        }
        "jobs.list" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.list")
            val rawItems = when {
                obj["items"] is JsonArray -> (obj["items"] as JsonArray)
                obj["jobs"] is JsonArray -> (obj["jobs"] as JsonArray)
                obj["items"] == JsonNull || (obj["items"] == null && obj["jobs"] == null) -> JsonArray(emptyList())
                else -> throw CapabilityException("INTERNAL", "Malformed jobs list in server response")
            }
            val mappedJobs = rawItems.map { item ->
                val jobObj = item as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed job item in server response")
                mapJobRecord(jobObj)
            }
            val nextCursor = obj.stringValue("nextCursor")?.takeIf { it.isNotEmpty() }
            buildJsonObject {
                put("jobs", JsonArray(mappedJobs))
                if (nextCursor != null) put("nextCursor", nextCursor)
            }
        }
        "jobs.cancel" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.cancel")
            val id = obj.stringValue("id") ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.cancel")
            val rawState = obj.stringValue("state") ?: throw CapabilityException("INTERNAL", "Malformed server response for jobs.cancel")
            buildJsonObject {
                put("id", id)
                put("state", mapJobState(rawState))
            }
        }
        "connections.list" -> {
            val rawItems: List<JsonElement> = when {
                (raw as? JsonObject)?.get("items") is JsonArray -> ((raw as JsonObject)["items"] as JsonArray)
                (raw as? JsonObject)?.get("items") == JsonNull -> emptyList()
                raw is JsonArray -> raw
                else -> throw CapabilityException("INTERNAL", "Malformed server response for connections.list")
            }
            buildJsonArray {
                for (item in rawItems) {
                    val obj = item as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed connection entry in server response")
                    val alias = obj.stringValue("alias") ?: throw CapabilityException("INTERNAL", "Malformed connection entry in server response")
                    val methods = obj["methods"] as? JsonArray ?: throw CapabilityException("INTERNAL", "Malformed connection entry in server response")
                    val pathPrefixes = obj["pathPrefixes"] as? JsonArray ?: throw CapabilityException("INTERNAL", "Malformed connection entry in server response")
                    add(buildJsonObject {
                        put("alias", alias)
                        put("methods", methods)
                        put("pathPrefixes", pathPrefixes)
                    })
                }
            }
        }
        "connections.request" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for connections.request")
            val status = obj.intValue("status") ?: throw CapabilityException("INTERNAL", "Malformed server response for connections.request")
            val headers = obj["headers"] as? JsonObject ?: JsonObject(emptyMap())
            val truncated = (obj["truncated"] as? JsonPrimitive)?.booleanOrNull ?: false
            val body = obj["body"]
            val bodyText = obj.stringValue("bodyText")
            buildJsonObject {
                put("status", status)
                put("headers", headers)
                put("truncated", truncated)
                if (body != null && body != JsonNull) {
                    put("body", body)
                } else if (body == JsonNull && bodyText == null) {
                    put("body", JsonNull)
                }
                if (bodyText != null) {
                    put("bodyText", bodyText)
                }
            }
        }
        "ai.chat" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for ai.chat")
            val content = obj.stringValue("content") ?: throw CapabilityException("INTERNAL", "Malformed server response for ai.chat")
            val model = obj.stringValue("model") ?: throw CapabilityException("INTERNAL", "Malformed server response for ai.chat")
            val finishReason = obj.stringValue("finishReason") ?: throw CapabilityException("INTERNAL", "Malformed server response for ai.chat")
            val normalizedFinish = if (finishReason in ALLOWED_FINISH_REASONS) finishReason else "stop"
            buildJsonObject {
                put("content", content)
                put("model", model)
                put("finishReason", normalizedFinish)
            }
        }
        "backend.request" -> {
            val obj = raw as? JsonObject ?: throw CapabilityException("INTERNAL", "Malformed server response for backend.request")
            val status = obj.intValue("status") ?: throw CapabilityException("INTERNAL", "Malformed server response for backend.request")
            val headers = obj["headers"] as? JsonObject ?: JsonObject(emptyMap())
            val body = obj["body"] ?: JsonNull
            buildJsonObject {
                put("status", status)
                put("headers", headers)
                put("body", body)
            }
        }
        else -> throw CapabilityException("UNAVAILABLE", "Unsupported server capability method: $method")
    }

    fun mapError(error: Throwable): CapabilityException = when (error) {
        is CapabilityException -> error
        is CancellationException, is InterruptedException ->
            CapabilityException("CANCELLED", error.message ?: "Request cancelled")
        is ApiException -> mapHttpError(error.status, error.code, error.message ?: "HTTP ${error.status}")
        is ServerPinMismatchException ->
            CapabilityException("UNAVAILABLE", error.message ?: "Untrusted server certificate")
        is SocketTimeoutException ->
            CapabilityException("TIMEOUT", error.message ?: "Request timed out")
        is InterruptedIOException -> {
            val msg = error.message ?: "Request interrupted"
            val code = if (msg.contains("cancel", ignoreCase = true)) "CANCELLED" else "TIMEOUT"
            CapabilityException(code, msg)
        }
        is UnknownHostException, is ConnectException, is NoRouteToHostException, is SocketException ->
            CapabilityException("OFFLINE", error.message ?: "Network unavailable")
        is IOException -> {
            val msg = error.message ?: "Network error"
            val code = if (msg.contains("cancel", ignoreCase = true)) "CANCELLED" else "OFFLINE"
            CapabilityException(code, msg)
        }
        is IllegalArgumentException -> {
            val msg = error.message ?: "Request error"
            if (msg.contains("clock", ignoreCase = true)) CapabilityException("UNAVAILABLE", msg)
            else CapabilityException("INTERNAL", msg)
        }
        else -> CapabilityException("INTERNAL", error.message ?: "Internal error")
    }

    private fun mapHttpError(statusCode: Int, rawCode: String, message: String): CapabilityException = when (statusCode) {
        401, 403 -> CapabilityException("DENIED", message)
        404 -> CapabilityException("NOT_FOUND", message)
        409 -> CapabilityException("CONFLICT", message)
        413, 429 -> CapabilityException("QUOTA", message)
        400 -> CapabilityException("INVALID_ARGUMENT", message)
        422 -> CapabilityException(if (rawCode == "INCOMPATIBLE") "INCOMPATIBLE" else "INVALID_ARGUMENT", message)
        408 -> CapabilityException("TIMEOUT", message)
        in 500..599 -> when (rawCode) {
            "TIMEOUT", "UNAVAILABLE", "OFFLINE" -> CapabilityException(rawCode, message)
            else -> CapabilityException("INTERNAL", message)
        }
        else -> if (rawCode in REGISTRY_ERROR_CODES) CapabilityException(rawCode, message)
        else CapabilityException("INTERNAL", message)
    }

    private fun mapJobRecord(obj: JsonObject): JsonObject {
        val id = obj.stringValue("id") ?: throw CapabilityException("INTERNAL", "Malformed job record in server response")
        val type = obj.stringValue("type") ?: throw CapabilityException("INTERNAL", "Malformed job record in server response")
        val rawState = obj.stringValue("state") ?: throw CapabilityException("INTERNAL", "Malformed job record in server response")
        val createdAt = obj.stringValue("createdAt") ?: throw CapabilityException("INTERNAL", "Malformed job record in server response")
        val updatedAt = obj.stringValue("updatedAt") ?: throw CapabilityException("INTERNAL", "Malformed job record in server response")
        val attempts = (obj.intValue("attempts") ?: obj.intValue("attempt") ?: 0).coerceAtLeast(0)
        val nextAttemptAt = obj.stringValue("nextAttemptAt")?.takeIf { it.isNotEmpty() }
        val errorMessage = when (val err = obj["error"]) {
            is JsonPrimitive -> if (err.isString && err.content.isNotEmpty()) err.content.take(2048) else null
            is JsonObject -> {
                val code = err.stringValue("code")
                val msg = err.stringValue("message")
                val combined = when {
                    code != null && msg != null -> "$code: $msg"
                    else -> msg ?: code
                }
                combined?.takeIf { it.isNotEmpty() }?.take(2048)
            }
            else -> null
        }
        return buildJsonObject {
            put("id", id)
            put("type", type)
            put("state", mapJobState(rawState))
            put("attempts", attempts)
            put("createdAt", createdAt)
            put("updatedAt", updatedAt)
            if (nextAttemptAt != null) put("nextAttemptAt", nextAttemptAt)
            if (errorMessage != null) put("error", errorMessage)
        }
    }

    private fun mapJobState(rawState: String): String = when (rawState) {
        "queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked" -> rawState
        "cancel_requested" -> "running"
        "unknown_outcome" -> "failed"
        else -> "failed"
    }

    private fun parseArgs(method: String, args: JsonObject): ParsedArgs = when (method) {
        "jobs.submit" -> {
            rejectUnexpected(args, setOf("type", "input", "idempotencyKey"), "Unexpected argument in jobs.submit")
            val jobType = args.stringValue("type")?.takeIf { matchesFullRegex(it, JOB_TYPE) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "jobs.submit requires valid 'type'")
            val jobInput = args["input"]
                ?: throw CapabilityException("INVALID_ARGUMENT", "jobs.submit requires 'input'")
            val idemKey = args.stringValue("idempotencyKey")?.takeIf { matchesFullRegex(it, IDEMPOTENCY_KEY) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "jobs.submit requires valid 'idempotencyKey'")
            ParsedArgs.JobsSubmit(jobType, jobInput, idemKey)
        }
        "jobs.get" -> {
            rejectUnexpected(args, setOf("id"), "jobs.get requires valid UUID 'id'")
            val jobId = args.stringValue("id")?.takeIf { matchesFullRegex(it, UUID_LOWERCASE) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "jobs.get requires valid UUID 'id'")
            ParsedArgs.JobsGet(jobId)
        }
        "jobs.list" -> {
            rejectUnexpected(args, setOf("state", "limit", "cursor"), "Unexpected argument in jobs.list")
            val state = args["state"]?.takeUnless { it is JsonNull }?.let { raw ->
                val s = (raw as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (s == null || s !in ALLOWED_JOB_STATES) {
                    throw CapabilityException("INVALID_ARGUMENT", "Invalid job state filter")
                }
                s
            }
            val limit = args["limit"]?.takeUnless { it is JsonNull }?.let { raw ->
                val n = (raw as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull
                if (n == null || n !in 1..200) {
                    throw CapabilityException("INVALID_ARGUMENT", "jobs.list limit must be an integer in 1..200")
                }
                n
            }
            val cursor = args["cursor"]?.takeUnless { it is JsonNull }?.let { raw ->
                val c = (raw as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (c == null || c.length > 256) {
                    throw CapabilityException("INVALID_ARGUMENT", "jobs.list cursor must be a string <= 256 chars")
                }
                c
            }
            ParsedArgs.JobsList(state, limit, cursor)
        }
        "jobs.cancel" -> {
            rejectUnexpected(args, setOf("id"), "jobs.cancel requires valid UUID 'id'")
            val jobId = args.stringValue("id")?.takeIf { matchesFullRegex(it, UUID_LOWERCASE) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "jobs.cancel requires valid UUID 'id'")
            ParsedArgs.JobsCancel(jobId)
        }
        "connections.list" -> {
            if (args.isNotEmpty()) {
                throw CapabilityException("INVALID_ARGUMENT", "connections.list takes no arguments")
            }
            ParsedArgs.ConnectionsList
        }
        "connections.request" -> {
            rejectUnexpected(args, setOf("alias", "method", "path", "query", "body"), "Unexpected argument in connections.request")
            val alias = args.stringValue("alias")?.takeIf { matchesFullRegex(it, ALIAS_PATTERN) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "connections.request requires valid 'alias'")
            val httpMethod = args.stringValue("method")?.takeIf { it in ALLOWED_HTTP_METHODS }
                ?: throw CapabilityException("INVALID_ARGUMENT", "connections.request requires valid 'method'")
            val reqPath = args.stringValue("path")?.takeIf {
                it.length <= 512 && !it.contains("..") && matchesFullRegex(it, CONNECTION_PATH)
            } ?: throw CapabilityException("INVALID_ARGUMENT", "connections.request requires valid 'path'")

            val queryObj = args["query"]?.takeUnless { it is JsonNull }?.let { raw ->
                val obj = raw as? JsonObject
                if (obj == null || obj.size > 32) {
                    throw CapabilityException("INVALID_ARGUMENT", "connections.request 'query' must be an object with at most 32 keys")
                }
                for ((qKey, qVal) in obj) {
                    val qStr = (qVal as? JsonPrimitive)?.takeIf { it.isString }?.content
                    if (!matchesFullRegex(qKey, QUERY_KEY) || qStr == null || qStr.length > 1024) {
                        throw CapabilityException("INVALID_ARGUMENT", "Invalid query parameter '$qKey' in connections.request")
                    }
                }
                obj
            }
            val forwardBody = buildJsonObject {
                put("method", httpMethod)
                put("path", reqPath)
                if (queryObj != null) put("query", queryObj)
                args["body"]?.let { put("body", it) }
            }
            ParsedArgs.ConnectionsRequest(alias, forwardBody)
        }
        "ai.chat" -> {
            rejectUnexpected(args, setOf("provider", "messages", "maxTokens"), "Unexpected argument in ai.chat")
            val provider = args["provider"]?.takeUnless { it is JsonNull }?.let { raw ->
                val p = (raw as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (p == null || !matchesFullRegex(p, ALIAS_PATTERN)) {
                    throw CapabilityException("INVALID_ARGUMENT", "ai.chat 'provider' is invalid")
                }
                p
            } ?: "default"

            val messages = args["messages"] as? JsonArray
            if (messages == null || messages.size !in 1..50) {
                throw CapabilityException("INVALID_ARGUMENT", "ai.chat requires 1..50 messages")
            }
            val allowedMsgKeys = setOf("role", "content")
            for (msg in messages) {
                val msgObj = msg as? JsonObject
                    ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid message entry in ai.chat")
                if ((msgObj.keys - allowedMsgKeys).isNotEmpty()) {
                    throw CapabilityException("INVALID_ARGUMENT", "Invalid message entry in ai.chat")
                }
                val role = msgObj.stringValue("role")
                val content = msgObj.stringValue("content")
                if (role == null || role !in ALLOWED_CHAT_ROLES || content == null || content.length !in 1..16384) {
                    throw CapabilityException("INVALID_ARGUMENT", "Invalid message entry in ai.chat")
                }
            }
            val maxTokens = args["maxTokens"]?.takeUnless { it is JsonNull }?.let { raw ->
                val n = (raw as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull
                if (n == null || n !in 1..4096) {
                    throw CapabilityException("INVALID_ARGUMENT", "ai.chat maxTokens must be an integer in 1..4096")
                }
                n
            }
            val forwardBody = buildJsonObject {
                put("messages", messages)
                if (maxTokens != null) put("maxTokens", maxTokens)
            }
            ParsedArgs.AiChat(provider, forwardBody)
        }
        "backend.request" -> {
            rejectUnexpected(args, setOf("method", "path", "body", "idempotencyKey"), "Unexpected argument in backend.request")
            val httpMethod = args.stringValue("method")?.takeIf { it in ALLOWED_HTTP_METHODS }
                ?: throw CapabilityException("INVALID_ARGUMENT", "backend.request requires valid 'method'")
            val subPath = args.stringValue("path")?.takeIf {
                it.length <= 256 && !it.contains("..") && matchesFullRegex(it, BACKEND_PATH)
            } ?: throw CapabilityException("INVALID_ARGUMENT", "backend.request requires valid 'path'")
            val argIdemKey = args["idempotencyKey"]?.takeUnless { it is JsonNull }?.let { raw ->
                val k = (raw as? JsonPrimitive)?.takeIf { it.isString }?.content
                if (k == null || !matchesFullRegex(k, IDEMPOTENCY_KEY)) {
                    throw CapabilityException("INVALID_ARGUMENT", "backend.request 'idempotencyKey' is invalid")
                }
                k
            }
            ParsedArgs.BackendRequest(httpMethod, subPath, args["body"], argIdemKey)
        }
        else -> throw CapabilityException("UNAVAILABLE", "Unsupported server capability method: $method")
    }

    private fun rejectUnexpected(args: JsonObject, allowed: Set<String>, message: String) {
        if ((args.keys - allowed).isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", message)
        }
    }

    private fun matchesFullRegex(value: String, pattern: Regex): Boolean {
        if (value.contains('\n') || value.contains('\r') || value.contains('\u0000')) return false
        return pattern.matches(value)
    }

    private fun encodeQuery(value: String): String =
        URLEncoder.encode(value, Charsets.UTF_8.name()).replace("+", "%20")

    private fun JsonObject.stringValue(key: String): String? =
        (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content

    private fun JsonObject.intValue(key: String): Int? =
        (this[key] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull
}
