package com.smush.app

import java.util.concurrent.CancellationException
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicReference
import kotlin.coroutines.Continuation
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlin.coroutines.startCoroutine
import kotlinx.coroutines.CompletableDeferred
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RecognizerIntentTimeoutTest {
    private fun <T> runSuspendBlocking(block: suspend () -> T): T {
        val future = java.util.concurrent.CompletableFuture<T>()
        block.startCoroutine(object : Continuation<T> {
            override val context: CoroutineContext get() = EmptyCoroutineContext
            override fun resumeWith(result: Result<T>) {
                result.fold(onSuccess = { future.complete(it) }, onFailure = { future.completeExceptionally(it) })
            }
        })
        return future.get(5, java.util.concurrent.TimeUnit.SECONDS)
    }

    @Test fun recognizerIntentFallbackReturnsTranscriptCancelsAndHonorsMaxSecondsTimeout() {
        val scheduler = Executors.newSingleThreadScheduledExecutor()
        try {
            val pending = AtomicReference<CompletableDeferred<String?>?>(null)

            // 1. Transcript delivered before timeout.
            val d1 = CompletableDeferred<String?>()
            val transcript = runSuspendBlocking {
                AndroidHostUI.awaitSpeechActivityResult(pending, d1, scheduler, timeoutMs = 2_000L) {
                    pending.getAndSet(null)?.complete("buy milk")
                }
            }
            assertEquals("buy milk", transcript)
            assertNull(pending.get())

            // 2. Explicit cancel returns null (which CapabilityBroker maps to {cancelled: true, source: "native"}).
            val d2 = CompletableDeferred<String?>()
            val cancelled = runSuspendBlocking {
                AndroidHostUI.awaitSpeechActivityResult(pending, d2, scheduler, timeoutMs = 2_000L) {
                    pending.getAndSet(null)?.complete(null)
                }
            }
            assertNull(cancelled)
            assertNull(pending.get())

            // 3. Timeout after maxSeconds completes with null (registry cancel result) and clears pending.
            val d3 = CompletableDeferred<String?>()
            val startNs = System.nanoTime()
            val timedOut = runSuspendBlocking {
                AndroidHostUI.awaitSpeechActivityResult(pending, d3, scheduler, timeoutMs = 80L) {
                    // User never responds to RecognizerIntent activity.
                }
            }
            val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
            assertNull(timedOut)
            assertNull(pending.get())
            assertTrue("expected timeout >= 50ms, got ${elapsedMs}ms", elapsedMs >= 50L)

            // 4. Superseding an in-flight prompt cancels the earlier deferred.
            val d4 = CompletableDeferred<String?>()
            val d5 = CompletableDeferred<String?>()
            pending.set(d4)
            runSuspendBlocking {
                AndroidHostUI.awaitSpeechActivityResult(pending, d5, scheduler, timeoutMs = 2_000L) {
                    pending.getAndSet(null)?.complete("newer")
                }
            }
            assertTrue(d4.isCancelled)
            val cancelCause = runCatching { d4.getCompletionExceptionOrNull() }.getOrNull()
            assertTrue(cancelCause is CancellationException)
        } finally {
            scheduler.shutdownNow()
        }
    }
}
