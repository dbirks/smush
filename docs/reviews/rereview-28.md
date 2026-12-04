reviewer = Qwen3-8-27B (david-birks/qwen3-8-27b, collective)
date = 2026-12-04
HEAD reviewed = 3bbd619b193d0314232428f9c7a7e55fee622ace

# Independent re-review 28

Scope: 3bbd619 against RR26-001, RR27-001 and RR27-002 (rereview-26, rereview-27): the server CONFLICT
`currentStatus`, the Android reconciliation and backoff, the `ApiException` detail, ADR-0032, and the tests.
Source review plus local Go tests; no Android emulator, Swift, simulator or hardware execution.

## Findings

- **RR28-001 — High — the new conflict backoff is dead code on every device, and the Android build is red at 3bbd619.**
  `AckProgress.kt:45` (`backoffActive`) and `:51` (`recordConflict`) call `java.nio.file.Files.readString`,
  which the Android platform does not provide: the reference docs mark it "Added in version 36.1" (core
  library desugaring revision, not an API level), and the module sets minSdk 26 with no core library
  desugaring (`clients/android/app/build.gradle.kts:6`; no `coreLibraryDesugaring` anywhere in the build).
  CI confirms: `:app:lintDebug` fails with `NewApi` for both calls ("Call requires API level 36.1, or core
  library desugaring (current min is 26)"), so [Android CI failed](https://github.com/dbirks/smush/actions/runs/47394781950)
  at 3bbd619. On a device the `runCatching` wrappers swallow the `NoSuchMethodError`: `backoffActive`
  always returns false and `recordConflict` always re-arms the 1000 ms window (never doubles, never caps at
  1 h). The fail-closed semantics of the fix survive (no install, no acceptance, observations preserved),
  but the backoff that RR27-001 asked to verify is in effect nowhere: an unsupported-server or ambiguous
  conflict retries on every sync — the hot-loop behaviour the fix was meant to remove. The JVM unit tests
  cannot see this because desktop `Files.readString` exists; only lint catches it.
- No other new Critical/High issue found. The server change, the reconciliation logic, the error envelope
  and the ADR-0032 amendment are sound as analyzed below.

## Verdicts

- **RR26-001 — closed.** The full fallback observation is journaled before any send: `recordFallback`
  atomically writes `failed\nfalse\nrolled_back\nfalse` (`AckProgress.kt:40-42`), then `sendRollback`
  re-journals each state intent-before / acceptance-after. First-send failure (network or lost response
  after server acceptance), crash, and restart all leave the journal intact; replay sends `failed` then
  `rolled_back` in order until accepted, and `serverStatus == "failed"` discards the superseded `failed`
  report while `serverStatus == "rolled_back"` clears and closes. `fallbackSurvivesFirstReportFailureAndLostResponse`
  covers both accepted and lost-response first sends plus a restart (fresh `HostRepository`, same on-disk
  journal) and asserts the journal state at the boundary. The `previous == null` path journaled only via
  `sendRollback("failed")`, which is correct — no `rolled_back` is owed.
- **RR26-002 — closed for supported servers; fail-closed plus backoff for older ones, which are now declared
  unsupported.** Every CONFLICT is reconciled against `e.currentStatus`, never the sync snapshot.
  Terminal live states (`failed`/`rolled_back`) mark the sequence terminal and install nothing;
  at-or-past live states continue; anything else (including a missing `currentStatus` from an older server)
  records a conflict and throws a retryable `AckConflictException` without journaling acceptance. ADR-0032's
  amendment (`docs/DECISIONS.md`, after :746) makes the policy explicit: clients require status in sync and
  `currentStatus` in the CONFLICT; older servers are unsupported. On device the backoff leg is broken per
  RR28-001.
- **RR26-003 — superseded by the ADR-0032 amendment** (older servers unsupported). The pre-release
  no-published-consumers premise now reads as a plain requirement instead of a compatibility compromise.
  Disposition unchanged from rereview-27: policy, not a technical fix.
- **RR26-004 — unchanged.** Not touched by 3bbd619; the Apple outbox limits from rereview-27 still stand.
- **RR27-001 — closed for supported servers.** A live `activating`/`downloading` row with a stale or absent
  forward snapshot conflicts with `currentStatus` at-or-past the acked state, so the device continues: it
  re-sends the missing state idempotently and completes the install (`liveConflictStatusControlsInstallation`,
  live `activating` → row `healthy`, bundle installed). A live terminal row closes the sequence without
  installing; the previous release keeps serving (fast path and rollback replay run before install, so any
  owed reports are delivered first — the ordering concern from rereview-27 is addressed by the reorder in
  this commit). An unsupported server fails closed and retries behind the backoff; per the RR28-001 defect
  that backoff is 1 s in the field, and the sequence needs a re-deploy to unblock — accepted only because
  such servers are declared unsupported.
- **RR27-002 — closed.** A sync snapshot of `queued`/`downloading` against a live `failed` or `rolled_back`
  row hits the terminal branch: `markTerminal` + `AckTerminalException`, no download, no install, no
  acceptance recorded (`liveConflictStatusControlsInstallation`, live `failed`: `objectCalls` empty, row
  unchanged, sequence closed). The stale snapshot is never treated as proof of the live row again.

## Server and protocol details

- `checkTransition` now attaches `Details = {"currentStatus": from}` to the CONFLICT
  (`internal/releases/deploy.go:512-515`). `httpx.WriteError` masks only `INTERNAL` (fixed message plus
  server-side log, `internal/httpx/httpx.go:269-289`); a CONFLICT problem passes through with its message
  and details intact, so `error.details.currentStatus` survives masking. The new `TestAckSchemaBounds`
  block proves the full envelope over a real HTTP round trip: real `SyncRoutes` handler + `WriteError`,
  asserting 409, `error.code == CONFLICT`, `details.currentStatus == "downloading"`.
- OpenAPI: `POST /device/ack` 409 now references the `DeviceAckConflict` response, whose description
  documents `details.currentStatus` and STALE_REVISION (schema remains the shared `Error` envelope;
  `currentStatus` is prose, not a modeled detail field).
- Android `ApiException` gains `currentStatus` parsed with null-safe casts
  (`clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:225-229`): a missing or non-object
  `details` or non-primitive value yields null, and non-JSON error bodies degrade to `HTTP_<code>` with
  null details — exactly the unsupported-server shape the fail-closed branch expects.
  `ApiClientTest.exposesConflictCurrentStatus` covers the happy parse.

## Test evidence

- Go: `TestAckSchemaBounds` exercises the real service and the real transition table over HTTP
  (`newSyncHandler` mounts `SyncRoutes` with `httpx.WriteError`). Passes locally, plain and `-race`.
- Android: `StatefulAckApi.transitionAllowed` (`AckRobustnessTest.kt:166-174`) mirrors Go's
  `checkTransition` exactly (same-state idempotent; queued → downloading/blocked/failed; downloading →
  activating/blocked/failed; activating → healthy/failed/blocked; blocked → downloading/failed/rolled_back;
  healthy/failed → rolled_back; rolled_back terminal). It is a hand-maintained mirror, not the Go handler,
  and can now model older servers via `includeConflictStatus`. The new tests assert the journaled rollback
  state at the first-send failure boundary and backoff suppression instead of the old "retry every sync"
  assertions — the latter assertions are the ones RR28-001 makes unsafe on device.
- The commit's claimed "Android core 177/0, app 131/0" unit results are not established by CI: the build
  failed at `:app:lintDebug` in the same invocation.

## Notes

- The fail-closed `recordConflict` branch is effectively unreachable on a supported server with a healthy
  journal: the journaled state never outruns the live row (a lost response heals via the idempotent
  same-state resend), and rollback replay always sends `failed` before `rolled_back`, so `rolled_back`
  never meets a live row that rejects it. It becomes reachable only through a corrupted journal.
- Fast path: `journaled()` returns true for an unreadable (corrupt) journal, and the fast path sends
  `ack("healthy")` directly without resending un-accepted intermediate states. If the row were behind
  (e.g. `downloading`), the resulting CONFLICT throws `AckConflictException`, which that path does not
  catch (only `AckTerminalException`), so the sync errors once per backoff window until a re-deploy.
  Requires journal corruption; low likelihood.
- `ack-backoff-<sequence>` files are never removed by `sweep()` (the name prefix matches `ack-` but the
  remainder is not a number), so one tiny file leaks per superseded sequence per app.
- While a backoff window is active the app is skipped entirely for that sync — grant publication,
  launcher role and owed rollback reports wait out the window (up to 1 h as designed; 1 s per RR28-001
  on device).
- The commit's secondary OpenAPI work (`x-smush-nonapi`, preview origin, drift test
  `TestOpenAPINonRouteHandlersDocumented`) is out of scope for the three findings; the OpenAPI tests pass
  locally.

## Checks

- `git show 3bbd619` in full; `deploy.go` (checkTransition, ack handler, validateAck), `httpx.go`
  (Problem/WriteError masking), `AckProgress.kt` and `HostRepository.kt` in full post-commit state,
  `AckRobustnessTest.kt` (StatefulAckApi table, new tests), `ApiClient.kt`/`ApiClientTest.kt`,
  `openapi.json` (DeviceAckConflict, Error envelope, x-smush-nonapi), ADR-0032 amendment, `minSdk`/desugaring
  in `clients/android/*/build.gradle.kts`.
- `flock … go test -p 1 -count=1 ./internal/releases/` → `ok github.com/dbirks/smush/internal/releases 0.658s`.
- `flock … go test -race -p 1 -count=1 ./internal/releases/` → `ok github.com/dbirks/smush/internal/releases 11.831s`.
- `flock … go test -p 1 -count=1 -run OpenAPI ./internal/api/` → `ok github.com/dbirks/smush/internal/api 0.128s`.
- `gh run list` for 3bbd619 (queried 2026-12-04): [Android](https://github.com/dbirks/smush/actions/runs/47394781950)
  **failure** (`:app:lintDebug` NewApi on `AckProgress.kt:45`/`:51`, 2 errors), [Security](https://github.com/dbirks/smush/actions/runs/47394782095)
  success, [Linux core](https://github.com/dbirks/smush/actions/runs/47394782013) in progress,
  [Apple Simulator CI](https://github.com/dbirks/smush/actions/runs/47394782238) pending at query time.
- [Android docs](https://developer.android.com/reference/java/nio/file/Files#readString(java.nio.file.Path,%20java.nio.charset.Charset)):
  `Files.readString` "Added in version 36.1" (desugaring revision; no platform API level), cited per RR28-001.
