# Simulating ENOSPC/`SQLITE_FULL` for an instrumented Android outbox durability test

Researched 2026-12-03 from public sources (SQLite docs/source/forum, AOSP `frameworks/base` + `cts` source,
Android developer reference, Android emulator CLI docs, `reactivecircus/android-emulator-runner` v2.38.0 source,
Linux man pages). Research only — **no code was changed and no emulator test was executed**; every number marked
*expected* below is a prediction, not an observation. Closes the missing half of `NATIVE-013`
(`docs/reviews/rereview-4.md:234-239`: "an instrumented disk-full / SQLite write-failure test on `Outbox.enqueue`").

Code in scope: `clients/android/core/src/main/kotlin/com/smush/core/Outbox.kt` (`Outbox.enqueue`, `OutboxStore`),
`clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt` (framework
`SQLiteOpenHelper`, WAL on, `PRAGMA synchronous=FULL`), existing instrumented tests
`clients/android/app/src/androidTest/kotlin/com/smush/app/OutboxPersistenceTest.kt` / `OutboxKillTest.kt`, run by
`clients/android/scripts/ci-emulator-test.sh` inside the `emulator` job of `.github/workflows/android.yml`
(`reactivecircus/android-emulator-runner` @ `a421e43` = v2.38.0, `api-level: 35`, `arch: x86_64`, no `target` →
AER default `target: default`).

## Bottom line

1. **There is no supported way to make a real `write()` return `ENOSPC` inside an instrumented test without
   either root or gigabytes of filler writes.** Every technique that is both self-contained *and* CI-fast works by
   making SQLite *return `SQLITE_FULL` from a different trigger* (a page-count limit, or a file-size rlimit) rather
   than by exhausting `/data`. That is still a valid test of the thing NATIVE-013 cares about — the app's reaction
   to `SQLITE_FULL` and the on-disk state after a failed commit — because the errno→result-code mapping and the
   error class are the only parts you skip.
2. **Recommended: `PRAGMA max_page_count` clamp on the outbox DB connection (deterministic, rootless, <2 s), plus
   an `OutboxStore` decorator test for the "error is reported, not swallowed" half.** Both are additive; the pragma
   needs a ~5-line internal seam in `SqliteOutboxStore`. This is option A in §3.
3. **Highest-fidelity rootless option is `RLIMIT_FSIZE` + `SIG_IGN(SIGXFSZ)`** (option B): it makes the actual
   `pwrite()` of the unix VFS fail, so the failure lands in the same place a real disk-full lands — at COMMIT, in
   WAL, while appending `-wal`. Cost: ~20 lines of NDK + a `setrlimit` call, and a process-wide blast radius.
4. **Filling the data partition (in-test `dd`/`fallocate`, or `-partition-size` / AER `disk-size`) and tmpfs/loop
   mounts are the two techniques that produce a *genuine* filesystem `ENOSPC`, and both are bad CI citizens here.**
   AOSP's own equivalent test, `DatabaseStressTest.testOutOfSpace`, is annotated `@Suppress` with the comment
   "too destructive and takes too long to be included in the automated suite", and needs an out-of-band
   `fillup -p 90` step before it can run — see §1.3.
5. Whatever we pick, the assertions must be about **durability, not about where the exception was thrown**: SQLite
   only *attempts* a partial rollback on `SQLITE_FULL` and documents that the whole transaction may be cancelled
   (§2), and the framework calls `COMMIT;` from `endTransaction()` with no compensating rollback, so the store must
   be treated as poisoned after any failure.

## 1. Techniques for simulating ENOSPC / `SQLITE_FULL`

### 1.1 `PRAGMA max_page_count` — deterministic, rootless, fast (option A)

`PRAGMA schema.max_page_count = N` sets "the maximum number of pages in the database file"; "the maximum page count
cannot be reduced below the current database size" ([pragma.html#max_page_count](https://sqlite.org/pragma.html)).
Exceeding it returns `SQLITE_FULL`, not `SQLITE_IOERR`: a user shows `pragma page_size=512; pragma
max_page_count=1; create table foo(a text);` → `Error: database or disk is full`
([forum 6ff250f471](https://sqlite.org/forum/forumpost/6ff250f471), same thread re-confirmed per attached DB, and
[the pragma is the recommended answer](https://sqlite.org/forum/info/f090cc7d2a6c369a83425d417799f5cc0442c939d00380ef8fb617bca9b9b85c)
when someone asks how to keep a DB alive on a full filesystem). `SQLITE_FULL` is documented as "a write could not
complete because the disk is full" ([rescode.html#full](https://sqlite.org/rescode.html)), which is exactly the code
a real full disk produces, so the *application-visible* behaviour is identical.

Properties:

* **Deterministic**: no timing, no free-space race, no other process involved, unaffected by host disk size, other
  tests, or what the emulator decided to write.
* **Per connection.** The pragma is a connection property, and in WAL mode `SQLiteDatabase` keeps a writer plus
  reader connections
  ([SQLiteSession javadoc, "A `SQLiteDatabase` can have multiple active sessions … each session acquires and releases
  connections"](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/java/android/database/sqlite/SQLiteSession.java)).
  `max_page_count` must therefore be applied *per connection*, i.e. in
  `SQLiteOpenHelper.onConfigure`/`onOpen` — which is exactly where `SqliteOutboxStore.configurePragmas()` already
  runs today (`SqliteOutboxStore.kt:26-31, 53-66`). Setting it with a bare `db.execSQL("PRAGMA …")` from the test
  outside a transaction is the one way to get this wrong.
* **Fires at page-allocation time (statement execution), not at commit.** In WAL mode a real ENOSPC usually fires
  while the commit is appending frames to `-wal`, i.e. inside `endTransaction()`. Option A therefore exercises the
  "enqueue fails mid-transaction, `finally` rolls back" branch rather than the "COMMIT fails" branch. Both must be
  safe, so A should be paired with B (§1.2) or with a decorator test that throws at commit (§3.3).
* It does not stop the `-wal` file from growing, so it is not a substitute for a "the whole filesystem is full"
  stress test; it is a fault-injection stand-in for the result code.

### 1.2 `RLIMIT_FSIZE` (soft file-size limit) + ignore `SIGXFSZ` — real `write()` failure, rootless (option B)

`RLIMIT_FSIZE` is "the maximum size in bytes of files that the process may create. Attempts to extend a file beyond
this limit result in delivery of a `SIGXFSZ` signal. By default, this signal terminates a process, but a process can
catch this signal instead, in which case the relevant system call (e.g. `write(2)`) fails with the error `EFBIG`"
([getrlimit(2)](https://man7.org/linux/man-pages/man2/setrlimit.2.html); `SIGXFSZ` default action is Term,
[signal(7)](https://man7.org/linux/man-pages/man7/signal.7.html)). `android.system.Os.getrlimit` / `Os.setrlimit`
are public API since API 21, so the *limit* half needs no native code; the `SIG_IGN` half does. `EFBIG` reaches the
same place `ENOSPC` does: SQLite's unix VFS was explicitly changed to "make sure the unix backend returns
`SQLITE_FULL` if `write()` fails with an `ENOSPC` error code" (commit
[`c76408bb`](https://repo.or.cz/sqlite.git/commit/c76408bb50993ab3691b880abe418ad14898098a), 2011-04-15) and today
`unixWrite()` "returns `SQLITE_FULL` when the OS stops writing before the whole buffer is written or fails with
`ENOSPC`" ([forum e8997c0ed9](https://sqlite.org/forum/forumpost/e8997c0ed9)). A short/failed write is the *same*
code path a checkpointed ENOSPC takes, so this is the highest-fidelity trick available without root.

Practical recipe and its hazards:

```
val old = Os.getrlimit(ResourceLimit.RLIMIT_FSIZE)          // hard limit stays as-is: an app cannot raise hard
Os.setrlimit(ResourceLimit.RLIMIT_FSIZE, StructRlimit(size, old.hardLimit))
// NDK: sigaction(SIGXFSZ, {sa_handler = SIG_IGN}) — otherwise the process dies instead of throwing
```

* Set only the **soft** limit and keep the hard limit unchanged; soft can be raised back to the hard limit at any
  time, while lowering the hard limit is irreversible for an unprivileged process.
* The limit is **per process, across every file**, so it also blocks the `-wal`, `-shm`, the ART baseline-profile
  file and any app file write. Pick a value well above everything else the app writes in the test window (a few MB)
  and restore in `@After`, or the failure may show up in an unrelated assertion.
* Fidelity knob that option A lacks: because RLIMIT applies to *each* file independently, sizing the limit at the
  current `-wal` size makes the failure happen exactly at the WAL append during `COMMIT`, i.e. inside
  `db.endTransaction()` in `SqliteOutboxStore.transaction`'s `finally`
  (`SqliteOutboxStore.kt:81-105`). This is the branch that decides whether an enqueue is lost or survives.
* Needs a new JNI entry point. `:quickjs` already builds native code with NDK `30.0.16248370` + CMake
  (`.github/workflows/android.yml:19-24`), so the plumbing exists; but this is still more production surface than
  option A, and `x86_64` is the only ABI the CI emulator needs.
* **Assumption to verify by probe, not by reading:** that SIG_IGN'ing `SIGXFSZ` in an app process is permitted and
  that the framework surfaces `SQLiteFullException` (rather than `SQLITE_IOERR`) from that path on the API 35
  emulator image. If SQLite reports it as `SQLITE_IOERR_WRITE` the exception class becomes
  `SQLiteDiskIOException`, which is why the test design in §3 asserts on `SQLiteException` *and* on the message /
  on-disk state, not solely on `SQLiteFullException`.

### 1.3 Filling the app's data partition with a large file — genuine `ENOSPC`, poor CI citizen

Writing zeros from Java (`FileOutputStream(context.cacheDir, "fill")`) until `IOException`, or shelling out, does
produce a real `ENOSPC` on `device:/data` (`/data/data/<pkg>` and `/data/local/tmp` are the same filesystem on the
emulator). From inside an instrumented test you can even reach the shell user's toolbox without root:
`UiAutomation.executeShellCommand()` "executes a shell command … similar to running `adb shell <command>`" as the
shell uid
([UiAutomation reference](https://developer.android.com/reference/android/app/UiAutomation);
the CTS suite uses it exactly this way and points at
[`shell_and_utilities/README.md`](https://android.googlesource.com/platform/cts/+/refs/heads/main/tests/tests/uiautomation/src/android/app/uiautomation/cts/UiAutomationShellTest.java)
for what is available — and that list confirms `dd`, `df`, `fallocate`, `truncate` and `rm` are all present in the
API 35 toybox build
([shell_and_utilities README, "Android 15 (API level 35)" section](https://android.googlesource.com/platform/system/core/+/refs/heads/main/shell_and_utilities/README.md)).
Why it stays second-class:

* **Cost and time.** The AER AVD gets the emulator's default data partition (multi-GB), so "full" means writing
  multi-GB of zeros on a qcow2 image *before* the interesting assertion; the test's runtime is dominated by filler
  I/O and varies with host I/O. Shrinking the partition to make this cheap means AER input `disk-size: 1G` (which
  writes `disk.dataPartition.size=1G` into `config.ini`,
  [`src/emulator-manager.ts`](https://github.com/ReactiveCircus/android-emulator-runner/blob/v2.38.0/src/emulator-manager.ts))
  or `-partition-size 1024` in `emulator-options` ("specifies the system data partition size in MBs",
  [emulator-commandline](https://developer.android.com/studio/run/emulator-commandline)). Both are known to be
  touchy — AER issues report launch failures around the userdata partition size
  ([#266](https://github.com/ReactiveCircus/android-emulator-runner/issues/266),
  [#455](https://github.com/ReactiveCircus/android-emulator-runner/issues/455)) — and a full `/data` during the run
  also breaks dexopt, profile writes, tombstones and the other instrumented tests sharing that emulator.
* **Cleanup is not test-local.** Files created via the shell land in `shell_data_file`, owned by uid 2000; the app
  cannot delete them, so a leaky test can poison later tests in the same AER invocation unless every fill is
  removed through the same `UiAutomation` channel in `@After` (and a `finally` that itself may run with a full
  disk).
* **Precedent.** AOSP's own disk-full DB test does it this way and is excluded: `DatabaseStressTest` is
  `@Suppress`ed — "This test suite is too desctructive and takes too long to be included in the automated suite" —
  and `testOutOfSpace` documents "use `fillup -p 90` before run the test, and when disk run out, start delete some
  fillup files, and see if db recover"
  ([coretests `DatabaseStressTest.java`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/tests/coretests/src/android/database/DatabaseStressTest.java)).
  Community answers converge on the same "write until you get `IOException`, hope the timing works" shape
  ([SO 33241465](https://stackoverflow.com/questions/33241465/android-test-out-of-storage-space)), i.e. a race, not
  a fixture.
* **Verdict: not deterministic on CI.** The failure point depends on how much free space the emulator happened to
  have when the write loop reached it (system server, logcat, other tests), so *where* SQLite fails (statement vs
  commit vs checkpoint) is not reproducible, and a partial fill that lands inside another test's window is a
  cross-test hazard. Keep it as a local manual stress recipe at most.

### 1.4 tmpfs / loop mount over the DB directory (root) — true `ENOSPC`, wrong shape for CI

`adb root` then `adb shell mount -t tmpfs -o size=8m tmpfs …` gives an exactly-sized filesystem, which is how the
generic Linux advice works
([tmpfs/`/dev/shm` fill](https://chatoverflow.dev/n/reproduce-a-real-disk-full-enospc-without-root-fill-the-container-s-dev-shm-tmpfs-c8097339ec7a),
[`dd`/loop guides](https://linuxvox.com/blog/testing-out-of-disk-space-in-linux/)). On the emulator this is
possible — root works on `default`/`google_apis` images and not on `google_apis_playstore` production builds
([Octopus emulator rooting guide](https://pts-project.org/octopus/android_emulator.html),
[SO 43923996](https://stackoverflow.com/questions/43923996/), and `--writable-system` is only needed for
system/vendor) — and AER's default `target` is `default`
([action.yml](https://github.com/ReactiveCircus/android-emulator-runner/blob/main/action.yml)), so it *would* be
available on our job. It is still a poor fit:

* The mount must be orchestrated from the workflow (before `connectedDebugAndroidTest`), so the test is no longer
  self-contained and cannot be re-run from Android Studio alone.
* The DB has to live under the mount point, i.e. the store must be able to open an absolute path outside
  `getDatabasePath()` — a production behaviour change for test purposes.
* SELinux (`enforcing` by default; only `-selinux permissive`/`disabled` at emulator start loosens it,
  [emulator-commandline](https://developer.android.com/studio/run/emulator-commandline)) will typically deny the
  app uid access to a `tmpfs` labelled outside `app_data_file`, pushing you to `setenforce 0` and thereby changing
  the security posture the rest of the job is supposed to be testing.
* It also changes the *device*, not just the file: an ext4-backed `/data` and a tmpfs can differ in whether
  `SQLITE_IOERR`/`ENOSPC` appears at write, at `xTruncate`, or at `fsync`, which makes the observed failure point
  move again.

**Verdict: deterministic but coupled to host-side orchestration and to loosened SELinux — not recommended for the
required CI test.**

### 1.5 Custom VFS / SQLite fault injection (how SQLite itself tests this) — not available on Android

SQLite's own coverage of full disks uses the test-only `testvfs` shim
([`src/test_vfs.c`](https://sqlite.org/src/doc/trunk/src/test_vfs.c), `TESTVFS_WRI…` fault hooks) and the
`ioerr.test` / `test_fault.c` fixtures that inject a zero-length write
(`SimulateDiskfullError(( wrote=0, amt=1 ))`, per
[the forum discussion](https://sqlite.org/forum/forumpost/e8997c0ed9); see also
[`test/ioerr.test`](https://chromium.googlesource.com/external/github.com/sqlite/sqlite/+/HEAD/test/ioerr.test)).
All of those require either a test build of SQLite or registering your own VFS with
`sqlite3_vfs_register`/`sqlite3_config(SQLITE_CONFIG_GETVFS)`. The framework's `libsqlite` is not ours to configure:
`android.database.sqlite` and `androidx.sqlite` both call into the platform library
(`android_database_SQLiteCommon.cpp`,
[`frameworks/base/core/jni`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/jni/android_database_SQLiteCommon.cpp)),
and androidx.sqlite's framework implementation merely delegates to it
([`sqlite/sqlite-framework`](https://android.googlesource.com/platform/frameworks/support/+/refs/heads/androidx-main/sqlite/sqlite-framework/)).
So the VFS route only opens if Smush ever bundles its own SQLite via NDK (the same way it bundles QuickJS-NG); that
would be the only way to hit *every* failure point (statement write, WAL append at commit, checkpoint, `-shm`
growth, short writes) — out of scope today.

### 1.6 Determinism table

| Technique | Real errno? | Root? | Deterministic on CI? | Added CI cost | Where the failure lands | Verdict |
|---|---|---|---|---|---|---|
| A `PRAGMA max_page_count` | no (`SQLITE_FULL` via page limit) | no | **yes** | seconds | statement / page allocation | **do this** |
| B `RLIMIT_FSIZE` + `SIG_IGN(SIGXFSZ)` | yes (`EFBIG`→`SQLITE_FULL`) | no | **yes** (blast radius to manage) | seconds | `write()`/`pwrite()`, incl. WAL append at COMMIT | do this second, if a commit-path test is wanted |
| C fill `/data` (in-test loop, or `UiAutomation` `dd`/`fallocate`) ± `-partition-size`/`disk-size` | **yes (`ENOSPC`)** | no | no (size/timing/host dependent) | minutes–tens of minutes; can break other tests | wherever free space ran out | manual/local stress only |
| D tmpfs or loop mount on the DB dir | **yes (`ENOSPC`)** | **yes** (`adb root`) | yes, but needs workflow orchestration + SELinux permissive | extra job step, reboot risk | wherever you mount, incl. checkpoint | not recommended |
| E custom VFS / `testvfs`-style fault injection | synthetic, any point | no | yes | NDK SQLite build + module | any | only with a bundled SQLite |
| F `OutboxStore` decorator throwing `SQLiteFullException` | none (app-level only) | no | **yes** | ms (instrumented, or JVM with a fake exception) | at the store boundary, anywhere you choose | complement, not the required test |

## 2. How Android surfaces `SQLITE_FULL`, and what WAL does on a failed commit

* **Mapping.** JNI converts the primary result code to an exception class: `case SQLITE_FULL: exceptionClass =
  "android/database/sqlite/SQLiteFullException"`
  ([`android_database_SQLiteCommon.cpp`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/jni/android_database_SQLiteCommon.cpp)).
  `SQLiteFullException` extends `SQLiteException` (API 1+)
  ([reference](https://developer.android.com/reference/android/database/sqlite/SQLiteFullException)). Because the
  switch is on the *primary* code, extended variants (`SQLITE_FULL` from a page limit vs from `ENOSPC`) are not
  distinguishable from Java. `SQLITE_IOERR` maps to `SQLiteDiskIOException` instead — which is why the §3 assertions
  accept `SQLiteException` and check the message, and why option B must be probed before being pinned in an
  assertion.
* **Where it is thrown.** Every framework entry point is a thin wrapper: `SQLiteSession.endTransaction()` →
  `mConnection.execute("COMMIT;", …)` inside a `try/finally { recordEndTransaction(successful); releaseConnection(); }`
  ([`SQLiteSession.java`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/java/android/database/sqlite/SQLiteSession.java)),
  so a commit failure throws out of `SQLiteDatabase.endTransaction()` — i.e. out of the `finally` block of
  `SqliteOutboxStore.transaction`, after `Outbox.enqueue` already produced a value
  (`SqliteOutboxStore.kt:81-105`). `setTransactionSuccessful()` documents that "if any errors are encountered
  between this and endTransaction the transaction will still be committed [attempted]". The framework does **not**
  issue a compensating `ROLLBACK` when `COMMIT;` throws.
* **SQLite's own transaction state after `SQLITE_FULL`.** `SQLITE_FULL` is on the list of errors for which "SQLite
  attempts to undo just the one statement it was working on and leave changes from prior statements within the same
  transaction intact … however, depending on the statement … it might be necessary for SQLite to rollback and cancel
  the entire transaction"; the state must be read with `sqlite3_get_autocommit()`, and "an application might want to
  respond … by explicitly issuing a ROLLBACK command" ([lang_transaction.html §3](https://sqlite.org/lang_transaction.html)).
  Practical consequence for Smush: after any `SQLiteException` from `transaction{}`, the store must be treated as
  poisoned (close + reopen the helper) before the next transaction; the test should assert that recovery works, and
  if it doesn't, that is a production fix, not a test fix.
* **What WAL does when the commit fails.** WAL's atomicity comes from the commit marker in the WAL frame group:
  readers record "the location of the last valid commit record in the WAL" as their end mark before reading, and a
  commit is only published when its record is written
  ([wal.html §2.2](https://sqlite.org/wal.html)). A commit that cannot append its frames/commit record therefore
  leaves the previous snapshot intact — no partially visible transaction, and `integrity_check` should still report
  `ok`. Related facts worth knowing when sizing the test: in WAL mode SQLite writes the dirty pages during the
  commit, WAL lives next to the DB file and shares its directory
  ([tempfiles.html](https://sqlite.org/tempfiles.html)), and very large transactions are the known pathological
  case ("for transactions in excess of a gigabyte, WAL mode may fail with an I/O or disk-full error",
  [wal.html §1.8](https://sqlite.org/wal.html)) — an enqueue is capped at `MAX_PAYLOAD_BYTES = 262_144` /
  `MAX_TOTAL_BYTES_PER_APP = 5 MiB` (`Outbox.kt:48-51`), so Smush is far from that regime by construction.
* **Durability settings already in place.** `configurePragmas()` sets `journal_mode=WAL` + `synchronous=FULL`, and
  FULL is "ACID in WAL mode"; the extra WAL fsync after each commit is what makes commits durable across power loss
  ([pragma.html#synchronous](https://sqlite.org/pragma.html)). A disk-full test is complementary to the existing
  kill test (`OutboxKillTest`): kill tests crash-residue, this tests write-refusal.
* **What the app layer must not do.** `Outbox.enqueue` validates then `put()`s inside the store transaction and does
  not catch store exceptions (`Outbox.kt:95-121`), so today a disk-full enqueue surfaces as a raw
  `SQLiteFullException` to the JS bridge. `Outbox.terminalFailureCode` deliberately returns `null` for unknown
  exception types (`Outbox.kt:84-92`), which keeps a full-disk flush failure on the retry/backoff path rather than
  marking the item `failed` — the correct polarity, and worth locking down in the test. The gap to consider (product
  decision, not test design) is mapping it to a stable `CapabilityException` code such as `STORAGE_FULL` so guests
  see a documented error instead of an Android class name.

## 3. Recommended test design for Smush

### 3.1 Shape

One new instrumented test class in the `:app` module (already the home of `OutboxPersistenceTest` /
`OutboxKillTest`, already run by `clients/android/scripts/ci-emulator-test.sh`; **no workflow change needed**):

```
clients/android/app/src/androidTest/kotlin/com/smush/app/OutboxDiskFullTest.kt
```

Production change needed first (≈5 lines, `internal` only, no behaviour change when unset): a test seam on
`SqliteOutboxStore` to (a) apply caller-supplied pragmas on every connection, reusing the existing
`configurePragmas(SqliteExecutor)` hook, and (b) read a scalar pragma on the store's connection. Sketch:

```kotlin
companion object { @JvmStatic internal var testingPragmas: List<String> = emptyList() }
// inside configurePragmas(), after the WAL/synchronous pragmas:
//   testingPragmas.forEach { exec.exec(it) }
internal fun queryScalar(sql: String): String? = writableDatabase.rawQuery(sql, null).use { … }
```

The test sets `max_page_count` to the `page_count` observed right after seeding, so it cannot be "reduced below the
current database size" (§1.1) and no new page can be allocated.

### 3.2 Test cases and assertions

1. `enqueueFailsWithoutLossWhenDbIsFull` — happy path *before* the fault: seed 2 items with distinct idempotency
   keys and ~192 KiB payloads (under `MAX_PAYLOAD_BYTES`), close, reopen, assert `Outbox.items("app") == ` the two
   items with `status = "pending"`.
2. Arm the fault (`max_page_count = page_count`), then `assertFailsWith<SQLiteException>` (assert
   `SQLiteFullException` subtype once the probe run confirms the class, and assert the message contains `full`) on
   `Outbox.enqueue(appId, pairing, 1, "notes.add", bigPayload, "diskfull-key-1")`. Loop at most ~8 enqueues with
   distinct keys so an unexpected freelist reuse cannot make the test silently pass without ever failing
   (fail the test if no exception occurred — "no failure observed" is a result, not a pass).
3. Immediately, **while still full**: `PRAGMA integrity_check` must return `ok`; `Outbox.items("app")` must still
   return exactly the two seeded items; nothing may exist under the failed idempotency key. (If the poisoned-store
   hypothesis in §2 holds, read with a fresh store instance created after the failure.)
4. Disarm (`testingPragmas = emptyList()` / raise the limit), reopen the store, and assert recovery: the two seeded
   items are intact and replayable — drive `Outbox.flush` with a recording fake `send` and assert both ids were
   attempted once, in `createdAt` order, and are now `sent`; then assert a retry of the *same* failed key now
   succeeds and lands once (idempotency preserved across the lost write).
5. `enqueueReportsFailureAtCommit` *(only if option B lands)*: same fixture, but with `RLIMIT_FSIZE` sized at the
   current `-wal` size and `SIG_IGN(SIGXFSZ)`, asserting the exception escapes `endTransaction()` (i.e. escapes
   `SqliteOutboxStore.transaction`'s `finally`) and that durability assertions 3–4 still hold. This is the case that
   proves "an enqueue whose COMMIT was refused is not reported as success".
6. `flushUnderFullDiskKeepsItemRetryable` *(cheap, same class, option F style)*: wrap the store in a decorator that
   throws `SQLiteFullException("simulated")` on the state-update transaction after a successful `send`, and assert
   `flush` leaves the item `sending`/`pending` with an incremented attempt count and a non-terminal `lastError`, so
   a later replay re-sends it and the server-side idempotency key does the dedup (pairs with AC-11).
7. Always `@After`: clear `testingPragmas`, restore any rlimit, `deleteDatabase(name)` on a `UUID`-suffixed DB name
   (the pattern `OutboxPersistenceTest` already uses), and never touch `outbox.db` itself.

Explicitly *not* asserted: which side of `setTransactionSuccessful()` the exception came from (implementation
detail that legitimately differs between option A and B), and free-space numbers (`StatFs`) — those belong to a
low-storage UI test, not to a durability test.

### 3.3 Expected CI cost and flakiness risks

* **Runtime (expected, not measured):** ~1–3 s per case for options A/F on an already-booted API 35 x86_64
  emulator — a handful of transactions on a sub-1 MB DB plus one reopen. Option B adds only the `setrlimit` and a
  JNI call, so also ~1–3 s. The AER job's own cost (boot + Gradle `connectedDebugAndroidTest`) stays as today
  (single emulator invocation, minutes), and this test rides it — no new job, no `disk-size`/`emulator-options`
  change, no `adb root`.
* **Risks, ranked.** (1) *Per-connection pragma leakage* — if the seam is applied to only one WAL connection the test
  becomes order-dependent and intermittently green; mitigated by applying it in `onConfigure`/`onOpen`. (2) *Class
  of the thrown exception* — `SQLiteFullException` vs `SQLiteDiskIOException` (§2); mitigated by asserting
  `SQLiteException` + message until a probe run records the literal, then by narrowing the assertion in the same PR
  that records the evidence in `docs/STATUS.md`. (3) *SQLite transaction left open after a failed COMMIT* (§2) —
  could turn a later assertion into `SQLiteException: cannot start a transaction within a transaction`; treat that as
  a finding for the store (reopen-on-error), not as test flake. (4) *freelist reuse / `pruneTerminalItems`
  deleting rows in the same transaction may free a page and let the insert succeed* — mitigated by payload size
  ≫ 4 KiB page size, by the bounded retry loop, and by seeding no terminal items. (5) *option B blast radius* —
  profile/tombstone writes in the same process, mitigated by a soft-only limit and `@After` restore. (6) Option C/D
  would add cross-test contamination and boot-instability risk that the other two do not have — the main reason to
  prefer A/B.
* **Ordering**: keep it in a dedicated class and give it its own DB file name so a parallel/failing sibling test
  cannot interleave WAL activity; the current CI script runs the whole `connectedDebugAndroidTest` suite in one
  invocation.

## 4. Answer summary

1. **Reliable on CI:** `PRAGMA max_page_count` (A) and `RLIMIT_FSIZE`+`SIG_IGN(SIGXFSZ)` (B), both rootless and
   self-contained; `testvfs`-style VFS injection (E) is deterministic but needs a bundled SQLite; a decorator
   (F) is deterministic but does not touch SQLite. **Not reliable on CI:** filling the data partition, in-test or
   via `UiAutomation` `dd`/`fallocate`, ± `-partition-size`/AER `disk-size` (C), and root tmpfs/loop mounts (D) — C
   because the failure point depends on incidental free space and the fill costs gigabytes (AOSP suppresses its own
   version of this test), D because it needs `adb root`, workflow-side orchestration, and SELinux loosening.
2. **Surface:** `SQLITE_FULL` → `android.database.sqlite.SQLiteFullException` (primary-code mapping in
   `android_database_SQLiteCommon.cpp`; androidx.sqlite delegates to the same framework layer). It can be thrown from
   the statement (`insertWithOnConflict`) or from `endTransaction()`/`COMMIT;`, with no compensating rollback by the
   framework. In WAL, a refused commit publishes nothing: readers keep the previous "last valid commit record" end
   mark, so prior commits survive and the file stays `integrity_check`-clean; SQLite may have rolled back one
   statement or the whole transaction, so callers must issue `ROLLBACK` (or close the DB) and re-read the state.
3. **Design:** `OutboxDiskFullTest` in `:app/src/androidTest`, arming the limit through a ~5-line internal seam in
   `SqliteOutboxStore.configurePragmas`, asserting (i) the enqueue throws, (ii) pre-existing committed items survive
   and replay exactly once via `flush`, (iii) `PRAGMA integrity_check` = `ok` before *and* after the space is freed,
   (iv) the next enqueue after recovery succeeds — plus the flush-keeps-item-retryable case; ~1–3 s of added test
   time inside the existing AER job; top flakiness risks are per-connection pragma leakage and the exact exception
   class, both settled by one probe run whose output goes into `docs/STATUS.md` before the assertion is narrowed.

## Sources

* SQLite: [pragma.html](https://sqlite.org/pragma.html) (`max_page_count`, `synchronous`, `integrity_check`),
  [rescode.html#full](https://sqlite.org/rescode.html),
  [lang_transaction.html §3](https://sqlite.org/lang_transaction.html),
  [wal.html](https://sqlite.org/wal.html),
  [tempfiles.html](https://sqlite.org/tempfiles.html),
  [forum 6ff250f471](https://sqlite.org/forum/forumpost/6ff250f471) and
  [forum f090cc7d…](https://sqlite.org/forum/info/f090cc7d2a6c369a83425d417799f5cc0442c939d00380ef8fb617bca9b9b85c),
  [forum e8997c0ed9](https://sqlite.org/forum/forumpost/e8997c0ed9) (unixWrite/`SQLITE_FULL`, `SimulateDiskfullError`),
  [commit c76408bb](https://repo.or.cz/sqlite.git/commit/c76408bb50993ab3691b880abe418ad14898098a),
  [`test_vfs.c`](https://sqlite.org/src/doc/trunk/src/test_vfs.c),
  [`ioerr.test`](https://chromium.googlesource.com/external/github.com/sqlite/sqlite/+/HEAD/test/ioerr.test)
* Android framework: [`android_database_SQLiteCommon.cpp`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/jni/android_database_SQLiteCommon.cpp),
  [`SQLiteSession.java`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/java/android/database/sqlite/SQLiteSession.java),
  [`SQLiteFullException`](https://developer.android.com/reference/android/database/sqlite/SQLiteFullException),
  [`DatabaseStressTest.java`](https://android.googlesource.com/platform/frameworks/base/+/refs/heads/main/core/tests/coretests/src/android/database/DatabaseStressTest.java),
  [`UiAutomation`](https://developer.android.com/reference/android/app/UiAutomation),
  [CTS `UiAutomationShellTest`](https://android.googlesource.com/platform/cts/+/refs/heads/main/tests/tests/uiautomation/src/android/app/uiautomation/cts/UiAutomationShellTest.java),
  [androidx.sqlite `sqlite-framework`](https://android.googlesource.com/platform/frameworks/support/+/refs/heads/androidx-main/sqlite/sqlite-framework/)
* Emulator / CI: [emulator command line (`-partition-size`, `-selinux`, `-wipe-data`)](https://developer.android.com/studio/run/emulator-commandline),
  [AER `action.yml`](https://github.com/ReactiveCircus/android-emulator-runner/blob/main/action.yml),
  [AER `src/emulator-manager.ts` @ v2.38.0](https://github.com/ReactiveCircus/android-emulator-runner/blob/v2.38.0/src/emulator-manager.ts),
  [AER #266](https://github.com/ReactiveCircus/android-emulator-runner/issues/266),
  [AER #455](https://github.com/ReactiveCircus/android-emulator-runner/issues/455),
  [rooted-AVD guidance](https://pts-project.org/octopus/android_emulator.html),
  [SO 43923996 (`adb root` and production images)](https://stackoverflow.com/questions/43923996/),
  [Chromium emulator docs (`--writable-system`)](https://chromium.googlesource.com/chromium/src.git/+/HEAD/docs/android_emulator.md)
* Linux/errno: [getrlimit(2)](https://man7.org/linux/man-pages/man2/setrlimit.2.html),
  [signal(7)](https://man7.org/linux/man-pages/man7/signal.7.html),
  [SO 33241465 (Android out-of-storage testing)](https://stackoverflow.com/questions/33241465/android-test-out-of-storage-space),
  [tmpfs ENOSPC repro without root](https://chatoverflow.dev/n/reproduce-a-real-disk-full-enospc-without-root-fill-the-container-s-dev-shm-tmpfs-c8097339ec7a),
  [linuxvox disk-full simulation guide](https://linuxvox.com/blog/testing-out-of-disk-space-in-linux/)
