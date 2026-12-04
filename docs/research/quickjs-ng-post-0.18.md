# QuickJS-NG after v0.18.0: releases, advisories, and what touches our engines

Research only — no pin, no vendor directory, no workflow was changed. Written 2026-12-04 against live
`gh api` / `curl` queries of `quickjs-ng/quickjs` (releases, tags, security-advisories, compare, commits,
issues/PRs), `api.github.com/advisories`, `api.osv.dev`, NVD's CVE endpoint, plus the local tree
(`engines/quickjs/`, `third_party/qjs-wasm/`, `internal/backend/wasm/`, `docs/ENGINE-VERSIONS.md`).
Builds/cherry-pick checks were done in a scratch dir under `/tmp` on the release tarball; nothing in the repo
was touched beyond this file. Builds on `docs/research/quickjs-ng.md` (advisory survey at the pin),
`docs/research/preview-engine-upgrade.md` (preview 0.12.1 → 0.18.0) and
`docs/research/qjs-server-ci-build.md` (how `qjs.wasm` is produced).

Scope of the question: all three surfaces target **v0.18.0** — native
(`engines/quickjs/VERSION` `tag=v0.18.0`, sha256 `6c05066a…4a9e`), the self-built server wasm
(`third_party/qjs-wasm/build.sh` `engine=d7215b0ad3fc2c562e8317fd9bca058fd4863804`, which **is** the
`v0.18.0` tag commit — "Set version to 0.18.0", 2026-11-01), and the in-progress preview build. So the only
thing that can move under us is post-tag upstream activity.

## Bottom line

1. **No newer release.** `releases[0]` is `v0.18.0` (2026-11-01, not a prerelease); the tag list tops out at
   `v0.18.0`. `master` is `6ec23107805f` (2026-12-03) and is **57 commits ahead, 0 behind**; master still
   self-reports `QJS_VERSION_MAJOR/MINOR/PATCH = 0/18/0`, so there is no in-flight version bump and no
   release candidate. `compare/v0.18.0...master` is the whole population below.
2. **No advisory covers 0.18.0.** All ten published advisories were patched at or before 0.16.0 (see table).
   The one whose GitHub range *text* is ambiguous (`GHSA-rxpx-wj25-jhqq`, `>= 0.15.1` with
   `patched_versions: 0.16.0`) is fixed in our pin: verified by reading the guard
   `if (dbuf_error(&s->byte_code)) return re_parse_out_of_memory(s);` before the disjunction goto patch at
   `engines/quickjs/src/quickjs-amalgam.c:81697-81702`, and by the upstream fix commit `c2f37ecc2`
   ("Fix OOB write in libregrexp", 2026-07-29) predating the v0.16.0 tag (2026-07-31).
3. **None of the post-pin fixes is in code we exclude, and no post-pin commit touches the std/os/libc layer we
   compile into the wasm** — the only post-pin `quickjs-libc.c` change is comment rewording in `6add9061f`.
   Every real fix is in `quickjs.c` / `libregexp.c` / `cutils.h`, i.e. compiled on **all three** surfaces.
4. **Recommendation: stay.** Details and re-check triggers in §6. Cherry-picking is *mechanically* easy on the
   wasm side and *expensive* on the native side (§5), and it would split the very parity this pin round
   established (R-01).

## 1. Advisory table, per surface

Ranges and severities are verbatim from `gh api repos/quickjs-ng/quickjs/security-advisories`
(published 2026-05-28 … 2026-07-31). "Native" = `engines/quickjs` amalgam with `QJS_BUILD_LIBC` undefined;
"wasm" = the self-built `qjs.wasm` with `-DQJS_BUILD_LIBC=ON`; "preview" = the vendored
`@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0, which vendors engine **0.12.1**.

| GHSA | sev | vulnerable range | patched | 0.18.0 (native+wasm) | 0.12.1 (preview today) |
|---|---|---|---|---|---|
| GHSA-m53g-qx47-3h38 (`Array.prototype.toReversed/toSorted/toSpliced`, `Array.with` dense-copy UAF, PoC RCE) | critical | `<0.14.1` | 0.15.0 | not affected | **affected** |
| GHSA-r6vf-p8wr-4vg9 (`set_array_length` UAF; RCE where the `os` module is built) | high | `<0.14.0` | — | not affected | **affected** |
| GHSA-9wv5-5cgr-grj6 (TypedArray `.sort` index overflow, 32-bit) | high | `<= 0.8.0` | 0.16.0 | not affected | affected |
| GHSA-jp52-chwg-2p9p (Proxy `ownKeys` overflow, 32-bit) | high | `<= 0.8.0` | 0.16.0 | not affected | affected |
| GHSA-wm7w-r6qf-3c9w (`Atomics.store` BigInt leak) | medium | `<= 0.8.0` | 0.16.0 | not affected | affected |
| GHSA-3jf7-4qfx-xc2h (`JSON.stringify` rope indentation leaks a heap address) | medium | `< 0.16.0` | 0.16.0 | not affected | **affected** |
| GHSA-52gx-967m-hxp3 (`ArrayBuffer.prototype.transfer` UAF on *external* buffers; also `rquickjs`/`rquickjs-sys` `<=0.12.1`) | high | `<= 0.15.1` | 0.16.0 | not affected | affected (needs embedder-supplied external buffers) |
| GHSA-rxpx-wj25-jhqq (RegExp alternation OOM → 4-byte OOB write in `re_parse_disjunction`) | high | `>= 0.15.1` (sloppy metadata; = `[0.15.1, 0.16.0)`) | 0.16.0 | **not affected — fix verified in the pin** (Bottom line #2) | affected |
| GHSA-v647-xff9-jxf7 (`Error.stackTraceLimit`/CallSite insertion OOM UAF) | low | `< 0.16.0` | 0.16.0 | not affected | affected |
| GHSA-crgj-9jv8-xfhq (Promise reject-function OOM UAF) | low | `< 0.16.0` | 0.16.0 | not affected | affected |

Corollary: **finishing the preview 0.18.0 build is the one action here with real advisory value** — it retires
every row above that is not already retired, including the critical `GHSA-m53g-qx47-3h38`.

Metadata caveat (repeat of a finding in `preview-engine-upgrade.md`, still true today): none of these GHSAs is
in OSV (`api.osv.dev/v1/vulns/<GHSA>` → 404 for the three spot-checked, including the critical) and none has a
CVE (`cve_id: null` for all ten). NVD knows only the pre-0.16.0 ones (`CVE-2026-120438/39/40`, published
2026-11-02, all "before 0.16.0"). So `pnpm audit`, osv-scanner and Dependabot will **never** see a QuickJS-NG
advisory that affects us; the sweep that must catch the next one is
`gh api repos/quickjs-ng/quickjs/security-advisories` compared against the three pins, i.e. this document's
method, not a package audit.

## 2. Security-relevant commits merged after v0.18.0 (all unreleased)

Grouped by what they change. PR #1923 ("Security fixes", merged 2026-11-16) and PR #1931 ("Hash table fixes",
merged 2026-11-22) carry most of them. Every one is in `quickjs.c`, `libregexp.c` or `cutils.h` —
**compiled on all three surfaces**, none is libc-only.

Use-after-free / OOB, reachable from guest JS:

* `b15a5f1ac` `Map/Set.prototype.clear` — list walk with `list_for_each_safe()` while deleting a record frees
  the next entry's key/value (`tests/bug1907.js`).
* `b3f39346b` `FinalizationRegistry.prototype.unregister` — same pattern.
* `9520aeba5` generator captured during its prologue (open `var_ref` holds the coroutine) (`tests/bug1910.js`).
* `c40c431ff` module with a pending top-level await — `js_free_module_def()` freed regardless of refcount.
* `a71d444be` module that failed to resolve inside an import cycle (`tests/bug1910`-class; needs a module
  loader, i.e. the **wasm** surface, where C registers one).
* `3d5cb148a` RegExp deletion bytecode lifetime (`#1827`); `1b519fae8` BJSON RegExp reference registration —
  in `JS_ReadRegExp`, i.e. core `quickjs.c` (the bjson *module* is libc-only), so compiled everywhere but only
  reachable through deserialization: our **wasm** bytecode load path, and on native nowhere (we never call
  `JS_ReadObject`).
* `010d0fb0a` reject `for (await using …)` outside async — `OP_await` in a plain frame left dangling
  `var_refs` into the dead C stack.
* `1a152839e` / `c83595186` / `691775ba6` / `4589fdb5b` 16-bit truncation of variable slots, captured-variable
  counts and eval/argument-scope indices → now a `SyntaxError` / compile failure instead of OOB `var_refs[]`.
* `a13b61530` do not expose internal functions through `Error.captureStackTrace`'s `CallSite.getFunction()`.
* `4a503810d` Map/Set lookups from another context; `dce8c0bb3` don't take the value of dropped iterator items.
* `16ae78260` copy string slices when interning as atoms (>1024-byte slices pinned their parent string —
  GC-invisible leak); `5da8258da` don't append in place to a string that is an atom (atom-table desync).
* `c4336a838` free the old value in the `Error.stackTraceLimit` setter; `0ee846d1c` object leak in the
  `JS_ToCStringLen2` error path; `e22ce4de4` clear `Array.find` value ownership after release.
* `947ffe4a2` stale `ta->length` from `JS_GetTypedArrayBuffer()`/`JS_GetUint8Array()` for length-tracking views
  (C API — **not called by our shim or the wrapper**, so inert for us).
* `8e7b152cc` `ArrayBuffer.prototype.transfer` throws `RangeError` past `INT32_MAX`; `e74f89717`
  `Function.prototype.toString` of a revoked proxy.

DoS / integrity hardening, not a specific CVE:

* PR #1931 series — keyed/seeded wyhash for strings, atoms, `Map`/`Set` keys (incl. rope keys), regexp class
  strings and shape tables; OS-entropy seeding of hashes and `Math.random`; cached string hash; one pointer per
  `Map`/`Set` bucket; `79bfe5a28` caps an object at 2²⁶−1 properties. This is the HashDoS story
  `quickjs-ng.md` already flagged as "relevant because guest apps are untrusted input".
  Seeding is done in `JS_NewRuntime2/3` via `js__random_bytes()` (`cutils.h`): `arc4random_buf` on Apple,
  `SYS_getrandom` then `/dev/urandom` on Linux/Android, and **`getentropy()` under `__wasi__`**, which wasi-libc
  backs with `__wasi_random_get` — already satisfied: the shipped module imports `wasi_snapshot_preview1.random_get`
  and the binding supplies host entropy (`WithRandSource(crypto/rand.Reader)`, `third_party/qjs-wasm/README.md`).
  Caveat: `JS_NewRuntime*` now **returns NULL when entropy fails**; `smush_engine.c:220` already maps a NULL
  runtime to `SMUSH_ERR_OOM`, so the native path degrades safely.
* `ba8db47f2` opt-in reference-count saturation (CMake-gated, default off).
* Correctness/spec fixes with an OOM angle: `147d01c50` Date setters with non-finite args, `b2a9cdf21`
  async-module rejection-handler arity, `70aaed7c8` rest-param `length`.
* Docs hardening that changes *our* obligations: `900a454c8` (PR #1940) rewords SECURITY.md and `quickjs.h` to
  say **all** `JS_ReadObject` input must be trusted, not just bytecode-with-flag, after upstream closed
  #1900 (deserialized RegExp bytecode executed without `JS_READ_OBJ_BYTECODE`; also item 1 of the #1902 audit)
  as out of scope, and declined PR #1938 (recompile deserialized RegExps).

## 3. Still open upstream, affects 0.18.0, in code we compile

Not fixed anywhere, so neither a bump nor a cherry-pick today would help:

* PR #1949 (2026-11-24, open) "Fix some parser OOM crashes" — unchecked labels, truncated bytecode, leaked
  relocations. `quickjs.c`.
* PR #1975 (2026-12-04, open) GC crash when `resize_properties()` cannot grow a shape's property table —
  "a NULL write natively, list corruption on wasm32". This one is directly in our OOM path (we run guests
  against a memory limit and expect OOM to be survivable).
* PR #1976 (open) `JS_ReadObjectAtoms()` OOM; PR #1977 (open) BigInt leak in `js_bigint_pow` and string
  comparison errors; issue #1932 (open) collectable cycles OOM when the GC threshold exceeds the memory limit.
* Issue #1902 (open) is an unreviewed AI-produced audit (27 findings) against master at `d4187c7e4` — i.e.
  against 0.18.0. Maintainers have confirmed the JS_ReadObject/WriteObject items are out of scope
  (comment 2026-11-22, PR #1940) and one finding as a false positive; several others correspond to the
  post-pin fixes in §2 (items 4, 5, 7, 10, 11, 14, 19, 24). Issue #1917 (open) points at Telegram's fork
  carrying memory-safety fixes that are not upstream. Treat both as a signal that more post-pin fixes are
  coming, not as a list of holes in our build.
* Issue #1899 (open) UAF while iterating the unhandled-rejection list — **quickjs-libc only, and unreachable in
  our wasm build**: the fastschema wrapper leaves `js_std_promise_rejection_tracker` commented out
  (`qjs.c:49`, and our `01-module-loader-attributes.patch` keeps it commented), so
  `rejected_promise_list` is never populated and `js_std_promise_rejection_check()` (which also ends in
  `exit(1)`) finds it empty. Native excludes libc entirely.
* PR #1952 (open) quickjs-libc `os`-message-port UAF: `os.Worker` is compiled out of our wasm
  (`USE_WORKER` needs `JS_HAVE_THREADS`; `strings` over the shipped `qjs-0.18.0.wasm` finds `exec` and no
  `Worker`), so it does not apply to us today.

## 4. Does any of it touch code we compile?

| Post-pin change | native (no `QJS_BUILD_LIBC`) | server wasm (`-DQJS_BUILD_LIBC=ON`, `build.sh:46`) |
|---|---|---|
| `quickjs.c` fixes and hardening (§2) | yes | yes |
| `libregexp.c` / `cutils.h` (incl. wyhash keyed hashing) | yes | yes |
| `quickjs-libc.c` (std/os/bjson modules) | **no** — `amalgam.js` wraps the whole libc layer in `#ifdef QJS_BUILD_LIBC`; `engines/quickjs/shim/Makefile:9` documents it | yes — but the only post-pin libc commit (`6add9061f`) is comment-only |
| deserialization paths only (`1b519fae8`; #1976) | compiled but never reached — native never calls `JS_ReadObject` | reached by the bundle-bytecode load (invariant note below) |
| libc promise-rejection list (#1899), `os.Worker` (#1952) | **no** | compiled, but unreachable: tracker not installed, `os.Worker` compiled out (§3) |

Wasm-side invariant worth recording while we are here: the guest reaches `qjs:std` / `qjs:os` / `qjs:bjson`
regardless of lockdown (`internal/backend/wasm/isolation_test.go` header comment: the engine registers them and
the binding cannot unregister them; `guest.go` deletes the globals but dynamic `import("qjs:os")` still
resolves), and the wrapper deserializes bundle bytecode with `JS_READ_OBJ_BYTECODE`
(`qjswasm/eval.c load_buf`). Both are contained by *our* invariants, not by QuickJS: containment by the
deny-dir WASI mount, and bytecode trust because the bytes come from compiling the exact bundle source we
hashed (`internal/backend/wasm/compilecache.go`, in-memory LRU keyed by SHA-256 of bundle bytes + engine
bytes). After upstream's #1940 rewording, "bytecode we produced from bytes we verified" is the documented bar —
worth keeping as an explicit invariant if that cache is ever persisted.

## 5. Cost of the two alternatives, measured

*Cherry-pick (§2's security set, 23 commits) onto the v0.18.0 tree:* on the split sources this is cheap —
`patch -p1` applied all 23 in date order to the extracted `v0.18.0` tarball with zero rejects (`a71d444be`
needs `--fuzz=3` only when picked out of order, ahead of its own predecessors), and the patched `quickjs.c`
compiles (`gcc -D_GNU_SOURCE -O1 -fsyntax-only`, exit 0). Tests were **not** run
(no full interpreter link attempted) — do not read that as "the fixes work here", only as "they port".
The pick set does **not** depend on the #1931 hash series. Where it stops being cheap is our own plumbing:

* native consumes the **release amalgam** and pins it two ways (`engines/quickjs/VERSION` sha256 +
  the committed per-file manifest `engines/quickjs/files.sha256`, the RR14-002 trust anchor). Patched sources
  must be re-amalgamated (`make amalgam` → runs the freshly built `qjs` over `amalgam.js`) and both pins
  regenerated, i.e. a new trusted-build step plus review of the generated bytes; `scripts/fetch-quickjs.sh`
  has no path for it today.
* wasm already has the mechanism (`build.sh:37-40` applies `third_party/qjs-wasm/engine-patches/*.patch` to the
  engine tree after the pin check), so adding the picks is a few files — but every pick changes the artifact
  bytes, so the reproducible double-build run, `qjs-0.18.0.wasm`'s SHA-256, `engine.go`,
  `engine_pin_test.go`, `fixtures/engine-versions.json`, `docs/ENGINE-VERSIONS.md`, `docs/THIRD-PARTY.md` and
  `NOTICE` all get refreshed, and the wasm engine stops being byte-equivalent to any upstream tag.

*Bump to master (`6ec23107805f`):* our compatibility surface survives — `JS_NewRuntime` and every `JS_*` symbol
the shim uses still exist (11 spot-checked declarations are byte-identical between the pinned `quickjs.h` and
master's, including `JS_DeleteProperty`, `JS_SetHostPromiseRejectionTracker`, `JS_ComputeMemoryUsage`;
`JSMemoryUsage` is unchanged; `JSInterruptHandler` keeps the `JSContext *` first arg that 0.18.0 introduced and
that `smush_engine.c:22` matches). Our own engine patch survives too: both of its anchor sites (the
`in_out_of_memory` struct field and the `JS_Throw` prologue) are unchanged in master's `quickjs.c`.
`BC_VERSION` is 29 at the pin and on master, so the compile-cache key story stays coherent. But master is
unreleased, untagged and post-audit: a bump pins moving code, breaks the "tag == commit" property the wasm pin
holds (`engine=d7215b0a` *is* `v0.18.0`), and the same re-amalgamation cost as above applies to native.

## 6. Recommendation

**Stay on v0.18.0 on all three surfaces. Do not cherry-pick; do not bump to master.**

* No newer release exists; the pin is the newest tag; the wasm pin is literally that tag's commit.
* No advisory range includes 0.18.0 — including the one ambiguous range, whose fix is verified present.
* The 57 post-tag commits are worth having but are unreleased, and every fix in them addresses a bug that our
  layers already bound in practice: guest JS runs under a slice deadline, a `JS_SetMemoryLimit` cap and an
  uncatchable-OOM path (native), inside a WASI instance with a deny mount and host-side budgets (server), and
  preview is a dev-time convenience surface.
* The only action with concrete security value right now is **completing the preview 0.18.0 build**
  (`docs/research/preview-engine-upgrade.md` option A): preview is still on 0.12.1 and is the surface with
  critical/multiple high advisories open.
* Cherry-picking the §2 set onto native or wasm buys defense in depth at the price of (a) byte-divergent
  engines between surfaces — the exact R-01 debt this round just closed — and (b) replacing a
  tag-verifiable artifact with a locally-built one, against RR14-002's provenance story. If a specific §2 or §3
  item is ever demonstrated reachable against our guest corpus, prefer to fix it at the surface that can
  contain it and take the fix upstream, rather than carrying a private patch series.

Re-check triggers (any one of them re-opens this document):

1. A new tag (`v0.18.1`/`v0.19.0`). Cadence so far has been roughly one release every 4–6 weeks
   (0.16.0 Jul 31 → 0.16.1 Aug 4 → 0.16.2 Aug 20 → 0.17.0 Sep 18 → 0.18.0 Nov 1) and a month of master already
   contains a "Security fixes" batch plus a hash-hardening series, so a release before end of year is likely.
   On any new tag: re-run the advisory table, rebuild native from the new amalgam (regenerate
   `engines/quickjs/files.sha256`), rebuild `qjs.wasm` with `engine=` set to the new tag commit, and re-verify
   the parity fixtures per the repo's regen checklist.
2. A new advisory whose range reaches 0.18.0 (remember: invisible to OSV/npm audit — only
   `gh api repos/quickjs-ng/quickjs/security-advisories` will show it).
3. Upstream merging #1949 or #1975 (parser-OOM and shape-resize GC crashes): both are in the OOM path we
   actually exercise, and #1975's author reports list corruption on wasm32 specifically.
4. A change to our own invariants: persisting bundle bytecode anywhere, enabling `os.Worker`/threads in the
   wasm build, installing `js_std_promise_rejection_tracker`, or handing attacker-chosen bytes to
   `JS_ReadObject` — each of those turns §3/#1900/#1902 items from theoretical into reachable.
