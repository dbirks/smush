# ADR ↔ code audit (read-only verification of `docs/DECISIONS.md`)

Audited at `779700b` (tree already carried untracked/modified files: other workers are editing this
shared checkout, so a few line references in files they touched moved mid-audit — re-check
`docs/STATUS.md`, `docs/TEST-MATRIX.md`, `docs/ARCHITECTURE.md`, `HostBridge.kt` and `Outbox.swift`
line numbers before acting on a single number; symbol names and quoted text are stable.)
Method: for every accepted ADR in
`docs/DECISIONS.md`, each concrete claim (paths, symbols, constants, versions, line refs, test
names, behaviour) was checked with `grep`/`read`, and where a claim is machine-checkable and safe
locally, the gate itself was run (`node scripts/check-workflows.mjs`,
`node scripts/check-engine-versions.mjs`, `node scripts/check-target-matrix.mjs`). Nothing outside
this file was modified. Every commit id quoted in the ADRs was checked to exist
(`grep -oE '[0-9a-f]{7,40}' docs/DECISIONS.md | git cat-file -e`): the only non-commit hex tokens are
the three CI run ids `47238288700`, `47269650407`, `47329646670`.

Verdict scale: **consistent** (claims match code) / **drift** (at least one concrete claim does not
match today's code or doc state; evidence below) / **unverifiable** (claim is an observation
recorded elsewhere — CI run ids, timings, device/simulator results — that cannot be re-checked on
this host).

Note on coverage: `docs/DECISIONS.md` has no ADR-0008 section (the numbering gap is real); the OCI
routing decision lives separately in `docs/adr/0008-oci-routing.md` and is therefore outside this
audit's scope.

## Summary

| ADR | Verdict | One-line reason |
|---|---|---|
| 0001 pure Go / modernc | consistent | no `import "C"`, `CGO_ENABLED=0` build, `VACUUM INTO` in backup path |
| 0002 wasm-js sandbox | consistent | pins, globals stripped, deny-dir, captured `JSON.stringify`, all 16 named tests exist |
| 0003 preview origin | consistent | port+1, strict CSP, `sandbox="allow-scripts"`, origin-checked postMessage, Worker VM |
| 0004 one engine v0.18.0 | drift (title only) | native pin is 0.18.0; preview 0.12.1 and server 0.10.1 — recorded and accepted by ADR-0019, ADR-0004 title not cross-referenced |
| 0005 XcodeGen in CI | consistent | `project.yml` committed, XcodeGen 2.49.0 pinned+sha256-checked in CI, `SmushCore` SwiftPM |
| 0006 DPoP profile | consistent | ES256-only allowlist, go-jose, phrase endpoints |
| 0007 TypeScript 6.0.3 | consistent | root `package.json` 6.0.3 + typescript-eslint 8.74.0 |
| 0009 build containment (+2 amendments) | consistent | two roots only; frozen install default with warning opt-out; sha512 kit checks; `@smush/testing` denied twice over |
| 0010 secret reflection | consistent | scrub variants incl. base64url/hex/URL-encoded; response headers allowlist |
| 0011 signing path | consistent | `project.yml` NO/empty base, no non-`GITHUB_TOKEN` secret anywhere, checklist §1 |
| 0012 LAN test plan | consistent | flags/`public_url`/ATS/cleartext/QR payload/checklist §2 incl. Watch-Wi-Fi step |
| 0013 app job kinds (J-01) | drift (2 claims stale) | replay guard narrower than stated; J-01-002 since fixed |
| 0014 `_txlock=immediate` | consistent | pragma order and comment as described; no DSN-string test |
| 0015 SPKI pin from QR | drift (naming) | `ServerTrustEvaluator` symbol absent; everything else holds |
| 0016 outbox golden fixtures | consistent | 4 fixtures, Go contract test (incl. 409), Apple copy + drift test, Android test |
| 0017 5 s wall-time clamp | consistent | clamp, `_test.go`-only hook, separate 30 s compile budget |
| 0018 boot-health candidate isolation | consistent | all four Android isolation mechanisms + Apple `.contain` containers, named tests exist |
| 0019 engine drift pin-guard | drift (refs/counts) | verify.sh line stale; behaviour-change count vs doc; mechanism fully verified |
| 0020 debug-only hooks | consistent | three levels present as described |
| 0021 restore/revocations (superseded) | drift (stale body) | "OPERATIONS.md has no config-restore section" is now false; RR5-002 now closed |
| 0022 workflow lint | drift | "five rules" → eleven; verify.sh line stale; allowlists verified |
| 0023 real-server native evidence | drift | "in-process httptest listener" superseded by supervisor/child; two line refs stale |
| 0024 grant tombstones | consistent | migration 007, single-tx revoke, plan+apply consult, 720 h default, `allowOld` |
| 0025 ad-hoc simulator signing | drift (line refs) | decision implemented; every cited line number moved, kill step omitted from the count |
| 0026 target-matrix gate | consistent | extractors, gap rules, 4 tests, gate output reproduced |
| 0027 direct server-located calls | consistent (1 wording) | all routes/line refs match; one wording imprecision on the Apple test guard |
| 0028 injected host UI | consistent | every cited line number exact |
| 0029 Android alarm window | drift (naming) | `UNCalendarNotificationTrigger` not used by the code |
| 0030 RR15-003 acceptance | consistent | migration text, flooring `attemptBucket`, committed-behaviour test, no 010 |

Detailed evidence and fix lists follow.

---

## Per-ADR detail

### ADR-0001 — pure Go, modernc SQLite — **consistent**
- No `import "C"` anywhere in Go sources (`grep -rn 'import "C"'` → empty); `Makefile:8`
  `GO_BUILD := CGO_ENABLED=0 go build -trimpath …`; `Makefile:68-69` documents `-race` needing cgo,
  matching the ADR-0002 evidence command.
- `internal/store/store.go:16,105` — `_ "modernc.org/sqlite"`, `sql.Open("sqlite", dsn(path))`;
  `go.mod:16` `modernc.org/sqlite v1.64.0` (matches `docs/ARCHITECTURE.md:17`).
- `VACUUM INTO`: `internal/appdata/kv.go:400-410` (`VacuumInto`), used by
  `internal/snapshots/snapshots.go:177,207`; ADR's "verified in snapshots tests" →
  `internal/snapshots/snapshots_test.go:51` `TestCreateDataIsConsistentUnderAWriter`.
- Unverifiable: the 10-device/50-app rationale (spec `SMUSH_IMPLEMENTATION_SPEC.md:634` does carry
  that target, so the reference itself is right).

### ADR-0002 — QuickJS-NG WASM in wazero via fastschema/qjs — **consistent**
- `go.mod:8` `github.com/fastschema/qjs v0.0.6`, `go.mod:25` `github.com/tetratelabs/wazero v1.11.0 // indirect` (indirect is consistent with "via fastschema/qjs", `docs/ARCHITECTURE.md:23`
  records the v1.12.0 `signature mismatch` reason).
- `kind = "wasm-js"`: `internal/backend/wasm/driver.go:33`.
- Globals stripped: `internal/backend/wasm/guest.go:183-188` deletes `std`, `os`, `bjson`,
  `navigator`, and the four timer globals; code comment (`guest.go:175-181`) states honestly that
  the *modules* stay resolvable and the deny-dir blocks them — the ADR's phrasing ("so
  `import("qjs:std"|"qjs:os")` cannot read/write/stat/readdir host paths") matches that intent.
- Deny dir: `driver.go:127` `smush-wasm-deny-<pid>-never-exists`, used as WASI `CWD`
  (`guest.go:90`); probes in `internal/backend/wasm/isolation_test.go:121,189-194`.
- Captured native `JSON.stringify` instead of `qjs.Value.JSONStringify`: `guest.go:192-197`,
  `315-320`, used by `response.go:92`; spoof test `driver_test.go:627`.
- All 16 test names in the evidence list exist in `internal/backend/wasm/driver_test.go`
  (`TestKind:118` … `TestPromiseAndSyncHandlers:619`; that file holds exactly those 16 tests). Per-test durations → **unverifiable**.
- **Fix:** none.

### ADR-0003 — dedicated preview origin — **consistent**
- Port+1 default: `internal/config/config.go:240-252` `DefaultPreviewListen` (numeric port,
  `n+1`, refuses ≥65535), used in `internal/api/server.go:239-243` and `internal/cli/cmd_serve.go:64`.
- Strict CSP: `internal/web/embed.go:181-203` (`default-src 'none'`, `frame-ancestors <admin>`)
  with tests `embed_test.go:34,67`, `internal/api/server_test.go:233,252`.
- Sandboxed iframe + validated postMessage: `web/src/pages/Preview.tsx:91`
  (`sandbox="allow-scripts"`), `packages/preview/src/frame.ts:34,210-223,313-315`.
- QuickJS-NG in a Worker: `packages/preview/src/worker.ts` + `src/vm.ts:8-9`
  (`quickjs-emscripten-core`, `@jitl/quickjs-ng-wasmfile-release-sync`).
- **Fix:** none.

### ADR-0004 — "One engine family everywhere: QuickJS-NG v0.18.0" — **drift (title/summary only)**
- Native pin 0.18.0 ✓ `engines/quickjs/VERSION` (`tag=v0.18.0`, sha256-pinned, fetched by
  `scripts/fetch-quickjs.sh`, gitignored `engines/quickjs/src/` per `.gitignore:35`).
- But the two WASM surfaces are **not** 0.18.0: preview 0.12.1 and server 0.10.1
  (`fixtures/engine-versions.json`, confirmed by running `node scripts/check-engine-versions.mjs`:
  `native 0.18.0 / preview 0.12.1 / wasm 0.10.1`, `3/3 engine pins match`). ADR-0019 accepts this.
- **Fix:** retitle/annotate ADR-0004 (e.g. "one engine *family*; native pin v0.18.0; WASM pins lag
  — see ADR-0019") so a reader of the title alone is not misled.

### ADR-0005 — XcodeGen in CI, `SmushCore` SwiftPM — **consistent**
- `clients/apple/project.yml` committed; `.github/workflows/apple-simulator.yml:50-73` downloads
  XcodeGen 2.49.0 with a sha256 check and runs `xcodegen generate` (:77); SwiftPM package at
  `clients/apple/Packages/SmushCore` (declared `project.yml:15-16`).

### ADR-0006 — restricted first-party DPoP (ES256 only, go-jose) — **consistent**
- `internal/devices/dpop.go:314-316` (profile header/claims text as described), `:377-378`
  `jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})`, `:403` alg re-check;
  `go.mod:9` `github.com/go-jose/go-jose/v4 v4.1.9`; phrase endpoints `internal/pairing/routes.go:18`
  (`/admin/enrollments/approve-phrase`), RFC-8628-style `/enrollments` + `/enrollments/poll` (:15-16).

### ADR-0007 — TypeScript 6.0.3 — **consistent**
- `package.json:21-22` `"typescript": "6.0.3"`, `"typescript-eslint": "8.74.0"`; matches
  `docs/ARCHITECTURE.md:14` rationale (7.x unsupported).

### ADR-0009 — build containment (decision + 2 amendments) — **consistent**
- Two authorized roots only: `internal/build/containment.go:16-34` — project dir +
  `sdkKitSubdir = "vendor/smush-sdk"`; the amendment's rejection of pnpm workspace links is covered
  by `containment_test.go:117-170` (symlink escaping the project rejected) and
  `bundle.go:273-278`/`policy.go:30-46,234-238` (`@smush/testing` name + `__smushTestingMarker`).
- Frozen comparison is the default with an explicit opt-out that warns:
  `internal/build/bundle.go:241-242`, `internal/build/frozen.go:22-35`
  (`--frozen-lockfile --ignore-scripts`, `--offline` unless store pre-populated).
- Kit targets must match the manifest and its SHA-512, and installed trees must match the archive:
  `internal/build/identity.go:150-160` (`sha512-<b64>`), `kit_integrity.go:20,58-62`,
  `identity.go:238` (`kitTreeMatches`).
- `SMUSH_BUILD_SKIP_FROZEN_INSTALL=1` honoured + warned, kit archive checks unaffected
  (`bundle_test.go:250`, `frozen_bypass_test.go`, `kit_integrity_test.go:55-56`).
- Note (not drift): the superseded original wording's five-name first-party set
  (`{sdk,ui,react,runtime,protocol}`) has no literal counterpart in the Go build; the equivalent
  list lives in the packer (`tooling/src/pack.ts:12-20`, which also packs `server` and `testing`)
  and trust is name/version-driven via the kit manifest.
- **Fix:** optional — mark the original "Consequences"/name-list paragraph of ADR-0009 as
  superseded by the first amendment, so the five-name set is not read as current policy.

### ADR-0010 — secret reflection residual risk — **consistent**
- Scrub covers the raw secret plus `base64(std/raw)`, `base64(url/raw)`, `hex` (lower+upper),
  `url.QueryEscape`, `url.PathEscape`, and a hand-rolled `urlEncode`
  (`internal/connections/broker.go:445-452`); applied to body (`:251,265`) and headers (`:244,252`).
- Credential-bearing response headers dropped by allowlist, not denylist: `broker.go:404-414` +
  `:101-105` (only `Content-Type`, `Etag`, `Cache-Control`).
- Commit `ea7237a` exists; `docs/THREAT-MODEL.md:102` records the accepted risk exactly as the ADR
  claims ("accepted-risk (ADR-0010, re-reviewed RR-007)").

### ADR-0011 — owner-run Apple signing, CI never signs (as amended by ADR-0025) — **consistent**
- `clients/apple/project.yml:9-14` base `CODE_SIGNING_ALLOWED: "NO"`,
  `CODE_SIGNING_REQUIRED: "NO"`, empty `CODE_SIGN_IDENTITY`/`DEVELOPMENT_TEAM`.
- No non-`GITHUB_TOKEN` secret referenced anywhere in `.github/workflows/*.yml`
  (`grep 'secrets\.'` → empty besides the enforced allowlist), enforced by
  `scripts/check-workflows.mjs:65,541`.
- `docs/RELEASE-CHECKLIST.md:227` §1 owner signing; the ADR's own amendment line to ADR-0025 is
  present. Simulator-only claim in §1/§CI gates: `RELEASE-CHECKLIST.md:78,89,231-233` (amended
  wording as ADR-0025 requires).

### ADR-0012 — direct LAN plan: HTTPS + local CA + out-of-band SPKI pin — **consistent**
- `smush serve --listen/--tls-cert/--tls-key` (`internal/cli/cmd_serve.go:75-78,142-144`),
  `public_url` config with HTTPS-only validation (`internal/config/config.go:40,185-197`).
- QR payload `smush://pair?v=1&url=…&spki=…` (`internal/pairing/qr.go:20-27,42-58`).
- ATS off-by-default kept: `clients/apple/Watch/Info.plist:38-41`,
  `clients/apple/Phone/Info.plist:37-40` (`NSAllowsArbitraryLoads` false); Android
  `usesCleartextTraffic="false"` + `network_security_config.xml`
  (`cleartextTrafficPermitted="false"`).
- Procedure recorded at `docs/RELEASE-CHECKLIST.md:327` (§2), including the Watch-Wi-Fi-alone case
  (`:489`), and results are owner-recorded.

### ADR-0013 — app job kinds declared in `smush.toml`, pinned to a generation (J-01) — **drift (2 stale claims)**
Confirmed: regex `^[a-z][a-z0-9_.-]{0,63}$` and ≤32 with no duplicates and `backend.entry` required
(`internal/build/project.go:233-273`); signed manifest field `backend.jobs: [{type, safeToRetry}]`
(`internal/releases/manifest.go:39`, `protocol/schemas/manifest.v1.json:44-57` `maxItems: 32`);
submit order idempotency→generation→UNAVAILABLE→INVALID_ARGUMENT→persist
(`internal/jobs/routes.go:104-147`); device actor resolves the *healthy* generation, else latest
(`internal/api/wire.go:72-102`); `Runner.Fallback` used for any claimed kind when unregistered or
app-pinned (`internal/jobs/worker.go:41,203-208`) → `backend.Manager.RunJob`
(`internal/backend/manager.go:698-725`) → `wasm.Driver.InvokeJob` evaluating
`globalThis.__smushBackend.jobs[type]` (`internal/backend/wasm/driver.go:449-452`); `@smush/server`
exports (`packages/server/src/index.ts:14,16,19`); Idea Inbox declares `research` /
`safe_to_retry = true` (`examples/idea-inbox/smush.toml:21-23`); migration
`006_job_kind_policy.sql` adds `safe_to_retry` (`generation` was already in `001_init.sql`); every
evidenced test exists (`TestBackendJobsValidation`, `TestDeclaredJobSubmitAndReplay`,
`TestRowRetryPolicy`, `TestInvokeJobs`, `TestJobsRuntimeWiredDevice`, `TestJobsSurviveSIGKILL`,
`packages/server/test/jobs.test.ts`, `examples/idea-inbox/tests/research.test.ts`);
`RouteDeps.Resolve` is set in `wire.go:157`.

Drift:
1. **Claim replay is narrower than stated.** ADR says
   `(safe_to_retry = 1 OR type IN (<registered safe kinds>))`; code is
   `"(safe_to_retry = 1 OR ((generation IS NULL OR generation = 0) AND type IN (…)))"`
   (`internal/jobs/claim.go:107`), i.e. `RegisterKind` safe types only replay *server-internal*
   rows — never an app-pinned row. `docs/ARCHITECTURE.md:312` repeats the looser wording.
2. **J-01-002 is no longer open.** The ADR's "Review 4 … still lists J-01-002: the submit route
   does not require the `jobs.submit` grant" is stale: `internal/jobs/routes.go:83` authorizes
   `jobs.submit` for the submit route, and `docs/reviews/rereview-5.md:18` records it as Fixed
   (STATUS: `276a0cb`).

**Fix:** (a) amend the ADR-0013 (and `docs/ARCHITECTURE.md:312`) replay-guard sentence to include
the `(generation IS NULL OR generation = 0)` condition; (b) update the ADR-0013 note to record that
J-01-002 was closed in `276a0cb`/rereview-5.

### ADR-0014 — `_txlock=immediate` — **consistent**
- `internal/store/store.go:29-42`: comment states busy_timeout-first rationale; DSN order
  `busy_timeout(5000)` → `journal_mode(WAL)` → `foreign_keys(1)` → `synchronous(NORMAL)` →
  `&_txlock=immediate`; `escapePath` present (`:48`).
- ADR's honest "no test asserts the DSN string itself" verified: `grep _txlock` in
  `internal/store/*_test.go` and `internal/testutil/*` → no hits.
- Surrounding tests named exist: `store_test.go:60 TestOpenUsesWALAndPermissions`,
  `review_test.go:19 TestConcurrentOpenMigratesOnce`.
- Same-commit compile claims: `driver.go:154-180` `compileBudget = 30 * time.Second`;
  `engine.go:61-62` ties the identity-probe timeout to it.
- Flake-history and the 503 observation → **unverifiable** (history claim only).

### ADR-0015 — pin comes only from the QR; plain URL ⇒ no pin — **drift (naming only)**
Confirmed: `internal/pairing/qr.go` (leaf SPKI, `ErrTLSRequired` when no keypair; tests
`qr_test.go:236,265,286`); Apple extracts SPKI DER and digests it
(`APIClient.swift:548-622`), per-origin compare with outright mismatch (`:780-798`), platform trust
before the bootstrap pin (`:809`, `:1060`), outbox replay refuses without a pin
(`Outbox.swift:589` (`guard apiClient.pinnedServerSPKI(for: baseURL) != nil`) +
  `OutboxTests.swift:170 testReplayRequiresCertificatePin`); Android
`ServerPinMismatchException` (`ApiClient.kt:35,111`), `CertificatePinner` install and pass-through
for absent/unnormalizable pins (`:448-451`), normalizer accepting base64url/padded/`sha256[:]`/hex
(`:463-486`), `PairingLink` → `spkiPin = null` for a bare URL (`PairingLink.kt:20,41`), pin travels
in the one pairing record and an unnormalizable pin counts as no pin
(`HostRepository.kt:58-61,262-274`); tests `ApiClientPinTest.kt:104-137` (correct/absent/malformed),
`PairingLinkTest.kt`, `HostRepositorySyncTest.kt`; `mockwebserver`/`okhttp-tls` 5.5.1 in
`docs/THIRD-PARTY.md:314,316` (the "license map").

Drift: the ADR names `CertificateSPKI`/`**ServerTrustEvaluator**` in `APIClient.swift`;
`ServerTrustEvaluator` exists nowhere (`grep -rn ServerTrustEvaluator clients/apple/` → empty).
The real entities are the injected closure `platformTrustEvaluator` and
`APIClient.defaultPlatformTrustEvaluator` (`APIClient.swift:682,689,809,1050,1060`).
**Fix:** rename that symbol reference in ADR-0015 to `defaultPlatformTrustEvaluator`.

### ADR-0016 — outbox replay proven by golden fixtures — **consistent**
- `protocol/fixtures/outbox-replay/` = `README.md` + the four claimed fixtures; `{{appUuid}}`
  placeholder present (e.g. `ai.chat.json:18,23`) and the README states the per-platform fill rule
  plus structural-body/name-value-header comparison, as the ADR says.
- Go: `internal/api/outbox_replay_contract_test.go:66` with subtests named per file
  (`t.Run(filepath.Base(file))`, `:171`), upstream-call assertion (`:219-234`) and 409 on a changed
  body (`:247`); drift test `internal/api/outbox_fixture_copy_test.go:10` compares the Apple copy
  directory by directory listing.
- Apple: `Tests/SmushCoreTests/OutboxReplayContractTests.swift:81-82`
  (`testReplayMatchesSharedRequests`, fixtures read from the bundle copy under
  `Resources/outbox-replay/`, which mirrors the canonical set).
- Android: `OutboxReplayContractTest.kt:17 replayMatchesSharedRequests`;
  `ApiClient.replay` sends `Idempotency-Key` (`ApiClient.kt:331,350-400`).
- **Fix:** optional — the ADR says Android asserts "byte-for-byte" while the shared README (and the
  ADR's own last paragraph) says bodies are compared structurally; harmonize the wording.

### ADR-0017 — hard 5 s wall-time, test-only escape — **consistent**
- Clamp in `New`: `internal/backend/wasm/driver.go:110-111` (`<= 0 || > def.WallTime` → 5 s);
  `DefaultLimits().WallTime = 5 * time.Second` (`internal/backend/driver.go:62-66`).
- Hook only in a `_test.go` file: `internal/backend/wasm/export_test.go:5-8`.
- `TestMemBombContained` raises to 30 s and still asserts the OOM code/message
  (`driver_test.go:307-333`); `TestLoopTerminates` exists (`:261`).
- Separate 30 s compile budget outside the per-invocation deadline: `driver.go:154-159,180`;
  per-call `callCtx` timeouts in both `Invoke` and `InvokeJob` (`:340`, `:413`).

### ADR-0018 — invisible candidate; inline modals; Apple `.contain` containers — **consistent**
- Android surface: `MainActivity.kt:458-483` — `offset(y = -CandidateOffScreen)` **before**
  `testTag` (with the comment explaining the modifier-order trap), `alpha(0f)`,
  `clearAndSetSemantics { }`, `awaitEachGesture` + `consume()` input blocker,
  `CompositionLocalProvider(LocalIsolatedRender provides true)`.
- Renderer decision: `Renderer.kt:47-58` (`LocalIsolatedRender`) and `:489`
  (`"Modal" -> when (modalRenderOf(node, LocalIsolatedRender.current))`).
- Bookkeeping: `BootHealth.kt:41-71` — single `current`, `publish` supersedes, `complete(id)`
  returns false for superseded/cleared/completed, `clear()`.
- Apple: `Renderer.swift:120` applies `LayoutContainerAccessibility`, `:129-136` restricts it to
  `Screen/VStack/HStack/ZStack/ScrollView/List` with a non-empty `testId`, `:983-991`
  `.accessibilityElement(children: .contain)`; interactive nodes are not made containers.
- Tests as listed: `HealthCandidateSlotTest.kt`, `RendererModalIsolationTest.kt`,
  instrumented `HealthCandidateIsolationTest.kt:67,140` (both named cases), Apple
  `testA2uiStarterRendersSupportedSubset` in `clients/apple/Tests/{Watch,Phone}UITests`,
  Android `A2uiStarterTest.kt`.

### ADR-0019 — engine drift accepted and pin-guarded — **drift (refs and counts; mechanism sound)**
Verified by running it: `node scripts/check-engine-versions.mjs` prints
`native 0.18.0 / preview 0.12.1 / wasm 0.10.1` and `3/3 engine pins match
fixtures/engine-versions.json`; the preview version comes from the shipped
`emscripten-module.wasm` bytes; the script contains **no version literals** and cross-reads
`go.mod` (`:252-261`) and the pnpm lock (`parsePnpmLockDependency`, test at
`scripts/check-engine-versions.test.mjs:134`); `fixtures/engine-versions.json` + the `acceptedDrift`
sentence are parsed and required; the four claimed unit tests exist (`:151,163,178,134`);
`internal/backend/wasm/engine.go:44,47` (`enginePinnedVersion = "0.10.1"`,
`enginePinnedSHA256 = 88fcbe…89b7`) with `engine_pin_test.go`.

Drift:
1. `scripts/verify.sh:127` is wrong — the `step engine-versions` line is **137** (127 is now
   `step test-redaction`… i.e. nothing related).
2. "the four behaviour changes that actually matter to us": `docs/ENGINE-VERSIONS.md:42-77` lists
   **six** behaviour/containment bullets (interrupt signature, 0.16.2 array interrupt checks,
   uncatchable OOM, memory-limit accounting, `Error.stack` accessor, bytecode/wire format), of
   which the ADR's "three recorded divergences" paragraph names only three. The "ten upstream
   releases" count is right (`docs/ENGINE-VERSIONS.md:36` says ten and lists v0.11.0 … v0.18.0).

**Fix:** update the ADR-0019 verify.sh line ref to `:137` and restate the divergence count to match
the doc (or link the doc's list instead of counting it).

### ADR-0020 — test-only hooks are debug-only at three levels — **consistent**
- Source gate: `HostShellView.swift` — flag parsing inside `#if DEBUG` (`:51-64`),
  `seedFixtureAppsForTesting` (`:613-703`), `runOutboxProbeForTesting` (`:710-739`),
  `OutboxProbeView` (`:2200-2220`), presentation gate (`:1622-1630`); verify-before-wipe order is
  explicit (`:629-680`: all names/resources/signature/entry-hash verified first, wipe only after).
- Resource gate: `clients/apple/project.yml:83-84` and `:145-146` (`configs.Release` with
  `$(inherited)` in `EXCLUDED_SOURCE_FILE_NAMES`) **and** `postBuildScripts` on both targets
  (`:62-71`, `:127-136`) deleting the three fixtures when `CONFIGURATION != Debug`.
- Android: `clients/android/app/src/debug/AndroidManifest.xml` (activity in the debug source set,
  `android:process=":outboxkill"`) +
  `clients/android/app/src/debug/kotlin/com/smush/app/OutboxKillWriterActivity.kt`.
- CI assertion: `.github/workflows/apple-simulator.yml:425-468` builds both Release apps with
  `CODE_SIGNING_ALLOWED=NO` and fails on any `fixture-*` in the bundle or on
  `-SmushFixtureApps`/`-SmushOutboxProbe` in the Mach-O via `strings` **and** `grep -a`.
- `LaunchOptionsTests.swift:14,27,40,50` = the four named tests.
- Unverifiable: the commit-level CI claims (run 47269650407 etc.).

### ADR-0021 — restore cannot know vanished revocations (status: **Superseded by ADR-0024**) — **drift (stale body)**
Status line is correct (ADR-0024 exists, `docs/STATUS.md:17` (header) and the `M4` row). The code claims still hold:
`internal/snapshots/config.go:72-85` (export live grants + `expiresAt`, count revoked separately),
`configrestore.go:71-104` (`expiryField`), `:289-296` (live row wins), `:304-315` (missing expiry ⇒
"expiry unknown; re-grant required"), `:311-320` (expired skip);
`internal/permissions/routes.go:17-38` returns `{grants, matrix}`; revoke route at `:69`;
tests `config_expiry_test.go:53,98,134,187,264` and `restore_planning_guard_test.go:15`.

Drift: the body says config restore is "currently the only written record of the check" because
"that file has no config-restore section yet" — `docs/OPERATIONS.md:107` now has
**"## Configuration restore and skipped grants"**, incl. the age limit (`:136`), skipped-grant
reading (`:156`) and the post-restore re-grant instruction (`:177`); and `docs/STATUS.md:17` lists
`RR5-002` as **closed**, not "in progress". The follow-up list is therefore executed, not open.
**Fix:** add a one-line "superseded; follow-ups delivered by `62b2714`" note over ADR-0021, or
delete the open follow-ups and point at ADR-0024 + `docs/OPERATIONS.md` §Configuration restore.

### ADR-0022 — workflow policy enforced by lint — **drift (rule count, one line ref)**
Verified: `WRITE_ALLOWLIST` empty (`scripts/check-workflows.mjs:62`), `SECRET_ALLOWLIST =
{GITHUB_TOKEN}` (`:65`), denied publishing actions incl. the three named (`:46-53`), rule 1 accepts
`./` and digest `docker://` and rejects 39/41-hex (`:10-11`, tests `:115,121,129,137`), fails closed
(`test('unparseable YAML is reported instead of throwing')` at `:352`), the repo's real workflows
pass (`:374`) — and locally `node scripts/check-workflows.mjs --quiet` exits 0. All five workflows
declare top-level `contents: read` (`android.yml:7-8`, `apple-simulator.yml:18-19`,
`linux-core.yml:15-16`, `oci-integration.yml:10-11`, `security.yml:13-14`).
`docs/research/actions-pins.md` exists (5002201 present in history).

Drift:
1. "lints every `.github/workflows/*.yml` on **five rules**" — the checker now enforces **eleven**
   (`check-workflows.mjs:10-23`; rules 6-11 trace to `docs/research/workflow-perms-2026-12-04.md`
   finding WF-05; tests at `check-workflows.test.mjs:246,266,284,299`+).
2. `scripts/verify.sh:126` is wrong — `step workflows` is at **:136**.
**Fix:** restate ADR-0022 as "rules 1-5 (P-18 core) + 6-11 (WF-05 gaps)" or amend the count, and fix
the verify.sh line reference.

### ADR-0023 — native outbox evidence against a real in-process Go server — **drift (superseded mechanism + line refs)**
Still true: single binary `scripts/testserver` (`-out` descriptor with `baseURL`, `pairingCode`,
`appId`, `appUuid`, `adminToken`, `certificate`, plus `providerAlias`/`connectionAlias`/`childPid`;
`main.go:65-78,604,625`); descriptor JSON line consumed by both workflows;
`SMUSH_TESTSERVER_DESCRIPTOR` exported on Android (`android.yml:61`) and passed to Xcode as
`TEST_RUNNER_SMUSH_TESTSERVER_DESCRIPTOR` (`apple-simulator.yml:256`); manifest targets
`["android","ios"]` (`main.go:521`); `RealServerReplayTest.kt:178`,
`RealServerReplayTests.swift:222`, `OutboxProcessDeathTest.kt:22` + `am force-stop` phase pair
(`clients/android/scripts/ci-emulator-test.sh:30`) and `OutboxInFlightKillTest.kt:27`
(`:outboxkill` helper); server torn down `if: always()`
(`apple-simulator.yml:362-368`, `android.yml:46` trap); watchOS still skips the class
(`apple-simulator.yml:291`).

Drift:
1. "**hosts the real wired `internal/api` server in-process on a loopback `httptest` listener**" is
   no longer how it works: the API now runs in a **forked child process** (supervisor/child split —
   `main.go:186-217,285-300`, `child.go:152-170`, `net.Listen("tcp","127.0.0.1:0")` + TLS listener,
   `Pdeathsig` arming) added by `fd46fcb`/`455d80d` to fix RR16-001/RR17-001; the only
   `httptest.Server` left is the mock **upstream** (`main.go:472`). The ADR text predates that.
2. `.github/workflows/android.yml:26-38` → the start/descriptor block is now **41-61**.
3. `.github/workflows/apple-simulator.yml` "`:259` watchOS skip" → the watchOS skip list is now
   **284-291**.
**Fix:** amend ADR-0023's decision sentence (loopback listener in a supervised child process,
`-child`, restart endpoint) and the two line references.

### ADR-0024 — permanent grant revocation evidence — **consistent**
- Tombstones live in the control DB, outside exports: `internal/store/migrations/007_grant_revocations.sql`
  (table + backfill `SELECT … FROM grants WHERE revoked_at IS NOT NULL`), and
  `internal/snapshots/config.go:164-165` keeps `grant_revocations` on the excluded-list.
- One transaction for the grant update and the tombstone:
  `internal/permissions/grants.go:107-120` (`store.Tx` + tombstone `INSERT … SELECT … WHERE
  revoked_at IS NULL` then the `UPDATE`), with the rollback test
  `internal/permissions/revocations_test.go:42 TestRevokeRollsBackTombstoneOnUpdateFailure`.
- Plan and apply both consult it: `configrestore.go:296-302` (plan path via
  `grantRevocationReason`) and `:489` (`applyConfigRows` re-check inside the insert tx);
  missing-marker/absent-table handling at `:634,644,656` with the exact ADR wording
  "revocation evidence unavailable; re-grant required" (`:634`).
- Expiry and live-row checks remain (`:289-296`, `:304-320`).
- Age limit: `configrestore.go:162-168` refuses unless `allowOld`; default 720 h = 30 days
  (`internal/config/config.go:28,51-52`; `internal/snapshots/snapshots.go:88`); route body field
  `allowOld` (`internal/snapshots/routes.go:170`), operator procedure
  `docs/OPERATIONS.md:107-136,156,177`.
- Tests as claimed (`config_revocations_test.go:79,109,139`, `permissions/revocations_test.go:10`).
- "Config exports remain unauthenticated" — consistent with `config.go` (no signature/MAC over the
  export; `"encrypted": false` at `:155` for plain config backups).

### ADR-0025 — CI ad-hoc signs simulator **test** invocations — **drift (every cited line ref moved; one step omitted)**
Substance verified: `.github/workflows/apple-simulator.yml` passes
`CODE_SIGNING_ALLOWED=YES CODE_SIGNING_REQUIRED=NO CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""` at
**:265** (iOS `SmushCoreTests` in `SmushPhone`), **:313** (Phone half of the process-kill step) and
**:403 / :423** (`SmushWatchUITests` / `SmushPhoneUITests`); the watchOS `SmushCore` package step
keeps `CODE_SIGNING_ALLOWED=NO` (**:294**, comment cites CI 47269650407 / `e5550f4`); the Release
compile check keeps `NO` (**:436, :443**); `clients/apple/project.yml:10-14` keeps the NO/empty
base, so the override is CLI-only; `docs/TEST-MATRIX.md:126,128` carry the ad-hoc command lines and
`:127` now carries `CODE_SIGNING_ALLOWED=NO` for the watchOS package row (the staleness the ADR
flags has since been fixed); `docs/RELEASE-CHECKLIST.md:78,89,231-233` carries the amended wording;
`scripts/check-workflows.mjs` still allows only `secrets.GITHUB_TOKEN`.

Drift: the ADR's line references `:238`, `:310`, `:330` (signed) and `:267`, `:343`, `:350`
(unsigned) are all stale (workflows grew), and the "three host-app test steps" enumeration misses
the Phone invocation in the *Verify outbox recovery after process kill* step (`:305-313`), which is
a fourth ad-hoc-signed host-app test run. Its `docs/TEST-MATRIX.md:52,54` refs are now 126/128.
**Fix:** refresh those line refs to the current file (or cite step *names*, which are stable) and
count four signed host-app test invocations, or state that the kill step is part of the same set.
- Unverifiable: CI run ids 47238288700 / 47269650407 and the "newest green run" claim.

### ADR-0026 — advertised target matrix enforced against host dispatch — **consistent**
- `scripts/check-target-matrix.mjs`: registry scan excludes `catalog.json` and `target-gaps.json`,
  aborts on duplicate id or missing `targets` (`:92-98`); extractors throw rather than return empty
  (`:11,17,22,28,40,44,53,104`); `compare` implements accepted-gap, stale-gap, wrong-target and
  blank-reason failures plus warning-only under-claim paths (`:61+`); preview extractor covers
  `id:`, `method("…")`, `makeLogMethod` family plus `host.ts` dispatches (`:34-56`).
- `scripts/verify.sh:143` `step target-matrix` runs the unit tests first ✓ (line ref correct).
- `scripts/check-target-matrix.test.mjs` has exactly **4** `test(` cases including
  `comparison rejects missing, stale and invalid gaps and warns on unclaimed support` (`:39`).
- `protocol/target-gaps.json` = one method, three cells, exact reason string
  `"Admin-only route; no device API (native-ai-models)"`; at `8ff31f0` the file held 15 methods /
  **23 cells** ✓ (as the ADR's history claim says).
- Gate output reproduced locally: `watchos 53 claimed / 52 implemented / 1 gap`, ios same, android
  same, `preview 53 / 53 / 0`, `target-matrix: OK` — matches the recorded numbers.
- Console: `web/src/pages/Sdk.tsx:2,14,121` imports and renders the gap file; `Sdk.test.tsx` exists.

### ADR-0027 — native hosts call server-located capabilities directly — **consistent (one wording nit)**
Verified: exactly nine `location: "server"` registry methods
(`ai.chat, ai.models, backend.request, connections.request, jobs.submit/get/list/cancel,
voice.transcribe`), and `jobs.submit` is the **only** one with `offline: "queued"`;
`voice.transcribe` is `"unavailable"` (`protocol/capabilities/ai.json:141`, disposition
`docs/reviews/rereview-12.md:39`). Apple `ServerCapabilityClient.swift` (protocol +
`DPoPServerCapabilityClient`, `setServerClient` at `CapabilityBroker.swift:118`, dispatch cases
`:406-414`, handler `:1692`, multipart transcribe `:116-135`), built only while paired
(`SyncService.swift:96`, `HostShellView.swift:1234-1235`). Android `ServerCapabilityClient.kt`
(`internal object ServerCapabilityProtocol:206`, `ALLOWED_HTTP_METHODS:250`, idempotency resolver
`:287,294-295`, OFFLINE mapping for `UnknownHost/Connect/NoRoute/Socket` `:524`), injected via
`HostBridge.kt` `pairedServerCapabilityClient` (`:131` at audit time; the ADR's `:129-136` has since
shifted by two lines because that file is being edited by another worker) — returns null unless
`isPaired`.
Routes/headers match the replay contract on both hosts (`GET /api/v1/jobs/{id}` Apple
`:237-242`, list `:259`, cancel `:270`, connections `:279,290`, chat `:301`, backend `:326`;
Android `:321,328,341,350,358,367,377,391` and `?app=` on transcribe `:145`). `capabilities.status`
semantics: `CapabilityBroker.swift:969-1000` (server-backed ⇒ `serverClient != nil &&
resolvedUuid != nil`; reason `not_configured`), `CapabilityBroker.kt:270-290`. `ai.models` remains
gap-recorded, and `internal/providers/routes.go:48` is indeed the admin-only
`GET /admin/providers` (`Auth: httpx.AuthAdmin`). K-01 wording holds (`queued` direct vs
`queued_local` outbox: `OutboxStore.swift:30`, `OutboxBridge.kt:8`).
Nit: the ADR says the Apple evidence file "is wrapped in `#if !os(watchOS)`" — actually the guard
wraps the router and individual cases (`ServerCapabilityMethodTests.swift:43,123,440`), not the
whole file (the fake client at `:1-42` is unguarded).
**Fix:** soften that one clause ("the iOS-only cases are guarded by `#if !os(watchOS)`").
- Unverifiable: the "not compiled locally" commit-message quotes were checked as present
  (`git log --format=%s 431db86 | grep -i 'not compiled locally'` ✓ for `431db86` and `9c40a38`),
  the `TBD-run` entries in `docs/TEST-MATRIX.md` exist (`:102,269,303,333`), and the 243/0 Android
  totals are a commit-message claim.

### ADR-0028 — injected `CapabilityHostUI` — **consistent**
- Apple protocol exactly as listed (`CapabilityHostUI.swift:49-55`: `showToast`,
  `showAlert(async) -> Int?`, `record`, `dictate`, `navigate`, `openApp`, `listInstalledApps`),
  held **weakly** (`CapabilityBroker.swift:92`), injected via `setHostUI` (`:122`), dispatched after
  the grant check (`:422-430`, set `:494-498`, handler `:1457`), implemented by
  `SmushHostController` (`HostShellView.swift:174`, toast `:1248`, inventory `:1462`).
- Android port adds `permissionStatus`, `requestPermission`, `postNotification`,
  `supportsNavigation` (`CapabilityHostUI.kt:46-94`); implementation
  `clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt`; broker module really is
  view-free (`clients/android/core/build.gradle.kts:1-9`: `kotlin.jvm` + `serialization` only; deps
  serialization/okhttp/tink).
- Unattached ⇒ `UNAVAILABLE` / `configured:false` (`CapabilityBroker.swift:969-1000`,
  `CapabilityBroker.kt:275-290`); navigation depth 16 both hosts (`HostShellView.swift:1394-1395`,
  `CapabilityBroker.kt:585,1103`); tests `HostUICapabilityTests.swift` (11 cases, incl.
  `:253` and `:310` named cases) and `CapabilityBrokerHostUITest.kt`.
- Every line number cited in this ADR matched exactly.

### ADR-0029 — Android scheduled notifications inside a bounded window — **drift (one symbol claim)**
Confirmed: `AlarmManager` scheduling in `AndroidHostUI.kt` with `canExact` from
`canScheduleExactAlarms()` (`:383`), `setExactAndAllowWhileIdle(RTC_WAKEUP, atMillis, …)` on the
exact branch and `setWindow(RTC_WAKEUP, atMillis, 10 * 60_000L, …)` otherwise (`:385-386`); no
`SCHEDULE_EXACT_ALARM`/`USE_EXACT_ALARM` permission in any manifest (`grep` over
`clients/android/**/AndroidManifest.xml` → empty); reboot re-arm limitation documented in code
(`:325`); contract wording in `docs/sdk/devices.md:136`; the two-phase CI test schedules ahead and
polls 12 minutes (`clients/android/scripts/ci-scheduled-notification-test.sh:78-83`); rejection of
`setAndAllowWhileIdle` documented in `docs/research/android-alarm-window.md`.
Drift: "Apple (`UNCalendarNotificationTrigger`/`UNTimeIntervalNotificationTrigger`) is unaffected" —
the code uses only `UNTimeIntervalNotificationTrigger`
(`CapabilityBroker.swift:354`); `UNCalendarNotificationTrigger` appears nowhere in `clients/apple`.
**Fix:** drop the calendar-trigger mention (or state that only a time-interval trigger is used).

### ADR-0030 — accept RR15-003 (migration 009 truncates pre-1970 timestamps) — **consistent**
- `internal/store/migrations/009_pairing_attempt_buckets.sql:8` rebuckets with
  `attempted_at / 60000000000` (SQLite integer division ⇒ truncates toward zero), exactly as
  described; live writes floor via `attemptBucket` (`internal/pairing/pairing.go:161-168`, the
  `u < 0` branch).
- Committed-behaviour test exists and asserts the truncation: negative row `-1 ns` lands in bucket 0
  together with the 0 and 59.9 s rows (`migration_009_test.go:68-79` seeds, `:124-128` `want{0:15, 1:8, 2:5}` — the `-1 ns` row is
  expected in bucket 0); it really runs an 008→009 migration (`:45-66` applies every migration
  below 009 and fails if `008_pairing_attempts` is absent, then `:94` `Open` applies 009).
- No migration 010 exists (`ls internal/store/migrations/` ends at 009); migrations are append-only
  per `docs/ARCHITECTURE.md:126`; the 50-attempt / 10-minute / 1-minute-bucket numbers match
  `pairing.go:60-69` (`MaxGlobalEnrollmentsPerWindow = 50`, `rateWindow = 10 * time.Minute`,
  `rateBucketSize = time.Minute`).
- Acceptance recorded and referenced: `docs/STATUS.md:35` (ADR-0030 `efd4895`, closed by
  rereview-17, and explicitly noting no `TestMigration009FloorBuckets` exists).
- **Fix:** none.

---

## Consolidated fix list (docs only; no code change is required by this audit)

1. **ADR-0004** — annotate the title/summary: one engine *family*; the v0.18.0 pin is native-only,
   preview 0.12.1 / server 0.10.1 (cross-reference ADR-0019).
2. **ADR-0009** — mark the pre-amendment "Consequences"/five-name-set wording as superseded by the
   first amendment.
3. **ADR-0013** — restate the claim-replay guard with the `(generation IS NULL OR generation = 0)`
   condition (also `docs/ARCHITECTURE.md:312`), and record J-01-002 as closed (`276a0cb`).
4. **ADR-0015** — `ServerTrustEvaluator` → `defaultPlatformTrustEvaluator` (or "platform-trust
   evaluator closure").
5. **ADR-0016** — harmonize "byte-for-byte" with the structural-body rule the fixtures README states.
6. **ADR-0019** — fix `scripts/verify.sh:127` → `:137`; reconcile "four behaviour changes" / "three
   divergences" against the six bullets in `docs/ENGINE-VERSIONS.md`.
7. **ADR-0021** — add a superseded-note: `docs/OPERATIONS.md` now documents config restore
   (`:107-177`) and `RR5-002` is closed, so the follow-ups listed here are delivered.
8. **ADR-0022** — "five rules" → eleven rules (6-11 from WF-05, `docs/research/workflow-perms-2026-12-04.md`);
   fix `scripts/verify.sh:126` → `:136`.
9. **ADR-0023** — the testserver now runs the API in a **supervised child process** on a loopback
   listener (not in-process `httptest`); refresh `android.yml:26-38` → `:41-61` and
   `apple-simulator.yml:259` → `:284-291`.
10. **ADR-0025** — refresh all six workflow line references (265/294/313/403/423/436/443) and
    `docs/TEST-MATRIX.md:52,54` → `:126,128`; either count four ad-hoc-signed host-app test
    invocations or state that the process-kill step is included.
11. **ADR-0027** — say the iOS-only cases (not the whole file) are inside `#if !os(watchOS)`.
12. **ADR-0029** — Apple uses only `UNTimeIntervalNotificationTrigger`; drop
    `UNCalendarNotificationTrigger`.

## What this audit could not verify

- Every CI run id, job/step conclusion, "newest green run", and the `TBD-run` status in
  `docs/TEST-MATRIX.md` (no GitHub access from this host); ADR-0002's per-test wall-clock evidence;
  ADR-0014's historical flake observation; ADR-0027's Android `243/0` commit-message totals;
  ADR-0011/0025's device-signing and keychain-`-34018` history. No Apple/Android build or emulator
  was run (per project rules and this task's read-only scope), so all device/host-suite claims
  remain as recorded.
