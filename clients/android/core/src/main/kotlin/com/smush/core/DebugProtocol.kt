package com.smush.core

import java.security.MessageDigest
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

@OptIn(ExperimentalSerializationApi::class)
internal val DebugJson = Json {
    ignoreUnknownKeys = true
    encodeDefaults = true
    explicitNulls = false
    coerceInputValues = true
}

/** Canonical protocol error codes shared with the server and Apple host. */
object DebugErrorCode {
    const val UNAVAILABLE = "UNAVAILABLE"
    const val DENIED = "DENIED"
    const val OFFLINE = "OFFLINE"
    const val QUOTA = "QUOTA"
    const val TIMEOUT = "TIMEOUT"
    const val INVALID_ARGUMENT = "INVALID_ARGUMENT"
    const val CONFLICT = "CONFLICT"
    const val STALE_REVISION = "STALE_REVISION"
    const val INCOMPATIBLE = "INCOMPATIBLE"
    const val INTERNAL = "INTERNAL"
    const val UNAUTHENTICATED = "UNAUTHENTICATED"
    const val FORBIDDEN = "FORBIDDEN"
    const val NOT_FOUND = "NOT_FOUND"
    const val CANCELLED = "CANCELLED"
}

@Serializable
data class DebugError(
    val code: String,
    val message: String,
    val retryable: Boolean = false,
    val details: JsonObject? = null,
)

class DebugCommandException(
    val code: String,
    override val message: String,
    val retryable: Boolean = false,
) : Exception(message)

@Serializable
data class DebugCommandEnvelope(
    val id: String,
    val sessionId: String,
    val kind: String,
    val args: JsonObject = JsonObject(emptyMap()),
    val appId: String? = null,
)

@Serializable
data class DebugCommandResultPayload(
    val commandId: String,
    val ok: Boolean,
    val result: JsonElement? = null,
    val error: DebugError? = null,
) {
    companion object {
        fun success(commandId: String, result: JsonElement = JsonObject(emptyMap())) =
            DebugCommandResultPayload(commandId = commandId, ok = true, result = result, error = null)

        fun failure(commandId: String, error: DebugError) =
            DebugCommandResultPayload(commandId = commandId, ok = false, result = null, error = error)
    }
}

@Serializable
data class DebugResultAcceptedResponse(
    val accepted: Boolean,
)

@Serializable
data class DebugSnapshotElement(
    val ref: String,
    val nodeId: String,
    val type: String,
    val role: String,
    val label: String,
    val text: String? = null,
    val value: JsonElement? = null,
    val state: String? = null,
    val testId: String? = null,
)

@Serializable
data class DebugSnapshotResult(
    val appId: String? = null,
    val instanceId: String,
    val revision: Long,
    val elements: List<DebugSnapshotElement>,
)

data class DebugServerSession(
    val serverUrl: String,
    val serverId: String? = null,
    val deviceId: String? = null,
    val spkiPin: String? = null,
    val accessToken: String,
    val refreshToken: String,
) {
    val isPaired: Boolean
        get() = serverUrl.isNotBlank() && accessToken.isNotBlank() && refreshToken.isNotBlank()
}

interface DebugSessionStore {
    fun load(): DebugServerSession?
    fun updateTokens(accessToken: String, refreshToken: String?)
}

class RenderedScreenshot(
    val pngBytes: ByteArray,
    val width: Int,
    val height: Int,
) {
    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is RenderedScreenshot) return false
        return width == other.width && height == other.height && pngBytes.contentEquals(other.pngBytes)
    }

    override fun hashCode(): Int {
        var result = pngBytes.contentHashCode()
        result = 31 * result + width
        result = 31 * result + height
        return result
    }
}

interface AppScreenshotSource {
    @Throws(DebugCommandException::class)
    fun capture(maxBytes: Int = DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES): RenderedScreenshot
}

data class DebugLogEntry(
    val timestampIso: String,
    val level: String,
    val message: String,
    val appId: String? = null,
)

interface LogSource {
    fun recentLogs(appId: String?, limit: Int): List<DebugLogEntry>
}

interface DebugTarget {
    val appId: String?
    val instanceToken: Any get() = this
    val tree: UiTree?
    fun dispatch(event: UiEvent)
}

data class DebugTargetState(
    val isSafeMode: Boolean,
    val profile: String = "phone",
    val appId: String? = null,
    val target: DebugTarget? = null,
)

fun interface DebugTargetProvider {
    fun current(): DebugTargetState
}

object DebugProtocol {
    val ALLOWLIST: Set<String> = setOf(
        "snapshot", "tap", "input", "scroll", "wait", "screenshot", "inspect", "logs",
    )
    const val MIN_WAIT_MS = 10
    const val DEFAULT_WAIT_MS = 3_000
    const val MAX_WAIT_MS = 10_000
    const val MAX_INPUT_BYTES = 4_096
    const val LOG_LIMIT = 200
    const val MAX_PNG_BYTES = 1_572_864
    const val MAX_ENVELOPE_SAFE_PNG_BYTES = 1_450_000
    const val MAX_RESULT_BODY_BYTES = 2 * 1024 * 1024
    val PNG_MAGIC: ByteArray = byteArrayOf(
        0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
    )

    internal fun sha256Hex(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
}
