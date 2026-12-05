reviewer = pi flash worker (independent; did not write the fix) — source review + local Android lint/unit-test execution
date = 2026-12-04
commits under review = 85651c3 (RR28-001 fix, `AckProgress.kt` only) on top of 3bbd619 (the HEAD rereview-28 reviewed)
finding under re-review = RR28-001 (High, from docs/reviews/rereview-28.md)

# Independent re-review 32

Scope: the RR28-001 fix in `85651c3` — the Android conflict-backoff journal read was
`java.nio.file.Files.readString` (not an Android platform method; `runCatching` swallowed the resulting
`NoSuchMethodError`, so the backoff added for RR26-002/RR27-001 never engaged on a device) and the fix
replaces it with `String(Files.readAllBytes(...), Charsets.UTF_8)`. Beyond the fix itself: an audit of every
other API-26-unsafe call hidden by `runCatching` / `catch (Throwable)` in the Android client, a fresh
`:app:lintDebug` NewApi run, and the conflict/backoff unit tests. No emulator, device, simulator or
instrumented run was performed — every statement about runtime behaviour is derived from the platform API
reference, the lint database, or the source.

## Verdict on RR28-001 — CLOSED

The fix is correct, minimal, and complete for the defect as filed. The backoff path is now composed entirely
of methods the Android platform provides at minSdk 26, and CI's lint gate (the tool that caught the defect)
is green.

**The change** (`git show 85651c3 -- clients/android/app/src/main/kotlin/com/smush/app/AckProgress.kt`):
two hunks, `backoffActive` (`AckProgress.kt:45`) and `recordConflict` (`:51`), each replacing
`Files.readString(path)` with `String(Files.readAllBytes(path), Charsets.UTF_8)`. Nothing else in the file
changed; no other file in the client needed the same substitution (see the sweep below).

**End-to-end read of the path, writer → reader:**

- *Writer*: `recordConflict` (`:49-55`) computes `delay` and calls the private `atomicWrite` (`:100-119`) with
  content `"$now\n$delay"` (two lines, no trailing newline). `atomicWrite` goes through
  `io.write(temp, content.toByteArray())`; the production `io` is `RealCacheIo`
  (`core/.../ReleaseCache.kt:20-34`, wired at `HostRepository.kt:76` `cacheIo: CacheIo = RealCacheIo`), whose
  `write` is `Files.write(path, bytes)` — API 26 — and the bytes come from Kotlin's default charset, which is
  UTF-8 on Android. The temp file is fsynced and moved with `ATOMIC_MOVE` + `REPLACE_EXISTING`, so the
  backoff journal is never torn.
- *Reader*: `backoffActive` (`:44-47`) decodes the same bytes with an explicit `Charsets.UTF_8` — the same
  convention the rest of the module uses for journals (`:72`, `:201`, `HostRepository.kt:337`, `:876`,
  `:885`, `AndroidHostUI.kt:835`). No charset mismatch: the content is always ASCII digits anyway.
  `split('\n').map { it.toLong() }` therefore yields exactly `[now, delay]` and
  `parts.size == 2 && now < parts[0] + parts[1]` is the window test.
- *Progression*: because `recordConflict` re-reads line 2 of the existing file (`:51`) before doubling
  (`if (old <= 0) 1000L else (old * 2).coerceAtMost(3600000L)`), the sequence is 1 s → 2 s → 4 s → … → 1 h cap,
  i.e. exactly the RR26-002/RR27-001 design, now reachable. A malformed/unreadable journal gives
  `getOrDefault(0L)` → the window re-arms at 1 s (fail-safe in the direction of a *smaller* window, not of a
  hot loop, and only reachable via a corrupt file the writer itself cannot produce).
- *Failure of the write* is **not** swallowed: `atomicWrite` throws `AckJournalException`, the only two call
  sites are inside `ack(...)` whose outer `catch (e: Exception)` (`HostRepository.kt:655`) converts it to
  `AckRequestException` → `errors.add(...)` — the sync fails loudly instead of silently re-acking.
- *API availability*: `Files.readAllBytes` is documented "Added in API level 26" in the Android reference
  (https://developer.android.com/reference/java/nio/file/Files — fetched for this review; the class summary
  also lists **no** `readString`/`writeString`, which is why the old code had no API level at all and only
  the desugaring-revision note). `Files.readAllBytes` appears in the same `:core` production file at 14 sites
  (e.g. `ReleaseCache.kt:41`) and in `HostRepository.kt:337`/`:876` — a call shape already shipping.
- *Swallowing is still there, now over a safe call*: `runCatching` catches `Throwable`, so a
  `NoSuchMethodError` would still be masked — the fix removes the missing method rather than the masking.
  With API 26 verified by the platform reference plus lint, there is nothing left to mask on this path;
  `NoSuchFileException` (first conflict) is an `Exception` and the `?: return false` / `getOrDefault(0L)`
  degradation is intended.
- *Call site*: `HostRepository.kt:660` `if (progress.backoffActive(sequence, deps.clock())) continue` sits
  before grant publication/install for the app, and `:652` records the conflict; `deps.clock()` defaults to
  `System::currentTimeMillis` (`:74`), so the window is real wall-clock. Nothing else in the client reads or
  writes `ack-backoff-*` (grep: only `AckProgress.kt:45`/`:50`).

**Evidence that the gate is green (Q3):**

- `:app:lintDebug` → `BUILD SUCCESSFUL in 56s`; report footer `0 errors, 28 warnings`; **0 `NewApi`** issues.
  Issue census from `app/build/reports/lint-results-debug.xml`: 28 × `severity="Warning"` —
  12 `UseKtx`, 9 `UseTomlInstead`, 2 `ApplySharedPref`, 2 `QueryPermissionsNeeded`, 1 each
  `MissingPermission`, `MissingApplicationIcon`, `ModifierFactoryExtensionFunction`. The rereview-28 CI
  failure (2 × `NewApi` at `AckProgress.kt:45`/`:51`) is gone.
- `:app:testDebugUnitTest --tests '*AckRobustness*'` (no test *class* matches `*Conflict*`; `AckRobustnessTest`
  is the class that owns the conflict/backoff coverage) after `rm -rf app/build/test-results` →
  `BUILD SUCCESSFUL`, `tests="17" skipped="0" failures="0" errors="0"`, including
  `noStatusConflictAgainstActivatingServerStopsWithoutTerminal` (whose second sync asserts the backoff window
  suppresses the retry) and `noStatusDoubleRollbackConflictClosesWithoutRetrying`.
- Wider, same lock: `:app:testDebugUnitTest` + `:core:test` → app 25 classes / **140 tests / 0 failures / 0
  errors**, core 31 classes / **177 tests / 0 failures / 0 errors / 6 skipped**; `AndroidApiLevelGuardTest`
  1/0/0. No `^e:` and no `BUILD FAILED` in any of the three logs.
- The tests genuinely exercise the production path: `AckRobustnessTest.makeDeps` (`:261-272`) does not override
  `cacheIo`, so `AckProgress` runs against `RealCacheIo` and real `Files.readAllBytes`, and the backoff file is
  written under the fixture's temp dir. JVM execution cannot prove API-26 availability (desktop JDK has both
  old and new methods) — that is what the lint run above is for.

## Q2 — sweep for other non-API-26 calls in the Android client

`coreLibraryDesugaring` / `desugar` appears **nowhere** in the build (grep over
`clients/android/**/*.kts|*.gradle|*.toml|*.properties` → no match; `app/build.gradle.kts` and
`quickjs/build.gradle.kts` both set `minSdk = 26`, `:core` is a plain Kotlin/JVM module on
`jvmToolchain(21)`). So nothing is backported and only platform-API-26 `java.*` plus the Kotlin stdlib are
safe. Hits and their disposition:

| API | where | verdict |
|---|---|---|
| `Files.readString` / `Files.writeString` | production main sources: **0 occurrences** after the fix (`grep -rn 'readString\|writeString' clients/android/*/src/main` → no match, `:core` and `:app` alike; the only surviving literal is the guard test's own regex at `AndroidApiLevelGuardTest.kt:15`); `core/src/test`: `ReleaseVerifierTest.kt:30,36,39,40,43,49,50,81`, `RealServerReplayTest.kt:108`, `OutboxServerRestartTest.kt:166`, `AppDataIsolationTest.kt:64,97,103,105,120,144,149,513,516`; `app/src/test`: `AckRobustnessTest.kt:191,196,627,669,709,749,813,953-955`; `app/src/androidTest`: `AppDataIsolationInstrumentedTest.kt:454,457`, `HostUiInstrumentedTest.kt:282-284` | **Safe in JVM tests** (`:core:test` / `:app:testDebugUnitTest` run on the desktop JDK and never touch the device runtime). **Unsafe in `androidTest`** — see RR32-003. |
| `Path.of(...)` | production: none; `core/src/test`: `RealServerReplayTest.kt:108`, `OutboxServerRestartTest.kt:166` | Safe (JDK-only tests); guarded for main sources by `AndroidApiLevelGuardTest`. |
| `List.of` / `Set.of` / `Map.of` / `Map.ofEntries` | none anywhere in the client (the many `listOf(...)` hits are Kotlin stdlib) | Safe. |
| `String.repeat(n)` (JDK 11), `String.lines()` (JDK 11), `String.strip()`/`isBlank()` (JDK 11), `CharSequence.chars()` | no hits in main sources. The `.isBlank()` sites (`ApiClient.kt:212`, `ServerCapabilityClient.kt:160`, `RefreshCoordinator.kt:65`, `CapabilityBroker.kt:797`, `AndroidHostUI.kt:831`) resolve to the **Kotlin stdlib** `CharSequence.isBlank()` (`kotlin-stdlib.jar` → `StringsKt`), not `java.lang.String.isBlank()`; same for `takeIf { it.isNotBlank() }` | Safe. Distinguishable by eye and by lint: lint reports zero `NewApi`/`InlinedApi`, so no Java-side overload is in play. |
| `Optional.isEmpty()` | no `Optional` import anywhere in main sources | Safe (absent). |
| `InputStream.readAllBytes()` / `transferTo()` (API 33) | no hits in main sources; the only stream reads are `Files.readAllBytes(path)` (static, API 26), `Channels.newInputStream(...)` + channel reads (`AppFiles.kt:541,552`, `CapabilityBroker.kt:841`) and `socket.getInputStream().read()` (`app/src/debug/.../OutboxKillWriterActivity.kt:81`) | Safe. The `AndroidApiLevelGuardTest` regex is broader than its comment — see RR32-001. |
| `java.time` | `Instant.now()` / `Instant.ofEpochMilli()` / `Instant.parse()` / `toEpochMilli()` (`TrustRotations.kt:11,29`, `OutboxBridge.kt:42-43`, `ApiClient.kt:68` with `ZonedDateTime.parse` + `DateTimeFormatter.RFC_1123_DATE_TIME`, `AppFiles.kt:221,249,434`, `CapabilityBroker.kt:444,479`, `HostRepository.kt:203`, `DebugTargets.kt:41`); no `toPartialInstant`, `Duration.compareTo`, `ZoneId.of(String, Set)`, `Stream` collectors | Safe — the `java.time` base API (including `ZonedDateTime` and `DateTimeFormatter`) landed with API 26, which is exactly the floor here; no desugaring needed. |
| other `java.nio.file` in production | `Files.createDirectories/createTempFile/createTempDirectory/write/move/deleteIfExists/exists/notExists/isRegularFile/isDirectory/isSymbolicLink/readSymbolicLink/size/readAllBytes/readAttributes/setLastModifiedTime/getLastModifiedTime/list/walk/newByteChannel/newDirectoryStream/newInputStream/newOutputStream`, `FileChannel.open`, `SecureDirectoryStream`, `StandardCopyOption`, `LinkOption` (33 distinct call shapes; counts: 14 `readAllBytes`, 14 `deleteIfExists`, 13 `isRegularFile`, 12 `exists`, 8 `size`, 8 `isDirectory`, 5 `readAttributes`, 5 `list`, 5 `createDirectories`, 4 `move`, 3 `walk`, 3 `newByteChannel`, 3 `createTempFile`, 2 `newDirectoryStream`, 2 `isSymbolicLink`, 1 each `write`/`setLastModifiedTime`/`getLastModifiedTime`/`createTempDirectory`) | All API 26 (`FileChannel.open` is API 24). Safe, and independently confirmed by the zero-NewApi lint report. |

No additional API-26-unsafe call hidden behind `runCatching`/`catch (Throwable)` was found in production code.
The only real residual of this class is in `androidTest` (RR32-003) and in the guard test's own shape
(RR32-001).

## Q4 — `runCatching` swallowing `Error` elsewhere, with severity

`runCatching` catches `Throwable` by contract, so every site below masks `NoSuchMethodError` /
`NoClassDefFoundError` / `OutOfMemoryError` as well as `Exception`. There are ~110 sites in main sources; the
ones where the masked failure changes a safety-relevant decision are listed. None currently masks a real
missing-method bug (Q2's sweep is clean for production code), so every severity below is *latent*, not active.

| file:line | what a swallowed `Error` does | severity |
|---|---|---|
| `app/AckProgress.kt:45` | `backoffActive` → `false`: hot-loop retry returns (the RR28-001 failure mode, now over an API-26-safe call) | Medium (latent; guarded by CI lint) |
| `app/AckProgress.kt:51` | `recordConflict` → `old = 0`: delay resets to 1 s every sync, cap unreachable | Medium (latent) |
| `app/HostRepository.kt:337` | launcher-role journal → `false`: the launcher app silently loses its role on the next paint | Medium (latent) |
| `app/HostRepository.kt:804` | "was the activation actually committed?" → `false`: a committed deployment can be reported `failed` to the server | Medium (latent) |
| `app/BootHealth.kt:15` | a `fatal` message or the first `ui.commit` is dropped: boot health never fails *and* never marks rendered — boot watchdog disabled in both directions | Medium (latent) |
| `app/AndroidHostUI.kt:500` | the thrown value is re-propagated via `completeExceptionally`, so nothing is lost — but an `Error` surfaces to the caller as a `CapabilityException`-shaped failure | Low |
| `app/AndroidHostUI.kt:753`, `:308` | `onFailure` maps to `UNAVAILABLE` / completes the permission future null — an `Error` looks like a missing Activity feature | Low |
| `app/ScheduledNotificationReceiver.kt:196` | a lost notification, no crash, no signal | Low |
| `app/AckProgress.kt:28,112,182`, `HostRepository.kt:691,699,707,736,799,817` | logging-only or best-effort delete; correct by design | Info |
| `core/ReleaseCache.kt:96` | a `java.nio` failure in the legacy-state probe reads as "unparseable" → the file is **quarantined** (fail-closed, data preserved in quarantine) | Low |
| `core/ReleaseCache.kt:163` | `verifyCached` swallowed → candidate skipped; a sha256-named dir is then quarantined (fail-closed) | Low |
| `core/AppFiles.kt:202,243,251,264` | quota accounting reads 0 bytes / delete is a no-op | Low |
| `core/ApiClient.kt:67,88,215,484-485`, `CapabilityBroker.kt:444,1266`, `Outbox.kt:38`, `DebugSessionClient.kt:103,188,291,331,473,1047`, `RefreshCoordinator.kt:21`, `app/DebugTargets.kt:156-179`, `app/PairingLink.kt:45,66,75,88`, `app/HostBridge.kt:136,151,166,167`, `app/MainActivity.kt:111,364,534,645,656,702` | parse/encode/diagnostics with a documented fallback value | Info |
| `catch (t: Throwable)` blocks (`core/ServerCapabilityClient.kt:118,150`, `core/CapabilityBroker.kt:226,782`, `app/SqliteTx.kt:18,24`, `core/AppFiles.kt:346`) | these *rethrow* rather than swallow, but `mapError`'s `else -> CapabilityException("INTERNAL", …)` (`ServerCapabilityClient.kt:537`) relabels an `Error` as a capability failure, and `AppFiles.kt:346` rethrows after `close()` (cause preserved) | Low (misclassification, not suppression) |

Structural suggestion for the whole class (RR32-001): make the backoff-relevant reads distinguish
"absent/corrupt" from "the platform is missing a method" — e.g. `try { … } catch (e: Exception) { … }` + an
explicit `catch (e: Error) { throw e }`, or a shared `readUtf8(path)` helper that only catches `IOException`,
so a future JDK-only API cannot silently disable a safety mechanism again.

## Findings

| id | Sev | file:line | finding | suggested fix |
|---|---|---|---|---|
| RR32-001 | Medium | `core/src/test/kotlin/com/smush/core/AndroidApiLevelGuardTest.kt:23,18` | The repo's only cross-cutting API-level guard scans `File("src/main")` under the `:core` module directory (it hard-errors otherwise), so it does **not** cover `:app` — the module that actually contained RR28-001 and the module that ships the host. Its `\.readAllBytes\(\)` rule is also over-broad: it matches `Files.readAllBytes(path)` too, which is API 26 and already used 14× in `:core` main sources, so the safe replacement the RR28-001 fix chose would itself fail this guard if anyone put it in `:core`. CI lint covers only `:app` (`.github/workflows/android.yml:63` runs `:app:lintDebug`), so a `:core` main-source regression has exactly one gate and it is this test. | Scan `../app/src/main`, `../core/src/main`, `../quickjs/src/main` (walk from the repo's `clients/android` root, resolved robustly) and narrow the stream rule to `Regex("""\b[A-Za-z_]\w*\.readAllBytes\(\)""")` / `\.transferTo\(` while explicitly allowing `Files.readAllBytes(`, so the guard cannot block the very call the fix adopted. |
| RR32-002 | Low | `app/src/test/kotlin/com/smush/app/AckRobustnessTest.kt:442-470,732-770`; `app/src/main/kotlin/com/smush/app/AckProgress.kt:49-55` | The fix is verified only by lint plus two *behavioural* suppression tests. No test asserts the `ack-backoff-<n>` journal itself, so neither the doubling (`1000 → ×2 → cap 3 600 000`) nor the window arithmetic has a regression pin: a change that re-arms 1 s forever (the exact on-device symptom RR28-001 had, arriving by a different route) would keep every current test green, because the suppression tests use real wall-clock `System.currentTimeMillis` and only ever observe the first window. | Add a direct `AckProgress` unit test (temp dir, `RealCacheIo`, injected `now`): `recordConflict(7, t)` → file `"<t>\n1000"`; repeat → `"<t'>\n2000"`; 12 repeats → `3600000`; `backoffActive(7, t + 999) == true`, `(t + 1000) == false`; corrupt file → `false` + re-arm at 1000. Also pin the charset by writing with the production `atomicWrite` and reading with an explicit UTF-8 decode. |
| RR32-003 | Low | `app/src/androidTest/kotlin/com/smush/app/AppDataIsolationInstrumentedTest.kt:454,457`; `app/src/androidTest/kotlin/com/smush/app/HostUiInstrumentedTest.kt:282-284` | Instrumented (on-device) sources call `Files.write/readAllBytes` with **no charset** and `Files.writeString`/`readString`/`createDirectories`. `Files.writeString`/`readString` are not platform methods at minSdk 26, so those two test classes throw `NoSuchMethodError` on any device below the 36.1 desugaring baseline — i.e. the same bug class as RR28-001, sitting in the tests meant to prove device behaviour. Today it is invisible: no CI workflow runs `connectedAndroidTest` (grep `connected` over `.github/workflows/` → no match), and lint does not flag androidTest sources (the report above has none). It would first bite the moment someone adds an instrumentation lane or runs the suite manually. | Replace with `Files.write(p, text.toByteArray(Charsets.UTF_8))` / `String(Files.readAllBytes(p), Charsets.UTF_8)`, and extend the RR32-001 guard to `src/androidTest`/`src/debug` so the device-facing test code is held to the same floor as production code. |
| RR32-004 | Low | `app/src/main/kotlin/com/smush/app/AckProgress.kt:177-180` | Still open from rereview-28's notes (not re-fixed here): `sweep()` never deletes `ack-backoff-<n>` — the name starts with `ack-` but `removePrefix("ack-")` yields `backoff-<n>`, which is not a number, so the guard rejects it. One small file leaks per conflicted-and-superseded sequence per app dir, and a recycled sequence number would inherit a stale window. | Add `val olderBackoff = name.removePrefix("ack-backoff-").toLongOrNull()?.let { it < current } == true` to the deletion predicate (plus one case in `committedInstallSweepsOldAckJournalsAndTempFiles`). |
| RR32-005 | Low | `app/src/main/kotlin/com/smush/app/AckProgress.kt:53` + `HostRepository.kt:652,660` | The backoff window is stamped from wall-clock `System.currentTimeMillis`. Once a conflict has been journaled, the file's `now` is never cleared, so a host clock set far ahead (or a user-manually-dated device) parks that deployment behind a window the corrected clock cannot reach until it catches up — the app is skipped every sync with no user-visible reason. Newly *reachable* because the fix made the backoff live on device; pre-existing in design. | Use a monotonic base (`SystemClock.elapsedRealtime`) for the window, or compare against min(now, last-seen) and reset the journal when the wall clock moves backwards. |

No Critical or High finding. The fix itself introduced nothing new: it is a two-line substitution with no
behavioural change on the JVM (the unit suites are green at the same counts as before plus new tests landed
since rereview-28), and it removes the two lint errors that had Android CI red at `3bbd619`.

## Notes

- Reviewer independence: I wrote none of the fix; my only file is this document. `git status --porcelain`
  shows other workers' untracked `internal/*/coverage*_test.go` files in the shared tree; none were touched,
  and no Android file was edited.
- "Executes on API 26" is argued from the platform reference (readAllBytes = API 26), the call sites already
  in production use, and a clean lint database — **not** from a device run. No emulator was started and none
  of the instrumented tests were executed (and per RR32-003 two of them could not pass below API 36.1 today).
- `--tests '*Conflict*'` matches no test *class* in `:app`; `AckRobustnessTest` (17 tests, all conflict/ack
  paths) is the closest covering class and is what was run, per the brief's fallback wording. Test results
  were deleted before the run so no stale XML could be read.
- The commit message's "131/0" app figure is now 140/0 in this tree, i.e. the app suite grew since; core is
  177/0 with 6 skipped, matching the rereview-28 claim.
- `Files.readString`'s absence from the Android `Files` class summary (fetched for this review) is the cleanest
  statement of why RR28-001 happened: the method is only reachable through the core-library desugaring
  artifact, which this project never enables. The residual hazard is structural (Q4): the codebase's idiom is
  `runCatching { … }.getOrNull()/getOrDefault(…)`, which is exactly the shape that turns a hard
  `NoSuchMethodError` into a silent policy downgrade. RR32-001 + a narrow `readUtf8` helper would remove the
  class of bug rather than this instance.
- `docs/reviews/INDEX.md` was not updated (outside this worker's file list).

## Checks

- `git show 85651c3 -- clients/android/app/src/main/kotlin/com/smush/app/AckProgress.kt` — the two-hunk diff
  quoted above; `git show --stat` confirms the only Kotlin file in the commit is `AckProgress.kt`.
- Read end to end: `AckProgress.kt` (all 298 lines), `HostRepository.kt:600-700` (ack/backoff call sites,
  `deps.clock`, `cacheIo` wiring), `core/ReleaseCache.kt:1-40` (`CacheIo`/`RealCacheIo`),
  `app/build.gradle.kts` (minSdk 26, no desugaring), `core/build.gradle.kts`, `quickjs/build.gradle.kts`,
  `clients/android/settings.gradle.kts`, `AndroidApiLevelGuardTest.kt`, `AckRobustnessTest.kt:1-60,180-205,261-272,442-470,732-770,931-966`,
  `.github/workflows/android.yml:63`.
- Grep sweep (all over `clients/android`, excluding `**/build/**`): `Files\.`, `readString|writeString`,
  `Path\.of(`, `(List|Set|Map)\.of(`, `\.repeat\(|\.lines\(\)|\.strip\(\)|\.chars\(\)`, `Optional`,
  `\.readAllBytes\(\)|\.transferTo\(|InputStream`, `java\.time|Instant|ZonedDateTime|DateTimeFormatter`,
  `coreLibraryDesugaring|desugar`, `runCatching`, `catch \(.*Throwable`, `backoff|onflict`,
  `connected` in `.github/workflows/` — tables in Q2/Q4 record the results.
- `grep -rn 'readString\|writeString' clients/android/*/src/main` → **no output** (exit 1): zero occurrences of
  the API-incompatible pair left in any module's production sources.
- `cd clients/android && rm -rf app/build/test-results app/build/reports && env JAVA_HOME=~/.local/share/smush-tools/jdk ANDROID_HOME=~/.local/share/smush-tools/android-sdk flock ~/.cache/pi-orch/smush/gradle.lock ./gradlew --no-daemon :app:lintDebug`
  → `BUILD SUCCESSFUL in 56s`; `lint-results-debug.txt` footer `0 errors, 28 warnings`;
  `grep -c NewApi lint-results-debug.xml` → `0`; severity census = 28 × Warning.
- `… flock … ./gradlew --no-daemon :app:testDebugUnitTest --tests '*AckRobustness*'` (after clearing
  `app/build/test-results`) → `BUILD SUCCESSFUL`; `TEST-com.smush.app.AckRobustnessTest.xml`:
  `tests="17" skipped="0" failures="0" errors="0"`.
- `… flock … ./gradlew --no-daemon :app:testDebugUnitTest :core:test` → `BUILD SUCCESSFUL`;
  app 140 tests / 0 failures / 0 errors / 0 skipped; core 177 tests / 0 failures / 0 errors / 6 skipped;
  `AndroidApiLevelGuardTest` 1/0/0. `grep -E '^e: |BUILD FAILED|FAILURE'` over all three logs → no match.
- https://developer.android.com/reference/java/nio/file/Files — `Files.readAllBytes` "Added in API level 26";
  `Files` summary contains no `readString`/`writeString` (shaped the RR28-001 verdict and RR32-003).

## Fixes

Applied by the `fix-rr32` worker on top of `02e0ec7`. No emulator, device or instrumentation run was
performed — `androidTest` changes are compile-verified only.

- **RR32-001 (Medium)** — `clients/android/core/src/test/kotlin/com/smush/core/AndroidApiLevelGuardTest.kt`
  now scans every device-facing source root instead of just `:core` main: `../core/src/main` and
  `../app/src/main` are **required** (a missing one aborts the test with `error(...)`, so a moved module
  cannot turn the guard into a silent pass), plus `../quickjs/src/main`, `../app/src/debug` and
  `../app/src/androidTest` when present. The stream rule is narrowed to
  `Regex("""(?<!Files)\.readAllBytes\(\)""")`, so the API-26 static `Files.readAllBytes(path)` the RR28-001
  fix adopted is allowed while `input.readAllBytes()` (API 33) is still rejected; `\.transferTo\(` and the
  `Files.readString`/`Files.writeString` rule are kept. The test was renamed
  `mainSourcesAvoidJdkApisMissingOnAndroidMinSdk` → `deviceSourcesAvoidJdkApisMissingOnAndroidMinSdk`.
  No workflow change: `:core` is a plain Kotlin/JVM module (`core/build.gradle.kts` applies only
  `kotlin.jvm` + `serialization`), so it has no lint task —
  `./gradlew --no-daemon :core:tasks --all` lists no lint task (the only `grep -i lint` hit is the
  substring in `buildKotlinToolingMetadata`) and `.github/workflows/android.yml` was left alone.
  Proof: `… flock ~/.cache/pi-orch/smush/gradle.lock ./gradlew --no-daemon --no-build-cache --rerun-tasks :core:test`
  → `BUILD SUCCESSFUL`, `TEST-com.smush.core.AndroidApiLevelGuardTest.xml` `tests="1" failures="0" errors="0"`.
  Coverage of the new roots was measured independently with the same patterns over the real tree
  (`jdk/bin/jshell` probe): 62 `.kt` files scanned (core/main 22, app/main 20, quickjs/main 1,
  app/debug 1, app/androidTest 18), 0 hits; a planted `i.readAllBytes()` / `Files.writeString(p,"x")` pair
  was reported while the planted `Files.readAllBytes(f)` was not.
- **RR32-002 (Low)** — new `clients/android/app/src/test/kotlin/com/smush/app/AckBackoffJournalTest.kt`
  (7 tests) pins the `ack-backoff-<n>` journal directly against `RealCacheIo` in a `TemporaryFolder` with an
  injected `now`: first conflict → `"<now>\n1000"` (and the bytes are pure ASCII digits + one newline, so no
  platform charset can distort it); doubling 1000 → 2000 → … → 3 600 000 and the cap holding at the 13th and
  14th conflict; half-open window arithmetic (`active` at `stamp+delay-1`, `inactive` at `stamp+delay`);
  per-sequence isolation; corrupt journal → `backoffActive == false` and re-arm at 1000. No clock seam was
  needed: `recordConflict`/`backoffActive` already take `now` as a parameter.
  Proof: `… :app:testDebugUnitTest` → `TEST-com.smush.app.AckBackoffJournalTest.xml`
  `tests="7" failures="0" errors="0"`.
- **RR32-003 (Low)** — `app/src/androidTest/kotlin/com/smush/app/AppDataIsolationInstrumentedTest.kt`: the
  three `String(Files.readAllBytes(...))` sites (166-168, 457) now pass `Charsets.UTF_8` and the journal write
  at 454 uses `.toByteArray(Charsets.UTF_8)`; `HostUiInstrumentedTest.kt` needed no change — it already had
  `Charsets.UTF_8` on its single `Files.write` and contains no `readString`/`writeString` (the finding's
  `Files.writeString`/`readString` pair is gone from both files in this tree; the residual defect was the
  omitted charset). Both androidTest files are now also covered by the RR32-001 guard.
  Proof: `… flock … ./gradlew --no-daemon :app:compileDebugAndroidTestKotlin` → `BUILD SUCCESSFUL`, no `^e:`
  line (no emulator here: the classes were compiled, never executed; no device result is claimed).
- **RR32-004 (Low)** — `AckProgress.sweep` gained the `olderBackoff` predicate
  (`name.startsWith("ack-backoff-") && name.removePrefix("ack-backoff-").toLongOrNull()?.let { it < current } == true`)
  to its deletion condition, so a superseded conflict window no longer leaks one file per sequence and a
  recycled sequence number cannot inherit a stale window; `committedInstallSweepsOldAckJournalsAndTempFiles`
  seeds `ack-backoff-0` (deleted) and `ack-backoff-9` (kept) and asserts both.
  Proof: `… :app:testDebugUnitTest` → `TEST-com.smush.app.AckRobustnessTest.xml`
  `tests="17" failures="0" errors="0"`.
- **RR32-005 (Low)** — chose the **clamp**, not the monotonic base, in `AckProgress`: a shared
  `readBackoff(sequence, now)` returns the journal only when its stamp is not in the future; a future stamp
  means the wall clock moved backwards through it, so the window is unusable — the journal is deleted, a
  host-log line says so, `backoffActive` returns `false` and the next conflict re-arms at 1 s. Rationale
  (in the kdoc): `SystemClock.elapsedRealtime` restarts at zero on reboot, so a journaled window would be
  meaningless exactly in the restart case the journal exists to survive, and `HostDeps.clock` is the same
  wall clock the rest of the ack path and grant expiry (NATIVE-001) use.
  Proof: `AckBackoffJournalTest.journalStampedInTheFutureIsDiscardedInsteadOfParkingTheSequence` and
  `aJournalStampedNowSurvivesTheSameReading` → both pass in the run above.

Combined gate run (fresh `rm -rf app/build/test-results core/build/test-results app/build/reports`, then one
locked invocation each):
`:core:test :app:testDebugUnitTest :app:lintDebug :app:compileDebugAndroidTestKotlin` → `BUILD SUCCESSFUL`;
`:core:test :app:testDebugUnitTest` re-run with `--no-build-cache --rerun-tasks` (45 actionable tasks: 45 executed)
→ `:core` 31 classes / 177 tests / 0 failures / 0 errors / 6 skipped, `:app` 26 classes / **147 tests / 0 failures
/ 0 errors / 0 skipped** (140 before this change, +7 from `AckBackoffJournalTest`);
`lint-results-debug.txt` footer `0 errors, 28 warnings`, `grep -c NewApi lint-results-debug.xml` → `0`
(census unchanged from the review: 12 `UseKtx`, 9 `UseTomlInstead`, 2 `QueryPermissionsNeeded`,
2 `ApplySharedPref`, 1 each `MissingPermission`, `MissingApplicationIcon`, `ModifierFactoryExtensionFunction`).
`grep -E '^e: |BUILD FAILED|FAILURE'` over all logs → no match. `gitleaks dir <each changed file> --no-banner`
→ `no leaks found` for all five. `scripts/actionlint.sh` not run: no workflow file was touched.
