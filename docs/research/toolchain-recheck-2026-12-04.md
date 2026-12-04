# Toolchain recheck — are the pins still current as of 2026-12-04? (research only)

Read-only survey. **No pin was touched**: `go.mod`, `go.sum`, `package.json`, `pnpm-lock.yaml`, `.nvmrc`,
`clients/android/gradle/**`, `engines/quickjs/VERSION`, `packages/preview/package.json` and every
`.github/workflows/*.yml` are byte-identical to the state I found them in (`git status --porcelain` at the end of
this run lists only unrelated files owned by other workers plus this doc).

Every "latest" value below was resolved live from this machine on **2026-12-04 (UTC)** — `date -u` =
`Fri Dec 4 17:04:32 UTC 2026` — against the sources cited in the row, not copied from a sibling doc.

**Brief deviation (one item does not exist).** The brief names `docs/research/toolchain.md`; there is no such file.
The toolchain contract lives in **`docs/ARCHITECTURE.md` §1 "Toolchain (pinned)"**, the engine pins in
**`docs/ENGINE-VERSIONS.md`** (machine-readable copy: `fixtures/engine-versions.json`, gate:
`node scripts/check-engine-versions.mjs`), and the prior surveys are
`docs/research/toolchain-2026-12-04.md`, `toolchain-currency-2026-12.md`, `toolchain-pins-2026-12.md`,
`quickjs-ng.md`, `qjs-wasm-upgrade.md`, `wazero-1-12.md`, `compose-bom-2026-12.md`,
`macos-runner-xcode-2026-12.md`, `action-pins-2026-12-04.md`. I compared §1 and those files against the actual
pins *and* against upstream, and record the result of that comparison here (§5).

**Headline: 13 of the 15 rows are exactly on current stable; the only real security gap is the two lagging
QuickJS-NG engine builds (R-01), plus one CI-platform major (Xcode 27) that our `macos-26` runner cannot carry.**

## 1. Main table — pins in the brief

"Security-relevant" = does the gap expose a published advisory / security release we do not have, not "is the
project active". Coarse ecosystem advisories (OSV version-scoped queries, GitHub security-advisories endpoints,
`govulncheck`) are summarised in §3.

| Tool | Pinned (where) | Latest stable (date, source) | Security-relevant? | Recommendation |
|---|---|---|---|---|
| Go language line | `go 1.27.4` (`go.mod:3`); **no `toolchain` directive**; CI resolves via `go-version-file: go.mod` | **`go1.27.4`** (2026-11-02 build stamp) — <https://go.dev/VERSION?m=text>; `https://go.dev/dl/?mode=json&include=all` (371 entries) leads `go1.27.4, go1.27.3, go1.27.2, go1.27.1, go1.27.0`; 1.26 line tops at 1.26.11; **no 1.28 release or RC present** | **No gap** — 1.27.4 *is* the security release of the line and nothing newer exists | **keep**. Local `go version` = `go1.27.4-X:nodwarf5`, i.e. CI == dev box |
| Node (dev/build only) | `.nvmrc` = `26.14.0`; `package.json:7` `engines.node: ">=26.0.0"`; CI `node-version: '26'` (android.yml:67,122; linux-core.yml:47…; security.yml:82,128; apple-simulator.yml:607) | **26.14.0 (2026-11-30, LTS 'Lithium')** — <https://nodejs.org/dist/index.json> (first non-prerelease entry; 27.x is `v27.0.0-alpha.0.2.0` only) | **Yes, but only via the `engines` floor.** 26.14.0 == `.nvmrc` == latest. The security release of the line is **26.13.1 (2026-11-11)** with 18 CVEs (CVE-2026-123863..123877, CVE-2026-126051 High; 26.14.0 itself has no `Security` section) — <https://raw.githubusercontent.com/nodejs/node/main/doc/changelogs/CHANGELOG_V26.md>. `>=26.0.0` still *admits* 26.0.0…26.13.0 | **keep `.nvmrc`**; the cheap hardening is to tighten `engines.node` to `">=26.13.1"` (or `">=26.14.0"`) so a non-nvm shell cannot satisfy the manifest on a pre-security build. Note this box is on **26.13.1**, one patch below `.nvmrc` |
| pnpm | `packageManager: "pnpm@12.26.0"` (`package.json:6`) | **12.26.0** — `https://registry.npmjs.org/pnpm` `dist-tags.latest = 12.26.0` (only `next-12 = 12.27.0` is newer, a prerelease tag) | **No** — OSV `npm/pnpm@12.26.0` = 0 records; the critical `GHSA-jg5c-8mvg-5wph` (global-virtual-store escape) tops out at `<12.10.0` | **keep**; local `pnpm --version` = 12.26.0 matches |
| Gradle wrapper | `gradle-9.9.3-bin.zip` + `distributionSha256Sum=4f2135b7…1e4b` (`clients/android/gradle/wrapper/gradle-wrapper.properties:4,11`) | **9.9.3 (buildTime 2026-11-27)** — <https://services.gradle.org/versions/current>; committed `distributionSha256Sum` **equals** the published `checksum` field; `…/versions/all` stable tail: 9.9.3, 9.9.2, 9.9.1, 9.9.0, 8.14.8 | **No gap — and it is the floor.** `repos/gradle/gradle/security-advisories` (28 records, none published after 2026-11-19): critical `GHSA-3cfg-jpcr-gfp3` (version-catalog accessors, `>= 9.0.0, <= 9.9.0`) and four highs `GHSA-99wf-vhq9-wm2x`, `GHSA-7f7r-77ff-fr6f`, `GHSA-4mf6-7pm2-6wm8`, `GHSA-35pj-rg5r-8rpv` (`>= 9.0.0, <= 9.9.1`). 9.9.3 is above every published bound | **keep 9.9.3; never downgrade.** Treat the wrapper file as security config (URL + sha256 move together). Our layout (a `libs.versions.toml` catalog) is exactly the `GHSA-3cfg-jpcr-gfp3` attack surface, so a stray `./gradlew wrapper --gradle-version 9.9.0` would be a real exposure, not a cosmetic one |
| Android Gradle Plugin | `agp = "9.5.3"` (`clients/android/gradle/libs.versions.toml:2`) | **9.5.3** — newest non-alpha/rc in `https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml` (`lastUpdated 20261203145729`); stable tail 9.5.0 → 9.5.3, then only `9.6.0-alpha01..08` | **No** — OSV Maven `com.android.tools.build:gradle@9.5.3` = 0 records; GitHub advisories for the coordinate = 0 | **keep**. AGP 9.5's floors (Gradle ≥9.6, JDK ≥17) are met by 9.9.3 / JDK 21 |
| Kotlin (Gradle plugin = Compose compiler ref) | `kotlin = "2.5.0"` (`libs.versions.toml:3`) | **2.5.0 (2026-12-02)** — <https://api.github.com/repos/JetBrains/kotlin/releases/latest>; `kotlin-gradle-plugin/maven-metadata.xml` stable tail 2.4.10, 2.4.20, 2.4.21, **2.5.0** (`lastUpdated 20261202085914`) | **No** — `repos/JetBrains/kotlin/security-advisories` = 0; OSV `kotlin-stdlib@2.5.0` = 0 | **keep** — the pin is 2 days old; nothing to do |
| Compose BOM | `compose-bom = "2026.12.00"` (`libs.versions.toml:4`) | **2026.12.00** — newest in `compose-bom/maven-metadata.xml` (previous 2026.11.01, 2026.09.00) | **No** (OSV none for the BOM coordinate) | **keep**; closes the "BOM one behind" item in `docs/research/toolchain-currency-2026-12.md` |
| Xcode (CI) | `runs-on: macos-26` + `sudo xcode-select -s /Applications/Xcode_26.6.app` (`.github/workflows/apple-simulator.yml:30,41`) | **On that image, 26.6 is the newest thing there**: `images/macos/macos-26-arm64-Readme.md` (image `20261130.0538.1`, macOS 26.7.2) lists 26.6 **(default)**, 26.5, 26.4.1, 26.3, 26.2, 26.1.1, 26.0.1. **Newer major exists:** Xcode **27.1 (default) / 27.2** on the separate GA image — <https://raw.githubusercontent.com/actions/runner-images/main/images/macos/xcode-27-arm64-Readme.md> (macOS 27.0.1), <https://github.com/actions/runner-images/issues/15397>, <https://github.blog/changelog/2026-10-15-xcode-27-runner-image-generally-available/> | **Yes.** Apple publishes security content for Xcode as its own product: **Xcode 27.2 (released 2026-10-29)** fixes CVE-2026-112605 (arbitrary file read via symlink handling), CVE-2026-112602 (sensitive data access), CVE-2026-112603 (**root privilege escalation**) — <https://support.apple.com/en-us/149589>; the 26 series has **no** Xcode security document newer than 26.4 — <https://support.apple.com/en-us/100100> | **keep for today** (Xcode 26.6 is the newest binary `macos-26` offers, so the workflow is not mis-pinned), but **plan the move to `runs-on: xcode-27` + `Xcode_27.2.app`** as a project task: it is a major migration (iOS/watchOS/tvOS 27 SDKs and simulator runtimes, new device names, macOS 27 base image, and the Oct-2026 announcement that the default OpenSSL on macOS 26/Xcode 27 images moves 3 → 4, <https://github.com/actions/runner-images/issues/14856>). Do **not** just change the `xcode-select` path — `/Applications/Xcode_27.*.app` does not exist on `macos-26` |
| XcodeGen (CI installer) | `2.49.0` + sha256 (`apple-simulator.yml:50,62`) | **2.49.0 (2026-11-25)** — <https://api.github.com/repos/yonaskolb/XcodeGen/releases/latest> | No | **keep** |
| QuickJS-NG — native (Apple shim / Android NDK) | `tag=v0.18.0` + amalgamation sha256 (`engines/quickjs/VERSION`) | **v0.18.0 (2026-11-01)** — <https://api.github.com/repos/quickjs-ng/quickjs/releases/latest>; tags list shows 0.18.0 as newest (…0.16.0, 0.16.1, 0.16.2, 0.17.0, 0.18.0) | **No** — 0.18.0 is outside every published range: critical `GHSA-m53g-qx47-3h38` `<0.14.1`, high `GHSA-r6vf-p8wr-4vg9` `< 0.14.0`, high `GHSA-52gx-967m-hxp3` `<= 0.15.1`, medium `GHSA-3jf7-4qfx-xc2h` `< 0.16.0`, lows `GHSA-crgj-9jv8-xfhq`/`GHSA-v647-xff9-jxf7` `< 0.16.0` — <https://api.github.com/repos/quickjs-ng/quickjs/security-advisories> (10 records, newest published 2026-07-31) | **keep — already current.** No new advisory has appeared since the 2026-12 survey |
| QuickJS-NG — browser preview engine | `@jitl/quickjs-ng-wasmfile-release-sync` + `quickjs-emscripten-core` `0.32.0` (`packages/preview/package.json:21-22`) → **engine 0.12.1** (read out of the shipped wasm by `node scripts/check-engine-versions.mjs`) | npm latest for both packages is **0.32.0** (so the *package* pin is current); the engine inside is **0.12.1 (2026-02-12)**, 7 upstream releases behind, and upstream's bump PR is still **open**: <https://github.com/justjake/quickjs-emscripten/pull/287> ("Update QuickJS-NG to v0.18.0", state open, last updated 2026-11-24) | **Yes — this is the sharpest finding.** 0.12.1 sits inside the **critical** `GHSA-m53g-qx47-3h38` (`<0.14.1`), high `GHSA-r6vf-p8wr-4vg9`, high `GHSA-52gx-967m-hxp3`, medium `GHSA-3jf7-4qfx-xc2h` and both low UAFs. Guests are untrusted input on this surface (`docs/THREAT-MODEL.md`) | **keep the pin** (it *is* upstream latest; the lag is not ours to fix by bumping npm versions) and **keep R-01 open with the security framing**. Practical options, in order: (a) vendor a self-built Emscripten 0.18.x module into `packages/preview` and drop the dist dependency, (b) wait on quickjs-emscripten #287. Re-check the PR at each preview bump |
| QuickJS-NG — server `wasm-js` backend | `github.com/fastschema/qjs v0.0.6` (`go.mod:9`) + `enginePinnedVersion` in `internal/backend/wasm/engine.go` → **engine 0.10.1** | Module latest is still **v0.0.6** (`https://proxy.golang.org/github.com/fastschema/qjs/@latest`, `Time 2025-10-28T11:59:09Z`); repo's newest tag set is v0.0.2…v0.0.6 and the newest commit on the default branch is dated 2025-10-28 — the binding is **stale**, so no bump can raise the engine | **Yes** — 0.10.1 is inside every range listed above (critical `GHSA-m53g-qx47-3h38` through medium `GHSA-3jf7-4qfx-xc2h`) | **keep the module pin**; the only real fix is the self-built `qjs.wasm` plan already written up in `docs/research/qjs-wasm-upgrade.md`. Given the binding has been dead for 13 months, upgrade-by-fork should be scheduled, not deferred again |
| wazero (backend sandbox) | `v1.11.0 // indirect` (`go.mod:25`), pulled only by `fastschema/qjs` | **v1.12.0 (2026-05-29)** — <https://api.github.com/repos/wazero/wazero/releases/latest> (repo moved from `tetratelabs/`; the `tetratelabs/wazero` GitHub releases endpoint returns no release, only the Go proxy resolves it). Tags: v1.12.0, v1.11.0, v1.10.1… — **no 1.12.1** | **No** — `repos/wazero/wazero/security-advisories` = 0, OSV `github.com/tetratelabs/wazero@v1.11.0` = 0. Note `main` is now **29 commits** past v1.12.0 (`pushed_at 2026-11-30`) and includes hardening we do not have (`decoder: validate declared vector size before allocation`, `wazevo: load the full 64-bit memory length`) plus the merged-but-unreleased type-ID fix `236c2458` (PR #2511, merged 2026-08-16) | **keep v1.11.0.** v1.12.0 is a *functional* regression against `fastschema/qjs` (measured in `docs/research/wazero-1-12.md`; `docs/ARCHITECTURE.md` §1 records the same blocker). Gate on the first tag containing `236c2458`, i.e. a future v1.12.1/v1.13.0 — **nothing to buy today** |
| `fastschema/qjs` (the qjs binding) | `v0.0.6` (`go.mod:9`) | **v0.0.6** (`proxy.golang.org/.../@latest`) | Indirectly yes (carries engine 0.10.1); no advisory against the binding itself | **keep**; see the row above |
| TypeScript | `typescript: "6.0.3"` (root `package.json` devDependency) | **npm `latest` is now 7.0.2**; newest **6.x** is 6.0.3 (6.x published: 6.0.2, 6.0.3) — <https://registry.npmjs.org/typescript> | **No.** The documented blocker in `docs/ARCHITECTURE.md` §1 ("7.x not yet supported by typescript-eslint") **still holds and is verified**: `typescript-eslint@8.74.0` (latest, 2026-11-23) declares peer `typescript: ">=4.8.4 <6.1.0"` — <https://registry.npmjs.org/typescript-eslint/8.74.0> | **keep 6.0.3** — it is the newest release TS 7 does not displace *and* the newest in the supported range. Re-check when typescript-eslint publishes a `typescript` peer of `>=7` |

## 2. Other repo-pinned build tooling (same question, wider net)

| Tool | Pinned | Latest (source) | Security | Recommendation |
|---|---|---|---|---|
| Vite / Vitest / Playwright / React / react-reconciler | 8.4.1 / 5.1.2 / 1.65.2 / 19.3.1 / 0.34.0 | `registry.npmjs.org/<p>` latest: **8.4.1**, **5.1.2**, **1.65.2** (only 1.66.0-alpha-* newer), **19.3.1**, **0.34.0** | no (OSV 0 records each) | keep |
| eslint / typescript-eslint / @types/node | 10.16.0 / 8.74.0 / 26.6.11 | **10.16.0** / **8.74.0** / **26.6.11** | no | keep |
| esbuild (Go API `v0.28.2`; npm `0.28.2` in `packages/preview`) | v0.28.2 | `proxy.golang.org/github.com/evanw/esbuild/@latest` = **v0.28.2**; npm = **0.28.2** | no (OSV 0) | keep — Go and npm copies agree today |
| `modernc.org/sqlite` | v1.64.0 | **v1.64.0 (2026-12-01)** `proxy.golang.org/modernc.org/sqlite/@latest` | no | keep |
| `golang.org/x/crypto` | v0.59.0 | **v0.59.0** (2026-11-11 tag) | no — the `GHSA-5cgq-3rg8-m6cv`/GO-2026-5021 fix landed in 0.52.0, we are above it | keep |
| `cobra` v1.10.2, `go-jose/v4` v4.1.9, `jcs` v1.0.2, `jsonschema/v6` v6.0.3, `toml` v1.6.0, `uuid` v1.6.0, `go-isatty` v0.0.24 | as in `go.mod` require block | each `@latest` on `proxy.golang.org` equals the pin | no (OSV 0 each) | keep |
| Indirect Go mods | `x/sys v0.50.0`, `x/text v0.44.0`, `libc v1.80.1`, `memory v1.12.1`, `go-strftime v1.1.0`, `pflag v1.0.9`, `mathutil v1.7.1`, `go-humanize v1.1.0` | newer upstream: `libc v1.83.0`, `memory v1.13.1`, `go-strftime v1.2.0`, `pflag v1.1.0`; the rest match | no (OSV 0 at our versions) | **keep** — indirects move with their parents (`libc`/`memory` with `modernc.org/sqlite`, `pflag` with `cobra`); do not hand-edit |
| CI JDK | `temurin`, `java-version: '21'` (`android.yml:21-22,79-80`) + `jvmToolchain(21)` (`clients/android/core/build.gradle.kts:2`) | newest 21-series GA **21.0.13.1+2 (2026-11-18)**; newest LTS overall 25.0.5.1+2 — <https://api.github.com/repos/adoptium/temurin21-binaries/releases/latest>, <https://api.adoptium.net/v3/info/available_releases> | no outstanding JDK-21 advisory in the current CPU | **keep 21**; dev box already on `Temurin-21.0.13.1+2` (CI == local). Plan JDK 25 as one coordinated change |
| Android SDK components | `platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2` (`android.yml:34,107`); `compileSdk = release(37){minorApiLevel=1}`, `targetSdk 37`, `minSdk 26` | live `sdkmanager --list` on this box (cmdline-tools **24.0.0**, the newest): newest stable NDK **30.0.16248370** ✓, newest CMake **4.1.2** ✓, newest build-tools **37.0.0** ✓, platform-tools 37.0.3; **`platforms;android-37.2` is now available** as a non-beta package with matching stable system-images, and `emulator` is at 37.3.10 | no | **keep for now**; evaluate `compileSdk/targetSdk → 37.2` (and `platforms;android-37.2` in CI) as a separate short task after confirming AGP 9.5 accepts it — the only pin in this table that is not strictly newest |
| Android catalog libs | activity 1.13.0, kotlinx-serialization 1.13.0, okhttp 5.5.1, tink 1.24.0, androidx-test-ext-junit 1.3.0, test-runner 1.7.0 | all newest stable in Google Maven / Maven Central metadata | no | keep |
| gitleaks | `v8.30.1` + sha256 (`security.yml:31-32`) | **v8.30.1 (2026-03-21)** | no | keep |
| govulncheck | `golang.org/x/vuln/cmd/govulncheck@v1.10.0` (`security.yml:69`, now also `make vuln`, `Makefile:122-123`) | `proxy.golang.org/golang.org/x/vuln/@latest` = **v1.10.0 (2026-11-17)** | n/a (scanner) | keep |
| Workflow action pins | e.g. `actions/checkout@… # v7.0.1`, `setup-go v7.1.0`, `setup-node v7.2.0`, `upload-artifact v7.0.2`, `pnpm/action-setup v6.1.1` | out of scope here — audited separately in `docs/research/action-pins-2026-12-04.md` | — | see that doc |

## 3. Advisory posture (the "are we behind on a security release?" answer)

1. **We are behind on exactly one security-relevant engine line: the two QuickJS-NG WASM builds.** Preview runs
   0.12.1 and the `wasm-js` backend runs 0.10.1; both are inside quickjs-ng **critical** `GHSA-m53g-qx47-3h38`
   (`<0.14.1`, RCE via dense-array copy constructors). Neither can be raised by a version bump on its own surface
   (npm `latest` is 0.32.0 / upstream PR #287 open; `fastschema/qjs` has not released since 2025-10-28), so R-01
   should be re-labelled as a containment/security item with a vendored-binary plan, not a tidiness item.
   Corroborated by the repo's own gate: `node scripts/check-engine-versions.mjs` → `native 0.18.0 / preview 0.12.1
   / wasm 0.10.1`, `check-engine-versions: 3/3 engine pins match fixtures/engine-versions.json`.
   Ref: <https://api.github.com/repos/quickjs-ng/quickjs/security-advisories>.
2. **Nothing else in the dependency graph is behind a security release.** `make vuln` (govulncheck v1.10.0 at the
   `security.yml` pin) printed `No vulnerabilities found.`; `pnpm audit --prod --json` and a full-workspace
   `pnpm audit --audit-level=high --json` both returned
   `{info:0, low:0, moderate:0, high:0, critical:0}`; version-scoped OSV queries returned **0** records for every
   pinned Go, npm and Maven coordinate listed above.
3. **Gradle is at its security floor, not merely at latest.** The Nov-2026 batch stops at `<= 9.9.0` / `<= 9.9.1`
   and nothing has been published against 9.9.2+ (<https://api.github.com/repos/gradle/gradle/security-advisories>).
4. **Node's residual risk is floor drift, not the pin**: `engines.node: ">=26.0.0"` technically permits the
   pre-26.13.1 builds that carry the 2026-11-11 CVE set. `.nvmrc` (added by commit `787795f`) mitigates nvm-using
   devs only.
5. **Xcode is the one CI *platform* gap** (row in §1): Xcode 27.2 carries three published CVEs including a local
   root-privesc, and `macos-26` cannot host it. CI-only exposure — the toolchain does not ship to users — but it is
   a build/CI integrity issue (an attacker-controlled hostile project would be a stretch here; the risk is
   unpatched compile-time toolchain bugs on shared runners).
6. **wazero gap is correctness, not security** (0 advisories, ever); v1.12.0 breaks `fastschema/qjs` so the "newer"
   tag is not actually installable — see `docs/research/wazero-1-12.md`.
7. **Malformed-range caveat, unchanged from `docs/research/quickjs-ng.md` and `docs/research/toolchain-2026-12-04.md`:**
   `GHSA-rxpx-wj25-jhqq` (high, RegExp alternation OOM → OOB write) is published as `>= 0.15.1` with no first-patched
   version, which read literally would implicate even our native 0.18.0. Upstream fixed the class with the
   register-based RegExp engine in 0.16.0 (<https://github.com/quickjs-ng/quickjs/pull/1548>), and the range is
   authored without a patch field. I record it as "ambiguous upstream record; effectively fixed at 0.16.0+" rather
   than as a native exposure.

## 4. `docs/ARCHITECTURE.md` §1 vs. the tree (contract drift, no pin change proposed)

* §1 says **Node `>= 26`**; the tree now also carries **`.nvmrc` = `26.14.0`** (commit `787795f`), which §1 does not
  mention. §1 should gain the `.nvmrc` line (and §1's `>= 26` wording matches `engines.node`, so nothing contradicts).
* §1's **wazero** note ("v1.12.0 breaks it across runtimes") is still accurate and is the reason `go.mod:25` stays at
  v1.11.0 — §1 and the code agree.
* §1's **"TypeScript 6.0.3 … 7.x not yet supported by typescript-eslint"** is verified true today (§1 row above);
  the sibling survey `docs/research/toolchain-currency-2026-12.md` made the same claim without the peer-range
  evidence, which is now recorded here.
* §1 lists **QuickJS-NG v0.18.0 (native)** and **"browser: … 0.32.0"**, both current; the engine-vs-package
  distinction (0.32.0 npm ⇒ 0.12.1 engine) is only spelled out in `docs/ENGINE-VERSIONS.md`, which is the right place.
* No `toolchain` directive exists in `go.mod`; every Go CI step uses `go-version-file: go.mod`, so the `go 1.27.4`
  line is the single source of truth. Adding a `toolchain` line would fight that; leave absent.
* `docs/research/toolchain.md` (named in the brief) does not exist; the newest such survey is
  `docs/research/toolchain-2026-12-04.md`, which this recheck **independently confirms** and extends on four points:
  `.nvmrc` now exists (that doc predicted it as an optional hardening and it has since landed), Node floor risk
  remains, Compose BOM has caught up, and Xcode 27 GA is newer than anything the sibling docs evaluated.

## 5. Commands run (evidence)

```
date -u                                     → Fri Dec  4 17:04:32 UTC 2026
go version                                  → go version go1.27.4-X:nodwarf5 linux/amd64
node --version / pnpm --version             → v26.13.1 / 12.26.0
java -version (smush-tools jdk)             → openjdk version "21.0.13.1" Temurin-21.0.13.1+2
make vuln  (flock go.lock, govulncheck v1.10.0 ./...)  → No vulnerabilities found.
pnpm audit --prod --json                    → {info:0, low:0, moderate:0, high:0, critical:0} (68 deps)
pnpm audit --audit-level=high --json (full) → {info:0, low:0, moderate:0, high:0, critical:0}
node scripts/check-engine-versions.mjs      → native 0.18.0 / preview 0.12.1 / wasm 0.10.1; 3/3 match fixtures
sdkmanager --list (cmdline-tools 24.0.0)    → ndk 30.0.16248370, cmake 4.1.2, build-tools 37.0.0,
                                              platforms 37.0/37.1 installed; android-37.2 available
curl https://go.dev/VERSION?m=text          → go1.27.4 / time 2026-11-02T20:36:20Z
curl https://services.gradle.org/versions/current → 9.9.3, checksum 4f2135b7…1e4b  (= our wrapper sha256)
gh api repos/quickjs-ng/quickjs/releases/latest → v0.18.0 (2026-11-01)
gh api repos/JetBrains/kotlin/releases/latest   → v2.5.0 (2026-12-02)
gh api repos/wazero/wazero/releases/latest      → v1.12.0 (2026-05-29)
gh api repos/yonaskolb/XcodeGen/releases/latest → 2.49.0 (2026-11-25)
gh api repos/gitleaks/gitleaks/releases/latest  → v8.30.1 (2026-03-21)
registry.npmjs.org/{pnpm,typescript,vite,vitest,playwright,react,react-reconciler,eslint,…} → per §1/§2
git status --porcelain                      → only other workers' files + this doc
```

## 6. Verdict

Do not move any pin on the strength of this survey. The two things worth scheduling:

1. **Raise the QuickJS-NG WASM engines by vendoring our own builds** (preview 0.12.1 → 0.18.x, backend 0.10.1 →
   0.18.x). This is the only unapplied security patch set in the project's own threat model, and neither upstream
   distributor will deliver it (PR #287 open since before 2026-11-24; `fastschema/qjs` frozen since 2025-10-28).
   Owner doc: `docs/ENGINE-VERSIONS.md` (R-01); plan: `docs/research/qjs-wasm-upgrade.md`.
2. **Prepare the `macos-26` → `xcode-27` CI migration** (Xcode 26.6 → 27.2), which is the only place where a newer
   *security* release of a pinned toolchain exists and simply is not installable on our current runner label.

Cheap hygiene, optional and non-urgent: tighten `engines.node` to `">=26.13.1"`, and re-read §1 of
`docs/ARCHITECTURE.md` to mention `.nvmrc`.
