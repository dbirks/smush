package com.smush.core

import java.net.URI
import java.security.KeyPair
import java.util.Base64
import java.util.Locale
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.floor
import kotlin.math.roundToInt
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.Call

/**
 * Foreground-only remote debug session client (AC-23, W-03) with Apple parity.
 *
 * Disabled by default, suppressed in Safe Mode, and latched closed on background transitions until
 * an explicit user toggle or pairing to a different server.
 */
class DebugSessionClient(
    private val sessionStore: DebugSessionStore,
    private val deviceKeyProvider: () -> KeyPair?,
    private val targetProvider: DebugTargetProvider = DebugTargetProvider {
        DebugTargetState(isSafeMode = true, profile = "phone", appId = null, target = null)
    },
    private val screenshotSource: AppScreenshotSource? = null,
    private val logSource: LogSource? = null,
    private val configuration: Configuration = Configuration.DEFAULT,
    private val apiFactory: (DebugServerSession, KeyPair) -> ApiClient = { session, key ->
        ApiClient.create(session.serverUrl, key, session.spkiPin)
    },
) {
    data class Configuration(
        val pollWaitSeconds: Int = 10,
        val idleDelaysMs: List<Long> = listOf(250L, 500L, 1_000L, 2_000L, 5_000L),
        val errorDelaysMs: List<Long> = listOf(1_000L, 2_000L, 4_000L, 8_000L, 15_000L),
    ) {
        val boundedPollWaitSeconds: Int = pollWaitSeconds.coerceIn(0, 25)

        companion object {
            val DEFAULT = Configuration()
        }
    }

    @Volatile var isEnabled: Boolean = false
        private set

    @Volatile var isPolling: Boolean = false
        private set

    /**
     * True after [closeForBackground] ended the session (AC-23). The session must not be restored
     * silently: it stays refused until an explicit start or a changed pairing.
     */
    @Volatile var isClosedForBackground: Boolean = false
        private set

    @Volatile var lastError: String? = null
        private set

    @Volatile var lastCommandAtMs: Long? = null
        private set

    private val stateLock = Any()
    private val refLock = Any()
    private val listeners = CopyOnWriteArrayList<() -> Unit>()
    private var activeCall = AtomicReference<Call?>(null)

    private var pollThread: Thread? = null
    private var sessionGeneration: Long = 0L
    private var closedForBackgroundServerKey: String? = null
    private var lastPairedServerKey: String? = null

    private var cachedApiKey: Triple<String, String?, KeyPair>? = null
    private var cachedApiClient: ApiClient? = null

    // Active snapshot state, bound strictly to a single active DebugTarget + tree revision.
    private val activeRefs = mutableMapOf<String, UiNode>()
    private var snapshotAppId: String? = null
    private var snapshotInstanceToken: Any? = null
    private var snapshotInstanceId: String? = null
    private var snapshotRevision: Long? = null
    private var refCounter: Int = 1

    fun addStateListener(listener: () -> Unit): () -> Unit {
        listeners.add(listener)
        return { listeners.remove(listener) }
    }

    private fun notifyListeners() {
        for (listener in listeners) {
            runCatching { listener() }
        }
    }

    fun setEnabled(enabled: Boolean) {
        if (enabled) {
            startSession(explicit = false)
        } else {
            closeSession()
        }
    }

    /**
     * Ends the active debug session synchronously when the host leaves the foreground (AC-23).
     * Latches closed so a silent foreground restore cannot reopen the same session.
     */
    fun closeForBackground() {
        synchronized(stateLock) {
            isClosedForBackground = true
            closedForBackgroundServerKey = lastPairedServerKey
            closeSessionLocked()
        }
        notifyListeners()
    }

    /**
     * Opens a debug session for the currently paired server.
     *
     * @param explicit `true` for a user-initiated start (toggle); clears a prior background close.
     *   `false` for silent preference restore; refused while closed for background.
     */
    fun startSession(explicit: Boolean): Boolean {
        val target = targetProvider.current()
        synchronized(stateLock) {
            if (target.isSafeMode) {
                closeSessionLocked()
                notifyListeners()
                return false
            }
            if (isClosedForBackground) {
                if (!explicit) {
                    lastError = BACKGROUND_CLOSED_MESSAGE
                    notifyListeners()
                    return false
                }
                closedForBackgroundServerKey = null
                isClosedForBackground = false
            }
            if (isEnabled && isPolling) {
                return true
            }
            isEnabled = true
            isPolling = true
            lastError = null
            sessionGeneration++
            val gen = sessionGeneration
            val calls = AtomicReference<Call?>(null)
            activeCall = calls
            val thread = Thread({ runPollingLoop(gen, calls) }, "smush-debug-poll-$gen").apply {
                isDaemon = true
            }
            pollThread = thread
            thread.start()
        }
        notifyListeners()
        return true
    }

    /**
     * Called when the host returns to the foreground: reopens only if not closed for background,
     * or if the device paired with a different server since [closeForBackground].
     */
    fun resumeAfterForeground(): Boolean {
        val closedKey: String?
        synchronized(stateLock) {
            if (!isClosedForBackground) {
                return startSession(explicit = false)
            }
            closedKey = closedForBackgroundServerKey
            if (closedKey == null) {
                lastError = BACKGROUND_CLOSED_MESSAGE
                notifyListeners()
                return false
            }
        }
        val session = runCatching { sessionStore.load() }.getOrNull()
        if (session == null || !session.isPaired) {
            return false
        }
        val key = serverKey(session)
        synchronized(stateLock) {
            if (key == closedKey) {
                lastError = BACKGROUND_CLOSED_MESSAGE
                notifyListeners()
                return false
            }
            closedForBackgroundServerKey = null
            isClosedForBackground = false
        }
        return startSession(explicit = false)
    }

    private fun closeSession() {
        synchronized(stateLock) {
            closeSessionLocked()
        }
        notifyListeners()
    }

    private fun closeSessionLocked() {
        isEnabled = false
        isPolling = false
        sessionGeneration++
        pollThread?.interrupt()
        pollThread = null
        activeCall.getAndSet(null)?.cancel()
        invalidateRefs()
    }

    fun invalidateRefs() {
        synchronized(refLock) {
            activeRefs.clear()
            snapshotAppId = null
            snapshotInstanceToken = null
            snapshotInstanceId = null
            snapshotRevision = null
        }
    }

    fun execute(command: DebugCommandEnvelope): DebugCommandResultPayload {
        if (isClosedForBackground) {
            return DebugCommandResultPayload.failure(
                commandId = command.id,
                error = DebugError(
                    code = DebugErrorCode.UNAVAILABLE,
                    message = "Debug session closed for background",
                    retryable = false,
                ),
            )
        }
        if (command.kind !in DebugProtocol.ALLOWLIST) {
            return DebugCommandResultPayload.failure(
                commandId = command.id,
                error = DebugError(
                    code = DebugErrorCode.INVALID_ARGUMENT,
                    message = "Unsupported debug command '${command.kind}'",
                    retryable = false,
                ),
            )
        }
        return when (command.kind) {
            "snapshot" -> handleSnapshot(command)
            "tap" -> handleTap(command)
            "input" -> handleInput(command)
            "scroll" -> handleScroll(command)
            "wait" -> handleWait(command)
            "screenshot" -> handleScreenshot(command)
            "inspect" -> handleInspect(command)
            "logs" -> handleLogs(command)
            else -> DebugCommandResultPayload.failure(
                commandId = command.id,
                error = DebugError(
                    code = DebugErrorCode.INVALID_ARGUMENT,
                    message = "Unsupported debug command '${command.kind}'",
                    retryable = false,
                ),
            )
        }
    }

    // MARK: - Polling Loop

    private fun runPollingLoop(generation: Long, activeCall: AtomicReference<Call?>) {
        var idleAttempt = 0
        var errorAttempt = 0

        try {
            while (isActiveGeneration(generation)) {
                val target = targetProvider.current()
                if (target.isSafeMode) {
                    stopPolling(generation, error = null)
                    return
                }
                val deviceKey = deviceKeyProvider()
                if (deviceKey == null) {
                    stopPolling(generation, error = "Persistent device identity key is unavailable")
                    return
                }
                val session = runCatching { sessionStore.load() }.getOrNull()
                if (session == null || !session.isPaired) {
                    stopPolling(generation, error = "Not paired with a server")
                    return
                }
                synchronized(stateLock) {
                    if (generation != sessionGeneration) return
                    lastPairedServerKey = serverKey(session)
                    if (isClosedForBackground) {
                        lastError = BACKGROUND_CLOSED_MESSAGE
                        closeSessionLocked()
                        notifyListeners()
                        return
                    }
                }

                val api = clientFor(session, deviceKey)
                try {
                    val maybeCommand = executeWithRefresh(session, api, activeCall) { accessToken ->
                        api.nextDebugCommand(
                            accessToken = accessToken,
                            waitSeconds = configuration.boundedPollWaitSeconds,
                            activeCall = activeCall,
                        )
                    }
                    if (!isActiveGeneration(generation)) break

                    if (maybeCommand != null) {
                        idleAttempt = 0
                        errorAttempt = 0
                        synchronized(stateLock) {
                            if (generation != sessionGeneration || !isEnabled || isClosedForBackground) return
                            lastError = null
                            lastCommandAtMs = System.currentTimeMillis()
                        }
                        notifyListeners()

                        val payload = execute(maybeCommand)
                        if (!isActiveGeneration(generation)) break

                        val currentSession = runCatching { sessionStore.load() }.getOrNull() ?: session
                        val shouldContinue = postResult(
                            payload = payload,
                            sessionId = maybeCommand.sessionId,
                            commandId = maybeCommand.id,
                            session = currentSession,
                            api = api,
                            generation = generation,
                            activeCall = activeCall,
                        )
                        if (!shouldContinue) return
                    } else {
                        errorAttempt = 0
                        synchronized(stateLock) {
                            if (generation == sessionGeneration) lastError = null
                        }
                        val delayMs = backoffDelayMs(configuration.idleDelaysMs, idleAttempt)
                        idleAttempt++
                        if (delayMs > 0L) {
                            Thread.sleep(delayMs)
                        }
                    }
                } catch (_: InterruptedException) {
                    break
                } catch (e: ApiException) {
                    if (!isActiveGeneration(generation)) break
                    if (e.status == 401) {
                        stopPolling(generation, error = e.message)
                        return
                    }
                    synchronized(stateLock) {
                        if (generation == sessionGeneration) lastError = e.message
                    }
                    notifyListeners()
                    val delayMs = backoffDelayMs(configuration.errorDelaysMs, errorAttempt)
                    errorAttempt++
                    if (delayMs > 0L) {
                        Thread.sleep(delayMs)
                    }
                } catch (e: Exception) {
                    if (!isActiveGeneration(generation)) break
                    synchronized(stateLock) {
                        if (generation == sessionGeneration) lastError = e.message ?: "Polling error"
                    }
                    notifyListeners()
                    val delayMs = backoffDelayMs(configuration.errorDelaysMs, errorAttempt)
                    errorAttempt++
                    if (delayMs > 0L) {
                        Thread.sleep(delayMs)
                    }
                }
            }
        } catch (_: InterruptedException) {
            // Normal shutdown on closeSession / closeForBackground.
        } finally {
            synchronized(stateLock) {
                if (generation == sessionGeneration) {
                    isPolling = false
                }
            }
            notifyListeners()
        }
    }

    private fun isActiveGeneration(generation: Long): Boolean = synchronized(stateLock) {
        generation == sessionGeneration && isEnabled && !isClosedForBackground && !Thread.currentThread().isInterrupted
    }

    private fun stopPolling(generation: Long, error: String?) {
        synchronized(stateLock) {
            if (generation == sessionGeneration) {
                if (error != null) lastError = error
                isPolling = false
            }
        }
        notifyListeners()
    }

    private fun clientFor(session: DebugServerSession, key: KeyPair): ApiClient = synchronized(stateLock) {
        val cacheKey = Triple(session.serverUrl, session.spkiPin, key)
        val existing = cachedApiClient
        if (existing != null && cachedApiKey == cacheKey) {
            return existing
        }
        return apiFactory(session, key).also {
            cachedApiKey = cacheKey
            cachedApiClient = it
        }
    }

    private fun <T> executeWithRefresh(
        session: DebugServerSession,
        api: ApiClient,
        activeCall: AtomicReference<Call?>,
        block: (String) -> T,
    ): T {
        val usedToken = session.accessToken
        return try {
            block(usedToken)
        } catch (e: ApiException) {
            if (e.status != 401) throw e
            val freshToken = RefreshCoordinator.refresh(
                sessionStore = sessionStore,
                failedAccessToken = usedToken,
                fallbackServerUrl = session.serverUrl,
                fallbackDeviceId = session.deviceId,
                fallbackRefreshToken = session.refreshToken,
            ) { refreshToken ->
                api.refresh(refreshToken, activeCall)
            } ?: throw e
            block(freshToken)
        }
    }

    private fun postResult(
        payload: DebugCommandResultPayload,
        sessionId: String,
        commandId: String,
        session: DebugServerSession,
        api: ApiClient,
        generation: Long,
        activeCall: AtomicReference<Call?>,
    ): Boolean {
        return try {
            executeWithRefresh(session, api, activeCall) { accessToken ->
                api.postDebugCommandResult(accessToken, sessionId, payload, activeCall)
            }
            true
        } catch (e: ApiException) {
            if (e.status == 401) {
                stopPolling(generation, error = e.message)
                return false
            }
            if (e.status == 413) {
                val fallback = DebugCommandResultPayload.failure(
                    commandId = commandId,
                    error = DebugError(
                        code = DebugErrorCode.QUOTA,
                        message = e.message ?: "Debug result exceeds 2 MiB limit",
                        retryable = false,
                    ),
                )
                val latest = runCatching { sessionStore.load() }.getOrNull() ?: session
                runCatching {
                    executeWithRefresh(latest, api, activeCall) { accessToken ->
                        api.postDebugCommandResult(accessToken, sessionId, fallback, activeCall)
                    }
                }
            } else {
                synchronized(stateLock) {
                    if (generation == sessionGeneration) lastError = e.message
                }
                notifyListeners()
            }
            true
        } catch (e: Exception) {
            synchronized(stateLock) {
                if (generation == sessionGeneration) lastError = e.message
            }
            notifyListeners()
            true
        }
    }

    // MARK: - Current App Resolution & Isolation

    private sealed class TargetResolution {
        class Success(
            val appId: String?,
            val target: DebugTarget,
            val tree: UiTree,
            val state: DebugTargetState,
        ) : TargetResolution()

        class Failure(val error: DebugError) : TargetResolution()
    }

    private sealed class RefResolution {
        class Success(val node: UiNode, val target: DebugTarget, val tree: UiTree) : RefResolution()
        class Failure(val error: DebugError) : RefResolution()
    }

    private fun currentTargetApp(command: DebugCommandEnvelope): TargetResolution {
        val state = targetProvider.current()
        if (state.isSafeMode) {
            return TargetResolution.Failure(
                DebugError(DebugErrorCode.UNAVAILABLE, "Remote debugging is disabled in Safe Mode"),
            )
        }
        val target = state.target ?: return TargetResolution.Failure(
            DebugError(DebugErrorCode.UNAVAILABLE, "No active app instance"),
        )
        val resolvedAppId = state.appId ?: target.appId
        val expectedAppId = command.appId ?: command.args.stringOrNull("appId")
        if (expectedAppId != null && resolvedAppId != null && expectedAppId != resolvedAppId) {
            return TargetResolution.Failure(
                DebugError(DebugErrorCode.DENIED, "Cross-app debug access denied"),
            )
        }
        val tree = target.tree ?: return TargetResolution.Failure(
            DebugError(DebugErrorCode.UNAVAILABLE, "No UI tree committed yet", retryable = true),
        )
        val expectedInstanceId = command.args.stringOrNull("instanceId")
        if (expectedInstanceId != null && expectedInstanceId != tree.instanceId) {
            return TargetResolution.Failure(
                DebugError(DebugErrorCode.STALE_REVISION, "Cross-app or stale instanceId"),
            )
        }
        return TargetResolution.Success(resolvedAppId, target, tree, state)
    }

    private fun resolveRef(command: DebugCommandEnvelope): RefResolution {
        val ref = command.args.stringOrNull("ref")
        if (ref.isNullOrEmpty()) {
            return RefResolution.Failure(
                DebugError(DebugErrorCode.INVALID_ARGUMENT, "ref is required"),
            )
        }
        return when (val ctx = currentTargetApp(command)) {
            is TargetResolution.Failure -> RefResolution.Failure(ctx.error)
            is TargetResolution.Success -> synchronized(refLock) {
                val node = activeRefs[ref]
                if (node != null && snapshotAppId != ctx.appId) {
                    RefResolution.Failure(DebugError(DebugErrorCode.DENIED, "Cross-app debug access denied"))
                } else if (snapshotAppId == ctx.appId &&
                    snapshotInstanceToken === ctx.target.instanceToken &&
                    snapshotInstanceId == ctx.tree.instanceId &&
                    snapshotRevision == ctx.tree.revision &&
                    node != null
                ) {
                    RefResolution.Success(node, ctx.target, ctx.tree)
                } else {
                    RefResolution.Failure(
                        DebugError(
                            code = DebugErrorCode.STALE_REVISION,
                            message = "ref is stale or belongs to another app; take a new snapshot",
                            retryable = false,
                        ),
                    )
                }
            }
        }
    }

    // MARK: - Command Handlers

    private fun handleSnapshot(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val ctx = currentTargetApp(command)) {
            is TargetResolution.Failure -> DebugCommandResultPayload.failure(command.id, ctx.error)
            is TargetResolution.Success -> {
                val elements = mutableListOf<DebugSnapshotElement>()
                synchronized(refLock) {
                    activeRefs.clear()
                    snapshotAppId = ctx.appId
                    snapshotInstanceToken = ctx.target.instanceToken
                    snapshotInstanceId = ctx.tree.instanceId
                    snapshotRevision = ctx.tree.revision

                    fun visit(node: UiNode) {
                        if (node.props.boolOrNull("hidden") == true) return
                        if (node.type == "Modal" && node.props.boolOrNull("open") != true) return
                        val ref = "e${refCounter++}"
                        activeRefs[ref] = node
                        elements.add(
                            DebugSnapshotElement(
                                ref = ref,
                                nodeId = node.id,
                                type = node.type,
                                role = inferRole(node),
                                label = inferLabel(node),
                                text = node.props.stringOrNull("text"),
                                value = inferValue(node),
                                state = inferState(node),
                                testId = node.props.stringOrNull("testId"),
                            ),
                        )
                        for (child in node.children) {
                            visit(child)
                        }
                    }
                    visit(ctx.tree.root)
                }
                val snapshot = DebugSnapshotResult(
                    appId = ctx.appId,
                    instanceId = ctx.tree.instanceId,
                    revision = ctx.tree.revision,
                    elements = elements,
                )
                DebugCommandResultPayload.success(
                    commandId = command.id,
                    result = DebugJson.encodeToJsonElement(DebugSnapshotResult.serializer(), snapshot),
                )
            }
        }
    }

    private fun handleInspect(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val resolved = resolveRef(command)) {
            is RefResolution.Failure -> DebugCommandResultPayload.failure(command.id, resolved.error)
            is RefResolution.Success -> {
                val node = resolved.node
                val result = buildJsonObject {
                    put("id", node.id)
                    put("nodeId", node.id)
                    put("type", node.type)
                    put("role", inferRole(node))
                    put("label", inferLabel(node))
                    put("props", node.props)
                    put("childCount", node.children.size)
                    node.props.stringOrNull("text")?.let { put("text", it) }
                    node.props.stringOrNull("testId")?.let { put("testId", it) }
                }
                DebugCommandResultPayload.success(command.id, result)
            }
        }
    }

    private fun handleTap(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val resolved = resolveRef(command)) {
            is RefResolution.Failure -> DebugCommandResultPayload.failure(command.id, resolved.error)
            is RefResolution.Success -> {
                val node = resolved.node
                val tree = resolved.tree
                if (node.props.boolOrNull("disabled") == true) {
                    return DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.DENIED, "Element is disabled"),
                    )
                }
                if (node.type == "Toggle") {
                    val handlerId = node.props.stringOrNull("onToggle")
                        ?: return DebugCommandResultPayload.failure(
                            command.id,
                            DebugError(DebugErrorCode.UNAVAILABLE, "Toggle has no onToggle handler"),
                        )
                    val nextVal = !(node.props.boolOrNull("value") ?: false)
                    resolved.target.dispatch(
                        UiEvent(
                            instanceId = tree.instanceId,
                            revision = tree.revision,
                            nodeId = node.id,
                            eventType = "toggle",
                            handlerId = handlerId,
                            payload = buildJsonObject { put("value", nextVal) },
                        ),
                    )
                    return DebugCommandResultPayload.success(
                        command.id,
                        buildJsonObject {
                            put("tapped", true)
                            put("nodeId", node.id)
                            put("value", nextVal)
                        },
                    )
                }
                val handlerId = node.props.stringOrNull("onPress")
                    ?: return DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.UNAVAILABLE, "Node '${node.type}' has no press handler"),
                    )
                resolved.target.dispatch(
                    UiEvent(
                        instanceId = tree.instanceId,
                        revision = tree.revision,
                        nodeId = node.id,
                        eventType = "press",
                        handlerId = handlerId,
                    ),
                )
                DebugCommandResultPayload.success(
                    command.id,
                    buildJsonObject {
                        put("tapped", true)
                        put("nodeId", node.id)
                    },
                )
            }
        }
    }

    private fun handleInput(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val resolved = resolveRef(command)) {
            is RefResolution.Failure -> DebugCommandResultPayload.failure(command.id, resolved.error)
            is RefResolution.Success -> {
                val node = resolved.node
                val tree = resolved.tree
                if (node.props.boolOrNull("disabled") == true) {
                    return DebugCommandResultPayload.failure(command.id, DebugError(DebugErrorCode.DENIED, "Element is disabled"))
                }
                val text = command.args.stringOrNull("text")
                if (text == null || text.toByteArray(Charsets.UTF_8).size > DebugProtocol.MAX_INPUT_BYTES) {
                    return DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.INVALID_ARGUMENT, "text string is required (max 4096 bytes)"),
                    )
                }
                when (node.type) {
                    "TextInput" -> {
                        val maxLength = node.props.intOrNull("maxLength")
                        val clamped = if (maxLength != null && maxLength >= 0 && text.length > maxLength) {
                            text.substring(0, maxLength)
                        } else {
                            text
                        }
                        node.props.stringOrNull("onChange")?.let { onChange ->
                            resolved.target.dispatch(
                                UiEvent(
                                    instanceId = tree.instanceId,
                                    revision = tree.revision,
                                    nodeId = node.id,
                                    eventType = "change",
                                    handlerId = onChange,
                                    payload = buildJsonObject { put("value", clamped) },
                                ),
                            )
                        }
                        if (command.args.boolOrNull("submit") == true) {
                            node.props.stringOrNull("onSubmit")?.let { onSubmit ->
                                resolved.target.dispatch(
                                    UiEvent(
                                        instanceId = tree.instanceId,
                                        revision = tree.revision,
                                        nodeId = node.id,
                                        eventType = "submit",
                                        handlerId = onSubmit,
                                        payload = buildJsonObject { put("value", clamped) },
                                    ),
                                )
                            }
                        }
                        DebugCommandResultPayload.success(
                            command.id,
                            buildJsonObject {
                                put("updated", true)
                                put("nodeId", node.id)
                            },
                        )
                    }
                    "Picker" -> {
                        val onChange = node.props.stringOrNull("onChange")
                            ?: return DebugCommandResultPayload.failure(
                                command.id,
                                DebugError(DebugErrorCode.UNAVAILABLE, "Picker has no onChange handler"),
                            )
                        resolved.target.dispatch(
                            UiEvent(
                                instanceId = tree.instanceId,
                                revision = tree.revision,
                                nodeId = node.id,
                                eventType = "change",
                                handlerId = onChange,
                                payload = buildJsonObject { put("value", text) },
                            ),
                        )
                        DebugCommandResultPayload.success(
                            command.id,
                            buildJsonObject {
                                put("updated", true)
                                put("nodeId", node.id)
                            },
                        )
                    }
                    "Slider" -> {
                        val num = text.toDoubleOrNull()
                        if (num == null || !num.isFinite()) {
                            return DebugCommandResultPayload.failure(
                                command.id,
                                DebugError(DebugErrorCode.INVALID_ARGUMENT, "Slider input must be a finite number"),
                            )
                        }
                        val onChange = node.props.stringOrNull("onChange")
                            ?: return DebugCommandResultPayload.failure(
                                command.id,
                                DebugError(DebugErrorCode.UNAVAILABLE, "Slider has no onChange handler"),
                            )
                        val minVal = node.props.doubleOrNull("min") ?: 0.0
                        val rawMax = node.props.doubleOrNull("max") ?: 1.0
                        val maxVal = if (rawMax > minVal) rawMax else minVal + 1.0
                        val clamped = num.coerceIn(minVal, maxVal)
                        resolved.target.dispatch(
                            UiEvent(
                                instanceId = tree.instanceId,
                                revision = tree.revision,
                                nodeId = node.id,
                                eventType = "change",
                                handlerId = onChange,
                                payload = buildJsonObject { put("value", clamped) },
                            ),
                        )
                        DebugCommandResultPayload.success(
                            command.id,
                            buildJsonObject {
                                put("updated", true)
                                put("nodeId", node.id)
                            },
                        )
                    }
                    else -> DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.INVALID_ARGUMENT, "Node '${node.type}' does not accept input"),
                    )
                }
            }
        }
    }

    private fun handleScroll(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val resolved = resolveRef(command)) {
            is RefResolution.Failure -> DebugCommandResultPayload.failure(command.id, resolved.error)
            is RefResolution.Success -> {
                val node = resolved.node
                val tree = resolved.tree
                if (node.props.boolOrNull("disabled") == true) {
                    return DebugCommandResultPayload.failure(command.id, DebugError(DebugErrorCode.DENIED, "Element is disabled"))
                }
                val direction = command.args.stringOrNull("direction")
                if (direction !in SCROLL_DIRECTIONS) {
                    return DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.INVALID_ARGUMENT, "direction must be up|down|left|right"),
                    )
                }
                if (direction == "down" && node.type == "List") {
                    node.props.stringOrNull("onEndReached")?.let { onEndReached ->
                        resolved.target.dispatch(
                            UiEvent(
                                instanceId = tree.instanceId,
                                revision = tree.revision,
                                nodeId = node.id,
                                eventType = "endReached",
                                handlerId = onEndReached,
                            ),
                        )
                    }
                }
                DebugCommandResultPayload.success(
                    command.id,
                    buildJsonObject {
                        put("scrolled", true)
                        put("nodeId", node.id)
                        put("direction", direction!!)
                    },
                )
            }
        }
    }

    private fun handleWait(command: DebugCommandEnvelope): DebugCommandResultPayload {
        val text = command.args.stringOrNull("text")
        val testId = command.args.stringOrNull("testId")
        val hasText = !text.isNullOrEmpty()
        val hasTestId = !testId.isNullOrEmpty()
        if (!hasText && !hasTestId) {
            return DebugCommandResultPayload.failure(
                command.id,
                DebugError(DebugErrorCode.INVALID_ARGUMENT, "wait requires text or testId"),
            )
        }
        val timeoutMs = try {
            clampWaitTimeoutMs(command.args.doubleOrNull("timeoutMs"))
        } catch (e: DebugCommandException) {
            return DebugCommandResultPayload.failure(
                command.id,
                DebugError(e.code, e.message, retryable = e.retryable),
            )
        }

        val initialTarget = targetProvider.current()
        val expectedAppId = command.appId ?: command.args.stringOrNull("appId")
        val activeAppId = initialTarget.appId ?: initialTarget.target?.appId
        if (expectedAppId != null && activeAppId != null && expectedAppId != activeAppId) {
            return DebugCommandResultPayload.failure(
                command.id,
                DebugError(DebugErrorCode.DENIED, "Cross-app debug access denied"),
            )
        }

        val deadlineNs = System.nanoTime() + timeoutMs.toLong() * 1_000_000L
        while (!Thread.currentThread().isInterrupted) {
            if (isClosedForBackground) {
                return DebugCommandResultPayload.failure(
                    command.id,
                    DebugError(DebugErrorCode.UNAVAILABLE, "Debug session closed for background"),
                )
            }
            val state = targetProvider.current()
            if (state.isSafeMode) {
                return DebugCommandResultPayload.failure(
                    command.id,
                    DebugError(DebugErrorCode.UNAVAILABLE, "Remote debugging is disabled in Safe Mode"),
                )
            }
            val tree = state.target?.tree
            if (tree != null && treeMatches(tree.root, text, testId)) {
                return DebugCommandResultPayload.success(
                    command.id,
                    buildJsonObject { put("found", true) },
                )
            }
            if (System.nanoTime() >= deadlineNs) break
            try {
                Thread.sleep(25L)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                break
            }
        }

        val targetDesc = if (hasTestId) "testId='$testId'" else "text='$text'"
        return DebugCommandResultPayload.failure(
            command.id,
            DebugError(
                code = DebugErrorCode.TIMEOUT,
                message = "Timed out waiting for $targetDesc",
                retryable = true,
            ),
        )
    }

    private fun handleLogs(command: DebugCommandEnvelope): DebugCommandResultPayload {
        val state = targetProvider.current()
        if (state.isSafeMode) {
            return DebugCommandResultPayload.failure(
                command.id,
                DebugError(DebugErrorCode.UNAVAILABLE, "Remote debugging is disabled in Safe Mode"),
            )
        }
        val target = state.target ?: return DebugCommandResultPayload.failure(
            command.id,
            DebugError(DebugErrorCode.UNAVAILABLE, "No active app instance"),
        )
        val resolvedAppId = state.appId ?: target.appId
        val expectedAppId = command.appId ?: command.args.stringOrNull("appId")
        if (expectedAppId != null && resolvedAppId != null && expectedAppId != resolvedAppId) {
            return DebugCommandResultPayload.failure(
                command.id,
                DebugError(DebugErrorCode.DENIED, "Cross-app debug access denied"),
            )
        }

        val rawLimit = command.args.intOrNull("limit") ?: DebugProtocol.LOG_LIMIT
        val limit = rawLimit.coerceIn(0, DebugProtocol.LOG_LIMIT)
        val rawEntries = if (limit == 0) emptyList() else (logSource?.recentLogs(resolvedAppId, limit) ?: emptyList())
        val scoped = rawEntries.filter { entry ->
            resolvedAppId == null || entry.appId == resolvedAppId
        }.takeLast(limit)

        val encoded = JsonArray(
            scoped.map { entry ->
                buildJsonObject {
                    put("timestamp", entry.timestampIso)
                    put("level", entry.level)
                    put("message", entry.message)
                }
            },
        )
        return DebugCommandResultPayload.success(
            command.id,
            buildJsonObject { put("logs", encoded) },
        )
    }

    private fun handleScreenshot(command: DebugCommandEnvelope): DebugCommandResultPayload {
        return when (val ctx = currentTargetApp(command)) {
            is TargetResolution.Failure -> DebugCommandResultPayload.failure(command.id, ctx.error)
            is TargetResolution.Success -> {
                val source = screenshotSource ?: return DebugCommandResultPayload.failure(
                    command.id,
                    DebugError(DebugErrorCode.UNAVAILABLE, "Screenshot capture is unavailable"),
                )
                try {
                    val rendered = source.capture(DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES)
                    if (rendered.pngBytes.size > DebugProtocol.MAX_PNG_BYTES) {
                        return DebugCommandResultPayload.failure(
                            command.id,
                            DebugError(DebugErrorCode.QUOTA, "Screenshot exceeds 1.5 MiB limit"),
                        )
                    }
                    DebugCommandResultPayload.success(
                        command.id,
                        buildJsonObject {
                            put("png", Base64.getEncoder().encodeToString(rendered.pngBytes))
                            put("mimeType", "image/png")
                            put("bytes", rendered.pngBytes.size)
                            put("width", rendered.width)
                            put("height", rendered.height)
                        },
                    )
                } catch (e: DebugCommandException) {
                    DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(e.code, e.message, retryable = e.retryable),
                    )
                } catch (e: Exception) {
                    DebugCommandResultPayload.failure(
                        command.id,
                        DebugError(DebugErrorCode.INTERNAL, e.message ?: "Screenshot failed"),
                    )
                }
            }
        }
    }

    companion object {
        private const val BACKGROUND_CLOSED_MESSAGE =
            "Debug session closed for background; start a new session to resume remote debugging"

        private val SCROLL_DIRECTIONS = setOf("up", "down", "left", "right")

        /** Byte-compatible server key with Apple's `DebugSessionClient.serverKey(for:)`. */
        @JvmStatic
        fun serverKey(session: DebugServerSession): String {
            val serverId = session.serverId?.trim()
            if (!serverId.isNullOrEmpty()) {
                return "serverId:$serverId"
            }
            val uri = runCatching { URI(session.serverUrl) }.getOrNull()
            val scheme = uri?.scheme?.lowercase(Locale.ROOT)
            val host = uri?.host?.lowercase(Locale.ROOT)
            if (!scheme.isNullOrEmpty() && !host.isNullOrEmpty()) {
                val port = if (uri.port >= 0) uri.port else 443
                return "origin:$scheme://$host:$port"
            }
            return "url:${session.serverUrl}"
        }

        @JvmStatic
        @Throws(DebugCommandException::class)
        fun clampWaitTimeoutMs(rawValue: Double?): Int {
            if (rawValue == null) return DebugProtocol.DEFAULT_WAIT_MS
            if (!rawValue.isFinite() || rawValue < 0.0) {
                throw DebugCommandException(DebugErrorCode.INVALID_ARGUMENT, "Invalid wait timeoutMs")
            }
            return rawValue.coerceIn(DebugProtocol.MIN_WAIT_MS.toDouble(), DebugProtocol.MAX_WAIT_MS.toDouble()).roundToInt()
        }

        /**
         * Scales PNG output down by 0.7× per step (at most 12 attempts, stopping once dimensions fall
         * to ≤32 px) until the encoded byte count fits within [maxBytes], throwing QUOTA otherwise.
         */
        @JvmStatic
        @JvmOverloads
        @Throws(DebugCommandException::class)
        fun downscaleToFit(
            initialWidth: Int,
            initialHeight: Int,
            maxBytes: Int = DebugProtocol.MAX_ENVELOPE_SAFE_PNG_BYTES,
            pngProducer: (width: Int, height: Int) -> ByteArray,
        ): RenderedScreenshot {
            val limit = maxBytes.coerceIn(1, DebugProtocol.MAX_PNG_BYTES)
            var width = initialWidth.coerceAtLeast(1)
            var height = initialHeight.coerceAtLeast(1)
            var png = pngProducer(width, height)
            var attempts = 0
            while (png.size > limit && (width > 32 || height > 32) && attempts < 12) {
                attempts++
                val nextWidth = floor(width * 0.7).toInt().coerceAtLeast(1)
                val nextHeight = floor(height * 0.7).toInt().coerceAtLeast(1)
                if (nextWidth == width && nextHeight == height) break
                width = nextWidth
                height = nextHeight
                png = pngProducer(width, height)
            }
            if (png.size > limit) {
                throw DebugCommandException(
                    DebugErrorCode.QUOTA,
                    "Screenshot PNG size (${png.size} B) exceeds $limit B limit",
                )
            }
            return RenderedScreenshot(png, width, height)
        }

        private fun backoffDelayMs(schedule: List<Long>, attempt: Int): Long {
            if (schedule.isEmpty()) return 0L
            return schedule[attempt.coerceIn(0, schedule.lastIndex)]
        }

        private fun treeMatches(node: UiNode, text: String?, testId: String?): Boolean {
            if (node.props.boolOrNull("hidden") == true) return false
            if (node.type == "Modal" && node.props.boolOrNull("open") != true) return false
            if (!testId.isNullOrEmpty() && node.props.stringOrNull("testId") == testId) return true
            if (!text.isNullOrEmpty() && inferLabel(node).contains(text)) return true
            return node.children.any { treeMatches(it, text, testId) }
        }

        private fun inferRole(node: UiNode): String = when (node.type) {
            "Button", "NavigationLink" -> "button"
            "TextInput" -> "textbox"
            "Toggle" -> "switch"
            "Picker" -> "combobox"
            "Slider" -> "slider"
            "Progress" -> "progressbar"
            "List" -> "list"
            "Modal" -> "dialog"
            "Image", "Icon" -> "image"
            "Text" -> "text"
            else -> node.type.lowercase(Locale.ROOT)
        }

        private fun inferLabel(node: UiNode): String {
            for (key in LABEL_KEYS) {
                node.props.stringOrNull(key)?.let { return it }
            }
            return ""
        }

        private val LABEL_KEYS = listOf(
            "accessibilityLabel", "label", "text", "title", "placeholder", "name", "asset",
        )

        private fun inferValue(node: UiNode): JsonElement? {
            val v = node.props["value"] ?: return null
            return if (v is JsonPrimitive) v else null
        }

        private fun inferState(node: UiNode): String? {
            if (node.props.boolOrNull("hidden") == true) return "hidden"
            if (node.props.boolOrNull("disabled") == true) return "disabled"
            if (node.type == "Modal") {
                return if (node.props.boolOrNull("open") == true) "open" else "closed"
            }
            return null
        }

        private fun JsonObject.stringOrNull(key: String): String? =
            (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content

        private fun JsonObject.boolOrNull(key: String): Boolean? =
            (this[key] as? JsonPrimitive)?.booleanOrNull

        private fun JsonObject.intOrNull(key: String): Int? =
            (this[key] as? JsonPrimitive)?.intOrNull

        private fun JsonObject.doubleOrNull(key: String): Double? =
            (this[key] as? JsonPrimitive)?.doubleOrNull
    }
}
