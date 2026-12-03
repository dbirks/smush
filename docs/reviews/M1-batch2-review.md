# M1/M2 batch 2 independent review

Review of the working tree, 2026-12-03. Findings are code-path analyses; race-test success does not prove transaction or authorization correctness. High findings require resolution and re-review before release (SEC-04, T-03).

## Findings

### M1-B2-001 — High — Job runner spins and stops scheduling

`internal/jobs/worker.go:160`: `break` exits the `select`, not the `for`. With concurrency 5, once a single long-running handler occupies a slot, the next `takeSlots` takes the four free tokens and loops continuously until the fifth is returned. It consumes CPU, cannot claim other work while any slot is occupied, and ignores cancellation in that loop. Reproduce with a blocking handler and a second queued job: the second cannot start until the first exits. Break the loop when the channel is empty and add a partial-occupancy/shutdown test.

### M1-B2-002 — High — Expired and cancelled jobs are replayed despite ambiguous side effects

`internal/jobs/queue.go:452`: `Claim` selects expired `running` and `cancel_requested` jobs and changes them back to `running` while attempts remain. If a handler performed an external mutation and crashed before recording completion, it performs it again; a cancelled running job is also restarted after lease expiry. This conflicts with J-01's prohibition on automatic replay of ambiguous side effects. Mark ambiguous expired attempts `unknown_outcome`, including cancellation, unless an explicitly enforced safe-to-retry contract exists; test a crash after an external effect and a cancellation followed by lease expiry.

### M1-B2-003 — High — Driver token creates an unrestricted dev session

`internal/preview/preview.go:421`, `internal/preview/preview.go:489`, `internal/auth/session.go:97`: the token stores a preview session ID, but redemption mints a normal two-hour `dev` session with no app or preview-session restriction. A bearer of a token issued for app A can redeem it on loopback and access dev-scoped endpoints and preview sessions for app B; closing the original preview also does not revoke the minted session. Restrict the resulting credential to the specific preview session and required relay/bundle operations, and revoke it on close. Test cross-session and cross-app use and post-close access.

### M1-B2-004 — High — Vault silently generates a replacement for a missing historical key

`internal/vault/masterkey.go:111`, `internal/vault/masterkey.go:216`: `get` loads a historical version through `loadFile`, which creates a random key whenever its file is missing. After rotating, remove or fail to restore an old key file and resolve an old-key ciphertext: the vault writes an unrelated key at the missing path and decryption fails. The replacement can obscure the missing-backup condition and cannot recover the data. Separate explicit initialization/rotation key creation from loading existing versions; fail closed with a recovery error and never overwrite an existing key. Test missing active and historical keys after restart.

### M1-B2-005 — High — Concurrent vault operations race key rotation

`internal/vault/masterkey.go:32`, `internal/vault/masterkey.go:135`, `internal/vault/masterkey.go:198`, `internal/vault/vault.go:113`: `active` and the `files` map are accessed and mutated without synchronization. Concurrent `Rotate`, `Set`, or first `Resolve` of an old key can race, panic on concurrent map access, or select inconsistent key state. The existing race suite does not exercise concurrent rotation. Serialize keyring access and rotation with secret writes, and test concurrent operations under `-race` and verify all ciphertext remains readable.

### M1-B2-006 — Medium — Cancellation can be lost between read and update

`internal/jobs/queue.go:425`: cancellation first reads `queued`, then conditionally updates only `queued`. If a worker claims the job between these statements, the update affects zero rows and the method returns the now-running job without requesting cancellation. A caller receives success while work proceeds. Use one atomic state-dependent update or retry on a failed conditional update; test claim racing cancellation.

### M1-B2-007 — Medium — Client job lookup and cancellation omit required app parameter

`packages/client/src/index.ts:32`, `internal/jobs/routes.go:170`: `getJob` and `cancelJob` send `/jobs/{id}` without `?app=`, but both handlers require it and return INVALID_ARGUMENT otherwise. Calling either public method against this server always fails. Accept an app ID and include it as a URL-encoded query parameter, and test against the real route contract.

### M1-B2-008 — Medium — Generation stores manifest hash as bundle object

`internal/releases/generations.go:128`: generation creation writes the canonical manifest hash into `bundle_object` instead of `next.EntryObject`. The preview bundle source reads `BundleObject` (`internal/api/wire.go:108`), so a valid generation whose entry bundle is stored by its actual hash cannot be previewed: the manifest hash generally has no corresponding object, or resolves to manifest bytes instead of JS. Store and validate the entry bundle object and add an integration test from generation creation through preview bundle retrieval.

### M1-B2-009 — Medium — Login failure limit is bypassable with concurrent requests

`internal/auth/session.go:22`, `internal/auth/session.go:112`: checking the failure budget and recording a failure are separately locked around the expensive Argon2 verification. A burst of many simultaneous bad passwords all passes the check before any failure is recorded, allowing far more than five attempts and concurrent 64 MiB allocations. Reserve an attempt atomically before verification and bound concurrent password work; test a synchronized parallel burst.

### M1-B2-010 — Medium — Rotation proof can be lost after activating the new signing key

`internal/releases/signing.go:156`: rotation commits the new active key and retires the old key before constructing and returning the old-key-signed statement. A crash or lost response after the commit leaves devices pinned to the old key without a durable rotation statement, while subsequent releases use the new key. Persist the signed statement atomically with activation and make it retrievable/replayable; test interruption immediately after commit.

## Verified OK

- Auth hashes random session and CLI token values before lookup, checks cookie-session CSRF for unsafe methods, applies idle and absolute expiry, and uses Argon2id with random salts. Bootstrap redemption is transactional and loopback checks exist on its route.
- Release verification checks Ed25519 against a supplied trusted public key before strict manifest parsing and validation; canonicalization uses JCS. Generation number allocation uses an immediate SQLite transaction.
- Connection dialing checks resolved addresses and dials a checked literal, disables inherited proxies, refuses redirects, limits response bodies, and filters caller and response headers. Path validation rejects encoded traversal and uses segment-boundary prefix checks.
- Vault uses XChaCha20-Poly1305 with random nonces and name/version associated data; its HTTP routes do not expose plaintext retrieval.
- Preview routes check app access for sessions and results; driver tokens are random, single-use, time-limited and loopback-redeemed. Relay claims commands atomically and binds results to the session.
- Scoped Go package race tests and requested web/preview unit suites passed; the client, server and testing package unit suites also passed. These results cover only exercised paths.

## Checks and limits

- `go vet ./...` failed before completion: `internal/skills/skills.go:28:12: pattern all:embedded: no matching files found`; this mid-edit package is outside scope and is not counted as a finding.
- `go test -race ./internal/auth/... ./internal/releases/... ./internal/jobs/... ./internal/vault/... ./internal/connections/... ./internal/preview/...` passed all six packages.
- `pnpm --filter @smush/web test`: 1 file, 4 tests passed. `pnpm --filter @smush/preview test`: 6 files, 26 tests passed.
- `pnpm --filter @smush/client --filter @smush/server --filter @smush/testing test`: 7 tests passed across 3 packages.

## Not reviewed

This is a focused review, not an exhaustive proof of every code path or the full repository. Full server assembly, device authentication and grant enforcement, native clients, deployment, browser end-to-end isolation/CSP, external infrastructure, and hardware/simulator behavior were not independently verified. No hardware or simulator results are claimed. The in-scope unit tests use synthetic fixtures and cannot establish end-to-end security or crash recovery by themselves. `docs/STATUS.md` was not modified because this task authorizes only this report.
