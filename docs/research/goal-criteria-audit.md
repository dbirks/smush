# Goal-criteria audit — independent check of the repo against the five done-criteria

Auditor: independent pi worker (task `audit-goal-criteria`). Date: 2026-12-05. Read-only audit; this file is the
only file written.

- Repo: `/home/david/dev/smush`, HEAD `e9b8935` (2026-12-04, "RR21-001..004: ack queue compaction is loop erasure…").
- Caveat: the working tree carried uncommitted edits to `docs/STATUS.md`, `docs/ARCHITECTURE.md`, `docs/AGENT-WORKFLOW.md`,
  `docs/sdk/environments.md`, `examples/README.md` and an untracked `docs/research/p-rows-audit.md` at audit time
  (other workers active). Where STATUS.md content is cited, it is the **working-tree** content.
- Methods: `git log`, `grep`/file reads, `gh run list --limit 40 --json name,headBranch,headSha,conclusion,databaseId`,
  no `go test`/`pnpm test` execution (read-only mandate; test evidence below is from CI runs cited by the repo and the
  workflow queries, not re-run locally).

---

## Criterion 1 — STATUS.md rows AC-01..AC-31 and P-01..P-18: implemented-and-tested with commit + command + artifact, or blocked with exact owner steps

**Verdict: met** (all 49 rows present; every non-blocked row records commit(s), command/CI run, and artifact; every
blocked row is blocked only for physical hardware or Apple signing, each with an exact owner-step procedure).

### Coverage check

`grep -oE '^\| (AC|P)-[0-9]+' docs/STATUS.md | sort | uniq -c` → exactly one row each for AC-01..AC-31 (31) and
P-01..P-18 (18); no duplicates, no missing IDs.

### Per-row status (working-tree `docs/STATUS.md`)

| Row | Line | Status in STATUS.md | Evidence recorded (commit · command · artifact) |
|---|---|---|---|
| AC-01 | 81 | integration-tested | `d31b665` · `gh run view 47244736483` linux-core `verify` + `e2e preview (AC-01)`; `0bc033e`/`8ff31f0` manual Node-free checks, screenshots committed in `docs/reviews/node-free-check-2026-12-04/` (dir present); `TestJobsSurviveSIGKILL`, `TestServerLifecycleInfoAndRestartPreservesID` |
| AC-02 | 82 | integration-tested | `d31b665` · `gh run view 47244736483`; named tests `TestBootstrapOnceOnly`, `TestCSRFRequiredForCookieSessionsNotBearer`, `TestTLSRemoteAuthAndLockout` etc. |
| AC-03 | 83 | integration-tested | `24c34c5` `M3-001..004`; `d31b665` run; `TestRefreshBogusTokensWriteNoReplayRows`, `TestEnrollmentGlobalRateLimit` |
| AC-04 | 84 | **blocked (hardware/signing)** | evidence `33ef057` parity fixtures, `2c44c4a` android.yml, `8e86e31` apple-simulator.yml; owner steps → Release Checklist §1/§2/§3 |
| AC-05 | 85 | **blocked (hardware/signing)** | `b9f5caf` `LiveTLSTests` (real `URLSession` pin tests); green Apple `47339597610` ⊇ `b9f5caf`; owner steps → §1/§2 |
| AC-06 | 86 | simulator-tested | `45c2c0c`+`12417c9` Apple `ReleaseCacheCrashTests`; `2c44c4a` Android `ReleaseVerifierTest`/`ReleaseRecoveryTest`; `NATIVE-005` re-review `rereview-8` |
| AC-07 | 87 | integration-tested | `0dce2da` OOM/timer fatal; `089c455` `TestMemBombContained`; `d31b665` linux-core `verify` (`internal/backend/wasm`, `internal/permissions`, `internal/connections`); `RR10-004` CLOSED `54faacf` |
| AC-08 | 88 | simulator-tested | `f4b69a2`/`f77fd57` Android `LauncherTwoAppsTest`/`LauncherCrashRecoveryTest`; `922c3b5` Apple two-app + crash UI tests; `NATIVE-003` CLOSED (`rereview-14`) |
| AC-09 | 89 | integration-tested | `1c6681a` `internal/appdata/reopen_test.go`, `diskfull_test.go`, `restore_concurrency_test.go`; `2605540` `TestMigration009Buckets`; open clauses (per-test CI confirmation, RR5-002/003 re-reviews) are recorded, non-blocking |
| AC-10 | 90 | **blocked (hardware)** | voice.* implemented on both hosts (`62958c3`/`9c40a38` Apple, `a34b1d5` Android) with tests + green CI jobs; blocked only for physical capture/durability/latency; owner steps → §1/§2/§4 + `docs/hardware/watch-capture.md` ("Not yet measured on real hardware") |
| AC-11 | 91 | integration-tested | `0272f9d` `TestJobsSurviveSIGKILL`; `97e14b0`+`323d096`+`57806f0` `M5-001/002`, `RR5-001/004`; `fd46fcb` `OutboxServerRestartTest` (real child process, RR16-001); power-loss half is an owner hardware gate (checklist §6/§7) |
| AC-12 | 92 | integration-tested | `d31b665` linux-core `verify` `internal/providers` (`TestAdapters`, `TestProviderAliasesAreIndependent`, `TestLiveProvider` opt-in); open: optional owner `SMUSH_LIVE_PROVIDER=1` run (documented, not a hardware/signing block — recorded as an optional external check) |
| AC-13 | 93 | integration-tested | `1c6681a` `TestSecretNeverReachesJSOrLogsOrSnapshot`; `rereview-4` M7-001 Fixed |
| AC-14 | 94 | integration-tested | `089c455` `TestMemBombContained`; `6fac274`+`276a0cb` `TestInvokeJobs`, `TestBackendNotesSurviveRestart`; `rereview-4` M0-001 Fixed |
| AC-15 | 95 | integration-tested | `cad4988` `TestUnavailableWhenPodmanAbsent` (503 `UNAVAILABLE`), `TestPolicy`, `TestAvailability`; `2c44c4a` `oci-integration.yml` rootless Podman green `47243101440` |
| AC-16 | 96 | integration-tested | `1c6681a` `M4-001..003/006/009` tests; `e735f88` rekey; `3a73744` GC race/crash; RR5-002/003 re-review pending (recorded, non-blocking) |
| AC-17 | 97 | integration-tested | `259849c` `TestUICLIDrivesLivePreviewSession`; `d31b665` linux-core `verify` incl. `packages/preview/e2e/preview.spec.ts` + `e2e preview (AC-01)` |
| AC-18 | 98 | integration-tested | `4a90bf2`+`8e86e31` `scripts/test-agent-workflow.sh` + linux-core `agent workflow (AC-18)`; `b325d68` `docs/AGENT-WORKFLOW.md` |
| AC-19 | 99 | simulator-tested | full CI-snapshot row: green linux-core/android/apple/security/oci runs with run IDs, heads, and `gh run view` commands; hardware kept distinct from CI |
| AC-20 | 100 | implemented | `rereview-12`/`rereview-13` dispositioned; `security.yml` 4/4 green (`47247947964` et al.); `scripts/test-secret-scan.sh`; open items (RR5-002/003 re-reviews, RR17-001..003 fixes, THREAT-MODEL SEC-04 refresh) explicitly recorded in-row |
| AC-21 | 101 | **blocked (hardware/signing)** | `9539ce6`+`f6f8705` `CaptureIntent`/`CaptureShortcut` + watch UI test; owner steps → §1/§2/§4 + watch-capture.md |
| AC-22 | 102 | **blocked (hardware/signing)** | `d31b665` linux-core `qr_test.go` (6 tests); `2c44c4a` Android `PairingLinkTest`; `8e86e31` Apple `PairingQRTests`; known decision recorded (no QR TTL: QR carries no secret); owner steps → §1/§2 step 3 |
| AC-23 | 103 | **blocked** (physical-device evidence) | `d31b665` linux-core `internal/debugsess`/`internal/preview` tests; `83fcde1`+`5dbe1f5` Android debug session (10 JVM + 6 instrumented tests, run `47273084149`); `980ae22` Apple background-close tests green in `47339597610`; owner steps → §5 |
| AC-24 | 104 | simulator-tested | `9329315`/`2149ca7` Apple A2UI UI tests; `415e5b0` Android `A2uiStarterTest`; `d31b665` linux-core fixture checks + 17/17 example tests |
| AC-25 | 105 | integration-tested | `379f573` `M8-004` install tests; `c321056`+`b325d68` `frozen_store_test.go`; linux-core `standalone scaffold (AC-25)` green |
| AC-26 | 106 | simulator-tested | `b65056f`+`e7b3a91` Apple `SDKBundleTests` (raw-TS vs React matching trees); `d3a3bbf` shared counter contract; green CI heads cited |
| AC-27 | 107 | simulator-tested | `e085def`/`8e40ebe` Android registry parity + denial tests; `b65056f` Apple catalog parity guarded by `TestAppleCatalogCopy`; `pnpm sdk:check` in `verify` |
| AC-28 | 108 | simulator-tested | `9b1da05` `TestConfigSyncWire`; `baf29e6`+`6cc8d1e`+`0fc616c` Android `ConfigSchemaTest`/`HostRepositorySyncTest`/`HostRepositoryCrashTest`; Apple `ConfigCacheTests` |
| AC-29 | 109 | integration-tested | `feb716d`+`c321056`+`b325d68` `M2-002` frozen-store tests, CI bypass guard; re-review delivered (rereview-6/7/10) |
| AC-30 | 110 | simulator-tested | `09d0fa5` `node --test scripts/conformance-report.test.mjs` 20/20; conformance jobs in all three CI workflows (run IDs cited); `make verify` runs `conformance-selftest` |
| AC-31 | 111 | integration-tested | `d31b665` linux-core `verify` (`web/src/pages/SourceEditor.test.tsx`, `web/e2e/console.spec.ts`); `docs/console-editor.md` |
| P-01 | 58 | implemented (+ signing-blocked clause) | `44916af` RELEASE-CHECKLIST "Local / Private Only — P-18", no publish steps in workflows; `security.yml` green; owner steps → §1–§3 |
| P-02 | 59 | integration-tested | `c0464f6` security.yml `license audit + SBOM` (artifact `sbom`); `f8b77fc` Unicode-3.0 notice; open: independent redistribution notice sign-off (recorded) |
| P-03 | 60 | simulator-tested | engine evidence across all three workflows; `R-01` engine-version drift tracked; physical execution blocked per §1–§3 (recorded in row) |
| P-04 | 61 | integration-tested | `internal/api`/`internal/backend`/wasm tests; `cad4988` podman-absent; `2c44c4a` `oci-integration.yml` green |
| P-05 | 62 | integration-tested | `24c34c5` `M3-001..004`; `b168b7b` `TestMultiDeviceIsolation`; known decision documented (jobs app-scoped across devices) |
| P-06 | 63 | simulator-tested | outbox/release-cache tests on server + both hosts; NATIVE-010/011/013 CI delivered (run IDs); power-loss half owner-gated §6/§7 |
| P-07 | 64 | integration-tested | `4a90bf2` agent workflow script + CI job; `259849c` UI-CLI test; `docs/AGENT-WORKFLOW.md` |
| P-08 | 65 | **blocked (hardware/signing)** | simulator/emulator evidence on all three hosts + `fixtures/parity/counter`; owner must sign/install + physical LAN/parity/capture checks → §1–§4 + watch-capture.md |
| P-09 | 66 | **blocked (signing)** | hosted `macos-26` CI `CODE_SIGNING_ALLOWED=NO`; ADR-0011: signing cannot run in CI; owner steps → §1 |
| P-10 | 67 | integration-tested | linux-core 10 jobs incl. 5 binary cross-compiles; `oci-integration.yml` green |
| P-11 | 68 | integration-tested | linux-core `verify`/`e2e preview (AC-01)`/`agent workflow (AC-18)`; `TestUICLIDrivesLivePreviewSession` |
| P-12 | 69 | simulator-tested | Android launcher/crash tests + JUnit XML `529ac6f`; Apple launcher UI tests; `TestLauncherAuthorization`; known decision documented (launcher is a JS app) |
| P-13 | 70 | integration-tested | `TestSecretNeverReachesJSOrLogsOrSnapshot`; `internal/connections`/`providers`/`vault`/`appconfig` in `verify`; physical STT capture → §1–§4 |
| P-14 | 71 | integration-tested | M4 test suite + rekey + GC race/crash; RR5-002/003 re-review pending (recorded) |
| P-15 | 72 | integration-tested | `M8-004` install tests; `TestKitSourceTreesCarryNoPublicationAuth`; namespace ownership unconfirmed by design (recorded) |
| P-16 | 73 | integration-tested | `M2-002` `frozen_store_test.go`; `781ef59` `check-python-lock.sh` (uv clause `n/a`, no Python in repo, enforced) |
| P-17 | 74 | simulator-tested | same evidence family as AC-26/AC-27 |
| P-18 | 75 | implemented | `44916af` checklist; `security.yml` 4/4; `scripts/test-secret-scan.sh`; `TestPublicationGuardRejectsKitCarryingNpmrc`; open: CI workflow lint for external publish/push steps (recorded in-row and in "Other open items", line 194) |

### Blocked-row check (allowed only: physical Watch/iPhone/Android hardware, Apple signing)

Blocked rows: AC-04, AC-05, AC-10, AC-21, AC-22, AC-23, P-08, P-09 (plus signing clauses inside implemented P-01 and
simulator-tested P-03/P-12/P-13). Each block is labelled **hardware** or **signing** and links to a numbered procedure
in `docs/RELEASE-CHECKLIST.md` "Blocked items → owner procedure" (line 205 table) whose sections exist with exact
steps: §1 Apple signing/archive (line 227), §2 physical Watch/iPhone LAN (line 327), §3 Android signed APK
(line 524), §4 capture/dictation measurement (line 619), §5 physical debug session (line 689), §6/§7 outbox
power-loss (lines 786/868). No row is blocked for a non-hardware, non-signing reason.

### Remaining gaps (criterion 1)

1. **Pending independent re-reviews** (recorded in STATUS lines 189–190): `RR5-002` (`62b2714`, High), `RR5-003`
   (`611aa8b`, Medium, fixed), host `files.*`/`db.*` commits, and the RR17-001/002/003 fixes (`150b9dd`/`455d80d`)
   awaiting a rereview-18 verdict + green CI at those heads. These keep AC-20's "threat model reviewed" claim at
   process-level (not a claim of unfixed Critical/High: the milestone ledger below records every C/H as fixed/accepted).
2. **P-18 enforcement lint missing**: the row is `implemented`, but its own open clause (and STATUS line 194) names
   "CI workflow lint rejecting unapproved external publish/push steps" as still open. Policy is documented and CI
   greps pass today, but the automatic gate does not exist yet.
3. **Per-test CI log review outstanding** (AC-19 line 99, AC-07/09/26/27/30 "open:" clauses): native host commit
   evidence is at job level; step-level log inspection of green Apple/Android runs is still an open recorded item.
4. **Stale-run risk**: STATUS repeatedly warns that cited green runs get superseded within minutes; rows were
   refreshed to `linux-core 47357428553`/`779700b` etc. (matching my `gh` query below) but this refresh churn is
   itself a maintenance risk, not a criterion failure.

---

## Criterion 2 — `make verify` covers Go tests (race where supported), pnpm build/typecheck/lint/test, sdk:check, Playwright E2E

**Verdict: met.**

Chain: `Makefile:92` `verify: → scripts/verify.sh`. Steps (`scripts/verify.sh:131-149`):

| Required gate | Where it really runs |
|---|---|
| Go tests | `verify.sh:141` `step test-go make test-go` → `Makefile` `test-go:` = `go vet ./...` + `go test ./...` + `CGO_ENABLED=1 go test -race ./...` **when a C compiler is present** (else prints "skipping -race"). Race is therefore covered where supported (CI ubuntu runners + any dev box with `cc`). |
| pnpm build | `verify.sh:142` `step test-ts make test-ts` → `Makefile` `test-ts:` first line `pnpm build` (workspace build, `package.json:9`). |
| pnpm typecheck | same `test-ts`: `pnpm typecheck` (`package.json:10`). |
| pnpm lint | same `test-ts`: `pnpm lint` (`eslint .`, `package.json:12`). |
| pnpm test | same `test-ts`: `pnpm test` (vitest across packages/web/tooling/examples, `package.json:11`). |
| sdk:check | same `test-ts`: `pnpm sdk:check` (`package.json:15`, `tooling` sdk drift check). |
| Playwright E2E | `verify.sh:149` `step test-e2e make test-e2e` → `pnpm test:e2e` (`package.json:13`) = `@smush/web` **and** `@smush/preview` `test:e2e`, both literally `"playwright test"` (`web/package.json`, `packages/preview/package.json:17`), `@playwright/test` pinned 1.65.2 in both. |

Also in `verify` (extra, all real): `gofmt -l cmd internal` (line 131), redaction self-tests (132–133), python lock
check (134), frozen `pnpm install` (135), **workflow check** `scripts/check-workflows.mjs` (136), engine-version check
(137), sha256-pinned QuickJS fetch + cache-trust test (138–139), THIRD-PARTY.md freshness (140), target-matrix check
(143), conformance self-test (144), SDK + A2UI fixture `--check` (145–146), engine shim tests (147), `make build`
(148), and a live `smush serve` smoke test (lines ~66–110, `SKIP_SMOKE=1` to skip).

Note: `verify.sh` exports `CGO_ENABLED=0` globally, but the `-race` invocation in `test-go` explicitly overrides with
`CGO_ENABLED=1`, so the race gate is not silently disabled by the export.

No gaps found for this criterion.

---

## Criterion 3 — `smush serve` runs with no Node at runtime

**Verdict: met for `smush serve`; Node/pnpm execs exist only in CLI subcommands and the optional OCI backend, never in the serve/server path.**

Embedding (console + preview):

- `internal/web/embed.go:19` `//go:embed all:dist` (admin console) and `:22` `//go:embed all:preview` (sandboxed preview
  host); `make web` (Makefile) builds both with pnpm and stages them into `internal/web/{dist,preview}` for the embed.
- Wired into the server: `internal/api/wire.go:238` `web.ConsoleHandler()` and `:253` `web.PreviewHandler(adminOrigin)`.
- The embedded console has a placeholder HTML fallback when assets are absent (`embed.go:24-33`), so a minimal binary
  still serves.
- Manual Node-free evidence is committed: `docs/reviews/node-free-check-2026-12-04/` (README + 9 screenshots), cited by
  AC-01 row (`0bc033e`, `8ff31f0`) — server run with no `node`/`pnpm` on PATH, no child processes, console + 9 preview
  sessions driven via Playwright.

`exec.Command` audit in `internal/` and `cmd/` (non-test):

| Location | Command | Path classification |
|---|---|---|
| `internal/build/deps.go:333`, `internal/build/frozen.go:210` | `pnpm` (app dependency install/store probe) | **CLI only** — `internal/build` is imported (non-test) solely by `internal/cli/cmd_deploy.go` and `cmd_parity.go`; never by the server |
| `internal/sdkkit/pack.go:108` | `pnpm sdk:pack` | **CLI only** — `smush sdk` (`cmd_sdk.go`); not server |
| `internal/cli/cmd_preview.go:143` | `node scripts/preview-driver.mjs` | **CLI only** — `smush preview start` headless driver; the server-side preview session is served from the embedded assets; `--headless=false` avoids node entirely |
| `internal/cli/cmd_serve.go:297-301` | `open` / `rundll32` / `xdg-open` | browser opener for the console URL; not node |
| `internal/cli/cmd_admin.go:174-178` | `stty -echo/echo` | password input; not node |
| `internal/doctor/checks_dev.go:54-79` | `node --version`, `pnpm --version` (via `runCommand`, `internal/doctor/sys.go:225`) | diagnostic CLI (`smush doctor`); version probes only |
| `internal/backend/oci/driver.go:79` | `podman`/`docker` | optional OCI backend (AC-15/P-10); not node |
| `scripts/testserver/main.go:344` | API child process | test infrastructure, not shipped in `smush serve` |

`grep -rn 'exec.Command' cmd/` → no hits (all CLI code lives in `internal/cli`). No `exec` of `node`/`npx`/`pnpm` on
any server (`smush serve`) code path.

Remaining gaps: none for the serve path. Documented caveat: the agent workflow (`smush deploy`, `smush preview start`
headless, `smush sdk pack`) does require Node/pnpm by design (app builds happen client-side; AC-25/29), which the
STATUS rows state.

---

## Criterion 4 — GitHub Actions: linux-core, android (emulator), apple-simulator; SHA-pinned actions, minimal permissions, no signing secrets

**Verdict: met.**

Workflows present: `linux-core.yml` (391 lines), `android.yml` (145), `apple-simulator.yml` (647), plus
`oci-integration.yml`, `security.yml`.

- **Emulator**: `android.yml:88` `emulator:` job using `reactivecircus/android-emulator-runner@a421e43855164a8197daf9d8d40fe71c6996bb0d # v2.38.0` (line 114) running `clients/android/scripts/ci-emulator-test.sh`.
- **Apple simulator**: `apple-simulator.yml:30` `runs-on: macos-26`, `CODE_SIGNING_ALLOWED=NO` for package tests (line 294) / ad-hoc `CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""` for app-test targets (lines 265, 313, 403).
- **SHA pinning**: every `uses:` across all five workflows is a full 40-hex SHA with a version comment (e.g. `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1`, `pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115 # v6.1.1`, `gradle/actions/setup-gradle@8da46b539cd8fe6ab27ca75128919a18d757604c # v6.4.1`, `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2`, `actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333 # v8.0.2`). Zero tag-ref `uses:`. The pin set is machine-checked in `make verify` by `scripts/check-workflows.mjs` (verify.sh:136).
- **Permissions**: all five workflows set top-level `permissions: contents: read` only (android.yml:7, apple-simulator.yml:18, linux-core.yml:15, oci-integration.yml:10, security.yml:13).
- **No signing secrets**: `grep -n 'secrets' .github/workflows/*.yml` → only one comment (`security.yml:36` about gitleaks fetch-depth). No `secrets.*` references anywhere; no `DEVELOPMENT_TEAM`/certificate values; `security.yml:3` states "No write permissions anywhere; no signing keys here".

Latest conclusions per workflow on `main` (`gh run list --limit 40 --json name,headBranch,headSha,conclusion,databaseId`, queried 2026-12-05):

| Workflow | Latest run | Conclusion | Latest green |
|---|---|---|---|
| Linux core | `47373594103` @ `e9b8935` (HEAD) | in progress (no conclusion yet) | `47357428553` @ `779700b` success |
| Apple Simulator CI | `47373594175` @ `e9b8935` (HEAD) | in progress | `47357428389` @ `779700b` success |
| Android | `47356557528` @ `afe11b2` | **success** | same |
| Security | `47373594020` @ `e9b8935` (HEAD) | **success** | same |
| OCI integration | `47354408722` @ `0696434` (in the 40-run window) | **success** | same |

At audit time no workflow has a red run on `main` in the 40-run window; several older runs are `cancelled`
(concurrency supersession, WF-01). Note `android.yml` is path-filtered (`android.yml:5-11`): HEAD `e9b8935` (Go/ack-queue
work under `internal/`) does trigger it, but pure `clients/apple`-only pushes do not — expected design.

Remaining gaps: (a) the HEAD `e9b8935` linux-core/apple runs were still in progress at audit time — cite them green
only after completion; (b) nothing else.

---

## Criterion 5 — docs exist and are current; independent review per milestone M0–M9 with Critical/High findings recorded as fixed

**Verdict: met** (with process-level residuals listed below).

### Documents

| Doc | Exists | Last commit (content) | Currency |
|---|---|---|---|
| `docs/STATUS.md` | yes | working tree (committed `645567f`, 2026-12-04; uncommitted refresh by another worker in flight) | current to `779700b` CI state |
| `docs/DECISIONS.md` | yes | `efd4895` 2026-12-04 (through ADR-0031) | current |
| `docs/THREAT-MODEL.md` | yes | `62bbf83` 2026-12-04 (RR16-001/RR15-003/RR14-001 register) | current; `SEC-04` refresh noted open in STATUS line 100 |
| `docs/TEST-MATRIX.md` | yes | `62bbf83` 2026-12-04, with explicit `gh`-query timestamps and a supersede-on-refresh contract | current |
| `docs/RELEASE-CHECKLIST.md` | yes | `594aecb` 2026-12-04 ("exact owner steps for every blocked hardware gate") | current; §1–§7 all present |

All five docs were last modified 2026-12-04, i.e. within one day of HEAD `e9b8935` — current.

### Milestone reviews (M0–M9) and Critical/High dispositions

Independent (separately commissioned, differently modelled — `(agy)`, `(codex)` —) reviews exist for every milestone;
the per-finding disposition ledger is `docs/reviews/milestone-review-audit.md` (it re-verified every "fixed in
`<commit>`" claim against `git show`):

| Milestone | Review file(s) in `docs/reviews/` | Critical/High findings | Recorded disposition |
|---|---|---|---|
| M0 | `M0-review.md` (+ `M2-M0-rereview.md`, `rereview-4/8`) | M0-001 H, M0-002 H | M0-001 **Fixed** (`9bceb50`/`187d18c`, rereview-4; citation slip on `26befec` documented in audit §3). M0-002 **CLOSED-HARDWARE** (rereview-14 line 13: simulator gate met in green Apple run; physical part owner-gated, no hardware result claimed) |
| M1 | `M1-core-review.md`, `M1-batch2-review.md` (+ `rereview-4/5/10`) | **M1-R-001 Critical**; M1-R-002..005 H; M1-B2-001..005 H | all **Fixed** with commits (rereview-4 table lines 11–18; M1-B2-002 closed out in rereview-5; M1-R-003/005 via RR-001/002 `35cafb0`; audit verified every commit touches the claimed area, 1 citation error documented) |
| M2 | `M2-review.md` + `M0-review.md` RR-001..007 (+ `rereview-4/5/6/7/10`) | M2-001 H, M2-002 H, RR-001/002/003/005/006/007 H | M2-001 **Fixed** (RR-001, `35cafb0`); M2-002 **Fixed within host-environment trust boundary** (rereview-6/7/10, ADR-0009 amended); RR-005/006/007 **Fixed** (M8-001/002, `379f573`) |
| M3 | `M3-M5-M6-review.md`, `native-clients-review.md` (+ `rereview-4/8/11`) | M3-001 H; NATIVE-001/002/004/005 H | all **Fixed** (M3-001 `24c34c5`; NATIVE-002 verdict corrected to job-level evidence per audit §3 item 7; NATIVE-003 CLOSED rereview-14) |
| M4 | `M4-M7-review.md` (+ `rereview-4/5/6/7/9/10`) | M4-001..005 H | all **Fixed** (`1c6681a`, `24e0392`, `2c8970c`; citation slip documented) |
| M5 | `M3-M5-M6-review.md`, `native-clients-review.md`, `rereview-4` (J-01) | M5-001 H, M5-002 H; J-01-001/002 H; NATIVE-011/013 H | M5-001/002 **Fixed** (`97e14b0`, `323d096`; rereview-4→5→10 chain); J-01 **Fixed** (`97e14b0`, `276a0cb`); NATIVE-011/013 **partial** — fix commits + green CI recorded, power-loss half explicitly owner-hardware-gated (§6/§7) |
| M6 | `M3-M5-M6-review.md` (contract) + `native-clients-review.md` (substantive) + `rereview-11/12` | NATIVE-003 H, NATIVE-010 H; RR12-001/002 H | RR12-001/002 **Fixed** (`6c0905d`/`f960e9c`); NATIVE-003 **CLOSED** (rereview-14); NATIVE-010 CI delivered both hosts (STATUS P-06/AC-11 rows), residual tracked as RR11-004 |
| M7 | `M4-M7-review.md` (+ `rereview-4`, `M0-review.md` RR-007) | M7-001 H, M7-002 H | M7-001 **Fixed** (`ea7237a`/`24e0392`, rereview-4); M7-002 **accepted risk, ADR-0010** (`2288435`) — recorded as accepted, not silently open |
| M8 | `M8-M9-review.md` (+ `rereview-8/10`) | M8-001 H, M8-002 H | both **Fixed** in `379f573` (RR-005/RR-006; re-confirmed rereview-8/10) |
| M9 | `M8-M9-review.md` + `rereview-4..13` + `status-gap-audit{,-2}.md` | none (M9-001/002/003 are Medium) | no C/H to fix; Mediums: M9-001 `d8790d8`, M9-002 redaction in verify.sh (tested via `scripts/test-verify-redaction.sh`), M9-003 checklist flag fixed |

`milestone-review-audit.md:11-12` states the audited conclusion: "every milestone M0–M9 has at least one review file,
and every Critical and High finding has a recorded disposition (fixed in a commit that exists and touches the named
area, or accepted with an ADR)", with 5 citation errors, 1 run↔commit pairing error, and 1 job-level-only CI citation
documented in its §3–§4 (presentation gaps, none overturns a Fixed verdict).

### Remaining gaps (criterion 5)

1. **Independence hygiene (audit §5 "T-03 independence gap")**: no review file records the reviewing model, and several
   post-fix dispositions were written by the commit that made the fix — the independence of the verdict layer is
   partially self-attested. Subsequent rereviews (rereview-13..21, tagged `(codex, independent)`) mitigate this for
   later findings.
2. **Pending re-reviews** (also criterion 1): RR5-002 (`62b2714`, High), RR5-003 (`611aa8b`, Medium, fixed), host
   `files.*`/`db.*` commits, RR17-001/002/003 fixes (`150b9dd`/`455d80d`) — all fixed-in-commit, awaiting the next
   independent verdict; rereview-18 (`645567f`) already closed RR17-002 and re-opened RR17-001 as RR18-001/003, all
   since fixed in `455d80d`/`e9b8935` (HEAD).
3. `M6` and `M9` have no milestone-titled review of their own (covered by `native-clients-review.md` and the combined
   `M8-M9-review.md` + re-review chain) — recorded, not a coverage gap.
4. `THREAT-MODEL.md` `SEC-04` register refresh still open (STATUS line 100).

---

## Overall

| # | Criterion | Verdict |
|---|---|---|
| 1 | STATUS.md rows implemented-and-tested or blocked (hardware/signing only) with exact owner steps | **met** (gaps: pending re-reviews RR5-002/003 + RR17 fixes, P-18 workflow-lint open, per-test CI log review outstanding) |
| 2 | `make verify` covers Go (race where supported), pnpm build/typecheck/lint/test, sdk:check, Playwright E2E | **met** (no gaps) |
| 3 | `smush serve` with no Node at runtime (go:embed console+preview; no node/npx/pnpm exec on runtime path) | **met** (node/pnpm execs confined to CLI subcommands `deploy`/`preview start --headless`/`sdk`/`doctor` and the optional OCI backend) |
| 4 | linux-core + android-emulator + apple-simulator workflows; SHA-pinned actions; minimal permissions; no signing secrets | **met** (all `uses:` SHA-pinned; `permissions: contents: read` ×5; zero `secrets.*`; HEAD `e9b8935` linux-core/apple runs still in progress at audit time — cite after completion) |
| 5 | Five docs exist and current; independent review per M0–M9; C/H findings recorded as fixed/accepted | **met** (gaps: T-03 independence hygiene, pending re-reviews listed above, SEC-04 refresh open) |
