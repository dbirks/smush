# Apple Simulator CI: where the time goes, and how to cut it without losing coverage — research 2026-12

Worker `research-apple-ci-speed`. Read-only research: **the workflow was not edited**; this doc is the only
file this worker created. Measurements below are from live runs of `.github/workflows/apple-simulator.yml`
(workflow "Apple Simulator CI", repo `dbirks/smush`) on 2026-12-04 (UTC), taken with:

```
gh run list -w "Apple Simulator CI" -L 15 --json databaseId,conclusion,createdAt,updatedAt
gh api repos/dbirks/smush/actions/runs/<id>/jobs          # per-step started_at / completed_at
gh run view --log <id>                                    # build-vs-test split inside xcodebuild steps
```

Queue time = `jobs[0].started_at − run.createdAt`; run time = `completed_at − started_at` of the single job.

## TL;DR

* A healthy run takes **41–56 min of job time**; the "60–120 min" people feel is **queue time on top**: the
  concurrency group serialises everything, and the two most recent green runs waited **30–38 min in queue**
  (push→green was 71 and 81 min end to end).
* Four steps are **73 % of job time**: process-kill (6.5–11.2), WatchUITests (8.6–10.2), Release build
  (8.4–9.9), PhoneUITests (5.8–9.2). Failures in the core suite already surface at ~8 min.
* Biggest single lever: **split the one job into 3 parallel jobs** (iOS / watchOS / Release+static) →
  wall time ≈ 22–26 min, queue drains ~2× faster. Costs ~+15 runner-min per run; fits the macOS
  concurrency limit (5 on Free/Pro/Team).
* Second lever, and the only one that fixes *PR feedback*: a small **`swift test`-on-macOS job**
  (SmushCore declares `.macOS(.v14)`), ~8–10 min, runnable on `pull_request`, no simulator at all.
* Caching DerivedData is worth ~4–8 min (mostly the Release rebuild), is fragile, and becomes mostly
  moot once Release moves to its own parallel job. Recommend *not* doing it now.
* `-parallel-testing-enabled`, simulator-boot-reuse beyond what exists, and splitting RealServerReplay
  are **not** recommended — evidence and numbers per item below.
* Paths filters already skip doc-only pushes (allowlist, `docs/**` not listed). 13 of the last 40 runs
  were *cancelled while pending, never executed* — that is the starvation mechanism, and it is the
  queue, not the step list, that causes it.

## 1. Measured runs

Last 40 runs (window 2026-12-03 → 2026-12-04). 14 green in the recent window; failures were fast.

| run id (job=apple-simulators) | outcome | queue min | job min | wall min |
|---|---|---:|---:|---:|
| 47394782238 | success | 37.5 | 43.0 | 80.5 |
| 47388840755 | success | 29.8 | 41.0 | 70.8 |
| 47383607096 | success | 2.4  | 56.0 | 58.5 |
| 47357428389 | success | 27.0 | 45.8 | 72.8 |
| 47372010272 | success | 0.1  | 44.1 | 44.1 |
| 47382020690 | failure | 0.1  | 10.9 | 10.9 |
| 47410086073 | failure | 0.1  | 8.0  | 8.1  |
| 47411744262 | failure | 0.1  | 7.7  | 7.8  |
| 47408272844 | failure | 4.3  | 2.5  | 6.9  |

* Green-job median ≈ 44 min, observed range 41–56 (one older 23.9-min run predates current suite size).
* Failures in the first test step finish in 7–11 min, because every later step is `skipped` — the
  failure-feedback loop is already fast for *core suite* regressions; it is late-stage regressions
  (UI, Release) that take 30–55 min to see.
* **13 of the last 40 runs ended `cancelled` and never started a job** — they sat in the concurrency
  group's single pending slot and were superseded (see §5). Those commits went untested.
* Run C (56.0) vs runs A/B (41–43): the delta is retry tax — watch-core, both UI steps and the kill
  step ran their second iteration (`-retry-tests-on-failure -test-iterations 2`). Flake is a *runtime*
  feature, not only a reliability problem (see `docs/research/ci-flakes.md`).

## 2. Where the 43–56 min go (run 47394782238, all times min)

Step wall times from the jobs API; the build/test split inside `xcodebuild` from
`IDETestOperationsObserverDebug: … elapsed -- Testing started completed` in the job log
("testing" includes simulator boot, app install and launch).

| step | wall | of which testing | notes |
|---|---:|---:|---|
| checkout → xcodegen → Go → both test servers | 1.6 | — | everything cheap; quickjs fetch+sync 1–2 s; TLS server 15 s; replay server 21–32 s |
| Run SmushCoreTests on iOS Simulator | 6.4 | 5.2 (309 s) | cold: **build ≈ 2.1**, first sim boot inside the step |
| Run SmushCoreTests on watchOS Simulator | 3.3 | 0.3 | watch booted explicitly before; suite ~18 s; the rest is build-for-watchos |
| Verify outbox recovery after process kill (Phone+Watch) | 8.1 | 6.5 | 4 separate `xcodebuild test` invocations (2 phases × 2 platforms) |
| Run SmushWatchUITests | 9.0 | 7.2 (432 s) | includes at least one retried test |
| Run SmushPhoneUITests | 5.9 | 3.7 (221 s) | watch shut down first, iPhone pre-booted |
| Build Release apps + fixture/flag audit | 8.4 | — | clean `-derivedDataPath build/release`, both schemes, Release config |
| flaky report + exports + artifacts + teardown | 1.2 | — | |

Cross-run medians (A/B/C): iOS core 6.3, watch core 3.3–6.0, kill 8.1 (range 6.5–11.2),
WatchUI 8.9 (≤10.2), PhoneUI 5.9 (≤9.2), Release 8.5 (≤9.9).

Composition: **pure test execution ≈ 16 min**, **Debug builds ≈ 4–5 min** (first full build +
incremental per scheme), **Release build ≈ 8.5–10 min**, boot/install/launch inside the "testing"
numbers ≈ 6–8 min, setup+teardown ≈ 3 min. The four steps at ≥8 min each are process-kill, both UI
steps, and Release — **73 % of the job**.

## 3. Proposals, with saving and evidence

Estimated saves are wall-clock minutes for a green run at push-time when the lane is idle.

### P1 — Split the single job into 3 parallel jobs (iOS / watchOS / Release). Do this. **Est. −18…−28 min wall; queue halves too.**

Today one job serialises both platforms plus a clean Release build. A split:

* `ios`: TLS+replay servers → iOS SmushCoreTests → phone-kill → PhoneUITests ≈ 6.4+4.0+5.9+2 (setup) ≈ **18–21**
* `watch`: servers → watch SmushCoreTests → watch-kill → WatchUITests ≈ 3.3+3.0+8.9+2 ≈ **17–20**
* `release`: both Release builds + fixture/flag audit (needs only checkout+tools) ≈ **10–11**
* critical path ≈ **max ≈ 21–25 min** vs 41–56; failure surfacing is unchanged (iOS core still first in `ios`).

Evidence for feasibility:

* Runner budget: only this workflow uses `runs-on: macos-*` (grep of `.github/workflows/` — the other
  six workflows are all `ubuntu-24.04`), so 3 concurrent jobs stay under the **5 concurrent macOS jobs**
  limit on Free/Pro/Team plans
  (<https://docs.github.com/en/actions/reference/limits>, "Job concurrency limits for GitHub-hosted runners").
* The replay/TLS servers are per-job re-startable: measured start cost 15–32 s incl. `go build`
  (§2); the 420 s wait loop is a budget, not a measurement (RR17-002).
* Cost honesty: ~3–4 runner-minutes of duplicated setup + one extra Debug build per lane ⇒ total
  runner minutes rise from ~43 to ~55–60; public-repo macOS minutes are free and unlimited
  (<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>), the constraint is the
  5-job concurrency cap, not billing.
* Concurrency stays at workflow level, so WF-02's "one run per ref, no cancel-in-progress" evidence
  protection still applies to all three jobs together.
* Each job needs its own `if: always()` xcresult/artifact export; artifact names get a lane suffix.
  The `conformance-apple` inputs (4 xcresult JSONs) must be reassembled from artifacts in a small
  follower job (or keep per-lane reports). This is the main mechanical work of the split.

### P2 — SmushCore `swift test` on macOS without a simulator (new fast lane). **Est. first Swift signal 41–90 min → ~8 min; PR coverage 0 → 1.**

`clients/apple/Packages/SmushCore/Package.swift` declares `platforms: [.watchOS(.v10), .iOS(.v17),
.macOS(.v14)]` — the package is buildable/testable for macOS today. On the runner,
`swift test` (or `xcodebuild test -scheme SmushCore -destination platform=macOS`) needs no simulator
boot, no code signing (which is why the watch step today needs `CODE_SIGNING_ALLOWED=NO`, CI
47269650407), and the measured XCTest wall on simulator was only ~2.7 min (§2, 18:50:34→18:53:17)
while the suite is dominated by in-process logic. Job ≈ checkout + tools + 1–2 min build + ~3 min
tests + servers (both descriptors are plain env; RealServerReplay and LiveTLS only need the Go
servers and a URLProtocol-capable Foundation, which macOS has — the URLProtocol limitation is
watchOS-specific, as the workflow's own comment says). **Est. job 8–10 min.**

Two uses:

1. `pull_request` trigger for Swift-touching paths — today **no Apple CI runs on PRs at all**
   (workflow is `push: branches:[main]` + `workflow_dispatch`; `grep -rn pull_request .github/workflows/`
   shows only `linux-core.yml` has it). This lane gives pre-merge Swift feedback in ~8 min and keeps
   the simulator suites as the post-merge evidence gate. On a public repo macOS minutes are free, but
   this lane must live in its own workflow with `concurrency: cancel-in-progress: true` (PR lane —
   evidence there is disposable, unlike WF-02 main evidence).
2. As the *first* job of the existing workflow before the heavy lanes — a red `swift test` kills the
   run at ~8 min like today's iOS-core step, but also catches Mac-only-portable breakages earlier.

Caveat to record: macOS is a different Foundation; behavioural deltas vs the simulator are exactly
what `docs/research/host-coverage.md`-style audits worry about. This lane is a *fast signal*, not a
replacement: the iOS/watchOS simulator jobs (§P1) keep the coverage they have.

### P3 — DerivedData / SwiftPM caching with actions/cache. **Est. −4…−8 min. Fragile; defer behind P1.**

What could be cached and what it's worth (§2 composition):

* Release `build/release` DerivedData: ~8.5–10 min recompiled from scratch every run. Cache hit on a
  key over `hashFiles('clients/apple/**','engines/quickjs/**','protocol/**')` would cut most of it —
  but that key changes on almost every Swift PR, i.e. exactly when you also want correctness. A looser
  key (deps+project.yml+xcode version, relying on Xcode's own incremental invalidation) hits more and
  risks stale-state weirdness; DerivedData caching is widely reported flaky for this reason.
* Debug intermediates: worth less — first Debug build ≈ 2.1 min and the other steps are already
  incremental *within* the run (same default DerivedData path); P1's per-lane duplication makes them
  cost +2 min per lane, which caching would claw back.

Safety on a public repo — this is fine *as configured here*: cache writes from the default-branch
scope are restricted to trusted triggers (`push`, `workflow_dispatch`, …), and this workflow has
exactly those two
(<https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching>,
"Cache access for low-trust workflow triggers" — cache poisoning section). Fork PR runs can *read*
base/main-scoped caches but this workflow never runs on PRs, and we'd cache only build intermediates
(no secrets). Pin `actions/cache@<SHA>` like the other pinned actions (`docs/research/actions-pins.md`).
Limits: 10 GB/repo, entries evicted after 7 days without access — Release DerivedData for two platforms
is multi-GB; with low run frequency eviction will bite
(<https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching>, "Usage limits and eviction policy").

Verdict: after P1 the Release lane runs in parallel and its build time is no longer on the critical
path, so the cache mainly saves runner minutes that are free. **Recommend: no cache for now; revisit
if P1 lands and wall time still misses the target.** If revisiting, use
`actions/cache/restore` + explicit `save` with `hashFiles` over the full `clients/apple` tree +
`XCODE_VERSION_MAJOR` + image version, and make cache failure non-fatal.

### P4 — Simulator boot reuse. **Est. −0.5…−1.5 min plus flake reduction; partially already done.**

Already in place: explicit `simctl boot`/`bootstatus -b` before the watch suite and before Phone UI
tests, with the watch *shutdown* to free memory first (added per
`docs/research/macos-sim-launch-timeouts.md` — cold boot inside xcodebuild is the launch-timeout
flake source). Remaining gap: the **first iOS step still cold-boots inside `xcodebuild`** (its 309 s
"testing" includes boot+install+launch), the exact condition the launch-timeout research says to
avoid. Fix = one `simctl boot "$IOS_SIM_UDID" || true; simctl bootstatus -b` line before that step
(mirror of the existing watch step). Watch/iPhone reuse across steps is already real: each device
boots once per run and stays up until the deliberate shutdown. Note the platform ceiling: the
standard macos-26 runner is **3-core M1, 7 GB RAM**
(<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>) — two simultaneously
booted simulators are already near its comfort zone, so more boot reuse (not booting *more* things
concurrently) is the only sane direction here.

### P5 — `-parallel-testing-enabled`. **Recommendation: don't.**

Xcode's parallel testing clones the *same* destination per worker and (since Xcode 13) is driven by a
**shared scheme + test plan** (`-test-plan`); `xcodebuild`'s `-parallel-testing-worker-count` caps
simultaneous clones. None of our five `xcodebuild test` invocations uses a test plan — each targets a
single test bundle against one destination — so the flag is a no-op or forces new test-plan plumbing.
Even when wired, 2 worker clones × (booted simulator + test runner) on a 3-core/7 GB runner contends
with exactly the resource that the launch-timeout research shows intermittently failing. And the
measured test *execution* it would parallelise is only 2–7 min per bundle while the retry tax is ×2 on
flake (§1). Wrong lever for this hardware. (Caveat: Apple's docs pages were unreachable from this
sandbox at research time — flag semantics from `xcodebuild(1)` and Xcode test-plan docs; marked
medium-confidence, nothing here argues for the flag, only against its value on macos-26.)

### P6 — Splitting the RealServerReplay job. **Recommendation: don't (it is not a cost centre).**

There is no RealServerReplay *step* today: `RealServerReplayTests` runs inside the iOS core-suite
step (the watch step only `-skip-testing:`s it). The replay server's measured start cost (incl.
`go build`) is **21–32 s** against a 420 s wait budget; the fixture warm-up is server-side and already
overlapped. A separate job would re-buy its own Debug build (~2 min) + server (~0.5 min) to save at
most the replay tests' slice of the 5.2 min iOS "testing" window from the iOS lane — a net loss of
runner minutes and no wall-clock win beyond what P1 already delivers by putting the iOS lane on the
critical path once. Fold it under P1: in the lane split, the replay server lives in the `ios` job
only, and the watch-kill half moves to the `watch` job.

### P7 — Paths filters / doc-only pushes. **Already done; nothing to add.**

`on.push.paths` is an allowlist (`clients/apple/**`, `engines/**`, `protocol/**`, `scripts/testserver/**`,
`internal/**`, `scripts/conformance-report.mjs`, `fixtures/conformance/**`, the workflow file).
`docs/**`, `*.md` at root, TS SDK packages, Android and OCI trees are **not** in it, so doc-only
pushes already trigger zero Apple runs; `paths-ignore` would be redundant. Residual over-triggering:
any `internal/**` Go change fans a full simulator run (the replay suite boots the real server, so that
is intended) — narrowing it would trade coverage for time; not recommended while Go changes can break
RR-suite contracts. One real gap instead: `go.mod`/`go.sum` are not listed even though
`scripts/testserver` and `scripts/livetls` are built from them — a toolchain-bump commit skips Apple
CI yet can change the replay server binary. Small hole; worth a separate decision, not a speed change.

### P8 — macos-26 image tool availability (facts, one small cleanup available).

From the image README, `actions/runner-images` main, fetched 2026-12-04
(<https://raw.githubusercontent.com/actions/runner-images/main/images/macos/macos-26-Readme.md>), and
the job log header (`Image: macos-26-arm64`, version 20261130.0538.1, base macOS 26.7.2):

* Xcode **26.6 (17F113) is the image default** — `sudo xcode-select -s /Applications/Xcode_26.6.app`
  is a determinism guard, not a cost (measured 5 s). Keep it (the README warns the default can move;
  an issue announces 27 as public preview already).
* **jq 1.8.2 is preinstalled** — the flaky-report step's `command -v jq` python fallback is dead code
  on this image (harmless; leave it as portability insurance).
* Cached Go is 1.24–1.26 only ⇒ `setup-go` downloads 1.27 (measured 2–4 s; `cache: false` is set, so
  no module cache either — `go build` of two small commands costs what we measured in §2).
* iOS 26.5 and watchOS 26.5 simulators (iPhone 17 family, Apple Watch Series 11 / SE 3 / Ultra 3) are
  preinstalled — the discovery step's preferred names resolve, no runtime download happens (measured
  5 s for the step).
* macOS jobs can also be slow to *start* under demand (GitHub's own note in the runners reference);
  our measured queues (§1) are dominated by the WF-02 group, not by runner shortage — but the same
  note caps what P1 can promise at peak times.
* Larger/faster macOS runners (more cores) exist only as paid larger runners on Team/Enterprise
  (<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>) — the one lever that
  could make a *single* monolithic job fast is also the one that costs money; P1 gets most of the win
  for free minutes.

### P9 — The concurrency group: behaviour and alternatives.

Config: one group per workflow+ref (effectively one group — the only trigger ref is `main`),
`cancel-in-progress: false`, default `queue: single`. Per the workflow-syntax reference
(<https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#concurrency>):
in-progress runs are never cancelled (that is the WF-02 evidence protection, deliberate); **at most one
run may be pending, and each new push cancels and replaces the pending one**, FIFO among those that
get to run. Measured consequence (§1): 13/40 runs cancelled-never-started; successes queued 27–38 min
behind a sibling. During a push burst, only the last commit is ever tested, ~70–80 min after it landed
— and if bursts keep arriving the pending slot never gets its turn (livelock). That is exactly the
"pending runs get superseded and Swift goes untested" symptom in the brief.

Options, ranked:

1. **Cut job wall time (P1) and leave the group untouched.** The group is correct for the evidence
   contract; queue time is a pure function of how long the in-progress run holds the lane: −20 min job
   ⇒ roughly −50 % queue. Best risk/benefit.
2. **Fast-lane split across workflows (P2)**: cheap per-commit macOS host lane (own group,
   cancel-in-progress true) runs *every* commit in ~8 min; the heavy lane keeps testing only the newest
   tip. The starvation of *coverage* disappears even though the heavy lane still tests just the tip —
   because every commit got the meaningful-but-cheaper signal.
3. `queue: max` (up to 100 pending, FIFO, all eventually run — allowed with
   `cancel-in-progress: false`): restores per-commit evidence but multiplies minutes and *lengthens*
   tip feedback behind dead commits — wrong shape for a tip-evidence workflow; rejected.
4. Per-commit group (`group: …-${{ github.sha }}`): runs every push concurrently, up to the 5-macOS
   cap; same objection as (3) but unbounded by FIFO discipline, and re-introduces in-progress
   supersession pressure on capacity. Rejected for main; sensible only for a PR lane where
   `github.head_ref` groups by branch and `cancel-in-progress: true` is fine.
5. **Manual re-run strategy** (`gh run rerun <cancelled-or-failed-id>`): re-runs re-enter the group
   queue (at its turn, FIFO by pending time — re-runs of old ids re-queue now), costs one full run each,
   and is the right tool for *forensics* (commit X broke it, I want its artifacts), not for routine
   coverage. With (1)+(2), default posture: superseded commits do not need reruns — their successor tip
   ran.

## 4. Combined outlook

| change | green-run wall | queue at 1 push/45 min | push→green p50 | runner-min/run |
|---|---:|---:|---:|---:|
| today | 41–56 (median 44) | 0–38 | ~45–80 | ~44 |
| P1 (3 lanes) | ~22–26 | 0–20 | ~30–45 | ~58 |
| P1 + P2 fast lane (PR + pre-flight) | ~22–26 heavy; ~9 fast | fast lane ~0 | first Swift signal <10 min | +~9 |
| + P4 boot fix | ~21–25, less launch flake (retry tax −2…−10 on flaky runs) | — | — | +0 |
| P3 (deferred) | would shave −4…−8 from Release lane; unnecessary after P1 | — | — | −(build cache) |

What NOT to expect: the 60–120 min complaint is mostly queue+burst interaction; on an idle lane a
green run today is 41–56, and no caching/boot micro-optimisation fixes burst starvation — only shorter
runs (P1), a cheap always-on lane (P2), or more paid hardware can.

## 5. Suggested implementation order (for whoever owns the workflow — this worker did not edit it)

1. P1 job split (biggest win, no coverage loss, no new cache risk); keep `timeout-minutes` per job
   (iOS lane: 45; watch lane: 45; release lane: 25) — note the current 75-min job cap is already only
   ~35 % headroom over the worst observed 56-min run.
2. P2 `swift test` on macOS as `apple-core-macos.yml` with `pull_request` + `push` (all branches),
   paths `clients/apple/**`, `engines/**`, `protocol/**`, group `head_ref || run_id`,
   `cancel-in-progress: true`.
3. P4 one-line iOS pre-boot before the first iOS step.
4. Re-measure queue+run for two weeks (`gh api .../jobs` medians). Only then decide on P3.
5. Separate decision (not speed): add `go.mod`/`go.sum` to the paths allowlist (P7 hole).

## Sources

* Measured CI data: `gh` output quoted above, runs listed in §1, 2026-12-04.
* `.github/workflows/apple-simulator.yml` (full read; WF-02 comment; step inventory).
* `clients/apple/Packages/SmushCore/Package.swift` (macOS 14 platform).
* macOS-26 image contents: <https://raw.githubusercontent.com/actions/runner-images/main/images/macos/macos-26-Readme.md>
* Runner hardware/spec + larger-runner availability: <https://docs.github.com/en/actions/reference/runners/github-hosted-runners>
* Job concurrency limits (macOS=5 Free/Pro/Team), cache 10 GB: <https://docs.github.com/en/actions/reference/limits>
* Cache trust/triggers/eviction ("Dependency caching reference"): <https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching>
* Concurrency queue semantics (`queue: single`/`max`, FIFO): <https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#concurrency>
* Prior in-repo research cross-refs: `docs/research/macos-runners-2026-12.md`,
  `docs/research/macos-sim-launch-timeouts.md`, `docs/research/ci-flakes.md`, `docs/research/actions-pins.md`.
* P5 caveat as stated in §3 (Apple docs pages 404/unreachable from this sandbox; medium confidence,
  recommendation unaffected).
