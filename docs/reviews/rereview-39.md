reviewer = pi flash worker (independent; wrote none of the code under review) `(flash)`
date = 2026-12-05
HEAD reviewed = `ebce7c6` (the range grew while this pass ran; commits at review time, oldest first:
`1f153fc`, `af618ab`, `cbc8f07`, `df689cb`, `0cee251`, `cc9e1c1`, `32d3f92`, `a205d4c`, `d66873e`,
`e973712`, `9bf55d0`, `fa9c8ad`, `79adb53`, `ce8eb38`, `e72db62`, `846a9cb`, `9e768a4`, `cc1a754`,
`065b19d`, `c214089`, `0523c27`, `e0e7a28`, `f24f37f`, `9a41d4f`, `0550959`, `327b01c`, `ebce7c6`)
commits under review = the range `5c4d650..ebce7c6`. The load-bearing ones are the ADR-0037 convergence
wave (`af618ab` registry + TS + the 87-vector file, `cbc8f07` Android, `cc9e1c1` Apple, `e973712` the
TS `where` table, `9bf55d0` the Android oracle, `fa9c8ad` the json write rule + 12 more vectors → 109),
the AC-11 pair (`32d3f92` Apple fail-closed, `d66873e` Android instrumented device test) with its
follow-ups (`f24f37f` journalled Apple ladder, `327b01c`+`ebce7c6` the device-run diagnosis and the
production bug it found), the RR38 fix wave (`1f153fc`, `79adb53`, `846a9cb`), the OpenAPI drift pair
(`0523c27`, `9a41d4f`), the flake fix `0cee251`, and the docs/STATUS commits.

# Independent re-review 39

Scope, as the brief sets it: Q1 — ADR-0037's db value contract, registry text versus four
implementations, hunting for divergences the 109 shared vectors do not pin; Q2 — AC-11's ack-conflict
fail-closed parity (Apple's `ackConflictDisposition` and backoff against Android's
`HostRepository`/`AckProgress`) plus the robustness of the new Android instrumented test; Q3 — whether
`RR38-001..007` are actually closed, including the new `cmdline-tools` cache gate; Q4 — the `0cee251`
flaky-test fix and a sweep for the same pattern.

Method: every reviewed file was read at `HEAD` (`git show HEAD:<path>` where the shared tree carried
another worker's in-flight edits), then measured where measurement was possible. The shared vector file
was read whole (109 vectors, per-rule counts 28/39/20/5/10/7 for rules 1-6) and **probed with ten
candidate vectors of my own in a temp copy**, run through unmodified copies of the two real TS runners:
`.work-rr39/{protocol/fixtures/db-value-vectors.json,preview/test/probe.test.ts,testing/test/probe.test.ts}`
with `src`/`node_modules` symlinked back to the packages and the fixture URL rewritten one level; the
committed fixture was never touched, and both scratch trees are deleted after the pass.
`node_modules/.bin/vitest run --root .work-rr39/preview` and `--root .work-rr39/testing` →
`Tests 2 failed | 9 passed (11)` on each host, the two failures being my deliberately device-shaped
`probe-ordering-on-json-number` and the runners' own "more than 40 vectors" guard, which of course
fails against a 10-vector copy. Nine of the ten probes are quoted below, with what each host does.
Also run here: `bash scripts/test-install-android-sdk.sh` (the RR38-002 self-test) and
`go test -run TestSharedDbValueVectors ./internal/appconfig/` under the shared Go lock; the sweep greps
over Go/TS/Kotlin/Swift; `gh run list`/`gh run view --log`/`--log-failed`. Nothing Apple- or
Android-side was executed here: no Swift toolchain, no emulator, no device. The Apple and Android
verdicts below are CI evidence plus code reading, and the two probe runs are TS-host evidence only.

## Q1 — ADR-0037: one contract, four implementations, and the six places the vectors do not reach

**What is right, and now pinned.** The registry text (`git show HEAD:protocol/capabilities/db.json`)
states the rule-1 grammar verbatim in `db.createCollection.description`, the rule-3 bounds in every
`$defs/jsonValue.description` (`maxLength`/`maxItems`/`maxProperties` keywords beside the prose, plus
the depth cap), and rules 1-6 in the `db.query`/`db.insert`/`db.update`/`db.transaction` descriptions;
`internal/permissions/capabilities/db.json` is byte-identical to it (`diff` → empty), and
`packages/protocol/src/generated/capabilities.ts` plus `packages/preview/src/providers/registry-rows.ts`
carry the same text, so the SDK, the preview and the server agree on what they claim. All four hosts
implement rule 1 (Android `AppCollections.kt:89-110` with a capture regex plus a calendar scan, Apple
`AppCollections.swift:162-256` with a hand-written fixed-width scanner that first rejects any length
outside `20...35` UTF-16 units, both TS hosts `packages/testing/src/db.ts:42-66` and
`packages/preview/src/providers/db.ts:214-236`), rule 2's `3.0`-is-an-integer/safe-range verdict in one
place each (`AppCollections.kt:120-133`, `AppCollections.swift:263-272`,
`providers/db.ts:267-274`), rule 3 on writes *and* on every `where` value (`AppCollections.kt:244-283`,
`AppCollections.swift:508-510`, `providers/db.ts:511-558`, `testing/src/db.ts:340-395`), rule 4's
null-is-absent on both write paths, rule 5's insert/update verdicts and rule 6's `null`-limit refusal.
`internal/appconfig/db_value_vectors_test.go` keeps the three copies byte-identical (re-run here:
`ok github.com/dbirks/smush/internal/appconfig 0.04s` → the copies match at HEAD). The
`!=`-matches-everything reading that rereview-38 filed as RR38-007(ii) is gone on all four hosts
(`providers/db.ts:460-480`, `testing/src/db.ts:228-247`, `AppCollectionsSqlite.kt:320-337`,
`AppCollections.swift:1037-1046`), which is what rule 2's sentence says.

**What the 109 vectors do not pin**, in decreasing importance. Every one of these is a legal call that
at least one host answers differently; each has a candidate vector in exact JSON.

1. **`prefix` over a `json` field.** Android's `neverMatches` allows prefix on `string`, `datetime`
   **or `json`** (`AppCollectionsSqlite.kt:326-330`) and `buildWhere` matches it against the *canonical
   JSON text*, quoting the pattern (`AppCollectionsSqlite.kt:385-386`:
   `if (fieldType == "json") "\"${escapeLike(text)}%"`), so a `json` field holding the string `"note"`
   matches prefix `no`. Both TS hosts transcribe that allowance (`providers/db.ts:471`,
   `testing/src/db.ts:241`) and match string-valued json fields (`providers/db.ts:420-421`,
   `testing/src/db.ts:181-185`). Apple refuses the operator outright on json:
   `AppCollections.swift:1093` (the `prefix` case starts at `:1086`) is `guard fieldType == .string || fieldType == .datetime else { return "0 = 1" }`.
   Measured on the TS side (my `probe-prefix-on-json-string` passed on both runners: the row comes
   back), so Apple answers an empty page where the other three answer one row. Candidate vector, which
   `DbValueVectorsTests.swift` would fail today:

   ```json
   {"id":"prefix-on-json-string-matches","rule":2,"op":"query","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"setup":[{"op":"insert","args":{"collection":"t","record":{"id":"p1","title":"row","payload":"note"}}}],"args":{"collection":"t","where":[{"field":"payload","op":"prefix","value":"no"}]},"expect":{"ok":true,"result":{"records":[{"id":"p1","title":"row","payload":"note"}]}},"note":"prefix is allowed on a json field and compares the canonical JSON text, so a json string starting with the prefix matches"}
   ```

2. **Ordering comparison on a `json` field that holds a number.** The two SQLite ports bind the
   canonical JSON *text* (`AppCollectionsSqlite.kt:416-423` `bindForQuery` → `canonicalJson(...).toString()`;
   `AppCollections.swift:1200-1226` `boundValueForComparison` → `.text(...)`) into a TEXT column, so
   `>`/`<` compare **lexicographically**: `10` sorts before `6`, and `payload > 6` with stored values 5
   and 10 answers nothing. The TS hosts compare the *values* numerically (`providers/db.ts:398-406`
   `compareValues`, `testing/src/db.ts:142-152`). Measured: my `probe-ordering-on-json-number` (written
   with the device reading, `records: []`) failed on both TS runners with
   `AssertionError: probe-ordering-on-json-number.records: expected 1 to be +0` — the preview returned
   the `10` row. This is not cosmetic: `<` on a json number is a query an app will write, and preview
   and device disagree. Either ADR-0037 gets a sentence ("an ordering clause on a `json` field compares
   the stored canonical text, so numbers sort as text — do not order json numbers") and the TS hosts
   switch to text compare, or the container rule extends to json scalars (never match) on all four.
   Candidate vector for the first reading:

   ```json
   {"id":"ordering-on-json-number-compares-canonical-text","rule":2,"op":"query","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"setup":[{"op":"insert","args":{"collection":"t","record":{"id":"n5","title":"row","payload":5}}},{"op":"insert","args":{"collection":"t","record":{"id":"n10","title":"row","payload":10}}}],"args":{"collection":"t","where":[{"field":"payload","op":">","value":6}]},"expect":{"ok":true,"result":{"records":[]}},"note":"the json column stores canonical TEXT, so `10 > 6` is false as text: the clause matches nothing"}
   ```

   (The Android *unit* runner would also fail this vector, because its oracle compares json scalars
   numerically too — see finding RR39-001.)
3. **The depth cap's last level is counted differently.** ADR rule 3 counts "a scalar … depth 0, `[1]`
   depth 1", so a container *is* a level. Android (`AppCollections.kt:362-386`) and Apple
   (`AppCollections.swift:309-336`) only check the current node (`if (depth > 32) throw` /
   `guard depth <= 32`), so an **empty** container at the 33rd level never gets its children checked and
   is accepted; the two TS hosts check the cap at the container before descending
   (`providers/db.ts:245,254`; `testing/src/db.ts:82,91` — `if (depth >= MAX_JSON_DEPTH)`), so the same
   value is `INVALID_ARGUMENT`. My `probe-depth-33-empty-innermost-refused` passed on both TS runners;
   Android/Apple accept it. The vectors only exercise `$depth`, which always ends in the scalar `1`, so
   the boundary is unpinned on both sides. Candidate vector:

   ```json
   {"id":"bound-depth-33-empty-container-refused","rule":3,"op":"insert","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"args":{"collection":"t","record":{"id":"d","title":"row","payload":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{"k":{}}}}}}}}}}}}}}}}}}}}}}}}}}}}}}}},"expect":{"code":"INVALID_ARGUMENT"},"note":"an empty container is still a level: 32 wrappers plus the empty object is depth 33 (ADR-0037 rule 3)"}
   ```

   (Same value as a 33-deep array of arrays with `[]` inside, if the array form is preferred.)
4. **`db.update` answers differ when the record is missing** and the patch is itself invalid. Android
   loads the row first (`AppCollectionsSqlite.kt:574-579`: `readRow … ?: NOT_FOUND`, only *then*
   `patch.keys - def.columns.keys` and `checkPatchPrimaryKey`), while Apple validates the patch keys
   and the pk verdict before looking at the row (`AppCollections.swift:708-721`), as do both TS hosts
   (`providers/db.ts:654-669`, `testing/src/db.ts:622-637`). So `db.update("t","missing",{"id":"other"})`
   is `NOT_FOUND` on Android and `CONFLICT` on the other three, and
   `db.update("t","missing",{"nope":1})` is `NOT_FOUND` on Android and `INVALID_ARGUMENT` elsewhere.
   ADR rule 5 does not state a precedence, and `pk-update-other-string-conflict` only exercises the
   existing-row case. Both probes passed on the TS hosts. Candidate vectors:

   ```json
   {"id":"update-pk-conflict-before-not-found","rule":5,"op":"update","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"args":{"collection":"t","id":"missing","patch":{"id":"other"}},"expect":{"code":"CONFLICT"},"note":"rule 5 is an argument verdict and precedes the row lookup, so a missing record does not downgrade it to NOT_FOUND"}
   ```
   ```json
   {"id":"update-unknown-field-before-not-found","rule":5,"op":"update","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"args":{"collection":"t","id":"missing","patch":{"nope":1}},"expect":{"code":"INVALID_ARGUMENT"},"note":"the unknown-patch-field verdict is an argument error: it is answered before the record lookup on all hosts except Android"}
   ```
5. **`db.transaction` carries no vector at all**, although ADR rule 1 names it as a write path, rule 5
   covers its insert keys, and `db.transaction.description` promises insert/update validation for every
   op. The vector file's ops are `insert`, `update`, `query`, `createCollection` (rule counts:
   rule 1 → 3 inserts + 1 update + 3 queries; rule 5 → 4 inserts + 5 updates + 1 query), and the two TS runners *declare* an
   op union that excludes it — `packages/preview/test/db-value-vectors.test.ts:19` and
   `packages/testing/test/db-value-vectors.test.ts:18` type `op` as
   `"insert" | "update" | "query" | "createCollection"`. All four runners dispatch the method name
   generically (`DbValueVectorsTest.kt:444` builds `"db." + vector.op`, and its mirror port implements
   `transaction` at `:173-184`), so the union and the missing fixtures are the only thing in the way. I probed it anyway by handing the runner `op:"transaction"` (the runner builds the method
   name by interpolation, so it dispatches `db.transaction` fine):
   `probe-transaction-insert-malformed-datetime` (a `2026-06-31T10:00:00Z` inside a transaction insert)
   answered `INVALID_ARGUMENT` on both TS hosts. Candidate vector, once the runner's `op` union grows:

   ```json
   {"id":"transaction-insert-malformed-datetime-refused","rule":1,"op":"transaction","collection":{"name":"t","primaryKey":"id","fields":{"id":{"type":"string","required":true},"title":{"type":"string","required":true},"score":{"type":"integer"},"amount":{"type":"number"},"done":{"type":"boolean"},"at":{"type":"datetime"},"payload":{"type":"json"}}},"args":{"collection":"t","ops":[{"op":"insert","collection":"t","record":{"id":"tx","title":"row","at":"2026-06-31T10:00:00Z"}}]},"expect":{"code":"INVALID_ARGUMENT"},"note":"rule 1 covers transaction writes: a batch op is validated exactly like db.insert, and nothing may be applied"}
   ```
6. Six further behaviours are agreed on all four hosts but unpinned, and are cheap to pin while the
   contract is fresh — all measured on the TS side: `in []` matches nothing
   (`probe-in-empty-array-no-match`); `limit: 1.0` is a legal integer (`probe-limit-1-dot-0-accepted`);
   a primary key outside `^[A-Za-z0-9_.:-]{1,128}$` answers `INVALID_ARGUMENT` on insert
   (`probe-pk-outside-id-pattern-refused`, matching `AppCollections.kt:153-166`,
   `AppCollections.swift:341-353`, `providers/db.ts:639-643`, `testing/src/db.ts:606`); `!=` with a
   container on a `json` field matches rows whose canonical text differs; a `null` **inside** a json
   value survives (`probe-json-nested-null-preserved` — see RR39-007 for why that matters to the
   registry's wording); and a datetime `where` value is only length-bounded, so `+23:60` is refused
   while `+23:59` passes (`AppCollections.kt:104`, `AppCollections.swift:178`,
   `testing/src/db.ts:57`, `providers/db.ts:228`); and an empty `where` array is `INVALID_ARGUMENT` on all four
   (`AppCollections.kt:246`, `providers/db.ts:513`, `testing/src/db.ts:344`).

## Q2 — AC-11: the fail-closed half is closed and CI-verified; the ladder is journalled; two residuals remain

**Apple fails closed exactly as ADR-0032 demands** (`SyncService.swift:830-838`): a 409 `CONFLICT` whose
`error.details.currentStatus` is absent, not a string, or not a `DeviceAckStatus` raw value becomes
`.unsupportedServer`, and each of the two delivery loops
(`deliverOrQueueAcks` `:1275-1289`, `flushPendingAcks` `:1382-1396`) then re-enqueues the ack, sets
`sendBlocked`, advances the ladder through `recordAckConflictBackoff` and raises
`AckConflictUnsupportedServerError` *after* the retained queue is durable (`:1312`, `:1415`), so
`sendAckBestEffort` refuses to swallow it during activation (`:1426-1429`). The ladder matches Android's
`AckProgress`: 1 s, doubling, capped at 3600 s (`:87-88`, `:872-880`), with the same
corruption-tolerance Android chose in RR34-004 (`usableAckConflictBackoff` `:846-859` drops a
future-stamped or out-of-ladder window rather than removing the wait). `f24f37f` then closed the real
asymmetry: the Apple ladder is now journalled per app as `ack-backoff.json` beside the pending-ack store
(`ReleaseCache.swift:587-640`, its own 262 144-byte cap and quarantine path), lazily loaded
(`SyncService.swift:914-930`), written on record/clear/corrupt-drop and pruned with the sequence cap —
so a relaunch keeps waiting instead of re-sending. CI: `AckConflictBackoffJournalTests` passed at
`0550959` (run `47502862717`, 273 tests, 2 skipped, 0 failures); the intermediate head `f24f37f` had
been red on that file's own compile (`47500705263`, `AckConflictBackoffJournalTests.swift:291:26:
error: missing argument for parameter #1 in call`), which `0550959` fixed.

**The residual the commit names is real but Low** (RR39-009). A CONFLICT carrying a *known* status that
is not on the forward ladder — today only `"blocked"`, which the server's own
`checkTransition` (`internal/releases/deploy.go:496-527`) allows out of `blocked` again — is ambiguous
to Android (`HostRepository.kt:646-657`: not terminal, not forward-superseded → `recordConflict` +
`throw AckConflictException`) and conclusive to Apple (`SyncService.swift:839`: recognised raw value,
not `failed`/`rolled_back` → `.superseded` → `break`, which drops the owed observation and lets the
install proceed). Low, not Medium, because the server's state machine makes the divergent cell rare (the
device must be mid-sequence while the row sits in `blocked`) and both readings are survivable — Android
parks the sequence and retries behind a capped window forever, Apple forgets a transition the server
will never accept. But it is the *wrong direction of disagreement*: the host that keeps waiting is the
one with nothing new to learn, and the host that moves on is the one that installed anyway. Cheap
parity fix: give Apple's disposition Android's forward index (`queued < downloading < activating <
healthy`, terminal `failed`/`rolled_back`, everything else `.unsupportedServer`), or make Android treat
`blocked` as superseded — then pin the whole table with vectors, since this is now the second
cross-host ack table that no shared fixture covers.

**The Android device test is well built and it earned its keep.** The reflective seam is the robust
kind: `AckConflictBackoffInstrumentedTest.kt:449-459` looks the constructor up by arity and the first
three parameter *types*, and `?: error("ApiClient no longer has a (base, key, OkHttpClient, clock)
constructor: update this test seam")` means signature drift fails the test with an instruction, not
silently. `ApiClient.pinnedClient` (`clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:449-454`)
composes a `CertificatePinner` **onto** the injected client rather than replacing it, so the trust-anchor
substitution keeps the NATIVE-002 pin check live (verified by reading both functions, not by a wrong-pin
case). The clock seam is the production `HostDeps.clock`, so no test sleeps. And the first real device
run paid for itself twice: `d66873e`'s version saw zero ack requests because the pairing record named
`localhost` and sync ran under the instrumentation's network policy (`327b01c` fixed that and added the
exception-tree/request-log/journal diagnostics), and the next run then hit
`HARDWARE_TYPE_UNAVAILABLE` — which turned out to be a **production** bug:
`StrongBoxUnavailableException` is a `java.security.ProviderException`, a `RuntimeException`, so
`DeviceKey`'s `GeneralSecurityException`-only catch never fell back to the TEE and *pairing/sync threw on
every device without StrongBox* (`ebce7c6` fixes the catch and deletes the partial entry;
`clients/android/app/src/main/kotlin/com/smush/app/DeviceKey.kt:36-42`). Android is green again at
`ebce7c6` (`47505797480`), and that is the first concluded run in which the AC-11(a) class can have
passed — so the commit-time claim "device run on the CI emulator lane only" was true of the *design* for
five heads before it became evidence. One gap left (RR39-010, Info): the emulator lane's console output
does not name a failing instrumented case at all (`gh run view --log 47502488735` shows only
`> Task :app:connectedDebugAndroidTest FAILED` and the two scripted `am instrument` phases), so every
red in that streak had to be diagnosed from an uploaded HTML report; `ci-emulator-test.sh` should print
the failed test names from `app/build/outputs/androidTest-results/connected/**/*.xml` on failure.

## Q3 — RR38 dispositions

* **RR38-001 (Low) — CLOSED by `1f153fc`, correctly.** `AndroidHostUI.kt:522-535` `publishPending`
  performs `slot.getAndSet(pending)` and the `flow.value = newState` write inside **one** `publish`
  block, in FIFO order with the dismissals around it, and runs `settleSuperseded` last so a displaced
  call's teardown cannot clear its successor; `:543-557` `resolvePending` clears slot and state in one
  block and, with a non-null `expectedId`, no-ops when the slot has moved on. Both call sites use them
  (`:201-215` alert, `:256-296` recording, `clearActivity` `:306-318`), and `showAlert`'s teardown is
  id-scoped (`clearAlertStateIfCurrent(id)` `:212-218`). Five new JVM cases name the exact interleavings
  (`HostUiMainThreadPublishTest.kt:207,231,244,260,277` — tap-before-queued-show, old-id tap,
  stale-tap-cannot-answer-or-hide, superseded teardown, no-write-off-main) and `:app:testDebugUnitTest`
  is green in the CI `build` job at every head since (`47502488735` build success).
* **RR38-003 (Info) — CLOSED.** All four backing flows are `private` again
  (`AndroidHostUI.kt:110-113`), with read-only `StateFlow` exposures (`:119-121`) and member functions
  for the writes, which is the tightening the finding asked for.
* **RR38-002 (Low) — CLOSED by `79adb53` + `846a9cb`, verified by running the new gate.**
  `scripts/install-android-sdk.sh` no longer trusts the marker: `install_is_pinned`'s replacement keeps a
  retained archive at `$ANDROID_HOME/cmdline-tools/.smush-cache/<pinned sha256>.zip` (`:130-135`,
  `:233`) and a cache hit re-hashes it against the *script's* pins before republishing the tree
  (`:250`), and any pre-existing `$DEST` is replaced, never executed. The new
  `scripts/test-install-android-sdk.sh` (hermetic: it unsets `ANDROID_SDK_ROOT` after `846a9cb` found
  the hosted-runner fallback) ran here green, seven cases including the exact plant rereview-38 used:
  `ok - a planted marker+revision+executable triple is not trusted (no execution, re-download attempted)`
  … `test-install-android-sdk: all cases passed`, EXIT=0. Wired into verify as
  `step android-sdk-cache-test` (`scripts/verify.sh:141`), so CI runs it too.
* **RR38-004 (Info) — CLOSED.** `packages/testing/src/fakes.ts:578-582` now passes the preview's
  validator text through bare, with the comment saying so, and the message/quota answers keep the
  package's own house prefix; the test's justification comment was rewritten to the measured truth
  (`packages/testing/test/log-fakes.test.ts:19-28`).
* **RR38-005 (Info) — CLOSED, and the class is now gated in both directions.**
  `internal/api/openapi_request_bodies_test.go` pins request bodies against exported Go types
  (`:58` `DeploymentCreateRequest` — the named type `internal/releases/deploy_routes.go` gained for it —
  `:63` `EnrollmentCreateRequest` ↔ `pairing.CreateEnrollmentRequest`), and `9a41d4f` added
  `internal/api/openapi_response_bodies_test.go` (30 response schemas, `required == non-omitempty`). The
  gate immediately earned its keep: `0523c27` found `EnrollmentCreateRequest` documented as
  `jwk/features` where the handler takes `publicJwk/label/platform/runtimeVersion/nonce`, and `9a41d4f`
  found the enrollment response split, `approve` undocumented and a platform enum too narrow. Recorded
  in `docs/TEST-MATRIX.md` as the finding asked.
* **RR38-006 (Info) — not addressed, and still fine.** Preview still answers `ai.models` calls while
  `capabilities.status` says `supported:false`; `docs/sdk/devices.md:84-110` states the asymmetry plainly
  (dispatched 53 vs 52, the gap recorded rather than hidden) but `docs/DECISIONS.md` gained no sentence,
  so the next reviewer will file it again. Cheap close: one sentence in the ADR-0030-era target-gaps
  entry.
* **RR38-007 (Info) — CLOSED.** (i) the full `jsonValue` bounds plus the depth cap now apply to every
  `where` value on every host (Q1 above; `bound-where-*` vectors, 8 of them); (ii) rule 2's "never
  matches" sentence now describes all four hosts including `!=`, which is the reading the vectors pin
  (`neq-wrong-type-*`, `in-all-items-wrong-type-no-match`, `prefix-on-integer-no-match`,
  `json-ordering-object-no-match`). `docs/THREAT-MODEL.md` was updated with the citations in `ce8eb38`.

## Q4 — the flaky-test fix and the same pattern elsewhere

`0cee251` is the right fix and it is deterministic: `internal/snapshots/coverage3_test.go:377-390` now
locates the bound identity JSON (`ident.identityJSON()`, `bytes.Index`, `t.Fatal` if absent) and flips
one bit *inside it* (`b[i+len(m)/2] ^= 0x01`) — an XOR, so the byte always changes, and since the
identity is AAD, the open must fail. One caveat worth a line for the next reader: the identity JSON
carries the key id, so a mid-JSON bit flip can now fail at the key-lookup stage (the test at `:399-401`
shows that path returns "missing key for the recorded id") rather than at the AEAD tag; the assertion is
still correct (the envelope must not open), it just does not always prove *authentication* — if that is
wanted, flip inside `"transform"` or `"payloadBytes"` instead, or assert the error text.

Sweep for the same shape (assign a constant to a byte of random ciphertext/nonce/salt/tag) — every hit,
Go and non-Go:

| site | shape | verdict |
|---|---|---|
| `internal/snapshots/coverage3_test.go:448` `raw[len(raw)-(len(plain)+aeadTagSize+1)] = '!'` | assignment, not a flip | **safe** — the byte is the last of the *plaintext* manifest, whose JSON always ends `}`; still the same footgun shape, so a `^=` or an index assertion would be sturdier |
| `internal/snapshots/coverage3_test.go:419,424,429,434` (`bad[len(magic)] = 1`, `= 9`, `[+1] = 7`, `[+2] = 0`) | constant header-field writes | **safe** — version/transform/key-id-length are fixed-format header bytes, never random |
| `internal/snapshots/coverage3_test.go:375,376` (`^= 0xff` on payload and salt), `internal/snapshots/snapshots_test.go:172` (`bad[len(bad)-5] ^= 0x01`), `internal/snapshots/crypto_test.go:55` (`bad[idx+len(marker)] ^= 0x01`), `internal/releases/signing_test.go:130` (`raw[0] ^= 0xff`) | XOR flips | **safe** — a flip cannot be a no-op |
| `internal/releases/fixtures_test.go:104-116` (`out[i] = '8'` else `out[i] + 1`) | guarded digit change on canonical plaintext | **safe** — the guard is exactly what `0cee251` was missing |
| `internal/config/lock_test.go:130-141` (`b[i] = '-'`) | not a mutation at all | a base-10 formatter; the grep's only false positive |

Grep commands and results are in Checks. The Kotlin/Swift/TS hits the pattern produced
(`AckDetailBoundsTests.swift:659-661,908`, `AckRobustnessTest.kt:48-372`,
`coverage2.test.ts:42`) are fake-server state maps and a default parameter, not byte tampers.
The lesson worth writing down: a mutation must be an XOR or a guarded change; "set a byte of a
random region to a constant" is a 1-in-256 no-op, and `0cee251` had been shipping one.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR39-001 | Medium | `clients/android/core/src/test/kotlin/com/smush/core/DbValueVectorsTest.kt:197-260` (oracle `neverMatches`/`matches`), `:285-292` (numeric-first `compareValues`), `:140-166` (in-memory `query`), `:19-21` (the doc says so); `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt` has no test at all (`grep -rln AppCollectionsSqlite clients/android/app/src/test clients/android/app/src/androidTest` → two comment mentions in `core` tests, none in `:app`) | The Android leg of the shared ADR-0037 suite does not run the SQLite port; it runs a JVM **mirror** of it (`VectorCollections`), whose `matches`/`compareValues` are a second transcription of the verdict table. Three consequences: (a) the vectors can pass while `AppCollectionsSqlite` is wrong — the rule-2 `where` table, the `IS NULL OR col != ?` fragments and the json canonical-text compare all live only in the `:app` port; (b) the mirror already disagrees with the port on the two json probes in Q1 — its `compareValues` (`:285-292`) tries `numeric(left)`/`numeric(right)` first and only then text, while the port binds `canonicalJson(...)` into a TEXT column and compares `col > ?`, so a vector fixing the reading would be red for the wrong reason on Android; (c) `fa9c8ad`'s claim "Android DbValueVectorsTest green" is evidence about core helpers plus a hand-written model, not about the device port that ships. | Run the same byte-identical vector file through `AppCollectionsSqlite` on the emulator lane (it needs an assets copy and a `createCollection`/`query`/`insert`/`update` driver — `AppDataIsolationInstrumentedTest` already builds that scaffolding), and keep the JVM mirror as the fast layer with a comment that it is a model. Until then, stop citing the Android unit lane as port evidence in commit messages. |
| RR39-002 | Medium | `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:1093` vs `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:326-330,385-386`, `packages/preview/src/providers/db.ts:471,420-421`, `packages/testing/src/db.ts:240,177-180` | `prefix` over a `json` field: three hosts match, Apple never can. Android binds a quoted LIKE pattern against the canonical JSON text, both TS hosts `startsWith` the stored string, Apple's guard accepts only `.string`/`.datetime` and returns `0 = 1` — so the same legal `db.query` returns the row on preview/Android/testing and nothing on watchOS/iOS. The vectors pin only `prefix-on-integer-no-match`, and neither the ADR (rules 1-6) nor `db.json` says which field types `prefix` applies to, so nothing fails. | Decide it once and write it down: the natural reading (Android + the TS hosts) is that `prefix` is a text compare over the *stored text*, hence legal on `string`, `datetime` and `json`; fix Apple by extending the guard to `.json` with the canonical-text pattern. Then land the candidate vector from Q1.1 (and keep `prefix-on-integer-no-match`). |
| RR39-003 | Medium | `packages/preview/src/providers/db.ts:398-406,422-430`, `packages/testing/src/db.ts:142-152,182-193` vs `AppCollectionsSqlite.kt:416-423`, `AppCollections.swift:1200-1226` | Ordering clauses on a `json` field compare **numbers as numbers** on the TS hosts and as **canonical TEXT** on both SQLite ports, so `<`/`>` on a json number picks different rows (`10 > 6` is false as text). Measured: the device-shaped probe fails on both TS runners (`expected 1 to be +0`), and the Android JVM mirror answers it the TS way too (`DbValueVectorsTest.kt:285-292`), for the reason in RR39-001. The ADR is silent (it only says datetimes compare as stored text) and the vectors pin only the container case. | Add the sentence to ADR-0037/`db.json` ("an ordering clause compares the stored text; `json` numbers therefore sort as text") and make the two TS hosts stringify json values before the ordering compare (canonical, sorted keys — the same form they already store), then land the Q1.2 vector. If instead json scalars are meant to be non-orderable, say that and make all four return no rows. |
| RR39-004 | Low | `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:362-383`, `clients/apple/.../AppCollections.swift:309-336` vs `packages/preview/src/providers/db.ts:240-266`, `packages/testing/src/db.ts:77-101` | The rule-3 depth cap is enforced one level apart on empty containers: devices reject a node *below* depth 32, the TS hosts reject a container *at* depth 32. A value whose innermost node is an empty object/array at nesting 33 is `INVALID_ARGUMENT` in preview and accepted by both devices. The vectors never see it because every `$depth` fixture ends in the scalar `1`. | Follow the ADR's own counting (a container is a level, so an empty one at level 33 is over the cap): change Android to `if (depth >= MAX_VALUE_DEPTH) throw` before iterating and Apple to `guard depth < maxValueDepth`, or say empty containers do not count and relax the TS check. Land the Q1.3 vector either way, and consider a `$depthEmpty` marker so the fixture stays readable. |
| RR39-005 | Low | `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:574-584` vs `AppCollections.swift:708-721`, `providers/db.ts:654-669`, `testing/src/db.ts:622-637` | `db.update` precedence splits the hosts when the row is absent: Android answers `NOT_FOUND` (row first, then unknown field, then the pk verdict), the other three answer `INVALID_ARGUMENT`/`CONFLICT` (argument first). Same class of divergence ADR-0037 exists to remove, and `pk-update-other-string-conflict` only covers the existing-row case, so it is unpinned. | Put the ADR sentence in (argument validation before state lookup — the majority reading), reorder Android's `updateIn` to check unknown keys and `checkPatchPrimaryKey` above `readRow`, and land the two Q1.4 vectors. Note the reorder must not change the `NOT_FOUND`-vs-`CONFLICT` answer for a *present* row, which the existing vector guards. |
| RR39-006 | Low | `protocol/fixtures/db-value-vectors.json` (op counts), `packages/preview/test/db-value-vectors.test.ts:19`, `packages/testing/test/db-value-vectors.test.ts:18`, `clients/android/core/src/test/kotlin/com/smush/core/DbValueVectorsTest.kt:173-184,444` | ADR rule 1 and rule 5 explicitly cover `db.transaction` writes and `db.transaction.description` repeats it, yet the shared file has zero transaction vectors and the runners cannot express one (the `op` union; every runner dispatches generically, so only the fixtures and the two type unions are missing). The behaviour agrees today on the TS side (probed), but nothing will notice if a host starts trusting batch records — the exact hole `db.transaction` is the natural place to create. | Widen the runners' `op` union (one line each), add transaction coverage for at least: malformed datetime, `null` on a required field, empty/non-string pk, depth-bound record, and a rollback assertion; land the Q1.5 vector. |
| RR39-007 | Info | `protocol/capabilities/db.json` `db.query.description` ("Results never carry an explicit `null` (rule 4)") vs `AppCollectionsSqlite.kt:554-558` (canonical text keeps `{"a":null}`), `AppCollections.swift:724-729`, `providers/db.ts:330-336`, `testing/src/db.ts:636` | Rule 4 is about *field* nulls, but the sentence reads as a result-shape guarantee, and a `null` nested inside a `json` value does reach the guest on all four hosts (probed: `probe-json-nested-null-preserved` passes on both TS runners). Harmless today, and an easy ADR-sentence trap later. | Scope the sentence: "`null` written to an optional field is absent; a `null` inside a `json` value is data and round-trips." Add the probe as a vector so the four hosts stay honest about it. |
| RR39-008 | Info | `AppCollectionsSqlite.kt:554-558` (`canonicalJson` sorts keys, keeps the literal text) vs `AppCollections.swift:1240-1243` (`JSONEncoder` on a decoded `Double`) and JS `JSON.parse`/`stringify` | Number *text* inside `json` values is host-specific: Android stores the literal (`1e2`, `5.0`, `9007199254740993` survive), Apple and the JS hosts round-trip through `Double`/IEEE-754, so `= 5` after writing `payload: 5.0` matches on Apple/preview and not on Android, and a >2^53 integer written into a `json` value comes back rounded on two hosts and exact on one. The shared vectors cannot detect this at all — structural comparison normalises it away — so it will never be caught by the file that exists to catch cross-host drift. | Say in ADR-0037 (or the `db.json` `jsonValue` description) that a `json` number's text form is not preserved and that precision beyond IEEE-754 is undefined; if that is not acceptable, all four hosts must canonicalise numbers on write, which is a bigger change worth deciding deliberately rather than by accident. |
| RR39-009 | Low | `clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:839` vs `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:646-657`; server table `internal/releases/deploy.go:496-527` | AC-11 residual, confirmed: a known-but-non-forward `currentStatus` (only `blocked` today) is ambiguous to Android (backoff, retried forever, sequence parked) and conclusive to Apple (`.superseded` → the owed ack is dropped and the install proceeds). The commit that documented it graded it a residual; it is one, and it points the unsafe way on the Apple side. | Mirror Android's forward ladder in `ackConflictDisposition` (or move Android to superseded for `blocked`) and pin the disposition table with a shared vector file, the same shape that worked for db values — the ack path now has three host tables (terminal, superseded, backoff) and zero shared fixtures. |
| RR39-010 | Info | `clients/android/scripts/ci-emulator-test.sh` (failure detail), `clients/android/app/src/androidTest/kotlin/com/smush/app/AckConflictBackoffInstrumentedTest.kt:449-459` | The device seam itself is fine (typed reflective lookup + a loud instruction message, the pin composed onto the injected client, the clock injected, no sleeps), but a red emulator lane names nothing: the streamed log shows only the Gradle task failure and the two scripted `am instrument` phases, so five consecutive reds (`9bf55d0`, `e72db62`, `846a9cb`, `9a41d4f`, `327b01c`) each required opening the HTML artifact — which is how a production pairing bug (`ebce7c6`) sat undiscovered-by-log for four heads. There is also no *negative* TLS case, so a regression that dropped the pin from `pinnedClient` would keep this test green. | Print the failed test names/classes from `build/outputs/androidTest-results/connected/**/*.xml` in the emulator script's failure path, and add one case where the recorded pin is deliberately wrong and the sync must fail with a TLS/pin error. |

**Verdicts.** ADR-0037's four implementations are close to the contract and every rule the vectors
exercise is honoured — but the file pins 109 points on a plane, and six unpinned directions were found
(RR39-002/003/004/005/006/008), two of which (prefix/ordering over `json`) are legal calls that answer
differently today; and the Android leg of the suite verifies a model of the port rather than the port
(RR39-001), which is the same evidence-vs-claim gap rereview-38 flagged for the Apple lanes. AC-11 is
closed on its main clause on both hosts and CI-verified (Apple `47502862717` 273/0, Android green at
`ebce7c6`), with the known-status table still divergent (RR39-009) and the new device test already having
paid for itself by finding the StrongBox bug (`ebce7c6`). `RR38-001/002/003/004/005/007` are closed and
verified as described above — `002` by executing its new self-test, `005` by a gate that has already caught
drift twice within the range (`0523c27`, `9a41d4f`); `RR38-006` stands as an accepted asymmetry needing one doc sentence.
`0cee251` is a correct, deterministic fix and no other test in the repo still mutates a random byte by
assignment except on deterministic positions. **0 Critical, 0 High, 3 Medium, 4 Low, 3 Info.**

## Checks run

- Vector probe (temp copy, real runners): `.work-rr39/{protocol/fixtures/db-value-vectors.json,
  preview/test/probe.test.ts,testing/test/probe.test.ts}`, the committed fixture untouched →
  `node_modules/.bin/vitest run --root .work-rr39/preview` → `Tests 2 failed | 9 passed (11)`;
  `--root .work-rr39/testing` → `Tests 2 failed | 9 passed (11)`; the JSON reports list
  `FAILED probe-ordering-on-json-number` and `PASSED` for the other eight probes on both hosts; the
  second failure is each runner's own `VECTORS.length > 40` guard against a 10-vector copy.
- `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run TestSharedDbValueVectors ./internal/appconfig/`
  → `ok github.com/dbirks/smush/internal/appconfig 0.004s` (the three vector copies are byte-identical at HEAD).
- `bash scripts/test-install-android-sdk.sh` → seven `ok - …` lines, `test-install-android-sdk: all cases passed`, `EXIT=0`.
- Registry/impl reads: `docs/DECISIONS.md` ADR-0037 (`:1043-1078`), `git show HEAD:protocol/capabilities/db.json`
  (method descriptions + all six `$defs/jsonValue` copies), `internal/permissions/capabilities/db.json`
  (`diff` against the protocol copy → empty), `packages/protocol/src/generated/capabilities.ts`,
  the four hosts' db files, `HostRepository.kt:600-700`, `SyncService.swift:760-940,1240-1450`,
  `ReleaseCache.swift:530-650`, `internal/releases/deploy.go:480-530`,
  `AckConflictBackoffInstrumentedTest.kt` (whole), `ApiClient.kt:440-480`, `DeviceKey.kt` (whole function),
  `AndroidHostUI.kt:100-340,500-560`, `HostUiMainThreadPublishTest.kt` case names,
  `coverage3_test.go:360-460`, `scripts/install-android-sdk.sh`, `scripts/verify.sh:138-146`.
- Vector census: 109 vectors, rules `{1:28, 2:39, 3:20, 4:5, 5:10, 6:7}`, ops
  `{insert, update, query, createCollection}` only, zero `transaction`.
- Sweeps: `grep -rn "\]\s*=\s*'" --include=*_test.go internal cmd` (3 hits), 
  `grep -rnE "\[[^]]{1,24}\] = ('[^']'|0x[0-9a-fA-F]+|[0-9]+)" --include=*_test.go internal cmd`
  (9 hits incl. four `payload["observedGeneration"] = 1` wire-test map writes),
  `grep -rn "0x01\|0xff\|0x00" --include=*_test.go internal | grep -E "\^=|\] = "` (7 hits),
  and the TS/Kotlin/Swift equivalent (`\[[0-9]+\] = `, `[-1] = `), all dispositioned in Q4's table.
- CI (concluded runs only, `gh run list --json headSha,name,conclusion,databaseId`):
  `ebce7c6` Android `47505797480` **success**, Linux core `47505797547` success, Security `47505797540` success;
  `0550959` Apple core `47502862717` success (273 tests, 2 skipped, 0 failures; `DbValueVectorsTests`,
  `DbValueContractTests`, `AckConflictBackoffJournalTests`, `AppCollectionsTests`,
  `SyncServicePendingAckReadErrorTests` all pass), Apple Simulator `47502862731` success, Linux core
  `47502862785` success; `327b01c` Android `47504921212` failure; `9a41d4f` Apple core
  `47502488670` failure (same compile error), Android `47502488735` failure (build job success);
  `f24f37f` Apple core `47500705263` failure; `9e768a4` Apple core `47495503163` success, Simulator
  `47495503149` success; `846a9cb` Apple core `47494633208` failure (`AckDetailBoundsTests` 3 +
  `SyncServicePendingAckReadErrorTests` 2 of 257, db suites green), Android failure, Linux core
  `47494633157` success; `e72db62`/`9bf55d0` Android failures; `0cee251` all five lanes success.
- Swift, as asked: yes — Apple core runs at/after `a205d4c` have concluded. At `846a9cb` the suite ran
  257 tests with 5 failures, all in the two ack tests `32d3f92` disturbed, and
  `DbValueVectorsTests`/`DbValueContractTests` passed → the Apple db contract is CI-verified, and the
  Apple AC-11 tests were the red part; `9e768a4` turned the lane green; `f24f37f`'s new journal tests
  did not compile (`47500705263`, `AckConflictBackoffJournalTests.swift:291:26: error: missing argument
  for parameter #1 in call`), fixed by `0550959`, whose run is 273 tests / 0 failures.
- Not run: any Gradle task (the instrumented class was read, not executed; no emulator here), any Swift
  build, `scripts/e2e-preview.sh`, the web suites.
