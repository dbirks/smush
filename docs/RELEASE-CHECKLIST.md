# Smush Release Checklist (Local / Private Only — P-18)

> [!WARNING]
> **Release classification: PROTOTYPE — NOT PRODUCTION-READY.**
> Do not treat any build from this revision (`2d15ce4`) as production-ready or externally distributable until all CI gates pass, all Critical/High threat-model findings are fixed and re-reviewed (`SEC-04`, `T-03`), and **physical hardware tests pass** on watchOS, iOS, and Android (`AC-19`). Nothing is published externally without separate authorization (`P-18`).

---

## Release Gate Checklist (State at `2d15ce4`)

- [ ] **`make verify` green from a fresh clone** — `scripts/verify.sh` (`fmt`, `test-go`, `test-ts`, `test-engine`, `build`, `test-e2e`, `smoke`) has not yet been recorded green on `HEAD` (scoped Go/TS subsets and the 15-case C shim ASan/UBSan harness passed in `docs/reviews/M2-review.md`).
- [ ] **All CI workflows green** — no recorded green CI runs yet for `.github/workflows/linux-core.yml`, `.github/workflows/security.yml`, `.github/workflows/android.yml`, `.github/workflows/apple-simulator.yml`, or `.github/workflows/oci-integration.yml`.
- [ ] **Server domain packages complete & wired** — `pairing`, `devices`, `snapshots`, and `backend/wasm` are not yet committed at `2d15ce4`, and `jobs`/`releases`/`permissions`/`snapshots`/`backend` HTTP routes are still `TODO` in `internal/api/wire.go`.
- [ ] **`docs/STATUS.md` complete for all P0 acceptance tests (`AC-01`..`AC-30`)** — rows currently read `not started` (aside from partial `PKG-01`/`SDK-01`/`SDK-03`/`SDK-06`).
- [ ] **Threat model clean: zero open Critical/High findings (`SEC-04`)** — `docs/THREAT-MODEL.md` is updated to `2d15ce4`, but **5 High findings remain open** (`M1-R-002`, `M1-R-003`/`M2-001`, `M1-R-005`/`M2-002`, `M1-B2-001`, `M1-B2-002`) alongside open Medium/Low findings (`M1-R-007`..`017`, `M1-B2-006`..`008`, `M2-003`..`008`).
- [x] **License & notice files present** — `LICENSE`, `NOTICE`, and `docs/THIRD-PARTY.md` exist in `HEAD` (refreshed in commit `5958979`).
- [ ] **License audit, `govulncheck`, and `pnpm audit` pass in CI** — `scripts/license-audit.mjs` and `.github/workflows/security.yml` must pass on `HEAD` with `docs/THIRD-PARTY.md` drift-free.
- [ ] **`gitleaks` clean on full history** — run `scripts/secret-scan.sh` and `.github/workflows/security.yml` `gitleaks` job against full git history.
- [ ] **SBOM + binary checksums archived** — collect `dist/sbom.json`, `dist/license-audit.json` (`.github/workflows/security.yml` `license-and-sbom`), and `out/SHA256SUMS.txt` (`.github/workflows/linux-core.yml` `build-binaries`) for local artifacts.
- [ ] **Physical watchOS, iOS, and Android hardware tests recorded (`AC-04`, `AC-05`, `AC-10`, `AC-19`)** — **BLOCKED (owner-run)**; release must remain labelled **"prototype, not production-ready"** until hardware evidence is recorded in `docs/STATUS.md`.

---

## Owner Steps for Blocked Items

### 1. Apple Code Signing & Archive (Hosted macOS or Owner Mac — `P-09`)
No signing team, certificates, or provisioning profiles exist in this environment. Never commit `.p12`, `.mobileprovision`, or API keys to git.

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

### 2. Physical Apple Watch & iPhone LAN Verification (`AC-04`, `AC-05`, `AC-10`, `AC-21`, `AC-22`)
1. Provision a LAN HTTPS certificate for the Smush host (both `clients/apple/Watch/Info.plist` and `clients/apple/Phone/Info.plist` set `NSAllowsArbitraryLoads = false` and `NSAllowsLocalNetworking = true`, so TLS validation is never bypassed). Trust the local CA root on both iPhone and Apple Watch (`Settings -> General -> About -> Certificate Trust Settings`).
2. Start the server on your LAN host:
   ```bash
   smush serve --listen <LAN_IP>:8443 --tls-cert <cert.pem> --tls-key <key.pem> --public-url https://<LAN_HOST>:8443
   ```
3. Pair iPhone and Apple Watch using one-time enrollment phrases, deploy the signed Hello/Counter release (`AC-04`), and verify:
   - Counter increment state matches preview/Android.
   - Watch connectivity works with iPhone nearby and independently over Watch Wi-Fi (`AC-05`; record routing behavior and limitations).
   - Dictation/recording capture saves and survives offline queuing (`AC-10`; record action count and latency).
4. Record exact commit hash, commands, device OS versions, and observed results in `docs/STATUS.md`.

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
