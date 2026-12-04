# Android deployment-ack audit: does the Android client carry the RR17–RR21 bug classes?

Research date: 2026-12-04 · HEAD audited: `e9b8935` · Read-only audit; the only file written is this one.
Nothing was executed (no Gradle, no JVM, no server, no emulator) — this is source review plus the server
contract in `internal/releases/deploy.go`. Verdicts distinguish *the Apple-reported shape* from *an Android
shape of the same harm*, because the two clients journal acks with completely different mechanisms.

## 1. The Android ack path (what "the queue" actually is)

Android has **no ack queue**. There is one durable single-slot journal per deployment sequence, plus one
synchronous call site that either sends now or aborts the whole app pass.

| Concern | Android location |
| --- | --- |
| Journal (one file per sequence, `<state>\n<accepted>`, temp + `fsync` + atomic move + dir `fsync`) | `clients/android/app/src/main/kotlin/com/smush/app/AckProgress.kt:8-31` |
| Forward-only / accepted suppression | `AckProgress.kt:27` (`if (next < old \|\| (next == old && previous.getOrNull(1) == "true")) return`) |
| Intent recorded **before** send, acceptance **after** | `AckProgress.kt:28-30` |
| Journal read (bypasses the injected `CacheIo`) | `AckProgress.kt:11-13` — `Files.readAllBytes` inside `runCatching { … }.getOrDefault(emptyList())` |
| Per-app journal object, in the release dir | `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:622` |
| `ack()` closure: journal only for `downloading`/`activating`/`healthy`, raw send otherwise; every exception wrapped | `HostRepository.kt:623-630`, `AckRequestException` declared `:41` |
| Call sites | `:650` conditional `healthy`, `:655` `downloading` (before any download), `:662` `activating` (after `stage`, before `beginBoot`), `:709` `failed`, `:710` `rolled_back`, `:714` `healthy` |
| Failure funnel | `:698-700` an `AckRequestException` records an error and `continue`s the app; `:704-707` a committed activation is never reported failed; `:708-711` otherwise `recover()` then `runCatching { ack("failed") }` (+`rolled_back`) and `continue`; `:714-715` errors collected; `:726` `sync()` throws `IllegalStateException` if any error was recorded |
| Only `401` gets a transport retry | `HostRepository.kt:544-559` |
| Sync trigger surface | `clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:240-266` (ON_RESUME and the "Sync now" button); the sync error string is surfaced in the shell UI |

Server contract (identical for both clients): `internal/releases/deploy.go:489-514` `checkTransition` —
`from == to` is idempotent (`:491`), `queued→downloading` (`:496`), `downloading→activating` (`:498`),
`activating→healthy` (`:500`), `blocked→downloading` (`:502`), `healthy|failed→rolled_back` (`:504`),
`rolled_back` terminal (`:506`), everything else `409 CONFLICT` (`:512`); a non-current sequence answers
`STALE_REVISION` (`:400`). `/device/sync` always offers the `MAX(sequence)` row **whatever its status**
(`internal/releases/sync.go:250-259`), and each admin `Deploy` inserts a fresh `queued` row at `sequence+1`
(`internal/releases/deploy.go:226-231`) — that re-deploy is the only escape from a terminal row, as
`internal/releases/deploy_test.go:454-470` demonstrates.

Structural difference from Apple: the Apple client keeps a per-app **ordered queue of pending acks** merged
across memory and disk (`clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:892`
`deliverOrQueueAcks`, capped/compacted in `:715-740`), while Android keeps **one state per sequence** and
delivers at most one ack inline. Android therefore cannot have Apple's ordering, queue-bound, waiter, or
compaction bugs at all; what it can have is a journal rule that suppresses a transition the server still
requires — which is exactly what RR21-001 was about in substance.

## 2. Verdicts, one row per Apple bug class

| RR bug class | Verdict | Evidence |
| --- | --- | --- |
| Intermediate acks lost on a transient failure (RR17-003 / RR18-002 / RR19-001 / RR21-002) | **Absent for the reported shape; present in another shape** (finding AND-ACK-001, plus the swallowed read in AND-ACK-004) | `AckProgress.kt:27-30`, `HostRepository.kt:655,662,698-700`; poisoning path `:708-711` + `deploy.go:504-512` |
| Acks lost when a write fails (RR19-001) | **Present (variant)** — AND-ACK-003 | `AckProgress.kt:28` (throw before `send()`), `HostRepository.kt:695-711` |
| Unbounded queue (RR19-002 / RR20-001) | **Absent as a queue; present as unbounded on-disk residue** — AND-ACK-005 | no aggregate read/encode anywhere (`AckProgress.kt:10-13` reads one named file); no deletion or sweep of `ack-*` / `.ack-*.tmp` |
| Compaction that produced invalid transitions (RR21-001) | **n/a — no compaction**; the equivalent harm comes from the accepted-state suppression (AND-ACK-001) and the one-step skip at `HostRepository.kt:650` (AND-ACK-006) | `AckProgress.kt:9,27-28`; `deploy.go:496-505` |
| A throw after successful delivery (RR20-002 / RR21-003) | **Present** — AND-ACK-002, and Android is stricter than fixed Apple: there is no log-instead-of-throw path | `AckProgress.kt:29-30`, `HostRepository.kt:714,715,726` |
| (for completeness) RR21-004 lost `observedGeneration` | **n/a** | Android sends `observedGeneration` on `healthy` only (`HostRepository.kt:626`), which is the only status the server requires it for (`deploy.go:411-419`); it never rewrites a queued older observation because it never queues |
| (for completeness) RR21-002 waiter saturation | **n/a** | no queue, no waiters, no actor; `sync()` is `@Synchronized` (`HostRepository.kt:529`) |

## 3. Findings

### AND-ACK-001 — High — once the server has recorded `failed` for the offered sequence, the Android client can never move it again, and the release is never installed

Mechanism, in order:

1. Something in the pass throws a non-ack exception (boot timeout / health failure at `HostRepository.kt:682-688`,
   verify failure at `:657-658`, or any `CacheIo` failure — see AND-ACK-003). `:708-711` runs
   `recover()`, then `runCatching { ack("failed", …) }` (and `rolled_back` when a previous release exists).
   The server moves to `failed` (`deploy.go:496-505`) — or to terminal `rolled_back` (`:504`).
2. The journal file `ack-<sequence>` still holds the last journalised state, e.g. `downloading\ntrue`
   (`AckProgress.kt:18,30`).
3. Next sync the server re-offers the same `MAX(sequence)` row (`sync.go:250-259`). Locally
   `releaseCache.sequence()` is still the *previous* sequence, so `HostRepository.kt:645` does not short-circuit
   and the flow re-enters at `:655`. But `ack("downloading")` is **suppressed locally** by `AckProgress.kt:27`
   (`next == old` and accepted `true`): nothing is sent, no error is raised.
4. The client downloads and stages again, then `ack("activating")` at `:662` hits the server, which rejects
   `failed→activating` with `409` (`deploy.go:504,512`). `HostRepository.kt:698-700` records the error and
   abandons the app for this pass — **before `beginBoot`**, so the staged release is never activated.
5. From here the state is closed under iteration: the journal is now `activating\nfalse`, so `AckProgress.kt:27`
   allows re-sending `activating` forever and blocks the earlier `downloading` (`next < old`) forever. Every
   sync re-downloads the bundle, re-stages, gets `409`, adds an error, and `:726` makes `sync()` throw — the
   shell shows the failure (`MainActivity.kt:244-256`) and the app stays on the old generation. The same
   terminal loop applies after `rolled_back` (`deploy.go:506`), and the `:650` re-send of `healthy` also 409s
   forever if the row went terminal.

Failing scenario (all steps from code, none observed): device at journal sequence 5; admin deploys generation
2 as sequence 6; `ack("downloading")` succeeds (file `downloading\ntrue`); the 2-second health window lapses
(`HostRepository.kt:687-688`, or a one-off flaky render) so `:709` sends `failed` → server `failed`. The
operator does nothing; the device re-syncs on the next resume (`MainActivity.kt:266`), re-`409`s, and stays
broken until an admin re-deploys (a new sequence, `deploy.go:226-231`) or app storage is cleared. Note the
ambiguity variant is strictly worse for detection: if the `failed` ack was delivered but its **response** was
lost, `runCatching` at `:709` swallows it, so the client has no idea the server is at `failed`.

Two design gaps make this reachable: the sync payload carries no server status (`sync.go:126-130` exposes only
`sequence`, `desiredGeneration`, `isRollback`), so the client cannot know it is poisoned; and
`HostRepository.kt:628` funnels *every* exception — `409`, `404`, `STALE_REVISION` included — into the same
"retry later" class, where Apple's client explicitly drops non-retryable/`409` responses. Android never sends
`blocked`, which is the one transition the server always accepts (`deploy.go:502`) and the natural re-entry
probe.

### AND-ACK-002 — Medium — a journal write failure after a *successful* delivery throws out of `ack()`, fails the sync, and repeats forever (RR20-002 / RR21-003 class: present)

`AckProgress.kt:30` writes `<state>\ntrue` immediately after `send()` returned, and every step of `write()`
(`:16-21`: `createDirectories`, `createTempFile`, `Files.write`, `force`, `ATOMIC_MOVE`, directory `fsync`) can
throw (ENOSPC, EIO, FUSE hiccup, `fsync` failure on a full `/data`). That exception is not an
`AckRequestException`, so for `healthy`:

- on the fresh-activation path it lands in `HostRepository.kt:714-715` → `errors.add(e)` → `:726` `sync()`
  throws `IllegalStateException` even though the server recorded `healthy`;
- on the already-installed path the same throw escapes to `:715` and fails the sync the same way;
- because the journal is left `<state>\nfalse`, every later sync replays the delivered ack
  (`AckProgress.kt:27` permits a same-state resend) and throws again — a *permanent* red sync banner caused
  purely by local persistence, until the disk recovers. The replay itself is safe
  (`deploy.go:491` accepts `from == to`), which is the only reason the impact stays Medium.

`downloading`/`activating` are worse, because the throw then takes the `:708-711` path and reports `failed`
for a transition the server already accepted (see AND-ACK-003). Apple's fix for the same class logs the cleanup
error instead of throwing (`rereview-21` RR20-002 verdict, `SyncService.swift:954-955` area); Android has no
such distinction anywhere — `docs/reviews/rereview-19.md` RR19-002's "distinguish delivery from persistence"
requirement is simply unimplemented on this side.

### AND-ACK-003 — Medium — a journal write failure *before* the send loses that intermediate ack and gets reported to the server as `failed` (RR19-001 class: present, different shape)

`AckProgress.kt:28` writes the intent before calling `send()`. If that write throws, no request was made and
`ack()` throws, so `HostRepository.kt:655`/`:662` abort the pass — but the catch at `:695` cannot tell a
"journal write failed" exception from a "release is bad" exception: `:704` only spares an already-committed
activation, so `:708-710` rolls the local cache back and sends `ack("failed", <io error message>)`. The server
accepts `queued→failed` (`deploy.go:496`, `:504`) and records the disk hiccup as a failed deployment. That is
the RR19-001 class (a required transition lost because of a persistence failure) with the roles reversed: Apple
lost the intermediate ack and continued; Android aborts and *actively reports a failure that did not happen*.
Combined with AND-ACK-001 the consequence is the same permanent stranding: the sequence is now `failed`, the
client's journal can no longer produce a legal transition, and no `CacheIo` recovery re-drives it.

The RR19-001 "retain dirty in memory" mitigation has no Android analogue at all — there is no in-memory queue
to retain in — and `AckProgress` never re-checks whether a suppressed send was actually accepted.

### AND-ACK-004 — Low — the journal read is fail-open and silently swallowed

`AckProgress.kt:11-13` reads with `Files.readAllBytes` (deliberately **not** through the injected `CacheIo`, so
no fault-injection test can exercise it) and maps *any* failure to `emptyList()`, i.e. "never acked". Two
consequences: (a) `HostRepository.kt:650`'s `if (progress.rank(sequence) >= 0) ack("healthy")` silently skips
the healthy re-send for a committed install whose healthy ack was never delivered — no error, no record,
`sync()` returns success, and the server stays at `activating` until the next sync reads the file successfully;
a *persistent* read error strands it forever, exactly the RR17-003 "suppressed read error" shape; (b) the same
swallow turns a torn/garbage file into `rank == -1` (`:14` → `indexOf(null) == -1`), and the next forward send
then overwrites it without any probe of the server state. Practically self-healing, hence Low, but it is the
one place where Android loses an ack *silently*.

### AND-ACK-005 — Low — no retention bound and no temp-file cleanup (nearest Android analogue of RR19-002 / RR20-001)

There is nothing to cap in flight: at most one ack per app per sync pass, one small file read per app
(`AckProgress.kt:10-13`), no aggregate decode, so RR19-002's quadratic-normalisation / whole-file-decode risk
is genuinely absent. What is unbounded instead:

- `ack-<sequence>` files are never deleted anywhere. `grep -rn '"ack-"' clients/android` matches only
  `AckProgress.kt:10` and the temp prefix at `:17`; `ReleaseCache.ready`/`recover`
  (`clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:129-135,176-178`) delete only
  `boot`/`staged`, and nothing lists or sweeps the release dir. Growth is ~20 bytes × every sequence ever
  offered, per app, for the device lifetime — monotone and tiny, but with no cap and no superseded-sequence
  eviction of the kind RR19-002 asked Apple for.
- A failed `AckProgress.write` leaks its `.ack-*.tmp` file (`AckProgress.kt:17-21` has no `finally` cleanup,
  unlike `HostRepository.kt:438-447`, which deletes its launcher temp in `finally`). Under a persistent ENOSPC
  condition each *attempted* ack leaves another zero-byte file plus the temp-name churn, so the failure mode
  AND-ACK-002/003 rely on is itself made worse each sync. Same pattern exists in
  `ReleaseCache.setPointer`/`writeJournal` (`ReleaseCache.kt:42-47,107-113`), so this is a cache-layer habit, not
  ack-specific.

### AND-ACK-006 — Low — dead guard and a legal-looking one-step skip

- `HostRepository.kt:645` folds in `prefs.getLong("$id.sequence", 0)`, but no code ever writes that key
  (`grep -rn '\.sequence"' clients/android/app/src/main` finds only the read). The comparison silently
  degrades to `sequence <= releaseCache.sequence()`; if the extra guard is load-bearing for an intended
  crash-window, it currently protects nothing.
- `HostRepository.kt:650` sends `healthy` straight from whatever the journal says. If the journal is at
  `downloading` (achievable when a journal file is missing/foreign for a committed install: an upgrade from a
  build predating `AckProgress`, introduced in `0fc616c`, or a restored/partial release dir), that is
  `downloading→healthy`, which `deploy.go:498` rejects → `409` → the journal is left `healthy\nfalse` and the
  app errors on every sync. Not compaction, but the same RR21-001 end state: a client-side journal rule
  produces a transition the server rejects, and the rejection is not handled.

## 4. Test-coverage gaps (why CI would not catch any of the above)

- `clients/android/app/src/test/kotlin/com/smush/app/HostRepositoryCrashTest.kt:110`
  `transientAckFailureRetriesSameStateWithoutFailingDeployment` injects a **single** network throw per run via
  `FakeHostApi.ackHook` and asserts the same state is retried. It does not model disk failures, duplicate
  delivery, ambiguity, or a server that already recorded `failed`.
- `HostRepositoryCrashTest.kt:33` `restartAfterCacheWritesNeverRegressesAckAndConverges` fails the cache at
  every I/O boundary (`FaultIo`, `:20-30`) but `FaultIo` throws **after** the operation completed — i.e. it
  models process death, never a persistent write *failure*; and its `ackHook` only asserts monotone transitions
  from a `queued` server, so no poisoned row is ever reachable.
- `HostRepositorySyncTest.kt:245-248`: `FakeHostApi.ack` ignores the server state machine entirely — no `409`,
  no `404`, no `STALE_REVISION`, no status echo. `rereview-19` RR18-002's criticism of Apple's mock ("does not
  reproduce every server rule") applies verbatim here, and more strongly: Apple's mock at least implements
  `checkTransition`. No Android test names `AckProgress` at all, and no Android test feeds an ack-path ENOSPC
  (the disk-full instrumented tests, e.g. `clients/android/app/src/androidTest/kotlin/com/smush/app/OutboxDiskFullTest.kt`,
  cover the outbox, not the ack journal).

## 5. Minimal fixes a follow-up worker could make (analysis only, no code changed here)

1. Classify the ack failure at `HostRepository.kt:628` / `:698`: on `409`/`404`/`STALE_REVISION` (available as
   `ApiException.status`/`.code`, `clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:27,219-226`)
   do not retry blindly — either reset that sequence's journal (`io.delete(path(sequence))`, which
   `CacheIo` already offers, `ReleaseCache.kt:18,34`) and re-drive from `downloading`, or record a terminal
   per-sequence state so the app stops erroring every sync.
2. Never journal `downloading\ntrue` as a licence to skip a future `downloading`: instead of `AckProgress.kt:27`'s
   unconditional suppression, re-send the same state once when the server row may have been re-opened, or send
   `blocked` (accepted from every live state, `deploy.go:496-502`) as the re-entry probe before `downloading`.
3. Split delivery from persistence: make the post-send `write(...)` at `AckProgress.kt:30` best-effort with an
   explicit "delivered, journal not updated" outcome, so AND-ACK-002 degrades to a duplicate accepted retry
   instead of a thrown `sync()`; and make the pre-send write failure at `:28` a distinct error type so
   `HostRepository.kt:695-711` cannot misreport it as `ack("failed")` (AND-ACK-003).
4. Read the journal through `io` and surface the error instead of `getOrDefault(emptyList())` (AND-ACK-004);
   delete `.ack-*` / `.pointer-*` / `.journal-*` leftovers and superseded `ack-<sequence>` files after a
   committed `ready()` (AND-ACK-005).
5. Tests to add: a stateful ack mock mirroring `checkTransition` (including `failed`, `rolled_back`,
   `STALE_REVISION`), a poison-then-resync regression for AND-ACK-001, a permanent-write-failure variant of
   `FaultIo` (throw *before* the operation, on demand, for the ack journal), and a delivered-then-ENOSPC case
   asserting `sync()` still succeeds.

## 6. Checks performed

- `git log --oneline -3` → `e9b8935`, `c7adae3`, `779700b`; `grep -rni "ack" clients/android --include=*.kt`
  (only `AckProgress.kt` + `HostRepository.kt:622-714` implement device acks; no other Android ack path).
- Read in full: `clients/android/app/src/main/kotlin/com/smush/app/AckProgress.kt`; `HostRepository.kt:310-325`,
  `:438-470`, `:529-559`, `:590-730`; `clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:12-178`;
  `internal/releases/deploy.go:140-231`, `:340-420`, `:455-515`; `internal/releases/sync.go:100-135`, `:250-300`;
  `docs/reviews/rereview-19.md`, `rereview-20.md`, `rereview-21.md`; `HostRepositoryCrashTest.kt:1-135`;
  `HostRepositorySyncTest.kt:226-255`; `internal/releases/deploy_test.go:349-480`.
- Not run: Gradle, JVM tests, `go test`, emulator, real server, Swift. No hardware or CI result is claimed.
