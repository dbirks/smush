# M4 + M7 independent review

Review of committed HEAD `db2220ab79dd4aa972034a4b302601613ea42b1a`, 2026-12-03. Findings are code-path analyses, not reproductions. High findings require resolution and re-review before release (SEC-04).

## Findings

### M4-001 — High — Config backup retrieval bypasses app scope

`internal/snapshots/routes.go:99`, `internal/snapshots/config.go:161`: a token with admin scope restricted to app A can request `/backups/{id}/config` for app B if it obtains B's snapshot ID. The handler reads and returns that export without checking `AllowsApp`, unlike restore and pin; the middleware only scopes paths under `/apps/{id}`. B's configuration and deployment metadata are exposed. Load the snapshot first, enforce the actor's app scope against its app ID before reading the payload, and test cross-app retrieval with restricted tokens.

### M4-002 — High — Encrypted backup does not authenticate its source identity

`internal/snapshots/crypto.go:191`, `internal/snapshots/snapshots.go:178`, `internal/snapshots/snapshots.go:393`: the authenticated envelope covers its header and SQLite bytes, but the app UUID, server identity and snapshot metadata are outside it. Restore trusts the separate database row for the destination, and the plaintext hash does not bind that row to the ciphertext. If backup metadata and object references are copied or mis-associated during recovery, a valid backup for app A or another server sharing the key can be restored into app B without detection. No public import path was established in this review. Authenticate a versioned manifest containing server ID, app ID, snapshot ID and relevant generation/format as AEAD associated data or inside the encrypted payload, verify it against the intended destination before planning or applying, and require an explicit, separately authorized migration path for cross-server recovery.

### M4-003 — High — Data backups default to plaintext

`internal/snapshots/routes.go:51`, `internal/snapshots/snapshots.go:191`: omitting `encrypt` stores the complete app SQLite copy unencrypted in the object store; app data can contain sensitive personal data, and there is no sensitivity classification. A normal backup request therefore creates an unencrypted export contrary to G-03. Encrypt data backups by default and require encryption for sensitive exports, including pre-restore backups; add tests for omitted flags and recovery with the configured key.

### M4-004 — High — Generation objects are neither recorded nor protected correctly

`internal/releases/generations.go:128`, `internal/releases/generations.go:139`, `internal/objects/gc.go:83`, `internal/api/wire.go:125`: generation creation stores the manifest hash as `bundle_object`, rather than the bundle's object hash, and does not reference source, bundle or backend objects in the object table. Preview subsequently reads that manifest hash as a bundle, normally failing; unreferenced actual artifacts can be GC'd even while their generation is retained or pinned. Persist validated artifact hashes and transactionally retain every referenced object for the lifetime of each generation, including pinned and rollback candidates; test preview and GC across multiple generations and rollback.

### M4-005 — High — Deployment and rollback recovery are absent

`internal/api/wire.go:42`, `internal/releases/generations.go:53`: release routes are explicitly unwired, and the release package has no deployment or rollback implementation. A user cannot list/show/deploy or roll back a generation through this server, increment deployment sequence on rollback, or reject stale deployment replay. Existing diff/extract endpoints do not provide those operations. Implement authenticated, app-scoped deployment and rollback with monotonic per-device sequence, retained artifact verification, migration approval and persistent replay checks; wire the routes and test stale replay, missing/GC'd artifacts and restart boundaries.

### M4-006 — Medium — Restore can overwrite concurrent writes without backing them up

`internal/snapshots/restore.go:97`, `internal/snapshots/restore.go:121`, `internal/snapshots/restore.go:127`: planning, pre-restore snapshot and application are separate operations without a shared app-data lock or revision check. A write after the pre-restore snapshot but before `Apply` can be replaced by a planned put, leaving its value absent from both the backup and final state. Quiesce or serialize app writes across snapshot and restore, or use a transaction/revision protocol that detects changes and retries or aborts; test concurrent writes at each boundary.

### M4-007 — Medium — Backup encryption ignores vault rotation

`internal/snapshots/crypto.go:67`, `internal/api/server.go:162`, `internal/vault/masterkey.go:112`: the wired backup key source always reads `master.key` and labels it `master`, while vault rotation activates `master.vN.key`. New encrypted backups continue using the original key indefinitely; retiring that compromised key breaks every backup even after rotation. Wire a version-aware key source to the vault keyring, persist the actual key version in each envelope, retain historical keys for decryption, and support explicit re-encryption or key-retirement checks. Test backups before and after rotation and restart.

### M4-008 — Medium — Object GC can delete a newly referenced object

`internal/objects/gc.go:153`, `internal/objects/objects.go:168`, `internal/snapshots/snapshots.go:204`: GC deletes a zero-reference row and then its file. Between those steps a concurrent Put of identical bytes can see the existing file, insert a fresh row and a snapshot can reference it; GC then removes the file, leaving a committed snapshot referencing missing data. Serialize publication, reference and deletion per hash, or use a recoverable tombstone protocol with rechecks that also covers orphan cleanup; exercise the interleaving and crash recovery.

### M4-009 — Medium — Config backups cannot be restored

`internal/snapshots/config.go:34`, `internal/snapshots/restore.go:153`: the server can create and read a configuration export, but restore accepts only data snapshots. After losing configuration, an operator cannot restore the saved app settings through the recovery workflow. Implement a validated, confirmed and audited config restore with conflict reporting and a pre-restore backup, preserving current revocations and excluding key, audit and token state; test round-trip and revoked grants.

### M7-001 — High — Connection requests bypass capability grants

`internal/connections/routes.go:67`, `internal/connections/broker.go:129`, `internal/api/middleware.go:271`: a device with any deployment row for an app can call its connection alias whenever the connection lists that app, even if `connections.request` was never requested, denied, expired or revoked for the device. Deployment and connection membership do not enforce the SEC-03 capability intersection. Resolve the signed active manifest and trusted device platform, invoke the permission authorizer for each request, and fail closed on absent data or revoked grants; test denial, expiration and revocation with an otherwise allowed alias.

### M7-002 — High — An upstream can return the injected secret to the app

`internal/connections/broker.go:197`, `internal/connections/broker.go:244`: the broker injects a vault secret then forwards the upstream response body and selected headers without redaction. An approved service that reflects request headers in a diagnostic or error response can expose the secret to app JavaScript, violating AC-13. Apply a credential-safe response policy that prevents returning injected secret material, including encoded representations and headers, or restrict secret-bearing calls to a trusted adapter with an explicitly safe response schema; test reflecting endpoints and errors.

### M7-003 — Medium — Vault rotation is not durable across a crash

`internal/vault/masterkey.go:165`, `internal/vault/masterkey.go:201`, `internal/vault/masterkey.go:230`: key creation and VERSION replacement close files without syncing file contents or directory entries. A power loss can persist the active version or re-encrypted database rows while losing the corresponding key file, making secrets unreadable; interruption after creating the next key but before updating VERSION can also make the next rotation fail on exclusive create. Fsync key files and directories in a recoverable order, reconcile staged keys on startup, and test crash points and rotation retry.

### M7-004 — Medium — Connection path parsing permits query substitution and unsafe log content

`internal/connections/broker.go:148`, `internal/connections/broker.go:158`, `internal/connections/broker.go:261`: decoded path text is concatenated into a URL without escaping `?` or `#`, and is logged as `path`. For example `/api?token=private-value` passes a `/api` prefix check only when the prefix is `/`, is interpreted as a query by HTTP, and is logged verbatim. Encoded `%3f` has the same effect after decoding; sensitive caller data can enter logs. Reject URL delimiters and raw control characters in paths or build the URL using a properly escaped `url.URL` path, and log only sanitized path metadata; test encoded delimiters and secret-bearing paths.

## Verified OK

- Backup encryption uses HKDF-SHA256 with a domain separator and per-export random salt, XChaCha20-Poly1305 with a random nonce, and authenticates its envelope header. This does not resolve the identity-binding and rotation findings above.
- App-data paths canonicalize UUIDs; snapshot restore selects the app from the snapshot row and applies KV changes in one SQLite transaction. Archive extraction reads selected regular entries rather than writing archive paths to disk. These observations do not establish safety under host filesystem tampering.
- The connection dialer validates all resolved addresses and dials a checked literal, disables proxy inheritance, rejects unspecified, link-local, metadata, multicast and mapped private addresses as appropriate, and does not follow redirects. Broker requests have body and response limits and a whole-request timeout.
- Provider routes check admin `dev` scope and app restriction; devices fail closed when deployment authorization is absent. Current wiring omits the deployment checker and returns an empty platform, so device provider calls are unavailable rather than authorized. Vault HTTP listing returns metadata rather than plaintext.

## Checks and limits

- All code inspection and tests used a `git archive HEAD` snapshot; shared working-tree edits were not reviewed as HEAD.
- `CGO_ENABLED=1 go test -race ./internal/releases/... ./internal/snapshots/... ./internal/appdata/... ./internal/objects/... ./internal/vault/... ./internal/connections/... ./internal/providers/... ./internal/appconfig/... ./internal/permissions/... ./internal/store/... ./internal/api/...`: all 11 packages passed.
- Findings are static analyses; crash interleavings and adversarial traffic were not independently reproduced. The review is focused, not exhaustive. Device authentication, stale deployment replay and native hardware/simulator behavior could not be verified end to end because the server device/deployment implementation is not wired.
- `docs/STATUS.md` was not changed because this task authorizes only this report. No hardware or simulator results are claimed.
