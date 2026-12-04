# Go packages and exported functions with no tests (audit)

Date: 2026-12-04. Read-only audit; no code was modified. Run against the working tree on `main`
(other workers had `api/openapi.json`, `internal/releases/deploy.go`, `internal/api/openapi_test.go`
and Android/Swift files dirty in the same tree — see Notes).

## Method

1. `go list ./...` → 41 packages; counted `*_test.go` files per package.
2. `flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -cover ./... 2>&1 | grep -E 'coverage|no test files'`
   (one package at a time via the shared lock).
3. Per-function coverage from `-coverprofile` for the security / persistence / deployment packages:
   `auth, pairing, devices, permissions, httpx, vault, store, releases, snapshots, objects, appdata,
   api, backend/oci, backend` — read with `go tool cover -func`.

Every package has at least one `_test.go` file **except**: `cmd/smush`, `examples/oci-demo`,
`internal/version`.

## Coverage per package

| package | coverage |
| --- | --- |
| github.com/dbirks/smush/cmd/smush | 0.0% (no test files) |
| github.com/dbirks/smush/examples/oci-demo | 0.0% (no test files) |
| github.com/dbirks/smush/internal/version | 0.0% (no test files) |
| github.com/dbirks/smush/internal/backend/oci | 17.4% |
| github.com/dbirks/smush/scripts/testserver | 17.1% |
| github.com/dbirks/smush/scripts/livetls | 40.6% |
| github.com/dbirks/smush/internal/httpx | 47.8% |
| github.com/dbirks/smush/internal/web | 52.0% |
| github.com/dbirks/smush/internal/debugsess | 54.8% |
| github.com/dbirks/smush/internal/cli | 60.4% |
| github.com/dbirks/smush/internal/appconfig | 67.5% |
| github.com/dbirks/smush/internal/backend | 69.5% |
| github.com/dbirks/smush/internal/testutil | 69.6% |
| github.com/dbirks/smush/internal/preview | 70.1% |
| github.com/dbirks/smush/internal/sdkkit | 70.4% |
| github.com/dbirks/smush/internal/vault | 70.6% |
| github.com/dbirks/smush/internal/store | 71.8% |
| github.com/dbirks/smush/internal/objects | 73.3% |
| github.com/dbirks/smush/internal/appdata | 75.0% |
| github.com/dbirks/smush/internal/providers | 75.2% |
| github.com/dbirks/smush/internal/releases | 75.2% |
| github.com/dbirks/smush/internal/pairing | 76.4% |
| github.com/dbirks/smush/internal/permissions | 77.4% |
| github.com/dbirks/smush/internal/doctor | 77.9% |
| github.com/dbirks/smush/internal/api | 77.9% |
| github.com/dbirks/smush/internal/snapshots | 77.5% |
| github.com/dbirks/smush/internal/obs | 79.8% |
| github.com/dbirks/smush/internal/skills | 80.2% |
| github.com/dbirks/smush/internal/auth | 81.6% |
| github.com/dbirks/smush/internal/devices | 81.7% |
| github.com/dbirks/smush/internal/backend/wasm | 81.8% |
| github.com/dbirks/smush/internal/config | 82.7% |
| github.com/dbirks/smush/internal/connections | 83.5% |
| github.com/dbirks/smush/internal/jobs | 84.9% |
| github.com/dbirks/smush/internal/registry | 84.2% |
| github.com/dbirks/smush/internal/scaffold | 84.2% |
| github.com/dbirks/smush/internal/build | 85.1% |
| github.com/dbirks/smush/internal/audit | 85.9% |
| github.com/dbirks/smush/internal/idempotency | 88.0% |
| github.com/dbirks/smush/internal/ratelimit | 97.8% |
| github.com/dbirks/smush/internal/perf | no statements (test-only package) |

Repo-wide the profile is healthy: 33 of 41 packages are ≥ 70%. The gaps are concentrated in the
**device-facing HTTP layer** (pairing routes, device sync/object download) and the **OCI backend**,
i.e. exactly the paths that only get exercised through real HTTP handlers or a real podman.

## Packages below 50%

| package | coverage | why |
| --- | --- | --- |
| `internal/backend/oci` | 17.4% | Only `Kind`/policy/`Validate`/absent-podman paths run. `Start`, `Stop`, `Logs`, `Cleanup`, `Invoke`, `Health`, `command`, `endpoint`, `validateID` are 0% because `integration_test.go` is behind the `oci` build tag (`//go:build oci`, needs rootless podman). |
| `scripts/testserver` | 17.1% | Dev harness; the smoke test only starts it and hits `/healthz`. Low risk. |
| `scripts/livetls` | 40.6% | Dev TLS helper; untested are the cert-arg/keystore paths. Low risk. |
| `internal/httpx` | 47.8% | Tests cover `WriteError` masking only. `Problem.Error`, `HasScope`, `AllowsApp`, `WithActor`, `ActorFrom`, `NewID`, `DecodeJSON`, `Limit` are all 0% — and every package depends on them. |
| `cmd/smush` | 0% | 8-line `main()` (`os.Exit(cli.Execute())`); not worth testing directly, but it means `cli.Execute` is the untested entry point (see below). |
| `examples/oci-demo` | 0% | Example app; `main` only. Fine. |
| `internal/version` | 0% | `Info()` untested. It feeds `/api/v1/version`, `smush version` and the client handshake. |

Just above the bar and worth flagging: `internal/web` 52.0% (`ConsoleHandler`, `serveBuiltInHTML`
0% — SPA fallback/asset serving) and `internal/debugsess` 54.8%.

## Riskiest uncovered / thinly covered functions

Ordered by blast radius. All are on the security, persistence or deployment critical path.

### Device-facing authorization and object download (deployment + security)

| location | function | cov | risk |
| --- | --- | --- | --- |
| `internal/releases/sync.go:476` | `(*SyncHandler).handleObject` | 0% | **The SEC-IDOR guard.** Decides whether a device may download an object: device → allow-list, admin → `dev` scope required, else 401. A regression here leaks other devices'/apps' artifacts (or source archives, `G-01`). Also sets `X-Content-SHA256`/`Content-Length` before copying. |
| `internal/releases/sync.go:517` | `hashesForDevice` | 0% | Builds the per-device allow-list from live + last-healthy generation (`G-02`). If it over-returns, the IDOR guard above is void. |
| `internal/releases/sync.go:552` | `deployedGenerations` | 0% | Raw SQL over `deployments` with correlated `MAX(sequence)` subqueries (live row OR newest healthy row). Wrong SQL silently breaks rollback capability. |
| `internal/releases/sync.go:597` | `checkObjectHash` | 0% | Path-value validator mirroring `objects.CheckHash` (len 71, `sha256:` prefix, lowercase hex). It is the only thing preventing `../../` style object keys reaching `objs.Open`. |
| `internal/releases/sync.go:146` | `handleSync` | 0% | Enforces `actor.Kind == ActorDevice` before `Sync`. Only the exported `Sync()` is tested (`sync_test.go`), so the auth check and JSON wiring are unverified. |
| `internal/releases/sync.go:353` | `objectBytes` | 0% | Streams artifact bytes for sync/verify; size accounting feeds quota. |
| `internal/releases/deploy.go:289` | `(*Deployer).PreviousHealthy` | 0% | The `G-02` local-fallback lookup (newest acked-healthy deployment, `ORDER BY sequence DESC`). If it returns the wrong row the device rolls back to a release that never worked. |

### Enrollment / pairing HTTP surface (security)

`internal/pairing/routes.go` is 0% across the whole file — `pairing_test.go` drives the service
methods directly and never goes through the router.

| location | function | cov |
| --- | --- | --- |
| `internal/pairing/routes.go:13` | `(*Service).Routes` | 0% — the `Auth`/`Scope`/`MaxBody` declarations (16 KiB cap on the two **AuthNone** endpoints) are unasserted |
| `internal/pairing/routes.go:25` | `handleCreate` | 0% |
| `internal/pairing/routes.go:40` | `handlePoll` | 0% — includes the deliberate 400 + `CONFLICT` response for `authorization_pending`/`slow_down` and the DPoP header pass-through |
| `internal/pairing/routes.go:90` | `handleApprovePhrase` | 0% — phrase → approval, the short-lived shared-secret path |
| `internal/pairing/routes.go:112` | `handleApprove` | 0% |
| `internal/pairing/routes.go:125` | `handleDeny` | 0% |
| `internal/pairing/routes.go:75` | `handleList` | 0% |
| `internal/pairing/routes.go:151` | `requestIP` | 0% — enrollment rate-limit bucket key; wrong IP extraction weakens the per-source throttle |
| `internal/pairing/pairing.go:601` | `(*Service).List` | 0% |

### Authorization primitives (security, used by every route)

| location | function | cov | risk |
| --- | --- | --- | --- |
| `internal/httpx/httpx.go:101` | `(*Actor).HasScope` | 0% | The `admin` superscope + exact-scope check behind every `Route.Scope`. |
| `internal/httpx/httpx.go:114` | `(*Actor).AllowsApp` | 0% | App restriction for scoped CLI tokens; empty `AppIDs` = all apps. Inverted logic = cross-tenant access. |
| `internal/httpx/httpx.go:147` | `ActorFrom` | 0% | Must never return nil (anonymous fallback); every handler dereferences it. |
| `internal/httpx/httpx.go:291` | `DecodeJSON` | 0% | Strict body decode: `DisallowUnknownFields`, trailing-data rejection, `MaxBytesError` → quota. Hand-written `json.Unmarshal` in a handler would silently bypass all three. |
| `internal/httpx/httpx.go:317` | `Limit` | 0% | Pagination clamp (default 50, max 100); unclamped `?limit=` is a DoS lever. |
| `internal/httpx/httpx.go:46` | `(*Problem).Error` | 0% | Error formatting for problems — but note `WriteError` masks `CodeInternal` text, so a message leak here is user-visible. |
| `internal/api/middleware.go:288` | `(*Server).authorizeAdminScope` | 28.6% | Preview-session confinement (`/auth/me` exemption, driver-route allow-list, session↔`{id}` binding). Only the plain-scope branch runs in tests. |
| `internal/api/middleware.go:318` | `isPreviewDriverRoute` | 0% | The five-route allow-list a preview driver may touch; a typo silently opens or breaks the console. |
| `internal/api/server.go:472` | `(*Server).purgeExpiredJTI` | 0% | `DELETE FROM dpop_jti WHERE expires_at <= ?`; if it stops firing, replay-protection state grows unbounded (and expired rows could be re-validated after a clock jump). |
| `internal/audit/audit.go:318` | `redactOther` (+`:359 hasDigit`) | 23.1% / 0% | Redaction of struct/nested values written to the audit log. Anything the switch in `redactValue` doesn't match goes through here; a gap leaks credentials into a persisted, admin-readable log. |
| `internal/preview/preview.go:176` | `(*Service).create` | 10.3% | Session creation: dev-scope check, profile validation, `actor.AllowsApp`, generation lookup, 2 h expiry. `:154`/`:161` `Routes` are 0%. |
| `internal/permissions/routes.go:15` | `Routes` | 42.6% | Consent-grant route table: untested handlers are the ones that widen or revoke capabilities. |

### Persistence (durability, concurrency, key material)

| location | function | cov | risk |
| --- | --- | --- | --- |
| `internal/vault/masterkey.go:260` | `writeFileAtomic` | 39.1% | Master-key persistence: `O_CREATE\|O_TRUNC` 0600 → `Chmod(0600)` → `Sync` → `Rename` → `syncDir`. Untested branches are exactly the failure paths (partial write, chmod/sync/rename error) where the temp file must be removed and the old key kept intact. Losing this = losing every sealed secret. |
| `internal/vault/masterkey.go:323` | `keyRing.get` | 0% | On-demand load of an older key version (crash-recovery window before `Rotate` completes). |
| `internal/store/errors.go:145` / `:154` | `isBusy` / `sleepCtx` | 0% | SQLITE_BUSY detection and cancellable backoff used by `beginImmediate`/`connBusy`. |
| `internal/store/errors.go:100` / `:122` | `beginImmediate` (50%) / `connBusy` (46.2%) | — | `M1-R-016`: two processes must not both see "schema not migrated". Retry exhaustion and ctx-cancellation branches are untested, so multi-process migration safety is asserted only by inspection. |
| `internal/objects/objects.go:260` | `dropClaim` | 0% | Removes a claim row whose content never published, *unless* it was referenced meanwhile (`refcount = 0 AND created_at = ?`). A wrong predicate deletes a referenced object. |
| `internal/objects/gc.go:286` | `isBusy` | 0% | Same busy-retry helper in the GC loop — GC is the deleter, so retry bugs here are destructive. |
| `internal/appdata/appdata.go:279` | `(*DB).begin` | 0% | Closed-DB guard before every app-data write transaction. |
| `internal/appdata/kv.go:150` | `(*DB).Entries` | 0% | Bulk key read used by snapshot restore/verify; must return *only* present keys. |
| `internal/snapshots/rekey.go:257` | `verifyRekeyIdentity` | 14.3% | Refuses to restore a backup whose embedded identity (server id, backup id, kind, app, format) doesn't match the row. This is the cross-instance restore guard. |
| `internal/snapshots/snapshots.go:174` | `Keep` | 0% | Pin/protect API — an unpinned snapshot is eligible for pruning. |
| `internal/snapshots/vaultkeys.go:44` | `KeyIDForVersion` | 0% | Maps a snapshot key version to its vault key id; wrong mapping makes a backup undecryptable. |
| `internal/backend/manager.go:320/368/624/645/185/669` | `Stop`, `Logs`, `Delete`, `ResolveApp`, `LatestGeneration` | 0% | Lifecycle + orphan cleanup of running instances; `Delete` interacts with volume/data retention. |

### OCI backend (deployment, container escape surface)

All 0% in normal CI: `driver.go:143 Start` (7.7%), `:189 Stop`, `:206 Logs`, `:237 Cleanup`,
`:114 validateID`, `:180 endpoint`, `:75 command` (25%), `http.go:41 Invoke`, `:16 Health` (10.5%).
`Start` builds the `podman run` argv (`runArgs`, driver.go:134) with `--read-only`,
`--cap-drop=all`, `--security-opt=no-new-privileges`, `--user 65534:65534`, `--pids-limit`,
`--memory`, `--network smush-<id>` (internal), `-v smush-data-<id>:/data:rw,Z`,
`-p 127.0.0.1::<port>`, and it verifies the returned port is loopback + parses as uint16, killing
the container otherwise. `validateID`/`validateImage` are the injection/pin gates for those
arguments (`imagePattern` requires a `sha256:` digest; `--pull=never`). None of that is asserted
without a live rootless podman.

### Untested exported API with no coverage at all (small)

`internal/version.Info`, `internal/cli.Execute` (`root.go:104`), `internal/cli.Confirm`
(`root.go:124`), `internal/cli.readLineNoEcho` (`cmd_admin.go:172` — secret prompt; echo-suppression
regression would leak the master key to the terminal), `internal/cli.isLoopbackListen`
(`cmd_serve.go:207`), `internal/cli.detachProcess` (`detach_unix.go:11`), `internal/cli.Stream`
(`output.go:16`), `internal/web.DistFS/HasDistAssets/HasPreviewAssets/ConsoleHandler/serveBuiltInHTML`,
`internal/backend.LatestGeneration/Stop/Logs/Delete/ResolveApp`, `internal/providers.Probe`
(`service.go:238`) and `providers.List` (`registry.go:158`), `internal/devices.DPoPError.Error`
(`dpop.go:118`), `internal/registry.isConflict/isUniqueErr` (`apps.go:312/317` — uniqueness mapping
for app-name collisions), `internal/jobs.Terminal` (`queue.go:500`).

## Top 10 tests worth adding

Names are the test functions to write; the parenthetical is the assertion that makes them valuable.

1. `TestObjectDownloadScopedToDeviceDeployments` (`internal/releases`) — device token gets its live +
   last-healthy generation's entry/asset/backend objects, 404 for a hash belonging to another app or
   another device, admin without `dev` scope gets 403, non-hex/short `?hash=` gets `invalidArgument`
   and never reaches the object store.
2. `TestDeviceSyncRouteRequiresDeviceActor` (`internal/releases`) — `GET /device/sync` with an admin
   actor and with an anonymous actor both 401, and the body is a problem document, while a device
   actor gets the same JSON as `Sync()`.
3. `TestEnrollmentRouteTableAndBodyCap` (`internal/pairing`) — assert `Routes()` returns the six
   routes with `AuthNone` + `MaxBody: 16<<10` on `/enrollments*` and `Scope: "devices"` on the admin
   four; a 17 KiB create request is refused with `quotaExceeded`.
4. `TestEnrollPollPendingReturnsConflictCodeWithStatus400` (`internal/pairing`) — pending and
   slow_down both answer HTTP 400 with `error.code == "CONFLICT"` and `details.state`, approved
   returns the token pair with `deviceId` filled, and a missing DPoP header is 401.
5. `TestAdminEnrollApproveDenyAndListOverHTTP` (`internal/pairing`) — approve/deny/list through the
   router, including 403 for an admin token without the `devices` scope and the
   phrase-approval happy path (`requestIP` asserted against `X-Forwarded-For`-less `RemoteAddr`).
6. `TestActorScopeAndAppGates` (`internal/httpx`) — table test over `HasScope` (nil actor, non-admin
   kind, `admin` superscope, exact match), `AllowsApp` (empty list = all, mismatch = false, nil actor
   = false) and `ActorFrom` on an empty context.
7. `TestDecodeJSONRejectsUnknownTrailingAndOversized` + `TestLimitClampsAndDefaults` (`internal/httpx`)
   — unknown field, trailing JSON, non-object body and `MaxBytesReader` trip all map to the right
   problem code; `?limit=0/-5/abc/150/60` → `50/50/50/100/60`.
8. `TestMasterKeyWriteIsAtomicAndMode0600` (`internal/vault`) — inject failures at write/chmod/sync/
   rename (small `keyRing` fs hook or read-only dir) and assert: no `.tmp` left behind, previous key
   file byte-identical, mode never wider than `0600`, and `get(oldVersion)` still decrypts after a
   failed rotate.
9. `TestBeginImmediateRetriesBusyThenHonoursContextCancel` (`internal/store`) — two `*sql.DB` handles
   on one file force SQLITE_BUSY: assert `beginImmediate`/`connBusy` eventually succeed, that a
   cancelled context returns `ctx.Err()` rather than the busy error, and `isBusy` matches
   `database is locked` / `table is busy` only.
10. `TestPreviousHealthyAndDeployedGenerationsAgreeOnRollbackTarget` (`internal/releases`) — seed
    healthy(gen3) → failed(gen4) and assert `PreviousHealthy` returns gen 3 and `deployedGenerations`
    reports both 3 and 4 for the same device/app (fallback object stays downloadable), with one
    device's rows never visible to another.

Strong runners-up: `TestOCIArgsArePinnedAndSandboxed` (fake `podman` shim on `PATH` recording argv —
asserts digest pin, `--pull=never`, `--cap-drop=all`, `no-new-privileges`, `--network smush-<id>`,
loopback port publish, and that a non-loopback port kills the container),
`TestAuditRedactsStructsAndLongBlobs` (`internal/audit`), `TestVerifyRekeyIdentityRejectsForeignServer`
(`internal/snapshots`), `TestPreviewSessionConfinedToDriverRoutes` (`internal/api`),
`TestConsoleServesBuiltInIndexAndAssetContentTypes` (`internal/web`), `TestVersionInfoFields`
(`internal/version`).

## Suggested sequencing

`httpx` actor/decode/limit (7/6/7 above) is the cheapest: pure functions, no DB, and it protects
every other package. Then the two HTTP surfaces that exist only in production traffic — pairing
routes and device sync/object download (1–5). Then master-key durability and the SQLite busy path
(8–9), then the OCI argv test with a fake binary (no podman needed for argv assertions).

## Notes

- The full `go test -count=1 -cover ./...` run reported `--- FAIL: TestOpenAPIDrift` in
  `internal/api`. Re-running `go test -count=1 -run TestOpenAPIDrift ./internal/api/` and then the
  whole package both passed (`ok … coverage: 77.9%`), so it was an artifact of another worker
  editing `api/openapi.json` / `internal/api/openapi_test.go` mid-run, not a real defect. Nothing in
  this audit is blocked by it; worth re-confirming at commit time.
- `internal/perf` reports `[no statements]`: it contains only `perf_test.go` (benchmark helpers).
  Not a gap.
- `internal/backend/oci`'s 17.4% understates its tested-ness only for CI: the real driver test is
  `integration_test.go`, gated behind `//go:build oci` and rootless podman, so it never runs by
  default. The argv/security assertions listed above can be recovered without podman by injecting a
  fake `podman` binary via `Config.Binary`.
- `cmd/smush` (8 lines) and `examples/oci-demo` need no tests; `internal/version.Info` deserves a
  two-line smoke test since it is returned over the wire.
- Coverage is a proxy, not the goal: `auth` (81.6%), `devices` (81.7%), `ratelimit` (97.8%) and
  `idempotency` (88.0%) look thin only where they are wrappers (`errInternal`, `isBusy`, `Error`).
