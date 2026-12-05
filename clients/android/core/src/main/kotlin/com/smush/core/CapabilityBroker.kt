package com.smush.core

import java.io.ByteArrayOutputStream
import java.nio.channels.Channels
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.Path
import java.nio.file.StandardOpenOption
import java.nio.file.attribute.BasicFileAttributes
import java.nio.file.attribute.FileTime
import java.security.MessageDigest
import java.security.SecureRandom
import java.time.Instant
import java.util.UUID
import java.util.concurrent.CancellationException
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ExecutionException
import kotlin.coroutines.Continuation
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine
import kotlinx.serialization.json.*

class CapabilityException(val code: String, message: String = code) : Exception(message)

/** One `storage.transaction` operation (`op` is `set` or `delete`; `value` is canonical JSON text). */
data class StorageOp(val op: String, val key: String, val value: String? = null)

/** One page of `storage.keys` results; `cursor` is only present when more keys remain. */
data class StoragePage(val keys: List<String>, val truncated: Boolean, val cursor: String? = null)

interface KeyValueStorage {
    fun get(key: String): String?
    fun set(key: String, value: String)
    fun delete(key: String)

    /** Keys matching `prefix`, sorted, after `cursor`, at most `limit` (protocol/capabilities/storage.json). */
    fun keys(prefix: String? = null, limit: Int = 1000, cursor: String? = null): StoragePage =
        throw CapabilityException("UNAVAILABLE", "storage.keys is not supported by this storage backend")

    /**
     * Apply `ops` atomically: either every operation is durable or none is. Transaction-capable
     * backends override this; the default replays an undo log, which is atomic against single
     * failures but cannot survive process death.
     */
    fun transaction(ops: List<StorageOp>) = applyStorageTransaction(this, ops)
}

/**
 * Atomicity emulation for key/value backends without a transaction primitive: capture the prior
 * value of every touched key, apply in order, and restore the captured values if any op fails.
 */
fun applyStorageTransaction(storage: KeyValueStorage, ops: List<StorageOp>) {
    val undo = ops.map { it.key to storage.get(it.key) }
    try {
        for (op in ops) applyStorageOp(storage, op)
    } catch (failure: Exception) {
        for ((key, previous) in undo.asReversed()) if (previous == null) storage.delete(key) else storage.set(key, previous)
        throw failure
    }
}

private fun applyStorageOp(storage: KeyValueStorage, op: StorageOp) {
    when (op.op) {
        "set" -> storage.set(op.key, op.value ?: throw CapabilityException("INVALID_ARGUMENT", "storage set requires a value"))
        "delete" -> storage.delete(op.key)
        else -> throw CapabilityException("INVALID_ARGUMENT", "unsupported storage op '${op.op}'")
    }
}

/**
 * Guest capability dispatch for exactly one app install (K-01, K-03). Results follow the canonical
 * contracts in `protocol/capabilities` exactly; methods with no registry record and missing grants
 * fail closed (UNAVAILABLE and DENIED respectively, per AC-27).
 *
 * `config` answers `config.get` from the host's per-install cache (CFG-01); it is read on every call
 * so a sync that lands while the app runs takes effect on the next read, and the default serves the
 * empty result, exactly like an install that never received a config.
 */
class CapabilityBroker(
    private val storage: KeyValueStorage,
    private val grants: Set<String>,
    private val deviceInfo: () -> JsonElement,
    private val haptic: (String) -> Boolean = { false },
    private val log: (String, String, JsonElement?) -> Unit = { _, _, _ -> },
    private val outbox: OutboxBridge? = null,
    private val config: () -> JsonElement = { DeviceConfig.EMPTY_RESULT },
    private val files: AppFileStorage? = null,
    private val collections: AppCollectionStorage? = null,
    private val serverClient: ServerCapabilityClient? = null,
    private val appId: String = "",
    private val appUuid: String? = null,
    private val hostUI: CapabilityHostUI? = null,
    private val nowProvider: () -> Long = System::currentTimeMillis,
    private val notificationTimes: MutableList<Long> = mutableListOf(),
    private val toastTimes: MutableList<Long> = mutableListOf(),
    private val voiceRoot: Path? = null,
    private val notificationLimiter: NotificationRateLimiter = InMemoryNotificationRateLimiter(notificationTimes),
) {
    fun call(method: String, args: JsonObject): JsonElement {
        // AC-27 refusal order: (a) no registry record -> UNAVAILABLE, (b) registered but the grant is
        // not held -> DENIED, (c) registered and permitted but not implemented on this host ->
        // UNAVAILABLE, (d) otherwise dispatch. A missing grant is never reported as UNAVAILABLE.
        if (!CapabilityRegistry.isRegistered(method)) {
            throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available")
        }
        val grant = CapabilityRegistry.grantFor(method)
        if (grant != null && method !in grants && grant !in grants) {
            throw CapabilityException("DENIED", "Capability '$method' requires grant '$grant'")
        }
        if (method !in SUPPORTED) throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available on this host")
        return when {
            method.startsWith("files.") -> (files ?: throw CapabilityException("UNAVAILABLE", "files are unavailable")).call(method, args)
            method.startsWith("outbox.") -> (outbox ?: throw CapabilityException("UNAVAILABLE", "outbox is unavailable")).call(method, args)
            method.startsWith("db.") -> dbResult(method, args)
            method in ServerCapabilityProtocol.METHODS -> serverResult(method, args)
            method == "capabilities.describe" -> capabilitiesDescribeResult(args)
            method == "capabilities.status" -> capabilitiesStatusResult(args)
            method == "permissions.status" || method == "permissions.request" -> permissionsResult(method, args)
            method == "notifications.permission" -> notificationsPermissionResult(args)
            method == "notifications.request" -> notificationsRequestResult(args)
            method == "ui.toast" -> uiToastResult(args)
            method == "ui.alert" -> uiAlertResult(args)
            method == "navigation.push" || method == "navigation.replace" -> navigationPushOrReplaceResult(method, args)
            method == "navigation.pop" -> navigationPopResult(args)
            method == "navigation.openApp" -> navigationOpenAppResult(args)
            method == "apps.listInstalled" -> appsListInstalledResult(args)
            method == "voice.dictate" -> voiceDictateResult(args)
            method == "voice.record" -> voiceRecordResult(args)
            method == "voice.transcribe" -> voiceTranscribeResult(args)
            method.startsWith("log.") -> logResult(method, args)
            method == "device.info" -> deviceInfoResult()
            method == "device.capabilities" -> deviceCapabilitiesResult()
            method == "config.get" -> configResult(args)
            method == "haptics.play" -> hapticsResult(args)
            method == "storage.keys" -> storageKeysResult(args).toJson()
            method == "storage.transaction" -> storageTransactionResult(args)
            else -> storageResult(method, args)
        }
    }

    // ---- db (K-03) ----

    /**
     * `db.*` dispatch after the grant check: a null port keeps the AC-27 UNAVAILABLE answer for a
     * granted-but-unwired surface, port exceptions keep their registry codes, and every result is
     * validated against the registry output schema before it reaches the guest.
     */
    private fun dbResult(method: String, args: JsonObject): JsonElement {
        val port = collections ?: throw CapabilityException("UNAVAILABLE", "db collections are not available on this host")
        val produced = try {
            when (method) {
                "db.collections" -> {
                    rejectUnexpected(args, emptySet())
                    port.collections()
                }
                "db.createCollection" -> {
                    rejectUnexpected(args, setOf("name", "fields", "primaryKey"))
                    val primaryKey = args["primaryKey"]?.let { element ->
                        DbArgs.name((element as? JsonPrimitive)?.takeIf { it.isString }?.content, "primaryKey")
                    }
                    port.createCollection(DbArgs.name(args.stringValue("name"), "collection name"), DbArgs.fields(args["fields"]), primaryKey)
                }
                "db.query" -> {
                    rejectUnexpected(args, setOf("collection", "where", "orderBy", "limit", "cursor"))
                    port.query(
                        DbArgs.name(args.stringValue("collection"), "collection name"),
                        args["where"]?.let { DbArgs.where(it) } ?: emptyList(),
                        args["orderBy"]?.let { DbArgs.orderBy(it) } ?: emptyList(),
                        DbArgs.limit(args["limit"]),
                        DbArgs.cursor(args["cursor"]),
                    )
                }
                "db.insert" -> {
                    rejectUnexpected(args, setOf("collection", "record"))
                    port.insert(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.record(args["record"], "record"))
                }
                "db.update" -> {
                    rejectUnexpected(args, setOf("collection", "id", "patch"))
                    port.update(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.id(args.stringValue("id")), DbArgs.record(args["patch"], "patch"))
                }
                "db.delete" -> {
                    rejectUnexpected(args, setOf("collection", "id"))
                    port.delete(DbArgs.name(args.stringValue("collection"), "collection name"), DbArgs.id(args.stringValue("id")))
                }
                "db.transaction" -> {
                    rejectUnexpected(args, setOf("ops"))
                    port.transaction(DbArgs.ops(args["ops"]))
                }
                else -> throw CapabilityException("UNAVAILABLE", "Capability method '$method' is not available on this host")
            }
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "db operation failed")
        }
        return when (method) {
            "db.collections" -> DbResults.collections(produced)
            "db.createCollection" -> DbResults.createCollection(produced)
            "db.query" -> DbResults.query(produced)
            "db.insert" -> DbResults.insert(produced)
            "db.update" -> DbResults.update(produced)
            "db.delete" -> DbResults.delete(produced)
            else -> DbResults.transaction(produced)
        }
    }

    // ---- server capabilities ----

    private fun resolveAppUuid(): String? {
        val candidate = if (appUuid != null) appUuid else appId
        return ServerCapabilityProtocol.normalizeUuid(candidate)
    }

    private fun serverResult(method: String, args: JsonObject): JsonElement {
        val client = serverClient
            ?: throw CapabilityException("UNAVAILABLE", "Server capability client is unavailable for $method")
        ServerCapabilityProtocol.validateArgs(method, args)
        val resolvedUuid = resolveAppUuid()
            ?: throw CapabilityException("UNAVAILABLE", "App server UUID is unavailable for $method")
        val idempotencyKey = ServerCapabilityProtocol.resolvedIdempotencyKey(method, args, explicit = null)
        return try {
            runSuspend {
                client.call(method, args, appId, resolvedUuid, idempotencyKey)
            }
        } catch (t: Throwable) {
            throw ServerCapabilityProtocol.mapError(t)
        }
    }

    private fun <T> runSuspend(block: suspend () -> T): T {
        val future = CompletableFuture<T>()
        block.startCoroutine(object : Continuation<T> {
            override val context: CoroutineContext get() = EmptyCoroutineContext
            override fun resumeWith(result: Result<T>) {
                result.fold(
                    onSuccess = { future.complete(it) },
                    onFailure = { future.completeExceptionally(it) },
                )
            }
        })
        return try {
            future.get()
        } catch (e: ExecutionException) {
            throw (e.cause ?: e)
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
            throw CapabilityException("CANCELLED", "Request cancelled")
        }
    }

    private fun rejectUnexpected(args: JsonObject, allowed: Set<String>) {
        for (unknown in args.keys - allowed) {
            throw CapabilityException("INVALID_ARGUMENT", "unexpected argument '$unknown'")
        }
    }

    // ---- capabilities (SDK-04: availability is evaluated by the trusted host) ----

    private fun capabilitiesDescribeResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("method"))
        val filter = capabilitiesMethodArg(args, allowNamespace = true)
        val matched = if (CAPABILITY_NAMESPACE.matches(filter)) {
            CAPABILITY_INFO.filter { row -> row["id"]!!.jsonPrimitive.content == filter || row["id"]!!.jsonPrimitive.content.startsWith("$filter.") }
        } else CAPABILITY_INFO.filter { row -> row["id"]!!.jsonPrimitive.content == filter }
        if (matched.isEmpty()) throw CapabilityException("NOT_FOUND", "capability '$filter' is not in the registry")
        return buildJsonObject { put("methods", JsonArray(matched)) }
    }

    private fun capabilitiesStatusResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("method"))
        val method = capabilitiesMethodArg(args, allowNamespace = false)
        val entry = CapabilityRegistry.entryFor(method)
            ?: throw CapabilityException("NOT_FOUND", "Unknown capability method: $method")
        val supported = method in SUPPORTED
        val granted = entry.grant == null || entry.grant in grants || method in grants
        val configured = if (!supported) false else when {
            method.startsWith("db.") -> collections != null
            method.startsWith("files.") -> files != null
            method.startsWith("outbox.") -> outbox != null
            method == "voice.transcribe" -> serverClient != null && resolveAppUuid() != null && hostUI != null
            method in ServerCapabilityProtocol.METHODS -> serverClient != null && resolveAppUuid() != null
            method.startsWith("navigation.") -> hostUI != null && hostUI.supportsNavigation
            method in HOST_UI_BACKED_METHODS -> hostUI != null
            else -> true
        }
        val online = true
        val available = supported && granted && configured && online
        return buildJsonObject {
            put("supported", supported)
            put("configured", configured)
            put("granted", granted)
            put("online", online)
            put("available", available)
            if (!available) {
                val reason = when {
                    !supported -> "not_supported"
                    !granted -> "not_granted"
                    !configured -> "not_configured"
                    else -> "offline"
                }
                put("reason", reason)
            }
        }
    }

    private fun capabilitiesMethodArg(args: JsonObject, allowNamespace: Boolean): String {
        val method = (args["method"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?: throw CapabilityException("INVALID_ARGUMENT", "method must be a string")
        val pattern = if (allowNamespace) CAPABILITY_NAMESPACE_OR_METHOD else CAPABILITY_METHOD_ID
        if (!pattern.matches(method) || method.length > 64) {
            throw CapabilityException("INVALID_ARGUMENT", "invalid capability method '$method'")
        }
        return method
    }

    // ---- permissions and notifications (K-01, K-02) ----

    private fun osPermissionKind(capability: String): String? = when (capability) {
        "notifications", "notifications.request", "notifications.permission" -> "notifications"
        "microphone", "voice", "voice.record", "voice.dictate" -> "microphone"
        else -> null
    }

    private fun permissionsResult(method: String, args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("capability"))
        val capability = args.stringValue("capability")
            ?.takeIf { it.length <= MAX_CAPABILITY_NAME_CHARS && CAPABILITY_NAMESPACE_OR_METHOD.matches(it) }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Missing or invalid capability")

        if (method == "permissions.request" && (capability == "permissions" || capability.startsWith("permissions."))) {
            throw CapabilityException("DENIED", "Cannot request permissions capability")
        }

        val osKind = osPermissionKind(capability)
        if (osKind != null) {
            val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for $method")
            val state = if (method == "permissions.request") {
                try {
                    runSuspend { ui.requestPermission(osKind) }
                } catch (e: CapabilityException) {
                    throw e
                } catch (_: CancellationException) {
                    throw CapabilityException("CANCELLED", "Permission request cancelled")
                } catch (_: Exception) {
                    throw CapabilityException("INTERNAL", "Unable to request permission")
                }
            } else {
                try {
                    ui.permissionStatus(osKind)
                } catch (e: CapabilityException) {
                    throw e
                } catch (_: Exception) {
                    throw CapabilityException("INTERNAL", "Unable to read permission status")
                }
            }
            if (state !in VALID_PERMISSION_STATES) {
                throw CapabilityException("INTERNAL", "Invalid permission state '$state'")
            }
            return buildJsonObject {
                put("capability", capability)
                put("state", state)
            }
        }

        if (capability == "permissions" || capability.startsWith("permissions.")) {
            if (capability != "permissions" && !CapabilityRegistry.isRegistered(capability)) {
                throw CapabilityException("NOT_FOUND", "Unknown capability '$capability'")
            }
            val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for $method")
            @Suppress("UNUSED_VARIABLE") val configured = ui
            return buildJsonObject {
                put("capability", capability)
                put("state", "denied")
            }
        }

        val entry = CapabilityRegistry.entryFor(capability)
        val granted = when {
            entry != null -> entry.grant == null || entry.grant in grants || capability in grants
            capability in KNOWN_REGISTRY_GRANTS -> capability in grants
            else -> throw CapabilityException("NOT_FOUND", "Unknown capability '$capability'")
        }
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for $method")
        @Suppress("UNUSED_VARIABLE") val configured = ui
        return buildJsonObject {
            put("capability", capability)
            put("state", if (granted) "granted" else "denied")
        }
    }

    private fun resolveNotificationPermission(ui: CapabilityHostUI): String {
        val current = try {
            ui.permissionStatus("notifications")
        } catch (e: CapabilityException) {
            throw e
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "Unable to read notification permission")
        }
        val resolved = if (current == "prompt") {
            try {
                runSuspend { ui.requestPermission("notifications") }
            } catch (e: CapabilityException) {
                throw e
            } catch (_: CancellationException) {
                throw CapabilityException("CANCELLED", "Notification permission cancelled")
            } catch (_: Exception) {
                throw CapabilityException("INTERNAL", "Unable to request notification permission")
            }
        } else {
            current
        }
        if (resolved !in VALID_PERMISSION_STATES) {
            throw CapabilityException("INTERNAL", "Invalid permission state '$resolved'")
        }
        return resolved
    }

    private fun notificationsPermissionResult(args: JsonObject): JsonObject {
        if (args.isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "notifications.permission takes no arguments")
        }
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Notifications are unavailable")
        val status = resolveNotificationPermission(ui)
        return buildJsonObject { put("status", status) }
    }

    private fun notificationsRequestResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("title", "body", "at"))
        val title = args.stringValue("title")
            ?.takeIf { it.isNotEmpty() && it.toByteArray(Charsets.UTF_8).size <= MAX_NOTIFICATION_TITLE_BYTES }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid notification title")
        val body = args.stringValue("body")
            ?.takeIf { it.isNotEmpty() && it.toByteArray(Charsets.UTF_8).size <= MAX_NOTIFICATION_BODY_BYTES }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid notification body")

        val nowMs = nowProvider()
        var scheduledMs = nowMs
        var scheduledAtArg: Long? = null
        if ("at" in args) {
            val at = args.stringValue("at")
                ?.takeIf { it.length <= MAX_NOTIFICATION_AT_CHARS && NOTIFICATION_AT_PATTERN.matches(it) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid notification time")
            val parsed = runCatching { Instant.parse(at).toEpochMilli() }.getOrNull()
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid notification time")
            if (parsed <= nowMs) {
                throw CapabilityException("INVALID_ARGUMENT", "Notification time must be in the future")
            }
            scheduledMs = parsed
            scheduledAtArg = parsed
        }

        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Notifications are unavailable")
        val permission = resolveNotificationPermission(ui)
        if (permission == "denied") {
            throw CapabilityException("DENIED", "Notification permission denied")
        }
        if (permission != "granted") {
            throw CapabilityException("UNAVAILABLE", "Notifications are unavailable")
        }

        val currentMs = nowProvider()
        val rateToken = notificationLimiter.tryAcquire(
            appId = appId,
            nowMs = currentMs,
            windowMs = NOTIFICATION_RATE_WINDOW_MS,
            maxCount = MAX_NOTIFICATIONS_PER_HOUR,
        ) ?: throw CapabilityException("QUOTA", "Notification rate limit exceeded")
        try {
            runSuspend { ui.postNotification(appId, title, body, scheduledAtArg) }
        } catch (e: CapabilityException) {
            notificationLimiter.release(appId, rateToken)
            throw e
        } catch (_: Exception) {
            notificationLimiter.release(appId, rateToken)
            throw CapabilityException("INTERNAL", "Unable to schedule notification")
        }
        val id = UUID.randomUUID().toString().lowercase()
        val scheduledAt = Instant.ofEpochMilli(scheduledMs).toString()
        return buildJsonObject {
            put("id", id)
            put("scheduledAt", scheduledAt)
        }
    }

    // ---- host UI: toast, alert, navigation, installed apps (K-01) ----

    private inline fun <T> runHostUiCall(fallbackMessage: String, crossinline block: suspend () -> T): T = try {
        runSuspend { block() }
    } catch (e: CapabilityException) {
        throw e
    } catch (_: CancellationException) {
        throw CapabilityException("CANCELLED", "Request cancelled")
    } catch (_: Exception) {
        throw CapabilityException("INTERNAL", fallbackMessage)
    }

    private fun uiToastResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("message", "kind"))
        val message = args.stringValue("message")
            ?.takeIf { it.isNotEmpty() && it.length <= MAX_TOAST_MESSAGE_BYTES && it.toByteArray(Charsets.UTF_8).size <= MAX_TOAST_MESSAGE_BYTES }
            ?: throw CapabilityException("INVALID_ARGUMENT", "ui.toast requires a message of 1..$MAX_TOAST_MESSAGE_BYTES bytes")
        val kind = if ("kind" in args) {
            args.stringValue("kind")?.takeIf { it in TOAST_KINDS }
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid toast kind")
        } else {
            null
        }
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for ui.toast")
        val nowMs = nowProvider()
        synchronized(toastTimes) {
            toastTimes.removeAll { nowMs - it >= TOAST_RATE_WINDOW_MS }
            if (toastTimes.size >= MAX_TOASTS_PER_MINUTE) {
                throw CapabilityException("QUOTA", "Toast rate limit exceeded")
            }
        }
        runHostUiCall("Unable to show toast") { ui.showToast(appId, message, kind) }
        synchronized(toastTimes) {
            toastTimes.add(nowMs)
        }
        return buildJsonObject { put("shown", true) }
    }

    private fun uiAlertResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("title", "message", "buttons"))
        val title = args.stringValue("title")
            ?.takeIf { it.isNotEmpty() && it.length <= MAX_ALERT_TITLE_CHARS }
            ?: throw CapabilityException("INVALID_ARGUMENT", "ui.alert requires a title of 1..$MAX_ALERT_TITLE_CHARS characters")
        val message = if ("message" in args) {
            args.stringValue("message")?.takeIf { it.length <= MAX_ALERT_MESSAGE_CHARS }
                ?: throw CapabilityException("INVALID_ARGUMENT", "ui.alert message must be a string up to $MAX_ALERT_MESSAGE_CHARS characters")
        } else {
            null
        }
        val buttons = if ("buttons" in args) {
            val rawButtons = args["buttons"] as? JsonArray
                ?: throw CapabilityException("INVALID_ARGUMENT", "ui.alert buttons must contain 1..$MAX_ALERT_BUTTONS labels")
            if (rawButtons.size !in 1..MAX_ALERT_BUTTONS) {
                throw CapabilityException("INVALID_ARGUMENT", "ui.alert buttons must contain 1..$MAX_ALERT_BUTTONS labels")
            }
            rawButtons.map { item ->
                (item as? JsonPrimitive)?.takeIf { it.isString }?.content
                    ?.takeIf { it.isNotEmpty() && it.length <= MAX_ALERT_BUTTON_CHARS }
                    ?: throw CapabilityException("INVALID_ARGUMENT", "Each ui.alert button label must be 1..$MAX_ALERT_BUTTON_CHARS characters")
            }
        } else {
            listOf("OK")
        }

        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for ui.alert")
        val chosenIndex = runHostUiCall("Unable to show alert") { ui.showAlert(appId, title, message, buttons) }
        if (chosenIndex == null || chosenIndex == -1) {
            return buildJsonObject {
                put("index", -1)
                put("dismissed", true)
            }
        }
        if (chosenIndex !in buttons.indices) {
            throw CapabilityException("INTERNAL", "Invalid alert button index $chosenIndex")
        }
        return buildJsonObject {
            put("index", chosenIndex)
            put("label", buttons[chosenIndex])
            put("dismissed", false)
        }
    }

    private fun navigationPushOrReplaceResult(method: String, args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("screen", "params"))
        val screen = args.stringValue("screen")
            ?.takeIf { it.isNotEmpty() && it.length <= MAX_NAVIGATION_SCREEN_CHARS && NAVIGATION_SCREEN_PATTERN.matches(it) }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid or missing navigation screen")
        val params = if ("params" in args) parseNavigationParams(args["params"]) else null
        val ui = hostUI?.takeIf { it.supportsNavigation }
            ?: throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable for $method")
        val action = if (method == "navigation.push") NavigationAction.Push(screen, params) else NavigationAction.Replace(screen, params)
        val result = runHostUiCall("Unable to navigate") { ui.navigate(appId, action) }
        if ((result.keys - setOf("screen", "depth")).isNotEmpty()) {
            throw CapabilityException("INTERNAL", "Invalid navigation result")
        }
        val outScreen = result.stringValue("screen")
            ?.takeIf { it.length <= MAX_NAVIGATION_SCREEN_CHARS && NAVIGATION_SCREEN_PATTERN.matches(it) }
            ?: throw CapabilityException("INTERNAL", "Invalid navigation screen in result")
        val depth = (result["depth"] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull
            ?.takeIf { it in 1..MAX_NAVIGATION_DEPTH }
            ?: throw CapabilityException("INTERNAL", "Invalid navigation depth in result")
        return buildJsonObject {
            put("screen", outScreen)
            put("depth", depth)
        }
    }

    private fun navigationPopResult(args: JsonObject): JsonObject {
        if (args.isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "navigation.pop takes no arguments")
        }
        val ui = hostUI?.takeIf { it.supportsNavigation }
            ?: throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable for navigation.pop")
        val result = runHostUiCall("Unable to navigate") { ui.navigate(appId, NavigationAction.Pop) }
        if ((result.keys - setOf("canPop", "screen")).isNotEmpty()) {
            throw CapabilityException("INTERNAL", "Invalid navigation.pop result")
        }
        val canPop = (result["canPop"] as? JsonPrimitive)?.booleanOrNull
            ?: throw CapabilityException("INTERNAL", "Invalid navigation.pop canPop flag")
        val outScreen = if ("screen" in result) {
            result.stringValue("screen")
                ?.takeIf { it.length <= MAX_NAVIGATION_SCREEN_CHARS && NAVIGATION_SCREEN_PATTERN.matches(it) }
                ?: throw CapabilityException("INTERNAL", "Invalid navigation.pop screen")
        } else {
            null
        }
        return buildJsonObject {
            put("canPop", canPop)
            if (outScreen != null) put("screen", outScreen)
        }
    }

    private fun navigationOpenAppResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("appId", "screen", "params"))
        val targetAppId = args.stringValue("appId")
            ?.takeIf { it.isNotEmpty() && it.length <= MAX_APP_ID_CHARS && APP_ID_PATTERN.matches(it) }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid or missing target appId")
        val screen = if ("screen" in args) {
            args.stringValue("screen")
                ?.takeIf { it.isNotEmpty() && it.length <= MAX_NAVIGATION_SCREEN_CHARS && NAVIGATION_SCREEN_PATTERN.matches(it) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid navigation screen")
        } else {
            null
        }
        val params = if ("params" in args) parseNavigationParams(args["params"]) else null
        val ui = hostUI?.takeIf { it.supportsNavigation }
            ?: throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable for navigation.openApp")
        runHostUiCall("Unable to open app") { ui.openApp(appId, targetAppId, screen, params) }
        return buildJsonObject { put("opened", true) }
    }

    // ---- voice (V-01) ----

    private fun voiceDictateResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("mode", "prompt", "maxSeconds"))
        if ("mode" in args) {
            val mode = args.stringValue("mode")
            if (mode == null || mode !in VOICE_MODES) {
                throw CapabilityException("INVALID_ARGUMENT", "Invalid dictation mode")
            }
        }
        val prompt = if ("prompt" in args) {
            args.stringValue("prompt")
                ?.takeIf { it.isNotEmpty() && it.codePointCount(0, it.length) <= MAX_DICTATE_PROMPT_CHARS }
                ?: throw CapabilityException("INVALID_ARGUMENT", "Dictation prompt must be 1..$MAX_DICTATE_PROMPT_CHARS characters")
        } else {
            null
        }
        val maxSeconds = parseVoiceMaxSeconds(args, "Dictation duration must be 1..$MAX_VOICE_SECONDS seconds")
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.dictate")
        val dictated = runHostUiCall("Unable to dictate") { ui.dictate(appId, prompt, maxSeconds) }
            ?: return buildJsonObject {
                put("cancelled", true)
                put("source", "native")
            }
        val bounded = truncateCodePoints(dictated, MAX_DICTATE_TEXT_CHARS)
        return buildJsonObject {
            put("cancelled", false)
            put("text", bounded)
            put("source", "native")
        }
    }

    private fun voiceRecordResult(args: JsonObject): JsonObject {
        rejectUnexpected(args, setOf("maxSeconds"))
        val maxSeconds = parseVoiceMaxSeconds(args, "Invalid recording duration")
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.record")
        val (anchor, dir) = voiceDirectory("voice.record")
        try {
            Files.createDirectories(dir)
            rejectSymbolicComponents(anchor, dir)
        } catch (e: CapabilityException) {
            throw e
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "Unable to prepare voice storage")
        }

        val jvmFiles = (files as? JvmFileStorage)?.takeIf { it.matchesVoiceDir(dir) }
        val budgetLock = jvmFiles?.quotaLock ?: VoiceStorageTracker.lockFor(dir)
        val appQuotaBytes = jvmFiles?.quotaMaxBytes ?: DEFAULT_APP_QUOTA_BYTES
        val appUsedBytes: () -> Long = if (jvmFiles != null) {
            { jvmFiles.appUsedBytes() }
        } else {
            { VoiceStorageTracker.usedBytes(dir) }
        }

        val handle: String
        val destination: Path
        val allowedMaxBytes: Long
        synchronized(budgetLock) {
            rejectSymbolicComponents(anchor, dir)
            VoiceStorageTracker.pruneRetention(
                voiceDir = dir,
                nowMs = nowProvider(),
                maxKeep = MAX_VOICE_RECORDINGS_PER_APP - 1,
                maxAgeMs = MAX_VOICE_AGE_MS,
            )
            val remaining = appQuotaBytes - appUsedBytes()
            if (remaining < MIN_VOICE_RECORDING_BYTES) {
                throw CapabilityException("QUOTA", "App storage quota exceeded")
            }
            allowedMaxBytes = minOf(MAX_VOICE_BYTES, remaining)
            handle = generateVoiceHandle()
            destination = dir.resolve("$handle.m4a")
            rejectSymbolicComponents(anchor, destination)
            VoiceStorageTracker.reserve(dir, destination, allowedMaxBytes)
        }

        var committed = false
        try {
            val result = runHostUiCall("Unable to record audio") {
                ui.record(appId, destination, maxSeconds, allowedMaxBytes)
            }
            if (result.cancelled) {
                return buildJsonObject { put("cancelled", true) }
            }
            rejectSymbolicComponents(anchor, destination)
            if (!Files.isRegularFile(destination, LinkOption.NOFOLLOW_LINKS)) {
                throw CapabilityException("INTERNAL", "Recording file was not created")
            }
            val bytes = Files.size(destination)
            if (bytes > allowedMaxBytes || bytes > MAX_VOICE_BYTES) {
                throw CapabilityException("QUOTA", "Recording exceeds size limit")
            }
            val recordedAtMs = nowProvider()
            val osMtimeMs = Files.getLastModifiedTime(destination, LinkOption.NOFOLLOW_LINKS).toMillis()
            if (kotlin.math.abs(osMtimeMs - recordedAtMs) > 1000L) {
                Files.setLastModifiedTime(destination, FileTime.fromMillis(recordedAtMs))
            }
            synchronized(budgetLock) {
                VoiceStorageTracker.release(dir, destination)
                if (appUsedBytes() > appQuotaBytes) {
                    runCatching { Files.deleteIfExists(destination) }
                    throw CapabilityException("QUOTA", "App storage quota exceeded")
                }
            }
            committed = true
            val durationMs = result.durationMs.coerceIn(0, MAX_VOICE_DURATION_MS)
            return buildJsonObject {
                put("cancelled", false)
                put("handle", handle)
                put("durationMs", durationMs)
                put("bytes", bytes)
            }
        } finally {
            if (!committed) {
                synchronized(budgetLock) {
                    VoiceStorageTracker.release(dir, destination)
                    runCatching { Files.deleteIfExists(destination) }
                }
            }
        }
    }

    private fun voiceTranscribeResult(args: JsonObject): JsonElement {
        rejectUnexpected(args, setOf("handle", "provider"))
        val handle = args.stringValue("handle")?.takeIf { matchesFullRegex(it, VOICE_HANDLE_PATTERN) }
            ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid recording handle")
        val provider = if ("provider" in args) {
            args.stringValue("provider")?.takeIf { matchesFullRegex(it, VOICE_PROVIDER_PATTERN) }
                ?: throw CapabilityException("INVALID_ARGUMENT", "Invalid provider")
        } else {
            "default"
        }
        val client = serverClient
            ?: throw CapabilityException("UNAVAILABLE", "Server capability client is unavailable for voice.transcribe")
        if (hostUI == null) {
            throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.transcribe")
        }
        val resolvedUuid = resolveAppUuid()
            ?: throw CapabilityException("UNAVAILABLE", "App server UUID is unavailable for voice.transcribe")
        val (anchor, dir) = voiceDirectory("voice.transcribe")
        val file = dir.resolve("$handle.m4a")
        val audio = readVoiceFile(anchor, file)
        return try {
            runSuspend { client.transcribe(audio, provider, resolvedUuid) }
        } catch (t: Throwable) {
            throw ServerCapabilityProtocol.mapError(t)
        }
    }

    private fun parseVoiceMaxSeconds(args: JsonObject, errorMessage: String): Int {
        if ("maxSeconds" !in args) return MAX_VOICE_SECONDS
        val raw = args["maxSeconds"] as? JsonPrimitive ?: throw CapabilityException("INVALID_ARGUMENT", errorMessage)
        if (raw.isString) throw CapabilityException("INVALID_ARGUMENT", errorMessage)
        val seconds = raw.intOrNull ?: throw CapabilityException("INVALID_ARGUMENT", errorMessage)
        if (seconds !in 1..MAX_VOICE_SECONDS) throw CapabilityException("INVALID_ARGUMENT", errorMessage)
        return seconds
    }

    private fun voiceDirectory(method: String): Pair<Path, Path> {
        if (appId.isBlank()) {
            throw CapabilityException("UNAVAILABLE", "App identity is unavailable for $method")
        }
        val root = voiceRoot ?: throw CapabilityException("UNAVAILABLE", "Voice storage is unavailable for $method")
        val anchor = root.toAbsolutePath().normalize()
        val hashedAppId = MessageDigest.getInstance("SHA-256")
            .digest(appId.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }
        val dir = anchor.resolve("apps").resolve(hashedAppId).resolve("voice")
        rejectSymbolicComponents(anchor, dir)
        return anchor to dir
    }

    private fun rejectSymbolicComponents(anchor: Path, target: Path) {
        val absolute = target.toAbsolutePath().normalize()
        if (!absolute.startsWith(anchor)) {
            throw CapabilityException("DENIED", "Voice path outside sandbox")
        }
        var current = anchor
        for (part in anchor.relativize(absolute)) {
            if (part.toString().isEmpty()) continue
            current = current.resolve(part)
            if (Files.isSymbolicLink(current)) {
                throw CapabilityException("DENIED", "Symbolic link in voice path")
            }
        }
    }

    private fun readVoiceFile(anchor: Path, file: Path): ByteArray {
        rejectSymbolicComponents(anchor, file)
        if (!Files.exists(file, LinkOption.NOFOLLOW_LINKS) || !Files.isRegularFile(file, LinkOption.NOFOLLOW_LINKS)) {
            throw CapabilityException("NOT_FOUND", "Recording not found")
        }
        val attrs = Files.readAttributes(file, BasicFileAttributes::class.java, LinkOption.NOFOLLOW_LINKS)
        if (!attrs.isRegularFile) {
            throw CapabilityException("NOT_FOUND", "Recording not found")
        }
        if (attrs.size() > MAX_VOICE_BYTES) {
            throw CapabilityException("QUOTA", "Recording exceeds size limit")
        }
        val output = ByteArrayOutputStream()
        val buffer = ByteArray(8192)
        Files.newByteChannel(file, StandardOpenOption.READ, LinkOption.NOFOLLOW_LINKS).use { channel ->
            rejectSymbolicComponents(anchor, file)
            val input = Channels.newInputStream(channel)
            while (true) {
                val count = input.read(buffer)
                if (count < 0) break
                if (output.size().toLong() + count > MAX_VOICE_BYTES) {
                    throw CapabilityException("QUOTA", "Recording exceeds size limit")
                }
                output.write(buffer, 0, count)
            }
        }
        return output.toByteArray()
    }

    private fun generateVoiceHandle(): String = buildString(VOICE_HANDLE_LENGTH) {
        repeat(VOICE_HANDLE_LENGTH) {
            append(HANDLE_ALPHABET[voiceRandom.nextInt(HANDLE_ALPHABET.length)])
        }
    }

    private fun matchesFullRegex(value: String, pattern: Regex): Boolean {
        if (value.contains('\n') || value.contains('\r') || value.contains('\u0000')) return false
        return pattern.matches(value)
    }

    private fun truncateCodePoints(value: String, maxCodePoints: Int): String {
        if (value.codePointCount(0, value.length) <= maxCodePoints) return value
        return value.substring(0, value.offsetByCodePoints(0, maxCodePoints))
    }

    private fun appsListInstalledResult(args: JsonObject): JsonArray {
        if (args.isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "apps.listInstalled takes no arguments")
        }
        val ui = hostUI ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for apps.listInstalled")
        val apps = runHostUiCall("Unable to list installed apps") { ui.listInstalledApps() }
        val items = apps.asSequence()
            .filter { it.generation >= 1 && it.appId.length <= MAX_APP_ID_CHARS && APP_ID_PATTERN.matches(it.appId) }
            .take(MAX_INSTALLED_APPS)
            .map { app ->
                val name = app.name.trim().ifEmpty { app.appId }.take(MAX_APP_NAME_CHARS)
                val icon = app.icon?.takeIf { it.length in 1..MAX_APP_ICON_CHARS && APP_ICON_PATTERN.matches(it) }
                buildJsonObject {
                    put("appId", app.appId)
                    put("name", name)
                    put("generation", app.generation)
                    if (icon != null) put("icon", icon)
                }
            }
            .toList()
        return JsonArray(items)
    }

    private fun parseNavigationParams(raw: JsonElement?): JsonObject {
        val obj = raw as? JsonObject
            ?: throw CapabilityException("INVALID_ARGUMENT", "Navigation params must be an object with at most $MAX_NAVIGATION_PARAMS_KEYS keys")
        if (obj.size > MAX_NAVIGATION_PARAMS_KEYS) {
            throw CapabilityException("INVALID_ARGUMENT", "Navigation params must be an object with at most $MAX_NAVIGATION_PARAMS_KEYS keys")
        }
        for ((key, value) in obj) {
            if (key.length > MAX_NAVIGATION_PARAM_KEY_CHARS || !isValidNavigationJsonValue(value, 0)) {
                throw CapabilityException("INVALID_ARGUMENT", "Invalid navigation param '$key'")
            }
        }
        return obj
    }

    private fun isValidNavigationJsonValue(value: JsonElement, depth: Int): Boolean {
        if (depth > MAX_NAVIGATION_PARAM_DEPTH) return false
        return when (value) {
            is JsonNull -> true
            is JsonPrimitive -> when {
                value.isString -> value.content.length <= MAX_NAVIGATION_PARAM_STRING_CHARS
                value.booleanOrNull != null -> true
                value.doubleOrNull?.isFinite() == true -> true
                else -> false
            }
            is JsonArray -> value.size <= MAX_NAVIGATION_PARAM_ARRAY_ITEMS &&
                value.all { isValidNavigationJsonValue(it, depth + 1) }
            is JsonObject -> value.size <= MAX_NAVIGATION_PARAM_OBJECT_KEYS &&
                value.entries.all { (k, v) ->
                    k.length <= MAX_NAVIGATION_PARAM_NESTED_KEY_CHARS && isValidNavigationJsonValue(v, depth + 1)
                }
        }
    }

    // ---- log ----

    private fun logResult(method: String, args: JsonObject): JsonElement {
        val message = args.stringValue("message") ?: throw CapabilityException("INVALID_ARGUMENT", "log message must be a string")
        if (message.isEmpty() || message.length > MAX_LOG_MESSAGE_CHARS) {
            throw CapabilityException("INVALID_ARGUMENT", "log message must be 1..$MAX_LOG_MESSAGE_CHARS characters")
        }
        log(method.substringAfter("log."), message, args["data"])
        return buildJsonObject { put("accepted", true) }
    }

    // ---- device ----

    private fun deviceInfoResult(): JsonObject {
        val produced = deviceInfo() as? JsonObject ?: throw CapabilityException("INTERNAL", "device.info did not produce an object")
        val info = buildJsonObject {
            for (field in DEVICE_INFO_FIELDS) {
                val value = produced.stringValue(field) ?: throw CapabilityException("INTERNAL", "device.info is missing '$field'")
                if (!value.matchesField(field)) throw CapabilityException("INTERNAL", "device.info field '$field' violates its contract")
                put(field, value)
            }
        }
        return info
    }

    private fun deviceCapabilitiesResult(): JsonObject {
        val info = deviceInfoResult()
        return buildJsonObject {
            put("targets", JsonArray(listOf(JsonPrimitive(info.getValue("platform").jsonPrimitive.content))))
            put("protocolVersion", PROTOCOL_VERSION)
            put("runtimeVersion", info.getValue("runtimeVersion"))
            put("sdkVersion", info.getValue("sdkVersion"))
        }
    }

    // ---- config ----

    /** Cached per-install config for the calling app only (CFG-01); the registry input is empty. */
    private fun configResult(args: JsonObject): JsonObject {
        if (args.isNotEmpty()) {
            throw CapabilityException("INVALID_ARGUMENT", "config.get takes no arguments, got ${args.keys}")
        }
        val produced = try {
            config()
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            throw CapabilityException("INTERNAL", "cached configuration is unreadable")
        }
        return DeviceConfig.result(produced)
            ?: throw CapabilityException("INTERNAL", "cached configuration violates its contract")
    }

    // ---- haptics ----

    private fun hapticsResult(args: JsonObject): JsonElement {
        val pattern = args.stringValue("pattern") ?: throw CapabilityException("INVALID_ARGUMENT", "haptics pattern must be a string")
        if (pattern !in HAPTIC_PATTERNS) throw CapabilityException("INVALID_ARGUMENT", "unsupported haptic pattern '$pattern'")
        val played = try {
            haptic(pattern)
        } catch (denied: CapabilityException) {
            throw denied
        } catch (_: Exception) {
            false
        }
        return buildJsonObject {
            put("played", played)
            if (!played) put("simulated", true)
        }
    }

    // ---- storage ----

    private fun storageResult(method: String, args: JsonObject): JsonElement {
        val key = args.stringValue("key") ?: throw CapabilityException("INVALID_ARGUMENT", "storage key must be a string")
        if (!STORAGE_KEY.matches(key)) throw CapabilityException("INVALID_ARGUMENT", "invalid storage key")
        return when (method) {
            "storage.get" -> storage.get(key)?.let { raw ->
                buildJsonObject {
                    put("found", true)
                    put("value", parseStoredJson(raw))
                }
            } ?: buildJsonObject { put("found", false) }

            "storage.set" -> {
                val value = args["value"] ?: throw CapabilityException("INVALID_ARGUMENT", "storage.set requires a value")
                val text = value.toString()
                if (text.toByteArray(Charsets.UTF_8).size > MAX_STORAGE_VALUE_BYTES) {
                    throw CapabilityException("QUOTA", "storage value exceeds $MAX_STORAGE_VALUE_BYTES bytes")
                }
                storage.set(key, text)
                buildJsonObject { put("applied", true); put("sizeBytes", text.toByteArray(Charsets.UTF_8).size) }
            }

            else -> {
                val deleted = storage.get(key) != null
                storage.delete(key)
                buildJsonObject { put("deleted", deleted) }
            }
        }
    }

    private fun storageKeysResult(args: JsonObject): StoragePage {
        fun invalid(reason: String) = CapabilityException("INVALID_ARGUMENT", reason)
        for (unknown in args.keys - setOf("prefix", "limit", "cursor")) {
            throw CapabilityException("INVALID_ARGUMENT", "unexpected storage.keys argument '$unknown'")
        }
        val prefix = args.stringValue("prefix") ?: ""
        if (prefix.isNotEmpty() && !STORAGE_PREFIX.matches(prefix)) throw invalid("invalid storage key prefix")
        val limit = when (val raw = args["limit"]) {
            null, JsonNull -> 1000
            else -> {
                val number = raw as? JsonPrimitive ?: throw invalid("limit must be an integer")
                if (number.isString) throw invalid("limit must be an integer")
                number.intOrNull ?: throw invalid("limit must be an integer")
            }
        }
        if (limit !in 1..1000) throw invalid("limit must be 1..1000")
        val cursor = args.stringValue("cursor")
        if (cursor != null && cursor.length > 256) throw invalid("cursor exceeds 256 characters")
        val page = storage.keys(prefix.ifEmpty { null }, limit, cursor)
        val keys = page.keys.asSequence().filter { prefix.isEmpty() || it.startsWith(prefix) }.distinct().sorted().take(limit).toList()
        val truncated = page.truncated || page.keys.size > limit
        return StoragePage(keys, truncated, if (truncated) page.cursor ?: keys.lastOrNull() else null)
    }

    private fun StoragePage.toJson(): JsonObject = buildJsonObject {
        put("keys", JsonArray(keys.map { JsonPrimitive(it) }))
        put("truncated", truncated)
        cursor?.let { put("cursor", it) }
    }

    private fun storageTransactionResult(args: JsonObject): JsonElement {
        val rawOps = args["ops"] as? JsonArray ?: throw CapabilityException("INVALID_ARGUMENT", "storage.transaction requires ops")
        if (rawOps.size !in 1..MAX_TRANSACTION_OPS) {
            throw CapabilityException("INVALID_ARGUMENT", "ops must contain 1..$MAX_TRANSACTION_OPS operations")
        }
        val ops = rawOps.map { element ->
            val item = element as? JsonObject ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op must be an object")
            val op = item.stringValue("op") ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op is missing 'op'")
            val key = item.stringValue("key") ?: throw CapabilityException("INVALID_ARGUMENT", "transaction op is missing 'key'")
            if (op !in setOf("set", "delete")) throw CapabilityException("INVALID_ARGUMENT", "unsupported transaction op '$op'")
            if (!STORAGE_KEY.matches(key)) throw CapabilityException("INVALID_ARGUMENT", "invalid storage key")
            if ((item.keys - setOf("op", "key", "value")).isNotEmpty()) {
                throw CapabilityException("INVALID_ARGUMENT", "unexpected transaction op argument")
            }
            val value = item["value"]
            if (op == "set" && value == null) throw CapabilityException("INVALID_ARGUMENT", "set requires a value")
            if (value != null && value.toString().toByteArray(Charsets.UTF_8).size > MAX_STORAGE_VALUE_BYTES) {
                throw CapabilityException("QUOTA", "storage value exceeds $MAX_STORAGE_VALUE_BYTES bytes")
            }
            StorageOp(op, key, value?.toString())
        }
        storage.transaction(ops)
        return buildJsonObject { put("applied", true); put("count", ops.size) }
    }

    companion object {
        /** Wire contract version implemented by this broker. */
        const val PROTOCOL_VERSION = 1
        const val MAX_LOG_MESSAGE_CHARS = 4096
        const val MAX_STORAGE_VALUE_BYTES = 262144
        const val MAX_TRANSACTION_OPS = 100
        const val MAX_CAPABILITY_NAME_CHARS = 64
        const val MAX_NOTIFICATION_TITLE_BYTES = 192
        const val MAX_NOTIFICATION_BODY_BYTES = 1024
        const val MAX_NOTIFICATION_AT_CHARS = 40
        const val MAX_NOTIFICATIONS_PER_HOUR = 10
        const val NOTIFICATION_RATE_WINDOW_MS = 3_600_000L
        const val MAX_TOAST_MESSAGE_BYTES = 512
        const val MAX_TOASTS_PER_MINUTE = 12
        const val TOAST_RATE_WINDOW_MS = 60_000L
        const val MAX_ALERT_TITLE_CHARS = 256
        const val MAX_ALERT_MESSAGE_CHARS = 4096
        const val MAX_ALERT_BUTTONS = 3
        const val MAX_ALERT_BUTTON_CHARS = 64
        const val MAX_NAVIGATION_SCREEN_CHARS = 128
        const val MAX_NAVIGATION_DEPTH = 16
        const val MAX_NAVIGATION_PARAMS_KEYS = 64
        const val MAX_NAVIGATION_PARAM_KEY_CHARS = 64
        const val MAX_NAVIGATION_PARAM_NESTED_KEY_CHARS = 256
        const val MAX_NAVIGATION_PARAM_STRING_CHARS = 262_144
        const val MAX_NAVIGATION_PARAM_ARRAY_ITEMS = 1024
        const val MAX_NAVIGATION_PARAM_OBJECT_KEYS = 1024
        const val MAX_NAVIGATION_PARAM_DEPTH = 32
        const val MAX_APP_ID_CHARS = 128
        const val MAX_APP_NAME_CHARS = 128
        const val MAX_APP_ICON_CHARS = 255
        const val MAX_INSTALLED_APPS = 256
        const val MAX_VOICE_SECONDS = 120
        const val MAX_VOICE_DURATION_MS = 120_000
        const val MAX_VOICE_BYTES = 10_485_760L
        const val MIN_VOICE_RECORDING_BYTES = 4096L
        const val MAX_VOICE_RECORDINGS_PER_APP = 20
        const val MAX_VOICE_AGE_MS = 7L * 24 * 60 * 60 * 1000
        const val DEFAULT_APP_QUOTA_BYTES = 100L * 1024 * 1024
        const val MAX_DICTATE_PROMPT_CHARS = 256
        const val MAX_DICTATE_TEXT_CHARS = 32_768
        private const val VOICE_HANDLE_LENGTH = 16
        private const val HANDLE_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
        private val voiceRandom = SecureRandom()

        val STORAGE_KEY: Regex = Regex("^[A-Za-z0-9_.:-]{1,256}$")
        val STORAGE_PREFIX: Regex = Regex("^[A-Za-z0-9_.:-]{0,256}$")
        val HAPTIC_PATTERNS = setOf("success", "failure", "warning", "click", "start", "stop")
        val DEVICE_INFO_FIELDS = listOf("platform", "screenClass", "runtimeVersion", "sdkVersion", "locale")
        private val TOAST_KINDS = setOf("info", "success", "warning", "failure")
        private val VOICE_MODES = setOf("capture", "short")
        private val VOICE_HANDLE_PATTERN = Regex("^[A-Za-z0-9_-]{8,64}$")
        private val VOICE_PROVIDER_PATTERN = Regex("^[a-z][a-z0-9-]{0,63}$")
        private val NAVIGATION_SCREEN_PATTERN = Regex("^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$")
        private val APP_ID_PATTERN = Regex("^[a-z0-9]+(\\.[a-z0-9-]+)+$")
        private val APP_ICON_PATTERN = Regex("^[A-Za-z0-9_./-]{1,255}$")
        private val NOTIFICATION_AT_PATTERN = Regex("^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$")
        private val VALID_PERMISSION_STATES = setOf("granted", "denied", "prompt", "unavailable")
        private val KNOWN_REGISTRY_GRANTS: Set<String> by lazy {
            CapabilityRegistry.ENTRIES.mapNotNullTo(mutableSetOf()) { it.grant }
        }
        private val HOST_UI_BACKED_METHODS = setOf(
            "permissions.status",
            "permissions.request",
            "notifications.permission",
            "notifications.request",
            "ui.toast",
            "ui.alert",
            "voice.dictate",
            "voice.record",
            "navigation.push",
            "navigation.pop",
            "navigation.replace",
            "navigation.openApp",
            "apps.listInstalled",
        )

        private val SUPPORTED = setOf(
            "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry",
            "log.debug", "log.info", "log.warn", "log.error",
            "device.info", "device.capabilities",
            "config.get",
            "capabilities.describe", "capabilities.status",
            "permissions.status", "permissions.request",
            "notifications.permission", "notifications.request",
            "ui.toast", "ui.alert",
            "voice.dictate", "voice.record", "voice.transcribe",
            "navigation.push", "navigation.pop", "navigation.replace", "navigation.openApp",
            "apps.listInstalled",
            "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction",
            "files.read", "files.write", "files.list", "files.remove",
            "db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction",
            "haptics.play",
            "ai.chat",
            "backend.request",
            "connections.list", "connections.request",
            "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
        )

        /** `capabilities.status` method id (full id) and `capabilities.describe` filter shapes. */
        private val CAPABILITY_METHOD_ID: Regex = Regex("^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$")
        private val CAPABILITY_NAMESPACE: Regex = Regex("^[a-z][a-zA-Z]*$")
        private val CAPABILITY_NAMESPACE_OR_METHOD: Regex = Regex("^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$")

        /**
         * Safe registry rows for `capabilities.describe` (SDK-03): the twelve output fields of
         * `protocol/capabilities/capabilities.json` for every registered method, regenerated from
         * the canonical registry. `CapabilityContractTest.describeRowsMatchTheCanonicalRegistryIncludingVersions` re-reads the registry and fails
         * on drift, the same way `CapabilityRegistryParityTest` does for the grant table.
         */
        internal val CAPABILITY_INFO: List<JsonObject> by lazy {
            CAPABILITY_INFO_LINES.map { line -> Json.parseToJsonElement(line).jsonObject }
        }

        private val CAPABILITY_INFO_LINES = listOf(
        "{\"id\":\"ai.chat\",\"version\":1,\"grant\":\"ai.chat\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"INCOMPATIBLE\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Send a bounded message list to a configured provider alias and return one assistant reply.\",\"consent\":\"ai-provider\"}",
        "{\"id\":\"ai.models\",\"version\":1,\"grant\":\"ai.chat\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List configured provider aliases with the capability flags this app may rely on.\"}",
        "{\"id\":\"apps.listInstalled\",\"version\":1,\"grant\":\"launcher\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List installed apps with id, display name, active generation and optional icon reference.\"}",
        "{\"id\":\"backend.request\",\"version\":1,\"grant\":\"backend\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Send one request to this app's own backend route, optionally idempotent via a caller key.\"}",
        "{\"id\":\"capabilities.describe\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Return the safe registry subset for one method or one namespace; never leaks other apps' scope.\"}",
        "{\"id\":\"capabilities.status\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report evaluated availability as separate supported/configured/granted/online/available flags.\"}",
        "{\"id\":\"config.get\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read validated nonsecret configuration values for this app install, served from cache offline.\"}",
        "{\"id\":\"connections.list\",\"version\":1,\"grant\":\"connections\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List safe connection aliases, allowed methods and path prefixes granted to this app.\"}",
        "{\"id\":\"connections.request\",\"version\":1,\"grant\":\"connections\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Issue one brokered HTTP request to a granted connection alias; credentials never reach the device.\"}",
        "{\"id\":\"db.collections\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Describe every collection this app declared, with fields, types, indexes and primary key.\"}",
        "{\"id\":\"db.createCollection\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Declare a new versioned collection with typed fields, indexes and a primary key. A `datetime` value is an RFC 3339 `date-time` with an explicit offset: ^\\\\d{4}-\\\\d{2}-\\\\d{2}T\\\\d{2}:\\\\d{2}:\\\\d{2}(\\\\.\\\\d{1,9})?(Z|[+-]\\\\d{2}:\\\\d{2})\$ (month 01-12, day valid, hour 00-23, minute 00-59, second 00-60, offset hour 00-23; lowercase t/z and a missing offset refused), stored as written. A value matches its declared type: `integer` is a JSON number with no fractional part in the safe-integer range. ADR-0037 rules 1-2.\"}",
        "{\"id\":\"db.delete\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Delete one record by primary key; deleting an absent record succeeds.\"}",
        "{\"id\":\"db.insert\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Insert one validated record into a collection and return its primary key. ADR-0037: a value must match its declared type and the db.createCollection `datetime` grammar (rules 1-2) and stay inside the jsonValue bounds and depth cap (rule 3); a violation answers INVALID_ARGUMENT. `null` on an optional field is the same as omitting it, so results carry no explicit `null`; `null` on a required field does not (rule 4). An absent or `null` primary key is generated; an empty or non-string key is refused (rule 5).\"}",
        "{\"id\":\"db.query\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Run a validated, parameterized selection with filters, ordering, limit and cursor pagination. ADR-0037: every `where` value carries the write bounds of rule 3, but a value whose type contradicts the declaration, or a `datetime` outside the rule 1 grammar, is never an error and never matches - zero rows (rules 1-2). `limit` is an integer 1..maxLimit and `null` answers INVALID_ARGUMENT (rule 6). `null` written to an optional field is absent; a `null` inside a `json` value is data and round-trips (rule 4).\"}",
        "{\"id\":\"db.transaction\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a batch of insert/update/delete operations atomically in one SQLite transaction. Every `record` and `patch` is validated as db.insert and db.update validate one - ADR-0037 rules 1-5: declared types, the `datetime` grammar with an explicit offset, the jsonValue bounds, `null` meaning absent on an optional field and INVALID_ARGUMENT on a required one, a generated key for an absent or `null` insert key, INVALID_ARGUMENT for an empty or non-string key, CONFLICT for a patch that moves the key.\"}",
        "{\"id\":\"db.update\",\"version\":1,\"grant\":\"storage.db\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a partial patch to one record by primary key. The patch carries the db.insert value contract (ADR-0037 rules 1-4): declared types, the `datetime` grammar, the jsonValue bounds, `null` on an optional field removing the property and `null` on a required field answering INVALID_ARGUMENT. A patch naming the primary key with a non-string answers INVALID_ARGUMENT, with a different string answers CONFLICT, with its own value is a no-op (rule 5).\"}",
        "{\"id\":\"device.capabilities\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List the capability targets and protocol versions this host advertises for the running app.\"}",
        "{\"id\":\"device.info\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report minimal non-identifying platform and device-class information for the active host.\"}",
        "{\"id\":\"files.list\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List entries under one app-relative directory, defaulting to the sandbox root.\"}",
        "{\"id\":\"files.read\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read one app-relative file as UTF-8 text or base64.\"}",
        "{\"id\":\"files.remove\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Delete one app-relative file; removing an absent file succeeds. Removing a directory path fails with NOT_FOUND.\"}",
        "{\"id\":\"files.write\",\"version\":1,\"grant\":\"storage.files\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Write or replace one app-relative file atomically from UTF-8 text or base64 data.\"}",
        "{\"id\":\"haptics.play\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Play one bounded haptic pattern; preview hosts return a simulated acknowledgement.\"}",
        "{\"id\":\"jobs.cancel\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Request cancellation of a queued or running job owned by this app.\"}",
        "{\"id\":\"jobs.get\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Fetch one job's state, attempt count and result metadata by id.\"}",
        "{\"id\":\"jobs.list\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"query\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List this app's jobs, optionally filtered by state, newest first with a cursor.\"}",
        "{\"id\":\"jobs.submit\",\"version\":1,\"grant\":\"jobs.submit\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"queued\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Submit a job of a declared type with an idempotency key so retries never duplicate work.\"}",
        "{\"id\":\"log.debug\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append a debug-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.error\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append an error-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.info\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append an info-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"log.warn\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Append a warning-level message and optional structured data to this app's log ring.\"}",
        "{\"id\":\"navigation.openApp\",\"version\":1,\"grant\":\"launcher\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Hand off to another installed app through the launcher (requires the launcher grant).\"}",
        "{\"id\":\"navigation.pop\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Pop the top screen of this app's navigation stack.\"}",
        "{\"id\":\"navigation.push\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Push one declared screen of this app onto the navigation stack.\"}",
        "{\"id\":\"navigation.replace\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"UNAVAILABLE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Replace the top screen of this app's navigation stack with another declared screen.\"}",
        "{\"id\":\"notifications.permission\",\"version\":1,\"grant\":\"notifications\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Ask the operating system for notification permission and report the resulting state.\",\"consent\":\"os-notifications\"}",
        "{\"id\":\"notifications.request\",\"version\":1,\"grant\":\"notifications\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Request one local notification now or at a future time after OS permission is granted.\",\"consent\":\"os-notifications\"}",
        "{\"id\":\"outbox.cancel\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Cancel an unsent outbox item; delivered items cannot be recalled.\"}",
        "{\"id\":\"outbox.enqueue\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Persist an operation and payload in the local outbox before returning, replaying it online.\"}",
        "{\"id\":\"outbox.retry\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"CONFLICT\",\"DENIED\",\"OFFLINE\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Retry one outbox item now without rewriting its captured payload.\"}",
        "{\"id\":\"outbox.status\",\"version\":1,\"grant\":\"outbox\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report outbox items, all or one, with attempts and next retry time.\"}",
        "{\"id\":\"permissions.request\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Prompt the user or operating system for one capability; requests for permissions itself are denied.\"}",
        "{\"id\":\"permissions.status\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Report the OS/user approval state for one capability without prompting.\"}",
        "{\"id\":\"storage.delete\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Remove one app-scoped key; deleting an absent key succeeds.\"}",
        "{\"id\":\"storage.get\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"Read one app-scoped value by key, reporting absence rather than erroring.\"}",
        "{\"id\":\"storage.keys\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"query\",\"offline\":\"works\",\"timeoutMs\":5000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":true,\"description\":\"List app-scoped keys, optionally filtered by prefix, in ascending order with a cursor.\"}",
        "{\"id\":\"storage.set\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Store one JSON value under an app-scoped key, overwriting any previous value.\"}",
        "{\"id\":\"storage.transaction\",\"version\":1,\"grant\":\"storage.local\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"CONFLICT\",\"DENIED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Apply a batch of set/delete operations atomically, all committing or none.\"}",
        "{\"id\":\"ui.alert\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"works\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"CANCELLED\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Show a short app-local alert with up to three buttons and resolve with the chosen index.\"}",
        "{\"id\":\"ui.toast\",\"version\":1,\"grant\":null,\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"mutation\",\"offline\":\"works\",\"timeoutMs\":10000,\"errors\":[\"INVALID_ARGUMENT\",\"UNAVAILABLE\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":false,\"idempotent\":false,\"description\":\"Show a brief non-blocking app-local toast describing an outcome.\"}",
        "{\"id\":\"voice.dictate\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"platform-dependent\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Present the platform dictation UI and return the transcript, typed fallback, or a cancellation.\",\"consent\":\"os-microphone\"}",
        "{\"id\":\"voice.record\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"device\",\"interaction\":\"user-initiated\",\"offline\":\"platform-dependent\",\"timeoutMs\":130000,\"errors\":[\"INVALID_ARGUMENT\",\"DENIED\",\"UNAVAILABLE\",\"CANCELLED\",\"QUOTA\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Capture microphone audio to an app-owned opaque handle for later server transcription.\",\"consent\":\"os-microphone\"}",
        "{\"id\":\"voice.transcribe\",\"version\":1,\"grant\":\"voice\",\"targets\":[\"watchos\",\"ios\",\"android\",\"preview\"],\"location\":\"server\",\"interaction\":\"mutation\",\"offline\":\"unavailable\",\"timeoutMs\":30000,\"errors\":[\"INVALID_ARGUMENT\",\"NOT_FOUND\",\"DENIED\",\"UNAVAILABLE\",\"OFFLINE\",\"QUOTA\",\"TIMEOUT\",\"INTERNAL\"],\"sensitive\":true,\"idempotent\":false,\"description\":\"Transcribe a recorded handle on the server via a configured STT adapter; requires a live server connection (unavailable offline).\",\"consent\":\"ai-provider\"}",
        )
        /**
         * Methods this Android host implements; everything else in the registry is permitted (when its
         * grant is held) but answered UNAVAILABLE. Grant requirements themselves come from
         * [CapabilityRegistry], the generated mirror of `protocol/capabilities`.
         */
        private fun String.matchesField(field: String): Boolean = when (field) {
            "platform" -> this in setOf("watchos", "ios", "android", "preview")
            "screenClass" -> this in setOf("compact", "regular")
            "runtimeVersion", "sdkVersion" -> length <= 32 && Regex("^\\d+\\.\\d+\\.\\d+\$").matches(this)
            "locale" -> length <= 35 && Regex("^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*\$").matches(this)
            else -> false
        }

        internal fun parseStoredJson(text: String): JsonElement =
            runCatching { Json.parseToJsonElement(text) }.getOrDefault(JsonPrimitive(text))
    }
}

private fun JsonObject.stringValue(key: String): String? =
    (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content

/**
 * The per-install configuration a device caches and serves for one app install (CFG-01, AC-28).
 *
 * On the wire `apps[].config` is `{version, values, aliases}` (`protocol/schemas/device-sync.v1.json`
 * `$defs.AppConfig`) and `config.get` returns `{values, aliases}` (`protocol/capabilities/config.json`
 * output schema). Hosts validate what they receive against these shapes and the registry limits
 * before caching it, keep the previous compatible config when a payload fails, and answer offline.
 */
object DeviceConfig {
    const val MAX_VALUES = 128
    const val MAX_ALIASES = 32
    const val MAX_VALUE_BYTES = 262144
    const val MAX_ALIAS_CHARS = 256
    const val MAX_ARRAY_ITEMS = 1024
    const val MAX_OBJECT_PROPERTIES = 1024
    const val MAX_KEY_CHARS = 256
    const val MAX_DEPTH = 32
    const val MAX_TOTAL_BYTES = 4 * 1024 * 1024

    val VALUE_KEY: Regex = Regex("^[a-z][a-zA-Z0-9_]{0,63}$")
    val ALIAS_KEY: Regex = Regex("^[a-z][a-zA-Z0-9_-]{0,63}$")

    /** `config.get` result for an install that has no cached configuration. */
    val EMPTY_RESULT: JsonObject = buildJsonObject {
        put("values", JsonObject(emptyMap()))
        put("aliases", JsonObject(emptyMap()))
    }

    /**
     * Validate a sync `apps[].config` member: `{version, values, aliases}` with no extra fields.
     * Returns the payload unchanged, or null when it violates the contract or the registry limits.
     */
    fun validate(element: JsonElement?): JsonObject? {
        val payload = element as? JsonObject ?: return null
        if (payload.keys.any { it !in FIELDS }) return null
        if (!isVersion(payload["version"] ?: return null)) return null
        return result(payload)?.let { payload }
    }

    /**
     * Normalize a cached config into the `config.get` result `{values, aliases}`. Accepts both the
     * stored `{version, values, aliases}` form and the bare result form; null when either fails
     * validation, so callers keep the previous compatible config instead of serving a bad one.
     */
    fun result(element: JsonElement?): JsonObject? {
        val payload = element as? JsonObject ?: return null
        if (payload.keys.any { it !in FIELDS }) return null
        val version = payload["version"]
        if (version != null && !isVersion(version)) return null
        val values = payload["values"] as? JsonObject ?: return null
        val aliases = payload["aliases"] as? JsonObject ?: return null
        if (values.size > MAX_VALUES || aliases.size > MAX_ALIASES) return null
        if (payload.toString().toByteArray(Charsets.UTF_8).size > MAX_TOTAL_BYTES) return null
        for ((key, value) in values) {
            if (!VALUE_KEY.matches(key)) return null
            if (!validValue(value, 1)) return null
            if (value.toString().toByteArray(Charsets.UTF_8).size > MAX_VALUE_BYTES) return null
        }
        for ((key, value) in aliases) {
            if (!ALIAS_KEY.matches(key)) return null
            if (value !is JsonPrimitive || !value.isString || value.content.length > MAX_ALIAS_CHARS) return null
        }
        return buildJsonObject {
            put("values", values)
            put("aliases", aliases)
        }
    }

    /** Only these members may appear, in either the stored or the wire form. */
    private val FIELDS = setOf("version", "values", "aliases")

    private fun isVersion(element: JsonElement): Boolean =
        element is JsonPrimitive && !element.isString && element.longOrNull != null && element.long >= 0

    /** `jsonValue` from the `config.get` output schema, bounded by depth to keep validation cheap. */
    private fun validValue(element: JsonElement, depth: Int): Boolean = when {
        element is JsonNull -> true
        element is JsonPrimitive -> element.isString ||
            (element.booleanOrNull != null) ||
            (element.doubleOrNull?.isFinite() == true) ||
            (element.longOrNull != null)
        depth >= MAX_DEPTH -> false
        element is JsonArray -> element.size <= MAX_ARRAY_ITEMS &&
            element.all { validValue(it, depth + 1) && it.toString().toByteArray(Charsets.UTF_8).size <= MAX_VALUE_BYTES }
        element is JsonObject -> element.size <= MAX_OBJECT_PROPERTIES &&
            element.keys.all { it.isNotEmpty() && it.length <= MAX_KEY_CHARS } &&
            element.values.all { validValue(it, depth + 1) && it.toString().toByteArray(Charsets.UTF_8).size <= MAX_VALUE_BYTES }
        else -> false
    }
}
