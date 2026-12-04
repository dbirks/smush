# STATUS.md refresh plan (audit only — STATUS.md not edited)

Audit date: 2026-12-04. HEAD at audit time: `7007624` (advanced from `be4377a` mid-audit;
`7007624` only touches Apple test files). Range audited: `git log --oneline 6eb7f99..HEAD`
(35 commits, newest first through `7007624`). Inputs: `docs/STATUS.md` (reviewed at
`b71fc2f`, evidence through `09d0fa5`), `docs/TEST-MATRIX.md` (refreshed at `8b945eb`),
`docs/reviews/rereview-14.md` (HEAD `6eb7f99`), `rereview-15.md` (HEAD `1d73b64`),
`rereview-16.md` (HEAD `2605540`), `docs/reviews/milestone-review-audit.md` (§6),
`docs/THREAT-MODEL.md` register (`8e1c918`), `docs/RELEASE-CHECKLIST.md`.

## CI facts verified personally (gh + merge-base, 2026-12-04 ~13:0xZ)

- `linux-core.yml`: latest green **`47337665135`** (`be4377a`, all 10 jobs success, head
  contains every commit in `6eb7f99..be4377a`, verified `git merge-base --is-ancestor` for
  `ef4b69c 2249d5b 54faacf 01f556b 1d73b64 85bd2df 6574e9f b65bba1 f4e5d4d 408d716 0930cf9
  24ab298 2605540` — none missing). Prior greens `47336115594` (`2605540`), `47329646614`
  (`8f7e902`). Run at `7007624`: `47339597438` in progress at audit time. Supersedes the
  header's `47320386915` (`327cbb0`).
- `android.yml`: latest green **`47337665144`** (`be4377a`, `build` + `emulator` success;
  head contains `0930cf9`, `24ab298`, `408d716`, `f4e5d4d`). Prior green
  **`47336115814`** (`2605540`, both jobs success, same commits). In the
  `47337665144` emulator log: `ScheduledNotificationProcessDeathTest: notification
  delivered after host process death` (class lines + success message for both
  `OutboxProcessDeathTest` and `ScheduledNotificationProcessDeathTest`); the `build` step
  `Test Android with real replay server` built/started the descriptor testserver and the
  job concluded success (job level only — Gradle names classes only on failure). Failed
  run `47329646670` (`8f7e902`: `RealServerReplayTest.kt:175` + notification 90 s
  assertion — both since fixed) and `47305582092` (`983a55b`) are not cited.
- `apple-simulator.yml`: latest green is still **`47323976519`** (`c433f05`) — this run's
  head contains `09d0fa5`, `327cbb0`, `529ac6f` and (verified) `e7b3a91`, `922c3b5`,
  `b65056f`, `33ef057`, `b9f5caf`, `45c2c0c`, `12417c9`, but **not** `0930cf9`, `24ab298`,
  `b65bba1`, `f4e5d4d`. The three Apple runs since are **failures**:
  `47329646572` (`8f7e902`, iOS core step `RealServerReplayTests` backend
  `TIMEOUT — validate exceeded wall-time budget`, fixed by `be4377a` wasm LRU + testserver
  warm), `47336115742` (`2605540`: iOS core step **success** — all 4
  `RealServerReplayTests` incl. the `0930cf9` 409 assertions passed at step level — only
  the kill step failed: `OutboxProcessKillTests testPhase1… keychainError(-34018)`), and
  `47337665229` (`be4377a`: only
  `DebugSessionClientTests.testScreenshotReturnsPNGBytesUnderLimitAndDownscalesOversizedImages`
  failed — `Timed out waiting for posted debug result 'cmd-shot-1'` — kill step skipped;
  inside this red run all 4 `RealServerReplayTests` again passed, 0.1–0.4 s). Both Apple
  red causes are addressed by `7007624` (file-backed keychain in the kill test, DebugSession
  result wait 10 s→30 s); Apple run `47339597610` at `7007624` was **in progress** at audit
  time — no green Apple run yet contains any of today's native commits, so no native Apple
  row may claim green CI. A step passing inside a red run is not CI evidence per STATUS
  rules (cf. milestone-review-audit §3 item 7).
- `security.yml`: green `47337665180` (`be4377a`) and `47339597488` (`7007624`).
  `oci-integration.yml`: green `47337665320` (`be4377a`).

## Main table (AC rows)

Legend for proposed action: **UNCH** = status and evidence fine; **EV** = keep status, add/replace
evidence; **STALE** = open-clause wording factually stale, rewrite; **STATUS** = status field changes.

| Row | Current status | Proposed status | Exact evidence to add / replace | Source |
|---|---|---|---|---|
| AC-01 | integration-tested | unchanged (EV) | Add `be4377a · gh run view 47337665135 · linux-core.yml verify + e2e preview (AC-01) success`; replace all “previous green 47291538215/366446d” phrasing with `47337665135/be4377a`; note `be4377a` (wasm bytecode LRU + testserver warm) removed the cold-compile timeout seen in Apple run 47329646572 | gh run list/view; `git merge-base` |
| AC-02 | integration-tested | unchanged (EV) | CI refresh only → `47337665135/be4377a` (verify green, contains all auth commits) | gh; merge-base |
| AC-03 | integration-tested | unchanged (STALE+EV) | Replace “independent re-review of M3-002/003/004”: M3-003 CLOSED (rereview-14), M3-002 reopened→RR14-001 fixed `ef4b69c`+`1d73b64`+`2605540`, register updated `8e1c918`. Add: `2605540 · flock … go test ./internal/pairing/ · TestGlobalEnrollmentFloodBounded, TestGlobalEnrollmentConcurrentClients green in linux-core 47336115594 + 47337665135`; RR15-001/002 closed by rereview-16, RR15-003 accepted risk (`2605540`, register `8e1c918`). Caveat: rereview-16’s RR14-001/M3-002 “OPEN” verdict predates the `8e1c918` acceptance entry | rereview-14/15/16; THREAT-MODEL lines 84/178–181; gh runs |
| AC-04 | blocked | unchanged (STALE) | Remove “pending CI on files.*/db.* (Apple 5cfd617 uncompiled…)”: Apple green `47323976519`@`c433f05` (⊇ e7b3a91, files.*, db.*, voice.*) and `47309707868`@`09d0fa5` (rereview-14 CI section); Android green `47337665144`@`be4377a` (⊇ a7e5cfc/21aed78/0d08dcd). Refresh CI clause to linux `47337665135`; blocked hardware/signing half already names §1/§2/§3 — keep | rereview-14 header CI para; merge-base |
| AC-05 | blocked | unchanged (STALE) | “independent re-review of NATIVE-002” delivered by rereview-8 (audit §2 row OK; note the run-pairing correction in audit §3.7 / `4313f75`); green Apple `47323976519`@`c433f05` contains `b9f5caf` (merge-base). “outcome pending” wording → red streak above; §1/§2 owner steps named — keep | audit §2/§3/§6; gh |
| AC-06 | simulator-tested | unchanged (STALE+EV) | NATIVE-005 re-review delivered (rereview-8, audit §2 OK, register). Apple CI: replace “outcome pending” with green `47323976519`@`c433f05` covering `45c2c0c`+`12417c9` (merge-base) | audit §2; gh |
| AC-07 | integration-tested | unchanged (STALE+EV) | Drop “in progress: AC-09/AC-07 native isolation” — `AppDataIsolationTest.kt`/`AppDataIsolationTests.swift` in HEAD, Android green `47337665144`, Apple green `47309707868`/`47323976519` (job level). Add RR10-004 fix `54faacf` (rereview-15 CLOSED; green in `47329646614`/`47337665135` per TEST-MATRIX `8b945eb`) | git ls-tree; gh; TEST-MATRIX |
| AC-08 | simulator-tested | unchanged (STALE) | NATIVE-003 CLOSED (rereview-14, register line 114); green Android `47336115814`/`47337665144` contain `f77fd57`/`0fc616c`/`98c37ef`; green Apple `47323976519` contains `922c3b5` | rereview-14; merge-base |
| AC-09 | integration-tested | unchanged (STALE+EV) | RR5-003: **fixed in `611aa8b`** (register line 132), pending independent re-review — replace “planning guard still open”. files.*/db.* landed with green heads as in AC-04/AC-07. Add `TestMigration009FloorBuckets` once the pairing test commit is CI-covered (working tree at audit time, no CI yet) | THREAT-MODEL line 132; gh |
| AC-10 | blocked | unchanged | Hardware-only blocker; names §1/§2/§4 + watch-capture.md exactly — compliant, leave | STATUS row text |
| AC-11 | integration-tested | unchanged (STALE+EV) | Replace NATIVE-010/011/013 open text: NATIVE-010 Android green CI at `47337665144`@`be4377a` (contains `0930cf9`, job level; Apple pending — only step-level passes in red runs 47336115742/47337665229). NATIVE-011/RR15-004: fix `929b72e`+`b65bba1`+`7007624`; kill step failed `-34018` in `47336115742`, fix off that head; Apple run `47339597610` in progress — stays CI-pending. NATIVE-013: restart+replay `24ab298`+`408d716` Android green `47337665144`; RR16-001 open (in-process restart hook; fix in progress — working tree modifies `scripts/testserver/{main.go,child.go}`); power-loss half is now an owner gate — cite RELEASE-CHECKLIST **§6/§7** (`8e1c918`) | rereview-14/15/16; gh run view --log; git status |
| AC-12 | integration-tested | unchanged (STALE+EV) | RR5-001 re-review delivered (rereview-6/7/10 per audit §6); CI refresh → `47337665135` | audit §6 |
| AC-13 | integration-tested | unchanged (STALE+EV) | Same RR5-001 wording fix; CI refresh → `47337665135` | audit §6 |
| AC-14 | integration-tested | unchanged (EV) | Add `be4377a` wasm bytecode LRU (Validate+Prepare single parse; first backend deploy 731 ms→16 ms local; fixes Apple run 47329646572 timeout); CI refresh → `47337665135` | commit message; gh |
| AC-15 | integration-tested | unchanged (EV) | CI refresh → linux `47337665135`, OCI `47337665320`@`be4377a` | gh |
| AC-16 | integration-tested | unchanged (STALE+EV) | RR5-003 fixed `611aa8b` (register); M4-007/M4-008/RR5-002 re-review wording: M4-007/008 delivered (audit §6, rereview-6/7/10); RR5-002 still awaits independent re-review — keep that clause; CI refresh → `47337665135` | audit §6; THREAT-MODEL |
| AC-17 | integration-tested | unchanged (EV) | CI refresh → `47337665135` (e2e preview job success) | gh |
| AC-18 | integration-tested | unchanged (STALE+EV) | CI refresh → `47337665135` (`agent workflow (AC-18)` success); M2-002 re-review clause delivered (`b325d68` ⊆ rereview-6, audit §2); add flake fix `f6892e7` (sync-templates --check exit-2/drift reconfirm; regression tests `internal/scaffold`) — cite green when a Linux run at ≥`f6892e7` concludes (47337665135 head contains it: verify success) | gh; merge-base |
| AC-19 | simulator-tested | unchanged (EV) | Replace CI table in header + row: green linux `47337665135`@`be4377a` (10/10), android `47337665144`@`be4377a` (build+emulator), security `47337665180`@`be4377a`, apple green still `47323976519`@`c433f05` + failed streak `47329646572` (backend cold-compile timeout, fixed `be4377a`), `47336115742` (kill step `-34018`, fixed `7007624`), `47337665229` (`DebugSessionClientTests` screenshot timeout, wait raised 10→30 s in `7007624`), Apple run `47339597610`@`7007624` in progress. M0-005/T-02: TEST-MATRIX refreshed at `8b945eb` with current run IDs — record and close the CI-ID refresh item for this cycle | gh run list/view; merge-base |
| AC-20 | implemented | unchanged (STALE+EV) | Update open list: rereview-14/15/16 dispositions + register rebuilds `f09e8cc`, `958d287`, `8e1c918` (RR10..RR16 now in register — audit §6 drift largely fixed); open Highs now: none new; NATIVE-010/011 CI pending, NATIVE-013 partial (RR16-001 Medium open + owner §6/§7); RR5-002 re-review still pending; Security CI → `47337665180`@`be4377a` | reviews; register; gh |
| AC-21 | blocked | unchanged | Names §1/§2/§4 + watch-capture — compliant | STATUS row text |
| AC-22 | blocked | unchanged | Names §1/§2 step 3 — compliant | STATUS row text |
| AC-23 | blocked | unchanged (STALE+EV) | “Apple DebugSessionClientTests background-close test”: landed `980ae22` (HEAD-contained, latched close + tests) — change to “landed, CI pending”; add `7007624` screenshot-wait fix context; §5 owner steps named — compliant | git log; gh |
| AC-24 | simulator-tested | unchanged (EV) | CI refresh → `47337665135` | gh |
| AC-25 | integration-tested | unchanged (STALE+EV) | M8-004 + M2-002 re-review clauses delivered (audit §6); CI refresh → `47337665135` (`standalone scaffold (AC-25)` success) | audit §6; gh |
| AC-26 | simulator-tested | unchanged (STALE) | Drop “in progress: AC-26 shared counter contract” — landed `d3a3bbf` (`@smush/testing/contracts/counter`, both examples), inside green linux `47337665135` verify (test-ts); drop “pending CI on files.*/db.* (Apple 5cfd617 uncompiled)” (green heads as AC-04) | git ls-tree; merge-base; gh |
| AC-27 | simulator-tested | unchanged (STALE+EV) | Drop “pending CI on files.*/db.* (Apple 5cfd617 uncompiled…)”; Apple green `47323976519` covers `b65056f` + files/db (job level); add RR10-004 `54faacf` (rereview-15 CLOSED, green linux `47329646614`+`47337665135`) | rereview-15; TEST-MATRIX `8b945eb` |
| AC-28 | simulator-tested | unchanged (EV) | CI refresh → `47337665135` | gh |
| AC-29 | integration-tested | unchanged (STALE+EV) | M2-002 re-review delivered (audit §2: fixed within trust boundary, verdict `rereview-6/7`); CI refresh → `47337665135` | audit §2 |
| AC-30 | simulator-tested | unchanged (STALE+EV) | Drop “in progress: AC-30 conformance report” (artifacts produced per platform, TEST-MATRIX rows green: linux `conformance-selftest` + three report steps; android build/emulator success `47337665144`; Apple conformance step success even in red `47336115742` — cite only when inside a green run); `files.*` conformance cases `6d195ce`: preview green, Android green `47337665144`, Apple pending green run ≥`0930cf9`; preview now 53/53 (`a5d86ae`) — align SDK-07 | TEST-MATRIX `8b945eb`; gh |
| AC-31 | integration-tested | unchanged (EV) | CI refresh → `47337665135` | gh |

## P rows (User-approved decisions)

| Row | Current status | Proposed status | Exact evidence to add / replace | Source |
|---|---|---|---|---|
| P-01 | implemented | unchanged | Signing/hardware blocker names §1/§2/§3 — compliant | STATUS row text |
| P-02 | integration-tested | unchanged (STALE+EV) | “independent re-review of f8b77fc (M0-004)” delivered (rereview-8 per audit §6); license-audit dependency bumps `624264a` (compose-bom 2026.12.00, NOTICE regenerated, `--require-engine-source` clean — in green linux `47337665135`); Security CI → `47337665180`@`be4377a` | audit §6; gh |
| P-03 | simulator-tested | unchanged (STALE) | Same stale clauses as AC-07/AC-04 (isolation in-progress, `5cfd617` uncompiled, files/db pending CI) — replace with green heads; physical blocker names §1–§3 — compliant | as AC-07 |
| P-04 | integration-tested | unchanged (EV) | CI refresh → `47337665135` (+ be4377a LRU perf note optional) | gh |
| P-05 | integration-tested | unchanged (STALE+EV) | M3-002/003/004 re-review clause → verdicts landed (rereview-14 M3-003 CLOSED; M3-002 fixed `ef4b69c`/`1d73b64`/`2605540` + accepted RR15-003 caveat); CI refresh | rereview-14; register |
| P-06 | simulator-tested | unchanged (STALE+EV) | NATIVE-010/011/013 updates exactly as AC-11 (Android green `47337665144` for 010/013 JVM+instrumented; Apple kill CI pending; power-loss owner gate now §6/§7) | as AC-11 |
| P-07 | integration-tested | unchanged (EV) | CI refresh → `47337665135` (`agent workflow` job success) | gh |
| P-08 | blocked | unchanged (STALE) | Drop “Apple `5cfd617` uncompiled; `db.*` in progress” clause (landed, green heads); blocked half names §1–§4 + watch-capture — compliant | merge-base; gh |
| P-09 | blocked | unchanged | Signing blocker names §1 exactly — compliant | STATUS row text |
| P-10 | integration-tested | unchanged (EV) | CI refresh → `47337665135` (10 jobs incl. 5 binary), OCI `47337665320` | gh |
| P-11 | integration-tested | unchanged (EV) | CI refresh → `47337665135` | gh |
| P-12 | simulator-tested | unchanged (STALE+EV) | “re-review NATIVE-003” delivered (rereview-14 CLOSED); “pending CI on files.*/db.*” stale (see AC-04); Android evidence `529ac6f`·`47307231435` → newer green `47337665144`@`be4377a` | rereview-14; gh |
| P-13 | integration-tested | unchanged (STALE+EV) | RR5-001 re-review delivered (audit §6); CI refresh | audit §6 |
| P-14 | integration-tested | unchanged (STALE+EV) | RR5-003 → fixed `611aa8b` pending re-review; M4-007/008 re-review clauses delivered; CI refresh | register; audit §6 |
| P-15 | integration-tested | unchanged (STALE+EV) | M8-004 re-review delivered (audit §6: rereview-8+10); CI refresh → `47337665135` | audit §6 |
| P-16 | integration-tested | unchanged (STALE+EV) | M2-002 re-review delivered (`rereview-6/7`, audit §2); add pnpm pin bump `6574e9f` 12.23.0→12.26.0 (frozen install/typecheck/lint/test green with 12.26; inside green linux `47337665135`) | audit §2; gh |
| P-17 | simulator-tested | unchanged (STALE) | Same as AC-26 (shared contract landed `d3a3bbf`; files/db CI clauses stale) | as AC-26 |
| P-18 | implemented | unchanged | Open “CI workflow lint” still stands; external publication blocker is a policy gate, not hardware — no checklist ref needed | STATUS row text |

## Milestone rows and normative-ID rows needing the same corrections

- **M0**: record M0-002 CLOSED-HARDWARE (`d318513`/register line 50), M0-004 re-review delivered,
  Apple/Android green heads (`47323976519`, `47337665144`); M0-005 closed by TEST-MATRIX `8b945eb`.
- **M1**: `M1-R-007/010/011/012` — `M1-R-012` has `cmd_doctor_test.go` evidence (TEST-MATRIX);
  the blanket “pending re-review” should name rereview coverage actually delivered (audit §6) and keep
  `a73a512`-specific gap note (superseded by `ef4b69c`/`2605540` reviewed in rereview-16).
- **M2/M4/M5/M6/M7/M8/M9**: replace pending re-reviews per audit §6 list (M2-002, M4-007/008,
  RR5-001/004, M8-004, M0-004 delivered; RR5-002 re-review still pending); M4/M9/P-14: RR5-003 fixed
  `611aa8b`; M6: in-progress items (M6-002 `4948200`, isolation tests, AC-26 `d3a3bbf`, conformance
  artifacts) all landed in HEAD — remove “in progress” markers; M5/M9: `NATIVE-010/013` Android CI
  delivered at `47337665144`, `NATIVE-011` still pending, power-loss owner gate §6/§7.
- **A-02, A-03, B-02, B-04, G-02, G-03, J-01, J-02, K-02, K-03, N-01..N-04, PKG-03/04, S-04,
  SDK-03/07, SEC-01/04, T-01/02/03, V-01/02**: apply the identical substitutions above (re-review
  delivered per audit §6; files.*/db.* green heads; M6-002 `4948200` closes the B-04 in-progress
  clause; SDK-07: preview 53/53 `a5d86ae`, AC-30 artifacts landed; T-02: M0-005 refreshed by
  `8b945eb`+`47337665135`).
- **Header**: review-date/HEAD pointers, newest-green run IDs (this file’s CI-facts section), the
  five-item “in-flight uncommitted work” block (all five committed: `611aa8b`, `4948200`,
  `d3a3bbf`, isolation/AC-30 earlier), and the Open-non-hardware-gaps “in-flight” section.
  In-flight at audit time instead: RR16-001 real-process testserver restart (working tree
  `scripts/testserver/main.go` + new `child.go`), RR15-003 migration test `TestMigration009FloorBuckets`
  lineage, Apple kill-keychain fix `7007624` awaiting Apple run `47339597610`.

## Flags required by the task

1. **“pending re-review” rows whose review has since delivered** (audit §6 + rereview-14/15/16):
   M0-004 (rows M0/P-02/AC-20), M2-002 (M2/P-16/AC-25/AC-29/B-02/PKG-04), M3-002/003/004
   (M3/P-05/AC-03/A-02 — with the `ef4b69c`/`2605540` RR14-001 chain now reviewed by rereview-15/16),
   M8-004 (M8/P-15/AC-25/PKG-03), M4-007/M4-008 (M4/P-14/AC-16/G-03/SEC-01), RR5-001/RR5-004
   (M5/AC-11/AC-12/AC-13/P-13/P-06/J-01/M7), NATIVE-003 (AC-08/P-12/K-02/M6), NATIVE-005
   (AC-06/G-02), NATIVE-002 (AC-05), M0-002 closed-hardware (M0/AC-20). **Still genuinely pending
   re-review:** RR5-002 (`62b2714`), RR5-003 (`611aa8b`), files.*/db.* host commits (independent
   re-review, per rereview-14/15 labelling), `611aa8b`/`4948200`/`d3a3bbf` (no rereview verdict yet).
2. **Hardware/signing-only rows**: AC-10, AC-21, AC-22, AC-23, P-01, P-08, P-09, N-01..N-04, S-04,
   V-01, V-02 all name exact RELEASE-CHECKLIST sections — compliant. **Gap**: the power-loss half of
   NATIVE-013 (rows AC-11, P-06, M5, N-03, J-02) does not yet cite the new owner procedures
   RELEASE-CHECKLIST **§6 (Android) / §7 (Apple)** added by `8e1c918` — refresh should add them.
3. **Do-not-claim list for the next refresher**: Apple CI has **no** green run containing
   `0930cf9`/`24ab298`/`b65bba1`/`f4e5d4d`/`7007624` yet (red `47329646572`/`47336115742`/`47337665229`,
   in-progress `47339597610`); step-level passes inside those red runs are notes, not evidence.
   No physical hardware/simulator-by-us/emulator-by-us results exist; `physical-device-tested` stays unused.
   The Security run heads `be4377a`/`7007624` and OCI `be4377a` were read from `gh run list` here.
   CI advances within minutes — re-run the `gh run list` lines above before applying.
