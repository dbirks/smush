# Shared Counter Bundle Fixture (AC-04)

Canonical raw §6.1 protocol counter bundle shared across browser preview, iOS, watchOS, and Android hosts.

- `bundle.js` — dependency-free raw §6.1 script bundle (`globalThis.__smushGuest = { start, receive }`) rendering `Counter` with `testId="count-value"` (`"0"`) and `testId="increment"` (`"Increment"`).
- `release.signed.json` — `SignedRelease` envelope containing the RFC 8785 canonical manifest with `entryObject` (SHA-256) and `entryBytes` of `bundle.js`, signed with the **TEST ONLY** Ed25519 seed in `../../releases/test-signing-key.txt` (not a secret).

Regenerate and verify from the repo root:

```
go test ./internal/releases/ -run BundleFixture -update
go test ./internal/releases/ -run BundleFixture
```
