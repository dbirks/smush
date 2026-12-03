package com.smush.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.compose.ui.platform.LocalLifecycleOwner
import androidx.compose.foundation.layout.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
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
        setContent { MaterialTheme { Shell(safe, demo) } }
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
            RenderNode(tree.root) { _, _, _, _ -> }
            SideEffect { rendered() }
        }
        Column(Modifier.fillMaxSize()) {
            Box { Button(onClick = { menu = true }) { Text("Menu") }; DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                listOf("Apps", "Safe mode", "Pair server", "Sync", "Wipe app data", "Diagnostics", "Version").forEach { name -> DropdownMenuItem(text = { Text(name) }, onClick = { screen = name; menu = false }) }
            } }
            when (screen) {
                "Demo" -> if (demo != null) Demo(demo)
                "Apps" -> Column {
                    Text("Apps")
                    if (apps.isEmpty()) Text("No installed apps")
                    apps.forEach { (id, name) -> Button(onClick = { selected = id; screen = "App" }) { Text(name) } }
                    Button(enabled = !syncing, onClick = { sync() }) { Text("Sync now") }
                    Text(syncStatus)
                }
                "Safe mode" -> Column { Text("Safe mode"); Text("No installed apps") }
                "App" -> selected?.let { id -> repository.bundle(id)?.let { AppInstance(id, it) } ?: Text("Release unavailable") }
                "Wipe app data" -> Column { Text("Wipe local app data"); apps.forEach { (id, name) -> Button(onClick = { repository.wipe(id); syncStatus = "Wiped $name" }) { Text("Wipe $name") } }; Text(syncStatus) }
                "Sync" -> Column { Button(enabled = !syncing, onClick = { sync() }) { Text("Sync now") }; Text(syncStatus) }
                "Pair server" -> Pairing()
                "Version" -> Text("Smush 0.1")
                "Diagnostics" -> Text("Device key security: ${runCatching { DeviceKey.getOrCreate("smush.device").securityLevel }.getOrElse { "unavailable" }}")
                else -> Text("Sync is not configured")
            }
        }
    }
    @Composable fun Pairing() {
        var url by remember { mutableStateOf("") }
        var status by remember { mutableStateOf("") }
        var busy by remember { mutableStateOf(false) }
        val active = remember { AtomicBoolean(true) }
        DisposableEffect(Unit) { onDispose { active.set(false) } }
        Column {
            Text("Pair server")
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
        lateinit var dispatcher: BridgeDispatcher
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
        dispatcher = remember(engine) { BridgeDispatcher({
            CapabilityBroker(storage, repository.grants(appId), { buildJsonObject { put("platform", "android") } }, {}, {})
        }) { response -> runCatching { engine.deliver(response) } } }
        DisposableEffect(engine) {
            engine.eval(source).thenCompose { engine.start() }.exceptionally { activity.runOnUiThread { error = it.message }; null }
            onDispose { dispatcher.close(); engine.close(); storage.close() }
        }
        error?.let { Text("Runtime error: $it") }
        tree?.let { current -> RenderNode(current.root, asset = { HostRepository(activity).asset(appId, it) }) { node, type, handler, payload ->
            val event = buildJsonObject { put("type", "ui.event"); put("event", Json.encodeToJsonElement(UiEvent(current.instanceId, current.revision, node.id, type, handler, payload))) }
            engine.deliver(event.toString())
        } } ?: Text("Loading…")
    }
}
