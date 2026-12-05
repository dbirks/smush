package com.smush.app

import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The one invariant behind the `ui.alert` emulator flake of CI run `47480145438`
 * (`docs/research/android-hostui-alert-flake.md`): a host-UI state write started on a bridge worker
 * must never execute there, because a Compose composition observing those flows can be recomposed
 * inline on the writing thread and `AlertDialog` cannot be built off the main looper.
 *
 * [AndroidHostUI] cannot be constructed on the JVM (its `Handler(Looper.getMainLooper())` field needs a
 * real looper), so this exercises the seam it publishes through —
 * [AndroidHostUI.publishHostUiState] — with a faked main thread: an inline-execution flag standing in
 * for `Looper.myLooper() == Looper.getMainLooper()` and a FIFO queue standing in for `Handler.post`.
 */
class HostUiMainThreadPublishTest {
    private val onMainThread = AtomicBoolean(false)
    private val queue = ConcurrentLinkedQueue<() -> Unit>()
    private val executedOn = CopyOnWriteArrayList<String>()
    private val written = CopyOnWriteArrayList<HostAlertState?>()
    private val mainThread = Executors.newSingleThreadExecutor { runnable ->
        Thread(runnable, "fake-main").apply { isDaemon = true }
    }
    private val bridgeWorker = Executors.newSingleThreadExecutor { runnable ->
        Thread(runnable, "pool-fake-bridge-thread-1").apply { isDaemon = true }
    }

    /** Mirrors [AndroidHostUI.publishMain]: the write is tagged with the thread that actually ran it. */
    private fun publish(write: () -> Unit) = AndroidHostUI.publishHostUiState(
        write = {
            executedOn += Thread.currentThread().name
            write()
        },
        onMainThread = { onMainThread.get() },
        post = { queue.add(it) },
    )

    /** Run everything the main looper has been handed, FIFO, on a thread named `fake-main`. */
    private fun drainMain() {
        mainThread.submit {
            while (true) {
                val next = queue.poll() ?: break
                next()
            }
        }.get(5, TimeUnit.SECONDS)
    }

    /** Start one publish from a non-main thread and return as soon as it stops blocking. */
    private fun publishFromWorker(alert: HostAlertState?) {
        bridgeWorker.submit {
            onMainThread.set(Thread.currentThread().name == "fake-main")
            publish { written += alert }
        }.get(5, TimeUnit.SECONDS)
    }

    @Test fun aWriteFromTheWorkerIsQueuedAndOnlyEverRunsOnTheMainThread() {
        val alert = HostAlertState(id = 1L, appId = "app.a", title = "Delete entry?", message = null, buttons = listOf("Cancel", "Delete"))
        publishFromWorker(alert)

        assertEquals("the worker must not run the write", emptyList<String>(), executedOn)
        assertEquals("the write must sit on the main looper queue", 1, queue.size)

        drainMain()
        assertEquals(listOf("fake-main"), executedOn)
        assertEquals(listOf(alert), written)
        assertTrue(queue.isEmpty())
    }

    @Test fun aWriteAlreadyOnTheMainThreadRunsInlineAndIsNotQueued() {
        mainThread.submit {
            onMainThread.set(true)
            publish { written += null }
        }.get(5, TimeUnit.SECONDS)

        assertEquals(listOf("fake-main"), executedOn)
        assertTrue("an inline write must not also be posted", queue.isEmpty())
        assertEquals(listOf<HostAlertState?>(null), written)
    }

    @Test fun showAlertThenClearFromTheWorkerKeepsMainOnlyAndStaysInOrder() {
        // The showAlert sequence of one bridge request: publish the dialog, resolve it, publish the clear.
        val shown = HostAlertState(id = 7L, appId = "app.a", title = "Dismiss me?", message = null, buttons = listOf("Keep"))
        publishFromWorker(shown)
        publishFromWorker(null)
        drainMain()

        assertEquals(listOf(shown, null), written)
        assertEquals("every write ran on the main thread", listOf("fake-main", "fake-main"), executedOn)
    }
}
