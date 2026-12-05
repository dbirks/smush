# Milestone review audit 2 — re-audit at HEAD: independent review per milestone, C/H findings closed

Audit date: 2026-12-05. Read-only audit at `HEAD` = `57da554`. Reviewer: `milestone-review-audit-2 (flash worker)`.
Method: read `SMUSH_IMPLEMENTATION_SPEC.md` §19 (milestone table, lines 579–592), `docs/reviews/INDEX.md` (per-file provenance +
model/slug + ⚠ independence marks), the 2026-12-04 `milestone-review-audit.md` at `c433f05` (its findings are the starting list),
`docs/reviews/independent-dispositions-2026-12-04.md` (independent re-verification of the ⚠ same-commit pairs at `af91683`),
`docs/THREAT-MODEL.md` (SEC-04 findings register, current through `cc9e1c1`+), `docs/research/open-findings-2026-12-05.md` (read-only sweep at
`d609369`), and `docs/reviews/rereview-14..45.md`. Re-verified every "closed / fixed / verdict in `<commit>`" claim with
`git cat-file -e <sha>^{commit}`, `git show --stat`, `git merge-base --is-ancestor <sha> HEAD`, and CI with
`gh run view <id> -R dbirks/smush --json conclusion,headSha`. No code, STATUS, THREAT-MODEL or ADR file was edited. No
simulator, emulator or hardware result was observed or is claimed here.

Bottom line up front: **every milestone M0–M9 still has at least one review file, and the 2026-12-04 bookkeeping gaps are all
resolved** (citation errors corrected, register refreshed, models recorded, self-dispositions labelled). But the audit **cannot be
marked PASS**: `M7-002` is a **High** carried as **ACCEPTED-RISK** (ADR-0010) — a hard failure under AC-20/SEC-04 — and
**`api-error-leaks` (High, `docs/research/api-error-leaks.md`)** has no independent closure verdict at all (register still says
"no independent re-review yet"). Two Highs (`M0-002`, `NATIVE-013`) remain open only on a physical-hardware / owner-signing gate and
point at `docs/RELEASE-CHECKLIST.md`.

## 1. Milestone coverage at HEAD

Reviewer/model per `docs/reviews/INDEX.md` (which records the pi-orch worker slug and the log-header model for each file).
"Author ≠ reviewer" is judged on the worker slug/model, not the git author — **every commit in the history has the single author
`David Birks`, so independence is only provable through the recorded slug/model** (the same limit the 2026-12-04 audit §6 named).

| Milestone (spec §19) | Review file(s) covering it | Reviewer / model per INDEX.md | Author ≠ reviewer (T-03)? | Net C/H position |
|---|---|---|---|---|
| M0 risk spikes | `M0-review.md` (+`M2-M0-rereview.md`, `rereview-4/8/14`) | agy · Gemini 4 Hydrogen (tag `(agy)`) | Yes — reviewer slug ≠ code author | M0-001 **Fixed** (`rereview-4`); M0-002 **CLOSED-HARDWARE** (`rereview-14` `4313f75`), physical/owner-signing half owner-gated |
| M1 Go control plane | `M1-core-review.md`, `M1-batch2-review.md` (+`rereview-4/5/10/17`) | M1-core agy (model unknown); batch-2 codex · gpt-6.1-terra | Yes | M1-R-001 **Critical Fixed** (`rereview-4` table `db03750`); M1-R-002..005, M1-B2-001..005 **Fixed** |
| M2 protocol+build+preview | `M2-review.md`, `M2-M0-rereview.md` (+`rereview-4/6/7/10`) | codex · gpt-6.1-terra | Yes | M2-001 **Fixed**; M2-002 **Fixed within host-environment trust boundary** (`rereview-6/7/10`, ADR-0009 amended) |
| M3 enrollment + watch slice | `M3-M5-M6-review.md`, `native-clients-review.md` (+`rereview-4/14/17`) | codex · gpt-6.1-terra | Yes | M3-001 **Fixed** `24c34c5`; escalated RR14-001 High **Closed** (`rereview-17` `62bbf83`, ADR-0030) |
| M4 persistence + recovery | `M4-M7-review.md` (+`rereview-4/5`) | codex · gpt-6.1-terra | Yes | M4-001..005 **Fixed** `1c6681a`/`24e0392`/`2c8970c` |
| M5 voice + outbox + jobs | `M3-M5-M6-review.md`, `native-clients-review.md`, `rereview-4` | codex · gpt-6.1-terra | Yes | M5-001/002, J-01-001/002/003, RR5-001/002 **Fixed**; NATIVE-011 **Closed** (`rereview-16` `d318513`, CI delivered); NATIVE-013 **Partial — power-loss half owner-hardware** |
| M6 iOS + Android clients | `native-clients-review.md` (+append, `rereview-11/12/14/15/16/17/42`) | codex · gpt-6.1-terra; rereview-11/14/16 agy/codex | Yes | NATIVE-001..005/010/011 **Fixed/Closed** (CI delivered); NATIVE-013 hardware half; **no M6-scoped review of its own** (flagged by both audits) |
| M7 backends + services | `M4-M7-review.md`, `M0-review.md` (RR-007) | codex · gpt-6.1-terra | Yes | M7-001 **Fixed** `ea7237a`; **M7-002 ACCEPTED-RISK (ADR-0010)** — hard failure |
| M8 agent UX + admin | `M8-M9-review.md` (+`rereview-8/10/14`) | codex · gpt-6.1-terra | Yes | M8-001/002 **Fixed** `379f573` (`rereview-8`, re-confirmed `rereview-10`) |
| M9 hardening + release | `M8-M9-review.md`, status-gap audits, `rereview-4..45` | mixed (codex/flash/27b) | Yes | no M9-owned C/H (M9-001..003 Medium); **no M9-scoped review of its own**, carried by the re-review chain (flagged) |

No milestone is unreviewed (unchanged from 2026-12-04). M6 and M9 still have **no milestone-titled review of their own** — M6 by
`native-clients-review.md` + the re-review chain, M9 by `M8-M9-review.md` + the chain. `rereview-40..45` (all 0 Critical/0 High,
independent flash workers) plus the `open-findings-2026-12-05.md` sweep confirm no new C/H since `rereview-33` (RR33-001, closed by
`rereview-34`).

## 2. Critical + High ledger (disposition · who closed it · evidence)

Legend — **Insp** = a later review/verification by a different worker closed it; **self** = the closure/disposition was written by
the fixing commit itself (T-03 self-disposition). The `⚠` rows below are the ones whose closure is self-only.

### 2a. The one Critical

| ID | Sev | Disposition | Closed by (independent review file / self) | Evidence |
|---|---|---|---|---|
| M1-R-001 | Critical | Fixed | **Insp** — `rereview-4` (`db03750`, agy) | `d75deeb` (server half) ancestor of HEAD; web CSRF half is `04b9d27` (predates finding); citation slip documented in `rereview-4` append (`4313f75`). Verdict holds at tree. |

### 2b. Highs — all closed independently (Insp) unless marked

| ID | Sev | Disposition | Closed by | Evidence |
|---|---|---|---|---|
| M0-001 | High | Fixed | Insp — `rereview-4` `db03750` | `9bceb50`,`187d18c` ancestor; `26befec` citation slip corrected `4313f75` |
| M0-002 | High | CLOSED-HARDWARE | Insp — `rereview-14` `4313f75` | simulator gate green run `47309707868` @ `09d0fa5` (verified `success`); remainder = physical Watch/iPhone + owner signing → `docs/RELEASE-CHECKLIST.md` §1–2 |
| M1-R-002..005 | High | Fixed | Insp — `rereview-4` | `663179a`,`24e0392`,`35cafb0`,`d3307b7`,`08f01ac` ancestors |
| M1-B2-001..005 | High | Fixed | Insp — `rereview-4`/`rereview-5` | `393138c`,`97e14b0`,`a0e903a`,`b38cf69` ancestors |
| M2-001 | High | Fixed (RR-001) | Insp — `rereview-4`/`6` | `35cafb0` ancestor |
| M2-002 | High | Fixed within host trust boundary | Insp — `rereview-6`/`7`/`10`; independently re-verified CLOSED by `independent-dispositions-2026-12-04.md` (`af91683`) | `b325d68`,`c321056`,`296b16b` ancestors; ADR-0009 amended; residual = compromised host env + `SMUSH_BUILD_SKIP_FROZEN_INSTALL=1` operator bypass (documented) |
| M3-001 | High | Fixed | Insp — `rereview-4` | `24c34c5` ancestor |
| M4-001..005 | High | Fixed | Insp — `rereview-4`/`5` | `1c6681a`,`24e0392`,`2c8970c` ancestors; `2c8970c`/wire.go citation corrected `4313f75` |
| M5-001/002 | High | Fixed | Insp — `rereview-4→5→10` | `97e14b0`,`323d096` ancestors |
| M7-001 | High | Fixed | Insp — `rereview-4` | `ea7237a`,`24e0392` ancestors |
| **M7-002** | **High** | **ACCEPTED-RISK** | — (ADR-0010 `2288435`, re-reviewed RR-007 `4313f75`-labelled) | `docs/DECISIONS.md:66` ADR-0010 status **accepted**; `ea7237a` scrubs exact/encoded secret forms. **Hard failure: an accepted C/H blocks AC-20/SEC-04.** |
| M8-001/002 | High | Fixed | Insp — `rereview-8` `4c390aa`, re-confirmed `rereview-10` | `379f573` ancestor |
| NATIVE-001/004/005 | High | Fixed | Insp — `rereview-4/8` | `a85380c`,`0dce2da`,`fa4c128`,`45c2c0c`,`12417c9` ancestors |
| NATIVE-002 | High | Fixed (simulator/unit) | Insp — `rereview-8`; red-run citation corrected to green `47282597291` (`4313f75`) | green `47282597291` @ `6108343` verified `success`, contains `b9f5caf` |
| NATIVE-003 | High | Closed | Insp — `rereview-14` `4313f75` | green Android `47307231435` @ `529ac6f`; register refreshed |
| NATIVE-010 | High | Fixed, CI delivered | Insp — `rereview-15` `211b841` / `rereview-17` | `0930cf9`,`fd46fcb` ancestors; Apple `47342286359`/`47357428389` success |
| NATIVE-011 | High | Closed | Insp — `rereview-16` `d318513` | `929b72e`,`b65bba1`,`7007624` ancestors; kill gate green Phone+Watch `47339597610` |
| NATIVE-013 | High | Partial — power-loss half owner-hardware | Insp (code half) — `rereview-16/17` | `fd46fcb` real child-process restart, CI `47342422859`/`47342286230`; **power-loss = owner procedure → `docs/RELEASE-CHECKLIST.md` §6 (Android) / §7 (Apple)**, no result claimed |
| J-01-001/002/003 | High | Fixed | Insp — `rereview-5/6` | `97e14b0`,`276a0cb` ancestors (J-01-003 re-graded High by `rereview-5`) |
| RR5-001/002 | High | Fixed | Insp — `rereview-6/9` | `323d096`,`62b2714` (migration 007) ancestors |
| RR7-001 | High | Fixed | Insp — `rereview-17` `62bbf83` (CLOSED in source) | `52f7bef`,`3d9f074`, ADR-0020 `d7337d0` ancestors |
| RR12-001/002 | High | Fixed | **⚠ self** by `6c0905d`/`f960e9c`, then independently **Insp** agreed `rereview-13` `2aa42e3` + `rereview-14` `4313f75` + `independent-dispositions` (`af91683`) | has an independent verdict → NOT self-only |
| RR14-001 | High | Closed | Insp — `rereview-17` `62bbf83` | `ef4b69c`,`1d73b64`,`2605540` ancestors; RR15-003 accepted in ADR-0030 (Low residual) |
| RR15-001 | High | Fixed | Insp — `rereview-16` `d318513` | `2605540` ancestor |
| RR18-002/RR19-001 | High | Closed | Insp — `rereview-19` `94d7b5f`/`rereview-20` `c7adae3`/re-affirmed `rereview-25` `3e1c090` | `bc97c1f`,`779700b`,`c7adae3`,`1a52ec1` ancestors |
| RR21-001/002, RR22-001, RR23-001, RR24-001 | High | Closed (Apple ack queue) | Insp — chain `rereview-22/23/24/25`; ADR-0031 residuals Medium | `e9b8935`,`41ef896`,`8ebe736`,`1a52ec1`,`3e1c090` ancestors; **`rereview-25` = bundled same-commit ⚠** but the closure chain itself is independent |
| RR26-001/002, RR27-001/002 | High | Closed for supported servers | Insp — `rereview-28` `85651c3` (27b), older servers unsupported per ADR-0032 amend | `3bbd619`,`03f6f63` ancestors; Apple fail-closed parity `32d3f92`,`ebfcef4` |
| RR28-001 | High | Closed | self-verdict in fix `85651c3` → independently CLOSED by `rereview-32` `02e0ec7` (Insp) | has an independent verdict |
| RR29-001 | High | Closed | Insp — `rereview-30` `2c45b60` (fix `aac1e94`) | linear sanitizer patterns, CI reproduction |
| RR33-001 | High | Closed | self-verdict in fix `960b1fc` → independently CLOSED by `rereview-34` `c513275` (Insp) | fixtures regenerated, Linux green `47461180749` |
| QJS-01..04 | High | Closed | Insp — `qjs-wasm-build-review.md` (agy) verdicts; SW set forward-tracked | `a351efb`,`bc72a1a` ancestors |
| QJS-SW-01/02/03/10 | High | Closed | Insp — re-review 1 `2b9e0ae` + re-review 2 `8cf4332` (both independent codex commits), patch-04 rebuild `0442e08` | all ancestors of HEAD; ⚠ = the `Fixes` sections in the same file were fixer-written, the two re-reviews are separate commits |
| **api-error-leaks (no RR id)** | **High → mitigated** | **self / orchestrator only** | **⚠ — no independent re-review verdict found in any `docs/reviews/*` file** | `ebe2d36`,`01497fb`,`25263fb`,`dd121c0` ancestors; `docs/THREAT-MODEL.md` register literally reads "**no independent re-review yet; CI pending**"; `grep -rl api-error-leak docs/reviews/` returns nothing. The sub-case RR33-004 (Low) was independently closed (`rereview-34/35`), but the High class itself has no independent verdict. |

### 2c. C/H whose closure is self-only (the list the task asks for)

* **`api-error-leaks` (High)** — the **only** C/H whose closure is entirely self/orchestrator. Its register row says so verbatim
  ("no independent re-review yet"); no `docs/reviews/*.md` file carries a closure verdict for it. **Blocks PASS.**
* All other Highs that began as a fix-commit self-disposition (RR12-001/002, RR28-001, RR33-001, RR21→RR24) now also carry a
  **later independent verdict** (rereview-13/14/30/32/34/16/17/28/25), so they are not self-only any more.
* **`M7-002` (High)** is not self-only — it is **ACCEPTED-RISK** (ADR-0010), which is a separate hard failure under AC-20/SEC-04.

## 3. The 2026-12-04 audit's named gaps — resolved or still open

| Gap (milestone-review-audit §3–§6) | Resolved by (commit / file) | Still open? |
|---|---|---|
| Citation error 1 — `26befec` cited for `guest.go` | `rereview-4` corrections append (`4313f75`): `guest.go` came from `9bceb50` | Resolved (documented) |
| Citation error 2 — `d75deeb` cited with `web/src/App.tsx:90` | `rereview-4` append (`4313f75`): web half is `04b9d27` | Resolved (documented) |
| Citation error 3 — `2c8970c` cited with `api/wire.go:163-164` | `rereview-4` append (`4313f75`): wire.go from `24e0392` | Resolved (documented) |
| Citation error 4 — `9329315` listed as M0-002 evidence | `rereview-4` append (`4313f75`): it is the AC-24 A2UI fixture commit | Resolved (documented) |
| Citation error 5 — `e4bec6d` cited for license-audit coverage | `THREAT-MODEL.md:59` M0-004 row now states `7428929` is the license-audit change, `e4bec6d` only touches `security.yml` | Resolved (register rewritten) |
| Run↔commit pairing error — `47089903279` cited for `a7c5d05` | `native-clients-review.md:127` correction (`4313f75`): first green run containing `a7c5d05` is `47091883095` (`success` @ `a7c5d05`, verified) | Resolved (documented) |
| Job-level CI — NATIVE-002 closed on red `47250823665` | `rereview-8` correction append (`4313f75`): restated on green `47282597291` (`success` @ `6108343`, contains `b9f5caf`, verified) | Resolved (documented) |
| STATUS.md staleness ("pending re-review" clauses) | `df689cb` reconciled AC/P rows; `ce8eb38`/`46dc4d7` refreshed gates; `a3225fe` status-refresh-11 (49/49 rows) | Resolved |
| THREAT-MODEL register drift (RR10..RR13 absent; M2-002/M9-003/M8-003/M1-B2-007/RR9-001 stale) | register now carries RR10-001..004, RR11, RR12, RR13 rows (grep count 23); M2-002/M3-002 refreshed; M0-005 CLOSED by `rereview-41` `272c075` | Resolved |
| T-03 independence gap (models not recorded; dispositions by fixing commit) | `docs/reviews/INDEX.md` records worker slug + model per file and marks ⚠ self-dispositions; `rereview-12/13` disposition sections labelled self-review (`4313f75`); `independent-dispositions-2026-12-04.md` re-judged the ⚠ pairs (18/20 CLOSED) | Resolved for the labelled pairs (models now recorded) |
| M0-002 open | **CLOSED-HARDWARE** by `rereview-14` (`4313f75`), green run `47309707868`; physical half → RELEASE-CHECKLIST §1–2 | Resolved (hardware-gated, not code-open) |
| NATIVE-011 open | **Closed** by `rereview-16` (`d318513`), kill gate CI delivered `47339597610` | Resolved |
| NATIVE-013 open | Code half closed (`fd46fcb`, RR16-001, CI delivered); power-loss half = owner hardware → RELEASE-CHECKLIST §6/§7 | Resolved as hardware-gated |

**New gap this audit adds:** `api-error-leaks` (High) has no independent closure verdict — the register self-declares "no independent
re-review yet", and it predates the ⚠ INDEX labelling so was never re-judged by `independent-dispositions-2026-12-04.md`.

## 4. Verdict

**DOES NOT PASS.** Every milestone M0–M9 has an independent review, the 2026-12-04 bookkeeping gaps are closed, and `rereview-38..45`
report 0 Critical / 0 High. What blocks a PASS, per AC-20/SEC-04 and the task's own rule ("any accepted C/H is a hard failure"):

1. **`M7-002` (High) is ACCEPTED-RISK, not CLOSED** — ADR-0010 (`docs/DECISIONS.md:66`) accepts arbitrary upstream transformations of
   a reflected vault secret. An accepted Critical/High blocks release under AC-20 / SEC-04.
2. **`api-error-leaks` (High) is CLOSED by no one independent** — the register (`docs/THREAT-MODEL.md`) reads "no independent re-review
   yet; CI pending"; no `docs/reviews/*.md` file dispositions it. Its closure is self/orchestrator only.

Two Highs retain only a physical-hardware / owner-signing evidence gate, correctly pointing at the checklist, and are **not** code
defects: `M0-002` (`docs/RELEASE-CHECKLIST.md` §1–2, Apple signing + physical Watch/iPhone LAN, ADR-0011/0012) and `NATIVE-013`
(`docs/RELEASE-CHECKLIST.md` §6 Android / §7 Apple power-loss durability). These are release gates, not SEC-04 open findings.
Everything else — the single Critical and the remaining ~40 Highs — is CLOSED with an independent verdict at HEAD.
