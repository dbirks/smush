# Milestone review audit — is there an independent review per milestone, with Critical/High findings fixed?

Audit date: 2026-12-04. Read-only audit at `HEAD` = `c433f05` (`STATUS: fresh-clone make verify at 5c99acd passes all 18 steps`).
Method: read `SMUSH_IMPLEMENTATION_SPEC.md` §19 (milestone table, lines 579–592) and **all 22 files** in `docs/reviews/`;
extracted every "fixed / verdict in `<commit>`" claim for Critical and High findings; verified each one with
`git cat-file -e`, `git show --stat`, `git show --name-only`, `git log -S`, and `git merge-base --is-ancestor`; verified CI
claims with `gh run view <id> -R dbirks/smush --json status,conclusion,headSha,workflowName`.
No code, STATUS, THREAT-MODEL or ADR file was edited. Nothing was executed beyond read-only git/gh inspection; no
simulator, emulator or hardware result was observed or claimed here.

Short answer: **yes — every milestone M0–M9 has at least one review file, and every Critical and High finding has a
recorded disposition** (fixed in a commit that exists and touches the named area, or accepted with an ADR). However the
audit found **5 citation errors, 1 run↔commit pairing error, 1 CI-status citation that is only job-level true**, and a
substantial **staleness gap** between `docs/STATUS.md` / `docs/THREAT-MODEL.md` and the later re-reviews, plus a
**T-03 independence gap** (no review file records the reviewing model; several post-fix dispositions were written by the
commit that made the fix).

## 1. Milestone coverage

| Milestone (spec §19) | Review file(s) covering it | Reviewer / model as recorded | Critical + High finding ids | Net position |
|---|---|---|---|---|
| M0 risk spikes | `M0-review.md` (+ `M2-M0-rereview.md`, `rereview-4`, `rereview-8`) | no model in file; commit `bd9e596` tagged `(agy)` | `M0-001` H, `M0-002` H | M0-001 **fixed**; M0-002 **recorded open** (see §4/§5) |
| M1 Go control plane | `M1-core-review.md`, `M1-batch2-review.md` (+ `rereview-4`, `rereview-10`) | `M1-core-review.md:3` "Independent review worker (T-03)", commit `936ee81` `(agy/Gemini)`; batch-2 commit `e18744e` untagged | `M1-R-001` **C**, `M1-R-002..005` H, `M1-B2-001..005` H | all **fixed** (1 citation error, §3) |
| M2 protocol+build+preview | `M2-review.md`, `M0-review.md` (RR-001..007), `M2-M0-rereview.md` (+ `rereview-4/5/6/7/10`) | commits `5e4d5da`, `c98ee2c` untagged | `M2-001` H, `M2-002` H (+RR-001/002/003 H) | both **fixed** — M2-002 "within the host-environment trust boundary" (`rereview-6/7`) |
| M3 enrollment + watch slice | `M3-M5-M6-review.md`, `native-clients-review.md` (+ `rereview-4/8/11`) | `df28998` `(codex)`; `7b07825` untagged | `M3-001` H; `NATIVE-001/002/004/005` H | `M3-001`, `NATIVE-001/002/004/005` **fixed** |
| M4 persistence + recovery | `M4-M7-review.md` (+ `rereview-4/5/6/7/9/10`) | `2631f40` untagged | `M4-001..005` H | all **fixed** (1 citation error, §3) |
| M5 voice + outbox + jobs | `M3-M5-M6-review.md`, `native-clients-review.md`, `rereview-4` (J-01) | as above; `rereview-4` = `db03750 (agy)` | `M5-001/002` H, `J-01-001/002` H, `NATIVE-011/013` H | server side **fixed**; `NATIVE-011/013` **partial** |
| M6 iOS + Android clients | `M3-M5-M6-review.md` (contract only), `native-clients-review.md` (the substantive review), `rereview-11`, `rereview-12` | `rereview-11` `e58ed22 (agy)`, `rereview-12` `d4c173a (codex)` | `NATIVE-003` H, `NATIVE-010` H, `RR12-001/002` H | `RR12-001/002` **fixed**; `NATIVE-003/010` **recorded open/partial** |
| M7 backends + services | `M4-M7-review.md` (+ `rereview-4`, `M0-review.md` RR-007) | `2631f40` untagged | `M7-001` H, `M7-002` H | `M7-001` **fixed**; `M7-002` **accepted risk, ADR-0010** (code `ea7237a`) |
| M8 agent UX + admin | `M8-M9-review.md` (+ `rereview-8`, `rereview-10`) | `4188482` untagged | `M8-001`, `M8-002` H | both **fixed** in `379f573` |
| M9 hardening + release | `M8-M9-review.md`, `rereview-4..13`, `status-gap-audit.md`, `status-gap-audit-2.md` | mixed; `c4d2d0d (status-gap-audit-2)` untagged model | none — M9-001/002/003 are all Medium | no M9-owned C/H; release gates still hardware/CI-bound |

No milestone is unreviewed. M6 and M9 have **no milestone-scoped review of their own** — M6 is covered by the
native-clients review plus two Medium contract findings inside `M3-M5-M6-review.md`, and M9 by the combined
`M8-M9-review.md` plus the re-review series. M9's own acceptance line ("full CI matrix, independent reviews") is
therefore evidenced by the re-review chain rather than by an M9 review.

## 2. Critical + High findings ledger (disposition + evidence check)

Evidence-check legend: **OK** = commit exists and `git show --stat` touches the file(s) the finding names;
**PARTIAL** = commit exists and is on-topic but one cited file is not in it; **MISMATCH** = the claim does not hold.

| ID | Sev | Disposition of record | Cited fix / ADR | Evidence check |
|---|---|---|---|---|
| M1-R-001 | Critical | fixed | `d75deeb` | **PARTIAL** — touches `internal/auth/routes.go` ✓, not `web/src/App.tsx` (the CSRF-restore line it cites already existed since `04b9d27`, verified `git show d75deeb:web/src/App.tsx`) |
| M0-001 | High | fixed | `9bceb50`,`187d18c`,`26befec` | **PARTIAL** — `9bceb50` (adds `driver.go` **and** `guest.go`) and `187d18c` (`engine.go`) ✓; `26befec` touches only `internal/backend/wasm/driver_test.go`, so the cited `guest.go` does not come from it. ADR-0002 exists ✓ |
| M0-002 | High | open (partial) | `0dce2da`,`8fe5f19`,`9329315`,`2149ca7` | `0dce2da` ✓ (`Engine.swift` + `EngineTests.swift`, msg cites M0-002), `8fe5f19` ✓ (watchOS CI scope), `2149ca7` touches Apple UI/renderer (AC-24), **`9329315` is unrelated noise** — it adds the A2UI fixture + UI tests, no interrupt/OOM evidence. CI `47134743359` = `success` @ `0dce2da` ✓; `47136995654` = `failure` (the review says so) |
| M1-R-002 | High | fixed | `663179a`,`24e0392` | OK (`providers/routes.go`, `api/wire.go`) |
| M1-R-003 | High | fixed (RR-001, parse-error caveat) | `35cafb0` | OK (`build/containment.go`, `policy.go`) |
| M1-R-004 | High | fixed | `08f01ac` | OK (`frame.ts` + `embed.go`); HEAD spot-check: 7× `expectedParentOrigin`, `frame-ancestors` present |
| M1-R-005 | High | fixed (RR-002) | `35cafb0`,`d3307b7` | OK (`build/identity.go`, `build/frozen.go`) |
| M1-B2-001 | High | fixed | `393138c` | OK (`jobs/worker.go`) |
| M1-B2-002 | High | fixed | `393138c`,`6fac274` → final `97e14b0` | OK (`jobs/claim.go`, `jobs/queue.go`) |
| M1-B2-003 | High | fixed | `a0e903a` | OK (`preview/preview.go`, `auth/session.go`) |
| M1-B2-004 / 005 | High | fixed | `b38cf69` | OK (`vault/masterkey.go`) |
| M2-001 | High | fixed (RR-001) | `35cafb0` | OK (`containment.go`, `policy.go`, `bundle.go`) |
| M2-002 | High | fixed within the host-environment trust boundary | `35cafb0`,`c4e5009`,`d3307b7`,`feb716d`,`c321056`,`b325d68`,`296b16b`; ADR-0009 (amended) | OK — every cited commit exists and touches `internal/build/*`; `b325d68` ⊆ `rereview-6` (`74322b1`), `296b16b` ⊆ `rereview-7` (`2e5613c`), so the verdict really does postdate the code. **`THREAT-MODEL.md:78` still says "open (partial …)" — the register was never updated** |
| M3-001 | High | fixed | `24c34c5` | OK (`devices/routes.go`, `devices/ratelimit.go`, msg cites M3-001..004) |
| M4-001 / 002 / 003 | High | fixed | `1c6681a` | OK (`snapshots/routes.go`, `crypto.go`); HEAD spot-check: encrypt-by-default = `!req.Plaintext` |
| M4-004 | High | fixed | `24e0392` | OK (`releases/generations.go`) |
| M4-005 | High | fixed | `24e0392`,`2c8970c` | **PARTIAL** — `24e0392` wires `api/wire.go` ✓; `2c8970c` touches `releases/deploy*.go` + a test only, not the `internal/api/wire.go:163-164` line cited |
| M5-001 | High | fixed | `97e14b0`,`323d096` | OK (`idempotency/idempotency.go`; `323d096` msg cites RR5-001/RR5-004) |
| M5-002 | High | fixed | `97e14b0` | OK (`jobs/queue.go`) |
| M7-001 | High | fixed | `ea7237a`,`24e0392` | OK; HEAD spot-check `connections/routes.go:112` calls `Authorizer.Authorize(..., "connections.request", 1)` |
| M7-002 | High | accepted risk | ADR-0010 (`2288435`) + code `ea7237a` | **PARTIAL** — `ea7237a` touches `connections/broker.go` ✓ but not `docs/DECISIONS.md`; ADR-0010 landed separately in `2288435` |
| M8-001 | High | fixed (RR-005) | `379f573` | OK (`cli/client.go` `checkServerURL` present at HEAD) |
| M8-002 | High | fixed (RR-006) | `379f573` | OK (`cli/cmd_preview.go` stdin pipe, `scripts/preview-driver.mjs`, `scripts/verify.sh`) |
| NATIVE-001 | High | fixed | `a85380c`,`0dce2da`,`e085def` | OK |
| NATIVE-002 | High | fixed (simulator/unit scope) | `d27bba5`,`6cc8d1e`,`b9f5caf`; verdict in `rereview-8` | OK on commits (`b9f5caf` adds `scripts/livetls`, `LiveTLSTests.swift`, workflow wiring; ⊆ green run head `09d0fa5`) — **but the run `rereview-8` cites as its verdict evidence, `47250823665`, has overall conclusion `failure`** (`gh run view`); the LiveTLSTests job passed inside a red workflow run. Residual first-contact TOFU is documented in `THREAT-MODEL.md` |
| NATIVE-003 | High | open (partial) | `bf58e2e`,`ae7b5a9`,`f4b69a2`,`f77fd57`,`0fc616c`,`98c37ef` | OK on commits. The stated remaining gate ("green `android.yml` ≥ `f77fd57`") is now satisfied: `f77fd57`,`0fc616c`,`d31b665`,`8246bd7` are all ancestors of `529ac6f`, head of green `android.yml` run `47307231435` — the register entry is stale |
| NATIVE-004 | High | fixed | `fa4c128` | OK (`ReleaseCache.swift`) |
| NATIVE-005 | High | fixed | `45c2c0c`,`12417c9`; verdict in `rereview-8` | OK |
| NATIVE-010 | High | partial | `8e40ebe`,`c79d4b4`,`8246bd7`,`e085def` | OK on commits (`8246bd7` ⊆ green `47307231435`); cross-stack assertion still tracked as `RR11-004` |
| NATIVE-011 | High | partial | `b9f5caf`,`bccfb96`,`35f0c28` | OK (`bccfb96` ⊆ green `47309707868` @ `09d0fa5`) |
| NATIVE-013 | High | partial | `d31b665`,`8246bd7`,`bec1c72` | OK |
| J-01-001 | High | fixed | `97e14b0` | OK |
| J-01-002 | High | fixed | `276a0cb` | OK (`jobs/routes.go`, msg cites J-01-002/003) |
| RR5-001 | High | fixed | `323d096` | OK |
| RR5-002 | High | fixed + ADR | `62b2714`; ADR-0024 supersedes ADR-0021 (same commit) | OK — migration `007_grant_revocations.sql`, `configrestore.go` and `docs/DECISIONS.md` are all in that commit |
| RR7-001 | High | fixed | `52f7bef`,`3d9f074`; ADR-0020 (`d7337d0`) | OK — both commits are ancestors of the green Apple head `09d0fa5` |
| RR12-001 | High | fixed | `6c0905d` | OK (`core/ServerCapabilityClient.kt`; ⊆ green `47307231435` @ `529ac6f`) |
| RR12-002 | High | fixed | `6c0905d` (Android), `f960e9c` (Apple) | OK (`f960e9c` ⊆ green `47309707868` @ `09d0fa5`) |

## 3. Citation errors found (MISMATCH / PARTIAL list)

1. `rereview-4` M0-001 → `26befec` cited for `internal/backend/wasm/guest.go`; that commit changes only
   `internal/backend/wasm/driver_test.go` (`guest.go` was added by `9bceb50`). Verdict unaffected.
2. `rereview-4` M1-R-001 (the only Critical) → `d75deeb` cited with `web/src/App.tsx:90`; the commit never touches `web/`.
   The web half predates the finding in `04b9d27`. Verdict is still correct at HEAD (verified in the tree).
3. `rereview-4` M4-005 → `2c8970c` cited with `internal/api/wire.go:163-164`; that file came from `24e0392`.
4. `M2-M0-rereview`/`rereview-4` M0-002 → `9329315` listed among the fix commits but it is the AC-24 A2UI fixture commit.
5. `THREAT-MODEL.md:52` M0-004 → `e4bec6d` cited for license-audit coverage; it only adds the security-workflow source
   fetch (`scripts/license-audit.mjs` came from `7428929`).
6. `native-clients-review.md` re-review section: "Android emulator run `47089903279` green (`a7c5d05` …)". The run is
   green but its head is `f980bef` (05:50), 12 minutes *before* `a7c5d05` (06:02), and `a7c5d05` is not an ancestor of
   the run head — the run does not cover the commit it is said to evidence.
7. `rereview-8` records NATIVE-002 as Fixed on the strength of run `47250823665`, whose workflow conclusion is
   `failure` (`e5ff576`); only the LiveTLSTests job passed inside it. `rereview-8` shows the job log, so this is a
   presentation gap, not a fabrication — but the "green run" reading is wrong.

## 4. Milestones with no review / with no review of their own

* **No milestone lacks a review.** M0–M9 are all covered by at least one file in `docs/reviews/`.
* M6 (iOS/Android clients) and M9 (hardening/release) have **no milestone-titled review**; they are carried by
  `native-clients-review.md` / `rereview-11/12` and `M8-M9-review.md` + the re-review chain respectively.
* M3, M5, M6 share one review file (`M3-M5-M6-review.md`) and M4+M7, M8+M9 likewise; the M6 slice of that file is only
  two Medium wire-schema findings.

## 5. Critical/High findings without a closed fix or an ADR

Open (no closure verdict):

| ID | Milestone | State at `HEAD` | What is actually left |
|---|---|---|---|
| `M0-002` | M0 | `THREAT-MODEL.md:50` "open (partial)"; fix commits exist and verify | Its own stated gate — one green `apple-simulator.yml` ≥ `2149ca7` — is now satisfied by run `47309707868` (success @ `09d0fa5`, which contains `2149ca7`, `0dce2da`, `8fe5f19`, `b9f5caf`, `bccfb96`, `477a525`, `3d9f074`). Only the owner physical-Watch step (`RELEASE-CHECKLIST.md` §1–2) remains, so the row is hardware-blocked, not code-open. Nobody has recorded that closure. |
| `NATIVE-003` | M6 | `THREAT-MODEL.md:113` "open (partial)" | Cited gates (green `android.yml` ≥ `f77fd57`, crash/fault-injection across sync boundaries) are now covered by `0fc616c`/`98c37ef`/`bec1c72`/`8246bd7`, all ancestors of green `47307231435` @ `529ac6f`; `rereview-11` assesses it as addressed. Register is stale, not the code. |
| `NATIVE-010` | M6/M5 | partial | `RR11-004`: `RealServerReplayTests`/`RealServerReplayTest` still only replay `jobs.submit`. |
| `NATIVE-011` | M5 | partial | Real-server replay landed (`bccfb96`, in green `47309707868`); the register text predates it. |
| `NATIVE-013` | M5 | partial | Disk-full/kill/replay commits verify; remaining instrumented disk-full + power-loss assertions tracked as `RR11-004`-adjacent. |

Accepted with an ADR (not a code fix): **`M7-002`** (ADR-0010, secret reflection), **`RR12-005`** (navigation v1 contract,
recorded inside ADR-0028 `docs/DECISIONS.md:576–603`), **`RR12-007`** (contract change — `voice.transcribe` is
`"offline": "unavailable"` in `protocol/capabilities/voice.json:188`), **`M2-002`** (host-environment trust boundary,
ADR-0009 amendment + `rereview-6/7` verdict).

No Critical or High finding is *unowned*: 1 Critical + 40 Highs were raised, 35 are fixed or accepted with an ADR,
5 remain recorded open/partial (4 native-client findings plus M0's physical-watch gate).

## 6. Register drift that undermines the audit trail (T-03 / SEC-04)

* `docs/THREAT-MODEL.md` findings register stops at `RR9`; **RR10-001..004, RR11-001..004, RR12-001..008 and
  RR13-001..007 appear nowhere in the register table** (only in prose risk rows). `status-gap-audit-2.md` already flagged
  the same for RR7 and it has not been fixed.
* Register entries still marked `open` that later evidence closes: `M2-002` (verdict in `rereview-6/7`), `M9-003`
  (checklist rewritten in `379f573`, `RELEASE-CHECKLIST.md:263` documents `public_url` in `server.toml`), `M8-003`
  (`8a81f3b` + `4a90bf2`, wired as the `agent-workflow` CI job), `M1-B2-007` (`10a98f6`), `RR9-001` (`89534f9`).
* `docs/STATUS.md` still carries "pending re-review" clauses that the reviews have since delivered:
  `M3-002/003/004` (rows M3/P-05/AC-03 — `rereview-8` verdicted; caveat: `a73a512` (2026-12-04 01:43, after `rereview-8`)
  re-worked M3-002/003 again — it is inside the green heads `51d1d8c`/`09d0fa5`/`327cbb0`, so CI covers it, but **no
  review has ever covered it**), `M8-004` / `379f573`
  (rows M8/P-15 — `rereview-8` + `rereview-10`), `M0-004` / `f8b77fc` (rows M0/P-02 — `rereview-8`),
  `M2-002` / `b325d68` (rows M2/P-16 — `rereview-6/7`), `M4-007`/`M4-008`/`RR5-001`/`RR5-004` (rows M4/M5/M7/P-13 —
  `rereview-6/7/10`), `RR5-002` (marked "closed pending re-review" although `62b2714` ⊆ `09d0fa5` ⊆ green `47309707868`).
* **Independence is not auditable from the repo.** No review file names the reviewing model; attribution exists only as
  commit-message worker tags (`(agy/Gemini)`, `(codex)`, `(flash)`), and every commit in the history has the same single
  git author. Five early review commits (`5e4d5da`, `e18744e`, `7b07825`, `2631f40`, `4188482`) carry no worker/model tag at all.
  Worse, the post-fix **dispositions for RR12 and RR13 were committed by the fixing commits themselves**
  (`f960e9c` writes its own rereview-12 dispositions; `18d23b9`/`09d0fa5`/`2aa42e3` write the rereview-13 disposition
  rows). Those are self-verdicts, which T-03 requires to be labelled as such ("no independent reviewer available →
  separate self-review labeled as such") — they are not labelled.

## 7. Verdict

1. Independent review coverage exists for **all ten milestones**; there is no unreviewed milestone.
2. Every Critical (1: `M1-R-001`) and every High (40 across `M0-review`, `M1-core-review`, `M1-batch2-review`,
   `M2-review`, `M3-M5-M6-review`, `M4-M7-review`, `M8-M9-review`, `native-clients-review` +re-review, and the
   `rereview-4/5/7/12` new findings) has a disposition, and 35 of 40 are closed by commits that **exist and touch
   the named files** — with the 7 citation errors in §3, none of which changes a verdict. (`rereview-5` re-grades
   `J-01-003` from Caveat to High; counting it makes 41 raised / 36 closed, and it is fixed in `276a0cb`.)
3. The 5 still-open Highs (M0-002, NATIVE-003, NATIVE-010/011/013) have fix commits but no closure verdict; two of them
   (M0-002, NATIVE-003) are stale register entries whose stated gates are demonstrably satisfied by CI runs
   `47309707868` and `47307231435`.
4. The weakest link is not review coverage but **bookkeeping**: `docs/STATUS.md` and the `docs/THREAT-MODEL.md` register
   lag rereview-8..13, RR10..RR13 findings are absent from the SEC-04 register, and dispositions written by fixing
   commits are not labelled as self-review. Recommended remediation: rebuild the register from `rereview-8..13`, mark the
   self-dispositioned rows, and record one independent verdict for `a73a512` (M3-002/003 re-work: green in CI, never reviewed).
