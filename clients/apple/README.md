# Smush Apple Native Client (watchOS + iOS)

## Architecture

- **`Packages/SmushCore`** (SwiftPM, `swift-tools-version: 6.0`, watchOS 10+ / iOS 17+ / macOS 14+):
  - **`CQuickJS`**: C target wrapping the QuickJS-NG amalgamation (`engines/quickjs/src/`) and `engines/quickjs/shim/smush_engine.{c,h}`. `scripts/sync-engine.sh` copies those files into `Sources/CQuickJS/` (gitignored) and `include/CQuickJS.h` exports `smush_engine.h` only.
  - **`SmushCore`**:
    - `Engine.swift`: single serial `DispatchQueue` wrapper over `SmushEngine` with `DispatchSourceTimer` timers and `Unmanaged` callback boxing.
    - `Protocol.swift`: `Codable` models for `UiTree`, `UiNode`, `UiEvent`, `BridgeRequest`, `BridgeResponse`, `SmushError`, `ReleaseManifest`, `SignedRelease`, `TrustKey`, and §6.1 message envelopes.
    - `TreeValidator.swift`: enforces depth `<= 32`, node counts (`<= 500` watch / `<= 2000` phone), byte limits, unique IDs, leaf constraints, prop schemas, and opaque `h<digits>` handler tokens.
    - `Renderer.swift`: SwiftUI renderer for `Screen`, `VStack`/`HStack`/`ZStack`, `ScrollView`, `Text`, `Button`, `Toggle`, `TextInput`, `Progress`, `Divider`, `Spacer`, `List`, `EmptyState`, `Icon` (SF Symbols mapping table), and an explicit `"Unsupported: <type>"` diagnostic view for unsupported node types.
    - `AppInstance.swift`: `@MainActor ObservableObject` managing JS evaluation, `ui.commit` validation, UI event dispatch, and bridge request routing.
    - `CapabilityBroker.swift`: `actor` implementing `log.*`, `device.info`, `storage.{get,set,delete,keys}` (per-app `Application Support/Smush/apps/<appId>/kv.json`), and `haptics.play` (`WKInterfaceDevice` / `UIImpactFeedbackGenerator`), returning `UNAVAILABLE` for unknown methods and `DENIED` for ungranted capabilities.
    - `ReleaseVerifier.swift` & `ReleaseCache.swift`: verifies detached Ed25519 signatures over raw UTF-8 manifest bytes before parsing, checks object SHA-256 hashes, stages atomically, tracks current + previous last-known-good generations, and enforces a 2-second boot-attempt watchdog with automatic fallback.
    - `DeviceKey.swift` & `DPoP.swift`: P-256 identity key (`kSecAttrTokenIDSecureEnclave` with Keychain software fallback and explicit `storageKind` flag), RFC 7638 thumbprint, and ES256 `dpop+jwt` proof generation/verification.
    - `APIClient.swift` & `ServerStore.swift`: Keychain-backed session state and `URLSession` client blocking cross-origin credential redirects.
    - `HostShellView.swift`: shared trusted native chrome (`ⓢ` toolbar button, Apps list, Safe Mode, Pairing screen, Sync now, Diagnostics, Version, and `-SmushDemo` / `-SmushSafeMode` launch routes).
- **`Watch/` (`SmushWatch`, watchOS 10.0)**: Standalone SwiftUI `WKApplication` target (`dev.smush.local.watch`).
- **`Phone/` (`SmushPhone`, iOS 17.0)**: iOS SwiftUI target (`dev.smush.local.phone`).
- **`project.yml`**: XcodeGen spec generating `Smush.xcodeproj` in CI (no `.xcodeproj` committed).

## Simulator CI Verification

Workflow: [`.github/workflows/apple-simulator.yml`](../../.github/workflows/apple-simulator.yml)

1. Selects pinned Xcode (`/Applications/Xcode_26.6.app`) on `macos-26`.
2. Runs `scripts/fetch-quickjs.sh` and `clients/apple/scripts/sync-engine.sh`.
3. Installs pinned XcodeGen (`2.49.0`) and runs `xcodegen generate`.
4. Discovers available watchOS and iOS simulators dynamically via `xcrun simctl list devices available -j` (fails explicitly if no watchOS simulator runtime is present).
5. Runs unsigned (`CODE_SIGNING_ALLOWED=NO`) `xcodebuild test` for:
   - `SmushCoreTests` (unit tests: engine hello/counter/loop-interrupt, tree validation, Ed25519 release verification, DPoP proofs, release cache 2s fallback)
   - `SmushWatchUITests` (watchOS simulator: counter demo tap `0` -> `1`, trusted menu reachability, `-SmushSafeMode YES` native list without JS)
   - `SmushPhoneUITests` (iOS simulator: same E2E checks)
6. Uploads `.xcresult` bundles (including `XCUIScreen.main.screenshot()` attachments) as workflow artifacts.

## Signed Physical Device Build (Manual Owner Procedure)

Physical device builds are **never** run in CI from pull requests and require the owner's Apple Developer account outside CI:

1. Override bundle identifiers in a local XcodeGen override or Xcode signing settings:
   - `dev.smush.local.watch` -> your unique reverse-DNS watch bundle ID
   - `dev.smush.local.phone` -> your unique reverse-DNS phone bundle ID
2. On a Mac with Xcode:
   ```bash
   ./scripts/fetch-quickjs.sh
   ./clients/apple/scripts/sync-engine.sh
   cd clients/apple && xcodegen generate
   open Smush.xcodeproj
   ```
3. Enable automatic signing (or manual development provisioning profiles) with your `DEVELOPMENT_TEAM` for `SmushWatch` and `SmushPhone`, register your physical iPhone and Apple Watch UDIDs, and build/install via Xcode over USB/Wi-Fi.
4. Before any non-personal distribution, review Apple Developer Program terms and App Review Guidelines 2.5.2, 4.7, and 4.7.2 (see `SMUSH_IMPLEMENTATION_SPEC.md` N-04).

## Known Gaps (M0/M3 Scope)

- **ATS local networking**: `NSAllowsLocalNetworking` is enabled for LAN server discovery only (`NSAllowsArbitraryLoads` is `false`); it is **not** a TLS-trust bypass. Self-signed LAN servers require trusting the server CA on-device or pinning TLS trust in a subsequent milestone.
- **Storage**: `storage.*` currently uses atomic per-app `kv.json` files under `Application Support/Smush/apps/<appId>/`; typed SQLite collections (`K-03`) are deferred.
- **Voice capture**: `NSMicrophoneUsageDescription` is declared, while live microphone streaming/dictation bridge handlers (`voice.*`) are not yet wired in M0/M3.
- **UI primitives**: `Image`, `Picker`, `Slider`, `NavigationLink`, and `Modal` currently render `"Unsupported: <type>"` diagnostics until asset loading and modal navigation are wired.
- **Physical watch hardware gate**: Simulator tests do not validate physical watch Wi-Fi LAN reachability, TLS trust, wrist-down backgrounding, or Secure Enclave key creation (simulators use the Keychain software fallback).
