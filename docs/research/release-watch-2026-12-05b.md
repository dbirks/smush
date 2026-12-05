# Release watch 2026-12-05b: every pin vs newest upstream (research only, no pins changed)

Full sweep of the pinned toolchain/dependency versions named in the task, run 2026-12-05 (local
`date` → `Sat Dec 5 05:07:55 AM EST 2026`). Every "newest upstream" value below came from a command
in this session; the exact command is in the row and re-quoted in §4. **No pin was touched; only
this file was created.** Companion docs: `docs/research/release-watch-2026-12-04.md` (yesterday's
delta watch), `docs/research/toolchain-pins-2026-12-04.md` (pin locations + upgrade needs),
`docs/research/wazero-1-12.md` §7 (the wazero tripwire).

## 0. Bottom line

| Verdict | Items |
|---|---|
| **Bump (1)** | `packageManager` pnpm `12.26.0 → 12.27.0` — a **stable** (non-prerelease) release published 2026-12-04T14:07:33Z that carries a security fix in the node-gyp bundled with pnpm (tar 8 ⇒ `GHSA-7c32-79xj-j3jp` / `CVE-2026-140240`). npm's `latest` dist-tag still says 12.26.0, so a `latest`-only check misses it. |
| **Bump, next dependency pass (1)** | `golang.org/x/crypto v0.59.0 → v0.60.0` (routine minor; no advisory affects v0.59.0, see §3). |
| **Hold, tripwire armed (1)** | wazero `v1.11.0`: still **no tag newer than v1.12.0** and **no tag contains the fix `236c2458`** → ADR-0035/`wazero-1-12.md` §7 hold stands (§2). |
| **Hold, behind by a major line (plan, not drive-by)** | TypeScript 6.0.3 → 7.0.2, wasi-sdk 29 → 34, emsdk 5.0.1 → 7.0.3, JDK 21 → LTS 25 (build-time), Xcode 26.6 → 27.x (runner-gated). |
| **Current (everything else named in the task)** | Go 1.27.4, Node 26.14.0 (`.nvmrc`), QuickJS-NG 0.18.0, Gradle wrapper 9.9.3, AGP 9.5.3, Kotlin 2.5.0, Compose BOM 2026.12.00, cmdline-tools 24.0, XcodeGen 2.49.0, **all 9 GitHub Action SHA pins**, gitleaks v8.30.1, actionlint 1.7.12, and every direct Go/npm/Android dependency pin (§1). |
| **Security scanners** | govulncheck `No vulnerabilities found.` (exit 0), `pnpm audit --prod` and `pnpm audit` both `No known vulnerabilities found`, OSV: 0 findings for all 19 coordinates queried (§3). |
| **Digest pins** | All four cross-checked digests still match upstream: Gradle wrapper `.sha256`, XcodeGen `xcodegen.zip`, gitleaks `linux_x64` tarball, actionlint all four platform tarballs, QuickJS-NG amalgam, wasi-sdk 29, binaryen 133 (§1.6). |
| **Licenses** | No license change detected on any component checked (`gh api repos/<o>/<r>/license`): MIT / Apache-2.0 / BSD-3-Clause as documented in `NOTICE` (§5). |

## 1. Pin table

Status legend: **current** = already the latest stable upstream · **minor-behind** = behind within
a line · **major-behind** = behind a major line (migration work) · **prerelease-only** = newer
versions exist but only as alpha/rc/next.

### 1.1 Toolchain named by the task

| Component | Pinned (where) | Newest upstream (2026-12-05) | Source command | Action |
|---|---|---|---|---|
| Go toolchain | `go 1.27.4`, no `toolchain` directive (`go.mod:3`) | `go1.27.4` (stable) | `curl -sS 'https://go.dev/dl/?mode=json'` → `go1.27.4 stable=true`, `go1.26.11 stable=true` | **Hold** — current. `go list -m golang.org/toolchain@latest` is *not* a usable feed (returned `v0.0.1-go1.9rc2.windows-amd64`); use `go.dev/dl`. Local toolchain `go version` = `go1.27.4-X:nodwarf5` |
| Node | `.nvmrc:1` = `26.14.0`; `package.json:7` `engines.node ">=26.0.0"` | `v26.14.0` (LTS "Lithium"); **no stable v27** (only `v27.0.0-alpha.0.2.0`) | `curl -sS https://nodejs.org/dist/index.json` → `v26.14.0 lts=Lithium date=2026-11-30`; v27 stable filter → `[]`. `gh api repos/nodejs/node/releases/latest` → `v27.0.0-alpha.0.2.0` (why the GH endpoint is wrong for Node) | **Hold** — `.nvmrc` current. Dev machine runs `node -v` = `v26.13.1`, i.e. one patch below the `.nvmrc` pin: not a repo pin, but worth syncing locally (NOTES) |
| pnpm | `package.json:6` `pnpm@12.26.0` (installed via `pnpm/action-setup`) | `latest` dist-tag `12.26.0`, but **stable release `v12.27.0`** published 2026-12-04T14:07:33Z (`prerelease=false`) | `npm view pnpm dist-tags --json` → `"next-12": "12.27.0", "latest": "12.26.0", "latest-12": "12.26.0"`; `npm view pnpm versions --json` tail `… 12.25.1 12.26.0 12.27.0`; `gh api repos/pnpm/pnpm/releases/tags/v12.27.0 --jq '.prerelease, .published_at'` → `false / 2026-12-04T14:07:33Z`; body: *"carries a security fix in the node-gyp bundled with pnpm … uses tar 8, which fixes several tar advisories, including GHSA-7c32-79xj-j3jp"* | **Bump** `pnpm@12.26.0 → 12.27.0`. The fix is in the package manager's own bundled tar (install-time supply chain), and the release is stable; `latest` lagging is a dist-tag artefact. No API/lockfile churn expected (`pnpm-lock.yaml` lockversion unchanged) — run `pnpm install --frozen-lockfile` + `make verify` |
| wazero | `go.mod:25` `v1.11.0` (indirect, via the vendored `fastschema/qjs` replace) | Release latest `v1.12.0`; tag list ends at `v1.12.0`; **no tag contains `236c2458`** | `gh api repos/tetratelabs/wazero/releases/latest` → `v1.12.0 2026-05-29T09:22:57Z prerelease=false`; `gh api "repos/tetratelabs/wazero/tags?per_page=100"` head → `v1.12.0, v1.11.0, v1.10.1 …`; compare checks in §2 | **Hold on v1.11.0** — the ADR-0035 gate ("a tag > v1.12.0 that contains `236c2458`") is still false; see §2 |
| QuickJS-NG | `engines/quickjs/VERSION` `tag=v0.18.0` + `sha256=`; `fixtures/engine-versions.json` `{native,preview,wasm} = 0.18.0` | `v0.18.0`; master `57` commits ahead, no newer tag | `gh api repos/quickjs-ng/quickjs/releases/latest` → `v0.18.0 2026-11-01T09:53:09Z`; `gh api "repos/quickjs-ng/quickjs/tags?per_page=30"` head → `v0.18.0, v0.17.0, v0.16.2 …`; `gh api "repos/quickjs-ng/quickjs/compare/v0.18.0...master"` → `ahead_by=57 behind_by=0` | **Hold** — current. Digest pin still matches upstream (`§1.6`). A future tag bump = bump `VERSION` tag+url+sha256 in lockstep and re-run the engine-parity gate |
| Gradle wrapper | `clients/android/gradle/wrapper/gradle-wrapper.properties:4` `gradle-9.9.3-bin.zip`, `:11` `distributionSha256Sum` | `v9.9.3` | `gh api repos/gradle/gradle/releases/latest` → `v9.9.3 2026-11-27T15:07:42Z prerelease=false`; `gh api "repos/gradle/gradle/tags?per_page=15"` head → `v9.9.3, v9.9.2 …` | **Hold** — current, digest verified (§1.6) |
| AGP | `clients/android/gradle/libs.versions.toml:2` `agp = "9.5.3"` | stable `9.5.3`; newer only `9.6.0-alpha01…alpha08` | `curl -sS https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml` → `count=679`, `tail: … 9.5.0 9.5.1 9.5.2 9.5.3 9.6.0-alpha01 … 9.6.0-alpha08`, `latest stable: 9.5.1 9.5.2 9.5.3` | **Hold** — current. Tripwire: first `9.6.0-rc*`/GA |
| Kotlin | `libs.versions.toml:3` `kotlin = "2.5.0"` | `v2.5.0` | `gh api repos/JetBrains/kotlin/releases/latest` → `v2.5.0 2026-12-02T11:33:06Z prerelease=false`; `curl -sS https://repo1.maven.org/maven2/org/jetbrains/kotlin/kotlin-gradle-plugin/maven-metadata.xml` → `latest stable: 2.4.20 2.4.21 2.5.0` | **Hold** — current |
| Compose BOM | `libs.versions.toml:4` `compose-bom = "2026.12.00"` | `2026.12.00` | `curl -sS https://dl.google.com/dl/android/maven2/androidx/compose/compose-bom/maven-metadata.xml` → `tail: 2026.09.00 2026.11.01 2026.12.00`, `latest: 2026.12.00` | **Hold** — current |
| Android cmdline-tools | `scripts/install-android-sdk.sh:54` `CMDLINE_TOOLS_VERSION="24.0"` (+ sha256-pinned archive per host, `:72`) | `cmdline-tools;24.0` is the max stable path | `curl -sS https://dl.google.com/android/repository/repository2-3.xml \| grep -o 'path="cmdline-tools;[0-9.]*"' \| sort -u -t';' -k2 -V \| tail -8` → `… 19.0 20.0 21.0 22.0 23.0 24.0` | **Hold** — current. A future bump must move `CMDLINE_TOOLS_VERSION` **and** the per-platform archive sha256 together (the script refuses unpinned archives) |
| XcodeGen | `.github/actions/apple-setup/action.yml:47` (`…/download/2.49.0/xcodegen.zip`), `:41` `XCODEGEN_SHA256`, `:7/:13/:33` comments | `2.49.0` | `gh api repos/yonaskolb/XcodeGen/releases/latest` → `2.49.0 2026-11-25T22:53:59Z prerelease=false` | **Hold** — current; `license-audit-native.mjs` reads the same URL, so version + digest + license notice move in lockstep |
| Xcode (same action file) | `.github/actions/apple-setup/action.yml:23` `xcode-select -s /Applications/Xcode_26.6.app`; runners `macos-26` (`apple-simulator.yml:58,548,1039`) | **not verified today** — no CLI-readable feed for Xcode in this environment (prior watch cited the Wikipedia infobox: 27.2 GA line) | — (deliberate: no command run, so no claim) | **Hold** — out of scope for this watch; tracked in `docs/research/xcode27-migration.md`. Blocked on `macos-27` runner images regardless |
| gitleaks | `.github/workflows/security.yml:31` `GITLEAKS_VERSION: v8.30.1`, `:32` `GITLEAKS_SHA256` | `v8.30.1` (2026-03-21) | `gh api repos/gitleaks/gitleaks/releases/latest` → `v8.30.1 2026-03-21T02:17:58Z prerelease=false` | **Hold** — current; checksum verified (§1.6). Note the *local* binary is distro-built and prints `gitleaks version version is set by build process`, so the CI pin is the only version-of-record |
| actionlint | `scripts/actionlint.sh:25` `VERSION="1.7.12"`, `:36-39` four platform `SHA256_*` | `v1.7.12` (2026-03-30) | `gh api repos/rhysd/actionlint/releases/latest` → `v1.7.12 2026-03-30T17:49:21Z prerelease=false` | **Hold** — current; all four pinned digests verified against the release `checksums.txt` (§1.6) |

### 1.2 GitHub Actions SHA pins (all of them)

80 SHA-pinned `uses:` lines across the 8 workflows (`grep -rn 'uses: .*@' .github/workflows/*.yml | awk -F'uses: ' '{print $2}' | awk '{print $1}' | sort | uniq -c`), resolving to 9 distinct action refs. For each: newest release's
tag ref resolved to a commit (`gh api repos/<o>/<r>/git/ref/tags/<tag>`, dereferenced with
`gh api repos/<o>/<r>/git/tags/<sha>` for annotated tags) and diffed against the SHA in the workflow.
**Result: 9/9 MATCH — every SHA pin is the commit of that action's newest release; no bump needed.**

| Action (pinned SHA = newest release commit, all MATCH) | Pinned ref | Occurrences |
|---|---|---|
| `actions/checkout` | `3d3c42e5aac5ba805825da76410c181273ba90b1` # v7.0.1 | 20 |
| `actions/upload-artifact` | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` # v7.0.2 | 21 |
| `actions/setup-go` | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` # v7.1.0 | 13 |
| `actions/setup-node` | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` # v7.2.0 | 11 |
| `pnpm/action-setup` | `73e46992e05b19abd31f2f3c20e0e7370d762115` # v6.1.1 | 7 |
| `actions/download-artifact` | `9000827ccba6bdab643e8b6fd33ac0654aef8333` # v8.0.2 | 3 |
| `gradle/actions` (`setup-gradle`) | `8da46b539cd8fe6ab27ca75128919a18d757604c` # v6.4.1 | 2 |
| `actions/setup-java` | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` # v6.3.0 | 2 |
| `reactivecircus/android-emulator-runner` | `a421e43855164a8197daf9d8d40fe71c6996bb0d` # v2.38.0 | 1 |

Newest-release tags for the same nine (each `gh api repos/<o>/<r>/releases/latest`, all
`prerelease=false`): checkout `v7.0.1`, setup-go `v7.1.0`, setup-node `v7.2.0`, setup-java `v6.3.0`,
upload-artifact `v7.0.2`, download-artifact `v8.0.2`, pnpm/action-setup `v6.1.1`, gradle/actions
`v6.4.1`, android-emulator-runner `v2.38.0`. No newer **major** exists for any of them.

### 1.3 Direct Go module requirements (`go.mod`)

`go list -m -versions <mod>` (last listed version) cross-checked with `go list -m <mod>@latest`
for the ones that differ; all commands in §4.

| Module | Pinned (`go.mod`) | Newest | Source | Action |
|---|---|---|---|---|
| `golang.org/x/crypto` | v0.59.0 (`:15`) | **v0.60.0** | `go list -m golang.org/x/crypto@latest` → `golang.org/x/crypto v0.60.0` | **Bump next dependency pass** — routine minor; OSV version query for v0.59.0 = 0 findings and govulncheck clean, so no security driver. `go get golang.org/x/crypto@v0.60.0` + `go build ./... && go test ./internal/...` (pkg-by-pkg under the lock) |
| `github.com/BurntSushi/toml` | v1.6.0 (`:5`) | v1.6.0 | `go list -m -versions …` tail | Hold, current |
| `github.com/evanw/esbuild` | v0.28.2 (`:6`) | v0.28.2 | `go list -m github.com/evanw/esbuild@latest` → `v0.28.2` | Hold, current |
| `github.com/go-jose/go-jose/v4` | v4.1.9 (`:8`) | v4.1.9 | §4 | Hold, current |
| `github.com/google/uuid` | v1.6.0 (`:9`) | v1.6.0 | §4 | Hold, current |
| `github.com/gowebpki/jcs` | v1.0.2 (`:10`) | v1.0.2 | §4 | Hold, current |
| `github.com/mattn/go-isatty` | v0.0.24 (`:11`) | v0.0.24 | §4 | Hold, current |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.3 (`:12`) | v6.0.3 | §4 | Hold, current |
| `github.com/spf13/cobra` | v1.10.2 (`:13`) | v1.10.2 | §4 | Hold, current |
| `modernc.org/sqlite` | v1.64.0 (`:16`) | v1.64.0 | `go list -m modernc.org/sqlite@latest` → `v1.64.0` | Hold, current |
| `github.com/fastschema/qjs` | v0.0.6 (`:7`) + `replace` ⇒ `./third_party/fastschema-qjs` | n/a (vendored fork patch via local `replace`) | `grep -n 'replace' go.mod` | **Hold** — `go list -m` on the upstream is meaningless while the replace is in force; upstream currency is the fork's rebase question, not a pin bump |
| indirect: `modernc.org/libc` | v1.80.1 (`:27`) | v1.83.0 | `go list -m modernc.org/libc@latest` | **Hold** — indirect, follows `modernc.org/sqlite`; no action while sqlite is current |
| indirect: `golang.org/x/sys` | v0.50.0 (`:26`) | v0.50.0 | §4 | Hold, current |
| indirect: `golang.org/x/text` | v0.44.0 (`:28`) | v0.44.0 | §4 | Hold, current |
| indirect: `github.com/spf13/pflag` | v1.0.9 (`:24`) | v1.1.0 | `go list -m github.com/spf13/pflag@latest` | **Hold** — indirect, follows cobra |
| indirect: `github.com/ncruces/go-strftime` | v1.1.0 (`:23`) | v1.2.0 | `go list -m github.com/ncruces/go-strftime@latest` | **Hold** — indirect, follows sqlite |

### 1.4 Direct npm pins

`npm view <pkg> version` = the registry `latest` dist-tag (no guesses; commands in §4).

| Package | Pinned | Newest | Action |
|---|---|---|---|
| `typescript` | 6.0.3 (`package.json:21`) | **7.0.2** (`rc` `7.1.1-rc`, `beta` `7.1.0-beta`, `next` `7.2.0-dev.20261205.1`) | **Hold / plan** — TS 7 is the native-compiler line: a `typecheck` + `lint` migration pass across all workspaces, not a drive-by |
| `vitest` | 5.1.2 (`:23`, also `web`, `packages/preview`) | 5.1.2 | Hold, current |
| `eslint` | 10.16.0 (`:20`) | 10.16.0 | Hold, current |
| `typescript-eslint` | 8.74.0 (`:22`) | 8.74.0 | Hold, current |
| `@types/node` | 26.6.11 (`:19`) | 26.6.11 | Hold, current |
| `@playwright/test` | 1.65.2 (`web/package.json`) | 1.65.2 | Hold, current |
| `react` / `react-dom` | 19.3.1 (`web/package.json`) | 19.3.1 | Hold, current |
| `vite` | 8.4.1 (`web/package.json`) | 8.4.1 | Hold, current |
| `react-reconciler` | 0.34.0 (`packages/react/package.json:25`) | 0.34.0 | Hold, current (and matches `@types/react-reconciler`) |
| `quickjs-emscripten-core` | 0.32.0 (`packages/preview/package.json:22`, plus the `file:` vendored `@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0 tarball) | 0.32.0 | **Hold** — current; the preview engine bump path is the self-build in `preview-engine-build.yml`, not this registry pin |
| `json-schema-to-typescript` | 16.0.0 (`tooling/package.json:15`) | 16.0.0 | Hold, current |
| `tsx` | 4.23.15 (`tooling/package.json:16`) | 4.23.15 | Hold, current |

### 1.5 Remaining Android coordinates (`libs.versions.toml`)

Maven metadata `latest stable` after filtering `alpha|beta|rc|dev|eap|-M<n>`; commands in §4.

| Coordinate | Pinned | Latest stable | Action |
|---|---|---|---|
| `androidx.activity:activity-compose` | 1.13.0 | 1.13.0 (tail `1.14.0-alpha01..03`) | Hold, current |
| `kotlinx-serialization-json` | 1.13.0 | 1.13.0 | Hold, current |
| `com.squareup.okhttp3:okhttp` | 5.5.1 | 5.5.1 | Hold, current |
| `com.google.crypto.tink:tink` | 1.24.0 | 1.24.0 | Hold, current |
| `junit:junit` | 4.13.2 | 4.13.2 | Hold, current |
| `androidx.test.ext:junit` | 1.3.0 | 1.3.0 (1.4.0 only alpha) | Hold, current |
| `androidx.test:runner` | 1.7.0 | 1.7.0 (1.8.0 only alpha) | Hold, current |

### 1.6 Digest / provenance pins (verified, not bumped)

| Pin | Value in repo | Upstream value today | Command |
|---|---|---|---|
| Gradle wrapper `distributionSha256Sum` (`gradle-wrapper.properties:11`) | `4f2135b7…1e4b` | `4f2135b7…1e4b` | `curl -sSL https://services.gradle.org/distributions/gradle-9.9.3-bin.zip.sha256` |
| XcodeGen `XCODEGEN_SHA256` (`apple-setup/action.yml:41`) | `ae5598b3…5e53` | `sha256:ae5598b3…5e53` | `gh api "/repos/yonaskolb/XcodeGen/releases/tags/2.49.0" --jq '.assets[]\|select(.name=="xcodegen.zip")\|.digest'` |
| gitleaks `GITLEAKS_SHA256` (`security.yml:32`, linux_x64) | `551f6fc8…70eb` | `551f6fc8…70eb` | `curl -sSL https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_checksums.txt \| grep linux_x64` |
| actionlint four platform digests (`actionlint.sh:36-39`) | linux_amd64 `8aca8db9…3d8`, linux_arm64 `325e971b…0c6`, darwin_amd64 `5b44c3bc…644`, darwin_arm64 `aba9ced2…953f` | all four identical | `curl -sSL https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt` |
| QuickJS-NG amalgam (`engines/quickjs/VERSION:4`) | `6c05066a…4a9e` | `sha256:6c05066a…4a9e` | `gh api "/repos/quickjs-ng/quickjs/releases/tags/v0.18.0" --jq '.assets[]\|select(.name=="quickjs-amalgam.zip")\|.digest'` |
| wasi-sdk 29 / binaryen 133 tarballs (`third_party/qjs-wasm/build.sh:15-16`) | `87d1d1a2…0171` / `2dc9c781…489` | `sha256:87d1d1a2…0171` / `sha256:2dc9c781…489` | same `gh api …/releases/tags/…` form, names `wasi-sdk-29.0-x86_64-linux.tar.gz` / `binaryen-version_133-x86_64-linux.tar.gz` |

(Full digests appear in the source files; abbreviated here on purpose so this document does not
carry duplicate copies of trust anchors.)

### 1.7 Supplementary wasm/preview toolchain pins (in the tree, not in the task's enumerated list)

| Component | Pinned | Newest | Source command | Action |
|---|---|---|---|---|
| wasi-sdk | `third_party/qjs-wasm/build.sh:18` (`wasi-sdk-29`) | `wasi-sdk-34` (2026-08-25) | `gh api repos/WebAssembly/wasi-sdk/releases/latest` → `wasi-sdk-34 2026-08-25T00:13:18Z` | **Hold, plan** — 5 lines behind; upgrade = tag+URL+`wasi_sha` in lockstep, rebuild `qjs.wasm`, re-verify SHA/ABI, refresh notices (as ranked in `toolchain-pins-2026-12-04.md`) |
| binaryen | `build.sh:20` (`version_133`) | tags `version_134` / `version_134.a`; `releases/latest` has no stable 134 | `gh api "repos/WebAssembly/binaryen/tags?per_page=8"` → `version_134, version_134.a, version_133 …` | **Hold** — GA stays 133 until 134 ships a real release |
| emsdk | `.github/workflows/preview-engine-build.yml:28` `EMSDK_TAG: "5.0.1"` + `:29` image digest | `7.0.3` | `gh api "repos/emscripten-core/emsdk/tags?per_page=8"` → `7.0.3 7.0.2 7.0.1 7.0.0 6.0.13 …` (`releases/latest` 404s — emsdk has no GitHub Releases, tags are authoritative) | **Hold, plan** — two major lines; rebuild + re-verify preview tarball, wasm SHA, FFI symbol table |

## 2. wazero: the ADR-0035 hold, re-checked

**Still holds. Keep `go.mod:25` at `v1.11.0`.**

| Check | Result | Command |
|---|---|---|
| Release latest | `v1.12.0 2026-05-29T09:22:57Z prerelease=false` | `gh api repos/tetratelabs/wazero/releases/latest` |
| Any tag after v1.12.0? | No — newest tag is `v1.12.0` | `gh api "repos/tetratelabs/wazero/tags?per_page=100" --jq '.[].name'` |
| `v1.12.0` contains `236c2458`? | **No** — `status=ahead ahead_by=6 behind_by=0` | `gh api "repos/tetratelabs/wazero/compare/v1.12.0...236c2458ed22010150de76c5397eca2c89af3b4f"` |
| `v1.11.0` (our pin) contains it? | **No** — `status=ahead ahead_by=27 behind_by=0` | same form with `v1.11.0` |
| `main` contains it? | **Yes, only on main** — `status=behind ahead_by=0 behind_by=23` | same form with `main` |
| The fix commit | `fix: store should recompute type IDs at instantiation time (#2511)` | `gh api "repos/tetratelabs/wazero/commits/236c2458ed22010150de76c5397eca2c89af3b4f" --jq '.commit.message'` |
| main HEAD (unchanged) | `f534ce28f525 2026-11-30T15:50:27Z ci: use the macos-26 runner (#2598)` | `gh api "repos/tetratelabs/wazero/commits/main"` |

Read the compare semantics the right way round: `compare/<tag>...<commit>` with `status=ahead` means
the commit is **newer** than the tag, i.e. the tag does **not** carry the fix. Only `behind` with
`ahead_by=0` proves containment. Today that is true only for `main`, so both halves of the tripwire
("a tag > v1.12.0 **and** that tag contains `236c2458`") are still unmet.

## 3. Security scan results

| Scanner | Result | Command |
|---|---|---|
| govulncheck | **`No vulnerabilities found.`**, exit 0. Tool v1.10.0 (the version CI pins), vulnerability DB `updated: 2026-12-04 21:12:45 +0000 UTC`, DB `https://vuln.go.dev` | `which govulncheck` → *no govulncheck binary on PATH*; ran it the way CI does: `flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` (output in `.work-release-watch-3/govulncheck.txt`; `-version` header from the same invocation) |
| pnpm audit (production) | `No known vulnerabilities found` | `pnpm audit --prod` |
| pnpm audit (all deps incl. dev) | `No known vulnerabilities found` | `pnpm audit` |
| OSV, Maven (Android/Gradle coordinates) | **0 findings for all 7** | `curl -sS -X POST https://api.osv.dev/v1/query -H 'Content-Type: application/json' -d '{"package":{"name":"<coord>","ecosystem":"Maven"},"version":"<pin>"}'` for `com.android.tools.build:gradle@9.5.3`, `org.jetbrains.kotlin:kotlin-gradle-plugin@2.5.0`, `androidx.compose:compose-bom@2026.12.00`, `com.squareup.okhttp3:okhttp@5.5.1`, `com.google.crypto.tink:tink@1.24.0`, `org.jetbrains.kotlinx:kotlinx-serialization-json@1.13.0`, `androidx.activity:activity-compose@1.13.0` — each `vulns=0` (no credentials needed) |
| OSV, Go | **0 findings for all 7 pinned versions** (`wazero@v1.11.0`, `modernc.org/sqlite@v1.64.0`, `go-jose/v4@v4.1.9`, `x/crypto@v0.59.0`, `esbuild@v0.28.2`, `jsonschema/v6@v6.0.3`, `fastschema/qjs@v0.0.6`) | same endpoint, `ecosystem: Go` |
| OSV, npm | **0 findings for all 5** (`typescript@6.0.3`, `vitest@5.1.2`, `@playwright/test@1.65.2`, `react@19.3.1`, `pnpm@12.26.0`) | same endpoint, `ecosystem: npm` |
| OSV, package-level sweep | `golang.org/x/crypto` carries 58 historical entries, but the **version query for v0.59.0 = 0** (all fixed before our pin); `wazero`, `modernc.org/sqlite`, npm `quickjs` = 0 entries ever | `curl -sS -X POST https://api.osv.dev/v1/query -d '{"package":{"name":"golang.org/x/crypto","ecosystem":"Go"}}'` |
| The one advisory-shaped finding today | `GHSA-7c32-79xj-j3jp` = `CVE-2026-140240`, *node-tar: a small archive exhausts memory or CPU through path-reservation bookkeeping*, CVSS v4 `AV:N/AC:L/AT:N/PR:N/UI:P/VA:H`, `affected npm:tar introduced 0 → fixed 8.0.2`. It reaches **no repo dependency**: the fixed-in-8.0.2 package is pnpm's bundled node-gyp dependency, so the remedy is the pnpm 12.27.0 `packageManager` bump (§1.1) | `curl -sS https://api.osv.dev/v1/vulns/GHSA-7c32-79xj-j3jp` |
| GitHub Security Advisories *search* endpoint | **Unavailable in this environment**: `gh api /advisories -f ecosystem=Go -f package=…` → HTTP 404 for every coordinate (as does `repos/<o>/<r>/security/advisories` for quickjs-ng and wazero). OSV (above) was used instead — no quickjs-ng advisory delta could be established from GHSA today | `gh api /advisories …` |

## 4. Commands, verbatim

```bash
# GitHub release latest + published date + prerelease, one per repo
for r in tetratelabs/wazero quickjs-ng/quickjs gradle/gradle JetBrains/kotlin yonaskolb/XcodeGen \
         gitleaks/gitleaks rhysd/actionlint nodejs/node actions/checkout actions/setup-go \
         actions/setup-node actions/setup-java actions/upload-artifact actions/download-artifact \
         pnpm/action-setup gradle/actions reactivecircus/android-emulator-runner emscripten-core/emsdk; do
  gh api "repos/$r/releases/latest" --jq '.tag_name'
  gh api "repos/$r/releases/latest" --jq '.published_at'
  gh api "repos/$r/releases/latest" --jq '.prerelease'
done

# Action pin verification (tag -> ref -> commit, dereferencing annotated tags)
gh api "repos/$o/git/ref/tags/$t" --jq '.object.sha + " " + .object.type'   # then
gh api "repos/$o/git/tags/$sha"   --jq '.object.sha'                        # if type=tag
gh api "repos/$o/releases/latest" --jq '.tag_name'                          # newest tag per action

# Tag lists / containment / provenance
gh api "repos/tetratelabs/wazero/tags?per_page=100"            --jq '.[].name'
gh api "repos/tetratelabs/wazero/compare/<ref>...236c2458ed22010150de76c5397eca2c89af3b4f" \
   --jq '"status=\(.status) ahead_by=\(.ahead_by) behind_by=\(.behind_by)"'          # <ref> = v1.11.0 | v1.12.0 | main
gh api "repos/tetratelabs/wazero/commits/236c2458ed22010150de76c5397eca2c89af3b4f" --jq '.commit.message'
gh api "repos/tetratelabs/wazero/commits/main" --jq '.sha[0:12] + " " + .commit.committer.date'
gh api "repos/quickjs-ng/quickjs/tags?per_page=30"                       --jq '.[].name'
gh api "repos/quickjs-ng/quickjs/compare/v0.18.0...master"               --jq '.'
gh api "repos/quickjs-ng/quickjs/releases/tags/v0.18.0"                  # + .assets[].digest
gh api "repos/WebAssembly/wasi-sdk/releases/latest"                      --jq '.tag_name+" "+.published_at'
gh api "repos/WebAssembly/binaryen/tags?per_page=8"                      --jq '.[].name'
gh api "repos/emscripten-core/emsdk/tags?per_page=8"                     --jq '.[].name'
gh api "/repos/yonaskolb/XcodeGen/releases/tags/2.49.0"                  # + .assets[].digest

# Go / Node / pnpm / npm registry feeds
go version
curl -sS 'https://go.dev/dl/?mode=json'
curl -sS https://nodejs.org/dist/index.json
npm view pnpm version ; npm view pnpm dist-tags --json ; npm view pnpm versions --json
gh api repos/pnpm/pnpm/releases/tags/v12.27.0 --jq '.prerelease' ; gh api … --jq '.body'
npm view typescript version ; npm view typescript dist-tags --json
npm view vitest version ; npm view @playwright/test version ; npm view react version
npm view vite version ; npm view eslint version ; npm view typescript-eslint version
npm view @types/node version ; npm view json-schema-to-typescript version ; npm view tsx version
npm view react-reconciler version ; npm view quickjs-emscripten-core version
go list -m -versions <each module in go.mod>            # newest listed
go list -m golang.org/x/crypto@latest golang.org/x/sys@latest golang.org/x/text@latest \
           modernc.org/libc@latest github.com/spf13/pflag@latest \
           github.com/ncruces/go-strftime@latest modernc.org/sqlite@latest \
           github.com/evanw/esbuild@latest
go list -m golang.org/toolchain@latest                  # deliberately useless: v0.0.1-go1.9rc2…

# Maven / Android feeds (authoritative where GitHub Releases is not)
curl -sS https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml
curl -sS https://dl.google.com/dl/android/maven2/androidx/compose/compose-bom/maven-metadata.xml
curl -sS https://repo1.maven.org/maven2/org/jetbrains/kotlin/kotlin-gradle-plugin/maven-metadata.xml
curl -sS https://dl.google.com/android/repository/repository2-3.xml \
  | grep -o 'path="cmdline-tools;[0-9.]*"' | sort -u -t';' -k2 -V | tail -8
# plus maven-metadata.xml for activity, kotlinx-serialization-json, okhttp, tink, junit,
# androidx.test.ext:junit, androidx.test:runner

# Digest pins
curl -sSL https://services.gradle.org/distributions/gradle-9.9.3-bin.zip.sha256
curl -sSL https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_checksums.txt | grep linux_x64
curl -sSL https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt

# Security
which govulncheck            # -> not installed as a binary
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
pnpm audit --prod ; pnpm audit
curl -sS -X POST https://api.osv.dev/v1/query -H 'Content-Type: application/json' -d '{"package":{…},"version":"…"}'
curl -sS https://api.osv.dev/v1/vulns/GHSA-7c32-79xj-j3jp

# Licenses
for r in quickjs-ng/quickjs tetratelabs/wazero yonaskolb/XcodeGen gitleaks/gitleaks rhysd/actionlint \
         evanw/esbuild spf13/cobra modernc-org/sqlite golang/crypto golang/go gradle/gradle pnpm/pnpm actions/checkout; do
  gh api "repos/$r/license" --jq '.license.spdx_id'
done
```

## 5. License check

`gh api repos/<o>/<r>/license --jq '.license.spdx_id'` for the components behind the pins above:
quickjs-ng `MIT`, wazero `Apache-2.0`, XcodeGen `MIT`, gitleaks `MIT`, actionlint `MIT`, esbuild
`MIT`, cobra `Apache-2.0`, modernc/sqlite `BSD-3-Clause`, golang/crypto `BSD-3-Clause`, golang/go
`BSD-3-Clause`, gradle `Apache-2.0`, pnpm `MIT`, actions/checkout `MIT`. **No license change to
reconcile with `NOTICE` / `docs/THIRD-PARTY.md`.** Two repos returned HTTP 404 for `/license`
(`JetBrains/kotlin`, `golang/x/crypto` under the wrong slug) — that is endpoint coverage, not a
license signal; Kotlin remains Apache-2.0 by its own distribution and `JetBrains/kotlin` was not
re-verified here.

## 6. Recommended actions, ranked

1. **pnpm `packageManager` 12.26.0 → 12.27.0** (`package.json:6`). Only security-driven bump found
   today. Stable release, carries the bundled node-gyp → tar 8 fix (`GHSA-7c32-79xj-j3jp` /
   `CVE-2026-140240`, DoS in the package manager's own extraction path). Then
   `pnpm install --frozen-lockfile` and `make verify`.
2. **`golang.org/x/crypto` v0.59.0 → v0.60.0** (`go.mod:15`) on the next Go dependency pass.
   `go get` only (never `go mod tidy`, shared file), rebuild + pkg-by-pkg tests under the lock. No
   advisory driver — currency only.
3. **Everything else named by the task: hold.** The nine Action SHA pins, gitleaks, actionlint,
   Go 1.27.4, Node `.nvmrc`, QuickJS-NG 0.18.0, Gradle 9.9.3, AGP 9.5.3, Kotlin 2.5.0, Compose BOM
   2026.12.00, cmdline-tools 24.0 and XcodeGen 2.49.0 are all exactly the latest stable upstream,
   and every digest pin still matches upstream.
4. **Planned majors (separate work, not drive-by)**: TypeScript 7.0.2; wasi-sdk 34; emsdk 7.0.3;
   JDK 25 LTS for the Android build toolchain; Xcode 27 (gated on `macos-27` runners).
5. **Tripwires to re-check next watch**: wazero tag > v1.12.0 containing `236c2458`; quickjs-ng tag
   > v0.18.0 (master is 57 commits ahead); AGP `9.6.0-rc01`/GA; binaryen stable `version_134`;
   pnpm `latest` dist-tag reaching 12.27.x; emsdk tag > 7.0.3.
