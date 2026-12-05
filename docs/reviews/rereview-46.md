# Rereview 46 — independent re-verification of the rereview-45 closures

HEAD: `57da554` (`57da5543f2045fef906122d002eff80e4b5897e3`, the dispositions commit itself) · Reviewer:
**rereview-46 (flash worker, independent of the orchestrator)** — wrote none of the code or docs under review;
fresh context. `684eb59` and `d799ae4` are ancestors of HEAD (`git merge-base --is-ancestor`, both), and
`684eb59` ⊆ `d799ae4`, so the green `Linux core` run at `d799ae4` covers the Go gate fix too. Read-only review:
this file is the only change. Constraints honored: Go tests only via `flock ~/.cache/pi-orch/smush/go.lock`
with `-p 1`, one package; no gradle, no pnpm; probes in `mktemp -d` only.

## Verdicts

| ID | Verdict | Evidence |
|----|---------|----------|
| RR45-001 | **CLOSED** | §1: `git show d799ae4` + full re-read of `buildWhere`/caller; `DROP TABLE IF EXISTS temp.dbinN` verified correct SQLite (temp-schema probe on 3.54.1, fresh-conn no-op, main-shadowing survives); CI device pass `47541898924` (`conclusion=success`, `headSha=d799ae4…`, both testcases self-closing `<testcase …/>`, suite 56 tests / 0 failures) |
| RR45-002 | **CLOSED (via an instrumented test, not a shared vector)** | §1: `inListOverTheChunkBoundaryMatchesRowsFromEveryChunk` = 501 values, 500 non-matching + 1 matching in chunk 2; passed on the CI emulator in the same run; the chunk split is an Android-SQLite-only detail, so the host that has it is the host that needed it |
| RR45-003 | **CLOSED** | §2: `pairs` is now `map[string]string` + `vectorByPair` with a `t.Fatalf` on a contradicting duplicate (`ack_dispositions_copies_test.go:75-84`); probe in a throwaway module: contradicting duplicate (`queued`/`queued` → `terminal` against `queued-vs-queued`'s `superseded`, all three copies) → `FAIL … vectors queued-vs-queued and contradiction-probe give contradicting wants … superseded vs terminal`; same-`want` duplicate → `ok`; repo baseline `go test -count=1 -p 1 -run AckDisposition ./internal/releases/` → `ok github.com/dbirks/smush/internal/releases 0.007s`; Linux core green at `d799ae4` (`47541898947`) |
| RR45-006 | **CLOSED** | §3: ADR-0038 amendment (`docs/DECISIONS.md:1131-1146`) names residual (c), retracts "never drop" to the settle-write moment, and every code citation re-verified at HEAD: `Outbox.swift:46` `maxAttempts = 8`, `:376-396` requeue sets `.pending`/`nextAttemptAtMs`/`lastError` and never touches `attempts`, `:424-435` `recordRetryableFailure` with `attempts >= maxAttempts ? .failed : .pending` — the mechanism is exactly as the rereview-45 finding described |
| RR45-007 | **CLOSED** | §3: `docs/THREAT-MODEL.md:225` and `:282`, `docs/research/open-findings-2026-12-05.md:82-83` and the count line `:118` (Medium open/partial 8→6), and the STATUS AC-20 row all read ACCEPTED-RISK (ADR-0038, `369998d`; amended RR45-006); `grep -n "rebuild owed" docs/STATUS.md` → nothing; the RR26-004 register row now lists all three residuals, matching the amended ADR; the open-findings QJS-PV-02 row states the ADR's `-DNDEBUG` reasoning ("the rebuild is no longer owed") |
| RR45-004 | **agree Info, keep open** | §4: the gate's 7-status literal (`ack_dispositions_copies_test.go:46`) is still the fourth copy and still matches `internal/releases/deploy.go:22-28`; drift stays fail-closed (hosts treat unknown as unsupported); test is in the same package as the constants, so deriving is a trivial cheap repair later — harmless as Info |
| RR45-005 | **agree Info, keep open** | §4: unchanged at HEAD — Apple's `.backoff, .unsupportedServer` arm shares one branch that sets `unsupportedAckServer = AckConflictUnsupportedServerError(…)` (`SyncService.swift:1352-1361`, the code comment itself names it "the disposition Android's BACKOFF leg takes"), while Android's `else` arm throws `AckConflictException` (`HostRepository.kt:658-661`); same disposition, different label, no gate on messages |

Count over the five closures: **5 CLOSED (one via a mechanism change noted above), 0 PARTIAL, 0 NOT FIXED.**
The two Info items left open stay Info. One new Info, RR46-001, on the amendment's visibility rationale.

## 1. RR45-001 / RR45-002 — the temp-table cleanup and the chunk-boundary test

`git show d799ae4`, then the final file re-read whole (`AppCollectionsSqlite.kt:264-309` caller, `:354-427`
`buildWhere`). Structure: the whole clause loop is now inside a `try`; the `catch (failure: Throwable)` drops
every table recorded in `tempTables` (each drop in its own `try`, swallowing `RuntimeException` — the realistic
failure type, since `execSQL` throws `SQLiteException`), then `throw failure` rethrows the original; and every
`CREATE TEMP TABLE dbin$index` is preceded by `DROP TABLE IF EXISTS temp.dbin$index`.

* **Every throw path after a CREATE drops it — with an honest bound.** Inside `buildWhere`: any throw (later
  clause, next `CREATE`, an `error("unreachable")`) lands in the catch, which drops everything created so far.
  The catch's own drop can miss (comment says so), but the pre-CREATE drop on the next build makes a missed
  drop non-sticky — the RR45-001 failure mode ("poisoned for the life of the connection") is closed by the
  pre-drop alone, and the catch drop adds prompt reclamation. The one uncovered window is between `buildWhere`
  returning (`:426`) and the caller's `try {` (`:302`): lines 286-301 are Triple destructuring (non-throwing
  component accessors), string building over already-validated fields, and one `ArrayList(limit + 1)`
  allocation — no realistic throw, and even an OOM there is recovered by the next pre-CREATE drop.
* **`DROP TABLE IF EXISTS temp.dbinN` is correct SQLite.** Probe on SQLite 3.54.1: (i) on a fresh connection
  with no temp database at all it is a silent no-op; (ii) with `main.dbin0` present it drops only the temp
  object and `main.dbin0` survives, twice over; (iii) unqualified `SELECT v FROM dbin0` resolves temp-first,
  so the read path keeps seeing the temp table. The `temp.` schema qualifier in `DROP TABLE` is ancient
  SQLite grammar (the `temp`/`tempdb` aliases and `schema.table` in DROP date far ahead of any SQLite Android
  API 26+ can ship), so no minSdk concern. The qualifier additionally hardens the caller's `finally` (which was
  unqualified before this commit): an unqualified drop after the temp table is gone could in principle match a
  same-named non-temp table in the shared app database; with `temp.` that is impossible by construction.
  **The pre-CREATE drop can never touch a non-temp table** — schema-qualified DROP only looks in `temp`.
* **Device evidence is real and fresh.** `gh run view 47541898924 -R dbirks/smush --json
  conclusion,headSha` → `{"conclusion":"success","headSha":"d799ae48bfa…","name":"Android"}`;
  `gh run download … -n android-instrumentation-reports` then XML parse of
  `app/build/outputs/androidTest-results/connected/debug/TEST-test(AVD) - 15.xml` (emulator image "AVD - 15",
  suite attrs `tests=56 failures=0 errors=0`): both
  `inListOverTheChunkBoundaryMatchesRowsFromEveryChunk` (`time="0.014"`) and
  `aTempTableNameLeftHeldByAnInterruptedBuildDoesNotBreakTheNextInQuery` (`time="0.010"`) are self-closing
  `<testcase …/>` elements with no `<failure>`/`<error>`/`<skipped>` child — passes. Download dir deleted.
* **Test honesty.** The leftover regression test creates `dbin0`/`dbin1` temp tables by hand (with a column
  type no real build would pick) to simulate an interrupted build, asserts the query answers, then answers
  *again* — so it executes and proves the pre-CREATE drop and the normal cleanup, and its own KDoc states that
  no device-reachable failure injects a real SQLITE_FULL mid-build, i.e. the catch-on-throw drop is
  reading-verified, not run. The disposition wording ("buildWhere drops its temp tables before rethrowing …
  instrumented test passed") is accurate about what passed; the residual un-run branch is inherent (no
  injection point) and bounded by the pre-drop, so it does not move the verdict. The 501-value test puts the
  only matching row in the second chunk, so a chunk-2 `INSERT` that failed to land would return zero rows —
  it genuinely exercises the split (RR45-002's exact ask was "one vector at 501 items"; delivered instead as a
  hand-written instrumented test, which is where the bug class lives — the other hosts don't chunk at all).

## 2. RR45-003 — the gate now sees contradicting duplicates

Read the full current test (`internal/releases/ack_dispositions_copies_test.go`, 94 lines). The fix is the
minimal shape rereview-45 prescribed: `pairs: map[string]string` keyed by `sent|live`, first vector per cell
wins and names itself in `vectorByPair`, a repeat with a different `want` is `t.Fatalf` naming both vectors,
and the completeness loop switched to an existence check on the same map. Probe (throwaway `mktemp -d` module,
test + three fixture copies, repo untouched): contradicting duplicate appended to all three copies →
`--- FAIL … vectors queued-vs-queued and contradiction-probe give contradicting wants for queued/queued:
superseded vs terminal`; a duplicate with the *same* want → `ok` (redundant but self-consistent — the finding
asked for contradiction detection only, so this is within the fix's stated scope); baseline repo run at HEAD →
`ok … 0.007s`. CI: Linux core `47541898947` at `d799ae4` success, which includes this tree. CLOSED.

## 3. RR45-006 / RR45-007 — ADR-0038 amended, register aligned

* The amendment is honest: it says the original "resend, never drop" is "too strong", states residual (c) in
  bold with the mechanism (count preserved on requeue → next transient failure → `recordRetryableFailure` →
  `.failed` at `maxAttempts = 8` "with or without a store fault on the requeue write"), narrows "never drop"
  to the settle-write moment, accepts it as Medium-class, and cites rereview-27 as the source it had omitted.
  All three code citations re-checked at HEAD against `Outbox.swift` (`:46`, `:376-396`, `:424-435`) — exact.
* **The owner-visible-and-retryable claim holds.** `outbox.status` (Apple broker `CapabilityBroker.swift:1847-1862`
  → `Outbox.status()` `:179-191`) lists app items with no status filter — a `.failed` item is in the projection —
  and `outbox.retry` (`:1890-1897` → `Outbox.retry` `:208-224`) refuses only `.sent`/`.sending`, so a `.failed`
  item retries with `attempts = 0`; `outbox.cancel` likewise discards it. Capability metadata
  (`CapabilityBroker.swift:582-583`) matches. This is the Apple outbox the finding is about; Android's outbox is
  internal sync plumbing (no guest `outbox.*` handlers in `clients/android/app/src/main/kotlin`), consistent
  with the ADR's own scoping. One qualifier, filed as RR46-001 (Info): visibility is bounded by the documented
  caps — `status` returns `appItems.prefix(maxStatusItems = 512)` (`Outbox.swift:48,189`) and terminal rows are
  pruned 512/app keeping newest (the register's own "Apple outbox bounds" row) — so "stays in the store and
  keeps answering" is true within caps, not absolute.
* Register consistency (RR45-007): THREAT-MODEL `:225` (row now lists all three residuals under ACCEPTED-RISK),
  `:282`, open-findings `:82-83` (both rows ACCEPTED-RISK with the ADR's reasoning, RR26-004's row now carries
  the third residual verbatim), sweep count `:118` `Medium open/partial: 6` with the two movers named, STATUS
  AC-20 row (`RR26-004 (accepted risk, ADR-0038 as amended by RR45-006) and QJS-PV-02 (accepted risk,
  ADR-0038)`), STATUS `:15` naming the ADR. No remaining doc at HEAD calls either finding "partial" or says the
  engine rebuild is owed. AC-20/SEC-04 stay satisfied: both are Medium, accepted, not trust-boundary authz
  findings. Consistent.

## 4. RR45-004 / RR45-005 (Info, left open) — agree, no raise

RR45-004: re-confirmed at HEAD that the gate hardcodes the seven statuses (`ack_dispositions_copies_test.go:46`),
which equal `deploy.go:22-28`; the `device-ack.v1.json:22` enum is six (server owns `queued`), so deriving from
the in-package constants is the natural future repair. A drifted literal fails closed on both hosts (unknown →
unsupported), so it stays Info-harmless. RR45-005: re-confirmed unchanged (see table); it changes no disposition,
only the surfaced label on a park, and rereview-42 already owns the class. Both correctly stay Info.

## New findings

| ID | Severity | Where | Finding |
|----|----------|-------|---------|
| RR46-001 | Info | `docs/DECISIONS.md:1141-1143` (ADR-0038 amendment) | The owner-visibility rationale is bounded, not absolute: `outbox.status` prefixes to `maxStatusItems = 512` (`Outbox.swift:48,189`) and terminal rows are pruned 512/app keeping newest (`OutboxTests.testPruneCapsTerminalRowsKeepingNewestAndNeverTouchesPending`, recorded on the register's "Apple outbox bounds" row), so a terminalized accepted item can age out of both under sustained terminal traffic before the owner looks. All the caps are themselves documented and accepted; one clause ("within the documented outbox bounds") would make the amendment exact. No action owed beyond a future doc touch. |

## Reproduction notes

* Go: `flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -p 1 -run AckDisposition -v ./internal/releases/`
  (ok). Gate probes ran only in a `mktemp -d` module (`module probe`, copied test + three mutated fixture copies);
  repo untouched; dirs deleted.
* SQL probes: python3 `sqlite3` 3.54.1 — fresh-conn `DROP TABLE IF EXISTS temp.dbin0` (no-op, no error),
  temp-vs-main shadowing (qualifier drops only temp; unqualified SELECT prefers temp).
* CI: `gh run view 47541898924/47541898947 --json conclusion,headSha` (both success at `d799ae4`);
  artifact download + XML parse for the two testcases; download dir deleted. `gh run list -L 12` shows the
  `684eb59` Linux-core/Android legs cancelled by the newer push and superseded green at `d799ae4` (ancestor).
* Not run: gradle (constraint), Swift/Xcode, `make verify` — Android device claims are CI artifact reads, not
  local runs; no hardware claimed.
