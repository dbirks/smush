# Smush threat model (SEC-01..SEC-04)

Evidence baseline: committed `98a4937` and the reviews in `docs/reviews/`; concurrent uncommitted work is not counted as a fix. A `fixed` status below identifies a code change, not an independent re-review or proof of complete acceptance. Open Critical or High trust-boundary findings block release under SEC-04. The app remains a prototype, not production-ready.

Trust boundaries: A admin plane; B enrollment, device credentials and signed sync; C app code, builds and objects; D backends and jobs; E preview origin; F external connections and providers; G server database, keys and artifacts. The architecture's device sync and replay contracts are in `docs/ARCHITECTURE.md` §11.

## Assets, threats and current controls

| Asset / boundary | Threat | Current mitigation and limitations |
|---|---|---|
| Admin console and sessions / A | Credential guessing, CSRF, XSS, session theft, unsafe listener or browser URL, concurrent offline writes | Argon2id, bounded concurrent verification and atomic attempt reservations (`internal/auth/session.go`, `a0e903a`); cookie expiry and CSRF checks (`internal/auth`, `internal/api/middleware.go`, `d75deeb`). Rate limits are in memory; listener validation, offline locking and opener issues remain M1-R-010..012. |
| CLI tokens / A | Theft, privilege escalation and use after revocation | Token hashes, scoped authorization and revocation in `internal/auth/tokens.go` and `internal/api/middleware.go`; token file permissions in `internal/cli/cmd_login.go`. M8-001 still permits remote HTTP credential exposure; a stolen admin token remains powerful until revoked. |
| Device enrollment and DPoP / B | Impersonation, stolen credentials, proof replay, revoked grants | Restricted ES256 profile, nonce and clock handling in native API clients (`0f9778d`, `de81393`); grants and rotation fields emitted by `internal/releases/sync.go` (`6286e97`). Server pairing and devices packages are not in the committed baseline. Native grant, key and replay gaps remain NATIVE-001..003, 007..011, 013. |
| Release signing and rotation / B, G | Manifest or object tampering, downgrade, lost rotation proof | JCS and Ed25519 verification (`internal/releases/canonical.go`, `signing.go`, `528c06c`); retained artifact references and monotonic deployments (`internal/releases/generations.go`, `deploy.go`, `24e0392`); native cache verification (`0f9778d`, `de81393`). Native recovery and rotation are still incomplete (NATIVE-003, 005, 007, 012). A compromised host can use the active signing key. |
| Objects, app isolation and IDOR / C, G | Traversal, GC races, cross-app access, unauthorized capabilities | Hash validation and bounded writes in `internal/objects/objects.go`; transactional generation references (`24e0392`); scoped middleware and provider authorization (`663179a`, `24e0392`); grants in `internal/permissions`. GC publication races and config backup IDOR remain open (M1-R-007, M4-001, M4-008). |
| Generated JS, native and preview engines, backend and OCI / C, D | Engine escape, infinite loops, OOM, malformed trees, stale handlers, container escape | QuickJS shim budgets and interrupt checks in `engines/quickjs/shim/`; bounded iterative tree validation and event revalidation (`433e35c`); preview VM limits in `packages/preview/src/vm.ts`. `internal/backend/wasm` is not committed at this baseline. Rootless OCI policy is in `internal/backend/oci/driver.go`; local loopback remains reachable to local processes and OCI integration needs a suitable host. Native bridge, boot and renderer gaps remain. |
| Preview iframe / E | Parent-origin spoofing, access to admin credentials, unauthorized mock capabilities, oversized transfers | Dedicated listener, sandbox and origin checks, frame-ancestors CSP and default-deny grants (`internal/web/embed.go`, `packages/preview/src/frame.ts`, `08f01ac`); chunked, hashed transfer and ordered commits (`433e35c`). Driver tokens are still exposed in process arguments (M8-002). |
| Build pipeline / C | Imports outside project, substituted packages, install hooks, testing hooks in releases | Containment, offline option, hook and registry restrictions, lockfile name/version checks (`internal/build`, `8e0ce8d`); ADR-0009 defines trusted first-party roots. M2-001/002 and M2-003 remain open pending complete containment, integrity and testing-hook enforcement; SDK installation symlink escape remains M8-004. |
| Connections and providers / F | SSRF, DNS rebinding, redirects, grant bypass, reflected injected secrets, log disclosure | Checked DNS addresses and safe transport (`internal/connections`, `internal/providers`); device capability checks (`663179a`, `ea7237a`, `a0929f8`, `24e0392`); response scrubbing and path validation (`ea7237a`). Scrubbing known encodings is not proof against arbitrary transformations; review and acceptance remain necessary. |
| Vault / G | Key loss, rotation races, host compromise, plaintext exposure | AEAD and fail-closed key loading with serialized rotation (`internal/vault`, `b38cf69`); fsync and staged-key recovery (`ea7237a`). Key and ciphertext reside on the same host: root or the service OS user can access both. Backup identity, encryption default and key-version handling remain open (M4-002/003/007). |
| Jobs and replay / D, G | Duplicate external effects, lost cancellation, job starvation | Slot-limited runner, atomic cancellation and unknown-outcome handling for ambiguous non-replay-safe work (`internal/jobs`, `393138c`); device provider/connection receipts (`internal/idempotency/idempotency.go`, `e15a8c8`). The receipt mechanism has the crash and multiprocess limits below; native outbox contracts remain open. |
| Debug and observability / A, B | Debug privilege escalation and sensitive data in logs | Preview-bound, app-restricted driver sessions revoked on close (`a0e903a`); `internal/obs/log.go` and `internal/audit/audit.go` perform best-effort redaction. Arbitrary app output or transformed secrets can escape patterns; M8-002 exposes the driver token locally. |
| Supply chain / C, G | Malicious dependencies, secret leakage and unverified artifacts | Pinned tools and isolated pnpm policy (`docs/ARCHITECTURE.md` §1, `internal/build/deps.go`); scan and audit workflows (`scripts/secret-scan.sh`, `.github/workflows/security.yml`). M9-001/002 remain open; security CI and artifact collection have no recorded green evidence in the release checklist. |
| LAN TLS trust / B | Enrollment interception, certificate substitution, credential disclosure | Native HTTPS enforcement and Apple SPKI pinning (`0f9778d`); Android uses platform trust (`clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt`). Apple first-use trust and actual handshake coverage remain NATIVE-002; see residual risks. |

## Findings register

Every Critical, High and Medium finding in the listed reviews is recorded below. `open` includes partial fixes. Follow-up review is required even for fixes. Evidence refers to the commit diff or the review describing the remaining gap.

| ID | Severity | Status | Evidence |
|---|---|---|---|
| M1-R-001 | Critical | fixed `d75deeb` | Auth routes and CSRF session handling in `internal/auth/routes.go`, `session.go`. |
| M1-R-002 | High | fixed `663179a` | Provider grant checks; deployment context wired `24e0392`. |
| M1-R-003 | High | open | `8e0ce8d` adds containment; M2-001 and ADR-0009 delimit remaining trust/integrity concerns. |
| M1-R-004 | High | fixed `08f01ac` | Preview origin validation and frame CSP. |
| M1-R-005 | High | open | `8e0ce8d` adds offline and install policy; lockfile integrity remains M2-002. |
| M1-R-006 | Medium | fixed `d75deeb` | Auth route is mounted under `/api/v1`; `internal/cli/client.go` prefixes the login client path. |
| M1-R-007 | Medium | open | Put/GC interleaving, `docs/reviews/M1-core-review.md`; also M4-008. |
| M1-R-008 | Medium | fixed `663179a` | Atomic config version allocation and unique index. |
| M1-R-009 | Medium | fixed `08f01ac` | Preview permission default deny. |
| M1-R-010 | Medium | open | Preview listener validation, `docs/reviews/M1-core-review.md`. |
| M1-R-011 | Medium | open | Offline password mutation lock, `docs/reviews/M1-core-review.md`. |
| M1-R-012 | Medium | open | Cobra usage and browser URL validation, `docs/reviews/M1-core-review.md`. |
| M1-B2-001 | High | fixed `393138c` | Worker slot scheduling and cancellation. |
| M1-B2-002 | High | fixed `393138c` | Ambiguous lease outcomes are not automatically replayed unless safe. |
| M1-B2-003 | High | fixed `a0e903a` | Driver session bound to preview and app. |
| M1-B2-004 | High | fixed `b38cf69` | Historical key loading fails closed. |
| M1-B2-005 | High | fixed `b38cf69` | Serialized vault operations and rotation. |
| M1-B2-006 | Medium | fixed `393138c` | Atomic cancellation state update. |
| M1-B2-007 | Medium | open | Client job lookup/cancel app parameter, `docs/reviews/M1-batch2-review.md`. |
| M1-B2-008 | Medium | fixed `24e0392` | Actual generation artifacts are stored and referenced. |
| M1-B2-009 | Medium | fixed `a0e903a` | Atomic login reservations and semaphore. |
| M1-B2-010 | Medium | fixed `528c06c` | Persisted old-key-signed rotation proof. |
| M2-001 | High | open | `8e0ce8d` improves containment; complete enforcement and trust roots require re-review (ADR-0009). |
| M2-002 | High | open | `8e0ce8d` checks package name/version; integrity identity not established by that diff. |
| M2-003 | Medium | open | `docs/reviews/M2-review.md`; deployable testing hooks. |
| M2-004 | Medium | fixed `433e35c` | Iterative bounded tree validation. |
| M2-005 | Medium | fixed `433e35c` | Revalidates queued handler identity and revision. |
| M2-006 | Medium | fixed `433e35c` | Chunked hashed preview bundle transfer. |
| M2-007 | Medium | fixed `433e35c` | Instance-bound monotonic tree commits. |
| M4-001 | High | open | Config backup app scope, `docs/reviews/M4-M7-review.md`. |
| M4-002 | High | open | Backup source identity not bound to ciphertext. |
| M4-003 | High | open | Data backup defaults to plaintext. |
| M4-004 | High | fixed `24e0392` | Bundle and other artifact references retained transactionally; re-review needed. |
| M4-005 | High | fixed `24e0392`, `2c8970c` | Deployment/rollback wired with per-device sequence and stale replay rejection; deployments lowering `storageSchemaVersion` need `approveMigration` and are audited. Limit: migrations sharing a schema version are not distinguished (manifest carries only the version). |
| M4-006 | Medium | open | Concurrent write versus pre-restore snapshot. |
| M4-007 | Medium | open | Backup key source and vault rotation mismatch. |
| M4-008 | Medium | open | Object GC/publication race. |
| M4-009 | Medium | open | Config export has no validated restore workflow. |
| M7-001 | High | fixed `ea7237a` | Capability authorization, wired in `a0929f8` and `24e0392`; re-review needed. |
| M7-002 | High | accepted-risk (ADR-0010) | `ea7237a` scrubs exact and encoded representations and credential headers; arbitrary reflected transformations accepted per ADR-0010. |
| M7-003 | Medium | fixed `ea7237a` | Durable key and directory sync, staged rotation recovery. |
| M7-004 | Medium | fixed `ea7237a` | Strict path handling and sanitized path-length logging. |
| M8-001 | High | open | Remote HTTP CLI credentials, `docs/reviews/M8-M9-review.md`. |
| M8-002 | High | open | Preview driver token in process arguments. |
| M8-003 | Medium | open | Missing documented agent creation workflow. |
| M8-004 | Medium | open | SDK installation follows project symlinks. |
| M9-001 | Medium | open | Fixture-directory scan allowlist. |
| M9-002 | Medium | open | Failure diagnostics can print bootstrap credentials. |
| M9-003 | Medium | open | Hardware checklist uses unsupported `--public-url`; see `docs/reviews/M8-M9-review.md`. |
| NATIVE-001 | High | open | `0f9778d` improves grants; re-review `c98ee2c` finds parser/default gaps. |
| NATIVE-002 | High | open | `0f9778d` adds HTTPS and pinning; pairing trust bootstrap and live handshake coverage remain. |
| NATIVE-003 | High | open | `41e0c7a`, `2dc13c6` improve boot health; `c98ee2c` identifies recovery/sync gaps. |
| NATIVE-004 | High | fixed `fa4c128` | Cancellation-safe watchdog; re-review `c98ee2c`, simulator run 47086192461. |
| NATIVE-005 | High | open | `0f9778d`, `de81393` verify caches; `c98ee2c` finds quarantine/recovery gaps. |
| NATIVE-006 | Medium | open | `41e0c7a`, `2dc13c6` wire bridge; missing operations and live guest test (`c98ee2c`). |
| NATIVE-007 | Medium | open | `6286e97` emits rotations; clients/outbox still diverge (`c98ee2c`, NATIVE-010/011/013). |
| NATIVE-008 | Medium | open | `0f9778d`, `de81393` add nonce and clock handling; replay and Android retry gaps (`c98ee2c`). |
| NATIVE-009 | Medium | open | `0f9778d`, `2dc13c6` improve key handling; fallback and platform test gaps (`c98ee2c`). |
| NATIVE-010 | High | open | `6286e97`, `e15a8c8` implement server contract; native replay and grant mismatches remain (`c98ee2c`). |
| NATIVE-011 | High | open | Apple outbox identity, auth retry and quota gaps (`c98ee2c`). |
| NATIVE-012 | Medium | open | Apple staging and rollback failure handling (`c98ee2c`). |
| NATIVE-013 | High | open | Android outbox grants, durability and sync failure handling (`c98ee2c`). |
| NATIVE-014 | Medium | open | Android renderer and fatal handling gaps (`c98ee2c`). |
| NATIVE-015 | Medium | open | Newer CI evidence in `docs/STATUS.md`; full UI integration and screenshot failure handling remain (`c98ee2c`). |

## Residual risks

- `e15a8c8` serializes receipt handling only within one server process. An upstream effect can succeed before its receipt is persisted, so a crash in that window or multiple server processes can duplicate effects. The 24-hour stored-response contract is not exactly-once delivery.
- Apple pairing in the committed `APIClient.swift` accepts the initial bootstrap certificate for TOFU without first evaluating the chain (`c98ee2c`); NATIVE-002 remains open. Even after valid-chain evaluation is added, TOFU after a valid chain cannot independently authenticate the intended server if a different valid certificate is accepted on first contact. An out-of-band expected pin narrows that risk.
- Apple and Android evidence is simulator/emulator evidence, not physical watch, phone, network, microphone, battery or keystore evidence. See `docs/STATUS.md` and the release checklist.
- ADR-0009 trusts matching first-party `@smush` package roots and the SDK kit; a tampered trusted package remains in the build's trust boundary. Name checking alone does not establish content integrity (M2-002).
- Same-host keys do not protect against the host administrator or service account; logging and response redaction are best-effort. Optional OCI isolation also depends on the host's rootless Podman configuration.
