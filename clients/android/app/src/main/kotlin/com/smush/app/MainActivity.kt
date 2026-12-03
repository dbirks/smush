package com.smush.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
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
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val safe = intent.getBooleanExtra("smush.safeMode", false)
        val demo = intent.getStringExtra("smush.demo")?.takeIf { it == "hello" || it == "counter" }
        setContent { MaterialTheme { Shell(safe, demo) } }
    }
    @Composable fun Shell(safe: Boolean, demo: String?) {
        var screen by remember { mutableStateOf(if (safe) "Safe mode" else if (demo != null) "Demo" else "Apps") }
        var menu by remember { mutableStateOf(false) }
        Column(Modifier.fillMaxSize()) {
            Box { Button(onClick = { menu = true }) { Text("Menu") }; DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                listOf("Apps", "Safe mode", "Pair server", "Sync", "Diagnostics", "Version").forEach { name -> DropdownMenuItem(text = { Text(name) }, onClick = { screen = name; menu = false }) }
            } }
            when (screen) {
                "Demo" -> if (demo != null) Demo(demo)
                "Apps", "Safe mode" -> Column { Text(screen); Text("No installed apps") }
                "Pair server" -> Pairing()
                "Version" -> Text("Smush 0.1")
                "Diagnostics" -> Text("Diagnostics: native host")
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
        var tree by remember { mutableStateOf<UiTree?>(null) }
        var error by remember { mutableStateOf<String?>(null) }
        val activity = this
        val engine = remember(name) { QuickJsEngine { message ->
            try {
                val obj = Json.parseToJsonElement(message).jsonObject
                if (obj["type"]?.jsonPrimitive?.content == "ui.commit") {
                    val candidate = Json.decodeFromJsonElement<UiTree>(obj["tree"]!!)
                    if (TreeValidator.validate(candidate)) activity.runOnUiThread { tree = candidate }
                }
            } catch (e: Exception) { activity.runOnUiThread { error = e.message } }
        } }
        DisposableEffect(engine) {
            val source = assets.open("$name.js").bufferedReader().use { it.readText() }
            engine.eval(source).thenCompose { engine.start() }.exceptionally { activity.runOnUiThread { error = it.message }; null }
            onDispose { engine.close() }
        }
        error?.let { Text("Runtime error: $it") }
        tree?.let { current -> RenderNode(current.root) { node, type, handler, payload ->
            val event = buildJsonObject { put("type", "ui.event"); put("event", Json.encodeToJsonElement(UiEvent(current.instanceId, current.revision, node.id, type, handler, payload))) }
            engine.deliver(event.toString())
        } } ?: Text("Loading…")
    }
}
