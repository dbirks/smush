package com.smush.app

import android.app.Activity
import android.content.Intent
import android.os.Bundle
import android.os.Process
import com.smush.core.Outbox
import com.smush.core.OutboxPairing
import java.io.File
import java.util.concurrent.CountDownLatch

/**
 * Test-only activity running in `:outboxkill` that enqueues one outbox item into SQLite,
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
        const val EXTRA_CALLER_PACKAGE = "callerPackage"
        const val EXTRA_ITEM_ID = "itemId"
        const val EXTRA_WRITER_PID = "writerPid"
        const val EXTRA_WRITER_UID = "writerUid"
        const val EXTRA_WRITER_PACKAGE = "writerPackage"
        const val EXTRA_DB_PATH = "dbPath"
        const val EXTRA_ERROR = "error"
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
        val callerPackage = intent.getStringExtra(EXTRA_CALLER_PACKAGE)!!

        Thread({
            try {
                val store = SqliteOutboxStore(applicationContext, dbName)
                val item = Outbox(store).enqueue(
                    appId,
                    OutboxPairing(serverId, accountId),
                    generation,
                    operation,
                    payload,
                    idempotencyKey,
                )
                sendBroadcast(
                    Intent(ACTION_ENQUEUED)
                        .setPackage(callerPackage)
                        .putExtra(EXTRA_RUN_ID, runId)
                        .putExtra(EXTRA_ITEM_ID, item.id)
                        .putExtra(EXTRA_IDEMPOTENCY_KEY, item.idempotencyKey)
                        .putExtra(EXTRA_WRITER_PID, Process.myPid())
                        .putExtra(EXTRA_WRITER_UID, Process.myUid())
                        .putExtra(EXTRA_WRITER_PACKAGE, applicationContext.packageName)
                        .putExtra(EXTRA_DB_PATH, applicationContext.getDatabasePath(dbName).absolutePath),
                )
                // Keep store open and thread blocked to simulate an in-flight flush until SIGKILL.
                keepAliveLatch.await()
            } catch (t: Throwable) {
                sendBroadcast(
                    Intent(ACTION_ENQUEUED)
                        .setPackage(callerPackage)
                        .putExtra(EXTRA_RUN_ID, runId)
                        .putExtra(EXTRA_ERROR, t.stackTraceToString()),
                )
            }
        }, "outbox-kill-writer").start()
    }
}
