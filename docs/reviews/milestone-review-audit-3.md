# Milestone review audit 3 — re-run the audit-2 verdict at the current HEAD

- HEAD: `9d0f67b78ca8b482194b3537d63898dcfa637d7b` (`9d0f67b`, clean tree, `origin/main` = same SHA, 0 unpushed)
- Reviewer: milestone-review-audit-3 (flash worker)
- Date: 2026-12-06 (CI/`gh` reads taken 2026-12-05T17:03–17:20Z)
- Predecessor: `docs/reviews/milestone-review-audit-2.md` (`95298a1`, audited at `57da554`) — verdict **DOES NOT PASS** on
  (1) `M7-002` High carried as **ACCEPTED-RISK** and (2) `api-error-leaks` High closed by no one independent.
- Chain since `57da554`: `c20dc01` (rereview-47) → `ab1694b` (RR47-002 fix) → `d568d12` (RR47-001 fix) → `cb8867c`
  (rereview-48) → `9d0f67b` (ADR-0010 amendment + register/STATUS/INDEX refresh).
- Mode: read-only. `git` read commands + `gh run list/view` + file reads only; no builds, no tests, no `go`/`pnpm`/`gradle`,
  no source/STATUS/THREAT-MODEL/ADR edits. This file is the only artifact created.

**Bottom line up front: PASS.** Both audit-2 blockers are closed by independent review files whose cited commits exist and
are ancestors of HEAD, the required CI lane is now concluded-success over the fix, the register says what the review files
say, no Critical/High row is open or accepted anywhere in either register, and no C/H closure is self-only any more.

## 1. Audit-2 blockers re-check

| # | Audit-2 blocker | Closure evidence | Independent? | Ancestor of HEAD? | CI | Verdict |
|---|---|---|---|---|---|---|
| 1 | `M7-002` (High) carried as **ACCEPTED-RISK** (ADR-0010) — hard failure under AC-20/SEC-04 | `docs/reviews/rereview-47.md` §B (verdict PARTIAL: actionable scrub bypassable → **RR47-001 High**; accepted class re-graded **Medium**) and `docs/reviews/rereview-48.md` §1/§3 (**RR47-001 CLOSED**, actionable half of M7-002 CLOSED, Medium agreed as second reviewer); fix `d568d12`; ADR-0010 amended in `9d0f67b` (`docs/DECISIONS.md:66+`); register row `docs/THREAT-MODEL.md:109` now reads **CLOSED … residual accepted Medium** | **Yes** — closing verdict is `docs/reviews/rereview-48.md`, committed alone (+register rows) in `cb8867c`, worker slug `rereview-48`; the code it reviewed is `d568d12`/`ab1694b` (slugs `fix-rr47-001`/`fix-rr47-002`) and the original scrub `ea7237a`; no fix commit is also the verdict commit. Independence is slug/session only — every participant is `pi · qwen3-8-flash-next` under one git author, the same limit audit-2 §1 named | `d568d12` ✓ (`git merge-base --is-ancestor` → ancestor; `git cat-file -e` → exists), also `ea7237a`, `2288435`, `cb8867c`, `9d0f67b` ✓ | **Green** — `Linux core` run `47545589822` (`conclusion=success`, `headSha=9d0f67b…`, all 10 jobs success incl. `verify (linux/amd64)` = `make verify`); `d568d12` ⊆ that head, so the fix is CI-covered at job level. The run at the fix's own head, `47544736857`, is `cancelled` (superseded by the later push), which is what the register's "no CI run at that head" tail records; `Security` `47545589833` also success at HEAD | **CLOSED** — no Critical/High accepted risk remains; the accepted residual is graded Medium by two independent reviewers (§3 caveats below) |
| 2 | `api-error-leaks` (High) — register read "no independent re-review yet; CI pending"; no review file dispositioned it | `docs/reviews/rereview-47.md` §A1–A5 verdict **CLOSED (High)** with the residual `RR47-002` (Medium, job error text) opened; `RR47-002` **CLOSED** by `docs/reviews/rereview-48.md` §2; register row `docs/THREAT-MODEL.md:280` now reads **CLOSED by rereview-47 (High); residual RR47-002 CLOSED by rereview-48**; `docs/research/open-findings-2026-12-05.md` §(b) lists it under "Closed-with-caveat Highs worth naming (recorded, not open)" | **Yes** — `docs/reviews/rereview-47.md` landed alone in `c20dc01` (1 file changed, `git show --stat`): a review-only commit by worker `rereview-47`, distinct from fixers `ebe2d36`/`01497fb`/`25263fb`/`dd121c0` and from `rereview-48`/`cb8867c` | Fixes `ebe2d36`, `01497fb`, `25263fb`, `dd121c0` ✓ ancestors; `c20dc01` ✓ ancestor | **Green** — all four fixes are inside concluded-success `Linux core` `47541898947` (`d799ae4`, an ancestor of HEAD; re-verified by rereview-47 §A4 and re-confirmed here by `git merge-base`), and now inside the green `Linux core` at HEAD `47545589822` | **CLOSED** — the audit-2 blocker was that the High had *no* independent verdict; it now has one, plus a second review closing what that review left open |

Cross-check that the register says what the review files say (task item 1, last clause): `git diff 57da554..HEAD -- docs/THREAT-MODEL.md`
touches exactly four spots — the *API error surfaces* control row, the `M7-002` row, the `api-error-leaks` row, and four new
rows (`RR47-001`, `RR47-002`, `RR47-003`, `RR48-001`, `RR48-002`) — and each new wording matches its review file verbatim
(severity, verdict, test counts, `-race` timings, the "residuals are spec-violating upstreams, not honest ones" phrasing).
Source spot-checks at HEAD (read-only greps, no build): `internal/connections/broker.go:85` (`Accept-Encoding` in
`strippedCallerHeaders`), `:201-202` (`Del` + `Set("Accept-Encoding","identity")`), `:253`/`:441` (`refusesEncoding` before the
read), `:259`/`:421` (fixed-message `UNAVAILABLE`); `internal/jobs/worker.go:363,390-395` (write-side mask + server-side log) and
`internal/jobs/routes.go:57,66-73` (read-side `maskInternalError`, `Details` dropped); new tests present (`broker_test.go` 12
`func Test`, `internal/jobs/error_mask_test.go:88,133,155,196`). Diff stat matches the review's claims (`broker.go` +51,
`broker_test.go` +243, `worker.go` +42, `routes.go` +17, `error_mask_test.go` +222).

## 2. C/H scan of the registers

`docs/THREAT-MODEL.md` findings register: **60 rows** at Critical/High severity (1 Critical — `M1-R-001` — and 59 High).
Programmatic scan (severity cell matched `Critical|High`), status taken from the disposition cell:

- **CLOSED / Fixed: 58 of 60.** Includes the freshly closed `M7-002` (`:109`),
  `api-error-leaks` (`:280`) and `RR47-001` (`:283`).
- **Not CLOSED, both owner-hardware / owner-signing remainders pointing at `docs/RELEASE-CHECKLIST.md`:**
  - `M0-002` (`:57`) — **closed-hardware**; remainder = physical Watch/iPhone + owner signing → RELEASE-CHECKLIST §1–2.
  - `NATIVE-013` (`:133`) — **partially fixed**; remainder = power-loss durability → RELEASE-CHECKLIST §6 (Android) / §7 (Apple).
- **Any accepted Critical/High anywhere in the register: none.** Grep for `accept(ed)?-risk` over C/H rows returns only
  `M3-002` (Medium), `RR12-005` (Medium), `RR26-004` (Medium), `RR15-003` (Low) and the Apple outbox-bounds row (Low);
  `ADR-0038` accepts only Medium/Low-class residuals. The ADR-0009 (M2-002), ADR-0031 (RR21-002/RR22-001/RR24-001) and
  ADR-0032 (RR26/RR27) closures are High findings **CLOSED by independent rereviews** whose *documented residuals* are
  Medium/Low — the same shape M7-002 now has; audit-2 accepted them and the distinction it drew (acceptance *instead of*
  a closure verdict) no longer applies to anything in the register.
- **Register drift found (bookkeeping, non-blocking):** `docs/THREAT-MODEL.md:3` still says the register is current against
  `HEAD = 5a863f9`, "two commits ahead of `origin/main` = `ea0980f`" — HEAD is `9d0f67b` and equals `origin/main` (0 ahead);
  `:52` still says the register "adds every RR5–RR37 finding" and that "rereview-37 … is the newest verdict" while RR38–RR48
  rows follow below; `docs/STATUS.md:126` (AC-20) still leads with "head `cfdd4ae`, newest review commit `272c075`" although
  its appended sentence records rereview-47/48. No disposition changes in any of the three; the `M7-002`, `api-error-leaks`
  and `RR47-001` rows themselves are current.

`docs/research/open-findings-2026-12-05.md` (refreshed in `9d0f67b`): §(b) Critical/High table has exactly three rows —
`M0-002` PARTIAL (owner hardware), `NATIVE-013` PARTIAL (owner hardware) and `RR47-001` **CLOSED by rereview-48** — and
§(c) counts **Critical/High open: 0**, **Medium open/partial: 6**, all matching the register scan above.

**New C/H raised since audit-2 (`rereview-45`..`rereview-48`):**

| Review | New C/H | Independent closure |
|---|---|---|
| `rereview-45` (`57da554`) | **0 Critical / 0 High** (3 Low, 4 Info) | n/a; dispositions `57da554`, re-verified CLOSED by `rereview-46` |
| `rereview-46` (`95298a1`) | **none** (5 Medium/Info closures, 1 new Info `RR46-001`) | n/a |
| `rereview-47` (`c20dc01`) | **`RR47-001` High** (+ `RR47-002` Medium, `RR47-003` Info) | **CLOSED by `rereview-48`** §1 (fix `d568d12`, ancestor ✓, CI-covered at HEAD) |
| `rereview-48` (`cb8867c`) | **none** (`RR48-001`, `RR48-002` Info) | n/a; both Info rows recorded, `RR48-002` answered by the ADR-0010 scope extension |

So the only new High since audit-2 was raised, fixed and independently closed inside this window.

## 3. C/H closures that are still self-only

**None.** Every Critical/High row now has a verdict in a review file written by a worker that did not author the fix:
`M7-002`/`api-error-leaks`/`RR47-001` by `rereview-47`/`rereview-48`; `RR12-001`/`RR12-002` (still labelled
"self-disposition by the fixing commit" in their disposition cells) are independently agreed by `rereview-14`; `RR28-001`
(`:228`) carries "the earlier self-verdict, no independent re-review note is superseded" + the `rereview-32` verdict;
`RR33-001` by `rereview-34`; the QJS-SW set by the two independent re-reviews `2b9e0ae`/`8cf4332`.

Caveats a reader should weigh, none of which re-opens a finding:

1. **Independence is session/slug-level, not model-level.** `INDEX.md` records `rereview-47` and `rereview-48` as
   `pi · qwen3-8-flash-next (tag (flash))` — the same model family as `fix-rr47-001`/`fix-rr47-002`, and every commit in the
   repo has one git author. Audit-2 §1 set this convention (independence judged on the recorded slug); this audit does not
   tighten it, but a reader who wants cross-model assent of the M7-002 closure has not got it.
2. **The High → Medium re-grade of the ADR-0010 residual is reviewer opinion adopted by an owner commit, not a separate
   severity review.** `docs/DECISIONS.md:66+` still opens with "Status: accepted" for the class; the Medium grade and the
   provider-scope extension were written by the docs worker `docs-rr48-closure` (`9d0f67b`) on the strength of
   `rereview-47` §B2 and `rereview-48` §3. rereview-48 §3 itself said the re-grade needed owner authority; the owner's
   authorship of the commit supplying it is the record we have. The class that remains accepted is *deliberate* secret
   transformation by an admin-approved upstream plus `RR48-001`'s undeclared-compression spec violation — Medium, and
   therefore not an AC-20/SEC-04 blocker.
3. **`RR47-001` is CI-covered one commit later, not at its own head.** `d568d12`'s own Linux core run was cancelled by the
   following push; the green Linux core at HEAD `47545589822` carries the same tree plus two docs commits, and Apple
   Simulator CI at `d568d12` (`47544736917`) was still `in_progress` at read time — irrelevant to a Go-only broker fix, but
   recorded so the CI claim stays narrow.
4. **Register under-citation (bookkeeping only).** Nine C/H rows state a fix SHA with no review cite in the row text —
   `M1-R-001` (the only Critical), `M1-B2-002`, `M5-001`, `M5-002`, `NATIVE-004`, `J-01-001`, `J-01-002`, `RR5-001`,
   `RR5-002`. Audit-2 §2a/§2b traced each of them to an independent verdict (`rereview-4/5/6/8/15/16/17`; `NATIVE-004` to the
   `c98ee2c` re-review append), i.e. they are not self-only — but the register row alone does not show it, and the
   unchanged rows are pre-date audit-2, so this is a cite-hygiene item, not a re-opened disposition.

## 4. Verdict

**PASS.**

- Both audit-2 blockers are closed by independent review files, the cited commits exist and are ancestors of HEAD, and the
  register/open-findings/ADR wording matches the reviews (§1, §2).
- The register carries **0 open** and **0 accepted** Critical/High: the only two not-CLOSED Highs are `M0-002` and
  `NATIVE-013`, both hardware/owner-signing evidence remainders pointing at `docs/RELEASE-CHECKLIST.md` §1–2 / §6–§7, with no
  device result claimed anywhere.
- The only new High raised since audit-2 (`RR47-001`) was independently closed inside the same window, and the required CI
  lane (Linux core, all 10 jobs) is concluded-success over the fix tree at HEAD.
- No Critical/High closure is self-only (§3).

Remaining non-blocking bookkeeping for the next register refresh: the three stale header/prose lines named in §2, the nine
under-cited rows in §3(4), and the two CI caveats narrowed by this audit (Linux core green at HEAD over `d568d12` + the four
`api-error-leaks` fixes; Apple Simulator CI at `d568d12` unresolved at read time). Release-blocking gates are unchanged and
unchallenged by this audit: owner-hardware evidence, Apple signing, `P-02` redistribution sign-off, and the path-filtered
`oci-integration` / `qjs-wasm-build` / `preview-engine-build` dispatches in `docs/RELEASE-CHECKLIST.md`.
