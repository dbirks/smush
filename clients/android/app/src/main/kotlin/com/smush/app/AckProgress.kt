package com.smush.app

import com.smush.core.CacheIo
import java.nio.file.Files
import java.nio.file.Path

/**
 * Journals one deployment sequence's ack state as `<state>\n<accepted>`: the intent is recorded
 * before the send, the acceptance after, so a retry repeats only the same state. A sequence the
 * server has closed (409 STALE_REVISION or 404) is journalled as [TERMINAL]: it is never
 * re-acked or re-installed, and a re-deploy opens a new sequence (AND-ACK-001). A separately
 * journaled `rollback-<sequence>` file keeps the `failed` / `rolled_back` reports of a locally
 * fallen-back install until the server accepts them (G-02, RR26-001).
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

        /**
         * The delay a discarded window re-arms at: the bottom of [recordConflict]'s doubling ladder
         * and the shortest window the writer ever journals.
         */
        private const val FIRST_BACKOFF_DELAY_MS = 1_000L

        /**
         * The delay range [readBackoff] will believe (RR34-004). The writer only ever produces
         * `1_000..3_600_000`; the floor here is 1 rather than 1_000 because a smaller journaled
         * window is still a window, while anything below 1 or above the cap can only be corruption —
         * and is the corruption that made `stampedAt + delay` overflow.
         */
        private const val MIN_JOURNALLED_BACKOFF_MS = 1L
        private const val MAX_BACKOFF_DELAY_MS = 3_600_000L
    }

    /** Diagnostics must never break the sync in flight. */
    private val log: (String) -> Unit = { message -> runCatching { hostLog(message) } }

    private val states = listOf("downloading", "activating", "healthy")
    /**
     * Rollback observations in send order (G-02): the install reports `failed`, then the device
     * reports `rolled_back` when it retained its previous release. `failed` → `rolled_back` is a
     * legal server transition, so replaying in this order always succeeds once the row is `failed`.
     */
    private val rollbackStates = listOf("failed", "rolled_back")
    private fun path(sequence: Long) = root.resolve("ack-$sequence")
    private fun rollbackPath(sequence: Long) = root.resolve("rollback-$sequence")

    fun recordFallback(sequence: Long) {
        setRollback(sequence, mapOf("failed" to false, "rolled_back" to false), "fallback journal for deployment $sequence")
    }

    private fun backoffPath(sequence: Long) = root.resolve("ack-backoff-$sequence")

    /**
     * The retry-backoff journal of [sequence] as (stamped-at, delay), or null when it is absent,
     * unreadable or malformed. Both degradations shorten the wait rather than removing it: a
     * discard makes the next [recordConflict] re-arm at the 1 s bottom of the ladder, so a corrupt
     * journal can at most cost one extra conflict, never a hot retry loop — and never a window the
     * host cannot wait out (RR34-004 corrected the claim that every degradation means "the smallest
     * window": an out-of-range delay disables the window once before it re-arms).
     *
     * RR32-005: the stamp comes from the host wall clock (`HostDeps.clock`, i.e.
     * `System.currentTimeMillis`), so a device whose clock was briefly set far ahead and later
     * corrected would otherwise sit behind a window the corrected clock cannot reach for days, and
     * the deployment would be skipped at every sync with no user-visible reason. A monotonic base
     * (`SystemClock.elapsedRealtime`) was rejected instead of clamped: that counter restarts at zero
     * on reboot, so a journaled window would be nonsense (and instantly expired) exactly in the
     * restart case the journal exists to survive, and the wall clock is what the rest of the ack
     * path stamps — the journal is read on a different process/device boot than it was written.
     * A future stamp is therefore treated as evidence that the clock moved backwards through it:
     * the window is unusable, the journal is deleted and the next conflict re-arms at 1 s.
     *
     * RR34-004 applies the same reasoning to the other half of the line. The writer bounds the
     * delay but the reader did not, and `stampedAt + delay` overflows: a journaled
     * `Long.MAX_VALUE` delay wrapped the deadline negative (window disabled for the cycle, then
     * re-journalled as a *negative* delay by the doubling), and `8000000000000000000` did not
     * overflow at all, so the sequence sat parked for centuries. A delay outside `1..3_600_000` —
     * the only range that cannot be corruption, since the writer itself stops at `1_000..3_600_000` —
     * is therefore malformed: discard it and re-arm at 1 s. The stamp is bounded below by 0 in the
     * same breath, which is what lets [backoffActive] compare `delay > now - stampedAt` without ever
     * adding two longs that can overflow.
     */
    private fun readBackoff(sequence: Long, now: Long): Pair<Long, Long>? {
        val file = backoffPath(sequence)
        val parts = runCatching { String(Files.readAllBytes(file), Charsets.UTF_8).split('\n').map(String::toLong) }.getOrNull()
            ?: return null
        if (parts.size != 2) return null
        val (stampedAt, delay) = parts
        if (stampedAt > now) {
            log("Deployment $sequence backoff journal is stamped ${stampedAt - now} ms in the future; the host clock moved backwards, discarding the window")
            runCatching { io.delete(file) }.onFailure { log("Could not discard the future backoff journal for deployment $sequence: ${it.message}") }
            return null
        }
        val malformed = when {
            stampedAt < 0L -> "is stamped before the epoch ($stampedAt)"
            delay < MIN_JOURNALLED_BACKOFF_MS || delay > MAX_BACKOFF_DELAY_MS ->
                "journals $delay ms, outside $MIN_JOURNALLED_BACKOFF_MS..$MAX_BACKOFF_DELAY_MS"
            else -> null
        }
        if (malformed != null) {
            log("Deployment $sequence backoff journal $malformed; discarding the window")
            runCatching { io.delete(file) }.onFailure { log("Could not discard the malformed backoff journal for deployment $sequence: ${it.message}") }
            return null
        }
        return stampedAt to delay
    }

    fun backoffActive(sequence: Long, now: Long): Boolean {
        val (stampedAt, delay) = readBackoff(sequence, now) ?: return false
        // `now < stampedAt + delay` written so no addition can overflow: [readBackoff] guarantees
        // `0 <= stampedAt <= now`, so `now - stampedAt` is in `0..now` (RR34-004).
        return delay > now - stampedAt
    }

    fun recordConflict(sequence: Long, now: Long) {
        val file = backoffPath(sequence)
        val old = readBackoff(sequence, now)?.second ?: 0L
        // [readBackoff] never returns a delay above the cap, so doubling it cannot overflow.
        val delay = if (old < MIN_JOURNALLED_BACKOFF_MS) FIRST_BACKOFF_DELAY_MS else (old * 2).coerceAtMost(MAX_BACKOFF_DELAY_MS)
        atomicWrite(file, "$now\n$delay", "conflict backoff for deployment $sequence")
        log("Deployment $sequence conflicted without usable current status; retrying after backoff")
    }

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

    /** Atomically replace [target] with [content]; an I/O failure is [AckJournalException]. */
    private fun atomicWrite(target: Path, content: String, describe: String) {
        try {
            io.directories(root)
            val temp = io.tempFile(root, ".ack-")
            try {
                io.write(temp, content.toByteArray())
                io.sync(temp)
                io.move(temp, target, replace = true)
                io.sync(root, directory = true)
            } finally {
                // A failed write must not leak its temp file (AND-ACK-005); after a successful
                // move the delete is a no-op.
                runCatching { io.delete(temp) }
            }
        } catch (e: AckJournalException) {
            throw e
        } catch (e: Exception) {
            throw AckJournalException("$describe: ${e.message}", e)
        }
    }

    private fun write(sequence: Long, state: String, accepted: Boolean) {
        atomicWrite(path(sequence), "$state\n$accepted", "ack journal write for deployment $sequence ($state, accepted=$accepted)")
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
     * Delete leftover `.ack-*.tmp` temp files and the journals (ack, rollback and conflict backoff)
     * of sequences older than [current], after a committed ready(). Best-effort (AND-ACK-005): a
     * failed sweep never fails the deployment that is already committed.
     */
    fun sweep(current: Long) {
        try {
            Files.list(root).use { files ->
                files.forEach { file ->
                    val name = file.fileName.toString()
                    val olderAck = name.startsWith("ack-") &&
                        name.removePrefix("ack-").toLongOrNull()?.let { it < current } == true
                    val olderRollback = name.startsWith("rollback-") &&
                        name.removePrefix("rollback-").toLongOrNull()?.let { it < current } == true
                    // RR32-004: `ack-backoff-<n>` is not matched by olderAck (`removePrefix("ack-")`
                    // yields the non-numeric "backoff-<n>"), so superseded backoff windows used to
                    // leak one file per conflicted sequence — and a recycled sequence number would
                    // inherit a stale window.
                    val olderBackoff = name.startsWith("ack-backoff-") &&
                        name.removePrefix("ack-backoff-").toLongOrNull()?.let { it < current } == true
                    if (name.startsWith(".ack-") || olderAck || olderRollback || olderBackoff) {
                        runCatching { io.delete(file) }.onFailure { log("Could not delete $name: ${it.message}") }
                    }
                }
            }
        } catch (e: Exception) {
            log("Could not sweep old ack journals: ${e.message}")
        }
    }

    /**
     * The journaled rollback observations for [sequence], in send order, as (state, accepted)
     * pairs. An absent journal means nothing was journaled; an unreadable or malformed journal is
     * treated as undelivered — every state comes back pending, and re-sending is always legal
     * (a same-state repeat is idempotent, and `failed` → `rolled_back` is allowed).
     */
    private fun rollbackEntries(sequence: Long): List<Pair<String, Boolean>> {
        val file = rollbackPath(sequence)
        if (!Files.exists(file)) return emptyList()
        return try {
            val lines = String(Files.readAllBytes(file), Charsets.UTF_8).split('\n')
            check(lines.size % 2 == 0) { "odd line count ${lines.size}" }
            val pairs = lines.chunked(2)
            check(pairs.all { pair -> pair[0] in rollbackStates && pair[1] in setOf("true", "false") })
            pairs.map { pair -> pair[0] to (pair[1] == "true") }
        } catch (e: Exception) {
            log("The rollback journal for deployment $sequence cannot be read or is malformed (${e.message}); re-sending every rollback observation")
            rollbackStates.map { it to false }
        }
    }

    /**
     * The rollback observations for [sequence] the server has not yet accepted, in send order:
     * these reports must be replayed before the sequence is treated as closed (G-02, RR26-001).
     */
    fun pendingRollback(sequence: Long): List<String> {
        val entries = rollbackEntries(sequence)
        return rollbackStates.filter { state -> entries.any { it.first == state && !it.second } }
    }

    /** True when [sequence] has a journaled rollback observation the server has not accepted. */
    fun hasPendingRollback(sequence: Long): Boolean = pendingRollback(sequence).isNotEmpty()

    private fun writeRollback(sequence: Long, state: String, accepted: Boolean) {
        require(state in rollbackStates) { "not a rollback observation: $state" }
        val byState = rollbackEntries(sequence).associate { it.first to it.second }.toMutableMap()
        byState[state] = accepted
        setRollback(sequence, byState, "rollback journal write for deployment $sequence ($state, accepted=$accepted)")
    }

    /** Atomically replace the rollback journal with [byState]; an empty map deletes the file. */
    private fun setRollback(sequence: Long, byState: Map<String, Boolean>, describe: String) {
        val content = rollbackStates.mapNotNull { s -> byState[s]?.let { "$s\n$it" } }.joinToString("\n")
        if (content.isEmpty()) {
            io.delete(rollbackPath(sequence)) // a no-op when the file is absent
            return
        }
        atomicWrite(rollbackPath(sequence), content, describe)
    }

    /**
     * Record that the rollback observation [state] for [sequence] no longer needs to be sent —
     * the server row is already past it (its status reports a state beyond it, or a CONFLICT
     * says so). Best-effort: a failed discard is simply re-dropped on the next sync, where the
     * observation conflicts again.
     */
    fun discardRollback(sequence: Long, state: String) {
        val byState = rollbackEntries(sequence).associate { it.first to it.second }.toMutableMap()
        if (byState.remove(state) == null) return
        try {
            setRollback(sequence, byState, "rollback journal drop for deployment $sequence ($state)")
        } catch (e: Exception) {
            log("Could not drop the $state rollback observation for deployment $sequence: ${e.message}")
        }
    }

    /**
     * Delete the entire rollback journal for [sequence]: the server row is in the terminal-most
     * state (rolled_back) and every pending report is due no more. Best-effort; a failed clear
     * is re-attempted on the next sync.
     */
    fun clearRollback(sequence: Long) {
        try {
            setRollback(sequence, emptyMap(), "rollback journal clear for deployment $sequence")
        } catch (e: Exception) {
            log("Could not clear the rollback journal for deployment $sequence: ${e.message}")
        }
    }

    /**
     * Deliver the rollback observation [state] (`failed` or `rolled_back`) for [sequence] through
     * [send], journaled intent-before / acceptance-after, so a locally fallen-back install is
     * always reported to the server even when the send fails transiently or the process restarts:
     * the observation stays in the rollback journal and is replayed until the server accepts it
     * (G-02, RR26-001).
     * - A terminal sequence is never re-acked (AND-ACK-001).
     * - A pre-send intent write failure throws [AckJournalException]: retryable, and the caller
     *   must not report it to the server as a deployment failure (AND-ACK-003).
     * - A post-send accepted write failure is logged and swallowed: the send already succeeded,
     *   and the server accepts the duplicate same-state re-send idempotently (AND-ACK-002).
     */
    fun sendRollback(sequence: Long, state: String, send: () -> Unit) {
        require(state in rollbackStates) { "not a rollback observation: $state" }
        if (isTerminal(sequence)) {
            log("Deployment $sequence is terminal on the server; not re-sending $state")
            return
        }
        val accepted = rollbackEntries(sequence).any { it.first == state && it.second }
        if (accepted) return
        writeRollback(sequence, state, false)
        send()
        try {
            writeRollback(sequence, state, true)
        } catch (e: Exception) {
            log("Delivered $state for deployment $sequence but the rollback journal write failed (${e.message}); the next sync re-sends the same state")
        }
    }
}
