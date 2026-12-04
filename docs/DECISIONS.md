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
Status: accepted. Amended by ADR-0025 (CI ad-hoc signs simulator test builds — no identity, no secrets). Context: P-09/M0 require a decided signing path; the repo is public and CI must hold no signing secrets.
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

## ADR-0019 QuickJS-NG version drift across the three engine surfaces is accepted and pin-guarded, not unified
Status: accepted (2026-12-03, recorded 2026-12-04). Context: ADR-0004 committed to one engine family "where practical"
and `R-01` (`docs/STATUS.md`) tracks whether it holds. The three surfaces are pinned by three different artifacts and
today sit on three different QuickJS-NG releases: native Apple/Android/C-harness build the amalgamation we fetch
ourselves at **v0.18.0** (`engines/quickjs/VERSION` + `scripts/fetch-quickjs.sh`), the browser preview runs the
prebuilt Emscripten module of `@jitl/quickjs-ng-wasmfile-release-sync` `0.32.0`, which vendors **0.12.1**, and the
server `wasm-js` backend (BE-02) runs the `qjs.wasm` embedded in `github.com/fastschema/qjs` `v0.0.6`, which is
**0.10.1**. We cannot raise either WASM pin ourselves: each is whatever its distributor ships, and the server pin is
additionally bounded by the binding's own constraints (ADR-0002 records the wazero `signature mismatch` workaround that
keeps `fastschema/qjs` on `v1.11.0`).
Decision: accept the drift as the cost of using distributor-shipped WASM builds, record it once in
`fixtures/engine-versions.json` (machine-readable) and `docs/ENGINE-VERSIONS.md` (human-readable, including the ten
upstream releases between the pins and the four behaviour changes that actually matter to us), and make the drift
loud rather than silent with `scripts/check-engine-versions.mjs`: it reads every version back from its own source of
truth — the native `tag=` pin, the server's `enginePinnedVersion` Go const, and the **preview version extracted out of
the shipped `emscripten-module.wasm` bytes** (the engine's own NUL-delimited rodata string, not the npm version, so a
distributor that swaps the vendored engine without bumping its package version still trips the check) — and fails when
any pin moves without the fixture and this ADR moving with it. The script holds no version literals and cross-reads
`go.mod` and `packages/preview/package.json` against their lockfiles, so a pin and its lock cannot drift apart. Wired
into `scripts/verify.sh` as `step engine-versions`.
Consequences: guest semantics are *not* identical across surfaces today, and three recorded divergences are accepted
rather than fixed — the 0.18.0 interrupt-handler signature (our `engines/quickjs/shim/smush_engine.c` cannot compile
against an older engine), 0.16.2's interrupt checks inside `Array.prototype` methods (an array-heavy guest on 0.12.1 /
0.10.1 can overrun its deadline because the engine never calls back), and 0.18.0's uncatchable OOM (`SMUSH_ERR_OOM`
vs. a guest-catchable `InternalError`). Cross-runtime equivalence is therefore asserted behaviourally by the shared
AC-30 conformance fixtures (`docs/CONFORMANCE.md`, ADR-0016's approach) rather than assumed from a shared version
string. Every bump is a deliberate act caught in `make verify`; the drift closes itself when
`@jitl/quickjs-ng-wasmfile-release-sync` and `fastschema/qjs` catch up, which
`docs/research/qjs-wasm-upgrade.md` tracks.
Evidence: commit 4fe31a3. Code/docs: `scripts/check-engine-versions.mjs`, `fixtures/engine-versions.json`,
`docs/ENGINE-VERSIONS.md`, `engines/quickjs/VERSION`, `internal/backend/wasm/engine.go` (`enginePinnedVersion`,
`enginePinnedSHA256`), `packages/preview/package.json`, `scripts/verify.sh:127`. Tests:
`scripts/check-engine-versions.test.mjs` (`engineVersionFromBinary reads the lone version string out of engine bytes`,
`parseFixture requires the three versions and a drift sentence`,
`compare reports per-engine mismatches with a fix hint and passes when aligned`,
`parsePnpmLockDependency reads specifier and resolved version of one importer`),
`internal/backend/wasm/engine_pin_test.go`.

## ADR-0020 Test-only host hooks exist only in Debug/debug builds, and CI verifies the Release binaries
Status: accepted (2026-12-04). Context: `RR7-001` (High, reported in `docs/reviews/rereview-7.md` at 2e5613c) found that
the Apple launcher's test-only launch argument `-SmushFixtureApps` was honoured in **Release** builds and wiped stored
apps and state *before* it validated the fixture resources — a shipped binary with a data-destroying back door. The
fix at 52f7bef compiled the hooks out under `#if DEBUG`, but `rereview-8.md` `RR8-003` showed the remaining half was
unproven: exclusion relied on `EXCLUDED_SOURCE_FILE_NAMES`, which applies unreliably to explicit
`PBXResourcesBuildPhase` entries under the New Build System, and `apple-simulator.yml` built and tested `Debug` only,
so neither a Release compile nor a Release bundle had ever been inspected. Android has the same class of hook: the
process-death evidence needs an activity that enqueues an outbox row and then sits there until it is SIGKILLed.
Decision: every test-only host entry point is debug-build-only at three levels — source, resources, and CI assertion.
* Apple (`clients/apple/Packages/SmushCore/Sources/SmushCore/HostShellView.swift`): `-SmushFixtureApps`,
  `-SmushOutboxProbe`, `seedFixtureAppsForTesting`, `runOutboxProbeForTesting` and `OutboxProbeView` are all inside
  `#if DEBUG`, and fixture seeding verifies names, signatures and entry hashes **before** any wipe, so a corrupt or
  foreign fixture bundle cannot delete a real app.
* Apple resources (`clients/apple/project.yml`): `configs.Release` keeps
  `EXCLUDED_SOURCE_FILE_NAMES: "$(inherited) fixture-app-a.* fixture-app-b.* fixture-crash.* */Fixtures/launcher/*"`
  (now with `$(inherited)`), and — because that mechanism alone is what `RR8-003` rejected as unverified — a
  `postBuildScripts` step deletes the three fixture resources from `$(UNLOCALIZED_RESOURCES_FOLDER_PATH)` whenever
  `CONFIGURATION != Debug`. Belt and braces: the exclusion is declared *and* enforced after the build.
* Android (`clients/android/app/src/debug/`): `OutboxKillWriterActivity.kt` and its manifest declaration live in the
  debug source set, so `assembleRelease` cannot contain them at all.
* CI (`.github/workflows/apple-simulator.yml`, 3d9f074): a step builds **both** Release apps
  (`SmushPhone`, `SmushWatch`, `CODE_SIGNING_ALLOWED=NO`) and fails if the bundles contain any `fixture-*` resource or
  if either Mach-O contains the string `-SmushFixtureApps` / `-SmushOutboxProbe` (checked with `strings` and `grep -a`).
Consequences: launcher and kill/replay evidence runs only against Debug builds, which is what those tests exist for;
a Release binary has no test-only entry point, and that claim is machine-checked instead of editorial. The guard is
written per flag and per fixture name, so a new test hook must be added in three places (source gate, strip list, CI
assertion) — visible friction, deliberate. Release archives for devices remain owner-run (ADR-0011): CI proves the
simulator Release configuration, not a signed archive. Swift/Xcode parts were not compiled locally.
Evidence: commits 52f7bef (DEBUG gating + verify-before-wipe), a0946c0 (`-SmushOutboxProbe` kill test),
3d9f074 (Release strip script + Release build/verify step), bec1c72 (debug-source-set kill writer, `am force-stop`
phase pair in `clients/android/scripts/ci-emulator-test.sh`), 4c390aa (`RR7-001` recorded as partially fixed pending
Release verification). Code/tests: `LaunchOptionsTests.swift`
(`testFixtureAppsFlagIsParsedInDebugAndEmptyInRelease`, `testOutboxProbeFlagIsParsedInDebugAndEmptyInRelease`,
`testTestOnlyFlagWithoutValueIsIgnored`, `testReleaseSafeModeAndDemoFlagsAreUnaffected`),
`clients/android/app/src/debug/kotlin/com/smush/app/OutboxKillWriterActivity.kt`,
`clients/android/app/src/debug/AndroidManifest.xml`.

## ADR-0021 Config restore cannot know about revocations whose records are gone: accepted limitation, operator mitigation
Status: Superseded by ADR-0024. Context: `RR5-002` (High, `docs/reviews/rereview-5.md`) — a config restore re-inserted
exported grants with their expiry column dropped, which turned time-limited authorisations into permanent ones. 611aa8b
fixed that: exports carry each grant's `expiresAt` and omit already-expired grants, restore skips grants that expired
between export and restore, treats a *missing* `expiresAt` (a v1 export predating the field) as "no expiry information"
and refuses to re-grant it, keeps the original expiry for the rest, and never overwrites an existing row — so a
revocation that still exists as a row is preserved (G-03: restore never restores revocation state).
`rereview-6.md` / `rereview-7.md` keep the item at *partially fixed* for one residual case, and it is a real one: a
grant that was live at export time, revoked afterwards, and whose revocation record no longer exists (pruned, deleted
with the grant row, or simply never exported) is inserted again by the restore and lives until its original expiry — or
indefinitely if it was a permanent grant. The export carries no post-export revocation evidence and `configrestore.go`
can only compare the row id it is about to insert. There is no scheme by which a restore of an *older* snapshot can
invent a revocation it was never told about.
Decision: accept the residual as a documented limitation rather than keep `RR5-002` open as if a code fix were
available. Config restore remains a convenience for re-populating a fresh or rebuilt server, **not** an authorisation
boundary, and the mitigation is an operator step rather than code: treat every config restore as potentially
re-granting, and after a restore read each app's grant list and permission matrix
(`GET /apps/{id}/permissions` → `{grants, matrix}`, `internal/permissions/routes.go`) and revoke anything that must stay
revoked (`POST /admin/grants/{id}/revoke`) before letting devices sync — the same "verify with the inventory route, then
act" shape as the key-retirement sequence in `docs/OPERATIONS.md`. Keep the existing refusals in place so the
resurrectable set stays as small as possible: expired grants, grants with no expiry information and any grant whose row
still exists are all skipped. The design question (append-only revocation evidence carried by the export, or an
explicit "restore grants only if not revoked since" tombstone table) is deferred to
`docs/research/rr5-002-revocations.md` as a follow-up; no conclusion is assumed here.
Consequences: `AC-16`'s "audit/revocations not rolled back" holds for every revocation that still exists and fails only
for revocations whose records are gone; a restore onto a server with a pruned grant history can re-authorise a
capability until the operator checks or the expiry lapses, so restores belong in the operator workflow, not in
unattended automation. Follow-ups: add the post-restore grant check to `docs/OPERATIONS.md` (that file has no
config-restore section yet, so this ADR is currently the only written record of the check), and move `RR5-002` in
`docs/STATUS.md` from
"in progress" to an accepted open risk under `AC-16`/`AC-09`/`P-14` on the next status refresh.
Evidence: commit 611aa8b. Code: `internal/snapshots/config.go` (export records expiry, omits expired),
`internal/snapshots/configrestore.go` (`expiryField`, the `!g.ExpiresAt.present` and expired skips, existing-row win),
`internal/snapshots/restore.go`. Tests: `internal/snapshots/config_expiry_test.go`
(`TestConfigExportRecordsExpiryAndOmitsExpired`, `TestConfigRestoreKeepsGrantExpiry`,
`TestConfigRestoreSkipsGrantExpiredAfterExport`, `TestConfigRestoreRefusesGrantWithoutExpiryInformation`,
`TestConfigRestoreKeepsPostExportRevocation`), plus `TestConfigRestoreRoundTripAndRevokedGrants` (1c6681a) and
`internal/snapshots/restore_planning_guard_test.go` (`TestRestoreAbortsWhenDataChangedBetweenPlanningAndBackup`) for
the sibling `RR5-003`. Review trail: `docs/reviews/rereview-5.md` §RR5-002, `rereview-6.md`, `rereview-7.md`,
`status-gap-audit-2.md`.

## ADR-0022 CI workflow policy is enforced by a lint in verify.sh, not by review
Status: accepted (2026-12-04). Context: P-18 says the project does not publish packages, images, source, apps or
release artefacts externally without separate authorisation, and CI must hold no signing or publishing secrets
(ADR-0011). Until now that was a human review convention: a future PR could add `permissions: contents: write` or a
release action to any workflow and nothing would notice.
Decision: `scripts/check-workflows.mjs` (fee9d50) lints every `.github/workflows/*.yml` on five rules — (1) every
`uses:` is pinned to a full 40-hex commit SHA, with local `./` actions and digest-pinned `docker://` images accepted,
job-level reusable-workflow calls included, and a 39/41-hex ref rejected; (2) a top-level `permissions:` block exists
and nothing grants `write` unless the exact `<workflow-file>:<job>:<permission>` triple is in `WRITE_ALLOWLIST`, which
is **empty by design** — all current workflows are `contents: read`; (3) no `run:` body contains a publish/push
command, matched over the whole body including comments; (4) no `uses:` names a known publishing action
(`softprops/action-gh-release`, `docker/build-push-action`, `pypa/gh-action-pypi-publish`, …) even when pinned;
(5) the only secret referenced is `secrets.GITHUB_TOKEN` (`SECRET_ALLOWLIST`). It is wired into
`scripts/verify.sh:126` as `step workflows`, running its own unit tests first, so `make verify` and `linux-core.yml` fail on
a violation.
Consequences: publishing capability has to be argued for in the allowlist with a comment naming the reason, which is
where a future authorisation decision becomes visible in review; the checker carries its own minimal YAML-subset
parser (no dependency added) and **fails closed** — anything outside the supported subset is reported as a finding,
never skipped — so an exotic construct pushes the author toward plain block YAML rather than a lint bypass. The lint
is a strong nudge, not a sandbox: it runs only where `make verify` runs, so a workflow that never passes verify can
still merge only if an admin overrides the required check. The pin audit in `docs/research/actions-pins.md`
(5002201) confirms every pinned SHA resolves to its tag and is the upstream latest release.
Evidence: commit fee9d50. Code/tests: `scripts/check-workflows.mjs`, `scripts/check-workflows.test.mjs`
(`rule 1: uses: must be pinned to a 40-hex SHA`, `rule 2: write permission is rejected unless allowlisted`,
`rule 3: publish/push commands in run: are rejected`, `rule 4: known publishing actions are rejected even when pinned`,
`rule 5: only secrets.GITHUB_TOKEN may be referenced`, `unparseable YAML is reported instead of throwing`,
`a mutated copy of a real workflow is rejected (red check)`, `the repo's real workflows pass the lint`),
`scripts/verify.sh`. Related: 5002201 (`actions pin audit refresh`).

## ADR-0023 Native outbox evidence runs against a real in-process Go server (scripts/testserver), not mocks only
Status: accepted (2026-12-04). Context: NATIVE-011/NATIVE-013 and AC-11 require proof that a stored outbox item survives
a lost response and a process kill, replays with the same `Idempotency-Key`, and produces exactly one upstream job.
ADR-0016 pins the *request shape* with golden fixtures, and the Apple/Android suites drove a mock HTTP server for the
*rest*, so nothing on a device host exercised the real routes, DPoP verification, grant checks, idempotency
reservation and job store that production uses — a mock can accept a request the real server would have rejected.
Decision: one small binary, `scripts/testserver`, hosts the real wired `internal/api` server in-process on a loopback
`httptest` listener with a temp data dir, then writes a JSON descriptor (base URL, pairing code, app id/uuid, admin
token, leaf certificate) to `-out`. CI builds it, starts it, waits for the descriptor, and exports
`SMUSH_TESTSERVER_DESCRIPTOR` to the test runner (`TEST_RUNNER_SMUSH_TESTSERVER_DESCRIPTOR` for Xcode). Android's
`RealServerReplayTest.kt` runs in the `android.yml` build job (`:core:test` with the server up) and Apple's
`RealServerReplayTests.swift` runs in the iOS `SmushCoreTests` step; both pair, enqueue, lose the response, reopen the
outbox from disk, deliver twice, and assert exactly one job on the server. The testserver manifest target list was
extended to `ios` (bccfb96) so the same fixture works on both hosts. Process-death evidence builds on it: Android runs
a write phase, a host-side `adb shell am force-stop com.smush.app` between instrumented runs, then a verify phase that
cold-restarts and checks `ApplicationExitInfo` (`OutboxProcessDeathTest.kt`), and separately SIGKILLs the debug-only
`:outboxkill` helper mid-send before asserting the idempotent re-send (`OutboxInFlightKillTest.kt`), orchestrated by
`clients/android/scripts/ci-emulator-test.sh` (bec1c72).
Consequences: replay and idempotency are proven against production route semantics on both device hosts, so a change
to `POST /apps/{id}/jobs` or the DPoP middleware that breaks a device shows up in native CI rather than in the field;
the cost is that native jobs now need a Go toolchain and the descriptor plumbing (both workflows already build Go
code), the Apple watchOS step still skips the class because that step passes no testserver descriptor (it runs on iOS),
and the server is per-job, loopback-only and torn down in an `if: always()` step. Mock-based tests stay for fast,
offline unit coverage; ADR-0016's fixtures remain the shape contract. Emulator/simulator results are CI-only claims:
bec1c72 was compiled but not run on an emulator locally, and the Apple Swift was not compiled locally.
Evidence: commits 8246bd7 (Android replay + testserver), bccfb96 (Apple replay, ios manifest target),
a0946c0 (Apple process kill via `-SmushOutboxProbe`), bec1c72 (Android in-flight SIGKILL + force-stop phase pair).
Code/tests: `scripts/testserver/{main.go,main_test.go}`, `.github/workflows/android.yml:26-38`,
`.github/workflows/apple-simulator.yml` (start/stop replay server steps, `:259` watchOS skip),
`clients/android/core/src/test/kotlin/com/smush/core/RealServerReplayTest.kt`
(`persistedOutboxReplaysAgainstRealServer`),
`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/RealServerReplayTests.swift`
(`testPersistedOutboxReplaysAgainstRealServer`),
`clients/android/app/src/androidTest/kotlin/com/smush/app/{OutboxProcessDeathTest.kt,OutboxInFlightKillTest.kt}`
(`writeThenVerifyAfterForceStop`, `replaysSendingRowAfterProcessKill`).

## ADR-0024 Permanent grant revocation evidence for config restores
Status: accepted. Supersedes ADR-0021. Config restore uses permanent grant-id tombstones kept in the control database, outside configuration and data exports. Revocation writes the grant update and tombstone in one transaction. Restore consults this evidence in both the plan and apply transaction; when tracking was absent at snapshot creation or its marker is missing, it skips the grant and requires a fresh grant. The pre-existing expiry and live-row checks remain in force. Configuration snapshots older than the configured maximum age (30 days by default) are refused unless the operator explicitly sets `allowOld`. Operators should inspect skipped grant reasons before devices sync.

The marker is the server-side migration timestamp; neither it nor tombstones are restored from an export. This cannot prove safety after a control database rollback or loss of evidence combined with misleading snapshot metadata. Config exports remain unauthenticated, and restoring them onto a rebuilt server requires re-granting when evidence is unavailable.

## ADR-0025 CI ad-hoc signs simulator test builds (no identity, no secrets)
Status: accepted (2026-12-04). Amends ADR-0011 ("CI never signs"); the ban on identities, secrets and publishing stands.
Context: simulator builds made with `CODE_SIGNING_ALLOWED=NO` have no entitlements at all, and the simulator's
`securityd` authorises keychain access from the `application-identifier` / `keychain-access-groups` entitlements
embedded in a *signed* binary. So `DeviceKey.loadOrCreate` got OSStatus **-34018 (errSecMissingEntitlement)** from
`SecItemAdd` on the hosted simulators, the launcher showed the "Identity Key Error" banner, and the UI tests could not
seed fixture apps — the A-01 device identity key was simply untestable on iOS/watchOS simulators
(`docs/research/sim-keychain.md`).
Decision: ad-hoc sign the simulator *test* invocations only. The three host-app test steps in
`.github/workflows/apple-simulator.yml` — iOS `SmushCoreTests` hosted in `SmushPhone` (`:238`), `SmushWatchUITests`
(`:310`), `SmushPhoneUITests` (`:330`) — pass
`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`. Identity `-` is the
"Sign to Run Locally" pseudo-identity: no certificate, no private key, no provisioning profile, no Apple account, no
team, no Actions secret (`DEVELOPMENT_TEAM=""` just suppresses team lookup). Everything else stays unsigned: the watchOS
`SmushCore` SwiftPM package test step keeps `CODE_SIGNING_ALLOWED=NO` because a package test has no host app and its
SwiftPM resource bundle cannot be ad-hoc signed (CI run 47269650407, `e5550f4`); the Release compile check keeps
`CODE_SIGNING_ALLOWED=NO` (`:343`, `:350`) since it never runs the app; and `clients/apple/project.yml:11-14` keeps the
`NO`/empty-identity base settings, so local `make test-apple` and owner Xcode builds are unchanged — the override is
CLI-only and lives in the workflow. The alternative considered and rejected was a DEBUG-only in-memory keychain fallback
behind a launch argument: it would have skipped the real A-01 path, made the recorded `storageKind` untrue, lost the key
across XCUITest relaunches, and left an escape hatch in shipping code for the key that anchors DPoP
(`docs/research/sim-keychain.md` §3).
Consequences: the keychain-backed identity path is now genuinely exercised on both simulator platforms, and A-01/AC-01
simulator evidence means what it says. An ad-hoc signature carries no identity, so these artifacts still cannot install
or run on a device — ADR-0011's real protection (no signing secrets in CI, device evidence stays owner-run) is
untouched, and P-18 publishing is unchanged; `scripts/check-workflows.mjs` still allows only `secrets.GITHUB_TOKEN`, so
no new secret path is needed. Costs: `docs/RELEASE-CHECKLIST.md` could no longer say CI tests with
`CODE_SIGNING_ALLOWED=NO` flatly (amended at §CI gates and §1); reverting the test steps to unsigned would silently
re-break the keychain rather than fail loudly, so the flag pair is documented in `docs/TEST-MATRIX.md`; and because
keychain items are scoped to the signing identity, a local Mac that previously ran unsigned builds needs one
`xcrun simctl uninstall <device> dev.smush.local.{phone,watch}` before the ad-hoc-signed app can read its key (CI
runners are ephemeral, so it never applies there).
Evidence: commits `b5fefc1` (ad-hoc-sign the simulator test invocations, Release compile check stays unsigned, plus
`docs/research/sim-keychain.md`), `e410a0e` (per-test time allowances on the same steps), `e5550f4` (watchOS SwiftPM step
back to unsigned), `30ec203` (watch core retries). Code: `.github/workflows/apple-simulator.yml:238,310,330` vs
`:267,343,350`, `clients/apple/project.yml:11-14`, `docs/TEST-MATRIX.md:52,54` (host-app test commands; the `:53`
watchOS package row still lists the pre-`e5550f4` ad-hoc flags and is stale), `docs/research/sim-keychain.md`
(Apple errSecMissingEntitlement / `seccodesignatureflags.adhoc`, Xcode 8.1 release notes,
independent CI A/B reproductions). CI state at record time: the newest green `apple-simulator.yml` run is still
`47238288700` (`8e86e31`) and runs at or after `b5fefc1` were in progress — this ADR is a configuration decision, **not**
a green-CI or device claim (see `docs/STATUS.md`).
