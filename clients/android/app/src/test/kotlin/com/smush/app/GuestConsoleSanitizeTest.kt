package com.smush.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Guest `console.*` lines reach the debug ring through [recordGuestLog]; they are sanitized like `log.*` (R30-004). */
class GuestConsoleSanitizeTest {
    @Test fun consoleLineIsRedactedBeforeTheRing() {
        val appId = "android-console-sanitize-test"
        DebugTargets.logRing.clear(appId)
        recordGuestLog(appId, "warn", "token smush_dat_" + "a".repeat(43) + " sent with Bearer abc.def")
        val entries = DebugTargets.logRing.recentLogs(appId, 10)
        assertEquals(1, entries.size)
        val line = entries[0].message
        assertEquals("warn", entries[0].level)
        assertTrue(line, line.contains("smush_dat_[redacted]"))
        assertFalse(line, line.contains("aaaa"))
        assertFalse(line, line.contains("abc.def"))
        DebugTargets.logRing.clear(appId)
    }
}
