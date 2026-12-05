reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-05
HEAD reviewed = b8e275b (product commits `24e81cc`, `cfa362b`, `9749575`, `6573895`, `b8e275b`, `789d5d8`,
`989d8fb`; docs/research commits `f196cb4`, `c2bba82`, `4a155ad`, `16ee9be`)
commits under review = `24e81cc` (coverage-sweep docs + the IPv6 `NormaliseOrigin` fix + four new
`internal/connections/coverage*.go` files), `cfa362b` (LiveTLS warm-up helper + research note), `9749575`
(harness `log.*` shape + idea-inbox `db.orderBy` + template mirrors), `6573895` (RR35-002 preview
`capabilities.status` NOT_FOUND + RR35-006 Android/vector note), `b8e275b` (RR35-001/004/005/006/008),
`789d5d8` (`@smush/testing` registry-shaped fakes), `989d8fb` (a2ui unsupported-child placeholder), and the
docs/register commits, spot-checked against upstream refs and re-measured coverage.
`main` moved to `5a863f9` while this review ran, and `3eed225` posted
[rereview-37](rereview-37.md) over the *following* range `b8e275b..5f1c011`, so out-of-range fixes for
several things recorded here are already on the record — cross-referenced below rather than re-filed. Drift
inside the reviewed paths is isolated and named: `git diff b8e275b HEAD -- internal/releases/deploy_routes.go
internal/httpx/httpx.go internal/httpx/codes_gate_test.go internal/api/openapi_test.go
internal/vault/vault.go internal/connections/registry.go internal/appconfig/keywords_test.go` and every file
of `6573895`/`789d5d8` is empty; the only content drift is `internal/releases/deploy.go` +4/-1 (the audit
`device` field its `RR37-001` remedy added), the two `--approve-migration` rows `2fb98c2` added to both skill
mirrors, `packages/testing/src/db.ts` (`237837f`, `cd11d6b`), `examples/idea-inbox/**` and its template mirror
(`0f5d3f7`), and `internal/connections/registry.go`'s +14 `dbErr` block (this range's own `b8e275b` —
`24e81cc`'s `NormaliseOrigin` is untouched). All line numbers below are from the reviewed commits unless a
sentence says `HEAD`.

# Independent re-review 36

Scope: the seven product commits since rereview-34's range that no earlier pass read — the
`RR35-001/004/005/006/008` Go wave (`b8e275b`), the preview parity fix (`6573895`), the harness/example commit
(`9749575`), the Apple flake mitigation (`cfa362b`), the two test/coverage commits (`789d5d8`, `989d8fb`), the
IPv6 fix inside the coverage-sweep commit (`24e81cc`) and the docs commits — each judged against the finding
it claims to answer (`docs/reviews/rereview-35.md`) plus a search for regressions of its own. The brief's
questions are answered in Q1 (409 + `details.reason` end to end, through `@smush/client`, exit code 6 and its
documentation), Q2 (whether the new `go/ast` gate is sound and what it cannot see), Q3 (whether the new
`dbErr` leaks anything, and whether its comment is true), Q4 (the preview NOT_FOUND parity probe through the
real `PreviewHost`), Q5 (`9749575`'s upgrade path and mirror sync), Q6 (the warm-up's security argument and
its Swift 6 compile risk, now executed on three lanes), Q7 (the spot-checks) and Q8 (CI and register
bookkeeping).

Method: read each diff with its enclosing function, then reproduce behaviour rather than reason about it —
`@smush/client` driven against a `httpx.WriteError` response assembled from the fields `Deploy` builds (the
end-to-end code/`details` question, with a `FORBIDDEN` control to prove the probe discriminates), five
`go/ast` gate probes (restored pre-fix literal, an invented literal, a `cmd/` emission, a variable-valued
`Problem`, a newly promoted constant), two error-surface probes over injected driver texts comparing
`store.MapError` with these packages' path (temporary tests in a clean worktree, deleted), a preview probe
through `PreviewHost.invokeProvider` and `createCapabilitiesMethods` with a filtered catalog, the preview `db`
provider replaying the idea-inbox upgrade sequence, a `@smush/testing` probe through the built `createMockHost`
(cyclic data, undeclared `orderBy`, duplicate name, the 42-code shape table), `go test -race`/`-cover` batches
under the shared lock, `gh api` re-resolution of nine action pins, `gh run view --log` over eight CI runs, and
the repo's own gates (`gofmt`, `go vet`, `pnpm typecheck`, seven vitest suites, both fixture regens,
`sdk:check`, `sync-templates.sh --check`).

## Q1 — `b8e275b` RR35-001: the 409 is consistent from `Deploy` to exit code 6; the *contract* still cannot say it

**Server.** `Deploy` builds the verdict inside the closed set (`internal/releases/deploy.go:216-221` at this
commit: `httpx.Errorf(httpx.CodeConflict, "migration approval is required")` with `p.Details = details`, and
`details.reason == migrationApprovalReason == "migration_approval_required"`, `:34-38,:215`). `httpx` maps
`CONFLICT → 409` (`internal/httpx/httpx.go:65`), `Errorf` marks it non-retryable (`:50` — the seven-code list),
and `WriteError` (`:303-329`) rewrites only `INTERNAL`, so `details` and `retryable:false` survive into the
`{"error":{…},"requestId":…}` body (`:329`). The route does nothing but `return err`
(`internal/releases/deploy_routes.go:83-88`); the pre-fix bespoke renderer is gone from the package (grep: no
definition, no call). Pins are behavioural, not textual: `internal/releases/migration_approval_test.go:352`
asserts 409 and `:358` the reason, and `TestCov4DeployRouteBodyRules` requires every code in the new gate's
`must` map to appear in a route-level test, which is what stops the gate half from silently unwinding this
half. `go test -count=1 ./internal/releases/` and `./internal/api/` are green here (`ok 4.8 s`, `ok 75.8 s`).

**Client, probed.** Driving the built `@smush/client` against that exact body (409 from
`POST /apps/{id}/deployments`): `code="CONFLICT"`, `retryable=false`,
`details.reason="migration_approval_required"`, `details.migrations={"fromSchemaVersion":3,"toSchemaVersion":2}`;
the same probe with `httpx.CodeForbidden` gives `code="INTERNAL"`, so the masking path is what the probe
distinguishes. `CONFLICT` is in the enum `safeCode` keeps (`packages/client/src/index.ts:49-53`), and
`SmushError.details` is unfiltered (`:30`), so a control-plane caller can branch on `.details?.reason` without
message text. RR35-001's stated harm — "cannot tell approve-and-resend from a server bug except by message
text" — is gone.

**CLI and documentation.** `exitCode` maps `CONFLICT → 6` (`internal/cli/exit.go:28`, pinned at
`internal/cli/cli_test.go:22`), 6 is the spec's conflict code (`docs/spec/CLI-01-cli.md:24`,
`docs/AGENT-WORKFLOW.md:91`, both `command-catalog.md:175`), and `--json` carries the whole problem with
`details` (`internal/cli/client.go:174-181` → `output.go:42-51`); human output prints the message alone
(`output.go:66`), which is why the message is now the short "migration approval is required". What was
*missing at the reviewed commit* is the discoverable remedy: `grep -rn approveMigration internal/cli/ docs/cli.md`
at `b8e275b` returns nothing — the only way to send the field was raw HTTP against a kdoc — and the skill
row (`…/references/troubleshooting.md:61`) named the symptom without the fix. Out-of-range `2fb98c2`/`abb0792`
supplied the operator half (`smush deploy --approve-migration`, a console confirm-and-resend panel, the
`docs/cli.md:7` line and the troubleshooting row naming exit 6 and the `details.migrations.*` paths);
`5f1c011` wired the e2e for the panel. The machine-readable half is still open and is **RR36-001**:
`api/openapi.json` — which `README.md:112` and `skills/smush-app-development/references/api.md:16` present as
the contract — describes `POST /apps/{id}/deployments` with `DeploymentCreateRequest` properties
`{deviceId, generation, rollback, confirm}` (measured `grep -c approveMigration api/openapi.json` = `0` at
this commit and at `HEAD`), documents the 409 only as the generic `#/components/responses/Conflict` with no
`details` note, and `httpx.DecodeJSON` runs `DisallowUnknownFields` (`internal/httpx/httpx.go:335`), so the
spec is the only place a caller can learn the body grammar.

**Not filed.** The audit event and the 409 share one `details` map (`deploy.go:215,:222`), so the approval
record cannot say which device was approved — that is `RR37-001`, filed by rereview-37 and fixed out of range
in `5a863f9` (the +4/-1 drift in this file), whose remedy also puts `device` in the client echo, harmless for
an admin-scoped route where the caller named the device.

## Q2 — `b8e275b` `TestProblemCodesAreConstants`: sound for its class, three blind spots, one false sentence

The gate is real, and it would have caught the bug it exists for. It derives the allowed vocabulary by parsing
this package's constants (`internal/httpx/codes_gate_test.go:33,:104-131`), walks `internal` with `WalkDir`
(`:35-39`), skips `_test.go` and itself (`:46-51`), and for each file checks keyed `Code:` values in
`Problem` composite literals (`:186-206`) plus the first argument of any call that resolves to `Errorf` in this
package or `httpx.Errorf` elsewhere (`:207-214`, `isHTTPXErrorf` at `:235-245`), so `fmt.Errorf` and other
packages' `Errorf` are correctly ignored; a `BasicLit` test-file exclusion keeps a documented bad example from
tripping it, and `checked == 0` fails (`:62-64`) — the walk covers 157 non-test files (measured with `find`).
Probes, all at the reviewed commit:

| injected | result |
|---|---|
| the pre-fix `&httpx.Problem{Status: 409, Code: "MIGRATION_APPROVAL_REQUIRED", …}` restored at `deploy.go:213` | **FAIL** quoting RR35-001 verbatim ("hard-codes the non-protocol code …") |
| `httpx.Errorf("INVENTED_CODE", …)` in `deploy_routes.go` | **FAIL** (the positional call form is caught) |
| `httpx.Errorf(httpx.CodeNotFound, …)` in `cmd/smush/main.go` | PASS — `cmd/` and `scripts/` are outside the walk |
| `code := "NOT_IN_PROTOCOL"; &httpx.Problem{Code: code}` | PASS — only literals are inspected |
| `const CodeProbe = "PROBE_NOT_IN_PROTOCOL"` + `httpx.Errorf(CodeProbe, …)` | PASS — see RR36-003 |

The literal half of the class is genuinely gated; the unkeyed `httpx.Problem{409, "NOT_IN_PROTOCOL", …}` form,
an `x.Code = "…"` assignment and a helper-forwarded code (the repo's own convention:
`internal/build/project.go:76` takes a `code string` parameter, `internal/jobs/worker.go:359` writes
`httpx.Errorf(toProblem(err).Code, …)`) are all invisible, and nothing outside `internal/` is read — today that
is clean (`grep -rn "httpx.Problem{" cmd/ scripts/` is empty), so it is recorded as **RR36-002** rather than a
live bug.

## Q3 — `b8e275b` RR35-004/005/006/008: nothing leaks, the busy class now answers 503, one comment overstates

**Leak question, measured.** `dbErr` (`internal/vault/vault.go:127-131`,
`internal/connections/registry.go:319-324`) keeps the cause inside `%w`, so it reaches the classifier and the
server-side log only: `WriteError` keeps the text server-side in both branches — the busy branch logs it at
`httpx.go:317-318` and the masked default hands it to `logInternal` (`:237`, called at `:320` and `:325`) — and
under `smush serve` that logger is the redacting `obs` handler
(`internal/cli/cmd_serve.go:103-104`, `:183`). Injected texts answered the client as follows — no SQL fragment,
path or mode in any body, and no secret material in any log line (values are bound parameters, and SQLite
never echoes them):

| injected cause | answer to the client |
|---|---|
| `fmt.Errorf("vault: revoke: %w", sqliteBusy)` (`SQLITE_BUSY`) | `503 {"code":"UNAVAILABLE","message":"internal error","retryable":true}` — the behavioural gain of this commit, previously `500` |
| `…database is locked…` | `503 UNAVAILABLE`, `retryable:true` |
| `…constraint failed: RR36 PLAIN FAILURE…` | `500 INTERNAL`, bare message, no `details` |
| `…table secrets already exists…` | `500 INTERNAL` |
| `errors.New("rr36 plain driver failure")` | `500 INTERNAL` |
| `ErrNoSecretVersion` / `ErrUnknownAlias` (outside `dbErr`) | `404` with their own texts, unchanged |

**The comment overstates, RR36-004.** Both kdocs say the wrap lets
"`httpx.IsRetryableDBError` / `store.MapError` … still classify it upstream" (`vault.go:122-124`,
`registry.go:315-317`). The first is true and measured; the second never happens — `MapError`
(`internal/store/errors.go:66-95`) is called only from inside `internal/store`, and neither package imports it.
The same three driver texts, both ways: `UNIQUE constraint failed` → `CONFLICT` via `MapError` vs `500
INTERNAL` here; `FOREIGN KEY constraint failed` → `NOT_FOUND` vs `500`; `NOT NULL constraint failed` →
`INVALID_ARGUMENT` vs `500`. Nothing regressed (both sites answered 500 before the commit) and RR33-004's
verdict survives the refactor, but the sentence promises a mapping the code does not perform. Its sibling in
the same package, `internal/connections/broker_test.go:36-56`, still hard-pins `renderedCode = 500` for *any*
storage failure, so the busy distinction this commit added would be asserted wrongly by the package's own
helper. Recorded for completeness: at write time the shared tree carries an *uncommitted* change
(`internal/httpx/httpx.go`, new `internal/httpx/rr35_004_test.go`, `internal/store/errors.go`) implementing
exactly the type-based `Code() int` classifier rereview-35 suggested — not part of this range, not reviewed here.

**RR35-004/005/006** — the two false sentences rereview-35 named are gone and the text scan's limits are now
stated plainly (`httpx.go:138-146`); `repoFile` (`internal/appconfig/keywords_test.go:199-222`) and both vector tests that use it
(`:239-257`, `:312`) fail on a missing tracked file (`t.Fatalf` at `:217`) and skip only when no `go.mod` lies
above the test directory (`Skipf` at `:211`), probed in both directions (a deleted vector file and a deleted Android asset each FAIL with
the copy's name), and no lane legitimately lacks those paths; the three stale sentences are corrected in the
Android kdoc (`ConfigSchema.kt:40-45`), both vector copies, and the comment rereview-35 quoted, with the Apple
copy left byte-for-byte unchanged (`cmp` clean against `protocol/fixtures/config-schema-vectors.json`, and the
macOS lane runs all 73 cases through it).

## Q4 — `6573895` RR35-002: preview parity holds under a host-level probe, with one asymmetry left

Driven through `new PreviewHost(...).invokeProvider('capabilities.status', …)` (built dist, which is this
commit's code):

| args | preview | Android (`CapabilityBroker.kt`) | Apple (`CapabilityBroker.swift`) |
|---|---|---|---|
| `zz.no`, `outboxx.status`, `log.nope` | `NOT_FOUND` `Unknown capability method: <id>` | `:273-274`, same code, same string | `:968-972`, same code, same string |
| `{}`, `{method:""}`, `{method:"a.b.c"}`, `{method:"db.query",extra:1}` | `INVALID_ARGUMENT` (registry arg schema) | `:311` pattern, then `:273` | `:961` `matchesFullRegex`, then the registry |
| `storage.get` | `ok` `supported:true, configured:true, granted:true, available:true` | `:270-272` | `:973-984` |

Check order is parity too (pattern before registry in all three), `capabilities.status` declares `NOT_FOUND`
(measured from `protocol/capabilities/capabilities.json`), and the `supported:false` branch
(`packages/preview/src/providers/capabilities.ts:112-121`) is pinned by the new
`packages/preview/test/capabilities-status.test.ts:30-53,55-83`, which builds the provider with `storage.get`
filtered out and pins the reason precedence `not_supported` > `not_configured` > `granted:false` — an honest
simulation, since the preview registers all 53 rows. `pnpm --filter @smush/preview test` → 174/174, and the
suite is gating in CI because root `test` covers `./packages/*` (`package.json:11`) inside `make test-ts`
(`Makefile:71-77`), which the Linux core job runs (`linux-core.yml:82-83`); the separate
`--reporter=json` conformance step (`linux-core.yml:99-105`) is non-gating. The README line rereview-35 asked
for is there (`packages/preview/README.md:30-32`).

**RR36-008** records the mirror image: the branch that exists for device parity cannot fire in preview, while
the one method the devices *do* report `supported:false / not_supported` for — `ai.models`, absent from
Android's `SUPPORTED` (`:1160-1180`, 52 of 53) and Apple's `implementedMethods` (`:506-523`, 52 of 53) —
answers `supported:true` here (probed through the same host: `{supported:true, configured:false,
granted:false, available:false}`). The gap is a recorded decision (`protocol/target-gaps.json`,
`docs/DECISIONS.md:587` "recorded rather than hidden") and the console surfaces it, so the filing is narrow:
it is the surviving device-vs-preview divergence in the surface this commit was about.

## Q5 — `9749575`: harnesses and mirrors check out; the ordered query could not run on an installed device

The harness change is right and not cosmetic: every `log.*` row's output schema is `{accepted:true}` (measured
from `protocol/capabilities/log.json`, all four levels, all listing `preview` as a target), and a fake answering
`{written:true}` would be rejected by the mock host's own `validateOutput`
(`packages/testing/src/host.ts:180-189`, mapping a foreign throw at `:194-197`) — which is precisely the failure the old override caused when the
fakes were fixed, and why the overrides had to go in the same commit as the fakes. `pnpm --filter
@smush/testing test` → 98/98; `examples/hello` now asserts `statuses(host)`
(`examples/hello/tests/coverage2.test.ts:84`) so a harness cannot hide a host rejection of the fake's own answer;
`grep -rn "written: true" --include=*.ts --include=*.tsx .` outside the two files that document/refuse it
returns nothing. Mirrors are in sync at the reviewed commit (`diff` of `9749575`'s example file against
`internal/scaffold/templates/idea-inbox/src/main.tsx` at that commit: empty; `scripts/sync-templates.sh
--check` at `HEAD`: "templates and skills are in sync") — this is the gate `RR35-003` is about, and this commit
respected it.

The feature is the problem, and it is **RR36-006**. The commit changed a *shipped* collection definition in
place — `createdAt` added as `required: true` over the template's `{name, stamp}`
(`examples/idea-inbox/src/main.tsx:117` at that commit, inside `ensureIdeas()` at `:107-123`) — and that
function swallows the `CONFLICT` every executor answers for a changed definition (`:120-122`), so on an
installed device the new field is silently absent. Replayed through the preview `db`
provider, which implements the same rules: old declare `ok` → new declare `CONFLICT (collection definition
changed)` → the stamped insert `INVALID_ARGUMENT (unknown field)` → the new `orderBy createdAt`
`INVALID_ARGUMENT (unknown orderBy field)`. The devices enforce the same three rules at their own sites
(`AppCollectionsSqlite.kt:231,:276-279,:476-478`; `AppCollections.swift:184-190,:280-282,:381-384`; preview
`providers/db.ts:472,:400,:218`), so on an installed device both halves of the new feature fail at first use: the capture's
`db.insert` carrying `createdAt` (`:67`) and `refresh()`'s ordered `db.query` (`:130-135`) — the screen shows
nothing new and saves nothing. `K-03`'s
"destructive changes require the migration preview/confirmation path" (`docs/DECISIONS.md:168`) has no
in-product implementation yet, so an example must not exercise a change that needs one. The commit's own suite
could not see it (next question). **Closed out of range** by `0f5d3f7`: `createdAt` is indexed but not
required, the page probes `db.collections()` and stamps/orders only when the stored collection declares it,
with an unordered fallback — verified in `HEAD`'s source and registered at `docs/TEST-MATRIX.md:208`.

**RR36-007** is the mechanism that let it through: the mock fake validated the `orderBy` *clause* but not
whether the field was declared (`packages/testing/src/db.ts:172-185` at this commit — `checkOrderBy(orderBy)` takes no collection
argument, while `where` does get a declaredness check at `:219-221` of the same file), so a probe against the build those commits shipped gave `{field:'createdAt'}` on a collection
without that column → **rows returned, in `id` order, no throw**, where preview (`providers/db.ts:400-404`),
Android (`AppCollectionsSqlite.kt:276-279`) and Apple (`AppCollections.swift:280-282`) all answer
`INVALID_ARGUMENT`. Same fake-vs-host family as
`RR34-006`/`RR35-002` (the third and fourth sites of it, per `docs/TEST-MATRIX.md:226`). **Closed out of
range** by `237837f`, which threads the collection through and adopts the hosts' messages verbatim
(`HEAD:packages/testing/src/db.ts:272-292`).

## Q6 — `cfa362b` LiveTLS warm-up: security assertions intact, and the compile risk is now discharged by execution

The helper is test-only (`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/LiveTLSTests.swift:62-131`,
`@Suite(.serialized)` over a `private struct`, so nothing ships) and touches no assertion: the retry wraps only
the `beforeTest` warm-up, `serverRequest` and `beginPairingBootstrap` are not retried (one call site each), the
redirect/origin/self-signed/pin-mismatch assertions and their nonce journals are unchanged apart from
case-prefix plumbing, and the journals stay sound because they are per-path (`scripts/livetls/main.go:761-767`
keys on `r.URL.Path`) while the warm-up uses `/api/v1/info` — and `followRedirectsPolicy = .never` (`:114`)
means the warm-up cannot manufacture a redirect entry. `scripts/livetls` refuses to run its probe under a
`-pin` value, so an injected pin would have failed loudly rather than succeeding vacuously; that trap belongs to
the follow-up commit, not this one.

The security question is whether retrying `.secureConnectionFailed` can turn a TLS failure into a pass, or into
a lie. It cannot pass anything: every case asserts a *refusal*, and an exhausted budget ends in
`XCTFail("TLS warm-up failed after N attempts …")` (`:127-129`). It can mislabel. `isColdStart` accepts
-1200 with a `-9816` stream detail (`:78-84`), and a *rejected pin* surfaces as
`URLError(secureConnectionFailed)` on exactly the cancel path this file documents for
`testMismatchedPinRejectedWithPinMismatchError` (`:403-407`: `-1200` with `_kCFStreamErrorCodeKey=-9816`
"while the pin validator is rejecting"); `APIClient.swift:1543-1556` only promotes `state.takeTrustError()` to
the authoritative error **at completion**, which the warm-up's cancel path never reaches. So a `SmushTLSPin`
regression would be reported as a warm-up failure after ~150 s instead of a pin failure after 50 ms. The
worst case is bounded: the budget is checked before each attempt (`:118-121`) and each attempt is capped by
`timeoutIntervalForResource = 30 s` (`:108`), so one iteration costs ≤180 s against the 300 s default
execution allowance the watch core step itself sets (`apple-simulator.yml:749`, with `-test-iterations 2` one
line above at `:748`) — inside the allowance, so no kill, and the maximum allowance is 600 s anyway. Recorded
as **RR36-005** with a concrete tightening. The cause is fixed out of range: `8887a4c` gave the live TLS server
an explicit 60 s handshake budget (measuring 30 s ok / 65 s severed), which makes this retry belt-and-braces,
and `05c4c45` implemented the note's follow-up 2 (log dumped on failure).

**Compile risk: measured, not reasoned.** No Swift toolchain here, so this is CI evidence. `cfa362b` had no run
of its own, but three heads containing it concluded on Apple lanes: the macOS host lane `47475453719`
(`6573895`) **success** with 8 `LiveTLSTests` case-pass lines in its log; the Apple Simulator lane
`47475453748` (`6573895`) **success**, where the watch core step's log shows every case passing on *iteration 1*
in 0.033–0.173 s; and `47476751616` (`61bfad6`) **success**, same shape. Both Apple logs contain **zero**
`Iteration 2 of 2` lines, so nothing was retried and nothing was masked, and both lanes compile the file under
`SWIFT_STRICT_CONCURRENCY=complete` with `SWIFT_VERSION = 6.0` (`clients/apple/project.yml:26,:34`). The new
constructs are also precedented in the same file (`Task.sleep(for:)`, `ContinuousClock.now`, `Duration`,
`XCTAssertEqual(Int?, Int)`), and the additions themselves are `static let` Sendables, a `private struct`
holding two `String`s (implicitly `Sendable`, so `attempt & state` crossing the `@Sendable` completion closure
is sound) and one `try await clock.sleep`.

## Q7 — spot-checks: `789d5d8`, `989d8fb`, `24e81cc`, `f196cb4` and the docs commits

`789d5d8` — verified end to end, not by reading: through the built `createMockHost`, `log.info {}` →
`{accepted:true}`, `log.info {level:"TRACE"}` → `INVALID_ARGUMENT`, and `dbFakes()`' insert mints a UUID-shaped
id matching the registry's `^id:[0-9a-f]{32}$` (`packages/testing/src/db.ts:152-163`), refuses a caller-supplied
`id` *before* field validation (`:289-303`, the same order Apple's `recordForInsert` uses at
`AppCollections.swift:351-389`) and answers `CONFLICT` on a duplicate name (`:305`);
`packages/testing/test/registry-results.test.ts:44` validates 31 faked methods against their output schemas
(count re-measured through the dist). Two mock-fidelity residues, filed as **RR36-009**: cyclic `data` throws a
raw `TypeError: Converting circular structure to JSON` (`fakes.ts:496` stringifies outside any guard; probed)
where the preview provider answers `INVALID_ARGUMENT … contains a circular reference`
(`providers/log.ts:143-153,:187-193`) — a code `log.info` does declare, so the mock host's own mapping of a
non-`FakeError` throw to `INTERNAL` (`host.ts:190-196`) reports a caller bug as a server fault; and
`DEFAULT_LOG_RING = 1000` (`fakes.ts:455`) exceeds every host it stands in for (preview host trims at 500,
`packages/preview/src/host.ts:17`; Apple at 200, `CapabilityBroker.swift:86`), so a test can assert the 600th
line survives a call a device had already trimmed. The registry declares no `limit` key for `log.*`, so these
bounds are the hosts' own conventions.

`989d8fb` — an unsupported component inside a `Button` now yields the placeholder instead of a silently
label-less button (`examples/a2ui/src/a2ui.ts:187-191,:410-418`, with `buttonLabel` reading it back at
`:439-449`); the example suite is 30/30, and both fixtures are current: `scripts/regen-sdk-fixture.sh --check`
→ "sdk-a2ui fixture matches fresh build", `scripts/regen-a2ui-android-fixture.sh --check` → "a2ui androidTest
bundle matches a fresh build", `cmp` of the fixture against the Android asset silent. Mirror in sync
(`git diff 989d8fb HEAD -- examples/a2ui` empty).

`24e81cc` — the one behaviour change hidden in a docs commit is the IPv6 re-bracketing in `NormaliseOrigin`
(`internal/connections/registry.go:188-190`): an `http://`-scheme origin whose host is a bare IPv6 literal with
the default port dropped previously produced `http://0:0:0:0:0:0:0:1`, which `url.Parse` rejects, so the *whole*
save failed with `INTERNAL` instead of a field-level `INVALID_ARGUMENT` — rereview-35's own measured 500 on
`http://::1` was this bug seen from the other side, and that review explicitly declined to file it. Table
re-probed: `http://::1` → `https://[::1]`; `http://::1:8443` → `https://[::1]:8443`; `http://[::1]` and
`https://[fe80::1]` unchanged; `http://[::1]%25eth0` refused with "does not name a host". Tests green
(`./internal/connections/` `ok`, `-race` `ok`), and its coverage claims re-measure honestly: `internal/config`
**96.4 %** exactly as written, `internal/connections` 98.6 % now against 98.8 % claimed then, the delta being
this range's own +14 `dbErr` lines.

`f196cb4` — the pin table re-resolved independently, no cached value trusted: nine rows checked with
`gh api …/git/ref/tags/<v>` (+ `git/tags/<sha>` where annotated) and all match the doc, including the two that
need peeling (`gradle/actions@v6.4.1` is tag object `7296c772…` peeling to commit `8da46b53…`, exactly what the
row says, and `actions/setup-java@v6.3.0` → `d1374f8a…`); the counts reproduce to the digit (79 SHA-pinned
`uses:` occurrences, 0 version-pinned external uses, 20 `persist-credentials: false`, 0
`pull_request_target`), and every SHA resolves as a commit object. The doc's framing — evidence gathered,
verdict explicitly not taken — matches its text.

`c2bba82`, `4a155ad`, `16ee9be` — `c2bba82`'s "1556 tests" is the same count `07359db`'s CI showed; `16ee9be`
records `verify: no steps have run yet` truthfully; `4a155ad`'s CI paragraph is re-checked in Q8, and its
"no run exists at `cfa362b`/`b8e275b`" is still accurate. Its coverage-sweep refresh holds: no package moved
backwards since the earlier file, and the two figures this review re-measured (config, connections) agree with
it modulo later commits' added lines.

## Q8 — CI and register bookkeeping

`b8e275b` has **no workflow run of its own** (`gh run list --branch main -L 100` has no row whose `headSha`
starts `b8e275b`); the first head containing it is `61bfad6`, where Linux core `47476751608`, Android,
Security, Apple core and Apple Simulator all concluded **success** — so this range's Go changes do have a CI
verdict, just one commit later, and this review also re-ran them locally (`-race`, five packages, all `ok`;
`./internal/api/` `ok`). `6573895` is the range's anchored evidence: Linux core `47475453730` **success** (the
new preview pin, both fixture jobs, the recursive example suites and the template-sync gate), Apple Simulator
`47475453748` **success** (Q6), macOS host `47475453719` **success**, Android `47475453729`, Security
`47475453709` and all four Apple core jobs **success**. The register is honest about what was and was not
verifiable at the time it was written (`docs/THREAT-MODEL.md:260-267` marks RR35-001/004/005/008 FIXED "at a
local HEAD, no run yet"), which is the disposition RR35-003 asked for; the CI-side guard it still wants is why
RR35-003 stays open. rereview-37 (`3eed225`) has since registered the out-of-range fixes.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR36-001 | Low | `api/openapi.json` (`DeploymentCreateRequest`; `POST /apps/{id}/deployments` → `#/components/responses/Conflict`) with `internal/releases/deploy_routes.go:54,66,83-88` | This commit made the migration-approval verdict contractual — `CONFLICT`/409 plus `details.reason`, advertised in the handler kdoc and (out of range) in `docs/cli.md` and both skill rows — but the published contract cannot express it. `grep -c approveMigration api/openapi.json` is `0` at this commit *and* at `HEAD`; the request schema's properties are `{deviceId, generation, rollback, confirm}`; the 409 is the bare generic `Conflict` response, with nothing naming `details.reason` as the branch point. Because `httpx.DecodeJSON` runs `DisallowUnknownFields` (`internal/httpx/httpx.go:259`), the spec is where a caller learns the body grammar, and `README.md:112` / `skills/smush-app-development/references/api.md:16` call that file the contract — so an OpenAPI-generated control-plane client hits a documented 409 with no documented way out, which is RR34-007→RR35-001's documentation-drift class on the request side. Nothing gates it: `internal/api/openapi_test.go` proves *response* fields exist in schemas (`TestOpenAPIStructFieldsExistInSchemas`, `TestOpenAPIErrorSchemaCoversEmittedCodes`) and compares the *enum* (`:344-386`), but never a documented request body against the struct the handler decodes. | Add `"approveMigration": {"type":"boolean","description":"Send true to accept a storage-schema downgrade; without it the call answers 409 CONFLICT with error.details.reason == \"migration_approval_required\"."}` to `DeploymentCreateRequest` and say the same in the 409's description. Close the class the way RR35-001's half was closed: extend the existing reflection helper to the `*Request` schemas, asserting every json tag a handler decodes appears in the spec, or pin `DeploymentCreateRequest`'s property set in a test. |
| RR36-002 | Info | `internal/httpx/codes_gate_test.go:35-39,46-51,186-214` | The gate's reach is narrower than the claim it protects (`:5-12`: "the code vocabulary of this repository is exactly the `Code*` constants"). Measured: an emission in `cmd/` PASSES (the walk root is `internal/`, and `scripts/` is not a Go module anyway); a `Problem` whose `Code` comes from a variable PASSES; an unkeyed `httpx.Problem{409, "NOT_IN_PROTOCOL", …}` and a later `p.Code = "…"` are not inspected; and the repo's established style forwards a *computed* code through a helper (`internal/build/project.go:76` takes `code string`, `internal/jobs/worker.go:359` writes `httpx.Errorf(toProblem(err).Code, …)`), which is exactly where such a value would arrive. Nothing is broken today (`grep -rn "httpx.Problem{" cmd/ scripts/` → empty), so this is a scope note on a working guard rather than a defect. | Walk `cmd/` too (the walk already tolerates absent roots), and treat an unkeyed `httpx.Problem` literal plus `x.Code = <literal>` as checkable positions. If the blind spots stay, list them in the header comment so no future reader treats the guard as exhaustive over non-literals. |
| RR36-003 | Low | `internal/httpx/codes_gate_test.go:104-131` (esp. `:106-108`) with `internal/httpx/httpx.go:14-29` | The promotion half of the class is unpinned, and the comment claims otherwise: `declaredProblemCodes` says the parsed set "is checked to be the vocabulary `Status()` and the SDK already promise", but nothing reads `error.v1.json`, `Status()` or the TS side — the only extra assertion is the three-name `must` map at `:115`. Probed: add `const CodeProbe = "PROBE_NOT_IN_PROTOCOL"` to `httpx.go` and emit `httpx.Errorf(CodeProbe, …)` from `deploy_routes.go:87` → the gate PASSES, `TestOpenAPISmushErrorMatchesProtocolSchema` PASSES (it compares spec↔`error.v1.json`, never the Go set), `TestOpenAPIEmittedCodesDocumented` PASSES (its table is hardcoded), and feeding that response to `@smush/client` gives `code="INTERNAL" details=undefined` — RR35-001's symptom, entered through the door this fix opened: a constant promoted without the enum/`Status()`/client steps is the same bug with a nicer name. | In the same test, `os.ReadFile(filepath.Join(root, "protocol", "schemas", "error.v1.json"))` and assert the parsed constant values equal its `enum` exactly (extra *and* missing both fail), plus that `Status()` has an explicit `case` for each. That is one file read, and it is the Go twin of what `packages/protocol/test/schema-keywords.test.ts` already pins for `ERROR_CODES`. |
| RR36-004 | Info | `internal/vault/vault.go:122-124`, `internal/connections/registry.go:315-317` (with `internal/store/errors.go:66-95`, `internal/connections/broker_test.go:32-38`) | Both new `dbErr` kdocs say the wrap exists so "`httpx.IsRetryableDBError` / `store.MapError` can still classify it upstream". The first is true and measured (a `SQLITE_BUSY` wrap now answers `503 UNAVAILABLE` + `retryable:true` where the same call answered `500` before — RR33-004's verdict survives the refactor); the second never happens, because `MapError` runs only inside `internal/store` and neither package imports it. Same driver texts, measured both ways: `UNIQUE constraint failed` → `CONFLICT` via `MapError` vs `500 INTERNAL` here, `FOREIGN KEY constraint failed` → `NOT_FOUND` vs `500`, `NOT NULL constraint failed` → `INVALID_ARGUMENT` vs `500`. No regression (both sites answered 500 before) and no leak either way — every probe body was the masked `internal error` and the cause went only to the redacting logger (`internal/cli/cmd_serve.go:103-104`) — but the comment promises a classification the code does not do, and the connections helper this commit left in place asserts 500 for *any* storage error by design (`broker_test.go:32-35`, the check at `:44`), which leaves the new 503 verdict with no test surface in that package and would fail a busy-injection case for the wrong reason. | Reword both comments to what actually happens ("so `httpx.IsRetryableDBError` can still see the lock case; other driver failures stay `INTERNAL`"), or apply `store.MapError` inside `dbErr` and add one test per new verdict. Have `renderedCode` parse `{"error":{"code":…}}` instead of hardcoding 500. |
| RR36-005 | Info | `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/LiveTLSTests.swift:78-84,108,116-129`, `docs/research/watchos-livetls-flake.md:149-152` | The warm-up cannot make a broken TLS path pass, but it can rename the failure: `isColdStart` accepts -1200 with a `-9816` stream detail, and this file's own comment for `testMismatchedPinRejectedWithPinMismatchError` (`:403-407`) documents that a *rejected pin* arrives as exactly `-1200`/`-9816` on the cancel path, because `APIClient.swift:1543-1556` promotes the recorded trust error only at completion. A `SmushTLSPin` regression would therefore print `TLS warm-up failed after 5 attempts … 150 s` instead of the pin error, on a step that then retries once (`apple-simulator.yml:748`), costing ≤180 s of the 300 s allowance it sets at `:749` — slow and mislabelled, not green. The mitigation is now partly redundant by design: the cause is fixed out of range (`8887a4c`, explicit 60 s server handshake budget). | Before deciding to retry, drain `state.takeTrustError()` (or read `lastTrustError()`) and rethrow it when set, so a pin failure keeps the error that names the pin; and bound the loop by remaining budget minus one request timeout (`while clock.measure(start..<now) < budget - warmUpAttemptTimeout`) so the wall clock is capped by construction. Then take the note's own follow-up 4: drop `-retry-tests-on-failure` from the core steps now that the server has a real handshake budget. |
| RR36-006 | Low | `examples/idea-inbox/src/main.tsx:67,107-123,130-135` (as shipped at `9749575`), `internal/scaffold/templates/idea-inbox/src/main.tsx` (same lines) | The commit gave the example a newest-first query by changing a *shipped* collection definition in place — `createdAt` as `required: true` over the template's `{name, stamp}` — while `ensureIdeas()` swallows the `CONFLICT` every executor answers for a changed definition, and kept the query unconditional. Measured through the preview `db` provider (same rules as the devices): old declare `ok`, new declare `CONFLICT "collection definition changed"`, stamped insert `INVALID_ARGUMENT "unknown field"`, `orderBy createdAt` `INVALID_ARGUMENT "unknown orderBy field"`, with the devices enforcing the same three rules (`AppCollectionsSqlite.kt:231,:276-279,:476-478`; `AppCollections.swift:184-190,:280-282,:381-384`; preview `providers/db.ts:472,:400,:218`). On a clean install the example is fine; on an installed device the capture (`main.tsx:67`) and the ordered list (`:130-135`) both fail. `K-03` ("destructive changes require the migration preview/confirmation path", `docs/DECISIONS.md:168`) has no in-product path yet, so an example must not depend on one. **Closed out of range** by `0f5d3f7` — `createdAt` indexed-not-required, presence probed via `db.collections()`, unstamped and unordered fallbacks, `main.test.ts` driving both, templates synced (registered at `docs/TEST-MATRIX.md:208`). | Keep the shipped field list, add fields as optional, and never treat a swallowed `CONFLICT` as "exists". Probe `db.collections()` before ordering by a new field. If an example genuinely needs a definition change, `smush migrations preview` is the documented route — worth one sentence in `docs/AGENT-WORKFLOW.md`'s example rules so the next writer does not rediscover this. |
| RR36-007 | Info | `packages/testing/src/db.ts:172-185` (at `9749575`/`b8e275b`), cf. the `where` check at `:219-221` | `dbFakes` validated the `orderBy` clause's *shape* and never whether the field is declared, so an ordered query that no device would run looked healthy: probed against the build those commits shipped, `insert` + `query` with `orderBy:{field:'createdAt'}` on a collection declaring only `{name, stamp}` → **rows returned** (in `id` order), no throw, where preview (`providers/db.ts:400-404`), Android (`AppCollectionsSqlite.kt:276-279`) and Apple (`AppCollections.swift:280-282`) all answer `INVALID_ARGUMENT`, and the preview suite pins that refusal at `packages/preview/test/db.test.ts:485-490`. Fourth site of the fake-vs-host family after `RR34-006`/`RR35-002` (see the row at `docs/TEST-MATRIX.md:226`), and the direct reason RR36-006 reached `main` with a green suite. **Closed out of range** by `237837f` with the hosts' messages verbatim (`HEAD:packages/testing/src/db.ts:272-292`). | Fixed. The rule the fix encodes deserves one line in `docs/TEST-MATRIX.md`'s fake-fidelity note: a fake must refuse what the executors refuse, so any new executor-side argument rule lands in `@smush/testing` in the same commit — the same sentence RR34-006's closure wanted for `limit`. |
| RR36-008 | Info | `packages/preview/src/providers/capabilities.ts:100-121`, `packages/preview/test/capabilities-status.test.ts:55-83` (with `clients/android/.../CapabilityBroker.kt:1160-1180`, `clients/apple/.../CapabilityBroker.swift:506-523`, `protocol/target-gaps.json`) | The parity fix is right, and its second branch is unreachable in the one place agents actually run: the preview registers all 53 rows, so `supported:false` exists only as the filtered-catalog test, while the method the devices genuinely report `supported:false / not_supported` for — `ai.models`, missing from Android's `SUPPORTED` (52 of 53) and Apple's `implementedMethods` (52 of 53) — answers `supported:true` in preview (probed through `PreviewHost`). The gap is a recorded decision, not an oversight (`protocol/target-gaps.json`; `docs/DECISIONS.md:587` "recorded rather than hidden", surfaced in the console's SDK page), so this is not a bug report: it is the surviving preview-vs-device divergence in the exact surface this commit set out to align, and an agent that feature-detects `ai.models` in preview will ship a call a watch refuses with `UNAVAILABLE`. | Let the preview's status answer consult the recorded gaps — subtract the methods `protocol/target-gaps.json` lists for the session's target, or a one-row `PREVIEW_UNSUPPORTED` set with a citation — so `capabilities.status('ai.models')` says `supported:false, reason:"not_supported"` like both hosts and the `supported:false` branch exists for a real reason; add that case to the new test. |
| RR36-009 | Info | `packages/testing/src/fakes.ts:496` (`serialized = JSON.stringify(args["data"])`), `:455` (`DEFAULT_LOG_RING = 1000`) | `789d5d8` made the `log.*` fakes registry-shaped for their *result* (probed: `{accepted:true}`; `level` enum → `INVALID_ARGUMENT`; 31 methods validated against their output schemas) but left two argument-side shapes diverging from the platforms they stand in for. A cyclic `data` throws a bare `TypeError: Converting circular structure to JSON` out of the fake (probed), which the mock host reports as `INTERNAL` (`host.ts:190-196`) — a caller bug answered with a non-retryable server-fault code — where the preview provider answers `INVALID_ARGUMENT "log.info: data contains a circular reference"` (`providers/log.ts:143-153,:187-193`), the code the registry does declare for these methods. And the ring defaults to 1000 lines where the preview host trims at 500 (`packages/preview/src/host.ts:17`) and Apple at 200 (`CapabilityBroker.swift:86`), so a test can assert history a device had already dropped; neither bound is registry-declared (no `limit` key on `log.*`), so the fake is free to differ, but it currently differs upward. | Guard the stringify and `fail("INVALID_ARGUMENT", \`log.${level}: data contains a circular reference\`)`, matching the preview wording (or reuse that provider's `validateJsonValue`); and make the fake's default the smallest bound it models, or take it from an option and name in the doc comment which host it imitates. |
| RR36-010 | Info | `docs/research/watchos-livetls-flake.md:19` (as written at `cfa362b`), `.github/workflows/apple-simulator.yml:386-387,748-749,881-882` | Three small things on the same commit, recorded rather than escalated: (a) the note's `LiveTLSTests.swift:185` pin matched the file at its parent (verified: `16ee9be`'s line 185 *is* the quoted `XCTFail`), but the commit's own +100 lines moved that assertion to `:216` and there are now four of them, so the reader who follows the pointer lands on a different case — cite the assertion text plus the case name, as RR35-006 asked for elsewhere; (b) the note defers "drop the retry flags" to a follow-up, and three runs' worth of green evidence now exists with zero `Iteration 2 of 2` lines, so the flags are masking nothing today while still able to hide a recurrence; (c) the warm-up adds one `/api/v1/info` request per case, which the per-path journals ignore (correct) but which also means the harness output the note wants as evidence (follow-up 2) does not mention the warm-up at all — `05c4c45`'s log dump is where that will show up. | Re-pin (a) or quote the assertion instead of the line number; take (b) now that `8887a4c` fixed the cause — remove `-retry-tests-on-failure` from the core steps and record the retried-case list the next time the lane goes green; note in (c)'s follow-up that a warm-up line in the dumped log is expected. |

**Verdicts.** `b8e275b` **closes RR35-001** (409 + `details.reason` verified end to end through the built
client; exit 6 mapped, pinned and documented; the class gated, with the pre-fix shape reproduced as a FAIL),
**closes RR35-004's two false comments**, **RR35-005** (guard fails on missing, probed both ways) and
**RR35-006** (three sentences corrected, Apple copy untouched), and **closes RR35-008** (cause preserved,
nothing reaches the client or the log in any probe, the busy class upgraded to 503) — leaving RR36-001 (the
contract cannot express the approval), RR36-002/003 (gate reach, and an unpinned-and-misdescribed promotion
half) and RR36-004 (the `MapError` sentence plus the 500-pinning helper) as residues. `6573895` **closes
RR35-002** on a host-level probe with the native message texts matched, with RR36-008 recording the `ai.models`
asymmetry that its new branch cannot reach. `9749575` is right on harnesses and mirrors and wrong on its
feature: RR36-006 (closed out of range by `0f5d3f7`) with RR36-007 (closed by `237837f`) as the reason the
suite did not see it. `cfa362b` is sound and now executed on three Apple lanes rather than assumed, with
RR36-005/010 recording the mislabel and the follow-ups owed. `789d5d8`, `989d8fb` and `24e81cc` hold up under
the probes — RR36-009 for two `log.*` fake shapes, and the IPv6 re-bracketing is a real bug fix, correctly
tested, that belonged in a code commit rather than a docs sweep. `f196cb4`, `c2bba82`, `4a155ad` and `16ee9be`
say what they did: nine re-resolved pins, the 79/0/20/0 counts and six CI verdicts agree with them. **No
Critical or High finding in this range.**

## Checks run

- Range reading: `git show --stat` and full `git show` for all eleven commits; enclosing functions read whole
  (`deploy.go:180-245`, `deploy_routes.go:50-92`, `httpx.go:44-80,130-170,230-245,255-270,300-330`,
  `codes_gate_test.go` entire, `openapi_test.go:240-280,300-420`, `vault.go:115-190`,
  `registry.go:170-200,305-345`, `broker_test.go:20-60`, `keywords_test.go:190-330`,
  `providers/capabilities.ts:60-135`, `providers/db.ts` (the three enforcement sites), `providers/log.ts:140-200`,
  `fakes.ts:455-520`, `host.ts:160-200,400-435`, `db.ts` at both revisions, `LiveTLSTests.swift:40-140,395-415`,
  `APIClient.swift:1530-1560`, `AppCollections.swift:170-200,270-290,340-400`,
  `AppCollectionsSqlite.kt:225-285,470-485`, `CapabilityBroker.kt:993-1040,1160-1185`,
  `CapabilityBroker.swift:80-90,500-525,920-1000`, `main.tsx` at both revisions, `actionlint.sh`,
  `scripts/livetls/main.go:55-70,280-300,745-775`); byte-identity of each reviewed path against the drifted
  `HEAD`, with every drift attributed to a named out-of-range commit in the header.
- Go (shared lock, one package set at a time): `go test -count=1 ./internal/httpx/ ./internal/releases/
  ./internal/vault/ ./internal/connections/ ./internal/appconfig/` → `ok 0.6 / 4.8 / 22.4 / 16.4 / 12.0 s`;
  `./internal/api/` → `ok 75.8 s`; the first five under `-race -p 1` → `ok 2.0 / 4.8 / 22.4 / 16.4 / 12.2 s`;
  `-cover` → `internal/config 96.4 %`, `internal/connections 98.6 %`; `gofmt -l` over the six reviewed Go dirs
  → no output; `go vet` on five of them → silent.
- Gate probes (temporary files in a clean worktree at `b8e275b`, each deleted after its run): the five rows of
  Q2's table.
- Error-surface probes: a temporary `internal/releases` test driving `httpx.WriteError` with `Deploy`'s fields
  through the built `@smush/client` (Q1), and a temporary `internal/vault` test pairing `store.MapError` with
  `httpx.WriteError` over five injected driver texts (Q3's table). Both files deleted.
- TS: `pnpm typecheck` → no `error TS`; `pnpm test` (workspace) → green; per package: preview 174/174,
  testing 98/98, client 37/37, protocol 97/97, runtime 59/59; per example: a2ui 30/30, idea-inbox 23/23.
  Built-dist probes: `PreviewHost.invokeProvider('capabilities.status')` over eleven arg shapes (Q4's table),
  `createCapabilitiesMethods` with a filtered catalog and with `ai.models` alone, the preview `db` provider
  replaying the idea-inbox upgrade sequence, and `createMockHost` with `logFakes()`/`dbFakes()` for the cyclic
  data, undeclared-`orderBy`, duplicate-name and `id`-mint cases.
- Contracts and fixtures: `node protocol/capabilities/check.mjs` (53 methods, OK), `pnpm sdk:check` (pin +
  mirrors in sync), `scripts/regen-sdk-fixture.sh --check`, `scripts/regen-a2ui-android-fixture.sh --check`,
  `scripts/sync-templates.sh --check` → "templates and skills are in sync", `cmp` of the two
  `config-schema-vectors.json` copies and of the Android asset against the fixture, `python3` reads of
  `protocol/capabilities/{log,capabilities,ai}.json` for output schemas, error lists and targets, and a repo-wide
  grep for `written: true` outside the one test that refuses it.
- Action pins (`f196cb4`): `gh api repos/<owner>/<repo>/git/ref/tags/<v>` and `git/tags/<sha>` for nine rows —
  `checkout@v7.0.1` → `3d3c42e…`, `setup-java@v6.3.0` → `d1374f8…`, `setup-go@v6.4.0` → `14d3dc3…`,
  `setup-node@v7.0.0` → `86c115b…`, `cache@v6.1.0` → `00c5e94…`, `upload-artifact@v6.6.1` → `3c38aa0…`,
  `download-artifact@v7.1.0` → `87d9a5f…`, `gradle/actions@v6.4.1` → tag `7296c772…` peeling to commit
  `8da46b53…` — all matching the table; plus the file-level counts (79 / 0 / 20 / 0) reproduced with grep.
- CI: `gh run list --branch main --json databaseId,name,headSha,conclusion` (100 rows, confirming no run at
  `b8e275b`) and `gh run view --log` for `47475453730`, `47475453748`, `47475453719`, `47476751608`,
  `47476751616`, `47472250465`, `47472250498`, `47472902440` — the `LiveTLSTests` case lines, the per-step
  attribution of the two Apple passes, the `Iteration 2 of 2` count of zero in both, and the retried-UI-test
  report steps; `gh api` for the out-of-range fix commits' file lists; `git cat-file -t` to confirm the
  reviewed range is on `origin/main`.
- `gitleaks dir docs/reviews/rereview-36.md --no-banner` → no leaks (see NOTES).
- Not run: Swift/XCTest and Gradle locally (no toolchain — the Apple and Android lanes are the evidence, and
  both concluded success inside this range), `make verify` in full, any device or simulator path, the
  `e2e-preview` browser suite, and `go test ./internal/skills/` (untouched in this range).
- NOTES. Nothing outside this document was modified. The shared tree carried other workers' in-flight work
  throughout: at read time `internal/httpx/httpx.go`, `internal/store/errors.go`, `docs/THREAT-MODEL.md` and
  `docs/TEST-MATRIX.md` were dirty (an RR35-004 type-based classifier, uncommitted, not reviewed here), and
  `examples/*`, `packages/testing/src/db.ts`, `protocol/fixtures/bundles/sdk-a2ui/bundle.js` and
  `clients/android/app/src/androidTest/assets/a2ui/bundle.js` changed under the review as `main` advanced to
  `5a863f9`; that is why every Go measurement here ran either in a clean worktree
  (`~/.cache/pi-orch/smush/e2e/wt`, `git worktree add --detach` at the reviewed commit) or in a package no
  worker had open, and every TS probe ran against a built dist with a recorded rebuild time. `gitleaks` on this
  file: no leaks found, and no secret-like strings were introduced.
  `docs/reviews/INDEX.md` and `docs/THREAT-MODEL.md` are outside this worker's file list and were not updated;
  the follow-up that registers these ten rows should also note that rereview-37 (`3eed225`) already covers the
  out-of-range fix wave, that `docs/THREAT-MODEL.md:260-267` still says "no workflow run" for `b8e275b`
  (correct at its writing, superseded by `47476751608`), and that RR36-006/007 are already closed on the
  `main` this document's header describes.
