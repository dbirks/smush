# STATUS / TEST-MATRIX / THREAT-MODEL run-ID CI audit

Audit-only report. Extracted every GitHub Actions run id cited in
`docs/STATUS.md`, `docs/TEST-MATRIX.md`, `docs/THREAT-MODEL.md`, resolved each via
`gh run view <id> -R dbirks/smush --json name,headSha,conclusion,status`
(cached, ≤2 req/s), and checked three things per citation:

- **(a) exists** — the run resolves in `dbirks/smush`.
- **(b) conclusion vs claim** — a doc calling a run green/success must have
  `conclusion=success`; the converse (a run presented as red/failed must not be
  `success`) and status claims (in-progress/cancelled) were also checked.
- **(c) cited commit is ancestor of `headSha`** — via
  `git merge-base --is-ancestor <cited-commit> <headSha>` (equal counts as pass).

## Extraction

Run ids = standalone 8+ digit decimal tokens (all are 11-digit GH run ids; commit
refs are 7/8/40-char hex and were excluded; no 8–10-digit decimals exist in these
files, so the two classes never collide). Occurrences counted by a full char-scan
extractor (no byte truncation).

| file | run-id occurrences | distinct run ids |
|---|---:|---:|
| `docs/STATUS.md` | 686 | 69 |
| `docs/TEST-MATRIX.md` | 260 | 58 |
| `docs/THREAT-MODEL.md` | 19 | 8 |
| **union (distinct)** | **965** | **101** |

101 distinct run ids → 101 `gh run view` calls (all cached). Workflow breakdown:
Linux core 29, Apple Simulator CI 30, Android 29, Security 11, OCI integration 2.

## (a) Existence — 0 missing

All 101 run ids resolved against `dbirks/smush`; all `status=completed`.
Conclusion breakdown: **73 success / 21 failure / 7 cancelled** (28 non-success).
No run id was 404 / cross-repo / non-existent.

## (b) Conclusion vs claim — 0 mismatches (green/success rule)

No run that the docs call **green / success / successful / passed / n-n jobs** has a
`conclusion` other than `success`. Conversely, every run the docs present as
red/failed/cancelled has `conclusion` `failure`/`cancelled` respectively. All
apparent conflicts were resolved as either (i) sentiment bleed — the words
`red`/`failed`/`cancelled`/`pending` belong to a *different* run or to a
*fix*/*re-review* clause in the same dense table row — or (ii) accurate job-level
qualifiers (`47287216949`/`47288117920`/`47254583062`/`47305582092` are overall
`failure` because their `emulator` job failed while the doc explicitly says
"`build` success / `emulator` failure"). None is a false overall-green claim.

## (c) Cited commit ancestor of headSha — 0 mismatches

83 structural (run id ↔ tested-commit) pairings (forms `runid`/`commit`,
`runid (commit`, `runid@commit`, `runid at commit`, `` `commit` run `runid` ``,
`` `commit` · `gh run view` ` ``). Every cited commit is **equal to** or an
**ancestor of** the run's `headSha` (`git merge-base --is-ancestor` → 0 for all).
Flagship annotations match exactly, e.g. `47339597438`↔`7007624`,
`47342422859`↔`efd4895`, `47337665135`↔`be4377a`, `47336115594`↔`2605540`,
`47342286230`↔`fd46fcb`. The 10 nearest-commit adjacency hits that initially looked
bad were all a **fix commit** or a **neighbouring run's commit** sitting next to the
run id (e.g. "red `47336115742` … is what `7007624` fixed", "`62bbf83` run
`47346680640`"), not tested-commit claims — verified by reading each snippet.

## Mismatches table (strict checks (b)+(c))

**None.** Zero (b) green/success-vs-conclusion violations and zero (c) ancestry
violations across the corpus.

## Secondary observations (informational — not strict (b)/(c) failures)

| # | run id | actual conclusion | where | doc statement | note |
|---|---|---|---|---|---|
| O1 | `47136995654` | failure | `THREAT-MODEL.md:114` | listed as `CI` evidence beside green `47134743359`/`47136995651` | cited as passing evidence for a fixed register row, but this run failed; no explicit green/success word, so not a (b) hit |
| O2 | `47315236912` | success | `STATUS.md:19` | "Older history: `a37793c` run `47315236912` failed attempt 1 (e2e login race, fixed `327cbb0`)" | attempt-level red on a run whose current conclusion is `success` (re-run); cited commit `a37793c` = headSha, so (c) fine |
| O3 | `47342286359` | success | `STATUS.md` 6,22,26,95,161,183; `TEST-MATRIX.md` 19,171 | "`in_progress` / were `in_progress`" | stale status claim: run now `success`; `STATUS.md` elsewhere already treats the `fd46fcb` Apple head as delivered |
| O4 | `47348460345` | failure | `STATUS.md` 6,25,161 | "`in_progress`" | stale: now `failure` |
| O5 | `47349297105` | cancelled | `STATUS.md` 6,25 | "was in progress" | stale: now `cancelled` |
| O6 | `47342286230` | success | `STATUS.md:21` | "was `in_progress` at write time" | stale but doc **also** calls it "Android green `47342286230`/`fd46fcb`" (green matches success) |
| O7 | `47339597610` | success | `STATUS.md:183`; `TEST-MATRIX.md` 19,171 | "in progress" / "**CI: pending**" | an older TEST-MATRIX/STATUS snapshot called this Apple run in-progress; it is `success` — contradicts the rest of `STATUS.md` which names it the green Apple head |
| O8 | `47307231398` | cancelled | `TEST-MATRIX.md` 17,65 | "was in progress then / queued … still in progress" | explicit "then" hedge; now `cancelled` |
| O9 | `47304201551`, `47304271971` | success | `TEST-MATRIX.md` 19,62,70,355,357 | "had no conclusion / were still in progress at this refresh" | doc self-corrects to "completed success"; both are `success` |

All O3–O9 are explicitly time-qualified (`"at this refresh"`, `"at write time"`,
`"was … then"`), so they were accurate when written and are only stale now; they do
not violate the strict (b) green/success↔conclusion rule. Recommend refreshing or
removing those in-progress sentences to `conclusion` in the next CI-evidence pass
(consistent with the existing "M0-005 run-ID refresh" cadence).

## Counts

- Run ids extracted (occurrences / distinct): 965 / 101.
- (a) exists: **101/101**, 0 missing. Conclusions: 73 success, 21 failure, 7 cancelled.
- (b) green/success↔conclusion mismatches: **0**.
- (c) structural cited-commit ancestry pairs: **83 checked, 0 mismatches**.
- Strict mismatches total: **0**.
- Informational observations: **9** (1 CI-evidence run actually failed, 1 attempt-level
  red, 7 stale/in-progress status claims).

## Verification / reproduction

- Extraction: char-scan awk over the three files, standalone 11-digit decimal = run id.
- Run metadata cached under `/tmp/runids-audit/cache/<id>.json` (101 files, 0 errors).
- Cited commits joined by nearest backticked-7/8/40-hex token within a structural
  intervening pattern; ancestry via `git merge-base --is-ancestor` on a `git fetch`-ed
  main tree (all 56 headShas and all 240 cited commit tokens present locally).

STATUS: done
FILES: docs/research/status-runids-audit.md
CHECKS: `gh run view <101 ids> -R dbirks/smush --json ...` -> 101 resolved, 0 errors, 73 success/21 failure/7 cancelled; `git merge-base --is-ancestor <cited> <headSha>` over 83 structural pairs -> 0 failures; extractor occ=965 == `grep -oP '(?<![0-9A-Za-z])[0-9]{11}(?![0-9A-Za-z])' | wc -l` -> equal
NOTES: Audit is read-only; wrote only this file. (a) and (c) clean. (b) strict rule (green/success↔success) clean — apparent conflicts were bleed (fix/neighbor-run clauses) or accurate `build success/emulator failure` job-level text. Real drift is confined to 9 informational items (O1–O9): a `CI`-evidence run that failed (`47136995654`, THREAT-MODEL:114), an attempt-level red on a re-run success (`47315236912`), and 7 explicitly time-qualified now-stale "in progress/pending" claims — recommend refresh. Scope note: I audited the run↔**adjacent** cited commit; broader "commit covered by green head X"/"inside green heads" claims were only checked where that commit was the run's nearest cited token (all passed). No repo state changed; no git write commands run.
