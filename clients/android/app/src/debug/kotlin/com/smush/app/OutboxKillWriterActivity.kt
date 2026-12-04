package com.smush.app

import android.app.Activity
import android.content.Intent
import android.os.Bundle
import android.os.Process
import com.smush.core.Outbox
import com.smush.core.OutboxPairing
import java.io.File
import java.net.Socket
import java.util.concurrent.CountDownLatch

/**
 * Debug-only activity running in `:outboxkill` that enqueues one outbox item into SQLite,
 * broadcasts readiness, and blocks with the store open until killed by the test process.
 */
class OutboxKillWriterActivity : Activity() {
    companion object {
        const val ACTION_ENQUEUED = "com.smush.app.OUTBOX_KILL_ENQUEUED"
        const val EXTRA_RUN_ID = "runId"
        const val EXTRA_DB_NAME = "dbName"
        const val EXTRA_APP_ID = "appId"
        const val EXTRA_SERVER_ID = "serverId"
        const val EXTRA_ACCOUNT_ID = "accountId"
        const val EXTRA_GENERATION = "generation"
        const val EXTRA_OPERATION = "operation"
        const val EXTRA_PAYLOAD = "payload"
        const val EXTRA_IDEMPOTENCY_KEY = "idempotencyKey"
        const val EXTRA_ITEM_ID = "itemId"
        const val EXTRA_WRITER_PID = "writerPid"
        const val EXTRA_ERROR = "error"
        const val EXTRA_FLUSH_PORT = "flushPort"
    }

    private val keepAliveLatch = CountDownLatch(1)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val runId = intent.getStringExtra(EXTRA_RUN_ID) ?: run {
            finish()
            return
        }
        val marker = File(filesDir, "outbox-kill-$runId.started")
        if (!marker.createNewFile()) {
            finish()
            return
        }

        val dbName = intent.getStringExtra(EXTRA_DB_NAME)!!
        val appId = intent.getStringExtra(EXTRA_APP_ID)!!
        val serverId = intent.getStringExtra(EXTRA_SERVER_ID)!!
        val accountId = intent.getStringExtra(EXTRA_ACCOUNT_ID)!!
        val generation = intent.getLongExtra(EXTRA_GENERATION, 1L)
        val operation = intent.getStringExtra(EXTRA_OPERATION)!!
        val payload = intent.getStringExtra(EXTRA_PAYLOAD)!!
        val idempotencyKey = intent.getStringExtra(EXTRA_IDEMPOTENCY_KEY)!!

        Thread({
            try {
                val store = SqliteOutboxStore(applicationContext, dbName)
                val outbox = Outbox(store)
                val item = outbox.enqueue(
                    appId,
                    OutboxPairing(serverId, accountId),
                    generation,
                    operation,
                    payload,
                    idempotencyKey,
                )
                val port = intent.getIntExtra(EXTRA_FLUSH_PORT, 0)
                if (port != 0) {
                    outbox.flush(OutboxPairing(serverId, accountId), { generation }, { _, _ -> true }) { sending ->
                        Socket("127.0.0.1", port).use { socket ->
                            val body = sending.payload.toByteArray(Charsets.UTF_8)
                            socket.getOutputStream().apply {
                                write("POST / HTTP/1.1\r\nHost: localhost\r\nIdempotency-Key: ${sending.idempotencyKey}\r\nContent-Length: ${body.size}\r\nConnection: close\r\n\r\n".toByteArray())
                                write(body)
                                flush()
                            }
                            signal(runId, item.id, item.idempotencyKey)
                            socket.getInputStream().read() // The server withholds its response until the kill.
                        }
                    }
                } else {
                    signal(runId, item.id, item.idempotencyKey)
                }
                keepAliveLatch.await()
            } catch (t: Throwable) {
                sendBroadcast(
                    Intent(ACTION_ENQUEUED)
                        .setPackage(applicationContext.packageName)
                        .putExtra(EXTRA_RUN_ID, runId)
                        .putExtra(EXTRA_ERROR, t.stackTraceToString()),
                )
            }
        }, "outbox-kill-writer").start()
    }

    private fun signal(runId: String, itemId: String, key: String) {
        sendBroadcast(Intent(ACTION_ENQUEUED).setPackage(applicationContext.packageName)
            .putExtra(EXTRA_RUN_ID, runId).putExtra(EXTRA_ITEM_ID, itemId)
            .putExtra(EXTRA_IDEMPOTENCY_KEY, key).putExtra(EXTRA_WRITER_PID, Process.myPid()))
    }
}
