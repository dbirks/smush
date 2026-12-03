# Smush — implementation specification and coding-agent execution plan

**Version:** 0.2 (consolidated implementation contract) · **Date:** December 3, 2026  
**Status:** Ready for local implementation; no external publication authorized. Hardware and distribution gates remain open.  
**Tagline:** Keeping software soft.  
**License:** Apache-2.0 · **Working name:** Smush (not a trademark clearance)  
**Priority:** Apple Watch first; iPhone, Android, and browser preview in the first release.  
**Audience:** Autonomous coding agents, maintainers, reviewers, and the single self-hosting administrator.

## 0. Instructions to the implementing agent

Build a functioning repository, not a mockup, research report, or collection of disconnected examples. This specification is the baseline contract. Use ordinary source files, automated tests, reproducible builds and documented interfaces. Make reasonable reversible decisions without waiting for approval. Escalate only when credentials, hardware, a destructive operation, a paid service, or a material security/product decision requires the owner. Never invent successful builds or tests. Record evidence and limitations.

Work in dependency-ordered milestones in §19. At the end of every milestone, run tests and invoke an independent review agent if the host supports one; otherwise perform and label a separate self-review. Commit small coherent changes, preserve failing evidence, fix review findings and rerun relevant tests. Do not overwrite unrelated user work or deploy to a personal device without explicit authorization. Use a temporary directory or isolated worktree for destructive tests. Do not place real credentials in source, fixtures, logs, screenshots, or CI artifacts. Do not provision cloud resources or incur costs automatically. Never claim App Store eligibility on the basis of a development build.

Deliver the server, web console, SDK, native clients, starter projects, documentation, test harness and CI. Maintain `docs/STATUS.md`, `docs/DECISIONS.md`, `docs/THREAT-MODEL.md`, `docs/TEST-MATRIX.md` and `docs/RELEASE-CHECKLIST.md` throughout. Every requirement uses a stable identifier; record `not started / implemented / unit-tested / integration-tested / simulator-tested / physical-device-tested / blocked` with commit, command and artifact links. Mark inapplicable levels explicitly. A blocker is not completion. Continue independent work when Apple hardware is unavailable.

## 1. Product definition

Smush is a self-hosted personal application platform, not an IDE or a tool for producing standalone React Native apps. A user installs one native Smush host, pairs it with one server, then installs multiple user-owned JavaScript/TypeScript mini-apps created by a human or any coding agent. Apps execute locally on the device, may use local persistent storage and approved native capabilities, and may have optional remotely hosted backends. Apps remain ordinary source projects that can be stored in Git. The server owns deployment and administration; the native host owns device trust and recovery.

### 1.1 User-approved decisions (normative)

| ID | Requirement |
|---|---|
| P-01 | Personal development builds first; public distribution is a separate future decision. |
| P-02 | Apache-2.0 open source. Retain third-party notices and license compatibility. |
| P-03 | Local JavaScript execution on all native devices; optional remote backends. |
| P-04 | V1 supports lightweight sandboxed JS backends, external APIs, and optional OCI containers. |
| P-05 | One administrator, many devices and apps; each device connects to one server in V1. |
| P-06 | Cached apps, local storage and durable offline request queues. |
| P-07 | External coding agents are first-class; optional LLM SDK, no mandatory AI provider or built-in coding agent. |
| P-08 | First release includes watchOS, iOS, Android; Apple Watch is the priority. |
| P-09 | Owner has an Apple Developer Program account but no local Mac. Hosted macOS builds are required. |
| P-10 | Server ships as a Go executable; optional OCI deployment for long-running hosting. |
| P-11 | Local Vite/React/TypeScript administration and interactive previews, agent-operable through a CLI. |
| P-12 | User-programmable multi-app launcher and immutable recovery, pairing, permission and device controls. |
| P-13 | User-controlled LLM, speech-to-text and service endpoints; secrets are not exposed by default. |
| P-14 | Versioned releases, rollback, inspect/diff/extract and safe data restore. |
| P-15 | Use Smush as product, CLI and local SDK namespace (`@smush/*`); namespace ownership is not assumed. |
| P-16 | pnpm for JavaScript/TypeScript workspaces and application dependency preparation; uv for Python tooling/examples when needed. |
| P-17 | React is optional. Framework-neutral capability and rendering contracts are mandatory. |
| P-18 | Build locally; do not publish packages, images, source, apps or release artifacts externally without separate authorization. |

### 1.2 Non-goals for V1

No multi-tenant SaaS, app marketplace, public package publishing, named development/production deployment channels, general-purpose app export/import or remote Git installation, payment processing, inter-app messaging, multi-server switching, mandatory relay, native tailnet implementation, full React Native compatibility, arbitrary native module loading, arbitrary host shell access, native desktop UI, built-in autonomous coding agent, or public App Store launch. No continuous background JS on mobile; no guarantee of delivery while disconnected; no general-purpose device remote control outside Smush. No unrestricted SQL or raw secret retrieval by generated code. No automatic migration rollback or restoration of revoked credentials. Monty/Python sandboxes and A2UI adapters may be explored later; a starter A2UI demo is stretch scope, not a dependency.

### 1.3 North-star acceptance scenario

On a Linux workstation, download and start Smush. In the browser, scaffold the Idea Inbox starter. Pair a real Apple Watch using the server URL and a short one-time phrase. An agent edits TypeScript, builds a release, deploys it, tests it in browser preview, and the watch downloads and runs it. Tap a native shortcut or in-app mic, dictate a thought, see acknowledgement, put the wrist down. The original thought is durably stored; when online an optional backend job is accepted and can finish independently. Install a second app, switch apps through a customizable launcher, break a new build, and recover locally to the last known good version. Repeat deployment and functional tests on iPhone and Android. Record actual hardware results.

## 2. Architecture and trust boundaries

```mermaid
flowchart TD
  Agent[Human / external coding agent] --> CLI[smush CLI + skills]
  CLI --> API[Go control plane / authenticated API]
  Console[Vite web console + preview] --> API
  API --> DB[(Control SQLite + object store)]
  API --> Build[esbuild / isolated dependency preparation]
  API --> Jobs[Durable jobs and backend router]
  Jobs --> WASM[QuickJS WASM in wazero]
  Jobs --> OCI[Optional rootless OCI adapter]
  Jobs --> External[Scoped external APIs / AI providers]
  API --> Watch[watchOS native host]
  API --> Phone[iOS native host]
  API --> Android[Android native host]
  Watch --> JS[Per-app QuickJS + capability broker]
  Phone --> JS
  Android --> JS
```

**Trust boundary A:** server administrator and local CLI. Full administrative power only after authentication; the CLI must not automatically run project-supplied shell code. **B:** device enrollment and authenticated server transport. **C:** installed app code and dependencies, treated as untrusted even when signed. **D:** backend scripts and OCI workloads. **E:** browser preview, isolated from administration and real data by default. **F:** external services, model output and fetched content are untrusted inputs. **G:** signing keys, device keys, audit data and recovery state are outside application control.

The platform contract consists of a versioned UI tree/event protocol, asynchronous capability RPC, and release manifest. React uses a custom host renderer over those contracts; raw JS can use the same primitives. Do not embed React into the broker, depend on DOM APIs, or expose the complete native OS API. A sandboxed app may request a capability; only the native or server broker can grant/use it. The native app always maintains separate trusted chrome and recovery routing. The browser preview is a faithful protocol implementation, not a claim of native pixel accuracy.

## 3. Repository and tooling

```text
smush/
  cmd/smush/                 # Go CLI entrypoint
  internal/
    api/ auth/ pairing/ devices/ registry/ releases/
    build/ objects/ store/ vault/ permissions/ audit/
    jobs/ backend/ backend/wasm/ backend/oci/ providers/
    debug/ preview/ doctor/ config/ web/
  api/openapi.yaml             # external control/device API
  protocol/                   # JSON Schemas, errors, capabilities, fixtures
  packages/
    protocol/                 # @smush/protocol — generated wire types/schemas
    sdk/                      # @smush/sdk — TypeScript capability API, no React
    ui/                       # @smush/ui — framework-neutral tree and event API
    react/                    # @smush/react — React host config / reconciler
    runtime/                  # @smush/runtime — bootstrap + guest bridge
    preview/                  # @smush/preview — browser QuickJS worker/host renderer
    server/                   # @smush/server — sandbox backend handler SDK
    client/                   # @smush/client — trusted control-plane client (Node)
    testing/                  # @smush/testing — fakes and contract test harness
    create-app/               # @smush/create-app — local scaffold facade
    a2ui/                     # @smush/a2ui — optional adapter, P1
  tooling/                    # schema generation, SDK docs, package kit build
  python/                     # optional uv-managed examples only when needed
  web/                        # Vite React admin
  clients/
    apple/                    # Xcode workspace, independent watch + iOS targets
      Packages/SmushCore/    # API, security, storage, runtime, renderer
      Watch/ iOS/ Tests/
    android/                  # Gradle, Kotlin Compose, JNI QuickJS
  engines/quickjs/            # pinned sources or reproducible fetch; license
  engines/backend-wasm/       # QuickJS ABI shim and reproducible WASM build
  examples/
    hello/ counter/ idea-inbox/ research/ homelab/ launcher/ backend-demo/
  skills/smush-app-development/SKILL.md
  scripts/                    # deterministic setup/build/CI scripts
  docs/                       # architecture, decisions, status, threat model
  .github/workflows/
  AGENTS.md  Makefile  go.mod  package.json  pnpm-workspace.yaml  pnpm-lock.yaml
  LICENSE  NOTICE  README.md  SECURITY.md  Dockerfile  compose.example.yaml
```

Use Go modules and pinned supported Go release; pnpm workspaces and lockfile for TypeScript; Gradle wrapper and version catalog; Swift Package Manager and checked-in reproducible Xcode project or generated project definition. Pin QuickJS engine revision and React/reconciler versions together, not floating `latest`. Verify licenses of upstream renderer examples before copying; prefer adapters or original implementation if incompatible. Local artifact build tooling must generate SBOM and checksums. No publication jobs or registry credentials are required. Record chosen toolchain versions in a bootstrap script and docs after compatibility tests, rather than guessing future version numbers.

Proposed support floors: watchOS 10, iOS 17, Android API 26; these are provisional. First spike may raise a floor with an ADR and rationale. Test owner's actual watch model/OS before final support promises. Native code must not require a Mac for ordinary server/preview development.

### 3.1 Toolchain and local-only package distribution (normative)

**PKG-01.** The repository is a pnpm workspace with explicit `packageManager` and Node version pins, `pnpm-workspace.yaml`, a root lockfile, strict TypeScript configuration and workspace references (`workspace:*` where appropriate). Choose actual supported toolchain versions during M0; do not guess or track `latest`. Build packages in dependency order. Use `pnpm install --frozen-lockfile` in CI; do not silently regenerate a lockfile. Expose root scripts `pnpm build`, `pnpm typecheck`, `pnpm test`, `pnpm lint`, `pnpm test:e2e`, `pnpm sdk:generate`, `pnpm sdk:check`, `pnpm sdk:pack`. Use Vitest for TS and Playwright for browser tests. Prefer simple pnpm recursive/filter commands over adding a monorepo orchestrator before it is necessary. Use one React version per app bundle; pin compatible `react` and `react-reconciler` pairs and add a mismatch test.

**PKG-02.** Reserve `@smush/*` as local package names only; all package manifests use `private: true` during this phase unless packing tooling requires a different local-only manifest, in which case enforce publication prohibition separately. Use no npm or PyPI publishing tokens, remote registry writes, GHCR pushes, GitHub releases or public App Store uploads. The intended but unconfirmed GitHub namespace is `smush-dev`; do not create an organization or assume it is owned. Local packages must build without relying on a public `@smush` scope. The binary may build from an authorized workspace; it must also deploy already-built validated bundles without Node/pnpm. A clean machine with the binary can run the server and examples already compiled into artifacts.

**PKG-03.** Implement a local SDK kit (`smush sdk install --project PATH` and `smush sdk pack --output DIR`) that carries version-matched local package tarballs or a documented equivalent. Standalone generated projects use relative `file:` dependencies or a local vendor directory; do not leave `workspace:*` references unresolved outside the repository. Pack transitive internal SDK packages coherently; verify manifests, integrity hashes, types and runtime exports. Include a package-kit manifest of versions/hashes, licenses, and required capabilities. Test a scaffold in a temp directory outside the monorepo, using the pinned pnpm and only the local SDK kit plus approved locked external packages. Build both an independent React example and a no-React example; verify no attempt to fetch public `@smush/*`. An installed local kit can be updated explicitly; no silent SDK substitution at deployment. Root scripts and starter examples must work from paths with spaces, non-root user, and fresh checkout.

**PKG-04.** Distinguish trusted repository development from untrusted generated-app dependency preparation. The latter runs as an isolated low-privilege build job, no server/admin secrets, no home directory credentials, no Docker socket, no privileged mounts, restricted egress only to approved registries, and bounded disk/CPU/time. `pnpm install --frozen-lockfile --ignore-scripts` is the default for generated apps; any required package build script is a deliberate review decision with exact package/version and isolated execution. Do not execute project-authored `package.json` scripts or esbuild plugins as part of trusted server build automatically. Reject Git dependencies, custom registry overrides, file paths escaping the project and unapproved lifecycle/native addons by default. Lockfile integrity and a dependency report are required, but neither proves code safe. Allow explicitly approved pure-JS dependencies; report why a browser/Node/native package is unsupported and point to compatible alternatives. Document a local, trusted build escape hatch for the owner without weakening server-side checks. Run install/fetch only when requested, never during runtime startup or device installation.

**PKG-05.** Python is optional and not a prerequisite for the server, clients, SDK, or basic examples. Where Python adds value (OCI backend example, developer utilities), use uv with `pyproject.toml`, `.python-version` and `uv.lock`, `uv sync --locked`, `uv run --locked`, and a pinned uv version. Use a uv workspace only if multiple related Python packages warrant it. No global pip installs, no public PyPI publication, no arbitrary Python execution inside watch apps. An optional Python OCI example installs locked dependencies during image build, not on the device or at service request time. A Python SDK or Monty engine is deferred unless explicitly needed; the HTTP OpenAPI contract remains available to Python consumers.

## 4. Server, installation and operating modes

**S-01.** `smush serve` starts a Go HTTP server, SQLite migrations, scheduler and embedded admin UI. Default bind `127.0.0.1:8080`; devices require explicit LAN bind/TLS configuration, e.g. `--listen 0.0.0.0:8443 --tls-cert ... --tls-key ...`. `smush dev` starts local serve + project watcher; `smush dashboard` prints/opens local console URL. `--no-open` works in headless environments. No separate Node process required to run released server; Vite build output embedded via `go:embed`. Development uses Vite with explicit proxy and origin rules. Build native binaries for Linux amd64/arm64, macOS arm64/amd64 and Windows amd64 subject to toolchain testing; Docker Linux image is nonroot with persistent data mount, read-only root where practical, graceful shutdown, readiness and health checks.

**S-02.** Use XDG config/data/cache paths on Linux, platform-appropriate directories on Apple/Windows. `SMUSH_HOME` or explicit flag overrides for containers/test. Config: server settings (nonsecret). Data: SQLite, secret ciphertext, signing key storage, encrypted backup metadata, content objects, job state. Cache: build cache and downloaded dependencies only; deleting cache must never delete enrollment or application state. File permissions restrictive; startup acquires single-writer instance lock. Do not assume an embedded DB is safe on arbitrary network filesystems. Use transactional migrations, foreign keys, WAL and busy timeout, documented backup procedures.

**S-03.** Single-admin auth: initial setup through loopback CLI with random one-time bootstrap token; do not ship default passwords. Remote administration requires TLS plus configured administrator credentials (Argon2id password hash or established external auth adapter), secure HttpOnly SameSite cookies, CSRF protection and session expiry; local CLI uses protected scoped token file or OS-authenticated local socket where supported. Separate scopes for dev, deploy, read logs, backend admin, vault, and device management. CLI agent credentials should be scoped to selected apps and operations; require admin approval for new device, permission escalation, destructive restore, backend network expansion and OCI privileged changes. V1 no public registration.

**S-04.** Direct home LAN is first deployment mode. Accept explicit `https://10.0.0.54:8443` or DNS host. Use a certificate with proper SAN, trusted CA or deliberate authenticated pin enrollment; never accept arbitrary certificate errors. Offer a dev-only, explicitly enabled no-real-secret HTTP mode with conspicuous warning and no privileged enrollment or production data; release build rejects it. Apple ATS/local network settings and Android cleartext policy must be narrow and tested. iOS local-network permission description; watchOS privacy behavior differs. Provide `smush doctor network` checking bind, IP, port, DNS, TLS, firewall hints and health URL; no claims about firewall unless measured. Test watch on same Wi-Fi with phone connected and with phone unavailable, different networks, disconnect and reconnect. Router isolation, routing, VPN forwarding, certificate trust and watch reachability are hardware gates. Public HTTPS reverse proxy supported, Tailscale on phone documented only; no guarantee phone VPN reaches watch. No discovery required; optional Bonjour after V1. APNs remote notifications deferred unless separately configured; foreground polling and native local notifications for known results suffice for V1.

## 5. Enrollment, device identity and authorization

**A-01.** Device generates P-256 key pair before enrollment using CryptoKit/Keychain on Apple, Android Keystore on Android; use hardware-backed key when available and explicitly record fallback. Private key never sent to server, JS, logs or backup. Device stores server origin, server signing trust root, key handle and scoped session credential in trusted native storage. Browser preview uses separate ephemeral identity, no ability to impersonate a physical device.

**A-02.** Pairing is inspired by RFC 8628 (device authorization) and RFC 9449 (DPoP); use maintained JOSE/OAuth primitives and documented profile rather than homegrown crypto. Flow: enter URL; establish TLS/server trust; POST device public JWK, device label, platform, runtime version and nonce; server returns high-entropy opaque device code (>=128 bits), short four-word user phrase sampled uniformly from a vetted word list, expiry five minutes and polling interval five seconds. Only hash opaque codes and normalized phrase in DB; no plaintext phrase in logs. Limit concurrent sessions, rate-limit per client and globally; enforce single-use and expiry transactionally. CLI `smush pair <words>` or web console displays pending device metadata and public-key fingerprint; administrator explicitly approves or denies. QR pairing on iPhone is optional convenience using a short-lived token, not a long-lived secret. Watch uses word phrase; no camera assumed.

Device polls with proof of private key possession, receives a short-lived access token and rotating refresh token bound to key thumbprint after approval. Use DPoP proofs with method, URI, iat, jti and access token hash as appropriate, algorithm allowlist ES256, replay cache, server nonce where needed, bounded skew and refresh reuse detection. Validate exact origin and token audience; never follow redirects with credentials to another origin. Key-bound tokens do not replace TLS. Specify full request/response and conformance fixtures in OpenAPI. If implementing a restricted first-party profile, label it accurately; do not claim full OAuth compliance without testing. Enforce revocation at every online request. Device deletion does not automatically erase offline cached data; document this limitation and provide local wipe.

**A-03.** Deployment signing is distinct from enrollment keys. Server owns Ed25519 release-signing key, with public key pinned during trusted enrollment. Sign RFC 8785 canonical manifest bytes (or maintained equivalent tested across languages), detached signature and key ID. Verify before parsing/activating untrusted bundle; strict schema, size limits and hash verification for every object. Signing key rotation via old-key-signed new trust metadata or explicit re-enrollment, not silent trust-on-first-use after rotation. Prevent replay/downgrade: monotonically increasing deployment sequence separate from generation number, explicit rollback is a new authorized deployment sequence. Local recovery may select previously verified cached release regardless of server sequence but must not reset sequence or permission state.

## 6. Persistent resource model

Control database contains metadata only; user app data and backend app DBs are separate namespaces. Recommended tables (define migrations, unique indexes, foreign keys, retention and transactions):

| Resource | Key fields / invariants |
|---|---|
| servers | stable server UUID, protocol version, trust metadata |
| administrators, sessions | auth metadata, expiry, scopes; no plaintext passwords |
| devices, device_keys | UUID, platform, key thumbprint, status, last seen, runtime features |
| enrollments | code hashes, pending key, expiry, state, approval audit |
| apps | immutable ID, slug, display name, source/project association, status |
| generations | app ID, monotonic generation, parent, manifest hash, creator, created time |
| deployments | device ID, app ID, sequence, desired generation, observed state, timestamps |
| grants | app/device/capability scope, constraints, decision, revoke time |
| secret_refs | opaque reference, owner, allowed connections, version, no plaintext |
| connections | named endpoint, method/path/host constraints, credential reference |
| jobs | app, type, idempotency key, state, attempt, lease, result object |
| app_backends | app, generation, driver, health, resources and endpoint routing |
| objects | SHA-256, size, type, ref/retention metadata |
| snapshots | manifest and selected data backup refs, created time |
| audit_events | append-only event sequence, actor, action, redacted context |
| debug_sessions | scoped device/app, expiry, explicit approval, status |

Use UUIDs for identities; slugs only human convenience. UTC ISO 8601 on wire. Idempotency keys scoped to caller, app and operation; same key/different payload returns conflict. Audit administrative changes, denied grants and deploy/rollback actions without storing secret payloads. SQLite transaction coordinates metadata; store content using temp-file write, fsync and atomic rename before committing refs. Garbage collect only unreferenced objects after grace period and never evict recovery releases or pending jobs. Reconcile orphan files after crash.

## 7. App projects, build and release format

**B-01.** Apps use normal project directories and lockfiles. Example:

```text
idea-inbox/
  smush.toml
  package.json
  pnpm-lock.yaml
  src/main.tsx
  src/launcher.tsx             # optional
  backend/handler.ts          # optional
  migrations/001.sql          # optional; restricted to app DB
  assets/icon.png
  tests/
  AGENTS.md
```

```toml
schema = 1
id = "com.example.idea-inbox"
name = "Idea Inbox"
entry = "src/main.tsx"
entry_kind = "react"
targets = ["watchos", "ios", "android", "preview"]
minimum_runtime = "1.0.0"
capabilities = ["storage.local", "voice.dictate", "jobs.submit"]
[backend]
kind = "wasm-js"
entry = "backend/handler.ts"
[storage]
schema_version = 1
```

**B-02.** Compile via esbuild Go API to a deterministic UTF-8 JS bundle targeting a tested ECMAScript level; no Node builtins, native addons, unrestricted dynamic import, eval of fetched modules, or on-device package install. Bundle React, custom renderer and compatible pure-JS packages; pinned host SDK facade is resolved by build plugin. Use `platform=neutral`, explicit supported module format (initial IIFE with controlled bootstrap and single export), no arbitrary esbuild project plugins. Analyze metafile for dependencies/import restrictions. Dependency preparation is explicit (`smush deps install`), lockfile required, frozen install, lifecycle scripts disabled by default; pinned pnpm runs in a limited build environment, with a frozen lockfile and lifecycle scripts disabled unless explicitly allowlisted and isolated. Network registry access is a separate approval. Runtime checks remain authoritative: static analysis does not prove sandbox safety. Source maps private/local debug only. Build locally or from authorized registered source path, never take arbitrary host path from a remote request. Server should support deploy of prebuilt validated bundle; CLI `build` may need package manager, but serving/installing prebuilt release must not.

**B-03.** Release manifest example (illustrative hashes/signatures omitted):

```json
{
  "schemaVersion": 1,
  "appId": "com.example.idea-inbox",
  "generation": 12,
  "parentGeneration": 11,
  "runtimeRange": ">=1.0.0 <2.0.0",
  "sdkVersion": "1.0.0",
  "uiProtocolVersion": 1,
  "targets": ["watchos", "ios", "android", "preview"],
  "entryKind": "react",
  "entryObject": "sha256:<64-hex>",
  "assets": [{"path":"icon.png","hash":"sha256:<64-hex>","bytes":2048}],
  "requestedCapabilities": ["storage.local", "voice.dictate"],
  "storageSchemaVersion": 1,
  "backend": {"kind":"wasm-js","object":"sha256:<64-hex>"},
  "createdAt": "2026-12-03T00:00:00Z"
}
```

Hash canonical unsigned manifest, store signature separately. All objects content-addressed. Reject path traversal, symlinks in extracted assets, duplicate logical paths, decompression bombs, unsupported versions and oversized payloads. Build/dev logs include actionable source locations. Initial limits proposed: 2 MiB uncompressed watch JS bundle, 10 MiB phone bundle, 10 MiB watch assets total; tune based on hardware. Reproducibility test builds same source twice and compares content hashes; timestamps kept out of bundle or normalized.

**B-04.** Deployment pipeline: build → validation → immutable generation → sign → stage to approved device/app → client downloads/verifies objects → checks capability grants and compatibility → stages local DB migrations or blocks → boots candidate → renderer ready signal + smoke test → atomically switch active pointer → acknowledge observed generation. Status values queued/downloading/blocked/activating/healthy/failed/rolled_back. Server stores desired vs actual, never reports success until device ack. A failed or incompatible bundle leaves prior working app intact. Use a foreground sync action and polling; no always-on socket assumption on watch. Rapid reload is limited to explicit preview sessions or an explicitly selected development device, with same signature/permission rules and no unsigned executable bypass. There are no named release channels in V1. Server debug session cannot modify recovery chrome.

### 7.1 Application settings contract (P0)

**CFG-01.** Applications can declare named nonsecret configuration inputs and references to existing credentials/connections. Use a versioned JSON Schema subset for object, string, number/integer, boolean, enum, required fields, defaults, length/range and nested groups. TOML manifest references `config.schema.json`; keep actual per-install values in the control plane, never in a source repository by default. Separate configuration schema, defaults, validated instance values and secret bindings. Admin console renders accessible forms and CLI supports `smush config schema APP_ID --json`, `smush config get APP_ID --device ID --json`, `smush config set APP_ID --device ID --file values.json --dry-run` then explicit apply. Effective precedence: schema defaults → server app values → allowed device-specific values; V1 no arbitrary env override from JS. Secret fields store an opaque reference, not plaintext; server injects them only into approved broker calls or explicitly trusted backend workloads. Render invalid/missing config as actionable setup, not a crash. Use `config.get()` in the device SDK to retrieve only the app's nonsecret effective values and opaque alias bindings. Treat a config change as a versioned record with diff/rollback, validated against the active app schema. Never roll back credential revocation. Device caches last validated nonsecret config for offline use; revocation/expiry policy controls sensitive actions. Test cross-app isolation, malformed values, offline reads, backward incompatibility and secret redaction. No marketplace or general app import/export needed.

## 8. JavaScript runtime and native UI protocol

**R-01.** Use QuickJS (or QuickJS-NG only if spike justifies it) on all native clients; pin identical engine semantics where practical. The Apple watch spike may adapt `react-watchos` after reviewing license, API stability and threat model. Do not simply expose its entire host API. Keep engine adapter separate from SwiftUI/Compose. Android uses a maintained JNI binding if compatible, otherwise minimal shared C shim; browser runs a WASM QuickJS VM in a worker. JS engine is not a complete security boundary against memory-safety defects; treat native engine patches and sandbox escape tests as release requirements.

Each active app instance has a separate JSRuntime and context, single serial execution queue, bounded heap and stack, interrupt deadline, bounded pending promises/timers, message and output quotas, deterministic cleanup on suspend/unmount/reload. Do not call engine concurrently; bridge UI updates to main thread. Host functions do not block VM on network. Process QuickJS pending jobs with deadline. No QuickJS `std`/`os` modules, native dynamic module loader, filesystem/network globals, raw pointer access or unrestricted native reflection. Provide controlled timers, Date, TextEncoder/Decoder and other explicitly tested JS APIs. `fetch` is not raw browser fetch; if exposed, it routes only through approved connection broker. No assumption Node or browser DOM is available. Interrupt infinite loops, bound host callbacks, limit render/event rate, reject cyclic or oversized bridge data. Cleanly cancel pending host work on app exit. Never load native code from releases.

Provisional runtime budgets: watch 16 MiB JS heap, phones 32 MiB, 512 KiB JS stack; 100 ms synchronous event slice, 2 s startup budget, max 256 pending calls, max 500 rendered nodes (watch) / 2,000 phones, max 256 KiB serialized tree (watch). Test these values and change only with documented measurements. Asynchronous requests get separate deadlines; cancellation does not imply external side effects were undone. Avoid timers when suspended. Keep one active app runtime per watch; phone also starts with one. App state persists only through SDK, not implicit JS heap snapshots.

**R-02.** Define a renderer-neutral protocol with full-tree commits in V1 (incremental patches later). Tree is strictly validated, IDs stable per mounted node, event handlers represented by opaque tokens, never interpreted as code. Example:

```json
{
  "protocol": 1,
  "instanceId": "instance-uuid",
  "revision": 7,
  "root": {
    "id": "n1", "type": "VStack", "props": {"spacing": 8},
    "children": [
      {"id":"n2","type":"Text","props":{"text":"Idea Inbox"},"children":[]},
      {"id":"n3","type":"Button","props":{"label":"Capture idea","accessibilityLabel":"Capture idea","onPress":"h9"},"children":[]}
    ]
  }
}
```

Host dispatches `{instanceId, revision, nodeId, eventType, handlerId, payload}`; reject stale instance/revision or unsupported event, cap payload. Native focus and input state maintained with stable keys. Validate types, enums, style ranges, max depth 32, child counts, asset refs and property allowlist. All invalid input produces structured error and safe fallback; no app may present arbitrary OS system dialogs, hide native security cues or mimic approval screens outside the sandbox. Ensure screen-reader labels, Dynamic Type/font scaling, reduced motion, native touch target sizes, scrolling, focus/keyboard, safe areas and watch Digital Crown support where applicable.

**R-03.** Core primitives: Screen, VStack, HStack, ZStack, ScrollView, Text, Button, Icon (platform-mapped stable names), Image (bounded assets), List (bounded/virtualized), Divider, Spacer, TextInput, Toggle, Picker, Slider, Progress, NavigationLink, Modal and EmptyState. Restrict arbitrary styles to portable design tokens, color, text alignment, font size/style, spacing, padding, corner radius, flex/alignment. Add `platform`/`screenClass` and `capabilities.status` for responsive layouts. Unsupported primitives render explicit diagnostics in dev and safe fallback in production; never silently claim feature parity. Watch native UI respects wrist constraints and Digital Crown scrolling. React renderer uses stable host nodes, reconciler pinned to React version, deterministic commit/event test fixtures. Raw JS can build a tree with `ui.mount(tree)` and register handlers without React. SDK must not depend on JSX or React.

**R-04.** Capability bridge: `call(method, args, requestId)` returns typed asynchronous result; standardized error `{code,message,retryable,details?}`; no raw secrets in details. All calls validate app identity from trusted host context, not from JS arguments; enforce grant, platform capability, rate, origin and quota. Context includes app/device/generation, but caller cannot forge it. JS events delivered only to owning instance. Use generated schemas and common fixtures to keep Go, TypeScript, Swift and Kotlin compatible. Provide app lifecycle `onStart`, `onResume`, `onSuspend`, `onStop`; these are best-effort, not guaranteed on kill. Persist important data before acknowledgement.

## 9. SDK contract and immutable host functionality

**K-01.** SDK namespaces (names proposed but stabilize before V1; all async except static metadata):

| Namespace | V1 functions |
|---|---|
| `device` | `info()`, `capabilities()` (minimal nonidentifying platform/device class) |
| `capabilities` | `describe`, `status` (safe capability metadata and effective availability) |
| `config` | `get()` (nonsecret validated per-install settings and safe aliases) |
| `ui` | `mount(tree)`, event registration, alert/toast within app |
| `navigation` | `push`, `pop`, `replace`, `openApp` (launcher permission) |
| `apps` | `listInstalled()` (launcher permission; no private app data) |
| `storage` | `get`, `set`, `delete`, `keys`, `transaction` (app-scoped KV) |
| `db` | `collections`, `createCollection`, `query`, `insert`, `update`, `delete`, `transaction` |
| `files` | `read`, `write`, `list`, `remove` in app-private sandbox; relative paths only |
| `voice` | `dictate(options)`, `record(options)`, `transcribe(recording, provider)` |
| `connections` | `list()` (safe aliases), `request(alias, {method,path,query,body})` |
| `backend` | `request({method,path,body,idempotencyKey})` to own backend |
| `jobs` | `submit`, `get`, `list`, `cancel` (own app only) |
| `ai` | `chat`, `models` (configured provider aliases; bounded input/output; optional) |
| `outbox` | `enqueue`, `status`, `retry` (own app only) |
| `haptics` | `play(pattern)` (bounded patterns) |
| `notifications` | local notification request, OS permission, rate limits |
| `permissions` | `status`, `request` (native approval, cannot grant itself) |
| `log` | `debug/info/warn/error` (bounded, sanitized, app-scoped) |

Server-only admin operations such as creating secrets, modifying grants, enrolling devices, and deploying or restoring generations are CLI/control API functions, never general app SDK functions. Apps can request user-initiated selection of an earlier release via native management, not alter signed trust data. Keep optional features detectable, return `UNAVAILABLE`, `DENIED`, `OFFLINE`, `QUOTA`, `TIMEOUT`, `INVALID_ARGUMENT`, `CONFLICT`, `STALE_REVISION`, `INCOMPATIBLE`, `INTERNAL` consistently.

**K-02.** Immutable native shell owns server pairing, server trust, key storage, permissions, data export/wipe, app registry, emergency launcher, safe mode, local release rollback, mic entry, native diagnostics, sync and offline outbox status. Custom launcher is a designated app with only `apps.listInstalled` and `navigation.openApp` added; no cross-app DB or secret access. User may hide visible launcher controls but not recovery. Provide a trusted native menu reachable from every normal screen and startup before loading JS; test an explicit safe-mode button/launch route that is not dependent on custom UI, gestures intercepted by app, or a server. Prefer persistent native toolbar/menu with user-configurable placement and an App Intent/complication for voice/recovery where supported; hidden chrome requires a tested alternative, not an assumption about hardware gestures. If launcher crashes, show native app list. If server is down, permit cached apps and local rollback. If device credentials are lost, provide explicit re-enrollment and explain data consequences.

**K-03.** Local data: SQLite via a small abstraction (Apple SQLite/GRDB if compatible, Android SQLite/Room or direct adapter), one physical DB per app namespace plus separate trusted host DB. Collection API validates fields, indexes and query expressions; parameterized operations, no untrusted SQL identifiers without validation. V1 support typed scalar/JSON fields, primary key, filters, ordering, limit and pagination, atomic writes. Dynamic collections are versioned; destructive changes require migration preview/confirmation. No arbitrary attach, extension loading or filesystem paths. Files and records remain private across apps; initial quotas watch 20 MiB per app, phones 100 MiB (measure and adjust), explicit warnings and export. Store data encrypted by OS storage protection where available; do not claim application-level encryption unless implemented and tested. Secret values never in app database. SQLite migration candidate uses consistent backup; no silent destructive rollback. If old code incompatible with new data, offer backup branch/restore with user consent or safe mode.

### 9.1 Example app

```tsx
import React from 'react';
import { Screen, VStack, Text, Button } from '@smush/react';
import { voice, db, jobs, haptics } from '@smush/sdk';
export default function IdeaInbox() {
  const [status, setStatus] = React.useState('Ready');
  async function capture() {
    const result = await voice.dictate({ mode: 'capture' });
    if (result.cancelled) return;
    const id = await db.insert('ideas', { text: result.text, status: 'captured' });
    setStatus('Saved');
    await haptics.play('success');
    // SDK handles offline queue; acknowledgement is not remote completion.
    const job = await jobs.submit({ type: 'research', input: { ideaId: id, text: result.text }, idempotencyKey: id });
    setStatus(job.state === 'queued_local' ? 'Saved; queued offline' : 'Submitted');
  }
  return <Screen title="Ideas"><VStack><Text>{status}</Text><Button onPress={capture}>Capture idea</Button></VStack></Screen>;
}
```

Starter must define the `ideas` collection and job handler, handle exceptions and avoid duplicate submission. This snippet illustrates public API, not completed implementation.

### 9.2 SDK package boundaries and supported development models

**SDK-01.** Packages are a developer-facing contract rather than direct native APIs. `@smush/protocol` holds schema-derived types and constants. `@smush/sdk` exposes portable capabilities and uses a narrow injected bridge provided by `@smush/runtime`. `@smush/ui` exposes framework-neutral typed nodes, registration/disposal of event handlers and mounting. `@smush/react` wraps those same nodes using the pinned React renderer, with typed props, hooks and stable keys. `@smush/preview` owns the trusted browser renderer and isolated guest VM; never expose its privileged host internals in app bundles. `@smush/server` offers typed HTTP/job handlers for the sandboxed backend context, which is a different capability set from device SDK. `@smush/client` is a trusted Node-side control API client, not an app-runtime dependency. `@smush/testing` provides deterministic test-only fixtures and capability fakes; prevent accidental inclusion of privileged testing hooks in deployed apps. `@smush/create-app` wraps the Go scaffold contract rather than creating an independent generator; `@smush/a2ui` is an optional interoperability adapter.

Enforce dependency direction: protocol has no runtime dependencies on SDK/UI/React; SDK and UI depend only on protocol and the narrow guest bridge contract; React depends on UI, never the other way round. Runtime owns bootstrap, isolation, event pump and host RPC. TypeScript packages are ESM source with explicit `exports` and declaration files, compiled separately for Node tooling and portable guest bundle inputs. App entrypoints are ordinary JS or TS (JSX/TSX optional). No DOM, React DOM, Node globals, arbitrary browser APIs or native React Native components are promised in the portable client runtime. Type-check and bundle via explicit entrypoint; do not infer an entire project's capabilities from imports. Use the same compiled guest artifact across targets where the manifest supports them; runtime feature detection handles divergence. Ensure only one copy of React per bundle.

**SDK-02.** `@smush/ui` owns the framework-neutral mounting API; any `ui` convenience export in `@smush/sdk` must delegate to that same contract. Support both React and raw JS as first-class, tested models. The public API below is proposed and must be finalized with compile-checked examples, not silently renamed by each client. Add `config.get`, `device.capabilities`, `capabilities.describe` and `capabilities.status` to the namespace inventory above. Framework-neutral tree API uses typed constructors, validated node props and explicit disposal. Illustrative raw TS (no React):

```ts
import { ui, node } from '@smush/ui';
import { storage } from '@smush/sdk';

export default async function main() {
  let count = (await storage.get<number>('count')) ?? 0;
  const root = ui.createRoot();
  async function increment() {
    const next = count + 1;
    await storage.set('count', next);
    count = next;
    render();
  }
  function render() {
    root.render(node('VStack', { spacing: 8 }, [
      node('Text', { text: String(count), key: 'count' }),
      node('Button', { label: 'Increment', onPress: increment, key: 'increment' }),
    ]));
  }
  render();
}
```

Functions are registered into an instance-local handler table and converted to opaque tokens before crossing the wire; stable callback disposal and stale event checks are required. Serialize handlers for repeated taps where appropriate. No native code from the app. The manifest declares `entry_kind = "script"` or `entry_kind = "react"`; default to script for `.ts`/`.js` and React for generated `.tsx` templates, but record it explicitly. The runtime invokes an exported async main function for script entrypoints and mounts an exported React component for React entrypoints; neither requires top-level `await` in the IIFE bundle. Test both in M2. Supply equivalent React counter and non-UI backend job examples. No continuous headless JavaScript on suspended mobile apps; durable headless work runs as server jobs. Custom rendering frameworks can later target the same UI protocol without depending on React.

### 9.3 Capability registry and typed host bridge (P0)

**SDK-03.** Establish one canonical machine-readable registry in `protocol/capabilities/`. Each method specifies ID (`voice.dictate`, `storage.get`), owning grant ID, major contract version, supported targets, execution location (device/server/preview), input/output JSON Schema, structured errors, offline behavior, timeout, resource limits, sensitivity and user-consent requirements, side effects/idempotency, examples, availability conditions and deprecation metadata. Specify whether a method is query, mutation or user-interactive. Use checked-in JSON Schemas as canonical inputs and generate TS types/validators, Go binding metadata, Swift/Kotlin wire types where practical, test vectors, human docs and an agent-friendly compact JSON catalog. OpenAPI remains the source of control-plane HTTP schemas; cross-reference shared schemas and detect drift. Use a deterministic generation command and fail CI on stale output. Do not introduce a second handwritten definition of the same wire contract. Unknown capability or incompatible version must fail closed.

Example registry record (abbreviated, illustrative):

```json
{
  "id": "voice.dictate",
  "version": 1,
  "grant": "voice.dictate",
  "targets": ["watchos", "ios", "android", "preview"],
  "location": "device",
  "interaction": "user-initiated",
  "offline": "platform-dependent",
  "inputSchema": "voice.dictate.input.v1.json",
  "outputSchema": "voice.dictate.output.v1.json",
  "errors": ["DENIED", "UNAVAILABLE", "TIMEOUT"],
  "sensitive": true
}
```

Return discoverable statuses for `supported`, `configured`, `granted`, `online`, `available` and reason codes rather than one ambiguous boolean. Availability is evaluated by trusted host, not app-supplied claims; OS permissions can change after discovery. Native implementation uses a registry of handlers with separate platform permission checks and common validation. Server broker performs authorization independently; client-side grant checks never replace it. Expose only safe feature metadata and current app scope to guest; the administrative CLI can see broader capability matrices with scoped credentials. Extend methods with new versions or optional fields, not breaking semantic changes hidden under existing version numbers. Keep previous compatible app bundles functional; incompatible protocol/required SDK versions block activation with an explicit diagnostic and recovery option.

**SDK-04.** Async bridge request/response envelope: `{v, requestId, method, methodVersion, args}`; trusted host attaches app/device/generation/instance context out-of-band. Response exactly once logically: `{v, requestId, ok: true, result}` or `{v, requestId, ok: false, error: {code, message, retryable, details?}}`. Use JSON-compatible data only; dates as UTC strings, binary as opaque app-owned handles (bounded read/write), numbers within documented interoperable range; reject NaN/Infinity, cycles, oversized payloads, and unknown sensitive fields. Distinguish user cancellation (typed success union or CANCELLED consistently per method) from denied capability and retryable transport error. Promise settles on every path, including timeouts, app destruction and provider cancellation; reject late responses to replaced instances. Do not retain JS function pointers across runtime shutdown. Event subscriptions have IDs, bounded buffer, sequence and unsubscribe; no arbitrary cross-app messages in V1. Per-call permission checks, execution budgets, and context propagation are required. Expose cancellation via portable request handle/AbortSignal only if the chosen guest polyfill is tested; external mutations still require idempotency. Test serialization across Go/TS/Swift/Kotlin and preview/native parity using golden fixtures.

**SDK-05.** Capability expansion strategy: first release implements the concrete namespaces in §9; future camera, location, motion, Bluetooth, health, contacts/calendar, NFC, advanced notifications and canvas/drawing are optional, platform-dependent candidates, not promised or silently granted. Define a registration interface for compiled native modules and mock providers now; actual third-party Swift/Kotlin extension tooling is deferred. User-built native extensions must be compiled into their personal host, not dynamically downloaded. React is not privileged. A future canvas can be a bounded native component with drawing command validation and gesture events; no unrestricted GPU/network access. Keep module registry extensible without dynamically trusting third-party native binaries. Always retain immutable recovery entry point.

### 9.4 SDK development, documentation and compatibility gates (P0)

**SDK-06.** Produce `docs/sdk/` with generated capability reference, supported device matrix, component props/events, error and cancellation semantics, offline behavior, complete small examples, dependency compatibility guide, and migration notes. Generated `.d.ts` files are consumable by editors and agents; include JSDoc for all public methods, no `any` in public wire types unless documented. Generate the compact agent catalog from the same schemas, with filters by capability, target and version. Include commands in §17 and the installed skill; every starter demonstrates only implemented capabilities. Developer documentation explicitly distinguishes device, sandbox backend and trusted admin environments. Local package kit and docs available without internet; no need to ask an LLM to guess signatures.

**SDK-07.** Test SDK facade with injected mock bridge, registry validation and golden request/response fixtures; React reconciler tests for state updates, keyed nodes, unmount, error boundaries, stale handlers and event disposal; raw JS fixture demonstrates same protocol and runs with no React imports. Browser preview uses same bundle, mocked platform capabilities, deterministic clock/provider fixtures and real UI event dispatch. Add conformance runner for native implementations with fixture IDs and actual per-platform status, permission denied/unavailable, malformed args, offline, timeouts, abort, instance teardown, quota, migration, and version mismatch. `@smush/testing` must never falsely represent a mock as native hardware evidence. Fail build if generated docs/types differ from canonical schemas or advertised target matrix contradicts test results. Set test budgets by watch hardware evidence, not desktop success.

## 10. Voice, providers and durable thought capture

**V-01.** Two paths: native system dictation via supported text input APIs; explicit microphone recording via native APIs then upload audio to configured OpenAI-compatible transcription endpoint through server. Do not assume Apple native dictation exposes raw transcript streaming or works offline on every device; test native UI and hardware. Android uses system recognizer where supported and audio recorder fallback. On iOS/watchOS use AVFoundation or supported watch recording API and microphone usage description. Native prompt must clearly identify active recording, duration, stop/cancel. No background recording or always-listening mic. No custom activation claims until tested. User can choose native, remote, or fallback, independently of LLM provider. Start with short recorded clips (e.g., max 120 s, 10 MiB) and server multipart transcription adapter; verify actual supported formats and endpoint compatibility. Explicit consent to send audio/text to provider. Do not silently switch local-to-cloud. Retain audio only until successful transcription or configured retention, with deletion control.

**V-02.** Native capture flow: open app/complication → start or present dictation → stop/done → persist original transcript or audio locally with UUID → haptic and truthful acknowledgement → submit configured action or job → user leaves. Distinguish recorded, saved, queued, server accepted, complete, failed. Cancellation never records data unintentionally. Offline native dictation unavailable? Offer local audio capture and deferred transcription or typed input. If storage full, report not saved before haptic. Test cold launch, failed transcription, airplane mode, duplicate retry, process kill between capture and dispatch, revoked permission and unreachable endpoint. Target ≤2 intentional actions to start capture when app already configured, but report actual interaction count for complication and OS permissions. No live voice conversation required.

**V-03.** Server provider registry: named LLM (base URL, model, credential ref, optional headers, timeout) and STT (base URL, model, credential ref, audio constraints); optional separate TTS later. Use OpenAI-compatible `/v1/chat/completions` and `/v1/audio/transcriptions` with documented base URL normalization and allowlisted request shape; endpoint compatibility is probed, not assumed. Support bounded streaming when supported via server and phone; watch V1 may use bounded response/poll. Models need not support tool calls; expose capability flags. AI responses treated as untrusted text/JSON; do not automatically grant privileges or run model outputs. Provider credentials never sent to JS or device by default. Self-hosted aliases for local models and remote providers. Provide fake deterministic LLM/STT adapter for CI and starter demos; live integration opt-in. Apple Foundation Models optional future adapter, not dependency.

## 11. Secrets, network, permissions and security model

**SEC-01.** Vault in server, encrypted at rest using reviewed AEAD (AES-GCM or XChaCha20-Poly1305) and random nonce per record. Use OS credential store if available or a master key mounted as restricted file/env bootstrap for containers; document that key and ciphertext on same host do not protect against root. Separate key backups from encrypted data; rotate keys and individual secret versions; never log key material. Web UI masks values after entry; default no plaintext retrieval. `smush secrets set` takes stdin or protected file, not value in shell args. Secrets attached to named connections or server workloads with explicit app grants; app/device-specific scopes may narrow grants. If future device-local secret necessary, store in native Keychain/Keystore and inject into native request broker; never hand raw value to app JS. Cache grants with explicit expiry; revocation enforced online and at next sync; offline permissions may allow local only, not secret access/network.

**SEC-02.** Connections registry: scheme, normalized origin, permitted path prefixes/methods, credential injection rule, size/time limits, TLS mode, redirect policy, optional approved IP ranges. Deny raw arbitrary network requests by default; administrator can explicitly allow private LAN endpoints for homelab use. SSRF defenses: reject unapproved hosts, loopback/link-local/cloud metadata by default, normalize/resolve target, prevent DNS rebinding with validated dialing, no redirect escape, validate path traversal and encoded variants, remove user-supplied auth/host headers, no default proxy inheritance to unknown targets. Response limits and redaction; do not forward admin cookies/tokens. Separate per-app quotas and log safe metadata. A signed app is still untrusted; signing proves source/integrity, not safety. Prompt injection from models/web cannot authorize new connections.

**SEC-03.** Capability grant matrix is intersection of signed requested capabilities, server app/device grant, local user consent, platform permission and runtime policy. Default deny. Grant details include scope, max rate/size, expiry and approval audit. Admin can revoke, inspect denied calls, view which app uses what. Native sensitive actions (mic, notifications) require OS permission plus platform grant. UI previews use fake providers/storage and no real secret or service access by default; live mode requires scoped explicit approval.

**SEC-04.** Threat model must cover malicious generated code, vulnerable packages, JS engine escape, compromised server, stolen device, replayed token, expired pairing, downgrade attacks, SSRF, container escape, cross-app leakage, XSS/CSRF, log leakage, debug misuse, zip bombs and disk exhaustion. Native server trust root cannot be changed by JS. Browser admin origin must never execute user code: preview runs sandboxed iframe on separate opaque or dedicated origin plus worker, narrow validated postMessage bridge, no admin cookies/credentials, no broad CORS. CSP disallows unintended network and scripts. Control-plane UI renders text not HTML from apps. Maintain SECURITY.md, dependency updates, vulnerability scan and documented recovery. Any critical/high unfixed trust-boundary finding blocks release.

## 12. Optional backends and asynchronous jobs

**BE-01.** Define a driver interface `Validate`, `Prepare`, `Start`, `Health`, `Invoke`, `Stop`, `Logs`, `SnapshotMetadata`, `Cleanup` with cancellation and quotas. App manifests select `none`, `external`, `wasm-js`, or `oci`. Routing is `appId/generation` bound to caller, not an unauthenticated public arbitrary reverse proxy. Health and generation changes separate from client JS; version compatibility and rollback metadata mandatory. V1 backend requests are JSON with bounded body; arbitrary TCP, long-lived streaming and public inbound webhooks deferred. External service is configured connection, not managed process. Do not embed PocketBase; apps can use it as external or OCI service if desired.

**BE-02.** Lightweight sandbox is QuickJS compiled to WASM with a documented small C/Go ABI in wazero. The Vercel QuickJS-WASI package is a reference, not a drop-in Go library. First spike proves compile, module instantiate, JS eval, host function bridge, promise handling, quotas and termination from Go. Pin compiler, engine and module hash; no WASI filesystem/network mounts or inherited environment by default. Set wazero memory pages, context-cancellation close behavior, wall time and concurrent invocation limits; also QuickJS heap/stack/interrupt. If no safe async integration initially, use explicit bounded synchronous guest functions with a capability call/resume protocol and document limitations rather than granting WASI sockets. Instantiate fresh guest per invocation or isolate state rigorously; all persistence via scoped host DB. Pure JS/TS dependencies bundled at build, no Node APIs or runtime `npm install`. Handler export `handle(request, context)` returns serializable `{status, headers, body}`; filter response headers. Example `POST /notes` writes app-scoped server DB and returns ID. Default budgets: 32 MiB WASM memory, 2 s CPU/5 s elapsed handler, 1 MiB request/response, configurable by admin with hard max. Long research runs as durable job steps, not unlimited HTTP execution. Monty is deferred; ordinary Python with dependencies belongs in OCI or external service.

**BE-03.** Optional OCI adapter: use an existing rootless Podman-compatible CLI/API first on Linux (validate versions). Do not require Docker for base server. Never auto-mount host Docker socket in Smush container; document separate least-privilege worker or explicit rootless socket deployment, with risks. Image pinned by digest, no privileged mode, no host PID/network, no host path mounts except controlled app data, drop capabilities, no-new-privileges, read-only root where possible, bounded CPU/memory/pids/disk, nonroot user, isolated network with egress deny by default. Provide per-app service data volume and internal routing; no automatic exposed host ports. Image build is separate explicit action, not arbitrary unreviewed Dockerfile execution inside server process; use existing build pipeline with dependency approval. OCI containers share kernel; do not advertise strong multi-tenant isolation. Consider gVisor/microVM later. If runtime not installed, return actionable `UNAVAILABLE`; no fallback to unsandboxed host execution. Test image start/health/request/stop, policy denial, resource limits, cleanup, rollback and failure. Optional adapter shipping V1 means runnable/tested when supported host exists, not a placeholder.

**J-01.** SQLite durable job queue: enqueue transactionally with idempotency key, type, payload object, owner, generation, max attempts, timeout, scheduledAt. States `queued`, `running`, `succeeded`, `failed`, `cancel_requested`, `cancelled`, `unknown_outcome`. Worker claims atomic lease, heartbeats, reclaims expired leases, bounded retry/backoff with jitter. At-least-once, not exactly-once; external effects require idempotent downstream API or human reconciliation. Never automatically replay ambiguous side effects. Persist result/artifact refs, timestamps and sanitized error; client may poll, cancel cooperatively and inspect. Jobs can finish with device offline. Job engine supports a starter registered handler and an approved external research endpoint; do not claim full autonomous research agent unless supplied backend implements it. Graceful shutdown and restart recovery tested.

**J-02.** Client outbox: persist UUID, app ID, pinned target, logical operation, payload, idempotency key, attempts, nextAttemptAt and status before returning saved. Foreground sync and supported OS background transfers best-effort; no permanent WebSocket or always-running watch JS. Never silently send queued requests under a different account/server. Revoked grant blocks queued request. App update does not rewrite queued payload; version mismatch surfaces conflict. Keep original captured thought independent of outbox lifecycle; user can retry/cancel/export. Backoff, quota and connectivity indicators. Test response lost after server commit, server restart, process kill, duplicate and manual cancellation.

## 13. Snapshots, generations, rollback and backups

**G-01.** Immutable generations (Git/NixOS/ZFS-inspired, not an actual filesystem snapshot): content-addressed source archive, compiled bundle, asset objects, manifest, dependency lockfile, backend image digest/config and migration metadata. Keep parent linkage, timestamps, diffable source files. `generations list/show/diff/extract/rollback` support JSON and human output. Extract selected source or asset into a new file; never overwrite without flag. Restore yesterday's UI while keeping today's data by creating a new generation referencing earlier code and compatible current data. Rollback increments deploy sequence and retains history. No destructive history rewrite. Branch/merge deferred beyond source Git workflows.

**G-02.** Local client retains current and previous verified healthy releases plus chosen pinned generations; activation uses staged directory, hash/signature checks, atomic pointer, boot-attempt journal and last-known-good marker. A candidate must mount valid UI and complete minimal health check before becoming healthy. On crash/timeout, boot native safe mode or previous verified generation. Server rollback requires authenticated deployment and user approval if data migration needed. Local offline rollback preserves current security settings and is recorded next sync. If old binary incompatible with schema or current grant, safe mode and explicit decision. Recovery cannot re-enable revoked permissions or restore deleted tokens. Test repeated crash, power loss in staging, corrupted bundle, full disk, server unavailable, invalid signature, downgrade replay and migration conflict.

**G-03.** Separate configuration backup and data backup. SQLite Online Backup API (or supported consistent backup method) for live DBs; never copy only WAL database file. Snapshot app DB/files at selected transaction or quiescence boundary; record consistency scope. Cross-service or OCI volumes cannot promise atomic global snapshot; use service hooks/quiescence or label crash-consistent/unsupported. Encrypt exports containing sensitive data. Restore selective collections/files with dry run, conflict handling, admin confirmation, pre-restore backup and audit. Never restore key/revocation state, audit log, external effects or replay jobs automatically. Full server disaster recovery requires separately backed up master/signing keys and documented device re-enrollment if lost. Retention defaults proposed: last 10 good generations, last 7 daily data backups, pinned manual versions preserved; storage quota and explicit GC dry run. No silent deletion of sole recovery version.

## 14. HTTP protocol and observability

**API-01.** Versioned `/api/v1`, JSON for control, binary object/audio endpoints. OpenAPI 3.1 is source of truth; generate TS types and fixture clients as appropriate. Version negotiation via health/capabilities; unknown required fields fail closed; additive optional fields tolerate forward compatibility. Pagination cursor, max page size 100, structured errors with request ID. Authz per resource on all endpoints; no raw filesystem path. Example route inventory (final names stabilize at M1):

| Method / route | Actor and purpose |
|---|---|
| GET `/healthz`, `/readyz` | unauthenticated minimal status, no sensitive config |
| GET `/api/v1/info` | minimal protocol, server identity/trust bootstrap over TLS |
| POST `/enrollments` | pending enrollment, public key and metadata |
| POST `/enrollments/poll` | proof-of-possession redemption/poll |
| POST `/admin/enrollments/{id}/approve` | admin only |
| POST `/auth/refresh` | device proof and refresh rotation |
| GET `/devices`, POST `/devices/{id}/revoke` | admin only |
| GET/POST `/apps` | admin scoped list/create |
| GET/POST `/apps/{id}/generations` | admin scoped list/create signed generation |
| GET `/device/sync` | device desired state, grants, manifests and sequence |
| POST `/device/ack` | device activation result and observed state |
| GET `/objects/{hash}` | only authorized referenced objects; bounded streaming |
| POST `/apps/{id}/backend/request` | authorized app/device context |
| POST `/apps/{id}/jobs`, GET `/jobs/{id}` | scoped submit/status |
| POST `/jobs/{id}/cancel` | scoped cancellation |
| POST `/apps/{id}/connections/{alias}/request` | capability broker |
| POST `/providers/{alias}/transcribe`, `/chat` | authorized provider proxy |
| GET/POST `/admin/connections`, `/admin/grants`, `/admin/secrets` | admin management; no plaintext retrieval |
| GET `/admin/audit`, `/admin/logs` | scoped, paginated and sanitized |
| POST `/debug/sessions`, GET/POST `/debug/sessions/{id}/commands` | approved dev-only inspector |
| POST `/debug/sessions/{id}/results` | device or preview result |

Routes without `/api/v1` prefix in table are relative to it except health endpoints. Use server-derived app/device context, deny IDOR; add nonce/request IDs for debugging. No cross-app access even on same enrolled device. Device sync includes current runtime compatibility, assigned apps, pinned trust metadata, desired deployment sequences and grant changes. Client caches last good response and does not blindly delete cached data on temporary server errors.

**O-01.** Structured Go `slog` JSON with request/job/deploy correlation IDs, app/device pseudonymous IDs, timings and error categories. App logs bounded ring with optional upload (redact known secret patterns, never intentionally log raw token/audio/prompt; do not claim redaction catches all sensitive content). Admin log filter/tail. Metrics: build latency, queue depth, job outcomes, sync age, runtime exceptions, rollback counts, HTTP latency; local Prometheus-compatible endpoint admin-only or optional export. OpenTelemetry traces optional but design spans around deploy/sync/backend. `doctor --json` detects version, DB, filesystem, TLS, providers, engine, OCI availability, frontend assets and CI prerequisites, outputs remedies. No telemetry sent outside user infrastructure by default.

## 15. Local web console and interactive previews

**W-01.** Build accessible Vite React TypeScript console; no native desktop wrapper in V1. Main routes: Overview, Apps, App detail (source/build/deploy/generations), Devices/enrollment, Backends/jobs, Connections/providers, Secrets, Permissions, Logs/audit, Settings/doctor. App detail shows desired vs actual device state, release history, rollback preview, runtime errors. Local auth setup and remote admin login. Secret input write-only; controls show scopes and confirmation for destructive changes. CLI and console use same Go APIs; no hidden privileged web-only path. Include app configuration form, local SDK docs and capability matrix, dependency validation results and read-only source inspection. Full embedded editor (e.g. Monaco) is P1 only; external agent and local source directory remain the main editing workflow. No public app sharing.

**W-02.** Browser preview uses same actual compiled bundle in QuickJS WASM, same UI/event protocol, a DOM/CSS renderer, native SDK simulation and deterministic fixture data. Do not rewrite user app as a separate React DOM implementation. Preview profiles watch compact 184×224 CSS px (approximate, adjustable), iPhone 390×844, Android 412×915; label approximate, not actual simulator. Native-like component styling, dark/light, font scaling, safe areas, orientation phone, watch scrolling/Crown approximation. Isolate user code from admin origin as §11. User may launch preview, interact, inspect component tree and logs, simulate microphone transcript, offline, granted/denied permission, job responses and errors. Reset session with fixtures. Preview does not access hardware/real services unless explicit approved live mode; first V1 can keep live mode disabled. Capture screenshot via Playwright or browser canvas only where supported; no claim pixel-perfect native preview.

**W-03.** Agent CLI debug contract: `ui snapshot` returns compact accessible tree with element refs, roles, labels, state, bounds if available, instance and revision; `ui tap <ref>`, `ui input`, `ui scroll`, `ui wait`, `ui screenshot`, `ui inspect`, `ui logs` use explicit session target. Stale ref errors require new snapshot. Screenshot on browser through Playwright; Apple/Android native via simulator/test harness; actual physical device screenshots limited to owned app-rendering surface if technically supported and consented, otherwise return `UNAVAILABLE`. Native debug event dispatch only for Smush-rendered controls, never system dialogs or other apps; cannot bypass native approvals. Native devices poll/long-poll commands while foreground in authorized session, no assumption persistent remote execution. Debug sessions time-limited, app-scoped, visible indicator, revocable, disabled by default; no arbitrary JS eval against production runtime. Agent may execute code in separate dev preview sandbox via `runtime eval` with explicit test context, not injection into real user app. Tests verify debug cannot cross device/app, invoke hidden handler, bypass native grant or persist after expiry.

## 16. Native clients and hardware feasibility gates

**N-01 — watchOS first.** Independent watch app target, shared Apple Swift package `SmushCore`, native SwiftUI pairing/launcher/recovery, QuickJS C bridge, SQLite app storage, URLSession, Keychain/CryptoKit. Provide app icon, onboarding, trusted menu, apps list, version display, sync and voice capture. Watch complication/App Intent for opening capture where supported; no undocumented gesture or global hotkey claims. Native controls respect watch constraints; no WKWebView dependency. Start with simulator hello/counter, then signed development build on physical watch. Hardware gate: direct home Wi-Fi server access, TLS trust, memory/cold boot, microphone/dictation, cached offline app, crash recovery, wrist-down/restart queue. Collect logs/screenshots with owner consent. Test phone unavailable and watch paired. If direct LAN fails, diagnose routing/cert/ATS before fallback; optional iPhone relay is separate milestone only if needed. Do not silently switch all code execution to server.

**N-02 — iOS.** Share engine, protocol, API, security, storage and renderer package where feasible; platform-specific SwiftUI navigation, microphone, text input, local network permission and notifications. Native launcher supports multiple apps; responsive UI, QR pairing optional. Support dev-mode test session, background URLSession where appropriate, native app lifecycle, offline cache and outbox. iPhone may later proxy watch traffic through Watch Connectivity but not a prerequisite. No full React Native or WebView renderer V1. Test iPhone simulator with same fixture bundles and native XCUITest.

**N-03 — Android.** Kotlin Compose host, QuickJS JNI adapter, Android Keystore P-256, app-private SQLite/DB, OkHttp or platform HTTPS client with strict TLS, permission handling, microphone and native speech recognizer fallback, WorkManager best-effort retry when appropriate (no exact background timing guarantee). Android manifest cleartext disabled except deliberate dev-only test config. Emulator integration and instrumentation via Gradle, hardware optional owner test. Same SDK semantics, protocol fixtures and starter app bundles; no Android-specific fork of product logic. Support Android phones, not Wear OS in V1.

**N-04 — Apple development without Mac.** Use hosted macOS GitHub Actions runner with pinned Xcode and available iOS/watch simulators. Discover destinations via `xcodebuild -showdestinations` / `xcrun simctl list`; do not assume simulator device names. Unsigned simulator builds/test require no private signing keys. Physical build workflow separately manual, protected environment with least privilege certificates/profiles or Apple-supported signing process; owner controls Apple account, device registration, bundle IDs and installation. Do not export private keys from owner environment without authorization; do not ask for Apple password in chat. TestFlight involves Apple beta review/distribution rules as applicable, not guaranteed permission for dynamic-code design. Document development/ad hoc install procedure using appropriate provisioning and Apple tooling; verify actual watch installation with owner. CI build artifacts are not proof of device install. No public distribution in V1; before broader release assess current Apple Developer Program agreement, App Review 2.5.2, 4.7 and 4.7.2. Development signing is not a waiver of Apple terms. If approval incompatible, preserve architecture and propose compliant constrained mode (declarative A2UI, server execution) as separate decision, not silently degrade local JS requirement.

## 17. CLI, agent skills and example applications

**CLI-01.** CLI is the primary automation contract; Go Cobra or equivalent maintained parser. All commands have `--help`, examples, stable JSON mode, `--non-interactive`, `--server`, `--output` where relevant, predictable error codes and bounded outputs. No mandatory TUI. Human output to stdout for data, diagnostics to stderr; `--json` yields one schema-versioned result or NDJSON for explicit streaming. Exit 0 success, 2 usage, 3 unauthenticated, 4 forbidden, 5 not found, 6 conflict, 7 unavailable, 8 timeout, 1 unexpected failure. No ANSI escape sequences in JSON. Destructive commands require explicit flags/confirmation or return actionable error in noninteractive mode. `--dry-run` for mutations wherever meaningful. Use API not direct DB mutation except offline maintenance with lock and documented recovery. Validate identifiers and never pass arbitrary shell strings to subprocesses.

Proposed command inventory (must be discoverable; implement by milestone, no dummy success):

```bash
smush version --json
smush init idea-inbox --template idea-inbox
smush serve --data-dir ./smush-data
smush dashboard --no-open
smush dev --project ./idea-inbox
smush login --server https://smush.example.net
smush pair maple-orbit-silver-otter
smush devices list --json
smush devices revoke DEVICE_ID --confirm
smush apps list --json
smush apps inspect APP_ID --json
smush sdk describe --json
smush sdk describe voice.dictate --target watchos --json
smush sdk pack --output ./sdk-kit
smush sdk install --project ./idea-inbox
smush devices capabilities DEVICE_ID --json
smush config schema APP_ID --json
smush config get APP_ID --device DEVICE_ID --json
smush config set APP_ID --device DEVICE_ID --file values.json --dry-run
smush apps validate --project ./idea-inbox --json
smush deps install --project ./idea-inbox --locked
smush build --project ./idea-inbox --json
smush deploy APP_ID --generation 12 --device DEVICE_ID --json
smush deploy status APP_ID --device DEVICE_ID --json
smush preview start APP_ID --profile watch --json
smush ui snapshot --session SESSION --json
smush ui tap e12 --session SESSION
smush ui input e13 --text 'Example idea' --session SESSION
smush ui scroll e14 --direction down --session SESSION
smush ui screenshot --session SESSION --output ./preview.png
smush ui inspect e12 --session SESSION --json
smush ui logs --session SESSION --limit 50 --json
smush runtime eval --session PREVIEW_SESSION --file ./test.js
smush backend list --json
smush backend request APP_ID POST /notes --data-file ./note.json
smush jobs list --app APP_ID --json
smush jobs cancel JOB_ID
smush connections list --json
smush secrets set notes-token --stdin
smush permissions inspect APP_ID --json
smush permissions grant APP_ID --device DEVICE_ID --capability voice.dictate --confirm
smush generations list APP_ID --json
smush generations diff APP_ID 11 12 --json
smush generations extract APP_ID 11 --path src/main.tsx --output ./recovered.tsx
smush rollback APP_ID --generation 11 --device DEVICE_ID --confirm
smush backup create --app APP_ID
smush backup restore BACKUP_ID --dry-run
smush logs --app APP_ID --limit 100 --json
smush doctor --json
smush doctor network --json
smush skills list --json
smush skills install --agent claude-code --scope project --dry-run
```

`smush dev` watches source, debounces builds, surfaces errors and updates explicit preview/dev target only; never automatically deploy to personal hardware without an explicit authorized watch/deploy session. Agent workflow: inspect project and SDK → scaffold → edit files → locked dependency setup → build → preview start → semantic snapshot → interact → screenshot if needed → inspect errors → fix → run tests → independent review → deploy candidate to explicitly selected device → verify ack. Agent should not require browser UI for normal operations. Provide a machine-readable command manifest or schema for agents and examples of errors/recovery. `runtime eval` is dev preview only, no arbitrary native code or credential access.

**CLI-02.** Ship `AGENTS.md` and Agent Skills-compatible `SKILL.md` with YAML name/description, concise workflows, command discovery, SDK reference and starter links. `skills install` supports known adapters for Claude Code, Codex and generic `.agents/skills` where supported; verify current paths from official docs before implementing. Explicit project/user scope, dry-run, conflict detection, never overwrite custom skill silently, no shell profile changes. Package skills versioned with CLI, deterministic install, uninstall limited to owned files, path traversal/symlink protection. No mandatory MCP server; optional CLI-to-MCP adapter later. Document integration with any external coding agent rather than embedding vendor-specific LLM orchestration.

**EX-01.** Starter templates embedded in binary, copied to user-owned directory, no overwrites by default. Each has README, AGENTS.md, source, lockfile, manifest, fixtures and tests. Required: Hello (all targets), Counter (local JS state + persistence), Idea Inbox (native dictation, offline DB/outbox), Research (durable job with fake provider and configurable real endpoint, no false autonomous-agent promise), Homelab (scoped external connection + secret injection), Launcher (list/open apps), Backend Demo (WASM JS HTTP handler and DB), OCI Demo (optional rootless service, health and isolation). Stretch: A2UI assistant (translate a versioned supported A2UI subset into UI tree, explicit unsupported components; no native executable code from A2UI payload). Examples must be CI-built and smoke-tested in preview, with native conformance tests for representative apps. Include mobile and watch-friendly layouts; avoid relying on arbitrary browser CSS/Node APIs.

## 18. Test strategy, CI and review workflow

**T-01.** Testing layers: Go unit and race tests, integration tests with temp data and fake endpoints; API/schema and cross-language golden fixtures; TypeScript typecheck/lint/Vitest; QuickJS C/Swift/Kotlin harness tests; Playwright full console and preview E2E; native XCUITest/simulator tests for iOS/watchOS and Android emulator instrumentation. Use synthetic data only. Fuzz parser, manifest validation, URI/path normalization, permission arguments, UI tree and public request parsing. Security regression tests for expired/replayed enrollment, invalid signatures, cross-app/device IDs, stale events, blocked SSRF, privilege escalation, secret leakage, sandbox resource exhaustion, debug expiry, migration/rollback and outbox duplication. Test network errors and process restarts at every durable boundary.

**T-02.** CI workflows:

- `linux-core`: format/lint, Go tests/race where supported, SDK build/typecheck, protocol fixture checks, WASM backend tests, Vite build, Playwright, release binary smoke test from empty data dir.
- `android`: pinned JDK/SDK/Gradle, compile, unit tests, emulator instrumentation, screenshots and logs. Use Linux acceleration when available.
- `apple-simulator`: hosted macOS pinned Xcode, build both targets, test actual available watch/iPhone simulators, collect xcresult and screenshots. If runner lacks watch runtime, report blocked and provide explicit manual workflow; do not downgrade to compile-only without marking status.
- `security`: dependency vulnerability scan, SBOM, secret scan, license audit, policy tests; maintain allowlist for documented false positives with expiry.
- `oci-integration`: rootless runtime test on supported Linux runner; mark unsupported host explicitly.
- `release`: reproducible binary/container builds, checksums, signed artifacts if owner configures keys, manuals and notices; manual protected Apple signed build workflow. Never run untrusted PR source with signing secrets. Pin action revisions and minimal permissions.

Repository `make verify` runs Linux-compatible tests; `make test-apple`, `make test-android`, `make test-oci` separate. No mocked test passing as proof of hardware. Build report states target, OS version, engine revision, device/simulator, test command, exit status, artifact paths, limitations. Browser preview test verifies actual bundle, not duplicated handwritten UI. In CI disable external provider calls; opt-in real endpoint tests use owner's protected settings.

**T-03.** Review cycle after every milestone: implementation agent writes change summary, tests, known risks; independent reviewer reads actual diff and requirements, checks behavior and threat model, runs relevant tests, returns severity-ranked issues with file/line references and reproduction. Fix blocker/critical/high issues, rerun tests, request re-review. Medium findings tracked with rationale and target milestone; low notes optional. Review includes correctness, architecture boundaries, security, failure recovery, compatibility, test realism and agent UX. No independent reviewer available → separate self-review labeled as such. Final cross-platform review checks contracts and no unsupported claims. Do not generate a fake reviewer transcript. Record outcomes in `docs/STATUS.md` and linked artifacts.

## 19. Implementation roadmap (dependency order)

Priority is a watch vertical slice early, not finishing all server features before any native work. Workstreams may run in parallel once protocol frozen. No time estimate or fabricated test results; milestone completion is evidence-based.

| Milestone | Scope and concrete acceptance gate |
|---|---|
| M0 — risk spikes | Compile/run QuickJS + React host tree on watch simulator using hosted macOS; test native SwiftUI events and interruption. Prove Go/wazero QuickJS WASM invocation and termination. Prototype Android JNI eval and Compose render. Determine Apple signing path and direct LAN test plan. Review upstream licenses. Produce ADRs and evidence; if hardware blocked, proceed with protocol/core and flag physical gate. |
| M1 — Go control plane | Bootstrap repository, migrations, persistent identity, auth, scoped API, object store, embedded console skeleton, CLI help/doctor, test fixtures. Start single binary with empty data, restart preserves state; malformed/unauthorized API denied. No external Node process at runtime. |
| M2 — protocol + build + preview | SDK, raw tree protocol, React renderer, esbuild bundling, QuickJS WASM preview worker, isolated console preview, Playwright and semantic debug CLI. Same bundle can render Hello/Counter, tap updates state, screenshot captured, infinite loop interrupted, unsupported imports rejected. Canonical registry generation and local SDK kit work outside monorepo; no-React and React apps both pass; SDK docs and conformance fixtures generated. |
| M3 — enrollment + watch vertical slice | Device keypair, phrase enrollment and proof, signed generation deploy, watch host with SwiftUI and QuickJS. Agent builds Hello, deploys to watch simulator, observes acknowledgement, taps button, sees native state; rejects invalid signature; offline cached app loads. Owner runs signed physical watch LAN test as soon as feasible. |
| M4 — persistence + safe recovery | App local DB/KV/files, immutable native menu, multi-app launcher, grants, atomic cache install, generation list/diff/extract/rollback, backups. Test two isolated apps, broken release reverts offline, selective data restore and stale deployment replay denied. Versioned manifest-based configuration with secret aliases and validation. |
| M5 — voice + outbox + jobs | Native dictation/recording, independent provider configs, mock LLM/STT, durable local outbox and server jobs. Idea Inbox demo persists before acknowledgement, disconnected capture retries once logically, job completes after client exits, server restart recovers queue. Actual mic/dictation needs hardware evidence. |
| M6 — iOS and Android clients | Reuse protocol and bundles, native renderers, pairing, storage, launcher, grants, voice, offline/recovery and debugging. Build and run representative starter apps on iPhone and Android simulators/emulators; document divergent features. Native app builds signed separately for owner. |
| M7 — backend engines and service integration | External connection broker + secret vault, lightweight JS WASM handler, optional rootless OCI driver, health/logs, jobs and isolated app data. Verify request/response, sandbox denial, SSRF protection, backend rollback and no host dependency for base server. |
| M8 — agent UX and admin polish | Full CLI/skills, starter templates, inspector, logs, permission controls, device and deployment status, app-specific backend and secret management, generated SDK reference and machine-readable capability discovery. Agent follows documented flow to create and verify a new app without undocumented manual steps. |
| M9 — hardening and release | Full CI matrix, independent reviews, security regression tests, performance measurements, backups/recovery, docs, Apache license/NOTICE, release artifacts and owner installation guide. Document known limitations locally; complete actual watch hardware test or mark release as prototype, not production-ready. |

M3/M5/M6 Apple native work can overlap core milestones; do not defer watch feasibility to M9. M0 failure on chosen renderer triggers an ADR and minimal alternate QuickJS/SwiftUI host spike. Do not replace local execution with remote UI as an unapproved fix. Backend WASM spike failure permits investigation of another Go-embeddable JS engine (e.g. Goja with process isolation) but not unsandboxed execution; record tradeoff and retain explicit capability boundary. Optional OCI unavailable on development host remains a test gate on a suitable runner. Keep a critical path, and report work blocked by credentials or hardware while completing unaffected tasks.

## 20. Release acceptance matrix

All P0 rows required for V1 except owner-controlled hardware/signing when explicitly delivering an alpha; then label the release as unverified for those targets. P1 rows can be deferred with documented issue. Every row requires evidence from test/CI or owner hardware.

| ID | Priority | Acceptance test |
|---|---|---|
| AC-01 | P0 | Fresh Go binary starts embedded console, creates data, works without Node/Docker; restart retains apps/enrollment. |
| AC-02 | P0 | Local admin setup no default password; remote unauthorized API denied; CSRF and scope checks pass. |
| AC-03 | P0 | Pair device with one-time phrase and device key proof; expired, reused, wrong-key and revoked requests denied. |
| AC-04 | P0 | Same signed Hello/Counter JS bundle runs in watch, iOS, Android and isolated browser preview; stateful button behavior consistent. |
| AC-05 | P0 | Native watch connects to home LAN URL using verified TLS, with phone present and independently where supported; record routing limitations. |
| AC-06 | P0 | Invalid/corrupt release rejected; broken runtime recovers to previous verified release without server. |
| AC-07 | P0 | JS loop/memory exhaustion terminated; no ungranted filesystem, network, native calls or cross-app reads. |
| AC-08 | P0 | Two apps installed, custom launcher can navigate; immutable recovery remains available after launcher crash. |
| AC-09 | P0 | Local DB/KV and files isolated, survive restart; full disk reported; safe migration and selective data restore tested. |
| AC-10 | P0 | Watch dictation/recording path captures and saves; offline capture durable; actual action count and latency measured. |
| AC-11 | P0 | Outbox survives process kill; response-loss retry does not duplicate server job; job survives server restart and client suspension. |
| AC-12 | P0 | User-configurable STT and LLM aliases independently work with mock adapters; opt-in real provider test documented. |
| AC-13 | P0 | Vault injected secret reaches only authorized endpoint; JS/logs/snapshots cannot retrieve it; denied host/path/SSRF cases pass. |
| AC-14 | P0 | WASM backend handles real starter API, persists data, stops runaway computation, no default network/filesystem. |
| AC-15 | P0 | Optional OCI app runs on supported rootless host; no Docker requirement for base; policy and unavailable cases tested. |
| AC-16 | P0 | Generation diff/extract/rollback and consistent backups work; audit/revocations not rolled back; restore dry-run and confirmation. |
| AC-17 | P0 | Browser preview uses same real bundle, snapshot/tap/input/screenshot/logs via CLI; no admin origin/secret exposure. |
| AC-18 | P0 | Agent skill install and example scaffold work; agent can build, preview, inspect, fix, deploy and verify using documented commands. |
| AC-19 | P0 | Linux CI + Android emulator + hosted macOS Apple build/sim evidence; hardware status distinct. |
| AC-20 | P0 | Threat model reviewed; no unresolved critical/high issues; license/NOTICE and secret scan pass. |
| AC-21 | P1 | Watch complication or supported shortcut opens capture quickly; document real hardware interactions. |
| AC-22 | P1 | QR pairing and LAN discovery on phone; no long-lived keys in QR. |
| AC-23 | P1 | Native app-owned screenshot/remote debug on authorized physical device, if SDK permits. |
| AC-24 | P1 | A2UI starter renders supported subset and demonstrates agent-generated interface without widening privileges. |
| AC-25 | P0 | Local SDK kit scaffolds standalone projects outside the monorepo using pinned pnpm and no public `@smush` dependency; frozen install, build and tests succeed; no publication credentials. |
| AC-26 | P0 | Raw TypeScript/no-React app and React app execute through the same capability and rendering contracts; no React dependency in core SDK. |
| AC-27 | P0 | Canonical registry generates versioned types, docs, CLI discovery and golden fixtures; native/server enforce the same contract; unsupported and denied calls have distinct results. |
| AC-28 | P0 | Per-install configuration schema validates values, prevents raw secret disclosure, survives offline and restores previous compatible settings with audit. |
| AC-29 | P0 | Generated app dependency preparation runs isolated, frozen and without automatic lifecycle scripts; denied dependencies and incompatible runtime imports produce actionable diagnostics. |
| AC-30 | P0 | Cross-platform conformance tests verify bridge errors, timeout, cancellation, stale instance handling and resource budgets; mocks are distinguished from native evidence. |
| AC-31 | P1 | Optional embedded source editor with explicit save/build and no automatic privileged execution. |

### 20.1 Performance and failure targets (measure, do not claim in advance)

On a representative supported watch: cached Hello cold start target ≤2 seconds to usable UI; tap-to-render p95 target ≤150 ms for small screens; capture local save acknowledgement ≤500 ms after transcript ready; watch JS heap target ≤16 MiB for starter apps. On phones target ≤2 seconds cold and ≤100 ms p95 simple tap; preview should feel interactive. Measure on real hardware where possible with OS instrumentation, memory pressure, battery sampling and network conditions recorded. Run 100 repeated app switches, 100 event dispatches, 20 failed release activations, offline queue restart and sustained backend load tests. Adjust budgets from evidence, document regressions and avoid promising battery life from simulator results. Server initial target 10 enrolled devices, 50 apps, 5 concurrent lightweight jobs on typical homelab machine; load-test and record actual machine/config, not guaranteed capacity.

## 21. Deployment, owner handoff and operations

Document the minimal local workflow: install binary, run serve, complete admin setup, choose server address/TLS, scaffold example, start preview, pair device, deploy, verify observed state. Include LAN firewall/cert troubleshooting and remote HTTPS reverse proxy examples; direct VPN route may work on phones, independent watch tailnet not guaranteed. No mandatory relay or hosted service. Docker example mounts persistent data and explicit key material, binds loopback or intended reverse proxy, uses nonroot image, health check, pinned image digest in release docs. Backup procedure before upgrade, migration check, server downgrade compatibility (not automatic), restore disaster recovery test. Document how to uninstall device and server separately, export data, revoke credentials and delete personal recordings. Owner must provide repo hosting/access if desired, bundle identifiers, actual Apple Watch/iPhone models and OS versions, authorized signing workflow/device registration, and physical testing. No more design questions are prerequisites for core implementation. Public release steps are intentionally out of scope; keep all artifacts local or within explicitly authorized private CI.

### 21.1 Suggested first agent prompt

> Read SMUSH_IMPLEMENTATION_SPEC.md in full. Treat user-approved P-01 through P-18 and P0 acceptance tests as requirements. Start by creating the repository, status and ADR files and an executable milestone checklist. Implement M0 risk spikes and M1 core, then continue milestone-by-milestone through M9. Use Go, Vite/React/TypeScript, a shared QuickJS runtime contract and native watchOS-first clients. Write real tests, run them, and perform independent review cycles when available. Never claim hardware, simulator, security or distribution verification without evidence. If Apple signing or physical hardware is unavailable, explicitly mark blocked gates, build/test the rest on Linux and hosted macOS where authorized, and give the owner exact remaining steps. Do not incur costs, publish packages or images, push externally, sign with private credentials, or deploy to personal devices without authorization. Prefer reversible choices and do not ask routine design questions. Return source, commands, test artifacts, review findings and an honest release checklist, not merely a plan.

## 22. Design decisions, risks and verification references

### 22.1 Decisions proposed by this specification (not separately approved by user)

Go over Rust; QuickJS shared engine and custom React renderer rather than full React Native or unrestricted WebView; SwiftUI/Compose; browser preview running the real bundle in a separate QuickJS WASM worker; P-256 device identity and Ed25519 release signing; signed canonical manifests; single-server pairing; server-mediated secret injection; no production cleartext; one active runtime per device; rootless OCI optional; QuickJS/WASM backend ABI spike; provisional OS floors, quotas and latency targets; no remote push or inter-app messaging in V1; A2UI/Monty deferred beyond optional demonstration. Local package tarball distribution, canonical JSON Schema registry, and manifest-driven settings are proposed implementation details. Named release channels, app exchange bundles, remote Git installation, expanded native capability modules, inter-app communication and rich canvas are deferred; core backup/restore and immutable generations remain mandatory. These are reversible initial selections, not validated builds. Change with documented ADR and evidence; preserve the user requirements.

### 22.2 Primary risks and explicit mitigations

| Risk | Status and mitigation |
|---|---|
| Apple downloaded-code/native API distribution policy | Open; guidelines 2.5.2 and 4.7.2 require review. Personal builds first, no assurance of TestFlight/public acceptance; owner reviews developer agreement. |
| No local Mac | Hosted macOS can compile/test; physical install and watch verification still require signing/provisioning and owner participation. |
| Watch network route/TLS | Direct URLSession is supported in principle; test actual LAN, certificate, phone presence/absence and reconnect. Don't assume VPN routing. |
| Experimental native React renderer | Upstream example exists; M0 tests actual engine, event loop, native rendering, license and memory. Own small stable contract. |
| QuickJS/WASI Go integration | Not turnkey; M0 validates guest ABI, async model, cancellation and resource limits. |
| Arbitrary generated code | Capability broker, per-app isolation, quotas, dependency lockfiles, signed release integrity, fuzzing and security review; no perfect sandbox guarantee. |
| OCI isolation | Rootless and resource limits reduce risk, but shared kernel is not strong tenant isolation; optional and explicitly administered. |
| Offline and rollback | No background guarantee, external actions not reversible, revocation only enforced offline with available cached policy; document limitations. |
| Preview fidelity | Same code/protocol, different renderer; native hardware tests required. |

### 22.3 Research references (consulted or provided for implementation validation)

Use primary documentation rather than relying on this specification for exact APIs. Recheck current versions and licenses at implementation time. The architecture is a synthesis, not a claim that all dependencies have been integrated or tested.

- Apple App Review Guidelines: https://developer.apple.com/app-store/review/guidelines/ — downloaded software and native API access.
- Apple Developer Program License Agreement: https://developer.apple.com/support/terms/apple-developer-program-license-agreement/ — applicable distribution terms.
- Apple watchOS networking TN3135: https://developer.apple.com/documentation/technotes/tn3135-low-level-networking-on-watchos — use URLSession rather than assuming unrestricted sockets.
- Apple keeping watch content current: https://developer.apple.com/documentation/watchos-apps/keeping-your-watchos-app-s-content-up-to-date — network routes and background considerations.
- Apple local network privacy TN3179: https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy — platform differences.
- Apple ATS local networking: https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsallowslocalnetworking — local address exceptions, not a TLS trust bypass.
- Apple Xcode running apps: https://developer.apple.com/documentation/xcode/running-your-app-on-simulated-or-physical-devices — simulator and device destinations/signing.
- GitHub hosted runners: https://docs.github.com/en/actions/reference/runners/github-hosted-runners — macOS and Linux emulator runners.
- QuickJS documentation: https://bellard.org/quickjs/quickjs.html — embedding, memory and interrupts.
- Experimental react-watchos: https://github.com/emindeniz99/react-watchos — React/QuickJS/SwiftUI precedent; not guaranteed dependency.
- Android QuickJS binding candidate: https://github.com/OpenQuickJS/quickjs-android — evaluate maintenance/license and integration.
- esbuild API: https://esbuild.github.io/api/ — Go build API and metafile.
- wazero: https://wazero.io/docs/ — embeddable Go WASM runtime.
- QuickJS-WASI reference: https://github.com/vercel-labs/quickjs-wasi — ABI and sandbox design inspiration, not direct Go integration.
- SQLite online backups: https://sqlite.org/backup.html — consistent live backup.
- RFC 8628: https://www.rfc-editor.org/rfc/rfc8628.html — constrained-device authorization.
- RFC 9449: https://www.rfc-editor.org/rfc/rfc9449.html — proof-of-possession tokens.
- RFC 8785: https://www.rfc-editor.org/rfc/rfc8785.html — canonical JSON for signature fixtures (implementation reference).
- Agent Skills: https://agentskills.io/ and https://github.com/agentskills/agentskills — skill format.
- Playwright: https://playwright.dev/ — browser automation and semantic testing.
- A2UI: https://a2ui.org/ — future declarative agent interface interoperability.
- OCI specifications: https://opencontainers.org/ — optional backend packaging reference.
- Podman: https://podman.io/ — optional rootless runtime reference.
- Apache 2.0 license: https://www.apache.org/licenses/LICENSE-2.0 — project licensing.



### 22.4 Additional research for the Smush SDK revision (December 3, 2026)

- pnpm workspaces: https://pnpm.io/workspaces — workspace references and local package development.
- pnpm build script approvals: https://pnpm.io/cli/approve-builds — verify exact behavior of pinned version; the generated-app build policy is intentionally stricter.
- uv locking/syncing: https://docs.astral.sh/uv/concepts/projects/sync/ — locked versus frozen environment semantics.
- uv workspaces: https://docs.astral.sh/uv/concepts/workspaces/ — optional shared Python dependency management.
- React reconciler: https://github.com/react/react/blob/main/packages/react-reconciler/README.md — experimental renderer API; pin and test.
- Shopify Remote DOM: https://github.com/Shopify/remote-dom — remote UI protocol and framework independence; architectural reference, not required dependency.
- QuickJS Emscripten: https://www.npmjs.com/package/quickjs-emscripten — browser WASM engine candidate; measure startup and validate limits/host bridge.

These references support the design, not implementation claims. No native clients, SDK packages, CI runs, namespaced accounts or registries were created or verified by this specification revision.

## 23. First-run agent checklist and scope guardrails

1. Read this entire specification; create a requirements matrix for P-01–P-18 and AC-01–AC-31 with evidence/status. Keep original watch-first vertical slice. Record proposed choices as ADRs and mark owner-controlled Apple build gates.
2. Bootstrap Go, pnpm workspace, pinned TypeScript toolchain, protocol generator, local package-kit mechanism and smoke tests. Do not publish anything or assume external namespace ownership. If no Apple runner is authorized, write and document the macOS workflow and mark it blocked; proceed on Linux.
3. Run M0 spikes early. Prove raw JS and React can render on native watch host; test actual engine interruption, memory and event bridge. Verify local SDK kit can build an app outside monorepo. Proceed incrementally through M1–M9, not through an unbounded feature rewrite.
4. Build the first real vertical slice: `smush serve` → scaffold counter → validate → build → preview → tap → pair watch → deploy → acknowledge → run offline → recover. Then deliver the voice-first thought capture scenario, followed by phone clients and backend hosting.
5. For each milestone, obtain independent review if available, address significant issues and record commands/test results. Keep local-only artifacts, source, skills, docs, checksums and install instructions. No mock implementation substitutes for an acceptance gate.
6. Do not add marketplaces, development/production channels, inter-app messaging, universal native API access, multiple server connections, general-purpose app export/import, remote Git installs, third-party native plugin loading, embedded full IDE, or mandatory Python runtime. Ordinary Git projects, local templates, explicitly authorized deployment, rollback, selective recovery and backups are still required.
7. Stop at an honest handoff if credentials or hardware are required. Provide owner with exact manual commands and actions, preserve repository state, and continue unaffected implementation work.

**End of implementation specification.**
