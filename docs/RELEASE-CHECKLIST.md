# Smush Release Checklist (Local / Private Only — P-18)

> [!WARNING]
> **Release classification: prototype, not production-ready.** Spec M9 requires physical watch evidence or this
> classification. Physical watchOS, iOS and Android tests and signing remain owner-run and unchecked. Open
> Critical/High trust-boundary findings also block release under SEC-04. Nothing in this file publishes anything:
> no package registry, no container registry, no GitHub Release, no App Store / Play submission and no public
> disclosure happens without separate authorization (P-18). CI and these steps only build, test, sign locally and
> install onto the owner's own devices.

Commands and references were audited against the working tree based on `c891b97`: Makefile targets from
`make help` and the `Makefile`, script paths on disk, CLI subcommands and flags from a locally built
`smush <cmd> --help`, workflow job names, action pins and permissions from the files under
`.github/workflows/`, and ADR references from `docs/DECISIONS.md`. Apple and Android tooling commands
(`xcodebuild`, `xcrun`, `keytool`, `zipalign`, `apksigner`, `adb`, `sdkmanager`) are listed as the supported form and
matched to the repo's pinned versions (`clients/android/app/build.gradle.kts`, `clients/apple/project.yml`, the CI
setup steps); they were not executed on this Linux host. Refresh this file whenever a cited command changes.

## Release gates

- [x] **Recorded Linux core verification (historical)** — run `47109444005` (`c7eeb94`) is the newest completed
  green `linux-core.yml` `verify` job; its job set predates the `standalone scaffold`, `e2e preview` and
  `agent workflow` jobs. `47091883166` (`a7c5d05`) is an older green `verify`; `47131156572` (`7339bf1`) was green
  in the extra jobs while its `verify` job failed at `third-party` until `d6486a8`. None of this is a green run on
  current HEAD or a fresh-clone claim.
- [x] **Recorded Android build + emulator tests (historical, emulator only)** — newest completed green
  `android.yml` run at refresh time: `47238288549` (`8e86e31`), artifact `android-instrumentation-reports`.
  Emulator evidence only — never hardware.
- [x] **Recorded hosted Apple simulator tests (historical, simulator only)** — newest completed green
  `apple-simulator.yml` run at refresh time: `47238288700` (`8e86e31`), artifact `apple-simulator-results`. That
  workflow runs the whole `SmushCoreTests` suite on iOS, and on watchOS runs it minus seven `URLProtocol`-mock
  network classes (`DebugSessionClientTests`, `OutboxTests`, `OutboxReplayContractTests`, `SecurityHardeningTests`,
  `SyncAndMockServerTests`, `DPoPRecoveryTests`, `OutboxLostResponseTests`) that cannot intercept `URLSession` on
  watchOS — those same classes run on iOS. Simulator evidence only.
- [ ] **Current revision and full CI gates on the release commit** — rerun Linux core, Android and Apple on the
  exact release SHA and record the run IDs in `docs/STATUS.md`; obtain green Security and OCI integration runs for
  the same SHA. Note `android.yml` and `apple-simulator.yml` are path-filtered, so dispatch them explicitly on the
  release SHA (`gh api -X POST repos/dbirks/smush/actions/workflows/android.yml/dispatches -f ref=<release-sha>`).
  See [CI gates](#ci-gates-three-required-workflows).
- [ ] **Server completion and acceptance** — pairing, devices, backend WASM, jobs, permissions, snapshots and
  releases are wired (`internal/api/wire.go`, `24e0392`, `2f9dcb8`) and integration-tested; what remains for
  release is the open `docs/THREAT-MODEL.md` findings and the `open:` gaps recorded per row in `docs/STATUS.md`.
- [ ] **Threat model: zero open Critical/High findings and independent re-review** — see the
  `docs/THREAT-MODEL.md` findings register (SEC-04: open Highs block release; a fix commit alone is not re-review
  evidence).
- [x] **License and notice files present** — `LICENSE`, `NOTICE`, `docs/THIRD-PARTY.md` (`5958979`); freshness is
  enforced by the `third-party` step of `scripts/verify.sh` and by the `license audit + SBOM` job. `M0-004`
  (Unicode Terms-of-Use notice for the fetched QuickJS-NG source) is still open.
- [ ] **License audit, `govulncheck`, and `pnpm audit` pass in the Security workflow** — run the commands in
  [Automated pre-release gates](#automated-pre-release-gates-local-linux-tooling),
  obtain a green Security run for the release commit and record its run ID.
- [ ] **`gitleaks` clean on full history** — `make secret-scan` locally, `SCAN_TREE=head make secret-scan` for the
  committed tree, plus the `secret scan (full history)` job; resolve `M9-001`/`M9-002` before relying on
  scan/log evidence.
- [ ] **SBOM and binary checksums archived** — from the release-commit runs collect artifact `sbom`
  (`dist/sbom.json`, `dist/license-audit.json`) from the `license audit + SBOM` job and artifact
  `smush-<goos>-<goarch>` (which contains `out/SHA256SUMS.txt`) from each `binary <os>/<arch>` job; record run IDs.
  Archive only — do not publish.
- [ ] **QR pairing (`AC-22`) on a TLS server with a physical iPhone** — owner follows step 3 of
  [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) and records the
  pin-match and pairing result; watch pairing stays phrase-only.
- [ ] **Apple signed archives and physical watchOS/iOS verification** — owner follows
  [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) and
  [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) (plus §4 for
  capture and §5 for debug sessions) and records commit SHA, device model/OS and the evidence fields listed there.
- [ ] **Android signed APK and physical Android verification** — owner follows
  [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) (plus §4/§5) and records commit SHA,
  device model/OS and the evidence fields listed there.

## CI gates (three required workflows)

Three workflows are required for a release commit (AC-19, T-01, P-08). All three are read-only, all actions are
pinned to full commit SHAs with the human-readable tag in a trailing comment, and every workflow declares
`permissions: contents: read` (no `contents: write`, no id-token, no secrets material to any job). **CI never
signs with an identity and never publishes**: Apple jobs build and test unsigned
(`CODE_SIGNING_ALLOWED=NO`) on simulators only, with one exception — the three host-app simulator **test** steps are
ad-hoc signed (`CODE_SIGN_IDENTITY=-`, `DEVELOPMENT_TEAM=""`: no certificate, no team, no secret, and the result
cannot run on a device) so the test host gets keychain access (ADR-0011 as amended by ADR-0025), and no workflow
pushes packages, container images or release assets — the only uploads are
`actions/upload-artifact` of test results and screenshots, SBOM/audit JSON and cross-compiled binaries for
local installation.

| Workflow | Jobs to be green | Evidence artifact |
|---|---|---|
| `.github/workflows/linux-core.yml` (`Linux core`) | `verify (linux/amd64)`, `standalone scaffold (AC-25)`, `e2e preview (AC-01)`, `console assets`, `binary linux/amd64`, `binary linux/arm64`, `binary darwin/amd64`, `binary darwin/arm64`, `binary windows/amd64`, `agent workflow (AC-18)` | `conformance-linux`, `linux-core-failure-<attempt>` (only on failure), `e2e-preview-screenshots-<attempt>`, `web-dist`, `smush-<os>-<arch>` + `out/SHA256SUMS.txt`, `agent-workflow-evidence-<attempt>` (only on failure) |
| `.github/workflows/android.yml` (`Android`, includes the emulator job) | `build` (unit + lint + debug/androidTest APKs + `:quickjs` NDK module) and `emulator` (KVM, API 35 x86_64, `clients/android/scripts/ci-emulator-test.sh`) | `android-build-reports`, `android-instrumentation-reports`, `conformance-android-build`, `conformance-android-emulator` |
| `.github/workflows/apple-simulator.yml` (`Apple Simulator CI`) | `apple-simulators` (`macos-26`, Xcode 26.6, pinned XcodeGen 2.49.0, unsigned `CODE_SIGNING_ALLOWED=NO` builds and package tests; the three host-app simulator test steps are ad-hoc signed `CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`, ADR-0025) | `apple-simulator-results`, `conformance-apple` |

Supporting gates that must also be green for the release commit: `.github/workflows/security.yml`
(`secret scan (full history)`, `Go vulnerability scan`, `pnpm advisory audit`, `license audit + SBOM`) and
`.github/workflows/oci-integration.yml` (`oci`, rootless Podman; the job prints `BLOCKED` and fails if rootless
Podman is unavailable).

Record the run IDs with:

```bash
gh run list --repo dbirks/smush --workflow=linux-core.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=android.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=apple-simulator.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=security.yml --branch main --limit 5
gh run list --repo dbirks/smush --workflow=oci-integration.yml --branch main --limit 5
gh run view <run-id> --repo dbirks/smush --json name,headSha,status,conclusion,jobs
gh api -X POST repos/dbirks/smush/actions/workflows/android.yml/dispatches -f ref=<release-sha>
gh api -X POST repos/dbirks/smush/actions/workflows/apple-simulator.yml/dispatches -f ref=<release-sha>
```

(`gh workflow run <file>.yml --repo dbirks/smush --ref <branch-or-tag>` can select a branch or tag;
the `gh api ... /dispatches -f ref=…` form above selects the release SHA.)

`android.yml` triggers automatically only on `clients/android/**`, `engines/**`, `protocol/**` or its own file, and
`apple-simulator.yml` only on `clients/apple/**`, `engines/**`, `protocol/**` or its own file, so a docs-only
release commit needs the explicit dispatch above to produce release evidence. Emulator and simulator runs are
**not** hardware evidence: they are recorded in separate `docs/STATUS.md` rows from the physical-device rows below.

### CI snapshot observed for this refresh

Observed 2026-12-04 with the commands above on `main` at `543704d`; re-run them for the release commit and paste
the results into `docs/STATUS.md` rather than trusting this list. A release commit needs all of these green, so
what follows is a to-do list, not evidence.

- `Linux core` on `543704d`: run `47240943031` **failure**. Newest completed green `verify`: `47109444005`
  (`c7eeb94`) — that run predates the `standalone scaffold`, `e2e preview` and `agent workflow` jobs, so a green
  run of the current job set is still outstanding.
- `Android` on `543704d`: run `47240942960` **failure** (`build` success, `emulator` failure). Newest run with both
  jobs green: `47238288549` (`8e86e31`).
- `Apple Simulator CI` on `543704d`: run `47240943009` **failure** (`apple-simulators`). Newest green:
  `47238288700` (`8e86e31`); `47136995654` (`d9f6017`) failed the AC-24 watch UI test.
- `Security` on `543704d`: run `47240942959` success. `OCI integration` on `543704d`: run `47240942948` success.

## Automated pre-release gates (local Linux tooling)

Run every gate below on the release commit and record the results; none of them is physical-device or
signing evidence, and none is a CI-green claim until its run ID is recorded in `docs/STATUS.md`.

- `make verify` (`scripts/verify.sh`) — the single Linux entry point; exports `CGO_ENABLED=0`, first failing step
  aborts. Steps in order: `fmt`, `test-redaction`, `python-lock`, `js-deps` (installs frozen dependencies only
  when missing), `workflows`, `engine-versions`, `engine-source` (fetches the pinned source if missing),
  `third-party`, `test-go`, `test-ts`, `target-matrix`, `conformance-selftest`, `sdk-fixture`,
  `a2ui-android-fixture`, `test-engine`, `build`, `test-e2e`, and `smoke`. The fixture steps use their
  respective `scripts/regen-*-fixture.sh --check` commands; `test-go` runs vet, tests and race tests when a C
  compiler exists; `test-ts` runs build, typecheck, lint, tests and SDK drift checks. `engine-source` precedes
  the license freshness check. Skip smoke with `SKIP_SMOKE=1 make verify`; select steps with
  `ONLY_STEPS=<step,step> make verify`.
- `make e2e-preview` (`scripts/e2e-preview.sh` + `scripts/e2e-preview.mjs`, `6242f26`) — out-of-repo evidence for
  AC-01/AC-03/W-02: packs the SDK kit, installs and deploys Hello/Counter/Idea Inbox into a temp dir outside the
  repo, serves them from a `smush serve` whose `PATH` has no `node`/`npm`/`npx`/`pnpm`/`corepack`, and drives the
  console preview in Chromium across the watch, iPhone and Android profiles (taps and simulated dictation capture
  included). `E2E_INBOX_CAPTURE=0` skips the dictation step, `E2E_OUT=DIR` moves the screenshots (default
  `.work-e2e-preview/`, uncommitted). Browser evidence only — it emulates device viewports, it is not hardware.
- `bash scripts/test-standalone-scaffold.sh` (AC-25/PKG-03) and `bash scripts/test-agent-workflow.sh` (AC-18/M8-003;
  the latter executes every `$ ` command in `docs/AGENT-WORKFLOW.md` against a throwaway instance and writes
  evidence to `.work-agent-workflow/`).
- `make license-audit` / `make secret-scan` — `node scripts/license-audit.mjs` classifies every dependency license
  (Go, pnpm, Android Gradle and Apple dependencies via the POM-verified map in `scripts/license-map-native.json`,
  plus the MIT text inside the fetched QuickJS-NG source); `scripts/secret-scan.sh [range]` runs gitleaks over the
  push range plus the working tree, and `SCAN_TREE=head make secret-scan` scans the committed HEAD tree instead.
  The Security workflow adds `node scripts/license-audit.mjs --require-engine-source`, `--sbom dist/sbom.json` and
  `--json > dist/license-audit.json`.
- Platform gates that cannot run in the Linux `verify` entry point: `make test-oci` (needs rootless Podman; the CI
  job prints `BLOCKED` and fails when it is unavailable), `make test-apple` (macOS only; prints a skip notice
  elsewhere and never downgrades to build-only), and the Android gate. `make test-android` is the short local form;
  the CI `build` job instead runs `scripts/fetch-quickjs.sh` and then, in `clients/android`:
  `./gradlew :core:test :app:testDebugUnitTest :app:lintDebug :app:assembleDebug`
  `:app:assembleDebugAndroidTest :quickjs:assembleDebug`.

---

## Blocked items → owner procedure

| Blocked `docs/STATUS.md` row | Procedure |
|---|---|
| Apple signing (`P-09`, `N-04`, `M6` Apple half, `AC-04` Apple half) | [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) |
| Physical Apple Watch + iPhone LAN (`AC-04`, `AC-05`, `AC-22`, `S-04`, `P-08`, `N-01`, `N-02`, `M3`, `M9`) | [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) |
| Physical Android (`AC-04`, `P-08`, `N-03`, `M6` Android half) | [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) |
| Voice / capture measurement (`AC-10`, `AC-21`, `V-01`, `V-02`, `M5`) | [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) |
| Physical-device debug session (`AC-23`) | [§5](#5-physical-device-debug-session-and-screenshot-ac-23) |
| Outbox power-loss durability, Android (`NATIVE-013`, `AC-11` power-loss half) | [§6](#6-android-outbox-power-loss-durability-native-013) |
| Outbox power-loss durability, Apple (`NATIVE-013`, `AC-11` power-loss half) | [§7](#7-apple-outbox-power-loss-durability-native-013) |
| CI matrix on the release commit (`AC-19`, `T-01`, `M0-005`) | [CI gates](#ci-gates-three-required-workflows) |

### 1. Apple Code Signing & Archive (Hosted macOS or Owner Mac — `P-09`, ADR-0011)
No signing team, certificates, or provisioning profiles exist in this environment. Never commit `.p12`,
`.mobileprovision`, or API keys to git.
Per `docs/DECISIONS.md` **ADR-0011** as amended by **ADR-0025**, CI never signs with an identity: hosted macOS runs
build with `CODE_SIGNING_ALLOWED=NO` on simulators only, and the only signature CI produces anywhere is the ad-hoc
("Sign to Run Locally") signature on the three host-app simulator *test* steps
(`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`), which exists so the
test host can reach the keychain (unsigned builds fail `SecItemAdd` with -34018), uses no certificate, no team and no
secret, and cannot run on a device. Device signing happens on the owner's own Mac, and no certificate, profile or App
Store Connect key is ever stored in the repo or in Actions secrets. Simulator results are recorded separately and never
presented as device evidence.

1. Record the exact release SHA you are signing: `git rev-parse HEAD`. Everything you paste into `docs/STATUS.md`
   must name this SHA.
2. Choose your Apple Developer Program Team ID (`<TEAM_ID>`) and make sure automatic signing can provision
   `dev.smush.local.phone` and `dev.smush.local.watch` (bundle ids from `clients/apple/project.yml`), or override
   `PRODUCT_BUNDLE_IDENTIFIER` locally. Register the two physical devices in your developer account first.
3. Fetch the pinned QuickJS-NG amalgamation, sync it into `SmushCore`, and generate the Xcode project (XcodeGen
   2.49.0, the version CI pins):
   ```bash
   ./scripts/fetch-quickjs.sh
   ./clients/apple/scripts/sync-engine.sh
   (cd clients/apple && xcodegen generate)
   ```
4. Run the unsigned simulator gate on your Mac first so the same sources you sign are known to pass, and list the
   destinations your Xcode actually offers (N-04: never assume simulator names):
   ```bash
   make test-apple
   (cd clients/apple && xcodebuild -showdestinations -project Smush.xcodeproj -scheme SmushPhone)
   ```
5. From `clients/apple`, archive signed builds (pass `DEVELOPMENT_TEAM=<TEAM_ID>` and allow code signing):
   ```bash
   xcodebuild archive \
     -project Smush.xcodeproj \
     -scheme SmushPhone \
     -destination 'generic/platform=iOS' \
     -archivePath build/SmushPhone.xcarchive \
     CODE_SIGN_STYLE=Automatic \
     DEVELOPMENT_TEAM=<TEAM_ID> \
     CODE_SIGNING_ALLOWED=YES

   xcodebuild archive \
     -project Smush.xcodeproj \
     -scheme SmushWatch \
     -destination 'generic/platform=watchOS' \
     -archivePath build/SmushWatch.xcarchive \
     CODE_SIGN_STYLE=Automatic \
     DEVELOPMENT_TEAM=<TEAM_ID> \
     CODE_SIGNING_ALLOWED=YES
   ```
6. Export the archives and install onto your own paired devices only (personal development / internal-only per
   P-18): Xcode Organizer → Distribute App → *Development*, or export first
   (`xcodebuild -exportArchive -archivePath build/SmushPhone.xcarchive -exportOptionsPlist <plist> -exportPath build/export`),
   then:
   ```bash
   xcrun devicectl list devices
   xcrun devicectl device install app --device <iPhone-UDID> build/export/SmushPhone.app
   ```
   Return to the repository root after installation. Do not run App Store Connect upload, TestFlight distribution or any notarization step: that would be external
   distribution and needs separate authorization (P-18).
7. Evidence to paste into the `P-09` / `N-04` / `AC-04` rows of `docs/STATUS.md`: release SHA, Xcode version
   (`xcodebuild -version`), Team ID last four characters only, both bundle ids, both archive paths and their
   `codesign --verify --deep --strict` results, device models + OS versions installed (`Settings → General → About`),
   install command and its output. Never paste a certificate, profile or key material.

### 2. Physical Apple Watch & iPhone LAN Verification (`AC-04`, `AC-05`, `AC-10`, `AC-21`, `AC-22`; ADR-0012)
Follow the plan in `docs/DECISIONS.md` **ADR-0012** (LAN HTTPS with a locally trusted CA) and **ADR-0015** (device
TLS trust comes from the pairing QR's leaf SPKI pin; a plain URL never acquires a pin). ATS and Android cleartext
policies stay disabled (both Apple plists set `NSAllowsArbitraryLoads = false`; Android sets
`cleartextTrafficPermitted="false"`), with no relay or public exposure in V1. Results are owner-recorded; nothing
below has been executed. Begin by recording the release SHA (`git rev-parse HEAD`), the host machine, and the LAN
address/port you will serve on.

1. Provision a LAN HTTPS certificate with a SAN matching the address devices will use, and trust its local CA root
   on the iPhone (`Settings → General → About → Certificate Trust Settings`, enable full trust). The Watch inherits
   trust from its paired iPhone. Compute the pin out-of-band so you can compare it with what the device sees. The
   QR's `spki=` value is the SHA-256 of the leaf certificate's SubjectPublicKeyInfo in unpadded base64url
   (`internal/pairing/qr.go`); the padded standard base64 printed below is the same digest in another encoding, and
   both native hosts normalize the two forms to one pin:
   ```bash
   openssl x509 -in /etc/smush/host.pem -pubkey -noout \
     | openssl pkey -pubin -outform der \
     | openssl dgst -sha256 -binary | openssl enc -base64 -A; echo
   ```
2. Start the server on your LAN host. `smush serve` has no `--public-url` flag (`smush serve --help` lists
   `--listen`, `--preview-listen`, `--tls-cert`, `--tls-key`, `--data-dir`, `--dev-insecure-http`, `--no-open`);
   the URL devices use is the `public_url` key in `<config>/server.toml` (under `$SMUSH_HOME`, or the platform
   default when unset). `public_url` must be an https URL with no credentials, and it is validated at startup:
   ```toml
   # <home>/config/server.toml
   listen = "<LAN_IP>:8443"
   tls_cert = "/etc/smush/host.pem"
   tls_key = "/etc/smush/host.key"
   public_url = "https://<LAN_HOST>:8443"
   ```
   ```bash
   smush serve --listen <LAN_IP>:8443 --tls-cert /etc/smush/host.pem --tls-key /etc/smush/host.key
   ```
   Check what the server itself concludes about that setup and keep the output:
   `smush doctor network --json` (S-04). This LAN setup has not been executed by the documentation pass that fixed
   `M9-003`; the commands above are the supported form, not recorded evidence. Do not mark this gate satisfied
   until the owner runs it on a test host and records the observed results. To give the CLI a session against that
   origin, follow the documented first-run order (see `docs/AGENT-WORKFLOW.md`): start the server once, capture the
   one-time `Token:` line it prints, stop it, set the admin password
   (`smush admin set-password --username admin` — it takes the instance lock, so the server must be down), restart
   it, then redeem the bootstrap token and reuse the stored token afterwards:
   ```bash
   printf '%s\n' "$BOOTSTRAP_TOKEN" \
     | smush login --server https://<LAN_HOST>:8443 --bootstrap
   printf '%s\n' "$(cat "$SMUSH_HOME/config/admin-token")" \
     | smush login --server https://<LAN_HOST>:8443 --token-stdin
   ```
3. **QR pairing (`AC-22`)** — sign in to the console over HTTPS, open **Pair a device** (`https://<LAN_HOST>:8443/#/devices/pair`,
   `0322a80`), which renders `GET /api/v1/admin/pairing/qr` (admin-scoped; the server refuses a non-https
   `public_url`, and the `spki` field is absent when TLS is not configured). The QR carries
   `smush://pair?v=1&url=…&spki=…` — discovery URL plus leaf SPKI pin only, no long-lived credential. In the iPhone
   app use **Scan QR** (or paste the link into **Paste pairing link** → **Apply Pairing Link**, the fallback path),
   confirm the `Server Cert SPKI:` value the device shows equals the pin from step 1, then approve the device from
   the console **Devices** page (`Pending enrollments` → Approve) or on the server host:
   ```bash
   smush pair "<phrase shown by the device>"
   ```
   Record iPhone model, iOS version, watch model, watchOS version, the pin as the device reported it, whether the
   pin matched, and any refusal (`pair-server-spki` / `pair-link-error` text). The watch stays phrase-only: no QR
   scanner there. No physical QR pairing evidence exists yet, so `AC-22` and `NATIVE-002` owner evidence stay open.
4. Deploy the release examples to both devices and confirm the console agrees:
   ```bash
   smush devices list --json
   smush deploy examples/hello --device <device-id> --json
   smush deploy examples/counter --device <device-id> --json
   smush deploy status dev.smush.example.counter --device <device-id> --json
   smush apps inspect dev.smush.example.counter --json
   ```
   (`AC-04`: `dev.smush.example.hello`, `dev.smush.example.counter` and `dev.smush.example.idea-inbox` are the app
   ids in `examples/*/smush.toml`; the same signed generation goes to all three hosts.)
5. Verify on the devices and record each result:
   - Counter increments and the value matches the browser preview and the Android device (§3).
   - Watch connectivity with the iPhone nearby, then independently over Watch Wi-Fi (`AC-05`); record routing,
     VLAN/relay limitations and what failed when the iPhone was unavailable.
   - Kill the server (or airplane-mode the phone), keep interacting, restart the server, and confirm the outbox
     replayed exactly once per action (`AC-11` client half).
   - Capture flow: run [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) on this pairing.
   - Debug session: run [§5](#5-physical-device-debug-session-and-screenshot-ac-23) on this pairing (`AC-23`).
6. Evidence to paste into the `AC-04` / `AC-05` / `AC-22` / `S-04` / `P-08` / `N-01` / `N-02` / `M3` rows of
   `docs/STATUS.md`: release SHA, server command line, `public_url`, certificate issuer/SAN and the SPKI pin,
   `smush doctor network --json` output, device models + OS versions, pairing route used (QR scan vs paste vs
   phrase), pin match/mismatch, device ids from `smush devices list --json`, deployed generations + deployment
   sequences from `smush deploy status`, counter values before/after on each host, the offline/online routing
   observations, and the §4/§5 blocks. Still no signing material, no tokens, no personal data.

### 3. Android Signed Release APK (Local Keystore — Never Commit Keys)
`clients/android/app/src/main/res/xml/network_security_config.xml` enforces `cleartextTrafficPermitted="false"` and
the manifest sets `usesCleartextTraffic="false"`. The config declares no `<trust-anchors>` override, so a
user-installed CA is **not** trusted by the release build: the release-APK LAN test therefore depends on the
leaf SPKI pin that comes from the pairing QR (ADR-0015) against a certificate the platform trust store also
accepts, or on a CA installed in the system trust store (rooted device). Record whichever you used and the exact
failure text if the handshake is refused — do not weaken the config to make the step pass. Keep keystores outside
the repository directory.

1. Record the release SHA you are building (`git rev-parse HEAD`) and the Android SDK/NDK versions
   (`"$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" --list_installed`); CI uses `platforms;android-37.1`,
   `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2` and Java 21.
2. Create or locate your local keystore outside the repo:
   ```bash
   keytool -genkeypair -v -keystore ~/.smush/android-release.jks \
     -keyalg RSA -keysize 2048 -validity 10000 -alias smush-release
   ```
3. Fetch QuickJS-NG and build the release APK (no signing config exists in `clients/android/app/build.gradle.kts`,
   so the output is the unsigned artifact):
   ```bash
   ./scripts/fetch-quickjs.sh
   (cd clients/android && ./gradlew :app:assembleRelease)
   ```
4. Sign and align the APK locally with the pinned build-tools (37.0.0, matching
   `buildToolsVersion = "37.0.0"`):
   ```bash
   "$ANDROID_HOME/build-tools/37.0.0/zipalign" -v -p 4 \
     clients/android/app/build/outputs/apk/release/app-release-unsigned.apk \
     /tmp/smush-app-aligned.apk

   "$ANDROID_HOME/build-tools/37.0.0/apksigner" sign \
     --ks ~/.smush/android-release.jks \
     --ks-key-alias smush-release \
     --out /tmp/smush-app-release-signed.apk \
     /tmp/smush-app-aligned.apk

   "$ANDROID_HOME/build-tools/37.0.0/apksigner" verify --print-certs \
     /tmp/smush-app-release-signed.apk
   ```
5. Install on your own physical device (local install only, never Play Store upload — P-18):
   ```bash
   adb devices
   adb install -r /tmp/smush-app-release-signed.apk
   ```
6. Pair over LAN HTTPS: open the app's **Pair server** screen and paste the `smush://pair?v=1&url=…&spki=…` link
   from the console **Pair a device** page (§2 step 3) — pasting the bare HTTPS URL pairs with **no** pin, which is
   a finding, not a shortcut. Approve the phrase the device prints
   (`smush pair "<phrase>"`, or Approve on the console **Devices** page), then deploy:
   ```bash
   smush devices list --json
   smush deploy examples/hello --device <device-id> --json
   smush deploy examples/counter --device <device-id> --json
   ```
7. Verify and record:
   - Counter state matches the Apple devices and the preview (`AC-04`).
   - Force-stop the app mid-action, relaunch with the server unreachable, restore connectivity, and confirm the
     outbox replayed each action exactly once (`AC-11` client half).
   - Run [§4](#4-watch-capture-and-dictation-measurement-ac-10-ac-21-v-01-v-02) (Android dictation/recording
     branch) and [§5](#5-physical-device-debug-session-and-screenshot-ac-23) (`AC-23`), and note any SDK/API
     restriction you hit.
8. Evidence to paste into the `AC-04` / `P-08` / `N-03` / `M6` rows of `docs/STATUS.md`: release SHA, device model
   (`adb shell getprop ro.product.model`) and `ro.build.version.release`/`sdk`, keystore path + key alias (never the
   keystore contents), `apksigner verify --print-certs` output, APK SHA-256
   (`sha256sum /tmp/smush-app-release-signed.apk`), install command output, pin source and match result, deployed
   generations, offline outbox results and the exact error text for anything that failed.

### 4. Watch capture and dictation measurement (`AC-10`, `AC-21`, `V-01`, `V-02`)
The sheet to fill in is `docs/hardware/watch-capture.md` (owner edits it in the same commit as the `STATUS.md`
update). Nothing has been measured on real hardware; simulator results must never be entered there.

1. Complete §1 and §2 first (signed Watch build installed, paired over LAN HTTPS), then deploy the capture app and
   confirm it opens to the **Capture idea** button:
   ```bash
   smush deploy examples/idea-inbox --device <watch-or-iphone-device-id> --json
   ```
2. In Shortcuts on the Watch or the paired iPhone, find Smush's **Capture idea** action (the `smush://capture` App
   Intent, `9539ce6`) and add it to the Smart Stack, or assign it to the Action button on a supported Watch.
   Availability and setup depend on the Watch model and watchOS version; record what your device actually offered.
3. Run at least five trials from a wrist-down, asleep display: raise wrist → invoke the shortcut → reach text
   entry or dictation. Count every tap or button press, including opening the Smart Stack and starting capture, and
   record the route used, the tap count and the delay for each trial (spec V-02 targets ≤2 intentional actions —
   report the real number, never the target).
4. Capture one idea online, then one with the server unreachable, and confirm on the server host that exactly one
   record arrived per capture and the offline one replayed once:
   ```bash
   smush logs --app dev.smush.example.idea-inbox --device <device-id> --json
   ```
   Record action counts, end-to-end latency, and whether native dictation or recorded-audio upload was used
   (V-01: they are different paths; a remote transcription endpoint requires explicit consent).
5. On Android, repeat steps 3–4 with the system speech recognizer where supported and the audio-recorder fallback,
   and record which path your device took.
6. Evidence to paste into the `AC-10` / `AC-21` / `V-01` / `V-02` / `M5` rows of `docs/STATUS.md` (and the Results
   section of `docs/hardware/watch-capture.md`): release SHA, watch model + watchOS version (and Android model + OS
   for the Android branch), shortcut route used, per-trial tap counts and delays, online vs offline capture results,
   server-side action/job counts with the `smush logs` output, transcription path and consent state.

### 5. Physical-device debug session and screenshot (`AC-23`)
Server-side debug sessions are tested (`internal/debugsess`, `DebugSessionClientTests` on the iOS simulator); no
authorized physical-device evidence exists. The `dev` scope is required and sessions expire.

1. With the device paired and online (§2 or §3), start a session and keep its id:
   ```bash
   smush debug start --app <deployed-app-id> --device <device-id> --ttl 15m --json
   ```
   (The console **Devices** page offers the same **Start debug session** / close controls.)
2. Queue a screenshot and save it (the CLI posts the command and polls for the device's result):
   ```bash
   smush debug list
   smush debug command <session-id> screenshot --output ac23-screenshot.png --wait 30s
   smush debug command <session-id> snapshot --json
   smush debug command <session-id> tap --args-json '{"ref":"e3"}'
   ```
   Valid `kind` values are `snapshot`, `tap`, `input`, `scroll`, `wait`, `screenshot`, `inspect`, `logs`.
3. Record whether the screenshot was app-owned (never a system/other-app surface), whether the session closed when
   the app was backgrounded, and every SDK/platform restriction that blocked a command; `AC-23` is explicitly
   "if the SDK permits", so a documented refusal is valid evidence and a silent skip is not.
4. **Android physical-device sub-steps** (in addition to steps 1–3 above):
   - Confirm remote debugging is disabled by default (`Menu` → `Remote debugging` is off and no indicator banner is
     shown), and verify that **Safe mode** disables the toggle and hides the banner (`debug-session-active`).
   - Enable `Menu` → `Remote debugging` and record that the orange `Remote debugging on` banner appears above the
     app surface while the session is active, and disappears when toggled off.
   - Issue `snapshot`, `tap`, `screenshot`, and `logs` commands against a deployed app and confirm the `PixelCopy`
     PNG captures only the app surface (excluding the `Menu` bar, other apps, and system status/navigation bars).
   - Background the app (`Home` or `Recents`), verify queued/in-flight commands are refused with `UNAVAILABLE`, and
     confirm returning to the foreground does **not** silently resume the session until the user toggles it again
     (or pairs with a different server).
   - Record platform-boundary findings explicitly: confirm whether an open `Modal` (`Dialog` window) was absent from
     the activity-window `PixelCopy` capture (expected first-cut limitation), and whether `FLAG_SECURE` or a
     managed-profile `DevicePolicyManager.setScreenCaptureDisabled` policy blocked capture with `UNAVAILABLE`.
5. Close the session with `smush debug stop <session-id>` after completing the applicable commands. Evidence to paste into the `AC-23` rows of `docs/STATUS.md`: release SHA, device model + OS, app id + deployed
   generation, session id + TTL, each command kind issued with its status and latency, the screenshot's SHA-256 and
   where it was saved (do not attach screenshots containing personal data), and the backgrounding/permission/banner/
   modal/`FLAG_SECURE`/device-policy findings observed.

### 6. Android outbox power-loss durability (`NATIVE-013`)
The automated gates prove less than this step and none of them is a power cut: `OutboxInFlightKillTest` and
`OutboxProcessDeathTest` are force-stops, `OutboxDurabilityTest` only reads back `PRAGMA journal_mode` = wal,
`synchronous` = FULL and `integrity_check` = ok, and `OutboxServerRestartTest` (`24ab298`) restarts the test server
**in-process**, which RR16-001 says cannot prove process-restart recovery. WAL + `synchronous=FULL` in
`clients/android/app/src/main/kotlin/com/smush/app/SqliteOutboxStore.kt:25` is the configuration this step is meant
to stress-test, not evidence that it survives a cut. Nothing below has been executed and no result is claimed here;
run it on your own physical device and never enter an emulator result.

1. Complete [§3](#3-android-signed-release-apk-local-keystore--never-commit-keys) first (release APK installed on the
   device, paired over LAN HTTPS, examples deployed). Record the release SHA (`git rev-parse HEAD`) and the device:
   ```bash
   adb shell getprop ro.product.model
   adb shell getprop ro.build.version.release   # Android version
   adb shell getprop ro.build.version.sdk
   ```
2. Decide in advance how you will cut power on this model and write it down: pull the battery (only possible with a
   removable back), or force a hardware power-off by holding Power + Volume Down (on some devices Power + Volume Up)
   for 10–30 s until the screen dies with no boot animation. Sealed devices have no battery to pull, so the held-key
   power-off is the closest available equivalent — record which you used, because a forced power-off is a weaker
   claim than a battery pull while a write is in flight.
3. Build an offline backlog: take the device offline (airplane mode, or stop the server), then in
   `dev.smush.example.counter` perform at least five increments one at a time, waiting for the app to acknowledge
   each. Write down the exact expected sequence (for example: counter was 3, five queued increments, expect 8).
4. Cut power while a write is in flight: trigger one more increment and perform the step-2 power-off within that
   same second. Confirm the device is really off — black screen, no charging animation or LED, and `adb devices`
   no longer lists it. Record the wall-clock time of the cut and which action was in flight.
5. Leave it off for at least two minutes, then boot normally (not Safe mode), unlock, and open Smush while the
   device is still offline. Record whether the app launched, whether any storage/DB error, retry banner or crash
   appeared, and what the app showed as pending.
6. Verify the outbox database. On a **debug** build you can check it directly (the release build is not debuggable,
   so `run-as` fails — record that you could not check it there rather than skipping the line):
   ```bash
   adb exec-out run-as com.smush.app ls databases
   for f in outbox.db outbox.db-wal outbox.db-shm; do
     adb exec-out run-as com.smush.app cat "databases/$f" > "/tmp/smush-outbox-after-powercut-$f" 2>/dev/null
   done
   sha256sum /tmp/smush-outbox-after-powercut-outbox.db*
   sqlite3 /tmp/smush-outbox-after-powercut-outbox.db \
     'PRAGMA integrity_check;' \
     'SELECT status, COUNT(*) FROM outbox GROUP BY status;'
   ```
   Copy the `-wal`/`-shm` sidecars too (they may not exist) and open the copy, so you are judging the recovered
   database rather than a truncated main file. Expect `ok` and a pending-row count matching step 3; a missing row
   whose action never reached the server is a lost action, and one replayed twice is a duplicate effect — record
   either as a failure of this gate.
7. Restore connectivity (airplane mode off / server back up), keep Smush in the foreground, and confirm the backlog
   replayed **exactly once**: the server-side counter equals the step-3 sequence with nothing missing or doubled:
   ```bash
   smush logs --app dev.smush.example.counter --device <device-id> --json
   smush apps inspect dev.smush.example.counter --json
   ```
8. Repeat steps 3–7 at least three times, moving the cut to just before, during and just after an increment. One
   pass is not the gate.
9. Evidence to paste into the `NATIVE-013` / `AC-11` / `N-03` / `M6` rows of `docs/STATUS.md`: release SHA, device
   model + Android version + SDK level, the power-cut method actually used, per attempt the in-flight action and cut
   time, boot result, any error text, the `PRAGMA integrity_check` output and outbox row counts, the server-side
   action/job counts with the `smush logs` output, and the pass/fail verdict per attempt. If you are not going to run
   this, do not leave it silently unexecuted: record an explicit acceptance — “NATIVE-013 power-loss durability:
   accepted owner gate, not executed” — in `docs/STATUS.md` and on the `NATIVE-013` row of `docs/THREAT-MODEL.md`,
   and leave the power-loss half of `AC-11` unchecked.

### 7. Apple outbox power-loss durability (`NATIVE-013`)
The Apple half of the same gate. The host app's outbox is the shared `CapabilityBroker` SQLite store
(`baseDirectory/outbox.sqlite`, `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1764`,
class `SQLiteOutboxStore`, `OutboxStore.swift:211`) and has no integrity-check surface, so the evidence here is
behavioural: the app must open after the reboot and the server must show exactly one effect per queued action.
Simulator and Watch-simulator results do not count (`OutboxProcessKillTests` in CI is a simulator process kill, not a
power cut). Nothing below has been executed and no result is claimed.

1. Complete [§1](#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011) and
   [§2](#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012) first. Record the
   release SHA, iPhone model + iOS version (`Settings → General → About`, or `xcrun devicectl list devices`) and, for
   the Watch branch, watch model + watchOS version.
2. Look up and write down the forced power-off for your hardware — no iPhone or Watch has a removable battery, so a
   forced restart is the closest available equivalent and the record must say so: iPhone 8 and later, quickly press
   Volume Up, quickly press Volume Down, then hold Side until the Apple logo appears; iPhone 7 / 6s, hold Side +
   Volume Down; Apple Watch, hold Side + Digital Crown.
3. Take the device offline (iPhone: airplane mode, or stop the server), then perform at least five increments in
   `dev.smush.example.counter`, one at a time, and write down the expected sequence.
4. Cut power while a write is in flight: trigger one more increment and perform the step-2 forced power-off within
   that same second. Confirm the screen is black with no Apple logo, and leave it off at least two minutes.
5. Boot, unlock, and open Smush while still offline; record whether it launched, what it showed as pending, and any
   storage error or crash it surfaced. Then restore connectivity with the app in the foreground and confirm exactly
   once per queued action:
   ```bash
   smush logs --app dev.smush.example.counter --device <device-id> --json
   smush apps inspect dev.smush.example.counter --json
   ```
6. Repeat steps 3–5 at least three times, moving the cut to just before, during and just after an increment. Then
   repeat on the Apple Watch with the iPhone powered off (the Watch uses the same shared `CapabilityBroker` outbox
   store), recording what its connectivity actually was.
7. Evidence to paste into the `NATIVE-013` / `AC-11` / `AC-04` / `N-01` / `N-02` / `M3` rows of `docs/STATUS.md`:
   release SHA, device models + OS versions, the forced-power-off method used and the fact that it is not a battery
   disconnect, per attempt the in-flight action, boot result, app-side error text if any, server-side action/job
   counts with the `smush logs` output, and the verdict per attempt. Same acceptance rule as §6 step 9: if the owner
   declines to run it, record “NATIVE-013 power-loss durability: accepted owner gate, not executed” in `STATUS.md`
   and on the `NATIVE-013` row of `docs/THREAT-MODEL.md` instead of leaving it silently unexecuted.
