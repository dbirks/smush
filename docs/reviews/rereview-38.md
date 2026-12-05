reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-05
HEAD reviewed = `ba7fb4c` (product commits `5a863f9`, `f6c87df`, `052a08d`, `cee2e4d`, `7638049`, `c942465`,
`825a46b`, `cd11d6b`, `b1411a3`, `ea0980f`, `eb8b8ae`)
commits under review = the range `5f1c011..ba7fb4c` (19 commits): the RR37 fix wave (`5a863f9`), the RR36
Go wave (`f6c87df`) and the RR36 TS/Swift wave (`eb8b8ae`), the RR35-004 driver-code classifier
(`052a08d`), the Android main-looper publish fix (`cee2e4d`) and its follow-on file split (`7638049`), the
pinned Android SDK bootstrap (`c942465`), the `where`-bounds pair (`825a46b` preview + `cd11d6b` fakes),
the Android version-catalog move and its license-audit correction (`b1411a3`, `ea0980f`), ADR-0037
(`38de1d7`) with the two research notes it rests on (`b81c195`, `b2b5114`), and the docs/bookkeeping
commits (`58bf702`, `a3ccfe9`, `ba7fb4c`) plus the two review files (`3eed225`, `8d0ed54`). rereview-36
(`aacd9c7..b8e275b`) and rereview-37 (`b8e275b..5f1c011`) are done and are not repeated here — their
findings are *verified as fixed*, and one premise of rereview-36 is corrected below.
`main` moved to `12f1a09` while this review ran; `git diff --stat ba7fb4c 12f1a09` is
`docs/RELEASE-CHECKLIST.md` only, so every reviewed path is byte-identical at the new tip and every
measurement below holds for both heads.

# Independent re-review 38

Scope: the nineteen commits since rereview-37's range. The brief's questions are answered as: Q1 — are
`5a863f9` (RR37-001..003) and `f6c87df` (RR36-001..004) truly closed, including a plant-driven re-probe of
the widened problem-code gate; Q2 — `052a08d`'s driver-code busy classifier (correctness, false
positives/negatives, any path where a real lock error is now `INTERNAL`); Q3 — `cee2e4d` + `7638049`
(publish ordering, inline-on-main, lost writes, the `resolvePendingAlert` race, whether the split was a
pure move, what it widened); Q4 — `c942465` (integrity of the pinned SDK bootstrap, workflow permissions);
Q5 — `825a46b`/`cd11d6b`/`237837f` against ADR-0037; Q6 — `eb8b8ae` (RR36-005/008/009/010); Q7 — the
version-catalog pair, the ADR/research notes and the docs commits, spot-checked.

Method: read every diff with its enclosing function, then measure. The gate was probed with eleven plants in
a throwaway 11 MB copy of `internal/`, `cmd/`, `protocol/`, `go.mod`, `go.sum` under `.work-rr38/gate/`
(running the real `TestProblemCode*` tests there, restoring each file and byte-`cmp`-verifying the restore
afterwards). The classifier was measured against a **real** contended SQLite transaction — two
`sql.Open("sqlite", … busy_timeout(0))` pools, one holding the write lock while the other attempts
`BEGIN IMMEDIATE` — for `errors.As`, `Code()`, `IsRetryableDBError`, `store.MapError` and `httpx.WriteError`
in one probe, plus the extended-code table read out of the pinned driver's own source
(`~/go/pkg/mod/modernc.org/sqlite@v1.64.0/lib/sqlite.go`). The `&0xff` masking invariant was checked
exhaustively over every `SQLITE_*` constant in that file (692 of them). The Android publish helper was
read against `MainActivity`'s wiring and the committed JVM test; the split was verified line-by-line
(removed lines re-found in the new files, added lines re-found in the parent). The `cmdline-tools` pin was
re-resolved against the live `repository2-3.xml` and the script's cache gate was probed with a planted
directory. CI verdicts were re-read with `gh run list`/`gh run view --log`. Everything the brief's run
list names was run (below). Scratch deleted; nothing in the shared tree outside this document was touched.
No Apple toolchain, emulator, simulator or physical device was run here — the Apple and Android claims are
CI evidence, and the one Android instrumented test is read, not executed.

## Q1 — `5a863f9` + `f6c87df`: RR37-001..003 closed, RR36-002..004 closed by probe, RR36-001 closed on content only

**RR37-001 (Low) — closed.** `internal/releases/deploy.go:218` now builds the details map as
`{device, from, to, reason, migrations}` and the same map is both the 409's `details` and the
`deployment.migration_approved` audit `Context`, so the device is named in both places the finding asked
about; `migration_approval_test.go:62-63` pins `p.Details["device"] == devWatch` and the new lines 68-81
scan the audit row's `context` column, re-parse it as JSON, assert `device` and assert the four earlier
keys survived. Re-run here green (`-run TestMigrationApprovalRoute` inside `./internal/releases/`). The
troubleshooting rows (both copies) now state the extra key and the audit consequence, which is what the
finding's "note it if the shape is quoted" clause asked for.

**RR37-003 (Info) — closed.** `schemaVersionText`
(`internal/cli/cmd_deploy.go:219-233`) now echoes a string only through `decimalOnly = ^\d+$` and returns
`"?"` otherwise, mirroring the web `versionText`. The two new tests are adversarial rather than
confirmatory: `TestSchemaVersionTextIsNumericOnly` feeds an ANSI payload and `nil/true/[]{}/map/""/"3\n"`,
and `TestDeployMigrationConflictRendersQuestionMarkForForeignVersions` drives the whole `runCLIExit` path
with a hostile 409 body and asserts both `strings.ContainsRune(errOut, 0x1b) == false` and that neither
`OWNED` nor `evil.example` reaches stderr, with exit 6 preserved. One residue worth recording for the next reader: the `json.Number` case is never reached
through the HTTP path, because the CLI decodes with a plain `json.NewDecoder(...).Decode(&envelope)`
(`cmd_deploy.go:402-407`, `client.go:179`) — no `UseNumber` — so a decoded number always arrives as
`float64`. That case is not dead code, though: `TestSchemaVersionTextIsNumericOnly` calls
`migrationSchemaVersions` directly with a `json.Number`, and the type is what any in-process caller (or a
future `UseNumber` decode) would hand it, so accepting it verbatim is sound. The added comment ("a decoded
JSON number, so already numeric") is accurate.

**RR37-002 (Info) — closed.** `web/e2e/migration-approval.spec.ts` replaced the single `QUEUED_ROLLBACK`
constant with `queuedDeployment(rollback: boolean)`, derived from the *request* the stub is answering
(`body.rollback === true`), records every 201 row in `queuedRows`, and both resend tests now assert the
row they were answered with (`isRollback:false` for the deploy case, `isRollback:true` +
`sequence: DEPLOYED.sequence + 1` for the rollback case). That is the fix the finding asked for plus the
assertion that would have caught it. The spec itself could not be re-run here (no web e2e in this brief's
run list); CI did run it — `gh run view --log 47480145462` shows the `migration-approval` panel screenshot
path and `8 passed (7.7s)` in `make verify`'s e2e step at `5f1c011`.

**RR36-001 (Low) — content closed, class still ungated, and one prior-review premise is false.**
`api/openapi.json` gained `approveMigration` on `DeploymentCreateRequest` (`type: boolean`, `default:
false`, with the 409 branch named in the description; `grep -c approveMigration api/openapi.json` is now 3),
the deployments 409 now points at a purpose-built `components/responses/MigrationApprovalConflict` whose
description enumerates `device, from, to, reason, migrations{fromSchemaVersion,toSchemaVersion}` and the
resend remedy, and it `$ref`s `#/components/schemas/Error`, which is what `checkResponses`
(`internal/api/openapi_test.go:863-901`) requires of an error response. Both sentences of that description
were checked against the code: `deploy.go:218` really does carry those five keys, and the claim that "a
CONFLICT without that reason on this route (an archived app) carries no details" matches
`deploy.go:116` (a bare `Errorf`, no `Details`). `./internal/api/` is green here (`ok 75.9s`).
But `f6c87df` implemented only the first half of the finding, and the second half's premise does not
exist: rereview-36's suggested fix was to "extend the existing reflection helper to the `*Request`
schemas", and there is no reflection helper — `grep -rn TestOpenAPIStructFieldsExistInSchemas .` hits only
rereview-36's own text, `grep -rln reflect internal/api/*_test.go` finds only two wire tests, and no test
in `internal/api` compares any schema property set to any Go type (the handler decodes an *anonymous*
struct at `deploy_routes.go:61-67`, so `DeploymentCreateRequest` has no Go counterpart to reflect on).
The spec is hand-maintained and the drift that RR36-001 was about can therefore recur silently: filed as
**RR38-005**, Info, with a cheap pin.

**RR36-002 (Info) — closed, seven plants.** The widened gate was probed, not read. In the copy:

| injected | result |
|---|---|
| `&httpx.Problem{"NOT_IN_PROTOCOL", "plant", false, nil}` (unkeyed; `Problem`'s field 0 *is* `Code`, verified at `httpx.go:40-45`) | **FAIL** — `Problem.Code (unkeyed literal) = "NOT_IN_PROTOCOL"` |
| `httpx.Errorf("INVENTED_FROM_CMD", …)` in `cmd/smush/main.go` | **FAIL** (the walk now covers `cmd/`) |
| `p.Code = "INVENTED_ASSIGN"` in `internal/releases/deploy.go` | **FAIL** — `Problem.Code assignment` |
| `&httpx.Problem{"NOT_IN_PROTOCOL_CMD", …}` in `cmd/` | **FAIL** |
| `t.Code = "SOME_NON_PROTOCOL_STRING"` on an unrelated struct | **FAIL** — the documented false-positive class; the header comment now says so and says how to fix it (rename the field). Measured support for "the tree has no other such field": the only non-test `.Code = ` write in `internal/`+`cmd/` is `internal/jobs/worker.go:363: p.Code = httpx.CodeInternal`, a constant |
| `&httpx.Problem{"CONFLICT", …}` (valid code, unkeyed) | PASS (correct — the gate checks vocabulary, not keying) |
| `code := "NOT_IN_PROTOCOL"; &httpx.Problem{Code: code}` | PASS — still literal-only, and the header comment now lists that limit by name (`internal/build/project.go`'s `code string` parameter, `jobs/worker.go`'s forwarded `.Code`) |

`checked == 0` still fails, the `cmd/` walk tolerates an absent directory while `internal/` does not, and
`scripts/` is excluded with a stated reason; that reason is currently true — `grep -rn "httpx\." scripts/
--include="*.go"` is empty, so nothing outside the walk emits a Problem.

**RR36-003 (Low) — closed, four plants.** New `TestProblemCodeVocabularyIsPromoted` parses the same
`Code*` constants and requires set equality with `protocol/schemas/error.v1.json`'s code enum plus a
`Status()` match against a pinned 14-row table. Measured: adding `const CodeProbe =
"PROBE_NOT_IN_PROTOCOL"` → FAIL; re-naming a constant's value so `CANCELLED` loses its constant → FAIL
*three ways* (constant not in enum, enum code has no constant, no pinned status expectation); deleting the
`Status` case for `CodeCancelled` → FAIL with `Status("CANCELLED") = 500, want 499`; adding a code to the
enum → FAIL (missing constant + missing pin). Combined with
`packages/protocol/test/schema-keywords.test.ts:195` (enum ↔ `ERROR_CODES`), the promotion chain
Go-constants ↔ `error.v1.json` ↔ `ERROR_CODES` ↔ `Status()` is now pinned at every link. The pinned table
is a hand-copied duplicate of `Status()` — that is precisely what makes it a gate rather than a tautology,
but it does mean a deliberate remap must be edited in two places, which the header comment says.

**RR36-004 (Info) — closed.** Both `dbErr` kdocs (`internal/vault/vault.go:121-129`,
`internal/connections/registry.go:314-322`) now say what happens (`IsRetryableDBError` sees the lock case;
`store.MapError` runs only inside `internal/store`, which neither package imports; everything else answers
500 `INTERNAL`) — the two sentences rereview-36 called false are gone, and the replacement is true as
measured in Q2. Its other ask (a test surface for the busy verdict in `internal/connections`) is not
delivered: `renderedCode` (`broker_test.go:36-54`) does parse `{"error":{"code":…}}` now, but still
`t.Fatalf`s on any status other than 500 by design, so injecting a busy error there would fail for the
wrong reason — recorded, not escalated, since the classifier itself is now covered where it lives. Nit
while here: the re-worded sentence "the non-retryable INTERNAL an inline `Errorf(CodeInternal, …)` fixes it
to" is ungrammatical in both copies ("fixes the verdict to" was meant).

## Q2 — `052a08d` RR35-004: the classifier reads the driver, the narrowed fallback costs what it says it costs, and a real lock error was measured end to end

The three questions were: is it correct, what does it now miss, and did the narrowing create a path where
a genuinely busy database answers `INTERNAL`.

**Correctness, measured with a real lock.** Two pools on one temp file, `busy_timeout(0)`, one connection
holding a write transaction: `b.Exec("BEGIN IMMEDIATE")` fails with `err.Error() ==
"database is locked (5) (SQLITE_BUSY)"`, type `*sqlite.Error`; `errors.As` into `interface{ error; Code()
int }` succeeds and reports `Code() == 5`; `httpx.IsRetryableDBError` → `true`; `store.MapError` →
`UNAVAILABLE: database is busy; retry`; `httpx.WriteError` on `fmt.Errorf("vault: set: %w", err)` → **503**
`{"code":"UNAVAILABLE","message":"database is busy; retry","retryable":true}` with the driver text in the
log line only. The fallback text is also *shaped* for the new anchor: the message ends with the phrase plus
the `(5) (SQLITE_BUSY)` decoration, and `restIsDriverCodeTail` accepts exactly that.

**The `&0xff` masking is sound, checked over the whole constant namespace.** The comment claims every
extended code keeps its class in the low byte and cites 261/517/773/262/518; all six numbers match
`lib/sqlite.go` of the pinned `v1.64.0` exactly. Enumerating all 692 `const SQLITE_* = <int>` lines in that
file and keeping those whose value `% 256` is 5 or 6 yields only BUSY(5), BUSY_RECOVERY(261),
BUSY_SNAPSHOT(517), BUSY_TIMEOUT(773), LOCKED(6), LOCKED_SHAREDCACHE(262), LOCKED_VTAB(518) — plus entries
from unrelated namespaces that can never be a result code (`SQLITE_CONFIG_*`, `SQLITE_LIMIT_*`,
`SQLITE_STATUS_*`, `SQLITE_NULL`, …). Nothing that `Code()` can return masquerades as contention, and the
package's own test rejects the near-misses it lists (`266`, `275`, `19`, `14`).

**False positives, measured.** `package escapes project: /tmp/x/database is locked` → `true` (a bare `%s`
path ending in the phrase), while `files: remove "/data/x/database is locked"` → `false` (the closing quote
breaks the tail anchor) and the two rereview-35 texts → `false`. So the residual prose risk is narrower
than the old substring test by exactly one factor: the message must *end* with a driver phrase, which rules
out `%q`-style sites and every wrapper that appends context after the cause. On the server side, no route
returns a raw `internal/build` error (build runs in the CLI and in `scripts/testserver`), so the reachable
set is thin. The `sqliteCoder` seam is also collision-free as claimed: the only first-party `Code() int` in
the tree is the test's own lookalike (`rr35_004_test.go:26`), and the only driver in `go.mod` that can be
in the chain is `modernc.org/sqlite`.

**False negatives — where a real busy error is now `INTERNAL`.** Three, and only three:
1. A site that discards the cause with `httpx.Errorf(httpx.CodeInternal, "…: %v", err)` before
   `WriteError` sees it — e.g. `internal/vault/vault.go:271` (rotation) and `internal/pairing/qr.go:124`.
   `WriteError` finds a `*Problem` first (`httpx.go:423-425`) and never consults the classifier for one,
   so those answer `INTERNAL` — identically before and after this commit, and the new `dbErr` kdoc says so
   out loud for the two packages it covers.
2. A busy cause interpolated *mid-sentence* with `%v` (no `Unwrap`): measured
   `while storing secret: database is locked: retry limit` → `false`. The kdoc states this trade-off
   explicitly ("a lock error stored in some other shape … is now missed, and the cost of missing it is one
   INTERNAL"), and `linkHasBusyText` rescues the normal `%w` case, including `errors.Join` frames and
   wrappers that append after the cause — both measured.
3. The job-failure surface: `internal/jobs/worker.go:359-367` `toProblem` builds
   `&httpx.Problem{Code: CodeInternal, Message: err.Error(), Retryable: true}` for any non-Problem handler
   error, so a lock error raised inside a `jobs.Handler` is recorded `INTERNAL` (with `retryable:true`,
   which no other `INTERNAL` in this repo claims) while the identical error on a route answers `UNAVAILABLE`.
   `internal/jobs` never calls `store.MapError`, and nothing in the repo registers a `Handler` today
   (`Runner.handlers` has no first-party writer), so this is latent and out of this range's diff — recorded
   as an observation, not a finding, because the commit's "one classifier for the whole repo" claim is about
   `MapError`/`WriteError`, both of which it does unify.
   Also consistent: `store.isBusy` (`store/errors.go:144-160`) stays deliberately narrower than the shared
   classifier so the retry loops do not start waiting on the `SQLITE_LOCKED` class — documented at the site,
   and the asymmetry is the safe direction (retry less, still answer 503).

`store.MapError`'s lock branch now delegates (`errors.go:89-92`), which changes one verdict that used to be
wrong: `database table is locked` (the `SQLITE_LOCKED` spelling `MapError`'s old text test did not cover)
is now `UNAVAILABLE` rather than falling through to `INTERNAL`, and any busy error whose *text* was altered
upstream is still caught by code. `./internal/store/` and the package's new `rr35_004_test.go` are green, as
is `./internal/httpx/` (0.07s) and `-race` was not re-run (see Checks).

## Q3 — `cee2e4d` + `7638049`: publish is main-only and FIFO for one thread, but deferring the write opens an orphan-overlay window; the split is a move, with one widening worth reversing

**What is right.** `publishHostUiState(write, onMainThread, post)` is the whole policy: inline when the
caller *is* the main thread, otherwise handed to `Handler.post` (FIFO, never blocking, so a
`BridgeDispatcher` worker stays free and one thread's writes keep their order). The three JVM cases measure
exactly those three claims with a faked looper, and `publishMain` is a two-line adapter over it
(`AndroidHostUI.kt:127-134` post-split; the call sites are `:145,158,167,178,189,209,223,311,314,332,347`). Every previously raw write site in the diff now goes through it, including
the three-batch write in `onDestroy` and the `scheduler`-driven toast expiry, which compares `_toastState`
by *id* inside the published closure — the right way to make a deferred clear idempotent. The cause is not
papered over: `waitUntil` in the instrumented test now chains the surfaced exception as the `cause`
(`HostUiInstrumentedTest.kt:271-282`) instead of folding it into a "did not happen within 5000 ms" string,
which is what made run `47480145438` misleading (that run is real and red in `gh run list` at `5f1c011`,
Android only — every other lane at that head is green).

**The race that the deferral creates (RR38-001, Low).** `showAlert` mutates the slot *before* publishing
the state: `pendingAlert.getAndSet(PendingAlert(id, …))?.deferred?.complete(null)` (`AndroidHostUI.kt:331`)
then `publishMain { _alertState.value = HostAlertState(id, …) }`. Before this commit the second half was
synchronous on the worker, so the visible state and the slot were ordered by the worker's own program flow;
now the state write lands one looper turn later, and `MainActivity`'s `onClick`/`onDismissRequest`
(`MainActivity.kt:394,401`) run `resolvePendingAlert` **inline** on the main thread. An alert-button tap
that lands inside that window takes the *new* `PendingAlert` out of the slot (`getAndSet(null)`), completes
the new call's deferred with the tap index (the app gets an answer for a dialog it never saw), clears the
state inline, and then the still-queued post re-publishes the alert with nothing pending — so
`resolvePendingAlert` returns at its first line forever after and the dialog's buttons are dead. The same
interleaving before the change ended with the dialog *gone*, which the app's completed deferred matches.
Same shape at `record`'s `pendingRecording.getAndSet(pending)` → `publishMain { _recordingState.value = … }`
(`AndroidHostUiRecording.kt:63-64`). Not executed here (JVM tests only, no emulator); read from the two files, and the window is a
few milliseconds wide, hence Low rather than Medium. The fix is small and keeps the invariant: re-check the
slot *inside* the closure (`if (pendingAlert.get()?.id != id) return@publishMain`), or move the slot
mutation into the same posted block so both halves happen on one thread.

**Was the split a pure move (7638049)? Yes, mechanically.** Line-by-line over the diff: of the 453 removed
lines from `AndroidHostUI.kt`, all but 43 re-appear verbatim in the new tree, and every one of those 43 is a
`private`→`internal` keyword, an `override fun` turned into a one-line delegating
`internal suspend fun AndroidHostUI.navigateOnStack(...)`-style declaration, or a companion-member reference
given its now-required `AndroidHostUI.` qualifier; reversing the test, all 78 added lines that have no
counterpart in the parent file are split-header comments, those same qualifiers/keywords, or the three
delegating overrides. `alarmPlan` moved unchanged. Bodies are unchanged in substance; "verbatim" in the
commit message is true up to the qualification Kotlin forces once the code leaves the class body. File
sizes are now 491/69/130/111/154/39 — under the repo's ~600-line guideline, which was the point.

**What was widened (RR38-003, Info).** Extraction needs the extensions to see the state, so 17 members went
`private` → `internal`; the class is already `internal`, so nothing escaped the module. The one worth
undoing is that the two **backing** `MutableStateFlow`s (`_recordingState`, `_activeNavigationRoute`) are
now internal and writable by any code in `app` — including the two flows whose writes `cee2e4d` had just
restricted to the main thread. (`_toastState`/`_alertState` stayed private and are reached only through
`publishMain`, which is the pattern the other two should follow.) Cheap tightening: expose them internally
as read-only `StateFlow` and give the extracted files an internal `publishMain`-based setter, or move those
two assignments into member functions like `toast`/`alert` already are.

**Emulator verification.** The commit claims the emulator lane verifies, and `docs/research/android-hostui-alert-flake.md`
is honest that one green run proves little for a sparse flake. Measured CI state: Android is **green** at
`052a08d` (`47483920572`), at `ea0980f` (`47481005661`), at `b2b5114` (`47484975635`) and at `eb8b8ae`
(`47485883861`), i.e. four heads containing `cee2e4d`; there is still no *instrumented* re-run at the
commit itself (Android's path filter and `cancel-in-progress` skipped `cee2e4d`/`7638049`). `:app:test` is
in that lane, so the new JVM publish test has run in CI; `HostUiInstrumentedTest` has not (no emulator run
was executed here, and none is claimed).

## Q4 — `c942465`: the pins are right and nothing executes before they pass; the cache-hit gate is self-attested (RR38-002, Low)

**Pins re-resolved, not trusted.** Live `https://dl.google.com/android/repository/repository2-3.xml` (440 KB
fetched) for `<remotePackage path="cmdline-tools;24.0">`, linux archive: `size 172115615`,
`checksum type="sha1" 004febf4fc1c08a429c3a8bb9811ce5b48c69652`, `url
commandlinetools-linux-17093898_latest.zip`, `channelRef channel-0` with no `<preview>` — every field equal
to the script's constants, and 24.0 is the newest non-preview `cmdline-tools` entry in the file (23.0 next),
so "what `latest` serves today" is accurately stated. The sha256 could not be re-derived here: that needs
the full 172 MB download on a 95 %-full disk, so it is recorded as the worker's own `sha256sum`, cross-
checked only for internal consistency (the header explains that the metadata publishes size+sha1 and
nothing else, and gives the re-pin recipe).

**Order and atomicity, read and probed.** `bash -n` clean. Download → size → sha1 → sha256 → extract →
`chmod 0755 bin/*` → marker → `mv` to `…/.24.0.part.$$` → guarded `rm -rf -- "$DEST"` (the `case` pattern
makes the exact versioned path the only removable target) → `mv` into place. The image's `cmdline-tools/
latest` is never invoked, the pinned binary is only ever executed *after* `install_is_pinned` accepts it, a
missing `ANDROID_HOME`, a relative one and a non-Linux host all exit 1 before any network access
(probed: `set ANDROID_HOME …` → `exit=1` with the expected message). Failure anywhere deletes `$tmp` via
the `EXIT` trap. `sdkmanager`'s exit status becomes the script's (`exec`), so the CI step still fails on a
package-install error. Both Android jobs call it, and no workflow runs `sdkmanager` any more (`grep
sdkmanager .github/workflows/*.yml` → only these two comment lines). `.github/workflows/android.yml`
keeps top-level `permissions: contents: read` and adds no job-level widening, so the minimal-permission
invariant rereview-36 verified in `f196cb4` is intact; the new step needs only egress, which workflows
already have.

**The gap.** `install_is_pinned` trusts three *self-reported* facts: a marker file whose content is just
the pinned sha256+url string, `Pkg.Revision=24.0` in `source.properties`, and an executable
`bin/sdkmanager`. I planted exactly those three artefacts in `.work-rr38/fake-sdk` (no download) and the
script printed the planted path for the no-argument form and then **executed the planted script** for the
package form (`planted`, `exit=0`). The header's claim — "a cache hit can only ever mean bytes we already
hashed" — is therefore about intent, not enforcement, and the convention the header cites
(`scripts/fetch-quickjs.sh`) is stronger: it keeps a per-file digest manifest *outside* the writable cache
directory (`engines/quickjs/files.sha256`, RR14-002) and re-hashes the tree on a hit. Consequence on CI:
none (`$ANDROID_HOME` is runner-owned and rebuilt per job); on a developer workstation the pinned-bootstrap
story is only as good as the directory. Fix: same shape as quickjs — commit a digest of the extracted tree
(or at minimum `bin/sdkmanager` + `source.properties`) and compare it on the cache path; or treat any
pre-existing `$DEST` as untrusted and always reinstall (the cost is one 172 MB download per cold job).

## Q5 — `825a46b` + `cd11d6b` (+`237837f`) against ADR-0037: faithful to each other, faithful to the research, and behind the ADR in ways the ADR itself schedules (RR38-007, Info)

`38de1d7` was accepted *after* both code commits, so the brief's rule applies: divergences are follow-ups
unless they contradict the ADR text. Measured at `ba7fb4c` (not in the dirty shared tree, where another
worker is mid-implementation — see NOTES):

* **Shape rules agree.** The fake's `checkWhere` (`packages/testing/src/db.ts:230-288`) and the preview's
  `parseWhere` (`packages/preview/src/providers/db.ts:385-423`) enforce the same eight rules in the same
  order with the same wording, and both read their clause bound from the registry row (32 as fallback). The `in`-must-be-array refusal precedes every use of
  `value as unknown[]`, so the new casts cannot throw. Both treat an undeclared-but-primary key as a text
  column, citing `AppCollectionsSqlite.kt:75-82` and `AppCollections.swift:786`. I re-checked the nine
  `packages/preview/src/providers/db.ts:NNN` citations in the fake's doc comment against the file *at the
  range head*: 379/381/386/391/393/394/396/399/401 and the bounds block at 405-421 are all correct there
  (`git show ba7fb4c:… | grep -n`), which is the discipline RR36-010 asked for — they are already wrong in
  the in-flight tree, where the ADR worker's edits moved `parseWhere` to 470, and that is the argument for
  citing rule text rather than numbers.
* **The bounds are the *intersection*, and ADR-0037 rule 3 is wider.** `825a46b` refuses an over-full `in`
  list, an over-long `prefix` on any type, and an over-long string on a `string`/`datetime` field (items
  included). The ADR requires every `where` value to carry the full `jsonValue` bounds — strings ≤ 262 144
  whatever the column, arrays ≤ 1024, objects ≤ 1024 properties, keys ≤ 256 characters, **depth ≤ 32** — so
  a 300 000-char string compared against an `integer` field and a 40-level `json` clause, both accepted here,
  must become `INVALID_ARGUMENT`. `docs/research/db-host-divergence-2026-12-05.md:64` says exactly this
  about the same code ("preview mirrors the intersection by design"), so the commits are honest and the ADR
  is the newer authority; the convergence commit is in the tree right now. Not a defect.
* **One ADR sentence does not survive the behaviour the range documents.** Rule 2 says a type-mismatched
  `where` value "is not an error and **never matches**", but `825a46b`'s own comment (and the fake's,
  `db.ts:222-227`) records the measured hosts as "`= `/ordering match nothing, **`!=` matches everything**,
  including NULL fields" — under `!=` a mismatched value matches *every* row. Whichever way the convergence
  lands, the vector file should pin the per-op truth: either the ADR sentence needs the `!=` case spelled
  out, or all three hosts and the fake need the row-dropping reading. Filed as **RR38-007**, together with the
  bounds follow-up in (i).
* `237837f` (`orderBy`) is unchanged in this range beyond rereview-37's verdict — `cd11d6b`/`825a46b` touch
  `checkWhere`/`matchesWhere` only, so nothing reopened it.
* ADR-0037's own deliverables are consistent: `Consequences` promises registry-description-only edits plus
  one byte-identical `db-value-vectors.json` in three places with a Go copy-guard test, and the in-flight
  tree already shows `protocol/fixtures/db-value-vectors.json` and `DbValueContractTest.kt`. No `maxDepth`
  keyword appears in the committed schema (the ADR says "a `maxDepth`-style note", descriptions-only), which
  matches its own constraint.

## Q6 — `eb8b8ae` RR36-005/008/009/010: three closed, one partially (deferred honestly), plus a wording divergence and a residual preview gap

**RR36-008 (Info) — closed on both hosts' terms, data-driven.**
`packages/preview/src/providers/capabilities.ts` now imports `protocol/target-gaps.json` with a vite `?raw`
import (the same mechanism `web/src/pages/Sdk.tsx:2` uses — verified), parses it defensively
(`parseTargetGaps` returns `{}` on anything malformed) and answers the shared `unsupportedRow(online)` —
extracted verbatim from the pre-existing `!meta` branch, so the two `supported:false` answers in this file
cannot drift. `gappedForProfile` requires **both host families** to have recorded the gap (`preview` alone
is authoritative on its own; one Apple-only gap must not dim the preview), which is the right reading of
"recorded rather than hidden". The method-id/`NOT_FOUND`/`INVALID_ARGUMENT` precedence from RR35-002 is
untouched (pinned in the new file's last case), `capabilities.describe` is untouched, and the provider is
still *callable* (see RR38-006). Measured rather than read: the new suite's 10 cases ran in
`pnpm --filter @smush/preview test` → **190/190** in a clean worktree, `vite build` succeeds, and the built
bundle really contains the gap text (`grep -c native-ai-models packages/preview/dist/assets/index-*.js` → 3),
so the file ships rather than being fetched at runtime. `docs/sdk/devices.md` (in `ba7fb4c`) states the
resulting asymmetry plainly.

**RR36-009 (Info) — closed, with one wording divergence (RR38-004).** The fakes now mirror
`packages/preview/src/providers/log.ts`'s `validateJsonValue` — I diffed the two clause by clause (same four
limits, same `seen` add/delete discipline, same `%r.slice(0, 32)` key message, same prototype test under a
different function name) — and answer `INVALID_ARGUMENT` instead of letting a bare `TypeError` escape, plus
a defensive `catch` around the `JSON.stringify` for a throwing getter or a `toJSON` that manufactures a
cycle; `fail(...)` in `packages/testing/src/registry.ts:59` is declared `: never`, so the statement form
does throw. `DEFAULT_LOG_RING` went 1000 → 500 to equal the preview host, with `maxLines: 200` documented
and tested for the Apple bound. The 7 new cases cover all four levels, nested cycles, `BigInt`, functions,
`Date`, non-finite numbers, the ring trim, and — the point of the finding — that the mock host reports
`INVALID_ARGUMENT`, not `INTERNAL`.
The divergence: the fake's message is `` `log.${level}: ${payload}` `` and `log-fakes.test.ts:20,29,41`
justifies the prefix with "the preview provider prefixes the method id". Measured against the built
provider (`dist/providers/log.js`, handler called with a cyclic `data`): the answer is
`{"code":"INVALID_ARGUMENT","message":"data.self contains a circular reference"}` — the provider does
**not** prefix that message (only `rejectUnexpectedKeys` and the `${methodId} data exceeds …` QUOTA line
carry the method id). The code is right (correct code, correct payload, correct ring) and the visible effect
is a cosmetic prefix, so Info: either drop `` `log.${level}: ` `` or say that the prefix is this package's
house style (`checkLimit`, the storage fakes) rather than the preview's.

**RR36-005 (Info) — closed as far as the code allows; the retry flags are the deferred half.**
`LiveTLSTests.swift` cannot read the recorded trust error — checked: `takeTrustError(for:)` is on
`APIClientState` (`APIClient.swift:770`) and `APIClient.state` is private, and `performRequest` drains it at
`:1552` — so instead of pretending to distinguish, the commit (a) caps the loop by
`warmUpBudget - warmUpRequestTimeout` (`Duration` arithmetic, clamped with `Swift.max(Duration.zero, …)`),
which is the wall-clock cap the finding asked for, and (b) when the last error was `-1200` specifically,
says so, says it may be a pin/trust rejection, and prints `client.pinnedServerSPKI(for:)`. That call
compiles: `public func pinnedServerSPKI(for:)` exists at `APIClient.swift:1086`. The commit's own message
flagged the file as uncompiled, and CI discharged it — at `eb8b8ae` the macOS core lane
(`47485883778`) shows `[44/69] Compiling SmushCoreTests LiveTLSTests.swift` and 8 passing
`LiveTLSTests test…` case lines, `Executed 233 tests, with 2 tests skipped and 0 failures`; the Simulator
lane for that head was still `in_progress` at read time. Two small things to note: if anyone ever sets
`warmUpBudget ≤ warmUpRequestTimeout` the clamp makes the loop run **zero** times and fail with
"made 0 attempt(s)", which is a confusing message for a configuration mistake — a `precondition` or an
assert in the test would be kinder; and RR36-010's other ask (drop `-retry-tests-on-failure
-test-iterations 2` now that `8887a4c` fixed the cause) is *explicitly deferred*, at
`docs/research/watchos-livetls-flake.md:179` and follow-up 4 at `:239`, so the flag can still mask a
recurrence while the note says so in words.

**RR36-010 (Info) — closed for (a) and (c), deferred for (b).** (a): the note now quotes the assertion and
the case name (`testCrossOriginHostRedirectRefused`) and states at `:25` that the `LiveTLSTests.swift:185`
in the original log "is **not a stable pointer** (RR36-010)"; (c): the warm-up's presence in the dumped
harness log is documented; (b): see the previous paragraph.

## Q7 — spot-checks: `b1411a3`/`ea0980f` (catalog + audit), the two research notes, the docs commits

`b1411a3` is verbatim as claimed, checked coordinate by coordinate: `activity-compose:1.13.0` ←
`version.ref = "activity"`, `kotlinx-serialization-json:1.13.0` ← `serialization`, `okhttp`/`mockwebserver`/
`okhttp-tls` all ← `okhttp = "5.5.1"`, `tink` ← `1.24.0`, `junit` ← a new `junit = "4.13.2"`, and the four
BOM-managed artifacts stay versionless (`material3`, `material-icons-core`, `ui-test-junit4`,
`ui-test-manifest`). `:app:testDebugUnitTest` in a clean worktree at the tip: **154 tests, 0 failures**,
`BUILD SUCCESSFUL`, which also means the dependency substitution resolves. The "debugRuntimeClasspath
identical" claim was not re-resolved (it would need a second checkout at the parent and a network-less
resolution of both); the version-catalog equivalence above is what I could verify, and the Android lane's
green runs are the compile-side evidence.
`ea0980f` is the right fix for the blocker `b1411a3` hit: `parseGradleBuild` now maps
`platform(libs.…)` to scope `bom` (`license-audit-native.mjs:143`), matching what it already did for the
literal form at `:125`, so the two Compose BOMs could move into the catalog and the misleading
"keep these inline" comment was deleted in the same commit. `node scripts/test-license-audit.mjs` → **11
tests, 11 pass** including the new "Android coordinates must be mapped, at the mapped version, with the
mapped scope" case, and `node scripts/license-audit.mjs` → `license audit: clean` here;
`git diff --stat 5f1c011..ba7fb4c -- THIRD-PARTY.md scripts/license-map-native.json` is empty, so
`THIRD-PARTY.md` really is unchanged across the pair.

`b2b5114` (toolchain research) is self-consistent with `c942465` (its recommendation 9 is what landed) and
its "CI `cmdline-tools/latest` floats" claim is exactly what the workflow used before; `b81c195` is the
basis for ADR-0037 and cites per-host line numbers for every divergence it lists (the two rows I checked
against the current sources hold). `a3ccfe9`'s load-bearing claim — that the approval panel *has* run in CI
at `5f1c011` — re-read in the run log (`8 passed (7.7s)`, `migration-approval-panel.png`) and the STATUS
paragraph it corrects now says so; `58bf702`'s RR37 disposition text names the two new CLI tests and the
`device` audit key, both of which exist and pass; `50b8e10` is outside this range (rereview-37 Q5 covers
it) and appears here only in `a3ccfe9`'s prose, correctly as a prior-range commit.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR38-001 | Low | `clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt:331-336` (`showAlert`: slot swap then `publishMain`), `clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUiRecording.kt:63-64` (`record`, same shape), `AndroidHostUI.kt:187-192` (`resolvePendingAlert`, inline on main), `MainActivity.kt:394,401` | Deferring the visible write to the next looper turn separates it from the `pendingAlert.getAndSet` that precedes it, and the dismiss path runs **inline** on the main thread. A tap that lands between the slot swap and the posted publish takes the *new* `PendingAlert` out of the slot, completes the new call's deferred with that index, clears the state, and is then overwritten by the queued publish — leaving an `AlertDialog` on screen with no pending slot, so every later tap returns at `resolvePendingAlert`'s first line: a modal the user cannot dismiss and an app that already got its answer. Before `cee2e4d` the same interleaving ended with the dialog gone, which matched the completed deferred, so the failure mode is new even though the single-slot design is older. Read from the code; not executed (no emulator here), and the window is one looper turn. | Re-check the slot inside the published closure — `publishMain { if (pendingAlert.get()?.id == id) { _alertState.value = HostAlertState(...) } }` (and the same for `pendingRecording`/`_recordingState`) — or move the `getAndSet` into the same posted block so slot and state change on one thread. Either keeps main-only publication and closes the window. A JVM case can pin it: call `showAlert` from a fake worker, run `resolvePendingAlert` on the fake main thread before draining, drain, and assert the state is null. |
| RR38-002 | Low | `scripts/install-android-sdk.sh:132-141` (`install_is_pinned`), header claim at `:12-16` | The cache-hit gate trusts three self-reported artefacts — `.smush-sha256` (content is just the pinned sha256+url string), `source.properties` `Pkg.Revision=24.0`, and an executable `bin/sdkmanager`. Probed, no download needed: a planted directory containing exactly those three files makes the script print the planted path (no-arg form) and **execute the planted `sdkmanager`** with the caller's package list (exit 0). So the header's "a cache hit can only ever mean bytes we already hashed" is intent, not enforcement, and the convention the header cites is stronger: `scripts/fetch-quickjs.sh` keeps its per-file digest manifest *outside* the writable cache (`engines/quickjs/files.sha256`, RR14-002) and re-verifies on a hit. Harmless on CI (runner-owned `$ANDROID_HOME`, fresh job), real weakening of the supply-chain story on a workstation where the pinned-bootstrap claim now rests on directory permissions. | Mirror the quickjs pattern: commit a digest of the extracted tree (or, minimally, `bin/sdkmanager` + `source.properties`) under `scripts/` or `clients/android/`, write it into `$DEST` on install, and require it on the cache path; or treat any pre-existing `$DEST` as untrusted and always reinstall. Either way, re-word the header to state what a marker proves. |
| RR38-003 | Info | `clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt:106-107` (`_recordingState`, `_activeNavigationRoute`, now `internal val MutableStateFlow`) | The split needed cross-file visibility, so 17 members went `private` → `internal`; the class is `internal`, so nothing escaped the module. But two of them are the *backing* mutable flows of the exact state `cee2e4d` restricted to the main thread, and any future code in the `app` module can now write them directly, bypassing `publishMain` and reintroducing the crash this pair of commits fixed. `_toastState`/`_alertState` stayed private and are reached only through `publishMain` — the pattern the other two should follow. | Keep them `private` and expose `internal val recordingState: StateFlow<HostRecordingState?>` (read-only, as now) plus an `internal fun publishRecordingState(v: …)` member that wraps `publishMain`; the extracted `AndroidHostUiRecording.kt` then has nothing to write directly. Alternatively move the four assignments in that file into member functions, like `toast`/`alert` already are. |
| RR38-004 | Info | `packages/testing/src/fakes.ts:570-580`, `packages/testing/test/log-fakes.test.ts:20,29,33-43,118-137` | The `log.*` fake answers `` log.<level>: <payload> `` and the test comment justifies the prefix as "the preview provider prefixes the method id". Measured against the built provider with the same cyclic input: `{"code":"INVALID_ARGUMENT","message":"data.self contains a circular reference"}` — no method id (`log.ts:134-137` passes `dataErr` through; only `rejectUnexpectedKeys` and the `${methodId} data exceeds …` QUOTA line carry it). The fix is right where RR36-009 mattered (code, payload, ring bound, never a bare `TypeError`), so this is a claim defect plus a cosmetic wording difference between a fake and the platform it impersonates, in a family the repo has already ruled on (`RR36-007`'s "with the hosts' messages"). | Drop the `` `log.${level}: ` `` prefix so the two agree byte for byte, or state the truth in both comments: the payload is the preview's, the prefix is this package's house style (`checkLimit`, the storage fakes). Either way the assertion can stay as is. |
| RR38-005 | Info | `api/openapi.json` (`DeploymentCreateRequest`, `responses.MigrationApprovalConflict`) with `internal/api/openapi_test.go:105-207,863-901` and `internal/releases/deploy_routes.go:61-67` | RR36-001's content is fixed, its class is not gated, and one premise of the earlier review is wrong: there is no reflection helper to extend. No test in `internal/api` compares a schema's property set to a Go type (`grep -rln reflect internal/api/*_test.go` → only two wire tests; `TestOpenAPIStructFieldsExistInSchemas`, cited by rereview-36 as proof that *response* fields are pinned, exists nowhere in the repo), and `DeploymentCreateRequest` has no Go counterpart at all — the handler decodes an anonymous struct. The route-drift gate checks METHOD+path, annotations and `$ref` shape, so a future edit that deletes `approveMigration` or the `MigrationApprovalConflict` 409 would pass every gate while re-opening exactly the RR36-001 symptom the same file documented. | Cheapest real pin, no new machinery: a test in `internal/releases` that reads `api/openapi.json`, asserts `components.schemas.DeploymentCreateRequest.properties` equals the key set of the struct literal it decodes (`deviceId, generation, rollback, confirm, approveMigration`) and asserts `paths["/apps/{id}/deployments"].post.responses["409"].$ref == "#/components/responses/MigrationApprovalConflict"`. Record in `docs/TEST-MATRIX.md` that request bodies are pinned by that test, not by reflection. |
| RR38-006 | Info | `packages/preview/src/providers/capabilities.ts:195-201`, `packages/preview/test/capabilities-target-gaps.test.ts:146-152`, `docs/sdk/devices.md:102-110` | RR36-008 aligned the *availability answer* and deliberately left the *call* alone: `capabilities.status('ai.models')` now says `supported:false / not_supported` like both devices, but `ai.models` still dispatches successfully in preview (the suite pins that), where both devices answer `UNAVAILABLE`. The divergence the finding described — an agent shipping a call a watch refuses — is therefore closed only for apps that check status first, and `devices.md` says as much. Not a defect (the preview remains useful for admin-shaped apps, and the asymmetry is written down in the doc, the test and the code comment), but it is the mirror image of the RR36-008 surface. | If the goal is that preview and hardware behave alike, gate the dispatch too: have the preview's `ai.models` provider answer `UNAVAILABLE` (the code both devices use) when `gappedForProfile` says the session's families lack it, with an explicit preview-only override for fixtures. If the current split is intentional — which the test's name asserts — add one sentence to `docs/DECISIONS.md`'s target-gaps row so the next reviewer does not file it again. |
| RR38-007 | Info | ADR-0037 rules 2-3 vs `packages/preview/src/providers/db.ts:357-377,405-421` and `packages/testing/src/db.ts:222-227,263-285` | Expected follow-up, stated here so the register is complete, with one wording contradiction flagged. (i) Rule 3 now demands the full `jsonValue` bounds on *every* `where` value (string ≤ 262 144 regardless of column type, object ≤ 1024 properties, key ≤ 256, **depth ≤ 32**); the range implements the two-host *intersection*, so a 300 k string against an `integer` field and a 40-level `json` clause are accepted. `docs/research/db-host-divergence-2026-12-05.md:64` records the same fact about the same code, so the commits are honest and the ADR is newer. (ii) Rule 2's sentence "a type mismatch … never matches" does not describe the behaviour both commits measured and both files document: `!=` with a mismatched value **matches every row** on the preview and the fakes (Android answers an empty page, Apple a never-true/always-true fragment). That is a literal contradiction with the ADR text, not just unfinished work, and the shared vector file will pin one reading. | (i) is being implemented as this review reads the tree (`protocol/fixtures/db-value-vectors.json`, `DbValueContractTest.kt` and a dirty `providers/db.ts`); when it lands, re-check that the preview, the fakes and the vector file refuse the same five bounds. (ii) resolve before the vectors ship: spell out per-op in rule 2 (`=`,`<`,`<=`,`>`,`>=`,`in`,`prefix` → no match; `!=` → matches all, as SQL's comparison against a mismatched type behaves on both devices) or change all three hosts to drop the row — and let `db-value-vectors.json` carry the `!=` case so the sentence cannot drift again. |

**Verdicts.** `5a863f9` **closes RR37-001/002/003** (device in the 409 details *and* the audit context, both
pinned; CLI refuses non-decimal strings and the hostile-body test proves no escape byte reaches stderr; the
e2e fixture is now a rollback *and* asserts it — CI ran that spec at `5f1c011`). `f6c87df` **closes
RR36-002/003/004** (gate widened and eleven plants fired exactly as the header now documents; the promotion
chain pinned at all four links; both `dbErr` comments made true) and **closes RR36-001's content**, with
the class left ungated and the prior review's "existing reflection helper" premise corrected as
**RR38-005**. `052a08d` **closes RR35-004**: classification is by driver code — verified against a real
contended transaction, the pinned driver's own constants and an exhaustive scan of its result-code
namespace — `MapError` now shares it, and both named false positives answer `INTERNAL`; the residual
misses are the ones the kdoc states (cause discarded at `Errorf(CodeInternal, "%v")` sites, mid-sentence
`%v` interpolation) plus the job-failure surface, which is latent and out of range. `cee2e4d` is the right
invariant with one new window — **RR38-001** — and `7638049` is a genuine pure move that should tighten two
backing flows (**RR38-003**); neither is emulator-verified yet, and four Android lanes at later heads are
green. `c942465` pins what it says and verifies before executing — pins re-resolved against live metadata,
workflow permissions unchanged at `contents: read` — but its cache gate is self-attested (**RR38-002**).
`825a46b` + `cd11d6b` + `237837f` are internally consistent, honestly documented, correctly cited at the
range head, and behind ADR-0037 in exactly the ways the ADR schedules, with one wording contradiction to
settle before the vectors ship (**RR38-007**). `b1411a3` + `ea0980f` hold up coordinate-by-coordinate
(`test-license-audit.mjs` 11/11, audit clean, `THIRD-PARTY.md` untouched across the pair). `eb8b8ae`
closes RR36-008/009 and the (a)/(c) halves of RR36-010, defers (b) with a reason, caps the warm-up wall
clock, and compiles on CI; one wording divergence filed as **RR38-004**, one residual asymmetry as
**RR38-006**. Docs and research commits say what they did and cite files that exist. **0 Critical, 0 High,
0 Medium: 2 Low, 5 Info.**

## Checks run

- Go (shared lock, one package set at a time, at the shared tree): `go test -count=1 ./internal/httpx/
  ./internal/store/ ./internal/releases/ ./internal/cli/ ./internal/vault/ ./internal/connections/` →
  `ok 0.073 / 5.409 / 1.375 / 1.906 / 1.083 / 1.221 s`, `EXIT=0`. Separately `./internal/api/` →
  `ok 75.942 s` (the range edits `api/openapi.json`; the brief's list omitted this package).
  `gofmt -l` over the six reviewed Go dirs → no output; `go vet` on all six → silent.
- Gate plants (`.work-rr38/gate/`, an 11 MB copy of `internal/ cmd/ protocol/ go.mod go.sum`, every planted
  file restored and `cmp`-verified afterwards): the seven rows of Q1's table plus
  `TestProblemCodeVocabularyIsPromoted` cases H/I2/J/K; baseline `go test -run TestProblemCode
  ./internal/httpx/` → `ok 0.051s` before and after.
- Classifier probes: real `BEGIN IMMEDIATE` contention (`internal/rr38probe/probe_test.go`) → text
  `"database is locked (5) (SQLITE_BUSY)"`, `Code() = 5`, `IsRetryableDBError = true`, `MapError →
  UNAVAILABLE`, `WriteError → 503 retryable` (log line quoted in Q2); prose/fallback table
  (`internal/rr38probe/tail_test.go`) → 5 measured rows; extended-code constants and the `% 256` invariant
  read from `~/go/pkg/mod/modernc.org/sqlite@v1.64.0/lib/sqlite.go` (692 constants enumerated).
- TS: `pnpm --filter @smush/testing test` → 12 files / **125 passed**;
  `pnpm --filter @smush/testing typecheck`, `pnpm --filter @smush/preview typecheck` → clean;
  `pnpm --filter @smush/preview build` → `vite build` + `tsc` succeed, gap text present in `dist/assets/*.js`;
  `pnpm --filter @smush/preview test` → **1 failed / 189 passed in the shared tree**, attributed to another
  worker's in-flight `protocol/capabilities/db.json` (see NOTES) and re-run clean:
  **190/190 (21 files)** in `~/.cache/pi-orch/smush/e2e/awt2` at `12f1a09` after
  `bash ~/.cache/pi-orch/smush/e2e/sync-wt.sh awt2`.
- Provider probe: `node /tmp/probe-preview-log.mjs` against `packages/preview/dist/providers/log.js` for
  cyclic `data` → `{"ok":false,"error":{"code":"INVALID_ARGUMENT","message":"data.self contains a circular
  reference","retryable":false}}` (the RR38-004 measurement).
- Line-number citations: `git show ba7fb4c:packages/preview/src/providers/db.ts` grepped for each rule the
  fake's doc comment cites (Q5's list) — correct at the range head.
- Supply chain: `node scripts/test-license-audit.mjs` → 11/11 pass; `node scripts/license-audit.mjs` →
  `license audit: clean`; `bash scripts/actionlint.sh` → clean;
  `git diff --stat 5f1c011..ba7fb4c -- THIRD-PARTY.md scripts/license-map-native.json` → empty;
  `bash -n scripts/install-android-sdk.sh` → clean, plus the three refusal probes and the planted-directory
  cache-hit probe (RR38-002); live `curl` of `repository2-3.xml` (440 KB) re-resolving the 24.0 size/sha1/url
  and its channel; `grep sdkmanager .github/workflows/*.yml`; `android.yml` `permissions: contents: read`.
- Android: `:app:testDebugUnitTest` under the Gradle lock in the clean `awt2` worktree with the `_rules.md`
  env (`JAVA_HOME=~/.local/share/smush-tools/jdk ANDROID_HOME=~/.local/share/smush-tools/android-sdk`,
  `--offline --no-daemon -Pkotlin.compiler.execution.strategy=in-process`) → `BUILD SUCCESSFUL`,
  `EXIT=0`, and the XML reports re-summed: **154 tests, 0 failures** (matches `7638049`'s claim).
  `:app:lintDebug` not re-run, so the 18→10→8 warning counts are the workers'.
- CI: `gh run list --branch main -L 20` (heads `eb8b8ae`, `b2b5114`, `052a08d`, `ea0980f`, `5f1c011`);
  `gh run view --log 47485883778` (LiveTLS compile + 8 case passes + 233/0 at `eb8b8ae`);
  `gh run view --log 47480145462` (`8 passed (7.7s)`, migration-approval panel at `5f1c011`);
  Android `47480145438` confirmed **failure** at `5f1c011` (cee2e4d's subject) and Android **success** at
  `47483920572`, `47481005661`, `47484975635`, `47485883861`.
- Read for context: `deploy.go:195-250`, `deploy_routes.go:54-90`, `httpx.go:21-95,135-292,417-450`,
  `store/errors.go:60-160`, `codes_gate_test.go` (full, both revisions), `openapi_test.go:105-215,863-901`,
  `AndroidHostUI.kt` (whole publish/recording/alert region) + `MainActivity.kt:388-404` +
  `HostUiMainThreadPublishTest.kt` + the instrumented `waitUntil`, the six split files' diff,
  `install-android-sdk.sh` (full), `fetch-quickjs.sh` (cache convention), `providers/db.ts` and
  `testing/src/db.ts` at both revisions, `providers/capabilities.ts`, `providers/log.ts`, `fakes.ts`,
  `LiveTLSTests.swift` diff + `APIClient.swift:687-830,1080-1090,1540-1560`, `DECISIONS.md` ADR-0037, both
  research notes, `watchos-livetls-flake.md:175-245`, `STATUS.md`/`INDEX.md`/`devices.md` diffs.
- Not run (claimed, not re-measured): `:app:lintDebug`, any Gradle instrumented/emulator run, any Apple
  toolchain, simulator or device, `scripts/e2e-preview.sh`, `web` unit/e2e suites, Gradle
  `debugRuntimeClasspath` resolution at two revisions, the 172 MB `cmdline-tools` sha256. No hardware,
  emulator or simulator result is claimed.

NOTES. Only this document was written. The shared tree carried another worker's in-flight ADR-0037
implementation throughout (`protocol/capabilities/db.json`, `packages/preview/src/providers/db.ts`,
`clients/android/**/AppCollections*.kt`, new `protocol/fixtures/db-value-vectors.json` and
`DbValueContractTest.kt`, regenerated catalog/fixture files) — which is why the shared-tree
`@smush/preview` run showed exactly one failure (`coverage2.test.ts`: provider rows vs the changed on-disk
registry, i.e. `pnpm sdk:gen` not yet re-run by that worker; unrelated to this range) and why the suite
re-ran 190/190 in the clean worktree; reported, not fixed. Line-number citations in reviewed comments were
verified at `ba7fb4c`, not in the dirty tree, and several of them are already stale there for the same
reason. `main` advanced to `12f1a09` mid-pass (docs-only, verified). Scratch under `.work-rr38/` (gate
copy, fake SDK, probes) deleted after use. `gitleaks dir docs/reviews/rereview-38.md --no-banner`: no
leaks; no credential-shaped literal was written here. `docs/reviews/INDEX.md`, `docs/STATUS.md`,
`docs/THREAT-MODEL.md` and `docs/TEST-MATRIX.md` are outside this worker's file list and were not updated —
the registering commit should note that RR36-001..010 and RR37-001..003 are all now verified closed (with
RR36-010(b) deferred by design), that RR36-001's class and rereview-36's `TestOpenAPIStructFieldsExistInSchemas`
premise need correcting (RR38-005), and that the ADR-0037 convergence in flight will supersede RR38-007(i).
