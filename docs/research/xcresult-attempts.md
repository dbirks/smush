# Counting retried test attempts in an Xcode 26 `.xcresult` (corrects `macos-sim-launch-timeouts.md` §7)

Worker `research-xcresult-attempts`. Web research only; the doc in §7's crossfire was not edited and no
workflow file was changed — the corrected step below is a fenced proposal for the owner. This worker runs
on Linux with no Xcode and no simulator, so no bundle was produced here. Every schema claim below is a
quotation of Apple's `--schema` output or of real captured `xcresulttool` JSON (Sources), and the corrected
snippet was checked mechanically (§6): `bash -n` passes and it produces the expected flake report against
fixture files assembled from those real captures (fixtures + check scripts in `.work-research-xcresult-attempts/`,
gitignored scratch).

**Verdict up front:** the §7 step's `grep -c '"result" : "Failed"'` is wrong in three ways — it counts each
flaky test several times (failure-message and repetition nodes, and every ancestor node on a red run), it
cannot tell a recovered flake from a hard failure, and it names no test (which was §6's actual complaint:
"Nothing in the job prints **which tests** needed a retry"). The spacing `"result" : "Failed"` itself is
currently correct for the default pretty-printed output, but it breaks under `--compact` and under the
schema drift Apple has already demonstrated. Parse with `jq` instead: jq 1.8.2 is preinstalled on both
macos-26 runner images, so no new dependency. `xcresulttool get test-results summary` has **no** flaky or
retry count — the per-attempt data exists only in the `tests` output, under `Repetition` nodes.

## 1. Where retries live: the `get test-results tests` schema

`xcrun xcresulttool get test-results tests --path X.xcresult` returns a tree under top-level keys
`testPlanConfigurations`, `devices`, `testNodes` (Apple's own schema, printed by the tool via `--schema` or
`--help`, dumped verbatim in codemagic-ci-cd/cli-tools#431 — <https://github.com/codemagic-ci-cd/cli-tools/pull/431>):

* every node has `nodeType` and `name`; optional `nodeIdentifier`, `nodeIdentifierURL`, `details`,
  `duration`, `durationInSeconds`, `result`, `tags`, `children`.
* `result` enum: `"Passed"`, `"Failed"`, `"Skipped"`, `"Expected Failure"`, `"unknown"`.
* `nodeType` enum includes `"Test Plan"`, `"Unit test bundle"`, `"UI test bundle"`, `"Test Suite"`,
  `"Test Case"`, `"Device"`, `"Test Plan Configuration"`, `"Arguments"`, `"Repetition"`,
  `"Test Case Run"`, `"Failure Message"`, `"Source Code Reference"`, `"Attachment"`, `"Expression"`,
  `"Test Value"`.

Real shape of one retried XCTest case, captured from an Xcode 16.x bundle in the bitrise step parser PR
(<https://github.com/bitrise-steplib/steps-deploy-to-bitrise-io/pull/228>) — note the `" : "` spacing of the
pretty-printed default output:

```json
{
  "children" : [
    { "children" : [ { "name" : "DarkAndLightModeTests.swift:25: failed - Reached 1",
                       "nodeType" : "Failure Message", "result" : "Failed" } ],
      "durationInSeconds" : 0.112, "name" : "Retry 1", "nodeIdentifier" : "1",
      "nodeType" : "Repetition", "result" : "Failed" },
    { "name" : "Retry 2", "nodeIdentifier" : "2", "nodeType" : "Repetition", "result" : "Passed" }
  ],
  "details" : "⚠️ Passed after 1 retry",
  "name" : "testExample()", "nodeIdentifier" : "DarkAndLightModeTests/testExample()",
  "nodeType" : "Test Case", "result" : "Passed"
}
```

Facts a counter must respect (each corroborated by at least two independent consumers):

1. **A retried test is a `Test Case` node whose children include one `Repetition` per attempt, in attempt
   order, *including the first attempt*.** Names are `"Retry N"` for XCTest retries (bitrise capture above)
   or `"Repetition N"` in other shapes (e.g. <https://cephalochromoscope.net/39ef6b37-b87a-44dd-be59-9956ab5c443c>);
   match the `nodeType`, never the name. A test that ran once has no `Repetition` children — with
   `-retry-tests-on-failure` repetitions appear only for tests that actually failed and were retried
   (fastlane trainer: `retries` is "nil if the test case was not run multiple times",
   <https://github.com/fastlane/fastlane/blob/master/trainer/lib/trainer/xcresult/test_case.rb>).
2. **Flaky = ≥1 `Repetition` with `result == "Failed"` and the last attempt `Passed`.** This is exactly how
   Tuist computes it ("a test is marked as flaky when it has repetitions with at least one failure but the
   final result is success", <https://github.com/tuist/tuist/pull/9098>) and how xcresultparser detects it
   ("failed on a first attempt but passed on retry … detected from the per-repetition results",
   <https://github.com/a7ex/xcresultparser>). Don't parse the human `details` string ("⚠️ Passed after 1
   retry"): it is display text, and this output family is locale-sensitive (the bitrise capture shows
   `"duration" : "0,11s"` with a decimal comma).
3. **The aggregate `result` on the `Test Case` node is not trustworthy on its own.** It rolls up: fastlane
   documents bundles where it stays `"Failed"` "even if the test was skipped on retry"
   (<https://github.com/fastlane/fastlane/pull/30081>), and it also propagates up: in a red run the parent
   `Test Suite`, bundle and `Test Plan` nodes all carry `"result" : "Failed"` for one bad test (real capture
   in <https://qiita.com/irgaly/items/1221133786bbb76d9ba2>). Use the last attempt, not the aggregate.
4. **`Repetition` nodes can be nested**, under an `Arguments` child (Swift Testing parameterised cases —
   fastlane looks for repetitions inside the argument node) or under a `Device` child (multi-destination
   runs — fastlane merges `Device` children first). A correct counter must recurse; our single-destination
   steps only need it for `Arguments`, but recursing is free.
5. The schema also carries a `"Test Case Run"` node type; it is what `get test-results test-details` calls
   a single run (Qiita capture above), and fastlane accepts both types defensively
   (`find_json_children(node, 'Repetition', 'Test Case Run')`). Accept both in a counter.
6. Attempt ordering is document order (the captures number `nodeIdentifier` `"1"`, `"2"` accordingly); all
   surveyed consumers (fastlane, Tuist, bitrise, xcresultparser) rely on it.

## 2. Is `"result" : "Failed"` grep-stable?

Mostly yes on spacing — the default output is Swift pretty-printed JSON with a space on both sides of the
colon, in every capture surveyed (bitrise PR #228 above; Qiita above; codemagic mocks) — but grep is still
the wrong tool:

* **`--compact` exists and changes the spacing** (`"result":"Failed"`; man page
  <https://keith.github.io/xcode-man-pages/xcresulttool.1.html>). And `grep -c` counts *lines*: on a compact
  one-line document it can only ever answer 0 or 1. Verified on fixtures: the §7 pattern matches 0 lines of
  the compact rendering of a bundle where it matches 3 lines pretty-printed.
* **The line count is not an attempt count, even pretty-printed.** On the fixtures: one red run containing a
  single genuinely failing test (2 failed attempts, one failure message each) matches **8** lines — 2
  Failure Message + 2 Repetition + the Test Case + the Test Suite + bundle + Test Plan roll-ups; the green
  run with **2** flaky tests matches **3** lines (one failed `Repetition` + its `Failure Message`, plus one
  `Repetition` under `Arguments`, but *zero* Test Case / ancestor lines, because the run went green). So the
  §7 warning "recorded N failed attempt(s); the step passed only because a later attempt succeeded"
  miscounts *and* fires identically on runs that did **not** pass — where the useful signal is the final
  failure list instead.
* **Structure, not just spacing, moves between Xcode versions.** Xcode 27.2 relocated a failure's file/line
  inside this same JSON family and broke a working parser on *all* bundles at once, because the reader, not
  the bundle, changed
  (<https://darkotasevski.dev/writing/xcresulttool-test-failure-line-after-xcode-27-2/>); Xcode 16 already
  replaced the entire legacy `get object` interface (<https://github.com/flutter/flutter/issues/151502>).
  A grep can fail silently as a false `0`; `jq` at least fails loudly.

## 3. Does `summary` give a flaky count? No.

`xcrun xcresulttool get test-results summary` schema (Apple's, via codemagic PR #431; real Xcode 26-era
output in XcodeBuildMCP's consumer types,
<https://github.com/getsentry/XcodeBuildMCP/blob/main/src/utils/test-common.ts>): `title`, `startTime`,
`finishTime`, `environmentDescription`, `topInsights[]`, `result`, `totalTestCount`, `passedTests`,
`failedTests`, `skippedTests`, `expectedFailures`, `statistics[]`, `devicesAndConfigurations[]`,
`testFailures[]`. There is **no retries/flaky field**. `expectedFailures` is `XCTExpectFailure`-style
expected failures, not retries. `testFailures[]` lists only tests still failing at the end, so a test that
recovered on retry is invisible in the summary entirely (that is why Tuist built flaky detection by parsing
`Repetition` nodes out of the `tests` output, and why xcresultparser warns that "test reports … which don't
use the raw bundle" miscount retries — <https://github.com/XCTestHTMLReport/XCTestHTMLReport/issues/217>).
`get test-results insights` is the slow-test/coverage-anomaly feed (Xcode's "insights"), not a retry feed.
Summary is still the cleanest source of the *final* `failedTests` count — use it for that half of the report.

## 4. Off-the-shelf alternatives (for context; not proposed)

`xcresultparser` (Swift, MIT) prints a flaky icon for `txt/cli/html/md` and a `flaky="true"` attribute in
JUnit and has since 2.2.0 "track flakiness separately from the test status"
(<https://github.com/a7ex/xcresultparser/releases>) — but it is not on the runner image. `xcbeautify` 3.2.1
*is* preinstalled, and is the wrong tool here: open issue cpisciotta/xcbeautify#290 — successful retry
attempts still reported as failures
(<https://github.com/cpisciotta/xcbeautify/issues/290>). fastlane's `trainer` handles repetitions properly
(`output_remove_retry_attempts`) but drags in Ruby/fastlane. A 20-line jq beat all of it.

## 5. Corrected step (replaces §7's "Report retried (flaky) UI tests" verbatim)

jq 1.8.2 is listed under Utilities on the current macos-26 (arm64) image readme
(<https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>, image
20261123; also jq 1.8.1 in its tag 20260413) and on the Intel image
(<https://github.com/actions/runner-images/blob/main/images/macos/macos-26-Readme.md>, tag macos-26/20260720
shows jq 1.8.2) — macOS itself has also shipped `/usr/bin/jq` since macOS 15 Sequoia
(<https://stackoverflow.com/questions/37668134/how-to-install-jq-on-mac-on-the-command-line>), so this adds
no dependency. A pure-`python3` fallback (image has Python 3.15) is §5b.

### 5a. jq version

```yaml
      # A test that passes on its retry exits 0 and can therefore go unnoticed while it decays.
      # The bundle keeps one "Repetition" node per attempt under the test's "Test Case" node; list
      # exactly the tests that failed at least once and only then passed (docs/research/xcresult-attempts.md).
      - name: Report retried (flaky) UI tests
        if: always()
        working-directory: clients/apple
        run: |
          FLAKY_JQ='def runs: [.. | objects | select(.nodeType? == "Repetition" or .nodeType? == "Test Case Run")];
          [ .. | objects | select(.nodeType? == "Test Case")
            | . as $t | ($t | runs) as $r
            | select(($r | length) > 0)
            | select([$r[] | select(.result? == "Failed")] | length > 0)
            | select(($r[-1].result? // "u") == "Passed")
            | "\(.nodeIdentifier // .name) (\($r | length) attempts, \([$r[] | select(.result? == "Failed")] | length) failed)" ]
          | .[]'
          for bundle in build/SmushWatchUITests.xcresult build/SmushPhoneUITests.xcresult; do
            [ -d "$bundle" ] || continue
            name="$(basename "$bundle" .xcresult)"
            json="$(xcrun xcresulttool get test-results tests --path "$bundle")" \
              || { echo "::warning::$name: xcresulttool could not read the bundle"; continue; }
            final_failed="$(printf '%s' "$json" | jq -r '
              def runs: [.. | objects | select(.nodeType? == "Repetition" or .nodeType? == "Test Case Run")];
              [ .. | objects | select(.nodeType? == "Test Case")
                | . as $t | ($t | runs) as $r
                | select((if ($r | length) > 0 then ($r[-1].result? // "u") else (.result? // "u") end) == "Failed") ]
              | length' 2>/dev/null || echo '?')"
            flaky="$(printf '%s' "$json" | jq -r "$FLAKY_JQ" 2>/dev/null || true)"
            echo "$name: $final_failed test(s) failed for good"
            if [ -n "$flaky" ]; then
              { echo "### Flaky UI tests: $name"
                printf '%s\n' "$flaky" | sed 's/^/- /'
              } >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
              printf '%s\n' "$flaky" \
                | sed "s/^/::warning title=Flaky UI test (passed only after retry)::$name :: /"
            fi
          done
```

One `::warning` annotation per flaky test, naming it (fixes the "which test?" gap), plus a job-summary
block; hard failures are reported as such rather than being mislabelled "the step passed only because…".
`jq` exit status is checked, so a future schema change surfaces as a loud xcresulttool warning or a
`'?'`, not a silent `0`.

### 5b. python3 fallback (stdlib only, same semantics)

```bash
python3 - "$bundle" <<'PY'
import json, subprocess, sys
RUN = {"Repetition", "Test Case Run"}
bundle = sys.argv[1]
raw = subprocess.run(["xcrun", "xcresulttool", "get", "test-results", "tests",
                      "--path", bundle], capture_output=True, text=True)
if raw.returncode != 0:
    sys.exit(f"xcresulttool failed: {raw.stderr.strip()}")
def runs(n):                                    # attempts, recursing past Arguments/Device
    out = [c for c in n.get("children") or [] if c.get("nodeType") in RUN]
    out += [r for c in n.get("children") or [] if c.get("nodeType") not in RUN for r in runs(c)]
    return out
def cases(n):                                   # every Test Case node below n
    if n.get("nodeType") == "Test Case":
        yield n
    for c in n.get("children") or []:
        yield from cases(c)
data = json.loads(raw.stdout)
for top in data.get("testNodes") or []:
    for t in cases(top):
        r = runs(t)
        f = [a for a in r if a.get("result") == "Failed"]
        last = r[-1].get("result") if r else t.get("result")
        if f and last == "Passed":
            print(f"{t.get('nodeIdentifier') or t.get('name')}: {len(r)} attempts, {len(f)} failed")
PY
```

## 6. Mechanical checks performed here (no Xcode involved)

Fixtures `tests_green_flaky.json` / `tests_red.json` (in `.work-research-xcresult-attempts/`, gitignored
scratch) were assembled field-for-field from the real captures in §1 (bitrise PR #228, Qiita) plus the
`Arguments`-nested and `Test Case Run`-renamed variants; the compact rendering is `jq -c` of the first.
The §5a block as printed in this doc was extracted and: parses with js-yaml 4.3.2 (the repo's own
version); its `run:` body passes `bash -n`; driven end-to-end through a fake `xcrun` serving the fixtures it
prints, per bundle, `0 test(s) failed for good` + one `::warning` line for each of
`LaunchTests/testScrollFeed() (2 attempts, 1 failed)` and `SmushTests/smokeTest(_: ) (2 attempts, 1 failed)`
plus the job-summary block, and on the red fixture reports `1 test(s) failed for good` with zero flaky
warnings. The §5b python script and the §1 `Test Case Run` rename were checked the same way. For contrast,
the §7 grep pattern on the same fixtures counts 3 matched lines (green, 2 flakes) and 8 (red, 1 test), and
0 on the compact rendering of the green bundle.

## 7. What could not be verified here

* Nothing above was produced by an actual Xcode 26 run (Linux worker). The Xcode 26 coverage is indirect:
  the runner image ships Xcode 26.0.1–26.6 (<https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>),
  and the consumers cited from 2026 (fastlane trainer incl. June-2026 fix #30081, Tuist #9098 from
  Jan 2026, xcresultparser 2.x from Mar 2026, XcodeBuildMCP current) all parse Xcode 26 bundles with the
  §1 shapes, which first appeared in Xcode 16 (Oct 2024) — strong stability evidence across 16→26, not a
  guarantee for 27+ (see the Xcode 27.2 breakage).
* Whether a retried test's summary `passedTests` counts it once: no source states it; the step deliberately
  takes final-failure truth from the `tests` tree, not from summary arithmetic.
* `test-details`/`activities` per-attempt output was not needed and not exercised.
* The exact Xcode patch version a macos-26 runner resolves (default 26.6 per the image readme as of
  image 20261123) can move; re-check §1's shapes on the first green run, and note
  `xcrun xcresulttool get test-results tests --help` prints the live schema on any installed Xcode, so
  drift is one command away from being auditable
  (<https://qiita.com/irgaly/items/1221133786bbb76d9ba2>).

## Sources

* Apple `xcresulttool` man page (commands, `--compact`, `--schema`, `--schema-version`):
  <https://keith.github.io/xcode-man-pages/xcresulttool.1.html>; macOS 26.7 man page mirror:
  <https://man.freebsd.org/cgi/man.cgi?apropos=0&manpath=macOS+26.7&query=xcresulttool&sektion=1>
* Apple JSON schemas for `get test-results tests|summary` (dumped from `--schema`/`--help`, Xcode 16 era) +
  parser PR: <https://github.com/codemagic-ci-cd/cli-tools/pull/431>
* Real retried-test JSON capture and JUnit mapping: <https://github.com/bitrise-steplib/steps-deploy-to-bitrise-io/pull/228>
* fastlane trainer modern parser (Repetition/Test Case Run, first attempt included, aggregate-result quirks):
  <https://github.com/fastlane/fastlane/blob/master/trainer/lib/trainer/xcresult.rb> (+
  `trainer/lib/trainer/xcresult/test_case.rb`, `repetition.rb`, `helper.rb`) and
  <https://github.com/fastlane/fastlane/pull/30081>; overview:
  <https://deepwiki.com/fastlane/fastlane/3.3.1-trainer-(xcresult-parsing)>
* Real Xcode 16.4 `summary` + `tests` output (spacing, ancestor roll-up, `Test Case Run` in `test-details`):
  <https://qiita.com/irgaly/items/1221133786bbb76d9ba2>
* Tuist flaky detection = ≥1 failed repetition + final pass: <https://github.com/tuist/tuist/pull/9098>
* xcresultparser flaky semantics and formats: <https://github.com/a7ex/xcresultparser>,
  <https://github.com/a7ex/xcresultparser/releases>
* Summary field consumers (Xcode 26 era): <https://github.com/getsentry/XcodeBuildMCP/blob/main/src/utils/test-common.ts>;
  summary action: <https://github.com/yeosu0107/xcresulttool-test-results>
* Schema drift precedent: <https://darkotasevski.dev/writing/xcresulttool-test-failure-line-after-xcode-27-2/>;
  legacy-command removal: <https://github.com/flutter/flutter/issues/151502>
* Retry-report mismatch warnings (do not trust converted reports):
  <https://github.com/XCTestHTMLReport/XCTestHTMLReport/issues/217>,
  <https://github.com/cpisciotta/xcbeautify/issues/290>
* macos-26 runner contents (jq 1.8.x, Python 3.15, xcbeautify, Xcode 26.x matrix):
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>,
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-Readme.md>
* macOS system jq: <https://stackoverflow.com/questions/37668134/how-to-install-jq-on-mac-on-the-command-line>
