package com.smush.app

import org.junit.Assert.assertEquals
import org.junit.Test

class DeviceKeyTest {
    @Test fun reportsActualSecurityLevel() {
        assertEquals("software", DeviceKey.securityLevel(31, 0, true))
        assertEquals("trusted_environment", DeviceKey.securityLevel(31, 1, false))
        assertEquals("strongbox", DeviceKey.securityLevel(31, 2, false))
        assertEquals("secure_hardware", DeviceKey.securityLevel(30, -1, true))
        assertEquals("software", DeviceKey.securityLevel(30, -1, false))
    }
}
