# Research: keychain errSecMissingEntitlement (-34018) in unsigned simulator builds

Date: 2026-07 (sources 2020–2026, incl. Xcode 26.x/27.x-era reports).
Scope: `.github/workflows/apple-simulator.yml` builds with `CODE_SIGNING_ALLOWED=NO`;
`DeviceKey.loadOrCreate` (clients/apple/Packages/SmushCore/Sources/SmushCore/DeviceKey.swift:299-337)
gets OSStatus **-34018 (errSecMissingEntitlement)** from `SecItemAdd` on the watchOS simulator,
the UI shows the "Identity Key Error" banner (HostShellView.swift:1407), and the launcher UI
tests can't seed fixture apps.

## 1. Does an unsigned simulator app get keychain access at all?

**No.** The simulator's securityd authorizes keychain access from entitlements embedded in the
app binary (`application-identifier` / `keychain-access-groups`). A fully unsigned build
(`CODE_SIGNING_ALLOWED=NO`) has no entitlements at all, so every `SecItem*` call fails with
-34018 ("Client has neither application-identifier nor keychain-access-groups entitlements").
This is documented behavior since Xcode 8.1 release notes and still true on the current SDKs:

- Apple, errSecMissingEntitlement: access is determined by the `keychain-access-groups` or
  `application-identifier` entitlement —
  https://developer.apple.com/documentation/security/errsecmissingentitlement
- Xcode 8.1 release notes: "Keychain APIs may fail to work in the Simulator if your entitlements
  file doesn't contain a value for the application-identifier entitlement" (quoted at
  https://dkimitsa.github.io/2020/01/05/simulator-enabling-security-framework-err-34018-fix/ —
  that post also shows the exact `__TEXT,__entitlements` payload Xcode embeds, including
  `application-identifier` and a `keychain-access-groups` array equal to the app id).
- Nov 2026 local reproduction on iPhone 17 Pro / iOS 26.5 sim, Xcode 27.2: unsigned
  `CODE_SIGNING_ALLOWED=NO` → `add=-34018, update=-34018, read=-34018`; ad-hoc
  `CODE_SIGNING_ALLOWED=YES CODE_SIGN_IDENTITY="-" DEVELOPMENT_TEAM=""` → round-trip passes:
  https://github.com/nekko-labs/nekko-agent/issues/1096
- The same holds on watchOS simulators: a watchOS/XcodeGen app signs simulator builds ad-hoc
  because "CODE_SIGNING_ALLOWED=NO strips the keychain entitlement, and the app then cannot store
  a PIN": https://github.com/chornge/halotap/blob/main/Makefile (see `XCODEBUILD`, `test-watch`
  targets; device compile-check builds stay `CODE_SIGNING_ALLOWED=NO`).

**Ad-hoc signing is the standard fix and needs no secret.** `codesign -s -` /
`CODE_SIGN_IDENTITY=-` uses the pseudo-identity "-" which creates an *ad-hoc* signature
(Apple: "No identity may be retrieved from it… set by Code Signing Services when you create an
ad-hoc signature" — https://developer.apple.com/documentation/security/seccodesignatureflags/adhoc).
It requires no certificate, no private key, no provisioning profile, and no Apple account;
Xcode surfaces it as "Sign to Run Locally". Several CI setups run it on GitHub macOS runners
with `DEVELOPMENT_TEAM=""` and zero signing secrets:
- https://github.com/nekko-labs/nekko-agent/issues/1096 (nightly workflow uses exactly
  `CODE_SIGNING_ALLOWED=YES CODE_SIGN_IDENTITY="-" DEVELOPMENT_TEAM=""` on the runner)
- https://git.dev.xorp.hu/miszterx/MacTaiga/commit/4ea6844d4b5848b081512237c1dfbdea936ddc9a
  (`SIGNING_ARGS='CODE_SIGN_IDENTITY=- CODE_SIGNING_REQUIRED=NO CODE_SIGNING_ALLOWED=YES'`,
  switched because "a completely unsigned build does not have [an application-identifier]
  entitlement, so … would fail with errSecMissingEntitlement"; same in its fastlane `xcargs`)
- https://github.com/AkinoKaede/hibiki/blob/main/ios/README.md ("For simulator tests that
  exercise Keychain storage, keep code signing enabled (ad hoc signing with
  CODE_SIGN_IDENTITY=- is sufficient)")

Note the flag combination matters: `CODE_SIGN_IDENTITY=-` alone does nothing if
`CODE_SIGNING_ALLOWED=NO` — signing must be allowed. `CODE_SIGNING_REQUIRED=NO` is belt-and-braces
so builds that opt out elsewhere don't hard-fail; the essential pair is
`CODE_SIGNING_ALLOWED=YES CODE_SIGN_IDENTITY=-` (with `DEVELOPMENT_TEAM=""` so no team lookup).

## 2. Do kSecAttrAccessGroup / keychain-access-groups / kSecUseDataProtectionKeychain change this?

**No, and don't add them.**

- The failure is the *absence* of any app identity, not a wrong access group. Passing
  `kSecAttrAccessGroup` in a query without the corresponding `keychain-access-groups` entitlement
  produces the same -34018 (Apple errSecMissingEntitlement doc, above;
  https://stackoverflow.com/questions/20344255/secitemadd-and-secitemcopymatching-returns-error-code-34018-errsecmissingentit).
  Our code correctly omits `kSecAttrAccessGroup` (grep of `SmushCore/Sources` shows no use);
  the app's default access group is its app identifier, which only exists once the binary is
  signed ad-hoc. An entitlements file alone is useless without a signature embedding it
  (dkimitsa post, above). Keychain sharing / app-group access groups are unnecessary: launcher
  and one app process share the same default group.
- `kSecUseDataProtectionKeychain` is a **macOS-only** key: it opts macOS `SecItem*` calls into the
  data-protection keychain instead of the legacy file keychain
  (https://developer.apple.com/documentation/security/ksecusedataprotectionkeychain,
  https://github.com/ivan-magda/swift-security-skill/blob/main/swift-security-expert/references/keychain-sharing.md).
  On iOS/watchOS — and their simulators — the data-protection keychain is the only keychain, so
  the flag is a no-op here and cannot fix signing-gated access.

## 3. DEBUG-only in-memory key-store fallback: risks

An `-SmushSimKeychainFallback`-style argument that swaps `SystemKeychainAccess` for an in-memory
`KeychainAccessing` in DEBUG would make the tests run, but:

- **Test/prod divergence**: `loadOrCreateKeychainSoftwareKey` (the actual A-01 path) would never
  execute on simulators; the -34018 could regress unnoticed outside CI.
- **AC-01/`storageKind` integrity**: the key would report `keychainSoftware` (or a fake kind) while
  being memory-only, or force a new kind; A-01 requires the recorded kind to be truthful.
- **Persistence semantics differ**: a memory store dies with the process, so anything that
  re-launches the app (XCUITest teardown/relaunch, crash-recovery follow-ups, `simctl terminate`)
  silently rotates the device identity; the keychain on a booted simulator persists across
  launches. Tests would pass while teaching the wrong mental model.
- **Release-leak risk**: a fallback compiled under `#if DEBUG` is safe, but a launch-argument-gated
  escape hatch in shipping code is an attack surface for a platform whose identity key anchors DPoP.
- The code already has `DeviceKey.ephemeralForTesting()` for unit tests; widening it to UI tests
  hides a real environment misconfiguration that the signing fix removes outright.

Verdict: acceptable only as a temporary unblock; do not prefer it.

## 4. Recommendation

Sign **simulator test/build invocations** ad-hoc; keep device/Release compile-check builds unsigned.

Workflow (`.github/workflows/apple-simulator.yml`): in every `xcodebuild test` step that runs the
host app or SmushCoreTests on a simulator (iPhone UI tests, watch UI tests, both unit-test steps),
replace the trailing `CODE_SIGNING_ALLOWED=NO` with
`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`.
Leave the "Build Release apps …" step as `CODE_SIGNING_ALLOWED=NO` (it never runs the app; it only
asserts fixture exclusion, and Release must stay unsigned so nothing secret is implied — the
command-line override wins over project settings).

project.yml (`clients/apple/project.yml`) so local `xcodebuild test` behaves the same:

```yaml
settings:
  base:
    SWIFT_VERSION: "6.0"
    CODE_SIGNING_ALLOWED: "YES"
    CODE_SIGNING_REQUIRED: "NO"
    CODE_SIGN_IDENTITY: "-"
    DEVELOPMENT_TEAM: ""
```

XcodeGen writes these verbatim into the target build settings; no entitlements file, no
`CODE_SIGN_ENTITLEMENTS`, no provisioning (`CODE_SIGN_STYLE: Manual` is implied by an explicit
identity; Xcode stamps `application-identifier` + matching `keychain-access-groups` itself).
After switching, reset once locally (`xcrun simctl uninstall <device> dev.smush.local.watch`)
because keychain items written by an older build are not reachable from the newly-signed app id;
CI runners are ephemeral so it doesn't apply there.

Sources (main): Apple errSecMissingEntitlement; Apple seccodesignatureflags.adhoc; Xcode 8.1
release notes via dkimitsa.github.io (2020); nekko-labs/nekko-agent#1096 (Nov 2026, iOS 26.5 /
Xcode 27.2 A/B); chornge/halotap Makefile (watchOS simulator, XcodeGen); MacTaiga commit
4ea6844d4b; AkinoKaede/hibiki ios/README.md; Apple kSecUseDataProtectionKeychain +
ivan-magda/swift-security-skill keychain-sharing reference.
