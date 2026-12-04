# Toolchain / action / pin currency — audit as of 2026-12

Read-only research. **No pins were changed.** Collected from: `go.mod`, root `package.json`,
`.github/workflows/*.yml`, `clients/android/gradle/libs.versions.toml`,
`clients/android/gradle/wrapper/gradle-wrapper.properties`, `clients/apple/project.yml`,
`docs/ENGINE-VERSIONS.md`. No `.nvmrc` / `.node-version` exist in the repo (Node is chosen via
`packageManager`/`engines` and CI `node-version: '26'`). Latest versions resolved 2026-12-04 (UTC) via
`gh api repos/<o>/<r>/releases/latest` / `/tags`, the Go module proxy, the npm registry (`pnpm view <pkg>
version` = the `latest` dist-tag), go.dev, endoflife.date, and the official Android / Apple release pages.

Legend: **current** = already on latest stable · **behind** = a newer stable exists · **n/a** = not a
released version we track.

## 1. Go toolchain

| Component | Pinned | Latest stable | Behind? | Security note | Source |
|---|---|---|---|---|---|
| Go (`go` directive in `go.mod`; no `toolchain` line, CI uses `go-version-file: go.mod`) | 1.27.4 | go1.27.4 | **current** | none pending; latest 1.27.x patch (released 2026-11-02) | https://go.dev/VERSION?m=text |
| `toolchain` directive | (absent) | n/a | n/a | falls back to the `go` line — fine | — |

## 2. Approved Go module dependencies (`go.mod`)

| Module | Pinned | Latest | Behind? | Security note | Source |
|---|---|---|---|---|---|
| github.com/evanw/esbuild | v0.28.2 | v0.28.2 | current | none | https://github.com/evanw/esbuild/releases/latest |
| github.com/go-jose/go-jose/v4 | v4.1.9 | v4.1.9 | current | none (v4 is the security line; covers prior go-jose CVEs) | https://github.com/go-jose/go-jose/releases/latest |
| github.com/spf13/cobra | v1.10.2 | v1.10.2 | current | none | https://github.com/spf13/cobra/releases/latest |
| golang.org/x/crypto | v0.59.0 | v0.59.0 | current | none pending | https://github.com/golang/crypto/tags |
| modernc.org/sqlite | v1.64.0 | v1.64.0 | current | none (source is gitlab.com/cznic/sqlite; v1.64.0 tagged 2026-12-01) | https://proxy.golang.org/modernc.org/sqlite/@latest |
| github.com/BurntSushi/toml | v1.6.0 | v1.6.0 | current | none | https://github.com/BurntSushi/toml/releases/latest |
| github.com/gowebpki/jcs | v1.0.2 | v1.0.2 | current | none | https://github.com/gowebpki/jcs/tags |
| github.com/google/uuid | v1.6.0 | v1.6.0 | current | none | https://github.com/google/uuid/tags |
| github.com/santhosh-tekuri/jsonschema/v6 | v6.0.3 | v6.0.3 | current | none | https://github.com/santhosh-tekuri/jsonschema/releases/latest |
| github.com/mattn/go-isatty | v0.0.24 | v0.0.24 | current | none (no GitHub Releases; latest tag) | https://github.com/mattn/go-isatty/tags |
| github.com/fastschema/qjs | v0.0.6 | v0.0.6 | current | **binding is stale**: nothing released since 2025-10-28, so the `qjs.wasm` engine inside stays on QuickJS-NG 0.10.1 with the unpatched advisories listed in §6 / `docs/research/quickjs-ng.md` | https://github.com/fastschema/qjs |
| github.com/tetratelabs/wazero (indirect, via qjs) | v1.11.0 | v1.12.0 | **behind (minor)** | v1.12.0 (2026-05-29) ships WASI bug fixes incl. `fd_prestat_get` integer-overflow on 32-bit (#2491) and mandatory `i32` masking (#2488); no CVE, but robustness fixes relevant to our wasm containment. Upgrade is gated by fastschema/qjs's own pin | https://github.com/tetratelabs/wazero/releases/latest |
| github.com/spf13/pflag (indirect, via cobra) | v1.0.9 | v1.1.0 | behind (indirect) | none; transitive — will move when cobra bumps | https://github.com/spf13/pflag/tags |

## 3. Node / TypeScript / pnpm (root `package.json` + CI)

| Component | Pinned | Latest | Behind? | Security note | Source |
|---|---|---|---|---|---|
| `packageManager` pnpm | pnpm@12.23.0 | 12.26.0 | **behind (patch line)** | none flagged; same v12 major, routine | npm `latest` dist-tag |
| Node (`engines.node >=26.0.0`; CI `node-version: '26'`) | 26.x → resolves 26.14.0 | 26.14.0 (LTS since 2026-10-28) | **current** | latest Node 26 patch; Node 26 is Active LTS | https://endoflife.date/api/nodejs.json |
| `@types/node` | 24.19.4 | 26.6.11 | **behind + major mismatch** | no CVE, but types target Node 24 while the runtime `engines`/CI is Node 26 — the type floor lags the runtime; consider aligning to the 26 line | npm `latest` |
| typescript | 6.0.3 | 7.0.2 | **behind (major)** | no advisory; deliberate pin — project rules fix TS 6.0.3, so a bump is a coordinated change, not a routine update | npm `latest` |
| vitest | 5.1.2 | 5.1.2 | current | none | npm `latest` |
| eslint | 10.16.0 | 10.16.0 | current | none | npm `latest` |
| typescript-eslint | 8.74.0 | 8.74.0 | current | none | npm `latest` |
| react / react-reconciler / vite (packages) | 19.3.1 / 0.34.0 / 8.4.1 | 19.3.1 / 0.34.0 / 8.4.1 | current | none | npm `latest` |

## 4. GitHub Actions (all SHA-pinned with `# vX` comments)

All eight distinct actions are on the latest release and every SHA still resolves to its `# vX` tag
(independently re-verified today, consistent with `docs/research/actions-pins.md`).

| Action | Pinned (tag = SHA resolves ok) | Latest | Behind? | Security note | Source |
|---|---|---|---|---|---|
| actions/checkout | v7.0.1 | v7.0.1 | current | none pending | releases/latest |
| actions/setup-go | v7.1.0 | v7.1.0 | current | none | releases/latest |
| actions/setup-node | v7.2.0 | v7.2.0 | current | none | releases/latest |
| actions/setup-java | v6.3.0 | v6.3.0 | current | none | releases/latest |
| actions/upload-artifact | v7.0.2 | v7.0.2 | current | none | releases/latest |
| actions/download-artifact | v8.0.2 | v8.0.2 | current | none | releases/latest |
| pnpm/action-setup | v6.1.1 | v6.1.1 | current | none | releases/latest |
| reactivecircus/android-emulator-runner | v2.38.0 | v2.38.0 | current | none | releases/latest |

## 5. CI runners, JDK, Android & Apple toolchain

| Component | Pinned | Latest | Behind? | Security note | Source |
|---|---|---|---|---|---|
| `runs-on: ubuntu-24.04` (linux-core.yml, oci-integration.yml, security.yml) | ubuntu-24.04 | supported | current | none; 24.04 still a supported image | https://github.com/actions/runner-images |
| `runs-on: ubuntu-latest` (android.yml ×2) | ubuntu-latest | now = **Ubuntu 26.04** | **drift** | not a vuln, but `ubuntu-latest` silently resolves to a newer image than the `ubuntu-24.04` pins elsewhere — inconsistent; consider pinning `ubuntu-24.04` (or `-26.04`) explicitly for reproducibility | https://github.com/actions/runner-images |
| `runs-on: macos-26` (apple-simulator.yml) | macos-26 | macos-26 = macos-latest | current | none | runner-images README |
| JDK (setup-java `temurin`, `java-version: '21'`; `jvmToolchain(21)`) | 21 (LTS) | 21 LTS supported; 25 is the newer LTS | current (supported) | none; 21 is a maintained LTS, AGP default is 17 — 21 is a fine choice | https://endoflife.date/api/java.json |
| AGP (`libs.versions.toml` `agp`) | 9.5.3 | 9.5.3 | current | none | https://developer.android.com/build/releases/gradle-plugin |
| Gradle wrapper | 9.9.3 | 9.9.3 | current | none (exceeds AGP 9.5 min Gradle 9.6) | https://github.com/gradle/gradle/releases/latest |
| Kotlin (`kotlin`) | 2.5.0 | 2.5.0 | current | none | https://github.com/JetBrains/kotlin/releases/latest |
| Compose BOM (`compose-bom`) | 2026.11.01 | **2026.12.00** | **behind (one BOM)** | no CVE flagged in the mapping page; a newer BOM (compose 1.13.1) exists — routine bump candidate | https://developer.android.com/develop/ui/compose/bom/bom-mapping |
| Android emulator `api-level` (android.yml) | 35 (Android 15) | platform 37 is current (AGP max API = 37) | **behind (deliberate?)** | none; testing on a lower API than `compileSdk/targetSdk = 37` is a legitimate coverage choice, but note it is not the newest image | workflow + AGP compat table |
| compileSdk / targetSdk (app) | 37 / 37 (minSdk 26) | API 37 | current | — | clients/android/app/build.gradle.kts |
| Xcode (`sudo xcode-select … Xcode_26.6.app`) | 26.6 | 26.6 stable (**27 is public preview only**) | current | keep watching: once Xcode 27 goes GM it becomes the latest stable and may drop/shift SDKs | https://github.com/actions/runner-images issue 14404 / 14344 |
| XcodeGen | 2.49.0 | 2.49.0 | current | none | https://github.com/yonaskolb/XcodeGen/releases/latest |
| Apple deployment targets (project.yml) | watchOS 10.0 / iOS 17.0 | current OS is watchOS 26 / iOS 26 | current (floor) | not "behind" — these are minimum support floors, deliberately conservative; SWIFT_VERSION 6.0 matches Xcode 26 | clients/apple/project.yml |

## 6. JS engine pins (`docs/ENGINE-VERSIONS.md`, R-01)

| Surface | Pinned engine | Latest QuickJS-NG | Behind? | Security note | Source |
|---|---|---|---|---|---|
| Native (Apple/Android/C harness) `engines/quickjs/VERSION` | QuickJS-NG **0.18.0** | v0.18.0 | **current** | none pending — native is on the newest engine | https://github.com/quickjs-ng/quickjs/releases/latest |
| Browser preview (`@jitl/quickjs-ng-wasmfile-release-sync` + `quickjs-emscripten-core`) | npm 0.32.0 → engine **0.12.1** | npm latest 0.32.0 (engine still 0.12.1) | **npm current, engine behind** | **yes — security**: preview on 0.12.1 lacks fixes for GHSA-m53g-qx47-3h38 (critical), GHSA-r6vf-p8wr-4vg9, GHSA-52gx-967m-hxp3, GHSA-3jf7-4qfx-xc2h, + low UAFs (full reachability in `docs/research/quickjs-ng.md`). Lag is upstream (quickjs-emscripten PR #287 open), not ours | npm + vendor/quickjs-ng/VERSION at v0.32.0 |
| Server `wasm-js` backend (`internal/backend/wasm`, via fastschema/qjs 0.0.6) | engine **0.10.1** | binding latest v0.0.6 (no newer) | **binding current, engine behind** | **yes — security**: 0.10.1 predates all the ≥0.14/≥0.16 advisories above; only fix path is a newer binding or building our own `qjs.wasm` from the 0.18.0 amalgamation | https://github.com/fastschema/qjs |
| wazero (runtime hosting the backend `qjs.wasm`) | v1.11.0 | v1.12.0 | **behind (minor)** | see §2 — WASI overflow/masking fixes, no CVE | https://github.com/tetratelabs/wazero/releases/latest |

## Summary of what is genuinely behind (stable, actionable)

1. **pnpm** 12.23.0 → **12.26.0** (routine patch line).
2. **@types/node** 24.19.4 → the **26.x** line (currently 26.6.11) — also aligns types with the Node 26 runtime/CI.
3. **Compose BOM** 2026.11.01 → **2026.12.00** (one BOM; brings compose 1.13.1).
4. **wazero** (indirect, via `fastschema/qjs`) v1.11.0 → **v1.12.0** — gated by the binding's own pin.
5. **TypeScript** 6.0.3 → **7.0.2** — a **major**; blocked by the project's fixed-pin rule, needs a coordinated change.
6. **QuickJS-NG on preview (0.12.1) and backend (0.10.1)** — the real **security** lag; already tracked as R-01 with the advisory analysis in `docs/research/quickjs-ng.md`. The fix is upstream (quickjs-emscripten) or building our own WASM, not a repo pin edit.

## Explicitly *not* behind / no action
- **All 8 GitHub Actions** are on latest and every SHA matches its `# vX` comment (re-verified today).
- **Go 1.27.4, esbuild, go-jose/v4, cobra, x/crypto, modernc/sqlite, toml, jcs, uuid, jsonschema, go-isatty,
  vitest, eslint, typescript-eslint, react, react-reconciler, vite, AGP 9.5.3, Kotlin 2.5.0, Gradle 9.9.3,
  XcodeGen 2.49.0, native QuickJS-NG 0.18.0** are all current.

## Watch items (not yet actionable / contextual)
- **Xcode 27** is a public preview only (runner-images #14404); pin stays at stable 26.6 until GM.
- **`ubuntu-latest`** now = Ubuntu 26.04 (android.yml uses it); inconsistent with the explicit `ubuntu-24.04` pins — recommend pinning a concrete version for reproducibility.
- **Java 25 LTS** exists; 21 (our pin) is still a maintained LTS, so no change forced.
- **Emulator API 35** vs `compileSdk/targetSdk 37`: testing on 35 is a deliberate lower-API datapoint, not a stale pin — flagging only so it is a conscious choice.

## Follow-up (orchestrator, 2026-12-04)

Tried `go get github.com/tetratelabs/wazero@v1.12.0`: `internal/backend/wasm` fails to instantiate the qjs module (`import func[env.jsFunctionProxy]: signature mismatch`). wazero stays at v1.11.0 until fastschema/qjs supports 1.12; recorded, not bumped.
