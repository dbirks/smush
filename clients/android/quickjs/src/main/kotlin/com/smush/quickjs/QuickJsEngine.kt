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
        if (status != 0) throw QuickJsException(status, nativeError(pointer))
    }

    fun eval(source: String): CompletableFuture<Unit> = submit {
        checkStatus(nativeEval(pointer, source.toByteArray(Charsets.UTF_8)))
    }
    fun start(): CompletableFuture<Unit> = submit { checkStatus(nativeStart(pointer)) }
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
                    if (pointer != 0L) checkStatus(nativeFire(pointer, id))
                }
            }
        }, delay.coerceAtLeast(0.0).toLong(), TimeUnit.MILLISECONDS)
    }
    @Suppress("unused") private fun cancel(id: Int) { timers.remove(id)?.cancel(false) }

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
    private external fun nativeError(pointer: Long): String
    private external fun nativeFree(pointer: Long)

    companion object { init { System.loadLibrary("smush_jni") } }
}

class QuickJsException(val status: Int, message: String) : RuntimeException("QuickJS status $status: $message")
