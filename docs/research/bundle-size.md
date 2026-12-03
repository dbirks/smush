# React app bundle size against the watch budgets, and what the build should do by default

Measured and researched 2026-12-03 on this machine. Read-only research: **no code, no pin and no fixture was
changed.** Numbers come from the commands recorded in §6; anything labelled *estimated* is derived, and
anything about watch/phone hardware is **not measured** (spec AC line "Set test budgets by watch hardware evidence,
not desktop success", SDK-07).

Scope: the SDK-built React starter `protocol/fixtures/bundles/sdk-react-counter/bundle.js` (755,347 B) and the raw
SDK counter `protocol/fixtures/bundles/sdk-counter/bundle.js` (233,113 B). The no-SDK fixture
`protocol/fixtures/bundles/counter/bundle.js` is 1,177 B.

## 1. Budgets that exist today

| Where | Limit | File:line |
|---|---|---|
| Spec B-03 initial limits | 2 MiB uncompressed **watch** JS bundle, 10 MiB phone, 10 MiB watch assets total, "tune based on hardware" | `SMUSH_IMPLEMENTATION_SPEC.md:241` |
| Spec runtime budgets | watch 16 MiB JS heap, phone 32 MiB, 512 KiB stack, 100 ms synchronous event slice, 2 s startup, ≤256 pending calls, ≤500 watch nodes / 2,000 phone, ≤256 KiB serialized watch tree | `SMUSH_IMPLEMENTATION_SPEC.md:255` |
| Spec targets | cached Hello cold start ≤2 s to usable UI, tap-to-render p95 ≤150 ms, watch JS heap ≤16 MiB for starter apps | `SMUSH_IMPLEMENTATION_SPEC.md:629` |
| Build-time enforcement | `sizeLimit()`: watchos `2<<20`, every other target `10<<20`; exceeded → `QUOTA` problem | `internal/build/bundle.go:53`, `:219` |
| Server release validation | `MaxEntryBytesWatch = 2<<20`, `MaxEntryBytesPhone = 10<<20`, `MaxAssetsTotal = 10<<20`; tightest target in the manifest wins | `internal/releases/validate.go:29-33`, `:161`, `:196` |
| Native engine limits (shared C shim) | `memory_bytes` 16 MiB watch / 32 MiB phone, `stack_bytes` 512 KiB, `slice_ms` 100, `max_message_bytes` 1 MiB | `engines/quickjs/shim/smush_engine.c:180-184` |
| Startup eval slice | Apple raises the slice to 2,000 ms for the initial bundle eval + `start`, then restores (0 → 100 ms); Android mirrors it; preview uses `EVAL_SLICE_MS = 2000` | `clients/apple/Packages/SmushCore/Sources/SmushCore/AppInstance.swift:105-121`, `clients/android/quickjs/src/main/kotlin/com/smush/quickjs/QuickJsEngine.kt:40-45,109`, `packages/preview/src/vm.ts:15-16` |
| Tree limits | preview + Swift + Kotlin validators use the watch/phone node and tree-byte counts | `packages/preview/src/protocol/validateTree.ts:500-518`, `clients/apple/.../TreeValidator.swift:180` |

One bundle serves the whole manifest target set (deploy picks the tightest target only for the size check:
`internal/cli/cmd_deploy.go:49-57`), so **any per-target size policy is really a watch policy**.

## 2. Baseline: the React starter today is unminified

`smush deploy` and `smush build` call `build.Bundle` with `build.Options{Target: …}` only — `Options.Minify`
(`internal/build/bundle.go:22,145-148`) is plumbed through the Go API but **no CLI path ever sets it**, and
`build`/`deploy` expose no `--minify` flag. So every committed and deployed bundle is the 738 KiB unminified IIFE.

| Build | bytes | KiB | % of the 2 MiB watch budget |
|---|---:|---:|---:|
| React counter, as shipped (unminified) | 755,347 | 737.6 | 36.0 % |
| React counter, esbuild `--minify` | 256,426 | 250.4 | 12.2 % |
| …same, gzip -9 | 67,196 | 65.6 | 3.2 % |
| …same, brotli -q 11 | 58,318 | 57.0 | 2.8 % |
| React counter **without** the `NODE_ENV` define (dev React) | 1,617,394 | 1,579.5 | 77.1 % |
| …dev React, minified | 533,831 | 521.3 | 25.5 % |
| Raw SDK counter (no React), as shipped | 233,113 | 227.6 | 11.1 % |
| Raw SDK counter, minified | 106,089 | 103.6 | 5.1 % |
| Raw counter, no SDK at all | 1,177 | 1.1 | 0.05 % |

Minification is a **66 % cut** (2.94×) and puts the React starter at 12 % of the watch limit instead of 36 %.
Most of that win is identifier mangling: `--minify-whitespace` alone → 477,100 B,
`--minify-syntax --minify-whitespace` → 463,189 B, full `--minify` → 256,426 B.

The dev-build row is the reason `Define: {"process.env.NODE_ENV": "\"production\""}`
(`internal/build/bundle.go:137`) is load-bearing rather than cosmetic: without it the same app measures
1,617,394 B = 1.54 MiB = 77 % of the watch budget, and one more dependency would hit the 2 MiB wall.
esbuild's *automatic* production define only applies when all minify
options are on, so removing the explicit define would also silently change the unminified release path
(esbuild docs, "Define"; issue evanw/esbuild#12). Keep the explicit define and add the dev-build guard of §5.4.

Lowering the syntax target does not help. Re-minifying the fixture: es2022 = 256,426 B (identical to es2020),
es2017 = 257,483 B (+1.0 KB); rebuilding the sources at es2015 cost +1.2 KB over the es2020 build. Keep `ES2020`.

## 3. Where the bytes are

Metafile inputs from the same sources (`examples/counter-react`, workspace build: 753,274 B out vs the kit-built
fixture's 755,347 B — 0.3 % apart, so the split is representative). "standalone min" minifies each input file by
itself; "share of minified bundle" scales those to the real bundle (Σ 289,636 → 255,281, factor 0.881, because
bundling dedupes helpers and scopes).

| Input (package) | source bytes | standalone min | share of the minified bundle |
|---|---:|---:|---:|
| react-reconciler 0.34.0 (`cjs/react-reconciler.production.js` 457,804 + 3 files) | 458,738 | 130,254 | ≈114,800 (45 %) |
| @smush/protocol (8 files; `generated/capabilities.js` 177,626, `generated/schemas.js` 64,756) | 276,196 | 100,797 | ≈88,800 (35 %) |
| @smush/sdk (24 files) | 32,202 | 14,403 | ≈12,700 (5 %) |
| @smush/runtime (8 files) | 24,546 | 12,114 | ≈10,700 (4 %) |
| react 19.3.1 (4 files) | 19,412 | 11,265 | ≈9,900 (4 %) |
| @smush/react (6 files) | 15,139 | 7,246 | ≈6,400 (2.5 %) |
| @smush/ui (6 files) | 14,936 | 6,532 | ≈5,800 (2.3 %) |
| scheduler 0.28.0 | 10,375 | 6,030 | ≈5,300 (2 %) |
| app sources (`src/main.tsx` + the synthetic `__smush_entry.ts` wrapper) | 2,188 | 995 | ≈900 (0.3 %) |

Independent cross-checks: splitting the shipped unminified fixture on esbuild's `// <path>` section markers gives
react-reconciler 472,638 B (62.6 %) and @smush/protocol 203,134 B (26.9 %); and a differential build with
`@smush/protocol` aliased to a stub drops the minified bundle from 255,281 B to 164,074 B — a 91,207 B (36 %)
real contribution, matching the table.

Two structural facts follow:

* **react-reconciler is indivisible.** react-reconciler@0.34.0 ships `main: index.js` and `files: ["cjs/…"]` only
  (no `module`, no ESM `exports`), so esbuild cannot tree-shake it at all (esbuild docs, "Tree shaking"/API:
  shaking works on ES modules, not CommonJS). Its `.production.js` alone is 129,615 B minified / 39,345 B gzipped /
  34,664 B brotli; `.development.js` is 813,914 B, i.e. 1.77× the prod file, which is the dev-build blow-up above.
  React DOM's own copy of the reconciler was described as "~93 KB" in react/react#24979; our numbers are the
  measured ones and should be trusted over that comment.
* **The SDK's own biggest item is documentation data.** `capabilityRegistry` is one literal of 53 methods carrying
  `examples`, `description`, `errors` and `consent`. Minified as-is: 63,161 B. Without `examples`: 56,731. Without
  `examples` + `description`: 50,659. Also without `errors` + `consent`: 46,739. Filtered to the 7 ids this app
  actually needs (`storage.*`, `capabilities.*`, `ui.*`): 5,778 B (4,664 without examples/description). The
  registry is only read to build an id→row index (`packages/sdk/src/invoke.ts:8`), so this is a pruning target,
  not a requirement — see §5.3.

## 4. Parse/eval and heap cost of the unminified bundle

Measured in the **preview** engine (QuickJS-NG 0.12.1 WASM via `quickjs-emscripten-core` 0.32.0, Node 26, x86_64
desktop, 16 MiB runtime limit, 512 KiB stack, median of 5). This is not a watch, and the native pin is
QuickJS-NG v0.18.0, so these are direction-of-travel numbers only.

| Bundle | compile-only (parse) ms | full eval ms | heap after eval (B) | objects | JS functions |
|---|---:|---:|---:|---:|---:|
| React counter unminified (755,347) | 48.3 | 50.6 | 1,851,209 | 3,328 | 792 |
| React counter minified (256,426) | 33.9 | 37.3 | 1,062,665 | 3,328 | 792 |
| Raw SDK counter unminified (233,113) | 15.8 | 18.2 | 427,725 | 2,476 | 119 |
| Raw SDK counter minified (106,089) | 11.6 | 13.8 | 404,343 | 2,476 | 119 |

* Minification removed 14.4 ms of the 48.3 ms parse phase (−30 %) **and 788,544 B (−43 %) of startup heap** for the
  React app. Object and function counts are identical, so the heap win is retained source text and atoms, not
  behaviour — QuickJS keeps function source unless it is stripped, so shipping 738 KiB of readable JS means the
  16 MiB watch heap is paying for it. Minified startup heap: 1.01 MiB of 16 MiB (6.3 %) vs 1.77 MiB (11.0 %).
* Parsing dominates startup: ~91 % of the eval time is the compile phase, which is exactly what bytecode
  precompilation targets (§5.5).
* Event handling was not measured here, so the 100 ms event slice is out of scope for these numbers; what this
  measures against is the 2,000 ms startup slice. On watch-class silicon the desktop numbers are a lower bound;
  not measured.

## 5. Options, with numbers

### 5.1 Minify release builds by default (recommend)

`Options.Minify` already sets `MinifyWhitespace`/`MinifyIdentifiers`/`MinifySyntax`
(`internal/build/bundle.go:145-148`); it just needs to be turned on for anything that becomes a generation.
Effect: 755,347 → 256,426 B, startup heap −0.79 MiB, parse −30 %, and 36 % → 12 % of the watch limit.
Determinism is unaffected (esbuild minification is deterministic; the fixture regeneration path is
`scripts/regen-sdk-fixture.sh`). Property mangling must stay off: the bundle boundary is `globalThis.__smushApp`,
`__smushHost` and `__smushGuest.*` method names plus JSON wire keys, and `--mangle-props` has no reserved-name
pattern wide enough to protect that surface safely — verified only that the names survive plain `--minify`
(2 × `globalThis.__smushApp`, 1 × `globalThis.__smushHost` in the minified fixture, which also evaluated cleanly in
§4). Sourcemaps stay `SourceMapExternal` and debug-only, per B-02 ("Source maps private/local debug only").

Because one bundle serves every declared target, this is not watch-only opt-in — it is the release default for
phone and preview too, which is also what the 2 s/150 ms targets want. Keep `smush build` unminified (or add
`--no-minify`) so local stack traces stay readable, and minify in the deploy/release path.

### 5.2 Report size at build time, don't wait for the deploy-time wall

Today size is only checked against the hard limit (`bundle.go:219` / `validate.go:161`). A starter at 738 KiB uses a
third of the budget silently; a dependency that pulls the development React build lands at 1.54 MiB and fails only
when someone deploys. Recommend: emit per-package input bytes (already collected in `build.Result.Inputs`) plus
minified/gzip size, and warn at 50 % of the target limit.

### 5.3 Ship a pruned capability registry (≈22 % of the minified watch bundle)

Options, in ascending intrusiveness: (a) generate the runtime registry without `examples`/`description`
(doc-only fields; −12.5 KB minified, docs stay in the human-readable schema docs and `@smush/protocol` types);
(b) filter `capabilityRegistry` to the manifest's `requestedCapabilities` plus a fixed core set
(`capabilities.*`, `ui.*`, `device.*`) in a build-time plugin or an extra `"smush"` export condition on
`@smush/protocol` — measured potential 63,161 → 5,778 B for this app, ≈57 KB, i.e. 22 % of the minified bundle;
(c) leave it and accept it. B-02 makes runtime checks authoritative, so an absent row must fail closed with the same
typed error the host already produces for an ungranted capability; the host is authoritative either way. Note that
no package currently declares a `"smush"` export condition (`packages/protocol/package.json` exports only `.`),
while the build passes `Conditions: ["smush","import","default"]`, so (b) needs a small kit change.

### 5.4 Keep the production React build, and make that checkable

Add a metafile assertion that no input path matches `\.development\.js$` (React and react-reconciler both ship
paired builds) and warn if the `process.env.NODE_ENV` define is overridden by app code. Cost of losing it on this
app: +864,061 B unminified (753,333 → 1,617,394) and +278,550 B minified (255,281 → 533,831).

### 5.5 QuickJS bytecode (`qjsc`) — worth a prototype, not a release format

Native pin is quickjs-ng `v0.18.0` (`engines/quickjs/VERSION`); the vendored source has `#define BC_VERSION 29`
(`engines/quickjs/src/quickjs-amalgam.c:50984`), `JS_ReadObject`/`JS_EvalFunction` and
`JS_WRITE_OBJ_STRIP_SOURCE`/`STRIP_DEBUG` (`engines/quickjs/src/quickjs.h:1307-1328`). Upstream is explicit that
"the bytecode format is linked to a given QuickJS version. Moreover, no security check is done before its
execution. Hence the bytecode should not be loaded from untrusted sources"
(`docs/docs/developer-guide/intro.md` in quickjs-ng/quickjs) and that bytecode is endian-dependent
(`docs/docs/building.md:31`). `qjsc -b` produces raw bytecode; the fetch script pulls only the amalgam zip, so the
compiler tool is not in the tree today.

Implications: (i) server-built bytecode cannot be a single signed artifact across native (0.18.0) and preview WASM
(0.12.1), little- vs big-endian hosts, or future engine bumps; (ii) untrusted bytecode is an engine-level risk that
our threat model does not want to widen — the engine "is not a complete security boundary" already (R-01);
(iii) the compiler is already inside the shipped engine, so the **host can produce its own cache at install time**
with `JS_Eval(..., JS_EVAL_FLAG_COMPILE_ONLY)` + `JS_WriteObject(STRIP_SOURCE)` and load with `JS_ReadObject` +
`JS_EvalFunction` — roughly a new `smush_engine_eval_bytecode`/`…compile` pair plus a cache keyed by
(content hash, engine build) and a source fallback. That keeps the signed artifact readable JS and the derived cache
device-local. Payoff: §4 says ~91 % of startup eval is parse; a project using QuickJS bytecode reported a 58.12 %
reduction in JS loading time (Kraken, "Use QuickJS Bytecode to improve loading performance" — page is JS-rendered,
number taken from the search excerpt, not re-verified). Do it only after watch-hardware startup instrumentation of
§5.1 shows parse still dominating, and behind an ADR.

### 5.6 Alternatives to react-reconciler: no under the current spec

Preact 11.2.0 is 17 KB raw / 12 KB minified / 4.9 KB min+gzip / 4.5 KB min+brotli (bundlecheck.dev/package/preact;
bundlephobia reports 12,083 B, gzip 5,021 B), and `preact-reconciler` (MIT, react-reconciler-compatible API on top
of Preact) advertises <1 KB — replacing the 45 % reconciler share is a real ~110 KB minified win on the watch
bundle. But B-02 says "Bundle React, custom renderer…", R-03 requires "React renderer uses stable host nodes,
reconciler pinned to React version", PKG-01 requires pinned compatible `react`/`react-reconciler` pairs with a
mismatch test, and the architecture decision line lists "custom React renderer rather than full React Native".
Swapping the reconciler is an ADR + `@smush/react` rewrite + conformance/fixture rework, not a build flag. React
Compiler and Babel-level transforms do not shrink the reconciler. Recommendation: stay on React, take §5.1+§5.3,
and record the Preact option as the known escape hatch if watch heap/parse evidence ever contradicts the 16 MiB
budget.

### 5.7 Transport compression, not storage compression

Nothing in the sync path compresses today (only `internal/build/kit_integrity.go` uses `compress/gzip`, for the SDK
kit; the object route is plain `GET /objects/{hash}`, `internal/releases/sync.go:83`). `Content-Encoding: gzip`
would move 250 KiB → 66 KiB (or brotli → 57 KiB) over the watch link while leaving the signed, content-addressed
object and the eval bytes untouched — hosts already have native gzip (Foundation / `GzipInputStream`) if the object
itself is ever compressed, but re-compressing the stored object would change hashes and break B-03's content
addressing. Prefer transport.

## 6. Recommendation in one line, and how to reproduce

**Default the release build to `Minify: true` for every target, keep `process.env.NODE_ENV="production"`, emit a
per-package size report that warns at half the target limit, and prune the capability registry — that takes the
React starter from 737.6 KiB (36 % of the watch budget, 1.77 MiB startup heap) to 250.4 KiB (12 %, 1.01 MiB), with
bytecode caching held back until watch-hardware parse numbers exist.**

Reproduce with (esbuild from the preview workspace; Go's bundled `pkg/api` is the same v0.28.2 — `go.mod:7`):

```bash
B=protocol/fixtures/bundles/sdk-react-counter/bundle.js
EB=$(pwd)/packages/preview/node_modules/.bin/esbuild   # esbuild 0.28.2, pinned via packages/preview
wc -c <$B; $EB --minify <$B | wc -c; $EB --minify <$B | gzip -9 -c | wc -c; $EB --minify <$B | brotli -q 11 -c | wc -c
# metafile breakdown (same flags as internal/build/bundle.go:119-148, entry = §8 synthetic wrapper)
cd examples/counter-react && printf 'import { installGuest } from "@smush/runtime"; import * as m from "./src/main.tsx"; globalThis.__smushApp = {kind: "react", default: m.default}; installGuest();' \
 | $EB --bundle --format=iife --platform=neutral --target=es2020 '--define:process.env.NODE_ENV="production"' \
   --conditions=smush,import,default --main-fields=module,main --jsx=automatic --jsx-import-source=react \
   --legal-comments=none --charset=utf8 --sourcefile=__smush_entry.ts --metafile=/tmp/meta.json --outfile=/tmp/out.js
# heap/parse: instantiate the preview WASM variant with 16 MiB / 512 KiB limits, ctx.evalCode({compileOnly:true})
```

## 7. Drift and follow-ups found (not fixed here)

1. `docs/ARCHITECTURE.md:183-185` (§8) omits the `Define` of `process.env.NODE_ENV` and lists
   `Conditions:["smush","import"]` where the code sends `["smush","import","default"]`
   (`internal/build/bundle.go:126,137`). Both matter for size; §8 should state the release-build defaults.
2. `smush build` hardcodes `Target: "preview"` (`internal/cli/cmd_parity.go:78`), so the 2 MiB watch check is not
   exercised by the plain build command — only by `smush deploy` (`cmd_deploy.go:49-57`).
3. Enabling minify on release paths changes the committed fixtures produced by `scripts/regen-sdk-fixture.sh`
   (`protocol/fixtures/bundles/*/bundle.js`) and the golden `release.signed.json` hashes; that regeneration is a
   code task outside this research note.
4. The spec's 2 MiB limit is "uncompressed watch JS bundle" and "tune based on hardware"; a 250 KiB minified
   starter plus §5.3 leaves ~1.75 MiB for app and vendor code, which suggests the limit is no longer the binding
   constraint for React apps — heap and parse time are. Candidate ADR: express the watch budget in minified bytes
   and add a startup-heap budget for the bundle itself.
5. No watch or phone measurement exists: `docs/PERFORMANCE.md:17` records that cold start, tap-to-render and JS
   heap "require simulator or hardware instrumentation and were not measured". This note does not change that.
