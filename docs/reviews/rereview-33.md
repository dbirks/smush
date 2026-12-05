reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-04
HEAD reviewed = 57afeba (main)
commits under review = product-code changes in `874325a..HEAD`: `1981c70` (preview), `39d6255` (appdata),
`492760b` (cli/sdkkit), `af37216` (protocol validator), `c8dc196` (actionlint gate), `1fd9eca` (doctor test)
finding under re-review = the six product fixes landed on 2026-12-04, plus the same bug classes swept repo-wide

# Independent re-review 33

Scope: every product-code change in the range, ignoring pure test additions except where a test pins
wrong behaviour. Method: read each diff and the full enclosing function, then reproduce the behaviour
that matters — focused `go test` runs under the shared lock, Node probes against the **built** validator
(`packages/protocol/dist/schema.js`, which is what `pnpm sdk:pack` ships), direct execution of
`scripts/regen-sdk-fixture.sh --check`, six controlled failure-mode runs of `scripts/actionlint.sh`
against a throwaway `SMUSH_TOOLS_DIR`, an independent download of the upstream
`actionlint_1.7.12_checksums.txt`, and one Go test binary re-executed under a `PATH` that has no
`gitleaks`. All probe files were under `~/.cache/pi-orch/smush/probe-33` / `/tmp/*33` and are deleted.

Per-commit verdicts first (all six fixes are correct as far as they go), then the repo-wide sweeps the
brief asked for, then the findings table.

## Q1 — `1981c70` `internal/preview/preview.go`: generation lookup error vs 404 — **correct**

`internal/preview/preview.go:196-210`: the `errors.Is(err, sql.ErrNoRows)` test now stands alone at
`:202`, the raw error is returned at `:205`, and the zero-value guard moved after it at `:208`. The
pre-fix shape was the disjunction `errors.Is(err, sql.ErrNoRows) || gen == 0`, which turned *any* lookup
failure into a 404 because `gen` keeps its zero value when `Scan` fails.

Checked and accepted:

- `gen == 0` really does mean "no generation": generation numbers come from
  `internal/releases/generations.go:111-116` (`COALESCE(MAX(generation),0)` + 1), so the first is 1 and a
  stored 0 is unreachable. The guard is therefore only live on the `in.Generation == 0` "latest" branch
  (`preview.go:197`, `COALESCE(MAX…)` → 0 for an app with no generations), where 404 is right.
- `in.Generation < 0` is rejected before the query (`:189`), so the else-branch can never scan 0.
- "the raw error" is not a 500 for a hung-up client: `internal/api/middleware.go:203-205` passes handler
  errors straight to `httpx.WriteError`, and `internal/httpx/httpx.go:273-276` maps
  `context.Canceled` → `CANCELLED` (`:275-276`) and `DeadlineExceeded` → `TIMEOUT` (`:273-274`) before
  the `default:` INTERNAL branch. So the fix converts a *transient* failure into a truthful 5xx/`CANCELLED` instead of a bogus
  404, which is the point.
- Tests pin it from both sides: `internal/preview/coverage4_test.go:486-523` (cancelled request persists
  nothing, error is `context.Canceled` and **not** a `*httpx.Problem`) and `:526-536` (lookup failure
  reaches the api layer unmapped). `go test -p 1 -count=1 ./internal/preview/` → ok (0.91 s).

Missed case (RR33-004, Low): for the *other* kind of raw error — `database is busy`, `database or disk is
full`, a missing table — `return err` at `:205` now lands in `httpx.WriteError`'s `default:` branch →
`INTERNAL` + `logInternal`, while the sibling packages map exactly those strings to retryable
`UNAVAILABLE` (`internal/store/errors.go:90-92`, `store.MapError`; `internal/appdata` wraps everything as
`dbErr`). `internal/preview` never calls `store.MapError` (grep: no match in the package, non-test), so a
5-second busy timeout now reads as a server bug rather than a retryable condition. Same for `:212` and
the 13 other `return err` sites in the file. Pre-existing shape, newly reachable by this fix.

## Q2 — `39d6255` `internal/appdata/kv.go` `ApplyIfRevision`: rollback defer placement — **correct**

`internal/appdata/kv.go:304-315`: `defer conn.Close()` at `:304`, `BEGIN IMMEDIATE` at `:305`, the
`committed := false` + rollback defer installed at `:310-315` immediately after, the conflict early
return at `:321-323` and the revision-read early return at `:317-320` now both fall through the guard.

Verified path by path:

| path after `BEGIN IMMEDIATE` | before | after |
|---|---|---|
| `revisionOnConn` read fails (`:317-320`) | **leaked** the open txn on the pooled conn | deferred `ROLLBACK` |
| revision mismatch (`:321-323`) | explicit `ROLLBACK` with the **caller's** ctx — a cancelled ctx made the rollback itself fail → leak | deferred `ROLLBACK` with `context.WithoutCancel(ctx)` |
| any `puts`/`deletes` exec or `RowsAffected` error (`:337-352`) | deferred rollback (already ok) | unchanged |
| `COMMIT` fails (`:356`) | deferred rollback (`committed` still false) | unchanged, and `0, 0` is the honest count after a rollback |
| success | `committed = true` at `:359` before `tighten` | unchanged |

Defer ordering is right (LIFO: the rollback at `:311` runs before the `conn.Close()` registered earlier at
`:304`, so the connection is only returned to the pool after its transaction is closed — that matters,
because `modernc.org/sqlite` provides no `driver.SessionResetter`, so `sql.Conn.Close()` would otherwise
hand a live transaction back to the pool). `committed` is set on exactly one path (`:359`), after a
successful `COMMIT`. The one cosmetic inconsistency: mid-loop failures return the partial
`(written, deleted)` counts with the error (`:337`, `:341`, `:348`, `:352`) while the commit-failure path
returns `0, 0` (`:357`) — RR33-013, Info, both are correct for a caller that ignores counts on error.

`TestApplyRevisionGuardFailureReleasesTheTransaction` (`internal/appdata/coverage3_test.go:419-441`) is a
real pin, not a coverage prop: it `DROP TABLE kv`s behind the guard, so the read fails for a reason
unrelated to the caller's context, then requires `VacuumInto` to succeed — which is precisely the
symptom the commit message describes (`VACUUM INTO` inside/atop a leaked IMMEDIATE transaction fails).
`TestApplyCommitFailureWritesNothing` (`:617-648`) drives the `COMMIT`-failure branch through a deferred
FK and additionally asserts the row set and the digest are unchanged. `go test -p 1 -count=1
./internal/appdata/` → ok; `go vet` + `gofmt -l` clean.

Same pattern elsewhere in the package: `kv.go:305` is the only `BEGIN IMMEDIATE` in `internal/appdata`
(grep over the package), and the package's only other transaction primitive, `d.begin`
(`internal/appdata/appdata.go:279-287`), is dead code — no non-test caller. No second violator.

## Q3 — repo-wide sweep, class (b): `BEGIN IMMEDIATE` / `BeginTx` then an early return before the guard — **`kv.go` was the only one**

Every non-test transaction opener in `internal/` (13 sites), each read in full:

| site | verdict |
|---|---|
| `internal/appdata/kv.go:305` | **was the bug**; fixed by `39d6255` (see Q2) |
| `internal/releases/deploy.go:364` (`Ack`) | correct — `committed := false` + rollback defer at `:367-372`, installed directly after the begin; both `COMMIT` sites set `committed = true` (`:399`, `:429`) |
| `internal/store/store.go:148` (`Tx`) | correct — `done` flag + rollback/re-panic defer at `:152-161`, installed directly after the begin |
| `internal/store/store.go:192`, `internal/store/migrate.go:76` (via `store.beginImmediate`) | correct — `committed`/rollback defer installed immediately after (`:195-200`, `:79-84`) |
| `internal/objects/gc.go:195` (via `gc.beginImmediate`) | correct — defer installed at `:198-203` |
| `internal/pairing/pairing.go:202` (via `pairing.beginImmediate`) | correct — defer installed at `:205-210` |
| `internal/releases/signing.go:333` | correct — `defer func() { _ = tx.Rollback() }()` at `:337`, before any other statement |
| `internal/releases/deploy.go:161` | correct — `defer tx.Rollback()` at `:165` |
| `internal/vault/vault.go:287` (`Rotate`) | correct but by hand: every early return calls `_ = tx.Rollback()` explicitly (`:293`, `:303`, `:307`); no guard defer, so a **panic** between begin and commit would leak the txn on the pooled conn — Info, listed for completeness |
| `internal/jobs/queue.go:511` | correct for returns (`_ = tx.Rollback()` at `:516`; a failed `tx.Commit()` cannot leak — `database/sql` marks the `Tx` done in `Commit`'s defer); no guard defer, so a panicking `fn` leaks a pooled connection — Info |
| `internal/appconfig/service.go:238` | correct — `defer tx.Rollback()` at `:242` |
| `internal/debugsess/debug.go:168` | correct — `defer tx.Rollback()` at `:172` |
| `internal/obs/app_logs.go:50` | correct — `defer tx.Rollback()` at `:54`, `return tx.Commit()` at `:63` |

`grep -rn "BEGIN IMMEDIATE\|BeginTx\|\.Begin(" cmd scripts --include=*.go` → no hits, so nothing outside
`internal/` joins the class.

## Q4 — `492760b` CLI: shared `IsSmushGoMod`, `ui snapshot` label — **correct**

- `internal/sdkkit/pack.go:63-64` is a one-line export of the existing `isSmushGoMod`
  (`:66-89`), which trims each line, skips blanks and `//` comments, accepts `module ` **or** `module\t`,
  strips a trailing `// comment`, and compares to the `smushModulePath` constant (`:16`). That is
  strictly better than the deleted `strings.Contains(string(data), "module github.com/dbirks/smush")`:
  it rejects `module github.com/dbirks/smush-fork` (exact equality) and rejects a commented-out module
  line, and it accepts a tab separator. Behaviour on the repo's own `go.mod` is unchanged.
- `internal/cli/cmd_preview.go:114-121` keeps the upward walk and the `scripts/preview-driver.mjs`
  requirement, so a `go.mod` that names Smush without the driver still falls through to the parent. The
  `strings` import removal is consistent — `go vet ./internal/cli/` clean. After the change
  `grep -rn '"github.com/dbirks/smush"' internal/` leaves exactly one module literal (`sdkkit/pack.go:16`),
  i.e. no duplicated detector was left behind. Nits: the predicate takes a *file* path while
  `FindRepoRoot` takes a *directory* (`:31-58`), and `previewRepo` still re-implements the walk
  `FindRepoRoot` already does — RR33-014, Info.
- `internal/cli/cmd_ui.go:171-172`: `label, _ := e["label"].(string)` replaces `%q` of a possibly-nil
  `any`, which printed Go's `%!q(<nil>)` verb-failure marker into the user's snapshot table.
  `protocol/schemas/ui-tree.v1.json:18` defines `Text` as `{"type":"string","maxLength":4096}`, so a
  well-formed element can only carry a string or no label: the change is exactly right for the observed
  defect. The residual (RR33-010, Info) is that a *non-string* label — a protocol violation — now prints
  as `""` instead of anything at all, while a missing `ref`/`role` still prints the literal `<nil>` via
  `%v`; a `%v` fallback (`fmt.Sprintf("%v", e["label"])`) would keep the violation visible.
- `go test -p 1 -count=1 ./internal/cli/` → ok (1.84 s); `TestUIRelayPayloadsAndOutput`
  (`internal/cli/coverage2_test.go:108-146`) pins the two populated-label rows, so the new branch is the
  untested one (fine: it is the missing-label case the fix targets).

## Q5 — `af37216` `packages/protocol/src/schema.ts`: `propertyNames` and `not` — semantics **correct**, delivery **incomplete**

Why the fix matters: the two hosts already enforce both keywords and cite this file as the reference —
`clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:421-427` ("every key of the object
is validated as a string against the subschema") and
`clients/android/core/src/main/kotlin/com/smush/core/ConfigSchema.kt:18-21,162-196`. Before this commit
the citation was false and the SDK posted args the hosts reject.

Probes against the built validator (`node` with the committed `dist/schema.js`, the same bytes
`pnpm sdk:pack` puts in the kit — 10678 B):

| # | input | result |
|---|---|---|
| 1 | `{"a b":1}` vs `{type:object, properties:{"a b":…}, propertyNames:{pattern}}` | **1 error** — declared keys are checked too (JSON Schema 2020-12 §6.5.3: `propertyNames` applies to *every* name) ✔ |
| 5 | `{"bad key":1}` vs `{propertyNames:{maxLength:3}}` | `path: "$.bad key"`, `message: property name "bad key": longer than maxLength 3` ✔ (matches `schema-keywords.test.ts`) |
| i | `{type:object, propertyNames:{pattern}, additionalProperties:false}` on a bad key | two independent errors at the same path — no interaction, no shadowing ✔ |
| iii | `{propertyNames:{not:{const:"reserved"}}}` on `{reserved:1}` | nested `not` inside `propertyNames` works (the `not` block at `:213` is outside the object branch, so it applies at every level) ✔ |
| 3 | `5` vs `{not:{pattern:"x"}}` | rejected — `pattern` doesn't apply to a number, so the not-schema matches; spec-correct, not a false positive ✔ |
| 4 | `5` vs `{type:"string", not:{}}` | only the type error: the `type` mismatch `return`s at `:105-110` before `not` — reported error set differs from `check.mjs`, validity does not ✔ |
| 6 | `not: true` / `propertyNames: false` | **accepted** — `isRecord` gating ignores boolean schemas; per 2020-12 these must reject everything / every non-empty object (RR33-006, Low) |
| 7 | `{"$defs":{C:{…,"not":{"$ref":"#/$defs/C"}}}}` | `RangeError: Maximum call stack size exceeded` escapes the validator (RR33-008, Low) |
| perf | valid object, `propertyNames:{type,pattern}` | 1 000 keys 2.5 ms, 20 000 keys 15.7 ms, 100 000 keys 54.8 ms vs 0.1 ms baseline; `{}` subschema 100 k keys 41.7 ms. Cost is ~0.5 µs/key, dominated by re-`new RegExp` per key (`:134`, pre-existing idiom). Realistic maps are ≤64 keys, so no practical problem (recorded, not filed) |

Missed cases in the same class:

- `minProperties` / `maxProperties` appear at 43 registry schema sites — including the *same* map schemas
  whose `propertyNames` this commit started enforcing (`db.json` `record`/`fields`:
  `{type, minProperties, maxProperties:64, propertyNames, additionalProperties}`) — and `schema.ts`
  implements neither (`grep -c "minProperties\|maxProperties" packages/protocol/src/schema.ts` → 0; probe:
  5 keys vs `{type:"object",maxProperties:2}` → `[]`). The repo's own reference checker enforces both
  (`protocol/capabilities/check.mjs:98-99`), and the Android host enforces the bound
  (`clients/android/core/.../AppCollections.kt:68,99,190`), so the outcome is one wasted round trip plus a
  host-side error instead of the local `INVALID_ARGUMENT` that SDK-04 exists to produce — the exact
  motivation of this commit (RR33-005, Low).
- `protocol/capabilities/check.mjs:104-110` applies `propertyNames` only in the `else` branch of
  `Object.hasOwn(props, key)`, i.e. only to *undeclared* keys. That is the spec-incorrect side of a
  three-way agreement that this commit just created (schema.ts + Apple + Android all check every key).
  No current registry schema pairs `properties` with `propertyNames` (scanned all
  `protocol/capabilities/*.json`: 38 `propertyNames` uses, none with a sibling `properties`), so today it
  is latent only (RR33-007, Low).
- The file header (`packages/protocol/src/schema.ts:3-7`) still claims to list "exactly the keywords the
  Smush protocol schemas use" and names neither new keyword (RR33-009, Info).

**The blocking one:** `af37216` changed code that is *inside* the shipped guest bundles, and the
regenerated fixtures were not committed. `bash scripts/regen-sdk-fixture.sh --check` at HEAD → exit 1,
`/tmp/…/counter/.smush/build/bundle.js …/protocol/fixtures/bundles/sdk-counter/bundle.js differ: byte
86018, line 2922` — and line 2922 of the committed fixture is the seam between the `properties` loop and
`const additional = schema["additionalProperties"]`, i.e. exactly where the new block is inserted. The
stale strings confirm it: `protocol/fixtures/bundles/sdk-counter/bundle.js` and
`sdk-react-counter/bundle.js` contain `does not match pattern` (old validator) and zero occurrences of
`property name`; `dist/` is gitignored (`.gitignore:2`) so a fresh `sdk:pack` always builds the new
source. `scripts/verify.sh:147` runs that check as a step and `step()` aborts on the first failure
(`verify.sh:23-33`), and `.github/workflows/linux-core.yml:83` runs `make verify` → **the Linux core lane
is red at HEAD**. `pnpm --filter @smush/protocol test` → 85/85 pass and `TestCounterParity` → ok, because
both compare the two stale artefacts to each other; `sdk-a2ui` and the Android `a2ui` asset bundle are
unaffected (grep: the validator is not in them). See RR33-001.

## Q6 — `c8dc196` pinned actionlint: verification, failure modes, cache — **works; cache-hit trust is weaker than claimed**

The pins themselves check out independently: `curl` of
`https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt` gives
`8aca8db9…` for `linux_amd64` and `aba9ced2…` for `darwin_arm64`, byte-identical to
`scripts/actionlint.sh:30-31`. A cold run into `SMUSH_TOOLS_DIR=/tmp/al-tools33` → exit 0 over all
7 workflows + composite actions (clean). The two workflow edits are right: `android.yml:49` `for _ in`
preserves behaviour (the loop body at `:50-56` never reads `$i`) and `security.yml:93`'s
`# shellcheck disable=SC2016` is the correct code for literal `${…}` inside single quotes.

Failure modes, each executed against a throwaway tools dir:

| probe | result |
|---|---|
| (a) fake `uname` → `Darwin/x86_64` | exit 1, `unsupported platform … (pinned: linux/amd64, darwin/arm64)` — and because `verify.sh:23-33` treats any failing step as fatal, `make verify` is **unusable**, not degraded, on linux/arm64 and Intel macOS (RR33-003, Medium) |
| (b) cached binary replaced by a stub that prints `actionlint version: 1.7.12-tampered`, `.sha256` marker intact | exit 0 — the stub was executed and the gate passed with zero linting performed (RR33-002, Medium) |
| (c) `.sha256` removed | re-downloaded, tarball hash verified, binary hash equals the known-good original (`c872d6db…`) ✔ |
| (d) binary removed, marker kept | re-downloaded, same hash ✔ |
| (e) marker replaced with `deadbeef` + bogus binary | re-downloaded, marker repaired, binary restored to `c872d6db…` ✔ |
| (f) cached binary prints `1.7.11` | exit 1, `actionlint at … is not v1.7.12` ✔ |

So the *download* path is sound (verified before first execution, `tar` restricted to the single
`actionlint` member, `install -m 0755`, fixed version/asset names, HTTPS + hash pinning defeats MITM) and
the cache *miss* path self-heals. The gap is the cache *hit* path: `.sha256` stores the tarball pin, not
the digest of the installed file, so nothing re-hashes `$BIN` and the only gate is
`"$BIN" --version | grep -Fq "$VERSION"` at `:87` — a substring test a hostile or truncated binary can
satisfy. `docs/THREAT-MODEL.md:234` describes this as "the same trust shape as the pinned gitleaks
install in `security.yml`", but `security.yml:39-51` downloads and runs `sha256sum -c -` on every CI run
and keeps no cache. Exploiting the difference needs prior write access to `~/.cache/smush-tools` (same
trust domain as the tools themselves), hence Medium rather than High — but the claim in the doc is not
what the code does. Minor siblings in the same script (RR33-011, Info): no `command -v curl`/`shasum`
guard (exit 127/1 with no message), `grep -Fq "$VERSION"` accepts any occurrence (a `1.7.12` substring in
a `1.7.120` or forged banner passes), and two concurrent cold runs can race on `install` over the same
`$BIN` (ETXTBSY).

## Q7 — `1fd9eca` doctor test host-independence — **correct, class closed**

`internal/doctor/coverage4_test.go:262-277` now stubs `LookPath` + `RunCommand` before the first
`ciCheck` in the no-`package.json` subtest. Without them, `newEnv` falls back to the real
`exec.LookPath`/`exec.Command` (`internal/doctor/sys.go:159-166`) and a missing tool is a `Fail`
(`checks_dev_test.go:90-96`, "gitleaks missing fails" → `StatusFail`), which is exactly the
CI-vs-host divergence that broke Linux core. Reproduced the CI condition rather than reasoning about it:
`go test -c -o /tmp/doctor33.test ./internal/doctor/`, then
`env -i HOME=$HOME PATH=/tmp/probebin33 /tmp/doctor33.test -test.run TestCIPrerqsCoversEveryToolBranch`
with `gitleaks` provably absent (`command -v gitleaks` → nothing) → `--- PASS`.

Residual sweep of the class: the other 25 `ciCheck(` call sites live in
`internal/doctor/checks_dev_test.go` (all built by `ciOptions` — `:23-44` — which stubs both seams) and
`checks_runtime_test.go` (no `ciCheck` at all, only `ociCheck`); `TestRunProducesTheDocumentedCheckSet`
(`coverage4_test.go:486-502`) asserts only that `ci-prereqs` has a non-empty title/status, so no assertion
in the package depends on the host `PATH` any more. Nit: the new stub returns the pnpm-shaped `"12.26.0"`
for *every* tool that is not `go`/`node` (including `gitleaks`), which is harmless while those branches
only need "a version string" but would silently satisfy a future per-tool parse (RR33-015, Info).

## Q8 — repo-wide sweep, class (a): zero-value verdicts taken before the error — clean, with one residual shape

Detector: an awk machine that arms on `Scan(&ident)` and reports the first `ident == 0` / `== ""` / `<= 0`
before any `!= nil` / `errors.Is(` line. Self-test first: run against
`git show 1981c70^:internal/preview/preview.go` it reproduces the fixed bug at line 202
(`if errors.Is(err, sql.ErrNoRows) || gen == 0 {`). Run over every non-test file in `internal/` and
`cmd/` → **0 hits**. `grep -rn "ErrNoRows) ||" internal cmd --include=*.go | grep -v _test` → 0 hits, so
no other site ORs a value check into the not-found branch. The residual shapes I filed are manual:

| site | guard | verdict |
|---|---|---|
| `internal/vault/vault.go:169`, `internal/connections/registry.go:318`, `internal/auth/password.go:108`, `internal/auth/tokens.go:259`, `internal/pairing/pairing.go:703`, `internal/snapshots/snapshots.go:331` | `if n, _ := res.RowsAffected(); n == 0 { … CodeNotFound }` | RR33-012 Info: the `RowsAffected` error is discarded, so an unreadable count reads as "no rows" and a mutation that *may* have landed is reported as 404. Latent only — `modernc.org/sqlite` derives it from `changes()` and never errors — and pre-existing, but it is the same "trust the zero value" reflex. `internal/auth/tokens.go:159`, `internal/jobs/queue.go:617`, `internal/idempotency/idempotency.go:172,283` are the `n != 1` / `n == 1` variants of the same one-liner |
| `internal/preview/preview.go:208`, `:466`, `internal/releases/generations.go:240`, `internal/objects/objects.go:436`, `internal/permissions/grants.go:117`, `internal/devices/devices.go:201`, `internal/pairing/pairing.go:529`, `internal/jobs/routes.go:133` | `n == 0` / `generation == 0` after an explicit `err != nil` check | correct: these check `RowsAffected`/`Resolve` results *after* the error, and `jobs/routes.go:133`'s `generation == 0` means "no deployed backend", not "unknown" |

## Checks run

- `go vet ./internal/cli/ ./internal/sdkkit/ ./internal/appdata/ ./internal/preview/ ./internal/doctor/`
  → clean; `gofmt -l internal/{cli,sdkkit,appdata,preview,doctor}` → no output.
- `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1`: `./internal/appdata/` ok (0.09 s),
  `./internal/preview/` ok (0.91 s), `./internal/cli/` ok (1.84 s),
  `-run TestCIPrerqs ./internal/doctor/` ok, `-run 'TestCounterParity|TestAppleCounterParity'
  ./internal/releases/` ok.
- Compiled doctor test binary re-run under `env -i PATH=/tmp/probebin33` (no `gitleaks`) →
  `--- PASS: TestCIPrerqsCoversEveryToolBranch`.
- `pnpm --filter @smush/protocol test` → 4 files / 85 tests pass;
  `pnpm --filter @smush/runtime --filter @smush/sdk test` → 7 files / 57 tests pass.
- `bash scripts/regen-sdk-fixture.sh --check` → **exit 1**, `…/sdk-counter/bundle.js … differ: byte 86018,
  line 2922`.
- `bash scripts/actionlint.sh` (cold, `SMUSH_TOOLS_DIR=/tmp/al-tools33`) → exit 0; plus probes
  (a)–(f) of Q6.
- `curl` + grep of the upstream `actionlint_1.7.12_checksums.txt` → both pins match;
  `linux_arm64` = `325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6`,
  `darwin_amd64` = `5b44c3bc2255115c9b69e30efc0fecdf498fdb63c5d58e17084fd5f16324c644` are available.
- Node probes `p1`–`p4` (validator keyword semantics, nested/boolean forms, 1 k/20 k/100 k-key
  timings, the real `db.set` `record` subschema read out of `protocol/capabilities/db.json`).
- Not run: Swift/XCTest and Gradle (no local Apple toolchain; Gradle lane left alone deliberately under
  the disk/memory rules) — every Apple/Android statement above is a reading of the committed source.
  `-race` was not run on the four touched Go packages; the changes are single-goroutine control flow.
- Not touched, deliberately: `docs/reviews/INDEX.md` (this worker owns only this file), and the
  uncommitted working-tree edits belonging to other workers (`internal/appconfig/schema.go`,
  `ConfigSchema.kt`, `ReleaseCache.swift`, `AckProgress.kt`, …) were reviewed as of `HEAD` via
  `git show HEAD:<path>`.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR33-001 | **High** | `packages/protocol/src/schema.ts:167-174,213-215` vs `protocol/fixtures/bundles/sdk-counter/bundle.js:2922`, `sdk-react-counter/bundle.js`; gate: `scripts/verify.sh:147`, `.github/workflows/linux-core.yml:83` | `af37216` changed validator code that is compiled into the shipped guest bundles but did not regenerate the fixtures, so `make verify` fails at step `sdk-fixture` (`cmp … differ: byte 86018, line 2922`, measured) and the Linux core lane is red at HEAD. `TestCounterParity` passing is not counter-evidence: it compares the stale parity artefacts to the stale protocol fixture. | From a clean tree: `bash scripts/regen-sdk-fixture.sh`, `bash scripts/regen-a2ui-android-fixture.sh`, `SMUSH_UPDATE_PARITY=1 go test -count=1 -run TestCounterParity ./internal/releases/`, copy `fixtures/parity/counter/{bundle.js,signed-release.json}` to `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/parity/counter/`, commit all six; then re-run `make verify`. Consider a repo rule (or a `git` pre-commit hint) that any change under `packages/*/src` requires the fixture regen — the check exists, the trigger is what is undocumented. |
| RR33-002 | Medium | `scripts/actionlint.sh:67-88` | On a cache hit the installed binary is never re-hashed: `.sha256` records the *tarball* pin, so the only gate is `"$BIN" --version \| grep -Fq "$VERSION"`. Replacing the cached file with a script that prints `actionlint version: 1.7.12-tampered` made the gate exit 0 having linted nothing (probe b). `docs/THREAT-MODEL.md:234` calls this "the same trust shape as the pinned gitleaks install", but `security.yml:39-51` verifies before every execution and caches nothing. | Record and re-verify the *binary* digest on every run: after install write `sha256_of "$BIN"` to `.binary.sha256`, and treat a cache hit as valid only when both the marker and `[ "$(sha256_of "$BIN")" = "$(cat "$DEST/.binary.sha256")" ]` hold — or drop the cache and re-download+verify like the gitleaks step. |
| RR33-003 | Medium | `scripts/actionlint.sh:38-56` (+ `verify.sh:23-33`) | Only linux/amd64 and darwin/arm64 are pinned, and an unsupported platform is a hard `exit 1`, which `verify.sh` turns into a failed gate: `make verify` cannot run at all on linux/arm64 (Graviton/ARM CI images) or Intel macOS, with no remedy line and no documented need for `ONLY_STEPS`. `docs/THREAT-MODEL.md:234` records "only two OS/arch pairs are pinned" as a residual but not this consequence. Upstream ships both missing tarballs (hashes in Checks). | Add `SHA256_linux_arm64` / `SHA256_darwin_amd64` (two lines + two case branches), and print an explicit "pin the hash for $os/$arch, or run `ONLY_STEPS=… make verify`" remedy on refusal. |
| RR33-004 | Low | `internal/preview/preview.go:205` (and the 13 sibling `return err` sites) | After the fix a non-cancellation DB failure (busy timeout, disk full, missing table) returns the raw error; `internal/api/middleware.go:203-205` hands it to `httpx.WriteError`, which special-cases only `Canceled`/`DeadlineExceeded`, so a retryable lock surfaces as `INTERNAL` + `logInternal` instead of `UNAVAILABLE`, unlike `store.MapError` (`internal/store/errors.go:90-92`) and appdata's `dbErr`. `internal/preview` never imports it. | `return store.MapError(err)` on the lookup and other raw DB returns in the package (or map busy/full centrally in `httpx.WriteError` so every handler benefits), and pin one busy case the way `coverage4_test.go:526` pins the cancellation case. |
| RR33-005 | Low | `packages/protocol/src/schema.ts` (no `minProperties`/`maxProperties` handling); users incl. `protocol/capabilities/db.json` `record`/`fields`, `config.json` `values`/`aliases` | The validator still ignores `minProperties`/`maxProperties`, used at 43 registry schema sites — including the very `{minProperties, maxProperties:64, propertyNames}` maps whose `propertyNames` half this commit enabled. Probe: 5 keys against `{type:"object",maxProperties:2}` → `[]`. `check.mjs:98-99` enforces both and the Android host enforces the bound (`AppCollections.kt:68,99,190`), so the guest pays a round trip and gets the host's message instead of the local `INVALID_ARGUMENT` the commit was written to produce. | Add the two numeric guards beside the object block (3 lines, same idiom as `minItems`), or extend the commit message/`schema.ts:3-7` comment to state that map *size* is deliberately not checked locally. |
| RR33-006 | Low | `packages/protocol/src/schema.ts:168`, `:213` | Boolean schemas are silently ignored: `not: true` (per 2020-12 nothing is valid) and `propertyNames: false` (no non-empty object valid) both validate clean — probes 2a/2b accept. The gap is permissive, i.e. the SDK can still post args a host rejects. `check.mjs:128` diverges in the mirror-image direction (`schema.not !== undefined` makes `not: false` reject everything). No boolean form exists in `protocol/**` today (grep). | Normalise: treat `true` as no-op and `false` as an unconditional error for both keywords (a 2-line `isRecord \|\| === false` guard each), and note the convention in the header comment. |
| RR33-007 | Low | `protocol/capabilities/check.mjs:104-110` | `propertyNames` is applied only in the `else` of `Object.hasOwn(props, key)`, i.e. to undeclared names. Per 2020-12 it applies to every name, which is now what `schema.ts:169`, `ReleaseCache.swift:421-427` and `ConfigSchema.kt:162-172` all do — the checker is the lone spec-incorrect peer. Latent only: no registry schema combines `properties` with `propertyNames` (scanned all 38 uses). | Move the `propertyNames` call out of the `else` so every key gets it, and add one `check.mjs` case for a declared-but-badly-named key so the three implementations cannot drift apart again. |
| RR33-008 | Low | `packages/protocol/src/schema.ts:213` (also `:90-96` `$ref`, `:100-106` type early return) | Evaluating `not` opened a new path to unbounded recursion: probe 7 (`{"$defs":{C:{properties:{c:{"$ref":"#/$defs/C"}}, not:{"$ref":"#/$defs/C"}}}}`) throws `RangeError: Maximum call stack size exceeded`, which escapes `validateArgs` (`packages/sdk/src/args.ts:53`) as a runtime exception rather than a validation error — previously `not` was never entered. Hosts bound this (`ReleaseCache.swift:368` `depth <= 64`); `schema.ts` has no depth cap. | Thread a `depth` counter (default 0, refuse past ~64 with an `errors.push`) through `validateWithSchema`/`isCompatible` and treat overflow as an error, not a throw; guard the cycle in `resolveRef` with the ref stack that produced the throw. |
| RR33-009 | Info | `packages/protocol/src/schema.ts:3-7` | The header still says the file "supports exactly the keywords the Smush protocol schemas use" and lists neither `propertyNames` nor `not`, one commit after both became load-bearing. | Add both to the list (and `minProperties`/`maxProperties` if RR33-005 is taken). |
| RR33-010 | Info | `internal/cli/cmd_ui.go:171-172` | `label, _ := e["label"].(string)` fixes `%!q(<nil>)` but now renders a *non-string* label — a protocol violation — as `""`, indistinguishable from "no label"; missing `ref`/`role` still print `<nil>` via `%v`. `Text` is string-only (`protocol/schemas/ui-tree.v1.json:18`), so this is cosmetic either way. | `label := fmt.Sprintf("%v", e["label"])` when the value is present and not a string, or emit `label=<absent>` vs `label=<invalid:TYPE>`. |
| RR33-011 | Info | `scripts/actionlint.sh:67-88`, `:70` | Smaller failure-mode edges: no `command -v curl`/`shasum` check (a missing tool aborts with exit 127 and no message), `grep -Fq "$VERSION"` accepts any substring (a `1.7.120` or forged banner passes the version gate), and two concurrent cold runs can race in `install` over the same `$BIN` (possible ETXTBSY) since the lock is per-file, not per-destination. | Fail with a named message when `curl`/`shasum`/`sha256sum` are absent; compare the version exactly (`[ "$("$BIN" --version \| head -1)" = "actionlint version: $VERSION" ]` or the tool's `-json` field); install via a unique temp name + `mv` (atomic rename). |
| RR33-012 | Info | `internal/vault/vault.go:169`, `internal/connections/registry.go:318`, `internal/auth/password.go:108`, `internal/auth/tokens.go:159,259`, `internal/pairing/pairing.go:703`, `internal/snapshots/snapshots.go:331`, `internal/jobs/queue.go:617`, `internal/idempotency/idempotency.go:172,283` | Residual of the class RR33-fixed-at-`1981c70` swept repo-wide: `n` from `res.RowsAffected()` is used while its error is discarded (`n, _ := …`), so an unreadable count is read as "0 rows affected" and reported as `NOT_FOUND`/stale even though the mutation may have applied. Latent with `modernc.org/sqlite` (never errors), and pre-existing — listed because the brief asked for every hit of the class. The `Scan`-then-zero-value form of the class has **0** remaining hits (detector self-tested against `1981c70^`). | Check the error (or add a shared `rowsAffected(res, op)` helper that wraps it as `dbErr`) at these 10 sites, and prefer `SELECT`-then-decide when the answer is user-visible. |
| RR33-013 | Info | `internal/appdata/kv.go:337,341,348,352` vs `:356-358` | Post-fix inconsistency only: mid-loop failures return the partial `(written, deleted)` counts with the error while the `COMMIT`-failure path returns `0, 0`. Both are correct for a caller that ignores counts on error, but the mixed contract invites misuse. | Return `0, 0` on every error path (the transaction rolled back, so nothing was written), and say so in the doc comment. |
| RR33-014 | Info | `internal/sdkkit/pack.go:63`, `internal/cli/cmd_preview.go:113-121` | The shared predicate is right; the shared *walk* is not — `previewRepo` re-implements `FindRepoRoot`'s upward scan, and `IsSmushGoMod` takes a file path where `FindRepoRoot` takes a directory, which is an easy way to call the new export wrongly. | Add `sdkkit.FindSmushRepo(startDir) (string, bool)` used by both, or export `IsSmushGoModAt(dir string)` so callers never join `go.mod` themselves. |
| RR33-015 | Info | `internal/doctor/coverage4_test.go:266-274` | The stub fixes host-independence but returns the pnpm-shaped `"12.26.0"` for *every* tool other than `go`/`node` (including `gitleaks`), so the subtest would keep passing if a future check parsed a per-tool version format. Harmless today. | Give the stub an explicit map (`map[string]string` like `checks_dev_test.go:46-51`) so each tool's expected shape is visible in the test. |

## Fixes

Landed on 2026-12-04 by worker `fix-rr33` against `3ba3313`; RR33-004, 010, 012, 013, 014, 015 were not
in this brief and are unchanged.

| id | fix | where |
|---|---|---|
| RR33-002 | Every run now re-hashes the installed binary. Install writes the digest of the extracted file to `$DEST/.bin-sha256` (the tarball pin stays in `.sha256` as the trust anchor); a cache hit is trusted only when the tarball marker, a 64-hex binary marker and a recomputed `sha256_of "$BIN"` all agree, otherwise the script reinstalls from the pinned tarball and re-verifies the tarball hash. Probe: cached binary replaced by a `#!/bin/sh; echo 1.7.12` stub → reinstalled, digest back to `c872d6db…`, the stub was never executed; marker truncated to `dead` → same. Residual, now documented in the script: `.bin-sha256` is self-attesting, so a writer of the whole cache directory can still make marker and file agree (same trust domain as the cached binary, and every install path re-verifies the tarball); pinning the four binary digests, or dropping the cache like the gitleaks step, would close it further. | `scripts/actionlint.sh` |
| RR33-003 | `linux_arm64` (`325e971b…`) and `darwin_amd64` (`5b44c3bc…`) pinned and selected, hashes read from the release's own `actionlint_1.7.12_checksums.txt` (fetched fresh, all four compared). An unsupported platform still fails closed but now prints the pinned set, the exact checksums URL to read the missing hash from, and the `ONLY_STEPS` remedy line. Probe: fake `uname` → `Darwin/i386` → exit 1 with that remedy block. | `scripts/actionlint.sh` |
| RR33-005 | `minProperties`/`maxProperties` implemented in the guest validator with the same wording as `check.mjs` (`fewer than minProperties N` / `more than maxProperties N`), object-only, so `{maxProperties:64, propertyNames}` maps like `db.json`'s `record` now fail locally with `INVALID_ARGUMENT` instead of on the host. | `packages/protocol/src/schema.ts`, `packages/protocol/test/schema-keywords.test.ts` |
| RR33-006 | Boolean schemas: one `validateSubschema` edge handles every subschema position (`properties` values, `items`, `additionalProperties`, `propertyNames`, `not`, `allOf`/`anyOf`/`oneOf` branches, `if`/`then`/`else`) — `true` accepts, `false` yields `nothing is valid against a false schema`, other non-objects stay "absent" as before. `additionalProperties: false` keeps its `unknown property "x"` message. `not: true` now rejects and `not: false` accepts, and `check.mjs` was normalised the same way (it previously diverged in the mirror direction on `not: false`), so guest, checker and hosts agree. | `packages/protocol/src/schema.ts`, `protocol/capabilities/check.mjs` |
| RR33-007 | `propertyNames` moved out of the `else` of the declared-key test in the registry checker: it now applies to every member name, as `schema.ts`, `ReleaseCache.swift` and `ConfigSchema.kt` do. Probe: a throwaway registry file whose example declares `BAD NAME` in `properties` and pairs it with `propertyNames.pattern` → `FAIL … args#name: "BAD NAME" does not match ^[a-z_]+$`; renaming the key → `OK`. The real registry still passes (53 methods). | `protocol/capabilities/check.mjs:60-115` |
| RR33-008 | Recursion is bounded twice, both reported as the `schema nesting too deep` ValidationError rather than a thrown `RangeError`: (a) schema-driven hops (`$ref`, `not`, `allOf`/`anyOf`/`oneOf`, `if`/`then`/`else`) may not re-enter a schema already on the current chain and may not nest past `MAX_SCHEMA_CHAIN = 64`; (b) total nesting, counting descent into the value as well, is capped at `MAX_SCHEMA_DEPTH = 512`. (b) is larger than the suggested 64 because the repo's own `ui-tree.v1.json` recurses through `children → items → $ref Node` and a legal 32-deep tree (the `maxDepth` limit) costs several edges per level, and a flat cap of 64 was measured to reject the existing `rejects a tree deeper than maxDepth` test's *valid* 32-level case. Value-driven edges restart the chain, so that legitimate recursion is not mistaken for a cycle. Probe 7 (`$defs.C` with `not: {"$ref":"#/$defs/C"}`) now returns exactly `[{path:"$",message:"schema nesting too deep"}]`; a `{"$defs":{A:{"$ref":"#/$defs/A"}}}` self-ref and a mutual `$ref` loop likewise; the cap is also what stops `{"$ref":"#"}`. | `packages/protocol/src/schema.ts` |
| RR33-009 | Header comment now lists `propertyNames`, `not`, `minProperties`, `maxProperties`, `exclusiveMaximum` and states the boolean-schema and recursion-cap conventions. | `packages/protocol/src/schema.ts:1-17` |
| RR33-011 | `command -v curl`/`tar` and a `sha256sum \|\| shasum` probe abort with named messages (probed under a stub `PATH` → `required tool 'curl' not found on PATH…`, `neither sha256sum nor shasum found on PATH…`); the version gate compares the first `--version` line for equality with `1.7.12` (the real first line is the bare version, not `actionlint version: 1.7.12` as suggested); the binary is staged at `$DEST/.actionlint.part.$$` and published with `mv -f` (atomic rename, no ETXTBSY window, markers removed before the rename so a crash can only mean a cache miss). | `scripts/actionlint.sh` |

Fixtures: `schema.ts` is compiled into the guest bundles, so after the change `pnpm -r build` →
`scripts/regen-sdk-fixture.sh` (sdk-counter, sdk-react-counter and, via `3ba3313`'s `@smush/ui` clamp,
sdk-a2ui) → `SMUSH_UPDATE_PARITY=1 go test -run TestCounterParity ./internal/releases/` →
`scripts/gen-parity-trees.mjs --update` (trees unchanged) → the Apple parity copy, plus
`scripts/regen-a2ui-android-fixture.sh` for the a2ui instrumented asset, which was red at `3ba3313` for
the same `@smush/ui` reason and is green again. Checks after regeneration:
`regen-sdk-fixture.sh --check` 0, `regen-a2ui-android-fixture.sh --check` 0, `gen-parity-trees.mjs` 0,
`TestCounterParity` ok, `pnpm sdk:check` "4 generated files up to date".
