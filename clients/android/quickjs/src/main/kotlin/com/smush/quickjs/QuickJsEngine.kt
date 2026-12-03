package com.smush.quickjs

import java.util.concurrent.CompletableFuture
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit

/** All native engine calls, including timer delivery and destruction, run on one thread. */
class QuickJsEngine(private val onPost: (String) -> Unit) : AutoCloseable {
    @Volatile private var engineThread: Thread? = null
    private val executor = Executors.newSingleThreadExecutor { task ->
        Thread(task, "smush-quickjs").also { engineThread = it }
    }
    private val scheduler = Executors.newSingleThreadScheduledExecutor()
    private val timers = mutableMapOf<Int, ScheduledFuture<*>>()
    private var pointer = 0L
    private var closed = false
    private val lock = Any()

    init { submit { pointer = nativeCreate(); check(pointer != 0L) { "Unable to create QuickJS engine" } }.join() }

    private fun <T> submit(block: () -> T): CompletableFuture<T> = synchronized(lock) {
        check(!closed) { "Engine is closed" }
        CompletableFuture.supplyAsync(block, executor)
    }

    private fun checkStatus(status: Int) {
        if (status != 0) throw QuickJsException(status, nativeErrorMessage())
    }

    /** Error text decoded from the engine's UTF-8 bytes (never Modified UTF-8, so supplementary chars survive). */
    private fun nativeErrorMessage(): String = nativeError(pointer)?.toString(Charsets.UTF_8) ?: "engine error unavailable"

    fun eval(source: String): CompletableFuture<Unit> = submit {
        checkStatus(nativeEval(pointer, source.toByteArray(Charsets.UTF_8)))
    }
    fun start(): CompletableFuture<Unit> = submit { checkStatus(nativeStart(pointer)) }

    /**
     * Override the synchronous slice budget for later entry points; 0 restores the profile default (100 ms).
     * Hosts raise it to [STARTUP_SLICE_MS] around the startup eval + start (docs/ARCHITECTURE.md §6.1), the way
     * Apple's AppInstance does, and restore it before delivering events.
     */
    fun setSliceMs(ms: Int): CompletableFuture<Unit> {
        require(ms >= 0) { "slice_ms must not be negative" }
        return submit { nativeSetSliceMs(pointer, ms) }
    }
    fun deliver(json: String): CompletableFuture<Unit> = submit {
        checkStatus(nativeDeliver(pointer, json.toByteArray(Charsets.UTF_8)))
    }

    // These callbacks are invoked only from the native engine's serial thread.
    @Suppress("unused") private fun post(bytes: ByteArray) {
        try { onPost(bytes.toString(Charsets.UTF_8)) } catch (_: Exception) { /* host callbacks must not unwind JNI */ }
    }
    @Suppress("unused") private fun schedule(id: Int, delay: Double) {
        timers.remove(id)?.cancel(false)
        timers[id] = scheduler.schedule({
            synchronized(lock) {
                if (!closed) executor.execute {
                    timers.remove(id)
                    if (pointer != 0L) try {
                        checkStatus(nativeFire(pointer, id))
                    } catch (failure: QuickJsException) {
                        reportTimerFault(failure.status, failure.message ?: "QuickJS timer fault")
                    } catch (failure: RuntimeException) {
                        // Nothing may unwind on the executor thread: it would respawn and stale engineThread.
                        reportTimerFault(STATUS_INTERNAL, failure.message ?: failure.toString())
                    }
                }
            }
        }, delay.coerceAtLeast(0.0).toLong(), TimeUnit.MILLISECONDS)
    }
    @Suppress("unused") private fun cancel(id: Int) { timers.remove(id)?.cancel(false) }

    /** A timer callback fault is reported to the host through the guest message channel, never rethrown here. */
    private fun reportTimerFault(status: Int, message: String) {
        // INTERRUPTED / OOM / INVALID leave the engine unusable: dispose it before the host reacts.
        if (status != STATUS_EXCEPTION) try { close() } catch (_: Exception) { /* disposal is best effort */ }
        try { onPost(fatalEnvelope(message)) } catch (_: Exception) { /* host callbacks must not unwind */ }
    }

    override fun close() {
        val done = synchronized(lock) {
            if (closed) return
            closed = true
            CompletableFuture.runAsync({
                timers.values.forEach { it.cancel(false) }
                timers.clear()
                nativeFree(pointer)
                pointer = 0
            }, executor)
        }
        scheduler.shutdownNow()
        executor.shutdown()
        if (Thread.currentThread() != engineThread) done.join()
    }

    private external fun nativeCreate(): Long
    private external fun nativeEval(pointer: Long, source: ByteArray): Int
    private external fun nativeStart(pointer: Long): Int
    private external fun nativeDeliver(pointer: Long, json: ByteArray): Int
    private external fun nativeFire(pointer: Long, id: Int): Int
    private external fun nativeError(pointer: Long): ByteArray?
    private external fun nativeSetSliceMs(pointer: Long, ms: Int)
    private external fun nativeFree(pointer: Long)

    companion object {
        /** Startup eval + start budget used by Apple's AppInstance; restore with [QuickJsEngine.setSliceMs] (0). */
        const val STARTUP_SLICE_MS = 2000
        private const val STATUS_EXCEPTION = 1
        private const val STATUS_INTERNAL = 0
        init { System.loadLibrary("smush_jni") }
    }
}

/** Host-synthesized `fatal` guest message (docs/ARCHITECTURE.md §6.1) carrying an engine fault. */
internal fun fatalEnvelope(message: String): String = "{\"type\":\"fatal\",\"message\":${jsonString(message)}}"

/** JSON string literal for arbitrary Kotlin text: escapes control chars, lone surrogates and quotes. */
internal fun jsonString(value: String): String = buildString(value.length + 2) {
    append('"')
    for (c in value) when {
        c == '"' -> append("\\\"")
        c == '\\' -> append("\\\\")
        c == '\n' -> append("\\n")
        c == '\r' -> append("\\r")
        c == '\t' -> append("\\t")
        c.code < 0x20 || c.code in 0xD800..0xDFFF -> append("\\u").append(c.code.toString(16).padStart(4, '0'))
        else -> append(c)
    }
    append('"')
}

class QuickJsException(val status: Int, message: String) : RuntimeException("QuickJS status $status: $message")
