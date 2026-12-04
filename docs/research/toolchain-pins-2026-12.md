# Toolchain pins — where each one lives, and whether it is current (2026-12-04)

Research only. **Nothing was changed**: no `go.mod`, no `package.json`, no workflow, no gradle file was touched.
This page is pin-location + currency with citations. It deliberately overlaps
`docs/research/toolchain-currency-2026-12.md` (same audit day, different framing: that page is a security/currency
audit, this one is "where is it pinned and what is the exact gap") and points at the deep dives
(`docs/ENGINE-VERSIONS.md`, `docs/research/quickjs-ng.md`, `docs/research/qjs-wasm-upgrade.md`,
`docs/research/macos-runners-2026-12.md`, `docs/research/actions-pins.md`).

Everything below was resolved on **2026-12-04 (UTC)**.

How "latest stable" was determined:
`gh api repos/<owner>/<repo>/releases/latest` (dates from `.published_at`), the npm registry
(`https://registry.npmjs.org/<pkg>` `dist-tags.latest` + `time[version]`, via `pnpm view`), `https://go.dev/VERSION?m=text`,
`https://services.gradle.org/versions/current`, Google's Maven metadata
(`https://dl.google.com/dl/android/maven2/**/maven-metadata.xml`, stable = no `-alpha`/`-beta`/`-rc` suffix),
Maven Central metadata for third-party artifacts, `https://dl.google.com/android/repository/repository2-3.xml`
(`channel-0` = `stable` in that file's own `<channel>` table), `https://api.adoptium.net/v3/assets/latest/<n>/hotspot`,
`https://endoflife.date/api/nodejs.json`, `https://actions/runner-images` readmes on `main`, and the App Store
lookup API for Xcode. Where a number could not be verified, the row says so.

## 1. Main table (the pins this brief names)

| Component | Pinned (where in the repo) | Pinned value | Latest stable (date) | Gap | Breaking-change notes | Recommendation |
|---|---|---|---|---|---|---|
| Go language version | `go.mod:3` `go` directive; **no `toolchain` directive**; every Go job uses `actions/setup-go` with `go-version-file: go.mod` (`android.yml:16-18`, `linux-core.yml:40-42,165-167,211-213,306-308,365-367`, `security.yml:64-66,122-124`, `oci-integration.yml:19-21`, `apple-simulator.yml:115-117`) | 1.27.4 | go1.27.4 (2026-11-02) — <https://go.dev/VERSION?m=text> | none | n/a | **keep** |
| `actions/setup-go` | SHA-pinned in 5 workflows (`# v7.1.0`) | v7.1.0 | v7.1.0 (2026-11-17) — <https://github.com/actions/setup-go/releases/latest> | none | none | **keep** |
| Node runtime | **no `.nvmrc` / `.node-version` in the repo** (verified: none at any level outside `node_modules`). Pinned by `package.json:7` `engines.node: ">=26.0.0"` and CI `node-version: "26"` (`android.yml:50,103`, `linux-core.yml:47,172,218,272,372`, `security.yml:82,128`, `apple-simulator.yml:516`) via `actions/setup-node` | 26.x → setup-node resolves 26.14.0 | Node 26.14.0; 26 is the newest line, Active LTS since 2026-10-27, EOL 2029-04-30 — <https://endoflife.date/api/nodejs.json> | none on the patch line; 26 is the current major | n/a today. Gap is ergonomics, not version: there is no `.nvmrc`, so a local shell can use any Node ≥26 and only CI tells you | **keep** the version; *optional follow-up*: add `.nvmrc` (`26.14.0`) so local dev matches CI exactly |
| pnpm | `package.json:6` `packageManager` (`pnpm/action-setup` reads it — `linux-core.yml:38` comment) | 12.23.0 (released 2026-11-22) | 12.26.0 (2026-12-02) — <https://registry.npmjs.org/pnpm> `dist-tags.latest` | **3 patch releases behind** | Same v12 major. Only `pnpm-lock.yaml` (lockfileVersion resolution / metadata) is expected to move; no source changes | **bump in a follow-up** (one-line `packageManager` edit + `pnpm install` re-lock + `pnpm test`) |
| Kotlin | `clients/android/gradle/libs.versions.toml` `[versions] kotlin` (used by `kotlin-jvm`, `serialization`, `compose` plugin aliases) | 2.5.0 | v2.5.0 (2026-12-02) — <https://github.com/JetBrains/kotlin/releases/latest> (tags confirm nothing newer; previous stable 2.4.21) | none | n/a; a Kotlin bump would have to keep Compose-compiler plugin in step (same `kotlin` ref) | **keep** |
| Android Gradle Plugin | `libs.versions.toml` `[versions] agp` → `android-library` / `android-application` plugin aliases | 9.5.3 | 9.5.3 (stable; next is 9.6.0-alpha08) — <https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml> + <https://developer.android.com/build/releases/gradle-plugin> | none | AGP 9.5 caps at **API 37**, min/default Gradle **9.6.0**, min/default JDK **17**, default SDK Build-Tools 36.0.0, default NDK 28.2.13676358 (per the AGP 9.5 compatibility table). Our Gradle 9.9.3 / build-tools 37.0.0 / NDK r30 all satisfy it | **keep** |
| Gradle wrapper | `clients/android/gradle/wrapper/gradle-wrapper.properties:4` (`distributionUrl` + `distributionSha256Sum` pinned) | 9.9.3 | Gradle 9.9.3 (build `20261127140414`) — <https://services.gradle.org/versions/current> | none | none; wrapper checksum must be regenerated together with the URL | **keep** |
| CI JDK | `actions/setup-java` `distribution: temurin`, `java-version: '21'` (`android.yml:19-22` build job, `android.yml:78-80` emulator job); `clients/android/core/build.gradle.kts:2` `kotlin { jvmToolchain(21) }` | Temurin 21 → resolves jdk-21.0.13.1+2 | 21.0.13.1+2 (2026-11-18) — <https://api.adoptium.net/v3/assets/latest/21/hotspot> · <https://github.com/adoptium/temurin21-binaries/releases/latest> | none on the 21 line; **JDK 25 is the newer LTS** (25.0.5.1+2, 2026-11) and Temurin 26 exists (non-LTS) | AGP 9.5 works with JDK 17+; moving the CI JDK alone would desync from `jvmToolchain(21)` in `core`, so a bump means both files + a Gradle/Kotlin compatibility check. (The GitHub `xcode-27` image already ships JDK 11/17/21/**25 default**) | **keep 21** now; **evaluate 25 in a follow-up** as one change (setup-java + `jvmToolchain` + local `~/.local/share/smush-tools/jdk`) |
| Android compileSdk / targetSdk / minSdk | `clients/android/app/build.gradle.kts:4-6` (`compileSdk { version = release(37) { minorApiLevel = 1 } }`, `minSdk = 26`, `targetSdk = 37`), `clients/android/quickjs/build.gradle.kts:7-9` (same compileSdk, `buildToolsVersion = "37.0.0"`, `ndkVersion`); `app` `buildToolsVersion = "37.0.0"`; SDK packages installed in CI: `platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2` (`android.yml:25` and `:88`) | compileSdk 37.1, target 37, min 26, build-tools 37.0.0, NDK 30.0.16248370, CMake 4.1.2 | `platforms;android-37.2` on the **stable** channel (`channel-0`), build-tools 37.0.0 = newest stable, **NDK r31 = 31.0.16996043** — all read from <https://dl.google.com/android/repository/repository2-3.xml> | **compileSdk one minor behind (37.1 → 37.2)**; NDK one major behind (r30 → r31); CMake 4.1.2 not re-verified against upstream | Both are additive. A `minorApiLevel = 2` bump needs the `platforms;android-37.2` package added to both sdkmanager lines and AGP 9.5's API-37 cap respected; NDK r31 changes the native toolchain (our `quickjs` module builds C against it) so it needs a real NDK build, and r31's exact package path should be re-read from `repository2-3.xml` at bump time | **keep** compileSdk 37.1 (a minor-API bump is a build-contract change, not a routine pin bump); **bump in a follow-up**: `compileSdk` 37.2 + CI sdkmanager package, then NDK r31 separately with `assembleRelease` + instrumented tests |
| Android emulator API | `android.yml:95-98` `reactivecircus/android-emulator-runner` `api-level: 35`, `arch: x86_64` | API 35 | Newest *platform* package is android-37.2 (stable), but the runner's `api-level` needs a matching system image, which I could **not** verify from the CLI here (the `sys-img/**/repository*.xml` listings returned nothing for `system-images;android-3*`). AGP 9.5 already supports API 37 | **two API levels behind the compile target** (35 vs 37.1); note the job installs `platforms;android-37.1` yet tests on 35 | Bumping the image changes the runtime under instrumented tests (behaviour + timing), i.e. it can surface real failures rather than being a no-op | **keep 35** as the floor-of-device-coverage lane; *follow-up*: add an API-37 lane (or move this one) **after** confirming a x86_64 Google-APIs/AOSP image for the target exists, and keep our existing ATD/cold-boot workarounds (`docs/research/android-emulator-ci.md`) |
| Xcode | `.github/workflows/apple-simulator.yml:34` `sudo xcode-select -s /Applications/Xcode_26.6.app` (with `xcodebuild -version` printed right after, :35) | 26.6 | 26.6 = **newest and default** on the `macos-26` image (readme: macOS 26.6.1/26.7.2, installed 26.0.1…26.6, default 26.6, build 17F113) — <https://raw.githubusercontent.com/actions/runner-images/main/images/macos/macos-26-Readme.md>. **Newest stable Xcode overall = 27.2** (App Store lookup id 497799835, `currentVersionReleaseDate` 2026-10-30; Apple news shows Xcode 27.3 beta 2 on 2026-11-16) | one major behind upstream, **zero behind the image we run on** | Xcode 27 is not installable on `macos-26`; it comes only on the separate `xcode-27` / `xcode-27-xlarge` image (macOS 27.0.1, arm64 only, Xcode 27.0/27.1 default/27.2, **no 26.x SDKs/runtimes**, different simulator device list, JDK 25 default). Our `project.yml` deployment targets (iOS 17.0 / watchOS 10.0, `SWIFT_VERSION: 6.0`) are unaffected in principle, but the whole matrix moves | **keep** `macos-26` + Xcode 26.6. Trial `xcode-27` in a **follow-up branch** — already scoped in `docs/research/macos-runners-2026-12.md` |
| macOS runner image | `apple-simulator.yml:23` `runs-on: macos-26` | macos-26 (arm64) | `macos-26` **is** the newest GA macOS label and where `macos-latest` points — <https://github.com/actions/runner-images#available-images> | none for a "macOS image"; the newer *image family* is the `xcode-27` label (see row above) | see Xcode row | **keep** |
| XcodeGen | `apple-simulator.yml:43-57` — downloaded from `…/XcodeGen/releases/download/2.49.0/xcodegen.zip`, version echoed by `xcodegen --version` | 2.49.0 | 2.49.0 (2026-11-25) — <https://github.com/yonaskolb/XcodeGen/releases/latest> | none | none | **keep** |
| QuickJS-NG (native engine) | `engines/quickjs/VERSION` (`name`/`tag`/`url`/`sha256`/`license`), fetched + hash-checked by `scripts/fetch-quickjs.sh`; cross-checked by `scripts/check-engine-versions.mjs` against `fixtures/engine-versions.json` | v0.18.0 | v0.18.0 (2026-11-01) — <https://github.com/quickjs-ng/quickjs/releases/latest> (tags: nothing newer) | none | n/a | **keep**. The *convergence* problem is not this pin: preview is 0.12.1 and the server `wasm-js` backend is 0.10.1 (R-01 in `docs/STATUS.md`, see `docs/ENGINE-VERSIONS.md`) |
| wazero | `go.mod:25` `github.com/tetratelabs/wazero v1.11.0 // indirect` (pulled in by `github.com/fastschema/qjs v0.0.6`; used by `internal/backend/wasm`) | v1.11.0 | v1.12.0 (2026-05-29) — <https://github.com/tetratelabs/wazero/releases/latest> | **one minor behind, and not directly bumpable**: it is transitive and `fastschema/qjs` v0.0.6 (2025-10-28, its newest release) pins it | v1.12.0 is a runtime-behaviour change for our containment path (WASI fixes incl. `fd_prestat_get` overflow #2491, mandatory i32 masking #2488); no CVE claimed. Forcing `go get github.com/tetratelabs/wazero@v1.12.0` would put `go.mod` ahead of what qjs was built/tested against | **keep** — blocked upstream. Real fix is the vendored-engine plan in `docs/research/qjs-wasm-upgrade.md` (option A), which also moves the embedded engine 0.10.1 → 0.18.0 |
| `@jitl/quickjs-ng-wasmfile-release-sync` | `packages/preview/package.json` dependency `0.32.0` (with `quickjs-emscripten-core` `0.32.0`); resolved in `pnpm-lock.yaml`; engine version read out of the shipped wasm bytes by `scripts/check-engine-versions.mjs` | 0.32.0 | 0.32.0 (npm `latest` published 2026-02-16; matching upstream tag `v0.32.0`) — <https://registry.npmjs.org/@jitl/quickjs-ng-wasmfile-release-sync>, <https://github.com/justjake/quickjs-emscripten/tags> | none at package level — but the package **vendors QuickJS-NG 0.12.1**, six releases behind our native 0.18.0 | Package-level bump would be non-breaking; there simply is nothing newer. The known behavioural gaps vs native: no interrupt checks inside `Array.prototype` builtins (fixed upstream in 0.16.2 / PR #1674) and catchable OOM (uncatchable from 0.18.0 / PR #1810) — both documented in `docs/ENGINE-VERSIONS.md` | **keep**; tracked as R-01, not as a pin bump |
| React (+ reconciler, types) | `packages/react/package.json` (`peerDependencies.react 19.3.1`, `react-reconciler 0.34.0`, `@types/react 19.3.3`), `web/package.json` (react/react-dom 19.3.1, `@types/react-dom 19.3.0`), `examples/*/package.json` | react 19.3.1, react-dom 19.3.1, react-reconciler 0.34.0, @types/react 19.3.3, @types/react-dom 19.3.0 | react 19.3.1 (2026-10-14), react-reconciler 0.34.0, @types/react 19.3.3, @types/react-dom 19.3.0 — npm `latest` for each | none | n/a | **keep** |
| Vite | `packages/preview/package.json` devDep, `web/package.json` devDep (+ `@vitejs/plugin-react 6.3.1`) | 8.4.1 (plugin-react 6.3.1) | 8.4.1 (2026-12-02), plugin-react 6.3.1 (2026-12-02) — npm `latest` | none | none | **keep** |
| Vitest | root `package.json` devDep 5.1.2; also declared in `web/package.json`, package `test` scripts run `vitest run` | 5.1.2 | 5.1.2 (2026-11-25) — npm `latest` | none | none | **keep** |
| Playwright | `packages/preview/package.json` + `web/package.json` devDeps `@playwright/test 1.65.2`; browsers installed in CI (`linux-core.yml:57,246,379` `playwright install --with-deps chromium`) | 1.65.2 | 1.65.2 (2026-12-01) — npm `latest` · <https://github.com/microsoft/playwright/releases/latest> | none | Browser-build coupling: each Playwright bump changes the bundled Chromium revision, so CI must re-run `playwright install` (it does, uncached per job) | **keep** |
| TypeScript | root `package.json` devDep `typescript: 6.0.3` (also fixed verbatim in `AGENTS.md` project rules; every `build`/`typecheck` script is `tsc`) | 6.0.3 (published 2026-04-16) | **7.0.2** (2026-07-08) — <https://registry.npmjs.org/typescript> · <https://devblogs.microsoft.com/typescript/announcing-typescript-7-0/> | **one major behind** (7.1 is still beta, 2026-10-20) | Big one. TS 7 is the Go native port of the compiler/LS: ~10× faster, new codebase, changed CLI/config surface, and TS 6.0 was explicitly positioned as the last JS-based release — so 6.x is the maintenance line while 7.x is the future. Bumping touches every `tsc` invocation, `typescript-eslint` compat, `@types/*` pairing, and the generated SDK/dts fixtures | **bump in a follow-up**, as a coordinated change (repo rules currently *mandate* TS 6.0.3, so `AGENTS.md`/`docs/ARCHITECTURE.md` language must move with it). Until then this is the one "known, intentional" major-version gap |
| ESLint (+ typescript-eslint) | root `package.json` devDeps `eslint 10.16.0`, `typescript-eslint 8.74.0`; flat config `eslint.config.js`; `pnpm lint` = `eslint .` | 10.16.0 / 8.74.0 | 10.16.0 (2026-11-27) / 8.74.0 — npm `latest` | none | none — but note a TS 7 bump has to keep `typescript-eslint` on a TS-7-compatible line | **keep** |

## 2. Other pins found while grepping (not in the brief's list, same method)

| Component | Pinned (where) | Latest stable | Gap | Recommendation |
|---|---|---|---|---|
| Compose BOM | `libs.versions.toml` `compose-bom = "2026.11.01"` | 2026.12.00 (`.../androidx/compose/compose-bom/maven-metadata.xml`) | **one BOM behind** | bump in a follow-up (BOM bumps move transitive Compose versions; needs `assembleDebug` + the Compose UI tests) |
| `androidx.activity` | `libs.versions.toml` `activity = "1.13.0"` | 1.13.0 | none | keep |
| `kotlinx-serialization-json` | `libs.versions.toml` 1.13.0 (+ literal `1.13.0` in `app/build.gradle.kts:15`, `core/build.gradle.kts:4`) | 1.13.0 (Maven Central) | none; the *literal* duplicate coords in two `build.gradle.kts` files bypass the catalog — drift risk, not currency | keep versions; consider catalog refs in a follow-up |
| `okhttp` | `libs.versions.toml` `okhttp = "5.5.1"` | 5.5.1 (Maven Central) | none | keep |
| `tink` | `libs.versions.toml` `tink = "1.24.0"` | 1.24.0 (Maven Central) | none | keep |
| `androidx.test.ext:junit` / `androidx.test:runner` | `libs.versions.toml` 1.3.0 / 1.7.0 | not verified (no Maven Central metadata for androidx; Google-Maven artifact-level metadata for these paths was not resolved in this run) | unknown | keep; verify at next Android bump |
| GitHub Actions (all SHA-pinned with `# vX`) | `actions/checkout` v7.0.1 · `actions/setup-node` v7.2.0 · `actions/setup-java` v6.3.0 · `actions/setup-go` v7.1.0 · `actions/upload-artifact` v7.0.2 · `actions/download-artifact` v8.0.2 · `gradle/actions/setup-gradle` v6.4.1 · `pnpm/action-setup` v6.1.1 · `reactivecircus/android-emulator-runner` v2.38.0 | each equals `releases/latest`: v7.0.1 (2026-07-20), v7.2.0 (2026-12-02), v6.3.0 (2026-11-14), v7.1.0 (2026-11-17), v7.0.2 (2026-10-07), v8.0.2 (2026-10-07), v6.4.1 (2026-10-28), v6.1.1 (2026-11-03), v2.38.0 (2026-07-05) | none | keep (re-verify SHAs against tags with the `scripts`/`gh` recipe in `docs/research/actions-pins.md`) |
| Go module `github.com/fastschema/qjs` | `go.mod:7` v0.0.6 | v0.0.6 (2025-10-28) — <https://github.com/fastschema/qjs/releases/latest> | none at package level; **its embedded `qjs.wasm` is QuickJS-NG 0.10.1** (`internal/backend/wasm/engine.go:45` `enginePinnedVersion = "0.10.1"`, hash at :48) — unpatched engine | keep; handled by `qjs-wasm-upgrade.md` |
| Go module `github.com/evanw/esbuild` | `go.mod:7` v0.28.2 | v0.28.2 (2026-08-08) | none | keep |
| npm `esbuild` (preview devDep) / `tsx` / `json-schema-to-typescript` / `jsdom` / `@testing-library/*` / `@types/node` | `packages/preview/package.json` 0.28.2 · `tooling/package.json` tsx 4.23.15, jstt 16.0.0 · preview/web jsdom 31.0.1, RTL 16.3.3, RTL-dom 10.4.2 · root `@types/node` 26.6.11 | esbuild 0.28.2, tsx 4.23.15, json-schema-to-typescript 16.0.0, jsdom 31.0.1, @testing-library/react 16.3.3, @testing-library/dom 10.4.2, @types/node 26.6.11 — all = npm `latest` | none | keep |
| Apple deployment targets / Swift mode | `clients/apple/project.yml:5-8` (watchOS 10.0, iOS 17.0), `:10` `SWIFT_VERSION: "6.0"` | Xcode 26.6 ships the iOS/watchOS 26 SDKs; Swift 6.x mode is current | n/a (policy choice, not an upstream release gap) | keep |

## 3. Net result

* **Current (no action):** Go 1.27.4, Node 26 line, Kotlin 2.5.0, AGP 9.5.3, Gradle 9.9.3, Temurin 21 patch line,
  Xcode 26.6 (on macos-26), XcodeGen 2.49.0, QuickJS-NG native 0.18.0, `@jitl/…-sync` 0.32.0, build-tools 37.0.0,
  React/reconciler, Vite, Vitest, Playwright, ESLint, typescript-eslint, every SHA-pinned GitHub Action, and every
  npm/Go dependency in §2.
* **Real gaps, in priority order:**
  1. **TypeScript 6.0.3 → 7.0.2** (major; mandated by repo rules, so needs a rules+fixtures coordinated change; big
     speed win).
  2. **Android `compileSdk` 37.1 → 37.2** and **CI sdkmanager package** (minor API; low risk, needs the platform
     package added in `android.yml:25`/`:88`).
  3. **Emulator lane API 35 → 37** (better matches targetSdk 37; must confirm a system image first, and expect real
     test fallout rather than a free bump).
  4. **pnpm 12.23.0 → 12.26.0** (routine; lockfile churn only).
  5. **Compose BOM 2026.11.01 → 2026.12.00** (transitive Compose versions).
  6. **NDK r30.0.16248370 → r31 (31.0.16996043)** (native toolchain major; needs a real NDK build + instrumented run).
  7. **JDK 21 → 25 LTS** (CI + `jvmToolchain`; AGP 9.5 is fine with it, but it is a two-file change plus local
     tooling path `~/.local/share/smush-tools/jdk`).
  8. **Xcode 26.6 → 27.2 / `xcode-27` image** (only via a different runner image; already scoped elsewhere —
     `docs/research/macos-runners-2026-12.md`).
* **Deliberate, not fixable by bumping:** the three QuickJS-NG surfaces sit on 0.18.0 / 0.12.1 / 0.10.1
  (R-01). The two lagging ones are *inside* upstream artifacts that are themselves current-or-dead
  (`@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0 is the latest publish; `fastschema/qjs` 0.0.6 is its last
  release, 2025-10-28), and wazero 1.11.0 is qjs's transitive pin. Those need the vendoring plan, not a pin edit.

## 4. Commands used (reproducible)

```
grep -n "go \|toolchain" go.mod && grep -n "wazero\|fastschema/qjs\|evanw/esbuild" go.mod
grep -n "packageManager\|engines" package.json
grep -rn "node-version\|java-version\|setup-go\|api-level\|runs-on\|Xcode_\|xcodegen" .github/workflows/
grep -rn "compileSdk\|minorApiLevel\|targetSdk\|minSdk\|buildToolsVersion\|ndkVersion" clients/android/*/build.gradle.kts
cat clients/android/gradle/libs.versions.toml clients/android/gradle/wrapper/gradle-wrapper.properties
cat engines/quickjs/VERSION
gh api repos/<o>/<r>/releases/latest --jq '.tag_name+" "+.published_at'
curl -s "https://registry.npmjs.org/<pkg>" | jq '.["dist-tags"].latest'   # via pnpm view
curl -s "https://go.dev/VERSION?m=text"
curl -s https://services.gradle.org/versions/current
curl -s https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml
curl -s https://dl.google.com/dl/android/maven2/androidx/compose/compose-bom/maven-metadata.xml
curl -s https://dl.google.com/android/repository/repository2-3.xml   # platforms/ndk/build-tools + channel-0=stable
curl -s https://api.adoptium.net/v3/assets/latest/21/hotspot?os=linux&arch=x64&image_type=jdk
curl -s https://endoflife.date/api/nodejs.json
curl -s "https://itunes.apple.com/lookup?id=497799835"                # Xcode App Store version
curl -sL https://raw.githubusercontent.com/actions/runner-images/main/images/macos/macos-26-Readme.md
curl -sL https://raw.githubusercontent.com/actions/runner-images/main/images/macos/xcode-27-arm64-Readme.md
```
