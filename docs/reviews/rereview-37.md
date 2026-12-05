reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-05
HEAD reviewed = 5f1c011 (product commits `61bfad6`, `12703c6`, `bfc9667`, `0f5d3f7`, `05c4c45`, `8887a4c`, `237837f`, `abb0792`, `2fb98c2`, `50b8e10`, `5f1c011`)
commits under review = the range `b8e275b..5f1c011`: the G-02 approval feature (`2fb98c2` CLI + console,
`abb0792` CLI usage guard, `5f1c011` web e2e), the idea-inbox upgrade path (`0f5d3f7`), the `dbFakes`
`orderBy` fidelity (`237837f`), the LiveTLS handshake budget and CI log dumps (`8887a4c`, `05c4c45`), the
Android launcher icon (`50b8e10`) and three docs/bookkeeping commits (`61bfad6`, `12703c6`, `bfc9667`).
`main` moved to `ea0980f` after the range while this review ran; every reviewed file is byte-identical
between its commit and that HEAD except `packages/testing/src/db.ts`, where the drift (`cd11d6b`, a
post-range sibling that adds the same treatment to `where`) touches `checkWhere`/`matchesWhere` only —
`git diff 5f1c011 HEAD -- packages/testing/src/db.ts` contains exactly one `checkOrderBy` line and it is
context, so the measured function is unchanged at HEAD. rereview-36 (a different reviewer) covers
`aacd9c7..b8e275b`; nothing here repeats it — the approval refusal's CONFLICT-code change itself landed
in `b8e275b` and is treated here only as the substrate the in-range clients talk to.

# Independent re-review 37

Scope: the eleven commits since rereview-36's range. The brief's questions are answered as: Q1 —
`2fb98c2`/`abb0792`/`5f1c011` (CLI `--approve-migration` semantics: exit codes, `--json`, the no-target
usage error; console panel: same-target resend, double-click/race, server text never rendered as HTML,
server-side audit, CSRF on the resend); Q2 — `0f5d3f7` (the createdAt-stamp detection against what
`db.createCollection` on an existing collection really returns on preview/Android/Apple, how the app
learns the stored field list, template mirror); Q3 — `237837f` (fake-vs-hosts `orderBy` fidelity, field
by field); Q4 — `8887a4c`/`05c4c45` (per-conn handshake deadline: leak, post-handshake restoration; CI
dump placement and log contents); Q5 — `50b8e10` and the docs commits, spot-checked.

Method: read every diff with its enclosing function, then measure rather than reason — the two Go test
packages the brief names (plain and `-race` for `scripts/livetls`) under the shared lock, plus
`go vet`, the in-range substrate tests `TestMigrationApprovalRoute|TestCov4` in `internal/releases` and
`TestTemplatesInSync|TestScriptsCheck` in `internal/scaffold`; the four pnpm suites (web unit, web e2e,
`@smush/testing`, idea-inbox) and three typechecks; `scripts/sync-templates.sh --check` and byte `cmp` of
all five mirrored idea-inbox files; `bash scripts/actionlint.sh`; `gitleaks dir` per new fixture-shaped
file; the installed Go 1.27 `net/http` source read at `tlsHandshakeTimeout` (`server.go:965-981`), the
interface-gated handshake block (`:1981-2015`) and the pre-read header arm (`:2062-2063`); the three
`db.createCollection`/`db.collections`/`orderBy` host implementations (`packages/preview/src/providers/db.ts`,
`clients/android/core/.../AppCollections.kt` + `clients/android/app/.../AppCollectionsSqlite.kt`,
`clients/apple/.../CapabilityBroker.swift` + `AppCollections.swift`) and the `db.collections` registry
record; and two probes of my own in `.work-rr37/livetls/` (a throwaway copy of `scripts/livetls` plus one
test): a 7 s ClientHello stall under a 15 s explicit budget — which the old derived 5 s would have severed
— and a goroutine-count comparison before/after a severed handshake. Scratch deleted; nothing in the
shared tree outside this document was touched. Gradle lint was not re-run (the icon and the eight
`commit()`-boolean sites were inspected instead), no Apple/Simulator lane was executed (no Apple toolchain
here), and `scripts/e2e-preview.sh` (the `0f5d3f7` "84/84" claim) is outside the brief's run list and was
not re-run — it is reported as the worker's claim.

## Q1 — G-02 approval (`2fb98c2`, `abb0792`, `5f1c011`): implements the contract it documents, with one audit-context gap

**CLI semantics.** `deploymentBody` (`internal/cli/cmd_deploy.go:176-183`) adds `approveMigration: true`
only when the flag was given, so a plain deploy keeps its exact pre-change body. The hint
(`migrationApprovalHelp`, `:189-201`) prints on stderr only, is suppressed when `app.JSON` or the flag was
already set, fires only for `CodeConflict` with `details.reason == "migration_approval_required"` (matched,
not printed — an unrelated CONFLICT is untouched, pinned by `TestDeployMigrationConflictWithoutReasonIsUnchanged`),
and never rewrites the returned error: the caller's `return err` is the original CONFLICT, which `exitCode`
maps to 6 (`internal/cli/exit.go:92`). In the `--all` loop the hint runs per failing device and the error is
re-wrapped with `%w`, which `problemFrom` (an `errors.As`) still unwraps — `TestDeployMigrationConflictAfterUploadStillReports`
drives exactly that path. The exit code and `--json` envelope claims were not taken on faith:
`runCLIExit` (test file `:116`) runs the whole `App.run` path, and `TestDeployApproveMigrationWithoutTargetIsAUsageError`
shows exit 2 with a `INVALID_ARGUMENT` envelope under `--json` and zero stub requests. `abb0792`'s guard
(`cmd_deploy.go:53-62`) sits in the project-dir branch before `build.LoadProject`, which is the only branch
where no deployment POST can happen: the APP_ID branch already hard-requires `--device` and rejects `--all`
(`:39-42`), so the flag can never reach a silent no-op; the guard cannot be bypassed by the APP_ID form
(pinned by `TestDeployApproveMigrationAppIDFormStillRequiresDevice`). The usage check ordering (target guard
before project load, after the `--generation requires an app ID` guard) is deterministic and tested.

**Console resend is the same request.** The refusal handler (`web/src/pages/AppDetail.tsx:360-367`) freezes
`rollback` and `generation` into `migration` state at refusal time, and Approve calls
`submitDeploy(migration.rollback, migration.generation, true)` — the same frozen pair plus
`approveMigration: true`, nothing else. The device is not in the state but cannot drift: `selectedDeviceId`
is only ever written by `openDeploy`/`openRollback` (and the dialogs' own selector, which is unmounted once
refusal closes the dialog), and both openers clear `migration` first (`:310-322`), so no approval can
ever hit a different target than the request that produced the 409. The rollback shape survives —
`confirm: true` is re-derived from the frozen `rollback`, and the e2e test *Approve keeps the rollback
shape of the refused request* asserts both the refused body `{deviceId, generation, rollback:true,
confirm:true}` and the resend body plus `approveMigration:true` (the typed dialog confirmation is not
re-required, but the panel itself is the second consent, which is what G-02 asks). Double-click: both panel
buttons carry `disabled={busy}` (`MigrationApproval.tsx:70,73`) and `submitDeploy` sets `busy` before its
`await`; React flushes discrete-event state before dispatching the next click, so the second click of a
double-click lands on a disabled button. No test pins this specifically (the four unit and four e2e tests
each click once) — the guard is verified by reading, same pattern as the dialogs' own Deploy button.
Re-approved requests that fail again bypass the panel (`approveMigration ? null : …`, `:361`) and surface as
the plain banner with the panel still up, so retry stays possible.

**No server text is rendered as HTML.** The panel prints only `versionText(migrations.{from,to}SchemaVersion)`
(`MigrationApproval.tsx:18-23`), which whitelists finite numbers and `/^\d+$/` strings and answers
`unknown` for anything else — the server's message, `from`/`to` generations and reason code are matched or
ignored, never printed. The subject line is composed locally from `app.name`/generation. `ErrorBanner`
(`web/src/components/index.tsx:104-114`) renders code/message as JSX text, and a repo grep finds zero
`dangerouslySetInnerHTML`/`innerHTML` in `web/src` outside one test assertion. The unit test even asserts
no `<img>` appears. The one asymmetry: the CLI's `schemaVersionText` (`cmd_deploy.go:210-220`) prints a
string version verbatim, so a lying server could steer arbitrary text (ANSI included) into the operator's
terminal through a field nominally holding a number — RR37-003, Info, same exposure class as the error
messages the CLI already prints everywhere.

**CSRF.** The resend goes through the same `api.post` → `request()` (`web/src/api/client.ts:43-58`), which
sets `X-CSRF-Token` on every non-GET/HEAD when a token is loaded, and the server enforces
(`internal/auth/auth.go:35-36,223-224`, constant-time compare, cookie sessions only). No new fetch path was
introduced. Bearer CLI tokens skip CSRF by design, which is the existing contract, not a regression.

**Server-side audit.** `internal/releases/deploy.go:222-225` records
`deployment.migration_approved` inside the deployment transaction (ActorKind `admin`, ActorID = the deployer
label, Target = app UUID, OK outcome) via `RecordTx`, so a failed insert rolls the approval back with it;
`TestMigrationApprovalRoute` (out-of-range substrate, `internal/releases/migration_approval_test.go:63-66`)
pins the row and actor, and I re-ran it green. The gap: the `details` map reused as the audit Context
(`:215`) is `{from, to, reason, migrations}` — no `deviceId` — although the approval is per (device, app,
generation) and `deviceID` is in scope in `Deploy`. Two approvals for two devices of the same app are
distinguishable in the audit log only by timestamp, and a reader cannot answer "which device was this schema
downgrade approved for" at all. That is the one thing I would change here: RR37-001, Low.

**`5f1c011` (e2e).** The stub's 409 body mirrors `deploy.go:215` field for field (checked against the source,
including the `retryable:false`/`requestId` envelope shape), the four tests cover both names-on-screen, both
resend shapes and Cancel-sends-nothing, and the whole web e2e file set re-ran 8/8 locally as claimed. One
cosmetic inaccuracy: the approved *rollback* resend is answered with `QUEUED_ROLLBACK` carrying
`isRollback: false` (`web/e2e/migration-approval.spec.ts:67-78`), which `deploy.go:236-241` would never
return for that request; nothing asserts on the field, so it is Info (RR37-002), but a future assertion
copied from the fixture would enshrine the wrong row.

## Q2 — `0f5d3f7` idea-inbox upgrade path: the detection is correct on all three hosts, and the mirror is byte-clean

The question was what `createCollection` on an existing collection returns and how the app learns the
stored field list. Measured in the host sources: preview (`providers/db.ts:577-584`) replays an identical
definition as success and answers CONFLICT for a different one (never an implicit alter); Android
(`AppCollectionsSqlite.kt:225-235`) and Apple (`AppCollections.swift:183-191`) compare a canonical
definition hash and answer the same ok-identical/CONFLICT-different pair. So `ensureIdeas`'
`createCollection → true` can only be reached for a fresh collection or an identical replay — and in both
cases the stored schema really has `createdAt`. Every legacy collection (the earlier build declared
`createdAt` *required*, so its hash differs) necessarily takes the CONFLICT branch and the
`db.collections()` field probe; `db.collections` is declared for all four targets with a required `fields`
array (`protocol/capabilities/db.json`, method `db.collections`), and all three hosts plus the preview
return the stored declaration. A probe failure or missing record degrades to `false` — the safe direction,
since an unstamped row satisfies every schema while an undeclared stamp is `INVALID_ARGUMENT` everywhere.
The probe checks the field's *name* only, not its type; no collection in this example's history ever
declared `createdAt` as non-datetime, and the README documents the probe as presence-of-field, so I record
it as an observation, not a finding. The runtime fallback (`refresh` drops `stamp.current` on exactly one
`INVALID_ARGUMENT`, whose only variable input is the clause — `limit` is the constant 5) is pinned by
*upgrades a collection created without createdAt* and *drops the ordering clause when the host refuses the
ordering field*, which drive the legacy schema and a query-refusal through the real fakes and assert the
saved row lands unstamped. One fidelity note on the fake side (not introduced here): `dbFakes` answers
CONFLICT for *any* existing collection (`packages/testing/src/db.ts:501` region, no definition comparison),
so tests always take the probe path where hosts would replay-ok for an identical declaration — behaviorally
harmless for this app (both paths reach `stamp = true` when the field is there), pre-`0f5d3f7` and
out-of-scope as a defect. Template mirror re-measured three ways: `scripts/sync-templates.sh --check` in
sync, `cmp` of all five mirrored files identical, and `go test -run 'TestTemplatesInSync|TestScriptsCheck' ./internal/scaffold/`
green — so this commit did ride the gate that RR35-003 demanded. The commit's `e2e-preview 84/84` claim was
not re-run (see Method); `pnpm --filter ./examples/idea-inbox test` is green here (23/23).

## Q3 — `237837f` dbFakes `orderBy` fidelity: rules match, message wording is the preview's

Clause by clause against the three hosts and the registry: 1..8 clauses (fake reads `maxItems` from the
registry row with 8 as fallback; preview `providers/db.ts:387`, Android `AppCollections.kt:151`
(`MAX_ORDER_KEYS`), Apple `CapabilityBroker.swift:1286-1290`, registry `minItems:1 maxItems:8` — all agree,
including that `orderBy: []` is refused); object with only `field`/`dir` (preview `:392`, Android `:153-155`,
Apple `:1292-1296`); lowercase-identifier field (same pattern everywhere); declared-field-or-primary-key
(preview `isRecordKey :208-210`, Android `def.columns` which always contains the PK — `AppCollectionsSqlite.kt:74-75`
— Apple `AppCollections.swift:280-282`); `dir ∈ {asc, desc}` default asc (sort at `db.ts` `compareRecords:124-133`
treats a missing dir as asc like all three hosts); no indexed requirement (Android and Apple test the column
list, preview the declared keys — the doc comment's claim re-verified at all three sites). One ordering
nuance: for a clause that is *both* undeclared-fielded and has a bad `dir`, the fake (mirroring preview's
`:400` before `:401`) reports "not declared" where Android (`AppCollections.kt:159`) and Apple
(`CapabilityBroker.swift:1304`) report the direction error at parse time and would reach the declaration
check later (`AppCollectionsSqlite.kt:276-279`, `AppCollections.swift:282`) — same code either way, and
messages already differ per host, so this is not a fidelity break. "With the hosts' messages" holds only in
the preview's exact wording (the doc comment itself tabulates the per-host variants honestly), and
`db-orderby.test.ts:1-11` names every host line that was checked. The 165-line pin ran inside
`@smush/testing test` (115 tests green).

## Q4 — `8887a4c`/`05c4c45` LiveTLS handshake budget and CI dumps: the deadline is real, bounded, and cleanly restored

The premise checks out in the installed Go 1.27 source: `tlsHandshakeTimeout` (`server.go:965-981`) is the
minimum of positive Read/Write/ReadHeader timeouts, so the old server gave a cold first ClientHello exactly
`ReadHeaderTimeout` = 5 s, and the handshake block at `:1987-1994` is interface-gated
(`connectionStater`/`handshakeContexter`) — `*handshakeConn` embeds the `net.Conn` interface, so it
promotes no `ConnectionState`/`HandshakeContext` and net/http skips its own handshake entirely (which is
also why `r.TLS` is nil, and `main.go` never reads it; ALPN unaffected, the configs advertise no
`NextProtos`). Measured, not argued: my probe copied `scripts/livetls` to `.work-rr37/`, ran a pinned
client that stalls 7 s — beyond the old derived budget, inside the 15 s explicit one — and handshook
successfully; a permanently stalled connection was severed with the server log naming the budget
(`http: TLS handshake error from 127.0.0.1:PORT: EOF (handshake budget 15s)`), and the process's goroutine
count returned to baseline+2 afterwards. There is no leak by construction either: the handshake runs
synchronously inside net/http's own per-conn goroutine on first Read/Write, spawns nothing, and the
`handshook` flag prevents re-entry. Deadline restoration is the correct mirror of net/http, not an invented
one: the post-handshake `SetReadDeadline(now+readHeaderTimeout)` is exactly what `server.go:2062-2063` arms
for every connection before the first header read (the write deadline goes to zero, as net/http restores it
at `:2014`), so long request bodies are unaffected — and unlike the naive alternative (clearing both
deadlines) it does not hand an unbounded pause before the first request byte. The committed tests pin the
three edges the fix claims: within-budget success, beyond-budget severance, and `ReadHeaderTimeout` still
severing a post-handshake stalled request (`handshake_test.go:168-189`); the flag is validated twice
(`main.go:335-337` and `startListeners`) and `TestFlagRejectsOutOfRangeHandshakeTimeout` covers both
bounds. `-race` is green. One behavior change worth recording: handshake failures now go through the
stdlib `log` instead of net/http's `server.logf` — identical prefix kept deliberately so the research doc's
grep still hits. CI: `05c4c45`'s macOS dump step (`apple-core-macos.yml:218-238`) and the two simulator
lanes' equivalents (`apple-simulator.yml:267`, `:766`) all sit after the core-test step and before the
teardown that `rm -rf`s `$SMUSH_TLS_DIR` (`:352`, `:852`, macOS `:247-262`), use the same `${SMUSH_TLS_DIR:-…}`
fallback the start step exports, and `if: failure()` cannot mask the real failure. Content: `server.log` is
the server's own stdout/stderr — one listening line (URLs and ports only), the handshake-error lines, and
fatals; keys, pins and the descriptor live in separate files that the dump never reads, and the certificates
are per-run throwaways generated by the lane itself, so the dump leaks nothing the operator does not already
have in the job. `scripts/actionlint.sh` is clean.

## Q5 — `50b8e10` Android icon and the docs commits, spot-checked

`android:icon="@mipmap/ic_launcher"` on an `application` that had none is exactly what the
MissingApplicationIcon check wants; the adaptive icon lives in `mipmap-anydpi` without a `-v26` qualifier,
which is sound because `minSdk = 26` (`app/build.gradle.kts:6`) makes every supported platform understand
`<adaptive-icon>` (and `<monochrome>` degrades silently pre-33). Foreground paths sit inside the 108×108
grid well outside the safe-zone clip. Gradle lint was not re-run, so "18 → 17" is the worker's count; the
UseKtx exemption claim is credible on spot-check — at least eight non-test sites consume `Editor.commit()`'s
boolean directly (`check(editor.commit())` at `HostRepository.kt:615,662`, `CredentialStore.kt:26,36`,
`MainActivity.kt:147`, and four `override fun …: Boolean = …commit()`), which `androidx.core.edit {}` does
not return. The orchestrator's dropped wrapper means the warning count stays honest rather than suppressed.
Docs: `12703c6` records the absence of an approve-migration flag as a follow-up and `2fb98c2` in the same
push supplies it — an ordering artifact the range's own log makes visible, not a contradiction; `61bfad6`'s
register claims (RR35 dispositions, code-gate at `httpx/codes_gate_test.go`, template-sync pair) all match
the tree at the range head; `bfc9667`'s backfill cites only files that exist under `docs/reviews/`.
`docs/cli.md`, `docs/sdk/examples.md`, `docs/AGENT-WORKFLOW.md` and both troubleshooting mirrors describe
exit 6, `details.reason`, the backup-first wording and the console button as actually implemented.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR37-001 | Low | `internal/releases/deploy.go:215,222` | The `deployment.migration_approved` audit event carries only `{from, to, reason, migrations}` — the device is named nowhere, although the approval is per (device, app, generation), `deviceID` is in scope in `Deploy`, and Target is the app UUID. Approving the same downgrade for two devices leaves two otherwise-identical OK rows distinguishable only by wall clock, and the log cannot answer "which device was this approved for" — the one question an approval record exists to answer. (The shared map also flows to the 409 problem's client details, where a `device` echo would be harmless.) | Add `"device": deviceID` to the details map before building the audit event (one line, both consumers see it); extend `migration_approval_test.go`'s audit query to scan the context and pin the device, and note the extra detail key in the skill troubleshooting row if the details shape is quoted there. |
| RR37-002 | Info | `web/e2e/migration-approval.spec.ts:67-78,237-266` | The approved rollback resend is answered with the same `QUEUED_ROLLBACK` fixture carrying `isRollback: false`, but the real route records `is_rollback = 1` for a `rollback:true` deployment (`deploy.go:236-241`) — the fixture's name says one thing, its field says the other. Nothing asserts on the field today (the tests check the request bodies and the panel state), so the bug risk is only that a later assertion copied from this fixture would pin a row the server never returns. | Set `isRollback: true` in the fixture (or give the rollback test its own row); optionally also fix the fixture's `status`/sequence coherence while there. |
| RR37-003 | Info | `internal/cli/cmd_deploy.go:210-220` | `schemaVersionText`'s `case string: return n` prints an arbitrary server-supplied string into the operator's stderr hint, so a lying/compromised server can steer text (including ANSI escapes) through fields nominally holding integers — the web side of the same feature deliberately gates to `typeof number` or `/^\d+$/` (`MigrationApproval.tsx:18-23`) and renders `unknown` otherwise. Same exposure class as the error messages the CLI already prints verbatim everywhere (including `printError`), hence Info, but the two halves of one feature disagree on how much to trust the same JSON field. | Make `schemaVersionText` refuse non-decimal strings (e.g. `case string: if regexp `^\d+$` return n; fall through to `"?"`), mirroring the web `versionText`. |

**Verdicts.** `2fb98c2` **accepted with RR37-001/003 owed**: the CLI flag, exit codes, `--json` pass-through
and hint conditions are as claimed and as tested; the console panel resends the frozen same-target request
with `approveMigration: true` (deploy and rollback shapes both pinned in a green 8/8 e2e), is busy-guarded,
never renders server text, keeps CSRF on the resend, and the approval is audited transactionally — only the
audit context's device is missing. `abb0792` **closed**: the no-target case is a pre-build exit-2 usage
error on both output modes. `5f1c011` **accepted with RR37-002** (fixture nit). `0f5d3f7` **closed**: the
stamp detection is provably correct against all three hosts' identical-ok/different-CONFLICT contract, the
probe degrades safe, both fallbacks are pinned on dbFakes, and the template mirror re-measured byte-clean
through the gate RR35-003 demanded; `e2e-preview 84/84` not re-run. `237837f` **closed**: every rule
re-verified at all three host sites; wording is the preview's (the comment says so). `8887a4c` **closed**:
the budget is explicit, bounded, race-clean, leak-free by probe and construction, and net/http's own
deadline discipline is mirrored rather than approximated; `05c4c45` **closed**: dumps run before teardown and
contain no secrets. `50b8e10` **accepted** (lint count not re-measured; sound at `minSdk = 26`). Docs
commits **accepted** on spot-check. No Critical or High found in the range.

## Checks run

- `flock …/go.lock go test -count=1 ./internal/cli/` → `ok github.com/dbirks/smush/internal/cli 2.856s`;
  `… ./scripts/livetls/` → `ok … 6.269s`; `go test -count=1 -race ./scripts/livetls/` → `ok … 7.944s`;
  `go vet ./internal/cli/ ./scripts/livetls/` → silent.
- `go test -count=1 -run 'TestMigrationApprovalRoute|TestCov4' ./internal/releases/` → `ok … 0.685s`
  (substrate of the in-range clients).
- `go test -count=1 -run 'TestTemplatesInSync|TestScriptsCheck' ./internal/scaffold/` → `ok … 0.238s`.
- `pnpm --filter ./web test` → 8 files / **53 tests passed**; `pnpm --filter ./web test:e2e` → **8 passed**
  (matches the commit's 8/8); `pnpm --filter @smush/testing test` → 10 files / 115 passed;
  `pnpm --filter ./examples/idea-inbox test` → 3 files / 23 passed.
- `pnpm --filter ./web typecheck`, `--filter ./examples/idea-inbox typecheck`, `--filter @smush/testing typecheck` → clean.
- `bash scripts/sync-templates.sh --check` → "templates and skills are in sync"; `cmp` of the five mirrored
  idea-inbox files (main.tsx, both tests, README, AGENTS) → identical.
- `bash scripts/actionlint.sh` → clean.
- `gitleaks dir <file> --no-banner` per file on the five new fixture-shaped files (e2e spec, panel unit test,
  CLI migration test, handshake test, idea-inbox main.test) → 0 leaks each.
- Go 1.27 `net/http` source read: `tlsHandshakeTimeout` `server.go:965-981`, interface-gated handshake
  `:1981-2015`, pre-read header arm `:2062-2063` (the commit's "~965" citation verified).
- Probe (`.work-rr37/livetls/`, deleted after): 7 s ClientHello stall inside a 15 s budget → handshake ok
  (old derived 5 s would sever); permanent stall → severed, server log line names the budget,
  goroutines `baseline=2 after=4`.
- Host sources read for Q2/Q3 (preview `providers/db.ts`, Android `AppCollections.kt`/`AppCollectionsSqlite.kt`,
  Apple `CapabilityBroker.swift`/`AppCollections.swift`, `protocol/capabilities/db.json`).
- Not run (claimed, not re-measured): Gradle `:app:lintDebug` count, `scripts/e2e-preview.sh`, any Apple
  toolchain or simulator lane, any physical device. No hardware, emulator or simulator result is claimed.
