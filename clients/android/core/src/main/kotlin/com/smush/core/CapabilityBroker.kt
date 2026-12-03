package com.smush.core

import kotlinx.serialization.json.*

class CapabilityException(val code: String) : Exception(code)
interface KeyValueStorage {
    fun get(key: String): String?
    fun set(key: String, value: String)
    fun delete(key: String)
}
class CapabilityBroker(private val storage: KeyValueStorage, private val grants: Set<String>, private val deviceInfo: () -> JsonElement, private val haptic: () -> Unit, private val log: (String) -> Unit, private val outbox: OutboxBridge? = null) {
    @Synchronized fun call(method: String, args: JsonObject): JsonElement {
        val supported = method in setOf("outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry", "log.debug", "log.info", "log.warn", "log.error", "device.info", "storage.get", "storage.set", "storage.delete", "haptics.play")
        if (!supported) throw CapabilityException("UNAVAILABLE")
        val grant = when {
            method.startsWith("outbox.") -> "outbox"
            method.startsWith("storage.") -> "storage.local"
            method.startsWith("log.") -> "log"
            method.startsWith("device.") -> "device"
            else -> "haptics"
        }
        if (method !in grants && grant !in grants) throw CapabilityException("DENIED")
        if (method.startsWith("outbox.")) return (outbox ?: throw CapabilityException("UNAVAILABLE")).call(method, args)
        if (method.startsWith("log.")) { log(args["message"]?.jsonPrimitive?.content ?: ""); return JsonNull }
        if (method == "device.info") return deviceInfo()
        if (method == "haptics.play") { haptic(); return JsonNull }
        val key = args["key"]?.jsonPrimitive?.content ?: throw CapabilityException("INVALID_ARGUMENT")
        if (!key.matches(Regex("[A-Za-z0-9_.-]{1,128}"))) throw CapabilityException("INVALID_ARGUMENT")
        return when (method) {
            "storage.get" -> storage.get(key)?.let(Json::parseToJsonElement) ?: JsonNull
            "storage.set" -> { storage.set(key, (args["value"] ?: JsonNull).toString()); JsonNull }
            else -> { storage.delete(key); JsonNull }
        }
    }
}
