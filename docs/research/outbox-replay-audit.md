# Outbox replay audit: Apple and Android client outboxes vs. server idempotency

Read-only audit. The ack queues previously had five bug classes (lost entries on
write failure, reordering, throwing after delivery, unbounded growth, wedging on
a permanent 4xx). This audit checks the **app-action outbox** on both clients —
and the server-side replay/idempotency they depend on — for the same classes.

Code under audit:

- Apple: `clients/apple/Packages/SmushCore/Sources/SmushCore/Outbox.swift`
  (logic + flush), `OutboxStore.swift` (SQLite + in-memory stores),
  `OutboxSuspendFlusher.swift`, `SyncService.swift` (flush caller),
  `CapabilityBroker.swift` (bridge).
- Android: `clients/android/core/src/main/kotlin/com/smush/core/Outbox.kt`
  (logic + flush), `OutboxBridge.kt`, `ApiClient.kt` (`replay`),
  `clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt`,
  `HostRepository.kt` (flush caller).
- Server: `internal/idempotency/idempotency.go` (receipt store/middleware),
  wired at `internal/connections/routes.go:120`,
  `internal/providers/routes.go:87`, `internal/backend/routes.go:204`;
  `jobs.submit` replays dedupe on `(app_id, device_id, idempotency_key)`
  (`internal/jobs/queue.go:334-382,437`). There is no dedicated outbox endpoint:
  replay redelivers to the same routes carrying `Idempotency-Key`
  (Apple `Outbox.swift` `OutboxReplayHTTP.buildRequestSpec`;
  Android `ApiClient.kt:331-404`), verified byte-for-byte by the shared fixtures
  `protocol/fixtures/outbox-replay/*.json`.

## Verdict matrix

| Bug class | Apple | Android | Server |
|---|---|---|---|
| 1. Lost entries on write failure | absent | absent | n/a (reserve-before-dispatch is the same fix) |
| 2. Reordering | absent | **present (minor)** | n/a |
| 3. Throwing after delivery | absent per-item; residual at flush level | absent per-item; residual at sync level | absent |
| 4. Unbounded growth | **present (no terminal count cap)** | absent (age + count cap) | **present (receipts never purged)** |
| 5. Wedge on a permanent 4xx | absent | absent | absent |

## 1. Lost entries on write failure

**Apple — absent.** `enqueue` runs entirely inside one SQLite transaction
(`Outbox.swift:98-147`); the store opens `journal_mode=WAL; synchronous=FULL`
(`OutboxStore.swift:274-276`) and wraps every unit in
`BEGIN IMMEDIATE` … `COMMIT`, rolling back and rethrowing on any error
(`OutboxStore.swift:240-249`). A disk-full or I/O failure at statement or commit
time therefore propagates out of `enqueue` (the broker surfaces the error to the
app, `CapabilityBroker.swift:1776+` — `handleOutbox` does not catch
`enqueue` throws); no row is acknowledged-and-lost. The flush claim (`.sending`,
`Outbox.swift:300-353`) is likewise committed before `send` is invoked, so a
process death loses nothing: `sending` rows are flushed again
(`Outbox.swift:254-258`).
Scenario checked: kill the app after the server commits the action but before
the client records `.sent` — the row survives as `.sending` and replays with the
same key.
Tests: `OutboxTests.testPersistedBeforeResolveAndSurvivesSQLiteReopen`
(commit visible to an independent reader before return),
`OutboxProcessKillTests.testPhase1EnqueueSendThenDie` / `testPhase2RecoverAfterKill`
(real SIGKILL mid-flush, exactly-once after restart),
`OutboxLostResponseTests.testKillMidFlightBeforeRecordingResponseReplaysSameKeyOnReopenAndSettlesOnce`.
Gap (NOTES): Apple has no disk-full fault-injection unit test equivalent to
Android's `OutboxDiskFullTest`; durability is argued from the pragmas + kill
tests only.

**Android — absent.** Same design: `SqliteOutboxStore.transaction` wraps the
block in `inTransactionKeepingCause` (real transaction, rollback + rethrow,
`SqliteOutboxStore.kt:74-97`) with `PRAGMA synchronous=FULL` (`:26`) and WAL
(`:57`); `put` uses `replaceOrThrow`, which throws rather than silently failing
(`:91`). A refused statement or commit escapes `enqueue` with no partial row.
Tests: core `OutboxDiskFullTest.statementFullEscapesEnqueueWithNoPartialRow`,
`commitFullEscapesEnqueueWithNoPartialRow`,
`flushRefusedCommitBeforeDeliveryEscapesWithoutPartialState`; instrumented
`OutboxDiskFullTest.enqueueFailsCleanlyWhenDbIsFullAndRecoveryReplaysCommits`
(real `page_count` limit), `OutboxProcessDeathTest.writeThenVerifyAfterForceStop`,
`OutboxDurabilityTest.productionOutboxOpensWithDurableSettings`,
`OutboxPersistenceTest.survivesReopen`,
`OutboxInFlightKillTest.replaysSendingRowAfterProcessKill`.

## 2. Reordering

**Apple — absent.** `SQLiteOutboxStore.all()` returns rows
`ORDER BY created_at_ms ASC, rowid ASC` (`OutboxStore.swift:332`); `rowid` is
insertion order and status updates are `INSERT … ON CONFLICT(id) DO UPDATE`
(`OutboxStore.swift:396`), which preserves the rowid, so flush processes items
in FIFO enqueue order even for same-millisecond bursts (the candidate id list is
captured once and iterated in order, `Outbox.swift:254-258, 269`).
No test asserts FIFO tie-break; the in-memory store mirrors it with an explicit
order counter (`OutboxStore.swift:139-165`).

**Android — present (minor).** The production store sorts
`ORDER BY createdAt,id` (`SqliteOutboxStore.kt:81`), where `id` is a random
UUID (`core Outbox.kt:118`) and `createdAt` is millisecond-granular
(`System.currentTimeMillis`, `Outbox.kt:98`). Two items enqueued within the same
millisecond replay in **UUID lexicographic order, not enqueue order**.
Concrete scenario: an app loop calling `outbox.enqueue` twice (or a burst
delivery) inside one millisecond queues `orders.create` then `orders.note`; the
note's UUID sorts first, so `HostRepository.sync`'s flush (`HostRepository.kt:717`)
replays B before A. The core unit tests hide this: `OutboxTest.MemoryStore` is a
`linkedMap` read back in insertion order (`OutboxTest.kt:7-12`), so no test
covers the production tie-break, and the ordering difference vs. Apple (rowid)
is a parity divergence.
Related, shared and by design (not counted as this bug): per-item backoff lets a
newer ready item overtake an older deferred one (Apple `Outbox.swift:283, 316`;
Android `Outbox.kt:155`), and `retry` resets an old failed item to the head of
the retry queue.

## 3. Throwing after delivery

**Apple — absent per item; residual at flush level.** The mark-`.sent` write is
inside the same `do` as `send` (`Outbox.swift:360-368`), so a store failure on
the settle write never escapes as a throw after delivery: it falls into the
catch and takes one of the two record paths, and the flush loop never rethrows
after a successful delivery of the same item. (One wrinkle, finding 5: because
the SQLite layer raises `SmushError(.INTERNAL)` and `retryable` defaults to
false (`Protocol.swift:204`), a failed mark-sent write is classified terminal
by `terminalFailureCode` (`Outbox.swift:448`) and the delivered row becomes
`failed`, where Android would requeue it `pending`. The tested transport-loss
paths do requeue `pending` with the same key (`Outbox.swift:376-390`).) The
flush *caller* also swallows:
`SyncService.flushOutboxes` uses `_ = try? await box.flush(...)`
(`SyncService.swift:593`), so a store error on a later item's claim transaction
after an earlier item was delivered cannot surface as a post-delivery throw to
the app.
Tests: `OutboxLostResponseTests.testLostResponseReplaysSameKeyAfterSQLiteReopenAndSettlesExactlyOnce`
(delivered, unrecorded → same-key replay, settles once),
`OutboxTests.testLostResponseRetriesWithSameIdempotencyKey`.

**Android — absent per item; residual at sync level.** Symmetric design:
`change { status = "sent" }` sits inside the `try` (`core Outbox.kt:166-168`),
so a refused mark-sent commit falls into the generic `catch`, which demotes the
row to `pending`, bumps `attempts`, and defers — no throw, and the next flush
replays the same `Idempotency-Key`. Covered directly by
`OutboxDiskFullTest.flushDeliverySurvivesRefusedMarkSentCommitAndReplaysSameKey`
(delivered, commit refused → `pending`/attempts=1, replayed with same key,
settles `sent`). Server-restart variant:
`OutboxServerRestartTest.replayAfterServerRestartDeliversExactlyOnce` (real API
child process SIGTERM'd between attempt and settle; pre-restart receipt dedupes
the replay). Residual: `HostRepository.kt:717` calls `flush` uncaught inside
`sync()`, so a store throw on item N+1 propagates out of `sync()` *after* item N
was delivered and skips the rest of the sync pass; `MainActivity.kt:244` wraps
the call in `runCatching`, so this aborts one sync cycle rather than crashing
(Apple has the equivalent effect suppressed by `try?`).

**Server — absent.** The middleware never throws away a delivered effect: the
reservation commits before dispatch (`idempotency.go:256` comment, step 2), the
outcome (including a rendered handler *error*) is settled on the row afterwards
(`idempotency.go:268-277`), and the crash window after dispatch returns 409
`previous attempt outcome unknown` (`idempotency.go:237,282`) instead of
re-calling upstream. Covered by `TestInProgressReplayDoesNotRecallUpstream`,
`TestSettleFailureAfterUpstreamLeavesUnknownOutcome`,
`TestHandlerErrorRecordsOutcome`.

## 4. Unbounded growth

**Apple — present (no terminal-row count cap).** Pruning is age-based only:
`pruneExpiredTerminalItems` deletes terminal rows older than
`terminalRetentionMs` = 7 days, on enqueue and flush
(`Outbox.swift:49, 423-431, 99, 255`). The 512-row / 5 MiB quotas count only
*active* items (`Outbox.swift:116-131`), and there is no
`MAX_TERMINAL_ITEMS_PER_APP` analogue. Concrete scenario: a health app enqueues
200 actions/day that all deliver → up to ~1,400 `.sent` rows per app (payloads
up to 256 KB each, bounded only by total churn) sit in `outbox.sqlite` for the
full 7-day window, and `tx.all()` is read whole by every enqueue/flush
transaction, so per-op cost grows with the terminal backlog.
Tests: `OutboxTests.testQuotasRowsAndBytesPerApp` exercises the >7-day age
prune only (`OutboxTests.swift:591-622`); no count-cap test exists because the
cap does not exist. Follow-up: port Android's excess-terminal prune.
Shared with Android (quasi-growth, worth one fix for both): `conflict`
(generation-mismatch) rows are **non-terminal**
(`OutboxStore.swift:44-48`; terminal statuses are sent/cancelled/failed only),
never retried (`flush` candidates are pending/sending, `Outbox.swift:256-258`)
and never pruned by age, so they permanently occupy the 512-row/5 MiB active
quota — an app pinned to an old generation can wedge its enqueue path on QUOTA
forever unless the app explicitly calls `outbox.retry`. Same for `pending` rows
pinned to a *different* server pairing (de-paired device): they are only
annotated `lastError = "belongs to another server"` and kept pending
(`Outbox.swift:284-290`).

**Android — absent.** `pruneTerminalItems` enforces both the 7-day age cutoff
**and** a per-app cap of `MAX_TERMINAL_ITEMS_PER_APP = 512` (oldest-first,
with the just-cancelled row preserved), on enqueue, cancel and flush
(`core Outbox.kt:53, 59-83, 105, 130, 148`). Test:
`OutboxTest.prunesExpiredAndExcessTerminalRows`. The `conflict`/foreign-pairing
non-terminal retention noted above applies identically
(`Outbox.kt:54, 155-161`).

**Server — present (receipt table is append-only in practice).**
`idempotency_receipts` rows settle with a 24 h replay window
(`idempotency.go:41`), but nothing ever deletes them: an expired `done` row is
reused only if the *same* key returns (`reserve`, `idempotency.go:151-190`);
otherwise — including forever-409 `in_progress` rows from crashed attempts —
the row (with its full response body) accumulates one per device call forever.
No test asserts receipt cleanup. Bounded per key/actor, unbounded in total;
belongs to the same class and is cheap to fix with a sweeper keyed on
`started_at`/`created_at`.

## 5. Wedge on a permanent 4xx

**Apple — absent.** `terminalFailureCode` (`Outbox.swift:433-451`): any 4xx
marks the item `.failed` immediately **unless** the server problem says
`retryable` or the status is 401/408/425/429 (auth churn, timeout, too-early,
rate limit), which keep the exponential-backoff path
(`Outbox.swift:456-462`, cap 900 s + 0.8-1.2 jitter, `maxAttempts = 8` at
`Outbox.swift:46` — attempt 9 is never made). So a permanent 400/403/404/409
fails fast to a terminal state instead of wedging; transient 429s exhaust the
attempt cap and terminate. Test:
`OutboxTests.testNonRetryable4xxMarksTerminalFailedWithServerCodeWhile5xxRetries`
(`OutboxTests.swift:1134`), plus
`testExponentialBackoffCapJitterAndMaxAttempts` and
`testOtherServerRevokedGrantAndGenerationConflictBlockDelivery` (DENIED → failed).

**Android — absent.** Same classification
(`core Outbox.kt:84-93`: 4xx outside {401,408,425,429} → terminal code;
`MAX_ATTEMPTS = 8`, `MAX_BACKOFF_MS = 900_000` at `Outbox.kt:51-52`, backoff in
the flush catch `Outbox.kt:176-181`). Test:
`OutboxTest.terminal4xxFailsFastWhile401408429Retry` (`OutboxTest.kt:113`).
Parity note: Android ignores the problem body's `retryable` flag, but with the
server's current mapping (`httpx.go:49,69-72`: retryable only for UNAVAILABLE→503
and TIMEOUT→504, both 5xx) this is behaviourally equivalent to Apple's check.

**Server — absent.** A permanent handler error is *recorded*, not re-run: the
rendered error is settled as the receipt (`idempotency.go:264-277`) and every
replay returns it verbatim within the window; the contract test asserts the
client-visible 409 on body mismatch never reaches upstream
(`outbox_replay_contract_test.go:268-280`, `TestHandlerErrorRecordsOutcome`).
The one designed non-wedge that clients must *not* retry is the 409
"previous attempt outcome unknown" (`idempotency.go:14-18`): both clients fail
the row terminally on it, which is correct — a fresh key is the only recovery,
and the outbox never mints a new key for an existing row.

## Which tests cover what

| Class | Apple | Android | Server |
|---|---|---|---|
| Lost on write failure | `OutboxTests.testPersistedBeforeResolveAndSurvivesSQLiteReopen`, `OutboxProcessKillTests` (phase 1+2) | `OutboxDiskFullTest` (core unit + instrumented), `OutboxProcessDeathTest`, `OutboxDurabilityTest`, `OutboxPersistenceTest` | `TestConcurrentReservationAcrossConnections`, `TestSettledWinnerBeforeLoserInsert` |
| Reordering | — (no FIFO tie-break test) | — (MemoryStore hides SQL ordering; **gap**) | n/a |
| Throw after delivery | `OutboxLostResponseTests` (both tests), `OutboxTests.testLostResponseRetriesWithSameIdempotencyKey` | `OutboxDiskFullTest.flushDeliverySurvivesRefusedMarkSentCommitAndReplaysSameKey`, `OutboxServerRestartTest.replayAfterServerRestartDeliversExactlyOnce`, `OutboxInFlightKillTest` | `TestInProgressReplayDoesNotRecallUpstream`, `TestSettleFailureAfterUpstreamLeavesUnknownOutcome` |
| Unbounded growth | `OutboxTests.testQuotasRowsAndBytesPerApp` (age prune only; **count cap untested/missing**) | `OutboxTest.prunesExpiredAndExcessTerminalRows`, `OutboxTest.quotas` | — (**no receipt-cleanup test/feature**) |
| Permanent 4xx wedge | `OutboxTests.testNonRetryable4xxMarksTerminalFailedWithServerCodeWhile5xxRetries`, `testExponentialBackoffCapJitterAndMaxAttempts` | `OutboxTest.terminal4xxFailsFastWhile401408429Retry`, `backoffAndAttemptLimit` | `TestHandlerErrorRecordsOutcome`, `TestOutboxReplayContract` (409 on changed body) |
| Replay request shape (cross-cutting) | `OutboxReplayContractTests.testReplayMatchesSharedRequests`, `OutboxTests.testOutboxReplayContractRoutesIdempotencyKeyAndDPoPNonceRetry`, `RealServerReplayTests` | `OutboxReplayContractTest.replayMatchesSharedRequests`, `RealServerReplayTest`, `OutboxBridgeTest`, `CapabilityBrokerTest` | `TestOutboxReplayContract` (`outbox_replay_contract_test.go:66`, fixtures `protocol/fixtures/outbox-replay/*.json`), `jobs_restart_wire_test.go` (key `ac11-outbox-key-1`) |

## Findings to file (no code changed here)

1. **Android replay order** — change `SqliteOutboxStore.kt:81` to
   `ORDER BY createdAt, rowid` (or add a monotonic seq column) to match Apple
   FIFO; add a same-millisecond enqueue-order test that uses the SQL store.
2. **Apple terminal-row count cap** — port Android's
   `MAX_TERMINAL_ITEMS_PER_APP` prune (with `preserveId`) to
   `Outbox.pruneExpiredTerminalItems`.
3. **Both: non-terminal `conflict` and foreign-pairing rows** are retained
   forever against the active quota; consider a bounded retention (age or
   count) for rows flush will never deliver.
4. **Server: `idempotency_receipts` sweeper** for rows older than the replay
   window (including stale `in_progress`).
5. **Apple SQLite-failure classification on send:** a store `SmushError(.INTERNAL)`
   raised by the mark-sent `change` (Outbox.swift:362) is classified terminal by
   `terminalFailureCode` (`Outbox.swift:448`, INTERNAL is not retryable), so a
   transient full disk *after successful delivery* marks a delivered row
   `failed` instead of requeueing it — Android's RuntimeException falls to the
   generic retry branch instead. Low impact (the action did happen server-side
   and the app can inspect state), but a parity divergence worth a targeted
   test (Android's disk-full test shows the Android behaviour).
6. **Apple lacks an Android-style enqueue disk-full unit test**; worth adding a
   fault-injectable store seam (Android's `commitFault` pattern).

```
STATUS: done
FILES: docs/research/outbox-replay-audit.md
CHECKS: no code changed; audit is read-only. grep -rn "Outbox" clients/apple/Packages/SmushCore -> 14 files; grep -rln "Outbox" clients/android (src) -> core Outbox.kt/OutboxBridge.kt/ApiClient.kt + app SqliteOutboxStore.kt/HostRepository.kt; go test not run (no Go changes); no tests executed (read-only task, evidence cited from sources above)
NOTES: Verdicts: lost-on-write-failure absent both (BEGIN IMMEDIATE/WAL+synchronous=FULL + tests); reordering present on Android only (ORDER BY createdAt,id tie-break, SqliteOutboxStore.kt:81); throw-after-delivery absent per-item both (sent-write inside try; SyncService try?/MainActivity runCatching absorb flush-level throws); unbounded growth present on Apple (age-only prune, no 512 terminal cap; Android has it) and on the server (idempotency_receipts never purged); 4xx wedge absent both + server (fail-fast terminal, 401/408/425/429 + retryable whitelisted, max 8 attempts). Shared gaps: conflict/foreign-pairing rows never pruned; Apple mark-sent SQLite failure classified terminal (Outbox.swift:448 vs Android retry) — see finding 5. No Apple enqueue disk-full unit test exists.
```
