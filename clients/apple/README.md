# Smush Apple Native Client (watchOS + iOS)

## Architecture

- **`Packages/SmushCore`** (SwiftPM, `swift-tools-version: 6.0`, watchOS 10+ / iOS 17+ / macOS 14+):
  - **`CQuickJS`**: C target wrapping the QuickJS-NG amalgamation (`engines/quickjs/src/`) and `engines/quickjs/shim/smush_engine.{c,h}`. `scripts/sync-engine.sh` copies those files into `Sources/CQuickJS/` (gitignored) and `include/CQuickJS.h` exports `smush_engine.h` only.
  - **`SmushCore`**:
    - `Engine.swift`: single serial `DispatchQueue` wrapper over `SmushEngine` with `DispatchSourceTimer` timers and `Unmanaged` callback boxing.
    - `Protocol.swift`: `Codable` models for `UiTree`, `UiNode`, `UiEvent`, `BridgeRequest`, `BridgeResponse`, `SmushError`, `ReleaseManifest`, `SignedRelease`, `TrustKey`, and §6.1 message envelopes.
    - `TreeValidator.swift`: enforces depth `<= 32`, node counts (`<= 500` watch / `<= 2000` phone), byte limits, unique IDs, leaf constraints, prop schemas, opaque `h<digits>` handler tokens, and per-app storage quotas (20 MiB watch / 100 MiB phone).
    - `Renderer.swift`: SwiftUI renderer for all R-03 primitives (`Screen`, `VStack`/`HStack`/`ZStack`, `ScrollView` with watchOS Digital Crown scrolling, `Text`, `Button`, `Toggle`, `TextInput`, `Picker`, `Slider`, `Progress`, `NavigationLink`, `Modal`, `Divider`, `Spacer`, `List` via `LazyVStack`, `EmptyState`, `Icon`, `Image` from verified release assets) plus explicit `"Unsupported: <type>"` diagnostics.
    - `AppInstance.swift`: `@MainActor ObservableObject` managing per-app JS evaluation, `ui.commit` validation, UI event dispatch, lifecycle events, and bridge request routing.
    - `AppStorageDB.swift` & `CapabilityBroker.swift`: `actor` implementing `log.*`, `device.{info,capabilities}`, `storage.{get,set,delete,keys,transaction}` on per-app SQLite (`import SQLite3`, `Application Support/Smush/apps/<appId>/storage.sqlite`, 20 MiB watch / 100 MiB phone quota, OS file protection), and `haptics.play` (`WKInterfaceDevice` / `UIImpactFeedbackGenerator`), returning `UNAVAILABLE` for unknown methods and `DENIED` for ungranted capabilities.
    - `ReleaseVerifier.swift`, `ReleaseCache.swift`, & `AckStateMachine.swift`: verifies detached Ed25519 signatures against the enrollment-pinned trust root over raw UTF-8 manifest bytes before parsing, checks object SHA-256 hashes and sizes, enforces monotonic deployment sequences and explicit rollback flags, stages atomically, tracks current + previous last-known-good generations, enforces a 2-second boot-attempt watchdog with automatic fallback, and validates `/device/ack` state transitions.
    - `DeviceKey.swift` & `DPoP.swift`: P-256 identity key (`kSecAttrTokenIDSecureEnclave` with Keychain software fallback and explicit `storageKind` flag), RFC 7638 thumbprint + grouped 16-char fingerprint, strict public-only JWK decoding, and ES256 `dpop+jwt` proof generation/verification.
    - `APIClient.swift`, `SyncService.swift`, & `ServerStore.swift`: Keychain-backed session state, serialized refresh-token rotation (`TokenRefreshCoordinator`), `URLSession` client blocking cross-origin credential redirects, enrollment + poll state handling (`authorization_pending`, `slow_down`, `expired_token`, `denied`, `approved`), `/device/sync` + `/objects/{hash}` + `/device/ack` orchestration.
    - `HostShellView.swift`: multi-app native launcher, isolated `AppInstance` per app, shared trusted native chrome (`ⓢ` toolbar button, Apps list, Safe Mode, Pairing screen, Sync now, foreground sync on `scenePhase == .active`, local per-app/full storage wipe, Diagnostics, Version, and `-SmushDemo` / `-SmushSafeMode` launch routes).
- **`Watch/` (`SmushWatch`, watchOS 10.0)**: Standalone SwiftUI `WKApplication` target (`dev.smush.local.watch`) observing `scenePhase`.
- **`Phone/` (`SmushPhone`, iOS 17.0)**: iOS SwiftUI target (`dev.smush.local.phone`) observing `scenePhase`.
- **`project.yml`**: XcodeGen spec generating `Smush.xcodeproj` in CI (no `.xcodeproj` committed).

## Verification Status

### Verified Locally (Linux Dev Host — No Swift Toolchain)
- Static inspection of Swift 6 (`swift-tools-version: 6.0`) strict concurrency isolation, Sendable boundaries, SQLite3 C bindings, protocol DTO alignment against `go-pairing-devices`, `go-registry-deploy`, `protocol/schemas/*.json`, and `protocol/capabilities/*.json`.
- YAML syntax validation of `.github/workflows/apple-simulator.yml`.
- Swift compilation and `xcodebuild test` **cannot run locally** on Linux because no Apple Swift/Xcode toolchain is present.

### Verified in CI (Apple Simulator Workflow)
Workflow: [`.github/workflows/apple-simulator.yml`](../../.github/workflows/apple-simulator.yml)

1. Selects pinned Xcode (`/Applications/Xcode_26.6.app`) on `macos-26`.
2. Runs `scripts/fetch-quickjs.sh` and `clients/apple/scripts/sync-engine.sh`.
3. Installs pinned XcodeGen (`2.49.0`) and runs `xcodegen generate`.
4. Discovers available watchOS and iOS simulators dynamically via `xcrun simctl list devices available -j` (fails explicitly if no watchOS simulator runtime is present).
5. Runs unsigned (`CODE_SIGNING_ALLOWED=NO`) `xcodebuild test` for:
   - `SmushCoreTests`:
     - `EngineTests`: QuickJS hello/counter roundtrip and infinite-loop interruption
     - `TreeValidatorTests`: schema bounds, invalid UI fixtures, valid UI fixtures, all R-03 node types, and asset path traversal rejection
     - `DPoPTests`: ES256 proofs, strict JWK/claim rejections, and `protocol/fixtures/dpop` vector checks
     - `ReleaseVerifierTests`: Ed25519 signature verification and `protocol/fixtures/releases` golden vector checks
     - `ReleaseCacheTests`: 2-second watchdog timeout fallback to previous good release
     - `AckStateMachineTests`: `/device/ack` state transition rules
     - `CapabilityBrokerStorageTests`: SQLite CRUD, prefix pagination, atomic transaction rollback, quotas, permissions, and local wipe
     - `SyncAndMockServerTests`: recorded `/device/sync` fixture parsing + `URLProtocol` mock server E2E (pairing -> 401 refresh rotation -> sync -> object download -> activation -> tap, plus local rollback ack sequence)
   - `SmushWatchUITests` (watchOS simulator: counter demo tap `0` -> `1`, trusted menu reachability, `-SmushSafeMode YES` native list without JS)
   - `SmushPhoneUITests` (iOS simulator: same E2E checks)
6. Uploads `.xcresult` bundles (including `XCUIScreen.main.screenshot()` attachments) as workflow artifacts.

### Requires Physical Hardware (Manual Owner Gate)
Simulator tests do **not** validate:
- Hardware Secure Enclave P-256 key generation (`Simulators` use Keychain software fallback).
- Physical Apple Watch Wi-Fi LAN reachability, wrist-down backgrounding, or physical Digital Crown feel.
- Custom LAN server CA / TLS pinning on-device (`NSAllowsLocalNetworking` is discovery-only; `NSAllowsArbitraryLoads` remains `false`).
- Signed physical-device installation (see below).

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

## Remaining Known Gaps

- **ATS local networking**: `NSAllowsLocalNetworking` is enabled for LAN server discovery only (`NSAllowsArbitraryLoads` is `false`); self-signed LAN servers require trusting the server CA on-device or pinning TLS trust in a subsequent milestone.
- **Typed SQLite collections (`K-03`)**: `storage.*` KV + transactions are backed by per-app SQLite; schema-validated typed collections (`db.*`) are deferred.
- **Voice capture**: `NSMicrophoneUsageDescription` is declared, while live microphone streaming/dictation bridge handlers (`voice.*`) remain deferred.
