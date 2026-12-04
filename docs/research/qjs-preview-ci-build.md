# How to build the QuickJS-NG 0.18 preview wasm in CI, pinned — design, not implementation

Design for one GitHub Actions workflow that produces the artifact option A of
`docs/research/preview-engine-upgrade.md` needs: the `@jitl/quickjs-ng-wasmfile-release-sync` variant of PR
`justjake/quickjs-emscripten#287`, built from a pinned commit with a digest-pinned Emscripten image, packed as an
npm tarball, hashed, and uploaded as a workflow artifact. **Nothing was built or pulled locally while writing this**
(disk is at 96%; the emsdk image alone is 816 MB compressed); every number below is either read from an API,
measured with a cheap local command, or marked as an estimate the first CI run must replace. The parent doc owns
*whether* to do this (§6 there: yes); this doc owns *how the build is pinned and vendored*.

Read first: `docs/research/preview-engine-upgrade.md` (§3 the build system, §4 licences, §6 option A, §7 the
two-job CI sketch this file details), `docs/research/toolchain-recheck-2026-12-04.md`, the worker rules in
`AGENTS.md`. Deliberate difference from parent §7: the workflow here is **dispatch-only and has no cache**, so a
run has no cross-run state at all — see §5 R-6.

## 1. The inputs, with the command that produced each one

| Input | Value | Command / evidence |
|---|---|---|
| PR #287 head repo + commit | `DilankaAsiri/quickjs-emscripten` @ `0479295d1853367a226fc597dd644b41dcfc6dfd` (branch `quickjs-ng-v0.18.0`, base `7b7af98e4e69757c64c27aac46a74e1e07229545`, `state: open`, `merged: false`) | `gh api repos/justjake/quickjs-emscripten/pulls/287 --jq '{login: .head.repo.full_name, sha: .head.sha, ref: .head.ref, merged, state, base: .base.sha}'` → `{"base":"7b7af98e4e69757c64c27aac46a74e1e07229545","login":"DilankaAsiri/quickjs-emscripten","merged":false,"ref":"quickjs-ng-v0.18.0","sha":"0479295d1853367a226fc597dd644b41dcfc6dfd","state":"open"}`. The head lives on a **fork**, so the workflow fetches `DilankaAsiri/…`, not `justjake/…` |
| emsdk image, tag digest (multi-arch manifest list) | `emscripten/emsdk:5.0.1` → `sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198` | `docker manifest inspect docker.io/emscripten/emsdk:5.0.1` (manifest API only — no pull) printed the list with two platforms; and `curl -s -H "Authorization: Bearer $(curl -s "$AUTH" \| jq -r .token)" -H "Accept: application/vnd.docker.distribution.manifest.list.v2+json" -D- -o /dev/null https://registry-1.docker.io/v2/emscripten/emsdk/manifests/5.0.1` → `docker-content-digest: sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198` |
| emsdk image, amd64 platform digest + size | `sha256:40a30b0e22be2b1fce570a5fcbf8124c4ccb22962b49850546863da07d374a51`, 5 layers, compressed **816,517,067 B** (778.7 MiB) | same manifest read against that digest; layer sizes summed (`29536667 + 556000001 + 4344 + 230975962 + 93`); `https://hub.docker.com/v2/repositories/emscripten/emsdk/tags/5.0.1` → `last_updated 2026-02-13T21:05:58Z`, amd64 `size 816517067`. Image config `created 2026-02-13T21:03:51Z`, base `ubuntu:22.04`, `Env` contains `/emsdk/node/22.16.0_64bit/bin`, `WorkingDir /src`, `Entrypoint /emsdk/docker/entrypoint.sh` |
| Which variant we ship | `@jitl/quickjs-ng-wasmfile-release-sync` `0.32.0` — the **only** `@jitl` variant in the tree | `packages/preview/package.json:21` (`"@jitl/quickjs-ng-wasmfile-release-sync": "0.32.0"`), `pnpm-lock.yaml:398-401` (importer) and `:765-769,1935-1940` (the only other `@jitl` entry is `quickjs-ffi-types@0.32.0`, pulled in by `quickjs-emscripten-core@0.32.0`). Preview reads it at `packages/preview/src/vm.ts:9` (`import quickjsNgVariant from "@jitl/quickjs-ng-wasmfile-release-sync"`) and `packages/preview/src/frame.ts:1` (`…/wasm?url`) |
| Engine release the wasm must contain | `v0.18.0`, amalgam zip sha256 `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e` | `cat engines/quickjs/VERSION` (the native pin; parent §3.1 requires the two to be the same release). The zip is flat: `quickjs-amalgam.c` (3,055,639 B in-tree), `quickjs.h`, `quickjs-libc.h`; `curl -fsSIL` on the release URL reports `HTTP/2 200`, `content-length: 571908` |
| Runner target | `ubuntu-24.04`: 4 cores, 16 GB RAM, **14 GB temporary storage**; Docker client/server **28.0.4**, `unzip 6.0-28ubuntu4.1`, Node 22.23.5 cached | `https://docs.github.com/en/actions/reference/runners/github-hosted-runners` (Linux row: `4 / 16 GB / 14 GB / x64`) and `https://raw.githubusercontent.com/actions/runner-images/main/images/ubuntu/Ubuntu2404-Readme.md` |
| Upstream build contract | `packages/variant-…/Makefile` sets `EMSDK_VERSION=5.0.1`, `EMSDK_DOCKER_IMAGE=emscripten/emsdk:5.0.1` **by tag**; `scripts/emcc.sh` uses a system `emcc` only if `emcc --version` matches `$EMSDK_VERSION`, else `docker run --rm -u $(id -u):$(id -g) "$EMSDK_DOCKER_IMAGE" emcc …`; `all: EXPORTS` = the four loaders (browser, mjs, cjs, cloudflare) + the `.wasm` | `gh api repos/DilankaAsiri/quickjs-emscripten/contents/<path>?ref=<sha>` at the pinned commit. Consequence: digest-pinning requires `make EMSDK_DOCKER_IMAGE=<image:tag@digest>` (a command-line variable beats the file's assignment); an x64 runner resolves the manifest-list digest to the amd64 sub-manifest |
| Pack-time facts (measured locally in a throwaway dir, `mktemp -d`) | `scripts/generate.ts` is mode `100755` with a `npx tsx` shebang, so `make` needs Node on the **host**, not in the container. `pnpm pack` and `npm pack` both run `prepack` **and** `prepare` **and** `postpack`; `--ignore-scripts` suppresses all three in both. `workspace:*` packs to the exact version (the published `0.32.0` tarball declares `"@jitl/quickjs-ffi-types": "0.32.0"`). The two packers produce **different bytes** for identical content (`54ee7c87…` npm vs `c7afb2d0…` pnpm; both normalise mtime to 1985-10-26) | spike in `/tmp` with a 2-file package; `pnpm pack --silent` prints exactly the tarball path. Packer versions used for the spike: pnpm 12.23.0 / npm 12.2.3 |
| PR branch version strings | variant `package.json` still says `"version": "0.32.0"`, dependency `@jitl/quickjs-ffi-types: workspace:*`; `vendor/quickjs-ng/VERSION` is `v0.18.0` (8 B) | `gh api …/packages/variant-quickjs-ng-wasmfile-release-sync/package.json?ref=…`, `…/git/trees/<sha>:vendor/quickjs-ng` |
| Upstream's own CI, same build system | run 30045594648 (commit `7b7af98e`, the PR's base) job `build (ubuntu-latest)`: `success`, **18m33s** wall for `pnpm install` + `pnpm run build` (all 26 variants through Docker emcc) + `check:types` + `test:slow` + 4 smoke tests + lint | `gh api repos/justjake/quickjs-emscripten/actions/runs?event=push`, then `…/runs/30045594648/jobs`. Step-level timings are not retained (logs are 410 Gone), so this bounds the whole-matrix build, not one variant |

### 1.1 Four corrections to parent doc §3.4 / §3.5 / §7, found while pinning

* **The `@jitl/quickjs-ffi-types` rewrite is a no-op.** §3.5 expected the branch to hold "an unreleased value"; it
  holds `0.32.0` (row above), and `workspace:*` packs to the exact `0.32.0` — byte-for-byte what
  `packages/preview/node_modules/@jitl/quickjs-ng-wasmfile-release-sync/package.json` says today. So
  `scripts/build-preview-vendor.mjs` should **assert** `dependencies["@jitl/quickjs-ffi-types"] === "0.32.0"`
  instead of rewriting it, and fail if a future re-vendor needs the rewrite.
* **`-DCONFIG_VERSION="v0.18.0"` does nothing here.** `grep -c CONFIG_VERSION engines/quickjs/src/quickjs-amalgam.c`
  → `0`: at 0.18 the amalgam carries its own version (`QJS_VERSION_MAJOR/MINOR/PATCH` + `QJS_VERSION_STRING`
  returned by `JS_GetVersion()`, `quickjs-amalgam.c:9205-9217`), so the literal baked into the wasm is **`0.18.0`
  without the `v`** — good for R-01, whose reader wants bare digits — but it is not controlled by the Makefile,
  and neither `c/interface.c` nor `dist/ffi.mjs` references `JS_GetVersion`, so whether the string survives the
  `-Oz -flto --closure 1` link is an empirical question (it survived in the shipped 0.12.1 wasm, one match at
  offset 458815). Step 14 of the workflow below (`Hash the artifact…`) settles it on the first run; see the R-01
  fallback in §3.4.
* **The loader ABI count in parent §3.4 is regex-dependent, so this workflow defines it.** Against the installed
  0.12.1 artifact, `_([A-Za-z0-9_]+)=b\.[A-Za-z0-9_]+` over `dist/emscripten-module.browser.mjs` yields **67**
  names (65 `QTS_*` plus `malloc` and `free`) where the parent doc recorded "66 mapped exports", and
  `cwrap("…")` over `dist/ffi.mjs` yields **68**, matching it. The absolute number is not the point: the baseline
  this job's output must be compared against is
  `loader_ffi_symbols=67`, `loader_ffi_sha256=d55c2a49a2d924192d9821b59ecd163a74ec687b440bfc2074a6378aec0cf2be`
  (measured locally, §1.2). A 0.18 build whose set differs — in either direction — is a reason to stop and read
  `c/interface.c` before committing anything.

* **`actions/cache@v4.4.3` (parent §7) is not a tag**; current tags are v4.3.0 … v6.1.0
  (`v6.1.0` = `55cc8345863c7cc4c66a329aec7e433d2d1c52a9`, 2026-06-23). No cache is proposed here, so no new pin is
  needed (§5 R-6); if one is added later, resolve the tag→SHA into
  `docs/research/action-pins-2026-12-04.md` first, like every other pin in this repo.

### 1.2 Local measurements taken while writing this (cheap, no image, no build)

| Probe | Result |
|---|---|
| `engineVersionFromBinary()` from `scripts/check-engine-versions.mjs` on the installed wasm | `0.12.1`, size `528551`, sha256 `b56fe5094b8751c47b8c32fb5ed4d75afe2dbb43412d3d983ac5d1156af456da` (equals parent §1, so step 14 uses the same reader R-01 uses) |
| loader ABI fingerprint (regex above) | `67` symbols, sha256 `d55c2a49a2d924192d9821b59ecd163a74ec687b440bfc2074a6378aec0cf2be` |
| `file:`-tarball lockfile entry + integrity + tamper error | §3.2, verbatim |
| `pnpm pack` / `npm pack` lifecycle and byte-identity | §1 table (last row) |
| `grep -c CONFIG_VERSION engines/quickjs/src/quickjs-amalgam.c` | `0` |

## 2. Proposed workflow

`.github/workflows/preview-engine-build.yml`. It satisfies the same rules `scripts/check-workflows.mjs` enforces
on the five committed workflows: extracted to a scratch directory, the P-18 linter prints `ok`
(`node scripts/check-workflows.mjs .work-qjs-preview-ci-build/preview-engine-build.yml`). It has `40-hex` pins, a
top-level `permissions: contents: read`, `concurrency` with an explicit `cancel-in-progress`,
`persist-credentials: false`, per-job `timeout-minutes`, no denied trigger, no publish/push command in any `run:`
body, no `${{ }}` inside any `run:` body, and no secret reference at all. Triggers on
`workflow_dispatch` only: a `pull_request` trigger would run an 800 MB pull per preview PR, and `push` would make
a fork-commit build part of the gate. The pinned values are literals in `env:` on purpose — an `inputs.commit`
override would turn this job into an arbitrary-code runner. `concurrency.cancel-in-progress` is the one place
where this workflow departs from the other five, and rule 6 of the checker still wants the group keyed on
`github.ref`. Seventeen steps: 3-5 attest the inputs (they can only fail, never fix), 6-13 are the build, 14-16
are the evidence, 17 is the upload.

```yaml
# .github/workflows/preview-engine-build.yml
# R-01: build the self-built QuickJS-NG 0.18.0 browser-preview engine described in
# docs/research/qjs-preview-ci-build.md (option A of docs/research/preview-engine-upgrade.md §6).
# Design intent: one variant, one pinned commit, one digest-pinned toolchain image, one uploaded
# tarball. This workflow never commits and never sends anything to a package registry: the artifact
# becomes load-bearing only when a human commits it under
# packages/preview/vendor/quickjs-emscripten/ (P-18).
name: preview-engine-build

on:
  workflow_dispatch:

permissions:
  contents: read

concurrency:
  group: preview-engine-build-${{ github.ref }}
  cancel-in-progress: false   # a 4-minute emsdk link is evidence, not CI noise; two dispatches must not kill each other

env:
  # --- source pin: read back from the PR, never from a branch name alone ---
  UPSTREAM_REPO: DilankaAsiri/quickjs-emscripten
  UPSTREAM_BRANCH: quickjs-ng-v0.18.0
  UPSTREAM_COMMIT: 0479295d1853367a226fc597dd644b41dcfc6dfd
  UPSTREAM_PR: "287"
  # --- toolchain pin: emsdk 5.0.1 is the only toolchain this tree is known to compile against ---
  EMSDK_IMAGE: emscripten/emsdk
  EMSDK_TAG: "5.0.1"
  EMSDK_DIGEST: sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198
  # --- engine pin: step 3 refuses to run if these disagree with engines/quickjs/VERSION ---
  QJS_TAG: v0.18.0
  QJS_ZIP_SHA256: 6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e
  # --- the single variant this repo depends on (packages/preview/package.json) ---
  VARIANT: "@jitl/quickjs-ng-wasmfile-release-sync"
  VARIANT_DIR: packages/variant-quickjs-ng-wasmfile-release-sync
  PNPM_VERSION: "10.29.3"

jobs:
  build:
    name: build ${{ env.VARIANT }} from the pinned PR commit
    runs-on: ubuntu-24.04
    timeout-minutes: 45
    defaults:
      run:
        shell: bash
    steps:
      # Our repo is checked out only to read the native engine pin and to reuse the R-01
      # version reader; nothing from it is fed to the compiler.
      - name: Check out smush
        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          fetch-depth: 1
          path: smush

      - name: Set up Node 22
        # Node 22, not the repo's 26: upstream validates on 22, emsdk:5.0.1 ships node 22.16,
        # and the tsup/typedoc pair in the upstream lockfile predates TS 6 / Node 26.
        uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        with:
          node-version: "22"

      - name: Assert the engine pin matches the native engine
        run: |
          set -euo pipefail
          grep -qx "name=quickjs-ng"        smush/engines/quickjs/VERSION
          grep -qx "tag=${QJS_TAG}"         smush/engines/quickjs/VERSION
          grep -qx "sha256=${QJS_ZIP_SHA256}" smush/engines/quickjs/VERSION
          echo "preview and native will run the same QuickJS-NG release (${QJS_TAG})"

      - name: Fetch the pinned PR commit (anonymous, no token)
        run: |
          set -euo pipefail
          git init -q upstream
          git -C upstream remote add origin "https://github.com/${UPSTREAM_REPO}.git"
          git -C upstream fetch -q --depth 1 origin "${UPSTREAM_BRANCH}"
          # The branch may be force-pushed at any time; this job only ever proceeds on the
          # reviewed commit, and fails loudly the moment the branch stops pointing at it.
          test "$(git -C upstream rev-parse FETCH_HEAD)" = "${UPSTREAM_COMMIT}"
          git -C upstream checkout -q --detach FETCH_HEAD
          git -C upstream rev-parse HEAD | tee "$RUNNER_TEMP/head.txt"

      - name: Assert the vendored engine source is the official release plus the PR's patches
        run: |
          set -euo pipefail
          command -v patch >/dev/null || sudo -n apt-get -qq install -y patch
          work="$RUNNER_TEMP/amalgam"; mkdir -p "$work"
          curl -fsSL --retry 3 -o "$RUNNER_TEMP/quickjs-amalgam.zip" \
            "https://github.com/quickjs-ng/quickjs/releases/download/${QJS_TAG}/quickjs-amalgam.zip"
          echo "${QJS_ZIP_SHA256}  $RUNNER_TEMP/quickjs-amalgam.zip" | sha256sum --check --status
          unzip -q "$RUNNER_TEMP/quickjs-amalgam.zip" -d "$work"
          # scripts/vendor-quickjs-ng.sh extracts the zip and then applies every
          # vendor/quickjs-ng-patches/*.patch with `patch -p1` before committing, so the
          # tree must be compared against a patched copy of the official zip - not the raw zip.
          for p in upstream/vendor/quickjs-ng-patches/*.patch; do
            patch -d "$work" -p1 --silent -i "$p"
          done
          for f in quickjs-amalgam.c quickjs.h quickjs-libc.h; do
            cmp "$work/$f" "upstream/vendor/quickjs-ng/$f"
            echo "attested $f"
          done
          test "$(cat upstream/vendor/quickjs-ng/VERSION)" = "${QJS_TAG}"
          cmp <(curl -fsSL "https://raw.githubusercontent.com/quickjs-ng/quickjs/${QJS_TAG}/LICENSE") \
              upstream/vendor/quickjs-ng/LICENSE

      - name: Install the upstream repo's own pnpm
        run: |
          set -euo pipefail
          test "$(node -p 'require("./upstream/package.json").packageManager')" = "pnpm@${PNPM_VERSION}"
          corepack enable
          COREPACK_ENABLE_DOWNLOAD_PROMPT=0 corepack prepare "pnpm@${PNPM_VERSION}" --activate
          pnpm --version

      - name: Install upstream JS dependencies
        run: |
          set -euo pipefail
          df -B1 / | tail -1 | tee "$RUNNER_TEMP/df-before.txt"
          cd upstream
          # --ignore-scripts is mandatory: every variant package declares
          # `prepare: npm run clean && npm run build`, so a plain install would link all 26
          # variants through Docker before the build step even started.
          pnpm install --frozen-lockfile --ignore-scripts

      - name: Generate the variant manifests and shared tsconfig
        run: cd upstream && pnpm run build:codegen

      - name: Pull the digest-pinned emsdk image and record its size
        run: |
          set -euo pipefail
          image="${EMSDK_IMAGE}:${EMSDK_TAG}@${EMSDK_DIGEST}"
          docker pull "$image"
          echo "IMAGE_REF=$image" >> "$GITHUB_ENV"
          {
            echo -n "image_size_bytes="
            docker image inspect -f '{{.Size}}' "$image"
          } | tee "$RUNNER_TEMP/emsdk-size.txt"
          docker run --rm "$image" emcc --version | head -2 | tee "$RUNNER_TEMP/emcc-version.txt"

      - name: Build the FFI types package the variant depends on
        run: cd upstream && pnpm --filter @jitl/quickjs-ffi-types run build

      - name: Build the one variant we ship
        env:
          EMSDK_USE_DOCKER: "1"   # never fall back to a system emcc, whatever is on PATH
        run: |
          set -euo pipefail
          t0=$(date +%s)
          # EMSDK_DOCKER_IMAGE is assigned `=` in the generated Makefile, so a command-line
          # override wins: this is what makes the build digest-pinned rather than tag-pinned.
          make -C "upstream/${VARIANT_DIR}" \
            EMSDK_DOCKER_IMAGE="$IMAGE_REF" \
            EMSDK_PROJECT_ROOT="$GITHUB_WORKSPACE/upstream"
          echo "make_seconds=$(( $(date +%s) - t0 ))" | tee "$RUNNER_TEMP/make-time.txt"

      - name: Transpile the variant's JS/TS entrypoints
        run: cd upstream && pnpm --filter "$VARIANT" run build:ts

      - name: Pack the tarball
        run: |
          set -euo pipefail
          mkdir -p "$RUNNER_TEMP/out"
          cd "upstream/${VARIANT_DIR}"
          # --ignore-scripts: without it `pack` re-runs `prepare` (git clean + full rebuild).
          pnpm pack --silent --ignore-scripts --pack-destination "$RUNNER_TEMP/out" \
            | tee "$RUNNER_TEMP/tarball-path.txt"

      - name: Hash the artifact and read its provenance back out of it
        run: |
          set -euo pipefail
          tgz="$(cat "$RUNNER_TEMP/tarball-path.txt")"
          sha256sum "$tgz" | tee "$RUNNER_TEMP/out/SHA256SUMS.txt"
          stat -c '%s %n' "$tgz" >> "$RUNNER_TEMP/out/ARTIFACT.txt"
          tar -tzvf "$tgz" > "$RUNNER_TEMP/out/tarball-listing.txt"
          mkdir -p "$RUNNER_TEMP/extract"
          tar -xzf "$tgz" -C "$RUNNER_TEMP/extract"
          # The engine version is read from the built binary, the same way R-01 reads it.
          node --input-type=module -e '
            import fs from "node:fs";
            import { createHash } from "node:crypto";
            import { engineVersionFromBinary } from "./smush/scripts/check-engine-versions.mjs";
            const wasm = fs.readFileSync(process.argv[1]);
            console.log("wasm_engine_version=" + engineVersionFromBinary(wasm));
            console.log("wasm_size_bytes=" + wasm.length);
            console.log("wasm_sha256=" + createHash("sha256").update(wasm).digest("hex"));
          ' "$RUNNER_TEMP/extract/package/dist/emscripten-module.wasm" | tee "$RUNNER_TEMP/out/engine.txt"
          # The loader is the ABI fingerprint (parent doc §3.4): the mangled wasm exports are
          # only usable through the `_NAME=b.key` map inside emscripten-module.browser.mjs.
          node --input-type=module -e '
            import fs from "node:fs";
            import { createHash } from "node:crypto";
            const src = fs.readFileSync(process.argv[1], "utf8");
            const names = [...src.matchAll(/_([A-Za-z0-9_]+)=b\.[A-Za-z0-9_]+/g)].map((m) => m[1]).sort();
            console.log("loader_ffi_symbols=" + names.length);
            console.log("loader_ffi_sha256=" + createHash("sha256").update(names.join("\n")).digest("hex"));
          ' "$RUNNER_TEMP/extract/package/dist/emscripten-module.browser.mjs" | tee "$RUNNER_TEMP/out/abi.txt"

      - name: Write the provenance sidecar
        run: |
          set -euo pipefail
          PNPM_VER="$(pnpm --version)" node --input-type=module -e '
            import fs from "node:fs";
            const read = (p) => fs.readFileSync(p, "utf8");
            const kv = (p) => Object.fromEntries(read(p).trim().split("\n").map((l) => {
              const i = l.indexOf("=");
              return [l.slice(0, i), l.slice(i + 1)];
            }));
            const e = process.env, t = e.RUNNER_TEMP;
            const doc = {
              kind: "preview-engine-build",
              note: "evidence only - load-bearing once a human commits the tarball under packages/preview/vendor",
              upstreamRepo: e.UPSTREAM_REPO, upstreamBranch: e.UPSTREAM_BRANCH,
              upstreamCommit: e.UPSTREAM_COMMIT, upstreamPr: Number(e.UPSTREAM_PR),
              emscriptenImage: e.IMAGE_REF, emscriptenTagDigest: e.EMSDK_DIGEST,
              engineTag: e.QJS_TAG, engineAmalgamZipSha256: e.QJS_ZIP_SHA256,
              variant: e.VARIANT,
              packer: "pnpm " + e.PNPM_VER + " / node " + process.version,
              image: kv(t + "/emsdk-size.txt"),
              engine: kv(t + "/out/engine.txt"),
              abi: kv(t + "/out/abi.txt"),
              tarballSha256: read(t + "/out/SHA256SUMS.txt").trim().split(" ")[0],
              builtAt: new Date().toISOString(),
            };
            fs.writeFileSync(t + "/out/PREVIEW-BUILD.json", JSON.stringify(doc, null, 2) + "\n");
            console.log(read(t + "/out/PREVIEW-BUILD.json"));
          '

      - name: Record disk and time used
        run: |
          set -euo pipefail
          df -B1 / | tail -1 | tee "$RUNNER_TEMP/df-after.txt"
          {
            echo "| step | value |"
            echo '| --- | --- |'
            echo "| emsdk image size (docker inspect) | $(cut -d= -f2 "$RUNNER_TEMP/emsdk-size.txt") B |"
            echo "| make (one variant, 4 links) | $(cut -d= -f2 "$RUNNER_TEMP/make-time.txt") s |"
            echo "| disk before/after | $(cut -d' ' -f4 "$RUNNER_TEMP/df-before.txt") / $(cut -d' ' -f4 "$RUNNER_TEMP/df-after.txt") B |"
            echo "| tarball sha256 | $(awk '{print $1; exit}' "$RUNNER_TEMP/out/SHA256SUMS.txt") |"
          } >> "$GITHUB_STEP_SUMMARY"

      - name: Upload the artifact
        uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        with:
          name: preview-engine-0.18.0-${{ github.sha }}
          path: |
            ${{ runner.temp }}/out/*
            ${{ runner.temp }}/emsdk-size.txt
            ${{ runner.temp }}/emcc-version.txt
            ${{ runner.temp }}/make-time.txt
            ${{ runner.temp }}/df-before.txt
            ${{ runner.temp }}/df-after.txt
          if-no-files-found: error
          retention-days: 30
```

Notes on the shape, all deliberate:

* **One job, no matrix, no cache, no `needs`.** The job is a build of a specific commit; parallelism would mean
  building variants nobody imports.
* **`make` is called directly, not through `pnpm run build`.** The variant's `build` script is
  `npm run build:c && npm run build:ts` and `build:c` is a bare `make` — that inner make would use the Makefile's
  *tag* reference, silently losing the digest pin. The two halves are invoked separately for the same reason.
* **Docker stays upstream's own escape hatch.** `scripts/emcc.sh` mounts `$EMSDK_PROJECT_ROOT` and the cwd and
  runs as `-u $(id -u):$(id -g)` (uid 1001 `runner` on a hosted runner), so the toolchain never writes as root
  into the tree and the bind-mounted `emsdk-cache/5.0.1/` is disposable. No `--privileged`, no sockets, no
  network beyond `docker pull` and the registry/npmjs fetches of `pnpm install`.
* **The upload is the whole output.** Nothing commits, nothing is registered, no `GITHUB_TOKEN` is used for the
  upstream fetch (`git init` + anonymous `https://github.com/…`), and no `secrets.*` appears anywhere.
* **`pnpm pack`, where the brief said `npm pack`** — same job, one measured difference. The upstream tree is a pnpm
  workspace whose variant manifest declares `"@jitl/quickjs-ffi-types": "workspace:*"`; pnpm is what rewrites that
  to the exact `0.32.0` the registry artifact carries, and pnpm is what upstream publishes with. Measured: the two
  packers emit *different bytes* for identical content (§1), so the provenance sidecar names the packer and its
  version. `npm pack --ignore-scripts --pack-destination "$RUNNER_TEMP/out"` is a drop-in for that step if anyone
  prefers it — the sha256 in `SHA256SUMS.txt` will simply be a different one, and it must not be mixed.
* `name: preview-engine-0.18.0-${{ github.sha }}` ties the artifact to the workflow's own commit; `${{ }}` is
  legal in `with:` (rule 9 forbids it only inside `run:`).

## 3. Vendoring the artifact

### 3.1 Re-pack before committing

The uploaded tarball is named `jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz` and its `package.json` says
`0.32.0` (the PR branch carries no release version). Committing that byte-for-byte would put an artifact in our
tree that is indistinguishable by name from the upstream registry artifact while containing different code. So
the vendoring step (a small `scripts/build-preview-vendor.mjs`, parent doc §6 item 3/§7) **rewrites only the
version** and repacks:

* name stays `@jitl/quickjs-ng-wasmfile-release-sync` — `vm.ts:9` and `frame.ts:1` import it by name, so no source
  churn;
* version → `0.18.0.1` (engine version + vendoring revision; a 4-part semver can never collide with a registry
  `0.32.x`);
* `dependencies["@jitl/quickjs-ffi-types"]` **asserted** to be exactly `0.32.0` (§1.1), not rewritten;
* `dist/*.map` dropped (60 KB of the current 680 KB `dist/`; the maps point at upstream source paths we do not
  ship, and `LICENSE`, `README.md`, `package.json`, all four loaders, the `.wasm` and the `.d.ts` files stay);
* output path, in-tree, single file:
  `packages/preview/vendor/quickjs-emscripten/smush-jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1.tgz`.

Do **not** normalise inside CI: the bytes the build produced must be the bytes a reviewer hashes.

### 3.2 Dependency line and lockfile integrity (both measured, not guessed)

```jsonc
// packages/preview/package.json
"@jitl/quickjs-ng-wasmfile-release-sync": "file:vendor/quickjs-emscripten/smush-jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1.tgz",
```

Then `pnpm install` from the repo root (**never** `--frozen-lockfile` on this change; the lockfile is what is
being updated) and commit the one-importer diff. The resulting shape, reproduced verbatim from a local spike with
pnpm 12.23.0 against a synthetic tarball of the same name (lockfileVersion stays `'9.0'`):

```yaml
  packages/preview:
    dependencies:
      '@jitl/quickjs-ng-wasmfile-release-sync':
        specifier: file:jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1-smush.tgz
        version: file:jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1-smush.tgz

packages:

  '@jitl/quickjs-ng-wasmfile-release-sync@file:jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1-smush.tgz':
    resolution: {integrity: sha512-WyzPqclN6cj0dShuqrAiJa182UU9AFOsr8qqEt+ibDcpmsWhNTFaRaRE9hHd5UBdbfaEi7wuSxo//3obRfa1mQ==, tarball: file:jitl-quickjs-ng-wasmfile-release-sync-0.18.0.1-smush.tgz}
    version: 0.18.0.1-smush
```

Three properties follow, each checked in the spike:

1. `integrity` is `base64(sha512(<tarball bytes>))` — verified equal to `openssl`/`hashlib` output for the same
   file — so the lockfile pins the artifact's bytes with the same strength as a registry hash, and the
   `sha256sum` in the artifact's `SHA256SUMS.txt` is the human-facing half of the same fact.
2. The `version:` field in `importers:` is the specifier itself, so `lock.version === lock.specifier` holds for a
   `file:` dependency exactly as it does for a registry one — the existing R-01 cross-check
   (`scripts/check-engine-versions.mjs`, `found.preview.crossChecks`) keeps passing without special-casing.
3. Tampering with the tarball without re-locking fails the install:
   `ERR_PNPM_TARBALL_INTEGRITY … Integrity check failed. Wanted: sha512-WyzP… Actual: sha512-LlJ3…` (literal, from
   appending one byte to the tarball and re-running `pnpm install --frozen-lockfile`).

Install layout, for the record: `node_modules/.pnpm/@jitl+quickjs-ng-wasmfile-release-sync@file+vendor/…/node_modules/@jitl/quickjs-ng-wasmfile-release-sync/`, symlinked at both `node_modules/@jitl/…` and `packages/preview/node_modules/@jitl/…` — which is precisely where `readQuickjsWasmBinary()` looks. `internal/build/frozen.go` (M2-002/PKG-04) walks `node_modules` directories against the lockfile, so re-run whatever records that baseline after the dependency change, as parent §6 item 1 says.

### 3.3 The R-01 update

* `fixtures/engine-versions.json`: `"preview": "0.12.1"` → `"0.18.0"`, and rewrite `acceptedDrift` (the key must
  stay, ≥20 chars, or `parseFixture` fails): the drift becomes *native + preview on 0.18.0, wasm backend alone on
  0.10.1*, i.e. the sentence stops describing two WASM lagging surfaces and starts describing one.
* `docs/ENGINE-VERSIONS.md`: the preview row (self-built from PR #287, `v0.18.0` amalgam + `0001`/`0002` patches,
  provenance file path), and the "Bumping an engine" preview step becomes "bump the pin in
  `preview-engine-build.yml`, re-dispatch, commit the re-hashed tarball" — a workflow run, not an npm version bump.
* One real code change in `scripts/check-engine-versions.mjs`, needed for correctness rather than form: the
  peer-suffix normaliser in `parsePnpmLockDependency()` truncates at the first underscore, so a vendored tarball
  whose path contains `_` would silently be read as a truncated specifier. Skip the normalisation for `file:`
  specifiers, and add the provenance cross-check so the manifest cannot drift from the binary:

  ```js
  // parsePnpmLockDependency(), replacing the current last line:
  if (!/^file:/.test(out.version)) {
    // A peer-suffixed or aliased resolution looks like `1.2.3_peer@1` or `/name@1.2.3`; keep the plain version.
    out.version = out.version.split('_')[0].replace(/^\//, '');
  }
  return out;
  ```

  ```js
  // collect(), inside found.preview, appended to `crossChecks`. Illustrative: `binaryVersion` is what
  // engineVersionFromBinary() returned just above, `sha256OfTarball` hashes the file at dep.specifier.
  const provenancePath = 'packages/preview/vendor/quickjs-emscripten/PREVIEW-VENDOR.json';
  if (/^file:/.test(dep.specifier)) {
    let provenance = null;
    try { provenance = JSON.parse(text(provenancePath)); } catch (err) { provenance = { error: err.message }; }
    crossChecks.push({
      ok: Boolean(provenance) && provenance.engineVersion === binaryVersion &&
          provenance.tarballSha256 === sha256OfTarball,
      message: `preview runs a vendored tarball (${dep.specifier}) but ${provenancePath} does not ` +
        `agree with it (engine version and tarball sha256 must match the installed artifact)`,
    });
  }
  ```

  The versions compared are read-from-binary vs. recorded-in-manifest, so the check still contains no version
  literal of its own (§"R-01 reads each version back from its real source" comment at the top of the file).
* `scripts/check-engine-versions.test.mjs`: add one case to `LOCK` (the in-test lockfile fixture, lines 42-68) for
  a `file:` specifier + the matching `packages:` key, assert `parsePnpmLockDependency` returns them unmodified,
  and one `collect()`-level test that a `_`-bearing tarball name is not truncated. Existing assertions at
  `:134-148` are unaffected.
* `scripts/license-audit.mjs --markdown`/`--notice` regeneration, and the `PREVIEW-VENDOR.{json,sha256}` pair
  itself, stay in the parent doc's checklist (§6 items 3 and 6) — they are not this workflow's job.

### 3.4 If the version literal does not survive the link

`-DCONFIG_VERSION` is inert at 0.18 (§1.1), so if the first build's step 14 dies with
`no NUL-delimited version string found in the engine binary` (the shipped 0.12.1 wasm has the string, but neither
`c/interface.c` nor `dist/ffi.mjs` references `JS_GetVersion()`, so nothing *guarantees* it), then: the manifest
cross-check in §3.3 becomes the primary preview source and the binary read degrades to an optional cross-check
when `engineVersionFromBinary()` throws (message stays actionable: "run the build workflow and read the value from
the artifact"); and a preview vitest case should be added that observes the version through the running VM instead.
Do not paper over it by putting a version number in the script — that is the failure mode R-01 exists to prevent.
Record which way it went in `docs/STATUS.md` R-01.

## 4. What the workflow does *not* do

* It is not the trust anchor. It rebuilds from a fork commit and hashes the result; the gate that protects what
  actually ships is the commit of the tarball + `PREVIEW-VENDOR.sha256`, i.e. code review — same posture as
  `engines/quickjs/files.sha256` (parent §4, RR14-002). Consider a companion `verify` job on `pull_request`
  (parent §7) so the committed hash is checked on every preview PR; the rebuild job stays evidence.
* It does not publish, tag, comment, release, or write (P-18 rule 2: `contents: read`; `WRITE_ALLOWLIST` in
  `scripts/check-workflows.mjs` stays empty).
* It does not vendor, commit, or touch the lockfile: §3 is a human step, so the CI job's failure cannot alter a
  pinned artifact.

## 5. Risks

| # | Risk | Likelihood / impact | Mitigation, in this design |
|---|---|---|---|
| R-1 | **The fork commit disappears or is force-pushed** (author deletes the branch, or rebakes it against a moved `main`) | likely over months / low: the job fails, nothing wrong ships | fetch the branch but hard-assert `rev-parse FETCH_HEAD == UPSTREAM_COMMIT`; a mismatch fails before any build. If the branch dies, re-pin to `justjake` if it merges (parent §8), or to our own fork under the same review policy |
| R-2 | **Unreviewed-code execution** — a `workflow_dispatch` job runs arbitrary C and `postinstall`-adjacent scripts from a fork, on a runner that could hold secrets | by design / medium | no `pull_request`/`push` trigger, no `inputs` that could carry a ref or command, `permissions: contents: read`, no secret references at all, anonymous git+https fetch, `--ignore-scripts` on install, `timeout-minutes: 45`. `scripts/check-workflows.mjs` rules 1-11 cover the first three |
| R-3 | **emsdk tag drift** — the Makefile pins `emscripten/emsdk:5.0.1` by tag; Docker tags are mutable | low today (the tag's manifest digest is fixed since 2026-02-13 and 5.0.1 is 2 major versions behind the current 7.0.1, so re-publishing is implausible) / high if it happened | pull by `image:tag@sha256:…`, override `EMSDK_DOCKER_IMAGE` on the `make` command line, record both digests in the provenance file. `EMSDK_USE_DOCKER=1` prevents "the runner happens to have emcc" substituting a different compiler |
| R-4 | **Rebuild is not byte-reproducible**: emscripten embeds a `producers` section, `-flto` output can move, and **the packer changes the bytes** (measured: npm 12.2.3 → `54ee7c87…`, pnpm 12.23.0 → `c7afb2d0…` for identical file contents) | high / low | the committed sha256 in `PREVIEW-VENDOR.sha256` is the authority; this job only *records* the semantics it would compare (engine version literal, loader ABI set + hash, wasm bytes, packer), and the ±1 % / per-file comparison belongs to the companion verify job (parent §7). Pin the packer in the provenance file. Do not claim byte equality until it has actually been observed twice |
| R-5 | **14 GB of runner temp storage** vs. an 816 MB compressed / ~2 GB uncompressed image + `node_modules` + LTO intermediates; a second image on the same disk (Playwright/Go images are not in this job, so the pull is the only big one) | medium (a busy runner could fail the pull) / low | the job prints `df -B1` and `docker image inspect .Size` on every run; if it ever fails on disk, `docker system prune -f` before the pull is the one-line fix |
| R-6 | **Cache poisoning**: `scripts/emcc.sh` bind-mounts a host `emsdk-cache/5.0.1/` into the container's emscripten cache, so cached `.s`/bitcode archives *are* build inputs | n/a here / — | this workflow declares **no** cache step, so every run is cold and hermetic. If a cache is added for speed, key it on the image digest + `hashFiles('**/emcc.sh')` and treat a cache hit as "same run as before, unverified" |
| R-7 | **pnpm is fetched by version, not hash** (corepack honours `packageManager: pnpm@10.29.3`) | medium (same exposure as any package manager install) / low | it only ever runs upstream's build inside an ephemeral runner; the output is hashed and human-reviewed before it can ship. Alternative if that is not acceptable: `pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115 # v6.1.1` (already pinned 7× in this repo) with `package_json_file: upstream/package.json` |
| R-8 | **Upstream's own `prepack`/`prepare` churn** — packing without `--ignore-scripts` re-runs `git clean -fx dist build` + make, which would (a) double the link time and (b) wipe the digest-pinned build | certain if omitted / medium | `pnpm pack --ignore-scripts`; measured that both packers honour it |
| R-9 | **TS/JS layer mismatch** — a 0.18 build driven through `quickjs-emscripten-core@0.32.0`'s FFI | low / high | parent §3.5: `packages/quickjs-ffi-types/src/ffi.ts` is identical in the tag, in `main`, and in the PR branch, so the 68 `cwrap` names are the same set — and this workflow *prints* that set (`loader_ffi_symbols`, `loader_ffi_sha256`) so the first run proves it rather than trusting the diff-stat; the baseline to compare with is §1.1's last bullet (67 symbols / `d55c2a49…` for the artifact we ship today) |
| R-10 | **Licence/attribution drift** — vendored MIT + Unicode-3.0 texts must be visible to the audit | medium if forgotten / medium | the tarball keeps `LICENSE` (it is in the variant's `files[]`), the attestation step compares the vendored `LICENSE` against the one at the tag, and `verify.sh:127` fails on a stale `docs/THIRD-PARTY.md` (parent §4, §6 item 6) |
| R-11 | **`patch`/`unzip` availability on the runner image** | low / low | `unzip 6.0-28ubuntu4.1` is listed in the Ubuntu2404 image readme; the attestation step installs `patch` via `sudo -n apt-get install -y patch` if it is absent. If the attestation step is ever skipped, the *build* still works — but then the provenance claim is weaker and the doc must say so |
| R-12 | **The attestation step fails because `0001-bellard-module-detection.patch` does not apply to a 0.18 amalgam** (it predates the re-vendor) | medium on the first run / low | expected and informative: it means the committed amalgam is not "official zip + patches in sorted order", i.e. the author hand-resolved it. Then compare per-hunk, and record the true recipe in `PREVIEW-VENDOR.json` rather than weakening the check |
| R-13 | **The PR branch is one commit ahead of a `main` that froze on 2026-07-23**; nobody reviewed it, CI never ran on it (`check-runs: []`, `action_required`) | certain (it is the premise of option A) / — | this workflow is the review substitute: it emits `emcc --version`, the engine literal, the loader ABI hash and the tarball hash in one artifact, and `packages/preview/test/vm.test.ts` + `make e2e-preview` are the behavioural gate before commit |

## 6. Cost on a hosted ubuntu-24.04 runner

`exact` = read from an API today; `measure` = printed by the workflow above, to be copied into
`docs/STATUS.md` on the first run; `estimate` = inference from the sources named, and not a claim.

| Item | Value | Kind |
|---|---|---|
| emsdk `5.0.1` amd64 image, compressed | 816,517,067 B (778.7 MiB), 5 layers (`29.5 + 556.0 + 0.004 + 231.0 + 0.00009 MB`) | exact (registry manifest + hub API) |
| emsdk image, uncompressed on disk | ~1.9–2.5 GB | estimate: a 2–3× ratio is typical of LLVM-flavoured layers; the job prints the exact value via `docker image inspect -f '{{.Size}}'` |
| emsdk image, pull time | ~30-90 s | estimate: hosted runners pull at effectively 100-300 MB/s; nothing here depends on it |
| `git fetch --depth 1` of the PR head | ~10-25 MB (the tree holds 4 vendored amalgams + 26 variant packages) | estimate; the patched amalgam alone is 3,055,639 B |
| Attestation downloads (steps 3-5): amalgam zip + the tag's `LICENSE` | 571,908 B + ~1 KB | exact (`content-length`) |
| `pnpm install --frozen-lockfile --ignore-scripts` (upstream lockfile, 222,294 B) | ~0.3-0.6 GB in `node_modules`, 1-2 min | estimate: upstream's whole CI (install + all 26 variants + tests + lint) is **18m33s**, so install+codegen cannot be more than a few minutes of it |
| `build:codegen` (`prepareVariants.ts` + `@jitl/tsconfig`) | ~20-60 s, <20 MB | estimate |
| One variant, `make` (1 amalgam compile + 4 `-Oz -flto --closure 1` links) | **2-5 min**, <150 MB in `build/` | estimate, bracketed above by upstream's 18m33s for all 26 variants at pnpm-4-way parallelism (≈3 min of that matrix per variant) |
| `build:ts` (tsup) + `pnpm pack` | <30 s | estimate |
| Uploaded artifact | ~600 KB (registry 0.32.0 unpackedSize is 675,582 B / 23 files; we drop `dist/*.map` ≈60 KB) | estimate on exact baseline |
| Committed repo growth (after §3) | ~0.6-0.9 MB, one `.tgz` + 2 provenance files | estimate, parent §6 agrees |
| **Whole job** | **8-15 min wall**, peak extra disk **~2.5-3.2 GB** of the documented 14 GB temp storage → ~4× headroom, dominated by the image | estimate; `timeout-minutes: 45` |
| Cost per PR | 0 (dispatch-only) | exact (by construction) |
| Actions minutes class | Linux x64 standard, ~10 min/run | exact class, estimate minutes |

Two things to add to `docs/STATUS.md` after the first run: the measured `image_size_bytes` + `make_seconds` +
`df` delta (the table above's `estimate` rows replaced, not annotated), and the tarball `sha256` — which is the
line a reviewer re-computes before committing the artifact.

## 7. Commands to re-derive every pin in this doc

```bash
# PR head (note: the head repo is a fork, not justjake/)
gh api repos/justjake/quickjs-emscripten/pulls/287 \
  --jq '{repo: .head.repo.full_name, sha: .head.sha, ref: .head.ref, base: .base.sha, state, merged}'
gh api repos/justjake/quickjs-emscripten/compare/main...DilankaAsiri:quickjs-emscripten:quickjs-ng-v0.18.0 \
  --jq '{ahead: .ahead_by, behind: .behind_by, status}'          # 1 / 0 / ahead as of 2026-12-04

# Image digests, without pulling (manifest API only)
docker manifest inspect docker.io/emscripten/emsdk:5.0.1
curl -s "https://hub.docker.com/v2/repositories/emscripten/emsdk/tags/5.0.1" \
  | jq '{last_updated, images: [.images[] | {arch: .architecture, digest, size}]}'

# Engine release
curl -fsSI https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip >/dev/null
grep -E '^(tag|sha256)=' engines/quickjs/VERSION

# What the preview actually depends on, and where the engine bytes live
sed -n '18,23p' packages/preview/package.json
grep -n "quickjs" pnpm-lock.yaml | sed -n '1,8p'
node --input-type=module -e '
  import fs from "node:fs";
  import { engineVersionFromBinary } from "./scripts/check-engine-versions.mjs";
  console.log(engineVersionFromBinary(fs.readFileSync(
    "packages/preview/node_modules/@jitl/quickjs-ng-wasmfile-release-sync/dist/emscripten-module.wasm")));'
```

The §2 block is lintable without adding it to the repo: write it to `/tmp/preview-engine-build.yml` and run
`node scripts/check-workflows.mjs /tmp/preview-engine-build.yml` — it prints `check-workflows: ok` (§2).

## Sources

* `docs/research/preview-engine-upgrade.md` §3.1 (build system, emsdk 5.0.1 as the only known-good toolchain),
  §3.3-3.5 (why vendor; loader↔wasm inseparability; FFI compatibility), §4 (licences + trust model), §6 option A,
  §7 (two-job CI sketch this doc supersedes for the build job), §8 (what would change the analysis).
* `gh api repos/justjake/quickjs-emscripten/pulls/287` and the fork's tree at
  `0479295d1853367a226fc597dd644b41dcfc6dfd`: `packages/variant-quickjs-ng-wasmfile-release-sync/{Makefile,package.json,tsup.config.ts,src/}`,
  `scripts/emcc.sh`, `scripts/vendor-quickjs-ng.sh`, `scripts/prepareVariants.ts` (`DEFAULT_EMSCRIPTEN_VERSION = "5.0.1"`,
  `renderMakefile()`), `templates/Variant.mk`, `.github/workflows/main.yml`, `vendor/quickjs-ng-patches/0001-…`,
  `0002-emscripten-malloc-usable-size.patch`.
* `https://docs.github.com/en/actions/reference/runners/github-hosted-runners` (4 cores / 16 GB / 14 GB temp
  storage) and `https://raw.githubusercontent.com/actions/runner-images/main/images/ubuntu/Ubuntu2404-Readme.md`
  (Docker 28.0.4, unzip 6.0-28ubuntu4.1, Node 22.23.5 cached).
* `https://registry-1.docker.io/v2/emscripten/emsdk/manifests/5.0.1` (digest header `sha256:c89732ef…cc198`,
  amd64 `sha256:40a30b0e…374a51`), `https://hub.docker.com/v2/repositories/emscripten/emsdk/tags/5.0.1`,
  `https://registry.npmjs.org/@jitl%2Fquickjs-ng-wasmfile-release-sync/0.32.0`
  (`dist.unpackedSize: 675582`, `fileCount: 23`, `dist.integrity: sha512-XAX2jjZWWh3M…`).
* `gh api repos/justjake/quickjs-emscripten/actions/runs?event=push` → run `30045594648`, job
  `build (ubuntu-latest)`, 18m33s, and `…/actions/runs/30045594648/logs` → HTTP 410 (retention), which is why no
  step-level timing is quoted.
* Local measurements in this change: `docker manifest inspect`, the registry manifest+config blobs, layer-size
  summation, `sha512`/`sha256` of synthetic tarballs, the `file:`-tarball lockfile spike (pnpm 12.23.0),
  `pnpm pack`/`npm pack` lifecycle and byte-equality probes, `grep -c CONFIG_VERSION` on the vendored 0.18
  amalgam, and the NUL-delimited version scan of the installed 0.12.1 wasm. No build was run, no image was pulled,
  no repo file other than this one was touched.
