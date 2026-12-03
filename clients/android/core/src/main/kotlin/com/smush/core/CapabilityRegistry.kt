package com.smush.core

/** One canonical registry row: a method id and the grant it requires (null = grant-free, always allowed). */
data class CapabilityEntry(val id: String, val grant: String?)

/**
 * Generated from protocol/capabilities; do not edit.
 *
 * The method -> grant table the offline Android host enforces (AC-27). It must match the canonical
 * registry files under `protocol/capabilities` (the server copy is `internal/permissions/registry.go`);
 * `CapabilityRegistryParityTest` re-reads those files and fails the build on drift.
 */
object CapabilityRegistry {
    /** Every method with a registry record, sorted by id. Regenerate from the canonical registry, never hand-edit. */
    val ENTRIES: List<CapabilityEntry> = listOf(
        CapabilityEntry("ai.chat", "ai.chat"),
        CapabilityEntry("ai.models", "ai.chat"),
        CapabilityEntry("apps.listInstalled", "launcher"),
        CapabilityEntry("backend.request", "backend"),
        CapabilityEntry("capabilities.describe", null),
        CapabilityEntry("capabilities.status", null),
        CapabilityEntry("config.get", null),
        CapabilityEntry("connections.list", "connections"),
        CapabilityEntry("connections.request", "connections"),
        CapabilityEntry("db.collections", "storage.db"),
        CapabilityEntry("db.createCollection", "storage.db"),
        CapabilityEntry("db.delete", "storage.db"),
        CapabilityEntry("db.insert", "storage.db"),
        CapabilityEntry("db.query", "storage.db"),
        CapabilityEntry("db.transaction", "storage.db"),
        CapabilityEntry("db.update", "storage.db"),
        CapabilityEntry("device.capabilities", null),
        CapabilityEntry("device.info", null),
        CapabilityEntry("files.list", "storage.files"),
        CapabilityEntry("files.read", "storage.files"),
        CapabilityEntry("files.remove", "storage.files"),
        CapabilityEntry("files.write", "storage.files"),
        CapabilityEntry("haptics.play", null),
        CapabilityEntry("jobs.cancel", "jobs.submit"),
        CapabilityEntry("jobs.get", "jobs.submit"),
        CapabilityEntry("jobs.list", "jobs.submit"),
        CapabilityEntry("jobs.submit", "jobs.submit"),
        CapabilityEntry("log.debug", null),
        CapabilityEntry("log.error", null),
        CapabilityEntry("log.info", null),
        CapabilityEntry("log.warn", null),
        CapabilityEntry("navigation.openApp", "launcher"),
        CapabilityEntry("navigation.pop", null),
        CapabilityEntry("navigation.push", null),
        CapabilityEntry("navigation.replace", null),
        CapabilityEntry("notifications.permission", "notifications"),
        CapabilityEntry("notifications.request", "notifications"),
        CapabilityEntry("outbox.cancel", "outbox"),
        CapabilityEntry("outbox.enqueue", "outbox"),
        CapabilityEntry("outbox.retry", "outbox"),
        CapabilityEntry("outbox.status", "outbox"),
        CapabilityEntry("permissions.request", null),
        CapabilityEntry("permissions.status", null),
        CapabilityEntry("storage.delete", "storage.local"),
        CapabilityEntry("storage.get", "storage.local"),
        CapabilityEntry("storage.keys", "storage.local"),
        CapabilityEntry("storage.set", "storage.local"),
        CapabilityEntry("storage.transaction", "storage.local"),
        CapabilityEntry("ui.alert", null),
        CapabilityEntry("ui.toast", null),
        CapabilityEntry("voice.dictate", "voice"),
        CapabilityEntry("voice.record", "voice"),
        CapabilityEntry("voice.transcribe", "voice"),
    )

    /** Ids with a registry record, sorted; lookup is a binary search over this list. */
    val NAMES: List<String> = ENTRIES.map { it.id }

    /** Registry record for [id], or null when the canonical registry has no such method. */
    fun entryFor(id: String): CapabilityEntry? {
        val index = NAMES.binarySearch(id)
        return if (index < 0) null else ENTRIES[index]
    }

    /** Grant required by a registered method, or null when it carries no grant or has no registry record. */
    fun grantFor(id: String): String? = entryFor(id)?.grant

    /** True when the canonical registry contains a method with this exact id. */
    fun isRegistered(id: String): Boolean = entryFor(id) != null
}
