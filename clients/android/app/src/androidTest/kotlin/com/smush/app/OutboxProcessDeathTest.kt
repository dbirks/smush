package com.smush.app

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.content.Context
import android.os.Build
import android.os.Process
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.Outbox
import com.smush.core.OutboxPairing
import java.io.File
import java.util.UUID
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class OutboxProcessDeathTest {
    @Test fun writeThenVerifyAfterForceStop() {
        val phase = InstrumentationRegistry.getArguments().getString("phase")
        assumeTrue(phase == "write" || phase == "verify")
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val marker = File(context.filesDir, "outbox-process-death.json")
        val pairing = OutboxPairing("server-process", "device-process")
        if (phase == "write") {
            val runId = UUID.randomUUID().toString()
            val dbName = "outbox-pd-$runId.db"
            val items = SqliteOutboxStore(context, dbName).use { store ->
                val outbox = Outbox(store)
                listOf("jobs.submit", "backend.request").mapIndexed { index, operation ->
                    outbox.enqueue("app-process", pairing, 1, operation, "{}", "fake-pd-${runId.take(12)}-$index")
                }
            }
            marker.writeText(JSONObject().put("runId", runId).put("db", dbName)
                .put("first", items[0].id).put("second", items[1].id)
                .put("start", Process.getStartElapsedRealtime()).put("written", System.currentTimeMillis()).toString())
        } else {
            assertTrue("write phase marker missing", marker.isFile)
            val data = JSONObject(marker.readText())
            val runId = data.getString("runId")
            val dbName = data.getString("db")
            try {
                assertEquals("outbox-pd-$runId.db", dbName)
                assertTrue("expected a fresh process", Process.getStartElapsedRealtime() > data.getLong("start"))
                if (Build.VERSION.SDK_INT >= 30) {
                    val manager = context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager
                    val killedPid = InstrumentationRegistry.getArguments().getString("killedPid")?.toIntOrNull()
                    assertNotNull("host must provide killed pid", killedPid)
                    val exits = manager.getHistoricalProcessExitReasons(context.packageName, 0, 20)
                    assertTrue("no force-stop exit after write phase: $exits", exits.any {
                        it.pid == killedPid && it.processName == context.packageName && it.reason == ApplicationExitInfo.REASON_USER_REQUESTED &&
                            it.timestamp >= data.getLong("written") && it.importance > 0
                    })
                }
                HostRepository(context)
                SqliteOutboxStore(context, dbName).use { store ->
                    val outbox = Outbox(store)
                    val before = outbox.items("app-process")
                    assertEquals(setOf(data.getString("first"), data.getString("second")), before.map { it.id }.toSet())
                    assertTrue(before.all { it.status == "pending" })
                    val calls = mutableListOf<String>()
                    outbox.flush(pairing, { 1L }, { _, _ -> true }) { calls.add(it.idempotencyKey) }
                    assertEquals(before.map { it.idempotencyKey }.toSet(), calls.toSet())
                    assertEquals(2, calls.size)
                    assertTrue(outbox.items("app-process").all { it.status == "sent" })
                }
            } finally {
                context.deleteDatabase(dbName)
                marker.delete()
            }
        }
    }
}
