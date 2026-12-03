package com.smush.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.compose.ui.platform.LocalLifecycleOwner
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.smush.core.*
import com.smush.quickjs.QuickJsEngine
import kotlinx.serialization.json.*
import java.security.interfaces.ECPublicKey
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread
import kotlinx.coroutines.delay

class MainActivity : ComponentActivity() {
    companion object { private val recovered = AtomicBoolean(false) }
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (recovered.compareAndSet(false, true)) HostRepository(this).recoverOnStartup()
        val safe = intent.getBooleanExtra("smush.safeMode", false)
        val demo = intent.getStringExtra("smush.demo")?.takeIf { it == "hello" || it == "counter" }
        setContent {
            MaterialTheme {
                Surface(modifier = Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
                    Shell(safe, demo)
                }
            }
        }
    }
    @Composable fun Shell(safe: Boolean, demo: String?) {
        var screen by remember { mutableStateOf(if (safe) "Safe mode" else if (demo != null) "Demo" else "Apps") }
        var menu by remember { mutableStateOf(false) }
        var candidate by remember { mutableStateOf<Pair<UiTree, () -> Unit>?>(null) }
        val repository = remember { HostRepository(this) { tree, rendered ->
            runOnUiThread { candidate = tree to rendered }
        } }
        var apps by remember { mutableStateOf(repository.installedWithRoles()) }
        val recovery = remember {
            val prefs = getSharedPreferences("launcher-recovery", MODE_PRIVATE)
            LauncherRecovery({ prefs.getInt("failures", 0) }, { check(prefs.edit().putInt("failures", it).commit()) })
        }
        var selected by remember { mutableStateOf<String?>(null) }
        var syncStatus by remember { mutableStateOf("") }
        var syncing by remember { mutableStateOf(false) }
        val launcher = apps.firstOrNull { it.isLauncher }
        fun openLauncherOrApps() {
            if (launcher != null && recovery.mayAutoLaunch) { selected = launcher.id; screen = "App" }
            else screen = "Apps"
        }
        LaunchedEffect(Unit) { if (!safe && demo == null) openLauncherOrApps() }
        fun sync() {
            if (syncing) return
            syncing = true
            thread {
                val result = runCatching { repository.sync() }
                runOnUiThread {
                    apps = repository.installedWithRoles()
                    syncStatus = result.exceptionOrNull()?.message ?: "Sync complete"
                    syncing = false
                    candidate = null
                }
            }
        }
        val owner = LocalLifecycleOwner.current
        DisposableEffect(owner) {
            val observer = LifecycleEventObserver { _, event -> if (event == Lifecycle.Event.ON_RESUME && CredentialStore(this@MainActivity).read() != null) sync() }
            owner.lifecycle.addObserver(observer)
            onDispose { owner.lifecycle.removeObserver(observer) }
        }
        candidate?.let { (tree, rendered) ->
            RenderTree(tree) { _, _, _, _ -> }
            SideEffect { rendered() }
        }
        Column(Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing)) {
            Box(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 8.dp)) {
                Button(onClick = { menu = true }) { Text("Menu") }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    listOf("Apps", "Safe mode", "Pair server", "Sync", "Wipe app data", "Diagnostics", "Version").forEach { name -> DropdownMenuItem(text = { Text(name) }, onClick = { screen = name; menu = false }) }
                }
            }
            Box(Modifier.fillMaxWidth().weight(1f)) {
                when (screen) {
                    "Demo" -> if (demo != null) Demo(demo)
                    "Apps" -> ShellColumn {
                        Text("Apps", style = MaterialTheme.typography.headlineSmall)
                        if (apps.isEmpty()) Text("No installed apps")
                        apps.forEach { app -> Button(onClick = { selected = app.id; screen = "App" }) { Text(app.name) } }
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
                    try {
                        val pair = DeviceKey.getOrCreate("smush.device").pair
                        val api = ApiClient(address, pair)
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
                                val saved = buildJsonObject { put("server", address); put("credentials", tokens) }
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
                    } catch (e: Exception) { update("Pairing failed: ${e.message ?: "request error"}") }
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
        val active = remember { AtomicBoolean(true) }
        val activity = this
        fun fail(message: String) { activity.runOnUiThread { if (active.get() && error == null) error = message } }
        val storage = remember(appId) { AppStorage(this, appId) }
        val repository = remember(appId) { HostRepository(this) }
        lateinit var dispatcher: HostBridge
        val engine = remember(appId, source) { QuickJsEngine { message ->
            try {
                val obj = Json.parseToJsonElement(message).jsonObject
                when (obj["type"]?.jsonPrimitive?.content) {
                    "bridge.request" -> dispatcher.post(message)
                    "fatal" -> fail(obj["message"]?.jsonPrimitive?.content ?: "App failed")
                    "ui.commit" -> {
                        val candidate = decodeUiCommit(obj)
                        require(TreeValidator.validate(candidate)) { "Invalid UI tree" }
                        activity.runOnUiThread { if (active.get() && error == null) tree = candidate }
                    }
                }
            } catch (e: Exception) { fail(e.message ?: "Invalid guest message") }
        } }
        dispatcher = remember(engine) { HostBridge(storage, { repository.grants(appId) }, repository.outboxBridge(appId)) { response -> runCatching { engine.deliver(response) } } }
        DisposableEffect(engine) {
            onBoot?.invoke()
            engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS)
                .thenCompose { engine.eval(source) }
                .thenCompose { engine.start() }
                .handle { _, failure -> failure }
                .thenCompose { failure -> engine.setSliceMs(0).handle { _, resetFailure -> failure ?: resetFailure } }
                .thenAccept { failure -> if (failure != null) fail(failure.message ?: "App failed to start") }
            onDispose { active.set(false); dispatcher.close(); engine.close(); storage.close() }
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
