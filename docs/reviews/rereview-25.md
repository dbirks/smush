reviewer = Codex
date = 2026-12-04
HEAD reviewed = 1a52ec1af502e242447049595b5984bbe58f7f6f

# Independent re-review 25

Scope: RR24-001 and the previously closed acknowledgement queue items. Source review; no local Swift or simulator execution.

## Findings

No new Critical or High findings identified.

## Verdicts

- **RR24-001 — CLOSED for the reported direct-delivery crash window when the write succeeds; not an unconditional durability guarantee.** Under the per-app lock, incoming acks are staged and marked dirty before I/O (`SyncService.swift:903-911`). Once the queue is loaded, `persistPendingAcks` writes the staged snapshot before the send loop (`:936-947`), so a process death after an accepted prefix leaves the snapshot available for replay. A write failure is logged and delivery proceeds with dirty memory; a crash during that condition can still lose the unsent suffix. This is the explicitly chosen best-effort policy in ADR-0031. Compaction and eviction also limit what is staged.
- **Unloaded/read failure.** The service reads and merges disk before writing or sending (`:912-924`). If the read fails, a nonempty batch goes through `updatePendingAcks`, which retries the read and merges before writing; a second read failure throws and retains dirty memory without overwriting unread disk (`:930-934, 822-858`). Empty input calls the persistence helper, which does nothing while unloaded (`:926-928, 861-862`). Flush likewise returns without sending if loading fails (`:995-996`).
- **Dirty state and cleanup.** A successful snapshot write clears dirty only if memory still matches that snapshot; failure leaves it set (`:861-867`). After sends, nonempty input forces `updatePendingAcks` even if the prior queue and remaining queue are both empty (`:977-984`): successful cleanup removes `pending-acks.json` (`ReleaseCache.swift:454-465`). Thus a normal successful direct send leaves an empty disk queue. A failed empty cleanup is logged, leaves dirty set, and can replay the persisted snapshot after restart; failure to persist a nonempty remainder throws.
- **RR19-001 — remains CLOSED for the reported repeated write-failure path**, subject to the previously stated storage, compaction and eviction limits: staging still precedes throwing I/O, and a nonempty failed remainder remains in memory.
- **RR20-002 — CLOSED as amended by ADR-0031.** The old avoidance of a direct-send disk write is deliberately reversed; successful delivery followed by failed empty cleanup is logged rather than thrown. Partial delivery followed by failure to persist a nonempty remainder can still throw and is documented.
- **RR21-001 — remains CLOSED for graph loop erasure under its stated assumptions**, not for arbitrary replay, payload validation, or concurrent ordering. `enqueueAck` is unchanged (`:710-725`). **RR21-003 — remains CLOSED for documentation and the partial-delivery test**, not a guarantee against throwing after partial delivery (`:896-897, 979-983`).
- **RR22-001 — remains CLOSED for overflow overtaking and successful return from its volatile inbox.** The inbox and cap have not returned; per-app FIFO continuation admission remains (`:879-893`). Waiters themselves are volatile while parked.
- **RR23-001 — remains CLOSED for the reported accepted-prefix replay:** typed CONFLICT drops only that entry, whereas STALE_REVISION or 404 drops its sequence, in direct and flush loops (`:694-707, 960-967, 1028-1035`). **RR23-004 — remains CLOSED for transient-error flag loss:** transient errors queue the failed entry and block later sends (`:969-973`); non-retryable rejection and other stated limits remain.

## Notes

- ADR-0031 accepts RR22-002/003, RR23-002/003 and RR24-002/003/004. This review found no new Critical or High consequence of those tradeoffs.
- The added interruption test starts a second service while the first is blocked, then lets the first finish; it checks a mock state machine, not an actual process kill or the Go server (`SyncServicePendingAckReadErrorTests.swift:190-210`). The write-failure test checks delivery and in-memory emptiness, not disk cleanup (`:212-222`). The rollback test fixture omits detail, while the real server requires it. These tests do not establish actual crash or server integration behavior.
- Successful file operations are evidence of the code path, not proof of power-loss durability. Queue caps, oversized-file discard, write failures, and parked callers remain limitations recorded in earlier reviews.

## Checks

- `git rev-parse HEAD c7adae3 8ebe736 1a52ec1` → HEAD `1a52ec1af502e242447049595b5984bbe58f7f6f`; reviewed `git show 1a52ec1`, queue helpers, storage, tests, and prior verdicts. Spec B-04 and G-02 checked.
- `git diff --check 1a52ec1^ 1a52ec1 -- clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift clients/apple/Packages/SmushCore/Tests/SmushCoreTests/SyncServicePendingAckReadErrorTests.swift` → no output.
- `gh run list --workflow 'Apple Simulator CI' --json workflowName,status,conclusion,url,headSha --limit 100` → [c7adae3](https://github.com/dbirks/smush/actions/runs/47372010272) in progress; [8ebe736](https://github.com/dbirks/smush/actions/runs/47375886176) completed, cancelled; [1a52ec1](https://github.com/dbirks/smush/actions/runs/47376750663) pending. No compile or simulator success is inferred, and no hardware result is claimed.
