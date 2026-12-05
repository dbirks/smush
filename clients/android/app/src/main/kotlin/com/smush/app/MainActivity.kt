package com.smush.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.compose.ui.platform.LocalLifecycleOwner
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.boundsInWindow
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import kotlinx.serialization.json.*
import java.lang.ref.WeakReference
import java.security.interfaces.ECPublicKey
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlin.concurrent.thread
import kotlin.math.roundToInt
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow

class MainActivity : ComponentActivity() {
    companion object {
        private val recovered = AtomicBoolean(false)
        /** Semantics tag of the isolated boot-health surface; carries no candidate content. */
        internal const val HEALTH_CANDIDATE_TAG = "smush.health-candidate"
        /** More than any watch or phone viewport: puts the candidate surface outside the window. */
        private val CandidateOffScreen = 10_000.dp
    }

    /**
     * NATIVE-003: the release generation that `HostRepository.sync` is currently boot-health-checking.
     * The candidate is published to [healthCandidates] and composed by [HealthCandidateSurface], which
     * is invisible and non-interactive; it never becomes `screen` state, never joins the live UI's
     * subtree and never writes to the running app, so a candidate cannot cover or drive it.
     */
    private val candidateSlot = HealthCandidateSlot()
    private val healthCandidates = MutableStateFlow<HealthCandidateSlot.Pending?>(null)

    /**
     * Candidate render sink handed to `HostRepository`; `BootHealth` calls it for every validated
     * `ui.commit`. The second argument runs when the isolated surface has composed that commit.
     * `internal` so instrumentation can publish a candidate through this same production seam.
     */
    internal val healthCandidateSink: (UiTree, () -> Unit) -> Unit = { tree, rendered ->
        runOnUiThread { healthCandidates.value = candidateSlot.publish(tree, rendered) }
    }

    internal lateinit var remoteDebuggingStore: RemoteDebuggingStore
        private set
    internal lateinit var debugSessionStore: DebugSessionStore
        private set
    internal lateinit var screenshotCapture: WindowScreenshotCapture
        private set
    internal lateinit var debugSessionClient: DebugSessionClient
        private set
    internal lateinit var hostUI: AndroidHostUI
        private set

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (::hostUI.isInitialized) hostUI.onPermissionResult(granted)
    }

    private val speechLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        if (::hostUI.isInitialized) hostUI.onSpeechActivityResult(result.resultCode, result.data)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (recovered.compareAndSet(false, true)) HostRepository(this).recoverOnStartup()
        val safe = intent.getBooleanExtra("smush.safeMode", false)
        val demo = intent.getStringExtra("smush.demo")?.takeIf { it == "hello" || it == "counter" }
        DebugTargets.isSafeMode = safe
        DebugTargets.surfaceRectInWindow = null
        DebugTargets.activityRef = WeakReference(this)
        hostUI = AndroidHostUI(
            context = applicationContext,
            activity = this,
            permissionLauncher = permissionLauncher,
            speechLauncher = speechLauncher,
        )
        remoteDebuggingStore = SharedPrefsRemoteDebuggingStore(this)
        debugSessionStore = CredentialDebugSessionStore(this)
        screenshotCapture = WindowScreenshotCapture({ DebugTargets.activityRef?.get() })
        debugSessionClient = DebugSessionClient(
            sessionStore = debugSessionStore,
            deviceKeyProvider = { runCatching { DeviceKey.getOrCreate("smush.device").pair }.getOrNull() },
            targetProvider = { DebugTargets.targetState() },
            screenshotSource = screenshotCapture,
            logSource = DebugTargets.logRing,
        )
        setContent {
            MaterialTheme {
                Surface(modifier = Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
                    Shell(safe, demo)
                }
            }
        }
    }

    override fun onDestroy() {
        if (::hostUI.isInitialized) {
            hostUI.clearActivity(this)
        }
        if (::debugSessionClient.isInitialized) {
            debugSessionClient.setEnabled(false)
        }
        if (DebugTargets.activityRef?.get() === this) {
            DebugTargets.activityRef = null
            DebugTargets.surfaceRectInWindow = null
        }
        super.onDestroy()
    }
    @Composable fun Shell(safe: Boolean, demo: String?) {
        var screen by remember { mutableStateOf(if (safe) "Safe mode" else if (demo != null) "Demo" else "Apps") }
        var menu by remember { mutableStateOf(false) }
        var candidate by remember { mutableStateOf<HealthCandidateSlot.Pending?>(null) }
        LaunchedEffect(Unit) { healthCandidates.collect { candidate = it } }
        val repository = remember { HostRepository(this, healthCandidateSink) }
        var apps by remember { mutableStateOf(repository.installedWithRoles()) }
        val recovery = remember {
            val prefs = getSharedPreferences("launcher-recovery", MODE_PRIVATE)
            LauncherRecovery({ prefs.getInt("failures", 0) }, { check(prefs.edit().putInt("failures", it).commit()) })
        }
        var selected by remember { mutableStateOf<String?>(null) }
        var syncStatus by remember { mutableStateOf("") }
        var syncing by remember { mutableStateOf(false) }
        val inSafeMode = safe || screen == "Safe mode"
        var debugSessionActive by remember { mutableStateOf(debugSessionClient.isEnabled) }
        var remoteDebuggingEnabled by remember { mutableStateOf(false) }
        var pairedSession by remember { mutableStateOf(debugSessionStore.load()) }
        DisposableEffect(debugSessionClient) {
            val unsubscribe = debugSessionClient.addStateListener {
                runOnUiThread { debugSessionActive = debugSessionClient.isEnabled }
            }
            onDispose { unsubscribe() }
        }
        fun refreshDebugPreference() {
            val session = debugSessionStore.load()
            pairedSession = session
            if (session == null || !session.isPaired) {
                remoteDebuggingEnabled = false
                debugSessionClient.setEnabled(false)
                return
            }
            val key = DebugSessionClient.serverKey(session)
            val saved = remoteDebuggingStore.isEnabled(key)
            remoteDebuggingEnabled = saved && debugSessionClient.isEnabled && !inSafeMode
            if (!saved || inSafeMode) {
                debugSessionClient.setEnabled(false)
            }
        }
        fun setRemoteDebuggingEnabled(enabled: Boolean) {
            val session = debugSessionStore.load()
            pairedSession = session
            if (session == null || !session.isPaired) {
                remoteDebuggingEnabled = false
                debugSessionClient.setEnabled(false)
                return
            }
            val key = DebugSessionClient.serverKey(session)
            remoteDebuggingStore.setEnabled(enabled, key)
            remoteDebuggingEnabled = enabled
            if (enabled && !inSafeMode) {
                debugSessionClient.startSession(explicit = true)
            } else {
                debugSessionClient.setEnabled(false)
            }
        }
        LaunchedEffect(inSafeMode) {
            DebugTargets.isSafeMode = inSafeMode
            refreshDebugPreference()
        }
        val activeToast by hostUI.toastState.collectAsState()
        val pendingAlert by hostUI.alertState.collectAsState()
        val activeRecording by hostUI.recordingState.collectAsState()
        val launcher = apps.firstOrNull { it.isLauncher }
        fun openLauncherOrApps() {
            hostUI.clearOverlays()
            if (launcher != null && recovery.mayAutoLaunch) {
                hostUI.resetNavigation(launcher.id)
                hostUI.setActiveApp(launcher.id)
                selected = launcher.id
                screen = "App"
            } else {
                hostUI.setActiveApp(null)
                screen = "Apps"
            }
        }
        DisposableEffect(hostUI) {
            hostUI.attachNavigationHost(
                NavigationHostCallbacks(
                    isSafeMode = { inSafeMode },
                    openApp = { targetAppId, targetScreen, targetParams ->
                        if (inSafeMode) throw CapabilityException("UNAVAILABLE", "Cannot open apps in Safe Mode")
                        val installId = repository.resolveInstallId(targetAppId)
                            ?: throw CapabilityException("NOT_FOUND", "App not installed: $targetAppId")
                        if (repository.bundle(installId) == null) {
                            throw CapabilityException("NOT_FOUND", "App bundle unavailable: $targetAppId")
                        }
                        apps = repository.installedWithRoles()
                        hostUI.clearOverlays()
                        hostUI.resetNavigation(installId, targetScreen ?: "root", targetParams)
                        hostUI.setActiveApp(installId)
                        selected = installId
                        screen = "App"
                    },
                ),
            )
            onDispose { hostUI.clearNavigationHost() }
        }
        LaunchedEffect(Unit) {
            if (!safe && demo == null) openLauncherOrApps()
            else if (demo != null && !safe) hostUI.setActiveApp("demo:$demo")
        }
        fun sync() {
            if (syncing) return
            syncing = true
            thread {
                val result = runCatching { repository.sync() }
                runOnUiThread {
                    apps = repository.installedWithRoles()
                    // A pin failure has no trustworthy response to describe, so it is named instead of
                    // echoing whatever the transport layer produced (NATIVE-002).
                    val failure = result.exceptionOrNull()
                    syncStatus = if (failure != null && hasPinMismatch(failure)) PairingLink.PIN_MISMATCH_MESSAGE
                        else failure?.message ?: "Sync complete"
                    syncing = false
                    // One recomposition here refreshes `apps`; the running app below re-keys on
                    // (appId, bundle source) only, so a promoted generation switches it exactly once
                    // and a failed candidate — whose pointer was rolled back — keeps it running.
                    candidateSlot.clear()
                    healthCandidates.value = null
                }
            }
        }
        val owner = LocalLifecycleOwner.current
        DisposableEffect(owner) {
            val observer = LifecycleEventObserver { _, event ->
                when (event) {
                    Lifecycle.Event.ON_START -> refreshDebugPreference()
                    Lifecycle.Event.ON_RESUME -> if (CredentialStore(this@MainActivity).read() != null) sync()
                    Lifecycle.Event.ON_STOP -> debugSessionClient.closeForBackground()
                    else -> Unit
                }
            }
            owner.lifecycle.addObserver(observer)
            onDispose { owner.lifecycle.removeObserver(observer) }
        }
        // The candidate composes first, i.e. behind the live UI in both draw and hit-test order, and
        // the live UI fills the same area, so it can neither be seen nor reached.
        Box(Modifier.fillMaxSize()) {
            candidate?.let { HealthCandidateSurface(it) }
            Column(Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing)) {
                if (debugSessionActive && !inSafeMode) {
                    DebugSessionBanner()
                }
                Box(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 8.dp)) {
                    Button(onClick = { pairedSession = debugSessionStore.load(); menu = true }) { Text("Menu") }
                    DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                        listOf("Apps", "Safe mode", "Pair server", "Sync", "Wipe app data", "Diagnostics", "Version").forEach { name ->
                            DropdownMenuItem(
                                text = { Text(name) },
                                onClick = {
                                    hostUI.clearOverlays()
                                    hostUI.setActiveApp(if (name == "Demo" && demo != null) "demo:$demo" else null)
                                    screen = name
                                    menu = false
                                },
                            )
                        }
                        HorizontalDivider()
                        val canToggleDebug = !inSafeMode && pairedSession?.isPaired == true
                        DropdownMenuItem(
                            text = { Text("Remote debugging") },
                            trailingIcon = { Text(if (remoteDebuggingEnabled) "On" else "Off") },
                            enabled = canToggleDebug,
                            modifier = Modifier.testTag("menu-remote-debugging"),
                            onClick = {
                                menu = false
                                setRemoteDebuggingEnabled(!remoteDebuggingEnabled)
                            },
                        )
                    }
                }
                Box(
                    Modifier
                        .fillMaxWidth()
                        .weight(1f)
                        .onGloballyPositioned { coords ->
                            val b = coords.boundsInWindow()
                            DebugTargets.surfaceRectInWindow = android.graphics.Rect(
                                b.left.roundToInt(),
                                b.top.roundToInt(),
                                b.right.roundToInt(),
                                b.bottom.roundToInt(),
                            )
                        }
                ) {
                    when (screen) {
                        "Demo" -> if (demo != null) Demo(demo)
                        "Apps" -> ShellColumn {
                            Text("Apps", style = MaterialTheme.typography.headlineSmall)
                            if (apps.isEmpty()) Text("No installed apps")
                            apps.forEach { app ->
                                Button(onClick = {
                                    hostUI.clearOverlays()
                                    hostUI.resetNavigation(app.id)
                                    hostUI.setActiveApp(app.id)
                                    selected = app.id
                                    screen = "App"
                                }) { Text(app.name) }
                            }
                            Button(enabled = !syncing, onClick = { sync() }) { Text("Sync now") }
                            if (syncStatus.isNotEmpty()) Text(syncStatus)
                        }
                        "Safe mode" -> ShellColumn {
                            Text("Safe mode", style = MaterialTheme.typography.headlineSmall)
                            Text("No installed apps")
                        }
                        "App" -> selected?.let { id -> repository.bundle(id)?.let { source ->
                            val isLauncher = apps.any { it.id == id && it.isLauncher }
                            AppInstance(id, source, onBack = { if (isLauncher) screen = "Apps" else openLauncherOrApps() },
                                onBoot = if (isLauncher) ({ recovery.begin() }) else null,
                                onHealthy = if (isLauncher) ({ recovery.healthy() }) else null,
                                onFailure = if (isLauncher) ({ fatal -> recovery.failed(fatal) }) else null,
                                onRecovery = { screen = "Apps" })
                        } ?: ShellColumn { Text("Release unavailable"); Button(onClick = { screen = "Apps" }) { Text("Apps") } } }
                        "Wipe app data" -> ShellColumn {
                            Text("Wipe local app data", style = MaterialTheme.typography.headlineSmall)
                            apps.forEach { app -> Button(onClick = { repository.wipe(app.id); syncStatus = "Wiped ${app.name}" }) { Text("Wipe ${app.name}") } }
                            if (syncStatus.isNotEmpty()) Text(syncStatus)
                        }
                        "Sync" -> ShellColumn {
                            Button(enabled = !syncing, onClick = { sync() }) { Text("Sync now") }
                            if (syncStatus.isNotEmpty()) Text(syncStatus)
                        }
                        "Pair server" -> Pairing()
                        "Version" -> ShellColumn { Text("Smush 0.1") }
                        "Diagnostics" -> ShellColumn { Text("Device key security: ${runCatching { DeviceKey.getOrCreate("smush.device").securityLevel }.getOrElse { "unavailable" }}") }
                        else -> ShellColumn { Text("Sync is not configured") }
                    }
                }
            }
            activeToast?.let { toast ->
                val containerColor = when (toast.kind) {
                    "failure" -> MaterialTheme.colorScheme.errorContainer
                    "warning" -> MaterialTheme.colorScheme.tertiaryContainer
                    else -> MaterialTheme.colorScheme.inverseSurface
                }
                val contentColor = when (toast.kind) {
                    "failure" -> MaterialTheme.colorScheme.onErrorContainer
                    "warning" -> MaterialTheme.colorScheme.onTertiaryContainer
                    else -> MaterialTheme.colorScheme.inverseOnSurface
                }
                Snackbar(
                    modifier = Modifier
                        .align(Alignment.BottomCenter)
                        .windowInsetsPadding(WindowInsets.safeDrawing)
                        .padding(horizontal = 16.dp, vertical = 12.dp)
                        .testTag("smush-host-toast"),
                    containerColor = containerColor,
                    contentColor = contentColor,
                ) {
                    Text(toast.message)
                }
            }
            pendingAlert?.let { alert ->
                AlertDialog(
                    onDismissRequest = { hostUI.resolvePendingAlert(null, alertId = alert.id) },
                    title = { Text(alert.title) },
                    text = alert.message?.takeIf { it.isNotEmpty() }?.let { msg -> { Text(msg) } },
                    confirmButton = {
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            alert.buttons.forEachIndexed { index, label ->
                                TextButton(
                                    onClick = { hostUI.resolvePendingAlert(index, alertId = alert.id) },
                                    modifier = Modifier.testTag("smush-host-alert-button-$index"),
                                ) {
                                    Text(label)
                                }
                            }
                        }
                    },
                    modifier = Modifier.testTag("smush-host-alert"),
                )
            }
            activeRecording?.let { recording ->
                Snackbar(
                    modifier = Modifier
                        .align(Alignment.BottomCenter)
                        .windowInsetsPadding(WindowInsets.safeDrawing)
                        .padding(horizontal = 16.dp, vertical = 12.dp)
                        .testTag("smush-host-recording"),
                    action = {
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            TextButton(onClick = { hostUI.resolvePendingRecording(cancelled = true, recordingId = recording.id) }) {
                                Text("Cancel")
                            }
                            TextButton(onClick = { hostUI.resolvePendingRecording(cancelled = false, recordingId = recording.id) }) {
                                Text("Stop")
                            }
                        }
                    },
                ) {
                    Text("Recording audio…")
                }
            }
        }
    }
    /**
     * Isolated surface for a boot-health candidate (NATIVE-003). `BootHealth` counts a validated
     * `ui.commit` as a real UI commit only once the host has composed it, so the candidate must enter
     * the composition tree; nothing else about it may reach the user. Four independent guards, each of
     * which is enough on its own to stop a visible or interactive candidate:
     *
     *  - the container is translated a whole screen-height beyond the top of the window, so no touch
     *    coordinate can ever land on it and nothing of it is on screen (`assertIsNotDisplayed` holds);
     *  - `alpha(0f)` draws nothing, so it cannot cover the active app even if the offset were removed;
     *  - `clearAndSetSemantics { }` on the subtree drops it from the accessibility tree, so it is not
     *    focusable, announces nothing, and cannot be driven by an accessibility or automation client
     *    (only the empty [MainActivity.HEALTH_CANDIDATE_TAG] container stays visible to tests);
     *  - the `pointerInput` blocker consumes every change of a gesture that does reach it, on the
     *    Initial pass (the pass where parents are dispatched before children), and never forwards it,
     *    so the candidate's own clickable nodes cannot observe a touch; `RenderTree` additionally gets
     *    a no-op event handler, so no event could reach the guest engine even if one slipped through.
     *
     * It is still emitted as the first child of the shell `Box` (below the live UI in draw and
     * hit-test order) and laid out at full screen size rather than collapsed, so the health check sees
     * the same constraints the release would get if it were promoted. Nothing in the subtree requests
     * focus, so composing a candidate cannot steal the keyboard either. An open `Modal` stays inside too:
     * `LocalIsolatedRender` makes the renderer compose it inline instead of in a dialog window.
     */
    @Composable private fun HealthCandidateSurface(pending: HealthCandidateSlot.Pending) {
        Box(
            Modifier
                // Offset first: a modifier only sees the placement of modifiers before it, so with
                // the tag ahead of the offset the tagged node (and its bounds) stayed on screen.
                .offset(y = -CandidateOffScreen)
                .fillMaxSize()
                .testTag(MainActivity.HEALTH_CANDIDATE_TAG)
        ) {
            Box(
                Modifier
                    .fillMaxSize()
                    .alpha(0f)
                    .clearAndSetSemantics { }
                    .pointerInput(Unit) {
                        awaitEachGesture {
                            do {
                                val event = awaitPointerEvent(PointerEventPass.Initial)
                                event.changes.forEach { if (!it.isConsumed) it.consume() }
                            } while (event.changes.any { it.pressed })
                        }
                    }
            ) {
                CompositionLocalProvider(LocalIsolatedRender provides true) {
                    // NATIVE-003: the renderer keeps an open `Modal` inside this surface (inline content,
                    // no dialog window) while this is provided.
                    RenderTree(pending.tree) { _, _, _, _ -> }
                }
                SideEffect { candidateSlot.complete(pending.id) }
            }
        }
    }
    @Composable private fun DebugSessionBanner() {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .background(Color(0xFFEF6C00))
                .padding(horizontal = 12.dp, vertical = 4.dp)
                .testTag("debug-session-active"),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = "Remote debugging on",
                color = Color.White,
                style = MaterialTheme.typography.labelMedium,
                fontWeight = FontWeight.SemiBold,
            )
        }
    }
    @Composable private fun ShellColumn(content: @Composable ColumnScope.() -> Unit) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 16.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp, Alignment.Top),
            horizontalAlignment = Alignment.Start,
            content = content
        )
    }
    @Composable fun Pairing() {
        var url by remember { mutableStateOf("") }
        var status by remember { mutableStateOf("") }
        var busy by remember { mutableStateOf(false) }
        val active = remember { AtomicBoolean(true) }
        DisposableEffect(Unit) { onDispose { active.set(false) } }
        ShellColumn {
            Text("Pair server", style = MaterialTheme.typography.headlineSmall)
            OutlinedTextField(value = url, onValueChange = { url = it }, label = { Text("HTTPS server URL") }, enabled = !busy)
            Button(enabled = !busy, onClick = {
                busy = true
                val address = url.trim()
                thread {
                    fun update(message: String) { if (active.get()) runOnUiThread { status = message } }
                    // Either form the console offers: a `smush://pair?v=1&url=…&spki=…` link, or a bare
                    // HTTPS URL, which pins nothing (NATIVE-002).
                    val link = runCatching { PairingLink.parse(address) }.getOrElse {
                        update("Pairing failed: ${it.message ?: "unusable pairing link"}")
                        if (active.get()) runOnUiThread { busy = false }
                        return@thread
                    }
                    try {
                        val pair = DeviceKey.getOrCreate("smush.device").pair
                        val api = ApiClient.create(link.server, pair, link.spkiPin)
                        val enrollment = api.enroll(android.os.Build.MODEL.take(64).ifEmpty { "Android" }, UUID.randomUUID().toString())
                        val phrase = enrollment.getValue("userPhrase").jsonPrimitive.content
                        val fingerprint = Dpop.thumbprint(pair.public as ECPublicKey).take(16).chunked(4).joinToString("-")
                        val code = enrollment.getValue("deviceCode").jsonPrimitive.content
                        var interval = enrollment.getValue("interval").jsonPrimitive.int.coerceAtLeast(5)
                        update("Phrase: $phrase\nFingerprint: $fingerprint\nApprove this device on the server.")
                        while (active.get()) {
                            Thread.sleep(interval * 1000L)
                            try {
                                val tokens = api.poll(code)
                                // The pin is stored next to the server URL it belongs to, in the one
                                // pairing record the app keeps, and only when this pairing carried
                                // one: the record is replaced as a whole, so a re-pair from a plain URL
                                // cannot leave the previous server's pin in force (NATIVE-002).
                                val saved = buildJsonObject {
                                    put("server", link.server)
                                    if (link.spkiPin != null) put("spkiPin", link.spkiPin)
                                    put("credentials", tokens)
                                }
                                CredentialStore(this@MainActivity).write(saved.toString())
                                update("Paired successfully")
                                break
                            } catch (e: ApiException) {
                                when (e.state) {
                                    "authorization_pending" -> Unit
                                    "slow_down" -> interval += 5
                                    "expired_token" -> { update("Pairing expired. Start again."); break }
                                    else -> { update("Pairing failed: ${e.code}"); break }
                                }
                            }
                        }
                    } catch (e: Exception) {
                        update(if (hasPinMismatch(e)) PairingLink.PIN_MISMATCH_MESSAGE else "Pairing failed: ${e.message ?: "request error"}")
                    }
                    if (active.get()) runOnUiThread { busy = false }
                }
            }) { Text("Start pairing") }
            Text(status)
        }
    }
    @Composable fun Demo(name: String) {
        val source = remember(name) { assets.open("$name.js").bufferedReader().use { it.readText() } }
        AppInstance("demo:$name", source)
    }
    @Composable fun AppInstance(appId: String, source: String, onBack: () -> Unit = {},
        onBoot: (() -> Unit)? = null, onHealthy: (() -> Unit)? = null,
        onFailure: ((Boolean) -> Boolean)? = null, onRecovery: () -> Unit = {}) {
        var attempt by remember(appId, source) { mutableIntStateOf(0) }
        key(appId, source, attempt) {
            RunningApp(appId, source, onRetry = { attempt++ }, onBack = onBack, onBoot = onBoot, onHealthy = onHealthy, onFailure = onFailure, onRecovery = onRecovery)
        }
    }
    @Composable private fun RunningApp(appId: String, source: String, onRetry: () -> Unit, onBack: () -> Unit,
        onBoot: (() -> Unit)?, onHealthy: (() -> Unit)?, onFailure: ((Boolean) -> Boolean)?, onRecovery: () -> Unit) {
        var tree by remember { mutableStateOf<UiTree?>(null) }
        var error by remember { mutableStateOf<String?>(null) }
        val latestTree = remember(appId, source) { AtomicReference<UiTree?>(null) }
        val latestError = remember(appId, source) { AtomicReference<String?>(null) }
        val active = remember { AtomicBoolean(true) }
        val activity = this
        fun fail(message: String) {
            // The debug ring keeps the sanitized text and the UI shows the same string, so no
            // unsanitized copy of guest-authored failure text survives in either place. A guest `fatal`
            // frame reaches here as message + stack (see fatalDetail), so the stack is sanitized too.
            val detail = recordFailureLog(appId, message)
            latestError.compareAndSet(null, detail)
            activity.runOnUiThread { if (active.get() && error == null) error = detail }
        }
        val storage = remember(appId) { AppStorage(this, appId) }
        val repository = remember(appId) { HostRepository(this) }
        lateinit var dispatcher: HostBridge
        val engine = remember(appId, source) { QuickJsEngine { message ->
            try {
                val obj = Json.parseToJsonElement(message).jsonObject
                when (obj["type"]?.jsonPrimitive?.content) {
                    "bridge.request" -> dispatcher.post(message)
                    "fatal" -> fail(fatalDetail(obj))
                    "log" -> recordGuestLog(
                        appId,
                        (obj["level"] as? JsonPrimitive)?.contentOrNull,
                        (obj["message"] as? JsonPrimitive)?.contentOrNull,
                    )
                    "ui.commit" -> {
                        val candidate = decodeUiCommit(obj)
                        require(TreeValidator.validate(candidate)) { "Invalid UI tree" }
                        if (active.get() && latestError.get() == null) {
                            latestTree.set(candidate)
                        }
                        activity.runOnUiThread { if (active.get() && error == null) tree = candidate }
                    }
                }
            } catch (e: Exception) { fail(e.message ?: "Invalid guest message") }
        } }
        val serverClient = remember(appId) { repository.serverCapabilityClient() }
        dispatcher = remember(engine) {
            HostBridge(
                storage,
                { repository.grants(appId) },
                repository.outboxBridge(appId),
                appId = appId,
                serverClient = serverClient,
                hostUI = activity.hostUI,
            ) { response ->
                runCatching { engine.deliver(response) }
            }
        }
        val debugTarget = remember(appId, engine) {
            AppDebugTarget(
                appId = appId,
                instanceToken = engine,
                treeProvider = { if (active.get() && latestError.get() == null) latestTree.get() else null },
                dispatcher = { uiEvent ->
                    if (active.get() && latestError.get() == null) {
                        val encoded = encodeUiEvent(uiEvent)
                        runCatching { engine.deliver(encoded.toString()).exceptionally { fail(it.message ?: "App event failed"); null } }
                            .onFailure { fail(it.message ?: "App event failed") }
                    }
                },
            )
        }
        DisposableEffect(engine) {
            DebugTargets.activeTarget = debugTarget
            onBoot?.invoke()
            engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS)
                .thenCompose { engine.eval(source) }
                .thenCompose { engine.start() }
                .handle { _, failure -> failure }
                .thenCompose { failure -> engine.setSliceMs(0).handle { _, resetFailure -> failure ?: resetFailure } }
                .thenAccept { failure -> if (failure != null) fail(failure.message ?: "App failed to start") }
            onDispose {
                active.set(false)
                if (DebugTargets.activeTarget === debugTarget) {
                    DebugTargets.activeTarget = null
                }
                latestTree.set(null)
                debugSessionClient.invalidateRefs()
                dispatcher.close(); engine.close(); storage.close()
            }
        }
        LaunchedEffect(engine) {
            delay(2000)
            if (tree == null && error == null) error = "App did not render a valid UI within 2 seconds"
        }
        var bootComplete by remember { mutableStateOf(false) }
        var failureHandled by remember { mutableStateOf(false) }
        LaunchedEffect(error) {
            if (error != null && !failureHandled && onFailure != null) {
                failureHandled = true
                if (onFailure(error != "App did not render a valid UI within 2 seconds")) onRecovery()
                else onRetry()
            }
        }
        val failure = error
        if (failure != null) {
            FatalErrorView(message = failure, onRetry = onRetry, onBack = onBack)
        } else {
            tree?.let { current ->
                SideEffect { if (!bootComplete) { bootComplete = true; onHealthy?.invoke() } }
                RenderTree(current, asset = { repository.asset(appId, it) }) { node, type, handler, payload ->
                val event = encodeUiEvent(UiEvent(current.instanceId, current.revision, node.id, type, handler, payload))
                runCatching { engine.deliver(event.toString()).exceptionally { fail(it.message ?: "App event failed"); null } }
                    .onFailure { fail(it.message ?: "App event failed") }
            } } ?: ShellColumn { Text("Loading…") }
        }
    }
}

/**
 * Flatten a guest `fatal` frame into the failure text [recordFailureLog] records, matching Apple
 * (`AppInstance.swift`: `stack.map { "\(message)\n\($0)" } ?? message`). The runtime forwards the
 * thrown `Error` stack alongside the message (packages/runtime/src/messaging.ts), and that stack is
 * guest-authored text too, so it is appended and the combined string goes through the same sanitizer
 * and ring clamp as the message. A missing, `null` or non-string `stack` keeps the message alone.
 */
internal fun fatalDetail(obj: JsonObject): String {
    val message = obj["message"]?.jsonPrimitive?.content ?: "App failed"
    val stack = (obj["stack"] as? JsonPrimitive)?.takeIf { it.isString }?.content
    return if (stack == null) message else "$message\n$stack"
}

/**
 * Record one app failure in the debug log ring (AC-23) and return the text the ring kept.
 *
 * `MainActivity`'s `fail()` reaches here with guest-authored text: the guest runtime posts
 * `{"type":"fatal","message":…, "stack":…}` (`packages/runtime/src/messaging.ts`) and a thrown
 * `Error` message is app payload, so the failure line goes through the same sanitizer as `log.*`
 * before the ring keeps it (log-privacy audit F-1/F-5 follow-up; Apple: `AppInstance.recordFailure`).
 * [LogRing.append] clamps the entry afterwards.
 */
internal fun recordFailureLog(appId: String, message: String): String {
    val text = AndroidLogSink.sanitize(message)
    DebugTargets.logRing.append(appId, "error", text)
    return text
}

/** Decode a guest `ui.commit`: the canonical shape is `{"type":"ui.commit","tree":{...}}` (packages/runtime wire.ts). */
internal fun decodeUiCommit(obj: JsonObject): UiTree {
    val raw = obj["tree"]?.takeUnless { it is JsonNull } ?: throw IllegalArgumentException("ui.commit without tree")
    return Json.decodeFromJsonElement<UiTree>(raw)
}

/** Encode `ui.event` with both nested `event` (runtime) and flat fields (hand-written guests). */
internal fun encodeUiEvent(event: UiEvent): JsonObject {
    val encoded = Json.encodeToJsonElement(event).jsonObject
    return buildJsonObject {
        put("type", "ui.event")
        encoded.forEach { (key, value) -> put(key, value) }
        put("event", encoded)
    }
}
