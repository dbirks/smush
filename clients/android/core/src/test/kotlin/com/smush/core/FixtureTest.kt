package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test

class FixtureTest {
    @Test fun uiFixtures() {
        val files = File("../../../protocol/fixtures/ui").listFiles { f -> f.extension == "json" }?.toList().orEmpty()
        assertTrue("No shared UI fixtures available", files.isNotEmpty())
        files.forEach { file ->
            val valid = runCatching { TreeValidator.validate(Json.decodeFromString<UiTree>(file.readText())) }.getOrDefault(false)
            if (file.name.startsWith("valid-")) assertTrue(file.name, valid)
            if (file.name.startsWith("invalid-")) assertFalse(file.name, valid)
        }
    }
    @Test fun bridgeFixtures() {
        val files = File("../../../protocol/fixtures/bridge").listFiles { f -> f.extension == "json" }?.toList().orEmpty()
        assertTrue("No shared bridge fixtures available", files.isNotEmpty())
        val requests = files.filter { it.name.startsWith("request-") }
        val responses = files.filter { it.name.startsWith("response-") }
        assertTrue("No bridge request fixtures", requests.isNotEmpty())
        assertTrue("No bridge response fixtures", responses.isNotEmpty())
        requests.forEach { file ->
            val request = Json.decodeFromString<BridgeRequest>(file.readText())
            assertEquals(file.name, 1, request.v)
        }
        responses.forEach { file ->
            // BridgeDispatcher represents responses as JsonObject, not a serializable model.
            val response = Json.decodeFromString<JsonObject>(file.readText())
            assertEquals(file.name, 1, response.getValue("v").jsonPrimitive.int)
            assertTrue(file.name, response.getValue("requestId").jsonPrimitive.content.isNotEmpty())
            if (response.getValue("ok").jsonPrimitive.boolean) {
                assertTrue(file.name, response.containsKey("result"))
            } else {
                val error = response.getValue("error").jsonObject
                assertTrue(file.name, error.getValue("code").jsonPrimitive.content.isNotEmpty())
                error.getValue("message").jsonPrimitive.content
                error.getValue("retryable").jsonPrimitive.boolean
            }
        }
    }
}
