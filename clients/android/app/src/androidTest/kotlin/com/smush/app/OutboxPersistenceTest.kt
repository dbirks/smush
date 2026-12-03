package com.smush.app

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.Outbox
import com.smush.core.OutboxPairing
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import java.util.UUID

@RunWith(AndroidJUnit4::class)
class OutboxPersistenceTest {
    @Test fun survivesReopen() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val name = "outbox-test-${UUID.randomUUID()}.db"
        try {
            val first = SqliteOutboxStore(context, name)
            val item = Outbox(first).enqueue("app", OutboxPairing("server", "device"), 1, "jobs.submit", "{}", "fake-key-123")
            first.close()
            val second = SqliteOutboxStore(context, name)
            try { assertEquals(item, Outbox(second).items("app").single()) } finally { second.close() }
        } finally { context.deleteDatabase(name) }
    }
}
