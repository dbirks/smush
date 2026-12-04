# Flake sweep — timing / port / ordering flakiness (2026-12-04)

Sweep scope: `grep -rn --include=*_test.go -E 'time\.(Since|Sleep)|Millisecond|WallTime|WithTimeout|:[0-9]{4,5}"|127\.0\.0\.1:[0-9]' internal cmd`
plus TS tests (`packages/*/test`, `web/src/**/*.test.ts`) for `setTimeout`/fixed ports.
Motivation: hosted CI runners are ~3x slower than local, especially under `-race`.

Excluded per task: `internal/backend/wasm/**`, `internal/audit/**`, `internal/obs/**`,
`internal/api/outbox_replay_contract_test.go`, `internal/debugsess/**`, `internal/appconfig/**`,
`internal/preview/**`, `internal/sdkkit/**`, `internal/vault/**`, `packages/preview/**`.

## Fixed

| File:line | Risk | Change |
|---|---|---|
| `internal/cli/cmd_debug_rr10_test.go:171` (`TestRR10002WaitBoundsStalledPoll`) | Asserted an upper bound on wall time (`elapsed > time.Second`) for a CLI that promises `--wait 200ms`. The budget covers CLI in-process startup + a stalled HTTP round trip + timeout handling; on a 3x-slower -race runner a correct run can exceed 1 s. | Ceiling raised 1 s → 5 s. Intent preserved: the assertion still proves the CLI gives up with `TIMEOUT` (exit 8) instead of hanging; a 5 s budget cannot pass for a hung CLI. |
| `internal/cli/cmd_debug_rr10_test.go:186` (`TestRR10002WaitBoundsInitialPost`) | Same pattern: `elapsed > time.Second` upper bound vs `--wait 200ms`. | Ceiling raised 1 s → 5 s, same rationale. |

## Flagged, left as-is (reviewed, no change)

Go — elapsed-time upper bounds with generous headroom:

| File:line | Test | Why left |
|---|---|---|
| `internal/store/busy_test.go:194` | `TestSleepCtxHonoursContext` | 1 s ceiling on an *immediate* return from a canceled `sleepCtx`; margin is huge, slow runners only add scheduler latency of ms. |
| `internal/store/busy_test.go:205` | `TestSleepCtxHonoursContext` | 250 ms ceiling vs a 30 ms deadline. The other outcome (full 300 ms sleep of attempt 29) sits *above* the ceiling, so the check discriminates; Go timer precision holds even under -race. |
| `internal/store/busy_test.go:265,429` | `TestBeginImmediateStopsAtContextDeadline`, `TestConnBusyPropagatesContextErrors` | 2 s ceiling vs a 120 ms context deadline; the "ignored the deadline" failure mode takes ~2.2 s (20 attempts × 10 ms backoff), so the ceiling separates the two outcomes with margin on both sides. |
| `internal/store/busy_test.go:344,449` | `...NonBusyErrorWithoutRetry`, `TestConnBusyPropagatesNonBusyError` | 500 ms / 1 s ceilings on *immediate* returns of permanent errors. |
| `internal/store/busy_test.go:293,397` | `...GivesUpAfterBudget` | Lower bound (`elapsed < totalBackoff-200ms`), safe on slow runners; the test is intentionally ~2 s long. |
| `internal/backend/manager_coverage_test.go:685` | `TestManagerConcurrencySlotsRefuseTheOverflowInvoke` | `waited < 100ms \|\| waited > 5s`. The wait is bounded by timer constants (`acquireWait=250ms`, `acquirePoll=20ms` in `manager.go`), so machine speed cannot stretch it anywhere near 5 s; the 100 ms floor only gets easier on slow runners. |
| `internal/backend/manager_coverage_test.go:781-792` | `TestManagerContextCancellationReleasesSlot` | Already fixed for CI: the comment notes the wall-time ceiling was deliberately removed (only the CANCELLED code and a 30 ms floor are asserted). |
| `internal/jobs/worker_slot_test.go:152-164` | `TestRunnerWaitsInsteadOfSpinning` | `ticks>6` / `claims>6` per ~250 ms and a 150 ms process-CPU burn guard. All are *upper* bounds on spin: with a 100 ms poll sleep, slow runners produce fewer iterations and less CPU, never more. |
| `internal/jobs/worker_test.go:132` | `TestRunnerTimeoutSettlesUnknownOutcome` | 300 ms `time.Sleep` before re-asserting the job did not move. The state is terminal (`unknown_outcome`); a correct run never changes it, so the sleep cannot make a slow run fail — it only widens the observation window. |
| `internal/api/jobs_sigkill_test.go:107` | `TestSigkill...` stability check | 500 ms sleep then re-reads the settled job to prove no mutation/duplication. Terminal state; same reasoning. Its waits (`sigkillSettle`, healthz, bootstrap token) all poll against 10–60 s deadlines. |
| `internal/api/server_test.go:124`, `integration_test.go:155`, `tls_wire_test.go:217`, `jobs_restart_wire_test.go:416`, `jobs_runtime_wire_test.go:214`, `jobs_sigkill_test.go:349,374` | health/job poll loops | 15–200 ms sleep is the poll interval inside loops with explicit 5–15 s deadlines. Correct pattern. |
| `internal/connections/broker_test.go:334` | `TestBrokerLimitsAndTimeout` | 600 ms sleep is the *server under test* (to trigger the 100 ms client timeout), not a wait. |
| `internal/scaffold/sync_script_test.go:327` | sync-script churn | 1 ms sleep rate-limits a background writer goroutine; no wall-time assertion on it. The observed MkdirAll/cleanup flake is already fixed by the documented goroutine drain before cleanup. |
| `internal/snapshots/restore_concurrency_test.go:121` | `TestRestore...Concurrency` | 100 µs writer pacing; the 300-attempt loop only *exits early* on success and a post-quiescence retry loop of 20 follows, so a slow writer cannot exhaust the budget into a failure. |
| `internal/auth/b2_fixes_test.go:77,94` | login burst tests | Small sleeps keep goroutines alive / stagger bursts; assertions are atomic counters, not wall time. |
| `internal/cli/ui_cli_wire_test.go:421,575` | `uiWirePage` loops | 5/10 ms `time.After` inside `select` loops bounded by a 30 s deadline or ctx/stop channels. |
| `internal/cli/cmd_debug_command_test.go:200` | `TestDebugCommandTimeout` | Shrinks the poll interval to 1 ms; the test asserts the `TIMEOUT` code, not elapsed time. |
| `internal/providers/live_test.go` | `TestLiveProvider` | Skips unless `SMUSH_LIVE_PROVIDER=1` (owner-only, never set in CI); 3 min deadline is generous. |
| `internal/backend/oci/integration_test.go` | gated by `//go:build oci` | Does not run in the default CI profile. |
| `internal/build/frozen_test.go:77`, `frozen_store_test.go:183` | 60 s / 30 s context deadlines around "eventually" builds | Already generous. |
| `internal/perf/perf_test.go` | `TestLoad` | Skips unless `SMUSH_PERF=1`; logs percentiles, asserts no budgets. |

Go — fixed ports: none found. Every test listener uses `127.0.0.1:0` or `httptest.NewServer`
(`doctor/checks_dev_test.go:296`, `api/tls_wire_test.go:97`, broker/rr10 suites all use `httptest`),
and `config_test.go` port strings are pure parse/validate fixtures, not sockets.

Go — map/goroutine ordering and whole-body comparisons: the elapsed-time and port sweeps above are
the mechanical surface. Fixture timestamps in `store`/`jobs` tests are insert-only (stable fields
compared afterwards); no test compares a whole response body whose bytes a background worker can
change (the one known case, `api/outbox_replay_contract_test.go`, is owned by another worker).

## TypeScript

Clean. All timer-dependent tests run on virtual clocks or fake timers:

- `packages/testing/test/host.test.ts` — timers are the mock host's virtual clock (`host.advance`), never wall time.
- `packages/sdk/test/bridge.test.ts` — `vi.useFakeTimers()` + `advanceTimersByTimeAsync`.
- `packages/{react,runtime,ui}/test/fake-host.ts`, `react.test.tsx` (incl. the "setTimeout-only scheduler" test) — drive the fake host's virtual clock; the `setTimeout(res, 0)` yields are macrotask flushes, not assertions.
- `web/src/pages/*.test.tsx`, `web/test/*.tsx` — no `setTimeout`/wall-clock assertions (the one `new Promise` is a never-resolving fetch stub in `Preview.test.tsx`).
- No TS test binds a fixed port; `packages/preview/**` (excluded) matches only string literals in parse fixtures (`frame.test.ts`), no sockets.

## Verification

- `gofmt -l internal/cli` → empty
- `flock ~/.cache/pi-orch/smush/go.lock go test -race -count=3 ./internal/cli/` → see run log (worker report)
