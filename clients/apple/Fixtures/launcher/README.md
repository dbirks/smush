# Apple launcher UI-test fixtures (AC-08, P-12)

Signed fixture releases copied into the `SmushWatch` and `SmushPhone` app bundles by `clients/apple/project.yml`.
They exist so `SmushWatchUITests` / `SmushPhoneUITests` can seed a host with **more than one installed app** and
drive real launcher navigation, instead of only the single `-SmushDemo counter` release.

Seeded with the `-SmushFixtureApps <name>[,<name>...]` launch argument, handled by
`SmushHostController.seedFixtureAppsForTesting` in `Packages/SmushCore/Sources/SmushCore/HostShellView.swift`.
Names are the part between `fixture-` and the extension.

| Name    | Bundle                     | Envelope                          | `appId`                | `displayName`  | Source of the JS                                                                 |
| ------- | -------------------------- | --------------------------------- | ---------------------- | -------------- | ------------------------------------------------------------------------------ |
| `app-a` | `fixture-app-a.js`         | `fixture-app-a.signed.json`       | `dev.smush.test.a`     | `Test App A`   | `clients/android/app/src/androidTest/assets/recovery/a1.js` (byte-identical)     |
| `app-b` | `fixture-app-b.js`         | `fixture-app-b.signed.json`       | `dev.smush.test.b`     | `Test App B`   | `clients/android/app/src/androidTest/assets/recovery/b1.js` (byte-identical)     |
| `crash` | `fixture-crash.js`         | `fixture-crash.signed.json`       | `dev.smush.test.crash` | `Crashing App` | `clients/android/app/src/androidTest/assets/launcher/crash.js` (byte-identical)  |

`app-a` / `app-b` are the raw §6.1 counter (testId `count-value`, `increment`); `crash` throws inside `start()`, so
booting it exercises the boot-attempt watchdog fallback.

## Signing

Every envelope is a `SignedRelease` whose `manifest` is the RFC 8785 canonicalisation of the manifest below, signed (Ed25519, base64) with the **TEST ONLY** seed in `protocol/fixtures/releases/test-signing-key.txt` — the same
key already pinned as `SmushHostController.demoTestOnlyTrustKey` (`keyId` `SOf2RF7Qf0uxhi0DAzDVzQ`). It is not a
secret; nothing here is trusted outside the debug/simulator UI-test launch flags.

Canonical manifest fields (only `appId`, `appUuid`, `displayName`, `entryObject`, `entryBytes` differ per fixture):

```
schemaVersion 1 · generation 1 · parentGeneration null · runtimeRange ">=1.0.0 <2.0.0" · sdkVersion "1.0.0"
uiProtocolVersion 1 · targets ["android","ios","preview","watchos"] · entryKind "script"
assets [] · requestedCapabilities [] · storageSchemaVersion 0 · createdAt "2026-12-03T00:00:00Z"
```

Regenerate with any RFC 8785 + Ed25519 signer, or with the Go helpers (same path the counter golden uses, see
`go test ./internal/releases/ -run BundleFixture -update`):

```go
m := &releases.Manifest{SchemaVersion: 1, AppID: "dev.smush.test.a", AppUUID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    DisplayName: "Test App A", Generation: 1, RuntimeRange: ">=1.0.0 <2.0.0", SDKVersion: "1.0.0",
    UIProtocolVersion: 1, Targets: []string{"android", "ios", "preview", "watchos"}, EntryKind: "script",
    EntryObject: "sha256:<hex of bundle>", EntryBytes: <len bundle>, Assets: []releases.Asset{},
    RequestedCapabilities: []string{}, CreatedAt: "2026-12-03T00:00:00Z"}
canonical, _ := releases.Canonical(m)
sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, canonical)) // priv = ed25519.NewKeyFromSeed(test seed)
```
