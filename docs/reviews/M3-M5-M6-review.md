# M3 + M5 + M6 independent review

Review of committed HEAD, 2026-12-03. Findings are code-path analyses unless a reproduction is stated. High findings require resolution and re-review before release.

## Findings

### M3-001 — High — Unauthenticated refresh requests can fill the replay store

`internal/devices/routes.go:86`, `internal/devices/dpop.go:221`: the public refresh route inserts every valid self-signed proof's jti before checking whether the supplied refresh token exists or belongs to its key. An unauthenticated caller can generate keys and fresh proofs with bogus tokens and cause unbounded database writes during the five-minute retention window; periodic expiry does not bound the number of live rows or the write rate. This can exhaust disk or database capacity and deny service to legitimate devices. Authenticate the token and key before admitting a proof to the replay store, enforce global and per-client request and storage limits without evicting still-valid replay entries, and test a flood of invalid refresh attempts.

### M3-002 — Medium — Enrollment limits do not bound the global creation rate

`internal/pairing/pairing.go:115`, `internal/pairing/pairing.go:231`: the global check counts only currently pending enrollments, not attempts over a window; the per-IP map is in memory, resets on restart, and retains an entry for each distinct IP indefinitely. Many clients can fill the 20 slots for five minutes, repeatedly refill them after expiry, and grow both the map and enrollment table. This prevents legitimate pairing and does not satisfy A-02's global rate limit. Add bounded, expiring per-client and global rate limits covering attempts, retain a separate pending cap, and clean up old enrollment records; test distributed creation and restart behavior.

### M3-003 — Low — Poll distinguishes known device codes before proof verification

`internal/pairing/pairing.go:308`: an unknown code returns `unknown device code`, while a known code reaches proof validation and can return a different error even with no valid proof. This is a code-existence oracle. The 256-bit random code makes blind guessing impractical, but a suspected or leaked code can be confirmed without possession of its device key. Return a uniform public error for unknown codes and invalid proof/key combinations, with comparable processing, and test those cases.

### M3-004 — Medium — DPoP URL comparison rejects equivalent URLs

`internal/devices/dpop.go:203`, `internal/devices/dpop.go:233`, `internal/devices/dpop.go:256`: normalization only strips query and fragment, and the expected URL uses the request Host and decoded path verbatim. A client signing `https://example.com/api/v1/device/sync` can be rejected when a proxy supplies `EXAMPLE.COM:443`, despite an equivalent authority; percent-encoded path forms can also differ from `URL.Path`. Parse and validate absolute URLs and apply one documented RFC-compatible normalization to both sides, including host case, default ports and escaped paths, while retaining significant path and trailing-slash distinctions; add shared client/server vectors.

### M5-001 — High — Outbox effects can be repeated after a crash or ambiguous error

`internal/idempotency/idempotency.go:94`, `internal/idempotency/idempotency.go:100`, `internal/connections/routes.go:126`, `internal/providers/routes.go:92`: the upstream call completes before its receipt is inserted. If the process dies, the request context is cancelled, or the receipt write fails after the upstream commits, the next replay invokes the upstream again. A handler error after an upstream effect likewise stores no receipt. The in-process lock cannot close this crash window, so a retried connection request can repeat a payment or other effect despite the 24-hour replay contract. Persist an operation reservation before dispatch, propagate a stable idempotency key to an upstream that guarantees deduplication, and durably settle the result; where upstream deduplication is unavailable, record an ambiguous outcome for reconciliation instead of automatically replaying. Test commit-then-disconnect and restart at each boundary.

### M5-002 — High — Timeouts automatically retry potentially non-idempotent jobs

`internal/jobs/worker.go:242`, `internal/jobs/queue.go:480`: a timed-out handler is reported retryable and `Fail` requeues it without consulting the kind's `SafeToRetry` policy. A downstream side effect can have committed before the timeout, so an unsafe job runs it again even though expired leases of the same kind are correctly settled as unknown. Treat ambiguous timeout and transport outcomes as `unknown_outcome` unless the handler proves no effect occurred or the kind is explicitly safe to retry; test a side effect followed by timeout and an ordinary ambiguous error.

### M5-003 — Medium — Job idempotency ignores execution parameters

`internal/jobs/queue.go:274`, `internal/jobs/queue.go:301`, `internal/jobs/queue.go:351`: the duplicate check hashes only `payload`. Reusing a key with the same payload but a different job type, generation, timeout, attempt limit or schedule returns the existing job instead of a conflict. For example, a request for a different handler silently returns the first handler's job. Hash a canonical representation of all operation-defining submit fields, including resolved defaults, and reject a differing request; test each field and concurrent duplicates.

### M6-001 — Medium — Valid server state can exceed the sync schema

`internal/releases/sync.go:141`, `internal/releases/sync.go:149`, `internal/releases/signing.go:123`, `protocol/schemas/device-sync.v1.json:39`: sync returns all signing keys and all rotation statements, but the schema caps each array at 32. After 32 rotations there are 33 keys, and after 33 rotations there are 33 statements; the server continues emitting a response that conforming clients must reject. Grants and apps also have schema caps that sync does not enforce. Define an operable bounded retention or pagination/re-enrollment policy that preserves the chain from every supported pinned key, enforce all wire limits before emitting responses, and validate real HTTP responses against the schema at boundary sizes.

### M6-002 — Medium — Ack accepts values outside its wire schema

`internal/releases/sync.go:276`, `internal/releases/deploy.go:434`: manual ack validation checks status and positive sequence but not the schema's upper numeric bounds, positive observed generation, UUID format or 512-character detail limit. For example a `downloading` ack with `observedGeneration: -1` is accepted and persisted, and an oversized detail is silently truncated. Validate the actual request against device-ack v1 before applying state transitions, then enforce the additional healthy and rollback rules; add schema-negative HTTP tests.

## Verified OK

- Phrase sampling uses four independent uniform selections from 2,048 unique words; device codes contain 256 random bits. Approval creates the device from the stored enrollment key, and redemption checks the proof thumbprint and performs the single-use transition and token issuance in one transaction.
- DPoP checks ES256 signatures, bounded iat, method, access-token hash and key thumbprint; replay entries expire and the server schedules a purge. Access and refresh token authentication checks revocation in the database. No DPoP nonce challenge was found; this restricted profile does not specify one in ADR-0006, so nonce behavior remains a profile decision.
- Sync selects deployments by authenticated device, wiring obtains that device's grants, and acknowledgements compare against the current per-device/app sequence inside an immediate transaction. Rotation statements are signed by the previous key and assembled by following predecessor links in chronological order. These are code inspections, not an exhaustive security proof.
- Job lease reconciliation leaves unsafe or cancelled expired attempts in `unknown_outcome` and reclaims only explicitly safe kinds. Receipt keys include actor and concrete route, separating devices and apps, and authorization precedes replay lookup.

## Checks and limits

- Code inspection and tests used a `git archive HEAD` snapshot; concurrent working-tree changes were not reviewed. Findings are focused on server behavior and client/server contracts; native client internals were not re-reviewed.
- `go test -race ./internal/pairing/... ./internal/devices/... ./internal/releases/... ./internal/jobs/... ./internal/idempotency/...`: all five packages passed.
- The existing sync test validates a populated serialized response against the schema; boundary-size cases described above were inspected, not reproduced. No hardware, simulator, upstream crash-injection or end-to-end client results are claimed.
- `docs/STATUS.md` was not changed because this task authorizes only this report. This review is not exhaustive.
