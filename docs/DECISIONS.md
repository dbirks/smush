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
Update (2026-12-04): read the title as one engine *family* everywhere, with **v0.18.0 as the native pin only** — the browser
WASM surface is pinned at 0.12.1 and the server's embedded `qjs.wasm` at 0.10.1 (`fixtures/engine-versions.json`). That drift
is accepted, recorded and pin-guarded by ADR-0019; this ADR's "one set of semantics" holds only where the versions agree.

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
Update (2026-12-04): the first amendment below supersedes the trusted-root list in the Decision paragraph — the
`node_modules/@smush/<name>` `{sdk, ui, react, runtime, protocol}` set is not current policy; the first-party name set lives in
the packer (`tooling/src/pack.ts:13-21`, which packs `server` and `testing` too) and containment trust is name/version-driven
via the kit manifest.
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

*Amended 2026-12-05 (rereview-47 §B2, rereview-48 §3, RR48-002).* The **actionable** scrub is complete after `ea7237a` +
`d568d12`: the broker serves **identity-only** responses (it pins `Accept-Encoding: identity` and strips any caller-supplied
`Accept-Encoding`) and **refuses encoded responses** — any non-`identity` `Content-Encoding` token or any `Transfer-Encoding`
other than Go's `chunked` framing — before reading a byte, with a fixed-message `UNAVAILABLE`, so the scrub now sees every byte a
guest can receive and no caller-reachable negotiation can put unscrubbed bytes in front of guest JS (`internal/connections/broker.go`,
`TestBrokerForcesIdentityAcceptEncoding`, `TestBrokerRefusesGzippedUpstreamBody`, `TestRefusesEncodingUnit`); [rereview-48](reviews/rereview-48.md)
§1 audited every remaining return path in `Broker.Do` and found none. **M7-002 is therefore closed as High.** The accepted residual
under this ADR is now only *deliberate* transformation of the secret by an administrator-approved upstream (hashing, splitting, custom
re-encoding), plus a spec-violating upstream that sends compressed bytes without declaring them (RR48-001, Info): independently
graded **Medium** by two reviewers — rereview-47 §B2 and rereview-48 §3 — because the administrator chooses the origin and the secret
binding, so it is not attacker-triggerable without first winning an admin registration decision, and the approved upstream already
holds the secret; the blast radius (a vault credential reaching guest JS) keeps it out of Low. **Scope extension per RR48-002:** the
same accepted trust boundary covers provider adapters that inject a vault credential into an administrator-configured provider
endpoint (`internal/providers/service.go`, which returns upstream body content with no response scrub — see the *Voice transcription*
row at `docs/THREAT-MODEL.md:39`), because chat/transcript content from such a provider is arbitrary upstream text by design and the
administrator configured that endpoint; an echoed credential is the same accepted reflection class, and the next audit should not
re-open it as a new finding.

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
`(safe_to_retry = 1 OR ((generation IS NULL OR generation = 0) AND type IN (<registered safe kinds>)))` (amended 2026-12-04:
`internal/jobs/claim.go:107` — a `RegisterKind` safe kind replays only *server-internal* rows, never an app-pinned one; the
looser wording here is also still in `docs/ARCHITECTURE.md` §12); an expired lease on an unsafe kind settles `unknown_outcome`.
`jobs.Runner.Fallback` runs any claimed kind with no registered handler through `backend.Manager.RunJob` → the driver's
`InvokeJob`; `wasm.Driver.InvokeJob` calls `__smushBackend.jobs[type](input, ctx)`. `@smush/server` exports
`JobContext`/`JobHandler`/`defineJobs`. Rejected alternatives: one global `RegisterKind` per app kind (kinds are per app
*and* per generation; a process-global registry cannot see that), and replaying every expired lease (AC-11 forbids a second
attempt of a kind that is not idempotent).
Consequences: a deploy cannot silently change job semantics for an in-flight outbox item (the replay short-circuits before
validation); server-internal kinds keep `RegisterKind`; `RouteDeps.Resolve` is nil only in unit tests, `internal/api/wire.go`
always sets it. Idea Inbox's deterministic `research` kind (`safe_to_retry = true`) is the reference app. Review 4 (db03750)
listed J-01-002: the submit route does not require the `jobs.submit` grant. Update (2026-12-04): J-01-002 is closed — the
submit route authorizes `jobs.submit` (`internal/jobs/routes.go:83`), recorded Fixed in `docs/reviews/rereview-5.md` in
`276a0cb`.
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
(`CertificateSPKI` and `APIClient.defaultPlatformTrustEvaluator` in
`clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift`; amended 2026-12-04 — the closure parameter is
`platformTrustEvaluator`, and the `ServerTrustEvaluator` symbol named here originally does not exist); Android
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
`ApiClient.replay` produces that request (structurally: method, path, query and headers by name/value, body as parsed JSON —
amended 2026-12-04, the earlier "byte-for-byte" overstated it, see the comparison rule below); the Apple test asserts the same
from a copy inside the test bundle,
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
upstream releases between the pins and the behaviour changes that actually matter to us; amended 2026-12-04 — the list in
`docs/ENGINE-VERSIONS.md` §"What differs between 0.10.1 and 0.18.0 that matters to Smush" is **six** behaviour/containment
bullets (interrupt-handler signature, 0.16.2 array interrupt checks, uncatchable OOM, memory-limit accounting, the 0.16.0
`Error.stack` accessor, and the bytecode/wire format), not four; cite that list rather than a count here), and make the drift
loud rather than silent with `scripts/check-engine-versions.mjs`: it reads every version back from its own source of
truth — the native `tag=` pin, the server's `enginePinnedVersion` Go const, and the **preview version extracted out of
the shipped `emscripten-module.wasm` bytes** (the engine's own NUL-delimited rodata string, not the npm version, so a
distributor that swaps the vendored engine without bumping its package version still trips the check) — and fails when
any pin moves without the fixture and this ADR moving with it. The script holds no version literals and cross-reads
`go.mod` and `packages/preview/package.json` against their lockfiles, so a pin and its lock cannot drift apart. Wired
into `scripts/verify.sh` as `step engine-versions`.
Consequences: guest semantics are *not* identical across surfaces today, and three of those six divergences are named here as
accepted rather than fixed — the 0.18.0 interrupt-handler signature (our `engines/quickjs/shim/smush_engine.c` cannot compile
against an older engine), 0.16.2's interrupt checks inside `Array.prototype` methods (an array-heavy guest on 0.12.1 /
0.10.1 can overrun its deadline because the engine never calls back), and 0.18.0's uncatchable OOM (`SMUSH_ERR_OOM`
vs. a guest-catchable `InternalError`). Cross-runtime equivalence is therefore asserted behaviourally by the shared
AC-30 conformance fixtures (`docs/CONFORMANCE.md`, ADR-0016's approach) rather than assumed from a shared version
string. Every bump is a deliberate act caught in `make verify`; the drift closes itself when
`@jitl/quickjs-ng-wasmfile-release-sync` and `fastschema/qjs` catch up, which
`docs/research/qjs-wasm-upgrade.md` tracks.
Evidence: commit 4fe31a3. Code/docs: `scripts/check-engine-versions.mjs`, `fixtures/engine-versions.json`,
`docs/ENGINE-VERSIONS.md`, `engines/quickjs/VERSION`, `internal/backend/wasm/engine.go` (`enginePinnedVersion`,
`enginePinnedSHA256`), `packages/preview/package.json`, `scripts/verify.sh:137` (refreshed 2026-12-04 from `:127`). Tests:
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
Update (2026-12-04): both follow-ups named above are delivered, not open. `docs/OPERATIONS.md:107` now carries
"## Configuration restore and skipped grants" — including the age limit (`:136`), how to read skipped grants (`:156`) and the
post-restore re-grant instruction (`:177`) — so this ADR is no longer the only written record of the check; and `RR5-002` is
recorded **closed** in the `docs/STATUS.md` header (`RR5-002 closed in 62b2714` bullet; delivered by `62b2714`, the tombstone
mechanism of ADR-0024). The body above is kept as the historical acceptance of the limitation.

## ADR-0022 CI workflow policy is enforced by a lint in verify.sh, not by review
Status: accepted (2026-12-04). Context: P-18 says the project does not publish packages, images, source, apps or
release artefacts externally without separate authorisation, and CI must hold no signing or publishing secrets
(ADR-0011). Until now that was a human review convention: a future PR could add `permissions: contents: write` or a
release action to any workflow and nothing would notice.
Decision: `scripts/check-workflows.mjs` (fee9d50) lints every `.github/workflows/*.yml` on eleven rules (amended 2026-12-04:
originally five; rules 6-11 were added for the WF-05 gaps in `docs/research/workflow-perms-2026-12-04.md`) — (1) every
`uses:` is pinned to a full 40-hex commit SHA, with local `./` actions and digest-pinned `docker://` images accepted,
job-level reusable-workflow calls included, and a 39/41-hex ref rejected; (2) a top-level `permissions:` block exists
and nothing grants `write` unless the exact `<workflow-file>:<job>:<permission>` triple is in `WRITE_ALLOWLIST`, which
is **empty by design** — all current workflows are `contents: read`; (3) no `run:` body contains a publish/push
command, matched over the whole body including comments; (4) no `uses:` names a known publishing action
(`softprops/action-gh-release`, `docker/build-push-action`, `pypa/gh-action-pypi-publish`, …) even when pinned;
(5) the only secret referenced is `secrets.GITHUB_TOKEN` (`SECRET_ALLOWLIST`); (6) a top-level `concurrency:` block sets
`group` and an explicit `cancel-in-progress`; (7) every `actions/checkout` step sets `persist-credentials: false`; (8) no
`pull_request_target`/`workflow_run`/`issue_comment` trigger; (9) no `${{ }}` expression interpolated inside a `run:` body;
(10) a job-level `permissions:` block may narrow but never widen a scope the top-level block does not list; (11) every job
declaring `steps:` sets a positive `timeout-minutes` (policy list: `scripts/check-workflows.mjs:10-23`; rule tests:
`scripts/check-workflows.test.mjs:246,266,284,299,306,321`). It is wired into
`scripts/verify.sh:136` (refreshed 2026-12-04 from `:126`) as `step workflows`, running its own unit tests first, so
`make verify` and `linux-core.yml` fail on a violation.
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
Code/tests: `scripts/testserver/{main.go,main_test.go,child.go}`, `.github/workflows/android.yml:41-61`,
`.github/workflows/apple-simulator.yml` (start/stop replay server steps, `:284-291` watchOS skip list),
`clients/android/core/src/test/kotlin/com/smush/core/RealServerReplayTest.kt`
(`persistedOutboxReplaysAgainstRealServer`),
`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/RealServerReplayTests.swift`
(`testPersistedOutboxReplaysAgainstRealServer`),
`clients/android/app/src/androidTest/kotlin/com/smush/app/{OutboxProcessDeathTest.kt,OutboxInFlightKillTest.kt}`
(`writeThenVerifyAfterForceStop`, `replaysSendingRowAfterProcessKill`).
Update (2026-12-04): "in-process on a loopback `httptest` listener" no longer describes the mechanism. `scripts/testserver` is
now a **supervisor/child** pair: the supervisor owns the fixture dir, the stable TLS listener with the test hooks and the mock
upstream, and re-executes itself as `-child` so the real wired `internal/api` server runs in a **separate OS process** on a
loopback `net.Listen("tcp", "127.0.0.1:0")` + TLS listener (`scripts/testserver/main.go:186-217,285-300`,
`scripts/testserver/child.go:152-170`), with `Pdeathsig=SIGKILL` armed on Linux so a dead supervisor takes the child with it
(`scripts/testserver/child_linux.go:8-18`). `POST /__testserver/restart` really SIGTERMs/SIGKILLs the child and starts a fresh
one on the same address, which is what RR16-001 needed; the descriptor gained `childPid`. Added by `fd46fcb` (RR16-001) and
`455d80d` (RR17-001/002). The only remaining `httptest.Server` in the binary is the mock **upstream** (`main.go:472`). Read the
decision above as "a real Go server on a loopback listener, in a supervised child process"; the line references in Evidence
were refreshed in the same pass.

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
Decision: ad-hoc sign the simulator *test* invocations only. The host-app test steps in
`.github/workflows/apple-simulator.yml` — iOS `SmushCoreTests` hosted in `SmushPhone` (`:265`), the Phone half of
"Verify outbox recovery after process kill" (`:313`, the fourth signed invocation; added 2026-12-04, this text originally
counted three), `SmushWatchUITests` (`:403`), `SmushPhoneUITests` (`:423`) — pass
`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`. Identity `-` is the
"Sign to Run Locally" pseudo-identity: no certificate, no private key, no provisioning profile, no Apple account, no
team, no Actions secret (`DEVELOPMENT_TEAM=""` just suppresses team lookup). Everything else stays unsigned: the watchOS
`SmushCore` SwiftPM package test step keeps `CODE_SIGNING_ALLOWED=NO` (`:294`) because a package test has no host app and its
SwiftPM resource bundle cannot be ad-hoc signed (CI run 47269650407, `e5550f4`); the Release compile check keeps
`CODE_SIGNING_ALLOWED=NO` (`:436`, `:443`) since it never runs the app; and `clients/apple/project.yml:11-14` keeps the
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
back to unsigned), `30ec203` (watch core retries). Code: `.github/workflows/apple-simulator.yml:265,313,403,423` vs
`:294,436,443` (all line refs refreshed 2026-12-04; cite the step names, which are stable), `clients/apple/project.yml:11-14`,
`docs/TEST-MATRIX.md` host-app test commands — the iOS `SmushCoreTests` and Watch/Phone UI rows, currently `:126,128`; that
file's line numbers move often, so cite the rows. Its watchOS package row (currently `:127`) now carries
`CODE_SIGNING_ALLOWED=NO`, so the staleness originally flagged here against the pre-`e5550f4` row is fixed.
`docs/research/sim-keychain.md`
(Apple errSecMissingEntitlement / `seccodesignatureflags.adhoc`, Xcode 8.1 release notes,
independent CI A/B reproductions). CI state at record time: the newest green `apple-simulator.yml` run is still
`47238288700` (`8e86e31`) and runs at or after `b5fefc1` were in progress — this ADR is a configuration decision, **not**
a green-CI or device claim (see `docs/STATUS.md`).

## ADR-0026 Advertised target matrix is enforced against host dispatch
Status: accepted (2026-12-04). Context: SDK-07 (`SMUSH_IMPLEMENTATION_SPEC.md:401`) requires the build to fail when
"generated docs/types differ from canonical schemas **or advertised target matrix contradicts test results**". The
`targets` array on each registry row was an unchecked claim: `docs/research/host-coverage.md` (report-only audit) counted
53 methods, every one of them declaring `watchos, ios, android, preview`, while the two mobile brokers actually
dispatched 29 — the other 24 sat in the `default:` branch answering `UNAVAILABLE`, and the only native "coverage" of them
was the deny/unavailable loop in `testRegistryGrantParity` / `CapabilityDenialTest.kt`. Apps read those rows through
`capabilities.describe` and the generated SDK matrix, so an advertised-but-absent method showed up as a field failure
instead of a build failure.
Decision: `scripts/check-target-matrix.mjs` (7f2703c) runs as verify step `target-matrix` (`scripts/verify.sh:143`, which
runs its own unit tests first) and compares three sources of truth: every `"id"`/`"targets"` pair in
`protocol/capabilities/*.json` (excluding `catalog.json` and the gap file; a duplicate id or missing `targets` aborts),
Apple's outer `case` labels under `switch request.method` in
`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift` (nested switches and the metadata table are
excluded; one set serves both `watchos` and `ios`), Android's `private val SUPPORTED` in
`clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt`, and preview's registered providers
(`packages/preview/src/providers/index.ts`, covering literal `id:`, `method("…")` and the `makeLogMethod` family, plus
`host.ts` method dispatches). A claimed target with no host dispatch fails **unless** `protocol/target-gaps.json` records
that method+target with a non-blank reason; by convention the reason names the owning task in parentheses
(`"ai.models": {"android": "Admin-only route; no device API (native-ai-models)"}`). Three further failures close the loop:
a gap whose host has since implemented the method fails (`remove the stale gap entry`), a gap naming a target the registry
does not claim fails, and a gap with an empty reason fails. Implemented-but-not-claimed and
implemented-but-absent-from-the-registry are warnings, so a host may land ahead of the registry. Every extractor throws
rather than returning an empty set, so the
gate fails closed. The gap file lives at `protocol/target-gaps.json`, deliberately outside `protocol/capabilities/`, so
SDK generation and the registry invariants ignore it.
Consequences: registry `targets` became a claim under CI, so widening one is a cross-host statement and every host must
dispatch or explain; the accepted-gap list is auditable and shrinking — 23 gap cells right after the Android server bridge
landed (`8ff31f0`) against **one method / three cells at record time** (`ai.models` on `watchos`, `ios` and `android`; the
last six preview gaps closed in `a5d86ae`) — and closing a gap belongs in the implementing PR because a stale entry fails
the build; the check is **source-level only**, as `protocol/capabilities/README.md` §Target matrix states in words — it proves the
dispatch table names the method, not that the behaviour conforms, so conformance cases and per-host suites remain the
behavioural evidence and this removes only the silent over-claim; because the extractors are textual, reformatting the
Apple dispatch indentation or renaming Android's `SUPPORTED` breaks extraction loudly (4 node:test cases pin both shapes
and the negative paths) instead of quietly passing; the admin console used to print ✓ for every claimed target with the
gaps invisible (`docs/reviews/node-free-check-2026-12-04/README.md`), which is why `web/src/pages/Sdk.tsx` now bundles the
gap file and renders the reason next to the missing ✓ (20cbcae, with `web/src/pages/Sdk.test.tsx`); the cost is friction —
a new method means four dispatch tables or a written gap. Alternatives considered and rejected: **narrowing each registry row's `targets` to what a host does today**
(no gap file at all) — `targets` is the portability promise that `capabilities.describe`, the generated docs and the SDK
types render, and trimming it to current mobile coverage would erase claims for methods one dispatch line away
(`ui.*`, `navigation.*`) while leaving the same code paths untested; **per-host registries** — the same rows are also the
grant matrix and the `capabilities.describe` payload that server and hosts must agree on byte-for-byte
(`internal/permissions`, `CapabilityRegistryParityTest`, `CapabilityContractTest`), so a per-host table forks the
contract instead of enforcing it.
Evidence: commit 7f2703c (checker + unit tests + verify step + gap file, moved out of `protocol/capabilities/` so SDK
generation ignores it). Code/tests: `scripts/check-target-matrix.mjs` (`extractApple`, `extractAndroid`,
`extractPreview`, `compare`), `scripts/check-target-matrix.test.mjs` (4 cases, incl.
`comparison rejects missing, stale and invalid gaps and warns on unclaimed support`), `scripts/verify.sh:143`,
`protocol/target-gaps.json`, `protocol/capabilities/README.md` §Target matrix, `web/src/pages/Sdk.tsx` (+
`web/src/pages/Sdk.test.tsx`, 20cbcae). Gate output at record time: `watchos 52 implemented / 1 gap, ios 52 / 1,
android 52 / 1, preview 53 / 0`, `target-matrix: OK`. Related:
ADR-0016 and ADR-0023 (what the outbox rows actually promise), ADR-0027 and ADR-0028 (the two host paths this gate now
holds to account).

## ADR-0027 Native hosts call server-located capabilities directly when online; the outbox remains the offline/durable path
Status: accepted (2026-12-04). Context: nine registry methods declare `location: "server"` (`ai.chat`, `ai.models`,
`backend.request`, `connections.request`, `jobs.submit`/`get`/`list`/`cancel`, `voice.transcribe`). On the device hosts
they were reachable only as **outbox payloads**: the four enqueueable operations (`jobs.submit`, `connections.request`,
`ai.chat`, `backend.request`) were turned into replay requests by `Outbox.buildRequestSpec` / `ApiClient.replay` and
delivered by `SyncService` / `ApiClient` — durable queue as the only transport (`docs/research/host-coverage.md` marks them
`P`, transport tested and handler server-side), while `jobs.get`, `jobs.list`, `jobs.cancel` and `connections.list` had no
native path at all and answered `UNAVAILABLE` (`docs/sdk/devices.md` said so in words until `7da0766` refreshed it). An
app on Wi-Fi paid a durable write to read a job state back.
Decision: dispatch server-located methods through an injected client and keep the outbox as the offline/durable path.
Apple: `clients/apple/Packages/SmushCore/Sources/SmushCore/ServerCapabilityClient.swift` (431db86; multipart
transcription transport 3f48f64, voice wiring 9c40a38) — `ServerCapabilityClient` protocol plus
`DPoPServerCapabilityClient`, injected with `broker.setServerClient(_:)` and built only while paired
(`SyncService.makeServerCapabilityClient`, `HostShellView.configureBrokerServerClient`). Android:
`clients/android/core/src/main/kotlin/com/smush/core/ServerCapabilityClient.kt` (8ff31f0; voice a34b1d5) —
`ServerCapabilityClient` / `ApiServerCapabilityClient` plus `internal object ServerCapabilityProtocol`, whose comment says
out loud that its validation, routing, response shaping and error mapping match Apple's `DPoPServerCapabilityClient`;
injected through `HostBridge` and built by `pairedServerCapabilityClient(context)`, which returns null unless the stored
session says paired (`HostBridge.kt:131-138`; refreshed 2026-12-04 from `:129-136` — cite the symbol, that function's line
number has already moved twice). Both brokers keep the AC-27 order (registry row → grant → `UNAVAILABLE`),
validate arguments before touching the network, resolve the app's server UUID, then call. Routes and headers are the outbox
replay contract (`docs/ARCHITECTURE.md` §Outbox replay contract), not a new dialect: `POST /api/v1/apps/{uuid}/jobs`,
`GET /api/v1/jobs/{id}`, `GET /api/v1/apps/{uuid}/jobs`, `POST /api/v1/jobs/{id}/cancel`,
`GET /api/v1/apps/{uuid}/connections`, `POST /api/v1/apps/{uuid}/connections/{alias}/request`,
`POST /api/v1/providers/{alias}/chat?app={uuid}`, `{GET|POST|PUT|PATCH|DELETE} /api/v1/apps/{uuid}/backend{path}` and
`POST /api/v1/providers/{alias}/transcribe?app={uuid}` (multipart), each with the device DPoP proof and an
`Idempotency-Key` — the caller's key (`jobs.submit` requires it as an argument, `backend.request` takes it from args or the
call), otherwise a generated lowercase UUID for the other mutating calls and never on a GET. Offline is the registry
`offline` field, not an implicit queue: an unreachable server
answers `OFFLINE` (retryable), mapped by Apple's `mapURLError` (`notConnectedToInternet`, `cannotFindHost`,
`cannotConnectToHost`, `dnsLookupFailed`, `dataNotAllowed`, …) and by Android's mapping of
`UnknownHostException` / `ConnectException` / `NoRouteToHostException` / `SocketException`. `capabilities.status` reports
`configured:false` with `reason:"not_configured"` for these methods whenever the client or the app UUID is missing
(`CapabilityBroker.swift:967-1000`, `CapabilityBroker.kt:270-290`).
Consequences: **`ai.models` stays unavailable on devices, recorded rather than hidden** — the server lists providers only
on `GET /admin/providers` (`Auth: httpx.AuthAdmin`, `internal/providers/routes.go:48`), so there is no device-facing
models route for a host to call; `protocol/target-gaps.json` keeps `"Admin-only route; no device API
(native-ai-models)"` for `watchos`, `ios` and `android` and both brokers answer `UNAVAILABLE` after the grant check, so
closing it is a server-route decision, not host work; the same `Idempotency-Key`/body pair is now produced by two
implementations per host (replay builder and direct client), which is safe precisely because the key contract is shared —
a `jobs.submit` enqueued offline keeps its caller key and hits the server's stored-receipt window the same way a direct
submit does, and a key reused with a different body is still `409 CONFLICT` — the cost is a second implementation of the
replay contract, pinned by ADR-0016's fixtures on one side and the route tests on the other; K-01 semantics are untouched
(`jobs.submit` direct answers the server's `queued`, the outbox answers `queued_local`) and `jobs.submit` is now the only
method declaring `offline: "queued"` — `voice.transcribe` claimed `queued` while no host ever queued it (both submitted the
multipart upload immediately and answered `OFFLINE` when disconnected), so RR12-007 in `docs/reviews/rereview-12.md` settled
it as a contract change to `"unavailable"`: durable offline audio upload is out of v1 scope for retention and consent
reasons, a recording captured while offline keeps its local handle, and the app retries transcription once it is back
online; native dispatch moved from 29 to 52 methods on both mobile hosts, and ADR-0026's gate is what makes that claim
stick; the evidence is unit/contract level — `ServerCapabilityMethodTests.swift` (8 cases, iOS-only: the guard wraps the router
and the individual cases at `:43,123,440`, not the whole file — the fake client above them is unguarded; amended 2026-12-04),
`ServerCapabilityMethodsTest.kt` and `ServerCapabilityWiringTest.kt` on Android, and
the Apple commits say "not compiled locally" in their own messages (`431db86`, `9c40a38`) and
`docs/TEST-MATRIX.md` still carries `TBD-run` for both Apple suites, so nothing here is a device or green-CI claim; the
Android numbers are the commit-message local JVM totals (`8ff31f0` reports `:core:test` + `:app:testDebugUnitTest` 243/0),
not an emulator or device result. Alternative considered and rejected: keep the outbox as the only native
server transport and emulate the missing reads with enqueue-then-poll — a read that must be durably acknowledged first is
not a read, and `jobs.get`/`jobs.list`/`jobs.cancel`/`connections.list` would have stayed unusable while online.
Evidence: commits 431db86 (Apple direct dispatch + fake-client and URLProtocol route tests), 3f48f64 and 9c40a38 (Apple
transcription transport and `voice.*`), 8ff31f0 (Android port, 8 gaps closed), a34b1d5 (Android `voice.*`, 3 more closed).
Code/tests: `clients/apple/Packages/SmushCore/{Sources/SmushCore/ServerCapabilityClient.swift,Sources/SmushCore/CapabilityBroker.swift:406-414,1692,Tests/SmushCoreTests/ServerCapabilityMethodTests.swift}`,
`clients/android/core/src/{main/kotlin/com/smush/core/{ServerCapabilityClient.kt,CapabilityBroker.kt},test/kotlin/com/smush/core/ServerCapabilityMethodsTest.kt}`,
`clients/android/app/src/{main/kotlin/com/smush/app/HostBridge.kt,test/kotlin/com/smush/app/ServerCapabilityWiringTest.kt}`,
`docs/ARCHITECTURE.md` §Outbox replay contract, `protocol/target-gaps.json`, `docs/sdk/offline.md`.
Related: ADR-0016 (fixture-pinned replay shape), ADR-0023 (real-server replay evidence), ADR-0026 (target-matrix gate),
ADR-0028 (the other injected host port). `docs/sdk/devices.md` and `docs/research/host-coverage.md` were refreshed to the
post-direct-dispatch state in `7da0766`.

## ADR-0028 Host-UI capabilities run through an injected CapabilityHostUI so the broker stays UI-free
Status: accepted (2026-12-04). Context: `ui.alert`, `ui.toast`, `navigation.*`, `apps.listInstalled`,
`voice.record`/`voice.dictate` and (on Android) the OS consent prompts and notification posting all need a view layer,
and `CapabilityBroker` is deliberately view-free on both hosts — Apple's is an actor in a SwiftPM library whose tests run
in a package bundle, Android's is a class in `:core`, a plain Kotlin JVM module (`clients/android/core/build.gradle.kts`
applies only the `kotlin.jvm` and `serialization` plugins and depends on serialization, okhttp and tink). The device-family
methods had been `UNAVAILABLE` there, which is what ADR-0026 now forbids claiming without dispatching.
Decision: one injected host-UI port per host instead of moving the broker into the view layer (6e3677e).
Apple: `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityHostUI.swift`, a `@MainActor protocol`
(`showToast`, `showAlert(async) -> Int?`, `record`, `dictate`, `navigate`, `openApp`, `listInstalledApps`), held **weakly**
(`CapabilityBroker.swift:92`), injected through `setHostUI`, dispatched by `handleHostUICapability` after the grant check
(`CapabilityBroker.swift:422-430,494-498,1457`), and implemented by `SmushHostController`
(`HostShellView.swift:174`: toast overlay, alert on a once-resumed continuation, per-app route stacks, launcher-backed
`openApp`, verified-release inventory for `apps.listInstalled`). Android:
`clients/android/core/src/main/kotlin/com/smush/core/CapabilityHostUI.kt` (adds `permissionStatus`,
`requestPermission`, `postNotification` and `supportsNavigation`), implemented by
`clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt` (9800ba5, 6a07b41, a34b1d5). An unattached host
answers `UNAVAILABLE` and reports `configured:false`, so a headless or pre-first-frame launch degrades instead of hanging.
Consequences: the broker gained the device-family methods without importing SwiftUI, UIKit or Compose, and the port is now
contract surface — every new host-UI method means a protocol addition on both hosts, exactly-once continuation resume is
a hard requirement (a double-resumed alert continuation crashes Swift, and cancellation must be `CANCELLED`/`null` rather
than a fabricated button index), and per-app navigation stacks live in the controller, so `navigation.pop` and
`navigation.replace` semantics are host state the broker cannot inspect or repair — the v1 wording is the RR12-005
disposition in `docs/reviews/rereview-12.md`: navigation is guest-rendered, the host stack returns the authoritative
`screen`/`depth`/`canPop` and caps at 16 (`HostShellView.swift:1394`, `MAX_NAVIGATION_DEPTH` in
`CapabilityBroker.kt:1103`), back leaves the app, and `openApp` delivers root only. A weak reference means a dismissed
controller cannot resurrect a prompt.
Evidence: commits 6e3677e (Apple port, fake-host tests), 9800ba5 / 6a07b41 / a34b1d5 (Android port, consent, navigation,
voice), 62958c3 / 9c40a38 (Apple `voice.dictate` and `voice.record` through the same port, `voice.transcribe` over the
server client of ADR-0027). Tests:
`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/HostUICapabilityTests.swift` (11 cases at record time, incl.
`testNilHostUIReturnsUnavailableAfterGrantChecks` and `testWeakHostUIReferenceDoesNotRetainHost`) and
`clients/android/core/src/test/kotlin/com/smush/core/CapabilityBrokerHostUITest.kt`. Not compiled locally on Apple; no
device or emulator run is claimed. Related: ADR-0026, ADR-0027.

## ADR-0029 Android delivers scheduled notifications inside a bounded window, not exactly
Status: accepted (2026-12-04). Context: `notifications.request` with a future `at` is scheduled on Android through
`AlarmManager` (`clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt`, RR12-003). It used the inexact
`AlarmManager.set(RTC_WAKEUP, …)`, which Android may defer by up to an hour. The two-phase emulator test of delivery after
process death (`ScheduledNotificationProcessDeathTest`, `clients/android/scripts/ci-scheduled-notification-test.sh`) saw
nothing within 90 s in Android run `47329646670`. With an open-ended delay neither the user nor a test can tell a late
alarm from a lost one. Exact alarms on Android 12+ need the special exact-alarm access (`SCHEDULE_EXACT_ALARM`). That
access is user-granted, denied by default for new installs on Android 13+, and a policy-reviewed permission for store
apps. A notification app does not qualify for `USE_EXACT_ALARM`.
Decision: when `AlarmManager.canScheduleExactAlarms()` is true, schedule with `setExactAndAllowWhileIdle(RTC_WAKEUP, at, …)`;
otherwise use `setWindow(RTC_WAKEUP, at, 10 min, …)`. From Android 12 apps should not pass a window under 10 minutes
(the platform may widen shorter ones), so 10 minutes is the tightest permission-free bound. Smush does not request
exact-alarm access. Contract: on Android a scheduled notification is delivered **no earlier than `at`**, also after the
host process dies. When the device is awake and the app is not battery-restricted, delivery is within 10 minutes after
`at`. In Doze, window alarms wait for the next maintenance window (possibly hours), and App Standby buckets cap alarm
frequency. Exact alarms (`setExactAndAllowWhileIdle`, when access is granted) fire in Doze but are rate-limited. Doze
delivery via `setAndAllowWhileIdle` was considered and rejected for now because it widens the awake bound to up to 1 h
(docs/research/android-alarm-window.md). Delivery after a device reboot is still not re-armed (documented limitation in
`AndroidHostUI.kt`). Apple is unaffected: it uses `UNTimeIntervalNotificationTrigger` only
(`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:354`; amended 2026-12-04 — no calendar trigger is
used anywhere in `clients/apple`, so the `UNCalendarNotificationTrigger` named here never existed in the code).
`docs/sdk/devices.md` states the window. The CI test schedules ~20 s ahead and polls up to 12 minutes for the posted
notification. Related: ADR-0028, RR12-003, rereview-14.

## ADR-0030 Accept RR15-003: migration 009 truncates pre-1970 pairing-attempt timestamps instead of flooring them

Status: accepted (2026-12-04). Context: `internal/store/migrations/009_pairing_attempt_buckets.sql:8` rebuckets existing
`pairing_attempts` rows with SQLite integer division, which truncates toward zero, while live writes use
`attemptBucket` (`internal/pairing/pairing.go`), which floors. The two disagree only for negative Unix timestamps:
a row at -1 ns migrates to bucket 0 instead of -1 and is counted or retained for one extra minute (rereview-15
RR15-003, Low). Rereview 16 kept it open because no formal acceptance had been recorded. Decision: accept the
divergence and do not change migration 009. Reasons: (1) the server never writes pre-1970 timestamps (`time.Now` on
the server; test clocks are post-epoch), so only a database written by a host with a clock before 1970 is affected;
(2) the worst case is one extra counted attempt-minute in a 50-attempt global window, which makes the limiter
stricter, never looser; (3) migration 009 is pushed and immutable (ARCHITECTURE: migrations are append-only), so an
edit would not reach databases that already migrated and would give one schema version two bucketings. A
corrective migration 010 is not worth its risk for unreachable data. Evidence: `TestMigration009Buckets`
(`internal/store/migration_009_test.go`) runs an actual 008-to-009 migration over negative, zero, boundary and
positive values and asserts the committed truncating behaviour, so a future change cannot alter it silently.
Revisit if the server ever accepts client-supplied attempt timestamps. Related: RR14-001/M3-002, rereview-15, rereview-16.

## ADR-0031 Serialize Apple acknowledgements without a waiter cap

Status: accepted (2026-12-04). Context: RR21-002 showed that rejecting a waiter can lose a required
acknowledgement; RR22-001 showed that a separate overflow inbox can overtake earlier waiters and return before
persistence. Decision: the per-app acknowledgement lock admits waiters in FIFO order without a cap. A cancelled
waiter may still deliver its acknowledgements: these are real observations, and preserving them is acceptable.
The number of waiters is bounded by the number of in-flight sync and activation flows, not by a fixed numeric
limit; a stalled flow can retain waiters. This does not promise durable delivery before a waiter acquires the lock.
Evidence: all production callers are in `clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift`:
`syncAll` (:106) processes apps serially (:156), awaits `flushPendingAcks` (:182, :528), and awaits
`sendAckBestEffort` (:252, :307) and `deliverOrQueueAcks` (:383, :420, :452, :479, :497, :512) in its
activation flow. `sendAckBestEffort` itself awaits `deliverOrQueueAcks` (:1051-1053). Each flow therefore has
at most one lock acquisition outstanding at a time; actor reentrancy permits multiple concurrent `syncAll` calls.
The production host also gates its sync entry with `isSyncing` (`HostShellView.swift:1110-1121`) before calling
`syncAll` (:1137). Tests call the internal methods directly and can create more waiters. Related: RR21-002,
RR22-001, RR22-002, RR23-003. Cancelled waiters remain parked until admitted and still run; there is no fixed
admission bound or guarantee that a stalled holder terminates. This is an accepted tradeoff, not a durability
guarantee for waiting work.

RR23-002 is also accepted: same-status refresh is latest-wins because the latest observation represents the
device's current state and the server does not require intermediate observed generations. A missing generation
retains the previous value for that same status. This can change validation or recorded observations compared
with sending every input. The input contract is one activation flow per app, gated by `HostShellView`'s
`isSyncing`; the public actor API itself does not enforce that contract, and cancellation does not prove a prior
flow has finished.

RR24-001 partly reverses RR20-002: a loaded staged queue is written before direct sends on a best-effort
basis. A failed write is logged and delivery continues; undelivered acknowledgements must still be durable
or the operation throws. The extra happy-path write is accepted. A failed cleanup can replay accepted entries,
which the server handles as idempotent transitions or conflicts.

RR24-002 and RR24-003 are accepted under the compaction and waiter tradeoffs above: compaction can reorder
observations across sequences, and stalled holders or retryable head errors can delay later work indefinitely.
RR24-004 is accepted because preserving undelivered acknowledgements requires reporting a persistence failure
even after an earlier send succeeded; callers cannot infer that a thrown operation delivered nothing.

## ADR-0032 Add deployment status to device-sync v1 before release

Status: accepted (2026-12-04). Context: RR26-003 identifies that adding the optional deployment `status`
field breaks consumers validating responses against the previous strict v1 schema. Optionality allows a new
client to read an old server response; it does not make a new response valid against the old schema.

Decision: accept this pre-release schema change. The project never publishes and no clients or packages have
been published, so there are no strict v1 consumers in the field. Native decoding is permissive: Android sync
parses a JSON object (`clients/android/core/src/main/kotlin/com/smush/core/ApiClient.kt:215`, `:278`), while
Apple uses synthesized Codable and JSONDecoder (`clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift:195`,
`:1229`), which ignores unknown keys. Android's separate debug decoder also sets `ignoreUnknownKeys` explicitly
(`clients/android/core/src/main/kotlin/com/smush/core/DebugProtocol.kt:12`); sync does not use that decoder.
The repository's v1 schema is updated together with the server (`protocol/schemas/device-sync.v1.json:171`,
`internal/releases/sync.go:128`). After a release, any future additive field requires a v2 schema or negotiation.

Clients require a server that supplies deployment status in sync and `error.details.currentStatus`
on an invalid-transition ack CONFLICT. Older servers are unsupported.

## ADR-0033 Self-built, CI-reproduced QuickJS-NG WebAssembly engines

Status: accepted (2026-12-04). Decision about the **build and adoption mechanism** only: both build paths exist and
one of them has produced a reviewed artifact, while neither artifact is committed. At this baseline the server
`wasm-js` engine is still 0.10.1 and the browser preview is still 0.12.1; the server-side vendoring change that
consumes this artifact is in progress (uncommitted in the shared tree when this ADR was written).

Adoption update (2026-12-04): the server switched to its self-built 0.18.0 module in `afee43c` (run 47422370594,
SHA-256 `8960746a…`, fastschema/qjs v0.0.6 vendored with patches). The browser preview then switched to its
self-built tarball (preview-engine-build on `2acb369`, tarball SHA-256 `1204b005…`, wasm `57079d16…`), vendored at
`packages/preview/vendor/quickjs-emscripten/` and integrity-locked by pnpm. All three surfaces now run 0.18.0, so the
GHSA-m53g-qx47-3h38 exposure below is historical. The OOM-path findings QJS-SW-01..03 on the server
(`docs/reviews/qjs-server-switch-review.md`) are tracked separately.

Context: three runtime surfaces run three QuickJS-NG versions — native 0.18.0, browser preview 0.12.1, server
`wasm-js` backend 0.10.1 (`docs/research/quickjs-ng.md`; ADR-0004 as amended by ADR-0019) — and both lagging
surfaces sit inside **GHSA-m53g-qx47-3h38** (critical, CVSS 3.1 9.4, range `<0.14.1`; no `v0.14.1` tag exists, the
fix ships in **v0.15.0**): a use-after-free in the ES2023 dense-array copy constructors behind
`toReversed`/`toSorted`/`toSpliced`/`with`, plain guest-reachable builtins needing no host API. It is a
repository advisory with an empty npm ecosystem string, so `pnpm audit` and govulncheck cannot see it and no gate
of ours flags it (`docs/THREAT-MODEL.md` QuickJS-NG row). There is **no upstream release we can consume for
either WASM surface**: `github.com/fastschema/qjs` v0.0.6 (2025-10-28) is still `master` with no SECURITY.md and a
maintainer on record calling the project unmaintained (`docs/research/qjs-wasm-upgrade.md` §1), so the 0.10.1
inside its embedded `qjs.wasm` has no fix path; and the browser artifact comes from
`@jitl/quickjs-ng-wasmfile-release-sync` 0.32.0, whose engine (0.12.1) only moves when quickjs-emscripten
**PR #287** merges and releases — still open and unreviewed (`docs/research/preview-engine-upgrade.md` §2). The
interim position is option B — keep the old engines, make the exposure loud, and contain it: enforced pins
(`scripts/check-engine-versions.mjs`, `internal/backend/wasm/engine_pin_test.go`), the WASI deny mount and the
server deny tests (ADR-0019). That mitigates blast radius but closes nothing.

Decision: we build **both** WebAssembly engines ourselves, in CI, from pinned commits, and vendor the outputs.

- **Both builds are manual `workflow_dispatch`-only jobs** — `permissions: contents: read`, `persist-credentials:
  false`, no secrets, nothing published, nothing committed by the workflow; the only tooling they install is the
  digest-pinned toolchain they download and verify. An engine bump is an operator event, not a per-PR cost, so the
  steady-state CI consumption is zero.
- **Server engine** (`.github/workflows/qjs-wasm-build.yml` + `third_party/qjs-wasm/build.sh`): builds the
  command-model `qjswasm` target — the ABI `fastschema/qjs` speaks — from `quickjs-ng/quickjs`@
  `d7215b0ad3fc2c562e8317fd9bca058fd4863804` (v0.18.0) with the `fastschema/qjs`@`461716f4…` wrapper applied under
  our five numbered patches, on wasi-sdk 29.0 and binaryen 133, each downloaded by URL and verified against a
  pinned SHA-256 before anything executes. The job builds **twice and `cmp`s** the wasm and the manifest.
  Outputs: `qjs.wasm`, `SHA256SUMS`, `build-manifest.txt`.
- **Preview engine** (`.github/workflows/preview-engine-build.yml` + `third_party/preview-engine/`): builds the one
  variant we ship from quickjs-emscripten **PR #287's exact commit** `0479295d1853367a226fc597dd644b41dcfc6dfd`
  (`DilankaAsiri/quickjs-emscripten`, branch `quickjs-ng-v0.18.0`), refusing to run if the branch head has moved.
  It attests that the PR's vendored engine sources equal the official v0.18.0 amalgam
  (`quickjs-amalgam.zip` sha256 `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e`, the same pin as
  `engines/quickjs/VERSION`) plus the PR's patches, links inside `emscripten/emsdk:5.0.1@sha256:c89732ef…`
  (digest-pinned, `EMSDK_USE_DOCKER=1` so a system `emcc` can never be substituted), then packs, **rebuilds and
  `cmp`s** the tarball, checks the 0.18.0 version literal with the R-01 reader and the variant's 67-symbol FFI
  fingerprint, and uploads tarball + `SHA256SUMS` + `PREVIEW-BUILD.json`.
- **Vendoring is a human, reviewable commit.** The artifact becomes load-bearing only when its bytes, its
  sha256 and its build manifest are committed under version control (`internal/backend/wasm/` for the server,
  `packages/preview/vendor/quickjs-emscripten/` for the preview) and reviewed like code; the design docs are
  `docs/research/qjs-server-ci-build.md` and `docs/research/qjs-preview-ci-build.md`.
- **The committed bytes are then pinned by the existing R-01 machinery**, which becomes the enforcement half:
  `scripts/check-engine-versions.mjs` + `fixtures/engine-versions.json` for all three surfaces and
  `internal/backend/wasm/engine_pin_test.go` (constant ↔ bytes ↔ live probe ↔ fixture) for the server. A pin that
  moves without the fixture moves CI-red.

Observed evidence (both dispatched at `403cff2` on 2026-12-04; `gh run view`, artifact re-downloaded and rehashed
locally):

- Server, run [`47412474178`](https://github.com/dbirks/smush/actions/runs/47412474178) → job `build`
  **success**. The double build produced byte-identical output (`cmp qjs.wasm`, `cmp build-manifest.txt`) at
  sha256 `babead2a6e908781922b23c470d41d4989d73ea35e379bddc0686f04c96194e9` (1,075,514 B; the uploaded artifact zip
  `qjs-wasm-0.18.0` is 384,693 B with zip digest `62e96857dba71b219e505e74611717b51802c348defec5fd01c7da740f5e1cf8`
  — the zip digest is not the engine digest). The ABI gate printed
  `ABI OK: 126 manifest entries; memory min=20 max=none stack=1048576`: the 126-line target manifest of
  `third_party/qjs-wasm/exports-target.txt` = 99 exports (98 functions + `memory`) + 25 imports
  (`env.jsFunctionProxy` + 24 `wasi_snapshot_preview1`, **including the newly imported `random_get`**) + memory
  geometry + stack pointer, i.e. one memory of 20 initial pages (max none) with a stack-first
  `-z,stack-size=1048576` region — the shape review finding QJS-02 asked for (the guest's JS-level cap stays
  `qjsStackCap` = 4 MiB, `internal/backend/wasm/guest.go:20`; the linker region is the C stack beneath it, per
  `docs/research/qjs-server-ci-build.md` R3). `build-manifest.txt` records the two source commits,
  the two toolchain digests, and the host tool versions actually used (cmake 3.31.6, ninja 1.13.2, clang
  21.1.4-wasi-sdk, wasm-opt 133); the artifact's embedded version literal is `0.18.0`. An earlier dispatch,
  `47411753451`, had already rebuilt identically before its ABI check failed.
- Preview, run [`47412478862`](https://github.com/dbirks/smush/actions/runs/47412478862) **reached packing**: steps
  1–13 green (engine-pin assert, PR-head pin, amalgam+patch attestation, emsdk pull, `@jitl/quickjs-ffi-types`
  build, the variant link, TS transpile), and the job concluded `failure` **at the `Pack the tarball` step**, which
  skipped `Rebuild and compare the packed variant`, `Verify and attest the packed artifact` and `Upload the
  artifact`. The cause was the pnpm flag form (`ERROR Unknown option: 'ignore-scripts'` from
  `pnpm pack --ignore-scripts`); the checked-in workflow now uses `pnpm --config.ignore-scripts=true pack` and has
  **not been re-dispatched since**. So: the preview build is proven as far as compiling and linking the pinned
  commit, there is **no preview artifact, checksum, reproducibility result or version-literal attestation yet**, and
  the earlier `47411741837`/`47411829234` dispatches also failed. Nothing preview-side is vendored.

Consequences:

1. **We own a fork of an unmaintained binding.** `third_party/qjs-wasm/` carries the `fastschema/qjs`
   `qjswasm/` C wrapper (MIT) plus five auditable patches: module-loader attributes arity, `JS_IsError` arity,
   export visibility (`BUILDING_QJS_SHARED` + explicit `qjswasm` link options), obsolete declarations, and
   `05-fix-json-stringify-uaf.patch`, which fixes the `QJS_JSONStringify` use-after-free that ADR-0002 currently
   works around by capturing native `JSON.stringify`. Every future engine bump re-reviews that patch series
   against the new source. We inherit maintenance of ~1.6 k lines of C we did not write.
2. **Entropy: the new module imports WASI `random_get`** and the shipped one does not. wazero v1.11.0 defaults
   `random_get` to a *deterministic* source unless `WithRandSource` is set, and the binding instantiates the module
   with a config it builds itself (`github.com/fastschema/qjs@v0.0.6/runtime.go:141-149`: no `WithRandSource`, and no
   option to inject one), so this cannot be fixed from `internal/backend/wasm`. The vendoring commit must patch the
   Go binding too (vendored source behind a `replace`) to pass `WithRandSource(crypto/rand.Reader)`, or
   guest-random-dependent paths silently get predictable bytes; tests inject a deterministic source instead. This
   seeds `Math.random` from OS entropy — it does not make it cryptographically secure for guests and adds no Web Crypto.
3. **New licence obligations for a self-built artifact.** The server `qjs.wasm` statically links `wasi-libc` and
   LLVM `compiler-rt` from wasi-sdk 29, which `scripts/license-audit.mjs`, `NOTICE` and `docs/THIRD-PARTY.md` do
   not cover yet (review finding QJS-07 — must be closed by the vendoring commit, before the bytes land, not after).
   The MIT texts we already carry (`third_party/qjs-wasm/LICENSE.fastschema`, `LICENSE.quickjs-ng`) and the
   Unicode-3.0 notice cover the engine and the wrapper; the preview tarball keeps the upstream package LICENSE and
   the engine notices, with emsdk (Apache-2.0 with LLVM exception) as build-time tooling only.
4. **Every engine bump is a manual pipeline, and the artifact is stale unless re-built.** Bump = edit the pins in
   the build script / workflow env, dispatch, read the run log, the manifest and the ABI line, review the artifact,
   hand-commit bytes + sha256 + manifest, flip the R-01 pins and fixture, re-run the engine checks and the
   backend/preview suites. Nothing automates that. Reproducibility is measured, not proven: the in-job rebuild `cmp`
   (QJS-06) shows the recipe is stable *on that runner image today* and `TestEnginePinSHA256` guards the committed
   bytes, but `cmake`/`ninja` come from the runner image and are only *recorded* in the manifest, so an image move
   can change the output even when every pinned input did not.
5. **Dependabot cannot track any of this** (the repo has no `.github/dependabot.yml` at all, and a
   commit-pinned artifact build is not a dependency ecosystem it understands). Currency comes from the pin tests
   failing loudly plus re-reading upstream (`quickjs-ng` releases, the PR's status) on each review cycle; a
   `wazero` ≥1.12 bump remains separately forbidden by ADR-0002's ABI note.
6. **Runtime behaviour moves with the engine** and must be re-measured in the same change that vendors the bytes:
   0.18.0 makes OOM/`InternalError` uncatchable (#1810/#1814), makes stack overflow a catchable `RangeError`
   (#1700) and corrects `JS_SetMemoryLimit` accounting on WASI (#1711), so the error taxonomy in
   `internal/backend/wasm/limits.go` and the preview memory-limit expectations change; review finding QJS-04 (no
   wazero runtime smoke at 0.18.0, no `_start`-less lazy-WASI-init evidence, still-pinned 0.10.1) is owned by that
   vendoring change, not by this ADR.

Alternatives considered:

- **Wait for upstream.** `fastschema/qjs` has no release vehicle (v0.0.6 *is* master, no disclosure channel), and
  preview's 0.18.0 depends on PR #287 merging and releasing, which is unreviewed since 2026-11-24 on a fork branch
  whose head can move. Waiting keeps two surfaces inside a critical, guest-reachable UAF indefinitely and keeps
  R-01 drift; it also gives us no `random_get`, no UAF fix in the wrapper, and no interrupt path.
- **Replace the engine.** Server option C (`aperturerobotics` reactor, engine 0.17.0, raw C ABI → rewrite the
  `smush.db.*`/log/async glue) or option D (delete the `wasm-js` backend kind); preview option D is unavailable
  (no npm package ships QuickJS-NG ≥0.15 for the browser), E/F mean owning a 26-package monorepo or our own binding
  plus all parity evidence. All are costlier and none lands 0.18.0 on both WASM surfaces, which is what ADR-0004
  actually wants.
- **Pin and deny (option B, the current interim).** Keep 0.10.1/0.12.1, enforce the pins, deny-test the sandbox,
  document the exposure. It is the reason today's exposure is bounded, and it remains the status quo until the
  vendored bytes land, but it is a documentation strategy, not a remediation: it closes zero advisories, and
  preview-specific B (deleting the four ES2023 methods in the guest realm) was already declined for the
  preview↔device divergence it creates against ADR-0019 (`docs/research/preview-engine-upgrade.md` §6).

Related: ADR-0002, ADR-0004, ADR-0019; `docs/research/{quickjs-ng,qjs-wasm-upgrade,qjs-optionA-feasibility,qjs-server-ci-build,preview-engine-upgrade,qjs-preview-ci-build}.md`;
`docs/reviews/qjs-wasm-build-review.md` (QJS-01/02/03/05/06 fixed in `a351efb`/`bc72a1a`; QJS-04 and QJS-07 open by design);
`third_party/qjs-wasm/README.md`, `third_party/preview-engine/README.md`.

## ADR-0034 Workflow lint: sha256-pinned actionlint through scripts/actionlint.sh, not a third-party action

Status: accepted (2026-12-04). Context: reviews had been justifying "actionlint clean" by running the tool by hand
(`docs/reviews/rereview-31.md:333` cited v1.7.12), and the pin audit found the gap exactly there —
"actionlint | **Not pinned anywhere in build/CI** … no `uses:`/install step exists", with the recommendation to
"add a SHA-256-pinned actionlint to the Linux gate so the 'actionlint clean' claim in reviews is CI-enforced"
(`docs/research/toolchain-pins-2026-12-04.md` actionlint row and item 7; same recommendation as
`docs/research/actions-audit-2026-12.md` #2). ADR-0022 already establishes the shape of the answer: workflow policy
is enforced by a script inside `make verify`, not by review, and its rule 1 requires every `uses:` to be pinned to a
full commit SHA. The obvious form — `- uses: actionlint/...` — would add a *new third-party action* to the pinned set,
a new supply-chain subject for ADR-0022 to police, and would decide the version by moving target rather than by hash.

Decision: `scripts/actionlint.sh` (c8dc196) is the gate. It downloads the exact release tarball over HTTPS and refuses
to run unless the sha256 equals the pin copied from that release's own
`actionlint_1.7.12_checksums.txt` (two digests, linux/amd64 and darwin/arm64, at `c8dc196`); an unsupported OS/arch is refused rather than guessed; the binary's own
`--version` is re-checked; the cache lives under
`SMUSH_TOOLS_DIR` (default `$HOME/.cache/smush-tools`) with the digest stored beside it. It is wired twice:
`make verify` step **`actionlint`** (`scripts/verify.sh:137`, after the ADR-0022 policy lint) and the Linux core step
**`Lint GitHub Actions workflows`** (`.github/workflows/linux-core.yml:50-53`), which runs **before** the JS install
so a workflow finding is the job's first failure. It takes no file arguments on purpose: v1.7.12 parses every argument
as a *workflow*, so passing a composite action produces false "jobs/on section is missing" findings. Suppressions are
an empty `IGNORES` array with a written rule that each entry must name the single message it hides — no catch-all.
The trust model is deliberately the one already used for the pinned gitleaks binary in
`.github/workflows/security.yml:31-54`: verified checksum, no action, no new permission, no secret.

Consequences:
1. **No new `uses:` entry**, so ADR-0022's pin allowlist and the empty write-permission allowlist are untouched and
   `permissions: contents: read` stays the whole story. The tool is fetched from GitHub *releases* by URL, exactly like
   wasi-sdk/binaryen in `third_party/qjs-wasm/build.sh`, so bumps are a small diff in one file (version + the release
   digests) that a reviewer sees. Hardening that sits **uncommitted in the working tree at this writing** (`RR33-002`)
   adds a digest for every supported platform and hashes the extracted binary at install time, re-checking that hash on
   every run including a cache hit, so a replaced or truncated cached binary is reinstalled from the pinned tarball
   rather than executed; under T-03 that is not yet part of this record, but read `scripts/actionlint.sh` for the
   current digest list — this ADR decides the mechanism, not the digest count.
2. **Local and CI differ only by runner tooling.** actionlint analyses embedded `run:` bodies with shellcheck only when
   shellcheck is on `PATH`, and this script never installs it; the gate is therefore "workflow syntax + (where
   available) shell", and the script header says so rather than claiming more.
3. **The step needs network on a cold cache**, which `make verify` otherwise avoids (`js-deps` is the other network
   step); offline runs use `ONLY_STEPS` or a warm cache.
4. **It found two real findings on its first run**, both fixed in the same commit: an unused loop variable in
   `.github/workflows/android.yml:49` (`for _ in $(seq 1 4200)`) and an intentional single-quoted JS template in
   `.github/workflows/security.yml:93` (now with an explicit `# shellcheck disable=SC2016` so the exemption is
   visible instead of a suppression flag).
5. Evidence of the gate running green: the `verify` logs of Linux core `47450397057` (`492760b`) and `47452983924`
   (`b30f6b7`) print `==> actionlint` / `actionlint: ok`
   (`gh run view 47452983924 --log | grep actionlint`).

Related: ADR-0022 (policy lint in the same step list), ADR-0011/ADR-0025 (the read-only, never-signs CI model this
preserves); `scripts/actionlint.sh`, `docs/research/toolchain-pins-2026-12-04.md`,
`docs/research/actions-audit-2026-12.md`; `docs/RELEASE-CHECKLIST.md` (gate list), `docs/TEST-MATRIX.md`.

## ADR-0035 wazero stays at v1.11.0 until a release contains upstream commit 236c2458

Status: accepted (2026-12-04). Refines the version note inside ADR-0002 and is the gate that ADR-0033 consequence 5
points at ("a `wazero` ≥1.12 bump remains separately forbidden by ADR-0002's ABI note"). Context: the pin audit lists
wazero as minor-behind — `go.mod:25` pins **v1.11.0**, latest release **v1.12.0** (2026-05-29) — and recommends the
bump because 1.12.0 fixes an `fd_prestat_get` integer overflow on 32-bit hosts
(`docs/research/toolchain-pins-2026-12-04.md` wazero row and item 3). `docs/research/wazero-1-12.md` reproduced the
consequence locally four ways: bumping `go.mod` to v1.12.0 compiles clean and then fails **23 of 28** tests in
`internal/backend/wasm` with `signature mismatch` on every guest operation, `TestEnginePinVersion` included. The
break is not ours: `github.com/fastschema/qjs v0.0.6` compiles `qjs.wasm` in one `wazero.Runtime` and instantiates it
in per-guest runtimes, and 1.12.0 rewrote import matching. The fix is upstream and merged — PR #2511 "fix: store
should recompute type IDs at instantiation time", commit **`236c2458`**, merged 2026-07-14 — and the real suite passes
28/28 (also under `-race`) against `wazero@main` (`v1.12.1-0.20261130155027-f534ce28f525`). But **no tag contains it**:
`releases/latest` is still v1.12.0 and the tag list ends at v1.12.0, so "bump to 1.12.x" today means "bump to the one
broken release". We call no wazero API directly (every call is made by the binding), and OSV plus the repo's own
advisory review show no wazero advisory for either version, so nothing security-forced is being deferred.

Decision: keep `github.com/tetratelabs/wazero v1.11.0` (`go.mod:25`, indirect via `fastschema/qjs`; the same pin is
recorded in `docs/ARCHITECTURE.md` §1, `docs/THIRD-PARTY.md:49` and `NOTICE:34`). The bump is gated on a **tagged
release that contains `236c2458`** — not on the version number, and never on a pseudo-version of `main` for a
shipped artifact. When such a tag appears: `go get github.com/tetratelabs/wazero@<tag>` (promoting it to a direct
require in the same commit, since it is today only an explicit pin), re-run
`flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 ./internal/backend/wasm/` and the same with `-race`, then
`make verify`; expect the ADR-0002 ABI note and this record to be amended in that commit, and note that the
`random_get` consequence of ADR-0033 (no `WithRandSource` through the binding) is orthogonal and still open.

Consequences:
1. The small real fix in 1.12.0 (`fd_prestat_get` overflow) stays unavailable, and stays *recorded* as unavailable —
   the tripwire is the loud `signature mismatch` failure of `make test-go`, not a green check that would hide a drift.
2. The pin is soft: nothing in the repo asserts the wazero version, so any `go get -u` in a worker tree moves it and
   the test suite is what catches it. There is still no `.github/dependabot.yml`, so currency comes from re-running
   the pin audit each cycle.
3. `docs/research/toolchain-pins-2026-12-04.md` item 3 ("low effort, small real security fix") is **superseded** for
   the bump by this record: the effort is low, the effect is nil until the fix is tagged, and the break is total.
4. No gate changes: the gate *is* `internal/backend/wasm` in `test-go`. The 1.12-era `wasm32` interpreter and
   `ExportGoModule` surface stay unexercised until this decision is revisited.

Related: ADR-0002, ADR-0004, ADR-0019, ADR-0033 (consequence 5); `docs/research/{wazero-1-12,wazero-2026-12,toolchain-pins-2026-12-04,qjs-wasm-upgrade}.md`.

## ADR-0036 The TypeScript protocol validator subset now enforces propertyNames and not

Status: accepted (2026-12-04). Context: `packages/protocol/src/schema.ts` is the deliberate dependency-free JSON
Schema **subset** validator (SDK-01, §6): it must run inside QuickJS with no DOM/node globals, so there is no ajv and
the keyword list is exactly what the protocol schemas need. Until `af37216` that list did **not** include
`propertyNames` or `not`, while the shipped capability registry used both heavily — `propertyNames` in ten registry
files (db.json 11× to constrain record key names, navigation.json 6× for push params, plus storage, log, config,
connections, jobs, backend, outbox, capabilities) and `not` 8× in `protocol/capabilities/files.json` to reject `..`
path segments. The validator's own header comment still claimed it "supports exactly the keywords the Smush protocol
schemas use", and the effect of the lie was silent: an SDK call whose args violated only those keywords was accepted
client-side and sent to the server, so apps produced wire-invalid requests — the commit names field names with spaces
— and the failure surfaced late, as a broker rejection rather than an argument error.

Decision: extend the subset with both keywords, keeping the subset explicit rather than growing it by accident.
`propertyNames` validates **every key** of an object against one subschema and reports per-key
(`property name "<key>": …`); `not` rejects a value that matches its subschema
(`matches a schema it must not match (not)`); both recurse through the same validator, so a subschema may use any
keyword already in the subset (`packages/protocol/src/schema.ts:167-174` and `:213-215` at `af37216`; tests in
`packages/protocol/test/schema-keywords.test.ts`). The registry is the reason, not a general JSON-Schema ambition:
this closes the gap between the header comment and the shipped schemas rather than widening validation in general.

Consequences:
1. **Parity obligation.** The subset now has to stay the same subset in four places. `cdc939f` extends the
   *per-install config* validation of CFG-01 with the same two keywords on the server (`internal/appconfig/schema.go`,
   keyword allowlist at `:37`, subschema recursion at `:70-79`), Android (`clients/android/core/.../ConfigSchema.kt`)
   and Apple (`clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift`), all judged against one shared
   vector file (`clients/android/core/src/test/resources/config-schema-vectors.json`). Any future keyword must land in
   all four with vectors, or the hosts diverge again.
2. **A subschema must itself be inside the subset**, which is a real restriction rather than a formality: the registry's
   `not: {"pattern": ".."}` in `files.json` carries no `type`, so the config-subset checker still rejects it as
   unsupported (`internal/appconfig/schema.go:67-70`). Capability-registry validation and app config validation
   therefore agree on the keywords and disagree on which schemas those keywords may wrap — documented, not accidental.
3. **Earlier, clearer failures** for app authors: bad argument shapes are now an SDK-side validation error with the
   offending key in the message instead of a server rejection.
4. **Fixture churn follows protocol churn.** The shipped counter bundle embeds this validator, so the pinned
   `protocol/fixtures/bundles/sdk-counter/bundle.js` (and its react-counter twin, plus the counter parity fixture) must
   be regenerated with any protocol change — Linux core `47456464720` (`1fd9eca`) failed
   `verify: FAILED STEP: sdk-fixture` on exactly that, and `960b1fc` (`RR33-001`, rereview-33) regenerated the fixtures.
   The failure mode is loud and cheap, which is the point of the check.
5. **What this does *not* claim.** The server never validated capability arguments against the registry schemas before
   or after this change (authorization is by grant, device and generation — see the *Capability argument schemas*
   control row and the `SDK validator gap on propertyNames/not` register row of `docs/THREAT-MODEL.md`), so client-side
   enforcement stays advisory against a malicious or stale client; the executing host remains the boundary. And the
   header comment of `packages/protocol/src/schema.ts` (lines 3-7 at `af37216`) still understated the keyword list — a
   doc-comment fix left to that package's own hands, not part of this record; a validator extension sitting
   **uncommitted** in the working tree at this writing (`exclusiveMaximum`, `minProperties`/`maxProperties`, boolean
   subschemas, bounded recursion) updates that comment and widens the subset further, which makes consequence 1
   binding on it too.

Related: ADR-0009, ADR-0026 (enforcement-of-declared-surface lineage), ADR-0032 (protocol changes before release);
`docs/THREAT-MODEL.md` (*Capability argument schemas* control row, *SDK validator gap on `propertyNames`/`not`*
register row and the closing note on capability argument shapes), `docs/TEST-MATRIX.md` (registry-keyword suite),
`docs/RELEASE-CHECKLIST.md`.

## ADR-0037 One db value contract for every host: datetime grammar, value bounds, null and primary-key rules

Status: accepted (2026-12-05). Context: `docs/research/db-host-divergence-2026-12-05.md` (`research-db-host-divergence`)
read the preview provider, the Android SQLite port and the Apple store side by side and found that the same guest call
is accepted by one host and refused by another. The root cause is that `protocol/capabilities/db.json` names a
`datetime` field type and a `jsonValue` shape but never states the datetime grammar, how deep a value may nest, or what
a `null` write, an empty primary key or a non-string primary-key patch means, so each host hand-rolled its own verdict
(SDK-03, spec §6: the registry is the single machine-readable contract). Concretely: the preview requires
`…Z` with 1–6 fraction digits, Android also accepts `±HH:MM` offsets and 1–9 digits, Apple checks nothing; the preview
bounds values on `where` but not on records; Android alone caps nesting at 32 and refuses `3.0` for an `integer`;
the preview returns explicit `null`s the devices omit; Apple refuses `record[pk]: null` and Android accepts `""`.

Decision — the contract every host (preview, Android, Apple, `@smush/testing` fakes) implements, stated once in the
registry descriptions and pinned by one shared vector file:

1. **datetime** is RFC 3339 `date-time` with an explicit offset: `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$`
   with month 01–12, day valid for the month, hour 00–23, minute 00–59, second 00–60 (leap second accepted), offset hour
   00–23. Lowercase `t`/`z` and a missing offset are refused. Writes (insert, update, transaction) that violate it answer
   `INVALID_ARGUMENT`; a `where` value on a datetime field is only length-bounded (see 3) and a malformed one never
   matches — it is not an error. Values are stored as written (no normalisation to UTC); ordering compares the stored
   text, so apps that sort by a datetime field should write `Z` stamps (the SDK's `new Date().toISOString()` does).
2. **Typed values.** A record value must match its declared field type: `string`/`datetime` a JSON string, `integer` a
   JSON number with no fractional part in the IEEE-754 safe-integer range (`3` and `3.0` are both integers, `3.5` is
   refused), `number` any finite JSON number, `boolean` a JSON boolean, `json` any `jsonValue`. Mismatches on writes
   answer `INVALID_ARGUMENT`. On `where`, a type mismatch is not an error and never matches.
   `prefix` is a text compare over the **stored text**, so it is legal on `string`, `datetime` and `json` fields and
   never matches an `integer`, `number` or `boolean` column; on a `json` field the stored text is the canonical JSON,
   so the needle carries the value's opening quote and only a `json` *string* can match (rereview-39 RR39-002).
   An ordering compare — a `<`/`<=`/`>`/`>=` clause or an `orderBy` key — likewise runs over the stored text, so on a
   `json` field both sides compare as canonical TEXT and json numbers sort as text: `payload > 6` refuses the row
   holding `10`, and no app should order or equality-compare on the text of a `json` number (RR39-003). That text
   form is not preserved across hosts and precision beyond an IEEE-754 double is undefined: Android keeps the written
   token (`5.0`, `1e2`), Apple and the JS hosts round-trip through a double, so `payload = 5` after `payload: 5.0` is
   host-defined (RR39-008).
3. **Bounds** (writes and every `where` value alike, the registry's existing `jsonValue` limits plus a depth cap):
   strings ≤ 262144 UTF-16 code units, arrays ≤ 1024 items, objects ≤ 1024 properties, object keys ≤ 256 characters,
   nesting depth ≤ 32 (a scalar is depth 0, `[1]` depth 1). Exceeding any bound answers `INVALID_ARGUMENT`.
   A container is a level of its own, so the cap is checked on the container **before** it is iterated: an empty
   object or array at level 33 is over the cap exactly like a filled one (RR39-004).
4. **null.** Writing `null` to an optional field is the same as omitting it: the stored record has no such property and
   results never carry explicit `null`s. `null` for a `required` field answers `INVALID_ARGUMENT`. That sentence is
   about *field* nulls only: a `null` **inside** a `json` value is data, is stored, and round-trips to the guest on
   every host (RR39-007).
5. **Primary key.** On insert, an absent or `null` primary key means "generate one" (a UUID string); `""` answers
   `INVALID_ARGUMENT`; a non-string key answers `INVALID_ARGUMENT`. On update, a patch that sets the primary key to
   a non-string answers `INVALID_ARGUMENT` and to a different string answers `CONFLICT` (the code the registry declares
   for `db.update`); setting it to the same value is a no-op.
   Argument validation precedes state lookup: the unknown-patch-field `INVALID_ARGUMENT` and the primary-key verdict
   are answered before any host looks the record up, so `db.update("t", "missing", {"id": "other"})` is `CONFLICT`
   and `db.update("t", "missing", {"nope": 1})` is `INVALID_ARGUMENT` on all four hosts, never `NOT_FOUND` (RR39-005).
6. **Limits on query args.** `limit` must be an integer 1..max (as the registry already states); `null` answers
   `INVALID_ARGUMENT` rather than defaulting.

Consequences: the registry text changes (descriptions only, plus a `maxDepth`-style note — no new keyword), so the
protocol fixtures are regenerated per the repo rule. Each host converges in its own commit with tests, and a
byte-identical `db-value-vectors.json` (preview test + Android core test resource + Apple test resource, copies
asserted identical by a Go test like `TestSharedConfigSchemaVectorsCopiesAreIdentical`) carries one vector per rule
above, so a future regex edit in one host fails CI in the others. Results validation stays host-specific (only Android
validates results against output schemas); that is recorded, not changed.

## ADR-0038 Accepted residuals: the assert-enabled preview engine (QJS-PV-02) and the Apple outbox edges (RR26-004)

Status: accepted (2026-12-05, orchestrator). Both findings are Medium and both are partly fixed; this ADR records why
the remainder is kept rather than changed, so the open-findings register can close them as accepted risk
(`docs/research/open-findings-2026-12-05.md`). For the Apple half the amendment printed below is the authoritative
wording, and this body deliberately leaves its third residual to that amendment.

**Context — QJS-PV-02 (Medium, `docs/reviews/qjs-preview-switch-review.md`).** The browser preview runs the vendored
QuickJS-NG WebAssembly engine exactly as `.github/workflows/preview-engine-build.yml` builds it, with the engine's C
asserts enabled. The review's repro on a raw runtime (16 MiB cap, string-fill OOM, exception handle left alive)
reproduced a deterministic abort twelve times out of twelve: freeing a runtime while a GC object is still live trips
`JS_FreeRuntime`'s `list_empty(&rt->gc_obj_list)` assertion, after which emscripten aborts the whole WebAssembly
instance (`Aborted(Assertion failed: list_empty(&rt->gc_obj_list), at: quickjs-amalgam.c:13608, JS_FreeRuntime)`). No
shipped OOM path reached that state at review time — every fatal branch of `packages/preview/src/vm.ts` released its
exception handle first — but the ordering was unpinned, one path was in fact reachable when a timer callback raised a
fatal, and any leak would turn a guest out-of-memory into a dead wasm instance and a dead preview worker (one
`SmushVm` per worker, and `packages/preview/src/frame.ts:144-152` maps worker death to a fatal). `874325a` closed the
residual shapes and pinned the ordering: the exception handle is freed in `try/finally`, `dispose()` frees in-flight
timer handles before the runtime, `disposeHandles` collects failures instead of abandoning the handles behind
the first one (`vm.ts:253-292`), and `packages/preview/test/vm-engine.test.ts:49` drives twelve consecutive guest OOMs
on fresh VMs requiring exactly one clean fatal each, with the case at `:69` showing a fresh VM still runs afterwards.
QJS-PV-07's fix covers the abort that originates inside an eval: `vm.ts:84-87` classifies a `WebAssembly.RuntimeError`,
or a message starting `Aborted(`, as an engine abort, and `vm.ts:374-379` reports it as the fatal "Script failed with an
engine abort" through the same dispose path as every other containment case (`vm.ts:20-22`).

**Context — RR26-004 (Medium, raised at `docs/reviews/rereview-26.md:14`, re-judged with limits at
`docs/reviews/rereview-27.md:19`, left alone by `docs/reviews/rereview-28.md:51`).** The Apple outbox
(`clients/apple/Packages/SmushCore/Sources/SmushCore/Outbox.swift`) sends an item and writes its `.sent` state only
afterwards, so server acceptance and local settlement are two facts rather than one. `6cb9183` repaired the reported
defect, where a failing settle write was handed to `recordRetryableFailure` and could push an item the server had just
accepted to the attempt cap and mark it `.failed`: an accepted-but-unsettled item is now requeued `.pending` with its
stored attempt count untouched and settles on the next flush (the regression test starts at seven attempts). Two edges
stay open. (a) If the requeue write faults as well, `flush` throws and the row keeps the `sending` state the claim
transaction gave it, so that accepted request goes out again on a later flush. (b) The server's idempotency receipt is
what makes such a resend harmless, and it is held for 24 hours only (`docs/ARCHITECTURE.md`, *Outbox replay
contract*), so a replay arriving after that window can repeat the upstream side effect. Neither edge is closed by a
durable acceptance record: settlement still depends on the store that can fail.

**Decision — accept both as Medium residuals.** For QJS-PV-02, rebuilding with `-DNDEBUG` would take away the
detection and leave the leak: the engine would walk past a broken GC invariant instead of stopping, so the vendored
artifact stays exactly as the workflow builds it, asserts on. The blast radius of the case those asserts catch is the
author's own preview — the author's own guest code, in the author's own tab, in a worker inside a sandboxed iframe on a
dedicated origin with default-deny grants and no admin cookies, where preview has no live provider mode and a grant can
only reach a fake provider (`docs/THREAT-MODEL.md`, *Preview iframe* and *Preview capability grants*): arriving at that
state costs one preview reload, and nothing crosses a trust boundary. Read that scope as the preview surface only — the
same engine family executes *installed* releases in the iOS, watchOS and Android hosts and in the server's wazero
runtime, where the guest is not the author's code, and those surfaces answer to the 0.18.0 pin and ADR-0033, not to
this ADR. For RR26-004 the outbox direction is resend, and (a) is that direction working as intended: the row goes out
again and the server's receipt deduplicates it for as long as the receipt lives. The phrase this paragraph originally
carried for that, "resend, never drop", is the wording the amendment below rejects, and that amendment is the
authoritative statement of what the resend does and does not promise. (b) is the protocol's published guarantee,
identical on Android, and widening it without bound would mean unbounded server-side receipt storage.

**Consequences.** The register rows read ACCEPTED-RISK (ADR-0038) — the RR26-004 row and the Apple outbox bounds row of
`docs/THREAT-MODEL.md`, and the RR26-004 and QJS-PV-02 rows of `docs/research/open-findings-2026-12-05.md` — and the
`-DNDEBUG` preview-engine rebuild is no longer owed. A future handle leak surfaces as a deterministic engine-abort
fatal on a disposed VM, which is the signal we want rather than something to suppress. Apple and Android keep sharing
one 24-hour resend rule; outbox rows older than the receipt window are the owner-visible risk, and changing that
lifetime is an ADR change rather than a code change. Neither half touches an authentication, authorisation or origin
check, so accepting two Medium residuals engages neither of the release gates that bar unresolved Critical/High
findings (AC-20, SEC-04).

*Amended 2026-12-05 (RR45-006).* `docs/reviews/rereview-45.md` §5 found the paragraph above understates what it
accepts, and this amendment is the authoritative wording. "(a) is the fail-closed direction (resend, never drop)"
is too strong: the requeue branch preserves the stored attempt count (`Outbox.swift:376-396` sets `.pending` without
touching `attempts`), which is correct for acceptance but leaves the count where it was, so an item the server has
already accepted can still be terminalised later. That is the third residual, recorded by rereview-27 and the
register and omitted above: **(c) an item the server already accepted keeps its attempt count, so a later transient
delivery failure runs `recordRetryableFailure` (`Outbox.swift:424-435`) and, at `maxAttempts = 8` (`Outbox.swift:46`),
marks that accepted item `.failed`** — with or without a store fault on the requeue write. "Never drop" therefore
holds only for the accepted item at the moment of the failed settle-write; from the next flush onward it is subject
to the ordinary attempt cap. This is accepted as a Medium-class residual on the same basis as (a) and (b): the
terminalisation is owner-visible — a failed item stays in the store and keeps answering through the
`outbox.status` projection, so the owner sees the terminal state and can retry or discard it by hand rather than
losing it silently — and the fix (a separate accepted-and-durable marker) would widen the outbox schema for a path
that requires two independent faults in the same window. Consistent with `docs/reviews/rereview-27.md`, which recorded
the same limit. No code change is implied by this amendment.
