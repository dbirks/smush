# Native clients independent review

Review of committed HEAD `433e35c9b9b1d525687dbba6d752f9d482fb8ea4`, 2026-12-03. Findings are code-path analyses, not device reproductions. High findings require resolution and re-review before release.

## Findings

### NATIVE-001 — High — Apple grants fail open and revocations are not applied

`clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:103`, `clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:319`, `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:573`: an up-to-date deployment skips grant processing, an empty grant list becomes nil, and an empty stored grant set falls back to the manifest's requested capabilities. Thus an app requesting storage or haptics can receive it without an effective grant, and revocation on an unchanged deployment does not update a running or subsequently launched app. The parser also accepts matching capability entries without inspecting their decision. Keep current grants independently of releases, interpret only explicitly granted entries, default deny, and update or stop running instances on revocation; rollback must use current security state. Test empty, denied, revoked, unchanged-deployment and rollback cases through the shell, not only broker unit tests.

### NATIVE-002 — High — Apple permits cleartext enrollment and credentials on local networks

`clients/apple/Packages/SmushCore/Sources/SmushCore/HostShellView.swift:300`, `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift:657`, `clients/apple/Phone/Info.plist:39`, `clients/apple/Watch/Info.plist:35`: pairing accepts HTTP, endpoint construction does not enforce HTTPS, and ATS permits local networking. Local HTTP requests may therefore transmit device codes, tokens and the release trust root without TLS; a network attacker can substitute the enrollment trust root. Require HTTPS for all production endpoints, including local hosts, and provide an authenticated certificate/trust bootstrap. Test HTTP rejection, untrusted and substituted certificates, and redirects on both targets. Android enforces HTTPS in its API client but also relies on platform certificate trust rather than a separately pinned server certificate.

### NATIVE-003 — High — Android activation can mark a non-rendering app healthy and lose recovery

`clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:75`, `clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:54`: any guest `ready` message promotes the candidate without a validated UI commit or mounted UI. An app can send ready and then fail or never render, replacing a healthy release. The boot journal is only consulted by `recover()` on the caught sync failure path; startup and `bundle()` read the current pointer directly. Pointer updates and sequence persistence are separate, so interruption can leave activation and replay state inconsistent. Require a host-validated UI health check, recover unfinished boots on startup, and journal activation and sequence durably together. Test no UI, fatal after ready, process death at each transition, full disk and sequence replay. The existing cache test exercises a normal recover call, not these app lifecycle paths.

### NATIVE-004 — High — Apple watchdog can hang instead of timing out

`clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:496`: the boot task waits in a checked continuation that is only resumed by a healthy commit or fatal callback. When the timeout wins, `cancelAll()` does not resume that continuation; structured task groups wait for their children before returning. A silent guest can therefore prevent the timeout from returning, blocking failure handling and rollback. Make the pending boot observation cancellation-aware and ensure the timeout resolves it exactly once. Test a guest that sends neither commit nor fatal and assert rollback completes within a bound.

### NATIVE-005 — High — Cached releases are executed without rechecking integrity

`clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:580`, `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:21`, `clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:59`: both platforms check objects before staging, but later launch reads cached bundle bytes without verifying their hash; Apple also decodes the cached manifest without re-verifying its signature. Corruption after staging or an interrupted write can execute altered code or break offline recovery. Persist the signed envelope and verify signature, identity, sizes and hashes before every boot and fallback; quarantine failures and choose a verified previous release or safe mode. Add corruption tests for current and previous bundles, manifests and assets.

### NATIVE-006 — Medium — Android guest bridge is not connected

`clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:130`, `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:11`: the running host handles only `ui.commit`; it creates storage but never routes `bridge.request` to the broker or delivers responses. SDK storage, device info, logging and haptics calls cannot work in deployed apps; broker unit tests do not test the actual host. Connect a bounded asynchronous dispatcher with trusted instance identity and current grants, default deny, cancellation and response delivery. Test actual guest requests, denied calls and cross-app isolation on Android.

### NATIVE-007 — Medium — Outbox and authenticated signing-key rotation are missing

`clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:81`, `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:42`: both clients use enrollment-pinned signing keys and have no processing of old-key-signed rotation statements. A legitimate rotation cannot be adopted without re-enrollment. Neither native client implements the J-02 durable outbox or its grant, target and account binding, retry, cancellation and conflict rules. Implement authenticated rotation or an explicit re-enrollment flow; implement the outbox before exposing it, with tests for rotation chain/tampering and queued operations across server changes, revocation, crashes and lost responses. These are missing capabilities, not evidence of an existing cross-account send.

### NATIVE-008 — Medium — DPoP nonce challenges and clock recovery are absent

`clients/android/core/src/main/kotlin/com/smush/core/Dpop.kt:16`, `clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:20`, `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift:645`: Android proof creation has no nonce parameter; Apple can construct a nonce claim but its API requests do not consume or retry a server nonce challenge. Both use local wall time without a bounded skew recovery path. A server requiring a nonce or a device with significant clock skew cannot authenticate reliably. Handle authenticated nonce challenges with fresh proofs and bounded retry, and surface or safely correct skew; test both along with ath, URI normalization, replay and redirects using shared vectors. `protocol/fixtures/dpop` is absent in this snapshot.

### NATIVE-009 — Medium — Identity and credential fallback can silently lose pairing

`clients/apple/Packages/SmushCore/Sources/SmushCore/DeviceKey.swift:142`, `clients/apple/Packages/SmushCore/Sources/SmushCore/ServerStore.swift:72`, `clients/android/app/src/main/kotlin/com/smush/app/DeviceKey.kt:12`: Apple silently falls back to an ephemeral key if persistent key creation fails, and deletes the old session before adding the new one while ignoring Keychain errors. A restart or failed token rotation persistence can strand the paired identity. Android reports only whether StrongBox was requested on creation and returns false for existing keys, without recording actual hardware backing or software fallback. Fail explicitly on persistence errors, update credentials safely, and record actual key security level across reloads. Test Keychain failure, interrupted rotation, and Android hardware/software fallback on suitable devices.

## Verified OK

- Both release verifiers check Ed25519 signatures against enrollment-pinned keys over the supplied manifest bytes before decoding the manifest. Both stage paths check bundle and asset hashes. These observations do not cover later cache integrity or complete schema conformance.
- Android rejects non-HTTPS base URLs and disables redirects and cleartext in its manifest. Apple blocks cross-origin redirects. The native clients use platform TLS validation; a server-specific TLS trust bootstrap was not found.
- Android Keystore requests P-256 signing and attempts StrongBox; Apple requests Secure Enclave private-key usage with device-only Keychain protection and has a software fallback. Actual hardware backing was not observed.
- Apple broker dispatch is allowlisted and has unit tests for storage denial and quota. Android broker has an allowlist but is not wired into the app runtime. No native guest route to approve permissions or execute debug commands was found; end-to-end adversarial coverage was not established.
- Existing unit tests cover selected DPoP claims, release signatures, object staging and recovery; Android core tests do not run the app, JNI, Keystore or instrumentation paths. Apple tests were inspected but not executed.

## Checks and limits

- All code inspection and Android testing used a `git archive HEAD` snapshot; concurrent working-tree edits were excluded.
- `JAVA_HOME=~/.local/share/smush-tools/jdk ANDROID_HOME=~/.local/share/smush-tools/android-sdk ./gradlew :core:test` from `clients/android`: `BUILD SUCCESSFUL in 18s`, `4 actionable tasks: 4 executed`.
- Apple cannot be compiled in this environment. No Apple simulator, Android emulator, physical device, network trust or hardware results are claimed.
- `docs/STATUS.md` was not changed because the task authorizes only this report. This focused review is not exhaustive; platform integration, per-app data quotas, secure backup behavior and adversarial bridge tests remain unverified.
