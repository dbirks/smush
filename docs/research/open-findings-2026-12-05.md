# Open findings sweep — every review finding that is not closed (2026-12-05)

Read-only sweep at local `HEAD` = `d609369` (working tree carries other workers' uncommitted edits —
`HostRepository.kt`, `SyncService.swift`, `ci-emulator-test.sh`, the new `AckConflictDisposition*` files — which
per the project rule are **not** counted as fixes here). Goal criterion under evidence: "an independent review of
each milestone has been recorded with its critical/high findings fixed."

Sources read: `docs/THREAT-MODEL.md` §Findings register (the findings register; current through the tenth/eleventh
docs-refresh passes at `cc9e1c1`), `docs/reviews/INDEX.md` (per-file provenance + disposition index),
`docs/reviews/milestone-review-audit.md` (M0–M9 coverage + C/H ledger), all 26 review files and the re-review
chain 4→39, `docs/reviews/mediums-rereview-2026-12-05.md` (`e0e7a28`, ten open Mediums re-verified at `9bf55d0`),
`docs/DECISIONS.md` (ADR-0009 `:42`, ADR-0010 `:66`, ADR-0028 `:621`, ADR-0030 `:680`, ADR-0031 `:697`,
ADR-0032 `:733`), `docs/RELEASE-CHECKLIST.md` §6 (`:1301`) / §7 (`:1386`). Every short SHA cited below was
existence-checked with `git cat-file -e <sha>^{commit}` — all exist at HEAD.

## (a) Milestone → independent review

From `docs/reviews/milestone-review-audit.md` §1 (audited at `c433f05`, method: read all review files, verify each
fix claim against git/CI), extended with the later chain (rereviews 14→39, the qjs switch reviews,
`mediums-rereview-2026-12-05`). Reviewer kind/model per `docs/reviews/INDEX.md`.

| Milestone | Independent review(s) · adding commit | Critical/High findings | Net position at HEAD |
|---|---|---|---|
| M0 risk spikes | `M0-review.md` (`bd9e596`, agy); `M2-M0-rereview.md` (`1b5b519`); rereview-4/-8/-14 | M0-001 H, M0-002 H | M0-001 **Fixed** `9bceb50`/`187d18c` (rereview-4 `db03750`). M0-002 **CLOSED-HARDWARE** (rereview-14 `4313f75`); physical-device half owner-gated (RELEASE-CHECKLIST §2) |
| M1 Go control plane | `M1-core-review.md` (`936ee81`), `M1-batch2-review.md` (`e18744e`); rereview-4/-5/-10/-17 | M1-R-001 **Critical**, M1-R-002..005 H, M1-B2-001..005 H | all **Fixed** and independently confirmed (rereview-4 table; rereview-5 `67f42da`) |
| M2 protocol+build+preview | `M2-review.md` (`5e4d5da`); rereview-4/6/7/10 | M2-001 H, M2-002 H | both **Fixed**; M2-002 closed within the host-environment trust boundary (rereview-6 `74322b1`, ADR-0009 as amended) |
| M3 enrollment + watch slice | `M3-M5-M6-review.md` (`df28998`), `native-clients-review.md` (`7b07825`); rereview-14/-17 | M3-001 H | **Fixed** `24c34c5` (rereview-4); the escalated pairing-flood High RR14-001 **Closed** (rereview-17 `62bbf83`, ADR-0030) |
| M4 persistence + recovery | `M4-M7-review.md` (`2631f40`); rereview-4/-5 | M4-001..005 H | all **Fixed** `1c6681a`/`24e0392`/`2c8970c` (rereview-4/-5) |
| M5 voice + outbox + jobs | `M3-M5-M6-review.md`, `native-clients-review.md`, `rereview-4.md` (J-01) | M5-001/002 H, J-01-001/002 H, NATIVE-011/013 H | server side **Fixed**; NATIVE-011 **Closed** (CI delivered, rereview-17); NATIVE-013 **Partial — owner hardware half** (§(b)) |
| M6 iOS + Android clients | `native-clients-review.md` (+append `c98ee2c`, `0377215`); rereview-11/-12/-14/-16; `mediums-rereview` | NATIVE-001..005, 010, 011 H | **Fixed/Closed** across rereview-4/5/8/14/15/16/17, CI delivered. No M6-scoped review of its own — covered by the native-clients review (audit §1 flags this) |
| M7 backends + services | `M4-M7-review.md`, `M0-review.md` (RR-007) | M7-001 H, M7-002 H | M7-001 **Fixed** `ea7237a`; M7-002 **CLOSED as High** (actionable scrub `ea7237a` + `d568d12`, independently verified by `docs/reviews/rereview-48.md` `cb8867c`); residual **accepted Medium** per ADR-0010 as amended — rereview-47 §B2 re-graded the accepted class Medium and found the actionable scrub bypassable (`RR47-001`, High), and rereview-48 CLOSED RR47-001 and agreed Medium as a second independent reviewer |
| M8 agent UX + admin | `M8-M9-review.md` (`4188482`); rereview-8/-10/-14 | M8-001/002 H | both **Fixed** `379f573` (rereview-8 `4c390aa`, re-confirmed rereview-10) |
| M9 hardening + release | `M8-M9-review.md`, status-gap audits, rereview chain 4→39 | none owned (M9-001..003 Medium) | M9-001 **CLOSED** (`mediums-rereview`, probe); M9-002/003 **Fixed** `379f573`. No M9-scoped review of its own — evidenced by the re-review chain (audit §1 flags this) |

**No milestone M0–M9 lacks an independent review.** M6 and M9 have no milestone-scoped review file of their own
(covered by `native-clients-review.md` and `M8-M9-review.md` + the chain respectively). Post-milestone independent
re-review continues: rereview-36/-37 (0 C/H each), rereview-38 (`5c4d650`, 0 C/H/M), rereview-39 (`29df88f`,
0 C/H), and the later heads `46dc4d7`/`78cf417`/`d609369` have **no rereview yet** (chain owes rereview-40).

Independence caveat carried by design (audit §5, INDEX Independence section): model identity is only reliably
recorded for Codex banners; several dispositions were fixer self-verdicts (⚠ rows in INDEX) and T-03 treats a
`fixed` status as a code change, not closed acceptance. The ⚠ dispositions were re-judged independently by
`docs/reviews/independent-dispositions-2026-12-04.md` (`af91683`) — 18 of 20 rows confirmed CLOSED.

## (b) Findings not CLOSED / not ACCEPTED-RISK at HEAD

States: CLOSED = fixed + independent verdict; OPEN; PARTIAL; ACCEPTED-RISK (ADR cited). `fixed, re-review owed` =
code landed (worker or orchestrator verdict only). All `git cat-file -t` checks passed for the cited SHAs.

### Critical / High

Every one of the 1 Critical and all Highs carries a CLOSED or ACCEPTED-RISK verdict **except** the two
owner-hardware gates below; none is an open code defect. The post-sweep rows added here (`RR47-001` High and `RR47-002` Medium, from
rereview-47) were landed fixes awaiting their own independent verdict when this sweep was written; both are now
**CLOSED by `docs/reviews/rereview-48.md`** (`cb8867c`), so the sweep's 0-Critical/High-open conclusion stands.

| ID | Severity | Source review | State | Evidence at HEAD | Suggested owner |
|---|---|---|---|---|---|
| M0-002 | High | M0-review | PARTIAL — CLOSED-HARDWARE; physical half owner-gated | rereview-14 (`4313f75`) verdict CLOSED-HARDWARE: simulator/CI gates met (`0dce2da`, `8fe5f19`); no physical Watch/iPhone result claimed anywhere; owner procedure RELEASE-CHECKLIST §2 (`docs/RELEASE-CHECKLIST.md:670+`) exists at HEAD | release owner (hardware) |
| NATIVE-013 | High | native-clients-review | PARTIAL — power-loss half owner-gated | code half verified fixed at HEAD: real child-process restart in `scripts/testserver/main.go:3-6,197-202` (`fd46fcb`), CI delivered (Linux `47342422859`, Android `47342286230`); successors RR16-001/RR17-001/RR18-001/RR19-001 all CLOSED (rereview-17/-19/-20); power-loss evidence is owner procedure RELEASE-CHECKLIST §6 `:1301` / §7 `:1386` — present at HEAD, no result claimed | release owner (hardware) |
| RR47-001 | High | rereview-47 (`docs/reviews/rereview-47.md`, post-sweep) | **CLOSED by rereview-48** (`cb8867c`) — fix `d568d12` independently verified (identity pin + pre-read encoding refusal, all `Broker.Do` return paths audited, 6 new tests, `connections -race` and `api` green); residuals re-filed as Info `RR48-001`/`RR48-002`; the sweep's Critical/High open count in §(c) is the `d609369`-time state and is not amended | the connections broker scrubbed response bodies before decompression (`DisableCompression: true` at `internal/connections/dialer.go:250`, no `Content-Encoding` check in `internal/connections/broker.go`), so an always-compressing honest upstream defeated the M7-002 scrub without any deliberate transformation of the secret (outside ADR-0010); fix pins `Accept-Encoding: identity` and refuses content-encoded / non-chunked transfer-encoded responses before reading a byte, with gzip negative-control tests; local `connections -race` + `api` green, no CI run at that head | next rereview worker |

Closed-with-caveat Highs worth naming (recorded, not open): M7-002 **CLOSED as High** with its residual accepted
**Medium** under ADR-0010 as amended (the actionable scrub half closed by `d568d12`, independently verified by
rereview-48, which re-graded the accepted class Medium as second reviewer);
`api-error-leaks` (register row, no RR id) **CLOSED as High by rereview-47**, and the
Medium job-error-text residual `RR47-002` it left is **CLOSED by rereview-48**; M2-002 closed within
the amended ADR-0009 trust boundary; RR26-001/002, RR27-001/002 closed by rereview-28 **for supported servers**
(older servers unsupported per the ADR-0032 amendment); RR28-001 closed by rereview-32; RR29-001 closed by
rereview-30 (source + local ICU repro; Apple green CI at that head still owed then — later Apple lanes green);
QJS-SW-01/02/03/10 + QJS-01..04 closed by the two independent re-reviews (`2b9e0ae`, `8cf4332`) and the patch-04
rebuild `0442e08` — at HEAD `fixtures/engine-versions.json` reads 0.18.0/0.18.0/0.18.0 with no accepted drift.
The unnumbered Apple fail-closed residual rereview-29 left under RR26-002 is **fixed at HEAD**: `32d3f92` makes
Apple return `.unsupportedServer` (ack retained, backoff, no install) for a missing/unrecognised
`error.details.currentStatus` (`SyncService.swift` committed at HEAD, `ackConflictDisposition` +
`AckConflictUnsupportedServerError`).

**Count of Critical/High open (not CLOSED/ACCEPTED-RISK): 0.** Two Highs retain by-design owner-hardware evidence
gates (M0-002 physical device, NATIVE-013 power loss); per `docs/THREAT-MODEL.md` only *open* C/H block SEC-04,
and the hardware/CI release gates live in `docs/RELEASE-CHECKLIST.md` independently of this sweep.

### Medium

| ID | Severity | Source review | State | Evidence at HEAD | Suggested owner |
|---|---|---|---|---|---|
| M0-005 | Medium | M0-review | OPEN per register (substance superseded — register row stale) | register row still reads `open (partial ce6ae95)`; the named staleness is gone: `df689cb` reconciled STATUS AC/P rows, `ce8eb38`/`46dc4d7` refresh gates, CI run-ID pattern row in RELEASE-CHECKLIST | register owner (fold row to CLOSED on next rereview) |
| RR10-001 | Medium | rereview-10 | fixed `d993086`, **independent re-check owed** | fix in HEAD; not in rereview-11/14/-15/-17 scopes, not in the 20 rows of `independent-dispositions` (`af91683`) | next rereview worker |
| RR10-003 | Medium | rereview-10 | fixed `063e350`, **independent re-check owed** | same — no later independent verdict found by grep across `docs/` | next rereview worker |
| RR26-004 | Medium | rereview-26 | ACCEPTED-RISK (ADR-0038, `369998d`; amended RR45-006) | `6cb9183` accepted-but-unsettled item neither counts nor fails (Apple `Outbox.swift`); documented residuals: requeue-write failure keeps `sending` state; an accepted item keeps its attempt count, so a later transient failure can still exhaust attempts and mark it `failed` (ADR-0038 as amended, accepted Medium-class residual with owner visibility); replay after the 24-h receipt window can duplicate an upstream effect | Apple host owner |
| QJS-PV-02 | Medium | qjs-preview-switch-review | ACCEPTED-RISK (ADR-0038, `369998d`; amended RR45-006) | `874325a`: try/finally free + 12× OOM dispose regression test green; the assert-enabled wasm is kept as built — ADR-0038 records that a `-DNDEBUG` rebuild would remove detection, not the leak, so the rebuild is no longer owed | preview-engine build owner |
| RR39-001 | Medium | rereview-39 | **OPEN** | Android leg of the shared db vectors still runs the JVM mirror (`DbValueVectorsTest.kt`), not `AppCollectionsSqlite`; no instrumented vector runner in `app/src/androidTest` at HEAD | Android client owner |
| RR39-002 | Medium | rereview-39 | **OPEN** | Apple `prefix` guard still accepts only `.string`/`.datetime` (`AppCollections.swift:1093` at HEAD) → `prefix` over a `json` field matches on the other three hosts, never on Apple | Apple host owner |
| RR39-003 | Medium | rereview-39 | **OPEN** | TS hosts still compare json ordering numerically (`providers/db.ts:398-430`, `testing/src/db.ts:142-193` at HEAD) vs canonical TEXT on both SQLite ports | TS/protocol owner |
| RR47-002 | Medium | rereview-47 (`docs/reviews/rereview-47.md`, post-sweep) | **CLOSED by rereview-48** (`cb8867c`) — fix `ab1694b` independently verified (masked on write *and* on read, so legacy rows are covered; four job routes only; no other error surface; 4 new tests, `jobs -race` green); not counted in the `6` above, which is the `d609369`-time state | `toProblem` persisted `INTERNAL` with `err.Error()` verbatim and `GET /apps/{id}/jobs[/{id}]` served it inside a 200 `JobView`, bypassing the blanket mask the *API error surfaces* register row asserted; fix persists only `"internal error"` (original logged at ERROR) and masks pre-fix rows at serve time; local `jobs -race` + vet + gofmt green, no CI run at that head | next rereview worker |

Mediums closed at/just before HEAD pending their own re-review verdict (not counted open, listed for
completeness): NATIVE-006/007/008/009/012, M0-003, M9-001, RR19-002 — all CLOSED with file:line + green-lane
evidence by `mediums-rereview-2026-12-05.md` (`e0e7a28`). NATIVE-014 and NATIVE-015 (re-graded Low by that
review) had their residuals fixed at HEAD by `231ba25` (off-main-thread `Image` via `ReleaseCache.verifiedAsset`
(`core/ReleaseCache.kt:214`); `ci-emulator-test.sh:112-119` fails the job on a missing screenshot; upload
`if-no-files-found: error`, `android.yml:160`), with `90c6639`/`7b5d5f9` repairing the new instrumented test —
Android `47510902574` concluded **success** at `78cf417`; independent closure owed. ACCEPTED-RISK Mediums (not
open): RR12-005 (ADR-0028), RR26-003 (ADR-0032), RR22-002/003, RR23-002/003, RR24-002/003/004 (ADR-0031).
RR9-003/RR11-002 are CLOSED by `independent-dispositions` with a documented realpath-fallback residual.

### Low / Info (summary, not individually dispositioned above)

Open at HEAD: **RR35-003** (Low, process — repair `aacd9c7` + brief rule landed `61bfad6`, the pre-push CI guard
is still owed); **RR38-006** (Info — preview still dispatches `ai.models`, documented asymmetry); **RR39-004 /
-005 / -006** (Low, db depth/precedence/transaction vectors); **RR39-007 / -008 / -010** (Info — RR39-010's fix
exists only as an uncommitted working-tree edit); **RR36-010(b)** watchOS `-retry-tests-on-failure` removal
explicitly deferred (`docs/research/watchos-livetls-flake.md`); **QJS-PV-03, QJS-PV-08** (Low, documented
consequence-free); RR16-002 is an accepted tradeoff (Low). Fixed at HEAD, verdict owed: **RR31-001..008**
(`5b6dc33`). Not dispositioned by any later review: the W1..W7 / R1..R9 / N1..N4 notes of
`swift-compile-review-2026-12-04.md` (verdict = Apple CI lanes; the lanes have since run green at `47510902738`).
Closed chains needing no action: RR17→RR29 (all independently closed 17→30), RR32..RR37 all closed
(`c513275`, `16ee9be`, `8d0ed54`, `3eed225`, `5c4d650`, `29df88f`), RR38-001..005/007 verified closed by
rereview-39 (`29df88f`), RR38-007 superseded by the ADR-0037 convergence (`e973712`, `fa9c8ad`, `9bf55d0`,
`ce8eb38`).

## (c) Counts and conclusion

- **Critical/High open (not CLOSED/ACCEPTED-RISK): 0.** (Plus 2 Highs whose remaining half is an owner-run
  hardware procedure by design: M0-002, NATIVE-013; and a set of C/H closed under explicit ADR policy:
  ADR-0009/0010/0030/0031/0032.) **Post-sweep addition (this file's counts above are the `d609369`-time state and
  are unchanged):** `RR47-001` (High, rereview-47) and `RR47-002` (Medium, rereview-47) were **fixed at `d568d12`/`ab1694b`
  with independent closure owed**; `docs/reviews/rereview-48.md` (`cb8867c`, flash, wrote none of the code under review)
  **CLOSED both**, so no independent closure is outstanding on that pair — leaving only `RR48-001`/`RR48-002` (Info) and the
  ADR-0010 accepted Medium.
- **Medium open/partial: 6** (M0-005 register-stale, RR10-001, RR10-003, RR39-001/002/003; RR26-004 and QJS-PV-02 moved to ACCEPTED-RISK by ADR-0038, amended RR45-006);
  2 more (NATIVE-014/015, re-graded Low) fixed at HEAD pending independent closure. Post-sweep, `RR47-002` (Medium,
  rereview-47) joined that pending-closure set and has since been **CLOSED by rereview-48**.
- **Milestones without a recorded independent review: 0** of M0–M9 (M6/M9 via combined reviews; flagged by
  `milestone-review-audit.md` §1).
- Latest independent verdicts: `rereview-48` (`cb8867c`, over `d568d12`) and `milestone-review-audit-3` (over `9d0f67b`)
  — rereview-48 **CLOSED** `RR47-001` (High) and `RR47-002` (Medium) with no new Critical/High, and audit-3's verdict is
  **PASS: 0 open / 0 accepted Critical/High**, the only two not-CLOSED Highs being the owner-hardware evidence remainders
  `M0-002` (`docs/RELEASE-CHECKLIST.md` §1–2) and `NATIVE-013` (§6 Android / §7 Apple). The earlier reading recorded here
  (heads after `29df88f` unre-reviewed, `rereview-40` owed) is superseded: `rereview-40` (`57a5047`), `41` (`272c075`),
  `42` (`36d75e0`), `43` (`7192220`), `44` (`a3225fe`), `45` (`57da554`), `46` (`95298a1`), `47` (`c20dc01`) and `48`
  (`cb8867c`) have all landed, each reporting **0 Critical/High** except `rereview-47`, whose one High (`RR47-001`)
  `rereview-48` closed.

## Verification method notes

- `mediums-rereview-2026-12-05.md` (`e0e7a28`, reviewer `(flash)`, HEAD `9bf55d0`) is the independent re-verification
  the register cites for the ten then-open Mediums; its verdicts are reflected above.
- All 63 distinct short SHAs cited in this file (drawn from a ~160-SHA batch covering the register and INDEX
  citations) were checked with `git cat-file -e <sha>^{commit}` — none missing (existence only; ancestry of the
  fix commits was spot-checked via `git log` for the key ones: `231ba25`,
  `32d3f92`, `1f153fc`, `79adb53`, `5b6dc33`, `29df88f`, `5c4d650` — all ancestors of HEAD).
- CI facts read 2026-12-05 via `gh run list --branch main -L 8`: Security green and Apple core/Android green at
  `78cf417`; Linux core and Apple Simulator had not concluded at read time.
- Uncommitted working-tree changes (Apple RR39-009 disposition hardening, Android `AckConflictDisposition` port,
  emulator failure-name reporting) were explicitly **excluded** from closure evidence; only `32d3f92`'s committed
  fail-closed is credited.
- No source file, register, or git state was modified by this sweep; this file is the only artifact created.
