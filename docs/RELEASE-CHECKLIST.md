# Smush Release Checklist (Local / Private Only — P-18)

> [!WARNING]
> **Release classification: prototype, not production-ready.** Spec M9 requires physical watch evidence or this classification. Physical watchOS, iOS and Android tests and signing remain owner-run and unchecked. Open Critical/High trust-boundary findings also block release under SEC-04. No external publication without separate authorization (P-18).

## Release gates

- [x] **Recorded Linux core verification** — run 47091883166 passed `make verify` on commit `a7c5d05`; see `docs/TEST-MATRIX.md`. This is historical CI evidence, not a green run on current HEAD or a fresh-clone claim.
- [x] **Recorded Android build and emulator tests** — run 47091883095 on `a7c5d05`; `android-instrumentation-reports`. Emulator evidence only.
- [x] **Recorded hosted Apple simulator tests** — run 47089630188 on `3bd3f8b`; `apple-simulator-results`. Simulator evidence only; one core test skipped according to `docs/STATUS.md`.
- [ ] **Current revision and full CI gates** — rerun Linux core, Android and Apple on the release commit; obtain green security and OCI integration workflows. The cited runs do not establish current HEAD or physical-device behavior.
- [ ] **Server completion and acceptance** — `24e0392` wires releases and sync; `2f9dcb8` wires jobs, permissions and snapshots. Pairing, devices and backend WASM work is incomplete; complete and verify them and outstanding acceptance rows in `docs/STATUS.md`.
- [ ] **Threat model: zero open Critical/High findings and independent re-review** — see `docs/THREAT-MODEL.md` findings register, including open server, build, native and M8 findings. A fix commit alone is not re-review evidence.
- [x] **License and notice files present** — `LICENSE`, `NOTICE`, and `docs/THIRD-PARTY.md` refreshed in `5958979`.
- [ ] **License audit, `govulncheck`, and `pnpm audit` pass in security CI** — obtain and record a green security run for the release commit and verify notice drift.
- [ ] **`gitleaks` clean on full history** — run `scripts/secret-scan.sh` and the full-history security job; resolve M9-001 and M9-002 before relying on scan/log evidence.
- [ ] **QR pairing (`AC-22`) on a TLS server with a physical iPhone** — owner follows step 2.3 below and records the pin-match and pairing result; watch pairing stays phrase-only.
- [ ] **SBOM and binary checksums archived** — collect `dist/sbom.json`, `dist/license-audit.json`, and `out/SHA256SUMS.txt` from the release-commit CI artifacts and record run IDs.
- [ ] **Apple signed archives and physical watchOS/iOS verification** — owner follows steps 1–2 below and records commit, hardware, OS, TLS, connectivity, offline, voice and recovery results in `docs/STATUS.md`.
- [ ] **Android signed APK and physical Android verification** — owner follows step 3 below and records commit, hardware, OS, LAN enrollment, counter and offline results in `docs/STATUS.md`.

### Automated pre-release gates (local Linux tooling; run on the release commit and record the run)

These are the automated checks that must be green for the release commit. None of them is physical-device or
signing evidence, and none is a CI-green claim until its run ID is recorded in `docs/STATUS.md`.

- `make verify` (`scripts/verify.sh`) — the single Linux entry point. Steps, in order, first failure aborts:
  `fmt` (gofmt over `cmd internal`), `test-redaction` (`scripts/test-verify-redaction.sh` drives the shipped
  log-redaction filter via `--redact-stdin`; M8-002/M9-002), `third-party` (`docs/THIRD-PARTY.md` must match
  `node scripts/license-audit.mjs --markdown`), `test-go`, `test-ts`, `sdk-fixture`
  (`scripts/regen-sdk-fixture.sh --check` — the SDK-built counter fixture must regenerate byte-identical),
  `test-engine`, `build`, `test-e2e`, then the release-binary `smoke` step (skippable with `SKIP_SMOKE=1`).
- `make e2e-preview` (`scripts/e2e-preview.sh` + `scripts/e2e-preview.mjs`, `6242f26`) — out-of-repo evidence for
  AC-01/AC-03/W-02: packs the SDK kit, installs and deploys Hello/Counter/Idea Inbox into a temp dir outside the
  repo, serves them from a `smush serve` whose `PATH` has no `node`/`npm`/`npx`/`pnpm`/`corepack`, and drives the
  console preview in Chromium across the watch, iPhone and Android profiles (taps and dictation capture included);
  the `6242f26` commit message records 34/34 checks, and `docs/TEST-MATRIX.md` records 31/31 on `7d4430a` from a dirty
  working tree — rerun on the release commit and record it. Screenshots land in `.work-e2e-preview/` (uncommitted).
  Browser evidence only — it emulates device viewports, it is not hardware.
- `make license-audit` / `make secret-scan` — `7428929` extends the license audit to Android Gradle and Apple
  dependencies with a POM-verified map and checks the MIT license text inside the fetched QuickJS-NG source
  (M0-004); `scripts/secret-scan.sh` runs gitleaks over the push range plus the working or HEAD tree (`SCAN_TREE=head`).

---

## Owner Steps for Blocked Items

### 1. Apple Code Signing & Archive (Hosted macOS or Owner Mac — `P-09`, ADR-0011)
No signing team, certificates, or provisioning profiles exist in this environment. Never commit `.p12`, `.mobileprovision`, or API keys to git.
Per `docs/DECISIONS.md` **ADR-0011**, CI never signs: hosted macOS runs build/test with `CODE_SIGNING_ALLOWED=NO` on simulators only,
device signing happens on the owner's own Mac, and no certificate, profile or App Store Connect key is ever stored in the repo or in
Actions secrets. Simulator results are recorded separately and never presented as device evidence.

1. Choose your Apple Developer Program Team ID (`<TEAM_ID>`) and ensure provisioning profiles / automatic signing exist for `dev.smush.local.phone` and `dev.smush.local.watch` (from `clients/apple/project.yml`), or override `PRODUCT_BUNDLE_IDENTIFIER` locally.
2. Fetch the pinned QuickJS-NG amalgamation, sync into `SmushCore`, and generate the Xcode project:
   ```bash
   ./scripts/fetch-quickjs.sh
   ./clients/apple/scripts/sync-engine.sh
   cd clients/apple && xcodegen generate
   ```
3. Archive signed builds (pass `DEVELOPMENT_TEAM=<TEAM_ID>` and allow code signing):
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
4. Export/install locally onto your paired iPhone and Apple Watch via Xcode Organizer / `devicectl` (personal development / internal-only per `P-18`).

### 2. Physical Apple Watch & iPhone LAN Verification (`AC-04`, `AC-05`, `AC-10`, `AC-21`, `AC-22`; ADR-0012)
Follow the plan in `docs/DECISIONS.md` **ADR-0012**: LAN HTTPS with a locally trusted CA and an out-of-band SPKI pin checked on first
contact, ATS/cleartext left disabled, no relay or public exposure in V1. Results are owner-recorded; nothing below has been executed.

1. Provision a LAN HTTPS certificate for the Smush host and trust its local CA root on both iPhone and Apple Watch (`Settings -> General -> About -> Certificate Trust Settings`). Both Apple plist files disable arbitrary loads; the first-use pinning issue NATIVE-002 remains open, so supply and verify an out-of-band server SPKI pin when pairing.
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
   This LAN setup has not been executed by the documentation pass that fixed M9-003; the commands above are the
   supported form, not recorded evidence. Do not mark this gate satisfied until the owner runs it on a test host
   and records the observed results in `docs/STATUS.md`.
3. **QR pairing (`AC-22`)** — on the TLS-enabled server, open the console **Pair a device** page (`/devices/pair`, `0322a80`), which
   renders `GET /admin/pairing/qr` (admin-scoped; the server refuses a non-https `public_url`, and the `spki` field is
   absent when TLS is not configured). The QR carries a `smush://pair?v=1&url=…&spki=…` payload — discovery
   URL plus leaf SPKI pin only, no long-lived credential. Scan it from the iPhone scanner (`afbadfb`; the scanner parses the payload and
   prefills the server URL and pin, with a paste-link fallback), confirm the pin matches the server certificate you provisioned in step 1,
   and complete pairing; the watch stays phrase-only. Record the device, OS, server commit, pin match/mismatch outcome and any refusal in
   `docs/STATUS.md`. Unchecked until run: no physical QR pairing evidence exists.
4. Pair iPhone and Apple Watch using one-time enrollment phrases, deploy the signed Hello/Counter release (`AC-04`), and verify:
   - Counter increment state matches preview/Android.
   - Watch connectivity works with iPhone nearby and independently over Watch Wi-Fi (`AC-05`; record routing behavior and limitations).
   - Dictation/recording capture saves and survives offline queuing (`AC-10`; record action count and latency).
5. Record exact commit hash, commands, device OS versions, and observed results in `docs/STATUS.md`.

### 3. Android Signed Release APK (Local Keystore — Never Commit Keys)
`clients/android/app/src/main/res/xml/network_security_config.xml` enforces `cleartextTrafficPermitted="false"`. Keep keystores outside the repository directory.

1. Create or locate your local keystore outside the repo (for example `~/.smush/android-release.jks`):
   ```bash
   keytool -genkeypair -v -keystore ~/.smush/android-release.jks \
     -keyalg RSA -keysize 2048 -validity 10000 -alias smush-release
   ```
2. Fetch QuickJS-NG and build the release APK:
   ```bash
   ./scripts/fetch-quickjs.sh
   cd clients/android && ./gradlew :app:assembleRelease
   ```
3. Sign and align the APK locally with Android build-tools (`37.0.0`):
   ```bash
   "$ANDROID_HOME/build-tools/37.0.0/zipalign" -v -p 4 \
     clients/android/app/build/outputs/apk/release/app-release-unsigned.apk \
     /tmp/smush-app-aligned.apk

   "$ANDROID_HOME/build-tools/37.0.0/apksigner" sign \
     --ks ~/.smush/android-release.jks \
     --ks-key-alias smush-release \
     --out /tmp/smush-app-release-signed.apk \
     /tmp/smush-app-aligned.apk
   ```
4. Install on a physical Android device (`adb install -r /tmp/smush-app-release-signed.apk`), enroll over LAN HTTPS, run the Hello/Counter + offline outbox checks, and record the evidence in `docs/STATUS.md`.
