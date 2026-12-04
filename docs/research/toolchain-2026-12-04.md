# Toolchain currency vs. current stable — 2026-12-04 (research only)

Read-only audit. **Nothing else was changed**: `go.mod`, `go.sum`, `package.json`, `pnpm-lock.yaml`,
`clients/android/gradle/libs.versions.toml`, `gradle-wrapper.properties` and every workflow file are byte-identical
to the state I found them in (`git status` shows only this file). All "latest" values below were resolved live on
**2026-12-04 (UTC) from this machine**, not copied from a sibling doc; where a sibling deep-dive exists it is
cross-referenced rather than duplicated (`docs/research/wazero-1-12.md`, `docs/research/vuln-audit-2026-12.md`,
`docs/research/toolchain-pins-2026-12.md`, `docs/research/toolchain-currency-2026-12.md`,
`docs/research/compose-bom-2026-12.md`, `docs/research/quickjs-ng.md`, `docs/ENGINE-VERSIONS.md`).

## Main table

| Component | Pinned (where) | Latest stable (date, source) | Security-relevant? | Recommended action |
|---|---|---|---|---|
| Go language/toolchain | `go 1.27.4` (`go.mod:3`); **no `toolchain` directive**; CI resolves it via `go-version-file: go.mod` (10 steps: `android.yml:18`, `apple-simulator.yml:117`, `linux-core.yml:42,167,213,308,367`, `oci-integration.yml:21`, `security.yml:66,124`) | `go1.27.4` — newest `stable: true` entry in `https://go.dev/dl/?mode=json&include=all` (371 entries); `https://go.dev/VERSION?m=text` = `go1.27.4`, `time 2026-11-02T20:36:20Z`; `https://go.dev/doc/devel/release` dates the release **2026-11-10** | **Yes, but satisfied** — 1.27.4 *is* a security release ("security fixes to cgo, the `go` command, the compiler, the linker, and the `net/http` package"); 1.27.3 fixed `crypto/x509`, 1.27.2 the `go` command/`crypto/tls`/`html/template`. Nothing newer exists, so no exposure. Local `go version` = `go1.27.4-X:nodwarf5` | **keep**. Optional hygiene: relax `go.mod:3` to `go 1.27` so patch trains arrive without a `go.mod` diff — but that changes the build contract, so leave it unless the orchestrator wants the pin relaxed |
| Go `toolchain` directive | absent | n/a (falls back to the `go` line) | no | **keep absent**; adding it would fight `go-version-file: go.mod` |
| Go supported-line check | 1.27.x | per `go.dev/dl`: latest stable per line = **1.27.4 / 1.26.11 / 1.25.14 / 1.24.13**; Go supports the two newest majors (1.27, 1.26) | no | **keep** — we are on the newest line and newest patch |
| `github.com/tetratelabs/wazero` (indirect, via `fastschema/qjs`) | `v1.11.0` (`go.mod:25`) | **`v1.12.0` (2026-05-29)** — `https://api.github.com/repos/tetratelabs/wazero/releases/latest` → `wazero/wazero` (repo moved), tag v1.12.0, `published_at 2026-05-29T09:22:57Z`; proxy `@v/list` ends at `v1.12.0` (no 1.12.1) | **No advisories**: `repos/wazero/wazero/security-advisories` = 0 records; OSV `Go`/`wazero@v1.11.0` = none. The Nov-2026 upstream activity (`pushed_at 2026-11-30`) is the merged-but-unreleased type-ID fix, not a security fix | **keep v1.11.0** — bumping to v1.12.0 is a *functional* regression (`signature mismatch` on 23/28 `internal/backend/wasm` tests, measured in `docs/research/wazero-1-12.md`; re-confirmed by the orchestrator on 2026-12-04). Gate on a tag containing upstream `236c2458` (PR #2511) |
| `github.com/fastschema/qjs` (the only thing that pulls wazero) | `v0.0.6` (`go.mod:9`) | `v0.0.6` — `https://proxy.golang.org/github.com/fastschema/qjs/@v/list` (newest) | **Indirectly yes**: it embeds QuickJS-NG **0.10.1** in `qjs.wasm`, which predates the ≥0.14/≥0.16 advisories listed in `docs/research/quickjs-ng.md` / `docs/ENGINE-VERSIONS.md` (R-01). OSV has no advisory for the *binding* itself | **keep**; the real fix is the vendored-`qjs.wasm` plan in `docs/research/qjs-wasm-upgrade.md`, not a pin bump |
| Other approved Go deps (`esbuild v0.28.2`, `go-jose/v4 v4.1.9`, `x/crypto v0.59.0`, `modernc.org/sqlite v1.64.0`, `toml v1.6.0`, `jcs v1.0.2`, `uuid v1.6.0`, `jsonschema/v6 v6.0.3`, `go-isatty v0.0.24`, `cobra v1.10.2`; indirect `pflag v1.0.9`, `x/sys v0.50.0`, `x/text v0.44.0`) | as listed in `go.mod` | all at their latest release except `pflag` v1.1.0 (transitive, moves with cobra) — re-checked against `proxy.golang.org/<mod>/@latest` | **None at the pinned versions**: OSV version-scoped query for every one of them returned `[]` (e.g. `x/crypto` GHSA-5cgq-3rg8-m6cv/GO-2026-5021 is fixed in `0.52.0`, we are on 0.59.0) | **keep**; `govulncheck ./...` run today is clean (see §Advisory tooling) |
| Kotlin (Gradle plugin + Compose compiler, same ref) | `2.5.0` (`libs.versions.toml:3`) | **2.5.0 (2026-12-02)** — `https://api.github.com/repos/JetBrains/kotlin/releases/latest` → `v2.5.0`; `https://repo1.maven.org/maven2/org/jetbrains/kotlin/kotlin-gradle-plugin/maven-metadata.xml` last stable 2.5.0 (`lastUpdated 20261202085914`) | no — `repos/JetBrains/kotlin/security-advisories` = 0, OSV Maven `kotlin-gradle-plugin@2.5.0` / `kotlin-stdlib@2.5.0` = none | **keep**. Note the pin is 2 days old; the previous stable was 2.4.21, so this is a *major-minor* we already took |
| Android Gradle Plugin | `9.5.3` (`libs.versions.toml:2`) | **9.5.3** — newest non-alpha/beta/rc in `https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml` (`lastUpdated 20261203145729`); next line is `9.6.0-alpha08` only | no — GitHub global advisories `affects=com.android.tools.build:gradle&ecosystem=maven` = 0 records, OSV Maven none | **keep**. AGP 9.5's own floors (Gradle ≥9.6, JDK ≥17, API ≤37) are all satisfied by our Gradle 9.9.3 / JDK 21 / compileSdk 37 |
| Gradle wrapper | `9.9.3` + `distributionSha256Sum=4f2135b7…1e4b` (`clients/android/gradle/wrapper/gradle-wrapper.properties:4,11`) | **9.9.3** — `https://services.gradle.org/versions/current` (`buildTime 20261127140414`); our committed checksum **equals** the published `…/gradle-9.9.3-bin.zip.sha256` | **YES — 9.9.3 is the security floor, not a routine pin.** `repos/gradle/gradle/security-advisories` (28 records) has **GHSA-3cfg-jpcr-gfp3 (critical, 2026-11-10, code injection via version-catalog accessors, `>= 9.0.0, <= 9.9.0`)**, `GHSA-gqrr-4j89-5267` + `GHSA-pcp8-98xm-c6pr` (high, same range) and four more highs published 2026-11-19 (`GHSA-99wf-vhq9-wm2x`, `GHSA-7f7r-77ff-fr6f`, `GHSA-4mf6-7pm2-6wm8`, `GHSA-35pj-rg5r-8rpv`, `>= 9.0.0, <= 9.9.1`). Nothing published reaches 9.9.2+ | **keep 9.9.3 and never downgrade**; re-pin URL + sha256 together on the next bump. Also: the version-catalog-accessor bug is exactly our `libs.versions.toml` layout, so an accidental `./gradlew wrapper --gradle-version 9.9.0` would be a real exposure |
| CI JDK | `distribution: temurin`, `java-version: '21'` (`.github/workflows/android.yml:21-22` build job, `:79-80` emulator job) + `kotlin { jvmToolchain(21) }` (`clients/android/core/build.gradle.kts:2`) | newest 21-series GA **`jdk-21.0.13.1+2` (2026-11-18)** — `https://api.github.com/repos/adoptium/temurin21-binaries/releases/latest`, corroborated by `https://api.adoptium.net/v3/assets/feature_releases/21/ga`; newest LTS overall **25.0.5.1+2 (2026-11-18)**, newest feature release 27 (`/v3/info/available_releases`: `available_lts_releases [8,11,17,21,25]`, `most_recent_lts 25`, `most_recent_feature_release 27`) | no for the resolved build: 21.0.13.1 is the current CPU of a maintained Adoptium LTS; no JDK-21 advisory outstanding in the Oracle/Adoptium critical-patch set we can read | **keep 21** (local `~/.local/share/smush-tools/jdk` already reports `Temurin-21.0.13.1+2`, i.e. CI == local). Plan **JDK 25 LTS** as one coordinated change (`setup-java` ×2 + `jvmToolchain` + the local tool path), since 21's Adoptium window is the shorter one now |
| Node runtime | `engines.node: ">=26.0.0"` (`package.json:7`) + CI `node-version: '26'` (`android.yml:50,103`, `linux-core.yml:47,172,218,272,372`, `security.yml:82,128`, `apple-simulator.yml:582`); **no `.nvmrc` / `.node-version` in the repo** | **26.14.0 (2026-11-30, LTS 'Lithium')** — `https://nodejs.org/dist/index.json` first entry; `https://endoflife.date/api/nodejs.json`: cycle 26, latest 26.14.0, EOL 2029-04-30 | **Yes — floor matters.** The line's security release was **26.13.1 (2026-11-11)**: `https://raw.githubusercontent.com/nodejs/node/main/doc/changelogs/CHANGELOG_V26.md` lists CVE-2026-123863..123874, CVE-2026-126051 (High) and CVE-2026-123828/123867/123868 (Medium) there. Anything `< 26.13.1` is exposed; `>= 26.13.1` (what CI and this box run — local `node --version` = v26.13.1) is patched | **keep** `>=26.0.0` + CI `'26'`. Cheap hardening: add `.nvmrc` = `26.14.0` so a dev shell cannot sit on a pre-26.13.1 build while `engines` still permits it |
| pnpm | `packageManager: "pnpm@12.26.0"` (`package.json:6`; consumed by `pnpm/action-setup`) | **12.26.0 (2026-12-02T00:39:58Z)** — `https://registry.npmjs.org/pnpm` `dist-tags.latest`; local `pnpm --version` = 12.26.0 | **Yes, and we are on the safe side.** 37 advisories in `repos/pnpm/pnpm/security-advisories`: critical `GHSA-jg5c-8mvg-5wph` (global-virtual-store escape, `>= 12.0.0 <12.10.0`), highs `GHSA-vhr2-359g-qgjm` (`11.5.3–11.28.5`) / `GHSA-8phr-vrxr-cgqc` (`<11.28.1`) / `GHSA-xwqh-w7q3-hm98` (`11.0.9–11.28.5`, 2026-12-02), low `GHSA-xf7r-48j6-xg78` (the 12.14.0 retry-stall bug). **None reach 12.26.0** — OSV `npm/pnpm@12.26.0` = none | **keep 12.26.0** (the earlier 12.23.0 → 12.26.0 move recorded in `docs/research/toolchain-currency-2026-12.md` is now in `package.json`; the critical v12 escape was already closed at 12.10.0) |
| Compose BOM (`libs.versions.toml:4`) | `2026.12.00` | `2026.12.00` — newest entry in `https://dl.google.com/dl/android/maven2/androidx/compose/compose-bom/maven-metadata.xml` (`lastUpdated 20261202170754`) | no (OSV none for the BOM coordinate) | **keep** — this closes the "Compose BOM one behind" item in `docs/research/toolchain-currency-2026-12.md` |
| Android libs in the catalog (`activity 1.13.0`, `serialization 1.13.0`, `okhttp 5.5.1`, `tink 1.24.0`, `androidx-test-ext 1.3.0`, `androidx-test-runner 1.7.0`) | `libs.versions.toml:5-10` | all **newest stable**: Google Maven metadata (activity 1.13.0, test ext junit 1.3.0, test runner 1.7.0; next are alpha only) and Maven Central metadata (serialization-json 1.13.0, okhttp 5.5.1, tink 1.24.0) | no — OSV version-scoped query clean for each | **keep** |
| `govulncheck` (the Go advisory scanner) | **not in `scripts/`** — it lives inline in the Security workflow: `.github/workflows/security.yml:56-69`, `go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` | `v1.10.0` = newest tag of `golang.org/x/vuln` (`https://proxy.golang.org/golang.org/x/vuln/@latest`, `Time 2026-11-17T20:25:28Z`) | n/a (scanner itself) | **keep the pin**; add a `make vuln` target so the scan is runnable without reading the YAML (today only `make license-audit` and `secret-scan` exist as targets) |
| `pnpm audit` gate | `.github/workflows/security.yml:85-106` (`--prod --audit-level high`) | n/a | currently clean: `pnpm audit --prod --json` today → `{info:0, low:0, moderate:0, high:0, critical:0}` | **keep**; widen to `-r` (all workspace projects) or at least document that dev-dependency advisories (eslint/vitest/typescript toolchain) are *not* gated today |
| `gitleaks` | `v8.30.1` + sha256 pin (`.github/workflows/security.yml:31-32`) | `v8.30.1` (`https://api.github.com/repos/gitleaks/gitleaks/releases/latest`, 2026-03-21) | no | **keep** |
| Renovate / Dependabot config | **absent** (`ls .github` → `workflows` only; no `dependabot.yml`, no `renovate.json`) | n/a | **process gap, not a CVE gap**: every pin above only moves when a human/agent moves it; `wazero` is `// indirect` with no guard, so any `go get -u` silently moves it | **optional follow-up**: add automated PRs restricted to patch/minor for the Go + npm ecosystems, or a scheduled `osv-scanner`/`gradle versions plugin` job — see gap note below |

## Advisory findings in scope (the interesting part)

1. **Gradle is the only component in this brief where "pinned == security floor".**
   `9.9.3` is one patch above the newest published affected bound (`<= 9.9.1`, four highs dated 2026-11-19) and two
   above the critical version-catalog code-injection bound (`<= 9.9.0`, `GHSA-3cfg-jpcr-gfp3`, 2026-11-10). Treat the
   wrapper file as security config: URL + `distributionSha256Sum` change together, and the repo's lock convention
   (`flock ~/.cache/pi-orch/smush/gradle.lock … --no-daemon`) stays.
   <https://api.github.com/repos/gradle/gradle/security-advisories>
2. **Node: the risk is drift, not the pin.** `engines: ">=26.0.0"` admits `26.0.0…26.13.0`, i.e. everything before
   the 2026-11-11 security release with the http2/tls CVE set. CI is fine (`node-version: '26'` → 26.14.0); this dev
   box is fine at 26.13.1. A `.nvmrc` (or tightening `engines` to `>=26.13.1`) is the cheapest closure.
3. **pnpm:** the 2026-11-20 **critical** global-virtual-store escape (`GHSA-jg5c-8mvg-5wph`) covers `>=12.0.0 <12.10.0`
   — our 12.26.0 is outside it, and outside the 2026-12-02 medium git-dependency symlink advisory (11.x only).
   `GHSA-xf7r-48j6-xg78` (low) is published against a malformed range (`0.0.0`) whose text describes 12.14.0; OSV does
   **not** list 12.26.0 as affected, so I record it as "no known exposure at our pin" rather than "fixed in X" — the
   upstream record is the one place today's data was ambiguous.
4. **Go:** `govulncheck@v1.10.0 ./...` run from this tree today printed exactly `No vulnerabilities found.` (exit 0);
   the same command on one package (`./internal/httpx/...`) also clean. `https://api.github.com/repos/golang/go/security-advisories`
   returns `[]` — Go publishes in the Go vulnerability DB, not repo advisories, so `govulncheck`/OSV is the right
   oracle. OSV stdlib query with a `go1.27.4` version filter is **not** trustworthy (it returned ~150 historical
   records); rely on govulncheck for stdlib.
5. **wazero:** `wazero/wazero` (the repo moved from `tetratelabs/`) has **0** published security advisories, so the
   one-minor gap is a correctness/robustness question only, already answered "don't bump" in
   `docs/research/wazero-1-12.md`.
6. **Kotlin / AGP:** zero advisories in both the GitHub advisory DB and OSV for the coordinates we use; the only
   Gradle-ecosystem advisory set that touches us is the Gradle distribution itself (row above).

## Gap list (research output; I changed nothing)

* **No Maven/Gradle advisory gate.** `security.yml` covers Go (`govulncheck`) and npm (`pnpm audit`), but nothing
  scans `libs.versions.toml` / the Android classpath. My OSV queries today are clean, so this is latent, not urgent;
  a scheduled `osv-scanner` (Maven + Go + npm in one tool) would close it in ~10 lines of YAML.
* **No dev-dependency advisory gate.** `pnpm audit --prod` skips eslint/vitest/typescript-eslint — the toolchain that
  runs on every CI job.
* **No `govulncheck` Makefile target.** The pinned scanner version is only discoverable by reading
  `.github/workflows/security.yml`; `AGENTS.md` points at `make verify`, which does not include it.
* **No automerged pin PRs** (no dependabot/renovate), so every currency item in this table decays silently; the
  wazero `// indirect` line is the sharpest example — nothing in-repo asserts its version.
* **`go.dev/VERSION?m=text` says 2026-11-02 while `go.dev/doc/devel/release` says go1.27.4 was released 2026-11-10.**
  Harmless for us (we are on 1.27.4 either way) but the two official dates disagree, so cite both.

## Reproduction (what I actually ran)

```bash
curl -s 'https://go.dev/dl/?mode=json&include=all'      # 371 entries; first stable = go1.27.4
curl -s 'https://go.dev/VERSION?m=text'                 # go1.27.4 / time 2026-11-02T20:36:20Z
curl -s 'https://go.dev/doc/devel/release'              # 1.27.4 (released 2026-11-10), 1.26.11 same day
curl -s 'https://proxy.golang.org/github.com/tetratelabs/wazero/@v/list' | sort -V | tail -3   # -> v1.12.0
curl -sL 'https://api.github.com/repos/tetratelabs/wazero/releases/latest'   # wazero/wazero v1.12.0 2026-05-29
curl -sL 'https://api.github.com/repos/JetBrains/kotlin/releases/latest'     # v2.5.0 2026-12-02
curl -s 'https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml'  # 9.5.3 stable, 9.6.0-alpha08 next
curl -s 'https://services.gradle.org/versions/current'  # 9.9.3, checksum == committed distributionSha256Sum
curl -s 'https://repo1.maven.org/maven2/org/jetbrains/kotlin/kotlin-gradle-plugin/maven-metadata.xml'
curl -sL 'https://api.github.com/repos/adoptium/temurin21-binaries/releases/latest'  # jdk-21.0.13.1+2 2026-11-18
curl -s 'https://api.adoptium.net/v3/info/available_releases'   # LTS [8,11,17,21,25], most_recent_feature_release 27
curl -s 'https://nodejs.org/dist/index.json' | head             # v26.14.0 2026-11-30
curl -s 'https://raw.githubusercontent.com/nodejs/node/main/doc/changelogs/CHANGELOG_V26.md'  # 26.13.1 security set
curl -s 'https://registry.npmjs.org/pnpm'                       # dist-tags.latest 12.26.0 (2026-12-02)
curl -s 'https://proxy.golang.org/golang.org/x/vuln/@latest'   # v1.10.0
# per-package advisory checks (version-scoped, returns only vulns affecting that version):
curl -s -X POST -H 'Content-Type: application/json' \
  -d '{"package":{"name":"<mod-or-coord>","ecosystem":"Go|Maven|npm"},"version":"<pinned>"}' \
  https://api.osv.dev/v1/query
curl -sL 'https://api.github.com/repos/{gradle/gradle,pnpm/pnpm,JetBrains/kotlin,nodejs/node,wazero/wazero}/security-advisories?per_page=100'
curl -s 'https://api.github.com/advisories?ecosystem=maven&affects=com.android.tools.build:gradle'
curl -s 'https://api.github.com/repos/golang/go/security-advisories'      # [] — Go uses the vuln DB instead
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...   # No vulnerabilities found.
pnpm audit --prod --audit-level low --json                    # all severities 0
~/.local/share/smush-tools/jdk/bin/java -version              # Temurin 21.0.13.1+2
node --version ; pnpm --version ; go version                  # v26.13.1 ; 12.26.0 ; go1.27.4-X:nodwarf5
```
