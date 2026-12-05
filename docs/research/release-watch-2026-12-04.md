# Release watch: has anything we are holding on been released? (checked 2026-12-05T02:00Z)

Read-only re-check of the three hold-for-upstream items and the toolchain pins, one day after
`docs/research/toolchain-pins-2026-12-04.md`, `docs/research/wazero-1-12.md` and
`docs/research/quickjs-ng-post-0.18.md` were written. Answers the four questions in that order; the
delta summary is §0. Only this file was changed; no pin, workflow, or vendor file was touched.

## 0. Bottom line — what actually moved since the 2026-12-04 docs

| # | Item | Verdict | Delta vs the 2026-12-04 docs |
|---|---|---|---|
| 1 | wazero: tag newer than v1.12.0 / tag containing `236c2458` | **still NO on both** — no release blocker change | none: `releases/latest` = v1.12.0, tag list ends at v1.12.0, main HEAD unchanged at `f534ce28f525` |
| 2 | quickjs-ng: release after v0.18.0 / new advisory | **still NO release, NO new advisory** | none: `releases/latest` = v0.18.0, 10 GHSA unchanged, master still `6ec23107805f` / 57 ahead |
| 3 | Toolchain pins (Go, Node 26, pnpm, TS, Vitest, Playwright, esbuild, Kotlin, AGP, Gradle, gitleaks, actionlint) | **1 change: pnpm 12.27.0** (carries a node-gyp/tar security fix); TS gained a `v7.1-rc` **prerelease** only | pnpm now `minor-behind`; everything else still `current` |
| 4 | govulncheck | **clean — `No vulnerabilities found.`** (scanner v1.10.0, DB 2026-12-04T21:12:45Z, 23 modules / 42 packages, symbol+source) | unchanged (prior sweep also clean) |

Supplementary (the pins doc's other upgrade candidates, same method, all cheap checks): emsdk tagged a
new patch **7.0.3** (2026-12-05T01:01Z); wasi-sdk, binaryen, Kotlin, AGP, Gradle, XcodeGen, modernc/sqlite,
cobra unchanged. See §5.

**Action for the pin doc's owners:** bump `packageManager` in `package.json:6` `pnpm@12.26.0 → 12.27.0`
(§3 explains why this one is not cosmetic). Nothing else in the pin table needs to move today.

## 1. wazero — is the blocker released yet?

**No. No tag newer than `v1.12.0` exists, and no tag contains the fix commit `236c2458`.** The
`internal/backend/wasm` "bump later, gated on a tag containing `236c2458`" verdict in
`docs/research/wazero-1-12.md` §7 stands unchanged; keep `go.mod:25` at `v1.11.0`.

| Check | Result | URL / command |
|---|---|---|
| Newest release | `v1.12.0 2026-05-29T09:22:57Z prerelease=false` (unchanged) | https://api.github.com/repos/tetratelabs/wazero/releases/latest |
| Newest tags | `v1.12.0, v1.11.0, v1.10.1, v1.10.0, v1.9.0, …` — no `v1.12.1`, no `v1.13.0` | https://github.com/tetratelabs/wazero/tags |
| Module proxy `@latest` | `{"Version":"v1.12.0","Time":"2026-05-28T15:27:49Z",…,"Ref":"refs/tags/v1.12.0"}` | https://proxy.golang.org/github.com/tetratelabs/wazero/@latest |
| Module proxy `@v/list` (sorted tail) | `v1.9.0 v1.10.0 v1.10.1 v1.11.0 v1.12.0` | https://proxy.golang.org/github.com/tetratelabs/wazero/@v/list |
| Contains `236c2458`? — `v1.12.0` | `status=ahead ahead_by=6 behind_by=0` → **NOT contained** (commit is a descendant of the tag) | https://github.com/wazero/wazero/compare/v1.12.0...236c2458ed22010150de76c5397eca2c89af3b4f |
| Contains `236c2458`? — `v1.11.0` (our pin) | `status=ahead ahead_by=27 behind_by=0` → **NOT contained** | https://github.com/wazero/wazero/compare/v1.11.0...236c2458ed22010150de76c5397eca2c89af3b4f |
| Contains `236c2458`? — `main` | `status=behind ahead_by=0 behind_by=23` → **contained on main only** | https://github.com/wazero/wazero/compare/main...236c2458ed22010150de76c5397eca2c89af3b4f |
| The fix commit itself | `236c2458ed22010150de76c5397eca2c89af3b4f 2026-07-14T07:16:31Z "fix: store should recompute type IDs at instantiation time (#2511)"` | https://github.com/wazero/wazero/commit/236c2458ed22010150de76c5397eca2c89af3b4f |
| main HEAD (unchanged since the doc) | `f534ce28f525 2026-11-30T15:50:27Z ci: use the macos-26 runner (#2598)`; `compare/v1.12.0...main` = `ahead_by=29` | https://github.com/wazero/wazero/commits/main |

Read the compare semantics carefully, because it is the easy thing to get backwards:
`compare/<tag>...<commit>` returning `status=ahead` means the **commit is newer than the tag**, i.e. the
tag does **not** carry the fix; only `behind`/`identical` with `ahead_by=0` means contained. Today that
test passes for `main` and fails for every tag, so the tripwire in `wazero-1-12.md` §7 ("`releases/latest`
returns a tag > v1.12.0 **and** that tag contains `236c2458`") is still false. `go.mod` stays as is.

Two new open upstream issues appeared after the doc was written, both in the sandbox-relevant area — worth
knowing, neither changes the recommendation:
[#2602](https://github.com/wazero/wazero/issues/2602) (2026-12-03) "memory.init still copies from an active
data segment after instantiation" and [#2599](https://github.com/wazero/wazero/issues/2599) (2026-12-01)
"Read-only filesystem mounts do not consistently enforce read-only semantics". The second one touches a
claim we rely on directionally (our deny-dir mount expects failure, not write), so re-read it when a tag
finally lands.

## 2. quickjs-ng — anything after v0.18.0?

**No new release, and no advisory that reaches our pin.** `docs/research/quickjs-ng-post-0.18.md` stands:
stay on v0.18.0 on all three surfaces; the highest-value action there remains finishing the **preview**
0.12.1 → 0.18.0 build, not chasing a tag.

| Check | Result | URL / command |
|---|---|---|
| Newest release | `v0.18.0 2026-11-01T09:53:09Z prerelease=false` | https://github.com/quickjs-ng/quickjs/releases/tag/v0.18.0 |
| Release list | `v0.18.0, v0.17.0, v0.16.2, v0.16.1, v0.16.0, v0.15.1, v0.15.0, v0.14.0` — nothing newer | https://api.github.com/repos/quickjs-ng/quickjs/releases |
| Tag list | top entry `v0.18.0` | https://github.com/quickjs-ng/quickjs/tags |
| master vs tag | `status=ahead ahead_by=57 behind_by=0`; HEAD `6ec23107805f 2026-12-03T16:44:01Z "Reword string encoding documentation (#1951)"` — **identical to the doc's snapshot**, no new commits since 2026-12-03 | https://github.com/quickjs-ng/quickjs/compare/v0.18.0...master |
| Repo advisories | 10 total, newest publish date `2026-07-31T15:10:22Z` — **no new advisory**, none with a range reaching 0.18.0 (same table as `quickjs-ng-post-0.18.md` §1) | https://api.github.com/repos/quickjs-ng/quickjs/security-advisories |
| GH global advisory DB search | `GET /advisories?affects=quickjs` and `?affects=quickjs-ng` → `count=0`. These are **repository advisories that were never reviewed into the global DB**, so the search (and Dependabot/`pnpm audit`) cannot see them — the repo endpoint above is the only working query | https://api.github.com/advisories?affects=quickjs-ng |
| osv.dev package query | `POST api.osv.dev/v1/query -d '{"package":{"name":"quickjs-ng"}}'` → `{"code":3,"message":"invalid query"}` (OSV requires an ecosystem; quickjs-ng is in none). Spot-check `GET api.osv.dev/v1/vulns/GHSA-m53g-qx47-3h38` → HTTP `404` — the critical advisory is invisible to OSV, as the earlier doc recorded | https://api.osv.dev/v1/vulns/GHSA-m53g-qx47-3h38 |
| Still-open PRs in our OOM path | #1949 (parser OOM) and #1975 (shape-resize GC crash) remain **open/unmerged** as of this check → trigger #3 in the earlier doc has not fired | https://github.com/quickjs-ng/quickjs/pull/1975 |

Since there is no release after v0.18.0, "list security-relevant fixes from its changelog" is vacuous; the
security-relevant work is still the **unreleased** 57-commit set already itemised in
`quickjs-ng-post-0.18.md` §2 (`b15a5f1ac`, `c40c431ff`, `1a152839e`-family truncation fixes, PR #1931
HashDoS hardening, …). Nothing new has merged since those rows were written.

## 3. Toolchain pins — current latest vs our pins (changes since the pins doc only)

Method is the pins doc's: `gh api repos/<o>/<r>/releases/latest` plus the authoritative feed for that tool
(npm `dist-tags` / `time`, nodejs.org `dist/index.json`, endoflife, Google Maven `maven-metadata.xml`,
proxy.golang.org `@latest`), and the raw tag list to catch a tag whose `latest` dist-tag has not moved yet.

| Pin | Ours (where) | Latest stable now | Δ since 2026-12-04 | URL | Status / note |
|---|---|---|---|---|---|
| pnpm | `12.26.0` (`package.json:6` `packageManager`) | **12.27.0** (GH release 2026-12-04T14:07:33Z; npm `time` 2026-12-04T13:22:18Z) | **NEW since the doc** | https://github.com/pnpm/pnpm/releases/tag/v12.27.0 | `minor-behind`. npm `dist-tags` still says `latest: 12.26.0`, `next-12: 12.27.0`, so a `latest`-tag-driven tool would not have shown it. Release body: "The release carries a security fix in the node-gyp bundled with pnpm … node-gyp now uses tar 8, which fixes several tar advisories, including [GHSA-7c32-79xj-j3jp]" (`node-tar` < 8.0.2, **high**: small archive exhausts memory/CPU via path-reservation bookkeeping). This is the only security-labelled change in the set. Corepack honours `packageManager` verbatim, so we do not get it until someone edits the pin. |
| Go | `1.27.4` (`go.mod:3`) | 1.27.4 | none | https://go.dev/dl/?mode=json (list top: `go1.27.4, go1.27.3, …`); `go.dev/VERSION?m=text` → `go1.27.4` | current |
| Node | `26.14.0` (`.nvmrc:1`) | v26.14.0 (2026-11-30) | none | https://nodejs.org/dist/index.json (latest `v26.*`); https://endoflife.date/api/nodejs.json (`cycle 26 → latest 26.14.0, lts 2026-10-28`) | current; newest entry overall is still `v27.0.0-alpha.0.2.0`, no stable 27 |
| TypeScript | `6.0.3` (`package.json:21`) | 7.0.2 (`latest`); **`v7.1-rc` prerelease published 2026-12-04T18:25:42Z** | prerelease only, no stable change | https://github.com/microsoft/TypeScript/releases/tag/v7.1-rc | major-behind (unchanged). `dist-tags`: `latest 7.0.2`, `beta 7.1.0-beta`, `next 7.2.0-dev.20261204.2` |
| Vitest | `5.1.2` (`package.json:23`) | 5.1.2 (`latest`); tag list also has `v5.2.0-beta.1` | none | https://github.com/vitest-dev/vitest/releases/tag/v5.1.2 | current |
| Playwright | `1.65.2` (`packages/preview/package.json`) | 1.65.2 (`latest`); `next: 1.66.0-alpha-2026-12-03` | none | https://github.com/microsoft/playwright/releases/tag/v1.65.2 | current |
| esbuild (Go module) | `v0.28.2` (`go.mod:7`) | v0.28.2 (`proxy @latest` `Ref: refs/tags/v0.28.2`) | none | https://github.com/evanw/esbuild/releases/tag/v0.28.2 | current |
| Kotlin | `2.5.0` (`clients/android/gradle/libs.versions.toml:3`) | v2.5.0 (2026-12-02T11:33:06Z) | none | https://github.com/JetBrains/kotlin/releases/tag/v2.5.0 | current (tag list next entries are `2.5.0-RC2`, `2.4.21`) |
| AGP | `9.5.3` (`libs.versions.toml:2`) | 9.5.3 stable; newest in feed `9.6.0-alpha08` (`lastUpdated 20261203145729`) | none (alpha churn only) | https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml | current — note the feed's own `<latest>`/`<release>` element reads `9.6.0-alpha08`, so always compare against the stable list, not that element |
| Gradle | `9.9.3` (`gradle-wrapper.properties:3`) | v9.9.3 (2026-11-27T15:07:42Z) | none | https://github.com/gradle/gradle/releases/tag/v9.9.3 | current (tags: `v9.9.3, v9.9.2, …`) |
| gitleaks | `v8.30.1` (`.github/workflows/security.yml:31`) | v8.30.1 | none | https://github.com/gitleaks/gitleaks/releases/tag/v8.30.1 | current |
| actionlint | not pinned; last cited `v1.7.12` | v1.7.12 | none | https://github.com/rhysd/actionlint/releases/tag/v1.7.12 | current — the process gap the pins doc flagged (no CI pin) is still open |

## 4. govulncheck

Run on the repo tree as instructed, one at a time under the shared Go lock; the binary was the current
`@latest` (`golang.org/x/vuln@v1.10.0`, tagged 2026-11-17):

```
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Verbatim output (complete — nothing else on stdout/stderr), exit status 0:

```
No vulnerabilities found.
```

Scope confirmation from the same run with `-format=json` (first two NDJSON records; no `findings` record was
emitted at all, which is what "clean" means here):

```
config: {protocol_version v1.0.0, scanner_name govulncheck, scanner_version v1.10.0,
         db https://vuln.go.dev, db_last_modified 2026-12-04T21:12:45Z,
         go_version go1.27.4-X:nodwarf5, scan_level symbol, scan_mode source}
SBOM: 23 modules      (go list ./... = 42 packages)
```

No fixes to apply and no findings to file; consistent with `docs/research/vuln-scan-2026-12-04.md` and
`vuln-audit-2026-12.md`. Caveat as old as the QuickJS one: govulncheck covers the **Go** module graph only —
the npm side (pnpm/tar, `@jitl/quickjs-*` preview tarball) and the QuickJS-NG repository advisories are
outside its reach, which is why §3's pnpm note has to be read by a human.

## 5. Supplementary: the pins doc's own upgrade candidates

Checked in the same pass because they are the items the pin doc ranked as worth doing; nothing here
lowers an existing recommendation, one raises emsdk slightly.

| Candidate | Pinned | Latest stable now | Δ | URL / note |
|---|---|---|---|---|
| wasi-sdk (`third_party/qjs-wasm/build.sh:15,18`) | 29 | 34 (2026-08-25T00:13:18Z) — nothing newer, `wasi-sdk-34` is still the newest non-prerelease release | none | https://github.com/WebAssembly/wasi-sdk/releases/tag/wasi-sdk-34 — pins-doc recommendation #1 (highest security value) is still open and still unbumped |
| emsdk (`.github/workflows/preview-engine-build.yml:28`) | 5.0.1 | **7.0.3** (tag `6f5f24bb9`, 2026-12-05T01:01:19Z; `compare/7.0.2...7.0.3` = 1 commit "Release 7.0.3 (#1838)") | NEW patch since the doc (7.0.2 itself was tagged 2026-12-04T18:12:45Z) | https://github.com/emscripten-core/emsdk/tags — emsdk publishes **no GitHub Releases** (`releases/latest` → 404), so use the tag feed. Still 2 majors above our pin; recommendation #2 unchanged, and if it is actioned, target 7.0.3 rather than 7.0.2 |
| binaryen (`build.sh:16,20`) | 133 | 133 GA; newest *release* is still `version_134.a` (ASAP, 2026-12-03T21:24:57Z) with a bare `version_134` **tag** but no 134 GA release | none | https://github.com/WebAssembly/binaryen/releases — do not move the embedded `wasm-opt` to an ASAP build |
| wazero | v1.11.0 (indirect) | v1.12.0, fix unreleased | none | §1 — recommendation #3 stays blocked |
| JDK (Temurin, Android build only) | 21 | LTS 25 | none | https://api.adoptium.net/v3/info/available_releases — recommendation #4 unchanged, not urgent |
| Xcode (`.github/actions/apple-setup/action.yml:23`) | 26.6 | 27.2 | none re-checked beyond the doc (blocked on `macos-27` images) | https://en.wikipedia.org/wiki/Xcode — recommendation #6 still blocked |
| modernc.org/sqlite (`go.mod:16`) | v1.64.0 | v1.64.0 (`@latest` Ref `refs/tags/v1.64.0`, 2026-12-01) | none | https://proxy.golang.org/modernc.org/sqlite/@latest |
| cobra (`go.mod:14`) | v1.10.2 | v1.10.2 | none | https://github.com/spf13/cobra/releases/latest |
| XcodeGen (`.github/actions/apple-setup/action.yml:47`) | 2.49.0 | 2.49.0 (2026-11-25) | none | https://github.com/yonaskolb/XcodeGen/releases/latest |

## 6. Commands used (reproducible)

```
gh api repos/tetratelabs/wazero/releases/latest --jq '"\(.tag_name) \(.published_at) \(.prerelease)"'
gh api repos/tetratelabs/wazero/tags?per_page=20 --jq '.[].name'
curl -s https://proxy.golang.org/github.com/tetratelabs/wazero/@latest
for r in v1.12.0 v1.11.0 main; do gh api "repos/tetratelabs/wazero/compare/$r...236c2458ed22010150de76c5397eca2c89af3b4f" \
  --jq '"\(.status) ahead_by=\(.ahead_by) behind_by=\(.behind_by)"'; done
gh api repos/quickjs-ng/quickjs/releases/latest ; gh api repos/quickjs-ng/quickjs/compare/v0.18.0...master
gh api repos/quickjs-ng/quickjs/security-advisories
gh api "/advisories?affects=quickjs-ng" --jq length          # 0 — repo advisories are not in the global DB
curl -s https://api.osv.dev/v1/query -d '{"package":{"name":"quickjs-ng"}}'          # invalid query (no ecosystem)
curl -s -o /dev/null -w '%{http_code}\n' https://api.osv.dev/v1/vulns/GHSA-m53g-qx47-3h38   # 404
curl -s 'https://go.dev/dl/?mode=json&include=all' ; curl -s 'https://go.dev/VERSION?m=text'
curl -s https://nodejs.org/dist/index.json | jq '[.[]|select(.version|startswith("v26."))][0]'
for p in typescript vitest @playwright/test pnpm esbuild; do curl -s "https://registry.npmjs.org/$p" | jq '.["dist-tags"]'; done
gh api repos/pnpm/pnpm/releases/tags/v12.27.0 --jq '.body' | head -25
gh api repos/<o>/<r>/tags?per_page=6 --jq '.[].name'   # gradle, pnpm, vitest, playwright, gitleaks, actionlint, esbuild
curl -s https://dl.google.com/dl/android/maven2/com/android/tools/build/gradle/maven-metadata.xml
gh api repos/JetBrains/kotlin/releases/latest ; gh api repos/emscripten-core/emsdk/compare/7.0.2...7.0.3
flock ~/.cache/pi-orch/smush/go.lock go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

Sources: the URLs in each table row, i.e. `api.github.com` / `github.com` for release and advisory data,
`proxy.golang.org` for Go modules, `registry.npmjs.org` for npm dist-tags and publish times,
`go.dev/dl` + `go.dev/VERSION`, `nodejs.org/dist`, `endoflife.date/api`, `dl.google.com` Maven metadata,
`api.osv.dev`, `api.adoptium.net`. No repo content was put into a search query.
