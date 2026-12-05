# rereview-43 — independent closure check of RR39-001..008 and RR40-001..014

HEAD reviewed: `2fdfc45c2ef570aaa93dd131f191c17f6b0f6ade`. Reviewer: pi worker rereview-43,
independent of the fix authors. Fix commits: RR39-001 `38cac0d` + `8147d88` + `2fdfc45`;
RR39-002/003/004/005/007/008 `2e7b9c2`; RR39-006 `a68346d` + `2fdfc45`; RR39-009/-010 skipped
(closed by rereview-42 per brief); RR40-001..007/010/013/014 `c0dc96a` (RR40-008/-009/-011/-012
explicitly untouched per the `## Fixes` section of `docs/reviews/rereview-40.md`).

Bottom line: every fix is real, at HEAD, and pinned by a test that would fail without it. No new
Critical/High/Medium: no leak, no auth bypass, no data corruption found in the six fix commits or
in my attempts to break them. Two test-hygiene/policy Info findings (RR43-001, RR43-002) and one
timing note (RR43-003). RR39-001 additionally earned extra credit: its device leg exposed a
production Android bug (`in`-clauses failing INTERNAL since `0d08dcd`), fixed in `8147d88` and
green on the emulator at HEAD.

## Verdict table

| ID | Original severity | Fix commit(s) | Verdict | Evidence |
|----|-------------------|---------------|---------|----------|
| RR39-001 | Medium | 38cac0d, 8147d88, 2fdfc45 | CLOSED | §1 |
| RR39-002 | Medium | 2e7b9c2 | CLOSED | §2 |
| RR39-003 | Medium | 2e7b9c2 | CLOSED | §3 |
| RR39-004 | Low | 2e7b9c2 | CLOSED | §4 |
| RR39-005 | Low | 2e7b9c2 | CLOSED | §5 |
| RR39-006 | Low | a68346d, 2fdfc45 | CLOSED | §6 |
| RR39-007 | Info | 2e7b9c2 | CLOSED | §7 |
| RR39-008 | Info | 2e7b9c2 | CLOSED | §7 |
| RR39-009 | Low | (rereview-42) | SKIPPED | Closed by rereview-42 per brief. |
| RR39-010 | Info | (rereview-42) | SKIPPED | Closed by rereview-42 per brief. |
| RR40-001 | Medium | c0dc96a | CLOSED (retention half of the suggestion not taken — RR43-002) | §8 |
| RR40-002 | Medium | c0dc96a | CLOSED | §9 |
| RR40-003 | Medium | c0dc96a | CLOSED (documented residual, as the finding itself allowed) | §10 |
| RR40-004 | Low | c0dc96a | CLOSED | §11 |
| RR40-005 | Low | c0dc96a | CLOSED | §12 |
| RR40-006 | Low | c0dc96a | CLOSED | §12 |
| RR40-007 | Low | c0dc96a | CLOSED | §13 |
| RR40-008 | Low | (none) | NOT FIXED (not assigned to the fix worker; gate-design open) | §14 |
| RR40-009 | Low | (none) | NOT FIXED (not assigned; gate-strength open) | §14 |
| RR40-010 | Low | c0dc96a | CLOSED | §15 |
| RR40-011 | Low | (none) | NOT FIXED (not assigned; driver-token journaling open) | §14 |
| RR40-012 | Info | (none) | NOT FIXED (not assigned; optional outcome-only rows) | §14 |
| RR40-013 | Info | c0dc96a | CLOSED | §15 |
| RR40-014 | Info | c0dc96a | CLOSED (one same-class gap left in the *auth/audit* packages — RR43-001) | §15 |

## Detailed closure checks

Shared fixture state (checked once): `protocol/fixtures/db-value-vectors.json` carries 127 vectors;
`cmp` says all four copies (protocol, Android `core/src/test/resources`, Apple
`SmushCoreTests/Resources`, Android `app/src/androidTest/assets`) are byte-identical, and
`TestSharedDbValueVectorsCopiesAreIdentical` — now asserting the **fourth** path (`38cac0d`) —
passes locally (`ok github.com/dbirks/smush/internal/appconfig`). Five suites run the file: the two
TS hosts (`packages/preview/test`, `packages/testing/test`), the Android JVM **model** (relabelled
as such by `38cac0d`), the Android **port** instrumented leg, and Apple Swift.

CI context: Android and Apple lanes are green at HEAD (`47525443537`, `47525443490` in flight when
this review started; Android completed **success** during it); the newest fully-green head is
`c0dc96a` (Android `47524858004`, Apple core `47524857911`).

### 1. RR39-001 — Android port vectors (Medium → CLOSED)

`38cac0d` adds `DbValueVectorsPortInstrumentedTest` (349 lines) reading a byte-identical androidTest
asset copy through `CapabilityBroker` → `AppCollectionsSqlite` — the shipping dispatch, not a model
(`:95` duplicate-id guard, `:271-273` anti-vacuity floors `vectors.size > 40` + the note pin, all
vectors run and divergences reported together). The proof the leg was *needed* is `8147d88`: the
first device run (`47520620873` at `38cac0d`, conclusion failure) caught a real production bug —
`INSERT INTO … VALUES ?, ?` (no parens) made every non-empty `in` clause INTERNAL since `0d08dcd`;
HEAD has `VALUES (?), (?)` (`AppCollectionsSqlite.kt:374-377`, comment names the finding). The
JVM model could never have caught it because it never executes the port's SQL — exactly the
divergence RR39-001 predicted. `2fdfc45` teaches the device runner the optional `after` step.
Artefacts: `gh run download 47524858004 -n android-instrumentation-reports` →
`testsuite name="com.smush.app.DbValueVectorsPortInstrumentedTest" tests="1" failures="0"` on
emulator-5554 (126 vectors); re-downloaded at HEAD `47525443537` → same line, green (127 vectors,
after-steps now executed). Attempting to break it: the asset is read once per vector against a
fresh install DB per the header, and the Go identity gate fails on any copy drift — no gap found.

### 2-3, 7-8 (RR39-002/003/007/008) — semantics decided and pinned (CLOSED)

`2e7b9c2` writes the decisions into ADR-0037 (`docs/DECISIONS.md`: prefix is a stored-text compare
legal on string/datetime/json; ordering compares canonical text, json numbers sort as text; rule 4
scoped — a `null` **inside** a json value round-trips; number text form not preserved, RR39-008
documented verbatim as the finding asked) and into `protocol/capabilities/db.json` (where-clause
`description`, `jsonValue` description, and the rule-4 sentence in `db.query.description` replaced
by the scoped one — the exact complaint of RR39-007). Vectors exist and are the finding's own
candidates: `prefix-on-json-string-matches`, `ordering-on-json-number-compares-canonical-text`,
`probe-json-nested-null-preserved` (plus `bound-depth-33-empty-container-refused`, §4). Apple's
prefix guard now accepts `.json` and prepends the quote to the needle (`AppCollections.swift:1098+`,
matching Android's `"${escapeLike(text)}%"` LIKE pattern at `AppCollectionsSqlite.kt:384-389`);
both TS hosts gained `canonicalJsonText` + `orderingValue` and thread `fieldType` through
`OrderClause`/`matchesFilter`/`compareRows`. Break attempts: for a prefix needle containing LIKE
wildcards or quotes, all four hosts agree on the answer (escaping happens over the *same* canonical
text; Android escapes with `ESCAPE '\'`); the documented `= 5` after `payload: 5.0` host-split is
now a stated non-guarantee rather than a silent divergence, and the structural vectors correctly
cannot see it. CI: Apple core `47524857911 --log` shows
`Test Case '-[SmushCoreTests.DbValueVectorsTests testSharedValueVectorsProduceTheContractedVerdicts]' passed`;
Android port green with these vectors; TS lanes see them via the in-flight Linux core (see RR43-003).

### 4. RR39-004 — empty container is a depth level (CLOSED)

Android core `valueBounds` and Apple `checkValueBounds` now check the container cap *before*
iterating (`depth >= MAX` on array/object heads); the non-empty behaviour is unchanged (a filled
container at 32 already threw via its child). Vector `bound-depth-33-empty-container-refused` pins
it; ADR sentence added. Green on Apple core and the Android port lane at/after `2e7b9c2`.

### 5. RR39-005 — argument verdicts before row lookup (CLOSED)

`AppCollectionsSqlite.updateIn` moved `readRow`/NOT_FOUND *below* the unknown-field and pk checks
(diff in `2e7b9c2`, comment cites the finding), matching the other three hosts. Vectors
`update-unknown-field-before-not-found` and `update-pk-conflict-before-not-found` exist; the
pre-existing `pk-update-other-string-conflict` guards that the present-row answer did not change —
the guard the finding explicitly demanded. Run through the port on the emulator (§1).

### 6. RR39-006 — db.transaction coverage (CLOSED)

Vectors: `txn-insert-malformed-datetime-refused`, `txn-update-patch-malformed-datetime-refused`,
`txn-insert-null-required-refused`, `txn-insert-empty-pk-refused`, `txn-insert-non-string-pk-refused`,
`txn-insert-depth-33-refused`, `txn-update-pk-move-conflict` (the Q1.5 shape),
`txn-batch-commits-typed-values`, `txn-rollback-invalid-insert-empties-collection`,
`txn-rollback-restores-patched-row` — the five the finding listed, verbatim coverage. All four
runners take `op: "transaction"` (TS unions at `packages/{preview,testing}/test/db-value-vectors.test.ts`,
JVM `transaction` override + nested-`record` expansion, Swift `after` handling at
`DbValueVectorsTests.swift:125-137`, device port via generic dispatch). Rollback is pinned by the
`after` follow-up step — negative-checked (Apple ran it green at `47524857911`, and again at HEAD on
the 127-vector copy in Apple core `47525443490`, which completed success during this review; the
device leg of `after` landed in `2fdfc45` and is green at HEAD per §1). No host behaviour change was needed — the
finding's own probe said the TS side agrees today; the point was to make drift red, and it does.

### 8. RR40-001 — free trail growth (CLOSED; retention suggestion outstanding → RR43-002)

Read at HEAD, not just the diff. `LoginAttempt` (session.go:96-103): empty credentials return
`CodeInvalidArgument` **before** `reserveAttempt` → `Attempted=false`; a locked-out client returns
`CodeQuota` before the verifier → `Attempted=false`. `routes.go:52-67` journals `admin.login` only
`if res.Attempted`; one `admin.lockout` only `if res.Lockout && auditErr == nil`. `reserveAttempt`
(session.go:252-276) reports `exhausted` exactly on the append that reaches budget; later requests
are refused *before* the append, so the transition is true once per lockout. Attacker bound:
`MaxFailedLogins = 5`, `Window = 15 min` (auth.go:49-51), so per IP (the `ip:` key is shared across
usernames and fills first) ≤ 5 `admin.login` + 1 `admin.lockout` rows per window, each row requiring
a real Argon2id verification under the concurrency-2 semaphore — growth is now proportional to the
server work performed, i.e. the ordinary cost of journalling attempts, not request rate.
`TestAuditLoginTrailDoesNotGrowForFreeRequests` pins all five phases (30 empty→0 rows; 5 real→5+1 rows;
30 locked-out→still 5+1; clean-IP attempt still journalled; ip present, passphrase absent) — run
locally, PASS. Minor residual: if the `admin.login` row for the exhausting attempt fails to write,
the lockout row is skipped and only Warn-logged (routes.go:66-70) — the 401 still reaches the
client, which is the right precedence for a denied *failed* attempt.

### 9. RR40-002 — backup.pin (CLOSED)

`handlePin` (routes.go:206-233) journals via `audit.Admin(r.Context(), …)` and **returns** the
error before the 200; the comment records why the stderr excuse is gone (one UPDATE). Other
`auditEvent` sites (rekey, create) are pre-existing and were not this finding.
`TestPinJournalsAndFailsClosed` — run locally, PASS (`--- PASS` + trigger-blocks-INSERT case).

### 10. RR40-003 — WithoutCancel (CLOSED)

`admin.go:61,71`: both journal paths write through `context.WithoutCancel(ctx)` — values kept, so
the ctx actor/request-id still resolve (§8's `if e.ActorKind == ""` fallback in audit.go works on
the detached ctx because WithoutCancel preserves values). The doc comment states the residual
exactly as this finding asked: only `AdminTx` is atomic; a post-durable journal failure fails the
*request* with the change already applied; wrap-where-possible. `TestAuditAdminSurvivesCancelledContext`
(cancelled ctx and expired deadline still record, actor/request-id intact) — run locally, PASS.
Residual beyond the doc: a disconnected journal write can now occupy a pooled connection past the
request deadline; SQLite busy handling caps that.

### 11-12. RR40-004/005/006 (CLOSED)

`SetPassword` (password.go:104-132) is one `store.Tx` over UPDATE + id lookup +
`AdminTx(tx, …)`; `TestAuditSetPasswordRollsBackWithItsEvent` PASS (trigger → error → hash unchanged).
`prepare` now inserts `nullStr(redactString(e.Target))` (audit.go:136) with the key-rule exemption
documented; `TestAuditTargetRedactedByValueRules` PASS (names/UUIDs survive, bearer/PHC/blob redact).
New `phcRe` (audit.go:374, unanchored `$(argon2…|scrypt|2[abxy])$` — catches the finding's probe
with leading prose), `phc`/`verifier` in `secretKeyWords`, `hash`/`hashes`/`credential` in a whole-key
list (so `manifestHash` stays, which the finding's over-catch note implies wanting); residual recorded
in admin.go. `TestAuditRedactsPasswordHashValues` PASS. Break attempt on RR40-006: a bare secret under a
benign short key is still verbatim — but that residual is explicitly documented as the writer's
guarantee, matching the finding's own conclusion.

### 13. RR40-007 — gate row claims create + rollback (CLOSED)

`audit_gate_test.go:111`: `{action: "deployment.create", also: ["deployment.rollback"], pkg:
"releases"}`; `also` is **enforced** (line 51 field, line 249 loop checks every listed action as a
literal in the owning package), not decorative. The login row likewise `also: ["admin.lockout"]`
(:75) — RR40-001's new event is registered, so the route table stays honest. Gate re-run locally:
`enumerated 48 admin mutating routes (52 table rows, 18 of them allowlisted)` /
`34 audited, 14 allowlisted` → PASS.

### 14. RR40-008/-009/-011/-012 (NOT FIXED — deliberately unassigned)

The Fixes table of rereview-40 says these four gate-design/coverage-policy items were not in the
fix brief. Verified still open at HEAD: the gate is still per-Auth-class (not default-deny,
`audit_gate_test.go` unchanged in kind); exemptions still carry free-text `why`;
`POST /preview/sessions/{id}/driver-token` still journals nothing; probes/brokered calls still
untracked (Info). These remain valid open findings at their original severities, not regressions.

### 15. RR40-010/013/014 (CLOSED)

Success row now `AdminActor(ctx, …, "admin", res.AdminID, …)` (routes.go:60-61) — server-derived id,
`AdminActor` documented for exactly this and used nowhere else (grep);
`TestAuditLoginJournalsAuthenticatedActor` PASS and `TestAuditWiredAdminChangesWritesEvents` now asserts
`actor_id` = harness admin (both selected by `-run Audit`, PASS locally). RR40-013:
`audit_events_test.go:199-206` asserts the wrong **passphrase** absent after the 401 (concatenated
literal; gitleaks-clean). RR40-014: gate renamed `TestAuditGateAdminMutatingRoutesAreCovered`, so
`-run Audit` selects all three halves (verified: gate ran under `-run 'Audit|RR40|Lockout|Pin'`);
the withheld-login branch Warns (routes.go:74-77); TEST-MATRIX records the rename; the only stale
old-name mentions are inside rereview-40.md's own historical text (correct there) — the follow-up
the fix worker reported for STATUS/THREAT-MODEL found no live occurrence at HEAD. Residual of this
class lives on as RR43-001.

## New findings

| ID | Severity | Where | Finding | Fix |
|----|----------|-------|---------|-----|
| RR43-001 | Info | internal/auth/audit_rr40_test.go:50,115,174 · internal/audit/admin_rr40_test.go:60,95,125,158 | The RR40-014 lesson applies to RR40-014's sibling files: none of the seven new auth/audit regression tests contains `Audit`, `RR40`, `Lockout` or `Pin` in the **function name** (only in the file name), so this review's own selector `-run 'Audit|RR40|Lockout|Pin' ./internal/auth/` prints `ok … [no tests to run]` and would certify a regression silently (`TestPinJournalsAndFailsClosed` in snapshots is the one that does match). Verified by observation: the selector ran 0 tests in ./internal/auth/; explicit `-run` by function name ran all seven, PASS. | Prefix the test functions (`TestAuditRR40LoginTrail…` etc.), or add a `t.Skip` guard absent a matching `-run`, same shape as the gate rename. |
| RR43-002 | Info | no production `DELETE FROM audit_events` anywhere in internal/ (only test files audit_test.go:325-326, store_test.go:143) | RR40-001 proposed two things; only the first was taken. There is still **no retention policy** for `audit_events`, so the finding's terminal chain (append-only growth → full disk → fail-closed writers → administrative lockout) survives, now rate-bounded to ≈(5 login + 1 lockout) rows per IP per 15-min window of real Argon2 work instead of free request rate. Not a regression, and retention arguably contradicts the append-only spec — but the decision is open, not made. | Either adopt a size/age-bounded retention (or chunked export+trim) decision, or record in docs/THREAT-MODEL.md that the disk-fill chain is accepted as bounded growth. |
| RR43-003 | Info | CI timing at review time | While this review ran, the Linux-core lane at HEAD `2fdfc45` was still in progress; Android (`47525443537`) and Apple core (`47525443490`, Swift suite over the 127-vector copy at HEAD) both completed **success** during it. The newest green Linux core (`44622…` at `4462b37`) predates the transaction vectors, so the TS hosts' `transaction`/`after` legs rest at this second on commit-message-local claims plus the in-flight lane. | No action — re-read `gh run list --branch main` on the next head; if Linux core is red at `2fdfc45`, reopen RR39-006 for the TS legs only. |

Severity counts: Critical 0 · High 0 · Medium 0 · Low 0 · Info 3.

## 1. Commands run

```
$ flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -p 1 -run 'Audit|RR40|Lockout|Pin' ./internal/auth/ ./internal/audit/ ./internal/snapshots/ ./internal/api/
ok  github.com/dbirks/smush/internal/auth      0.008s [no tests to run]   <-- RR43-001
ok  github.com/dbirks/smush/internal/audit     0.093s
ok  github.com/dbirks/smush/internal/snapshots 0.246s
ok  github.com/dbirks/smush/internal/api       2.238s

$ … go test -p 1 -v -run 'TestAuditLoginTrailDoesNotGrowForFreeRequests|TestAuditLoginJournalsAuthenticatedActor|TestAuditSetPasswordRollsBackWithItsEvent' ./internal/auth/
--- PASS: TestAuditLoginTrailDoesNotGrowForFreeRequests (1.61s)  --- PASS (2 more)  ok 2.637s

$ … go test -p 1 -v -run 'TestAuditAdminSurvivesCancelledContext|TestAuditAdminActorOverridesContextActor|TestAuditTargetRedactedByValueRules|TestAuditRedactsPasswordHashValues' ./internal/audit/
--- PASS (all four)  ok 0.062s

$ … go test -p 1 -run 'TestPinJournalsAndFailsClosed|TestAuditGateAdminMutatingRoutesAreCovered' -v ./internal/snapshots/ ./internal/api/
--- PASS: TestPinJournalsAndFailsClosed · enumerated 48 admin mutating routes (52 table rows, 18 allowlisted) / 34 audited, 14 allowlisted · --- PASS: TestAuditGateAdminMutatingRoutesAreCovered

$ … go test -p 1 -run TestSharedDbValueVectorsCopiesAreIdentical -v ./internal/appconfig/
--- PASS (0.00s)

$ cmp protocol/fixtures/db-value-vectors.json {Android core test resources, Apple Resources, Android androidTest assets}/db-value-vectors.json  # all identical; jq length = 127
$ gh run list --branch main -L 40 …            # CI table above
$ gh run download 47524858004|47525443537 -n android-instrumentation-reports   # tests=1 failures=0 both
$ gh run view 47524857911 --log | grep -n DbValueVectors   # Swift suite passed (lines 1916-1919)
```
