# A pinned CI build of the server `qjs.wasm` (QuickJS-NG 0.18.0 for the wasm-js backend)

Design for the GitHub Actions job that would produce, verify and artifact the replacement engine module
specified by `docs/research/qjs-optionA-feasibility.md` (option A of `docs/research/qjs-wasm-upgrade.md` §5).
Researched 2026-12-05 by reading the repo (`internal/backend/wasm/`, `.github/workflows/*.yml`,
`engines/quickjs/VERSION`, `fixtures/engine-versions.json`) plus `gh api` against
`quickjs-ng/quickjs@v0.18.0`, `fastschema/qjs@master`, `WebAssembly/wasi-sdk@wasi-sdk-29`,
`WebAssembly/binaryen@version_133`. **Nothing was built or downloaded locally** (disk constraint); this doc
proposes, it does not add the workflow.

## 0. Scope and prerequisite file set

The job builds the *command-model* `qjswasm` target (the ABI `fastschema/qjs` speaks), not upstream's reactor:
quickjs-ng @ `d7215b0a` + wasi-sdk 29 + the vendored `qjswasm` wrapper (5 C files + `qjs.h` + `qjswasm.cmake`)
carrying the five patches of the feasibility doc §4. The workflow below assumes these files exist on the
dispatched ref (they are the `engines/quickjs/wasm/` set listed in feasibility §8):

- `engines/quickjs/wasm/{qjs.h,eval.c,function.c,helpers.c,proxy.c,qjs.c,qjswasm.cmake}` — vendored wrapper, patched;
- `engines/quickjs/wasm/build-qjs-wasm.sh <src-dir> <out-dir>` — the recipe of feasibility §5, pinned-toolchain,
  fixed `-j 4`, `-ffile-prefix-map`, emits `qjs.wasm`, `qjs.wasm.sha256`, `build-manifest.json` into `<out-dir>`;
- `engines/quickjs/wasm/check-abi.mjs` — the node ABI gate (98 function exports + 1 memory + 24 imports);
- `engines/quickjs/wasm/VERSION` — the pin manifest (§2 pins below), reviewed like `engines/quickjs/VERSION`.

## 1. Proposed workflow (design only — do not add this file yet)

Dispatch-only: this is a build-the-artifact job, not a PR gate. The PR gate is the committed-bytes pin test
(§3). Every pin below was re-verified with `gh api` on 2026-12-05 (commands in §5). Action pins are the ones
already audited in `docs/research/actions-pins.md` / used by `linux-core.yml`; permissions and concurrency
follow `linux-core.yml:15-21`.

```yaml
# .github/workflows/qjs-wasm-build.yml — DESIGN ONLY, not added to .github/
name: qjs wasm build (backend engine artifact)
# Produces qjs.wasm (QuickJS-NG 0.18.0, fastschema/qjs command ABI) for the wasm-js backend.
# Dispatch-only: an engine-pin event, not a per-PR cost. No publishing, no secrets, read-only token.
on:
  workflow_dispatch:
    inputs:
      determinism_check:
        description: 'Rebuild from scratch and require byte-identical output (doubles build time)'
        type: boolean
        default: false

permissions:
  contents: read

concurrency:
  group: qjs-wasm-build-${{ github.workflow }}-${{ github.ref }}
  cancel-in-progress: false

env:
  CGO_ENABLED: "0"
  # Pins (docs/research/qjs-server-ci-build.md §1). Every value is re-asserted against GitHub below;
  # update them deliberately, never with a floating tag (T-02 supply-chain policy).
  QJS_TAG: v0.18.0
  QJS_SHA: d7215b0ad3fc2c562e8317fd9bca058fd4863804          # peel of tags/v0.18.0 (type: commit), 2026-11-01
  WASI_SDK_VER: "29"
  WASI_SDK_ASSET: wasi-sdk-29.0-x86_64-linux.tar.gz
  WASI_SDK_SHA256: 87d1d1a2879d139cdc624b968efad3d4a97b8078cdff95e63ac88ecafd1a0171
  BINARYEN_ASSET: binaryen-version_133-x86_64-linux.tar.gz
  BINARYEN_SHA256: 2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489

jobs:
  build:
    name: build qjs.wasm (linux/amd64)
    runs-on: ubuntu-24.04          # same image class as linux-core; pin the toolchains, not the image
    timeout-minutes: 45
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false

      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: go.mod
          cache: true

      - uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        with:
          node-version: "26"       # same as linux-core; only used for the node ABI gate

      - name: Verify pins against GitHub (fail closed)
        env:
          GH_TOKEN: *** secrets.GITHUB_TOKEN }}   # public-repo reads; no new secret anywhere
        run: |
          set -euo pipefail
          # The job's QJS_SHA must equal what the tag peels to right now (a tag object would fail the type filter).
          peel=$(gh api repos/quickjs-ng/quickjs/git/ref/tags/"$QJS_TAG" \
                  --jq 'select(.object.type=="commit") | .object.sha')
          test "$peel" = "$QJS_SHA" \
            || { echo "::error::$QJS_TAG peels to $peel, not the pinned $QJS_SHA"; exit 1; }
          # Re-read the wasi-sdk digest GitHub itself publishes (Releases API `digest` field).
          digest=$(gh api "repos/WebAssembly/wasi-sdk/releases/tags/wasi-sdk-$WASI_SDK_VER" \
                    --jq '.assets[] | select(.name=="'"$WASI_SDK_ASSET"'") | .digest')
          test "$digest" = "sha256:$WASI_SDK_SHA256" \
            || { echo "::error::$WASI_SDK_ASSET digest is $digest, not sha256:$WASI_SDK_SHA256"; exit 1; }
          digest=$(gh api "repos/WebAssembly/binaryen/releases/tags/version_133" \
                    --jq '.assets[] | select(.name=="'"$BINARYEN_ASSET"'") | .digest')
          test "$digest" = "sha256:$BINARYEN_SHA256" \
            || { echo "::error::$BINARYEN_ASSET digest is $digest, not sha256:$BINARYEN_SHA256"; exit 1; }
          echo "pins verified: $QJS_TAG -> $QJS_SHA; both toolchain digests match"

      - name: Install wasi-sdk ${{ env.WASI_SDK_VER }} (digest-pinned, no dpkg)
        run: |
          set -euo pipefail
          curl -fL --retry 3 -o "$RUNNER_TEMP/wasi-sdk.tar.gz" \
            "https://github.com/WebAssembly/wasi-sdk/releases/download/wasi-sdk-$WASI_SDK_VER/$WASI_SDK_ASSET"
          echo "$WASI_SDK_SHA256  $RUNNER_TEMP/wasi-sdk.tar.gz" | sha256sum -c -
          sudo mkdir -p /opt/wasi-sdk
          sudo tar -xzf "$RUNNER_TEMP/wasi-sdk.tar.gz" -C /opt/wasi-sdk --strip-components=1
          /opt/wasi-sdk/bin/clang --version | head -1

      - name: Install pinned binaryen (wasm-opt)
        run: |
          set -euo pipefail
          curl -fL --retry 3 -o "$RUNNER_TEMP/binaryen.tar.gz" \
            "https://github.com/WebAssembly/binaryen/releases/download/version_133/$BINARYEN_ASSET"
          echo "$BINARYEN_SHA256  $RUNNER_TEMP/binaryen.tar.gz" | sha256sum -c -
          tar -xzf "$RUNNER_TEMP/binaryen.tar.gz" -C "$RUNNER_TEMP" --strip-components=1
          "$RUNNER_TEMP/bin/wasm-opt" --version

      - name: Fetch engine source at the pinned commit (no tags, no submodules)
        run: |
          set -euo pipefail
          # test262 is the only submodule and is test-only; --no-checkout + detach-by-SHA never touches it.
          git -c protocol.version=2 clone --filter=blob:none --no-checkout \
            https://github.com/quickjs-ng/quickjs.git "$RUNNER_TEMP/qjs-src"
          git -C "$RUNNER_TEMP/qjs-src" checkout --detach "$QJS_SHA"
          test "$(git -C "$RUNNER_TEMP/qjs-src" rev-parse HEAD)" = "$QJS_SHA"

      - name: Build qjswasm (vendored wrapper, 98-export ABI, BUILDING_QJS_SHARED)
        run: |
          set -euo pipefail
          engines/quickjs/wasm/build-qjs-wasm.sh "$RUNNER_TEMP/qjs-src" "$GITHUB_WORKSPACE/qjs-wasm-build"
          # The script (feasibility §5) runs:
          #   cmake -S "$RUNNER_TEMP/qjs-src" -B "$RUNNER_TEMP/qjswasm-build" -G Ninja \
          #     -DCMAKE_BUILD_TYPE=Release -DQJS_BUILD_LIBC=ON -DQJS_BUILD_CLI_WITH_MIMALLOC=OFF \
          #     -DQJS_BUILD_WERROR=ON -DCMAKE_INTERPROCEDURAL_OPTIMIZATION=ON \
          #     -DCMAKE_TOOLCHAIN_FILE=/opt/wasi-sdk/share/cmake/wasi-sdk.cmake \
          #     -DCMAKE_PROJECT_INCLUDE="$GITHUB_WORKSPACE/engines/quickjs/wasm/qjswasm.cmake" \
          #     -DCMAKE_POLICY_VERSION_MINIMUM=3.10 \
          #     -DCMAKE_C_FLAGS="… -ffile-prefix-map=$PWD=/build -ffile-prefix-map=$SRC=/src …"
          #     (the script expands the prefixes itself; $RUNNER_TEMP is not interpolable in env:) \
          #     -DCMAKE_EXE_LINKER_FLAGS="-Wl,-z,stack-size=1048576"   # keep qjsStackCap parity, §4 R3
          #   cmake --build ... --target qjswasm -j4                   # fixed -j, never $(nproc): LTO order
          #   "$RUNNER_TEMP/bin/wasm-opt" --closed-world -O3 --strip-debug --strip-producers \
          #     <build>/qjswasm -o qjs-wasm-build/qjs.wasm
          # and emits qjs.wasm, qjs.wasm.sha256, build-manifest.json (inputs, digests, clang/cmake/ninja/
          # binaryen versions, link flags). Vendored-wrapper deltas over fastschema/qjs@master: patches 1-4
          # of feasibility §4 (loader arity, JS_IsError arity, js__has_suffix decl, BUILDING_QJS_SHARED).

      - name: ABI gate (98 exports, 1 memory, 24 imports; llvm-nm cross-check)
        run: |
          set -euo pipefail
          # Same technique upstream's own wasi job uses (quickjs-ng ci.yml:457-498 at v0.18.0, export gate at :480):
          # every name in the --export block must exist in the *pre-wasm-opt* binary as an external symbol.
          /opt/wasi-sdk/bin/llvm-nm --extern-only --defined-only --just-symbol-name \
            "$RUNNER_TEMP/qjswasm-build/qjswasm" > "$RUNNER_TEMP/nm.txt"
          for s in $(grep -o 'LINKER:--export=[A-Za-z0-9_]*' engines/quickjs/wasm/qjswasm.cmake | cut -d= -f2 | sort -u); do
            grep -qx "$s" "$RUNNER_TEMP/nm.txt" || { echo "::error::export $s missing from the link"; exit 1; }
          done
          # Final gate on the shipped (post-wasm-opt) bytes: exactly the surface guest.go/runtime.go need.
          node engines/quickjs/wasm/check-abi.mjs qjs-wasm-build/qjs.wasm \
            --functions=98 --memory=1 --wasi-imports=23 --env-import=jsFunctionProxy \
            --require=malloc,free,_start,initialize,js_std_await,QJS_CreateFunctionProxy,QJS_NewProxyValue

      - name: Functional smoke through the real load path
        run: |
          set -euo pipefail
          # TestWasmArtifact (new, §3): qjs.New(Option{QuickJSWasmBytes: artifact}) + 1+1 eval +
          # JSON roundtrip + a SetFunc proxy roundtrip + fd_write to the captured stdout + QJS_ToEpochTime
          # (the clock_time_get path) — the no-_start lazy-init risk, feasibility §7.1.
          SMUSH_QJS_WASM="$GITHUB_WORKSPACE/qjs-wasm-build/qjs.wasm" \
            go test -p 1 -count=1 -run 'TestWasmArtifact' ./internal/backend/wasm/

      - name: Determinism check (optional; rebuild must be byte-identical)
        if: ${{ inputs.determinism_check }}
        run: |
          set -euo pipefail
          rm -rf "$RUNNER_TEMP/qjswasm-build"
          engines/quickjs/wasm/build-qjs-wasm.sh "$RUNNER_TEMP/qjs-src" "$GITHUB_WORKSPACE/qjs-wasm-build-2"
          cmp qjs-wasm-build/qjs.wasm qjs-wasm-build-2/qjs.wasm \
            || { echo "::error::rebuild is not byte-identical — the pin gate below would flap"; exit 1; }

      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        with:
          name: qjs-wasm-0.18.0-${{ github.sha }}
          path: |
            qjs-wasm-build/qjs.wasm
            qjs-wasm-build/qjs.wasm.sha256
            qjs-wasm-build/build-manifest.json
          retention-days: 90
          if-no-files-found: error
```

Design notes:

- **Dispatch-only.** The eager gate stays `TestEnginePinSHA256` on the committed bytes (§3); a ~10-minute
  toolchain download + LTO build has no business in every PR, and the feasibility doc §6 is explicit that the
  committed-file comparison is the enforceable half of the story.
- **Fail-closed pinning, three layers.** (1) the committed env block, (2) live `gh api` re-verification of the
  tag peel and of the GitHub-published `sha256:` digests (both formats exist on these exact assets today, §5),
  (3) `sha256sum -c -` on the downloaded bytes before anything is executed — the RR14-002 pattern already used
  for gitleaks in `security.yml:31-49`. If the API digest moves, the job fails *before* the download.
- **Source by commit SHA, not tarball**: GitHub's auto-generated archives publish no digest, and a detached
  `rev-parse` check is strictly stronger than `--branch v0.18.0`. `--filter=blob:none` keeps the clone small;
  no submodules are needed (test262 is test-only).
- **No dpkg, no docker (v1)**: the tar.gz extracts to the canonical `/opt/wasi-sdk` path upstream's own CI and
  the binding's Makefile both expect. Revisit a container pinned by image digest (§4 R5) if the rebuild gate
  flaps.
- **The 98 exports "that fastschema/qjs needs"** are the `--export=` block of the vendored
  `qjswasm.cmake` (100 entries, 98 unique, plus implicit `_start`/`malloc`/`free`); the full name list is
  feasibility §2 and `qjs-wasm-upgrade.md` §2. The link gate runs on the raw binary (wasm-opt can strip), the
  shipped-bytes gate runs on the final artifact.

## 2. Go-side changes required by the two arity breaks

The two hard compile breaks (feasibility §3 #1/#2) are *inside* the wrapper; the exported ABI is deliberately
kept unchanged, so **the two-arity-break delta to Go code is exactly zero lines** — the work is proving that
with line-level precision. Call sites:

| Break | Wrapper fix (C, in the vendored tree) | Go call site (must NOT change) |
|---|---|---|
| 1. `js_module_loader` 3→4 params (`quickjs-libc.h:59-61` @ `d7215b0a`: `..., void *opaque, JSValueConst attributes`) | `eval.c:217` (inside `QJS_ModuleLoader`, `eval.c:205`): forward a 4th arg; either keep the 3-arg registered shape and pass `JS_UNDEFINED` (the old `JSModuleLoaderFunc` typedef still exists, `quickjs.h:1254-1256`), or register via `JS_SetModuleLoaderFunc2` at `qjs.c:47` (decl `quickjs.h:1259-1263`) and widen `QJS_ModuleLoader` to 4 params | **None.** `QJS_ModuleLoader` is never invoked from Go: zero `Call("QJS_ModuleLoader")` in `$(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/*.go`, zero references in `internal/backend/wasm/`. It is a C-side callback registered at `qjs.c:47`. Invariant: the name stays in the 98-export table. |
| 2. `JS_IsError(ctx,val)` → `JS_IsError(val)` (`quickjs.h:750` @ submodule pin → `quickjs.h:842` @ `d7215b0a`) | `helpers.c:272-274`: body becomes `return JS_IsError(val);`; the *exported* `QJS_IsError(JSContext*, JSValue)` signature is untouched | `value.go:468` `v.Call("QJS_IsError", v.Ctx(), v.Raw())` (binding) — unchanged. Its consumers, unchanged: `value.go:171`, `eval.go:66`, `jstogo.go:806` (all in the module cache). Repo side: `internal/backend/wasm/` never calls `IsError` directly; it rides `qjs.Context.Eval` error paths (`guest.go:144-150`, `driver.go:224`), so no repo call site moves. |

The Go changes the upgrade *does* need (so the new bytes are the ones loaded and pinned) — same PR, not caused
by the arity breaks themselves:

1. New embedded artifact: `internal/backend/wasm/qjs-0.18.0.wasm` + `engine_module.go` (`//go:embed`,
   exports `engineWasmBytes`). (Embedding must live in the consuming package; `engines/quickjs/wasm/` stays the
   build input, the package gets the byte copy, with a `cmp` step in the build script preventing drift.)
2. `internal/backend/wasm/guest.go:88-96` — add `QuickJSWasmBytes: engineWasmBytes` to the `qjs.Option` literal
   (`options.go:46` of the published v0.0.6). Without this the driver keeps loading the *embedded* 0.10.1
   module and the whole exercise is inert.
3. `internal/backend/wasm/engine.go:102-131` — `engineModuleBytes()` becomes `return engineWasmBytes, "embed:qjs.wasm", nil`;
   `engineModuleCandidates`/`moduleCacheRoots`/`mainModuleRoots` (`engine.go:120-131,164-214`) become dead and
   should go; `engineDepVersion()`/`TestEnginePinDependencyVersion` stay.
4. `internal/backend/wasm/engine.go:44` `enginePinnedVersion = "0.18.0"`, `:47` `enginePinnedSHA256 = "<new>"`
   (set from the artifact, not guessed), `:50-51` hint sentence reworded (test-owned, §3).
5. `fixtures/engine-versions.json` `"wasm": "0.18.0"` + `acceptedDrift` text; `docs/ARCHITECTURE.md` §1 rows
   (`:24-25`: the wazero and "Backend JS engine" rows) and `docs/THREAT-MODEL.md`; the behavioural follow-ups
   (OOM/stack-overflow taxonomy in `internal/backend/wasm/limits.go:80-91`, stack/memory geometry decision)
   land in the same change per feasibility §7.4.
6. `go.mod` is **not** touched: `github.com/fastschema/qjs v0.0.6` remains the Go binding (only its wasm bytes
   are replaced via the supported option) and `github.com/tetratelabs/wazero v1.11.0` (`go.mod:25`) stays
   pinned — the issue #50 wall is orthogonal to this build (feasibility §7.5).

## 3. Tests that prove the engine version

The gate today is `internal/backend/wasm/engine_pin_test.go` (constant → bytes → live probe → fixture, in that
file). It stays the *only* thing that must stay green in PRs; the workflow above runs before the constants move,
never after. Per-test evolution:

| Test (engine_pin_test.go) | Today | After the swap |
|---|---|---|
| `TestEnginePinHintWorded` (`:28`, literal at `:31-32`) | pins the "…qjs-wasm-upgrade.md, THREAT-MODEL and the pin together" sentence | pins the new sentence (proposed: `"backend QuickJS engine changed: rebuild via qjs-wasm-build.yml, update docs/research/qjs-server-ci-build.md, THREAT-MODEL and the pin together"`); edit both sides together |
| `TestEnginePinSHA256` (`:38`) | hashes the module-cache file found by disk lookup | hashes the **embedded** bytes; same assertion shape, new constant; the fingerprint-agreement half is unchanged |
| `TestEnginePinVersion` (`:62`) | probe must report `0.10.1`; bytes must contain it; `:83-85` errors if the bytes mention `0.18.0` | probe must report `0.18.0`; bytes must contain it; the negative check **inverts** to `engineVersionFromBytes(b, "0.10.1")` → error ("bytes still carry the old engine") |
| `TestEnginePinMatchesFixture` (`:93`) | fixture `wasm` vs constant | code unchanged; only the fixture value flips (`0.18.0` + new `acceptedDrift` prose) — this test plus `scripts/check-engine-versions.mjs` is what stops a one-sided pin move |
| `TestEnginePinDependencyVersion` (`:109`) | built qjs == `v0.0.6` | unchanged, but its meaning narrows: the binding version no longer implies the engine version; the comment must say so |
| `TestEngineUserAgentParsing` (`:116`) | table already includes `"  quickjs-ng/0.18.0  "` | unchanged |
| `TestEngineIdentityReportIsLoud` (`:129`) | `upgraded` case = `{version "0.18.0"}` must WARN | the map case must move to a hypothetical future version (e.g. `"0.20.0"`) or it flips meaning (pinned engine logging WARN) |
| `TestEngineReportLoggedOnceAtLoad`, `TestEngineReportWiredIntoDriver` (`:174`, `:202`) | assert constants | follow the constants; no edit |
| `TestEngineGuestFileSurfaceDenied` (`:331`) | deny-shape table | no *expected* change (containment is WASI-mount-level), but it is the containment regression gate for the new bytes: it must pass unchanged on the new module in the swap PR |

New, in the same package (`qjs_wasm_artifact_test.go`, `TestWasmArtifact`, env-gated):
`SMUSH_QJS_WASM=/path` makes `engineModuleBytes()` (and thus `newGuestUnreported` via `QuickJSWasmBytes`) use
the file instead of the embed — this is what lets the dispatch workflow smoke-test the artifact **before** the
constants are updated. Subtests: sha256 == `qjs.wasm.sha256` sidecar; `1+1`; JSON roundtrip; a `SetFunc` proxy
roundtrip (the `env.jsFunctionProxy` path every `smush.db.*` call rides); `QJS_ToEpochTime` (exercises
`clock_time_get` — the lazy-wasi-init risk); a stdout write (the `fd_write` risk). One package, one command,
and it is the only test file besides the pin test that needs to exist for the upgrade:
`flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run TestWasmArtifact ./internal/backend/wasm/`.
Longer term the rebuild-equals-committed comparison belongs in `scripts/verify.sh` behind
`SMUSH_QJS_WASM_REBUILD=1` (nightly/opt-in, not every PR), mirroring how
`scripts/check-engine-versions.mjs` warns in PR and fails on schedule.

## 4. Risks and runner cost

**Risks** (each maps to a gate above; none is resolved by wishful thinking):

- **R1 — first-of-its-kind build.** Upstream validates the *reactor* on wasi-sdk-29, never a command-model
  wrapper target (feasibility §7.6); the fastschema wrapper has never been compiled against 0.18.0 by anyone.
  Expect cmake/link surprises beyond the two arity patches; the dispatch job exists precisely to absorb that.
- **R2 — visibility wall.** Forgetting `BUILDING_QJS_SHARED` fails at link with a wall of unknown-export errors,
  not a diagnostic (feasibility §3 #3). Gate: the llvm-nm loop + `check-abi.mjs`.
- **R3 — memory geometry.** 0.18.0's WASI branch injects `-Wl,-z,stack-size=2097152`; with `--stack-first` and
  `--initial-memory=1310720` wasm-ld rounds initial memory up. The design pins `-Wl,-z,stack-size=1048576` to
  keep the geometry compatible with `qjsStackCap` (`guest.go:20`, 4 MiB engine cap vs the linker region — the
  exact value is the build PR's decision, recorded in `build-manifest.json`). `TestWasmArtifact` must log the
  observed initial page count for the follow-up in `limits.go`.
- **R4 — error taxonomy moves with behaviour**: uncatchable OOM (0.18.x #1810/#1814), catchable
  `RangeError` on stack overflow (#1700), corrected `JS_SetMemoryLimit` accounting (#1711). Guests that today
  500 may return JS errors and vice versa; `limits.go:80-91` rework is part of the same change, not of this job.
- **R5 — determinism is detection, not proof.** Fixed `-j 4`, `-ffile-prefix-map`, `--strip-debug
  --strip-producers`, digest-pinned toolchains and a fixed build dir make rebuilds equal *in practice*
  (binaryen documents deterministic tools, per-version); they do not make the runner image + cmake/ninja
  hermetic. The `determinism_check` input measures it; if it flaps, move the build into a digest-pinned
  container. The committable claim for `docs/ARCHITECTURE.md` §1 is "CI rebuilds and fails if the pin moves".
- **R6 — the artifact is inert until embedded.** Dispatch builds produce an artifact, not a deployment; the
  swap PR must commit the bytes plus `engines/quickjs/wasm/VERSION`/`SHA256SUMS` and flip §3's constants in
  one reviewable change. Until then this job cannot break main.
- **R7 — wazero ≥1.12 stays broken** for any module under this binding (issue #50 / wazero PR #2511
  unreleased): this build buys engine safety, not the dependency-front. `go.mod:25` stays `v1.11.0`.
- **R8 — supply chain of the job itself**: no secrets, `contents: read`, `persist-credentials: false`, all four
  external inputs (two releases, one repo, one action set) pinned + re-verified live; the toolchain binaries
  are executed only after `sha256sum -c`.

**Runner cost.** One standard GitHub-hosted `ubuntu-24.04` job at a time (`concurrency` above): downloads
119,441,678 B (wasi-sdk tar.gz) + 111,200,018 B (binaryen) + a blobless engine clone (tens of MB; the `.deb`
variant is 82,995,002 B and saves ~50 MiB at the cost of `dpkg`); installed toolchains are roughly 1.5–2 GiB
transient — comfortable on a hosted runner's disk, and one reason the build must not run on the shared 15 GB
dev box. Timings are estimates, not measurements (nothing was built): upstream's wasi job
(`quickjs-ng ci.yml:457-498` @ `v0.18.0`) does two full cmake builds + smoke on a standard runner well inside
default limits, so budget single build + gates at **~10–20 min** (`timeout-minutes: 45` is the safety net),
doubled by `determinism_check`. Dispatch-only keeps steady-state consumption at zero; at an expected cadence
of once per engine bump (quarterly) this is well under one percent of current linux-core minutes. Do **not**
add it to `pull_request`; the PR-side cost is the constant-time pin test.

## 5. Commands / evidence (all run 2026-12-05, `gh api`, no downloads)

```
gh api repos/quickjs-ng/quickjs/git/ref/tags/v0.18.0
  # -> object {sha: d7215b0ad3fc2c562e8317fd9bca058fd4863804, type: commit}   (tag peels directly: no -dereference needed)
gh api repos/quickjs-ng/quickjs/commits/d7215b0a… --jq '.commit.message,.commit.committer.date'
  # -> "Set version to 0.18.0" / 2026-11-01T09:52:03Z
gh api repos/WebAssembly/wasi-sdk/releases/tags/wasi-sdk-29 --jq '.assets[]|select(.name|test("x86_64-linux"))|…'
  # wasi-sdk-29.0-x86_64-linux.deb     sha256:20a5b880814adc14b93f8b14a2230e75a6174a1b77493c50e8fc00d27dcfdcb2  82,995,002 B
  # wasi-sdk-29.0-x86_64-linux.tar.gz  sha256:87d1d1a2879d139cdc624b968efad3d4a97b8078cdff95e63ac88ecafd1a0171 119,441,678 B
gh api repos/WebAssembly/binaryen/releases/tags/version_133 --jq '…'
  # binaryen-version_133-x86_64-linux.tar.gz  sha256:2dc9c7813f5375db93d96ead4b78222fcc3e2677bbb832297af4797782a37489  111,200,018 B
gh api "repos/quickjs-ng/quickjs/contents/quickjs-libc.h?ref=v0.18.0"   # :59-61  js_module_loader(…, void*, JSValueConst attributes)
gh api "repos/quickjs-ng/quickjs/contents/quickjs.h?ref=v0.18.0"        # :842 JS_IsError(JSValueConst); :1254-1256 old typedef kept;
                                                                        # :1259-1263 JS_SetModuleLoaderFunc2(rt, norm, loader2, check_attrs, opaque)
gh api -H 'Accept: application/vnd.github.raw+json' "repos/fastschema/qjs/contents/qjswasm/{eval.c,helpers.c,qjs.c}?ref=master"
  # eval.c:205 QJS_ModuleLoader decl, :217 the 3-arg js_module_loader call; helpers.c:272-274 QJS_IsError body;
  # qjs.c:47 JS_SetModuleLoaderFunc(runtime, NULL, QJS_ModuleLoader, NULL)
grep -n 'QJS_ModuleLoader' $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/*.go   # -> 0 hits (C-side callback only)
grep -n 'QJS_IsError'      $(go env GOMODCACHE)/github.com/fastschema/qjs@v0.0.6/value.go  # -> :468 (ctx,val) — wrapper-shape unchanged
gh api "repos/quickjs-ng/quickjs/contents/.github/workflows/ci.yml?ref=v0.18.0"  # wasi job :457-498 (wasi-sdk-29 deb, wasmtime smoke, llvm-nm export gate)
# repo files read: internal/backend/wasm/{engine.go,guest.go,driver.go,limits.go,compilecache.go,engine_pin_test.go},
#   .github/workflows/{linux-core,security,android}.yml, engines/quickjs/VERSION, fixtures/engine-versions.json,
#   docs/ARCHITECTURE.md §1 (:24-25), docs/research/{qjs-wasm-upgrade,qjs-optionA-feasibility}.md
```

Not verified (say-so): runner vCPU/RAM/disk per `ubuntu-24.04` job (GitHub docs, not re-read today); all build
durations (estimates); exact installed size of wasi-sdk-29/binaryen (order-of-magnitude from archive sizes);
`cmake` version on the runner image (hence the defensive `-DCMAKE_POLICY_VERSION_MINIMUM=3.10`, the engine
declares a 3.10 minimum).
