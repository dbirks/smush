# Does our jq over `xcresulttool get test-results tests` match the real Xcode 26 schema?

Worker `research-xcresult-schema`. Research only: nothing else in the tree was changed; the step fix below is a
fenced proposal for the owner. This worker runs on Linux (no Xcode, no simulator), so the Xcode 26.6 evidence is
(a) Apple's own schema text and public real-output captures, (b) current consumers that parse Xcode 26 bundles,
(c) this repo's own CI: run `47336115742` (failed *before* the kill — keychain `-34018`, fixed in `7007624`) and
run `47339597610`, which at doc time was executing the very step for the first time on macos-26 / Xcode 26.6.
Sources with dates in §7.

Scope: `.github/workflows/apple-simulator.yml`, step **"Verify outbox recovery after process kill on Phone and
Watch"**. It runs `xcrun xcresulttool get test-results tests --path <bundle>` and applies two `jq -e` filters
(phase 1 "crash must be recorded failed", phase 2 "recovery ran exactly once and passed"), plus
`grep -Fq 'Expected SIGKILL'` over `phase1.json`.

**Verdict up front.** Every string and node shape the filters compare against (`"Test Case"`, `"Repetition"`,
`"Test Case Run"`, `"Passed"`, `"Failed"`, `Suite/test()` identifiers) is exactly right for the Xcode 16→26
schema — `contains()` makes the identifier check immune to the parentheses question and to any module prefix,
and no `--legacy`/`--format json` flag is needed (or accepted) on Xcode 26.6. The one real hazard is not the
strings but the **assumption that a SIGKILLed test leaves a `Test Case` node under its own identifier**: for
in-test crashes on iOS 26-family simulators Apple's own tooling records a synthetic
`Test Case` named `xctest (<pid>) encountered an error` under a `System Failures` suite and the real test is
"no node" (xcrew#307/#339, observed on iOS 26.5 — our runner's simulator family). If SIGKILL takes that shape
on Xcode 26.6, the phase-1 filter sees 0 matching nodes, `length == 1` is false, and the step fails *even though
the kill test did everything it was designed to do*. A tolerant one-liner that accepts both shapes is in §5; it
was mechanically tested (§6). Whether our specific kill takes the named-node shape or the synthetic shape is an
empirical question with no public capture — run `47339597610` will answer it; see §8.

## 1. The authoritative schema, and how stable it is across 16 → 26

`xcrun xcresulttool get test-results tests --path X.xcresult [--schema] [--compact]` returns
`{ testPlanConfigurations, devices, testNodes }`; every node has `nodeType` + `name`, optional
`nodeIdentifier`, `nodeIdentifierURL`, `details`, `duration`, `durationInSeconds`, `result`, `tags`,
`children` (Apple's schema, dumped verbatim in codemagic-ci-cd/cli-tools#431, Oct 2024, and re-dumped from
Xcode 16.3's own `--help` in irgaly's Qiita article, Jul 2025 — the two dumps are identical):

- `result` enum: `"Passed"`, `"Failed"`, `"Skipped"`, `"Expected Failure"`, `"unknown"`.
- `nodeType` enum: `"Test Plan"`, `"Unit test bundle"`, `"UI test bundle"`, `"Test Suite"`, `"Test Case"`,
  `"Device"`, `"Test Plan Configuration"`, `"Arguments"`, `"Repetition"`, `"Test Case Run"`,
  `"Failure Message"`, `"Source Code Reference"`, `"Attachment"`, `"Expression"`, `"Test Value"`.

Stability evidence for Xcode 26 specifically: the Xcode 26.6-era man page mirror lists the same command family
and flags (`--schema`, `--schema-version`, `--compact`; no `--format`, no `--legacy` on the new subcommands);
current consumers that parse Xcode 26 bundles use these exact strings — XcodeBuildMCP (sentry, v2.x, 2026)
`JSON.parse`s the default output and matches `nodeType === 'Test Case'`, `child.nodeType === 'Failure Message'`,
`node.result === 'Failed'`; fastlane trainer (current master) accepts both `'Repetition'` and `'Test Case Run'`
per attempt node; Tuist#9098 (Jan 2026) computes flakiness from `Repetition` nodes. `docs/research/xcresult-attempts.md`
surveys the same ground for the retry-reporting step; this note is complementary, not a duplicate.

Counter-example for the future: Xcode 27.2 relocated the failure file:line inside `Failure Message.name` and
broke a working parser on all bundles at once (darkotasevski.dev post) — the *family* is stable, individual
text fields are not, and pinning to 26.6 (`xcode-select -s /Applications/Xcode_26.6.app`) is what makes the
comparison safe here.

## 2. `nodeIdentifier` for SwiftPM package tests vs app-hosted tests (the parentheses question)

Real app-hosted captures (bitrise PR #228: `"nodeIdentifier" : "DarkAndLightModeTests/testExample()"`;
irgaly Qiita Xcode 16.4: `"nodeIdentifier" : "FooTests/barTest()"`, with a separate
`nodeIdentifierURL : "test://com.apple.xcode/MyApp/MyAppTests/FooTests/barTest()"`): the `Test Case` identifier
is `Suite/test()` **with trailing parentheses**, no module prefix; consumers depend on that shape (trainer's
`extract_classname` splits on `/`; bitrise's parser takes `strings.Split(nodeIdentifier, "/")[0]`).

The phone leg of the step is app-hosted (`-project Smush.xcodeproj -scheme SmushPhone`) — that is the shape
above. The watch leg is a SwiftPM package scheme (`-scheme SmushCore` from `Packages/SmushCore`); **no public
real-output capture for a package scheme's `tests` JSON could be found** (searched Apple docs/forums, Qiita/Zenn,
bitrise/tuist/trainer issue trackers). Trainer treats a `nodeIdentifier` with dots in the class part as normal
(`parts[0...-1].join('.')`), so a module-qualified `SmushCoreTests.OutboxProcessKillTests/test…()` variant is
contemplated in the wild. It does not matter here: the step uses
`contains("OutboxProcessKillTests/testPhase1EnqueueSendThenDie")`, and substring matching tolerates the missing
`()` in the `-only-testing:` spelling, the trailing `()` in the identifier, and any module/target prefix. (The
`-[SmushCoreTests.OutboxProcessKillTests testPhase1EnqueueSendThenDie]` form in CI logs is XCTest's *console*
format, not the JSON identifier — run `47336115742` shows both worlds.)

## 3. Results and the crash representation — the one real risk

- Green test: `Test Case` with `result: "Passed"` (every capture). Phase 2's `.result == "Passed"` is sound.
- Assertion failure / thrown error: `result: "Failed"` + `Failure Message` children (codemagic mock, bitrise,
  Qiita). Xcode 16+ no longer distinguishes "failed" from "errored" (codemagic#431 body).
- Skipped: `result: "Skipped"` and (unusually) a `Failure Message` child whose own `result` is `"Skipped"`
  (codemagic mock `testSkippedExample()`); irrelevant to this step (our phases never skip when they run, and a
  skip would surface as `!= "Passed"`, which is the correct hard fail for a recovery test).
- **Host killed mid-test (our SIGKILL).** Two shapes are documented in the field, and which one you get has
  already flipped with the OS runtime:
  - *Synthetic system-failure shape* (xcrew#307, field run Oct 2026 on an **iOS 26.5 simulator**; PR #339
    merged Nov 2, release note "as it can on iOS 26"): the bundle files the crash as a `Test Case` named
    `xctest (<pid>) encountered an error`, `result: "Failed"`, under a synthetic `System Failures` suite;
    "**the test itself is no node**" — no `Suite`/`test()` node for the crashed test anywhere in the tree. The
    test name appears (if at all) only inside the `Failure Message` text via crash frames, and a SIGKILL
    produces no crash frames — external kills are what patrol#1828 (SIGKILLed device runner) and XHR#478
    (Xcode 27 beta drift) show as console lines `Runner (<pid>) encountered an error`, same message family.
  - *Filed-under-the-test shape* (xcrew#307 second capture, iOS 27.2 runtime): the test's own
    `AssertCrashTests/test_crash()` node, `result: "Failed"`, with a `Crash: …` failure message; no
    `System Failures` suite.
- The aggregate roll-up quirks from `docs/research/xcresult-attempts.md` §1.3 apply unchanged (ancestors carry
  `Failed` too; our filters exclude them via `nodeType == "Test Case"`, and the killed test is the only case in
  either bundle, so a stray ancestor node is not possible).

Consequence for phase 1 as written (`length == 1 and .[0].result == "Failed"` over `nodeIdentifier` matches):
under shape (b) it passes as intended; under shape (a) it fails with "Phase 1 test was not recorded as failed"
while the actual kill test is behaving perfectly. That is a **likely mismatch** for at least the watch leg
(iOS/watchOS 26.x simulators on macos-26) and must be treated as the open question of this note — see §8.
There is no public capture of an *external* SIGKILL in this tree family, so neither outcome is certain until
our CI produces one. Also note `set -euo pipefail` means an `xcresulttool` exit≠0 on a damaged/empty bundle
aborts the step before jq ever runs (fail-closed, acceptable, but the log should be dumped — see NOTES in the
proposal).

## 4. Do the hosted runner (macos-26, Xcode 26.6) need `--legacy` or `--format json`? No.

- The `get test-results tests` subcommand **is** the modern interface (introduced Xcode 16; flutter#151502
  documents that the legacy `get object` path was replaced then). `--format` exists only on the legacy
  `get object` command; the new commands take `--schema`, `--schema-version`, `--compact` and nothing else
  (Xcode 26.6-era man page). Passing `--format json` would be an error; `--legacy` is not a flag of these
  subcommands at all.
- Default output is (pretty-printed) JSON: current consumers `JSON.parse(stdout)` it directly
  (XcodeBuildMCP `xcresult-test-failures.ts`), and this repo already relies on that in the flaky-report and
  conformance steps of the same workflow (green on the dispatch run `47323976519`, Xcode 26.6).
  `--compact` would keep jq happy but break greps on `" : "` spacing — none here: the only text grep over
  the JSON is fixed-string `Expected SIGKILL`, spacing-independent.
- Environment: the macos-26-arm64 image (20261130.0538.1) is exactly the pinned target — Xcode 26.6 (17F113)
  default at `/Applications/Xcode_26.6.app`, iOS/watchOS 26.x simulators, **jq 1.8.2** preinstalled (so the
  step adds no dependency), Python 3.15.2.

## 5. Condition-by-condition verdict + suggested fix

| # | jq/grep condition (step as of `b65bba1`) | Verdict | Basis |
|---|---|---|---|
| 1 | `.nodeType? == "Test Case"` | **matches** | schema enum, verbatim, Xcode 16→26 (§1) |
| 2 | `(.nodeIdentifier? // "") \| contains("OutboxProcessKillTests/testPhase1EnqueueSendThenDie")` | **matches** (parentheses/prefix-proof via substring; identifier format `Suite/test()` in every capture; no direct SwiftPM capture found — low residual) | §2 |
| 3 | phase 1: `length == 1 and .[0].result == "Failed"` | **likely mismatch** — `"Failed"` itself is right for crashed/failed cases, but a host killed mid-test may be filed as a synthetic `xctest (<pid>) encountered an error` `Test Case` with **no** matching `nodeIdentifier` node at all (shape (a), observed on iOS 26-family runtimes). Step then aborts on a healthy kill test. | §3 |
| 4 | phase 2: `.result == "Passed"` | **matches** | §3 |
| 5 | phase 2: `[.[0] \| .. \| … select(nodeType "Repetition")] \| length <= 1` and `"Passed"` for Repetition/`Test Case Run` | **matches**; expect 0 repetitions (no `-retry-tests-on-failure` on either phase), the `<= 1` bound is harmless, `Test Case Run` is the enum's per-run spelling; recursing with `..` also covers `Arguments`/`Device` nesting that cannot occur here (single destination, non-parameterised) | §1, trainer, attempts-doc §1.4–5 |
| 6 | `grep -Fq 'Expected SIGKILL' phase1.json` | **matches** (message text lands verbatim in a `Failure Message.name`; spacing/locale irrelevant for a fixed-string substring) | §1, §4 |
| 7 | flags: bare `xcrun xcresulttool get test-results tests --path X` on macos-26/Xcode 26.6 | **matches**; do not add `--legacy`/`--format json` | §4 |

Suggested tolerant replacement for the phase-1 `jq -e` only (phase 2 as-is; keep the `Expected SIGKILL`
greps unchanged). Accept either crash shape, but never a `Passed`/`Skipped` named node:

```bash
# Phase 1: the kill must be visible — under the test's own node, or (Xcode 26 iOS-runtime quirk,
# docs/research/xcresult-schema.md) as a synthetic "xctest (<pid>) encountered an error" system failure.
jq -e '
  def cases: [.. | objects | select(.nodeType? == "Test Case")];
  ([cases[] | select((((.nodeIdentifier? // "") + " " + (.name? // "")))
        | contains("testPhase1EnqueueSendThenDie"))]) as $named
  | if ($named | length) >= 1
    then ($named | length == 1) and all($named[]; .result? == "Failed")
    else any(cases[]; ((.name? // "") | test("encountered an error$")) and (.result? == "Failed"))
    end' "$kill_dir/phase1.json" \
  || { echo "Phase 1 test was not recorded as failed" >&2; cat "$kill_dir/phase1.json" >&2; exit 1; }
```

(One more cheap hardening for either variant: on failure, `cat` the phase-1 JSON in the same step — today the
step dies silently on the jq line, which makes the very first real SIGKILL capture invisible.)

## 6. Mechanical checks performed here (no Xcode involved)

jq 1.8.2 (same version as the runner image). Two fixture trees assembled field-for-field from the §1 captures —
`named Test Case Failed` (with a `Failure Message` child) and `System Failures` synthetic only — plus a
`Passed`-named-node variant and a both-shapes variant: the step's phase-1 filter passes only on the named shape;
the step's phase-2 filter passes on a clean `Passed` single run; the §5 tolerant filter passes on named,
synthetic and both shapes and fails on the `Passed`/post-kill-`XCTFail` shape. The step's two `jq -e` programs
parse cleanly and their `length == 1 and .[0].…` precedence (pipe binds looser than `and`) behaves as intended.

## 7. Sources (accessed 2026-12-04)

- Apple `--schema` dump for `get test-results tests` (Xcode 16 era):
  <https://github.com/codemagic-ci-cd/cli-tools/pull/431> (merged 2024-10-18) and its mock tree
  <https://github.com/codemagic-ci-cd/cli-tools/blob/master/tests/models/xctests/mocks/test_results_tests.json>
- Same schema re-dumped from Xcode 16.3 `--help` + real Xcode 16.4 app-hosted output (`nodeIdentifier
  "FooTests/barTest()"`, ancestor roll-up, `Test Case Run`): <https://qiita.com/irgaly/items/1221133786bbb76d9ba2> (2025-07-26)
- Real retried-XCTest capture (`nodeIdentifier "…/testExample()"`, `Repetition` children):
  <https://github.com/bitrise-steplib/steps-deploy-to-bitrise-io/pull/228> (2024-10)
- Xcode 26-era consumer (exact strings, default output JSON-parsed):
  <https://github.com/getsentry/XcodeBuildMCP/blob/main/src/utils/xcresult-test-failures.ts> (main, 2026-12-04)
- fastlane trainer current parser (repetitions incl. first attempt, `Test Case Run` alias, final-result
  semantics, classname from `nodeIdentifier`):
  <https://github.com/fastlane/fastlane/blob/master/trainer/lib/trainer/xcresult/test_case.rb> (2026-12-04)
- Crash filed under synthetic `System Failures` / `xctest (<pid>) encountered an error` on iOS 26.5 simulator,
  "test itself is no node"; alternate shape under the test on iOS 27.2:
  <https://github.com/breferrari/xcrew/issues/307> (2026-10-31/11-01), fix
  <https://github.com/breferrari/xcrew/pull/339> (merged 2026-11-02; release note: the shape "can [happen] on iOS 26")
- External-kill console message family `(pid) encountered an error`:
  <https://github.com/leancodepl/patrol/issues/1828> (2023-10, device SIGKILL),
  <https://github.com/XCTestHTMLReport/XCTestHTMLReport/issues/478> (2026-08-14, Xcode 27 beta drift note)
- Xcode 26.7-era `xcresulttool` man page (subcommands, `--schema`, `--compact`, no `--format`/`--legacy` on the
  new commands): <https://keith.github.io/xcode-man-pages/xcresulttool.1.html>; legacy-command removal:
  <https://github.com/flutter/flutter/issues/151502> (2024-09)
- Schema-drift precedent beyond 26: <https://darkotasevski.dev/writing/xcresulttool-test-failure-line-after-xcode-27-2/> (2026)
- Runner image (Xcode 26.6 default 17F113, jq 1.8.2, iOS/watchOS 26.x sims):
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md> (20261130.0538.1)
- Repo CI ground truth: run `47336115742` step log (kill handshake failed pre-keychain-fix, Xcode 26.6 log shows
  XCTest console format), run `47339597610` (first execution of the jq checks; see §8), dispatch run
  `47323976519` (green; same-workflow steps parse the same command's output as JSON)
- Prior sibling note (repetition/`Test Case Run` semantics, grep-vs-jq): <docs/research/xcresult-attempts.md>

## 8. Open item — settle this on the first real run

Run `47339597610` (head `7007624`, macos-26, pinned Xcode 26.6) executes this exact step for the first time;
on Linux this worker could not await its outcome. After it lands, check the step:
`gh run view 47339597610 --log | awk -F'\t' '$2=="Verify outbox recovery after process kill on Phone and Watch"'`.
- If the step is green on **both** legs: our kill leaves a named `Test Case` node with `result: "Failed"` on
  Xcode 26.6 too — the shipped jq is correct as-is; record the evidence in `docs/STATUS.md`.
- If phase 1 passes its handshake/`Restarting…/signal 9` greps but the jq line aborts the step: the synthetic
  `System Failures` shape is confirmed for SIGKILL on this runtime — apply §5 and re-run.
- Either way, once green, consider capturing one phase-1 `phase1.json` (trimmed to the kill-test subtree) into
  `docs/research/` fixtures so future schema audits do not depend on X being reproduced live.
