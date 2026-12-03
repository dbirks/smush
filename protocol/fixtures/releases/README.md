# Release signing fixtures (cross-language golden vectors)

These files are **test vectors**, shared by the Go, TypeScript, Swift and Kotlin
implementations of release verification (A-03, B-03). Nothing here is secret or
production material.

- `test-signing-key.txt` — a fixed 32-byte Ed25519 seed in lowercase hex.
  **TEST ONLY — not a secret.** It is derived from a public label
  (`smush:test-signing-key:v1:TEST ONLY`, SHA-256 of that string), published in
  this repository on purpose so every language port can reproduce the same
  signatures. Never use it (or this directory) as a real signing key, and never
  let the server's real key material live anywhere near it.
- `manifest-valid.json` — pretty-printed release manifest input (draft, non-canonical rendering).
- `manifest-valid.canonical.json` — the exact RFC 8785 canonical bytes of that manifest, no trailing newline. This is what gets signed.
- `manifest-valid.signed.json` — the `SignedRelease` envelope (`manifest`, `signature`, `keyId`, `alg`).
- `manifest-tampered.signed.json` — identical to the valid envelope except one digit of `entryBytes` inside the manifest text; the original signature is kept, so verification must fail.
- `manifest-bad-path.json` — a manifest whose first asset path is `../escape`; validation must reject it with `INVALID_ARGUMENT`.

Key ID derivation: `base64url_nopad(sha256(publicKey)[:16])`.

Regenerate after deliberate changes (from `internal/releases`):

```
SMUSH_UPDATE_FIXTURES=1 go test -run TestGolden ./...
```

`TestGoldenFixtures` fails if the files and the in-memory generation disagree, so
the fixtures cannot drift silently.
