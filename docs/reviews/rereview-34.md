reviewer = pi flash worker (independent; wrote none of the code under review)
date = 2026-12-04
HEAD reviewed = 31d2d9b59a3e47858fc581e478505f7e278c6b6c
commits under review = 81f4442 (RR32-001..005, Android), cdc939f (config-subset `propertyNames`/`not` + shared
vectors), e90a2a3 (Apple test compile fix), a989051 (four TS bugs from 555ebc2), 31d2d9b (actionlint hardening,
protocol validator keywords, `check.mjs`, fixture regeneration, RELEASE-CHECKLIST, ADR-0034..0036).
`main` had already moved to `c49de9d` while this review ran; every file under review is byte-identical between
the two commits (`git diff --stat 31d2d9b HEAD -- <each path>` → empty for all seven), so the measurements hold
for both.

# Independent re-review 34

Scope: the five fix commits of 2026-12-04 evening, each judged against the finding it claims to answer
(`docs/reviews/rereview-32.md`, `docs/reviews/rereview-33.md`) plus a search for regressions of its own. The
brief's five probes are answered in Q2 (actionlint tamper/cold/concurrency), Q4 (protocol validator against the
built bundle), Q4/Q5 (Go/Android/Apple agreement on the shared config vectors), and Q3 (the future-stamped
backoff window and hot retry).

Method: read each diff with its enclosing function, then reproduce behaviour rather than reason about it —
ten tamper/failure-mode runs of `scripts/actionlint.sh` against a throwaway `SMUSH_TOOLS_DIR` plus a fresh
`curl` of the upstream checksums asset; a 47-case probe (plus depth and timing probes) against the **built**
validator (`packages/protocol/dist/schema.js` after `pnpm --filter @smush/protocol build`) covering boolean
schemas in every subschema position, map-size bounds, cyclic schemas, the real `ui-tree.v1.json`, the real
recursive `db.json` `jsonValue` and 100 k-key timings; a scratch Go program calling `appconfig.ValidateSchema`
for depth and subschema-validity vectors; the shared vector file replayed through Go (`go test`) and Android
(`:core:test`) and through a line-by-line JS transcription of the committed Swift gate; Java probes using the
JDK's own `java.util.regex` (the API-guard patterns) and plain `long` arithmetic (the backoff window);
`check.mjs` run against throwaway registry files for the `propertyNames` fix, the boolean matrix and a cyclic
`$ref`; the `:core`/`:app` and vitest suites; and `gh` for the Apple lane verdicts. Swift/XCTest was not run
locally (no Apple toolchain here), so every Apple statement is the committed source, a CI log, or is labelled
as the JS transcription. No emulator, device or simulator result is claimed. Probe files lived under
`~/.cache/pi-orch/smush/probe-34` and a scratch `.work-rereview34/` dir; both are deleted.

## Q1 — `81f4442` RR32-002/003/004 (journal pin, androidTest charset, sweep): **CLOSED**

- **RR32-002** — `AckBackoffJournalTest` (7 tests) drives `AckProgress` against `RealCacheIo` in a
  `TemporaryFolder` with an injected `now` and pins the journal *bytes* (`"<stamp>\n1000"`, and that every byte
  is an ASCII digit or the one newline, so no platform charset can distort it), the doubling ladder to the
  1 h cap, the half-open window (`active` at `stamp+delay-1`, `inactive` at `stamp+delay`), per-sequence
  isolation, corrupt-journal degradation and the two RR32-005 cases. Measured:
  `TEST-com.smush.app.AckBackoffJournalTest.xml` → `tests="7" skipped="0" failures="0" errors="0"`; module
  totals `:core` 178 tests / 0 failures / 0 errors / 6 skipped, `:app` 147 / 0 / 0 / 0, in one locked
  `:core:test :app:testDebugUnitTest` invocation (`BUILD SUCCESSFUL`, no `^e:` and no `BUILD FAILED`).
- **RR32-003** — `String(Files.readAllBytes(...))` at `AppDataIsolationInstrumentedTest.kt:166-168,457` now
  passes `Charsets.UTF_8` and the journal write at `:454` uses `.toByteArray(Charsets.UTF_8)`;
  `HostUiInstrumentedTest.kt:284` already had it, so the fix note's "needed no change" is true.
  `grep -rn 'Files\.readString|Files\.writeString' clients/android/*/src/main …/androidTest` → no match, so the
  absent-below-36.1 pair is gone from every device-facing root. Compile proof re-run here:
  `:app:compileDebugAndroidTestKotlin` → `BUILD SUCCESSFUL` (compiled only — no device, no claim).

  Residue in the same sources, recorded rather than filed because none of it is the RR32-003 defect: ten
  `.toByteArray()` calls still rely on Kotlin's default charset — `LauncherCrashRecoveryTest.kt:30`,
  `ReleaseRecoveryTest.kt:44,55`, `OutboxInFlightKillTest.kt:55,98,99`,
  `AppDataIsolationInstrumentedTest.kt:426,429,430` and `app/src/debug/…/OutboxKillWriterActivity.kt:76` — while
  the `assertArrayEquals(bundleA, Files.readAllBytes(…))` comparisons at
  `AppDataIsolationInstrumentedTest.kt:442,458,464,467` never had a charset question at all, both sides being
  bytes. Kotlin's default charset is UTF-8 on Android and every payload there is ASCII, so nothing is broken, and
  no `Files.write`/`Files.readAllBytes` site in device-facing sources still depends on an *implicit* charset; but
  "explicit UTF-8 in the instrumented sources" is true of the string↔bytes conversions the finding named, not of
  every charset-dependent line in those files.
- **RR32-004** — `olderBackoff` (`AckProgress.kt:217-219`) deletes `ack-backoff-<n>` for `n < current`. It
  cannot double-handle with `olderAck` (`removePrefix("ack-")` yields `"backoff-9"` → `toLongOrNull()` → null),
  and a bare `ack-backoff-` name with no number is kept. `committedInstallSweepsOldAckJournalsAndTempFiles`
  seeds `ack-backoff-0` (must go) and `ack-backoff-9` (must stay) and asserts both, before and after a second
  sync (`AckRobustnessTest.kt:956-974`) → `tests="17" failures="0"`.

## Q2 — `81f4442` RR32-001 (the API-level guard): coverage closed, but the narrowing rested on a false premise and opened a blind spot

The coverage half is right. `AndroidApiLevelGuardTest.kt:30-46` now **requires** `../core/src/main` and
`../app/src/main` (a missing one aborts with `error(...)` at `:44`, so a moved module cannot turn the guard into
a silent pass) and additionally scans `../quickjs/src/main`, `../app/src/debug` and `../app/src/androidTest`
when present. Re-running the same rule set over the real tree reaches exactly the five roots and 62 `.kt` files
(core/main 22, app/main 20, quickjs/main 1, debug 1, androidTest 18), 0 hits, matching the fixer's own figure;
the test itself passes (`TEST-com.smush.core.AndroidApiLevelGuardTest.xml` → `tests="1" failures="0"`).

The regex half is not sound, twice over. Verified with the JDK's own `java.util.regex` (the engine Gradle uses):

| line | pre-fix `\.readAllBytes\(\)` | adopted `(?<!Files)\.readAllBytes\(\)` | RR32-001's suggested `\b[A-Za-z_]\w*\.readAllBytes\(\)` |
|---|---|---|---|
| `Files.readAllBytes(path)` | **false** | false | false |
| `Files.readAllBytes(f.toPath())` | **false** | false | false |
| `i.readAllBytes()` (JDK-9 stream) | true | true | true |
| `allFiles.readAllBytes()` | **true** | **false** ← new blind spot | true |
| `cachedFiles.readAllBytes()` | **true** | **false** ← new blind spot | true |
| `ins.transferTo(out)` | true | true | true |

- The claim in rereview-32 that the old rule "matches `Files.readAllBytes(path)` too, so the safe replacement
  the RR28-001 fix chose would itself fail this guard" is simply wrong: the rule required *empty* parentheses,
  and the API-26 static always takes an argument (row 1-2 above). So the narrowing solved nothing — and the
  comment now at `AndroidApiLevelGuardTest.kt:23-25` records the incorrect premise as if it were the reason.
- Worse, the negative lookbehind is a **suffix** test, so it also silences the JDK-9 stream call on any
  receiver whose identifier merely ends in `Files` — `allFiles.readAllBytes()`, `cachedFiles.readAllBytes()`,
  `zipFiles.readAllBytes()` are plausible names in this codebase (`AppFiles.kt`, `ReleaseCache.swift` both deal
  in file collections). Rows 4-5: the pre-fix guard caught them, the adopted one does not. This is a
  regression introduced by the fix, in the one gate that covers `:core` (which has no lint task;
  `android.yml:63` runs `:app:lintDebug` only). See RR34-005.

## Q3 — `81f4442` RR32-005 (future-stamped window): the filed symptom is closed, no hot retry loop is reachable, but the delay field is still unbounded

Answer to the brief's probe — **can a malicious or garbage journal now cause a hot retry loop? No.** Reasoning,
following the code path rather than the comment:

1. `backoffActive` (`AckProgress.kt:76-79`) delegates to `readBackoff` (`:62-74`), and on
   `stampedAt > now` it logs, `io.delete`s the file and returns null. The discard is **one-shot**: after it
   there is no journal left to re-trigger on.
2. The sync then proceeds (`HostRepository.kt:660` `if (progress.backoffActive(sequence, deps.clock())) continue`),
   and if the deployment conflicts again `recordConflict` (`:81-85`) re-journals `"$now\n1000"` using the *same*
   clock it compares against — so the freshly written journal can never be future-stamped by its own writer, and
   the very next sync inside that second is suppressed. `AckBackoffJournalTest`'s
   `journalStampedInTheFutureIsDiscarded…` asserts exactly this sequence (deleted, re-armed at 1000, log line).
3. A failing delete does not change the outcome: `readBackoff` returns null regardless, and `recordConflict`'s
   `atomicWrite` replaces the file contents anyway; if *that* write fails, `AckJournalException` propagates,
   is turned into `AckRequestException` (`HostRepository.kt:655`) and lands in `errors` (`:784-786`) — loud, not
   looping.
4. There is no loop to make hot: the check is reached once per app per sync inside a single `for` pass, the
   exception path is `errors.add(e); continue`, and the pass throws once at the end (`:838`). Sync itself is
   driven by `MainActivity` ON_RESUME (`:266`) and the "Sync now" button (`:338`, `:359`) — no
   WorkManager/JobScheduler/PeriodicWork sync scheduler (`grep -rn "WorkManager\|JobScheduler\|PeriodicWork"
   clients/android/app/src/main` → no match; `AlarmManager` is used only for scheduled notifications, in
   `AndroidHostUI.kt:363-386` and `ScheduledNotificationReceiver.kt`). So the worst case is **one extra conflict
   attempt per manual or lifecycle sync**, i.e. the pre-`RR26-002` behaviour, not a tight loop.

What the clamp does **not** do is bound the delay it reads back, so RR32-005's own symptom survives through the
other half of the file. Measured with plain JVM `long` arithmetic at stamp `1 700 000 000 000`:

| journaled delay | `stampedAt + delay` | `backoffActive` at `now` = stamp | then |
|---|---|---|---|
| `1000` (real) | `1700000000001000` | true | normal window |
| `9223372036854775807` | `-9223370336854775809` (overflow) | **false** | `recordConflict` computes `(old*2)` = `-2`, `coerceAtMost(3 600 000)` = `-2` → journals a **negative delay**; the following conflict sees `old <= 0` and returns to 1000 |
| `8000000000000000000` | `8000001700000000000` (no overflow) | **true** | the sequence is parked for ≈253 years — the RR32-005 "skipped at every sync with no user-visible reason" symptom, reached by a different field |

so the kdoc at `AckProgress.kt:47-49` ("every degradation points at *back off for the smallest window*, so a
corrupt journal can never disable the backoff into a hot retry loop") is not accurate as written: an
out-of-range delay either disables the window for a cycle (and journals nonsense) or parks the sequence
indefinitely. Both need a writer inside the app's private cache dir, which can already delete the ack journals
outright, hence Low rather than Medium. RR34-004 has the two-line fix.

## Q4 — `cdc939f` + `31d2d9b`: the config-subset keywords, and where "shared vectors" actually stops

**Semantics agree, and are machine-pinned between Go and Android.** `propertyNames` is applied to every member
name of an object instance — server `schema.go:176-191` (sorted, so the error order is stable), Android
`ConfigSchema.kt:162-169` (`o.keys.sorted()`), Apple `ReleaseCache.swift:421-428` — and `not` refuses a value
that validates cleanly against its subschema (server `:225-233`, Android `:194-197`, Apple `:407-412`), with
the same message as `packages/protocol/src/schema.ts:292-300`. A `not`/`propertyNames` subschema outside the
subset — above all the registry's typeless `not: {"pattern": ".."}`-style rule on `files.*` (literally
`{"pattern":"\\.\\."}` in `files.json`, with no `type`) — fails
closed on all three: Go via recursion into the same `check` (`TestSchemaKeywordsParseRejections` PASS ×7),
Android via `checkSchema` (`ConfigSchemaTest.kt:169-176`), Apple via `configSubschemaSupported` plus the last
assertion of `testPropertyNamesAndNotRefuseIncompatibleConfig`, which Apple core runs green. The evaluation
-order difference (Apple tests `enum`/`not` before the type switch, Go/Kotlin after) is boolean-equivalent,
because a type mismatch is itself a rejection on every platform. `propertyNames` on a *scalar* schema
constrains nothing on all three (shared vector, Go probe and Swift port all agree).

- Go: `flock … go test -p 1 -count=1 ./internal/appconfig/` → `ok 0.407s`; `-race` → `ok 7.756s`; `-v` run of
  `TestSharedConfigSchemaVectors|TestSchemaKeywords` → all PASS, including the vector file's own
  consistency test; `gofmt -l internal/appconfig/` silent; `go vet ./internal/appconfig/` clean.
- Android: `TEST-com.smush.core.ConfigSchemaTest.xml` → `tests="7" failures="0"`, including
  `serverVectorsAgreeWithControlPlane`, which asserts every one of the 73 vectors against
  `ConfigSchema.matches` and rejects duplicate names.

**The Apple side does not consume the vector file (RR34-002).** The vectors `note` and
`keywords_test.go:11-13` both present the file as the shared host contract; in fact the only Swift-side proof
is one hand-written test (`ConfigCacheTests.swift:112-183`) mirroring 4 of the 73 cases, and
`grep -n "vector" ConfigCacheTests.swift` matches only the doc comment. To measure the gap I transcribed
`configSchemaKeywords`, `configSubschemaSupported` and `configValue` (`ReleaseCache.swift:356-449`) line by line
into JS (same decoding semantics: `x?` is "keyword absent" only when the key is missing, and a JSON `null`
*is* a present value; `.number(1) == .number(1.0)`; `[String: JSONValue]` equality is key-order-insensitive) and
ran the whole vector file through it: **17 of 73 vectors answer differently**, all of them the "the *schema* is
bad, and the config values never reach the offending node" family — 16 pre-existing
(`unsupported-schema-keyword`, `additional-properties-keyword-unsupported`, `array-type-unsupported`,
`empty-enum-invalid-schema`, `property-schema-missing-type`, `required-not-a-list`, `minLength-on-integer`,
`minimum-on-string`, `minLength-fractional`, `minLength-negative`, `object-keywords-on-non-object`,
`secret-annotation-on-integer`, `secret-annotation-bad-alias`, `default-fails-its-own-constraint`,
`properties-null`, `property-schema-not-an-object`) **plus one added by this very commit**
(`TestSchemaKeywordsDefaultIsChecked/a default that violates its own propertyNames is refused`). Re-running the
same port against the vectors file as of `cdc939f^` gives 16 divergences, which isolates the new one. The
commit message is honest about the Swift side being unverified until the lane ran, but the vectors file's claim
that this is a three-platform contract is not what the tests enforce.

**The new gate is a partial port of `check` (RR34-001).** `configSubschemaSupported` copies the keyword set, the
type set, the secret-alias rule, the non-empty-enum rule and the recursion — but omits the bound cross-checks
(`schema.go:53-60`: `minLength`/`maxLength` require `type:"string"` and an integral non-negative value,
`minimum`/`maximum` require number/integer; `ConfigSchema.kt:93-103` implements exactly this, including
`isFinite()` and `floor()`) and the rule that a `default` must satisfy its own schema (`schema.go:114-120`,
`ConfigSchema.kt:139`). Concretely, against the authoritative control plane:

| subschema under `not` / `propertyNames` | Go (`appconfig.ValidateSchema`, probe) | Android (`checkSchema`) | Apple (`configSubschemaSupported`, port of committed code) |
|---|---|---|---|
| `{"type":"number","minLength":2}` | `invalid minLength at $.not` | refuses | **supported** (bound is a number, keyword ignored by the value path) |
| `{"type":"string","minLength":1.5}` | `invalid minLength at $.not` | refuses | **supported** |
| `{"type":"string","minLength":-1}` | `invalid minLength at $.not` | refuses | **supported** |
| `{"type":"string","minLength":null}` | `invalid minLength at $.not` | refuses | refuses ✔ |
| `{"type":"string","default":5}` | `invalid default at $.not: must be a string` | refuses | **supported** |
| `{"type":"string","enum":[]}` | `invalid enum at $.not` | refuses | refuses ✔ |
| `{"type":"string","x-smush-secret":"Bad Name"}` | `invalid secret annotation` | refuses | refuses ✔ |

Direction: Android and the server drop the config, Apple *keeps enforcing the half it understands*, i.e. a
host accepting what the console refused. It is unreachable through a legitimate publish (the server refuses the
schema), so Low, but it contradicts the function's own doc comment at `:362-366` ("fails closed here exactly as
it does on the other two platforms instead of being quietly ignored").

**The new keywords widened a pre-existing uncapped recursion (RR34-003).** `check` recurses into
`propertyNames`/`not`/`properties` children with no depth parameter at all, while both hosts cap at 64
(`ConfigSchema.kt:44` `MAX_NESTING` used at `:80` and `:145`, `ReleaseCache.swift:368` `depth <= 64`). Scratch
probe: a `not`-chain of depth 100, 200, 1000, 5000 and 9999 is *accepted* by the server (`ValidateSchema err=<nil>`),
a `propertyNames`-chain of depth 100 likewise, and only depth 20000 is refused — with
`INVALID_ARGUMENT: schema must be a JSON object`, i.e. `encoding/json`'s own nesting limit, not a schema rule.
So Android's `pathologicallyDeepSchemaIsRefused` test and the server disagree by construction for anything over
64 levels: the control plane stores and syncs a config schema both hosts will refuse, which is the silent
stale-config failure `ConfigSchemaTest`'s own header warns about. `check` also feeds `default` through
`validate`, so each added level costs two recursions. Pre-existing for `properties`; not covered by any vector.

## Q5 — `e90a2a3` (Apple autoclosure hoist): **correct, minimal, and CI-verified**

`XCTAssertEqual`'s arguments are non-`async` autoclosures, so `try await` cannot appear in them; hoisting to a
local before the assert is the standard fix, the seven hoists are behaviour-preserving (each value is read once,
the assertion messages are unchanged), and the failure it repairs is transcribed in the CI log:
`gh run view 47458676860 --log-failed` at `960b1fc` prints
`ConfigCacheTests.swift:144:34: error: 'async' call in an autoclosure that does not support concurrency` (and
the same at `:147`, `:158`, `:161`). Green after the fix on two heads: Apple core `47459991429` (`e90a2a3`) —
`Test Suite 'All tests' passed`, `Test Case '-[SmushCoreTests.ConfigCacheTests
testPropertyNamesAndNotRefuseIncompatibleConfig]' passed (0.024 seconds)` — and Apple core `47461180723`
(`31d2d9b`). The class is closed repo-wide: `grep -rEn "XCTAssert[A-Za-z]*\([^)]*try await" clients/apple
--include=*.swift` → no match (the remaining `XCTAssertThrowsError(try …)` sites are synchronous). The
remaining CI for `31d2d9b` is also complete now: Apple Simulator CI, Linux core, Android, Security all
`completed / success`.

## Q6 — `a989051` (four TS bugs): all four closed, with two residuals in the same class

`it.skip` → `it` in all three `coverage2.test.ts` files ✓ and the suites pass at HEAD: ui 57, client 36,
testing 94, protocol 93, sdk 57, runtime 59, preview 124 (`pnpm --filter … test`).

- **client (`packages/client/src/index.ts:35-43,124`)** — ordering is right: `safeCode` is applied to the
  *redacted* code, so a token replaced by `[redacted]` can never be mistaken for a code, and no legitimate code
  is damaged (all 14 codes in `protocol/schemas/error.v1.json` and `packages/protocol/src/constants.ts:9-24`
  satisfy `CODE_SHAPE`). Residual (Info): it is a **shape** filter, and credential shapes that are upper-snake
  survive it — probed: `AKIAIOSFODNN7EXAMPLE` → kept, a 64-char all-caps blob → kept, while
  `ghp_…`, `eyJ….….…`, `smush_…` and `[redacted]` are all replaced by `INTERNAL`. The protocol already ships the
  closed 14-code list and `@smush/client` already depends on `@smush/protocol`, so the stronger form costs one
  import (RR34-007).
- **ui (`packages/ui/src/root.ts:166,174-188`)** — `clampText` keeps the budget in UTF-16 code units, which is
  the unit every consumer of the committed tree uses (`packages/preview/src/protocol/validateTree.ts:201`
  `val.length > maxLen`; Android `String.length`; Apple's `String.count` counts grapheme clusters, which is
  ≤ code points ≤ code units, so the clamped value satisfies the host in either counting convention), and the
  cut is moved to a code-point boundary. The re-enabled test now pins both edges — 4095 `x` + `🎉` clamps to
  4095 units, 4094 `x` + `🎉` fills 4096 exactly — and walks code units to look for a lone surrogate: clean.
  Unchanged by this commit: only `Text.text` is clamped, so an over-budget `label`/`title`/`options[].label`
  still travels to the host and fails the whole commit there.
- **testing (`packages/testing/src/fakes.ts:6-17,94-100,214-219`)** — behaviour verified against the built
  package: seeded two keys, then `storage.keys {}` and `storage.keys {prefix:""}` both return both keys
  (`{"keys":["alpha","beta"],"truncated":false}`), `prefix:"a"` filters, `limit:1` paginates with a cursor, and
  `limit: true` now fails `INVALID_ARGUMENT`; for `jobs.list`, an omitted limit still means the default and
  `limit: true`/`0` fail. `PREFIX_PATTERN` matches the registry declaration exactly. **Residual (Low)**: the
  class is not swept — `packages/testing/src/files.ts:182` still does `Number(limit)` before the integer test,
  so `files.list {limit:true}` and `files.list {limit:"5"}` are **accepted** by the mock (probe output `{ok:[]}`)
  while `packages/preview/src/providers/files.ts:356` and the registry (`integer 1..2000`) reject them: the same
  "a mock accepts what a real host refuses" defect the commit names in its own message, one file away (RR34-006).

## Q7 — `31d2d9b` `scripts/actionlint.sh`: every claim reproduces, including the four new pins

Pins re-derived independently: `curl` of the release's own `actionlint_1.7.12_checksums.txt` →
`8aca8db9…` linux/amd64, `325e971b…` linux/arm64, `5b44c3bc…` darwin/amd64, `aba9ced2…` darwin/arm64, all
byte-identical to `scripts/actionlint.sh:36-39`. All probes below ran against a throwaway
`SMUSH_TOOLS_DIR` (never the shared `~/.cache/smush-tools`), with the good digest recorded as
`c872d6db8c6b…` for comparison.

| # | probe | result |
|---|---|---|
| 1 | cold run into a **never-populated** tools dir | exit 0 in 1.02 s, download and verification included; `.bin-sha256` = `c872d6db…`, `.sha256` = the linux/amd64 tarball pin; the same command warm is 0.61 s |
| 2 | cached binary replaced by a stub printing `actionlint version: 1.7.12-tampered`, markers untouched (the RR33-002 probe) | exit 0 **and the file afterwards is byte-identical to the good binary** — the stub was reinstalled over, never executed ✔ |
| 3 | `.bin-sha256` = `deadbeef` over a bogus binary | reinstalled, digest back to `c872d6db…` ✔ |
| 4 | `.bin-sha256` truncated to `dead` (not 64 hex) | same ✔ (`cache_is_trusted` requires length 64 at `:159`) |
| 5 | version-banner forgery printing exactly **`1.7.120`**, marker self-consistent | exit 1, `actionlint at … is not v1.7.12: 1.7.120` ✔ (the pre-fix `grep -Fq "$VERSION"` accepted this) |
| 6 | version banner printing exactly `1.7.12`, marker self-consistent | exit 0, zero linting performed — the residual the script documents at `:147-152`; `.bin-sha256` is self-attesting, so only pinning the four *binary* digests or dropping the cache (like the gitleaks step in `security.yml:39-51`) closes it |
| 7 | binary deleted, both markers intact | reinstalled, digest restored ✔ |
| 8 | **two concurrent cold runs** (`&` then `wait`) from an empty tools dir | both exit 0; final digest `c872d6db…`; directory holds `actionlint` + two markers and no `.part` litter (RR33-011's stage-then-`mv -f` ordering holds) |
| 9 | `curl` absent, then `sha256sum`/`shasum` absent, under a stub `PATH` | `required tool 'curl' not found on PATH; …` and `neither sha256sum nor shasum found on PATH; …`, exit 1 in both cases ✔ |
| 10 | fake `uname` → `Linux/aarch64` and → `Darwin/i386` | arm64: downloads and **hash-verifies** `actionlint_1.7.12_linux_arm64.tar.gz` (no mismatch message; the run then dies on my stub `PATH` lacking `gzip`, and the cache survives untouched because `tar` at `:133` precedes the marker removal at `:137`) — so the new pin is real, not a placeholder. i386: refuses ✔ but see RR34-011 |

Residual edges: the version gate (`:170-174`) does not invalidate the cache, so a *self-consistent* forged
binary with the wrong banner leaves `make verify` failing on every later run until someone deletes `$DEST`
(observed: probe 5 left the stub in place) — RR34-010; and the refusal block itself needs `tr` (`:91`), which is
not in the checked prerequisite list at `:54`, so on a minimal `PATH` the remedy never prints and the script dies
with a bare 127 — RR34-011. Both are message/robustness issues, not security.
`ONLY_STEPS=actionlint bash scripts/verify.sh` → `verify: all steps passed`, and the step is wired at
`scripts/verify.sh:137` plus `.github/workflows/linux-core.yml:53`.

## Q8 — `31d2d9b` `schema.ts`, `check.mjs`, fixtures: RR33-001 and RR33-005/006/007/009 **closed**; four residuals

- **RR33-001 (High) CLOSED.** `bash scripts/regen-sdk-fixture.sh --check` → `sdk-counter`,
  `sdk-react-counter` and `sdk-a2ui` each "fixture matches fresh build", exit 0;
  `bash scripts/regen-a2ui-android-fixture.sh --check` → "a2ui androidTest bundle matches a fresh build";
  `cmp protocol/fixtures/bundles/sdk-a2ui/bundle.js clients/android/app/src/androidTest/assets/a2ui/bundle.js`
  → identical; `cmp` of both `fixtures/parity/counter/*` against the Apple copies → identical;
  `node scripts/gen-parity-trees.mjs` → `Counter parity trees match`;
  `go test -p 1 -count=1 -run 'TestCounterParity|TestAppleCounterParity' ./internal/releases/` → ok;
  `pnpm sdk:check` → `4 generated files up to date`; and the gate `af37216` broke is green: Linux core
  `47461180749` at `31d2d9b` → **success**.
- **RR33-005 (min/maxProperties) closed and behaving.** `{5 keys | maxProperties:2}` →
  `$ :: more than maxProperties 2`; `{0 keys | minProperties:1}` → `fewer than minProperties 1`; both bounds are
  inert on non-objects (`{type:"array",maxProperties:1}` and `{type:"string",maxProperties:1}` → no error), and
  the registry's own `{minProperties,maxProperties:64,propertyNames,additionalProperties}` record shape reports
  the size error before any key error. Against the real `db.json` `jsonValue`, a 1025-key object is now refused
  locally (via the `oneOf` arm message `does not match exactly one oneOf branch`) where rereview-33 measured it
  passing to the host.
- **RR33-006 (boolean schemas) closed, in every position the header names.** `properties:{a:false}` →
  `$.a :: nothing is valid against a false schema`; `items:false` → `$[0] :: …`;
  `additionalProperties:false` keeps its distinct `unknown property "x"` wording; `propertyNames:false` →
  `property name "x": nothing is valid against a false schema`, and correctly **silent** for `false` over `{}`;
  `not:true` rejects, `not:false` accepts; `allOf:[false]`, `anyOf:[false,false]`, `oneOf:[true,true]` all
  report (the last with the spec-correct "exactly one" wording); `if:false,then:false` accepts via `else`,
  `if:true,then:false` rejects; `{not:{not:false}}` rejects; a boolean *inside* `propertyNames`
  (`{not:true}`) rejects. Non-object, non-boolean subschemas (`5`, `null`) stay "absent", as the header says.
  The same eight shapes fed to `check.mjs` through a throwaway registry file answer identically —
  `properties:{a:false}`, `not:true`, `propertyNames:false` and `allOf:[false]` each produce
  `nothing is valid against a false schema` or `value matches the prohibited "not" schema`, while
  `properties:{a:true}`, `not:false`, `propertyNames:true` and `anyOf:[false,true]` impose nothing (the two
  `propertyNames` cases still trip that method's unrelated `additionalProperties: false` rule, which is expected
  and orthogonal). So the mirror-direction divergence rereview-33 recorded for `check.mjs` on `not:false` is gone.
- **RR33-007 closed with a differential probe.** Declaring `BAD NAME` under `properties` *and* pairing it with
  `propertyNames.pattern` now yields `probe.json probe.ping examples[0]: args#name: "BAD NAME" does not match
  ^[a-z][a-z_]*$`, exit 1; renaming the key yields `OK`, exit 0; and the **`31d2d9b^` version of `check.mjs` on
  the same file prints `OK`** — the miss was real. The registry proper is unaffected:
  `node protocol/capabilities/check.mjs` → `checked 19 capability files, 53 unique methods, 53 distinct ids … OK`.
  (A repo scan confirms the divergence stays latent by construction: 38 `propertyNames` uses across 10 files,
  **0** of them paired with a sibling `properties`.)
- **RR33-008 closed, and the depth budget has measured headroom.** RR33 probe 7 verbatim
  (`$defs.C` with `properties.c = {"$ref":"#/$defs/C"}` and `not = {"$ref":"#/$defs/C"}`) returns exactly
  `[{path:"$",message:"schema nesting too deep"}]` — an error, no throw; likewise for a self-`$ref`, a
  mutual-`$ref` pair, `{"$ref":"#"}` and an `allOf` self-reference. Legitimate recursion is *not* bitten:
  the real `ui-tree.v1.json` validates clean at value depths 1, 8, 16, 32 (the protocol's host-side maximum) and
  still clean at 160, with the cap firing between 160 and 200 levels — about 5× the enforced maximum, which is
  the justification in the fix note; the real recursive `jsonValue` in `db.json` behaves the same (clean to
  object-depth 170, refused at 180 and at array-depth 200, always as an error list, never a throw). The
  acyclic-`allOf` probe shows the chain cap's practical shape: 60 nested `allOf` validate, 70 report
  `schema nesting too deep` — a false negative for nobody in this repo (registry nesting is ≤ 4 schema edges per
  node), and fail-closed. Timing at 100 k keys: `{propertyNames:{type,pattern}}` 103 ms against a 38 ms
  baseline (same ~0.6 µs/key as rereview-33 measured — the cost is the per-key `new RegExp`, pre-existing),
  `propertyNames:true` 67 ms, `maxProperties:64` 36 ms — i.e. the new keyword costs the same as the old one, and
  the registry's own caps (≤1024 members) keep any real call in the microseconds.
- **RR33-009 (header) closed**: `packages/protocol/src/schema.ts:3-17` now names `propertyNames`, `not`,
  `minProperties`, `maxProperties`, `exclusiveMaximum`, the boolean convention and both caps. Residual: the
  entry point is not boolean-safe — `validateWithSchema(5, false)` throws
  `TypeError: Cannot use 'in' operator to search for 'const' in false` (out of its declared contract, and
  unreachable from `packages/sdk/src/args.ts:53` and from `resolveRef`, which refuses a boolean `$defs` target)
  — RR34-009.
- **Residual in the checker this commit also edited (RR34-008)**: `check.mjs` got boolean schemas and the
  `propertyNames` fix but no recursion bound, so a cyclic `$defs` reference in a registry file kills it with
  `RangeError: Maximum call stack size exceeded` (probe: `input.properties.v` → `{"$ref":"#/$defs/A"}`,
  `$defs.A = {"allOf":[{"$ref":"#/$defs/A"}]}`, example `{}` → stack trace, exit 1) instead of printing one
  problem line; the whole run aborts, so every other file's findings are lost. Registry files are repo-authored,
  so this is a self-inflicted DoS on a gate rather than a host risk.
- **Docs the same commit made false (RR34-009/009-doc)**: `31d2d9b` did not touch `docs/THREAT-MODEL.md`, so
  `:234` still records "only two OS/arch pairs are pinned" and — the exact sentence rereview-33 filed as not
  what the code does — "the same trust shape as the pinned gitleaks install in `security.yml`". ADR-0034 adds
  the correct decision and then contradicts the commit containing it ("two digests … at `c8dc196`" at `:913`,
  "Hardening that sits **uncommitted in the working tree at this writing**" at `:928`), ADR-0036 does the same
  for the validator work at `:1033` ("a validator extension sitting **uncommitted**"), and
  `docs/RELEASE-CHECKLIST.md:357` says "the in-flight `RR33-002` hardening". A reader of the register therefore
  still believes RR33-002/003 are open, and RR33-002's documentation half is not actually dispositioned.
  (ADR-0036's *factual* claims do check out: 38 `propertyNames` uses over 10 registry files with `db.json` 11×
  and `navigation.json` 6×, `not` 8× and only in `files.json`, and 43 `min/maxProperties` occurrences across 10 files — all three
  counts reproduced by a scan of `protocol/capabilities/*.json`).

## Q9 — counts and CI bookkeeping

`:app` is 147/0 as `81f4442` claims. `:core` measures 178/0/0/6 skipped against that commit's 177: the extra
case is `cdc939f`'s `propertyNamesAndNotFollowTheProtocolSubset` in `ConfigSchemaTest` (6 → 7 tests), i.e. the
suites grew, nothing was lost. Lane verdicts at `31d2d9b`: Linux core, Android, Security, Apple core and Apple
Simulator CI all `completed / success`; `e90a2a3` likewise green on the lanes that ran; `960b1fc` remains the
last red Apple core (`47458676860`, the compile error `e90a2a3` fixed) and is correctly *not* cited as evidence
by anything in the reviewed range.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR34-001 | Low | `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:367-402` | `configSubschemaSupported` — the function added by `cdc939f` specifically so an out-of-subset subschema "fails closed here exactly as it does on the other two platforms" (`:362-366`) — is a **partial** port of `check`: it omits the bound cross-checks (`internal/appconfig/schema.go:53-60`, `ConfigSchema.kt:93-103`: `minLength`/`maxLength` only on strings, integral, ≥ 0; `minimum`/`maximum` only on number/integer) and the "`default` must satisfy its own schema" rule (`schema.go:114-120`, `ConfigSchema.kt:139`). Against the authoritative control plane, `{"type":"number","minLength":2}`, `{"type":"string","minLength":1.5}`, `{"type":"string","minLength":-1}` and `{"type":"string","default":5}` under `not` (and the same under `propertyNames`) are refused by Go (`invalid minLength at $.not`, `invalid default at $.not: must be a string` — probe) and by Android, and answered "supported" by the Swift gate, which then enforces the subschema with the offending bound ignored — the half-enforcement the comment denies. The same commit added the vector `TestSchemaKeywordsDefaultIsChecked/…`, which is the one new vector this gap makes Apple answer `true`. | Port the two missing clauses (mirror `schema.go:53-60` and `:114-120`, including `isFinite`/`floor` so all three agree with `Matcher.matches`/RE2), and add those four subschema shapes to the vectors file so the gap cannot reopen. |
| RR34-002 | Low | `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/ConfigCacheTests.swift:112-183` vs `clients/android/core/src/test/resources/config-schema-vectors.json` note and `internal/appconfig/keywords_test.go:11-13` | The vector file is documented as the shared host contract for **both** hosts, but no Swift code reads it: the Apple proof is one hand-written test mirroring 4 of 73 cases, and the Go side only checks the file against itself. Transcribing the committed Swift gate into JS and replaying the file gives **17 vectors** where the Apple host says `valid=true` and the control plane says `false` — 16 pre-existing schema-validity cases (unsupported keyword at the root, `additionalProperties`, `array`/`enum:[]`/`properties:null`/bad bound/bad secret annotation, `default` failing its own property) and the one new `TestSchemaKeywordsDefaultIsChecked/…` case. So the `cdc939f` headline "shared vectors" is machine-enforced on two platforms and asserted on the third, and a green Apple core lane does not mean keyword parity. | Either mirror the vectors in Swift (add the JSON as a test resource and loop over it, as `ConfigSchemaTest` does), or fix the notes to say exactly what is enforced where, and add the missing root-level keyword gate to `configValue` so the file's `valid=false` family is answerable at all. |
| RR34-003 | Low | `internal/appconfig/schema.go:70-80` (new), `:90-98`, `:114-120` | The `propertyNames`/`not` recursion `cdc939f` added to `check` has **no depth bound**, while both hosts cap nesting at 64 (`ConfigSchema.kt:44,80,145`; `ReleaseCache.swift:368`). Probe: `appconfig.ValidateSchema` returns `<nil>` for `not`-chains of depth 100, 200, 1000, 5000 and 9999 and for a 100-deep `propertyNames` chain, and refuses 20000 only via `encoding/json`'s nesting limit, with the misleading message `schema must be a JSON object`. A manifest schema nested 65…10 000 deep is therefore accepted (and synced) by the control plane and refused by both hosts — the silent-stale-config divergence `ConfigSchemaTest.pathologicallyDeepSchemaIsRefused` and the vectors note both warn about — and `check` → `validate` (for `default`) doubles the per-level recursion the fix introduced. Pre-existing for `properties`, widened here. | Thread a `depth` through `check`/`validate` and refuse past 64 with a dedicated message (the same bound as the hosts, so "is this schema usable" cannot differ), and add one depth vector (`{"not": …65 deep…}`) to the shared file. |
| RR34-004 | Low | `clients/android/app/src/main/kotlin/com/smush/app/AckProgress.kt:62-79,84` | The RR32-005 clamp validates the journal **stamp** but not the **delay**: `readBackoff` returns any `Long` pair. With the JDK's own arithmetic (probe), delay `9223372036854775807` makes `stampedAt + delay` overflow to `-9223370336854775809` → `backoffActive` false (window disabled for that cycle) and `recordConflict` then journals a **negative** delay (`(old*2)` = `-2` survives `coerceAtMost(3 600 000)`); delay `8000000000000000000` does *not* overflow → `backoffActive` true for ≈253 years, i.e. the parking RR32-005 was filed against, reached through the delay instead of the stamp. The kdoc claim at `:47-49` ("every degradation points at back off for the smallest window") is therefore wrong as written. **No hot retry loop is reachable** (Q3): the discard deletes the journal, `recordConflict` re-arms with the current clock, errors do not re-enter (`HostRepository.kt:660,784-786,838`) and nothing retries sync on a timer (no WorkManager/AlarmManager in `:app`). | Bound the read delay the same way the writer bounds it: `if (delay &lt; 1 or delay &gt; 3_600_000)` → treat as malformed (discard, re-arm at 1 s), and evaluate the window overflow-free as `delay &gt; now - stampedAt` (legal now that `stampedAt <= now` is guaranteed). Clamp before doubling: `if (old &gt; 1_800_000) 3_600_000 else min(old * 2, 3_600_000)`. Correct the kdoc to "a corrupt journal shortens the window, or disables it once if the delay is out of range". |
| RR34-005 | Low | `clients/android/core/src/test/kotlin/com/smush/core/AndroidApiLevelGuardTest.kt:23-25` | The RR32-001 "narrow the stream rule" step rested on a false premise and cut coverage. The pre-fix rule `\.readAllBytes\(\)` requires *empty* parentheses, so it never matched `Files.readAllBytes(path)` (JDK probe: `false` for both `Files.readAllBytes(path)` and `Files.readAllBytes(f.toPath())`) — the comment now at `:23-25` records that incorrect premise as the justification. The adopted `(?<!Files)\.readAllBytes\(\)` is a suffix test, so the JDK-9 stream call on any receiver whose name ends in `Files` is now invisible: `allFiles.readAllBytes()` and `cachedFiles.readAllBytes()` were caught before the fix and are not caught after (probe table in Q2) — a regression in the only gate covering `:core`, whose lint task does not exist (`.github/workflows/android.yml:63` covers `:app` only). | Use RR32-001's own suggested form `Regex("""\b[A-Za-z_]\w*\.readAllBytes\(\)""")` (probe: catches `allFiles.readAllBytes()`, `i.readAllBytes()`; still allows `Files.readAllBytes(path)`), and rewrite the comment to state the measured reason (empty-paren match) instead of the wrong one. |
| RR34-006 | Low | `packages/testing/src/files.ts:182` | `a989051` fixed the "fake coerces a non-number limit" class in `fakes.ts` (with a shared `checkLimit`, verified rejecting `true`/`"5"`/`0`/`1001`) but left `files.list` on `Number(limit)` before the integer test, so the mock accepts `limit: true` and `limit: "5"` (probe against the built package: both `{ok:[]}`) while `packages/preview/src/providers/files.ts:356` and the registry (`integer 1..2000`) reject them — precisely the defect the commit message claims to have closed, in the same package, one file away. | Export `checkLimit` and call it from `files.list` (`checkLimit(limit, "files.list", MAX_LIST_ITEMS, MAX_LIST_ITEMS)`), and extend the re-enabled `coverage2.test.ts` case to cover `files.list` so the whole class has a pin. |
| RR34-007 | Info | `packages/client/src/index.ts:35-43` | `CODE_SHAPE` is a shape filter, not the protocol's closed enum, so a server that echoes an upper-snake credential in `error.code` still gets it into `err.code`, `JSON.stringify(err)` and `err.toJSON()`: probed, `AKIAIOSFODNN7EXAMPLE` and a 64-char all-caps literal survive, while `[redacted]`, `smush_…`, `ghp_…` and JWTs are replaced by `INTERNAL`. `protocol/schemas/error.v1.json` pins exactly 14 codes, `@smush/protocol` exports them as `ERROR_CODES` (`src/constants.ts:9-24`) and `@smush/client` already depends on that package. | `import { ERROR_CODES } from "@smush/protocol"` and keep the redacted value only when it is a member; keep the regex as the comment explaining why the enum is the safe set. |
| RR34-008 | Low | `protocol/capabilities/check.mjs:60-143` | `31d2d9b` applied the RR33-006/007 keyword semantics to the registry checker but not the RR33-008 recursion bound, so the same cyclic-schema input that `schema.ts` now reports as `schema nesting too deep` instead kills `check.mjs` with `RangeError: Maximum call stack size exceeded` (probe: `input.properties.v` → `{"$ref":"#/$defs/A"}`, `$defs.A = {"allOf":[{"$ref":"#/$defs/A"}]}`, example `{}` → stack trace, exit 1). Because the crash aborts the process, every other file's findings are lost — a self-inflicted DoS on a gate that is supposed to name problems one line at a time. | Give `validateValue` the same two caps as `schema.ts` (a `$ref`/combinator chain array plus a total-depth counter) and push `schema nesting too deep at <path>` as an ordinary problem string. |
| RR34-009 | Info | `packages/protocol/src/schema.ts:111-131,144` | The boolean-schema normalisation covers every subschema position the new header names, but not the entry point: `validateWithSchema(5, false)` throws `TypeError: Cannot use 'in' operator to search for 'const' in false`, so "subschema positions … also accept the boolean schemas of 2020-12 §4.3.2" reads as more than the code guarantees at the root. Unreachable through `packages/sdk/src/args.ts:53` (registry `input` schemas are always objects, enforced by `check.mjs`) and through `resolveRef` (a boolean `$defs` member is not a record → `unresolvable $ref`), hence Info. | Reuse the two `validateSubschema` lines at the top of `validateWithSchema`, or state in the header that the root schema must be an object. |
| RR34-010 | Info | `scripts/actionlint.sh:170-174` | A version-gate rejection exits 1 **without** invalidating the cache: after probe 5 (self-consistent markers, banner `1.7.120`) the tampered binary was still in place, so `make verify` fails identically on every later run until a human deletes `$DEST`. The hash gate self-heals; the version gate does not. | On a version mismatch, `rm -f "$BINARY_MARKER" "$TARBALL_MARKER"`, re-run `install_pinned` once, and re-check; or print `rm -rf "$DEST"` in the refusal message. |
| RR34-011 | Info | `scripts/actionlint.sh:54-57,91` | The prerequisite list checks `curl`, `tar` and a hash tool, but the unsupported-platform block calls `tr` (`:91`), and the script uses `dirname` (`:50`) before any of that. Under a minimal `PATH` the refusal path died with two bare `command not found` lines and exit 127 **before** printing the pinned set and the `ONLY_STEPS` remedy RR33-003 asked for — the remedy is the point of the block. | Add `tr` and `dirname` to the checked list (or build the hint without them, e.g. a literal per-platform table), so every refusal path speaks in one named message. |

**Verdicts.** RR32-002, RR32-003, RR32-004 and RR32-005 (as filed) **closed**, RR32-001 **closed for coverage**
with its regex change re-opened as RR34-005. RR33-001 **closed** (fixtures consistent, Linux core green at
`31d2d9b`). RR33-005/006/007/009 **closed** by probe. RR33-002/003/011 **closed as implemented** — every tamper
probe now reinstalls instead of executing, all four platform pins are real and match upstream, the version match
is exact and the install is atomic — leaving RR34-010/011 as edges and RR34-009's documentation half genuinely
undone. `e90a2a3` **closed** with CI evidence on two heads. The four TS fixes in `a989051` **closed**, with
RR34-006/007 as same-class residuals. No Critical or High finding in this range.

## Checks run

- Range reading: `git show --stat` and full `git show` for `81f4442`, `cdc939f`, `e90a2a3`, `a989051`, `31d2d9b`;
  enclosing functions read whole (`AckProgress.kt`, `AndroidApiLevelGuardTest.kt`, `ConfigSchema.kt`,
  `schema.go`, `ReleaseCache.swift:340-449`, `schema.ts`, `check.mjs:52-143`, `actionlint.sh`, `fakes.ts`,
  `root.ts`, `index.ts`); `git diff --stat 31d2d9b HEAD -- <each reviewed path>` → empty for all seven.
- Go (all under the shared lock): `go test -p 1 -count=1 ./internal/appconfig/` → `ok 0.407s`; same `-race` →
  `ok 7.756s`; `-v -run 'TestSharedConfigSchemaVectors|TestSchemaKeywords'` → all PASS;
  `gofmt -l internal/appconfig/` → silent; `go vet ./internal/appconfig/` → clean;
  `go test -p 1 -count=1 -run 'TestCounterParity|TestAppleCounterParity' ./internal/releases/` → ok.
- Scratch Go probe (`.work-rereview34/probe`, deleted, `go run` under the lock): `appconfig.ValidateSchema` over
  `not`-chains of depth 1…20 000, a 100-deep `propertyNames` chain, and eight subschema-validity shapes.
- Android (one locked invocation each, `--offline --no-daemon
  -Pkotlin.compiler.execution.strategy=in-process`, after `rm -rf */build/test-results`):
  `:core:test :app:testDebugUnitTest` → `BUILD SUCCESSFUL`; `:core` 178 / 0 / 0 / 6 skipped and `:app` 147 / 0 /
  0 / 0; `AndroidApiLevelGuardTest` 1/0/0, `ConfigSchemaTest` 7/0/0, `AckBackoffJournalTest` 7/0/0,
  `AckRobustnessTest` 17/0/0; then `:app:compileDebugAndroidTestKotlin` → `BUILD SUCCESSFUL`. No `^e:`,
  `BUILD FAILED` or `FAILURE` in any log; no device or emulator was started.
- JDK probes for the claims that depend on Java semantics: `java Re.java` / `java Re2.java` (the three
  readAllBytes regexes over six call shapes) and `java Overflow.java` (backoff window arithmetic).
- Guard coverage re-measured independently in Node with the same five patterns over the five device roots:
  62 `.kt` files, 15 731 lines, 0 hits old and new; planted `i.readAllBytes()` flagged by both,
  `Files.readAllBytes(f)` by neither, `allFiles.readAllBytes()` flagged by old only.
- actionlint: upstream `actionlint_1.7.12_checksums.txt` fetched and all four pins compared; the ten probes of
  the Q7 table (cold run, replaced binary, edited marker, truncated marker, `1.7.120` forgery, `1.7.12`
  forgery, deleted binary, two concurrent cold runs, missing `curl`, missing hash tool, fake `Linux/aarch64`,
  fake `Darwin/i386`, extraction failure with `gzip` absent) against
  `SMUSH_TOOLS_DIR=$HOME/.cache/pi-orch/smush/probe-34/al-tools`; `"$BIN" --version | head -3` confirms the real
  first line is the bare `1.7.12`; `ONLY_STEPS=actionlint bash scripts/verify.sh` → `all steps passed`.
- Protocol/registry: `pnpm --filter @smush/protocol build` then the 47-case boolean/size/cycle probe, the
  ui-tree and `jsonValue` depth scans, and the 100 k-key timing runs; `node protocol/capabilities/check.mjs` on
  the real registry (`OK … 53 methods`); the same script and its `31d2d9b^` version against throwaway registry
  files in `~/.cache/pi-orch/smush/probe-34/regprobe` (declared-key `propertyNames`, the eight-shape boolean
  matrix, cyclic `$ref`); a registry scan for `propertyNames`+`properties` co-occurrence (0) and recursive
  `$defs` (23); `bash scripts/regen-sdk-fixture.sh --check`,
  `bash scripts/regen-a2ui-android-fixture.sh --check`, `node scripts/gen-parity-trees.mjs`, `pnpm sdk:check`,
  and four `cmp` runs of the committed artefacts against their twins.
- TS: `pnpm --filter @smush/client --filter @smush/ui --filter @smush/testing --filter @smush/protocol test`
  → 36 / 57 / 94 / 93 pass; `--filter @smush/sdk --filter @smush/runtime --filter @smush/preview` → 57 / 59 /
  124 pass; `pnpm --filter @smush/testing build` then behavioural probes of `storage.keys`, `jobs.list` and
  `files.list` against `packages/testing/dist`.
- Vectors: `go test -v -run TestSharedConfigSchemaVectorsAgreeWithControlPlane` (PASS) and Android's
  `serverVectorsAgreeWithControlPlane` (in the green `ConfigSchemaTest`) are the two enforced runs; the third
  platform was measured with `~/.cache/pi-orch/smush/probe-34/probe-swift-port.mjs`, a line-by-line JS
  transcription of `ReleaseCache.swift:356-449` — 17/73 divergences on the current file, 16/57 on
  `cdc939f^`; **this is a transcription, not a Swift run**, and is labelled as such in Q4.
- CI: `gh api repos/…/actions/runs?per_page=100` and `gh run view --log`/`--log-failed` — Apple core
  `47458676860` (`960b1fc`) **failure** with the autoclosure compile errors `e90a2a3` fixed; Apple core
  `47459991429` (`e90a2a3`) and `47461180723` (`31d2d9b`) **success** with
  `testPropertyNamesAndNotRefuseIncompatibleConfig` passed; at `31d2d9b` Linux core `47461180749`,
  Android `47461180700`, Security and Apple Simulator CI all **success**.
- `gitleaks dir docs/reviews/rereview-34.md --no-banner` → `no leaks found`.
- Not run: `make verify` in full (only the `actionlint` step, to bound the run), `pnpm lint`, Gradle
  instrumentation, and any Apple/Android device path. `pnpm typecheck` fails at HEAD, but only in
  `packages/react/test/coverage2.test.ts` — an **untracked file belonging to another worker**, not part of any
  reviewed commit (`git status --porcelain packages/react` → `?? …`); reported, not touched.
- Deliberately untouched: everything outside this document, including the other workers' in-flight edits in the
  shared tree (`clients/android/app/src/main/.../{AndroidHostUI,DebugScreenshots,DebugTargets,Renderer}.kt` and
  the untracked `internal/*/coverage2_test.go` files) — every reviewed file was read at `HEAD`.
  `docs/reviews/INDEX.md` is outside this worker's file list and was not updated.

## Fixes

Landed on 2026-12-05 by worker `fix-rr34-native` against the reviewed tree; RR34-006+ (none filed) and the
Q1–Q6 narratives above are untouched. Swift/XCTest was **not run locally** (no Apple toolchain on this
machine, no simulator): every Apple statement here is committed source plus a JS transcription of it, and the
Apple core lane is what will actually execute the two new tests.

| id | fix | where |
|---|---|---|
| RR34-001 | `configSubschemaSupported` became `configSchemaSupported`, a full port of `check` for every node it is asked about, root included: the two missing clauses are the bound cross-checks (`minimum`/`maximum` only on number/integer; `minLength`/`maxLength` only on `type:"string"`, finite, integral and ≥ 0 — `isFinite`/`floor` as `ConfigSchema.kt` writes them, which is also `math.Trunc` for n ≥ 0 on the server) and "`default` must satisfy its own schema" (`schema.go:114-120`). The `else if rules["properties"] != nil` test now uses `configSchemaPresent`, i.e. Go's `m[k] != nil` / Kotlin's `presentNotNull`, so an explicit JSON `null` counts as absent on all three. The non-`type`-string keyword set and the 64-node bound are unchanged; `configValue` gained the same depth parameter (`valid(…, depth)` on Android) so the `default`↔`configValue` mutual recursion is bounded, and `updateConfig` now goes through `configValues(_:match:)`, which runs the gate over the whole manifest schema before judging a value — the missing root-level half of the same gap. | `clients/apple/.../ReleaseCache.swift:354-505` |
| RR34-002 | The shared vector file is now a three-platform contract in the machine-enforced sense: `clients/apple/.../Tests/SmushCoreTests/Resources/config-schema-vectors.json` is a byte copy of the Android resource (`cmp` → identical, 73 cases) loaded by `testSharedConfigSchemaVectorsAgreeWithTheAppleHost`, which runs every case through `ReleaseCache.configValues` and asserts the vector's own `valid`, plus the "both keywords are represented" guard `keywords_test.go` applies to the file. `TestSharedConfigSchemaVectorsCopiesAreIdentical` fails the Go suite if the two copies ever differ by a byte (it locates the repo root through `go.mod`, so it runs from any package dir). `Package.swift` needed no change — the test target already declares `.copy("Resources")`. Measured here: a line-by-line JS transcription of the new gate (`.work-fix-rr34-native/swift-mirror.mjs`) answers **73/73 vectors like the control plane**; the same harness against the pre-fix gate (`mirror-old.mjs`) reproduces this review's 17 divergences case-for-case, including `#67 TestSchemaKeywordsDefaultIsChecked/…`, which is the mirror's own cross-check of the transcription. Unverified until the Apple lane runs. | `clients/apple/.../ConfigCacheTests.swift`, `clients/apple/.../Resources/config-schema-vectors.json`, `internal/appconfig/keywords_test.go` |
| RR34-003 | `check` threads a `depth` (root = 1) and refuses past `maxSchemaDepth = 64` with `schema nested deeper than 64 at <path>`; `validate` keeps its 4-argument form and delegates to `validateDepth`, which caps at the same 64 and counts a node's `default` one level below the schema declaring it — the same accounting as `checkSchema` handing `valid` `depth + 1`. So the bound is the same number, on the same recursion, on all three platforms (`MAX_NESTING`, `depth <= 64`). New `TestSchemaKeywordsDepthBoundMatchesHosts` runs 64/65/100/5000-node chains through `not`, `propertyNames` **and** `properties` — all three recursions were unbounded — asserting refusal, `Defaults == nil` and `Validate` → one error at `$`. Consequence: `TestCoverageSchemaDepthBounded` in `coverage_test.go` (outside this brief's file list) asserted the opposite, namely that a 400-level schema is accepted, which is precisely the server-vs-host divergence this row files; its 400-level acceptance was replaced with 64-accepted / 65-refused and the JSON-limit case kept, and the reason is recorded in that test's comment. The review's suggested extra vector (a 65-deep `not` in the shared file) was **not** added: `clients/android/core/src/test/resources/config-schema-vectors.json` is not in this brief's file list and editing it would break the byte-copy test, so the depth bound is pinned by the Go test and by the Swift 64/65 assertion instead. | `internal/appconfig/schema.go`, `internal/appconfig/keywords_test.go`, `internal/appconfig/coverage_test.go` |
| RR34-004 | `readBackoff` now discards a journal whose delay is outside `1..3_600_000` or whose stamp is negative (logged as `… backoff journal journals <n> ms, outside 1..3600000; discarding the window`, same delete-and-re-arm shape as the RR32-005 future stamp), so `backoffActive` can be evaluated as `delay > now - stampedAt` with `0 <= stampedAt <= now` and no addition that can overflow; `recordConflict` clamps before doubling against named constants (`FIRST_BACKOFF_DELAY_MS` 1 s re-arm, `MAX_BACKOFF_DELAY_MS` 1 h), and the kdoc no longer claims every degradation means "the smallest window". Four new cases: `8000000000000000000` / `Long.MAX_VALUE` / `3600001` (inactive, journal deleted, re-armed at `"$t\n1000"`, one diagnosable log each), `0` / `-2` / `Long.MIN_VALUE` (same), a pre-epoch stamp, and the legal edges `1` / `1000` / `3600000` honoured as half-open windows with the ladder continuing to `min(2d, 3600000)`. | `clients/android/app/.../AckProgress.kt`, `clients/android/app/.../AckBackoffJournalTest.kt` |
| RR34-005 | The stream rule is now `(?<!Files)\.readAllBytes\(\)\|\b[A-Za-z_]\w*\.readAllBytes\(\)`: the RR32-001 suggestion restores detection of a receiver whose name ends in `Files` (`allFiles.readAllBytes()`, `cachedFiles.readAllBytes()`), and the union with the lookbehind arm keeps the chained forms the old rule caught (`Files.newInputStream(path).readAllBytes()`, `bufferedReader().readAllBytes()`), which a receiver-name prefix alone would miss. `Files.readAllBytes(path)` stays allowed because the rule needs *empty* parentheses — the comment now states that measured reason instead of the wrong one RR32-001 recorded. Two self-tests plant the strings (`theStreamReadAllBytesRuleCatchesEveryReceiver`, `theStaticFilesReadAllBytesCallStaysAllowed`) and share the matcher with the scan through `reasons(line)`, so a future narrowing fails the suite by name. | `clients/android/core/.../AndroidApiLevelGuardTest.kt` |

Checks run for these five rows:

- Go: `gofmt -l internal/appconfig/` silent; `go vet ./internal/appconfig/` clean; `go build ./...`;
  `flock … go test -p 1 -count=1 ./internal/appconfig/` → `ok 0.715s`;
  `flock … go test -race -count=2 ./internal/appconfig/` → `ok 11.173s`;
  `./internal/releases/` → `ok 1.201s`; `./internal/api/` → `ok 75.864s` (both consume `appconfig` and
  both exercise config schemas, and both were re-run after the depth bound landed).
- Android, locked `--no-daemon` invocations after clearing `test-results`:
  `:core:test :app:testDebugUnitTest :app:lintDebug` → `BUILD SUCCESSFUL in 1m 12s`, and a
  `--no-build-cache :core:test --rerun :app:testDebugUnitTest --rerun` re-execution →
  `BUILD SUCCESSFUL in 20s`. `:core` 180 tests / 0 failures / 0 errors / 6 skipped
  (`AndroidApiLevelGuardTest` now 3 tests, `ConfigSchemaTest` still 7, `serverVectorsAgreeWithControlPlane`
  among them), `:app` 151 / 0 / 0 / 0 (`AckBackoffJournalTest` 7 → 11), lint report
  `0 errors, 18 warnings` with no entry in a file this fix touched.
- Vectors: `cmp` of the two copies → identical; the JS mirror of the new Swift gate → `73 vectors, 0
  mismatches`; the same mirror against the pre-fix gate → `17 mismatches`, the same 17 names this review
  lists; `.work-fix-rr34-native/mirror-test-cases.mjs` replays the new Swift test's own planted shapes
  through the mirror → `26 planted shapes, 0 problems; chain64=true chain65=false`.
- `gitleaks dir` on the ten changed/added files → no leaks found. No `protocol/capabilities/*.json` change,
  so no fixture or SDK regeneration was due.
- Not run: Swift/XCTest (no toolchain here), `make verify`, `pnpm` suites (nothing in this diff is
  TypeScript or Go-protocol facing).
