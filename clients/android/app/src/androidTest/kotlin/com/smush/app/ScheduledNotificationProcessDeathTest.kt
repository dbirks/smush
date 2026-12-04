package com.smush.app

import android.Manifest
import android.app.NotificationManager
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.Process
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import kotlinx.coroutines.runBlocking
import java.io.File
import java.util.UUID
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith

/**
 * Two-phase instrumented evidence that a notification scheduled via the production capability
 * path is delivered after the host process dies (RR12-003). The phase is selected with the
 * instrumentation argument `smushPhase`; without it both tests are skipped so normal connected
 * runs are unaffected.
 *
 * - `schedule`: schedules a notification ~20 s in the future through
 *   [AndroidHostUI.postNotification] (durable [ScheduledNotificationStore] record +
 *   `AlarmManager` alarm targeting [ScheduledNotificationReceiver]) and writes the allocated id
 *   to a marker file in the app's `filesDir`. When the instrumentation run ends and CI kills the
 *   host with `am kill`, the OS alarm must still fire.
 * - `verify`: runs later in a fresh process (CI used `am kill`, not `force-stop`, because
 *   force-stop cancels pending alarms) and asserts the receiver actually posted the notification
 *   (`NotificationManager.getActiveNotifications` contains the id and the durable record was
 *   consumed), then cancels it.
 */
@RunWith(AndroidJUnit4::class)
class ScheduledNotificationProcessDeathTest {
    @Test
    fun schedulePhase() {
        assumeTrue("only runs with -e smushPhase schedule", phase() == SCHEDULE_PHASE)
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val store = ScheduledNotificationStore(context)
        // The capability allocates the next durable id; read the counter before scheduling.
        val id = nextIdCounter(context)
        val atMillis = System.currentTimeMillis() + DELAY_MS
        runBlocking {
            AndroidHostUI(context).postNotification(APP_ID, TITLE, BODY, atMillis)
        }
        val record = store.load(id) ?: throw AssertionError("scheduled record not persisted for id $id")
        assertEquals(atMillis, record.atMillis)
        assertEquals(APP_ID, record.appId)
        writeMarker(context, id, atMillis)
    }

    @Test
    fun verifyPhase() {
        assumeTrue("only runs with -e smushPhase verify", phase() == VERIFY_PHASE)
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val marker = markerFile(context)
        assertTrue("schedule-phase marker missing: $marker", marker.isFile)
        val data = JSONObject(marker.readText())
        val id = data.getInt("id")
        var manager: NotificationManager? = null
        try {
            // Fresh-process check: this instrumentation process must have started after the
            // process that scheduled the notification (the one CI killed with `am kill`).
            assertTrue(
                "expected a fresh host process",
                Process.getStartElapsedRealtime() > data.getLong("start"),
            )
            assertTrue(
                "marker is stale (>15 min old)",
                System.currentTimeMillis() - data.getLong("written") < 15 * 60 * 1000L,
            )
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                assertEquals(
                    PackageManager.PERMISSION_GRANTED,
                    context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS),
                )
            }
            val notifications = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            manager = notifications
            val deadline = System.currentTimeMillis() + VERIFY_BUDGET_MS
            var delivered = false
            while (System.currentTimeMillis() < deadline) {
                if (notifications.activeNotifications.any { it.id == id }) {
                    delivered = true
                    break
                }
                Thread.sleep(POLL_MS)
            }
            assertTrue(
                "no active notification for id $id within ${VERIFY_BUDGET_MS} ms after process death",
                delivered,
            )
            // The receiver consumes the durable record before posting.
            assertNull(
                "store record for id $id should have been consumed by the receiver",
                ScheduledNotificationStore(context).load(id),
            )
        } finally {
            runCatching { manager?.cancel(id) }
            marker.delete()
        }
    }

    private fun phase(): String? = InstrumentationRegistry.getArguments().getString(PHASE_ARG)

    private fun writeMarker(context: Context, id: Int, atMillis: Long) {
        markerFile(context).writeText(
            JSONObject()
                .put("runId", UUID.randomUUID().toString())
                .put("id", id)
                .put("atMillis", atMillis)
                .put("start", Process.getStartElapsedRealtime())
                .put("written", System.currentTimeMillis())
                .toString(),
        )
    }

    private fun nextIdCounter(context: Context): Int =
        context.getSharedPreferences(SharedPrefsScheduledNotificationPrefs.PREFS_NAME, Context.MODE_PRIVATE)
            .getInt(KEY_NEXT_ID, INITIAL_ID)

    private fun markerFile(context: Context): File = File(context.filesDir, MARKER_NAME)

    companion object {
        private const val PHASE_ARG = "smushPhase"
        private const val SCHEDULE_PHASE = "schedule"
        private const val VERIFY_PHASE = "verify"
        private const val MARKER_NAME = "scheduled-notification-pd.json"
        // Mirrors the private constants in ScheduledNotificationStore.Companion.
        private const val KEY_NEXT_ID = "next_id"
        private const val INITIAL_ID = 1000
        private const val APP_ID = "smush-pd-rr12-003"
        private const val TITLE = "RR12-003 scheduled notification"
        private const val BODY = "delivered after process death"
        private const val DELAY_MS = 20_000L
        private const val VERIFY_BUDGET_MS = 90_000L
        private const val POLL_MS = 2_000L
    }
}
