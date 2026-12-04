# Apple CI: `macos-26` / Xcode 26.6 → `xcode-27` / Xcode 27.2 — migration plan (research only)

Read-only research note. **No workflow file was edited** (`git status` shows only this file for my
scope; other workers have unrelated edits in flight). Facts gathered **2026-12-04 (UTC)** by reading
`actions/runner-images@main` (readmes, toolsets, issues) with `curl`/`gh api`, Apple's own release
notes and system-requirements page, and Swift project docs; URLs inline. **I have no Mac and no
runner access: everything about how our suites behave under Xcode 27 is inferred or explicitly
marked unverified.** Companion notes (same repo, older): `docs/research/macos-runners-2026-12.md`,
`docs/research/macos-runner-xcode-2026-12.md`, `docs/research/toolchain-recheck-2026-12-04.md`.

Files read: `.github/workflows/apple-simulator.yml`, `clients/apple/project.yml`,
`clients/apple/Packages/SmushCore/Package.swift`, `clients/apple/{Watch,Phone}/Info.plist`,
`clients/apple/scripts/sync-engine.sh`, `scripts/fetch-quickjs.sh`.

---

## 1. Baseline today (what must keep working after the move)

`.github/workflows/apple-simulator.yml`, job `apple-simulator` (the only Apple job):

| Item | Current value | Line (as read 2026-12-04) |
|---|---|---|
| Runner label | `runs-on: macos-26` (arm64, macOS 26.7.2) | 30 |
| Job timeout | `timeout-minutes: 75` (healthy runs ≈ 15 min) | 32 |
| Xcode selection | `sudo xcode-select -s /Applications/Xcode_26.6.app` (image default; no existence guard) | 39–44 |
| Native engine sources | `./scripts/fetch-quickjs.sh` + `./clients/apple/scripts/sync-engine.sh` (vendored QuickJS-NG amalgamation → `CQuickJS`, built by clang) | ~46–50 |
| Project generator | pinned **XcodeGen 2.49.0** release zip, sha256-verified, then `xcodegen generate` | ~52–80 |
| Simulator choice | python3 heredoc: newest watchOS/iOS runtime, substring prefs `["Series 11","Series 10","SE 3","Ultra","Apple Watch"]` / `["iPhone 17","iPhone 16","iPhone"]`; exports `WATCH_SIM_UDID` / `IOS_SIM_UDID` | 79, 111, 116 |
| Test servers | two **Go** binaries (`go build ./scripts/livetls`, `./scripts/testserver`) + throwaway **self-signed EC** certs made with the image's **default `openssl` CLI** | ~130–230 |
| Suites | `SmushCoreTests` on iOS, `SmushCoreTests` on watchOS (8 URLProtocol-mock classes skipped), `OutboxProcessKillTests` two-phase host-**SIGKILL** handshake on Phone **and** Watch, `SmushWatchUITests`, `SmushPhoneUITests`, Release builds + fixture/flag exclusion, xcresult → JSON → conformance report → artifacts | — |
| Evidence steps | flaky-repetition report (jq or python3), `xcresulttool export attachments`, `upload-artifact` | — |

Deployment floors (authoritative sources — `Info.plist` carries **no** `MinimumOSVersion`; XcodeGen
sets it): **watchOS 10.0 / iOS 17.0** — `clients/apple/project.yml` (`options.deploymentTarget`,
per-target `deploymentTarget`) and `clients/apple/Packages/SmushCore/Package.swift`
(`.watchOS(.v10), .iOS(.v17), .macOS(.v14)`, `swift-tools-version: 6.0`). Swift language version
`6.0` (`project.yml` `settings.base.SWIFT_VERSION`). No `TREAT_WARNINGS_AS_ERRORS`, no
`SWIFT_UPCOMING_FEATURE`, no `SWIFT_STRICT_CONCURRENCY` override anywhere in `clients/apple` — i.e.
Swift 6 mode already implies `StrictConcurrency=complete` for `SmushCore` (tools-version ≥ 6.0).

The brief asked about "watchOS 9 / iOS 16 floors": **we do not have them** (§6 covers the question anyway).

---

## 2. Target image facts (all verified against `main` today)

**Exact label.** `runs-on: xcode-27` (arm64 only; there is **no** Intel/large variant and no
`macos-27` GA label). `xcode-27-xlarge` is the larger-runner sibling.
Sources: label table <https://github.com/actions/runner-images/blob/main/README.md> (row
"Xcode 27 / arm64 / `xcode-27` or `xcode-27-xlarge`"), GA announcement #15397
<https://github.com/actions/runner-images/issues/15397> ("the runner labels and image configuration
are unchanged" — preview → GA), changelog
<https://github.blog/changelog/2026-09-10-xcode-27-runner-image-now-runs-on-macos-27/> (same labels,
new base OS) and <https://github.blog/changelog/2026-10-15-xcode-27-runner-image-generally-available/>.
Specs are identical to our current tier — 3-core M1 / 7 GB / 14 GB, per
<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>, which lists
`macos-latest, macos-15, macos-26, xcode-27` in one row — so this move changes neither cost class
nor capacity tier. Note macOS runners get *private-repo* specs of 4-core/14 GB on Intel only; arm64
stays 3/7/14.

**Image / OS.** `xcode-27-arm64/20261123.0387.2`, macOS **27.0.1 (26A434)**, Darwin 27.0.0,
Clang/LLVM **21.0.0**, Xcode CLT 27.2.0.0.1792721180, Python 3.15.2, jq 1.8.2, Go tool-cache
1.25.14/1.26.11/**1.27.4**, Node cache 22/24 (**no 26**), Ruby 3.4.13, Bash 3.2.57.
<https://raw.githubusercontent.com/actions/runner-images/main/images/macos/xcode-27-arm64-Readme.md>

**Xcodes** (<https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-xcode-27.json>):

| Version | Build | Path | Note |
|---|---|---|---|
| 27.2 | `27B52` | `/Applications/Xcode_27.2.app` | newest GA patch; **not** the default |
| 27.1 | `27A9275` | `/Applications/Xcode_27.1.app` | **image default**, symlinked to `/Applications/Xcode.app` |
| 27.0 | `27A266a` | `/Applications/Xcode_27.app` | path is `Xcode_27.app`, *not* `Xcode_27.0.app` (symlinks `27.0`, `27.0.0`) |

`install_runtimes: "default"` for all three. **No 27.3 GA** — only betas, currently requested to be
re-added (#15449, open 2026-12-02). Per the README support policy (one Xcode *major* per macOS
image, all minors, patch versions replaced) the image moves to **Xcode 27.3 GA** when Apple ships
27.3, and will eventually be superseded by an `xcode-28` image on macOS 28.

**Simulator runtimes and device names (watch/iOS 27).** Readme "Installed SDKs" + "Installed
Simulators" tables:

* SDKs: `iphoneos27.2`/`iphonesimulator27.2`, `watchos27.2`/`watchsimulator27.2` (Xcode 27.2);
  `…27.0` SDKs also serve 27.1. **No 26.x SDKs, no 26.x runtimes on the image.**
* Runtimes: **iOS 27.0, iOS 27.1, iOS 27.2**; **watchOS 27.0 and watchOS 27.2 only** (no watchOS 27.1).
* iOS devices (27.0 and 27.2): `iPhone 17`, `iPhone 17e`, `iPhone 18 Pro`, `iPhone 18 Pro Max`,
  `iPhone Air`, `iPhone Duo` (27.1/27.2), iPads. → our `"iPhone 17"` preference still matches, and
  runtime-descending discovery lands on **iOS 27.2 / iPhone 17** (first name in the runtime's list).
* watchOS devices (27.0 and 27.2): `Apple Watch SE 3 (40mm)`, `SE 3 (44mm)`,
  **`Apple Watch Series 12 (42mm)`**, **`Series 12 (46mm)`**, **`Apple Watch Ultra 4 (49mm)`**.
  → **`Series 11` and `Ultra 3` are gone** (they exist only on the 26.x runtimes, which the image
  does not carry). With the *current* preference list, `SE 3` would win → a silent, undesired
  device change. See §3 step 2.
* Older runtimes are not pre-installed but can be downloaded per job (`xcodebuild -downloadPlatform`);
  that path is currently broken on this image (#15374, §7 R1).

**OpenSSL 3 → 4.** #14856 <https://github.com/actions/runner-images/issues/14856> (opened
2026-10-06, **closed 2026-11-30** with "OpenSSL 4 is now default on XCode 27 and macOS 26 images"):
the unversioned `openssl` CLI became OpenSSL 4.x on macOS 26 (intel+arm64) **and** Xcode 27 arm64;
OpenSSL 3 stays available at the versioned Homebrew prefix. Readme: `OpenSSL 4.1.0 23 Oct 2026`
default, `OpenSSL (openssl@3) 3.5.9 … available on /opt/homebrew/opt/openssl@3/bin/openssl`.
**Consequence for us: this is not a new risk created by the migration — `macos-26` already flipped.**
Our cert step (`openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 … -config …
-extensions v3_req`, then `x509 -pubkey | pkey -outform der | dgst -sha256 -binary | base64`) runs
unchanged on OpenSSL 4.1.0: reproduced verbatim from the workflow on this box (Linux,
`openssl version` = `OpenSSL 4.1.0 23 Oct 2026`) — cert generated, SAN `IP Address:127.0.0.1`,
`ecdsa-with-SHA256`, SPKI pin emitted in the exact `sha256:<base64>` shape the workflow asserts.
So the cert *generation* is OpenSSL-4 safe. What I cannot verify: whether **watchOS 27 / iOS 27
`URLSession` + TLS** still accepts our self-signed pinned-leaf setup (LiveTLSTests) — the client
side there is Apple's Network.framework, not the runner's OpenSSL (§7 R4). Optional belt-and-braces
if we ever need the old CLI: prepend `/opt/homebrew/opt/openssl@3/bin` to `PATH` in that step.

**XcodeGen.** Our pin, **2.49.0** (2026-11-25), is still the newest release
(<https://api.github.com/repos/yonaskolb/XcodeGen/releases/latest>), so no compatibility pressure.
Releases <https://github.com/yonaskolb/XcodeGen/releases>: 2.47.0 added the `xcode27_0`
`projectFormat` (`objectVersion = 110`) and made `options.xcodeVersion` default to 16.0; 2.48.0
requires macOS ≥ 14 and Swift ≥ 6.1 *to build XcodeGen* (irrelevant — we run the released binary,
and a universal zip runs fine on arm64 macOS 27) and added *opt-in* `options.projectFileFormat: xcproj`
(JSON project format, writes `project.xcproj`); 2.49.0 (ours) adds unknown-spec-key warnings and a
`requiresObjCLinking` default change that only affects static frameworks. We generate plain
`project.pbxproj` and have no framework targets, so **2.49.0 needs no change for Xcode 27**; do not
adopt `projectFileFormat: xcproj` (experimental, "some custom project/target attributes can't be
stored in this format", and `xcodegen --project` round-tripping is new). Related upstream discussion:
<https://github.com/yonaskolb/XcodeGen/issues/1655>. Watch item: XcodeGen 2.47.0+ generated schemes
default to `buildArchitectures: matchRunDestination`, already in effect on today's green runs —
nothing to do, but it means scheme-level arch resolution follows the destination we pass.

**Does Xcode 27 still support our floors?** Yes — see §6.

---

## 3. Step-by-step diff plan

Ordered so that each PR is independently revertable and the risky part lands on a branch run, not
on `main`. `apple-simulator.yml` line anchors are from the state above; re-anchor by name.

### Step 0 — freeze a reference (no diff)
Before touching anything, record a green `main` run's: selected simulators (the `Discover available
iOS and watchOS simulators` step output), per-step durations, and the flaky-test section of the job
summary. That is the comparison baseline for step 2/3 and the only cheap way to tell a toolchain
regression from our usual simulator flake (`docs/research/ci-flakes.md`,
`docs/research/macos-sim-launch-timeouts.md`).

### Step 1 — PR A: make discovery Xcode-27-proof (runs and is *behaviour-neutral* on `macos-26`)

Two edits in the python3 heredoc (lines 111 and 116). Adding the new names **first** keeps
`macos-26` behaviour identical (Series 12 / iPhone 18 Pro do not exist there, so those entries never
match) while making the future label switch land on the device we actually want:

```diff
-          watch = pick_device("watchOS", ["Series 11", "Series 10", "SE 3", "Ultra", "Apple Watch"])
+          watch = pick_device("watchOS", ["Series 12", "Series 11", "SE 3", "Ultra", "Apple Watch"])
```
```diff
-          ios = pick_device("iOS", ["iPhone 17", "iPhone 16", "iPhone"])
+          ios = pick_device("iOS", ["iPhone 18 Pro", "iPhone 17", "iPhone 16", "iPhone"])
```

Rationale: keep `iPhone 17` ahead of `iPhone 17e`/`Air` (name-substring matching means `"iPhone 17"`
already matches `iPhone 17 Pro` on 26.x — today's run picks `iPhone 17 Pro`; on 27.x the 27.2 list
contains no `Pro`, so `iPhone 17` is selected). Keep `"Apple Watch"` as the last-resort entry.

Also in PR A (optional, low risk, genuinely useful given §7 R1): have the same step print a one-line
`xcrun simctl list runtimes` digest plus the resolved SDK versions, so a runtime-visibility or
duplicate-runtime problem is visible in the log before tests start, and fail with the existing
`BLOCKED:` message if the chosen runtime has no available device.

### Step 2 — PR B: the actual move (branch → experimental run → `main`)

```diff
     runs-on: macos-26
+    runs-on: xcode-27
```

```diff
       - name: Select pinned Xcode
         run: |
-          sudo xcode-select -s /Applications/Xcode_26.6.app
+          test -d /Applications/Xcode_27.2.app || { echo "Xcode_27.2.app missing on this image" >&2; exit 1; }
+          sudo xcode-select -s /Applications/Xcode_27.2.app
           xcodebuild -version
           swift --version
```

The existence guard is new and deliberate: on `macos-26` the pinned path existed *and* was the image
default, so a missing path was impossible. On `xcode-27` our pin (27.2) is **not** the default
(27.1), patch swaps are automated per the README policy, and 27.3 GA will eventually replace the
27.2 *slot* — better to fail in 5 seconds with a clear message than inside `xcodebuild`.

Keep the `xcode-select` mechanism rather than switching to a per-step `DEVELOPER_DIR` env: it is one
line, already proven here, and the guard makes it fail loudly. (If we later want DEVELOPER_DIR, use
`DEVELOPER_DIR=/Applications/Xcode_27.2.app/Contents/Developer` as *job-level* `env:` so every step,
including `simctl` and both Go-built servers' children, inherits it — that is a separate,
independently reviewable change.)

**No other step changes are required by the move itself**: the XcodeGen install/verify step,
`xcodegen generate`, the Go setup (`go-version-file: go.mod` → 1.27.4, which is in the image
tool-cache anyway), both test servers, all `xcodebuild test` flag sets (`-test-timeouts-enabled`,
`-retry-tests-on-failure`, `-skip-testing:`, `-resultBundlePath`), the Release `generic/platform=*`
builds, the flaky-report steps (`xcresulttool get test-results tests` + jq/python), the screenshot
export and the uploads are all Xcode-26-shaped and expected to be Xcode-27-shaped too. Do **not**
pre-emptively bump XcodeGen, add `-downloadPlatform`, or restructure the kill-handshake step.

Nothing in PR B additionally echoes the chosen Xcode into the job env; if a later change adopts
`DEVELOPER_DIR`, make it job-level `env:` so `simctl` and the Go-built servers' children inherit it.

### Step 3 — run it on a branch, and what must be green before merge
`workflow_dispatch` the branch (the workflow already supports it) and require:

1. `Select pinned Xcode` prints `Xcode 27.2 / 27B52` and Swift 6.4.x.
2. `Discover …` prints watchOS **27.2** + `Apple Watch Series 12 (46mm)` and iOS **27.2** + `iPhone 17`
   (or `iPhone 18 Pro` if you prefer that ordering — pick one and record it).
3. Both TLS suites: `LiveTLSTests` (watch + phone) and the replay/`RealServerReplayTests` phases pass
   → proves cert pinning + ATS + TLS still work against OS 27 network stacks.
4. `SmushCoreTests` on iOS and watchOS pass, and the **skip list is still right**: the step carries 8
   `-skip-testing:SmushCoreTests/…` entries (the comment above it says "seven classes" and predates
   the `RealServerReplayTests` skip — 8 is the current truth). Verify each still behaves the same on
   watchOS 27 (the 27/27.2 notes say nothing about watchOS `URLProtocol` routing; if a class now
   *passes*, removing it from the skip list is a follow-up, not a blocker).
5. `Verify outbox recovery after process kill on Phone and Watch` passes on **both** targets. This is
   the step most exposed to a macOS 27 / Xcode 27 `testhost` behaviour change: it depends on
   xcodebuild printing one of `Restarting after unexpected exit, crash, or test timeout` /
   `terminated (by|with|due to) signal 9`, and on phase 1 being recorded as exactly one *Failed*
   repetition. If the wording moved, fix the two `grep -Eiq` patterns in that step (and keep the
   `Expected SIGKILL` negative assertion) — do not relax the jq assertions.
6. UI suites pass with the **new** watch device; screenshots in the uploaded artifact should be
   eyeballed once (Series 12 46 mm vs Series 11 46 mm geometry; the tests are element-based, not
   coordinate-based — `clients/apple/Tests/WatchUITests`).
7. The Release build step still finds no `fixture-*` resources and no `-Smush*` debug flags, i.e. the
   Xcode-27 build phase ordering didn't defeat our `EXCLUDED_SOURCE_FILE_NAMES` + post-build strip
   (RR7-001/RR8-003).
8. Job duration within ±50 % of baseline (do not change `timeout-minutes: 75` in the same PR).

Run the dispatch **twice** (and ideally three times) — one green run on this image is not evidence
given R1 below.

### Step 4 — PR C (only if R1 bites): runtime hygiene / stability addenda
Candidate mitigations, each to be validated on a branch before adoption:
* boot/erase retry wrapper around the watch `xcrun simctl boot` + `bootstatus -b` step (mirroring
  what the phone step already does), or `-t` timeout + one retry, since the existing research already
  documents launch timeouts (`docs/research/macos-sim-launch-timeouts.md`);
* a preflight that fails fast when `xcrun simctl list runtimes -j` shows two entries for the
  selected runtime build, one of them unusable (#14946 pattern);
* *not* recommended: downloading 26.x runtimes per job (currently broken, #15374) and pinning an
  image version (GitHub gives no supported way to pin a macOS image build in `runs-on`).

### Step 5 — housekeeping after the move is green
* Update `docs/STATUS.md` evidence line + the two older research notes with a "superseded by
  `docs/research/xcode27-migration.md`" pointer (never delete evidence).
* `scripts/license-audit-native.mjs` parses the XcodeGen URL out of the workflow (line 175); unchanged
  in PRs A–B, so no action — but it *is* the thing that breaks if anyone bumps XcodeGen without
  updating the URL and the sha256 together.
* Monitoring (monthly-ish, one command):
  `gh api "repos/actions/runner-images/issues?labels=Announcement&state=open&per_page=40" --jq '.[] | "\(.number) \(.created_at[:10]) \(.title)"'`
  — react to: `macos-26` deprecation, Xcode 27.3 GA on `xcode-27`, any `xcode-28`/`macos-28` preview,
  and new simulator-runtime issues on `xcode-27-arm64`. For planning precedent, macOS 15's scheduled
  deprecation is #15456 (deprecate 2027-08-02, retire 2027-11-29)
  <https://github.com/actions/runner-images/issues/15456>; nothing has been announced for macOS 26.
* No protocol/capability JSON changes → no `pnpm sdk:gen`, no fixture regeneration, no parity rerun.

---

## 4. Things that change under the hood (and why they don't need a diff)

* **Host OS 26 → 27** for the whole job: everything Go-built (`livetls`, `testserver`) and both
  simulators now run on macOS 27.0.1. Nothing in our scripts is OS-version-conditional; the risk is
  behavioural, not syntactic (§7 R4/R5).
* **Clang 21 / libc++** (`xcode-27` readme): our `CQuickJS` target compiles the pinned QuickJS-NG
  amalgamation plus our own shim C. Xcode 27's notes carry a libc++ deprecation/removal block and an
  explicit C++ minimum-target bump (macOS 11.0) — both macOS-C++-only, not applicable to our C-only
  target. The applicable item is §7 R3 (Clang-module-name uniqueness in the Swift dependency scanner)
  because `SmushCore` imports the `CQuickJS` Clang module.
  <https://developer.apple.com/documentation/xcode-release-notes/xcode-27-release-notes>
* **ld64 removed** (`-ld_classic` unsupported) — we never pass it.
* **Universal/x86_64 default change** applies only to targets with macOS/DriverKit ≥ 27 deployment;
  irrelevant to iOS/watchOS simulator builds on arm64.
* **Instruments now requires iOS 17 / watchOS 10+** — we don't use Instruments in CI.
* **`actions/setup-node@v7` with `node-version: '26'`**: the image caches 22/24 only, so setup-node
  downloads 26.x (it already does this today). No change.

---

## 5. Swift 6.3 → 6.4 and Swift 7: what can and cannot bite SmushCore

* **The compiler in Xcode 27 is Swift 6.4**, and Xcode 27 still offers language modes **Swift 6, 5,
  4.2, 4** — Swift 7 mode is *not* a thing in Xcode 27 (no "language mode" entry at all in the Xcode
  27 notes; the Swift 6.4 book lists the four modes above).
  <https://developer.apple.com/documentation/xcode-release-notes/xcode-27-release-notes>,
  <https://docs.swift.org/latest/documentation/the-swift-programming-language/compatibility>
* `project.yml` sets `SWIFT_VERSION: "6.0"` and `Package.swift` declares
  `swift-tools-version: 6.0`, so `SmushCore` keeps building in **Swift 6 language mode** with strict
  concurrency already complete — under Xcode 26 *and* 27. **No language-mode default changes under our
  feet, so the headline answer is: the strict-concurrency posture does not change with this
  migration.** (Had we been on `SWIFT_VERSION 5`, the 27 toolchain would only have changed the
  diagnostic surface of the compiler, not the mode.)
* **Xcode 26.6 already ships Swift 6.3.3** (own CI evidence quoted in
  `docs/research/macos-runner-xcode-2026-12.md` §2), so the compiler jump this migration performs is
  **6.3.3 → 6.4.x — a minor compiler bump, not a language bump.**
* Swift 6.4's concurrency additions are *additive opt-ins*: async `defer` (SE-0493), task cancellation
  shields (SE-0504), typed throwing. The one with a plausible contact surface is **SE-0520 (discardable
  result use in `Task` initializers)**, which warns where a throwing unstructured `Task { try … }`
  handle is discarded — we have ~33 `Task {` sites in `Packages/SmushCore/Sources` and **no
  warnings-as-errors setting**, so the expected worst case is new *warnings* in the log, not a red
  build. Cite: <https://www.avanderlee.com/concurrency/swift-6-4-whats-new-in-concurrency/>,
  <https://github.com/swiftlang/swift-evolution/blob/main/proposals/0520-discardableresult-task-initializers.md>.
  Do not chase them in the migration PR; open a follow-up if the log noise matters.
* **Real risk on the Swift/clang surface is not concurrency, it is the Swift dependency-scanner
  change** in Xcode 27: after the scanner optimisation, *every Clang module reachable from one scan
  must have a unique module name*, else the scan may hard-error (it previously tolerated duplicates).
  Our local `CQuickJS` module and the vendored `quickjs.h` are exactly the "project vends the same
  header/module" shape this note warns about. Not reproducible without a Mac/runner → gate on the
  branch run; if it fires, the fix is renaming the module/umbrella, which is a `Package.swift` +
  `include/` change owned by the Apple client, not by this workflow.
* **Swift 7** (expected later, WWDC 2027 timeframe) is the release that will make
  `import Concurrency` implicit and turn remaining concurrency source breaks into *errors*. Treat it
  as a separate, planned migration once an Xcode 28 image exists; the work is annotation/`Sendable`
  hygiene inside `SmushCore`, independent of this runner change.
* Nothing here touches `CQuickJS`/`SmushCore` behaviour for the Swift **5** or **4.2** modes, which we
  do not use.

---

## 6. Deployment floors under Xcode 27 (the "watchOS 9 / iOS 16" question)

Apple's own table (<https://developer.apple.com/xcode/system-requirements>, rows for Xcode 27 / 27.1 /
27.2 / 27.3 beta 2):

| Column | Xcode 27.x value |
|---|---|
| SDKs | iOS/tvOS/watchOS/visionOS/macOS/DriverKit **27.x** |
| Supported **deployment targets** | **iOS 15–27**, iPadOS 15–27, tvOS 15–27, **watchOS 9–27**, visionOS 1–27, macOS 12–27, DriverKit 21–27 |
| **On-device debugging** (also Instruments) | **iOS 17 or later, tvOS 17+, watchOS 10 or later, visionOS 1+** |

* **Our floors — watchOS 10.0 / iOS 17.0 — sit exactly on the debugging/run floor**: buildable *and*
  launchable/testable on Xcode 27 with the image's 27.x simulators. Nothing in `project.yml` or
  `Package.swift` must change.
* **A watchOS 9 / iOS 16 floor would still *compile*** (within the iOS 15–27 / watchOS 9–27 range)
  **but could not be run or tested** on this image: Instruments/debugging need watchOS 10 / iOS 17,
  and `xcode-27` ships only 27.x runtimes — there is no watchOS 9/10 or iOS 16/17 simulator to boot
  (older ones would have to be downloaded, and that path is currently flaky, #15374). Since CI's
  whole purpose here is *running* the suites, an older floor would give us compile-only coverage on
  watch.
* If a floor change is ever wanted, do it deliberately: it is a `project.yml` + `Package.swift`
  contract change (and would re-open `docs/ARCHITECTURE.md` §Apple), not a runner side effect.

---

## 7. Risks, ordered by how likely they are to bite us

**R1 — runner-level simulator-runtime mount instability on `xcode-27` (high likelihood, currently
open).** Apple's Xcode 27 + macOS 27 combination can mount an image's simulators a second time and
then unmount the copy a running simulator uses; simulators then die "≈40 s after booting", which is
precisely our failure shape in `docs/research/macos-sim-launch-timeouts.md`. Open issues: #15334
(runtime unmounts while booting; reporter lost 20/27 jobs on image `20261112.0361.1` — rolled back),
#15374 (downloaded 26.x simulators fail; 12 failed vs 1 passed across images), #14946 (**duplicate
watchOS 27.0 runtime**; latest report 2026-11-28 on our exact image `20261123.0387.2` says watchOS
*tvOS and watchOS* both register twice, one `Unusable — Cryptex Mount Preferred`, with
`simdiskimaged` unmounting ~20 s after CoreSimulatorService starts). Image-side fixes are merged
upstream (`#15342` "Import simulator runtimes for Xcode 27+", `#15416` "Register simulator runtimes
as plain disk images on purpose") but **`xcode-27-arm64` has not been redeployed since 2026-11-23**
(latest release tag `xcode-27-arm64/20261123.0387`), so today's deployed image still carries it. Vendor reply 2026-11-30: "actively working …
expecting to release a fix … shortly". Mitigations: §3 step 4; keep `-retry-tests-on-failure` where
it already exists; do not interpret a single red run as our code being broken; if the pattern is
red-on-two-consecutive-runs-with-unrelated-diffs, roll back (§8).
<https://github.com/actions/runner-images/issues/15334> ·
<https://github.com/actions/runner-images/issues/15374> ·
<https://github.com/actions/runner-images/issues/14946> ·
<https://github.com/actions/runner-images/issues/15342>

**R2 — no 26.x fallback on the target image.** `macos-26` keeps iOS 26.2/26.4/26.5 and watchOS
26.2/26.4/26.5 runtimes, so discovery can step down a runtime if the newest is sick; `xcode-27` has
only watchOS 27.0/27.2 and iOS 27.0/27.1/27.2 (and 27.0 may be the duplicate-prone one). Runtime
choice therefore becomes a single point of failure, and the README policy ("three latest
major.minor platform/simulator runtime sets") means 27.0 can disappear as 27.3/27.4 arrive. Mitigate
by always letting discovery sort to the newest (unchanged behaviour) and by the step-1 preflight log.

**R3 — Swift dependency scanner / `CQuickJS` module uniqueness** (§5). New hard-error class in
Xcode 27, our package has a locally vended Clang module. Caught by the branch run; fix belongs in the
package.

**R4 — watchOS 27 / iOS 27 network stack vs our test TLS setup.** LiveTLSTests and the replay suite
depend on ATS, pinned self-signed EC leaves and a local HTTPS server. Runner-side `openssl` is only
the *generator*; the verifier is Apple's TLS. Behavior changes across OS majors here are invisible
until you run. Gate on §3 step 3 item 3. (The OpenSSL-4 default itself is already reality on our
current `macos-26` image since 2026-11-30 — if our cert step were OpenSSL-4-hostile, today's main
would be red; and I reproduced the command on OpenSSL 4.1.0 locally.)

**R5 — the SIGKILL handshake step** (§3 step 3 item 5): depends on xcodebuild's crash-restart wording
and on xcresult repetition accounting on OS 27. This step is the most brittle text-dependency in the
workflow; budget for fixing grep patterns, not for deleting assertions.

**R6 — watch device change (Series 11 → Series 12, Ultra 3 → Ultra 4).** UI tests are element-based,
so expected to survive, but screenshots/attachments and any timing-sensitive animation assertions
will differ. PR A must land *before* PR B so we never silently fall back to SE 3 mid-migration.

**R7 — keychain/signing edge.** #14837 reports `security unlock-keychain` failing on Xcode 27
(workaround: empty password). We do not create keychains and use
`CODE_SIGNING_ALLOWED=…/ CODE_SIGN_IDENTITY=-` (ad-hoc) or signing off, so low risk — recorded as an
unexplained-failure candidate if `xcodebuild test` starts complaining about signing identity.
<https://github.com/actions/runner-images/issues/14837>

**R8 — Xcode 27.2 SDK bug:** the macOS/watchOS/tvOS/visionOS SDKs in 27.2 "incorrectly report 27.1 as
a valid deployment target"; we target 10.0/17.0, so unaffected, but it is another reason to pin 27.2
explicitly rather than ride the 27.1 default and then discover the default Xcode differs from the
SDK we tested with. (Xcode 27.2 notes, <https://developer.apple.com/documentation/xcode-release-notes/xcode-27_2-release-notes>.)

**R9 — image churn.** The pin is on a *minor* slot (`Xcode_27.2.app`) that the image policy allows to
be replaced; the guard in step 2 converts that into a fast, obvious failure plus a one-line bump,
rather than a mystery. Expect the same one-line change again when 27.3 GA lands.

**R10 — no floor/OS-migration pressure.** `macos-26` is not deprecated (no announcement; macOS 15's
scheduled retirement #15456 is the only macOS deprecation notice), and the Xcode 26 series has no
security document newer than 26.4 while **Xcode 27.2 has its own security content document**
(<https://support.apple.com/en-us/149589>, "About the security content of Xcode 27.2", HTTP 200 today;
the CVE list CVE-2026-112605/-112602/-112603 incl. a root privilege escalation is quoted from
`docs/research/toolchain-recheck-2026-12-04.md`, not re-read from the page body). So: the security argument for
moving is real but modest (hosted CI has no user data at stake), and nothing about staying on
`macos-26` breaks before ~mid-2027. **This migration is a currency + device-coverage move, not a
fire drill** — which is why the plan is three small PRs instead of one.

---

## 8. Rollback

Single-commit revert, no migration state to unwind:

```diff
-    runs-on: xcode-27
+    runs-on: macos-26
-          test -d /Applications/Xcode_27.2.app || { … }
-          sudo xcode-select -s /Applications/Xcode_27.2.app
+          sudo xcode-select -s /Applications/Xcode_26.6.app
```

* The PR A discovery-preference change is **rollback-safe by construction** (`Series 12` /
  `iPhone 18 Pro` don't exist on `macos-26`, so discovery simply skips them and lands on
  `Series 11 (46mm)` / `iPhone 17 Pro` as today) — leave it in.
* Verified current reality for the rollback path: `macos-26` (image `20261130.0538.1`, macOS 26.7.2)
  still installs **26.6 as default at `/Applications/Xcode_26.6.app`** with iOS/watchOS 26.2/26.4/26.5
  runtimes and Series 11 / Ultra 3 devices
  (<https://raw.githubusercontent.com/actions/runner-images/main/images/macos/macos-26-arm64-Readme.md>,
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-26.json>).
* Artifacts/xcresult/conformance outputs are label-agnostic; the conformance roll-up and parity
  fixtures don't care which runner produced the bundle.
* Rollback trigger (make it explicit in the PR description): two consecutive `main` runs red in
  *simulator launch/boot or runtime-visibility* steps with unrelated code diffs, or a red R3-style
  dependency-scan error that needs a package change we didn't plan.

---

## 9. Unknowns / not verified (do not quote these as results)

* No Mac and no runner access here: **no build, no test, no `xcodegen generate`, no `xcodebuild` run
  against Xcode 27 was performed.** Nothing in this note is a claimed CI or simulator result.
* Whether `xcode-27` is *faster or slower* than `macos-26` for our 15-minute job (boot times on macOS
  27 unmeasured).
* Whether Xcode 27's `xcodebuild` changes the `test-results tests` JSON schema version consumed by
  `scripts/conformance-report.mjs` (we have only ever read 26.x-era bundles in this repo; a schema
  bump would surface as degraded `--partial` reporting inside always-run steps, i.e. silently).
* Whether the 8 watchOS `URLProtocol` skips are still required on watchOS 27.
* Whether Apple has *documented* anything about watchOS 27 simulator networking for self-signed local
  TLS (searched release notes: nothing on ATS/URLProtocol/Network changes relevant to us in 27/27.2).
* `xcode-27` queue latency/capacity vs `macos-26` (docs warn macOS jobs may queue longer under
  demand; unmeasured).
* Image `20261123.0387.2` fix status for R1 — the fix PRs are merged upstream but the deployed image
  predates them as of today.
