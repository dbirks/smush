# Rereview 45 — independent review of five orchestrator-written changes

Reviewer: **rereview-45 (flash worker, independent of the orchestrator)** — fresh context; wrote none of the
code under review. HEAD `a3225fe`; all four commits below are ancestors of HEAD (`git merge-base --is-ancestor`)
and `git status --porcelain` listed nothing but this file when it was written, so the working tree equals the reviewed state.
Read-only review: this file is the only change. Constraints honored: Go tests only, every run through
`flock ~/.cache/pi-orch/smush/go.lock` with `-p 1`, no gradle, no pnpm (a fresh-clone `make verify` shares the box).

Items: `8147d88` (Android `in` placeholders), the failed-login audit trail (`internal/auth/routes.go`),
`c22f061` (the ack-disposition Go gate), `ebfcef4` (Apple `ackConflictDisposition`), `369998d` (ADR-0038).

## Verdicts

| Item | Commit | Verdict | Evidence |
|------|--------|---------|----------|
| 1 Android `in` placeholders | `8147d88` | SOUND (new Low RR45-001, Info RR45-002) | §1 |
| 2 Failed-login audit metadata-only | `c0dc96a` (routes.go today) | SOUND | §2 |
| 3 Ack-disposition copies gate | `c22f061` | SOUND (new Low RR45-003, Info RR45-004) | §3 |
| 4 Apple unknown live status | `ebfcef4` | SOUND (new Info RR45-005) | §4 |
| 5 ADR-0038 accuracy | `369998d` | ISSUE — Low (new Low RR45-006, Info RR45-007) | §5 |

Count: **0 Critical / 0 High / 0 Medium, 3 Low (RR45-001, RR45-003, RR45-006), 4 Info**
(RR45-002, RR45-004, RR45-005, RR45-007). No credential reaches the trail, no SQL is injectable or wrong, no
disposition diverges for any input the shared table pins; the four items judged SOUND keep their verdicts and the
one ISSUE is an acceptance record that understates what it accepts.

## 1. `8147d88` — is `VALUES (?), (?)` valid SQLite, and is the clause injectable?

The whole clause the function builds (read in the tree, `AppCollectionsSqlite.kt:349-402` plus the caller at
`:264-311`), for a non-empty `in` with at least one compatible item:

```sql
CREATE TEMP TABLE dbin<i> (v <TEXT|INTEGER|REAL>)                          -- :369
INSERT INTO dbin<i> (v) VALUES (?), (?), …                                  -- :376-377, one row per value
SELECT "f1", … FROM c_<name> WHERE ("score" IS NULL OR "score" IN (SELECT v FROM dbin<i>)) AND …
       ORDER BY … LIMIT ? OFFSET ?                                          -- :293-296
```

* **Validity, 1 item.** `chunk` has one element, so the text is `INSERT INTO dbin0 (v) VALUES (?)`. Accepted;
  1 row lands. Checked locally against SQLite 3.54 (multi-row `VALUES` is a 3.7.11-era grammar, far older than
  anything Android API 26+ can ship).
* **Validity, N items and the chunk boundary.** One row per value is the point of the change: for 499, 500, 501
  and 1000 values the generated text is `VALUES (?), (?)…` and every row lands (750 rows across a 500 + 250
  two-chunk fill came back with `COUNT(*) = 750` and the right rows matched). Chunking at 500 also stays under
  the 999 bound-parameter limit SQLite used before 3.32 (Android API 26 ships an older SQLite), and the registry
  bound is 1024 items (`protocol/capabilities/db.json` `jsonValue.maxItems`; enforced at
  `AppCollections.kt:241`), so at most three chunks — no chunk can exceed the parameter limit.
* **The bug it fixes is real.** The same interpreter rejects the old text:
  `INSERT INTO dbin0 (v) VALUES ?, ?` → `OperationalError: near "?": syntax error`, exactly the CI failure the
  commit message quotes (Android run `47520620873`, head `38cac0d`, log line
  `FAILED com.smush.app.DbValueVectorsPortInstrumentedTest.everySharedVectorAnswersAsPinnedThroughTheSqlitePort:
  … 1 of 115 vectors … did not answer as ADR-0037 pins them`, read with `gh run view --log`), and the single-value
  form `VALUES ?` is rejected too. So *every* non-empty in-clause with a compatible value failed, as claimed —
  the JVM model (`core/DbValueVectorsTest.kt`) could not see it because it never compiles the port's SQL.
* **No injection.** Values never reach the text: each is bound through `chunk.map { bindForSql(fieldType, it) }`
  (`:377`) and the row values through `rawQuery(sql, args…)` (`:299`). The only interpolation is (a) the temp
  table name, `dbin$index` with `index` a `forEachIndexed` counter; (b) field names — every clause field is
  required to be in `def.columns` (`:272-276`) and `parseDefinition` re-checks each stored name against
  `DbArgs.NAME = ^[a-z][A-Za-z0-9_]{0,63}$` (`:92-100`, `AppCollections.kt:221,254`), which excludes `"`, so the
  `"…"` quoting cannot be broken out of; (c) `def.table = "c_$name"` under the same check.
* **Empty list.** An empty `in` never reaches `buildWhere`: `neverMatches` returns true for a list with no null
  and no compatible item (`:323-326`), and `query` runs that check for every clause and returns an empty page
  *before* `buildWhere` (`:282-283`). `in: []` therefore answers "no records" (matching preview's
  `providers/db.ts:497-500`), the mixed-null case answers `IS NULL` (`:366`), and the all-wrong-type case matches
  nothing — which is what `in-all-items-wrong-type-no-match` and `in-null-matches-absent-field` pin.

**Verdict SOUND.** Residual, filed as RR45-001 (Low) and RR45-002 (Info): the fix is correct and reachable
production behaviour is fixed, but the >500-item path is unverified by any test, and the temp-table cleanup on a
mid-build failure leaves the connection with a poisoned name.

## 2. `internal/auth/routes.go` — can submitted credentials reach `audit_events`?


Read `internal/auth/routes.go:29-91` (handleLogin; the audit block is :51-84), `internal/auth/session.go:55-150`, `internal/auth/password.go:93-148`,
`internal/auth/tokens.go:150-190`, `internal/audit/audit.go:99-140` (`prepare`), `:429` (`Redact`), `:287` (`isSecretKey`), `:514` (`redactString`), `internal/audit/admin.go:16-63`,
and every caller of `LoginAttempt` (`grep -rn "LoginAttempt" --include=*.go` → the route plus the `Login`
wrapper; `git grep` finds no other audit writer on a login path).

* **Failed attempt (`res.Attempted && err != nil`).** `loginTarget` stays `""` (set at `:51`, overwritten only
  inside `if err == nil`) and `loginCtx` is the map literal `{"ip": ClientIP(r)}`; the username key is only
  added on the success branch (`:56`). `ClientIP` (`auth.go:206-212`) is `net.SplitHostPort(r.RemoteAddr)` — the
  socket peer, not a header, so the IP is not attacker-chosen text either. The written `target` also passes `redactString` (`audit.go:136`, RR40-005), so even a future writer that named a target cannot store a
  PHC/JWT/`smush_*`-shaped value.
* **Locked out / empty body.** Three refusals before the verifier return without `Attempted` (`session.go:95-97`
  for empty credentials, `:100-103` for an active lockout, `:105-110` for the verification-semaphore cap); the
  audit block is guarded by `res.Attempted` (`routes.go:53`), so such a request writes no row at all. One
  `admin.lockout` row per transition into locked-out (`:66-68`), target `""`, context `{ip}`.
* **Success.** `target = body.Username` and `context = {ip, username}` — intentional, and the *actor* is separate
  and server-derived: `audit.AdminActor(…, string(httpx.ActorAdmin), res.AdminID, …)` (`:60-61`), where `AdminID`
  comes from the row whose Argon2id hash just verified (`session.go:125`, the `matched` computation; the failed return is `:131-136`), not from the body. So a body field
  cannot name the actor; the actor is the admin (kind `admin`, id the resolved `administrators.id`).
  SQLite compares `username` case-sensitively (`001_init.sql:14` has no `COLLATE NOCASE`), so the journalled
  target is the stored name, and the row cannot be opened by a username that merely exists but failed
  verification.
* **No other login path writes the trail.** `admin.bootstrap` (`tokens.go:180`) journals the redeemed admin's id,
  the label and the kind, and records nothing for a failed redemption (the comment at `:176-179` states the
  AuthNone growth reason). `admin.password` (`password.go:130-132`) journals `{username}` inside the same
  transaction as the hash update — the username there is not a credential, and the hash is never passed.
* **Fail-closed, and the failure text carries nothing.** A rejected login returns the login error and logs the
  audit failure at WARN (`:71-76`); a successful login whose row could not be written returns the audit error and
  sets no cookie (`:77-84`), the session row left as unreferenced dead weight. The WARN detail is
  `auditFail.Error()` — an insert/`prepare` failure string, not the event's context — and the problem handed to
  the client is the credential-independent `UNAUTHENTICATED` "invalid credentials" (`session.go:131-136`) or the
  limiter's fixed `QUOTA` text (`:102`, `:109`).
* **`Redact` is a backstop, not the guarantee** (`admin.go:36-49` states this), and the claim is the writer's.
  Here the writers hold it: no secret-named key carries a value, and the password variable is never passed to
  any audit helper on any path.
* **Evidence.** `go test -count=1 -p 1 -run Audit ./internal/auth/` →
  `TestAuditLoginTrailDoesNotGrowForFreeRequests`, `TestAuditLoginJournalsAuthenticatedActor`,
  `TestAuditSetPasswordRollsBackWithItsEvent` all `--- PASS`, `ok … 0.910s`; and
  `-run 'TestAuditWiredAdminChangesWritesEvents|TestAuditFailedChangeWritesNoEvent' ./internal/api/` → both
  `--- PASS`. The API test is the leak gate: it submits a mis-typed username
  `"typed-into-" + "username-field-0"` and a wrong password, then `assertAbsent` scans `action`, `target`,
  `context`, `actor_id` and `request_id` of every row for both literals (`audit_events_test.go:151-168,197-206`,
  RR40-013), and asserts the ok row's actor is the authenticated admin id. The fixtures are built at run time
  from parts, per the push-time secret-scan rule.

**Verdict SOUND.** No submitted username or password can reach `audit_events` on any login path; a successful
login's row names the admin as actor.

## 3. `c22f061` — does the Go gate really gate the ack table?


`internal/releases/ack_dispositions_copies_test.go` read in full; the table read in
`protocol/fixtures/ack-conflict-dispositions.json`; both host runners read
(`AckConflictDispositionVectorsTest.kt`, `AckConflictDispositionVectorsTests.swift`); a local fixture copy of
`TestSharedConfigSchemaVectorsCopiesAreIdenticalAndComplete`-shaped layout was built in a temp module and mutated.

* **Run as the brief asks.** `go test -count=1 -p 1 -run AckDisposition -v ./internal/releases/` →
  `--- PASS: TestAckDispositionVectorCopiesAreIdenticalAndComplete (0.01s) … ok … 0.019s`.
* **Drift detection: real.** Appending one byte (`x`) to the Android copy only →
  `ack_dispositions_copies_test.go:31: … differ; re-copy the protocol file over the host copy` → FAIL. Byte
  comparison (`bytes.Equal`) also catches reformat, reorder and re-key.
* **Pair coverage: real.** Deleting `failed-vs-blocked` from **all three** copies (so only the completeness loop
  can see it) → `ack_dispositions_copies_test.go:75: no vector for sent=failed currentStatus=blocked` → FAIL.
  The loop enumerates the 7×(7+2) = 63 grid (`:71-77`) and the file holds exactly 63 vectors, one per cell
  (checked independently: the vector set equals the Cartesian product, no extra, no gap, names unique).
* **The ADR-0032 rule is enforced, not just covered.** Setting `failed-vs-missing` to `want: backoff` in all
  three copies → `vector failed-vs-missing: an unusable currentStatus must be unsupported (ADR-0032)` → FAIL
  (`:66-69`).
* **What it misses (RR45-003, Low).** `pairs[v.Sent+"|"+live] = true` is a set, so a *duplicate* (sent, live)
  row is invisible: appending `{"name":"contradiction","sent":"queued","currentStatus":"queued",
  "want":"terminal"}` (contradicting `queued-vs-queued`'s `superseded`) to all three copies → `ok`, gate green.
  The blast radius is small — both host runners assert every vector individually, so a contradiction fails the
  Android and Apple suites — but the Go gate is the cheap cross-host gate that `make verify` runs, and its
  purpose is to make a host-side edit visible without a host lane. A `seen[pair] = want` map with an equality
  check is the one-line repair. The related miss is structural and honest: the gate validates `want` only as
  *membership* of the four outcomes (plus the unusable rule), never as the ADR-0032 *semantics* of a known pair
  — a table whose every `want` is flipped in all three copies stays green here and is caught only on the hosts.
  The gate also does not verify that each host runner exists, loads that file, and asserts every vector.
* **What it gets right and is worth keeping:** the file shape it parses is the shape the hosts parse (array of
  `{name, sent, currentStatus?, want}`; `currentStatus *string` collapses an absent key and a JSON null into one
  `<missing>` class, exactly as both runners treat it).

**Verdict SOUND** for the two claims the brief names (drift, missing pair), with RR45-003 (Low) and RR45-004
(Info) recorded.

## 4. `ebfcef4` — Apple's unknown live status, and parity with Android


Read `clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:96-183` (the enum, the pure table, the
status reader, the error), `:883-906` (the logging wrapper), `:1336-1365` and `:1447-1476` (the two conflict
arms), `APIClient.swift:358-366` (`DeviceAckStatus`), and Android's `AckConflictDisposition.kt` in full plus
`HostRepository.kt:644-660`.

* **Unknown → `.unsupportedServer`: yes, at both layers.** The pure table's first line is
  `guard let raw = currentStatus, let current = DeviceAckStatus(rawValue: raw) else { return .unsupportedServer }`
  (`:130-132`), so an absent key, a JSON null, a non-string detail value (the reader requires
  `case .string(let status)?`, `:148`) and any string outside the seven raw values all land on
  `.unsupportedServer`. That matches the vectors: every `*-vs-missing` and `*-vs-unknown` (the fixture's unknown
  sample is `"provisioning"`) wants `unsupported`, 14 of the 63.
* **The reviewed line does not change that mapping.** `ackConflictDisposition(error, sent:appId:)` re-reads the
  status through the same `ackConflictCurrentStatus` (`:898-901`); the
  `let liveStatus = …flatMap { DeviceAckStatus(rawValue: $0)?.rawValue }` at `:1344`/`:1455` feeds only the
  *display* field of `AckConflictUnsupportedServerError`, and it is a whitelist normalisation to the canonical
  raw value. Consequences: (i) for `.backoff` (a known status, `blocked` or a backwards row) the message names
  the status; (ii) for a *missing* **or unknown** status the message falls back to the ADR-0032 wording, and the
  raw server string is never echoed into a user-visible or logged message — a small fail-closed win, since the
  alternative would interpolate an arbitrary server-controlled string.
* **Host parity, computed rather than eyeballed.** A model of Android's `ackConflictDisposition` (unsupported
  first on null-or-not-in-`ACK_KNOWN_STATUSES`; terminal for `failed`/`rolled_back` when `sent` is on the ladder;
  superseded when `currentIndex >= sentIndex`; `failed → healthy|rolled_back`; else backoff) reproduces all 63
  recorded `want` values with zero mismatches; the Swift branch order (guard current → guard `sentIndex` →
  terminal → superseded → backoff) is the same decision tree, because `blocked` has no ladder index on either
  host, so the `currentIndex >= sentIndex` test fails there and both fall through to backoff. The two known-status
  domains are the same seven strings (Kotlin `ACK_KNOWN_STATUSES`, Swift `DeviceAckStatus.allCases` raw values),
  and both are exact-match, so `"HEALTHY"` is unsupported on both.
* **Executed evidence for the Apple side** (so this is not reasoning about Swift alone): Apple core lane
  `47525443490` at `2fdfc45`, which contains `ebfcef4`, logs
  `Test Suite 'AckConflictDispositionVectorsTests' started` …
  `Test Case '-[…AckConflictDispositionVectorsTests testSharedDispositionVectorsProduceTheContractedOutcomes]' passed (0.002 seconds)`.
  The file's own header still says UNVERIFIED-until-Apple-core, which was true when written and is now superseded
  by that lane. (Swift was not compiled locally — no toolchain here.)
* **Behavioural parity of the two fail-closed arms:** Apple's `.backoff, .unsupportedServer` arm enqueues the
  ack, blocks the queue, advances the journaled ladder and sets the surfaced error (`:1351-1361`); Android's
  `else` arm records the conflict and throws `AckConflictException` (`HostRepository.kt:651-660`). Neither
  installs; both keep the ack owed.

**Verdict SOUND.** New Info RR45-005: for `BACKOFF` the two hosts label the outcome differently (Apple raises
`AckConflictUnsupportedServerError`, Android a plain conflict), so the same park reads as "Unsupported server" on
one host and as a conflict on the other. rereview-42 already noted this class ("the surfaced message is the
server's own error text, so the two hosts describe the same park differently", rereview-42.md:144); the vectors
pin dispositions, not messages, so no gate exists for it. Cosmetic, disposition-neutral.

## 5. `369998d` — ADR-0038 against THREAT-MODEL, the raising reviews, and the spec's hard limits


Read the ADR (`docs/DECISIONS.md:1103-1129`), the raising rows (`docs/reviews/qjs-preview-switch-review.md:15,20,56,97,106`,
`docs/reviews/rereview-26.md:14`, `docs/reviews/rereview-27.md:19`, `docs/reviews/rereview-28.md:51`), the register
rows (`docs/THREAT-MODEL.md:225,282`, `docs/research/open-findings-2026-12-05.md:45-52,82-83,94,115-118`),
`docs/ARCHITECTURE.md:260-270`, the shipping code (`packages/preview/src/vm.ts:20-22,82-86,104-105,256-290`,
`packages/preview/test/vm-engine.test.ts:34-69`), the outbox
(`clients/apple/Packages/SmushCore/Sources/SmushCore/Outbox.swift:313-396,424-435`), and the built engine
(`.github/workflows/preview-engine-build.yml:140-200`, `PREVIEW-BUILD.json`, and `strings` on the wasm inside the
vendored tarball).

* **QJS-PV-02 half — accurate.** Severity Medium matches the review (`qjs-preview-switch-review.md:15`);
  "not currently reachable" is what the review says too; the assert message quoted by the ADR is verbatim
  present in the shipped binary (`strings` on `package/dist/emscripten-module.wasm` yields
  `list_empty(&rt->gc_obj_list)`), so the claim that the engine keeps its asserts is a property of the vendored
  artifact, not of a flag the workflow passes (no `-DNDEBUG` appears anywhere in the workflow). `874325a`'s
  shape is real: `vm.ts` has the `try/finally` with the in-flight-handle comment (`:262-268`),
  `disposeHandles` (`:274-290`), the timer handle freed before the runtime (`:105`, `:488-489`), and the
  regression case is literally `"disposes cleanly through 12 guest OOMs, with no wasm abort"`
  (`vm-engine.test.ts:49`) plus `"still runs a fresh VM after the OOM storm"` (`:69`). QJS-PV-07's counterpart is
  there too (`vm.ts:20-22,86` report `Script failed with an engine abort`). The reasoning that `-DNDEBUG` would
  remove detection, not the leak, is correct.
  *Accuracy gap:* the ADR records the blast radius as the author's own tab, and for the *preview surface* that is
  right (`docs/THREAT-MODEL.md:22-23,44`: sandboxed iframe, no admin cookies, and "preview has no live mode — a
  preview grant can only reach a fake provider"). It does **not** say that the same vendored engine family also
  executes *installed* releases in the native hosts (iOS, watchOS, Android, and the server's own wazero runtime),
  where the guest is not the author's code. That boundary is covered by other decisions (the 0.18.0 pin and
  ADR-0033, `docs/THREAT-MODEL.md:20`, plus the server deny tests), so the ADR's scope statement is narrow but
  not wrong — recorded so nobody later reads it as a general statement about guest code.
* **RR26-004 half — one residual recorded, one dropped, and one phrase too strong.** The register and
  rereview-27 both say the same three things: the requeue-write failure leaves the prior state (which the ADR
  restates correctly: `Outbox.swift:376-396` sets `.pending` without touching `attempts`, and a store failure
  there does make `flush` throw while the row stays `.sending` as claimed at `:346`); replay after the receipt
  window can duplicate an effect (the ADR matches `docs/ARCHITECTURE.md:264-266`, "the stored response for the
  same key and body within 24 hours"); **and** "a later delivery error can still exhaust attempts", which the
  ADR omits. In code: with the accepted item at `attempts = 7` (`:316-346` keep the count), a *subsequent*
  transient failure runs `recordRetryableFailure` → `attempts = 8` → `status = attempts >= maxAttempts ? .failed :
  .pending` (`:424-435`, `maxAttempts = 8` at `:46`) — so the item the server already accepted **can** still be
  terminalised as `failed`. ADR-0038's "(a) is the fail-closed direction (resend, never drop)" therefore
  overstates: the accepted item's count is *preserved* in the successful requeue branch too (`:390-393` sets
  `status`/`nextAttemptAtMs`/`lastError` and no `attempts`), so the next flush re-sends it and the next transient
  failure tips it to `.failed` with or without a store fault. The ADR's own "outbox items older than the receipt
  window are the owner-visible risk" line does not cover that path. Severity Low (an acceptance record that
  understates what is being accepted, not a new defect); the fix is one sentence plus the register update.
* **Hard limits: consistent.** `SMUSH_IMPLEMENTATION_SPEC.md:619` (AC-20 "no unresolved critical/high issues")
  and `:419` (SEC-04 "Any critical/high unfixed trust-boundary finding blocks release") bar *accepting* C/H; the
  sweep finds `Critical/High open (not CLOSED/ACCEPTED-RISK): 0` and both items here are Medium
  (`docs/research/open-findings-2026-12-05.md:71,115-118`), in line with the accepted-Medium precedent
  (ADR-0028/0031/0032). Neither half involves an authentication, authorisation or origin check, so the "trust
  boundary" phrasing of SEC-04 is not engaged by the acceptance itself.
* **Housekeeping (RR45-007, Info).** The ADR's stated purpose is "so the open-findings register can close them
  as accepted risk", and the register row for RR26-004 still says `PARTIAL` / "documented residuals"
  (`open-findings-2026-12-05.md:82`, `docs/THREAT-MODEL.md:225` still reads "Residual: …" and `:282` "RR26-004
  open"). The STATUS refresh after the ADR does name it (`docs/STATUS.md:15`, "ADR-0038 (`369998d`) accepting the QJS-PV-02 and RR26-004 residuals"), so the
  repository now carries both readings of the same two findings: accepted in the ADR, open with a rebuild owed in
  the register and the AC-20 row. (HEAD here is `a3225fe`; a later "post-ADR-0038 register sweep" commit is
  referenced in the orchestrator's log but is not in this checkout, so this may already be fixed ahead of me.)

**Verdict ISSUE — Low**, one finding (RR45-006): the RR26-004 half of ADR-0038 understates the residual it
accepts and omits the third residual that rereview-27 and the register record.

## New findings

| ID | Severity | Where | Finding |
|----|----------|-------|---------|
| RR45-001 | Low | `AppCollectionsSqlite.kt:285,302-305,369-378` | A throw from any later clause in `buildWhere` (an `SQLITE_FULL`/`SQLITE_BUSY` on the next `CREATE TEMP TABLE`, or one of the two `error("unreachable")` branches) escapes before the caller's `finally` at `:302`, so that clause's temp table survives on the pooled connection; the next query with an `in` at the same clause index then fails on `CREATE TEMP TABLE dbinN` (verified in a live SQLite: `table dbin0 already exists`) and keeps failing for the process's lifetime, because `wipe()` (`:720-730`) only drops `c_*` tables. Fix: wrap the `buildWhere` call in the `try` (or `CREATE TEMP TABLE IF NOT EXISTS` + `DELETE FROM`). The fix under review did not open this hole, but it did make the region executed for real. |
| RR45-002 | Info | `protocol/fixtures/db-value-vectors.json`, `AppCollectionsSqlite.kt:371-379` | The shared table's largest `in` list is 2 items (`in-mixed-compatible-item-matches`, `in-all-items-wrong-type-no-match`); 1025 is refused at the bound, so the 500-item chunk split — the one line the production bug lived in, and the part no JVM model executes — is exercised by no vector on any of the four hosts. The bound allows 1024, so one vector at 501 items (say 500 non-matching + 1 matching) would put the loop under test. |
| RR45-003 | Low | `internal/releases/ack_dispositions_copies_test.go:56-70` | Duplicate (sent, live) pairs with contradicting `want` pass the gate (probe: `ok`, green). The completeness rule is a set, so a self-contradictory table is not the gate's business; only the host runners, which assert every vector individually, see it. Use a `map[pair]want` and fail on a contradicting duplicate. |
| RR45-004 | Info | `internal/releases/ack_dispositions_copies_test.go:43-49` | The status domain is the *fourth* hardcoded copy of the seven deployment statuses (after the server constants in `internal/releases/deploy.go:21-28`, the Kotlin list, and the Swift enum). A server-side status that is neither `device-ack.v1.json:22` nor in that literal would keep the gate green while the hosts treat it as unknown (fail closed, so not a safety hole) and the vectors silently stop being a cross product of the real domain. Deriving the list from the schema/registry, or asserting equality with `device-ack.v1.json`'s enum, would remove the copy. |
| RR45-005 | Info | `SyncService.swift:1344-1361` / `HostRepository.kt:651-660` | For `BACKOFF` (a known status the host declines to read as superseded) Apple raises `AckConflictUnsupportedServerError`, Android throws a conflict. Same disposition, different label — and the Apple text says "Unsupported server" about a server that is, in fact, supported. Class already recorded by rereview-42:144; dispositions are pinned by the shared table, messages are not. |
| RR45-006 | Low | `docs/DECISIONS.md:1119-1129` (ADR-0038, RR26-004 half) | The acceptance omits the register's third residual ("a later delivery error can still exhaust attempts", `docs/THREAT-MODEL.md:225`, `rereview-27.md:19`) and claims "(a) is the fail-closed direction (resend, never drop)". `Outbox.swift:424-435` with `maxAttempts = 8` (`:46`) shows an accepted item at 7 attempts is terminalised `.failed` by the next transient failure, so "never drop" is false and the accepted scope is larger than the ADR states. Add the sentence; no code change is implied. |
| RR45-007 | Info | `docs/research/open-findings-2026-12-05.md:82-83`, `docs/THREAT-MODEL.md:225,282` | ADR-0038 says it exists so the register can close the two rows, but neither RR26-004 nor QJS-PV-02 cites the ADR on its row; the acceptance is discoverable only from `docs/STATUS.md:15` (whose AC-20 row, `docs/STATUS.md:126`, still calls QJS-PV-02 "partial, assert-enabled engine rebuild owed" — the opposite of ADR-0038's decision). Cheap consistency fix on two rows. |

## Reproduction notes (memory-light, per the brief)

* Go runs: `flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -p 1 -run AckDisposition -v ./internal/releases/`
  and the same shape for `-run Audit` over `./internal/auth/` and `./internal/api/`. One package at a time, no
  `./...`, no gradle, no pnpm.
* Gate negative probes: the test plus the three fixture copies were replicated into a throwaway `mktemp -d`
  module (`go.mod`, no dependencies) and mutated there — the repository was not edited. Baseline `ok` before and
  after every probe.
* Ack-table cross-check: a Python re-implementation of Android's decision tree reproduced all 63 `want` values
  (0 mismatches) and confirmed the 63 vectors are exactly the 7 × 9 Cartesian product.
* SQL probes: python3 `sqlite3` (3.54) building the exact text `buildWhere` emits for 1, 2, 499, 500,
  501 and 1000 values, the old `VALUES ?, ?` form (rejected), and a duplicate `CREATE TEMP TABLE` (rejected).
* Engine probe: `strings` on the wasm inside the vendored
  `packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz` (extracted to
  `/tmp`, removed afterwards).
* CI reads: `gh run view 47525443537 --json conclusion,headSha,name` → `success` at `2fdfc45` (Android, contains
  `8147d88`); `gh run view 47520620873 --json conclusion,headSha` → `failure` at `38cac0d`;
  `gh run view 47525443490 --log` for the Apple disposition vectors.

## Dispositions (orchestrator, after the fix workers)

| ID | Disposition | Evidence |
|----|-------------|----------|
| RR45-001 | FIXED `d799ae4` | `buildWhere` drops its temp tables before rethrowing and drops `temp.dbinN` before each `CREATE`; instrumented `aTempTableNameLeftHeldByAnInterruptedBuildDoesNotBreakTheNextInQuery` passed on the CI emulator, Android run `47541898924` (`android-instrumentation-reports`) |
| RR45-002 | FIXED `d799ae4` | instrumented `inListOverTheChunkBoundaryMatchesRowsFromEveryChunk` (501 values, 500 + 1) passed in the same run |
| RR45-003 | FIXED `684eb59` | contradicting duplicate pair now fails the gate (worker negative probe); Linux core green at `d799ae4` (`47541898947`) |
| RR45-004 | OPEN (Info) | fourth hard-coded status list; no behaviour change |
| RR45-005 | OPEN (Info) | label difference only, same disposition; already recorded by rereview-42 |
| RR45-006 | FIXED `684eb59` | ADR-0038 amended with residual (c) |
| RR45-007 | FIXED `684eb59` | THREAT-MODEL, open-findings and STATUS AC-20 read ACCEPTED-RISK (ADR-0038) |

These closures were made by the orchestrator, not re-verified by an independent reviewer; the Android two are backed by the CI device run above.
