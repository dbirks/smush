# Hosted runner images: `ubuntu-latest` → 26.04, macOS image changes, and what breaks for us — research 2026-12

Read-only research. **No workflow file was edited.** Gathered live on 2026-12-04 (~19:30–20:20 UTC)
with `gh api` against `actions/runner-images@main`, the image READMEs, the announcement issues,
`docs.github.com`, and this repository's own Actions job logs.

Trigger: `docs/reviews/qjs-wasm-build-review.md` finding **QJS-05** ("uses rolling `ubuntu-latest`,
which is migrating to 26.04"). Note that finding is now stale: while this note was being written,
commit `bc72a1a` (2026-12-04T19:37:55Z) moved `.github/workflows/qjs-wasm-build.yml` to
`ubuntu-24.04` and added a pinned `actions/setup-go`, so **no job in this repo uses a rolling
`-latest` label any more.** The migration facts below still decide when we may move *to* 26.04 and
why we must not use rolling labels.

Companion notes (same repo, same month): `docs/research/macos-runners-2026-12.md`,
`docs/research/macos-runner-xcode-2026-12.md`, `docs/research/android-emulator-ci.md`,
`docs/research/toolchain-pins-2026-12.md`.

---

## 1. Migration and deprecation dates

| Event | Date(s) | Source |
|---|---|---|
| Ubuntu 26.04 (+arm64) public preview | 2026-06-11 | <https://github.com/actions/runner-images/issues/14226> |
| Ubuntu 26.04 GA, labels `ubuntu-26.04` / `ubuntu-26.04-arm` | 2026-09-17 | <https://github.com/actions/runner-images/issues/14747> |
| **`ubuntu-latest` → Ubuntu 26.04**: rollout began | 2026-10-19 | <https://github.com/actions/runner-images/issues/14748> |
| **`ubuntu-latest` → Ubuntu 26.04**: migration planned complete | **2026-11-19** (already done: the README label table maps `ubuntu-latest` to Ubuntu 26.04 x64) | <https://github.com/actions/runner-images/issues/14748>, <https://github.com/actions/runner-images#available-images> |
| `ubuntu-22.04` / `-arm` deprecation start → retirement | 2026-09-17 → **2027-04-17** (brownouts 2027-03-23/30, 04-06/13) | <https://github.com/actions/runner-images/issues/14254> |
| `ubuntu-24.04` deprecation | **not announced.** The announcement banner of the Ubuntu 24.04 README lists only #15253 (Go), #14748 (ubuntu-latest) and #14254 (Ubuntu 22); there is no 24.04 announcement in the repo's Announcement list since 2026-11-01 | <https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md#L1-L5>, <https://github.com/actions/runner-images/issues?q=label%3AAnnouncement> |
| `macos-latest` → macOS 26 (arm64): rollout began | 2026-06-15, planned complete 2026-07-15 | <https://github.com/actions/runner-images/issues/14167> |
| `macos-latest` today | still macOS 26 arm64 (`macos-26`); macOS 27 ships only as the separate `xcode-27` / `xcode-27-xlarge` labels | <https://github.com/actions/runner-images#available-images>, <https://github.com/actions/runner-images/issues/15397> |
| Xcode 27 image GA (macOS 27.0.1, arm64 only) | changelog 2026-10-15, GA issue 2026-11-23 (promoted from the 2026-07-16 preview) | <https://github.com/actions/runner-images/issues/15397>, <https://github.com/actions/runner-images/issues/14404> |
| Default Xcode on `macos-26` set to **26.6** | 2026-07-21 | <https://github.com/actions/runner-images/issues/14344> |
| **`macos-15` (Intel + arm64) deprecation** | start **2027-08-02**, brownouts 2027-11-01…24, retirement **2027-11-29** | <https://github.com/actions/runner-images/issues/15456> |
| `macos-26` deprecation | **not announced** (only macOS-14 retirement #13518 and macOS-15 above) | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md#L1-L5> |
| Go: 1.24 dropped from tool-cache, image default Go → **1.26** on Ubuntu 22.04/24.04 + Windows | rollout from **2026-11-18** | <https://github.com/actions/runner-images/issues/15253> |
| Android NDK: 28 removed, **30 (LTS) added**; installed set 27 (default) / 29 / 30 | from 2026-10-01 | <https://github.com/actions/runner-images/issues/14745> |
| Podman **downgraded** on Ubuntu 22.04/24.04 (5.8.4 → 3.4.4 / **4.9.3**); Ubuntu 26.04 keeps **5.7.0** and is the recommended target for Podman 5.x | rollout 2026-09-01 → 2026-09-06 | <https://github.com/actions/runner-images/issues/14642> |

Governing policies (why the dates above look like this):

* `-latest` always points at the newest **GA** OS image; migration is gradual over 1–2 months and
  users are told to pin an explicit version to avoid it —
  <https://github.com/actions/runner-images#latest-migration-process>
* GitHub supports at most **2 GA images + 1 beta** per OS and starts deprecating the oldest once a
  newer GA label ships — <https://github.com/actions/runner-images#image-deprecation-policy>
* Xcode: **one major per macOS version**, all minors of that major, patch versions *replaced*;
  only the three latest `major.minor` platform/simulator runtime sets per image —
  <https://github.com/actions/runner-images#support-policy>

Runner sizing we depend on: public-repo Linux x64 = 4 vCPU / 16 GB; macOS arm64 = 3-core M1 / 7 GB;
`ubuntu-slim` = 1 vCPU / 5 GB **container**, unprivileged, 15-minute job timeout
(→ unusable for our build/emulator/e2e jobs) —
<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>

---

## 2. Every `runs-on:` in `.github/workflows/*.yml` (at HEAD `bc72a1a`)

Today **and** after the `ubuntu-latest` migration, every line below resolves to the *same* image,
because all fifteen are pinned version labels. The "after" column answers "what would this become if
it were the rolling label instead", which is the risk the review flagged.

| File : line | Job | `runs-on` today | Resolves to today | Would resolve to if written as `-latest` |
|---|---|---|---|---|
| `android.yml:19` | `build` | `ubuntu-24.04` | Ubuntu 24.04 x64, image `20261129.29.1` | **Ubuntu 26.04** (since 2026-11-19) |
| `android.yml:89` | `emulator` | `ubuntu-24.04` | same | Ubuntu 26.04 |
| `apple-simulator.yml:30` | `apple-simulators` | `macos-26` | macOS 26.7.2 arm64, image `20261130.0538.1` | `macos-latest` = macOS 26 arm64 (same today; macOS 27 is `xcode-27` only) |
| `linux-core.yml:30` | `verify (linux/amd64)` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `linux-core.yml:156` | `standalone scaffold (AC-25)` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `linux-core.yml:202` | `e2e preview (AC-01)` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `linux-core.yml:263` | `console assets` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `linux-core.yml:286` | `binary <os>/<arch>` (5-way matrix) | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `linux-core.yml:356` | `agent workflow (AC-18)` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `oci-integration.yml:20` | `oci` | `ubuntu-24.04` | Ubuntu 24.04 (Podman 4.9.3) | Ubuntu 26.04 (Podman 5.7.0) |
| `qjs-wasm-build.yml:14` | `build` | `ubuntu-24.04` (was `ubuntu-latest` until `bc72a1a`) | Ubuntu 24.04 | **Ubuntu 26.04 — this is exactly what QJS-05 described** |
| `security.yml:26` | `secret scan (full history)` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `security.yml:58` | `Go vulnerability scan` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `security.yml:73` | `pnpm advisory audit` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |
| `security.yml:115` | `license audit + SBOM` | `ubuntu-24.04` | Ubuntu 24.04 | Ubuntu 26.04 |

Live confirmation of the labels actually used by CI today (job metadata, run `47408272883` /
`47408272771` / `47408272763` / `47408272844`, 2026-12-04T19:26Z): `labels=["ubuntu-24.04"]` for the
Linux and Android jobs, `Image: macos-26-arm64`, `Version: 20261130.0538.1`, `Xcode 26.6 / Build
version 17F113` for the Apple job, `Image: ubuntu-24.04` + `Version: 20261129.29.1` for the Linux
`verify` job. (`gh api repos/dbirks/smush/actions/runs/<id>/jobs`,
`https://api.github.com/repos/dbirks/smush/actions/jobs/<id>/logs`.)

Nothing we use is deprecated. The only deprecations in flight (`ubuntu-22.04`, `macos-15`) touch
labels that do not appear in our workflows, and neither has a brownout that affects us yet —
<https://github.com/actions/runner-images/issues/14254>,
<https://github.com/actions/runner-images/issues/15456>

`scripts/check-workflows.mjs` enforces SHA-pinned actions, `permissions`, `concurrency`, checkout
`persist-credentials`, no `${{ }}` in `run:`, and job `timeout-minutes` — but it has **no rule about
`runs-on`**, so image pinning is a convention protected only by review
(<https://github.com/dbirks/smush/blob/main/scripts/check-workflows.mjs>, rules 1–11).

---

## 3. Tool deltas that matter to us

### 3.1 Ubuntu 24.04 → Ubuntu 26.04 (readmes read from `main` on 2026-12-04: 24.04 = image
`20261129.29.1`, 26.04 = image `20261122.9.1`)

| Tool | ubuntu-24.04 | ubuntu-26.04 | Impact on Smush |
|---|---|---|---|
| OS / systemd | 24.04.5 LTS, systemd 255.4 | 26.04.1 LTS, systemd 259.9 | base change; kernel is already `7.0.0-1020-azure` on both (24.04 received the HWE kernel), so #14748's kernel table (6.17 vs 7.0) is stale — <https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md#L9>, <https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2604-Readme.md#L9> |
| **`/tmp`** | on the root disk | **tmpfs, `size=50%RAM` (~7.8 GB on 16 GB runners) + `usrquota`** | **The single biggest hazard.** `go build` writes its work dir to `/tmp`; our tests use `t.TempDir()` (264 call sites under `internal/`) and CI scripts use `mktemp -d` (`scripts/e2e-preview.sh:32`, `scripts/fetch-quickjs.sh:51`, `scripts/secret-scan.sh:15`, `third_party/qjs-wasm/build.sh` `QJS_WORK_DIR` default `/tmp/smush-qjs-build-$UID`). Reported failure mode: `compile: writing output: … disk quota exceeded` — <https://github.com/actions/runner-images/issues/14777> (workaround from a maintainer-thread comment: `sudo systemctl mask tmp.mount && sudo umount -l /tmp`) |
| Disk pressure during rollout | — | — | `ubuntu-latest` disk-space failures during the migration: <https://github.com/actions/runner-images/issues/15233>, <https://github.com/actions/runner-images/issues/15238> |
| Go (tool-cache) | 1.25.14, 1.26.11, 1.27.4 | 1.25.14, 1.26.11, 1.27.4 | **no delta** (both have our `go 1.27.4` from `go.mod:3` since the 2026-11-18 change) — <https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md>, …/Ubuntu2604-Readme.md, <https://github.com/actions/runner-images/issues/15253> |
| Go (default `go` on `PATH`) | 1.26.\* (was 1.24 before 2026-11-18) | 1.26.\* | a job without `actions/setup-go` runs 1.26 with `GOTOOLCHAIN=auto` → uncached download of 1.27.4 (QJS-05). Verified cache hit *with* setup-go: `Found in cache @ /opt/hostedtoolcache/go/1.27.4/x64` → `Successfully set up Go version 1.27.4` (job `145304566800` log) |
| Node (image default) | 22.23.5 (npm 10.9.9) | **24.22.3 (npm 11.19.1)** | masked for us: `actions/setup-node` pins `node-version: "26"` and hits the cache (`/opt/hostedtoolcache/node/26.13.1/x64`) |
| Node (cached) | 22.23.5, 24.22.3, 26.13.1 | 22.23.5, 24.22.3, 26.13.1 | no delta |
| pnpm / corepack | **not preinstalled** (npm+yarn only); corepack not used | same | `pnpm/action-setup@v6.1.1` installs the exact `packageManager` version as a native binary: `Switching pnpm from v12.17.0 to v12.26.0… Downloading @pnpm/exe.linux-x64@12.26.0 … Successfully updated pnpm to v12.26.0` (job `145304566800`). Image-independent |
| JDK (image) | 8.0.514, 11.0.33, **17.0.21 (default)**, 21.0.13, 25.0.5 | 11.0.33, 17.0.21, 21.0.13, **25.0.5 (default)** — **JDK 8 removed** | masked: `android.yml` uses `distribution: temurin`, `java-version: '21'` → `Version: 21.0.13+2` (job `145304566958`), the same build on both images. Don't rely on `$JAVA_HOME` |
| Android SDK | cmdline-tools **12.0**, build-tools 34.0.0/35.0.0/35.0.1/36.0.0/36.1.0/37.0.0, platforms 34…37.2-beta3, platform-tools 37.0.3, SDK CMake 3.31.5 + 4.1.2, NDK 27.3.13750724 (default) / 29.0.14206865 / 30.0.16248370 | **cmdline-tools 20.0** (bump to 22.0 requested: #14676), everything else identical | our workflow installs `platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2` via `$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager`, and `clients/android/*/build.gradle.kts` pins `ndkVersion = "30.0.16248370"`, `buildToolsVersion = "37.0.0"` — all present on both images |
| Android emulator | **not in the image** on either release | same | `reactivecircus/android-emulator-runner@v2.38.0` installs it at run time: `Installing latest emulator.` + `sdkmanager --install emulator --channel=0`, `system-images;android-35;default;x86_64`, then `Android emulator version 37.3.10.0 (build_id 16970787)` (job `145304566958`). So emulator version follows the SDK channel, not the image |
| KVM | x64 `/dev/kvm` available; Linux runners officially support Android hardware acceleration | x64 same, **but `/dev/kvm` is missing on `ubuntu-26.04-arm`** | keep the emulator job on x64; do not switch it to `-arm`. Open AWS-hosted KVM defect (`VM entry … hardware error 0x7`) affects the emulator job today — <https://github.com/actions/runner-images/issues/14549>, <https://github.com/actions/runner-images/issues/15441>, <https://docs.github.com/en/actions/reference/runners/github-hosted-runners> |
| Emulator image regression (24.04) | image `20260726.254.1` broke input injection / accessibility-tree exposure; GitHub rolled the image back | — | precedent for why a pinned label still needs `RUNNER_IMAGE` version evidence — <https://github.com/actions/runner-images/issues/14482> |
| sqlite | `sqlite3` / `libsqlite3-dev` **3.45.1** | **3.46.1** | low: we vendor SQLite in Go (`modernc.org/sqlite v1.64.0`, `go.mod:16`); only `scripts/perf-server.sh` (a dev script) calls the CLI |
| glibc / OpenSSL headers | locales 2.39, `libssl-dev` 3.0.13 | locales **2.43**, `libssl-dev` **3.5.5** | low for us (`CGO_ENABLED=0` everywhere, `linux-core.yml:23`) but changes any cgo or native addon |
| GCC / Clang | GCC 12.4/13.3/14.2, Clang 16/17/18 | GCC **13.4/14.3/15.2**, Clang **20/21/22** | none for Go/wasm (wasi-sdk clang is pinned by URL+sha256 in `build.sh`) |
| **host CMake** | **3.31.6** | **4.5.1** | matters for `third_party/qjs-wasm/build.sh` (`cmake -G Ninja … -DCMAKE_POLICY_VERSION_MINIMUM=3.10`): a different host CMake can change link flags/codegen and therefore the byte-reproducible `qjs.wasm`. The manifest now records it, but the pin does not |
| Ninja | 1.13.2 | 1.13.2 | no delta |
| Docker | Docker Client/Server **28.0.4**, Compose 2.38.2 | Docker Client/Server **29.4.2**, Compose 5.1.3 | none today — no `docker` step in any workflow (grep over `.github/workflows` + `Makefile`) |
| **Podman** | **4.9.3** (deliberate downgrade from 5.8.4, completed 2026-09-06) | **5.7.0** | `oci-integration.yml` asserts rootless Podman and runs `go test -tags oci`; today that gate passes on 4.9.3 (`ok github.com/dbirks/smush/internal/backend/oci 21.562s`, job `145304566880`). GitHub explicitly recommends moving Podman-5.x users to 26.04 — <https://github.com/actions/runner-images/issues/14642> |
| Chrome / Chromium (image) | Chrome 158.0.8127.88, Chromium 158.0.8127.0 | Chrome 158.0.8127.36, Chromium 158.0.8127.0 | irrelevant to e2e: Playwright 1.65.2 downloads its own browser (`chromium` rev `1255`, `browserVersion 159.0.8154.6`, `node_modules/.pnpm/playwright-core@1.65.2/…/browsers.json`) |
| **Playwright on 26.04** | host platform `ubuntu24.04-x64` (officially supported) | host platform **`ubuntu26.04-x64`**, also marked `isOfficiallySupportedPlatform` with its own `--with-deps` package list | Playwright 1.65.2 *does* know Ubuntu 26.04 (`playwright-core/lib/coreBundle.js` maps major ≥26 → `ubuntu26.04` and ships `deps["ubuntu26.04-x64"]`/`-arm64`), so `playwright install --with-deps chromium` should work; still validate once on a branch. Known 26.04-only Playwright defect is WebKit-only: <https://github.com/microsoft/playwright/issues/43604> |
| `ubuntu-slim` | 1 vCPU container, unprivileged, 15-min timeout | — | not a migration target for the build/e2e/emulator jobs — <https://docs.github.com/en/actions/reference/runners/github-hosted-runners> |

### 3.2 macOS: `macos-26` vs `macos-15` vs the new `xcode-27` image

| Fact | Value | Source |
|---|---|---|
| `macos-26` arm64 (our label) | macOS 26.7.2 (25G332), image `20261130.0538.1`, 3-core M1 / 7 GB | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md#L10-L13>, <https://docs.github.com/en/actions/reference/runners/github-hosted-runners> |
| Xcode installed on `macos-26` | 26.0.1 (17A400), 26.1.1 (17B100), 26.2 (17C52), 26.3 (17C529), 26.4.1 (17E202), 26.5 (17F42), **26.6 (17F113, default)** — one major, all minors; patches get replaced | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>, <https://github.com/actions/runner-images#support-policy> |
| Simulator runtimes on `macos-26` | iOS 26.2 / 26.4 / **26.5**; watchOS 26.2 / 26.4 / **26.5** (three `major.minor` sets kept) | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md> |
| Watch devices on watchOS 26.x | SE 3 (40/44 mm), **Series 11 (42/46 mm)**, **Ultra 3 (49 mm)** — matches `apple-simulator.yml`'s `"Series 11"` preference | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md#L231-L233> |
| `xcode-27` image | macOS **27.0.1**, image `20261123.0387.2`, **arm64 only**, Xcode 27.0 / **27.1 (default)** / 27.2, runtimes iOS 27.0/27.1/27.2 and watchOS 27.0/27.2 only → **no Series 11, no Ultra 3** (SE 3, Series 12, Ultra 4). Labels `xcode-27`, `xcode-27-xlarge`; **not** `macos-latest` | <https://github.com/actions/runner-images/blob/main/images/macos/xcode-27-arm64-Readme.md#L9-L12>, <https://github.com/actions/runner-images#available-images> |
| macOS images' Node/Go/Java | `macos-26`: default Node **24.22.3**, cached Node **22.23.5 + 24.22.3 only (no 26)**, cached Go 1.25.14/1.26.11/1.27.4, Java **21 default** (+11/17/25), Cmake **4.5.1**, Ninja 1.13.2, Kotlin 2.4.21, no Podman | <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md> |
| Consequence we already pay | `apple-simulator.yml:603-607` asks for Node `26`, which is *not* in the macOS tool-cache → `Acquiring 26.14.0 - arm64 from https://github.com/actions/node-versions/releases/download/26.14.0-…/node-26.14.0-darwin-arm64.tar.gz` at run time (job `145307166394`); it is `if: always()` + `continue-on-error: true`, so a download hiccup only loses the conformance report | job log, <https://github.com/dbirks/smush/actions/runs/47408272844> |
| Go on macOS | cached Go 1.27.4 present; setup-go hits it: `Found in cache @ /Users/runner/hostedtoolcache/go/1.27.4/arm64` | job `145307166394` log, <https://github.com/actions/runner-images/issues/15253> |
| `macos-15` | being deprecated 2027-08-02, retired 2027-11-29; we never select it | <https://github.com/actions/runner-images/issues/15456> |

---

## 4. What would actually break for us on Ubuntu 26.04

1. **`/tmp` becomes a ~7.8 GB quota'd tmpfs** — Go builds, all `t.TempDir()` tests, `make e2e-preview`
   (`scripts/e2e-preview.sh:32`), `scripts/fetch-quickjs.sh`, and the qjs build's `QJS_WORK_DIR`
   default all write there. Expected symptom: `disk quota exceeded` / flaky ENOSPC in the `verify`,
   `e2e-preview` and `agent-workflow` jobs
   (<https://github.com/actions/runner-images/issues/14777>).
2. **Podman 4.9.3 → 5.7.0** for `oci-integration.yml`. Direction is favourable (5.x is the version
   the ecosystem targets and the image provider recommends), but the rootless gate + `go test -tags
   oci` evidence is recorded against 4.9.3 today, so it must be re-run on 26.04 before switching
   (<https://github.com/actions/runner-images/issues/14642>).
3. **Host CMake 3.31.6 → 4.5.1** for `third_party/qjs-wasm/build.sh`, which changes the
   reproducibility baseline that QJS-06 is about; `build-manifest.txt` would show the drift but the
   double-build `cmp` gate compares only same-image runs.
4. **Emulator job on arm64 would lose KVM** (`ubuntu-26.04-arm` has no `/dev/kvm`); the x64 job is
   also exposed to an unresolved AWS multi-cloud KVM defect that exists on 24.04 already
   (<https://github.com/actions/runner-images/issues/14549>, …/issues/15441).
5. **No Playwright blocker**: Playwright 1.65.2 supports `ubuntu26.04-x64` as an officially supported
   host platform and downloads its own Chromium, so `--with-deps chromium` is a validation item, not a
   known break (source check above; <https://github.com/microsoft/playwright/issues/43604> is WebKit-only).
6. Rollout-period noise is real: disk-space reports during the `ubuntu-latest` migration
   (<https://github.com/actions/runner-images/issues/15233>) — another reason to keep 24.04 while it
   is supported.

---

## 5. Recommended pins (with reasons)

| # | Recommendation | Why |
|---|---|---|
| R-1 | **Keep all fourteen Linux `runs-on:` values as `ubuntu-24.04`.** No job moves to `ubuntu-latest`. | `ubuntu-latest` already means 26.04 (#14748) and 24.04 has **no** deprecation announcement; a rolling label would silently apply the `/tmp` tmpfs, Podman 5.7.0 and CMake 4.5.1 changes above. GitHub's own guidance is to pin the OS version to avoid migration (<https://github.com/actions/runner-images#latest-migration-process>) |
| R-2 | Keep `qjs-wasm-build.yml` on `ubuntu-24.04` **plus** `actions/setup-go` with `go-version-file: go.mod` (both already done in `bc72a1a`); additionally pass `QJS_WORK_DIR="$RUNNER_TEMP/qjs-work"` and consider `TMPDIR="$RUNNER_TEMP/tmp"` | closes the last rolling-label use in the repo; `$RUNNER_TEMP` is under the workspace on the root disk, so the ~114 MiB wasi-sdk + ~106 MiB binaryen tarballs, their extracted trees and the CMake build never depend on tmpfs size/quota, and the workflow keeps working unchanged if the job ever moves to 26.04 (`third_party/qjs-wasm/build.sh:9`) |
| R-3 | Before any job moves to 26.04, add `env: TMPDIR: ${{ runner.temp }}/tmp` (and `GOTMPDIR` if cgo is ever enabled) at job level, or `sudo systemctl mask tmp.mount` + `sudo umount -l /tmp` as one documented step | keeps `t.TempDir()`, `mktemp -d` and `go build` on the root disk; this is the maintainer-endorsed workaround in #14777 |
| R-4 | Move `oci-integration.yml` to 26.04 **first** among the Linux jobs, and only after a branch run shows the rootless gate plus `go test -tags oci ./internal/backend/oci/...` green on Podman 5.7.0; record the run id in `docs/STATUS.md` | it is the one job whose behaviour materially improves with the image (Podman 5.x), and its gate is self-verifying |
| R-5 | Treat the emulator job as x64-only and keep `api-level: 35` / `arch: x86_64`; do not adopt `ubuntu-26.04-arm` | `/dev/kvm` is missing on 26.04-arm (#14549); Android hardware acceleration is documented for Linux x64 runners |
| R-6 | Keep `android.yml`'s explicit `sdkmanager` list (`platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2`) and `distribution: temurin` / `java-version: '21'`; do not rely on the image default JDK | the image default JDK differs between 24.04 (17) and 26.04 (25) and JDK 8 disappears on 26.04; the explicit set exists on both images, and `clients/android/**/build.gradle.kts` already pins NDK 30 / build-tools 37 |
| R-7 | Keep `apple-simulator.yml` on **`macos-26`** (not `macos-latest`) and keep the explicit `sudo xcode-select -s /Applications/Xcode_26.6.app` | `macos-latest` is macOS 26 arm64 today but is defined as "newest GA", and macOS 27 already ships under `xcode-27` (#14167, #15397, README label table). On `xcode-27` there are no watchOS 26.x runtimes and **no Apple Watch Series 11 / Ultra 3**, which the workflow's device preference list expects |
| R-8 | If `xcode-27` is ever adopted, update in the same change: the `xcode-select` path (27.1), the device preference lists (`Series 12`/`Ultra 4`, `iPhone 18 Pro`), and re-check the `watchos`/`iOS` runtime discovery sort | `<https://github.com/actions/runner-images/blob/main/images/macos/xcode-27-arm64-Readme.md>` simulator table; Xcode policy is one major per macOS version, so 26.x cannot stay on a macOS 27 image (<https://github.com/actions/runner-images#support-policy>) |
| R-9 | Make the Node-26 download on macOS non-fatal *and* cheap: either pin `node-version: 24` (cached on `macos-26`) for the conformance-report step, or keep 26 and accept the download | Node 26 is not in the macOS tool-cache, so the step fetches it every run (job `145307166394`), while it is cached on Ubuntu |
| R-10 | Pin host `cmake`/`ninja` for the wasm build if byte-level reproducibility is going to be claimed (e.g. `pipx install cmake==4.1.2 ninja==1.13.2`, or a `RUNNER_IMAGE` assertion in the job), instead of trusting the image | QJS-06: CMake is 3.31.6 on 24.04 and 4.5.1 on 26.04, and READMEs are updated only after weekly deployments (<https://docs.github.com/en/actions/reference/runners/github-hosted-runners#preinstalled-software-for-github-owned-images>) |
| R-11 | Add a cheap `runs-on` rule to `scripts/check-workflows.mjs` (every `runs-on` must be an explicit `ubuntu-<ver>` / `macos-<ver>` label; reject `*-latest` and `ubuntu-slim` for jobs with `steps`) | today the policy checker enforces pins for *actions* but nothing protects the *image* pins; R-1/R-7 would otherwise be review-only conventions |
| R-12 | Re-check the announcement list before each quarterly toolchain refresh: `gh api 'search/issues?q=repo:actions/runner-images+label:Announcement+created:>YYYY-MM-01'` | the two dates that will bite us next are the first announcement of `ubuntu-24.04` deprecation (policy: oldest GA retires when a newer GA label ships) and any `macos-latest`/`macos-26` announcement (<https://github.com/actions/runner-images#image-deprecation-policy>) |

---

## 6. Evidence / how to reproduce

```bash
# labels + image versions actually used by our CI today
gh api "repos/dbirks/smush/actions/runs?per_page=100" --jq '.workflow_runs[] | "\(.name) \(.id)"'
gh api repos/dbirks/smush/actions/runs/47408272771/jobs --jq '.jobs[] | "\(.name) \(.labels)"'
curl -sL -H "Authorization: Bearer $(gh auth token)" \
  "https://api.github.com/repos/dbirks/smush/actions/jobs/145304566800/logs" \
  | grep -aE "Image:|Version: |Found in cache|Switching pnpm|Acquiring"
# image inventories
gh api repos/actions/runner-images/contents/images/ubuntu/Ubuntu2404-Readme.md --jq .content | base64 -d
gh api repos/actions/runner-images/contents/images/ubuntu/Ubuntu2604-Readme.md --jq .content | base64 -d
gh api repos/actions/runner-images/contents/images/macos/macos-26-arm64-Readme.md --jq .content | base64 -d
gh api repos/actions/runner-images/contents/images/macos/xcode-27-arm64-Readme.md --jq .content | base64 -d
# announcements
gh api -X GET search/issues -f q='repo:actions/runner-images is:issue label:Announcement' \
   -f per_page=30 -f sort=created -f order=desc --jq '.items[] | "\(.number) \(.created_at) \(.title)"'
# Playwright's own OS support table (installed dependency, not a search result)
node -e "const s=require('fs').readFileSync('node_modules/.pnpm/playwright-core@1.65.2/node_modules/playwright-core/lib/coreBundle.js','utf8');console.log(/ubuntu26\.04/.test(s))"
```

Not verified here (stated explicitly so nobody over-reads this note): we did not run any Smush job on
`ubuntu-26.04` or `xcode-27`; all Ubuntu 26.04 / macOS 27 statements above are from GitHub's own
images, announcements, and third-party issue reports, not from observed CI on those images in this
repository.
