# Architecture decision records

Each ADR: context, decision, consequences, status. Reversible unless noted. Proposed choices from spec §22.1 are
recorded here as they are adopted or changed.

## ADR-0001 Go server is pure Go (no cgo); SQLite via modernc.org/sqlite
Status: accepted (2026-12-03). Context: S-01 requires single binaries for Linux/macOS/Windows; the dev host has no C
toolchain and cross-compiling cgo is fragile. Decision: no cgo in the server; `modernc.org/sqlite`. Consequences:
somewhat slower SQLite than the C driver; acceptable for the 10-device/50-app target. Online backup uses the
driver's backup API or `VACUUM INTO` (verified in snapshots tests).

## ADR-0002 Backend JS sandbox: QuickJS-NG compiled to WASM, run in wazero via fastschema/qjs
Status: accepted (2026-12-03). Context: BE-02, AC-14, M0-001. `github.com/fastschema/qjs v0.0.6` (MIT) embeds QuickJS-NG WASM in wazero without cgo.
Decision: adopt `internal/backend/wasm` (`kind = "wasm-js"`) on `github.com/fastschema/qjs v0.0.6` and `github.com/tetratelabs/wazero v1.11.0`.
Note on versions and ABI workarounds: `wazero` is pinned at `v1.11.0` rather than `v1.12.0` (`docs/ARCHITECTURE.md` §1) because `fastschema/qjs` compiles `qjs.wasm` in one `wazero.Runtime` and instantiates it in per-guest runtimes, which fails with `signature mismatch` under `wazero v1.12.0`. Response and `smush.db.set` JSON serialization uses a pre-lockdown capture of native `JSON.stringify` instead of `qjs.Value.JSONStringify()` because `QJS_JSONStringify` in `fastschema/qjs v0.0.6` frees the C string before returning its pointer. Guest isolation deletes `std`/`os`/`bjson`/`navigator`/timer globals and sets WASI `CWD` to a nonexistent `denyDir` so `import("qjs:std"|"qjs:os")` cannot read/write/stat/readdir host paths.
Consequences & evidence (`CGO_ENABLED=1 go test -v -race -count=1 ./internal/backend/...`, `internal/backend/wasm` 13.900s): `TestKind` (0.00s), `TestValidate` (5.49s), `TestHelloRoundtrip` (0.06s), `TestNotes` (0.17s — `smush.db.{set,get,list,delete}` round-trip), `TestLoopTerminates` (1.31s — wall-time deadline 1.009s and context cancel 153ms, driver stays usable), `TestMemBombContained` (2.60s — 8 MiB heap cap in 2.440s, driver stays usable), `TestThrowsNoHostStack` (0.09s), `TestEscapeNoCapabilities` (0.11s), `TestConcurrencyLimit` (0.70s), `TestFiftySequential` (1.56s — avg 30.31ms), `TestNoStateAcrossRequests` (0.14s), `TestResponseContractViolations` (0.14s), `TestRequestLimits` (0.06s), `TestLifecycleAndLogs` (0.11s), `TestWrongGeneration` (0.07s), `TestPromiseAndSyncHandlers` (0.25s).

## ADR-0003 Browser preview on a dedicated origin
Status: accepted. Context: SEC-04/W-02 require user code never to run on the admin origin. Decision: `smush serve`
opens a second listener (default admin port + 1) that serves only preview assets with a strict CSP; the console
embeds it in a sandboxed iframe and talks over validated postMessage. QuickJS-NG via quickjs-emscripten in a Worker.

## ADR-0004 One engine family everywhere: QuickJS-NG v0.18.0
Status: accepted. Context: R-01 asks for identical engine semantics where practical. Decision: QuickJS-NG on
Apple/Android (C amalgamation, sha256-pinned, fetched not committed), browser (`@jitl/quickjs-ng-wasmfile-release-sync`)
and server (fastschema/qjs embeds QuickJS-NG). Consequences: one set of semantics; we track NG security releases.

## ADR-0005 Apple project generated with XcodeGen in CI
Status: accepted. Context: no local Mac (P-09). Decision: commit `clients/apple/project.yml`; CI installs a pinned
XcodeGen and generates the project on the hosted macOS runner. Shared code in SwiftPM package `SmushCore`.

## ADR-0006 Device authorization is a restricted first-party DPoP profile
Status: accepted. Context: A-02. Decision: RFC 8628-style phrase enrollment + RFC 9449 DPoP proofs (ES256 only),
implemented with go-jose for JOSE primitives. Labelled "restricted first-party profile", not full OAuth compliance.

## ADR-0007 TypeScript 6.0.3 rather than 7.x
Status: accepted. typescript-eslint 8.74 supports TS < 6.1. Revisit when it supports 7.x.

## ADR-0009 Build containment trusts only the project, the SDK kit and first-party @smush packages
Status: amended (2026-12-03, see the amendment at the end of this ADR). Context: M2-001 requires every bundled file to resolve inside the authorized project, but in the monorepo
`examples/*/node_modules/@smush/*` are pnpm workspace symlinks to `packages/*`, and outside it the local SDK kit is unpacked into
`vendor/smush-sdk`. Decision: trusted roots are the project root, the SDK kit dir, and the real path of `node_modules/@smush/<name>` for
`<name>` in {sdk, ui, react, runtime, protocol} whose `package.json` name matches. Everything else outside the project is rejected;
`@smush/testing` is never trusted (M2-003). Consequences: examples build in-repo and out-of-repo the same way; a malicious package cannot
pose as first-party by directory name alone because the package name is checked, but a tampered first-party package on disk is trusted
(lockfile integrity, M2-002, is the control for that).
Amendment: the trusted-workspace-symlink root was not implemented. Containment trusts only the project directory and
`vendor/smush-sdk`; pnpm workspace links that resolve to `packages/*` are rejected. Apps (including the examples, for end-to-end checks)
are built the supported way: `smush sdk pack` → `smush sdk install --kit` → `pnpm install --ignore-workspace` → build, which keeps
every input inside the project (verified on 7d4430a with Hello/Counter/Idea Inbox).
Amendment (RR-003): builds compare installed package trees by default with an isolated, offline,
frozen, script-less pnpm install from the local store; the store and metadata must already be populated.
SDK kit targets must match the kit manifest and its SHA-512, and installed kit trees must match the
archive. Symlinked package directories are resolved within the project. Owners may explicitly set
`SMUSH_BUILD_SKIP_FROZEN_INSTALL=1` to skip the frozen comparison, which emits a warning; kit
archive checks still apply. These checks establish consistency with the lockfile and local kit, not
that dependency code is safe.

## ADR-0010 Secret reflection by an upstream service is a bounded, accepted residual risk
Status: accepted. Context: M7-002 — an approved upstream that echoes request headers could return an injected vault secret to app JS.
Decision: the broker scrubs the exact secret and its base64/base64url/hex/URL-encoded forms from response bodies and headers, and drops
credential-bearing response headers (ea7237a). Arbitrary transformations of the secret by an upstream (e.g. hashing, splitting,
re-encoding) cannot be detected generically and are accepted: the administrator chooses which origins receive which secret, and a
secret should only be attached to origins trusted not to reflect it. Consequences: documented in THREAT-MODEL residual risks; revisit if
a typed-adapter mechanism (response schema allowlist per connection) is added.

## ADR-0011 Apple signing path: owner-run personal or team signing outside CI; CI never signs
Status: accepted. Context: P-09/M0 require a decided signing path; the repo is public and CI must hold no signing secrets.
Decision: GitHub Actions builds and tests the watchOS and iOS targets with `CODE_SIGNING_ALLOWED=NO` on hosted macOS simulators only.
Device builds are signed by the owner on their own Mac (Xcode automatic signing with their Apple Developer team, bundle ids from
`clients/apple/project.yml` or local overrides) following docs/RELEASE-CHECKLIST.md §1. No certificates, profiles or App Store Connect
keys are stored in the repository or in Actions secrets, and nothing is published (P-18). Consequences: physical Apple Watch/iPhone
evidence (AC-04/05/10/21/22 device halves) stays "blocked: owner hardware + signing" until the owner runs the checklist; simulator
evidence is recorded separately and never presented as device evidence.

## ADR-0012 Direct LAN test plan: HTTPS with a locally trusted CA and an out-of-band SPKI pin
Status: accepted. Context: AC-05/M0 need a plan for watch and phone to reach a self-hosted server on a home LAN without a cloud relay.
Decision: the server listens on a LAN address with TLS (`smush serve --listen <LAN_IP>:8443 --tls-cert … --tls-key …`, `public_url`
in config); clients keep ATS/cleartext disabled. The owner installs and trusts a local CA root on iPhone and Watch (Android: user CA
for the debug build only). Pairing uses the phrase or the QR payload `smush://pair?v=1&url=…&spki=…` (AC-22), whose SPKI pin is checked
on first contact, so a wrong or intercepted LAN host is refused. Watch connectivity is tested both via the paired iPhone and on Watch
Wi-Fi alone. Consequences: no NAT traversal, relay or public exposure in V1; the procedure is RELEASE-CHECKLIST §2 and its results are
owner-recorded in docs/STATUS.md.


## ADR-0013 App job kinds are declared per app in smush.toml and pinned to a generation (J-01)
Status: accepted (2026-12-04). Context: J-01/AC-11 and docs/ARCHITECTURE.md §12 — the queue only ran kinds a Go handler
`Register`ed, so an app backend had no job path, and an expired lease could not be replayed without knowing whether the
kind is idempotent.
Decision: the app declares each kind in `smush.toml` `[[backend.jobs]] {type, safe_to_retry}` (type `^[a-z][a-z0-9_.-]{0,63}$`,
≤32, no duplicates, requires `backend.entry`); `internal/build` validates it and the deploy carries it into the **signed**
manifest as `backend.jobs: [{type, safeToRetry}]`, so the declaration belongs to a generation. Submit
(`POST /apps/{id}/jobs`) answers an idempotent replay first, then resolves the generation — the device's healthy one for a
device actor, else the latest for admin/dev — returns UNAVAILABLE without a backend, rejects an undeclared type with
INVALID_ARGUMENT, and persists `generation` + `safe_to_retry` (migration `006_job_kind_policy.sql`). Claim replay is
`(safe_to_retry = 1 OR type IN (<registered safe kinds>))`; an expired lease on an unsafe kind settles `unknown_outcome`.
`jobs.Runner.Fallback` runs any claimed kind with no registered handler through `backend.Manager.RunJob` → the driver's
`InvokeJob`; `wasm.Driver.InvokeJob` calls `__smushBackend.jobs[type](input, ctx)`. `@smush/server` exports
`JobContext`/`JobHandler`/`defineJobs`. Rejected alternatives: one global `RegisterKind` per app kind (kinds are per app
*and* per generation; a process-global registry cannot see that), and replaying every expired lease (AC-11 forbids a second
attempt of a kind that is not idempotent).
Consequences: a deploy cannot silently change job semantics for an in-flight outbox item (the replay short-circuits before
validation); server-internal kinds keep `RegisterKind`; `RouteDeps.Resolve` is nil only in unit tests, `internal/api/wire.go`
always sets it. Idea Inbox's deterministic `research` kind (`safe_to_retry = true`) is the reference app. Review 4 (db03750)
still lists J-01-002: the submit route does not require the `jobs.submit` grant.
Evidence: commits d9f6017 (contract + schemas), 3e766e6 (§12), c05413d (`releases.Backend.Jobs`), b2fb0b1 (build/deploy/SDK/
example), 6fac274 (runtime), 0272f9d (real-server SIGKILL test). Code: `internal/build/project.go`,
`internal/cli/cmd_deploy.go`, `internal/releases/{manifest.go,deploy_routes.go}`, `protocol/schemas/manifest.v1.json`,
`internal/jobs/{routes.go,claim.go,worker.go}`, `internal/store/migrations/006_job_kind_policy.sql`,
`internal/api/wire.go`, `internal/backend/{driver.go,manager.go}`, `internal/backend/wasm/{driver.go,guest.go}`,
`packages/server/src/index.ts`, `examples/idea-inbox/smush.toml`. Tests: `internal/build/project_jobs_test.go`
(`TestBackendJobsValidation`), `internal/cli/cmd_deploy_jobs_test.go`, `internal/releases/deploy_jobs_test.go`,
`internal/jobs/runtime_test.go` (`TestDeclaredJobSubmitAndReplay`, `TestRowRetryPolicy`),
`internal/backend/wasm/jobs_test.go` (`TestInvokeJobs`), `internal/api/jobs_runtime_wire_test.go`
(`TestJobsRuntimeWiredDevice`), `internal/api/jobs_sigkill_test.go` (`TestJobsSurviveSIGKILL`: safe kind replays once,
unsafe kind settles `unknown_outcome` and never runs attempt 2), `packages/server/test/jobs.test.ts`,
`examples/idea-inbox/tests/research.test.ts`.

## ADR-0014 Control-DB transactions begin IMMEDIATE (`_txlock=immediate`)
Status: accepted (2026-12-04). Context: S-02 sets the driver pragmas in one DSN. A DEFERRED read-then-write transaction
that loses the race to another writer fails at its first write with SQLITE_BUSY_SNAPSHOT immediately — the snapshot is
already stale, so `busy_timeout` cannot wait it out. Observed as flaky 503s on approve-phrase while the job runner polled on
Linux `-race` runs.
Decision: `dsn()` in `internal/store/store.go` appends `&_txlock=immediate` to the pragma string, after
`busy_timeout(5000)`, `journal_mode(WAL)`, `foreign_keys(1)`, `synchronous(NORMAL)` (busy_timeout stays first, because the
WAL switch itself reports SQLITE_BUSY while another process is mid-migration).
Consequences: every transaction takes the write lock at BEGIN, so writers queue in the busy handler instead of erroring;
read-only transactions pay a small serialisation cost, acceptable at the 10-device/50-app target. The same commit (1dda434)
compiles the wasm engine once outside request deadlines and gives Validate/Prepare a 30 s compile budget, which removed the
other half of those flakes. No test asserts the DSN string itself; it is exercised by every transaction, and
`internal/store/store_test.go` (`TestOpenUsesWALAndPermissions`) plus `internal/store/review_test.go`
(`TestConcurrentOpenMigratesOnce`) cover the surrounding pragmas and concurrent-open behaviour.
Evidence: commit 1dda434. Code: `internal/store/store.go` (`dsn`, `escapePath`).

## ADR-0015 Device TLS trust comes from the pairing QR's leaf SPKI pin; a plain URL never acquires a pin
Status: accepted (2026-12-04). Context: NATIVE-002/AC-22 with the LAN plan in ADR-0012 — the server presents a self-signed
or locally-issued certificate, so the system trust store alone cannot tell a legitimate LAN host from an intercepted one,
and the device must not silently learn to trust whatever it meets first.
Decision: the pairing QR payload `smush://pair?v=1&url=…&spki=<base64url sha256>` carries the SHA-256 of the leaf
certificate's SubjectPublicKeyInfo (`internal/pairing/qr.go`; absent when the server has no TLS keypair). Both native hosts
pin it: Apple extracts the SPKI DER from the leaf, compares the digest per origin and rejects a mismatch outright
(`CertificateSPKI`/`ServerTrustEvaluator` in `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift`); Android
installs it into OkHttp's `CertificatePinner` and maps the failure to `ServerPinMismatchException`, normalising base64url,
padded base64, `sha256/`-prefixed and 64-hex inputs to the same form the server emits
(`ApiClient.normalizeSpkiPin`). A bare HTTPS URL still pairs, but with **no** pin: Android never adopts one afterwards
(`PairingLink` → `spkiPin = null`, `ApiClient.pinnedClient` returns the client unchanged) and the trust root is only ever taken from the
pairing record, never from a sync response. Apple's single unpinned handshake during pairing must pass platform trust
evaluation first, after which the observed digest is pinned for that origin and a later mismatch is terminal until re-pair;
outbox replay refuses to run against an origin with no pin.
Consequences: an intercepted or swapped LAN host is refused with its own message instead of a generic sync error; the pin is
stored beside `server` in the one atomic pairing record, so wiping credentials wipes the pin, and a pin that will not
normalise counts as no pin; HTTP (including LAN hosts) is rejected before any request. The Android pin tests need
`mockwebserver`/`okhttp-tls` 5.5.1, now in the license map.
Evidence: commits 0f9778d (HTTPS-only + pinning), 152e574 (platform trust before bootstrap pin), 4a0d2c2 (outbox fails closed
without a pin), afbadfb (iPhone QR parse), d27bba5 (Android CertificatePinner), 6cc8d1e (pin stored and surfaced by pairing),
dfb64d0 (test-scope licenses). Code: `internal/pairing/qr.go`, `clients/apple/.../{APIClient,PairingQR,HostShellView,Outbox}.swift`,
`clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt`, `clients/android/app/src/main/kotlin/com/smush/app/{PairingLink,HostRepository}.kt`.
Tests: `internal/pairing/qr_test.go` (`TestQRPayloadSpkiMatchesOpenSSL`, `TestQRPayloadRequiresHTTPS`,
`TestQRPayloadWithoutTLS`), `PairingQRTests.swift`, `SecurityHardeningTests.swift`
(`testPairingUIAndAPIClientRejectHTTPIncludingLANHosts`, `testSPKIPinningRejectsWrongCertificateAndAllowsBootstrapPinnedCertificate`),
`OutboxTests.swift` (`testReplayRequiresCertificatePin`), `ApiClientPinTest.kt` (correct/wrong/absent/malformed pin,
QR-format accepted unchanged, redirects still refused), `PairingLinkTest.kt`, `HostRepositorySyncTest.kt`.

## ADR-0016 The outbox replay contract is proven by shared golden fixtures
Status: accepted (2026-12-04). Context: NATIVE-010/013 — the server, Android and Apple each build the replay request for a
stored outbox item (method, path, `?app=`, `Idempotency-Key`, DPoP proof, body). Any divergence means a duplicate job, a
lost result, or a 409 against the device's own earlier submit — exactly what AC-11 must not tolerate across a kill.
Decision: one set of JSON fixtures in `protocol/fixtures/outbox-replay` (`jobs.submit`, `connections.request`, `ai.chat`,
`backend.request`), each holding an `OutboxItem` (payload included), a synthetic app UUID and the expected request; the
placeholder `{{appUuid}}` is filled per platform. The Go test drives every fixture against the real wired server and asserts
first submit, stored replay with **no second** upstream call, and 409 on a changed body; the Android JVM test asserts
`ApiClient.replay` produces byte-for-byte that request; the Apple test asserts the same from a copy inside the test bundle,
and a Go drift test fails if the copy ever differs from the canonical directory.
Consequences: three implementations cannot drift silently, and adding an outbox operation means adding one fixture that all
three are then held to. The Apple copy is a copy because the SwiftPM test bundle cannot read `../../protocol`; the drift test
makes that duplication mechanical rather than editorial. Body comparison is structural, headers and query by name/value.
Evidence: commits 8e40ebe (fixtures + Go + Android, Android replay now sends `Idempotency-Key`), c79d4b4 (Apple test + drift
test + watchOS URLProtocol exclusion in CI). Code/tests: `protocol/fixtures/outbox-replay/{README.md,ai.chat.json,backend.request.json,connections.request.json,jobs.submit.json}`,
`internal/api/outbox_replay_contract_test.go` (`TestOutboxReplayContract`, subtests named per fixture file),
`internal/api/outbox_fixture_copy_test.go` (`TestAppleOutboxFixtureCopy`),
`clients/android/core/src/test/kotlin/com/smush/core/OutboxReplayContractTest.kt` (`replayMatchesSharedRequests`),
`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/OutboxReplayContractTests.swift`
(`testReplayMatchesSharedRequests`, run on iOS in apple-simulator CI) with fixtures under
`Tests/SmushCoreTests/Resources/outbox-replay`.

## ADR-0017 The backend wall-time budget stays a hard 5 s maximum; only a test-only hook lifts it
Status: accepted (2026-12-04). Context: BE-02 sets 5 s elapsed as a hard maximum, and guest start-up counts against it.
`TestMemBombContained`'s subject is the 8 MiB heap cap, not the clock, so a slow `-race` runner reported TIMEOUT instead of
the containment result; setting `Limits.WallTime = 30 s` in the test (26befec) did nothing because `New` clamps it back.
Decision: keep the clamp in `New` (`internal/backend/wasm/driver.go`: any `WallTime <= 0 || > DefaultLimits().WallTime`
becomes 5 s) so no configuration can exceed the BE-02 maximum, and give tests one narrow escape:
`SetWallTimeForTest` in `internal/backend/wasm/export_test.go`, a `_test.go` file, so the symbol does not exist in any
non-test binary. The mem-bomb test raises the budget to 30 s and still asserts the heap cap error.
Consequences: the admin-configurable budgets remain bounded by the spec maximum everywhere except in test builds; that
exception is visible, single-purpose and cannot be reached from configuration or the API. Compile/validate keeps its separate
30 s budget (1dda434), which is outside the per-invocation deadline.
Evidence: commits 26befec, 089c455. Code: `internal/backend/wasm/driver.go` (limits clamp, `callCtx` timeouts in Invoke and
InvokeJob), `internal/backend/wasm/export_test.go`. Tests: `internal/backend/wasm/driver_test.go`
(`TestMemBombContained`, `TestLoopTerminates`).

## ADR-0018 Boot-health candidates are invisible, input-consuming surfaces; modals render inline and Apple layout containers stay accessibility containers
Status: accepted (2026-12-04). Context: NATIVE-003/AC-08 — a candidate generation must actually compose before it may be
promoted, but while it does the user is still looking at, and touching, the previously healthy app. A Compose `Dialog` opens
its own window and would ignore the container's offset, alpha, cleared semantics and input blocker; separately watchOS
propagated a container's testId onto every descendant, so AC-24 UI tests could not address children (2149ca7).
Decision: on Android the candidate renders in a dedicated surface that is off-screen (the offset is applied *before* the test
tag, so the reported bounds leave the window too — f4b69a2), `alpha(0f)`, semantics-cleared and input-consuming. The modal
presentation is a renderer decision read from `LocalIsolatedRender`: inside an isolated host an open `Modal` renders inline;
in an ordinary host it still opens its dialog window. Promotion bookkeeping lives in `HealthCandidateSlot` (at most one
current candidate, host callback fires exactly once, a superseded or cleared candidate can never complete), so a failed
candidate leaves the journal pointer, and therefore the running release, where it was. On Apple, an identified layout
container (`Screen`/`VStack`/`HStack`/`ZStack`/`ScrollView`/`List` carrying a non-empty `testId`) gets
`.accessibilityElement(children: .contain)`, so children keep their own identifiers; interactive nodes are not containers.
Consequences: promotion is all-or-nothing and observable to UI tests without being reachable to a finger; every future
window-presenting node kind (portals, sheets, toasts) must be routed through the same isolation decision or it will escape
it; Apple children are addressable on watchOS, which is what the A2UI starter subset tests assert.
Evidence: commits ae7b5a9 (isolated surface + slot), f4b69a2 (bounds outside the window), f77fd57 (inline modal),
2149ca7 (Apple accessibility containers), 9329315/415e5b0 (A2UI subset assertions on both simulators and Android).
Code: `clients/android/app/src/main/kotlin/com/smush/app/{BootHealth.kt,MainActivity.kt,Renderer.kt}`,
`clients/apple/Packages/SmushCore/Sources/SmushCore/Renderer.swift` (`LayoutContainerAccessibility`).
Tests: `HealthCandidateSlotTest.kt` (published/superseded/cleared/unknown id, concurrent completion once),
`RendererModalIsolationTest.kt` (closed modal never presents; ordinary host still opens a dialog; isolated host presents
inline), instrumented `HealthCandidateIsolationTest.kt`
(`activeAppStaysVisibleAndUsableWhileCandidateComposes`, `openModalInCandidateNeverOpensAWindowsOverTheActiveApp`),
Apple `testA2uiStarterRendersSupportedSubset`, Android `A2uiStarterTest`.
