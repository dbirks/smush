package com.smush.app

import org.junit.Assert.*
import org.junit.Test

class LauncherRecoveryTest {
    @Test fun timeoutAndInterruptedAttemptsPersistUntilHealthy() {
        var count = 0
        fun recovery() = LauncherRecovery({ count }, { count = it })
        assertTrue(recovery().mayAutoLaunch)
        recovery().begin()
        assertFalse(recovery().mayAutoLaunch)
        assertFalse(recovery().failed(false))
        recovery().begin()
        assertTrue(recovery().failed(false))
        assertEquals(2, count)
        recovery().healthy()
        assertTrue(recovery().mayAutoLaunch)
    }

    @Test fun fatalImmediatelyRequiresNativeRecovery() {
        var count = 0
        val recovery = LauncherRecovery({ count }, { count = it })
        recovery.begin()
        assertTrue(recovery.failed(true))
        assertEquals(2, count)
        recovery.begin()
        recovery.healthy()
        assertEquals(0, count)
    }
}
