# Independent Re-check 41 — older Mediums fixed but never re-verified

HEAD at write time: `71bea44` (`git rev-parse --short HEAD`). Worker `rereview-41`; nothing here was authored by this
reviewer. Three findings were re-checked as they were fixed: the original finding text, the fix commit hunks, and the
code at HEAD, with an attempt to break each (reasoning plus executed tests and one scratch test run inside
`internal/cli/` and deleted afterwards). Findings are static analysis unless a command result is quoted. The shared
worktree carries other workers' uncommitted changes (`internal/cli` and `packages/preview` were clean and unmodified by
this pass; `git status --porcelain internal/cli` printed nothing after the scratch test was removed). No native,
simulator or emulator result was observed or is claimed.

## Verdicts

| ID | Original severity | Fix commit | Verdict | Evidence (file:line at HEAD, command + result line) |
|---|---|---|---|---|
| RR10-001 | Medium | `d993086` | **CLOSED** | `internal/cli/cmd_debug.go:278-315` `writeOwnerOnly`: `os.Lstat` refuses a symlink destination with `INVALID_ARGUMENT` (`:279-284`), the payload goes to `os.CreateTemp(dir, prefix+".tmp-*")` (`:290`), `tmp.Chmod(0600)` (`:296`), then `os.Rename` (`:311`) — so the mode of any pre-existing destination is discarded, not preserved. `smush ui screenshot` uses the same writer (`internal/cli/cmd_ui.go:81`). `go test -p 1 -count=1 -run 'TestRR10001…' ./internal/cli/` → `--- PASS: TestRR10001ScreenshotTightensExistingMode (0.00s)` / `--- PASS: TestRR10001ScreenshotRefusesSymlink (0.00s)` / `PASS` / `ok github.com/dbirks/smush/internal/cli 0.016s`; whole package `go test -p 1 -count=1 ./internal/cli/` → `ok github.com/dbirks/smush/internal/cli 3.257s`. Scratch probes (below) all passed → RR41-001 Info residual only. |
| RR10-003 | Medium | `063e350` | **CLOSED** | One budget, three surfaces: `packages/preview/src/providers/index.ts:65` (`otherBytes(name)` closes over the accountant and the app in flight), `:69-87` (all three stores built with `maxAppBytes: budgetBytes` **and** `otherBytes`), `:89-91` (`accountant.register` for `db`, `files`, `storage` with live `usedBytes()` readers). Each provider prices before mutating: `providers/db.ts:594` (`storedBytes() + delta + otherBytes() <= maxAppBytes`, `QUOTA` at `:598`), `providers/files.ts:173`, `providers/storage.ts:48` (`overAppBudget`) applied at `:84` and `:132`. The accountant keeps no counters of its own (`providers/quota.ts:51-77`), so a refused write needs no rollback and a delete frees budget on the other surfaces immediately. `pnpm --filter @smush/preview exec vitest run test/quota.test.ts` → `Test Files 1 passed (1)` / `Tests 15 passed (15)`; whole package `vitest run` → `Test Files 22 passed (22)` / `Tests 300 passed (300)`. See RR41-002 for the accounting model's boundary. |
| M0-005 | Medium | `df689cb` / `ce8eb38` / `46dc4d7` (substance), `8b945eb` (TEST-MATRIX half) | **CLOSED** | Both halves of the original finding are landed. ADR half: `docs/DECISIONS.md:74` "ADR-0011 Apple signing path … Status: accepted" and `docs/DECISIONS.md:83-84` "ADR-0012 Direct LAN test plan … Status: accepted" (amended by ADR-0025, `docs/DECISIONS.md:454`, which keeps device archives owner-run). Staleness half: `docs/STATUS.md:6` names the reviewed commit and the refresh SHA (`Matrix reviewed at b71fc2f … evidence refreshed … as of 123d7e7`), and every AC/P row carries a commit/command/artifact citation — `awk` over `docs/STATUS.md` counting rows starting `| AC-`/`| P-`: 49 rows, rows without the `·` citation separator: `0`, rows without a `` `<sha>` ``: none printed (AC-19 `:119`, AC-20 `:120`, T-02 `:190` each cite commits and `gh run view` commands). What remained was the *register* line itself, still reading `open (partial ce6ae95)` (`docs/research/open-findings-2026-12-05.md:79`); that line is updated in `docs/reviews/M0-review.md` by this pass. |

## Attempted breaks (RR10-001)

Scratch test `internal/cli/zz_rr41_scratch_test.go` (written, run, deleted — no source was modified):
`go test -p 1 -count=1 -run TestRR41ScratchOwnerOnlyEdges -v ./internal/cli/` → `--- PASS:
TestRR41ScratchOwnerOnlyEdges (0.00s)` / `PASS` / `ok github.com/dbirks/smush/internal/cli 0.012s`.

* Destination pre-existing at **0666** (wider than the reported 0644) → ends `-rw-------` (0600). The rename path,
  not the create path, decides the mode.
* Destination basename containing `*` → no `*.tmp-*` stray left in the directory (`:289` neutralises the glob char).
* Destination is an existing **directory** → error (`os.Rename` → `EISDIR`), nothing clobbered.
* Destination has a **hard link** elsewhere → the write succeeds, the destination is a fresh inode at 0600, and the
  hard link keeps the *previous* bytes at its old mode. Recorded as RR41-001, not as a defect: this is ordinary
  atomic-replace semantics and the same behaviour any `rename`-based writer has.
* **Dangling** symlink destination → refused too (`Lstat` sees the link, not the missing target), and the link is left
  in place, matching the documented policy.
* TOCTOU between `Lstat` and `Rename`: an attacker who can create or swap an entry in the destination directory could
  make the rename follow their symlink. That requires write access to the operator's chosen output directory, which
  already implies replacing the file; no downgrade versus the pre-fix behaviour. Not raised as a finding.

## Attempted breaks (RR10-003)

* Budget check is inside each provider's own path before mutation, and the shared check is `otherBytes + newOwn ≤
  budget`, so a surface cannot be charged twice or exempted; `maxKvBytes`/`maxFileBytes` overrides can only tighten a
  surface (`test/quota.test.ts:335` "keeps a surface's own bound when it is tighter than the shared budget").
* Cross-surface rollback: `db.transaction` prices each op against the live store and `restore(...)` + saved id counter
  on failure (`providers/db.ts:723-741`, `:860-863`), and the accountant reads `usedBytes()` rather than a shadow ledger, so a
  rolled-back transaction cannot leave the shared figure inflated. Same for the storage staging map
  (`providers/storage.ts:114-150`). Covered by `test/quota.test.ts:236` and `:261`.
* Accounting model boundary: `providers/index.ts:67` `reader` reports a surface's bytes only for the app in flight, so
  cross-app totals are not meaningful — this is sound only because the registry is per-host with one manifest at a
  time and `PreviewHost` calls `providers.reset()` on configure and `resetSession()` (`packages/preview/src/host.ts:66`,
  `:87`). Recorded as RR41-002 (Info) so the constraint is written down where a future multi-session preview would
  trip over it; not a defect at HEAD.
* The 20 MiB default is the K-03 watch figure and equals `FILE_LIMITS.maxAppBytes`
  (`packages/preview/src/providers/quota.ts:24`), so the fix did not invent a looser bound than the hosts enforce.

## New findings

| ID | Severity | File:Line | Failure scenario | Suggested fix |
|---|---|---|---|---|
| **RR41-001** | Info | `internal/cli/cmd_debug.go:278-315` | The atomic replace gives the destination a fresh 0600 inode, but a pre-existing **hard link** to the old inode keeps the previous screenshot bytes at the previous (possibly world-readable) mode, and if the process is killed between `CreateTemp` and `Rename` a 0600 `*.tmp-*` file can remain in the destination directory. Neither contradicts the RR10-001 claim ("whatever the destination was, the bytes that land there are owner-only") and neither exposes the *new* capture; both are inherent to rename-based replacement. | Optional polish only: document the hard-link caveat in the `--output` help text, and reuse a single temp name so a killed run's stray is overwritten next time. No action required to keep RR10-001 closed. |
| **RR41-002** | Info | `packages/preview/src/providers/index.ts:60-91` | The quota accountant's per-app view is carried by one mutable `app` slot set in `invoke` (`:149-150`) and each reader returns `0` for any other app id. Correct for the current per-host / single-manifest preview (stores reset on configure and `resetSession`), but if the preview ever multiplexes sessions over one registry, a second app's writes would be charged against the first app's bytes — and neither app would see the other's usage. | If multi-session preview is ever built, key the readers by app id (a `Map<appId, BytesReader>` per surface) instead of the in-flight slot, and add a cross-app regression test. Not a defect at HEAD. |

## Register updates made by this pass

* `docs/reviews/M0-review.md` — M0-005 heading carries `CLOSED (rereview-41)`.
* `docs/reviews/rereview-10.md` — a "Re-check (rereview-41)" line under the findings table records RR10-001 and
  RR10-003 as CLOSED by independent re-check (the table has no status column).
* Not edited here (owned elsewhere, flagged for the register owner): `docs/THREAT-MODEL.md:164` and `:166` still read
  `fixed d993086 (independent re-check owed)` / `fixed 063e350 (independent re-check owed)` — this pass is that
  re-check and both verdicts are CLOSED. `docs/research/open-findings-2026-12-05.md:79` and its Medium count at
  `:118` likewise still list these three IDs.

## Commands run

* `git rev-parse --short HEAD` → `71bea44`
* `git show d993086 --stat`, `git show 063e350 --stat`, `git show d993086 -- internal/cli/cmd_debug.go`
* `timeout 600 flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run 'TestRR10001ScreenshotTightensExistingMode|TestRR10001ScreenshotRefusesSymlink' -v ./internal/cli/` → both `--- PASS`, `ok github.com/dbirks/smush/internal/cli 0.016s`
* `timeout 900 flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 ./internal/cli/` → `ok github.com/dbirks/smush/internal/cli 3.257s`
* scratch `TestRR41ScratchOwnerOnlyEdges` (created + run + deleted in `internal/cli/`) → `PASS`, `ok github.com/dbirks/smush/internal/cli 0.012s`
* `timeout 600 pnpm --filter @smush/preview exec vitest run test/quota.test.ts` → `Test Files 1 passed (1)`, `Tests 15 passed (15)`
* `timeout 900 pnpm --filter @smush/preview exec vitest run` → `Test Files 22 passed (22)`, `Tests 300 passed (300)`
* `awk` over `docs/STATUS.md` AC/P rows → 49 rows, 0 without a `·` citation, 0 without a `` `<sha>` `` citation

## Limits

The CLI and preview suites were run in the shared worktree, which carries other workers' uncommitted edits to
`clients/android/**`, `clients/apple/**` and `protocol/fixtures/**`; none of those packages were tested here and
`internal/cli` / `packages/preview` were byte-clean. `gitleaks`/`secret-scan` ran over the tree at the end. No CI run
was re-read from `gh` in this pass — CI citations were checked for form (commit · command · artifact), not re-verified
against GitHub.
