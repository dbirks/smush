package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import kotlinx.serialization.json.*

class CapabilityException(val code: String) : Exception(code)
class CapabilityBroker(private val directory: Path, private val grants: Set<String>, private val deviceInfo: () -> JsonElement, private val haptic: () -> Unit, private val log: (String) -> Unit) {
    init { Files.createDirectories(directory) }
    @Synchronized fun call(method: String, args: JsonObject): JsonElement {
        val supported = method in setOf("log.debug", "log.info", "log.warn", "log.error", "device.info", "storage.get", "storage.set", "storage.delete", "haptics.play")
        if (!supported) throw CapabilityException("UNAVAILABLE")
        if (method !in grants) throw CapabilityException("DENIED")
        if (method.startsWith("log.")) { log(args["message"]?.jsonPrimitive?.content ?: ""); return JsonNull }
        if (method == "device.info") return deviceInfo()
        if (method == "haptics.play") { haptic(); return JsonNull }
        val key = args["key"]?.jsonPrimitive?.content ?: throw CapabilityException("INVALID_ARGUMENT")
        if (!key.matches(Regex("[A-Za-z0-9_.-]{1,128}"))) throw CapabilityException("INVALID_ARGUMENT")
        val path = directory.resolve(key + ".json")
        return when (method) {
            "storage.get" -> if (Files.exists(path)) Json.parseToJsonElement(Files.readString(path)) else JsonNull
            "storage.set" -> { val tmp = Files.createTempFile(directory, ".storage-", ".tmp"); Files.writeString(tmp, (args["value"] ?: JsonNull).toString()); Files.move(tmp, path, java.nio.file.StandardCopyOption.ATOMIC_MOVE, java.nio.file.StandardCopyOption.REPLACE_EXISTING); JsonNull }
            else -> { Files.deleteIfExists(path); JsonNull }
        }
    }
}
