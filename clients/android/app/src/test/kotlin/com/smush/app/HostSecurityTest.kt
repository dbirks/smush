package com.smush.app

import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.KeyValueStorage
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.JsonNull
import org.junit.Assert.*
import org.junit.Test

class HostSecurityTest {
    @Test fun missingGrantDeniesStorage() {
        val storage = object : KeyValueStorage {
            override fun get(key: String): String? = error("must not read")
            override fun set(key: String, value: String) = error("must not write")
            override fun delete(key: String) = error("must not delete")
        }
        val broker = CapabilityBroker(storage, emptySet(), { JsonNull }, {}, {})
        val failure = runCatching { broker.call("storage.get", buildJsonObject { put("key", "example") }) }.exceptionOrNull()
        assertEquals("DENIED", (failure as CapabilityException).code)
    }
}
