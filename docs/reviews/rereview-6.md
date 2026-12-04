# Independent re-review 6

Reviewed the requested commits and current code at `e56049f`. Native findings are static; no Apple simulator or device was run. Focused Go results are recorded below. Existing untracked Android files were outside this review.

| Finding | Verdict | Evidence |
|---|---|---|
| RR5-001 | Fixed | `internal/idempotency/idempotency.go:145`, `:181`, `:251`; settled replay cannot enter dispatch. |
| RR5-004 | Partially fixed | `internal/jobs/queue.go:311`, `:321`, `:421`; legacy replay works, but legacy comparisons ignore stored limits and schedule. |
| RR5-002 | Partially fixed | `internal/snapshots/config.go:76`, `:88`; `internal/snapshots/configrestore.go:285`, `:293`, `:305`. Expiry is preserved, but a lost revocation can still be resurrected. |
| RR5-003 | Fixed | `internal/snapshots/restore.go:100`, `:169`; the apply guard spans planning and backup. |
| M6-002 | Fixed | `internal/releases/sync.go:380`, `:398`; `internal/releases/deploy.go:444`. Native failure details have a separate compatibility issue below. |
| M2-002 | Fixed within the host-environment trust boundary | `internal/build/frozen.go:71`, `:84`, `:253`; `internal/build/deps.go:138`, `:318`. |
| M4-007 | Partially fixed | `internal/snapshots/rekey.go:27`, `:62`, `:81`; no operator-facing rekey or retirement command exists (`docs/OPERATIONS.md:46`). |
| M4-008 | Fixed | `internal/objects/gc.go:134`, `:186`; `internal/objects/objects.go:196`; race and crash tests in `internal/objects/gc_race_test.go:26` and `internal/objects/gc_crash_test.go:98`. |
| Apple AC-09/AC-07 broker fixes | Fixed for reviewed path checks; acceptance evidence partial | `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:615`, `:686`; `ReleaseCache.swift:1362`. Tests are present, but no native run was observed and files.* has no implemented surface. |
| J-01-002/003 | Fixed | `internal/jobs/routes.go:83`, `:222`; `internal/jobs/worker.go:203`; `internal/jobs/claim.go:107`. |

## Details and remaining issues

**RR5-002:** Exports omit expired grants and include expiry; absent expiry in an unchanged legacy export is skipped, null means permanent, and a future expiry is retained. Existing revoked rows are skipped. However, a grant exported while live, subsequently revoked, and then lost along with its revocation row is inserted again on restore until its original expiry, or indefinitely for a permanent grant. The export contains no later revocation evidence; `configrestore.go:285` checks only the same row ID. Thus the original lost-revocation scenario remains.

An unchanged legacy export cannot restore its grants because the field is absent. A crafted document with `expiresAt: null` is accepted as a permanent grant (`configrestore.go:80`, `:293`, `:515`). Merely changing an existing stored export file does not suffice when its `plainHash` is present: `configrestore.go:167` checks that hash against snapshot metadata. An attacker who also controls or can register matching snapshot metadata can supply such a document; the format marker remains the same and does not authenticate provenance. No ordinary import path or lower-privileged attacker able to register such metadata was established in this review.

**RR5-004:** `queue.go:421` checks the type and payload hash for pre-upgrade rows but not `max_attempts`, `timeout_ms`, or schedule. A retry using the same key, type and payload but a changed timeout returns the old job rather than the conflict expected for a changed operation. The original lost-response replay now works; compare recoverable stored fields as well.

**M2-002:** Project `.modules.yaml` no longer selects the verification store. Store discovery executes pnpm in a fresh temporary directory using the server environment; the verification copy's `.npmrc` is checked against an allowlist and `--store-dir` overrides it when discovery succeeds. `PATH`, `SMUSH_BUILD_PNPM`, `SMUSH_BUILD_STORE_DIR`, `TMPDIR`, HOME and pnpm configuration in the host environment remain trusted operator inputs, not project-file inputs. A project able to alter the server environment, the pnpm executable, or a parent temp-directory configuration can influence discovery; this review did not establish that an ordinary project can alter those host-controlled inputs. Discovery failure supplies no explicit store (`frozen.go:239`, `deps.go:322`), so isolation still depends on pnpm's default and allowed configuration.

**M4-007:** Rotation-aware encryption, per-backup rekey and dependent-backup counting exist and their focused tests pass. They are only Go service methods; the documented procedure asks an operator to run a method without a CLI or HTTP route. The alternative SQL query in `docs/OPERATIONS.md:69` also misses encrypted legacy snapshots lacking `keyId`, although `DependentBackups` explicitly reads their envelope. An operator using that query can see zero and delete a still-needed key. Expose the guarded operation and use the envelope-aware check before manual retirement.

**M6-002 and client compatibility:** Android omits absent optional fields and truncates details (`clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:521`). Swift's synthesized `Codable` omits nil optionals (`clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift:366`); its normal healthy ack includes the observed generation. Search of `packages/` found generated types but no `/device/ack` client.

### RR6-001 — Medium — Apple can silently lose failure and rollback acknowledgements

An app can fail boot with a fatal reason longer than 512 Unicode scalars: the reason flows from `ReleaseCache.swift:933` through `:972` and `:1008` into `SyncService.swift:405`. Swift sends it unbounded as the failed detail and prepends more text for the rollback detail (`SyncService.swift:406`, `:413`). The server rejects each overlong detail at `internal/releases/deploy.go:472`; both sends use `try?`, so the local rollback succeeds while the server never learns of it. Bound both details to the schema limit before sending and retain retryable acknowledgement progress.

### RR6-002 — Medium — Manual retirement query can miss a dependent backup

The concrete missing-`keyId` case and the inaccessible service workflow are described under M4-007 above. The fallback SQL reports no dependency for a legacy encrypted snapshot whose envelope names the old key; deleting that key then makes the backup unreadable. Use the header-aware service check, not that query, as the retirement gate.

## Focused checks

Each command used `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1` followed by the arguments shown; one package ran at a time.

- `-run TestSettledWinnerBeforeLoserInsert ./internal/idempotency/` → `ok github.com/dbirks/smush/internal/idempotency 0.010s`
- `-run 'TestLegacyHashUpgradeReplay|TestAppKindIgnoresRegisteredHandlerAndPolicy' ./internal/jobs/` → `ok github.com/dbirks/smush/internal/jobs 0.018s`
- `-run 'TestConfigRestore|TestRestoreAbortsWhen|TestRekeyBackups' ./internal/snapshots/` → `ok github.com/dbirks/smush/internal/snapshots 0.165s`
- `-run 'TestHostStoreDir|TestFrozenInstallIgnoresProjectModulesYaml|TestExecPnpmStorePathUsesRealEnvInEmptyCwd' ./internal/build/` → `ok github.com/dbirks/smush/internal/build 0.015s`
- `-run 'TestAckSchemaNegative|TestAckSchemaBounds' ./internal/releases/` → `ok github.com/dbirks/smush/internal/releases 0.030s`
- `-run 'TestPutGCRaceIdenticalBytes|TestGCCrashBetween' ./internal/objects/` → `ok github.com/dbirks/smush/internal/objects 0.061s`
- `-run TestJobsRuntimeWiredDevice ./internal/api/` → `ok github.com/dbirks/smush/internal/api 1.080s`
