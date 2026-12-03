package com.smush.app

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import org.junit.Assert.assertEquals
import org.junit.Test

class HostRepositoryGrantTest {
    @Test fun grantsUseAppIdAndDenyWins() {
        val grants = Json.parseToJsonElement("""[
            {"appId":"a","capability":"outbox","decision":"allow"},
            {"appId":"a","capability":"connections","decision":"allow"},
            {"appId":"a","capability":"connections","decision":"deny"},
            {"appId":"b","capability":"connections","decision":"allow"},
            {"appUuid":"a","capability":"ignored","decision":"allow"},
            {"appId":"a","capability":"ignored","decision":"granted"}
        ]""").jsonArray
        assertEquals(mapOf("a" to setOf("outbox"), "b" to setOf("connections")), HostRepository.parseGrants(grants))
    }
}
