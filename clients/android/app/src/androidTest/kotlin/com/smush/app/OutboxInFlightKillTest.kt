package com.smush.app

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
import com.smush.core.OutboxPairing
import java.io.File
import java.net.ServerSocket
import java.net.Socket
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class OutboxInFlightKillTest {
    @Test fun replaysSendingRowAfterProcessKill() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val runId = UUID.randomUUID().toString()
        val dbName = "outbox-flight-$runId.db"
        val key = "fake-flight-${runId.take(12)}"
        val pairing = OutboxPairing("server-flight", "device-flight")
        val ready = CountDownLatch(1)
        val received = CountDownLatch(1)
        val release = CountDownLatch(1)
        val signal = AtomicReference<Intent>()
        val keys = mutableListOf<String>()
        val serverError = AtomicReference<Throwable>()
        val server = ServerSocket(0, 2, java.net.InetAddress.getByName("127.0.0.1"))
        val serverThread = Thread {
            try {
                repeat(2) { index ->
                    server.accept().use { socket ->
                        socket.soTimeout = 15000
                        val input = socket.getInputStream().bufferedReader()
                        var length = 0
                        while (true) {
                            val line = input.readLine() ?: error("incomplete request")
                            if (line.isEmpty()) break
                            if (line.startsWith("Idempotency-Key:", true)) synchronized(keys) { keys.add(line.substringAfter(':').trim()) }
                            if (line.startsWith("Content-Length:", true)) length = line.substringAfter(':').trim().toInt()
                        }
                        repeat(length) { check(input.read() != -1) }
                        if (index == 0) { received.countDown(); check(release.await(15, TimeUnit.SECONDS)) }
                        if (index == 1) socket.getOutputStream().write("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".toByteArray())
                    }
                }
            } catch (t: Throwable) { serverError.set(t); received.countDown() }
        }.apply { start() }
        val receiver = object : BroadcastReceiver() {
            override fun onReceive(c: Context, intent: Intent) {
                if (intent.getStringExtra(OutboxKillWriterActivity.EXTRA_RUN_ID) == runId) { signal.set(intent); ready.countDown() }
            }
        }
        val filter = IntentFilter(OutboxKillWriterActivity.ACTION_ENQUEUED)
        if (Build.VERSION.SDK_INT >= 33) context.registerReceiver(receiver, filter, Context.RECEIVER_EXPORTED)
        else @Suppress("UnspecifiedRegisterReceiverFlag") context.registerReceiver(receiver, filter)
        var pid = -1
        try {
            context.startActivity(Intent(context, OutboxKillWriterActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                .putExtra(OutboxKillWriterActivity.EXTRA_RUN_ID, runId).putExtra(OutboxKillWriterActivity.EXTRA_DB_NAME, dbName)
                .putExtra(OutboxKillWriterActivity.EXTRA_APP_ID, "app-flight").putExtra(OutboxKillWriterActivity.EXTRA_SERVER_ID, pairing.serverId)
                .putExtra(OutboxKillWriterActivity.EXTRA_ACCOUNT_ID, pairing.accountId).putExtra(OutboxKillWriterActivity.EXTRA_GENERATION, 1L)
                .putExtra(OutboxKillWriterActivity.EXTRA_OPERATION, "jobs.submit").putExtra(OutboxKillWriterActivity.EXTRA_PAYLOAD, "{}")
                .putExtra(OutboxKillWriterActivity.EXTRA_IDEMPOTENCY_KEY, key).putExtra(OutboxKillWriterActivity.EXTRA_FLUSH_PORT, server.localPort))
            assertTrue(ready.await(15, TimeUnit.SECONDS)); assertTrue(received.await(15, TimeUnit.SECONDS))
            assertNull(signal.get().getStringExtra(OutboxKillWriterActivity.EXTRA_ERROR))
            assertNull(serverError.get())
            pid = signal.get().getIntExtra(OutboxKillWriterActivity.EXTRA_WRITER_PID, -1)
            assertTrue(pid > 0 && pid != Process.myPid())
            assertTrue(File(context.getDatabasePath(dbName).path + "-wal").exists())
            assertTrue(File("/proc/$pid").exists())
            Process.killProcess(pid)
            val deadline = SystemClock.uptimeMillis() + 5000
            while (File("/proc/$pid").exists() && SystemClock.uptimeMillis() < deadline) SystemClock.sleep(50)
            assertFalse(File("/proc/$pid").exists())
            pid = -1
            release.countDown()
            SqliteOutboxStore(context, dbName).use { store ->
                val outbox = Outbox(store)
                val item = outbox.items("app-flight").single()
                assertEquals("sending", item.status); assertEquals(0, item.attempts); assertEquals(key, item.idempotencyKey)
                store.writableDatabase.rawQuery("PRAGMA journal_mode", null).use { assertTrue(it.moveToFirst()); assertEquals("wal", it.getString(0)) }
                store.writableDatabase.rawQuery("PRAGMA synchronous", null).use { assertTrue(it.moveToFirst()); assertEquals(2, it.getInt(0)) }
                outbox.flush(pairing, { 1L }, { _, _ -> true }) { retry ->
                    Socket("127.0.0.1", server.localPort).use { socket ->
                        socket.soTimeout = 15000
                        val body = retry.payload.toByteArray()
                        socket.getOutputStream().apply { write("POST / HTTP/1.1\r\nHost: localhost\r\nIdempotency-Key: ${retry.idempotencyKey}\r\nContent-Length: ${body.size}\r\nConnection: close\r\n\r\n".toByteArray()); write(body); flush() }
                        assertTrue(socket.getInputStream().bufferedReader().readLine().contains("200"))
                    }
                }
                assertEquals("sent", outbox.items("app-flight").single().status)
            }
            serverThread.join(15000)
            assertFalse(serverThread.isAlive); assertNull(serverError.get())
            assertEquals(listOf(key, key), synchronized(keys) { keys.toList() })
            assertEquals(1, synchronized(keys) { keys.toSet().size })
        } finally {
            if (pid > 0) Process.killProcess(pid)
            release.countDown(); server.close(); serverThread.join(15000)
            context.unregisterReceiver(receiver); context.deleteDatabase(dbName)
            File(context.filesDir, "outbox-kill-$runId.started").delete()
        }
    }
}
