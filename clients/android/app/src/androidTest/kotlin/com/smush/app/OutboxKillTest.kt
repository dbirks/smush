package com.smush.app

import android.app.ActivityManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Build
import android.os.Process
import android.os.SystemClock
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.Outbox
import com.smush.core.OutboxItem
import com.smush.core.OutboxPairing
import java.io.File
import java.io.IOException
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class OutboxKillTest {
    private data class EnqueuedSignal(
        val itemId: String,
        val idempotencyKey: String,
        val writerPid: Int,
        val error: String?,
    )

    @Test fun survivesRealProcessKillAndLostResponseRetryDeduplicates() {
        val targetContext = InstrumentationRegistry.getInstrumentation().targetContext
        val writerProcessName = "${targetContext.packageName}:outboxkill"

        val runId = UUID.randomUUID().toString()
        val dbName = "outbox-kill-$runId.db"
        val appId = "app-kill-test"
        val pairing = OutboxPairing("server-kill", "device-kill")
        val generation = 1L
        val idempotencyKey = "fake-kill-key-${runId.take(12)}"
        val payload = """{"job":"sync"}"""

        val signalLatch = CountDownLatch(1)
        val signalRef = AtomicReference<EnqueuedSignal?>()
        val receiver = object : BroadcastReceiver() {
            override fun onReceive(context: Context, intent: Intent) {
                if (intent.getStringExtra(OutboxKillWriterActivity.EXTRA_RUN_ID) != runId) return
                signalRef.set(
                    EnqueuedSignal(
                        itemId = intent.getStringExtra(OutboxKillWriterActivity.EXTRA_ITEM_ID).orEmpty(),
                        idempotencyKey = intent.getStringExtra(OutboxKillWriterActivity.EXTRA_IDEMPOTENCY_KEY).orEmpty(),
                        writerPid = intent.getIntExtra(OutboxKillWriterActivity.EXTRA_WRITER_PID, -1),
                        error = intent.getStringExtra(OutboxKillWriterActivity.EXTRA_ERROR),
                    ),
                )
                signalLatch.countDown()
            }
        }

        val filter = IntentFilter(OutboxKillWriterActivity.ACTION_ENQUEUED)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            targetContext.registerReceiver(receiver, filter, Context.RECEIVER_EXPORTED)
        } else {
            @Suppress("UnspecifiedRegisterReceiverFlag")
            targetContext.registerReceiver(receiver, filter)
        }

        try {
            val launchIntent = Intent(targetContext, OutboxKillWriterActivity::class.java)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                .putExtra(OutboxKillWriterActivity.EXTRA_RUN_ID, runId)
                .putExtra(OutboxKillWriterActivity.EXTRA_DB_NAME, dbName)
                .putExtra(OutboxKillWriterActivity.EXTRA_APP_ID, appId)
                .putExtra(OutboxKillWriterActivity.EXTRA_SERVER_ID, pairing.serverId)
                .putExtra(OutboxKillWriterActivity.EXTRA_ACCOUNT_ID, pairing.accountId)
                .putExtra(OutboxKillWriterActivity.EXTRA_GENERATION, generation)
                .putExtra(OutboxKillWriterActivity.EXTRA_OPERATION, "jobs.submit")
                .putExtra(OutboxKillWriterActivity.EXTRA_PAYLOAD, payload)
                .putExtra(OutboxKillWriterActivity.EXTRA_IDEMPOTENCY_KEY, idempotencyKey)

            targetContext.startActivity(launchIntent)

            assertTrue("Timed out waiting for :outboxkill enqueue signal", signalLatch.await(15, TimeUnit.SECONDS))
            val enqueued = signalRef.get()
            assertNotNull(enqueued)
            enqueued!!
            assertNull("Writer process failed: ${enqueued.error}", enqueued.error)
            assertEquals(idempotencyKey, enqueued.idempotencyKey)
            assertTrue(enqueued.itemId.isNotBlank())
            assertTrue(enqueued.writerPid > 0)
            assertNotEquals("Writer must run in a separate process", Process.myPid(), enqueued.writerPid)

            val writerPid = findProcessPid(targetContext, writerProcessName)
            assertNotNull("Expected $writerProcessName in ActivityManager.runningAppProcesses", writerPid)
            assertEquals(enqueued.writerPid, writerPid!!)

            Process.killProcess(writerPid)
            assertTrue(
                "Expected :outboxkill process $writerPid to exit after kill",
                waitForProcessExit(targetContext, writerPid),
            )

            val store = SqliteOutboxStore(targetContext, dbName)
            try {
                var clock = System.currentTimeMillis()
                val outbox = Outbox(store, now = { clock }, jitter = { 1.0 })
                val persisted = outbox.items(appId).single()
                assertEquals(enqueued.itemId, persisted.id)
                assertEquals(idempotencyKey, persisted.idempotencyKey)
                assertEquals("pending", persisted.status)
                assertEquals("jobs.submit", persisted.operation)

                val fakeServerJobs = linkedMapOf<String, OutboxItem>()
                val recordedCalls = mutableListOf<String>()
                var failFirstAttempt = true
                val fakeSender: (OutboxItem) -> Unit = { item ->
                    recordedCalls += item.idempotencyKey
                    // Fake server accepts and deduplicates by idempotency key.
                    fakeServerJobs.putIfAbsent(item.idempotencyKey, item)
                    if (failFirstAttempt) {
                        failFirstAttempt = false
                        throw IOException("simulated lost response")
                    }
                }

                outbox.flush(pairing, { generation }, { _, _ -> true }, fakeSender)

                val afterLostResponse = outbox.items(appId).single()
                assertEquals("pending", afterLostResponse.status)
                assertEquals(1, afterLostResponse.attempts)
                assertEquals(listOf(idempotencyKey), recordedCalls)
                assertEquals(1, fakeServerJobs.size)
                assertFalse(afterLostResponse.nextAttemptAt <= clock)

                clock = afterLostResponse.nextAttemptAt
                outbox.flush(pairing, { generation }, { _, _ -> true }, fakeSender)

                val afterRetry = outbox.items(appId).single()
                assertEquals("sent", afterRetry.status)
                assertEquals(enqueued.itemId, afterRetry.id)
                assertEquals(idempotencyKey, afterRetry.idempotencyKey)
                assertEquals(listOf(idempotencyKey, idempotencyKey), recordedCalls)
                assertEquals(1, fakeServerJobs.size)
                assertEquals(enqueued.itemId, fakeServerJobs.getValue(idempotencyKey).id)
            } finally {
                store.close()
            }
        } finally {
            try { targetContext.unregisterReceiver(receiver) } catch (_: Throwable) {}
            findProcessPid(targetContext, writerProcessName)?.let { pid ->
                Process.killProcess(pid)
            }
            targetContext.deleteDatabase(dbName)
            File(targetContext.filesDir, "outbox-kill-$runId.started").delete()
        }
    }

    private fun findProcessPid(context: Context, processName: String): Int? {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
        return am.runningAppProcesses.orEmpty()
            .firstOrNull { it.processName == processName }
            ?.pid
    }

    private fun isProcessAlive(context: Context, pid: Int): Boolean {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
        return am.runningAppProcesses.orEmpty().any { it.pid == pid }
    }

    private fun waitForProcessExit(context: Context, pid: Int, timeoutMs: Long = 5_000L): Boolean {
        val deadline = SystemClock.uptimeMillis() + timeoutMs
        while (SystemClock.uptimeMillis() < deadline) {
            if (!isProcessAlive(context, pid)) return true
            SystemClock.sleep(50)
        }
        return !isProcessAlive(context, pid)
    }
}
