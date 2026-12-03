package com.smush.core

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

class FixtureTest {
    @Test fun uiFixtures() {
        val files = File("../../protocol/fixtures/ui").listFiles { f -> f.extension == "json" }?.toList().orEmpty()
        assumeTrue("No shared UI fixtures available", files.isNotEmpty())
        files.forEach { file ->
            val valid = runCatching { TreeValidator.validate(Json.decodeFromString<UiTree>(file.readText())) }.getOrDefault(false)
            if (file.name.startsWith("valid-")) assertTrue(file.name, valid)
            if (file.name.startsWith("invalid-")) assertFalse(file.name, valid)
        }
    }
    @Test fun bridgeFixtures() {
        val files = File("../../protocol/fixtures/bridge").listFiles { f -> f.extension == "json" }?.toList().orEmpty()
        assumeTrue("No shared bridge fixtures available", files.isNotEmpty())
        files.forEach { file -> val element = Json.parseToJsonElement(file.readText()); assertEquals(element, Json.parseToJsonElement(element.toString())) }
    }
}
