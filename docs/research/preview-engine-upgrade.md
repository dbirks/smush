# Getting the browser preview off QuickJS-NG 0.12.1

Research only: no pin, no vendor directory, no workflow was changed. Written 2026-12-04 against live
GitHub/npm/Docker-Hub registries plus local inspection of the installed artifact. Scope is the browser preview
surface (`packages/preview`, `@smush/preview`), i.e. the middle row of `docs/ENGINE-VERSIONS.md`. The server
`wasm-js` backend (0.10.1) is a different story and is already covered by `docs/research/qjs-wasm-upgrade.md`;
`docs/research/quickjs-ng.md` is the advisory survey both of these build on.

## Bottom line

1. **There is no npm upgrade path.** `quickjs-emscripten-core` and every `@jitl/*` variant are at `0.32.0`
   (published 2026-02-16) and that release vendors engine **0.12.1** — the current npm `latest` *is* the
   vulnerable engine. The only upstream movement since the `v0.32.0` tag is 4 commits, none of which is an engine
   bump. The bump exists solely as **open PR #287** (`Update QuickJS-NG to v0.18.0`), which has had **no review,
   no comment, no assignee, no label and no upstream CI run** since it opened on 2026-11-24 (and the repository's
   own `pushed_at` is 2026-07-23 — nothing has been merged in over four months). Waiting on it is an unbounded
   timeline (option C).
2. **The advisory is invisible to our gates.** GHSA-m53g-qx47-3h38 (critical, CVSS 9.4, `<0.14.1`, patched in
   0.15.0) is published against `quickjs-ng/quickjs` in the GitHub ecosystem only — no npm advisory, no OSV
   npm record. `pnpm audit --prod --audit-level high` on this lockfile reports
   `critical=0 high=0 moderate=0 low=0`, so the `js-advisories` job in `.github/workflows/security.yml:71-110`
   is green with the vulnerable engine in the tree. **The only thing in this repo that sees the exposure is the
   R-01 preview check** (`node scripts/check-engine-versions.mjs`, which reads the version literal out of the
   shipped `.wasm`). Any fix therefore has to stay pinned by that check, not by an audit tool.
3. **We can build the PR branch ourselves and it is the recommended path (option A, ~2-3 dev-days including
   CI).** The variant build system is plain `make` + one fixed Docker image (`emscripten/emsdk:5.0.1`, the only
   emsdk version this tree is known to compile against), so a pinned GitHub Actions build is straightforward.
   The `.wasm` and its Emscripten loader are **inseparable** (measured, §3.4: closure minifies every export name
   and the loader hard-codes the mapping), so we vendor both — which also means the vendored artifact carries the
   engine source provenance we need for R-01.
4. **The PR's C-layer does not change the FFI symbol set**, so a PR-built `@jitl/quickjs-ng-wasmfile-release-sync`
   stays ABI-compatible with our installed `quickjs-emscripten-core@0.32.0` (§3.5). Vendoring as a `file:` tarball
   means **zero source edits** in `packages/preview`: `vm.ts` and `frame.ts` keep importing the same specifier and
   `scripts/check-engine-versions.mjs` keeps reading the version out of `node_modules`.
5. **Licences are clean: MIT all the way down, plus the Unicode-3.0 notice we already carry for the native
   engine** (§4). Emscripten/emsdk is build-time only. Nothing in the path we would vendor is GPL — the GPL risk
   in this project lives in the *Bellard* variants, which we do not use (`quickjs-emscripten@0.32.0` depends only
   on `@jitl/quickjs-wasmfile-*`, the non-ng variants).
6. **No third-party npm package is a drop-in alternative.** Several packages do ship QuickJS-NG ≥ 0.15 in the
   browser (`wasm-quickjs-dom` ships 0.18.0), but none ships the quickjs-emscripten FFI contract, so none can
   replace the engine under our existing VM without replacing the VM's binding layer (§5.2).

Ranked options, effort and the CI sketch are in §6 and §7. The short version: **A now (self-built + vendored),
B as an optional same-week stopgap, C in parallel for free (upstream unblocks us eventually), and don't spend
time on D.**

## 1. Precise exposure, and why the gates do not see it

| Item | Value | Source |
|---|---|---|
| Pinned packages | `@jitl/quickjs-ng-wasmfile-release-sync` `0.32.0`, `quickjs-emscripten-core` `0.32.0` | `packages/preview/package.json:21-22`, `pnpm-lock.yaml:398-401` |
| npm `dist-tags.latest` | `0.32.0` for both (published 2026-02-16) | `https://registry.npmjs.org/@jitl%2Fquickjs-ng-wasmfile-release-sync`, `…/quickjs-emscripten-core` |
| Engine inside the shipped wasm | **0.12.1**, NUL-delimited `CONFIG_VERSION` literal at offset 458815 of `node_modules/@jitl/quickjs-ng-wasmfile-release-sync/dist/emscripten-module.wasm` (528,551 bytes, sha256 `b56fe5094b8751c4…6af456da`) | local `python3` scan; same string `scripts/check-engine-versions.mjs` reads |
| Committed fixture | `"preview": "0.12.1"` + `acceptedDrift` text naming it | `fixtures/engine-versions.json` |
| Advisory | `GHSA-m53g-qx47-3h38`, **critical**, CVSS 3.1 `9.4` `AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:L`, published 2026-05-28, range `<0.14.1`, patched `0.15.0`; UAF in the ES2023 dense-array copy constructors `js_array_with` / `toReversed` / `toSpliced` / `toSorted` | <https://github.com/quickjs-ng/quickjs/security/advisories/GHSA-m53g-qx47-3h38> |
| Audit visibility | `pnpm audit --prod --audit-level high --json` → `{'info':0,'low':0,'moderate':0,'high':0,'critical':0}` (run locally on this lockfile, 2026-12-04); OSV `npm/quickjs-emscripten-core@0.32.0` and OSV `npm/@jitl/quickjs-ng-wasmfile-release-sync@0.32.0` both return `{}` | local; `https://api.osv.dev/v1/query`; gate at `.github/workflows/security.yml:71-110` |
| Why | the GHSA is scoped to `package.name = "quickjs-ng/quickjs"`, ecosystem string empty — it is a repo advisory, not an npm advisory; the engine is embedded in a binary artifact and npm cannot see it | `gh api /repos/quickjs-ng/quickjs/security-advisories/GHSA-m53g-qx47-3h38` |

Full advisory position of 0.12.1, from the repo's ten published advisories
(`gh api repos/quickjs-ng/quickjs/security-advisories`), with what an upgrade to 0.18.0 would actually close:

| Advisory | Severity | Published range | Patched | Preview at 0.12.1 | After A (0.18.0) |
|---|---|---|---|---|---|
| GHSA-m53g-qx47-3h38 (array copy ctors) | critical | `<0.14.1` | 0.15.0 | **in range** | closed |
| GHSA-r6vf-p8wr-4vg9 (`set_array_length`) | high | `< 0.14.0` | *not recorded* (range implies 0.14.0) | **in range** | closed |
| GHSA-52gx-967m-hxp3 (`ArrayBuffer.prototype.transfer` on external buffers) | high | `<= 0.15.1` | 0.16.0 | **in range** | closed |
| GHSA-rxpx-wj25-jhqq (RegExp alternation OOB write) | high | `>= 0.15.1` | 0.16.0 | **outside** — note the advisory's own patched field, which `docs/research/quickjs-ng.md:71` records as "no first-patched version"; the API now returns `patched_versions: 0.16.0` | closed per the published range; still worth confirming upstream |
| GHSA-3jf7-4qfx-xc2h (`JSON.stringify` rope heap-address leak) | medium | `< 0.16.0` | 0.16.0 | **in range** | closed |
| GHSA-crgj-9jv8-xfhq, GHSA-v647-xff9-jxf7 (OOM UAFs) | low | `< 0.16.0` | 0.16.0 | **in range** | closed |
| GHSA-9wv5-5cgr-grj6, GHSA-jp52-chwg-2p9p, GHSA-wm7w-r6qf-3c9w | high/high/medium | `<= 0.8.0` | 0.9.0 / 0.16.0 | outside | n/a |

One correction to make while we are here: at 0.12.1 the **native** surface is clean but the preview is the worst
of the three, because `GHSA-52gx-967m-hxp3`'s precondition (a host-allocated ArrayBuffer handed to
`JS_NewArrayBuffer`) is exactly what the quickjs-emscripten wrapper does. Note that upstream commit `7b7af98e`
("reduce copies in bjson encode", #267, post-0.32.0) *changes* `QTS_bjson_encode` from
`JS_NewArrayBufferCopy` to an owned external buffer, i.e. post-0.32.0 main makes that advisory newly live in the
wrapper. Our preview never calls `encodeBjson` (`packages/preview/src/vm.ts` uses none of the bjson surface), and
0.18.0 is outside the range either way, so this does not change the recommendation — but it is a reason to
vendor a **commit-pinned** artifact rather than to track upstream `main`.

Reachability is unmodified from `docs/research/quickjs-ng.md`: guest bundle code is untrusted input at trust
boundary C/E, running inside a worker inside a sandboxed iframe on a dedicated origin with default-deny grants
(`docs/THREAT-MODEL.md:18,20-21`). `Array.prototype.toReversed/toSorted/toSpliced/with` are plain ES2023 — no
host API needed — so the critical bug needs only guest-authored array code. R-01's own wording
(`SMUSH_IMPLEMENTATION_SPEC.md:251`) is that the engine is not a complete security boundary; the preview's
second sandbox layer is what an in-wasm corruption would be escaping, and we should not plan on it.

## 2. PR #287: status, blockers, and what "it builds" actually means

Facts, all read from the API on 2026-12-04:

| Question | Answer |
|---|---|
| What it is | justjake/quickjs-emscripten **PR #287** "Update QuickJS-NG to v0.18.0", author `DilankaAsiri`, from fork `DilankaAsiri/quickjs-emscripten`, branch `quickjs-ng-v0.18.0`, head `0479295d1853367a226fc597dd644b41dcfc6dfd`, base `main`, opened 2026-11-24T19:56:05Z, state `open`, not draft, **1 commit**, +11,130/−3,900 over 7 files |
| Is it current? | `compare/main...DilankaAsiri:quickjs-emscripten:quickjs-ng-v0.18.0` → `ahead: 1, behind: 0, status: ahead`. It applies cleanly to today's `main`, and `main` itself has not moved since 2026-07-23 |
| Review state | `mergeable: true`, `mergeable_state: "blocked"`; **0 reviews, 0 issue comments, 0 review comments, 0 labels, 0 assignees** in 10 days |
| Did CI run? | **No.** `commits/0479295…/check-runs` → `[]`, `…/status` → `pending`, 0 contexts. The upstream Actions run list for that branch shows one workflow run with `conclusion: action_required` — GitHub's "first-time contributor, maintainer must approve the workflow" state. So there is no independent build evidence at all |
| Author's own evidence (PR body) | `variant-quickjs-ng-wasmfile-release-sync` and `variant-quickjs-wasmfile-release-sync` (the bellard one) **build with emscripten 5.0.1**; the ng build passes a hand smoke test of eval, the memory limit, the interrupt handler, a host promise through `newPromise` + `executePendingJobs`, an ES module export, `Iterator.concat`, and a resizable ArrayBuffer. Explicitly: **"I have not run the full test suite"** |
| Diff shape | `c/interface.c` (+33/−0, all inside existing `QTS_USE_QUICKJS_NG` guards, so the Bellard variants are untouched), a new `vendor/quickjs-ng-patches/0002-emscripten-malloc-usable-size.patch`, and the re-vendored amalgam (`vendor/quickjs-ng/{quickjs-amalgam.c,quickjs.h,quickjs-libc.h,VERSION,LICENSE}`). No JS/TS changes: the variant's `.ts` and the FFI types are generated from the same sources, so no package-level conflict risk from the PR itself |
| C-layer changes that matter to us | `JSInterruptHandler` now takes `JSContext *` (the binding adapts via `JS_GetRuntime`), so our `setInterruptHandler` contract in `packages/preview/src/vm.ts` is unchanged; `JS_NewArrayBuffer` gained a `max_len` + realloc callback, so `transfer(n)`/`resize` keep working on both host- and runtime-allocated buffers |
| Extra in the PR | the `malloc_usable_size` patch: under Emscripten the engine previously counted every block above its 512-byte arena as zero bytes, so `setMemoryLimit` only tripped when the wasm heap itself was exhausted. With a 16 MB limit the author measures the mem-bomb error in ~45 ms instead of ~6.6 s |
| Upstream context | `pushed_at: 2026-07-23`, no `releases` at all (npm publishing is manual), 55 open issues, 23 open PRs — 9 of them robustness work from `jackkav` referencing #248/#274/#275 and `jackkav` PR #283 (`maxMemoryBytes`). Recent *issues* (#286 `newPromise` ignoring OOM, #285 carrying a bellard `build_backtrace` UAF, #284 U+0000 truncation) show the maintainer is engaging with correctness, just not with the engine bump |

**Does its branch build?** Unverified upstream; the author reports a local `make` success for exactly the one
variant we need, with the exact toolchain the Makefile pins. That is credible (the build is one `emcc`
compile-and-link of the amalgam plus `c/interface.c`) but it is one data point, 10 days old, with the repo's full
`pnpm test:slow` suite — including its leak checks — never run against the engine. §7 includes a smoke step
precisely because that is the gap we would be closing ourselves.

**Blockers, ranked:** (1) no maintainer review/approval and no CI consent — the PR is invisible to the pipeline;
(2) upstream release process is heavyweight (versioning, `check:packages`, four smoketest scripts, `pnpm publish`
across ~26 packages), so even a merge is not an installable artifact for us; (3) the `malloc_usable_size` patch
changes memory-limit semantics, which is a behaviour change reviewers may want split out. None of these is a
technical problem with the branch.

## 3. How variants are built, and what that implies for vendoring

### 3.1 The build graph

`packages/variant-quickjs-ng-wasmfile-release-sync/Makefile` (that repo) is the recipe, and it is generated per
variant by `scripts/prepareVariants.ts` from a shared template. The parts we care about:

```make
EMSDK_VERSION=5.0.1
EMSDK_DOCKER_IMAGE=emscripten/emsdk:$(EMSDK_VERSION)
EMCC=EMSDK_VERSION=$(EMSDK_VERSION) EMSDK_DOCKER_IMAGE=… EMSDK_PROJECT_ROOT=$(REPO_ROOT) \
     EMSDK_DOCKER_CACHE=$(REPO_ROOT)/emsdk-cache/$(EMSDK_VERSION) ../../scripts/emcc.sh
QUICKJS_CONFIG_VERSION=$(shell cat $(QUICKJS_ROOT)/VERSION)     # the vendored VERSION file holds "v0.18.0"
CFLAGS_WASM+=-Oz -flto --closure 1 -s FILESYSTEM=0 -s IMPORTED_MEMORY=1 -s MODULARIZE=1 …
```

* **Toolchain pin.** There is no `emsdk` install step: `scripts/emcc.sh` uses a *system* `emcc` only if
  `emcc --version` matches `$EMSDK_VERSION`, otherwise it runs the Docker image. So the pin is a Docker tag, and
  **5.0.1 is the only toolchain this tree is known to build with**. `docker.io/emscripten/emsdk:5.0.1` exists and is
  multi-arch: tag digest `sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198`, amd64 platform
  digest `sha256:40a30b0e22be2b1fce570a5fcbf8124c4ccb22962b49850546863da07d374a51` (816,517,067 bytes compressed)
  — pin the **tag digest** in the workflow, not `latest`. The registry's current tags are 7.0.1 / 6.0.13, so do
  **not** "modernise" the toolchain: build against what the tree is written for, and re-verify if you ever change it.
* **Engine source.** `scripts/vendor-quickjs-ng.sh v0.18.0` downloads
  `https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip`, replaces
  `vendor/quickjs-ng/`, writes `VERSION`, fetches `LICENSE` and applies `vendor/quickjs-ng-patches/*.patch`. The
  PR is exactly that script's output plus the interface/handler edits. Verified locally: that zip has
  **sha256 `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e`**, which is byte-identical to the
  `sha256=` already pinned for the native engine in `engines/quickjs/VERSION`. A 0.18.0 preview therefore runs
  *the same engine source bytes we already attest for Apple/Android* — a direct R-01 improvement, worth saying in
  `docs/ENGINE-VERSIONS.md`.
* **Outputs** per variant: `dist/emscripten-module.wasm` plus loaders for four environments
  (`emscripten-module.mjs` node-ESM, `.cjs` node-CJS, `.browser.mjs` web/worker, `.cloudflare.cjs` workerd),
  `dist/ffi.{mjs,cjs,d.ts}` (a `cwrap` wrapper over the FFI symbols), `dist/index.*` (the `QuickJSSyncVariant`
  object) and `dist/*.d.ts`. `package.json` publishes `./wasm` → the `.wasm` and `./emscripten-module` → the
  environment-mapped loader.
* **Cost.** `--closure 1 -flto -Oz` over a 3.05 MB amalgam (`quickjs-amalgam.c` uncompressed, measured from the
  v0.18.0 release zip): plan on ~5-15 min for the link on a GitHub
  `ubuntu-24.04` runner, plus an ~800 MB image pull (upstream caches `emsdk-cache/` keyed on `scripts/emcc.sh`).
  The repo is at ~15 GB RAM / near-full disk locally, so **do the experiment in CI, not on this workstation.**

### 3.2 What is in `vendor/quickjs-ng-patches/0002-emscripten-malloc-usable-size.patch`

`malloc_usable_size` gets added to the `__EMSCRIPTEN__` guard list so engine-side memory accounting sees real
block sizes. Two consequences for us, both good, both needing tests: `setMemoryLimit` becomes honest (our watch
profile's 16 MiB cap finally means 16 MiB — `docs/ENGINE-VERSIONS.md` already records that the preview cap
"trips later than native's"), and `packages/preview/test/vm.test.ts:75` ("enforces watch 16 MiB memory limit")
should get *more* deterministic, not less. Expect to re-check any test that assumes a late OOM.

### 3.3 Why we would vendor rather than depend

There is no npm artifact to depend on: upstream publishes only from a versioned release, and PR #287 will not be
one until a maintainer merges and releases. So the choice is between (a) waiting, (b) installing from a git
ref (impossible — the variant `dist/` is not committed and a git install would run `prepare`, i.e. need Docker on
every `pnpm install` of every consumer), or (c) building once and committing the artifact with provenance. Only
(c) is compatible with a hermetic `pnpm install --frozen-lockfile`, and it is the same pattern this repo already
uses for the native engine (`engines/quickjs/VERSION` + `files.sha256` + `scripts/fetch-quickjs.sh`, RR14-002).

### 3.4 The wasm and its loader are one artifact — measured, not assumed

`dist/emscripten-module.wasm` exports **75 functions whose names are closure-mangled** (`$`, `A`, `Aa`, `B`,
`Ba`, …). The real names live in the loader:
`dist/emscripten-module.browser.mjs` (9,500 bytes) contains one statement with
`_QTS_Throw=b.x,_QTS_NewError=b.y,_QTS_RuntimeSetMemoryLimit=b.z,…` — **66 mapped exports**, while
`dist/ffi.mjs` `cwrap`s **68 FFI names**. Consequences:

* Replacing only the `.wasm` is impossible; replacing only the loader is impossible. **Vendor the pair.**
* The loader is nevertheless the best available *ABI fingerprint*: extracting its `_NAME=b.key` mapping gives the
  exported symbol set without any build tooling, which is what the CI check in §7 uses.
* `scripts/check-engine-versions.mjs` keeps working untouched, because `readQuickjsWasmBinary()` looks at
  `packages/preview/node_modules/<dep>/dist/emscripten-module.wasm` and a `file:` install lands exactly there
  (it also falls back to `packages/preview/dist/assets/emscripten-module-*.wasm`, which vite still emits since
  `frame.ts:1` keeps importing `<dep>/wasm?url`).

### 3.5 FFI compatibility with the core we already ship

The risk people expect from "new engine, old JS layer" does not apply here:

* `packages/quickjs-ffi-types/src/ffi.ts` (the symbol list) last changed 2026-02-16 (`fd9d3f0c`), i.e. **it is
  identical in the v0.32.0 tag, in today's `main`, and in the PR branch**. So the PR's generated `symbols.json`,
  `dist/ffi.mjs` and `QuickJSFFI` type are the same 68 names our core calls.
* `packages/quickjs-emscripten-core/src` moved once since the tag (`4ccfbf5a`, asyncify runtime disposal
  ordering) — not our variant, and not an API change.
* The only semantic delta in the C layer is `QTS_bjson_encode` (see §1). Function name and arity are unchanged,
  and the preview does not use it.
* Engine-side API deltas (interrupt handler signature, `JS_NewArrayBuffer` realloc callback) are entirely behind
  the wrapper, and the PR adapts them.

Practical wrinkle: the PR branch carries no release version, so the built variant's `package.json` will declare
`@jitl/quickjs-ffi-types` at whatever version string the branch holds (an unreleased value, not `0.32.0`), while
`quickjs-emscripten-core@0.32.0` requires `0.32.0` (verified in the
installed core's `package.json`). Left alone, pnpm installs two copies of a **types-only** package and TypeScript
sees two structurally identical but nominally distinct `QuickJSSyncVariant` types. Fix: rewrite that field to
`0.32.0` when re-packing the vendored tarball (`scripts/build-preview-vendor.mjs` in §7 does exactly this rewrite;
read the branch's value first, do not guess it) and note the rewrite in
the provenance file — the substituted value is the version core already pins, so nothing else can move.

## 4. Licence implications

| Component | Licence | Where it lands | What we must do |
|---|---|---|---|
| quickjs-ng engine source, compiled into the vendored wasm | **MIT**, and the amalgam additionally carries the **UNICODE-LICENSE-V3 (SPDX `Unicode-3.0`)** notice for the generated Unicode tables | inside `packages/preview/vendor/quickjs-emscripten/…` | Already handled for the native engine: `docs/THIRD-PARTY.md:78-80` lists `quickjs-ng 0.18.0 — MIT` with `Secondary license … Unicode-3.0`, and `scripts/notices/` feeds `EXTRA_NOTICES` → `NOTICE`. Add the artifact as an **embedded artifact** row (`--markdown` and `--notice` regeneration, and the `verify.sh:127` staleness gate will tell us if we forget) |
| `c/interface.c`, the generated loader, `dist/ffi.*` (quickjs-emscripten) | **MIT**, "quickjs-emscripten copyright (c) 2019-2024 Jake Teton-Landis" (root `LICENSE`; every variant `package.json` says `license: "MIT"`) | vendored tarball | Preserve the `LICENSE` file inside the tarball (it is in `files[]`, so `pnpm pack` keeps it) and record an MIT row against the artifact rather than against an npm version |
| The PR branch's own contributions (interface edits, the `malloc_usable_size` patch) | MIT, inherited from the repo licence; the repo has no DCO, so no CLA signature issue for us | our vendor copy | Record upstream commit `0479295d…` + author + PR number in the provenance file so the attribution chain is auditable |
| Emscripten/emsdk/LLVM used to build it | Apache-2.0 / LLVM-exception, **build-time toolchain only**, output not covered | CI image only | Record as a toolchain entry with a `recorded` verdict, exactly like `emscripten` is already recorded for other build tooling (`docs/THIRD-PARTY.md` "recorded" convention, `scripts/license-audit-lib.mjs:6-19`) |
| Bellard `quickjs` variants (`@jitl/quickjs-wasmfile-*`, `quickjs-emscripten`'s default deps) | not in our tree; upstream is dual-licensed MIT/**GPL-2.0-or-later** since 2025 and `ALLOWED`/`BANNED_HINTS` in `scripts/license-audit-lib.mjs` would reject GPL | — | **Never switch the preview to a bellard variant**, and re-check if we ever adopt the `quickjs-emscripten` shim package: it depends on all four `@jitl/quickjs-wasmfile-*` (verified in its published `package.json`), which today are MIT-quickjs but would flip on a future release |

Net: nothing about vendoring adds a licence obligation we do not already carry for `engines/quickjs/src`. The
only real requirement is to keep the MIT texts and the Unicode-3.0 notice next to the vendored artifact and let
`license-audit.mjs` see it. Self-hosting the artifact (no npm republishing) also keeps us inside P-18 ("do not
publish packages … externally without separate authorization", `SMUSH_IMPLEMENTATION_SPEC.md:43`).

Trust-model caveat to state plainly in `docs/THREAT-MODEL.md` if we adopt A: we stop trusting npm's integrity hash
and start trusting **a reviewed commit SHA + a committed sha256 manifest**. The workflow in §7 *rebuilds and
compares*; it cannot be the trust anchor, because it runs against the repo's own contents (and P-18 rule 8
forbids the `pull_request_target`/`workflow_run` shapes that would let it). The gate that protects the *committed*
hash is ordinary code review — same posture as `engines/quickjs/files.sha256` (RR14-002), and worth saying in the
same words.

## 5. Alternatives

### 5.1 Option B — same pin, neuter the reachable builtins in the guest realm

`packages/preview/src/vm.ts` builds its own global for the guest; deleting or overwriting
`Array.prototype.toReversed/toSorted/toSpliced/with` (all plain own properties of `Array.prototype` at 0.12.1)
removes the published trigger for the critical advisory without touching the binary. Effort **~0.25-0.5 day**
including a test that a guest `Array.prototype.with` is gone and a guest that uses it gets a `TypeError` we can
surface as a preview diagnostic.

Why it is not the answer: it closes exactly **one** of the four advisories 0.12.1 sits inside;
`set_array_length` (high, plain `arr.length = …` + `push`) and the `JSON.stringify` address leak (medium) have no
equally cheap off-switch, and `Iterator.concat` (CVE-2026-3979, ≤0.12.1) cannot be feature-detected away as
cleanly. It also *widens* the preview↔device divergence R-01 exists to contain: a guest that runs in preview
would throw where a 0.18.0 device succeeds. Use it only as a stopgap with a `TODO(R-01)` and an explicit
conformance case in `fixtures/conformance/cases.json`, or not at all. (Engine-level intrinsic control —
`IntrinsicsFlags`/`DefaultIntrinsics` exist in core's types — is **not** available to us: the variant's
`dist/ffi.mjs` has zero `Intrinsic` symbols and the release wasm exports none, so the language features cannot be
disabled through the FFI.)

### 5.2 Option D — another npm package that ships QuickJS-NG ≥ 0.15 for the browser

Surveyed 2026-12-04 by registry search (`text=quickjs`, `quickjs-ng`, `quickjs-wasm`, `quickjs-emscripten`),
then tarball-and-binary inspection (NUL-delimited `CONFIG_VERSION` string in the wasm, as
`check-engine-versions.mjs` does):

| Package | Latest (date) | Engine actually shipped | Browser? | Verdict |
|---|---|---|---|---|
| `quickjs-wasi` (vercel-labs) | 3.7.1 (2026-11-30) | **0.18.0** (version string found in `quickjs.wasm`) | **No** — WASI build (`wasi-sdk 32`), `package.json` has `"browser": null`, loads `.so` extensions | not usable; useful as a *build* precedent only |
| `wasm-quickjs-dom` (SoraKumo001/wasm-html-to-image) | 1.0.19 (2026-11-18) | **0.18.0** (declared in its own `THIRD-PARTY-NOTICES.md`; the shipped wasm is stripped) | Yes (web/worker/workerd/edge entry points) | ships a newer engine, but as a **monolith**: QuickJS + a C DOM + a ported HTML tokenizer + entity tables, with its own jsdom-shaped API and no `QTS_*` FFI. Adopting it would mean rewriting `vm.ts` against someone else's guest API *and* inheriting their C DOM in our wasm. Rejected |
| `@min-pack/quickjs` | 0.0.5 (2026-02-27) | unknown (single UMD bundle, wasm inlined, no version string, **no repository field**) | yes by claim | opaque provenance + a QTS-shaped API with no upstream → rejected on supply-chain grounds alone |
| `@workerdeck/sandbox` | 4.8.0 (2026-11-27) | whatever jitl ships — it depends on `quickjs-emscripten-core ^0.31.0` and tells you to install `@jitl/quickjs-ng-wasmfile-release-sync` yourself | yes | not an engine source; same 0.12.1 lag |
| `@dxos/vendor-quickjs` | 0.17.0 (2026-11-20) | jitl `@jitl/quickjs-wasmfile-release-sync` ^0.31.0 → **bellard** QuickJS, engine ≤ 0.12-era | yes | wrong variant (GPL-risk vendor, non-ng), and `FSL-1.1-Apache-2.0` — would fail `scripts/license-audit-lib.mjs`'s shipped-component gate |
| `@blue-quickjs/quickjs-wasm` | 0.4.2 (2026-05-14) | bellard `quickjsVersion: "2025-09-13"`, commit `e22bd962…`, emscripten 3.1.56 (its own metadata.json) | node+web | wrong engine; but note its `quickjs-wasm-build.metadata.json` (pinned toolchain, per-file sha256, `-s` flags, `sourceDateEpoch`) — **that is a good shape for our own `PREVIEW-VENDOR.sha256`** |
| `quickjs-wasm`, `@ai-ecoverse/wasi-quickjs`, `@mikrojs/quickjs`, `quickjs-bun`, `componentize-qjs` | — | WASI / native / build-tool | no | not browser ESM QuickJS bindings |
| `@mastra/quickjs`, `@tanstack/ai-isolate-quickjs`, `@langchain/quickjs`, `@invinite-org/chartlang-host-quickjs`, `@sebastianwessel/quickjs`, `@cf-wasm/quickjs`, `@xriptjs/runtime`, `quickjs-emscripten` | latest, all 2026 | all sit on jitl `0.31/0.32` → **0.12.1** | some | inherit the same upstream lag; several are bellard-variant by default |

**Finding: as of 2026-12-04 there is no npm package that ships a QuickJS-NG ≥ 0.15 Emscripten/browser build
carrying the quickjs-emscripten FFI contract.** Any "swap the package" story therefore means swapping our binding
layer, which is a strictly larger project than option A (and would be a new option G: write our own
`QuickJSContext` layer over a raw emscripten build — est. 8-15 dev-days, out of scope here).

### 5.3 Option C — wait for upstream

Effort ~0 today, but: 10 days with zero engagement on a 1-commit clean diff, no releases in the project's history
at all (npm publishing is manual and versioned), and the maintainer is currently working robustness issues that
would *also* change the C layer (#274/#275/#283/#286). Budget it as "recheck at every preview bump, and at each
quarterly toolchain currency review" (this is already what
`docs/research/toolchain-recheck-2026-12-04.md:41` says to do). Free upside: if #287 ships, dropping option A is
a one-line dependency change back to the registry version.

## 6. Options, ranked

| # | Option | Closes | Effort (dev-days) | Time to green | New liabilities |
|---|---|---|---|---|---|
| **A** | Build PR #287's branch in CI against `emscripten/emsdk:5.0.1`, vendor the variant **tarball** (`file:` dependency), prove it with sha256 + loader-ABI + tests | every advisory 0.12.1 sits in (1 critical + 2 high + 1 medium + 2 low); also honest memory-limit accounting, and engine bytes identical to native's 0.18.0 | **2-3** (0.5 day experiment; 1 day vendoring + `check-engine-versions`/licence-audit/NOTICE/doc updates; 0.5-1 day workflow + preview-test follow-through) | same week | committed ~1 MB artifact; recurring re-vendor on each engine bump; a CI job with an 800 MB image pull |
| **B** | Keep the pin, delete the four ES2023 copy-constructor methods in the guest realm | critical only | **0.25-0.5** | today | preview↔device behaviour divergence (against ADR-0019's intent); false comfort on 4 other advisories |
| **C** | Wait for upstream #287 / 0.33 | everything, eventually | 0.1 (a recheck line per review cycle) | unknown (repo unmerged since 2026-07-23; PR unreviewed for 10 days) | none, but the exposure stays open meanwhile |
| **D** | Another npm package with a newer engine | n/a | — | — | **not available** (§5.2) |
| **E** | Fork quickjs-emscripten and own the release train | everything | 5-10 initial + 1-2/quarter | weeks | owning a 26-package monorepo and a C layer we did not write |
| **F** | Own emscripten module + own binding (drop quickjs-emscripten) | everything, with a surface we control | 8-15 | quarter | rewriting `packages/preview/src/vm.ts` + `test/vm.test.ts`; parity/conformance evidence redo. Only worth it if we later want the asyncify or interrupt-inside-builtin behaviour on our own terms |

**Recommendation: A, with C tracked alongside and B explicitly declined** (B's divergence cost is real and it
leaves three advisories open; if we ever need a same-day mitigation, do B *and* state in `docs/STATUS.md` R-01
that it is partial). Option A also quietly improves R-01 in two other ways: preview moves from 0.12.1 to
**0.18.0 = the native pin** (identical amalgam bytes, §3.1), and we inherit the 0.16.2 in-builtin interrupt
checks and 0.18.0 uncatchable-OOM semantics already documented in `docs/ENGINE-VERSIONS.md`, which is where the
preview↔device divergence on runaway-array loops actually comes from.

Adoption checklist for A (derived, not executed):

1. `packages/preview/package.json`: `"@jitl/quickjs-ng-wasmfile-release-sync": "file:vendor/quickjs-emscripten/smush-jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1.tgz"` (name/version of the re-packed tarball is ours to choose; keep it obviously non-upstream); re-run `pnpm install` (never `--frozen-lockfile` on that change) and keep `quickjs-emscripten-core` at `0.32.0`. Expect one line in `pnpm-lock.yaml` and one new package in `node_modules` — which the M2-002 frozen-install verifier will see (`internal/build/frozen.go`); re-run whatever records that baseline.
2. Add the `file:` override for `@jitl/quickjs-ffi-types` (§3.5) in the root manifest.
3. New `packages/preview/vendor/quickjs-emscripten/PREVIEW-VENDOR.{json,sha256}`: upstream repo/PR/head commit, emsdk image tag **and** digest, engine tag + amalgam sha256 (assert it equals `engines/quickjs/VERSION`'s), tarball sha256, wasm sha256, per-file manifest (same format as `engines/quickjs/files.sha256`), licence fields, pack-time rewrite note.
4. `node scripts/check-engine-versions.mjs` must print `preview 0.18.0`; update `fixtures/engine-versions.json` + `acceptedDrift` (do not delete the key) and `docs/ENGINE-VERSIONS.md` (dates, advisories, parity gaps, the "Bumping an engine" step for preview becomes "bump the provenance file and re-dispatch the build").
5. Update the vendor test set: `packages/preview/test/vm.test.ts` memory-limit expectations (§3.2), plus new cases for `toReversed/toSorted/toSpliced/with`, `Iterator.concat` and resizable `ArrayBuffer` — the same smoke list the PR author used, so the vendored artifact is tested exactly where the C layer changed. Wire any new behaviour into `fixtures/conformance/cases.json`.
6. `node scripts/license-audit.mjs --markdown > docs/THIRD-PARTY.md && node scripts/license-audit.mjs --notice --write` (verify.sh:127 checks staleness).
7. Add the workflow in §7; run it once with the committed hash deliberately wrong to prove the gate bites.
8. `docs/STATUS.md` R-01: preview at 0.18.0, self-built, source-pinned; backend still 0.10.1 (separate decision).
9. `pnpm --filter @smush/preview test`, `make e2e-preview` (Playwright, real server), `make verify`.

Disk/size budget for the repo: current `dist/` is 680 KB (wasm 528 KB + 4 loaders + ffi + maps). A vendored
variant should carry `emscripten-module.wasm`, `emscripten-module.browser.mjs`, `emscripten-module.mjs`,
`index.mjs`+`index.js`, `ffi.mjs`+`ffi.js`, the three `.d.ts`, `LICENSE`, `README.md`, `package.json` — call it
**~0.7-0.9 MB** (the wasm dominates: the current `dist/` is 680 KB, of which the wasm is 529 KB and the
`.map` files only 60 KB). A 0.18.0 build should land a few percent above the 0.12.1 wasm.

## 7. CI sketch (P-18-conformant, pinned)

Two jobs, deliberately split: **verify on PR** (cheap, hermetic, no Docker) and **rebuild on dispatch/weekly**
(expensive, proves provenance). This ordering matters: the verify job must be the gate that protects the
committed artifact, and the rebuild job is evidence, not a trust anchor (§4).

```yaml
# .github/workflows/preview-engine.yml
# R-01: the browser preview runs a self-built QuickJS-NG 0.18.0 Emscripten variant
# (docs/research/preview-engine-upgrade.md §6 option A). Never publish anything from here (P-18).
name: preview-engine
"on":
  pull_request:
    paths:
      - packages/preview/**
      - pnpm-lock.yaml
      - .github/workflows/preview-engine.yml
  workflow_dispatch:
    inputs:
      regenerate:
        description: rebuild the vendored variant tarball (upload, do not commit)
        type: boolean
        default: false

permissions:
  contents: read          # P-18 rule 2: nothing here writes
concurrency:
  group: preview-engine-${{ github.ref }}
  cancel-in-progress: true

env:
  EMSDK_IMAGE: emscripten/emsdk:5.0.1
  EMSDK_DIGEST: sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198   # tag digest, multi-arch
  UPSTREAM_COMMIT: 0479295d1853367a226fc597dd644b41dcfc6dfd   # PR #287 head, base main (behind: 0)
  UPSTREAM_REPO: DilankaAsiri/quickjs-emscripten
  QJS_TAG: v0.18.0
  QJS_AMALGAM_SHA256: 6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e  # == engines/quickjs/VERSION

jobs:
  verify:
    name: vendored preview engine matches its pins   # runs on every PR touching packages/preview
    runs-on: ubuntu-24.04
    timeout-minutes: 15                              # P-18 rule 11
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false                 # P-18 rule 7
      - uses: pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115 # v6.1.1
      - uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        with:
          node-version: "26"
          cache: pnpm
      - run: pnpm install --frozen-lockfile
      - name: engine version is read back from the binary (R-01)
        run: |
          set -euo pipefail
          node scripts/check-engine-versions.mjs | tee "$RUNNER_TEMP/engines.txt"
          grep -E '^preview[[:space:]]+0\.18\.0' "$RUNNER_TEMP/engines.txt"
      - name: native and preview run the same engine release
        run: |
          set -euo pipefail
          test "$(sed -n 's/^tag=//p' engines/quickjs/VERSION)" = "$QJS_TAG"
      - name: artifact integrity (tarball + wasm + per-file manifest)
        run: node scripts/check-preview-vendor.mjs --manifest packages/preview/vendor/quickjs-emscripten/PREVIEW-VENDOR.sha256
      - name: loader FFI symbols match quickjs-emscripten-core
        run: node scripts/check-preview-vendor.mjs --abi
      - name: preview VM suite against the vendored engine
        run: pnpm --filter @smush/preview test
      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        if: failure()
        with:
          name: preview-engine-evidence
          path: /tmp/preview-engine/
          retention-days: 14

  rebuild:
    name: rebuild the variant from the pinned commit (evidence)
    if: github.event_name == 'workflow_dispatch' || github.event.inputs.regenerate == 'true'
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          repository: ${{ env.UPSTREAM_REPO }}   # note: keep the repo name as a literal in the step, not an
                                                 # env interpolation, if check-workflows.mjs dislikes ${{ }} in
                                                 # `with:` — see the caveat below.
          ref: ${{ env.UPSTREAM_COMMIT }}
          path: upstream
      - uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        with:
          node-version: "26"
      - name: emsdk cache                     # same key idea as upstream's own CI
        uses: actions/cache@00ee9238e347a527ce8228f1a59d8f374075ca97 # v4.4.3
        with:
          path: upstream/emsdk-cache
          key: emsdk-${{ env.EMSDK_IMAGE }}-${{ hashFiles('upstream/scripts/emcc.sh') }}
      - name: engine source is the amalgam we already attest for native
        run: |
          set -euo pipefail
          curl -fsSL -o /tmp/qa.zip "https://github.com/quickjs-ng/quickjs/releases/download/${QJS_TAG}/quickjs-amalgam.zip"
          echo "${QJS_AMALGAM_SHA256}  /tmp/qa.zip" | sha256sum --check -
          node scripts/check-preview-vendor.mjs --vendor-tree upstream/vendor/quickjs-ng --amalgam-zip /tmp/qa.zip
      - name: docker run emsdk (pinned by digest)
        # upstream pins pnpm@10.29.3 in its own packageManager field; use exactly that, and run emcc
        # inside the pinned image. scripts/emcc.sh uses a system emcc only when its version matches
        # EMSDK_VERSION, so installing emsdk in the runner instead of Docker is equivalent but slower.
        run: |
          set -euo pipefail
          docker pull "${EMSDK_IMAGE}@${EMSDK_DIGEST}"
          docker run --rm -v "$PWD/upstream:$PWD/upstream" -v "$PWD/upstream/scripts:$PWD/upstream/scripts" \
            -w "$PWD/upstream" "${EMSDK_IMAGE}@${EMSDK_DIGEST}" bash -lc '
              corepack enable && corepack prepare pnpm@10.29.3 --activate &&
              pnpm install --frozen-lockfile --ignore-scripts &&
              pnpm run build:codegen &&
              pnpm --filter @jitl/quickjs-ng-wasmfile-release-sync run build &&
              pnpm --filter @jitl/quickjs-ng-wasmfile-release-sync pack --pack-destination /tmp/out'
      - name: strip sourcemaps + rewrite ffi-types dep + re-pack deterministically
        run: node scripts/build-preview-vendor.mjs --in /tmp/out --out packages/preview/vendor/quickjs-emscripten
      - name: compare against the committed manifest
        run: node scripts/check-preview-vendor.mjs --manifest packages/preview/vendor/quickjs-emscripten/PREVIEW-VENDOR.sha256 --rebuilt
      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        with:
          name: preview-engine-rebuilt-tarball
          path: /tmp/out/*.tgz
          retention-days: 30
```

Notes on the sketch:

* **Action pins are copied from this repo's already-pinned set** (`actions/checkout@…v7.0.1`,
  `setup-node@…v7.2.0`, `setup-go@…v7.1.0`, `upload-artifact@…v7.0.2`, `download-artifact@…v8.0.2`,
  `pnpm/action-setup@…v6.1.1` in `.github/workflows/*.yml`). `actions/cache@…v4.4.3` is **not** yet pinned
  anywhere in this repo — resolve its tag→SHA and record it in `docs/research/action-pins-2026-12-04.md` the way
  that file does for the rest, before landing.
* **P-18 conformance.** All `uses:` are 40-hex pinned; top-level `permissions: contents: read`; no job writes;
  the only secret is `secrets.GITHUB_TOKEN` (unused); no `pull_request_target`/`workflow_run`/`issue_comment`
  trigger; no `${{ }}` inside any `run:` body (the `run:` steps above use only `env:` variables, which
  `scripts/check-workflows.mjs` rule 9 permits); every job has `timeout-minutes`; `concurrency` is set. No
  publish/push step: the rebuild job **uploads an artifact**, it never commits and never publishes.
* The rebuild job as written mounts only `upstream/`, so `--pack-destination /tmp/out` inside the container
  would land in the container's own `/tmp`; mount a host dir for it (or use
  `--pack-destination "$PWD/../out"`). The job also needs the runner's node/pnpm only for the two
  `scripts/check-preview-vendor.mjs` calls, not for the build.
* Two things to decide by experiment before landing, both flagged honestly:
  (1) `actions/checkout` with a `repository:`/`ref:` pointing at a fork is fine as a pin, but a commit SHA ref
  needs `ref:` to be a full SHA (supported) — if `check-workflows.mjs` or the runner complains, clone with
  `git -c safe.directory='*' init/fetch --depth 1 <commit>` instead.
  (2) Byte-reproducibility of the rebuild is **not** guaranteed: emscripten embeds a toolchain/`producers`
  section and closure output is not guaranteed stable across runs. Plan for `--rebuilt` to compare
  *semantically* (exported symbol set, `CONFIG_VERSION` literal, size within a tolerance, wasm import/export
  section hashes) and to hard-fail only on those, while the **committed** sha256 manifest stays the authority for
  the artifact we ship. If the rebuild turns out byte-identical, upgrade the check to byte equality.
* Local disk guard: `~/.cache/pi-orch` workers must not run this build (800 MB image, 3 MB amalgam + 11k-line
  re-vendor, LTO
  link). CI only.

## 8. What would change this analysis

* **A quickjs-emscripten release carrying ≥ 0.15.** That retires option A and turns it into a two-line version
  bump. Recheck `dist-tags.latest` on both packages plus PR #287 state at each preview bump and at each quarterly
  toolchain-currency review (already the instruction in
  `docs/research/toolchain-recheck-2026-12-04.md:41`).
* **Upstream merging #287 but not releasing.** Then vendor the *upstream* commit instead of a fork commit —
  materially better provenance, same workflow.
* **A real npm advisory** naming `@jitl/quickjs-ng-wasmfile-release-sync` (i.e. jitl publishing the GHSA mapping)
  would change the *gate* (the `js-advisories` job would start blocking) but not the fix. Until then the R-01
  check is the gate; consider adding the version-literal check to the `license-audit`/SBOM job's purl so the
  SBOM finally names `pkg:github/quickjs-ng/quickjs@v0.18.0` for the preview artifact too — the SBOM is currently
  silent about the engine inside that npm artifact.
* **A new QuickJS-NG release (0.19+)** that upstream adopts: re-run the same pipeline against that tag; the
  engine sha256 lives in one provenance file precisely so this is a small diff.
* **Anyone shipping a jitl-compatible ng variant ≥ 0.15.** Re-run §5.2's tarball-inspection method (NUL-delimited
  version string in the wasm + `cwrap` symbol list) before believing a README.

## Sources

* <https://github.com/justjake/quickjs-emscripten/pull/287> — PR body, files, `mergeable_state: blocked`, head
  `0479295d1853367a226fc597dd644b41dcfc6dfd`; `compare/main...` → ahead 1 / behind 0; timeline: 0 reviews/comments.
  `…/commits/0479295d…/check-runs` → `[]`; `…/actions/runs` for that branch → `conclusion: action_required`.
* <https://github.com/justjake/quickjs-emscripten/blob/main/packages/variant-quickjs-ng-wasmfile-release-sync/Makefile>
  (`EMSDK_VERSION=5.0.1`, `-Oz -flto --closure 1`), `…/blob/main/scripts/emcc.sh` (Docker-vs-system-emcc logic),
  `…/blob/main/scripts/vendor-quickjs-ng.sh` (amalgam download + patch + VERSION + LICENSE),
  `…/blob/main/.github/workflows/main.yml` (CI shape, emsdk cache key),
  `…/compare/v0.32.0...main` (4 commits; only non-doc source change is `c/interface.c` at `7b7af98e`).
* <https://github.com/quickjs-ng/quickjs/security/advisories/GHSA-m53g-qx47-3h38> (critical, CVSS 9.4,
  `<0.14.1` → patched 0.15.0) and `gh api repos/quickjs-ng/quickjs/security-advisories` (10 records, newest
  2026-07-31). <https://github.com/quickjs-ng/quickjs/releases> (v0.18.0 = 2026-11-01, latest).
* <https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip> — sha256
  `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e` (downloaded + hashed locally; the zip is flat:
  `quickjs-amalgam.c`, `quickjs.h`, `quickjs-libc.h`; the hash equals the `sha256=` in `engines/quickjs/VERSION`).
* <https://registry.npmjs.org/@jitl%2Fquickjs-ng-wasmfile-release-sync>, <https://registry.npmjs.org/quickjs-emscripten-core>,
  <https://registry.npmjs.org/quickjs-emscripten> — `dist-tags.latest: 0.32.0`; the shim's deps list the four
  bellard `@jitl/quickjs-wasmfile-*` variants.
* <https://hub.docker.com/v2/repositories/emscripten/emsdk/tags/5.0.1> — tag exists, multi-arch, tag digest
  `sha256:c89732ef…cc198`, amd64 platform digest `sha256:40a30b0e…374a51` (816,517,067 B); current tags are
  7.0.1 / 6.0.13.
* <https://github.com/SoraKumo001/wasm-html-to-image/blob/master/packages/quickjs-dom/THIRD-PARTY-NOTICES.md> —
  `wasm-quickjs-dom` ships QuickJS-ng **v0.18.0** (plus a C DOM and a ported htmlparser2 tokenizer + BSD-2 entity
  table) in `dist/quickjs.wasm`.
* <https://github.com/vercel-labs/quickjs-wasi> + its npm tarball — engine `0.18.0` read out of
  `quickjs.wasm`, `Makefile` uses wasi-sdk 32, `package.json` has `"browser": null`.
* <https://github.com/quickjs-ng/quickjs/pull/1802> (interrupt-handler signature),
  <https://github.com/quickjs-ng/quickjs/pull/1674> (interrupt checks inside array builtins, 0.16.2),
  <https://github.com/quickjs-ng/quickjs/pull/1810> (uncatchable OOM, 0.18.0) — as already summarised in
  `docs/ENGINE-VERSIONS.md` §"What differs".
* Local measurements: `packages/preview/node_modules/@jitl/quickjs-ng-wasmfile-release-sync/dist/*`
  (wasm 528,551 B, sha256 `b56fe5094b8751c4…6af456da`, 75 mangled exports, `CONFIG_VERSION` literal at 458815,
  loader `…browser.mjs` 9,500 B with 66 `_NAME=b.key` mappings, `ffi.mjs` 68 `cwrap` names, `dist/` 680 KB);
  `pnpm audit --prod --audit-level high --json` → all-zero; `pnpm pack`/tarball reads of the alternatives listed
  in §5.2.
