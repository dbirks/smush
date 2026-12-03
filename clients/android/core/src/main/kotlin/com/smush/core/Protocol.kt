package com.smush.core

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject

@Serializable data class UiNode(val id: String, val type: String, val props: JsonObject, val children: List<UiNode>)
@Serializable data class UiTree(val protocol: Int, val instanceId: String, val revision: Long, val root: UiNode)
@Serializable data class UiEvent(val instanceId: String, val revision: Long, val nodeId: String, val eventType: String, val handlerId: String, val payload: JsonObject? = null)
@Serializable data class BridgeRequest(val v: Int, val requestId: String, val method: String, val methodVersion: Int, val args: JsonElement)
@Serializable data class SignedRelease(val manifest: String, val signature: String, val keyId: String, val alg: String)
@Serializable data class Asset(val path: String, val hash: String, val bytes: Long)
@Serializable data class Manifest(val schemaVersion: Int, val appId: String, val appUuid: String, val displayName: String? = null, val generation: Long, val parentGeneration: Long? = null, val runtimeRange: String, val sdkVersion: String, val uiProtocolVersion: Int, val targets: List<String>, val entryKind: String, val entryObject: String, val entryBytes: Long, val assets: List<Asset>, val requestedCapabilities: List<String>, val storageSchemaVersion: Int, val configSchema: JsonElement? = null, val backend: JsonElement? = null, val sourceObject: String? = null, val createdAt: String)
