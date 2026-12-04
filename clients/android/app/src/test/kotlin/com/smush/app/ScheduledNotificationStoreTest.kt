package com.smush.app

import java.util.concurrent.ConcurrentHashMap
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Test

class ScheduledNotificationStoreTest {
    @Test fun alarmPlanUsesExactWhenAvailableAndWindowOtherwise() {
        assertEquals(AlarmPlan.EXACT, alarmPlan(30, false))
        assertEquals(AlarmPlan.EXACT, alarmPlan(31, true))
        assertEquals(AlarmPlan.WINDOW, alarmPlan(31, false))
        assertEquals(AlarmPlan.WINDOW, alarmPlan(35, false))
        assertEquals(AlarmPlan.EXACT, alarmPlan(35, true))
    }

    private class InMemoryNotificationPrefs(var failWrites: Boolean = false) : ScheduledNotificationPrefs {
        val ints = ConcurrentHashMap<String, Int>()
        val strings = ConcurrentHashMap<String, String>()

        override fun getInt(key: String, default: Int): Int = ints[key] ?: default
        override fun getString(key: String): String? = strings[key]
        override fun putInt(key: String, value: Int): Boolean {
            if (failWrites) return false
            ints[key] = value
            return true
        }
        override fun putString(key: String, value: String): Boolean {
            if (failWrites) return false
            strings[key] = value
            return true
        }
        override fun remove(key: String): Boolean {
            strings.remove(key)
            return true
        }
    }

    @Test fun recordEncodingRoundTripsSpecialCharactersAndRejectsMalformedPayloads() {
        val record = ScheduledNotificationRecord(
            requestId = 1042,
            appId = "dev.smush.reminders",
            displayName = "Reminders: \"Daily\"",
            title = "Stand up & stretch",
            body = "Line 1\nLine 2 — é",
            atMillis = 1_770_000_123_456L,
        )
        val encoded = ScheduledNotificationStore.encode(record)
        assertEquals(record, ScheduledNotificationStore.decode(encoded))

        val nullBody = record.copy(body = null)
        assertEquals(nullBody, ScheduledNotificationStore.decode(ScheduledNotificationStore.encode(nullBody)))

        assertNull(ScheduledNotificationStore.decode("{not-valid-json"))
        assertNull(ScheduledNotificationStore.decode("""{"requestId":1}"""))
    }

    @Test fun idsAndRecordsSurviveStoreRecreationSimulatingProcessDeath() {
        val prefs = InMemoryNotificationPrefs()

        // First process lifetime allocates IDs and persists a scheduled notification.
        val store1 = ScheduledNotificationStore(prefs)
        val id1 = store1.allocateId()
        val id2 = store1.allocateId()
        assertNotEquals(id1, id2)
        val record = ScheduledNotificationRecord(
            requestId = id2,
            appId = "dev.smush.timer",
            displayName = "Timer",
            title = "Tea is ready",
            body = "3 minutes elapsed",
            atMillis = 1_770_000_999_000L,
        )
        store1.save(record)

        // Second process lifetime (fresh store instance over the same persisted prefs).
        val store2 = ScheduledNotificationStore(prefs)
        val id3 = store2.allocateId()
        assertNotEquals(id1, id3)
        assertNotEquals(id2, id3)

        assertEquals(record, store2.load(id2))
        val taken = store2.take(id2)
        assertNotNull(taken)
        assertEquals(record, taken)
        // Consuming via take() removes it so duplicate deliveries cannot re-post it.
        assertNull(store2.load(id2))
        assertNull(store2.take(id2))
    }

    @Test fun persistenceFailuresThrowBeforeAcknowledging() {
        val prefs = InMemoryNotificationPrefs(failWrites = true)
        val store = ScheduledNotificationStore(prefs)
        assertThrows(IllegalStateException::class.java) { store.allocateId() }
        assertThrows(IllegalStateException::class.java) {
            store.save(
                ScheduledNotificationRecord(
                    requestId = 1000,
                    appId = "dev.smush.timer",
                    displayName = "Timer",
                    title = "Hi",
                    body = "Body",
                    atMillis = 1_770_000_000_000L,
                ),
            )
        }
    }
}
