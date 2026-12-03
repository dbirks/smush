package com.smush.app

import android.app.ActivityManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Build
import android.os.ParcelFileDescriptor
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
        val writerUid: Int,
        val writerPackage: String,
        val dbPath: String,
        val error: String?,
    )

    @Test fun survivesRealProcessKillAndLostResponseRetryDeduplicates() {
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        val testContext = instrumentation.context
        val targetContext = instrumentation.targetContext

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
                        writerUid = intent.getIntExtra(OutboxKillWriterActivity.EXTRA_WRITER_UID, -1),
                        writerPackage = intent.getStringExtra(OutboxKillWriterActivity.EXTRA_WRITER_PACKAGE).orEmpty(),
                        dbPath = intent.getStringExtra(OutboxKillWriterActivity.EXTRA_DB_PATH).orEmpty(),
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

        var writerPidToClean = -1
        var writerUidToClean = -1
        var writerPackageToClean = ""

        try {
            val launchIntent = Intent(testContext, OutboxKillWriterActivity::class.java)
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
                .putExtra(OutboxKillWriterActivity.EXTRA_CALLER_PACKAGE, targetContext.packageName)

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

            writerPidToClean = enqueued.writerPid
            writerUidToClean = enqueued.writerUid
            writerPackageToClean = enqueued.writerPackage

            assertTrue(
                "Expected :outboxkill process ${enqueued.writerPid} to be alive before kill",
                isProcessAlive(enqueued.writerPid, enqueued.writerUid),
            )

            killProcess(enqueued.writerPid, enqueued.writerUid, enqueued.writerPackage)
            assertTrue(
                "Expected :outboxkill process ${enqueued.writerPid} to exit after kill",
                waitForProcessExit(enqueued.writerPid, enqueued.writerUid),
            )

            val store = if (enqueued.writerUid == Process.myUid()) {
                SqliteOutboxStore(testContext, dbName)
            } else {
                copyDatabaseFromWriterPackage(enqueued.writerPackage, enqueued.dbPath, targetContext, dbName)
                SqliteOutboxStore(targetContext, dbName)
            }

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
            if (writerPidToClean > 0 && isProcessAlive(writerPidToClean, writerUidToClean)) {
                try { killProcess(writerPidToClean, writerUidToClean, writerPackageToClean) } catch (_: Throwable) {}
            }
            targetContext.deleteDatabase(dbName)
            if (writerUidToClean == Process.myUid()) {
                testContext.deleteDatabase(dbName)
                File(testContext.filesDir, "outbox-kill-$runId.started").delete()
            } else if (writerPackageToClean.isNotBlank()) {
                try {
                    runShell(
                        "run-as $writerPackageToClean rm -f databases/$dbName databases/$dbName-wal databases/$dbName-shm files/outbox-kill-$runId.started",
                    )
                } catch (_: Throwable) {}
            }
        }
    }

    private fun killProcess(pid: Int, writerUid: Int, writerPackage: String) {
        if (writerUid == Process.myUid()) {
            Process.killProcess(pid)
            return
        }
        runShell("run-as $writerPackage kill -9 $pid")
    }

    private fun waitForProcessExit(pid: Int, writerUid: Int, timeoutMs: Long = 5_000L): Boolean {
        val deadline = SystemClock.uptimeMillis() + timeoutMs
        while (SystemClock.uptimeMillis() < deadline) {
            if (!isProcessAlive(pid, writerUid)) return true
            SystemClock.sleep(50)
        }
        return !isProcessAlive(pid, writerUid)
    }

    private fun isProcessAlive(pid: Int, writerUid: Int): Boolean {
        if (writerUid == Process.myUid()) {
            val am = InstrumentationRegistry.getInstrumentation().targetContext.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
            return am.runningAppProcesses.orEmpty().any { it.pid == pid }
        }
        val pidToken = pid.toString()
        return runShell("ps -A").lineSequence().any { line ->
            val cols = line.trim().split(Regex("\\s+"))
            cols.size >= 3 && cols[1] == pidToken && cols.last().endsWith(":outboxkill")
        }
    }

    private fun copyDatabaseFromWriterPackage(
        writerPackage: String,
        writerDbPath: String,
        targetContext: Context,
        dbName: String,
    ) {
        val targetDbFile = targetContext.getDatabasePath(dbName)
        targetDbFile.parentFile?.mkdirs()
        val targetWalFile = File(targetDbFile.parentFile, "$dbName-wal")
        val targetShmFile = File(targetDbFile.parentFile, "$dbName-shm")
        targetDbFile.delete()
        targetWalFile.delete()
        targetShmFile.delete()

        val writerDbDir = File(writerDbPath).parent ?: error("Missing parent dir for $writerDbPath")
        val entries = runShell("run-as $writerPackage ls $writerDbDir")
            .trim()
            .split(Regex("\\s+"))
            .filter { it.isNotEmpty() }
            .toSet()
        check(dbName in entries) { "Expected $dbName in $writerDbDir, got: $entries" }

        val mainBytes = readBytesViaShell("run-as $writerPackage cat $writerDbPath")
        check(mainBytes.isNotEmpty()) { "Read empty database file from $writerDbPath" }
        targetDbFile.writeBytes(mainBytes)

        if ("$dbName-wal" in entries) {
            val walBytes = readBytesViaShell("run-as $writerPackage cat $writerDbPath-wal")
            if (walBytes.isNotEmpty()) {
                targetWalFile.writeBytes(walBytes)
            }
        }
    }

    private fun runShell(command: String): String =
        readBytesViaShell(command).toString(Charsets.UTF_8)

    private fun readBytesViaShell(command: String): ByteArray {
        val pfd = InstrumentationRegistry.getInstrumentation().uiAutomation.executeShellCommand(command)
        return ParcelFileDescriptor.AutoCloseInputStream(pfd).use { it.readBytes() }
    }
}
