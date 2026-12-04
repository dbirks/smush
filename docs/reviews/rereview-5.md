# Independent re-review 5

Reviewed the specified commits and touched code at main `44916af`, including the Apple DPoP change `543704d`. Verdicts cover the original findings, including their stated remaining work. Native conclusions are static unless stated otherwise; no simulator, device, process kill, or live TLS run was observed in this review.

| ID | Severity | Verdict | Evidence |
|---|---|---|---|
| M1-B2-002 | High | Fixed | Unsafe retryable failures and expired leases settle unknown: `internal/jobs/queue.go:546`, `internal/jobs/claim.go:116`. |
| M2-002 / RR-003 | High | Partially fixed | Case matching and CI guards corrected; untrusted external stores remain selectable: `internal/build/frozen.go:195`. |
| M4-006 | Medium | Partially fixed | Revision guard protects writes after backup, but planning precedes backup: `internal/snapshots/restore.go:103`, `:124`, `:133`. |
| M4-007 | Medium | Partially fixed | Version-aware keys and historical reads work, but no backup re-encryption or key-retirement check: `internal/snapshots/vaultkeys.go:97`, `:117`. |
| M4-009 | Medium | Partially fixed | Config restore exists, but restoration can turn an expiring grant into a permanent grant: `internal/snapshots/config.go:70`, `internal/snapshots/configrestore.go:468`. |
| M5-001 | High | Partially fixed | Durable reservation exists, but a lost reservation race can still dispatch twice: `internal/idempotency/idempotency.go:170`, `:237`. |
| M5-002 | High | Fixed | Unsafe retryable failure becomes unknown outcome: `internal/jobs/queue.go:546`, `:553`. |
| M5-003 | Medium | Partially fixed | New jobs hash operation fields, but existing rows retain old payload-only hashes: `internal/jobs/queue.go:296`, `:413`. |
| M6-001 | Medium | Fixed | Retained chain and response caps: `internal/releases/signing.go:185`, `:248`; `internal/releases/sync.go:211`. |
| M6-002 | Medium | Partially fixed | Numeric bounds and detail length checked, but decoding is not schema validation: `internal/releases/sync.go:364`, `internal/releases/deploy.go:444`. |
| J-01-001 | High | Fixed | Retry uses row policy or a registered safe system kind: `internal/jobs/queue.go:546`, `:574`. |
| J-01-002 | High | Fixed | Device submission requires deployment, requested capability and `jobs.submit` grant: `internal/jobs/routes.go:83`, `:222`. |
| J-01-003 | High (originally caveat) | Fixed | Registered handlers and retry policy only apply to unpinned jobs: `internal/jobs/worker.go:203`, `internal/jobs/claim.go:107`. |
| NATIVE-002 | High | Partially fixed | Android pairing persists and uses pin; live Apple TLS tests added but no simulator run observed: `clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:260`, `:277`; `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/LiveTLSTests.swift:43`. |
| NATIVE-003 | High | Partially fixed | Candidate modals stay in isolated surface and generation caches/acks are journaled; actual emulator and process-kill evidence remains unobserved: `clients/android/app/src/main/kotlin/com/smush/app/Renderer.kt:489`, `HostRepository.kt:519`, `AckProgress.kt:8`. |
| NATIVE-011 | High | Partially fixed | DPoP recovery and SQLite reopen tests added, but real-server and actual process-kill evidence remain: `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift:1425`, `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/OutboxLostResponseTests.swift:183`. |

## New issues introduced by the fixes

### RR5-001 — High — Reservation loser dispatches after replaying winner's response

Two server processes, or two distinct `*sql.DB` handles to the same database, can both observe no receipt at `internal/idempotency/idempotency.go:216`; the in-process lock is keyed by the DB pointer (`:210`). If the winner reserves, calls the upstream, and settles before the loser's INSERT, the loser gets a uniqueness error, reads the settled matching receipt and writes it at `:170-181`. A successful `writeStored` returns nil, indistinguishable from acquiring the reservation. `Execute` therefore continues at `:237-244` and calls the upstream again, then overwrites the receipt. A payment can execute twice. Return a separate acquired/replayed result and stop after replay; add a deterministic test of this settled-before-loser-INSERT interleaving across independent DB handles. Existing concurrent-reservation test does not establish this interleaving.

### RR5-002 — High — Config restore turns time-limited grants into permanent grants

`internal/snapshots/config.go:68-73` exports unrevoked grants without `expires_at`, including grants that have already expired. If configuration loss removes a grant row while the app and device still exist, `internal/snapshots/configrestore.go:243-267` accepts its old exported allow and `:463-471` inserts it with NULL expiry. An expired or formerly time-limited capability is then allowed indefinitely. The same restore can resurrect an old allow after its original revocation row is lost. Preserve and enforce expiry and current revocation evidence, or fail closed and require fresh authorization when those facts cannot be established. Existing-row revocations are preserved, but that does not cover missing rows.

### RR5-003 — Medium — A successful data restore can apply an obsolete plan

`internal/snapshots/restore.go:99-115` derives the put/delete list before taking the pre-restore backup at `:124`; the revision guard checks only changes after that backup. For example, when the live value initially equals the selected snapshot, no put is planned. A writer changes that key after `cur` is read but before the pre-restore backup. The backup and guard both include the new value, so restore returns success while leaving the new value instead of the requested snapshot value. A newly inserted key can similarly escape deletion. Derive the plan from the same snapshot/revision that guards application, or compare a revision spanning planning through backup.

### RR5-004 — Medium — Existing jobs cannot be idempotently replayed after upgrade

Before `97e14b0`, `jobs.payload_hash` was the hash of compacted payload; the commit changes it to the hash of the entire operation (`internal/jobs/queue.go:292-320`) without migrating or versioning existing job hashes. `sameOperationOrConflict` compares the old value directly with the new (`:413-421`), so an outbox retry of an identical pre-upgrade submission receives 409 instead of the existing job. In particular, a submit accepted before upgrade with its response lost cannot be reconciled by replay. Migrate/version old rows and compare their stored fields safely, with an upgrade replay test.

## Further verdict detail

- **M2-002:** `projectStoreDir` rejects paths inside the project after symlink resolution, but accepts any existing absolute path outside it (`internal/build/frozen.go:204-226`), including an attacker-controlled sibling or shared writable directory. A malicious project can point `.modules.yaml` there; that store becomes the reference for the offline verification install (`:83`, `internal/build/deps.go:318-323`). This is the original untrusted-store residual, not a new issue. The code does not establish an independently trusted root or independently verify lockfile integrity. Case-insensitive attribution and policy tests and the CI bypass guards address the other residuals.
- **M4-006:** The original lost-write window after the pre-restore backup is guarded transactionally by `internal/appdata/kv.go:272-316`; RR5-003 leaves a distinct earlier planning window.
- **M4-007:** New backups use the active version and historical key IDs can be read (`internal/api/server.go:162`, `internal/snapshots/vaultkeys.go:97-135`). `TestBackupKeyFollowsVaultRotation` explicitly demonstrates an old backup becomes unreadable when its old key is removed (`internal/snapshots/vaultkeys_test.go:144-149`); no re-encryption or retirement guard was found in the reviewed changes.
- **M4-009:** Dry run, confirmation, a pre-restore export, conflict handling and auditing are present (`internal/snapshots/configrestore.go:342`, `:367-425`). RR5-002 prevents a fixed verdict.
- **M5-001:** Reservation before dispatch and persistent unknown outcomes cover crash and settle failures, but RR5-001 leaves a concrete duplicate-effect path.
- **M5-003:** For newly created rows, operation hashing covers type, generation, retry policy, resolved limits, schedule and compacted payload (`internal/jobs/queue.go:261-320`). RR5-004 affects upgrades.
- **M6-002:** `httpx.DecodeJSON` into the ack struct does not validate the actual JSON schema. In particular JSON `"observedGeneration": null` becomes a nil pointer and passes the optional-field checks (`internal/releases/sync.go:364-383`, `internal/releases/deploy.go:462`), although the schema requires an integer when present. `uuid.Parse` also accepts noncanonical UUID representations, whereas the schema requires UUID format. Invalid values are usually rejected later by deployment lookup, but the requested schema-negative validation remains incomplete.
- **NATIVE-002:** Android now wires the saved optional pin to the API client (`clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:228`, `:269`). The Apple workflow schedules `LiveTLSTests` on iOS and watchOS (`.github/workflows/apple-simulator.yml:208-230`); this review did not observe those runs.
- **NATIVE-003:** Inline candidate modals prevent a separate dialog window (`clients/android/app/src/main/kotlin/com/smush/app/MainActivity.kt:217`, `Renderer.kt:489-495`). `HostRepositoryCrashTest` injects cache and ack failures and restarts repository objects (`clients/android/app/src/test/kotlin/com/smush/app/HostRepositoryCrashTest.kt:34`, `:109`); this is useful fault injection but not an observed OS process kill or a green emulator run.
- **NATIVE-011:** Nonce and bounded clock challenge handling now retries once (`APIClient.swift:1425-1457`), with replay tests (`DPoPRecoveryTests.swift:574`). `OutboxLostResponseTests.swift:183`, `:304` use real SQLite close/reopen and a mocked URLProtocol server; they do not establish a real process kill or real Go-server replay. WatchOS skips these URLProtocol classes (`.github/workflows/apple-simulator.yml:223-230`).

## Focused checks

All Go checks used the shared lock, `-p 1`, and `-count=1`; no broad suite was run.

- `go test -run TestReplay ./internal/idempotency/` — `ok github.com/dbirks/smush/internal/idempotency 0.011s`.
- `go test -run 'TestInProgressReplayDoesNotRecallUpstream|TestSettleFailureAfterUpstreamLeavesUnknownOutcome|TestHandlerErrorRecordsOutcome|TestConcurrentReservationAcrossConnections' ./internal/idempotency/` — `ok github.com/dbirks/smush/internal/idempotency 0.029s`.
- `go test -run 'TestFailAmbiguousSettlesUnknownOutcome|TestSubmitOperationHashCoversAllFields|TestRowRetryPolicy' ./internal/jobs/` — `ok github.com/dbirks/smush/internal/jobs 0.054s`.
- `go test -run 'TestProjectStoreDirReadsModulesYaml|TestNodeModulesInputCaseInsensitive|TestMixedCaseNodeModulesInputsArePoliced' ./internal/build/` — `ok github.com/dbirks/smush/internal/build 0.012s`.
- `go test -run 'TestRestoreAbortsWhenDataChangedAfterBackup|TestConfigRestoreRoundTripAndRevokedGrants|TestBackupKeyFollowsVaultRotation' ./internal/snapshots/` — `ok github.com/dbirks/smush/internal/snapshots 0.053s`.
- `go test -run 'TestAckSchemaBounds|TestTrustChainRetentionBoundaries|TestSyncSchemaAtRetentionBoundaries|TestSyncRejectsOverCapState' ./internal/releases/` — `ok github.com/dbirks/smush/internal/releases 0.083s`.

Passing existing tests does not exercise the new interleavings and upgrade cases above.
- `go test -run TestJobsRuntimeWiredDevice ./internal/api/` — `ok github.com/dbirks/smush/internal/api 0.695s`.
