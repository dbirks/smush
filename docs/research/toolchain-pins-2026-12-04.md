# Toolchain pins: currency check as of 2026-12-04

Read-only research. Every pin below was located in the tree, then checked against
the latest stable upstream release with `gh api repos/<o>/<r>/releases/latest`
(or the project's release/download feed where GitHub Releases is not authoritative:
Node → nodejs.org / endoflife, Go → go.dev/dl, modernc.org/sqlite → proxy.golang.org,
AGP → Google Maven `maven-metadata.xml`, Kotlin → Maven Central, Xcode → Apple/wikipedia,
emsdk → upstream git tags). No pin was changed; only this file is owned by the change.

Method note on "latest": the GitHub `releases/latest` endpoint excludes drafts but not
ASAP/rc builds, so for binaryen, wasi-sdk and emsdk I cross-checked the tag list to
distinguish a true stable from a pre-release.

## Legend
- **Status** — `current` = already the latest stable; `minor-behind` = patch/minor behind;
  `major-behind` = behind by a major line (needs migration work).

## Table

| Pin | Where pinned (file:line) | Ours | Latest stable (as of 2026-12-04) | URL / release date | Status | Upgrade needs |
|---|---|---|---|---|---|---|
| Go | `go.mod:3` (`go 1.27.4`; no `toolchain` directive). Workflows use `go-version-file: go.mod` via `actions/setup-go@…#v7.1.0` (e.g. `linux-core.yml:40,42`) | 1.27.4 | 1.27.4 | https://go.dev/dl/ (2026-11-10) | current | none |
| Node | `.nvmrc:1` = `26.14.0`; `package.json:7` `engines.node >=26.0.0`; CI `node-version: "26"` (`linux-core.yml:47`, `security.yml:82`). **CI exception:** `preview-engine-build.yml:61` deliberately uses `"22"` (emsdk 5.0.1 ships node 22.16; upstream validates on 22) | 26.14.0 | 26.14.0 | https://nodejs.org/dist/latest-v26.x/ (2026-11-30) | current | none. Node 26 is the current Active/LTS line; no stable Node 27 exists yet (only `v27.0.0-alpha`) |
| pnpm | `package.json:6` `packageManager: pnpm@12.26.0` (installed by `pnpm/action-setup@…#v6.1.1`) | 12.26.0 | 12.26.0 | https://github.com/pnpm/pnpm/releases/tag/v12.26.0 (2026-12-02) | current | none |
| TypeScript | `package.json:21` (devDep) | 6.0.3 | 7.0.2 (npm `latest` dist-tag) | https://github.com/microsoft/TypeScript/releases/tag/v7.0.2 (GH 2026-08-20; npm 2026-07-08) | major-behind | TS 7 is the native (Go) compiler line. Needs a full `typecheck`/`lint` pass; not a drop-in — no security advisory against 6.0.3 |
| Vitest | `package.json:23`; also `packages/preview`, `web/package.json` | 5.1.2 | 5.1.2 | https://github.com/vitest-dev/vitest/releases/tag/v5.1.2 (2026-11-25) | current | none |
| Playwright | `packages/preview/package.json:25`; `web/package.json` (devDep) `@playwright/test` | 1.65.2 | 1.65.2 | https://github.com/microsoft/playwright/releases/tag/v1.65.2 (2026-12-01) | current | none |
| esbuild (Go module) | `go.mod:7` (JS mirror in `packages/preview/package.json:27`) | v0.28.2 | v0.28.2 | https://github.com/evanw/esbuild/releases/tag/v0.28.2 (2026-08-08) | current | none |
| wazero | `go.mod:25` (indirect — pulled by `fastschema/qjs`) | v1.11.0 | v1.12.0 | https://github.com/tetratelabs/wazero/releases/tag/v1.12.0 (2026-05-29) | minor-behind | v1.12.0 fixes `fd_prestat_get` integer overflow on 32-bit hosts (wasm-js backend). Becomes a direct require once promoted; `go get` + re-run `internal/backend/wasm` tests |
| modernc.org/sqlite | `go.mod:16` | v1.64.0 | v1.64.0 | https://pkg.go.dev/modernc.org/sqlite (proxy `@latest`, tagged 2026-12-01) | current | none |
| cobra | `go.mod:14` | v1.10.2 | v1.10.2 | https://github.com/spf13/cobra/releases/tag/v1.10.2 (2025-12-04) | current | none |
| Kotlin | `clients/android/gradle/libs.versions.toml:3` (`kotlin = "2.5.0"`) | 2.5.0 | 2.5.0 | https://github.com/JetBrains/kotlin/releases/tag/v2.5.0 (2026-12-02) | current | none |
| AGP (Android Gradle Plugin) | `clients/android/gradle/libs.versions.toml:2` (`agp = "9.5.3"`) | 9.5.3 | 9.5.3 (9.6.0 only `-alpha0x` so far) | https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml | current | none |
| Gradle wrapper | `clients/android/gradle/wrapper/gradle-wrapper.properties:4` (`gradle-9.9.3-bin.zip`, sha256 pinned :11) | 9.9.3 | 9.9.3 | https://github.com/gradle/gradle/releases/tag/v9.9.3 (2026-11-27) | current | none |
| compileSdk / targetSdk | `clients/android/app/build.gradle.kts:4` `compileSdk { version = release(37) { minorApiLevel = 1 } }`, `:6` `targetSdk = 37`; `clients/android/quickjs/build.gradle.kts:7` | API 37 (37.1) / target 37 | API 37 stable (Android 17); latest platform QPR `android-37.2`; API 38 still `-beta1` | https://endoflife.date/api/android.json — API 37 released 2026-06-16 | current (target); `minor-behind` on compileSdk QPR | target 37 is already the highest stable. Could bump compileSdk QPR 37.1→37.2 (install `platforms;android-37.2` in `android.yml:34`); API 38 is beta, not ready |
| JDK | `actions/setup-java@…#v6.3.0` `java-version: '21'` (`android.yml:28,31,96,99`); `clients/android/core/build.gradle.kts:2` `jvmToolchain(21)`; `libs.versions.toml` unaffected | Temurin 21 | LTS 25 (most recent LTS; 21 still supported) | https://api.adoptium.net/v3/info/available_releases (`most_recent_lts: 25`) | major-behind (LTS line) | Build-time only (Android host toolchain). AGP 9.x runs on 21; moving to 25 = update `java-version` + `jvmToolchain` and re-run Gradle gate. Temurin 21 remains on a security-support cadence, so this is not urgent |
| Xcode | `.github/actions/apple-setup/action.yml:23` `xcode-select -s /Applications/Xcode_26.6.app` (also :7,13,23 comments) | 26.6 | 27.2 (27B52); Xcode 27.0 GA 2026-09-14 | https://en.wikipedia.org/wiki/Xcode (infobox) | major-behind | Xcode 27 requires a macOS 27 ("Golden Gate") runner; CI labels are `macos-26` (`apple-simulator.yml:523`, `apple-core-macos.yml:56`). Blocked until GitHub ships `macos-27` images with the pinned app; then change the `xcode-select` path. High blast radius (simulator SDK, Swift) |
| XcodeGen | `.github/actions/apple-setup/action.yml:47` (URL `…/download/2.49.0/xcodegen.zip`, sha256 pinned :41; :8,13,33 comments) | 2.49.0 | 2.49.0 | https://github.com/yonaskolb/XcodeGen/releases/tag/2.49.0 (2026-11-25) | current | none |
| wasi-sdk | `third_party/qjs-wasm/build.sh:15` (`wasi_sha`), `:18` (download URL `…/wasi-sdk-29/wasi-sdk-29.0-x86_64-linux.tar.gz`) | 29 | 34 | https://github.com/WebAssembly/wasi-sdk/releases/tag/wasi-sdk-34 (2026-08-25) | major-behind (5 lines: 30,31,32,33,34) | Ships newer LLVM/wasi-libc/compiler-rt → potential libc security fixes. **Breaking:** wasi-sdk-34 removed the legacy `wasm32-wasi`/`wasm32-wasi-threads` targets (PR #637). Upgrade = change tag+file+`wasi_sha` in lockstep (RELEASE-CHECKLIST:1103 warns URL/digest must move together), rebuild `qjs.wasm`, re-verify SHA + export ABI, and refresh `scripts/license-audit.mjs`/`NOTICE`/`docs/THIRD-PARTY.md` wasi-libc+compiler-rt notices |
| binaryen | `third_party/qjs-wasm/build.sh:16` (`binaryen_sha`), `:20` (download URL `…/version_133/…`) | 133 | 133 (GA with release notes). `version_134.a` (ASAP) published 2026-12-03 and a bare `version_134` tag exists, but 134 has no stable release yet | https://github.com/WebAssembly/binaryen/releases/tag/version_133 (2026-09-21) | current | none for the GA line. `wasm-opt -O3` output is embedded in the vendored `qjs.wasm`; do not move to a 134 ASAP build without a rebuild+re-pin |
| emsdk | `.github/workflows/preview-engine-build.yml:28` (`EMSDK_TAG: "5.0.1"`), `:29` (`EMSDK_DIGEST` docker sha256), `:27` image; provenance in `packages/preview/vendor/quickjs-emscripten/PREVIEW-BUILD.json:7` | 5.0.1 | 7.0.2 | https://github.com/emscripten-core/emsdk/tags (7.0.2 tag 2026-12-04; 6.x 2026-06/07) | major-behind (2 lines: 6, 7) | Preview wasm is self-built from quickjs-emscripten PR #287 head `0479295`; upgrading emsdk = update `EMSDK_TAG`+`EMSDK_DIGEST`, rebuild the vendored tarball, re-verify the wasm SHA-256, 67-symbol FFI, and pnpm integrity in `packages/preview` |
| gitleaks | `.github/workflows/security.yml:31` (`GITLEAKS_VERSION: v8.30.1`), `:32` (`GITLEAKS_SHA256`); `scripts/secret-scan.sh` invokes `gitleaks` from PATH (version comes from the CI install step) | v8.30.1 | v8.30.1 | https://github.com/gitleaks/gitleaks/releases/tag/v8.30.1 (2026-03-21) | current | none |
| actionlint | **Not pinned anywhere in build/CI.** `scripts/verify.sh:136` runs the repo's own `node scripts/check-workflows.mjs`, not actionlint; no `uses:`/install step exists. Last cited version: `docs/reviews/rereview-31.md:333` (`…actionlint@v1.7.12`) | (none; last cited v1.7.12) | v1.7.12 | https://github.com/rhysd/actionlint/releases/tag/v1.7.12 (2026-03-30) | current (as cited) | No pin to bump. Recommendation (already raised in `docs/research/actions-audit-2026-12.md`): add a SHA-256-pinned actionlint to the Linux gate so the "actionlint clean" claim in reviews is CI-enforced; latest is still v1.7.12 |

## Recommended upgrades (ranked by risk/benefit; security fixes first)

**No pinned tool is behind a known security advisory right now.** The Go/JS/Android/npm
pins and `gitleaks` are all current. So the list is ordered by (security relevance of the
toolchain line) then (effort). None is a drop-in-and-forget change.

1. **wasi-sdk 29 → 34** (highest security value, moderate effort). wasi-sdk tracks LLVM +
   wasi-libc + compiler-rt, all statically linked into the server `qjs.wasm`; five stable
   lines have shipped since 29, the likeliest source of libc/RT security fixes in this set.
   Caveat: wasi-sdk-34 dropped the legacy `wasm32-wasi` target — confirm the build still
   uses the `wasm32-wasip1` path, move tag+URL+digest in lockstep, rebuild, re-verify the
   embedded SHA-256 and the 99-export ABI, and refresh the wasi-libc/compiler-rt notices in
   `scripts/license-audit.mjs`, `NOTICE`, `docs/THIRD-PARTY.md`.
2. **emsdk 5.0.1 → 7.0.2** (security + currency of the browser-preview toolchain). Same
   rebuild-and-re-pin discipline as wasi-sdk, but scoped to the preview tarball
   (`packages/preview/vendor/quickjs-emscripten/`, integrity in `pnpm-lock.yaml`). Two major
   lines; expect emscripten ABI/loader churn — rebuild, re-verify wasm SHA + 67-symbol FFI.
3. **wazero v1.11.0 → v1.12.0** (low effort, small real security fix). v1.12.0 fixes an
   `fd_prestat_get` integer overflow on 32-bit hosts. Today it is only an indirect dep, so
   the fix has no effect until it is promoted; when promoted, `go get` + re-run the
   `internal/backend/wasm` gate.
4. **JDK 21 → 25 (Temurin LTS)** (build-time security posture, medium effort). Not urgent:
   Temurin 21 is still on a security cadence and AGP 9.x runs on it. When convenient, bump
   `java-version` in `android.yml` + `jvmToolchain(25)` and re-run the Gradle + emulator gates.
5. **TypeScript 6.0.3 → 7.0.2** (ecosystem currency, no security driver). TS 7 is a major
   line (native compiler); schedule it with a dedicated typecheck/lint pass, not as a drive-by.
6. **Xcode 26.6 → 27.2** (blocked, do not action now). Requires a `macos-27` hosted runner,
   which GitHub has not shipped for our lanes. Revisit when such images exist; then change
   only the `xcode-select` path in `apple-setup`.
7. **Add an actionlint pin to CI** (process gap, not a version bump). actionlint is used to
   justify "clean" claims in reviews but is neither pinned nor run by the verify gate. Latest
   upstream is still v1.7.12 (matches the version cited in reviews).
8. **Optional QPR nudge**: Android compileSdk 37.1 → 37.2 (install `platforms;android-37.2`
   in `android.yml`). targetSdk 37 is already the highest stable; API 38 is beta — leave it.

Everything else in the table is already at its latest stable release.
