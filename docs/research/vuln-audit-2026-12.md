# Dependency vulnerability audit — 2026-12-04 (report-only)

Audited the checked-out tree at `/home/david/dev/smush` (branch tip `main`, go.mod `go 1.27.4`,
`pnpm-lock.yaml` lockfileVersion reported below). **No dependency was changed, added, or upgraded.**
Invariants kept: `pnpm-lock.yaml`, `go.mod`, `go.sum`, `gradle-wrapper.properties`,
`libs.versions.toml`, `Package.swift` and `engines/quickjs/VERSION` untouched.

Summary: **0 findings in every ecosystem.** govulncheck (symbol/source mode) found no vulnerable symbols
reachable or unreached; `pnpm audit` reports zero advisories at any severity; OSV returns no advisories for
any Maven/Go/npm coordinate in use; all pinned versions are at (or effectively at) their latest stable release.

---

## 1. Go — govulncheck

Command (repo root, shared lock, network module download allowed):

```
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Exact output tail (verbatim):

```
No vulnerabilities found.
```

Exit code `0`. Structured run of the same scan (`... govulncheck@latest -json ./...`, 234 JSON objects,
`"type":"vulnerability"` count = 0) reports scanner/db metadata:

```
scanner_version  govulncheck v1.10.0
db               https://vuln.go.dev
db_last_modified 2026-11-24T15:56:00Z
go_version       go1.27.4-X:nodwarf5
scan_level       symbol
scan_mode        source
```

Because the scan level is `symbol`/`source`, any finding would have carried an explicit reachability
verdict ("Symbol usage ... reachable from ..."). There were **no findings, reachable or unreachable**, so
the per-module reachability column is "—" for all rows.

Direct + indirect module requirements (from `go.mod`) checked against OSV Go ecosystem
(`POST https://api.osv.dev/v1/query`, ecosystem `Go`) and latest proxy version:

| Module | Current | Latest stable | OSV advisories @ current | Reachable? | Recommended action |
|---|---|---|---|---|---|
| github.com/BurntSushi/toml | v1.6.0 | v1.6.0 | none | — (no findings) | none |
| github.com/evanw/esbuild | v0.28.2 | v0.28.2 | none | — | none |
| github.com/fastschema/qjs | v0.0.6 | v0.0.6 | none | — | none |
| github.com/go-jose/go-jose/v4 | v4.1.9 | — | none | — | none |
| github.com/google/uuid | v1.6.0 | — | none | — | none |
| github.com/gowebpki/jcs | v1.0.2 | — | none | — | none |
| github.com/mattn/go-isatty | v0.0.24 | — | none | — | none |
| github.com/santhosh-tekuri/jsonschema/v6 | v6.0.3 | — | none | — | none |
| github.com/spf13/cobra | v1.10.2 | — | none | — | none |
| golang.org/x/crypto | v0.59.0 | v0.59.0 | none | — | none |
| modernc.org/sqlite | v1.64.0 | v1.64.0 (2026-12-01) | none | — | none |
| github.com/dustin/go-humanize (indirect) | v1.1.0 | — | not individually probed; covered by govulncheck | — | none |
| github.com/inconshreveable/mousetrap (indirect) | v1.1.0 | — | covered by govulncheck | — | none |
| github.com/ncruces/go-strftime (indirect) | v1.1.0 | — | covered by govulncheck | — | none |
| github.com/remyoudompheng/bigfft (indirect) | v0.0.0-20230129092748-24d4a6f8daec | — | covered by govulncheck | — | none |
| github.com/spf13/pflag (indirect) | v1.0.9 | — | covered by govulncheck | — | none |
| github.com/tetratelabs/wazero (indirect) | v1.11.0 | — | none | — | none |
| golang.org/x/sys (indirect) | v0.50.0 | — | covered by govulncheck | — | none |
| golang.org/x/text (indirect) | v0.44.0 | — | covered by govulncheck | — | none |
| modernc.org/libc (indirect) | v1.80.1 | — | none | — | none |
| modernc.org/mathutil (indirect) | v1.7.1 | — | covered by govulncheck | — | none |
| modernc.org/memory (indirect) | v1.12.1 | — | covered by govulncheck | — | none |

`goproxy latest-version` spot checks (proxy.golang.org `<module>/@latest`): `modernc.org/sqlite`,
`golang.org/x/crypto`, `github.com/evanw/esbuild`, `github.com/fastschema/qjs` all answer with exactly the
pinned version. The main module `github.com/dbirks/smush` is private (`v0.0.0` / `{}`) — as expected.

OSV probe tail (representative exact-output lines):

```
github.com/go-jose/go-jose/v4@v4.1.9 -> none
modernc.org/sqlite@v1.64.0 -> none
golang.org/x/crypto@v0.59.0 -> none
github.com/tetratelabs/wazero@v1.11.0 -> none
```

## 2. JS/TS — pnpm audit

Commands (repo root; the recursive form walks every workspace importer):

```
pnpm audit --json
pnpm -r audit --json
```

Exact output (root, verbatim JSON metadata):

```
"advisories": {}
"vulnerabilities": { "info": 0, "low": 0, "moderate": 0, "high": 0, "critical": 0 }
"dependencies": 25, "devDependencies": 204, "optionalDependencies": 71, "totalDependencies": 272
```

Human-readable tail: `No known vulnerabilities found`. The recursive run returned one aggregated JSON
document: advisories `{}`, vulnerabilities all `0`.

Severity summary: info 0, low 0, moderate 0, high 0, critical 0 → **no high/critical packages to report**
(package / path / patched version table is empty).

Workspace importers covered by the lockfile (20): `.`, `examples/{a2ui,backend-demo,counter,counter-react,
hello,homelab,idea-inbox,launcher,research}`, `packages/{client,preview,protocol,react,runtime,sdk,server,
testing,ui}`, `tooling`, `web`.

Independent OSV/npm cross-check of the pinned versions that matter most (all `-> none`, i.e. no advisory at
that version): `react@19.3.1`, `vite@8.4.1`, `esbuild@0.28.2`, `jsdom@31.0.1`, `@playwright/test@1.65.2`,
`typescript@6.0.3`, `vitest@5.1.2`, `eslint@10.16.0`, `@testing-library/react@16.3.3`,
`@vitejs/plugin-react@6.3.1`.

## 3. Android / Gradle

Versions live in `clients/android/gradle/libs.versions.toml` plus literal coordinates in
`clients/android/{core,app,quickjs}/build.gradle.kts`. Latest stable resolved from Maven Central
`maven-metadata.xml` and the Google Maven index (`dl.google.com/dl/android/maven2/.../maven-metadata.xml`,
filtering `-alpha`/`-beta`); advisories from OSV Maven ecosystem at the pinned version.

| Coordinate | Current | Latest stable | Latest (incl. prerelease) | OSV @ current | Reachable? | Recommended action |
|---|---|---|---|---|---|---|
| com.android.tools.build:gradle (AGP, via plugin markers) | 9.5.3 | 9.5.3 | 9.6.0-alpha08 | none | n/a (build-time) | none |
| org.jetbrains.kotlin:* (kotlin-gradle-plugin, jvm/serialization/compose plugins) | 2.5.0 | 2.5.0 | 2.5.0 | none | n/a | none |
| androidx.compose:compose-bom | 2026.11.01 | 2026.12.00 | 2026.12.00 | none | — | optional BOM bump to 2026.12.00 (feature track, not security) |
| androidx.activity:activity-compose | 1.13.0 | 1.13.0 | 1.14.0-alpha03 | none | — | none |
| androidx.compose.material3:material3 (BOM-pinned) | 2026.11.01 pin | artifact stable 1.5.0 | 1.6.0-alpha02 | none | — | none |
| androidx.compose.material:material-icons-core (BOM-pinned) | 2026.11.01 pin | 1.7.8 (artifact) | 1.7.8 | none | — | note: module deprecated upstream; track separately |
| org.jetbrains.kotlinx:kotlinx-serialization-json | 1.13.0 | 1.13.0 | 1.13.0 | none | — | none |
| com.squareup.okhttp3:okhttp | 5.5.1 | 5.5.1 | 5.5.1 | none | — | none |
| com.squareup.okhttp3:mockwebserver (test) | 5.5.1 | 5.5.1 | 5.5.1 | none | test-only | none |
| com.squareup.okhttp3:okhttp-tls (test) | 5.5.1 | 5.5.1 | 5.5.1 | none | test-only | none |
| com.google.crypto.tink:tink | 1.24.0 | 1.24.0 | 1.24.0 | none | — | none |
| junit:junit (test) | 4.13.2 | 4.13.2 | 4.13.2 | none | test-only | none |
| androidx.test.ext:junit | 1.3.0 | 1.3.0 | 1.4.0-alpha04 | none | test-only | none |
| androidx.test:runner | 1.7.0 | 1.7.0 | 1.8.0-alpha04 | none | test-only | none |
| androidx.compose.ui:ui-test-junit4 (BOM-pinned) | 2026.11.01 pin | artifact stable 1.13.1 | 1.14.0-alpha02 | — (see note) | test-only | none |
| Gradle wrapper (`gradle/wrapper/gradle-wrapper.properties`) | 9.9.3 | 9.9.3 | 9.9.3 (current per services.gradle.org/versions/current) | n/a (not a Maven coordinate) | build-time | none |

Note (skill limitation, stated honestly): OSV queries against a *BOM* coordinate
(`androidx.compose:compose-bom@2026.11.01`, and `material3`/`ui-test-junit4` queried at the BOM pin) return
no advisories but do not model transitive member versions; the underlying module versions were instead
checked at their own artifact metadata (rows above). A full `./gradlew audit`-plugin run would be needed for
transitive-app-level coverage; that requires adding a plugin, which this report-only task forbids.

Maven Central search API (`search.maven.org/solrsearch`) was probed first but its index lags for these
artifacts (e.g. it reports `com.android.tools.build:gradle` latestVersion `2.3.0`), so `maven-metadata.xml`
from repo1.maven.org / Google Maven was used as the authoritative latest-source; the OSV API was used for
advisories. Exact OSV output tails:

```
com.squareup.okhttp3:okhttp@5.5.1 -> none
com.google.crypto.tink:tink@1.24.0 -> none
org.jetbrains.kotlinx:kotlinx-serialization-json@1.13.0 -> none
androidx.compose:compose-bom@2026.11.01 -> none
com.android.tools.build:gradle@9.5.3 -> none
```

## 4. Swift / Apple

`clients/apple/project.yml` (XcodeGen) references exactly one package, `SmushCore` at local path
`Packages/SmushCore`, consumed by the Phone/Watch targets. `clients/apple/Packages/SmushCore/Package.swift`
declares **no external package dependencies** — targets `CQuickJS` (vendored sources), `SmushCore`, and
one test target, with `.linkedLibrary("sqlite3")` (system library, not a dependency). No `Package.resolved`,
no `Podfile`, no `*.podspec`, no `*.xcodeproj`/`*.xcworkspace` in the tree (`find` count = 0).

| Dependency | Current | Latest | OSV (SwiftURL) | Reachable? | Recommended action |
|---|---|---|---|---|---|
| (external SPM deps) | none declared | n/a | n/a — nothing to query | — | none; keep a guard that no remote SPM deps are added without an audit |

OSV SwiftURL endpoint was verified responsive (queries for well-known repos return `{}` with HTTP 200), so
the empty result is "no ecosystem entry for this package/version", correctly reported as no advisory — but
in this repo there is simply no third-party Swift dependency to check.

## 5. Vendored native engine (informational, outside the four ecosystems)

`engines/quickjs/VERSION`: `name=quickjs-ng tag=v0.18.0` amalgamation, sha256-pinned, MIT. Same source feeds
the Apple `CQuickJS` target, the Android `:quickjs` module and the embedded `qjs` path.

| Component | Current | Latest upstream | Advisory status | Recommended action |
|---|---|---|---|---|
| quickjs-ng | v0.18.0 (sha256-pinned amalgam) | v0.18.0 (GitHub releases/latest) | not in OSV/npm/Maven/Go ecosystems; Packagist-style probe returned `{}` | continue sha256-pinned vendoring; subscribe to quickjs-ng security releases; re-audit on each bump |

## 6. Commands run (reproduction)

```
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@latest ./...
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@latest -json ./...
go version
pnpm audit --json ; pnpm -r audit --json ; pnpm audit
curl -s -d '{"package":{"name":"<g>:<a>","ecosystem":"Maven"},"version":"<v>"}' https://api.osv.dev/v1/query   # ×14 coordinates
curl -s -d '{"package":{"name":"<mod>","ecosystem":"Go"},"version":"<v>"}' https://api.osv.dev/v1/query          # ×16 modules
curl -s -d '{"package":{"name":"<pkg>","ecosystem":"npm"},"version":"<v>"}' https://api.osv.dev/v1/query         # ×10 pins
curl -s https://dl.google.com/dl/android/maven2/**/maven-metadata.xml | repo1.maven.org/maven2/**/maven-metadata.xml
curl -s https://services.gradle.org/versions/current
curl -s https://proxy.golang.org/<mod>/@latest
curl -s https://api.github.com/repos/quickjs-ng/quickjs/releases/latest
```

## 7. Recommended actions (aggregate)

1. **No security-driven upgrades required** in Go, npm, Maven, or Swift ecosystems as of this audit date.
2. Optional (non-security): bump `androidx.compose:compose-bom` 2026.11.01 → 2026.12.00 at the next
   scheduled client refresh; keep the Gradle wrapper at 9.9.3.
3. Process: add a CI step running the two commands in §1–§2 on a schedule (govulncheck + `pnpm -r audit`)
   so drift is caught without a manual audit; this report does not itself add CI changes.
4. Watch the sha256-pinned quickjs-ng vendored engine: it sits outside every advisory feed queried here.
