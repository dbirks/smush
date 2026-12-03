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

