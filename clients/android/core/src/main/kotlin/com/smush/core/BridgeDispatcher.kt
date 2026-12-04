package com.smush.core

import java.util.concurrent.Executors
import java.util.concurrent.Semaphore
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.serialization.json.*

/**
 * One dispatcher belongs to one trusted host instance and its app-scoped broker.
 *
 * Interactive methods that await user input (`ui.alert`, `voice.dictate`, `voice.record`,
 * `permissions.request`, `notifications.permission`) run on a separate bounded executor so an
 * unanswered prompt never blocks unrelated requests; all other methods preserve strict FIFO
 * ordering on the primary single-thread executor (RR12-004).
 */
class BridgeDispatcher(private val broker: () -> CapabilityBroker, private val deliver: (String) -> Unit) : AutoCloseable {
    private val executor = Executors.newSingleThreadExecutor()
    private val interactiveExecutor = Executors.newFixedThreadPool(INTERACTIVE_THREADS)
    private val slots = Semaphore(256)
    private val closed = AtomicBoolean(false)
    private fun response(id: String, result: JsonElement?, error: String?, message: String = error ?: "") {
        if (closed.get()) return
        val payload = buildJsonObject {
            put("type", "bridge.response")
            put("response", buildJsonObject {
                put("v", 1); put("requestId", id); put("ok", error == null)
                if (error == null) put("result", result ?: JsonNull) else put("error", buildJsonObject {
                    put("code", error); put("message", message); put("retryable", error == "QUOTA")
                })
            })
        }
        if (!closed.get()) deliver(payload.toString())
    }
    fun post(message: String) {
        if (closed.get() || message.toByteArray().size > 1024 * 1024) return
        val request = runCatching {
            val obj = Json.parseToJsonElement(message).jsonObject
            require(obj.getValue("type").jsonPrimitive.content == "bridge.request")
            Json.decodeFromJsonElement<BridgeRequest>(obj.getValue("request"))
        }.getOrNull() ?: return
        if (!slots.tryAcquire()) { response(request.requestId, null, "QUOTA"); return }
        val targetExecutor = if (request.method in INTERACTIVE_METHODS) interactiveExecutor else executor
        try {
            targetExecutor.execute {
                try {
                    if (closed.get()) return@execute
                    require(request.v == 1 && request.methodVersion == 1 && request.requestId.isNotEmpty())
                    response(request.requestId, broker().call(request.method, request.args.jsonObject), null)
                } catch (e: Exception) {
                    val code = (e as? CapabilityException)?.code ?: "INVALID_ARGUMENT"
                    response(request.requestId, null, code, e.message ?: code)
                } finally { slots.release() }
            }
        } catch (_: java.util.concurrent.RejectedExecutionException) { slots.release() }
    }
    override fun close() {
        closed.set(true)
        executor.shutdownNow()
        interactiveExecutor.shutdownNow()
    }

    companion object {
        private const val INTERACTIVE_THREADS = 2
        internal val INTERACTIVE_METHODS = setOf(
            "ui.alert",
            "voice.dictate",
            "voice.record",
            "permissions.request",
            "notifications.permission",
        )
    }
}
