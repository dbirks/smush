# Threat-model register currency audit (audit only)

Audit date: 2026-12-04 (working `HEAD` `7007624`; register rows last touched by `8e1c918`, itself an ancestor of `HEAD`).
Read-only audit. Inputs: `docs/THREAT-MODEL.md` (full register + risk rows), `docs/reviews/rereview-4..16.md`
(no rereview-1..3 files exist; verdicts they are cited by, e.g. `c98ee2c`/`db03750`, are recorded only in commit
messages and register text), `docs/reviews/milestone-review-audit.md`, plus the original milestone reviews
(`M0`, `M1-core`, `M1-batch2`, `M2`, `M2-M0-rereview`, `M3-M5-M6`, `M4-M7`, `M8-M9`, `native-clients`) and
`e2e-login-fix-review.md` for finding IDs.

Method: for every finding ID mentioned in any review (`RR*`, `M*-***`, `NATIVE-*`, `J-01-*`, `R*`/`RR-*` re-verdicts),
check (a) a register row exists, (b) the register status matches the **latest independent verdict**, (c) every cited
fix commit resolves (`git cat-file -t <sha>` → `commit`), and spot-check that key cited commits touch the claimed
files. Escaped-pattern check: the only `R-00xx` strings in the reviews are `ADR-00xx`/`M1-R-00xx` substrings — there
are no standalone `R-00xx` findings; `RR-001..007` (M0-review) are re-verdicts of existing findings and all map to
register rows (RR-004's verdict is carried by the `M2-003` row without naming the identifier).

**Commit-citation result: clean.** All 134 distinct 7-hex SHAs cited anywhere in `docs/THREAT-MODEL.md` resolve as
commits (`git cat-file -t`). No cited SHA is fabricated. Spot checks that the commit *content* matches the claim
(`0d08dcd`→RR11-003, `3bd92ec`→M9-001 `.gitleaks.toml`, `10a98f6`→M1-B2-007, `3d9f074`→RR8-003/004,
`97e14b0`→M6-001 releases caps, `4948200`→M6-002, `bae9dcd`→RR9-002, `04b9d27`→M1-R-001 client half) all pass.
Known citation *errors* (wrong file for a real commit: `26befec`/`d75deeb`/`2c8970c`/`9329315`/`e4bec6d`, and the
`47250823665` "green run" reading) are recorded in `milestone-review-audit.md` §3 and — for the register — already
corrected in the M0-004 and M2-002/M1-R-003 row text.

## Headline

- **Coverage:** every Critical/High/Medium finding ID raised or re-verdicted in any review has a register row,
  **except** the e2e-review `M-02`/`M-03` (Medium) — see below. Missing rows exist only for Low findings
  (`M1-R-013..017`, `M2-008`, e2e `L-01..07`/`N-08`).
- **Hard mismatches:** 3 — `M1-R-012`, `J-01-003` (severity), `RR14-001`/`M3-002`.
- **One "fixed on an unreviewed commit":** `RR7-001` (+ its child `RR8-003`).
- **Stale disposition clauses:** ~20 rows still say "pending re-review" / "independent re-check pending in
  rereview-14/15" where the verdict has since been delivered — the register header records the rereview-14/15/16
  outcomes but the rows were not updated; and the header's baseline `HEAD d318513` is now two+ register commits
  behind the working `HEAD`.

## Critical / High findings

| Finding | Sev | Latest review verdict (file) | Register status | Mismatch? | Suggested register text |
|---|---|---|---|---|---|
| M1-R-001 | Critical | Fixed (`rereview-4`; audit §3.2: `d75deeb` cites `web/src/App.tsx` it never touched) | fixed `d75deeb` | no (cite fix) | append "client-side CSRF restore landed earlier in `04b9d27` (per `milestone-review-audit.md` §3.2)" |
| M0-001 | High | Fixed (`rereview-4`; audit §3.1: `26befec` is a test-budget commit, not `guest.go`) | fixed `9bceb50`,`187d18c`,`26befec` | no (cite fix) | note "`guest.go` came from `9bceb50`; `26befec` only raised the `TestMemBombContained` wall budget" |
| M0-002 | High | CLOSED-HARDWARE (`rereview-14`) | closed-hardware | none | — |
| M1-R-002..005 | High | Fixed (`rereview-4`, `RR-001`/`RR-002`) | fixed | none | — |
| M1-B2-001..005 | High | Fixed (`rereview-4/5`) | fixed | none | — |
| M2-001 | High | Fixed with parse-error caveat (`M0-review.md` RR-001, independent) | fixed `35cafb0` — "Re-review required" | **stale** | replace "Re-review required" with "re-reviewed Fixed with parse-error path caveat (`RR-001`, `docs/reviews/M0-review.md`)" |
| M2-002 | High | Fixed within host-environment trust boundary (`rereview-6/7`, re-confirmed `rereview-10`) | same | none | — |
| M3-001 | High | Fixed (`rereview-4`) | fixed `24c34c5` | none | — |
| M4-001..005 | High | Fixed (`rereview-4`; audit §3.3 cites `2c8970c` misattribution for M4-005) | fixed `1c6681a`/`24e0392`(+`2c8970c`) | none (cite fix) | M4-005 row: note the `api/wire.go` wiring came from `24e0392`; `2c8970c` adds deploy/migration-approval |
| M5-001 | High | Fixed (`rereview-6`, via RR5-001) | fixed `97e14b0`,`323d096` | none | — |
| M5-002 | High | Fixed (`rereview-5`) | fixed `97e14b0` | none | — |
| M7-001 | High | Fixed (`rereview-4`) | fixed | none | — |
| M7-002 | High | accepted-risk ADR-0010 (`M0-review.md` RR-007) | accepted-risk | none | — |
| M8-001 / M8-002 | High | Fixed (`M0-review.md` RR-005/RR-006) | fixed `379f573` | none | — |
| NATIVE-001 | High | Fixed (`rereview-4`) | fixed | none | — |
| NATIVE-002 | High | Fixed, simulator/unit scope (`rereview-8`; corrected run in audit §3.7 / rereview-8 correction) | fixed (re-review 8) | none | — |
| NATIVE-003 | High | CLOSED (`rereview-14`) | closed (re-review 14) | none | — |
| NATIVE-004 | High | re-reviewed at `c98ee2c` (rereview 3; no rereview-1..3 file in repo) | fixed `fa4c128` | unverifiable verdict file, status consistent | — |
| NATIVE-005 | High | Fixed (`rereview-8`) | fixed (re-review 8) | none | — |
| NATIVE-010 | High | CLOSED-PENDING-CI (`rereview-15`) | fixed (`0930cf9`), CI evidence pending | none | — |
| NATIVE-011 | High | CLOSED-PENDING-CI (`rereview-16`) | fixed (`929b72e`,`b65bba1`), CI pending | none | — |
| NATIVE-013 | High | OPEN (`rereview-16`) | partially fixed, RR16-001 open | none | — |
| J-01-001 / J-01-002 | High | Fixed (`rereview-5`) | fixed | none | — |
| J-01-003 | **High** (upgraded from caveat, `rereview-5`; echoed in audit §7) | Medium in register | **MISMATCH (severity)** | register row: "J-01-003 | **High (re-grade from Caveat, `rereview-5`)** | fixed `276a0cb` | Registered handlers/retry policy apply only to unpinned system jobs; rereview 5 records the re-grade" |
| RR5-001 / RR5-002 | High | Fixed (`rereview-6` / `rereview-10`) | fixed | none | — |
| RR7-001 | High | Partially fixed — RR8-003 open (`rereview-8`); superseding fix `3d9f074` exists but is **independently unverified** (no later review verdicts RR7-001/RR8-003 closed) | fixed `52f7bef`,`3d9f074` "CI evidence remains separate" | **yes — fixed on an unreviewed commit** | append "independent re-check owed: `3d9f074` postdates the rereview-8 'partially fixed' verdict; rereview 15/16 have not confirmed the Release-build fixture strip or the per-app pending-ack reload" |
| RR12-001 / RR12-002 | High | Agree — fixed (`rereview-14` table; audit §2 OK) | fixed, "independent re-check **pending in rereview-14**" | **stale clause** | "fixed (self-disposition `6c0905d`/`f960e9c`; independently **agreed** by `rereview-14`)" |
| RR12-003 | Medium/High chain | CLOSED-PENDING-CI (`rereview-16`) | fixed (`775e3a8`,`cd09fd2`,`f4e5d4d`), CI pending | none | — |
| RR13-007 | Low chain (see Medium) | CLOSED via RR14-002 (`rereview-15`) | fixed `2249d5b`, "independent re-check pending" | **stale clause** | "fixed (`2249d5b`); independently CLOSED by `rereview-15` (RR14-002)" |
| RR14-001 | High | **OPEN** (`rereview-16`: "RR14-001 / M3-002 — OPEN"; memory/early-expiry regressions addressed, RR15-003 remains *without the formal acceptance RR16 says was not demonstrated*) | "fixed …; RR15-003 (accepted) is the only remaining gap" | **yes — register overstates closure** | "fixed (`ef4b69c`,`1d73b64`,`2605540`) pending a formal, separately recorded acceptance of RR15-003 — `rereview-16` verdicts the pair **OPEN** because `2605540` records an assumption, not an acceptance; also require the follow-up it names" |
| RR15-001 | High | CLOSED for the reported flood (`rereview-16`) | fixed `2605540` | none | — |
| RR15-005 / e2e M-02 | Medium | CLOSED for reported diagnostic forms (`rereview-16`) | RR15-005 fixed `85bd2df` | none — but M-02 itself has no row (see Medium) | — |
| RR16-001 | Medium | OPEN — fix in progress (`rereview-16`; `scripts/testserver` edits are uncommitted at audit time, consistent) | **open** | none | — |

## Medium findings

| Finding | Latest review verdict (file) | Register status | Mismatch? | Suggested register text |
|---|---|---|---|---|
| M0-003 | raised `M0-review.md`; no independent re-verdict in rereview-4..16 | fixed `e483452` (pending re-review) | none — genuinely pending | — |
| M0-004 | Fixed (`rereview-8`, `rereview-10`; audit §3.5 already reflected) | fixed (re-reviewed) | none | — |
| M0-005 | raised only; no later verdict | open (partial `ce6ae95`) | none | — |
| M1-R-006..009 | raised `M1-core-review.md`; no independent re-verdict | fixed | none | — |
| M1-R-007 | Fixed for assessed interleavings (`rereview-10`) | fixed `f310bbd` (pending re-review) | **stale clause** | "fixed `f310bbd` (re-reviewed `rereview-10`; cross-process limit per M4-008)" |
| M1-R-010 / M1-R-011 | Fixed (`rereview-10`) | fixed `f310bbd` (pending re-review) | **stale clause** | "fixed `f310bbd` (re-reviewed fixed `rereview-10`)" |
| M1-R-012 | **Partially fixed** (`rereview-10`: `internal/cli/cmd_doctor.go` still returns nil after failed checks, no assets check) | fixed `f310bbd` (pending re-review) | **MISMATCH** | "partially fixed `f310bbd` (re-review 10: exit-code mapping and browser-URL validation fixed; **open**: `cmd_doctor.go` returns nil after failed checks and omits an assets check)" |
| M1-B2-006..010 | `rereview-4/5`; audit §6 confirms M1-B2-007 (`10a98f6`) | fixed | none | — |
| M2-003..007 | Fixed (`RR-004` for M2-003; no independent verdict on M2-004..007) | fixed `35cafb0`/`433e35c` | none | optionally cross-reference RR-004 on the M2-003 row |
| M3-002 | **OPEN** (`rereview-16` disposition, same pair as RR14-001) | fixed; only RR15-003 accepted remains | **MISMATCH (see RR14-001)** | mirror the RR14-001 correction; record an explicit acceptance (ADR) or keep open |
| M3-004 | Fixed (`rereview-8` w/ RR8-001 caveat, closed by `9593c6e`; re-confirmed `rereview-10`) | fixed `24c34c5` (pending re-review) | **stale clause** | "fixed `24c34c5` (re-reviewed fixed `rereview-8`/`rereview-10`; RR8-001 escaped-path caveat closed by `9593c6e`)" |
| M4-006..009 | Fixed (`rereview-6/7/9/10`) | fixed | none | — |
| M5-003 | Fixed for HTTP/recoverable legacy fields (`rereview-10`; residual = RR7-008 row) | fixed | none | — |
| M6-001 / M6-002 | Fixed (`rereview-5` / `rereview-6`); citations `97e14b0` (releases caps) and `4948200` verified | fixed | none | — |
| M7-003 / M7-004 | raised only | fixed `ea7237a` | none | — |
| M8-003 | audit §6 confirms closure (`8a81f3b`+`4a90bf2`, CI job) | fixed, "not independently re-reviewed" | none | — |
| M8-004 | Fixed (`rereview-8`, `rereview-10`) | fixed (re-review 8) | none | — |
| M9-001 | no independent re-verdict found | fixed `3bd92ec` (pending re-review) | none — genuinely pending | — |
| M9-002 / M9-003 | Fixed (`RR-006`); audit §6 confirms M9-003 | fixed | none | — |
| NATIVE-006..009, 012, 014, 015 | raised `native-clients-review.md` (`c98ee2c` re-review 3); still open, no later closure verdict | open (partial fixes cited) | none | — |
| RR5-003 / RR5-004 | Fixed (`rereview-6/10`; RR5-004 residual RR7-008) | fixed | none | — |
| RR6-001 / RR6-002 | Fixed (`rereview-7` for RR6-002; RR6-001 via `477a525` + RR9-002 `bae9dcd`, assessed fixed `rereview-9/11`) | fixed | none | — |
| RR7-002..005 | Fixed static, uncompiled/unrun (`rereview-8`) | fixed `477a525`,`bae9dcd` | none | — |
| RR9-001 / RR11-001 | fixed via `89534f9` inside green Apple run (`rereview-11` note + register) | fixed | none | — |
| RR9-002 | assessed fixed static (`rereview-11`) | fixed `bae9dcd` | none | — |
| RR9-003 | mitigated, residual fallback risk | mitigated | none | — |
| RR10-001 / RR10-003 | no independent re-verdict (rereview-11..16 don't cover) | fixed `d993086`/`063e350` (independent re-check owed) | none — correctly labelled owed | — |
| RR11-002 | mitigated; fix `63b9606` inside green run | mitigated/fixed `63b9606` | none | — |
| RR12-004 / RR12-005 / RR12-006 / RR12-007 | **Agree** (`rereview-14`; 005/007 as accepted contract decisions) | fixed/accepted, "independent re-check pending in rereview-14" | **stale clauses** (4 rows) | "independently **agreed** by `rereview-14`" on each RR12/RR13 row the header already lists |
| RR13-001..004, 006 | **Agree** (`rereview-14`) | fixed, "independent re-check pending in rereview-14" | **stale clauses** (5 rows) | same as above |
| RR14-002 | **CLOSED** (`rereview-15`) | fixed `2249d5b`, "independent re-check owed" | **stale clause** | "fixed (`2249d5b`); independently CLOSED by `rereview-15`" |
| RR15-002 / RR15-004 | CLOSED / CLOSED-PENDING-CI (`rereview-16`) | fixed / fixed CI pending | none | — |
| RR15-005 | CLOSED for reported forms (`rereview-16`) | fixed `85bd2df` | none | — |
| **e2e M-02** (Medium) | **OPEN at `rereview-15` → remedy `85bd2df` CLOSED `rereview-16`** | **no register row** (carried only as RR15-005) | **missing row / ID alias** | add "e2e M-02 = fixed as `RR15-005` (`85bd2df`); rereview 16 closed it for the reported diagnostic forms" to the RR15-005 row, or add an M-02 alias row |
| **e2e M-03** (Medium) | **CLOSED** (`rereview-15` disposition) | **no register row** | **missing row** | add row: "M-03 | Medium | fixed (cleanup block stops/waits its PID, guards writes, exits with saved status; CLOSED `rereview-15`) | fix in the `e2e-login-fix` series (`scripts/e2e-preview.sh`)" |

## Low findings (listed after C/H/M per task order)

- `M1-R-013..017` (`M1-core-review.md`, Low, incl. OCI driver, preview main-thread fallback, grant constraints,
  migrate race, provider http base URL) — **no register rows**; the register does carry other Lows (RR7-005..009,
  all RR8, RR9-004/005, RR10-002/004, RR11-003/004, RR12-008, RR13-005/007, RR15-003, RR16-002), so this is the
  only milestone-review gap. Suggest adding five Low rows or a one-line "M1 Low findings dispositioned in
  `M1-core-review.md`, not register-tracked" note.
- `M2-008` (Low, shared conformance vectors) — no register row; same treatment as above.
- e2e `L-01, L-05, L-06, L-07` CLOSED-for-reported-cases and `L-04` **OPEN** (status-only `/auth/me` check; port
  probe not a reservation) and `N-08` nit (`rereview-15`) — none are register rows; `L-04` being open is the one
  worth registering.
- `RR7-006..009`, `RR8-001..005`, `RR9-004/005`, `RR10-002`, `RR11-003/004`, `RR12-008`, `RR13-005`,
  `RR15-003`, `RR16-002`: rows exist, statuses match the latest verdicts (RR8-001/002 confirmed `rereview-10`;
  RR13-005/RR12-008 stale "pending in rereview-14" clauses like their Medium siblings; RR8-003/004 fixed by
  `3d9f074` but independently unverified — same caveat as RR7-001; RR15-003 register says "accepted risk
  (recorded in `2605540`)" while `rereview-16` says no *separate formal acceptance* was demonstrated — resolve
  together with the RR14-001 fix).

## Register header currency

Header says the register is "updated 2026-12-04 against `HEAD d318513`". `d318513` exists and is an ancestor of
`HEAD` `7007624`, but the register table itself has been edited since by `8e1c918` (added RR15/RR16 rows) and the
working tree still holds the RR16-001 fix in progress (`scripts/testserver/*` modified, `child.go` untracked —
correctly *not* counted as a fix per the register's own rule). Suggested header text: bump the baseline to the
register commit that last edited the table and re-state which CI HEADs the "CI pending" gates still reference.

## Verdict

1. **Presence:** complete for every Critical/High/Medium finding mentioned in rereviews 4–16, milestone-review-audit
   and the milestone reviews, except the e2e-review `M-02`/`M-03` pair; Low gaps are `M1-R-013..017`, `M2-008`,
   e2e `L-01..07`/`N-08`.
2. **Commit citations:** 134/134 cited SHAs exist; content spot checks pass; known citation errors are audit-recorded
   and mostly already corrected in row text.
3. **Status currency:** 3 hard mismatches (`M1-R-012`, `J-01-003` severity, `RR14-001`/`M3-002` vs rereview-16
   OPEN), 2 rows fixed on an independently unverified commit (`RR7-001`/`RR8-003`), and ~20 stale
   "pending re-review" clauses whose verdicts rereview-14/15/16 already delivered (the register header says so but
   the rows were not rewritten). SEC-04 gating is unaffected: no closed verdict here masks an open Critical/High —
   the one substantive risk is RR14-001, where the register reads more closed than rereview-16 wrote.
