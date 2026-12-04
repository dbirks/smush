package com.smush.app

import com.smush.core.CacheIo
import java.nio.file.Files
import java.nio.file.Path

/**
 * Journals one deployment sequence's ack state as `<state>\n<accepted>`: the intent is recorded
 * before the send, the acceptance after, so a retry repeats only the same state. A sequence the
 * server has closed (409 STALE_REVISION or 404) is journalled as [TERMINAL]: it is never
 * re-acked or re-installed, and a re-deploy opens a new sequence (AND-ACK-001).
 */
internal class AckProgress(private val root: Path, private val io: CacheIo, hostLog: (String) -> Unit = {}) {
    /**
     * A journal I/O failure. It is retryable and never a deployment failure: a pre-send write
     * failure must not be reported to the server as a `failed` deployment (AND-ACK-003).
     */
    class AckJournalException(message: String, cause: Throwable? = null) : Exception(message, cause)

    companion object {
        /** Journal state recording that the server has closed the sequence (terminal). */
        const val TERMINAL = "terminal"
    }

    /** Diagnostics must never break the sync in flight. */
    private val log: (String) -> Unit = { message -> runCatching { hostLog(message) } }

    private val states = listOf("downloading", "activating", "healthy")
    private fun path(sequence: Long) = root.resolve("ack-$sequence")

    private sealed class Record {
        object Absent : Record()
        object Unknown : Record()
        data class Lines(val lines: List<String>) : Record()
    }

    /**
     * The journaled `<state>\n<accepted>` lines for [sequence]: [Record.Lines] when readable,
     * [Record.Absent] when there is no journal, [Record.Unknown] when the file exists but cannot be
     * read. Read errors are surfaced — logged, not swallowed as "never acked" — and an unknown
     * journal is treated as never-accepted, so the current state is re-sent (AND-ACK-004).
     */
    private fun record(sequence: Long): Record = when {
        !Files.exists(path(sequence)) -> Record.Absent
        else -> try {
            Record.Lines(String(Files.readAllBytes(path(sequence)), Charsets.UTF_8).split('\n'))
        } catch (e: Exception) {
            log("The ack journal for deployment $sequence cannot be read (${e.message}); treating it as unknown and re-sending from the current state")
            Record.Unknown
        }
    }

    private fun stateOf(lines: List<String>?): Int = lines?.firstOrNull()?.let(states::indexOf) ?: -1

    /** Index of [sequence]'s last journaled state in the send order, or -1 when none is known. */
    fun rank(sequence: Long): Int = (record(sequence) as? Record.Lines)?.let { stateOf(it.lines) } ?: -1

    /**
     * True when a `healthy` re-send is warranted for [sequence]: a known journaled state, or a
     * journal that exists but cannot be read — re-sending healthy is idempotent and heals a lost
     * healthy ack. Absent and terminal journals never re-send (AND-ACK-004, AND-ACK-001).
     */
    fun journaled(sequence: Long): Boolean = when (val record = record(sequence)) {
        is Record.Lines -> stateOf(record.lines) >= 0
        is Record.Unknown -> true
        is Record.Absent -> false
    }

    /** True when the server closed [sequence] and it is recorded as terminal in its journal. */
    fun isTerminal(sequence: Long): Boolean =
        (record(sequence) as? Record.Lines)?.lines?.firstOrNull() == TERMINAL

    private fun write(sequence: Long, state: String, accepted: Boolean) {
        try {
            io.directories(root)
            val temp = io.tempFile(root, ".ack-")
            try {
                io.write(temp, "$state\n$accepted".toByteArray())
                io.sync(temp)
                io.move(temp, path(sequence), replace = true)
                io.sync(root, directory = true)
            } finally {
                // A failed write must not leak its temp file (AND-ACK-005); after a successful
                // move the delete is a no-op.
                runCatching { io.delete(temp) }
            }
        } catch (e: AckJournalException) {
            throw e
        } catch (e: Exception) {
            throw AckJournalException("ack journal write for deployment $sequence ($state, accepted=$accepted): ${e.message}", e)
        }
    }

    /**
     * Record that the server has closed [sequence]: a 409 STALE_REVISION or 404 response
     * means the row is terminal (failed, rolled back, or superseded) and a re-deploy opens a new
     * sequence (AND-ACK-001). Best-effort: a failed mark is re-attempted on the next 409, and a
     * newer sequence installs either way.
     */
    fun markTerminal(sequence: Long, reason: String) {
        log("Deployment $sequence is closed on the server ($reason); recording it as terminal and stopping its acks")
        try {
            write(sequence, TERMINAL, false)
        } catch (e: Exception) {
            log("Could not record the terminal journal for deployment $sequence: ${e.message}")
        }
    }

    /**
     * Send [state] for [sequence] through [send], journalled intent-before / acceptance-after.
     * - A terminal sequence is never re-acked (AND-ACK-001).
     * - A pre-send intent write failure throws [AckJournalException]: retryable, and the caller
     *   must not report it to the server as a deployment failure (AND-ACK-003).
     * - A post-send accepted write failure is logged and swallowed: the send already succeeded,
     *   and the server accepts the duplicate same-state re-send idempotently (AND-ACK-002).
     */
    fun send(sequence: Long, state: String, send: () -> Unit) {
        if (isTerminal(sequence)) {
            log("Deployment $sequence is terminal on the server; not re-sending $state (a new deploy starts a new sequence)")
            return
        }
        val next = states.indexOf(state)
        val record = record(sequence)
        val old = stateOf((record as? Record.Lines)?.lines)
        val accepted = (record as? Record.Lines)?.lines?.getOrNull(1) == "true"
        if (old >= 0 && (next < old || (next == old && accepted))) return
        if (next > old) write(sequence, state, false)
        send()
        try {
            write(sequence, state, true)
        } catch (e: Exception) {
            log("Delivered $state for deployment $sequence but the journal write failed (${e.message}); the next sync re-sends the same state")
        }
    }

    /**
     * Delete leftover `.ack-*.tmp` temp files and the journals of sequences older than [current],
     * after a committed ready(). Best-effort (AND-ACK-005): a failed sweep never fails the
     * deployment that is already committed.
     */
    fun sweep(current: Long) {
        try {
            Files.list(root).use { files ->
                files.forEach { file ->
                    val name = file.fileName.toString()
                    val older = name.startsWith("ack-") &&
                        name.removePrefix("ack-").toLongOrNull()?.let { it < current } == true
                    if (name.startsWith(".ack-") || older) {
                        runCatching { io.delete(file) }.onFailure { log("Could not delete $name: ${it.message}") }
                    }
                }
            }
        } catch (e: Exception) {
            log("Could not sweep old ack journals: ${e.message}")
        }
    }
}
