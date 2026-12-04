# Testing real process death for the Android SQLite outbox

Researched 2026-12-03 from public sources: AOSP `frameworks/base` `ActivityManagerShellCommand.java` /
`ActivityManagerService.java` / `ProcessList.java` (branch `main`, fetched as base64 from
`android.googlesource.com`), SQLite docs (`wal.html`, incl. the 2026 "WAL-reset bug" section), Android developer
reference (`UiDevice`, `SQLiteDatabase`, `AndroidJUnitRunner`, `AndroidJUnitRunner`/Orchestrator guide), the AOSP
instrumentation guide, and `reactivecircus/android-emulator-runner` behaviour already recorded in
`docs/research/android-emulator-ci.md`. Research only — **no code was changed, no test was written, no emulator was
started**; everything marked *expected* is a prediction, not an observation.

Why: `NATIVE-013` (`docs/reviews/rereview-4.md:234-247`, `docs/reviews/rereview-5.md:52-53`,
`docs/reviews/status-gap-audit.md:113`) is still only "partially fixed" because the durability claim rests on tests
that do not kill a process and do not talk to a real server. `OutboxKillTest`
(`clients/android/app/src/androidTest/kotlin/com/smush/app/OutboxKillTest.kt`) is *close* — it really does SIGKILL a
second app process that holds the same SQLite file — but it (a) kills only **after** the enqueue transaction has
committed and never during the send half of a flush, (b) replays against an in-test fake sender, so the
"exactly-once after crash" claim is about a fake server, not the Go server or even an HTTP boundary, and (c) never
proves that the *main* process — the one that owns `HostRepository`'s `@Volatile sharedOutbox` singleton and the
`generations` map (`clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt`, `Companion.outbox()`) — can
die and rebuild that state from disk.

Tree state while this was written: `:core` already has `RealServerReplayTest.kt`, driven by `scripts/testserver` and
the `SMUSH_TESTSERVER_DESCRIPTOR` file that the `build` job of `.github/workflows/android.yml` writes, and
`SqliteOutboxStore.kt` is being edited concurrently by another worker. Citations inside those files are by symbol, not
by line, and §5.3 builds on the testserver that already exists instead of proposing a second one.

## Bottom line

1. **`am force-stop` is the only supported way to kill the *whole* app package, and it is unusable from inside a
   running instrumentation test of that same package** — instrumentation runs *inside* the app process
   ([AOSP: Instrumentation tests](https://source.android.com/docs/core/tests/development/instrumentation)), and
   `force-stop` maps to `IActivityManager.forceStopPackage()`
   (`ActivityManagerShellCommand.java:780`, `:1621`), which kills *every* process of the package including the
   runner. That is exactly the bug Salesforce hit and fixed by *not* using `force-stop` in-test
   ([commit `5121394`](https://github.com/forcedotcom/SalesforceMobileSDK-Android/commit/5121394cca599acf1ffdc581ab577fb3ad5fc581)).
   ⇒ force-stop belongs **between two instrumentation invocations, driven by the host shell**, not inside a test.
2. **`am kill <pkg>` is safe and cheap and is still a real OS process death.** It maps to
   `killBackgroundProcesses()`, which (i) allows a caller whose *app id equals the target's* without any permission
   (`ActivityManagerService.java:3667` — so the app can kill itself; shell can too) and (ii) only kills processes
   whose `setAdj >= SERVICE_ADJ (500)` (`ProcessList.java:2971` → `:3097-3102`, `SERVICE_ADJ = 500` at `:238`), so a
   visible/foreground or actively-instrumenting process is skipped. It kills with SIGKILL and, unlike force-stop,
   leaves the task/Recents entry intact. Use it to kill a *backgrounded* main process from a helper process.
3. **`pm clear` must never appear in this test.** It wipes `/data/data/<pkg>` (databases, `-wal`, prefs) — the exact
   state under test. The same trap applies to Android Test Orchestrator's `clearPackageData "true"`
   ([AndroidJUnitRunner guide](https://developer.android.com/training/testing/instrumented-tests/androidx-test-libraries/runner)),
   which "pm clear"s after each invocation. Our repo does **not** enable Orchestrator
   (`clients/android/app/build.gradle.kts` sets only `testInstrumentationRunner`), so we are safe today; keep it that
   way for these tests, and note that the *other* Orchestrator property — each test gets its own fresh app process —
   is precisely what makes a "cold restart between two test classes" free if we ever enable it without clearing data.
4. **`ActivityScenario.recreate()` is not process death.** It re-runs the Activity lifecycle inside the same process;
   every static, singleton and open SQLite handle survives. It is the right tool for config-change/`onSaveInstanceState`
   tests and the wrong tool for NATIVE-013. Drop it from consideration.
5. **`Process.killProcess()` from a second app process is a genuine `kill(2)` SIGKILL and is the best CI citizen**:
   the instrumentation process stays alive, the run reports normally, no crash-suppression hacks, no lost XML. Keep
   the existing `:outboxkill` helper and *extend* it rather than replacing it.
6. **What SQLite guarantees after those kills:** a committed transaction is durable and a non-committed one is
   absent — under SIGKILL in **both** `synchronous=NORMAL` and `FULL`, because the commit record is in the `-wal`
   file. `synchronous=FULL` is what additionally survives *power loss / hard reboot* ("Writers sync the WAL on every
   transaction commit if `PRAGMA synchronous` is set to FULL but omit this sync if … NORMAL",
   [sqlite.org/wal.html §2.3](https://www.sqlite.org/wal.html)). A killed process leaves `-wal`/`-shm` behind
   ("if the last process to have the database open exits without cleanly shutting down … the WAL file might be
   retained on disk"; "The WAL file is part of the persistent state of the database"; "If the last connection to a
   database crashed, then the first new connection … will start a recovery process" — §4, §9). Our store already sets
   WAL + `synchronous=FULL` (`SqliteOutboxStore.configurePragmas`), which is the correct configuration and
   is consistent with the framework guidance to enable WAL through `enableWriteAheadLogging()` rather than a raw
   pragma ([SQLite performance best practices](https://developer.android.com/topic/performance/sqlite-performance-best-practices),
   `SQLiteDatabase.SYNC_MODE_FULL`).
7. **A kill test is *not* power-loss evidence on an emulator** (or on a real device): the Linux page cache survives
   an app-process SIGKILL, so even `NORMAL` would pass. Keep `synchronous=FULL`, keep asserting the pragma values on
   every open, and state the distinction in `docs/STATUS.md` rather than claiming reboot durability we did not
   measure. `adb reboot` between the two runs is the only in-CI approximation of a reboot; it costs a boot cycle and
   needs `--no-snapshot`/cold boot to be meaningful — treat it as a manual/nightly gate, not a per-PR check (§6).
8. **Recommended design (§5)** is three additions, all inside the existing single `connectedDebugAndroidTest`
   invocation except one host-driven pair: an **in-flight kill** test (helper killed *while* a send is outstanding),
   a **cold-restart pair** (`OutboxProcessDeathTest` run as `phase=write`, host-side `am force-stop`, `phase=verify`),
   and a **live-HTTP + real-Go-server replay** for the same crashed item. New files, no production-code change beyond
   one small debug-only seam (§5.4).

## 1. Mechanism comparison

| Mechanism | Where it can run | Kills the instrumentation process? | Touches app data? | Cold start next? | Verdict for NATIVE-013 |
|---|---|---|---|---|---|
| `UiDevice.executeShellCommand("am force-stop <pkg>")` | inside a test (API 21+; needs `androidx.test.uiautomator:uiautomator`, **not currently a dependency** of `:app`) | **Yes** (same process) | No (kills only) | Yes | Only between two runs, or accept a crashed run |
| `am start -W -S -n <pkg>/<activity>` | host script (`-S` = "Force-stop the target before starting") | Yes, before launch | No | Yes | Good for "kill + relaunch in one step" *outside* a run |
| `cmd activity stop-app <pkg>` | host or in-test shell, API 30+ | Yes | No | Yes | modern alias of force-stop, same constraint |
| `am kill <pkg>` | host **or the app itself** (`Runtime.exec`) — self-app-id is allowed (`AMS:3667`) | No, if the process is foreground/visible or being instrumented (adj < 500) | No | Yes (task retained) | Best in-test way to kill a *backgrounded* process |
| `Process.killProcess(pid)` from a helper `:process` | inside a test, from process B to process A | No (B survives) | No | Yes (A restarts cold) | **Primary recommendation** — real SIGKILL, clean reporting |
| `ActivityScenario.recreate()` / `ActivityScenario` + `onSaveInstanceState` | inside a test | No | No | No — same process | Wrong tool: no process death |
| Orchestrator (`execution ANDROIDX_TEST_ORCHESTRATOR`) | Gradle/host | No (restarts app per test) | **Yes with `clearPackageData=true`** | Yes | Only without `clearPackageData`; would give free cold restarts between classes |
| `adb reboot` | host | Yes | No (data partition survives) | Yes | Power-loss-ish; nightly/manual gate only |
| `am crash <pkg>`, `am hang` | host | Self-crash of the app (runner dies too) | No | Yes | Not needed; SIGKILL is the stronger, simpler case |

Notes and caveats for the rows above:

* `UiDevice.executeShellCommand()` is annotated `@Discouraged` upstream ("lacks support for proper error handling,
  input data, or complex commands (quotes, pipes)…" —
  [`UiDevice` reference](https://developer.android.com/reference/androidx/test/uiautomator/UiDevice)); it runs with
  *shell* identity, so `am`/`pm`/`cmd` work, but there is no exit code: you only get stdout. Verify effects
  independently (`pidof`, `/proc`), never the command's text output.
* force-stop "kills processes but leaves shared prefs, databases, files and runtime permissions untouched"; the
  reset-everything command is `pm clear` (comparison table in
  [skydoves/android-testing-skills `adb/control/injecting-input-and-state`](https://github.com/skydoves/android-testing-skills/blob/main/adb/control/injecting-input-and-state/SKILL.md),
  §"App state — `am force-stop` vs `pm clear`"). The same doc notes `cmd activity stop-app` as the modern equivalent
  and `am start -S` as force-stop-then-launch.
* `am kill` semantics worth encoding in a comment when we use it: `runKill()` →
  `killBackgroundProcesses(pkg, USER_ALL)`; without `KILL_ALL_BACKGROUND_PROCESSES` the target app id must equal the
  caller's (`AMS:3667`), and the actual kill loop skips any process whose `mState.getSetAdj()` is below
  `SERVICE_ADJ=500` (`ProcessList.java:3097`). Practical consequence: **`am kill` cannot kill our own instrumenting
  process while a test is running, and cannot kill a process with a visible Activity.** To make the main process
  killable by `am kill` you must first background it (`am start -a MAIN -c HOME_CATEGORY` / `input keyevent KEYCODE_HOME`),
  which is why it is a secondary mechanism here.
* There is no documented `AndroidJUnitRunner`/`MonitoringInstrumentation` flag to survive a self-inflicted crash;
  the one "ignore process crash" request upstream was closed
  ([android-test#611](https://github.com/android/android-test/issues/611)). Do not design around a crash the harness
  must tolerate; design so the reporting process never dies.

## 2. What actually survives the kill (and what the test may therefore claim)

* **Atomicity survives.** `COMMIT` in WAL mode = appending a commit record to `-wal`
  ([wal.html §2](https://www.sqlite.org/wal.html)). SIGKILL at any instruction boundary leaves either the commit
  record present or absent — never a half-applied transaction. So the assertion to make is "the row exists exactly
  once" or "the row does not exist", never "the row exists *or* something else exists".
* **Durability across process death is unconditional; durability across power loss needs `FULL`.** Our store sets
  `PRAGMA journal_mode=WAL` + `PRAGMA synchronous=FULL` on every open (`SqliteOutboxStore.configurePragmas`), so an
  enqueue that returned *should* be readable by the next process (§7 for the emulator-flush caveat). A test that only
  proves "readable after SIGKILL" therefore does **not** distinguish FULL from NORMAL and must not be described as
  power-loss evidence.
* **WAL mode is persistent, so a killed-then-reopened DB comes back in WAL** ([wal.html §3.3](https://www.sqlite.org/wal.html)).
  A cheap, strong assertion: after the kill, `PRAGMA journal_mode` returns `wal` and `PRAGMA synchronous` returns the
  FULL code (`2`) — this is our own guard against a future refactor quietly losing the pragmas, and it also catches
  `enableWriteAheadLogging(BUILD_FLAG_ENABLE_WAL)` low-RAM degradation, which would silently make the DB rollback-mode
  ("if this method is called after the database is open, it will have no effect",
  [`SQLiteDatabase.enableWriteAheadLogging`](https://developer.android.com/reference/android/database/sqlite/SQLiteDatabase)).
* **Recovery is done by the next opener, under an exclusive lock** ([wal.html §9](https://www.sqlite.org/wal.html)):
  "If the last connection to a database crashed, then the first new connection to open the database will start a
  recovery process." Consequences for the test: (a) reopen assertions must tolerate a `SQLITE_BUSY` retry, (b) the
  leftover `-wal` file is legitimate persistent state, so cleanup must use `Context.deleteDatabase()` (which also
  removes journal/`-wal`/`-shm` side files) — not `File.delete()` of the `.db` alone.
* **Framework WAL ≠ our pragmas are redundant.** `onConfigure` calls `enableWriteAheadLogging()` *and*
  `configurePragmas()`. Keep both; the framework API is the documented way to get WAL
  (SQLite perf best-practices page above), and the explicit `PRAGMA synchronous=FULL` is the only thing that pins the
  durability level, since the framework's default for WAL connections is not FULL
  (`SQLiteDatabase.SYNC_MODE_NORMAL`/`SYNC_MODE_FULL` reference).
* **New 2026 hazard worth a line in the review thread:** the SQLite "WAL-reset bug" (found 2026-03-03, present
  3.7.0–3.51.2, fixed in 3.51.3 and backported to 3.44.6/3.50.7, [wal.html §11](https://www.sqlite.org/wal.html))
  needs **two connections to the same file writing/checkpointing at the same instant** — i.e. exactly the
  writer/reader connection pair that `enableWriteAheadLogging()` creates. A process-kill/crash test is one of the few
  places where corruption residue would show up. If a future kill test intermittently reports corruption on an
  emulator image whose bundled SQLite is < 3.51.3, check that first instead of blaming our schema.
* **Application-visible idempotency is the real safety net.** `Outbox.flush()` marks a row `sending` in its own
  transaction *before* calling `send` (`core/src/main/kotlin/com/smush/core/Outbox.kt:145-172`), the doc comment says
  "sending entries are retried after process restart" (`:144`), and the pending-picker selects
  `status == "pending" || status == "sending"` (`:150`) — so a kill *between* the request being accepted by the server
  and the `sent` write is survivable **only** via (a) the row still being `sending`, (b) replay picking it up, and
  (c) the server de-duplicating on `Idempotency-Key` (client-side `UNIQUE INDEX idx_outbox_app_idem` from
  `SqliteOutboxStore.CREATE_UNIQUE_INDEX_SQL`, plus the server's receipt table). **That lost-response window is the single most
  valuable thing a kill test can cover, and today's `OutboxKillTest` does not cover it** — it kills after enqueue and
  before any send.

## 3. Why the current `OutboxKillTest` is not yet the evidence asked for

Reading `OutboxKillTest.kt` and `app/src/debug/kotlin/com/smush/app/OutboxKillWriterActivity.kt` (+ its manifest
entry `android:process=":outboxkill"`, `app/src/debug/AndroidManifest.xml:5-9`):

* The writer blocks on a latch **after** `enqueue()` returned, so the SIGKILL lands on a settled DB. It proves
  "committed row survives SIGKILL of another process holding the DB open" — good, but that is ~`survivesReopen()`
  with extra drama (`OutboxPersistenceTest.kt:14-23`).
* It never puts the row into `sending`, never performs an HTTP request, and dedupes against a `LinkedHashMap` fake
  (`OutboxKillTest.kt:126-140`). The reviewer's objection ("`OutboxKillTest` uses a mock server",
  `rereview-4.md:241`; "kill-test success alone is not power-loss or server-restart evidence",
  `native-clients-review.md:119`) stands.
* Process-death detection uses `ActivityManager.runningAppProcesses` (`findProcessPid`/`isProcessAlive` at the
  bottom of the file), which is documented to be unreliable
  (it can be filtered/empty for other UID's processes, and on recent releases returns only your own UID's list), and
  the test also *asserts* the writer process was visible in that list. Prefer `pidof <procname>` via shell, or
  `/proc/<pid>/cmdline`, both of which are the mechanism the Salesforce fix above converged on.
* The writer Activity is `noHistory=true` + translucent, so after it is backgrounded the `:outboxkill` process is a
  prime `am kill`/LMK candidate; harmless today (it is killed on purpose), but it means a future variant that waits
  longer may be killed by the platform before the test kills it — assert the *reason* if we care (see §5.2,
  `ApplicationExitInfo` only covers framework-initiated kills, not our SIGKILL, so the honest assertion is "the pid
  is gone before the test's own kill returns").

## 4. Structuring "write in run 1, kill, verify in run 2" with androidx.test

There is no supported way for one test method to survive being killed and then continue. Two patterns exist:

**(A) Two instrumentation invocations of the *same* test class, separated by a phase argument.**
`AndroidJUnitRunner` passes arbitrary `-e` args into `InstrumentationRegistry.getArguments()`
([runner reference](https://developer.android.com/reference/androidx/test/runner/AndroidJUnitRunner) lists
`-e class`, `-e notClass`, `-e package`, `-e annotation`, `-e listener`, `-e log`; "All arguments can also be
specified in the AndroidManifest via a meta-data tag", and shell wins). So one class can be run twice:

```bash
# both APKs already installed by Gradle (-Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true)
adb shell am instrument -w -e class com.smush.app.OutboxProcessDeathTest \
    -e phase write -e no_window_animation true com.smush.app.test/androidx.test.runner.AndroidJUnitRunner
adb shell am force-stop com.smush.app          # kills the instrumented process; no data removal, no pm clear
adb shell am instrument -w -e class com.smush.app.OutboxProcessDeathTest \
    -e phase verify com.smush.app.test/androidx.test.runner.AndroidJUnitRunner
```

Component name to use: obtain it with `adb shell pm list instrumentation` (documented in the runner guide) rather
than hardcoding; it is `<applicationId>.test/androidx.test.runner.AndroidJUnitRunner` for our setup.

Rules that make this honest:
* The write phase must **end cleanly** (test passes, `finish()` is called) so that the host-side `force-stop` is
  provably the thing that killed the process; exit codes stay meaningful and a real crash can never be mistaken for
  the intentional kill.
* Cross-run state goes in the **DB under test plus one marker file in `filesDir`** holding `runId`, `db` name,
  `itemId`, `idem`, expected generation — the same handoff the current broadcast uses, persisted instead of in-memory.
* The verify phase asserts the marker existed (so a skipped write phase cannot pass), asserts the DB contents,
  replays, then deletes the marker and the temp DB in `finally`. Never rely on the DB name being predictable across
  runs of the suite.
* Two Gradle invocations (`connectedDebugAndroidTest -Pandroid.testInstrumentationRunnerArguments.class=…`) are the
  more CI-native spelling of the same idea, but they re-run `installDebugAndroidTest`, which reinstalls the APK and
  can restart the process on its own — that makes the "only the host killed the process" claim harder to defend.
  Raw `am instrument` on an already-installed APK is both faster and more explicit; the trade-off is that stdout is
  the only report (see §6 for the mitigation).

**(B) Single run, kill a *sibling* process.** Everything stays in one `@Test`, the instrumentation process survives,
and the standard XML/HTML artifacts are produced. This is what `OutboxKillTest` already does and it is the right
default; it just cannot prove the *main* process can die. Use (B) for the send-window crash and (A) for the
cold-restart-of-main-process claim. Do not invent a "test kills its own process" variant: `force-stop` on self is a
self-inflicted `Process crashed.` run failure that no runner flag can suppress (§1, android-test#611).

## 5. Recommended test design

All new files live under `clients/android/app/src/androidTest/kotlin/com/smush/app/` unless stated; one debug-only
change is listed in §5.4. Nothing in `core/` or `main/` production code changes.

### 5.1 `OutboxInFlightKillTest.kt` — SIGKILL inside the send window (the lost-response half)

Reuses the existing `:outboxkill` helper process and the existing single-run pattern.

1. Test process starts a one-shot `MockWebServer` on the emulator loopback (`okhttp3.mockwebserver` is already on
   the classpath via `:core`'s test deps — verify in the implementation phase; if it is androidTest-visible, else
   hand-roll a 30-line `NanoHTTPD`-free `ServerSocket` responder).
2. Launch `OutboxKillWriterActivity` with two new extras: `flushUrl` and `action=FLUSH`.
3. The writer builds `SqliteOutboxStore` + `Outbox`, enqueues, then calls `flush(...)` with a sender that POSTs to
   the test server with `Idempotency-Key`. The server answers `200` for the first request and **the writer is killed
   before it can process the response** (the Activity sends its "request sent, response pending" broadcast from inside
   the sender callback, then blocks forever on a `CountDownLatch` that nobody counts — no `change()` call, so the row
   stays `sending`).
4. Test process confirms the pid is gone with `pidof`/`/proc` (§3), then asserts, in the *test* process:
   * exactly one row for `appId`, `status == "sending"`, `attempts` unchanged;
   * `PRAGMA journal_mode` = `wal`, `PRAGMA synchronous` = FULL code, and that a `<db>-wal` file existed on disk
     while the writer was alive (assertion made while waiting for the broadcast);
   * a second `flush()` against the same server sends **the same `Idempotency-Key` exactly once more** and only then
     writes `sent` — i.e. the server saw the key twice and holds one job. The server here is a real HTTP socket, so
     this also closes part of the "mock server only" complaint.
5. `finally`: kill the helper if still alive, `context.deleteDatabase(dbName)`, shutdown the server.

### 5.2 `OutboxProcessDeathTest.kt` — real force-stop of the instrumented process, cold restart

Single file, phase-driven by `-e phase write|verify` (§4A).

* `write`: enqueue N=2 items (one `jobs.submit`, one `backend.request`) through `SqliteOutboxStore("outbox.db")`,
  write the marker JSON to `filesDir/outbox-process-death.json`, pass.
* host (script): `am force-stop com.smush.app`.
* `verify`: read the marker (assert presence, `runId` match, and its mtime is older than the process start time —
  proof of a cold process); construct `HostRepository` fresh so the `sharedOutbox`/`generations` caches
  (`HostRepository` `sharedOutbox` / `generations`) are empty, flush against the live server started by the script (§5.3), assert
  one-accepted-per-idem, `sent` for both, marker cleaned.
* Additionally assert `ApplicationExitInfo` for the killed main process (API 30+; `@SdkSuppress(minSdkVersion = 30)`
  or a runtime branch): `getHistoricalProcessExitReasons("com.smush.app", 0, 5)` must contain a record with
  `reason == REASON_USER_REQUESTED`/`REASON_FORCE_STOP`-class subreason and `importance` recorded. This is the
  *independent* evidence that the OS really killed the process and that it was us — the framework only records exits
  it caused, so this test asserts it for the force-stop phase only, not for the helper SIGKILL in §5.1.

### 5.3 Real Go server for the replay half (the other NATIVE-013/NATIVE-010 remaining item)

Reuse `scripts/testserver` (the isolated real-API fixture already built by the `build` job, whose descriptor JSON
carries `baseURL`, `pairingCode`, `appId`, `adminToken`, `certificate`) rather than inventing a second server — the
JVM side already consumes it via `SMUSH_TESTSERVER_DESCRIPTOR` (`clients/android/core/src/test/kotlin/com/smush/core/RealServerReplayTest.kt`).
Two things are needed for the emulator to reach it:

1. the **emulator job must also build and start it** (today only the `build` job does): add the same
   `go build -o "$RUNNER_TEMP/testserver" ./scripts/testserver` + background-start + wait-for-descriptor block, then
   export the descriptor path *into the AER script's environment* (AER runs `script:` in the same job, so
   `env`-prefixing the gradle/adb calls works);
2. rewrite the host/port for the emulator guest: read `baseURL` from the descriptor and replace its host with
   `10.0.2.2` (the emulator's alias for the host loopback) before passing it as `-e serverUrl …` to
   `am instrument`. *To verify in the implementation phase:* the descriptor's `baseURL` is written by
   `scripts/testserver` from an `httptest.Server`, i.e. `127.0.0.1:<random port>` — confirm the port is reachable on
   all interfaces from the guest (the emulator's `10.0.2.2` maps to host loopback, so `127.0.0.1` binding is fine) and
   that TLS is off or the descriptor `certificate` is trusted by the test (the fixture publishes a cert precisely for
   that).

Then §5.2's verify phase replays `jobs.submit` + `backend.request` over real HTTP against real routes and asserts
`Idempotency-Key` replay behaviour (`200`-with-replayed-result for the same key+payload / `409 CONFLICT` on a changed
payload), which is what `NATIVE-010`/`NATIVE-013` ask for and what no mock can give. `OutboxReplayContractTest.kt`
(fixtures) and `RealServerReplayTest.kt` (JVM ↔ testserver) already cover the contract; this makes the *transport and
the crash* real. Guard the whole thing with `assumeTrue(...)` on the `-e serverUrl` argument so it only runs in CI,
never from a developer's bare `connectedAndroidTest`.

### 5.4 Minimal code seams the implementation needs (not done here)

1. `app/src/debug/AndroidManifest.xml`: keep the one existing `:outboxkill` activity; no new process needed.
2. `OutboxKillWriterActivity.kt`: accept `action` (`ENQUEUE` | `FLUSH_WITH_RESPONSE_LOSS`), `flushUrl`,
   and a `responseMode` extra; ~40 lines. Debug source set only, so no release-surface change.
3. `app/build.gradle.kts`: **only if** the test needs `UiDevice` (it does not in the recommended design, since the
   kill is host-side and the helper uses broadcasts + `pidof`); otherwise no new dependency. If we later want in-test
   shell access, add `androidTestImplementation("androidx.test.uiautomator:uiautomator:<pinned>")`.
4. Tests must pick a unique DB file name per run (`outbox-pd-<uuid>.db`) and delete it in `finally`; the shared
   `outbox.db` used by production code should only be touched by the explicitly-labelled cold-restart test, and only
   after asserting the pre-test row count, restoring it in `finally`.

## 6. Fit with `clients/android/scripts/ci-emulator-test.sh` and `.github/workflows/android.yml`

Current script (4 real lines): one `./gradlew connectedDebugAndroidTest` with
`-Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true`, then `adb pull` of screenshots, exit with the
Gradle status. The emulator job (`android.yml`) uses `reactivecircus/android-emulator-runner` v2.38.0,
`api-level: 35`, `arch: x86_64`, default options (`-no-window -gpu swiftshader_indirect -no-snapshot
-no-boot-anim` per `docs/research/android-emulator-ci.md:26-38`), and uploads `**/build/reports/`,
`**/build/outputs/androidTest-results/` and `build/screenshots/`.

Proposed script shape (bash, `set -u`, no new tools; the Gradle daemon/lock rules from the worker brief apply to the
Gradle call only):

```bash
status=0
./gradlew connectedDebugAndroidTest \
  -Pandroid.testInstrumentationRunnerArguments.notClass=com.smush.app.OutboxProcessDeathTest || status=$?
# ^ everything except the two-phase class; unchanged evidence & exit forwarding

# cold-start the app once with animations off, or pass '-e no_window_animation true'
component="$(adb shell pm list instrumentation | sed -n 's#.*instrumentation:\(com.smush.app.test/.*\) (target=.*#\1#p')"
run_phase () {  # $1 = write|verify ; prints/pulls a result file, returns the test outcome
  out="/sdcard/Android/data/com.smush.app/files/pd-$1.xml"
  timeout 600 adb shell am instrument -w -e class com.smush.app.OutboxProcessDeathTest -e phase "$1" \
       -e listener com.smush.app.XmlInstrumentationReporter ${server_arg:-} "$component" | tee -a build/am-$1.log
  adb pull "$out" "build/outputs/androidTest-results/am-$1.xml" || true
  grep -q '^OK (' "build/am-$1.log"          # 'am instrument -w' prints OK (n tests) or FAILURES!!!/Error
}
run_phase write || status=1
adb shell am force-stop com.smush.app        # the kill under test; no pm clear anywhere
run_phase verify || status=1
exit "$status"
```

Details that matter:

* `notClass` (resp. `class`) is a documented runner argument and is the clean way to hold the two-phase class out of
  the normal Gradle run, so a phase pair is never half-executed by a shard/filter (`numShards`/`shardIndex` would
  otherwise be free to split write and verify into different runs — a real hazard if anyone ever shards this suite).
* Raw `am instrument` produces no XML by itself. Mitigation: `-e listener` accepts a `RunListener` class
  ("To specify one or more RunListeners to observe the test run: `-e listener com.foo.Listener`", runner reference);
  add a ~30-line `XmlInstrumentationReporter` in `app/src/androidTest/.../XmlInstrumentationReporter.kt` implementing
  `RunListener.testFinished` and writing a JUnit-ish XML into the app's external files dir, which the script
  `adb pull`s into `clients/android/app/build/outputs/androidTest-results/` — the directory the existing
  `upload-artifact` step already collects, so the evidence lands without any workflow change.
  Keep the `grep '^OK ('` check as the authoritative signal; the XML is for humans.
* The write/verify pair must be a **hard failure, not `if: always()`-style soft noise**: if run 1 passes and run 2
  fails, that is precisely the bug we are hunting.
* Because `-no-snapshot` cold-boots the AVD, the app data directory is empty at start — no stale marker. If we ever
  switch to snapshot/warm boot, delete the marker file at the start of the script instead.
* Cost estimate: one extra cold app start (`am instrument` + `force-stop`) ≈ *expected* 5–15 s. The testserver half
  costs more workflow editing than time: the `build` job already has `actions/setup-go` (pinned `v7.1.0`) and the
  build/start/wait-for-descriptor block, but the **emulator job has neither** (it installs JDK + SDK only), so §5.3
  means duplicating that ~10-line block into `emulator` — copy the pin SHA, don't write a new one
  (`docs/research/actions-pins.md`).
* `server_arg` above is `-e serverUrl "$(rewrite_host "$SMUSH_TESTSERVER_DESCRIPTOR")"` (§5.3); unset ⇒ the class
  self-skips via `assumeTrue`, so local `connectedAndroidTest` is unaffected.
* Add a `timeout` guard around each raw `am instrument` (as sketched) so a wedged
  instrumentation cannot burn the 360-min default job timeout — the same class of concern already recorded in
  `docs/research/android-emulator-ci.md:35`.
* Nothing in this design needs an emulator reboot, root, `screen record`, or new Gradle tasks, so it also fits the
  "no `pkill`, one package at a time, lock your Gradle" constraints of the worker brief.

## 7. Risks, open questions, things to verify during implementation

1. **Emulator fsync honesty.** `-gpu swiftshader_indirect`, the default qcow2 data image, and the host page cache mean
   `synchronous=FULL` cannot be *measured* for power-loss durability here; a green kill test proves atomicity +
   post-kill visibility, nothing more. Say that literally in `docs/STATUS.md`.
2. `Context.deleteDatabase()` side-file cleanup (journal/`-wal`/`-shm`) is asserted by the existing tests only
   indirectly; on API 35 verify no `outbox-*.db-wal` survives teardown, otherwise the suite leaks files in the data
   partition of a shared AVD.
3. Marker handoff in run 2 presumes `am force-stop` leaves `/data/data/com.smush.app` intact — confirmed by the
   force-stop-vs-`pm clear` semantics (§1); if a future image changes that, the verify phase fails loudly (missing
   marker), which is the desired failure mode.
4. The writer helper process may be LMK-killed before the test's own SIGKILL on a constrained runner (`adb shell
   am kill` in a *different* test, low-adj pressure). Assert the pid is gone *and* that the test's kill call was made;
   if we want the exact cause, `ApplicationExitInfo` covers framework kills (LMK/ANR) but not our own `kill(2)`.
5. `okhttp3.mockwebserver` availability in the `androidTest` classpath of `:app` is unverified (only `:core` test deps
   were inspected). Fallback: a hand-rolled `ServerSocket` responder — 30 lines, no new dependency.
6. If a real second process for the *verifier* is ever preferred over two runs, remember `am kill` cannot kill a
   visible Activity's process (§1): the main process must be backgrounded first, which changes what the test claims.
7. Sequencing against `NATIVE-011` (Apple): the same crash window ("`sending` state must be replayed after restart")
   should get the mirrored treatment in Swift, and the review thread should treat the Android §5.1 evidence as the
   template, not the Apple close/reopen tests (`OutboxLostResponseTests.swift`) which never kill a process
   (`rereview-5.md:53`).

## Sources

* AOSP `frameworks/base` @ `main`:
  `services/core/java/com/android/server/am/ActivityManagerShellCommand.java` (`force-stop` → `:780`/`:1621`,
  `kill` → `runKill` `:1702`),
  `services/core/java/com/android/server/am/ActivityManagerService.java:3635-3682` (`killBackgroundProcesses`,
  self-app-id rule at `:3667`),
  `services/core/java/com/android/server/am/ProcessList.java:238, 2971, 3097-3102` (`SERVICE_ADJ`, adj filter).
* SQLite: <https://www.sqlite.org/wal.html> (§2.3 performance/sync semantics, §3.3 WAL persistence, §4 `-wal`
  retention after unclean exit, §9 crash recovery + `SQLITE_BUSY`, §11 WAL-reset bug),
  <https://www.sqlite.org/howtocorrupt.html> ("Failure to sync").
* Android: <https://developer.android.com/reference/androidx/test/uiautomator/UiDevice> (`executeShellCommand`,
  `@Discouraged`), <https://developer.android.com/reference/androidx/test/runner/AndroidJUnitRunner> (`-e class`,
  `-e notClass`, `-e listener`, manifest meta-data, `pm list instrumentation`),
  <https://developer.android.com/training/testing/instrumented-tests/androidx-test-libraries/runner> (Orchestrator,
  `clearPackageData`), <https://developer.android.com/reference/android/database/sqlite/SQLiteDatabase>
  (`SYNC_MODE_*`, `enableWriteAheadLogging` no-effect-if-open),
  <https://developer.android.com/topic/performance/sqlite-performance-best-practices>,
  <https://source.android.com/docs/core/tests/development/instrumentation> (instrumentation runs inside the app
  process).
* Community/secondhand: android-test issue #611 (no crash suppression for intentional self-crash),
  SalesforceMobileSDK-Android commit `5121394` (`am force-stop` kills the shared-package runner → use `pidof` +
  `kill -9`),
  [skydoves/android-testing-skills `adb/control/injecting-input-and-state`](https://github.com/skydoves/android-testing-skills/blob/main/adb/control/injecting-input-and-state/SKILL.md)
  (force-stop vs `pm clear` table, `am start -S`, `cmd activity stop-app`).
* Repo: `docs/reviews/rereview-4.md:234-247`, `docs/reviews/native-clients-review.md:119`,
  `docs/reviews/rereview-5.md:52-53`, `docs/reviews/status-gap-audit.md:113`,
  `docs/research/android-diskfull-test.md` (sibling finding, same issue),
  `docs/research/android-emulator-ci.md` (AER/CI constraints), `clients/android/scripts/ci-emulator-test.sh`,
  `.github/workflows/android.yml:23, 39-60`, `clients/android/app/src/androidTest/kotlin/com/smush/app/OutboxKillTest.kt`,
  `clients/android/app/src/debug/kotlin/com/smush/app/OutboxKillWriterActivity.kt`,
  `clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt` (`configurePragmas`,
  `CREATE_UNIQUE_INDEX_SQL`), `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt` (`outbox()`),
  `clients/android/app/src/test/kotlin/com/smush/app/SqliteOutboxStoreTest.kt`,
  `clients/android/core/src/main/kotlin/com/smush/core/Outbox.kt:144-184`.
