package com.smush.app

/**
 * What one acknowledgement CONFLICT means for the sequence that owes the acknowledgement, decided only
 * from the status being reported and the live status the server named in `error.details.currentStatus`
 * — never from the sync snapshot.
 *
 * This is the AC-11 disposition table (RR39-009). It is the single source of truth on the Android side
 * for the three branches `HostRepository.sync` used to inline, and it is shared with Apple's
 * `SyncService.ackConflictDisposition(sent:currentStatus:)` through
 * `protocol/fixtures/ack-conflict-dispositions.json`: every (sent status × live status) pair, including
 * a missing and an unrecognised status, is pinned by that one file, which both hosts run against their
 * own implementation. A table edited on one host therefore fails CI on the other.
 *
 * The reading of each outcome, and why the unsafe-looking one is the safe one:
 * * [TERMINAL] — the device was still climbing `queued → downloading → activating → healthy` and the
 *   server says the row is `failed` / `rolled_back`, so the sequence is closed: the owed observation is
 *   dropped, the release is never installed, and a re-deploy opens a new sequence (AND-ACK-001).
 * * [SUPERSEDED] — the row already reports this status or a later one on the same ladder (or the device
 *   reported `failed` and the row has since moved on to `healthy` / `rolled_back`): the server has
 *   nothing left to learn from this acknowledgement, so it counts as satisfied and the install proceeds.
 * * [BACKOFF] — a status the host knows that is neither terminal nor a later rung of the ladder (today
 *   that means `blocked`, or a row that moved backwards). The transition is ambiguous, so the
 *   acknowledgement stays owed, the conflict window is armed/advanced, and the sequence is parked until
 *   the window passes — the host keeps waiting because it still has something to report.
 * * [UNSUPPORTED] — the CONFLICT carried no `error.details.currentStatus`, or one that is not a
 *   deployment status this host knows. ADR-0032 requires the field, so such a server is unsupported and
 *   the transition is ambiguous the same way; ADR-0032 says fail closed (never guess `superseded` and
 *   install anyway), which is why [HostRepository.sync] treats it exactly like [BACKOFF].
 */
internal enum class AckDisposition {
    /** The server closed the sequence: drop the owed acknowledgement and install nothing. */
    TERMINAL,

    /** The server already has this observation or a later one: the acknowledgement is satisfied. */
    SUPERSEDED,

    /** Ambiguous conflict against a known status: keep the acknowledgement and retry behind the window. */
    BACKOFF,

    /** No usable `error.details.currentStatus` (ADR-0032): ambiguous, and the server is unsupported. */
    UNSUPPORTED,
}

/** The forward ladder of B-04's deployment state machine, in the order a healthy install walks it. */
private val ACK_FORWARD_LADDER = listOf("queued", "downloading", "activating", "healthy")

/** The deployment statuses either host's ack model can name (ADR-0032's `currentStatus` domain). */
private val ACK_KNOWN_STATUSES = ACK_FORWARD_LADDER + listOf("failed", "blocked", "rolled_back")

/**
 * The disposition table itself: a pure function of the status being acked ([sent]) and the live status
 * the server reported ([current], null when the CONFLICT named none). Identical results to the branches
 * this replaced in `HostRepository.sync`, and identical dispositions to Apple's Swift implementation.
 */
internal fun ackConflictDisposition(sent: String, current: String?): AckDisposition {
    if (current == null || current !in ACK_KNOWN_STATUSES) return AckDisposition.UNSUPPORTED
    val sentIndex = ACK_FORWARD_LADDER.indexOf(sent)
    if (sentIndex >= 0) {
        if (current == "failed" || current == "rolled_back") return AckDisposition.TERMINAL
        val currentIndex = ACK_FORWARD_LADDER.indexOf(current)
        if (currentIndex >= sentIndex) return AckDisposition.SUPERSEDED
    } else if (sent == "failed" && (current == "healthy" || current == "rolled_back")) {
        return AckDisposition.SUPERSEDED
    }
    return AckDisposition.BACKOFF
}
