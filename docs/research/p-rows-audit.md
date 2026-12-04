# P-01..P-18 evidence audit (docs/STATUS.md decision rows)

Audit date: 2026-12-04 · worker `audit-p-rows` · read-only except this file.
Scope: the 18 rows of `## User-approved decisions (P-01..P-18)` in `docs/STATUS.md`.
`docs/STATUS.md` was **not** edited (it is modified in the working tree by another worker; see "Concurrent edits").

Convention under test (`docs/STATUS.md` header): every claim cites `<commit> · <command> · <artifact>`
(or `<commit> · <review/CI run> · <artifact>`); `blocked` is allowed **only** for physical Watch/iPhone/Android
hardware and Apple signing, with owner steps in `docs/RELEASE-CHECKLIST.md` §1–§7 and `docs/hardware/watch-capture.md`;
`physical-device-tested` must be unused.

## Verdict

Every P row names at least one commit, at least one command and at least one artifact or CI run ID, and every
cited commit, file path, test name and CI run resolves. No row is unsupported. The problems found are quality
problems, not fabricated evidence: bare citations missing the `<commit> ·` prefix, job-level CI cited as if it
were per-test evidence, one line-number citation that drifted, three stale "open" clauses, and two rows whose
state word and their own hardware caveats disagree.

Counts verified: 68 unique cited commit SHAs → 68 resolve to `commit` (`git cat-file -t`) and are ancestors of
HEAD; 23 unique CI run IDs → all exist, 22 `success`, 1 `failure` (`47329646572`, cited by P-04 explicitly as a
red run "only as the cause of the fix" — compliant).

## Table

| Row | State in STATUS | Commit ok | Command present | Artifact / run ID ok | Problems |
|---|---|---|---|---|---|
| P-01 | implemented | yes (44916af, e7b3a91 — both `commit`) | yes (`gh run view 47247947964` → `success`, Security, head `e7b3a91`) | yes (`docs/RELEASE-CHECKLIST.md` title line 1 `Local / Private Only — P-18`; run 47247947964) | Glob `.github/workflows/*.yml` is not a citable artifact and the "no external publish steps" claim carries no command; it now has one (`node scripts/check-workflows.mjs`, `fee9d50`, verify step `workflows`). Uses the word "blocked" in a non-`blocked` row. |
| P-02 | integration-tested | yes (c0464f6, f8b77fc, dfb64d0, d31b665, 624264a, be4377a, 7007624) | yes (`gh run view 47292736508`, `gh run view 47244736483`) | yes — **verified end to end**: run artifact `sbom` on 47292736508 downloads and unzips to exactly `sbom.json` + `license-audit.json`; `dist/` is not committed (`git ls-files dist` → 0); `scripts/notices/unicode-3.0.txt`, `scripts/test-license-audit.mjs`, `NOTICE`, `docs/THIRD-PARTY.md` present at `f8b77fc` | Open item "independent redistribution notice sign-off" has no ID, owner or procedure pointer. |
| P-03 | simulator-tested | yes (089c455, 2c44c4a, 8e86e31, d31b665, be4377a, 7007624, efd4895, fd46fcb…) | yes (`make test-engine`, `make verify`, `gh run view` ×3) | yes — "`make test-engine` 17/17" reproduced from the CI log: run 47342422859 prints exactly 17 `PASS <case>` lines under `==> test-engine`; engine drift versions match `fixtures/engine-versions.json` (native 0.18.0 / preview 0.12.1 / wasm 0.10.1); `AppDataIsolationTest.kt` + `AppDataIsolationTests.swift` exist | Android test names (`QuickJsEngineTest`, `QuickJsEngineFaultTest`, `SdkBundleTest`) are cited at run 47243101368 whose log has **no** per-test lines (only compiler warnings) — job-level, not marked. Fresh-clone `make verify` clause is local-only (no artifact path). |
| P-04 | integration-tested | yes (089c455, 6fac274, 276a0cb, 1c6681a, cad4988, 2c44c4a, be4377a) | yes (`gh run view` ×2; `-race` cited) | yes (test fns present at the cited commits; `TestJobsRuntimeWiredDevice` 60 s deadline verified at `internal/api/jobs_runtime_wire_test.go:203`) | Five test names are cited bare (no `go test ./internal/<pkg>/` command). Red run 47329646572 is cited but is labelled as the cause of the fix — compliant. |
| P-05 | integration-tested | yes (24c34c5, b168b7b, ef4b69c, 1d73b64, 2605540, 62bbf83, efd4895) | yes (`gh run view 47244736483`) | yes (`internal/api/multidevice_wire_test.go::TestMultiDeviceIsolation` exists at `b168b7b`; `docs/reviews/rereview-4.md:20` records `M3-001 | High | Fixed | 24c34c5`; ADR-0030 present at `docs/DECISIONS.md:633`) | `M3-004` still awaits an independent re-review (non-hardware open, correctly listed). |
| P-06 | simulator-tested | yes (0272f9d, 8e40ebe, c79d4b4, 97e14b0, 323d096, 543704d, 12417c9, 0fc616c, 98c37ef, 9749fcd, bb9aa3c, 6cc8d1e, 929b72e, b65bba1, 24ab298, 408d716, fd46fcb…) | yes (`gh run view` ×2 + `gh run` ids in the open clause) | yes — Apple kill-gate claim verified in the log of 47339597610: inside step `Verify outbox recovery after process kill on Phone and Watch`, `OutboxProcessKillTests testPhase2RecoverAfterKill` **passed** twice (phone, watch) | Joint attribution `97e14b0 + 323d096` is imprecise: `TestSettledWinnerBeforeLoserInsert` exists at `323d096` but **not** at `97e14b0` (it belongs to the RR5-001 half). Android class list at 47243101368 is job-level (no per-test log lines). The skipped-in-suite entries for `OutboxProcessKillTests` (`SMUSH_PROCESS_KILL_DIR is unset`) are not explained, so the "kill gate" claim is easy to misread. |
| P-07 | integration-tested | yes (4a90bf2, 8e86e31, d31b665, 366446d, 259849c, b325d68) | yes (`gh run view` ×2; `scripts/test-agent-workflow.sh` present at `4a90bf2`) | yes — run 47291538215 (`Linux core`, `success`, head `366446d`) | `TestUICLIDrivesLivePreviewSession` is cited bare; P-11 cites the same test with its file path — align (and add the `go test` command). |
| P-08 | **blocked** | yes (8e86e31, 2c44c4a, 33ef057, 922c3b5, 7007624, be4377a, a7e5cfc, 21aed78, 0d08dcd, 5cfd617, 13a03a8) | yes (`gh run view` ×2) | yes (`fixtures/parity/counter/` with `bundle.js`, `signed-release.json` present at `33ef057`; both Apple UI test classes present at `922c3b5`) | Blocked reason is hardware/signing only — **compliant**. Owner steps are prose ("sign and install … run physical LAN, parity, capture, offline checks per §1–§4") and are less exact than P-09's; the row omits §5 (AC-23) although the checklist treats it as a device gate. All anchors resolve (see anchor table below). |
| P-09 | **blocked** | yes (8e86e31, 44916af, e7b3a91) | yes (`gh run view 47238288700`; owner commands `DEVELOPMENT_TEAM`, provisioning profiles, `fetch-quickjs.sh`, `sync-engine.sh`, `xcodegen generate`, `xcodebuild archive` for `SmushPhone`/`SmushWatch`, local install) | yes (hosted `macos-26` + `CODE_SIGNING_ALLOWED=NO` present in `.github/workflows/apple-simulator.yml`; `docs/RELEASE-CHECKLIST.md` §1 lines 227–326 contain exactly those commands) | Blocked reason is Apple signing only (ADR-0011) — **compliant**, and owner steps are exact. Problem: the `open:` clause "green `apple-simulator.yml` on `>= e7b3a91`" is already satisfied (`git merge-base --is-ancestor e7b3a91 7007624` → yes; run 47339597610 `success`) — stale. |
| P-10 | integration-tested | yes (2c44c4a, d31b665, be4377a, efd4895, 779700b) | yes (`gh run view` ×2) | yes — "5 `binary` cross-compile jobs" verified: `.github/workflows/linux-core.yml:283-300` matrix has exactly 5 entries (linux/amd64, linux/arm64, darwin/arm64, darwin/amd64, windows); run 47337665320 (`OCI integration`, `success`) | The sentence "(10 jobs incl. the 5 binary cross-compiles)" is duplicated in the same cell — cosmetic. |
| P-11 | integration-tested | yes (d31b665, 259849c, 10a98f6, 4a90bf2) | yes (`gh run view 47244736483`) | yes (`internal/cli/ui_cli_wire_test.go::TestUICLIDrivesLivePreviewSession`; `packages/client/src/*.ts:137-138` `getJob`/`cancelJob` with `?app=`, present at `10a98f6`) | None material. |
| P-12 | simulator-tested | yes (529ac6f, 2c44c4a, 0fc616c, 98c37ef, 922c3b5, 8e86e31, d31b665, f77fd57, 7007624) | yes (`gh run download 47307231435 -n android-instrumentation-reports` + `gh run view` ×3) | yes — **strongest artifact in the table**: the JUnit XML in that artifact records `com.smush.app.HostUiInstrumentedTest tests="5" failures="0" errors="0" skipped="0"` on the API 35 emulator (`android.yml:116`) | "register line 114" drifted: `NATIVE-003` is now `docs/THREAT-MODEL.md:116` — cite the row id, not a line number. Android class list at run 47243101368 is job-level (that run's log has no per-test lines) while the very same classes have per-class JUnit data in 47307231435. |
| P-13 | integration-tested | yes (1c6681a, 97e14b0, 323d096, d31b665, efd4895, be4377a, 7007624) | yes (`gh run view 47244736483`) | yes (`internal/api/connections_wire_test.go::TestSecretNeverReachesJSOrLogsOrSnapshot` present at `1c6681a`; `docs/reviews/rereview-4.md` records `M7-001` Fixed; packages `internal/{connections,providers,vault,appconfig}` exist) | State/wording mismatch: the row ends with a physical Watch STT capture step (hardware) but keeps `integration-tested` while P-08/P-09 use `blocked` for exactly this class of gap; the row also omits the AC ids (AC-10 / AC-21) that the linked §4 is keyed on. |
| P-14 | integration-tested | yes (1c6681a, e735f88, 3a73744, 62b2714, 611aa8b, d31b665) | yes (`gh run view 47244736483`) | yes (`internal/snapshots/rekey_test.go`, `internal/objects/gc_{race,crash}_test.go`, `docs/OPERATIONS.md` all present at `3a73744`/`e735f88`; `DependentBackups`/`CheckKeyRetirement`/`RekeyBackups` exist in `internal/snapshots`; migration `internal/store/migrations/007_grant_revocations.sql` present at `62b2714`; both restore tests exist at `1c6681a`) | Test names cited without the `go test` command; two independent re-reviews (`62b2714`, `611aa8b`) are open — correctly listed as non-hardware work. |
| P-15 | integration-tested | yes (379f573, d31b665, 366446d) | yes (`gh run view` ×2; `standalone scaffold (AC-25)` job at `linux-core.yml:155`) | yes (`internal/sdkkit/sdkkit_test.go:390,488` present at `379f573`) | Two bare citations with no `<commit> ·` prefix and no command: `TestKitSourceTreesCarryNoPublicationAuth` (added by `ef83e8f`, `internal/sdkkit/publish_guard_test.go:228`) and `tooling/test/pack.test.ts` (added by `3bd411b`). |
| P-16 | integration-tested | yes (b325d68, 781ef59, 6574e9f, d31b665) | yes (`gh run view 47244736483`; `pnpm store path`) | yes (`internal/build/frozen_store_test.go` present at `b325d68`; `scripts/check-python-lock.sh` + `scripts/test-check-python-lock.sh` present at `781ef59` and wired as verify step `python-lock`, `scripts/verify.sh:134`; `git show --stat 6574e9f` confirms the 12.23.0→12.26.0 bump and `package.json:6` now reads `pnpm@12.26.0`) | `uv` clause verified as truly `n/a`: `git ls-files '*.py'` → empty (the only `.py` files are gitignored `.work-*` scratch dirs). |
| P-17 | simulator-tested | yes (b65056f, e7b3a91, 2c44c4a, 8e86e31, d31b665, d3a3bbf, 7007624) | yes (`gh run view` ×3) | yes (the three cited Swift test methods exist at `b65056f`/`e7b3a91`; `examples/counter`, `examples/counter-react`, `packages/{ui,react,sdk,testing}` exist) | `@smush/testing/contracts/counter` reads like a path but is a package **export subpath** (`packages/testing/package.json` → `packages/testing/src/contracts/counter.ts`); Android class list at run 47243101368 is job-level (same fix as P-03/P-12). |
| P-18 | implemented | yes (44916af, e7b3a91, d8790d8) | weak — `gh run view 47247947964` is the only command verb; `scripts/test-secret-scan.sh` is cited as a path, not a command | yes (run 47247947964 `success`; `docs/RELEASE-CHECKLIST.md` line 1; `scripts/test-secret-scan.sh` executable at `d8790d8`) | Weakest row. `TestKitSourceTreesCarryNoPublicationAuth` / `TestPublicationGuardRejectsKitCarryingNpmrc` have neither commit nor command (both `internal/sdkkit/publish_guard_test.go:228,256`, added `ef83e8f`). The open item "CI workflow lint rejecting unapproved external publish/push steps" is **done**: `scripts/check-workflows.mjs` (header line 2 says "P-18: CI lint. Rejects unapproved publish/push steps") landed in `fee9d50` (ancestor of HEAD, 2026-12-03), hardened in `0696434`, and runs as verify step `workflows` (`scripts/verify.sh:136`) inside the green `verify` job. |

## Cross-cutting problems

1. **Job-level CI cited like per-test evidence (Android).** Run `47243101368` (`Android`, `success`) contains no
   per-test lines for `QuickJsEngineTest`, `QuickJsEngineFaultTest`, `SdkBundleTest`, `OutboxKillTest`,
   `OutboxPersistenceTest`, `ReleaseRecoveryTest`, `ShellTest`, `LauncherTwoAppsTest`, `LauncherCrashRecoveryTest`,
   `HealthCandidateIsolationTest` — Gradle prints class names only on failure (the STATUS header already says so for
   newer runs, but rows P-03, P-06, P-12, P-17 cite that run without the "(job level)" tag). All twelve classes do
   have per-class JUnit data in run `47307231435`'s `android-instrumentation-reports` artifact (verified: 4/0, 5/0,
   1/0, 1/0, 1/0, 1/0, 2/0, 1/0, 1/0, 2/0 failures=0), which P-12 already knows how to cite.
2. **Apple log detail that can be misread.** In run 47339597610 the ordinary suites *skip*
   `OutboxProcessKillTests` (`SMUSH_PROCESS_KILL_DIR is unset`); the pass only appears in the dedicated
   `Verify outbox recovery after process kill on Phone and Watch` step. P-06's wording is true but should name the step.
3. **Local-only evidence repeated in 11 rows.** The fresh-clone `make verify` clause ("newest local …, `verify: all
   steps passed`") has no artifact path and cannot be re-verified; the header declares it local-only, so the rows
   should either drop it or point at a stored log.
4. **Stale CI-position claims (partly self-healed during this audit).** At read time rows said "Apple CI pending
   at/after `fd46fcb`"; run `47342286359`@`fd46fcb` has since concluded `success`. A concurrent status-refresh worker
   meanwhile updated P-03/04/05/06/07/10/11/13/14/15/16 to cite `47357428553` (`Linux core`, `success`, head
   `779700b`) and `47357428389` (`Apple Simulator CI`, `success`, head `779700b`) — both verified, plus new commit
   citations `4e0ba87` and `779700b` (both `commit`). Heads `150b9dd` (`47347169122`) and `455d80d` (`47348460345`)
   are Apple **failures**, so "everything after 7007624 is pending" phrasing must stay head-specific.
5. **State-word collisions.** Only P-08 and P-09 are `blocked`, both with hardware/signing blockers — compliant with
   the header rule and no row uses `physical-device-tested`. But P-01 ("blocked on personal signed build execution"),
   P-03 ("blocked for physical Watch/iPhone/Android execution") and P-13 ("physical Watch STT capture per …") carry
   the word/clause while holding non-blocked states; prefer "owner hardware step pending".
6. **Citation-compression.** Many rows use `<commit> · <test name>` with no command. The convention asks for the
   command; the cheap fix is `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run <Test> ./internal/<pkg>/`
   or the CI step name.

## RELEASE-CHECKLIST anchor check (all 14 anchors used by P rows)

| Anchor used | Target heading | Resolves |
|---|---|---|
| `#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011` (×6 rows) | `docs/RELEASE-CHECKLIST.md:227` | yes |
| `#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012` | `:327` | yes |
| `#3-android-signed-release-apk-local-keystore--never-commit-keys` | `:524` | yes |
| `#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02` | `:619` | yes |
| `#6-android-outbox-power-loss-durability-native-013` | `:786` | yes |
| `#7-apple-outbox-power-loss-durability-native-013` | `:868` | yes |
| `hardware/watch-capture.md` (×2) | `docs/hardware/watch-capture.md` | yes |

(§5 `#5-physical-device-debug-session-and-screenshot-ac-23` is used by the AC/milestone rows but not by any P row.)

## Fixes needed (suggested STATUS edits — none applied here)

1. **P-18** — delete the completed open item "CI workflow lint …" or replace it with `fee9d50 · node
   scripts/check-workflows.mjs · verify step `workflows` (green in `linux-core.yml` `47357428553`)`, hardened by
   `0696434`; add `ef83e8f · internal/sdkkit/publish_guard_test.go::TestKitSourceTreesCarryNoPublicationAuth,
   ::TestPublicationGuardRejectsKitCarryingNpmrc` and write the command as `bash scripts/test-secret-scan.sh`.
2. **P-15** — attach commits to the two bare citations: `ef83e8f` (`publish_guard_test.go:228`) and `3bd411b`
   (`tooling/test/pack.test.ts`).
3. **P-09** — drop the stale open clause "green `apple-simulator.yml` on `>= e7b3a91`"; cite `47339597610`
   (`7007624` ⊇ `e7b3a91`) and now `47357428389` (`779700b`), then keep only the signing blocker.
4. **P-01** — replace the glob with the gate: `fee9d50 · node scripts/check-workflows.mjs · .github/workflows/*.yml`
   (P-18 policy), and reword "blocked on personal signed build execution" as an owner step (§1–§3).
5. **P-03 / P-06 / P-12 / P-17** — tag run `47243101368` test-name lists `(job level)` and add the per-test
   citation `529ac6f · gh run download 47307231435 -n android-instrumentation-reports · JUnit XML per class`
   (counts listed above).
6. **P-06** — split the joint `97e14b0 + 323d096` attribution (`RR5-001` test is `323d096` only), name the CI step
   for the kill gate, and note that the suite run skips it when `SMUSH_PROCESS_KILL_DIR` is unset.
7. **P-13** — restate the tail as "owner hardware step pending (AC-10, AC-21; §1/§2/§4)" so the row's state word and
   its blocker agree, or move the row to `blocked` per the header rule.
8. **P-12** — replace "register line 114" with the stable `docs/THREAT-MODEL.md` row id `NATIVE-003` (line has drifted
   to 116).
9. **P-10** — remove the duplicated "(10 jobs incl. the 5 binary cross-compiles)" clause.
10. **P-02** — give "independent redistribution notice sign-off" an ID/owner and a procedure pointer like the hardware
    rows have.
11. **All rows with the fresh-clone clause** — keep it only in the header, or cite a stored log path; it is currently
    unverifiable evidence duplicated across P-03/04/05/06/07/10/11/13/14/15/16.
12. **Rows citing bare test names** (P-04, P-07, P-14, P-18) — add the run command so each citation is the full
    `<commit> · <command> · <artifact>` triple the header demands.

## How this was checked (commands)

- `awk 'index($0,"| P-NN |")==1' docs/STATUS.md` → one file per row; `grep -oE '\b[0-9a-f]{7}\b'`,
  `grep -oE '\b[0-9]{9,12}\b'` for commits and run IDs.
- `git cat-file -t <sha>` and `git merge-base --is-ancestor <sha> HEAD` for all 68 commits;
  `git cat-file -e <commit>:<path>` and `git grep -lE '<test name>' <commit>` for commit↔artifact pairings.
- Existence greps for files/dirs (`docs/RELEASE-CHECKLIST.md`, `scripts/*`, `internal/**_test.go`,
  `clients/android/**`, `clients/apple/**`, `fixtures/parity/counter`, `packages/testing/package.json`).
- `gh run view <id> --json databaseId,workflowName,headSha,conclusion` for all 23 run IDs;
  `gh api repos/dbirks/smush/actions/runs/<id>/artifacts --jq '.artifacts[].name'`;
  `gh run download 47292736508 -n sbom`, `gh run download 47307231435 -n android-instrumentation-reports`;
  `gh run view <id> --log` grepped for `PASS`, `Test Case … passed` and the kill step (no logs committed; scratch in
  `.work-audit-p-rows/`, gitignored).
- Anchor check: headings from `grep -n '^### ' docs/RELEASE-CHECKLIST.md` compared with the slugs used in the rows.
- Not checked: the fresh-clone `make verify` runs (local-only by the row's own wording) and any hardware step.

## Concurrent edits

`docs/STATUS.md` is modified in the shared working tree by another worker (`git diff --stat` → 49 changed lines,
11 P rows). That worker's new citations were re-verified before writing this file (commit `4e0ba87`, `779700b`;
runs `47357428389`, `47357428553` — all resolve, both runs `success` with matching heads) and they resolve the
"Apple CI pending at/after `fd46fcb`" staleness noted in fix 3.
