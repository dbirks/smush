# Shared native engine shim (`smush_engine`) — QuickJS-NG host with resource limits

The C engine used by both native clients (Apple via `clients/apple`, Android via `clients/android`,
docs/ARCHITECTURE.md §11). It implements the guest↔host bridge of docs/ARCHITECTURE.md §6.1 on top of
QuickJS-NG, with hard caps for memory, synchronous run time, timers and message size (R-01, R-04, AC-07, AC-30).

* Public API: [`smush_engine.h`](smush_engine.h) — unchanged signatures.
* Implementation split by concern: `smush_engine.c` (lifecycle, slice deadlines, entry points),
  `smush_host.c` (`__smushHost`, timers, `console`, global sanitising), `smush_util.c`
  (clock, error formatting, UTF-8, posting), private `smush_internal.h`.
* Extra API declarations live in `smush_engine_extra.h`; the pinned `smush_engine.h` is untouched.
* Engine version: QuickJS-NG from [`engines/quickjs/VERSION`](../VERSION) (pinned tag + sha256), fetched by
  `scripts/fetch-quickjs.sh` into `engines/quickjs/src/` (gitignored).

## Build contract (the part that keeps the sandbox closed)

`quickjs-amalgam.c` must be compiled **without `QJS_BUILD_LIBC`**:

* The whole quickjs-libc layer — `js_std_*` helpers, `js_init_module_std`, `js_init_module_os`, the
  POSIX/Windows glue — sits inside `#ifdef QJS_BUILD_LIBC` (lines 84807–89980 of the v0.18.0 amalgamation),
  so leaving the macro **undefined** excludes it from the object file. The shim never references it.
  (The amalgamation's first lines only `#define _GNU_SOURCE` *when* `QJS_BUILD_LIBC` is set; irrelevant here.)
* Evidence after a build: `nm -u .work-native-engine-shim/o2/quickjs-amalgam.o` contains no `popen`, `fork`, `exec*`, `socket`,
  `getaddrinfo` or file-entry points — nothing that could reach the network or the filesystem is linked in.
* Compile the amalgamation with `-std=gnu11` (not `-std=c11`): it needs `alloca()` and `struct tm.tm_gmtoff`,
  which strict-c/POSIX translation units hide. GCC's `-std=gnu11` is the default upstream uses.
* The amalgamation is not clean at `-Wall -Wextra`, so that one translation unit is built with `-w`; the shim
  and the harness are built with `-Wall -Wextra` and must produce no diagnostics.
* `JS_SetModuleLoaderFunc*` is never called and no module intrinsics are added, so `import`/`require` of
  anything (including the `std`/`os` modules) is unavailable to the guest. `JS_SetCanBlock(rt, false)` makes
  `Atomics.wait` unusable, and `JS_SetMaxStackSize`/`JS_SetMemoryLimit`/`JS_SetInterruptHandler` are set from
  `SmushLimits` before the context is created.

The amalgamation translation unit is built with `-w` because GCC has no `-Wno-everything`; that flag is
applied to `quickjs-amalgam.c` only.

`make -C engines/quickjs/shim all` compiles both flavours (`-O1 -g -fsanitize=address,undefined` and plain
`-O2`). If ASan/UBSan are unavailable on the host (no `libasan`/`libubsan`), the sanitizer link fails; use
`make test-o2`, which runs the same harness without sanitizers.

## Semantics (what the Swift/Kotlin hosts can rely on)

* **Thread model**: one engine, one thread (the app's serial JS queue). No locks.
* **Slice deadline**: every entry point (`eval`, `start`, `deliver`, `fire_timer`, `drain`) sets
  `deadline = CLOCK_MONOTONIC + slice_ms` and the QuickJS interrupt handler trips at that instant. The
  monotonic clock is used on purpose — `SmushHostCallbacks.now_ms` may be a frozen fake clock in tests, and a
  deadline must still expire inside `while (true) {}`. On trip: `SMUSH_ERR_INTERRUPTED`, the engine is marked
  dead and every later call returns `SMUSH_ERR_INVALID` until the host disposes it. `JS_ThrowInterrupted` is
  an uncatchable error, so guest `try/catch` cannot swallow it.
* **OOM**: `JS_SetMemoryLimit(limits.memory_bytes)`; the resulting `InternalError: out of memory` is mapped to
  `SMUSH_ERR_OOM` and also marks the engine dead. `SMUSH_ERR_TOO_LARGE` covers oversized `deliver` payloads;
  `SMUSH_ERR_QUOTA` is reserved (the timer quota is enforced in JS, see below).
* **`__smushHost.post(string)`**: only strings; `RangeError` above `limits.max_message_bytes`, `TypeError` on
  invalid UTF-8 or embedded NUL; the payload is copied before the callback, so the host may keep the pointer
  only until the callback returns.
* **Timers**: `setTimeout(fn, ms, ...args)` / `clearTimeout(id)`; ids are `uint32` incrementing from 1 and are
  recycled never (the counter wraps before ids are reused). The callback and its arguments are held in a table
  of `limits.max_pending_timers` slots; at capacity `setTimeout` throws `RangeError` in the guest (that is how
  the quota surfaces — no `SMUSH_ERR_QUOTA`). `schedule_timer`/`cancel_timer` are always told, `fire_timer`
  ignores cleared/unknown ids, and a throwing callback is posted as
  `{"type":"log","level":"error","message":"<name>: <message>\n<stack>"}` and returns `SMUSH_ERR_EXCEPTION`
  without killing the engine. Nothing in the timer path blocks.
* **console**: `log`/`info` → `"level":"info"`, `warn` → `"warn"`, `error` → `"error"`, `debug` → `"debug"`.
  Arguments are `String()`-ed, joined by one space, truncated to 4096 bytes on a UTF-8 boundary; the JSON is
  built with `JSON.stringify` inside the engine, so escaping is never hand-rolled. `console` is writable (a
  guest may replace it); `__smushHost` is not.
* **Globals**: `globalThis.__smushHost` is defined non-writable/non-configurable. Besides the ECMAScript
  built-ins QuickJS-NG provides, only `setTimeout`, `clearTimeout` and `console` are added. On startup the shim
  deletes `print`, `std`, `os`, `scriptArgs`, `gc`, `navigator`, `atob`, `btoa`, `escape`, `unescape`,
  `performance`, `require`, `fetch`, `XMLHttpRequest`, `process`, `module`, `exports`, `Buffer` if present.
  The `globals` case prints the resulting `Object.getOwnPropertyNames(globalThis)` — the harness fails if any
  denied name becomes visible again. No `TextEncoder`/`TextDecoder` (v1), no DOM, no filesystem, no network.
* **`start`/`deliver`**: `globalThis.__smushGuest` (and the `.start`/`.receive` method) is looked up on every
  call, so a bundle may install it late; a missing guest is `SMUSH_ERR_INVALID` with a message naming it.
* **Jobs**: each successful entry point drains pending promise jobs inside the same slice. An implicit drain
  stops at the first throwing job and reports `SMUSH_ERR_EXCEPTION`; the explicit `smush_engine_drain` keeps
  draining and reports the first error only. Host rejection tracking posts unhandled rejections as error logs.
* **Errors**: `smush_engine_last_error()` is `"<name>: <message>\n<stack>"` truncated to 4 KiB, empty after a
  successful call, owned by the engine until the next call.
* **`smush_engine_free`**: cancels every pending timer through `cancel_timer` before destroying the runtime.

### Functions added to the API (reported; `smush_engine.h` is untouched)

Declared in `smush_engine_extra.h`, defined in `smush_engine.c`:

* `void smush_engine_set_slice_ms(SmushEngine *e, uint32_t slice_ms);` — per-call slice override, so the host
  can give the startup bundle eval the longer 2000 ms budget (§6.1) and the 100 ms budget afterwards.
  `0` restores `limits.slice_ms`.
* `uint32_t smush_engine_pending_timers(SmushEngine *e);` — pending timer count for host diagnostics/tests.

## Linux test harness

`make test` builds the ASan/UBSan harness and prints one `PASS`/`FAIL` line per case (exit status 0 only when
every case passes). The fake host (`test/harness_host.c`, shared decls in `test/harness.h`) captures posted messages in an array, owns a fake
clock, and keeps a timer queue it fires in due order; each case loads a JS fixture from `test/fixtures/`.

| Case | Fixture | Proves |
|---|---|---|
| `hello` | `hello.js` | one `ui.commit` after `start`, `__smushHost.now()` works, heap size reported |
| `limits` | – | `smush_engine_default_limits` matches the watch/phone budget |
| `noguest` | `noguest.js` | missing `__smushGuest` → `SMUSH_ERR_INVALID` + message |
| `counter` | `counter.js` | `ui.event` → revision 2 with text `"1"` |
| `promise` | `promise.js` | microtask chain resolves inside the drain of `start`, bridge request/response round trip, unhandled rejection → error log |
| `timers` | `timers.js` | ids from 1, `clearTimeout` cancels, due order `A,C`, 257th `setTimeout` throws `RangeError`, `free` cancels all |
| `timer_error` | `timererror.js` | throwing timer → error log, engine stays usable |
| `loop` | `loop.js` | `while(true){}` → `SMUSH_ERR_INTERRUPTED` within `slice_ms`+50 ms (measured with `clock_gettime`), later calls `SMUSH_ERR_INVALID` |
| `oom` | `oom.js` | 16 MiB limit → `SMUSH_ERR_OOM`, engine dead, process survives |
| `globals` | `globals.js` | `typeof` of the denied globals is `"undefined"`, `__smushHost` cannot be replaced |
| `bigmsg` | `bigmsg.js` | 2 MiB post → `RangeError` in guest, nothing oversized reaches the host |
| `stack` | `stack.js` | runaway recursion → `RangeError`, not a crash |
| `bad_input` | `counter.js` + inline | null/empty/embedded-NUL/invalid-UTF-8 → `SMUSH_ERR_INVALID`, oversized → `SMUSH_ERR_TOO_LARGE`, guest throw → `EXCEPTION` with name+stack, `post('a\u0000b')` → `TypeError` |
| `console` | `console.js` | levels, `String()`-ing and joining of arguments, 4096-byte truncation |
| `protocol_ui_fixtures` | `protocol/fixtures/ui/valid-*.json` | every shared ui-tree fixture is committed by the shim (skipped when the directory does not exist yet) |

`make test-o2` runs the same suite against the plain `-O2` build. To run one case:
`.work-native-engine-shim/asan/smush_test test/fixtures ../../../protocol/fixtures/ui <case>`.
