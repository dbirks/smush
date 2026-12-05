# Independent Re-Review 10

Reviewed the requested server, CLI and TypeScript changes through `32a0b45`, the architecture, threat model, cited acceptance criteria and earlier findings. Findings are static analysis unless stated otherwise. The shared worktree contains concurrent changes in `internal/api/server.go` and `internal/config/config.go`; the config-restore age setting is uncommitted and is not assessed as a committed fix. Tests below execute the shared worktree. Native hardware, simulator and emulator results were not observed.

## New findings

| ID | Severity | File:Line | Failure scenario | Suggested fix |
|---|---|---|---|---|
| **RR10-001** | Medium | `internal/cli/cmd_debug.go:219-242` | `os.WriteFile(path, data, 0600)` only applies the mode when creating a file. If the screenshot destination already exists with mode 0644, its permissions remain 0644 and potentially sensitive screen contents become readable by other local users, contrary to the stated owner-only behavior. A symlink destination is also followed. | Write a new owner-only temporary file in the destination directory and atomically replace the destination, with an explicit symlink policy; test an existing world-readable destination. |
| **RR10-002** | Low | `internal/cli/cmd_debug.go:115-139`; `internal/cli/client.go:114` | `--wait` is checked only between requests, and each HTTP request uses the unbounded command context and a separate 10-second client timeout. A stalled poll can exceed `--wait` (for example, `--wait 1ms` can take 10 seconds); the initial POST is also outside the wait deadline. | Derive a deadline context for the promised wait and use it on the relevant HTTP requests; test a stalled server and a short wait. |
| **RR10-003** | Medium | `packages/preview/src/providers/index.ts:25-28`; `packages/preview/src/providers/db.ts:65-77`, `:403-415` | The database budget supports an `otherBytes` callback, but the registry creates the database, files and storage stores independently and supplies no callback. An app can fill the database budget and also fill files/KV storage in preview, even though K-03 describes one per-app budget. A preview success can therefore become QUOTA on a device. | Wire a shared per-app quota accountant into all storage providers and cover cross-provider writes and rollback at the limit. |
| **RR10-004** | Low | `packages/preview/src/providers/db.ts:613-635`; `packages/testing/src/db.ts:34`, `:158-164`, `:250-254`, `:354-362` | The two fakes have different default page sizes (500 versus 100) and incompatible cursor encodings (decimal versus `c`-prefixed). The same app can receive a truncated page in testing but an untruncated one in preview, and a saved cursor accepted by one fake is rejected by the other. | Define a common pagination contract and shared vectors, including omitted limit and cursor continuation across host implementations. |

**Re-check (rereview-41, HEAD `71bea44`).** RR10-001 **CLOSED** — `writeOwnerOnly` (`internal/cli/cmd_debug.go:278-315`) refuses a symlink destination (`:279-284`), writes to a fresh `os.CreateTemp` file in the destination directory, `Chmod(0600)`s it (`:296`) and renames it over the target (`:311`), so an existing 0644/0666 destination cannot keep its mode; `smush ui screenshot` shares the writer (`internal/cli/cmd_ui.go:81`). `go test -p 1 -count=1 -run 'TestRR10001ScreenshotTightensExistingMode|TestRR10001ScreenshotRefusesSymlink' ./internal/cli/` → both `--- PASS`, `ok github.com/dbirks/smush/internal/cli 0.016s`; whole package `ok … 3.257s`. Residual Info notes (hard-linked previous inode keeps its old bytes/mode; killed-run stray temp) are recorded as RR41-001 in `docs/reviews/rereview-41.md` and do not reopen the finding. RR10-003 **CLOSED** — one `QuotaAccountant` (`packages/preview/src/providers/quota.ts`) wired into all three stores with `maxAppBytes: budgetBytes` plus `otherBytes` (`packages/preview/src/providers/index.ts:65-91`) and priced before mutation by each provider (`providers/db.ts:594`, `providers/files.ts:173`, `providers/storage.ts:48/84/132`); `pnpm --filter @smush/preview exec vitest run test/quota.test.ts` → `Tests 15 passed (15)`, whole package `Tests 300 passed (300)`. RR41-002 (Info) records the single-in-flight-app accounting boundary. Findings RR10-002 and RR10-004 were outside this re-check's scope. Register lines `docs/THREAT-MODEL.md:164`/`:166` still say "independent re-check owed" — this pass is that re-check.

## Verified fixed / assessed

- **M0-004: Fixed for the requested Unicode notice.** `docs/THIRD-PARTY.md:369` identifies the engine's Unicode-3.0 data and `NOTICE:78` and `:87` reproduce the notice. This is not independent legal redistribution sign-off or a fresh audit of every dependency.
- **M2-002: Fixed within the host-environment trust boundary.** `internal/build/frozen.go:86`, `:253-284`, `:310` discovers the store from a fresh host-side probe or operator override; `internal/build/deps.go:322` passes it explicitly. A compromised host environment/pnpm remains trusted; discovery failure relies on pnpm defaults, as documented in rereview-6.
- **M4-007: Fixed for operator workflow.** `internal/snapshots/rekey.go:28-66`, `:80-121`, `:326` counts envelope dependencies and rekeys; `internal/snapshots/routes.go:323-379` exposes global-admin inventory and confirmation-gated rekey. Retirement still requires the operator to use the inventory before removing a key.
- **M4-008: Fixed for assessed interleavings.** `internal/objects/gc.go:169-220` rechecks and unlinks under a write transaction; `internal/objects/objects.go:201-208` claims before publish. `internal/objects/gc_race_test.go:26` and `gc_crash_test.go:98` exercise races and crash points. These tests do not establish a full cross-process crash proof.
- **RR5-001: Fixed.** `internal/idempotency/idempotency.go:155-192`, `:251` separates reservation from replay and stops the loser before dispatch; `internal/connections/routes.go` uses the shared receipt wrapper. Cross-handle reservation coverage is in `internal/idempotency/idempotency_test.go:192`.
- **RR5-004: Fixed for HTTP and recoverable legacy fields.** `internal/jobs/queue.go:301-322`, `:413-424` retains the legacy payload hash and compares the stored operation; `internal/jobs/hash_upgrade_test.go:13` tests upgrade replay. Direct queue generation/retry-policy legacy limitations remain as assessed in RR7-008.
- **RR5-002: Fixed within the normal local backup lifecycle.** `internal/permissions/grants.go:109`, `internal/devices/devices.go:217`, and `internal/store/migrations/007_grant_revocations.sql:2` preserve tombstones; `internal/snapshots/configrestore.go:489`, `:634-663` rechecks evidence at apply and fails closed if unavailable. As in rereview-9, this assumes trustworthy local snapshot metadata, clock and tombstone DB.
- **RR5-003: Fixed, not still open for the original planning race.** `internal/snapshots/restore.go:95-105`, `:150-169` takes the revision before planning and checks it even for an empty apply; `internal/snapshots/restore_planning_guard_test.go:15` covers the window.
- **M8-004: Fixed for the original project escape.** `internal/sdkkit/install.go:102`, `:239-254`, `:286-327` uses rooted operations and atomic replacement with symlink checks; `internal/sdkkit/sdkkit_test.go:390` covers directory and final-file escapes.
- **M1-R-007: Fixed for assessed Put/GC interleavings.** `internal/objects/objects.go:64-73`, `:201-208` and `internal/objects/gc.go:169-182` coordinate publication and deletion; `internal/objects/race_test.go:20`, `:116` exercise concurrent puts and reclaimed rows. See M4-008 for the cross-process evidence limit.
- **M1-R-010: Fixed.** `internal/config/config.go:143` validates listener policy and `internal/cli/root.go:49` derives the CLI server URL through `dashboardURLForServer`.
- **M1-R-011: Fixed.** `internal/cli/cmd_admin.go:62` acquires the instance lock before offline mutation.
- **M1-R-012: Partially fixed.** `internal/cli/root.go:74-117` classifies usage errors and `internal/cli/cmd_serve.go:228-271` validates browser URLs before opening. `internal/cli/cmd_doctor.go:13-24` still returns nil after failed checks and does not pass an assets check, leaving the original minor doctor caveat.
- **M3-002: Partially fixed.** `internal/pairing/pairing.go:133-141`, `:244-252` and `ratelimit.go:8-42` bound in-process global and per-IP attempt rates, with separate pending cap and retention cleanup. Limits reset on restart (`pairing_test.go:242-271`); they do not provide a persistent global window across restarts.
- **M3-003: Partially fixed.** `internal/pairing/pairing.go:329-350`, `:441-444` uses the same public error for unknown codes and invalid proofs, tested at `pairing_test.go:168`. The paths do different work, so comparable timing was not established.
- **M3-004: Fixed for the server normalization contract.** `internal/devices/dpop.go:452-456`, `:506-527`, `:589` normalizes both sides and preserves escaped reserved paths. Shared client behavior was not independently run.
- **RR8-001: Fixed.** `internal/devices/dpop.go:589` uses `EscapedPath`; `internal/devices/dpop_test.go:413` covers request URL handling.
- **RR8-002: Fixed.** `internal/pairing/retention.go:35-55`, `:69-81` deletes expired retained records and throttles lazy sweeps; `internal/api/server.go:442-455` also runs the sweep on the server ticker. The latter file has concurrent uncommitted changes; the purge wiring itself is committed in `a1259fa`.
- **RR9-004: Fixed for the production transactional auditor.** `internal/permissions/grants.go:74-90` inserts grant and audit in one transaction. The nontransactional auditor fallback at `:92-95` still has the original failure mode; production uses `RecordTx`.
- **RR9-005: Fixed for operator recovery.** `internal/snapshots/routes.go:379-395`, `:404-436` records progress and failed backup in audit, and adds response details for typed problems; untyped errors still produce generic responses but the separate audit event identifies the failed backup. Retry semantics are in `docs/OPERATIONS.md`.
- **New db fake, CLI, and config age:** assessed as above; `packages/testing/src/db.ts` and `packages/preview/src/providers/db.ts` add fake DB behavior, with the new findings documenting observed gaps. The config age wiring is uncommitted in this shared tree and cannot be credited to HEAD.

## Commands run

- `for p in build snapshots objects idempotency jobs connections sdkkit config cli pairing devices permissions api; do flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -race ./internal/$p/; done`:
  ```text
  ok  	github.com/dbirks/smush/internal/build	17.223s
  ok  	github.com/dbirks/smush/internal/snapshots	19.024s
  ok  	github.com/dbirks/smush/internal/objects	8.261s
  ok  	github.com/dbirks/smush/internal/idempotency	2.162s
  ok  	github.com/dbirks/smush/internal/jobs	14.314s
  ok  	github.com/dbirks/smush/internal/connections	4.326s
  ok  	github.com/dbirks/smush/internal/sdkkit	4.527s
  ok  	github.com/dbirks/smush/internal/config	2.027s
  ok  	github.com/dbirks/smush/internal/cli	8.852s
  ok  	github.com/dbirks/smush/internal/pairing	3.011s
  ok  	github.com/dbirks/smush/internal/devices	8.665s
  ok  	github.com/dbirks/smush/internal/permissions	5.786s
  ok  	github.com/dbirks/smush/internal/api	88.592s
  ```
- `pnpm --filter @smush/preview test`:
  ```text
   Test Files  10 passed (10)
        Tests  69 passed (69)
  ```
- `pnpm --filter @smush/testing test`:
  ```text
   Test Files  5 passed (5)
        Tests  58 passed (58)
  ```
- `git diff --check -- docs/reviews/rereview-10.md` → no output (the review file was untracked).

## Dispositions

- **M3-002:** Global enrollment attempts now persist across service restarts in a sliding SQLite window; retention removes expired attempts. The bounded per-IP limiter remains in memory.
- **M3-003:** Unknown codes and invalid proofs both invoke proof verification, perform code lookup, and compare against an enrollment or fixed dummy thumbprint before returning the uniform error. Tests count verifier calls.
