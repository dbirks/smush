package com.smush.app

import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The one invariant behind the `ui.alert` emulator flake of CI run `47480145438`
 * (`docs/research/android-hostui-alert-flake.md`): a host-UI state write started on a bridge worker
 * must never execute there, because a Compose composition observing those flows can be recomposed
 * inline on the writing thread and `AlertDialog` cannot be built off the main looper.
 *
 * [AndroidHostUI] cannot be constructed on the JVM (its `Handler(Looper.getMainLooper())` field needs a
 * real looper), so this drives the two seams it publishes through — [AndroidHostUI.publishHostUiState]
 * for the thread hop, and [AndroidHostUI.publishPending] / [AndroidHostUI.resolvePending] for the
 * pending-slot + visible-state pair those hops carry — with a faked main thread: an inline-execution flag
 * standing in for `Looper.myLooper() == Looper.getMainLooper()` and a FIFO queue standing in for
 * `Handler.post`.
 *
 * The second half is the window the hop creates (RR38-001): slot swap and publish must be one step, and a
 * tap must name the overlay id it was composed with, or a tap landing between them answers the wrong call
 * and leaves an undismissable dialog on screen.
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

    // The host-UI state the members under test own. The fakes below pass exactly what
    // AndroidHostUI.publishAlert/resolvePendingAlert and the recording equivalents pass.
    private val alertSlot = AtomicReference<AndroidHostUI.PendingAlert?>(null)
    private val alertFlow = MutableStateFlow<HostAlertState?>(null)
    private val recordingSlot = AtomicReference<AndroidHostUI.PendingRecording?>(null)
    private val recordingFlow = MutableStateFlow<HostRecordingState?>(null)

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

    /** Run [action] as the compose `onClick` does: on the main thread, therefore inline. */
    private fun onMain(action: () -> Unit) {
        mainThread.submit {
            onMainThread.set(true)
            action()
        }.get(5, TimeUnit.SECONDS)
    }

    /** Run [action] as a capability handler does: on a bridge pool thread, never the caller's. */
    private fun onWorker(action: () -> Unit) {
        bridgeWorker.submit {
            onMainThread.set(Thread.currentThread().name == "fake-main")
            action()
        }.get(5, TimeUnit.SECONDS)
    }

    /** [onWorker] for a call that hands back the deferred the guest is waiting on. */
    private fun <T> onWorkerCall(action: () -> CompletableDeferred<T>): CompletableDeferred<T> {
        var out: CompletableDeferred<T>? = null
        onWorker { out = action() }
        return checkNotNull(out)
    }

    /** Mirror of `AndroidHostUI.publishAlert` — one `ui.alert` opening its dialog. */
    private fun showAlert(id: Long, buttons: Int): CompletableDeferred<Int?> {
        val deferred = CompletableDeferred<Int?>()
        AndroidHostUI.publishPending(
            slot = alertSlot,
            flow = alertFlow,
            publish = ::publish,
            pending = AndroidHostUI.PendingAlert(id, buttons, deferred),
            newState = HostAlertState(id, "app.a", "Delete entry $id?", null, List(buttons) { "b$it" }),
            settleSuperseded = { it.deferred.complete(null) },
        )
        return deferred
    }

    /** Mirror of `AndroidHostUI.resolvePendingAlert(index, alertId)`. */
    private fun tapAlert(alertId: Long?, index: Int?) = AndroidHostUI.resolvePending(
        slot = alertSlot,
        flow = alertFlow,
        publish = ::publish,
        identity = { it.id },
        expectedId = alertId,
    ) { current ->
        current.deferred.complete(index?.takeIf { i -> i in 0 until current.buttonCount })
    }

    /** Mirror of `AndroidHostUI.clearAlertStateIfCurrent` — `showAlert`'s `finally` teardown. */
    private fun clearAlertIfCurrent(alertId: Long) = AndroidHostUI.resolvePending(
        slot = alertSlot,
        flow = alertFlow,
        publish = ::publish,
        identity = { it.id },
        expectedId = alertId,
        settle = {},
    )

    /** Mirror of `AndroidHostUI.publishRecording` — one `voice.record` opening its overlay. */
    private fun startRecording(id: Long): CompletableDeferred<Boolean> {
        val deferred = CompletableDeferred<Boolean>()
        AndroidHostUI.publishPending(
            slot = recordingSlot,
            flow = recordingFlow,
            publish = ::publish,
            pending = AndroidHostUI.PendingRecording(id, deferred),
            newState = HostRecordingState(id, "app.a", 30),
            settleSuperseded = { it.deferred.cancel() },
        )
        return deferred
    }

    /** Mirror of `AndroidHostUI.resolvePendingRecording(cancelled, recordingId)`. */
    private fun tapRecording(recordingId: Long?, cancelled: Boolean) = AndroidHostUI.resolvePending(
        slot = recordingSlot,
        flow = recordingFlow,
        publish = ::publish,
        identity = { it.id },
        expectedId = recordingId,
        settle = { it.deferred.complete(cancelled) },
    )

    /** Start one publish from a non-main thread and return as soon as it stops blocking. */
    private fun publishFromWorker(alert: HostAlertState?) {
        onWorker { publish { written += alert } }
    }

    /** The value a *completed* call resolved with; fails the test if it is still pending or cancelled. */
    private fun <T> answer(deferred: CompletableDeferred<T>): T {
        assertTrue("the call must have completed", deferred.isCompleted)
        return runBlocking { withTimeout(1_000) { deferred.await() } }
    }

    private fun assertAllWritesOnMain(context: String) {
        assertTrue("$context: every flow write must run on the main thread, saw $executedOn",
            executedOn.isNotEmpty() && executedOn.distinct() == listOf("fake-main"))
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
        onMain { publish { written += null } }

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

    // RR38-001: the slot swap now lives inside the published block, so a queued show is still atomic.

    @Test fun aTapThatLandsBeforeTheQueuedShowResolvesNothingAndTheDialogStillOpens() {
        val call = onWorkerCall { showAlert(1L, 2) }
        // The tap names id 1, which is only on the looper queue so far: it must answer no call, and the
        // queued show must still put slot and state in place together.
        onMain { tapAlert(alertId = 1L, index = 1) }

        assertFalse("a tap before the slot was filled may not resolve the call", call.isCompleted)
        assertNull("the pending slot is untouched until the publish runs", alertSlot.get())
        assertNull(alertFlow.value)

        drainMain()
        assertEquals("the dialog opens as published", 1L, alertFlow.value?.id)
        assertEquals(1L, alertSlot.get()?.id)
        assertFalse(call.isCompleted)

        // The user can still answer it, and answering retires slot and state together.
        executedOn.clear()
        onMain { tapAlert(alertId = 1L, index = 1) }
        assertTrue("the tap resolves its own call with button 1, got ${answer(call)}", answer(call) == 1)
        assertNull(alertSlot.get())
        assertNull(alertFlow.value)
        assertAllWritesOnMain("tap on main")
    }

    @Test fun showThenTapTheOldIdThenShowAnswersTheSupersededCallAndShowsTheNewerDialog() {
        val first = onWorkerCall { showAlert(1L, 2) }
        onMain { tapAlert(alertId = 1L, index = 0) } // lost: id 1 is not published yet
        val second = onWorkerCall { showAlert(2L, 2) }
        drainMain()

        assertEquals("the newest alert is the one on screen", 2L, alertFlow.value?.id)
        assertEquals(2L, alertSlot.get()?.id)
        assertNull("the superseded call resolves as dismissed", answer(first))
        assertFalse("the live call stays open", second.isCompleted)
        assertAllWritesOnMain("show/tap/show")
    }

    @Test fun aStaleTapForASupersededIdCannotAnswerOrHideTheNewerAlert() {
        onWorker { showAlert(1L, 2) }
        val second = onWorkerCall { showAlert(2L, 2) }
        drainMain()
        assertEquals(2L, alertFlow.value?.id)

        onMain { tapAlert(alertId = 1L, index = 1) }
        assertFalse("a tap for the replaced dialog may not resolve the live call", second.isCompleted)
        assertEquals("the live dialog stays", 2L, alertFlow.value?.id)
        assertEquals(2L, alertSlot.get()?.id)

        onMain { tapAlert(alertId = 2L, index = 0) }
        assertTrue("the live call answers with button 0, got ${answer(second)}", answer(second) == 0)
        assertNull(alertFlow.value)
    }

    @Test fun theTeardownOfASupersededAlertCannotClearTheNewerDialog() {
        // The superseded showAlert resumes inside the publish block and runs its own teardown; because the
        // slot already holds its successor, that teardown has to be a no-op.
        onWorker { showAlert(1L, 1) }
        val second = onWorkerCall { showAlert(2L, 1) }
        drainMain()

        onMain { clearAlertIfCurrent(1L) }
        assertEquals(2L, alertFlow.value?.id)
        assertEquals(2L, alertSlot.get()?.id)
        assertFalse(second.isCompleted)

        onMain { clearAlertIfCurrent(2L) }
        assertNull(alertFlow.value)
        assertNull(alertSlot.get())
    }

    @Test fun theRecordingOverlayPairsItsSlotAndStateTheSameWay() {
        onWorker { startRecording(5L) }
        // A stale Stop on the first overlay, queued before that overlay was ever published, and a second
        // recording that supersedes it while the tap is still in the air.
        onMain { tapRecording(recordingId = 4L, cancelled = false) }
        val second = onWorkerCall { startRecording(6L) }
        drainMain()

        assertEquals(6L, recordingFlow.value?.id)
        assertEquals(6L, recordingSlot.get()?.id)
        assertFalse(second.isCompleted)

        onMain { tapRecording(recordingId = 5L, cancelled = true) }
        assertFalse("a tap for the superseded overlay may not resolve the live recording", second.isCompleted)
        assertEquals(6L, recordingFlow.value?.id)

        onMain { tapRecording(recordingId = 6L, cancelled = false) }
        assertFalse("the live recording resolves as stopped, not cancelled", answer(second))
        assertNull(recordingFlow.value)
        assertNull(recordingSlot.get())
    }

    @Test fun thePairedPublishNeverRunsAWriteOnTheBridgeThread() {
        // The same interleave checked only for the thread invariant: however the blocks were started, the
        // flow writes all land on the fake main looper, in FIFO order.
        onWorker { showAlert(1L, 1) }
        onWorker { showAlert(2L, 1) }
        onWorker { tapAlert(alertId = 2L, index = 0) }
        drainMain()

        assertAllWritesOnMain("worker-started alert traffic")
        assertTrue(queue.isEmpty())
    }
}
