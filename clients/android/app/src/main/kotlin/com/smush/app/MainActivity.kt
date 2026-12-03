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
        var apps by remember { mutableStateOf(repository.installed()) }
        var selected by remember { mutableStateOf<String?>(null) }
        var syncStatus by remember { mutableStateOf("") }
        var syncing by remember { mutableStateOf(false) }
        fun sync() {
            if (syncing) return
            syncing = true
            thread {
                val result = runCatching { repository.sync() }
                runOnUiThread {
                    apps = repository.installed()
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
                        apps.forEach { (id, name) -> Button(onClick = { selected = id; screen = "App" }) { Text(name) } }
                        Button(enabled = !syncing, onClick = { sync() }) { Text("Sync now") }
                        if (syncStatus.isNotEmpty()) Text(syncStatus)
                    }
                    "Safe mode" -> ShellColumn {
                        Text("Safe mode", style = MaterialTheme.typography.headlineSmall)
                        Text("No installed apps")
                    }
                    "App" -> selected?.let { id -> repository.bundle(id)?.let { AppInstance(id, it) } ?: ShellColumn { Text("Release unavailable") } }
                    "Wipe app data" -> ShellColumn {
                        Text("Wipe local app data", style = MaterialTheme.typography.headlineSmall)
                        apps.forEach { (id, name) -> Button(onClick = { repository.wipe(id); syncStatus = "Wiped $name" }) { Text("Wipe $name") } }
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
    @Composable fun AppInstance(appId: String, source: String) {
        var tree by remember { mutableStateOf<UiTree?>(null) }
        var error by remember { mutableStateOf<String?>(null) }
        val activity = this
        val storage = remember(appId) { AppStorage(this, appId) }
        val repository = remember(appId) { HostRepository(this) }
        lateinit var dispatcher: HostBridge
        val engine = remember(appId, source) { QuickJsEngine { message ->
            try {
                val obj = Json.parseToJsonElement(message).jsonObject
                if (obj["type"]?.jsonPrimitive?.content == "bridge.request") dispatcher.post(message)
                if (obj["type"]?.jsonPrimitive?.content == "ui.commit") {
                    val candidate = Json.decodeFromJsonElement<UiTree>(obj["tree"]!!)
                    if (TreeValidator.validate(candidate)) activity.runOnUiThread { tree = candidate }
                }
            } catch (e: Exception) { activity.runOnUiThread { error = e.message } }
        } }
        dispatcher = remember(engine) { HostBridge(storage, { repository.grants(appId) }, repository.outboxBridge(appId)) { response -> runCatching { engine.deliver(response) } } }
        DisposableEffect(engine) {
            engine.eval(source).thenCompose { engine.start() }.exceptionally { activity.runOnUiThread { error = it.message }; null }
            onDispose { dispatcher.close(); engine.close(); storage.close() }
        }
        Column(Modifier.fillMaxSize()) {
            error?.let { Text("Runtime error: $it", Modifier.padding(horizontal = 16.dp, vertical = 4.dp)) }
            tree?.let { current -> RenderTree(current, asset = { HostRepository(activity).asset(appId, it) }) { node, type, handler, payload ->
                val event = buildJsonObject { put("type", "ui.event"); put("event", Json.encodeToJsonElement(UiEvent(current.instanceId, current.revision, node.id, type, handler, payload))) }
                engine.deliver(event.toString())
            } } ?: ShellColumn { Text("Loading…") }
        }
    }
}
