reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-05
HEAD reviewed = c2bba82 (product commits `b811aa8`, `c49de9d`, `4e520de`, `4196b0c`, `c6b43c3`, `ec42873`, `6018bcc`, `07359db`)
commits under review = `b811aa8` (RR33-004/010/013/014/015, Go), `c49de9d` (Android `<queries>` + inexact-alarm
doc), `4e520de` (RR33-012 RowsAffected + `skills --scope project` without `$HOME`), `4196b0c` (preview
providers against the capability registry), `c6b43c3` (signing empty-chain panic + releases/store coverage),
`ec42873` (RR34-001..005), `6018bcc` (example-app vitest cases, judged only by its CI effect) and
`07359db` (RR34-006..011 + fixture regen).
`main` moved four times while this review ran (`9e9431b`, `aacd9c7`, `24e81cc`, `c2bba82`); every reviewed
file is byte-identical between its own commit and `HEAD` except two, and in both the drift is in an
unrelated function — `git diff 4e520de HEAD -- internal/connections/registry.go` is the 2-line IPv6
`NormaliseOrigin` fix from `24e81cc`, `git diff 07359db HEAD -- packages/testing/src/fakes.ts` is the 87-line
`log.*`/`db` fake change from `789d5d8`, and neither touches `Registry.Delete`'s `RowsAffected` block nor
`checkLimit`. So every measurement below holds for the commits as delivered.

# Independent re-review 35

Scope: the eight commits since rereview-34 that no earlier pass read — the two Go fix waves
(`b811aa8`, `4e520de`), the Android manifest commit (`c49de9d`), the preview-provider fidelity commit
(`4196b0c`), the signing-panic commit (`c6b43c3`), the two fix waves of 2026-12-04 night
(`ec42873`, `07359db`) and the CI effect of the example-test commit (`6018bcc`) — each judged against the
finding it claims to answer (`docs/reviews/rereview-33.md`, `docs/reviews/rereview-34.md`) plus a search for
regressions of its own. The brief's seven probes are answered in Q1 (fresh-server sync), Q2 (Apple gate vs
`check`, line by line, plus the Apple lane verdicts), Q3 (the actionlint version-forgery cache probe),
Q4 (client error codes vs what the Go server actually emits; preview describe/status vs
`CapabilityBroker.kt`), Q5 (the busy-DB classifier) and Q7 (the lint claim re-measured).

Method: read each diff with its enclosing function, then reproduce behaviour rather than reason about it —
five `httpx.WriteError` probes through a scratch `package main` in the module (the guest-text/lock-phrase
question), two `go test -race` batches and one `-cover` run under the shared lock, a temporary
`internal/releases` test in a clean worktree replayed against `d2457c8` (the pre-fix head) to see the actual
panic, four `scripts/actionlint.sh` tamper runs against a throwaway `SMUSH_TOOLS_DIR` (forged `1.7.120`
banner, stderr-only banner, junk banner, empty banner) plus three minimal-`PATH` runs and two forged-`uname`
platform runs, `protocol/capabilities/check.mjs` copied to a scratch dir with a cyclic-`$def` registry and a
second non-conforming file beside it, the built `@smush/client` and `@smush/protocol` dists driven directly
from node (the closed-set vectors and `validateWithSchema` with a boolean root), a temporary preview vitest
probe that dumps eleven `capabilities.describe`/`status` calls, Gradle `:app:lintDebug` and the full
`:core:test :app:testDebugUnitTest` in the clean Android worktree, a JDK probe of the API-guard union
regex over nine call shapes, a scan of all three registry mirrors (`protocol/capabilities`,
`CAPABILITY_INFO_LINES`, `registryMetadata`, `PREVIEW_REGISTRY_ROWS`) field by field, `cmp` of the parity
fixtures and their Apple copy, the repo's own `sync-templates.sh --check`, `regen-*-fixture.sh --check`,
`sdk:check`, `pnpm typecheck` and `gh` for the lane verdicts. Swift/XCTest was not run locally (no Apple
toolchain here), so every Apple statement is the committed source or the macOS lane's own log. No
emulator, device or simulator result is claimed. Scratch lived in `.work-rr35/`, `/tmp/rr35*` and two
throwaway files inside clean worktrees (all deleted); nothing in the shared tree outside this document was
touched.

## Q1 — `c6b43c3` the empty signing chain: CLOSED, and the panic is real on the path the message names

The defect and the fix are one line apart from what the message says. `RotationStatements`
(`internal/releases/signing.go:260`) truncated the chain to `w = min(len(ids), maxTrustChain)` and then
`make([]RotationStatement, 0, w-1)` at `:265`, so `w == 0` is `make(..., -1)` — `panic: runtime error:
makeslice: cap out of range`. `chainFromActive` (`:143-177`) returns no ids whenever no key row has
`status = 'active'`, which is exactly the state of a server that has never published a release: keys are
created by the first `EnsureKey` (`internal/releases/generations.go:82`, i.e. the first generation), and
pairing never touches the signer (`grep -rn 'signer\.\|EnsureKey\|ActiveKeyID' internal/pairing/pairing.go`
→ no match), so a paired device can ask before the owner installs a key.

Measured rather than argued. A temporary `internal/releases` test on a clean worktree at `HEAD` built the
stack with `newDeployStack` (which does not create a key — verified: `SELECT COUNT(*) FROM signing_keys` →
0), called `Signer.RotationStatements` and `SyncHandler.Sync`: both return an empty non-nil slice / a payload
whose `trustRoot`, `trustRotations`, `apps` and `grants` all encode as `[]`, never `null`. The same test
against `d2457c8` (`c6b43c3^`, i.e. the pre-fix `signing.go` only) fails with
`panic: runtime error: makeslice: cap out of range [recovered, repanicked]`. The HTTP route itself
(`internal/releases/sync.go:144-157`) has exactly one caller of `Sync`, and the exported method is the same
document the device gets (`sync.go:176-183` already normalised both nils to `[]`, so the fix restores the
intended wire shape rather than inventing one). The commit's own pin, `TestCov4SyncBeforeTheFirstKey`
(`internal/releases/coverage6_test.go:380`), drives the same state and is in the suite.

Completeness: `w < 2` returns `[]RotationStatement{}, nil`, which for `w == 1` is byte-identical to the old
behaviour (the loop `for i := 0; i+1 < w` never ran) — so only the `w == 0` class changed, correctly. A
repo-wide grep for the same reflex (`make([]T, 0, n-1)`) returns only this site, now guarded. `TrustRoot`
(`:186-203`) sizes its slice with `len(ids)` and was never in the class. Claims re-measured:
`go test -cover` → `internal/releases 95.6%`, `internal/store 93.3%`, matching the commit message exactly;
`go test -race ./internal/releases/` → `ok 20.6s`.

## Q2 — `ec42873` RR34-001..005: all five CLOSED, with the Apple half now executed rather than transcribed

**RR34-001/002 (the Apple config gate).** `configSubschemaSupported` is gone; `configSchemaSupported`
(`ReleaseCache.swift:393-441`) was compared clause by clause against `check` (`internal/appconfig/schema.go:48-138`)
and this reviewer found no missing clause: the keyword allowlist, the five-type rule, `x-smush-secret`
(string type, alias form), the four bound cross-checks (`minimum`/`maximum` only on number/integer,
`minLength`/`maxLength` only on string, `n >= 0`, `n == n.rounded(.down)` — the `floor`/`isFinite` reading
`ConfigSchema.kt` writes and `math.Trunc` for n ≥ 0 on the server), non-empty `enum`, `propertyNames`/`not`
recursion, the object branch (including the subtle pair where `properties: null` is a *rejection* under
`type: object` at `:421` and an *absence* elsewhere at `:431`, which is Go's `props, ok := v.(map[string]any)`
vs `m["properties"] != nil` exactly), `required ⊆ properties`, and `default` judged against its own schema
(`:437-439` → `configValue(…, depth: depth+1)`, the counterpart of `validateDepth(m, v, path, &errs, depth+1)`
at `schema.go:133`). The bound is the same number with the same accounting on all three platforms — root at
depth 1, refuse past 64, `default` one level below the node declaring it (`schema.go:30,49,174`,
`ConfigSchema.kt:44,79,139,145`, `ReleaseCache.swift:394,454`) — so RR34-003's server/host divergence is closed
in both directions. `updateConfig` now gates at the root (`ReleaseCache.swift:348` via `configValues`,
`:447-451`, which also re-checks `type: "object"` like Go's `parse`) and the only other writer of
`state.config` is a rollback copy of an already-gated cache (`:803-806`).

The verification difference is the real news: the vectors are a *resource of the Swift test target* and the
macOS lane ran them. From the Apple core log of run `47472250589` (`07359db`):
`Test Suite 'ConfigCacheTests' … Executed 5 tests, with 0 failures`, with
`testSharedConfigSchemaVectorsAgreeWithTheAppleHost` and
`testInvalidSubschemasUnderNotAndPropertyNamesFailClosed` both `passed` — this is the host itself answering
all 73 shared vectors, not rereview-34's JS transcription, so RR34-002's "asserted on the third platform"
is closed. `cmp` confirms the Apple copy is byte-identical to the Android resource (73 cases, 25 valid / 48
invalid) and both parity fixtures match their Apple copies.

Residual, filed as RR35-005: the new guard `TestSharedConfigSchemaVectorsCopiesAreIdentical` *skips* when a
copy is missing, so deletion neutralises it silently. And three doc lines went stale with the fix (RR35-006).

**RR34-003 (Go depth bound).** `maxSchemaDepth = 64` threads through `check`, `validateDepth` and the
`default` edge, with `TestSchemaKeywordsDepthBoundMatchesHosts` driving 64/65/100/5000-node chains through
`not`, `propertyNames` **and** `properties`. Re-run: `go test -race ./internal/appconfig/` → `ok 6.0s`. The
accepted/rejected boundary matches the hosts' own 64/65 test (Swift `chain(64)`/`chain(65)` count the same
way as Go's `deep(keyword, depth)`: root + `c` child + leaf at depth `nodes`).

**RR34-004 (Android backoff delay bounds).** `readBackoff` (`AckProgress.kt:90-113`) now rejects a
pre-epoch stamp and any delay outside `1..3_600_000` with a delete-and-re-arm, `backoffActive` (`:115-119`)
is `delay > now - stampedAt` — no addition, no overflow, and the half-open window is unchanged (`active` at
`stamp+delay-1`, inactive at `stamp+delay`, verified by the retained journal tests) — and `recordConflict`
(`:122-129`) doubles only a value the reader already bounded. Re-measured locally:
`AckBackoffJournalTest` → `tests="11" skipped="0" failures="0" errors="0"`, `:app` total 151/0/0/0, `:core`
180 tests / 0 failures / 0 errors / 6 skipped — the commit message's numbers exactly.

**RR34-005 (the API guard regex).** The union at `AndroidApiLevelGuardTest.kt:32` was replayed through the
JDK's own `java.util.regex` over nine call shapes:

| line | old `\.readAllBytes\(\)` | RR34-005's bare suggestion | shipped union |
|---|---|---|---|
| `Files.readAllBytes(path)` / `Files.readAllBytes(f.toPath())` | false | false | false (allowed, as intended) |
| `i.readAllBytes()`, `allFiles.readAllBytes()`, `cachedFiles.readAllBytes()`, `xFiles.readAllBytes()` | true | true | **true** (the receivers the shipped lookbehind had gone blind to) |
| `bufferedReader().readAllBytes()`, `Files.newInputStream(p).readAllBytes()` | true | **false** | true (the chained forms RR32-001's suggestion would have lost) |
| `Files.readString(path)` | false | false | false (caught by rule 1) |

`AndroidApiLevelGuardTest` → `tests="3" skipped="0" failures="0" errors="0"`, and the comment at `:23-31`
now records the measured reason (empty-parenthesis match) instead of the false one. The scan still covers the
five device roots with the required-module rule intact.

## Q3 — `07359db` RR34-006..011: five closed on probe, RR34-007 closed on its letter and re-opened as RR35-001

- **RR34-006** — `files.list` calls the shared `checkLimit` (`packages/testing/src/files.ts:185`, exported
  from `fakes.ts:11`), so the coercion class is gone package-wide, and the validation still precedes the
  directory lookup. `packages/testing/test/coverage2.test.ts:625-641` pins `true/false/"5"/""/[3]/{}/0/-1/1.5/2001/null`
  → `INVALID_ARGUMENT`, `1`/`2000`/omitted → success, and the message wording. `@smush/testing` → 94/94.
  Note the exported helper is package-internal (not re-exported from `index.ts`), which is all the finding asked for.
- **RR34-007** — `CODE_SHAPE` is replaced by the protocol enum (`packages/client/src/index.ts:8,48,51`) and
  the vectors pin it to `protocol/schemas/error.v1.json`. Verified independently: the three sets —
  `error.v1.json` enum, `packages/protocol/src/constants.ts:9-24`, `internal/httpx/httpx.go:23-36` — are the
  same 14 codes. Built-dist probes: all 14 echo verbatim; `TEAPOT_NOT_IN_PROTOCOL`, an AWS-shaped literal
  (`AKIA` + `IOSFODNN7EXAMPLE`), a 64-char all-caps blob, `INTERNAL ` (trailing space) and `internal`
  all become `INTERNAL`; `@smush/client` → 37/37. The premise that the enum *is* the server's vocabulary is
  not true — see RR35-001.
- **RR34-008** — `check.mjs` now mirrors `schema.ts`'s two caps exactly (same `MAX_SCHEMA_CHAIN = 64`,
  `MAX_SCHEMA_DEPTH = 512`, same `NO_CHAIN` value-descent reset, same `depthOnly` handling of `oneOf`/`anyOf`/`not`
  at `protocol/capabilities/check.mjs:59-104,177-197`; the single non-recursive caller at `:385` keeps the old
  arity). Probed with the registry file `input.properties.v → {"$ref":"#/$defs/A"}`,
  `$defs.A = {"allOf":[{"$ref":"#/$defs/A"}]}`, example `{}`: the shipped script prints
  `examples[0]: args.pattern: schema nesting too deep` and exits 1 after **also** printing the second file's
  two findings, where `07359db^` dies with `RangeError: Maximum call stack size exceeded` and reports nothing.
  The real registry is unaffected: `checked 19 capability files, 53 unique methods … OK`, and with a second
  deliberately broken file beside it both files' findings appear.
- **RR34-009** — `validateWithSchema` takes `Record | boolean` and answers before touching `validateAt`
  (`packages/protocol/src/schema.ts:137-149`). Probed against the built dist: `(5, false)` →
  `[{path:"$",message:"nothing is valid against a false schema"}]`, `(5, true)` → `[]`; the header at `:10-11`
  now says so. `@smush/protocol` → 97/97 (was 93 before the commit).
- **RR34-010** — the version gate now invalidates the cache. Probes in a throwaway `SMUSH_TOOLS_DIR`, each
  with self-consistent markers so only the banner is wrong: `1.7.120` → refusal **plus**
  `invalidated the cached install …; the next run reinstalls from the pinned tarball` and the cache directory
  is gone (`test -d` → NO); the immediate second run reinstalls from the pinned tarball and
  `exit=0` in 2.1 s. A stub that prints the version on **stderr only** is refused (the comparison is stdout
  only, and the refusal quotes what the tool did say); an empty banner is refused. `invalidate_cache`
  (`:67-72`) only removes a directory matching `"$TOOLS_DIR"/actionlint-*`, and two new guards
  (`:77-81`) refuse an empty or `/` `SMUSH_TOOLS_DIR` before anything is derived from it. One behavioural
  asymmetry worth knowing: the fix fails the current run and self-heals the next, where the finding's first
  suggestion would have repaired in place — `make verify` therefore fails once after a tamper. Recorded here,
  not filed.
- **RR34-011** — the prerequisite list (`:76-79`) is now `curl tar uname mktemp mkdir cp chmod mv rm`, which
  this review verified to be exhaustive by reading every command position in the script (`printf`, `[`, `cd`,
  `command`, `local`, `trap` are shell; `sha256sum`/`shasum` have their own named refusal at `:83-90`; `tr`,
  `dirname`, `head` and `cut` are gone, replaced by `lower()`, `%/*` and `%%$'\n'*`). Forged-`uname` probes
  print the whole remedy block (`remedy: add SHA256_darwin_i386 …` plus the `ONLY_STEPS` line) with exit 1 and
  no `command not found`; a `PATH` without `tar` names `tar`; a `PATH` without any hash tool names that in one
  line. `ONLY_STEPS=actionlint bash scripts/verify.sh` is not needed — the real gate is green in CI (Q8).
- **Fixtures** — the regeneration the message claims is consistent: `scripts/regen-sdk-fixture.sh --check` →
  `sdk-a2ui fixture matches fresh build`, `scripts/regen-a2ui-android-fixture.sh --check` → `a2ui androidTest
  bundle matches a fresh build`, `pnpm sdk:check` → `4 generated files up to date`,
  `go test -run TestCounterParity ./internal/releases/` green inside the race batch, and `cmp` shows
  `fixtures/parity/counter/{bundle.js,signed-release.json}` identical to the Apple copies.
  `pnpm typecheck` (21 packages) → no `error TS`; `pnpm lint` clean in CI at `aacd9c7`.

## Q4 — `4196b0c` preview providers vs the registry: the schema half is right and the mirror is faithful, but one host-visible verdict still differs

The committed row table was checked against the source of truth independently of the suite: all 53 registry
methods, no extras, no omissions, and every one of the twelve required fields plus `consent` equal to the
registry JSON (0 diffs) — the same scan for Android's `CAPABILITY_INFO_LINES` (53) and Apple's
`registryMetadata` (53) also returns 0 diffs, so all three mirrors agree with `protocol/capabilities/`.

Behaviour probed through the built host (clean worktree, temporary test, 11 calls):

| call | preview (this commit) | Android `CapabilityBroker.kt` | Apple `CapabilityBroker.swift` |
|---|---|---|---|
| `describe` with no `method` | `INVALID_ARGUMENT` | `INVALID_ARGUMENT` (`:307-315`) | `INVALID_ARGUMENT` (`:933-937`) |
| `describe` with an extra key | `INVALID_ARGUMENT` | `INVALID_ARGUMENT` (`:261`) | `INVALID_ARGUMENT` (`:930`) |
| `describe` `"DB"` / `"a.b.c"` / `""` | `INVALID_ARGUMENT` | same patterns | same pattern |
| `describe` namespace `db` / `log` / `device` | 7 / 4 / 2 rows = the registry's own namespace sizes | full table match | full table match |
| `describe` unknown namespace `zz` | `NOT_FOUND` | `NOT_FOUND` (`:266`) | `NOT_FOUND` (`:951-958`) |
| `status` with a namespace or no arg | `INVALID_ARGUMENT` | `INVALID_ARGUMENT` (`:272`) | `INVALID_ARGUMENT` (`:966`) |
| `status` for a **well-formed id that is not in the registry** | **`ok`, `supported:false`, `reason:"not_supported"`** | **`NOT_FOUND`** (`:273-274`) | **`NOT_FOUND`** (`:969-973`) |

The last row is RR35-002: the preview answers the *absence of a registry record* as an ordinary availability
report, while both native hosts answer the protocol's `NOT_FOUND` — and the commit's own new test now pins
that answer (`packages/preview/test/coverage2.test.ts:1125-1127`, `{method:"zz.no"}` →
`supported:false`/`not_supported`). The hosts' own contract suite
(`CapabilityContractTest.statusAdvertisesExactlyTheMethodsThisHostSupports`, `:431-450`) establishes that
`supported:false` + `not_supported` is what a *registered* method this host does not implement must answer,
which is exactly the case the preview cannot distinguish from a typo — `packages/preview/src/providers/capabilities.ts:100-110`
looks in `getCatalog()` and reports the miss as a flag, while `rowsById` (the canonical table, `:22`) is
already in the same file and answers "is this in the registry at all". Practical shape of the bug: an app
that probes `status("capabilites.status")` or any renamed method gets a quiet `supported:false` in preview —
where the dev loop runs — and a thrown `NOT_FOUND` on a watch or phone.

The rest of the commit holds up. `reason` values are now registry-legal (`not_granted` replaced the invented
`denied`, which was never in `output.reason`'s enum) and the precedence matches the Apple host (`:119-123`;
Android's is `not_supported → not_granted → not_configured → offline` at `CapabilityBroker.kt:295-301`, which
is the same ordering once `supported` is settled). `haptics.play` now uses the registry's six-value pattern
enum and rejects the three the preview had invented (`tap`, `error`, `notification`) — test at
`packages/preview/test/coverage2.test.ts:1104-1114`. `config.get`/`device.*` reject forbidden args. Row copies
protect the table from caller mutation (`copyRow`, `:26-28`). Measured: `@smush/preview` → 171/171 as claimed,
`pnpm typecheck` clean.

Recorded rather than filed, because nothing in the repo can reach it today: `describe` slices to
`MAX_DESCRIBE_ROWS = 32` (`:18,78`) where the registry's `maxItems: 32` is a *schema* bound and neither native
host truncates — a namespace with more than 32 methods would silently lose rows in preview order rather than
fail. The largest namespace today is `db` with 7, so the cap is 4.5× the widest real case; a
`capabilities.describe` row count that exceeded the cap should be a `INTERNAL`/`QUOTA` answer, not a
short list. Same for `fallbackRow` (`:35-56`): it can only fire if the table and the preview's registration
list drift apart, and the drift test is what prevents that.

## Q5 — `b811aa8` busy-DB → UNAVAILABLE and its four siblings: closed, with the classifier's own edge on the record

`IsRetryableDBError` (`internal/httpx/httpx.go:154-166`) is reached only from the non-`*Problem` branch of
`WriteError` (`:301-315`), after `errors.As` and after the two context predicates, so a handler that chose a
code keeps it — the commit's own regression test asserts that an `INTERNAL` problem whose text mentions
`database is locked` still answers 500 (`internal/httpx/rr33_test.go:104-115`), which is what protects the
client-facing surface. Probed independently with a scratch program: a genuine `SQLITE_BUSY` wrap →
`503 {"code":"UNAVAILABLE","message":"database is busy; retry","retryable":true}` with the driver text on the
log at WARN and **not** in the body; `SQLITE_BUSY_SNAPSHOT` and bare `SQLITE_LOCKED` likewise;
`no such table` → `500 INTERNAL`.

The brief's adversarial question answers **yes, by construction**: the classifier is a `strings.Contains`
over `err.Error()`, so a non-DB error whose text contains the phrase is answered the same way — probed with
`files.remove: remove /data/apps/…/database is locked.txt: no such file or directory` and with
`notify: title "database is locked" rejected`, both → `503 UNAVAILABLE` + retryable + a WARN line claiming
"unmapped database busy error". Filed as RR35-004 with the reachability finding: this needs a *non-Problem*
error carrying free caller text into a handler, and the server's plain-error sites are
`%w`-wrapped driver errors, content-addressed object paths (`internal/objects/objects.go:275`) or startup
config text — none of which can contain the phrase; guest-facing strings reach clients inside
`*httpx.Problem` values, which bypass the branch. So the exposure is a wrong code and a misleading WARN for a
hypothetical future call site, not a live misclassification, and nothing leaks either way.

Two precisions about the wording of the fix, both in the same row: the comment's "the same verdict
`store.MapError` produces" is true of the lock class only — `MapError` (`internal/store/errors.go:89-92`)
also sends `database or disk is full` and `disk I/O error` to `UNAVAILABLE`, and `httpx.Errorf` marks every
`UNAVAILABLE` retryable, so the new comment's "a non-retryable storage failure … a full disk … is
deliberately not retryable" describes the new branch but contradicts what the store's mapper already sends
for that class. And the file's stated reason for matching text rather than a type ("the sqlite driver is not
imported here") is the same reason the two sites RR35-008 names cannot reach `MapError` at all.

The four siblings are each the finding's suggested change, verified in place: `ApplyIfRevision` returns
`0, 0` on every error path with the contract in the doc comment (`internal/appdata/kv.go:277-280,341-357`;
the single caller `internal/snapshots/restore.go:169-178` ignores counts when `aerr != nil`, so no consumer
depended on the old partials), `relayText` prints an absent field as `""` and a non-string visibly and
quoted (`internal/cli/cmd_ui.go:166-178`), `sdkkit.FindSmushRepo` is now the single upward walk used by both
`FindRepoRoot` and the preview (`internal/sdkkit/pack.go:63-110`, `internal/cli/cmd_preview.go:113-121`), and
the doctor stub answers a per-tool map (`internal/doctor/coverage4_test.go`). Suite:
`go test -race ./internal/httpx/` → `ok 1.0s`, `./internal/jobs/` → `ok 12.9s`.

## Q6 — `4e520de` RR33-012 RowsAffected: the class is swept and every site maps in its own function's style

All ten sites named by the finding now bind the error, and a repo-wide grep for the class
(`, _ := res.RowsAffected` / `RowsAffected(); n`) returns nothing outside tests. Each return follows the
convention of the function it is in rather than a new helper, which the finding allowed:
`auth/password.go:108` and `auth/tokens.go:263` → `errInternal(op, err)` (`auth/auth.go:91-93`, `%w`, so the
cause survives and `MapError` still applies); `auth/tokens.go:159`, `jobs/queue.go:617`,
`pairing/pairing.go:703`, `idempotency/idempotency.go:287` → bare `return err` inside or above a
transaction; `idempotency/idempotency.go:172` → `(reservationRefused, err)`;
`snapshots/snapshots.go:331` → `fmt.Errorf("snapshots: pin: %w", err)`; and `vault/vault.go:169`,
`connections/registry.go:320` → the file's existing inline `httpx.Errorf(CodeInternal, "… failed")` — those
two are RR35-008. Two behaviour changes are worth naming and are both fail-safe improvements:
`Settled`/`MarkSettled`'s `n != 1` path used to answer `unknownOutcome()` for an unreadable count and now
returns the error (still no delivered success), and the bootstrap-token `n != 1` used to answer
`errNotRedeemable` and now returns the error (still refused). Suites re-run:
`go test -race` on `./internal/auth/` (25.6s), `./internal/pairing/` (79.3s),
`./internal/idempotency/` (2.9s), `./internal/snapshots/` (23.3s), `./internal/vault/` (14.7s), all `ok`;
`./internal/connections/` was not run here because `24e81cc` changed that file after the reviewed commit and
another worker has it open (the reviewed function is unchanged, see the header).

`skills --scope project` without `$HOME` is correct and complete for the surface that exists: `resolve()`
returns `(projectDir, "", nil)` before the home lookup (`internal/skills/install.go:113-120`), `agentRoot`
uses `home` only in the non-project branch (`:45-57`), `Scopes()` is exactly `{project, user}` so there is no
third scope left half-fixed, and the user branch keeps the named `--home` remedy
(`internal/skills/coverage2_test.go:185-191` was flipped from asserting the refusal to asserting success, with
`internal/skills/home_test.go`'s two new tests as the detail). `go test -race ./internal/skills/` → `ok 1.1s`.
The attribution nit is RR35-007.

## Q7 — `c49de9d` Android `<queries>`: CLOSED, lint re-measured at 18 warnings with the check gone

Both declared intents are used, and both need package visibility on API 30+: `RecognizerIntent.ACTION_RECOGNIZE_SPEECH`
is resolved through `resolveActivity` at `AndroidHostUI.kt:643` and `:747` (the dictation fallback), and
`android.speech.RecognitionService` is what `SpeechRecognizer.isRecognitionAvailable`/`createSpeechRecognizer`
(`:524`, `:663`) resolve against. `<queries>` sits as a direct child of `<manifest>` before `<application>` as
the platform requires. Re-measured in the clean Android worktree at main:
`:app:lintDebug` → `BUILD SUCCESSFUL`, and `lint-results-debug.xml` contains
`UseTomlInstead` ×9, `UseKtx` ×8, `MissingApplicationIcon` ×1 = **18 issues, `QueryPermissionsNeeded` absent**
— the message's "2 → 0" and rereview-34's fix note's "0 errors, 18 warnings" are both right. The alarm-limit
kdoc addition (`AndroidHostUI.kt:322-328`) matches the code's own `alarmPlan()` gate, so the API 31+ inexact
window is documented where a reader of the scheduler will meet it. Unit totals re-measured in the same
worktree: `:core` 180/0/0/6 skipped, `:app` 151/0/0/0.

## Q8 — CI and register bookkeeping

Lane verdicts (one `gh run list --branch main --json databaseId,name,headSha,conclusion` read plus per-run
`--log` greps): at `07359db` Android `47472250465` **success**, Security `47472250570` **success**, Apple core
`47472250589` **success**, Apple Simulator `47472250541` in progress at read time — and **Linux core
`47472250498` failure**. The failure is not in any fix commit: it is `6018bcc`, which added
`examples/*/tests/coverage2.test.ts` for nine apps without running `scripts/sync-templates.sh`, so
`TestTemplatesInSync` and `TestScriptsCheckPasses` both reported the nine missing template copies
(`sync_test.go:26`, `:46`) and `make verify` aborted at `test-go`. Reproduced locally
(`scripts/sync-templates.sh --check` → the same nine `drift: … (missing)` lines plus two in-flight source
edits belonging to another worker) and closed while this review ran by `aacd9c7`, after which Linux core
`47472902440` is **success** with `verify: all steps passed` and the `pnpm lint` step visible in the log. Filed
as RR35-003 because it is a red `main` caused by a reviewed commit, and because the gate that catches it ran
only in CI. At `24e81cc`/`c2bba82` the Apple core lane is green (`47472902411` at `aacd9c7`).

Register accuracy: `docs/TEST-MATRIX.md:33,201` states `RR34-006..011` as *in progress* at its own writing
and the table's severity mix as 7 Low + 4 Info against the commit message's "6 Low, 5 Info"; the table is
right and the message is wrong (`ec42873`'s "app 151/0, core 180/0" is right — re-measured). `07359db`
discharges `RR34-006..011` on the terms above, with RR34-007's premise re-opened as RR35-001.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR35-001 | Low | `packages/client/src/index.ts:48-52` (with `internal/releases/deploy.go:211`, `internal/releases/deploy_routes.go:83-85`) | RR34-007's fix rests on the claim, now written into the code comment and into `packages/protocol/test/schema-keywords.test.ts`, that the closed enum "is what the server's `httpx.Code*` mirror satisfies". It is not the whole vocabulary the server emits: `Deploy` builds `&httpx.Problem{Code: "MIGRATION_APPROVAL_REQUIRED", …}` **outside** the `Code*` constants, which the shape filter kept and the enum filter does not — probed against the built `@smush/client` (409 from `POST /apps/{id}/deployments` with that body) → `err.code = "INTERNAL"` where `07359db^` gave `"MIGRATION_APPROVAL_REQUIRED"` (`/^[A-Z][A-Z0-9_]{0,63}$/u` matches it; 30 chars). A control-plane caller can no longer tell "approve the migration and resend" from a real server bug except by message text, and the code it sees is a false statement; the code is also user-visible documentation (`skills/smush-app-development/references/troubleshooting.md:61`) and pinned server-side (`internal/releases/coverage4_test.go:191`). Nothing else is at risk — every other emission uses a `Code*` constant, and the new pin only compares `error.v1.json` to `ERROR_CODES`, so no gate can see this class. | Either give the approval problem a code inside the closed set (`CONFLICT` at 409 with `details.reason = "migration_approval_required"`, which `deploy_routes.go:83` and the skill doc then read from `details`), or promote the code properly (`httpx.CodeMigrationApprovalRequired`, the `error.v1.json` enum, `ERROR_CODES`, `Status()`, one test each). Then close the class with a real gate: a Go test that greps `Code: "`-literals in `internal/**` and fails on any string that is not a `Code*` constant — the assertion in the client comment should be enforced, not assumed. |
| RR35-002 | Low | `packages/preview/src/providers/capabilities.ts:99-110`, pinned by `packages/preview/test/coverage2.test.ts:1125-1127` | `capabilities.status` for a well-formed method id with no registry record answers `ok` with `supported:false`/`reason:"not_supported"` on the preview, and `NOT_FOUND` on both native hosts (`CapabilityBroker.kt:273-274`, `CapabilityBroker.swift:969-973`) — probed side by side (Q4 table). The preview cannot make the distinction the hosts make because its lookup is its own registered catalog rather than the registry, even though the canonical table needed to make it (`rowsById`, `:22`) is already loaded in the same file; and the preview's registered set equals the registry (namespace probes: `db` 7, `log` 4, `device` 2), so the only input that reaches the branch is an unknown or mistyped id. The commit's stated motive was host parity for the `reason` vocabulary, and it now pins the divergent verdict in a test, so a future parity gate fails by name. Apps developed against `smush preview` get a silent `supported:false` fallback where a device throws. | In the `!meta` branch, distinguish the two cases with the table already in hand: `rowsById.has(methodId)` → keep `ok, supported:false, reason:"not_supported"`; otherwise `fail("NOT_FOUND", …)` like the hosts. Update the pinned expectation and the preview README/SDK note that documents `status` as always answering. |
| RR35-003 | Low | `examples/{a2ui,backend-demo,counter,counter-react,hello,homelab,idea-inbox,launcher,research}/tests/coverage2.test.ts` (`6018bcc`) | Nine test files were added to `examples/` without `scripts/sync-templates.sh`, so the template mirror went stale and Linux core `47472250498` failed at `07359db` on `--- FAIL: TestScriptsCheckPasses` / `--- FAIL: TestTemplatesInSync` (`verify: FAILED STEP: test-go`) — `main` was red for every head from `6018bcc` to `9e9431b` until the orchestrator's `aacd9c7` re-synced it (green at `47472902440`). The tests themselves look sound and the suites are green (`pnpm test` on the examples after the sync); the defect is process, and it is the second time in this range that an "only tests" commit was pushed without the gate that the repo already has for exactly this (`internal/scaffold/sync_test.go`, `make verify`). | A test-only commit that touches `examples/**` must run `bash scripts/sync-templates.sh` (not `--check`) and include `internal/scaffold/templates/**` in its FILES list; say so in the worker briefs. The `docs/TEST-MATRIX.md` template-sync row should name `6018bcc`/`aacd9c7` as the pair so the incident is discoverable. |
| RR35-004 | Info | `internal/httpx/httpx.go:141-166,304-315` | The busy/locked classifier is a case-insensitive substring test on `err.Error()`, so it classifies *text*, not errors: probed, `errors.New("files.remove: remove /data/apps/dev.smush.x/files/database is locked.txt: no such file or directory")` and `errors.New("notify: title \"database is locked\" rejected")` both answer `503 UNAVAILABLE` / `retryable:true` and log `level=WARN msg="unmapped database busy error"`, while the true cause appears only in that (misleading) WARN. Not reachable today — the branch is only for non-`*Problem` errors, guest-facing text reaches clients inside Problems (which are matched first), and the server's plain-error sites wrap driver errors, content-addressed paths or startup config — and nothing leaks either way, so this is a hardening note. Two wording problems in the same lines: "the same verdict `store.MapError` produces" holds only for the lock class (`MapError` sends `database or disk is full` / `disk I/O error` to `UNAVAILABLE`, and `Errorf` marks every `UNAVAILABLE` retryable, so the comment's "non-retryable … a full disk" contradicts the store's own mapper), and the classifier's reason ("the sqlite driver is not imported here") is also why `vault`/`connections` can never reach `MapError`. | Match on the driver instead of its prose where the type is available: accept an optional predicate/interface in the same package (`interface{ SQLiteErrorCode() int }` matching 5/6/269 with `SQLITE_BUSY_SNAPSHOT`) and keep the text scan as the fallback, or export `store.MapError`'s lock branch and let `httpx` call it through a registered hook so there is one classifier. Either way, reword the two comments to say what is retryable in this repo today. |
| RR35-005 | Info | `internal/appconfig/keywords_test.go:195-215,234-251` | `TestSharedConfigSchemaVectorsCopiesAreIdentical` is the machine-enforced half of RR34-002's three-platform contract, but `repoFile` answers a missing file with `t.Skipf` (`:211-214`), so deleting either copy turns the guard into a skip while the suite still reports `ok` — probed on a clean worktree by moving the Apple copy away: `--- SKIP: TestSharedConfigSchemaVectorsCopiesAreIdentical`, `ok github.com/dbirks/smush/internal/appconfig`. Only the Swift lane (`TestResources.loadString` throwing) would notice, i.e. the guard protects against content drift and not against the contract being removed. The same skip-on-missing shape is used by the pre-existing vectors test at `:311`. | Treat the two paths named by this test as required: `t.Fatalf` on `os.ErrNotExist` (they are tracked repo files, and `go.mod` was found, so a missing file is a product change, not a foreign checkout), and keep the skip only for the "no `go.mod` above the working directory" case. |
| RR35-006 | Info | `clients/android/core/src/main/kotlin/com/smush/core/ConfigSchema.kt:43`, `internal/appconfig/keywords_test.go:10-12`, `clients/android/core/src/test/resources/config-schema-vectors.json` `note` | Three sentences that `ec42873` made false without editing them. The Android constant's kdoc still says "the server relies on its JSON decoder's own depth bound" — the server now refuses at the same 64 the constant holds, which is the whole point of RR34-003. The Go suite's header still says the vectors file carries the pairs "to those two suites" and names the Apple entry point `ReleaseCache.configValue`, whereas the file is now read by the Apple suite too (`ConfigCacheTests.swift:211-233`) through `configValues`/`configSchemaSupported`. The vector file's own `note` still describes itself as "Server-side config-schema vectors for ConfigSchemaTest (CFG-01, Android core)" with no mention of the byte-identical Apple copy or of the third reader. The fixer documented why the `note` could not change in its own commit (the file was outside its brief and the copies must stay byte-identical), so this is owed, not lost. | One small docs commit: Android kdoc → "the server refuses at the same bound (`maxSchemaDepth` in `schema.go`)"; Go header → name both suites and the real Apple entry points; vector `note` → "shared host vectors, read by `ConfigSchemaTest` and `ConfigCacheTests`, byte-identical copies, guarded by `TestSharedConfigSchemaVectorsCopiesAreIdentical`" — and re-copy the Android file over the Apple one so the byte test still passes. |
| RR35-007 | Info | `internal/skills/install.go:113-120` (commit `4e520de`) | The commit message folds an unfiled fix into a numbered one: "Fix RR33-012: … skills install --scope project works without `$HOME`". RR33-012 as filed (`docs/reviews/rereview-33.md:307`) is only the `RowsAffected` class and never mentions skills; the `$HOME` defect had been *pinned as a defect* by `57afeba`'s `internal/skills/coverage2_test.go` ("pinned the then-current defect rather than fixing it", per the fix commit's own message) and the code fix itself is correct and tested (`internal/skills/home_test.go`). The register therefore shows RR33-012 closing more than it said, and a reader tracing the skills change from the reviews finds nothing. | Keep the fix and correct the attribution in the next docs refresh: cite it as the follow-up that `57afeba`'s NOTES asked for (or open it as its own row, e.g. `RR35-007`-style in `docs/THREAT-MODEL.md`), and retitle `4e520de` in `docs/TEST-MATRIX.md:201` where it is cited as the RR33-012 fix commit. |
| RR35-008 | Info | `internal/vault/vault.go:167-171`, `internal/connections/registry.go:316-322` | Two of the ten RR33-012 returns follow their file's existing inline convention — `httpx.Errorf(httpx.CodeInternal, "vault: revoke failed")` / `"connections: delete failed"` — which **drops the error value**: no `%v`, no `%w`, nothing for `logInternal` to record, so the operator sees the same four words whether the row vanished, the disk filled, or the table was missing. The sibling sites (`auth`'s `errInternal(op, err)`, `snapshots`' `fmt.Errorf("…: %w", err)`, the bare `return err` in `jobs`/`pairing`/`idempotency`) keep it, and for those packages `MapError` is out of reach anyway (neither file imports `internal/store`), so a busy/locked `RowsAffected` error there is reported as non-retryable `INTERNAL` — the exact class `b811aa8` had just made retryable one commit earlier. Latent with `modernc.org/sqlite`, whose `RowsAffected` never errors, hence Info. | Use the wrap-then-map shape in those two functions: a local `func dbErr(op string, err error) error { return fmt.Errorf("vault: %s: %w", op, err) }` (mirroring `auth/auth.go:91-93`) and let `store.MapError`/`httpx.IsRetryableDBError` classify it upstream, or at minimum include `%v` so the cause survives into the error log. |

**Verdicts.** `b811aa8` **closed** (RR33-004/010/013/014/015 all implemented as suggested, RR35-004 recording
the classifier's own edge and two false words in its comments), `c49de9d` **closed** with the lint count
re-measured independently, `4e520de` **closed** for RR33-012 with RR35-007/008 as bookkeeping and style
residues, `4196b0c` **closed for the three divergences it set out to fix** (haptics enum, describe/status
schemas, config/device arg rejection — all now registry-shaped and green at 171/171) with RR35-002 open,
`c6b43c3` **closed** with the panic reproduced at `d2457c8` and the coverage figures re-measured to the digit,
`ec42873` **closed** on RR34-001..005 — RR34-001/002 now evidenced by an executed Apple lane rather than a
transcription, RR34-003/004/005 by this review's own probes — leaving RR35-005/006 as residues, and
`07359db` **closed** on RR34-006/008/009/010/011 with RR34-007 closed on its letter and re-opened as
RR35-001. `6018bcc` broke `main` and `aacd9c7` fixed it; RR35-003 keeps the incident on the record.
No Critical or High finding in this range.

## Checks run

- Range reading: `git show --stat` and full `git show` for all eight commits; enclosing functions read whole
  (`signing.go:140-300`, `schema.go:20-270`, `ReleaseCache.swift:320-505`, `AckProgress.kt:28-130`,
  `AndroidApiLevelGuardTest.kt`, `check.mjs:1-200,340-410`, `actionlint.sh`, `httpx.go:130-330`,
  `store/errors.go:61-95`, `kv.go:270-360`, `install.go:99-129`, `capabilities.ts`, `registry-rows.ts`,
  `files.ts`, `fakes.ts`, `schema.ts:1-150`, `index.ts:1-140`, `sync.go:140-205`, `deploy.go:180-230`,
  `deploy_routes.go:70-92`, `CapabilityBroker.kt:255-330,1180-1210`, `CapabilityBroker.swift:920-1000`);
  byte-identity of each reviewed path against `HEAD` (`git diff --stat`, two drifts isolated to unrelated
  functions and named in the header).
- Go (all under the shared lock, one package set at a time):
  `go test -race -p 1 -count=1 ./internal/releases/ ./internal/appconfig/ ./internal/httpx/ ./internal/jobs/ ./internal/skills/`
  → `ok 20.6 / 6.0 / 1.0 / 12.9 / 1.1 s`; the same form for `./internal/auth/ ./internal/pairing/
  ./internal/idempotency/ ./internal/snapshots/ ./internal/vault/` → `ok 25.6 / 79.3 / 2.9 / 23.3 / 14.7 s`;
  `-cover` → `releases 95.6%`, `store 93.3%`; `-v -run TestRR35…` (temporary probe, see next bullet);
  `gofmt -l` over fifteen reviewed dirs → no output; `go vet ./internal/httpx/ ./internal/appconfig/
  ./internal/releases/ ./internal/skills/ ./internal/appdata/` → silent.
- Signing-panic probe: a temporary `internal/releases/zzrr35_probe_test.go` in `~/.cache/pi-orch/smush/e2e/wt`
  asserting an empty non-nil chain, a zero `signing_keys` count, and `[]` for `trustRoot`, `trustRotations`,
  `apps`, `grants` in the marshalled payload — PASS at `HEAD`, and
  `git checkout d2457c8 -- internal/releases/signing.go` → `panic: runtime error: makeslice: cap out of range`.
  The API-level helpers for `/device/sync` exist (`internal/api/config_sync_wire_test.go:282-300`,
  `internal/api/multidevice_wire_test.go:178-293`) but all of them pair or enrol a device and therefore
  presuppose a key, so the `SyncHandler.Sync` route — the one document the HTTP handler builds
  (`internal/releases/sync.go:151`) — is the honest place to test the no-key state. Probe file deleted.
- actionlint: forged-`1.7.120` banner with self-consistent markers → refusal + cache directory removed, second
  run reinstalls and exits 0 (2.1 s); stderr-only banner → refused, message quotes the stderr line; banner with
  trailing junk → accepted by the version gate (the marker/binary pair is the self-attesting residual the
  script documents, unchanged by this commit); empty banner → refused; `PATH` without `tar` → names `tar`;
  without any hash tool → the named hash refusal; forged `uname` `Darwin/i386` and `FREEBSD/AARCH64/WEIRD` →
  full remedy block with the lower-cased, slash-free hint (`SHA256_darwin_i386`, `SHA256_freebsd_aarch64weird`)
  and no `command not found`. All runs against `SMUSH_TOOLS_DIR=$HOME/.cache/pi-orch/smush/probe-35/al-tools`.
- Protocol/registry: `node protocol/capabilities/check.mjs` on the real registry (19 files / 53 methods / OK);
  the cyclic-`$defs` registry file alone and beside a second broken file in `/tmp/rr35-reg`, and the same two
  against `07359db^`'s script in `/tmp/rr35-old` (RangeError); field-by-field diff of all three host mirrors
  against `protocol/capabilities/*.json` (Android 53, Apple 53, preview 53, 0 diffs; namespace sizes `db` 7,
  `storage` 5, `navigation`/`files`/`jobs`/`outbox`/`log` 4).
- TS: `pnpm --filter @smush/preview test` → 171/171; in the clean worktree after
  `pnpm --filter "@smush/testing..." --filter "@smush/client..." build`: protocol 97, client 37, testing 94,
  preview 171, all green; `pnpm typecheck` → 21 packages, no `error TS`; built-dist probes of
  `validateWithSchema` with a boolean root, of the fourteen codes plus five non-codes through `createClient`,
  and of the eleven preview provider calls in Q4's table. A clean worktree needs that build first — client and
  testing tests fail to *load* (`Failed to resolve entry for package "@smush/protocol"`) before it, which is a
  worktree artefact and not a product finding.
- Fixtures: `scripts/regen-sdk-fixture.sh --check`, `scripts/regen-a2ui-android-fixture.sh --check`,
  `pnpm sdk:check`, `scripts/sync-templates.sh --check`, four `cmp` runs (parity fixtures vs Apple copies,
  vector copies); CI green for all of them at `aacd9c7` (`47472902440`, `verify: all steps passed`).
- Android (locked, `--offline --no-daemon -Pkotlin.compiler.execution.strategy=in-process`, after clearing
  `test-results`): `:app:lintDebug` → `BUILD SUCCESSFUL`, report parsed → 18 issues, no
  `QueryPermissionsNeeded`; `:core:test :app:testDebugUnitTest` → `BUILD SUCCESSFUL`, `:core` 180/0/0/6 skipped,
  `:app` 151/0/0/0; targeted re-runs → `AndroidApiLevelGuardTest` 3/0/0/0, `AckBackoffJournalTest` 11/0/0/0. No
  `^e:`, `BUILD FAILED` or device/emulator use.
- JDK probes for the claims that depend on Java semantics: `java Re` (nine `readAllBytes` shapes × three
  regexes) under `~/.local/share/smush-tools/jdk`.
- CI: `gh run list --branch main --json databaseId,name,headSha,conclusion,updatedAt` and `gh run view --log`
  for `47472250465`/`47472250498`/`47472250541`/`47472250570`/`47472250589`/`47472902369`/`47472902411`/`47472902440`
  — including the `ConfigCacheTests` case lines quoted in Q2 and the `FAIL: TestTemplatesInSync` diagnosis in Q8.
- `gitleaks dir docs/reviews/rereview-35.md --no-banner` → see NOTES.
- Not run: Swift/XCTest locally (no toolchain; the Apple lane is the evidence), `make verify` in full, any
  Android/Apple device or simulator path, `./internal/connections/` (file changed after its reviewed commit and
  another worker has it open), and the `e2e-preview` suite (`4196b0c` claims 84/84; the browser harness was not
  started here).
- Deliberately untouched: everything outside this document. The shared tree carried other workers' in-flight
  edits throughout (`packages/testing/{README,src/*}`, `examples/{a2ui,idea-inbox}/**`,
  `protocol/fixtures/bundles/sdk-a2ui/bundle.js`, `clients/android/app/src/androidTest/assets/a2ui/bundle.js`,
  `internal/connections/registry.go`, untracked `internal/{config,connections}/coverage*_test.go`), which is
  why every measured suite here was measured in a clean worktree or in a package no one else had open.
  `docs/reviews/INDEX.md` is outside this worker's file list and was not updated.
