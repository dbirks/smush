# Smush status and requirements matrix

Levels: `not started` / `implemented` / `unit-tested` / `integration-tested` / `simulator-tested` / `physical-device-tested` / `blocked` / `n/a`.
Every claim cites a commit, command and artifact. `implemented` with “partial” records only the named component; it does not claim the full row is complete. `not started` includes work not yet established by this audit. Mocks are never hardware evidence.

Audit baseline: `4188482` (committed HEAD); concurrent working-tree changes excluded. CI evidence below is from earlier commits and does not establish a full pass at this baseline.

## Milestones

| Milestone | Status | Evidence |
|---|---|---|
| M0 | simulator-tested | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; partial: simulator host tests; open: complete watch spike, WASM termination and physical LAN test |
| M1 | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/server_test.go::TestServerLifecycleInfoAndRestartPreservesID`; partial: server lifecycle; open: committed pairing and devices and full route coverage |
| M2 | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/deploy_wire_test.go::TestDeployPreviewWire`; partial: deploy/preview; open: standalone kit and native conformance |
| M3 | simulator-tested | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; partial: watch UI tests; open: server enrollment, deploy-to-watch and offline vertical slice; owner: RELEASE-CHECKLIST §1–2 for signing and hardware LAN test |
| M4 | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/releases/deploy_test.go::TestRollbackUsesANewerSequenceForAnOlderGeneration`; partial: rollback; open: full offline recovery and M4 review follow-up |
| M5 | unit-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/jobs/cancel_test.go::TestCancelIsAtomicPerState`; partial: job cancellation; open: capture, outbox replay and hardware voice; native review NATIVE-010/011/013 |
| M6 | simulator-tested | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; a7c5d05 · `clients/android/scripts/ci-emulator-test.sh` · CI run 47091883095, `android-instrumentation-reports`; partial: native UI tests; open: complete pairing, offline parity, signing and physical checks (RELEASE-CHECKLIST §1–3) |
| M7 | unit-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/connections/broker_test.go::TestBrokerSecretInjectedOnlyToConfiguredOrigin`; partial: broker; open: committed WASM backend, OCI host integration and rollback |
| M8 | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/deploy_wire_test.go::TestDeployPreviewWire`; partial: deploy/preview; open: committed scaffold and complete agent workflow; M8-001/002 High: 4188482 · `git show 4188482` · `docs/reviews/M8-M9-review.md` |
| M9 | integration-tested | a7c5d05 · `make verify` · CI run 47091883166; partial: Linux verification; open: current-HEAD CI, security re-review, performance and physical evidence; 4188482 · `git show 4188482` · `docs/reviews/M8-M9-review.md`; owner: RELEASE-CHECKLIST §1–3 |

## User-approved decisions (P-01..P-18)

| ID | Requirement | Status | Evidence |
|---|---|---|---|
| P-01 | Personal development builds first; public distribution is a separate future decision. | implemented | 4188482 · `git show HEAD:docs/RELEASE-CHECKLIST.md` · `docs/RELEASE-CHECKLIST.md`; personal builds documented; open: owner signing and installation per §1–3; public distribution requires separate authorization |
| P-02 | Apache-2.0 open source. Retain third-party notices and license compatibility. | implemented | 4188482 · `git show HEAD:LICENSE` · `LICENSE`; NOTICE and third-party inventory exist; open: independent redistribution notice completeness review |
| P-03 | Local JavaScript execution on all native devices; optional remote backends. | simulator-tested | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; a7c5d05 · `clients/android/scripts/ci-emulator-test.sh` · CI run 47091883095, `android-instrumentation-reports`; partial: native host UI tests; open: full execution and backend parity across devices |
| P-04 | V1 supports lightweight sandboxed JS backends, external APIs, and optional OCI containers. | unit-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/connections/broker_test.go::TestBrokerSecretInjectedOnlyToConfiguredOrigin`; partial: external broker; open: committed sandboxed WASM backend and OCI integration on a suitable host |
| P-05 | One administrator, many devices and apps; each device connects to one server in V1. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/server_test.go::TestAuthScopeCSRFBootstrapAndLogsRedaction`; partial: admin authentication; open: committed enrollment and devices, multi-device acceptance |
| P-06 | Cached apps, local storage and durable offline request queues. | simulator-tested | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; partial: native simulator tests; open: full offline recovery and durable replay; 4188482 · `git show HEAD:docs/reviews/native-clients-review.md` · `docs/reviews/native-clients-review.md` NATIVE-005/010/011/013 |
| P-07 | External coding agents are first-class; optional LLM SDK, no mandatory AI provider or built-in coding agent. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/deploy_wire_test.go::TestDeployPreviewWire`; partial: agent-operable deploy/preview; open: committed scaffold and complete agent flow |
| P-08 | First release includes watchOS, iOS, Android; Apple Watch is the priority. | blocked | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; a7c5d05 · `clients/android/scripts/ci-emulator-test.sh` · CI run 47091883095, `android-instrumentation-reports`; partial: simulator/emulator tests; owner: sign and install, then perform physical Watch/iPhone LAN and Android checks per RELEASE-CHECKLIST §1–3 |
| P-09 | Owner has an Apple Developer Program account but no local Mac. Hosted macOS builds are required. | blocked | 3bd3f8b · `xcodebuild test` · CI run 47089630188, `apple-simulator-results`; partial: hosted simulator tests (45 core, one skipped; watch and phone UI 2 each); owner: choose Team ID, provision profiles, fetch/sync engine, generate project, archive both schemes and install locally per RELEASE-CHECKLIST §1 |
| P-10 | Server ships as a Go executable; optional OCI deployment for long-running hosting. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `scripts/verify.sh` (binary smoke); open: optional OCI deployment on a suitable rootless host |
| P-11 | Local Vite/React/TypeScript administration and interactive previews, agent-operable through a CLI. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/deploy_wire_test.go::TestDeployPreviewWire`; partial: deploy/preview; open: complete agent workflow and M8 review findings |
| P-12 | User-programmable multi-app launcher and immutable recovery, pairing, permission and device controls. | simulator-tested | a7c5d05 · `clients/android/scripts/ci-emulator-test.sh` · CI run 47091883095, `android-instrumentation-reports`; partial: shell UI; open: full programmable launcher, immutable recovery and device control acceptance |
| P-13 | User-controlled LLM, speech-to-text and service endpoints; secrets are not exposed by default. | unit-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/connections/broker_test.go::TestBrokerSecretInjectedOnlyToConfiguredOrigin`; partial: connection secret isolation; open: independent provider configuration and full end-to-end isolation |
| P-14 | Versioned releases, rollback, inspect/diff/extract and safe data restore. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/releases/deploy_test.go::TestRollbackUsesANewerSequenceForAnOlderGeneration`; partial: rollback; open: complete inspect/extract and selective restore acceptance, review follow-up |
| P-15 | Use Smush as product, CLI and local SDK namespace (`@smush/*`); namespace ownership is not assumed. | implemented | 4188482 · `git show HEAD:packages/protocol/package.json` · `packages/protocol/package.json`; local namespace present; open: ownership unconfirmed and standalone distribution acceptance |
| P-16 | pnpm for JavaScript/TypeScript workspaces and application dependency preparation; uv for Python tooling/examples when needed. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/build/deps_policy_test.go::TestInstallDepsOfflineWithoutNetworkApproval`; partial: pnpm workspace and dependency policy; open: isolated external-project workflow; Python/uv not currently used |
| P-17 | React is optional. Framework-neutral capability and rendering contracts are mandatory. | integration-tested | a7c5d05 · `make verify` · CI run 47091883166, `internal/api/deploy_wire_test.go::TestDeployPreviewWire`; partial: preview flow; open: full raw/React parity on native hosts |
| P-18 | Build locally; do not publish packages, images, source, apps or release artifacts externally without separate authorization. | implemented | 4188482 · `git show HEAD:docs/RELEASE-CHECKLIST.md` · `docs/RELEASE-CHECKLIST.md`; local/private policy documented; open: separate authorization required for any external publication |

## Acceptance tests (AC-01..AC-31)

| ID | Pri | Acceptance test | Status | Evidence (commit · command · artifact) |
|---|---|---|---|---|
| AC-01 | P0 | Fresh Go binary starts embedded console, creates data, works without Node/Docker; restart retains apps/enrollment. | implemented | b3a0676 · `git cat-file -e HEAD:internal/api/server.go` · `internal/api/server.go`; partial: server slice; restart enrollment path absent |
| AC-02 | P0 | Local admin setup no default password; remote unauthorized API denied; CSRF and scope checks pass. | implemented | b3a0676 · `git cat-file -e HEAD:internal/auth/routes.go` · `internal/auth/routes.go`; partial: authentication slice; complete remote and scope acceptance remains |
| AC-03 | P0 | Pair device with one-time phrase and device key proof; expired, reused, wrong-key and revoked requests denied. | not started | |
| AC-04 | P0 | Same signed Hello/Counter JS bundle runs in watch, iOS, Android and isolated browser preview; stateful button behavior consistent. | implemented | b3a0676 · `git cat-file -e HEAD:packages/preview/src/vm.ts` · `packages/preview/src/vm.ts`; partial: preview VM slice; same signed bundle on all native targets unverified |
| AC-05 | P0 | Native watch connects to home LAN URL using verified TLS, with phone present and independently where supported; record routing limitations. | not started | |
| AC-06 | P0 | Invalid/corrupt release rejected; broken runtime recovers to previous verified release without server. | implemented | b3a0676 · `git cat-file -e HEAD:internal/releases/signing.go` · `internal/releases/signing.go`; partial: signature slice; complete offline recovery remains |
| AC-07 | P0 | JS loop/memory exhaustion terminated; no ungranted filesystem, network, native calls or cross-app reads. | implemented | b3a0676 · `git cat-file -e HEAD:packages/preview/src/worker.ts` · `packages/preview/src/worker.ts`; partial: worker slice; all native sandbox and isolation cases remain |
| AC-08 | P0 | Two apps installed, custom launcher can navigate; immutable recovery remains available after launcher crash. | not started | |
| AC-09 | P0 | Local DB/KV and files isolated, survive restart; full disk reported; safe migration and selective data restore tested. | not started | |
| AC-10 | P0 | Watch dictation/recording path captures and saves; offline capture durable; actual action count and latency measured. | not started | |
| AC-11 | P0 | Outbox survives process kill; response-loss retry does not duplicate server job; job survives server restart and client suspension. | implemented | b3a0676 · `git cat-file -e HEAD:internal/jobs/queue.go` · `internal/jobs/queue.go`; partial: server queue slice; client outbox and restart scenario remain |
| AC-12 | P0 | User-configurable STT and LLM aliases independently work with mock adapters; opt-in real provider test documented. | implemented | b3a0676 · `git cat-file -e HEAD:internal/providers/service.go` · `internal/providers/service.go`; partial: provider slice; full mock and opt-in real workflow remains |
| AC-13 | P0 | Vault injected secret reaches only authorized endpoint; JS/logs/snapshots cannot retrieve it; denied host/path/SSRF cases pass. | implemented | b3a0676 · `git cat-file -e HEAD:internal/connections/broker.go` · `internal/connections/broker.go`; partial: broker slice; end-to-end secret isolation remains |
| AC-14 | P0 | WASM backend handles real starter API, persists data, stops runaway computation, no default network/filesystem. | not started | |
| AC-15 | P0 | Optional OCI app runs on supported rootless host; no Docker requirement for base; policy and unavailable cases tested. | implemented | b3a0676 · `git cat-file -e HEAD:internal/backend/oci/driver.go` · `internal/backend/oci/driver.go`; partial: OCI driver exists; full acceptance and base-server integration remain |
| AC-16 | P0 | Generation diff/extract/rollback and consistent backups work; audit/revocations not rolled back; restore dry-run and confirmation. | not started | |
| AC-17 | P0 | Browser preview uses same real bundle, snapshot/tap/input/screenshot/logs via CLI; no admin origin/secret exposure. | implemented | b3a0676 · `git cat-file -e HEAD:internal/preview/preview.go` · `internal/preview/preview.go`; partial: semantic preview slice; full CLI and isolation acceptance remains |
| AC-18 | P0 | Agent skill install and example scaffold work; agent can build, preview, inspect, fix, deploy and verify using documented commands. | not started | |
| AC-19 | P0 | Linux CI + Android emulator + hosted macOS Apple build/sim evidence; hardware status distinct. | implemented | b3a0676 · `git cat-file -e HEAD:.github/workflows/android.yml` · `.github/workflows/android.yml`; partial: Android CI exists; complete Apple and hardware evidence remains |
| AC-20 | P0 | Threat model reviewed; no unresolved critical/high issues; license/NOTICE and secret scan pass. | implemented | b3a0676 · `git cat-file -e HEAD:docs/THREAT-MODEL.md` · `docs/THREAT-MODEL.md`; partial: threat model exists; open findings prevent acceptance |
| AC-21 | P1 | Watch complication or supported shortcut opens capture quickly; document real hardware interactions. | not started | |
| AC-22 | P1 | QR pairing and LAN discovery on phone; no long-lived keys in QR. | not started | |
| AC-23 | P1 | Native app-owned screenshot/remote debug on authorized physical device, if SDK permits. | not started | |
| AC-24 | P1 | A2UI starter renders supported subset and demonstrates agent-generated interface without widening privileges. | not started | |
| AC-25 | P0 | Local SDK kit scaffolds standalone projects outside the monorepo using pinned pnpm and no public `@smush` dependency; frozen install, build and tests succeed; no publication credentials. | implemented | b3a0676 · `git cat-file -e HEAD:internal/sdkkit/pack.go` · `internal/sdkkit/pack.go`; partial: local kit packer exists; full external scaffold acceptance remains |
| AC-26 | P0 | Raw TypeScript/no-React app and React app execute through the same capability and rendering contracts; no React dependency in core SDK. | implemented | b3a0676 · `git cat-file -e HEAD:packages/ui/src/root.ts` · `packages/ui/src/root.ts`; partial: raw UI contract exists; same-bundle end-to-end parity remains |
| AC-27 | P0 | Canonical registry generates versioned types, docs, CLI discovery and golden fixtures; native/server enforce the same contract; unsupported and denied calls have distinct results. | implemented | b3a0676 · `git cat-file -e HEAD:tooling/src/generate.ts` · `tooling/src/generate.ts`; partial: registry generator exists; native/server enforcement parity remains |
| AC-28 | P0 | Per-install configuration schema validates values, prevents raw secret disclosure, survives offline and restores previous compatible settings with audit. | implemented | b3a0676 · `git cat-file -e HEAD:internal/appconfig/service.go` · `internal/appconfig/service.go`; partial: configuration slice; offline and compatible restore remain |
| AC-29 | P0 | Generated app dependency preparation runs isolated, frozen and without automatic lifecycle scripts; denied dependencies and incompatible runtime imports produce actionable diagnostics. | implemented | b3a0676 · `git cat-file -e HEAD:internal/build/deps.go` · `internal/build/deps.go`; partial: dependency policy slice; full isolation acceptance remains |
| AC-30 | P0 | Cross-platform conformance tests verify bridge errors, timeout, cancellation, stale instance handling and resource budgets; mocks are distinguished from native evidence. | implemented | b3a0676 · `git cat-file -e HEAD:packages/runtime/src/bridge.ts` · `packages/runtime/src/bridge.ts`; partial: bridge slice; cross-platform conformance remains |
| AC-31 | P1 | Optional embedded source editor with explicit save/build and no automatic privileged execution. | not started | |

## Normative requirement IDs

| ID | Status | Notes |
|---|---|---|
| A-01 | implemented | b3a0676 · `git cat-file -e HEAD:clients/apple/Packages/SmushCore/Sources/SmushCore/DeviceKey.swift` · `clients/apple/Packages/SmushCore/Sources/SmushCore/DeviceKey.swift`; partial: Apple identity slice; fallback and device assurance remain |
| A-02 | not started | |
| A-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/releases/signing.go` · `internal/releases/signing.go`; partial: signing slice; complete deployment and replay protection remain · 2a2819e `make verify` CI 47076754356: `internal/releases/canonical_test.go::TestCanonicalSortsAndDropsWhitespace` (partial coverage) |
| API-01 | not started | |
| B-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/build/project.go` · `internal/build/project.go`; partial: project parsing slice; complete project workflow remains |
| B-02 | implemented | b3a0676 · `git cat-file -e HEAD:internal/build/bundle.go` · `internal/build/bundle.go`; partial: bundling slice; complete isolated preparation remains |
| B-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/releases/manifest.go` · `internal/releases/manifest.go`; partial: manifest slice; full release pipeline remains |
| B-04 | implemented | b3a0676 · `git cat-file -e HEAD:clients/apple/Packages/SmushCore/Sources/SmushCore/AckStateMachine.swift` · `clients/apple/Packages/SmushCore/Sources/SmushCore/AckStateMachine.swift`; partial: acknowledgement slice; complete deployment integration remains |
| BE-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/backend/driver.go` · `internal/backend/driver.go`; partial: driver interface exists; integrated routing remains |
| BE-02 | not started | |
| BE-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/backend/oci/driver.go` · `internal/backend/oci/driver.go`; partial: OCI driver exists; all policy and lifecycle requirements remain |
| CFG-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/appconfig/service.go` · `internal/appconfig/service.go`; partial: configuration service exists; offline and restore remain |
| CLI-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/cli/root.go` · `internal/cli/root.go`; partial: CLI root exists; missing command groups remain |
| CLI-02 | not started | |
| EX-01 | not started | |
| G-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/releases/generations.go` · `internal/releases/generations.go`; partial: generation slice; complete CLI and rollback remain |
| G-02 | implemented | b3a0676 · `git cat-file -e HEAD:clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift` · `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift`; partial: Apple cache slice; full recovery acceptance remains |
| G-03 | not started | |
| J-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/jobs/queue.go` · `internal/jobs/queue.go`; partial: durable queue slice; complete worker and API integration remain |
| J-02 | not started | |
| K-01 | implemented | b3a0676 · `git cat-file -e HEAD:packages/sdk/src/index.ts` · `packages/sdk/src/index.ts`; partial: SDK facade exists; native implementation parity remains |
| K-02 | not started | |
| K-03 | implemented | b3a0676 · `git cat-file -e HEAD:clients/apple/Packages/SmushCore/Sources/SmushCore/AppStorageDB.swift` · `clients/apple/Packages/SmushCore/Sources/SmushCore/AppStorageDB.swift`; partial: Apple storage slice; migration and isolation acceptance remains |
| N-01 | not started | |
| N-02 | not started | |
| N-03 | not started | |
| N-04 | not started | |
| O-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/obs/log.go` · `internal/obs/log.go`; partial: logging slice; complete observability integration remains |
| PKG-01 | implemented | b3a0676 · `git cat-file -e HEAD:pnpm-workspace.yaml` · `pnpm-workspace.yaml`; partial: workspace exists; complete toolchain and workflow acceptance remains |
| PKG-02 | implemented | b3a0676 · `git cat-file -e HEAD:packages/protocol/package.json` · `packages/protocol/package.json`; partial: private package exists; complete standalone and distribution checks remain |
| PKG-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/sdkkit/pack.go` · `internal/sdkkit/pack.go`; partial: kit packer exists; independent scaffold acceptance remains |
| PKG-04 | implemented | b3a0676 · `git cat-file -e HEAD:internal/build/deps.go` · `internal/build/deps.go`; partial: dependency policy exists; full OS isolation remains |
| PKG-05 | not started | |
| R-01 | implemented | b3a0676 · `git cat-file -e HEAD:engines/quickjs/shim/smush_engine.c` · `engines/quickjs/shim/smush_engine.c`; partial: engine shim exists; complete platform parity and hardening remain |
| R-02 | implemented | b3a0676 · `git cat-file -e HEAD:packages/ui/src/root.ts` · `packages/ui/src/root.ts`; partial: tree protocol slice; full native conformance remains |
| R-03 | implemented | b3a0676 · `git cat-file -e HEAD:packages/react/src/components.ts` · `packages/react/src/components.ts`; partial: React component slice; native parity remains |
| R-04 | implemented | b3a0676 · `git cat-file -e HEAD:packages/runtime/src/bridge.ts` · `packages/runtime/src/bridge.ts`; partial: bridge slice; cross-platform enforcement remains |
| S-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/api/server.go` · `internal/api/server.go`; partial: server slice; complete deployment and binary acceptance remains |
| S-02 | implemented | b3a0676 · `git cat-file -e HEAD:internal/store/store.go` · `internal/store/store.go`; partial: store slice; complete platform path and backup acceptance remains · 2a2819e `make verify` CI 47076754356: `internal/store/store_test.go::TestOpenUsesWALAndPermissions` (partial coverage) |
| S-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/auth/auth.go` · `internal/auth/auth.go`; partial: authentication slice; complete remote approval and scope acceptance remains |
| S-04 | not started | |
| SDK-01 | implemented | b3a0676 · `git cat-file -e HEAD:packages/sdk/src/index.ts` · `packages/sdk/src/index.ts`; partial: SDK facade exists; complete platform support remains |
| SDK-02 | implemented | b3a0676 · `git cat-file -e HEAD:packages/runtime/src/bridge.ts` · `packages/runtime/src/bridge.ts`; partial: bridge exists; complete host semantics remain |
| SDK-03 | implemented | b3a0676 · `git cat-file -e HEAD:tooling/src/generate.ts` · `tooling/src/generate.ts`; partial: registry generation exists; complete enforcement parity remains |
| SDK-04 | implemented | b3a0676 · `git cat-file -e HEAD:packages/runtime/src/bridge.ts` · `packages/runtime/src/bridge.ts`; partial: bridge exists; complete cancellation and native parity remain |
| SDK-05 | not started | |
| SDK-06 | implemented | b3a0676 · `git cat-file -e HEAD:tooling/src/generate.ts` · `tooling/src/generate.ts`; partial: documentation generation exists; complete SDK documentation remains |
| SDK-07 | implemented | b3a0676 · `git cat-file -e HEAD:packages/testing/test/testing.test.ts` · `packages/testing/test/testing.test.ts`; partial: mock testing exists; native conformance remains |
| SEC-01 | implemented | b3a0676 · `git cat-file -e HEAD:internal/vault/vault.go` · `internal/vault/vault.go`; partial: vault slice; complete grant and offline policy remains · 2a2819e `make verify` CI 47076754356: `internal/vault/vault_test.go::TestRoundtrip` (partial coverage) |
| SEC-02 | implemented | b3a0676 · `git cat-file -e HEAD:internal/connections/broker.go` · `internal/connections/broker.go`; partial: broker slice; full end-to-end policy remains |
| SEC-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/permissions/registry.go` · `internal/permissions/registry.go`; partial: grant slice; full native consent enforcement remains · 2a2819e `make verify` CI 47076754356: `internal/permissions/coverage_test.go::TestAuthorizeIntersection` (partial coverage) |
| SEC-04 | implemented | b3a0676 · `git cat-file -e HEAD:docs/THREAT-MODEL.md` · `docs/THREAT-MODEL.md`; partial: threat model exists; unresolved review findings remain |
| T-01 | implemented | b3a0676 · `git cat-file -e HEAD:.github/workflows/linux-core.yml` · `.github/workflows/linux-core.yml`; partial: CI workflow exists; full HEAD matrix remains pending |
| T-02 | implemented | b3a0676 · `git cat-file -e HEAD:docs/TEST-MATRIX.md` · `docs/TEST-MATRIX.md`; partial: test inventory exists; complete native and hardware coverage remains |
| T-03 | implemented | b3a0676 · `git cat-file -e HEAD:docs/THREAT-MODEL.md` · `docs/THREAT-MODEL.md`; partial: review artifacts exist; unresolved findings remain |
| V-01 | not started | |
| V-02 | not started | |
| V-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/providers/service.go` · `internal/providers/service.go`; partial: provider service exists; complete integration remains |
| W-01 | implemented | b3a0676 · `git cat-file -e HEAD:web/src` · `web/src`; partial: console source exists; full control-plane integration remains |
| W-02 | implemented | b3a0676 · `git cat-file -e HEAD:packages/preview/src/frame.ts` · `packages/preview/src/frame.ts`; partial: preview frame exists; complete isolation acceptance remains |
| W-03 | implemented | b3a0676 · `git cat-file -e HEAD:internal/preview/preview.go` · `internal/preview/preview.go`; partial: preview relay exists; complete native debug workflow remains |

## Blocked gates (owner action required)

- Apple signing: owner follows [Release Checklist §1](RELEASE-CHECKLIST.md#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09) to provision signing and archive/install personal builds.
- Physical Apple Watch and iPhone: owner follows [Release Checklist §2](RELEASE-CHECKLIST.md#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22), records commit, OS versions, LAN routing, capture and results.
- Physical Android: owner follows [Release Checklist §3](RELEASE-CHECKLIST.md#3-android-signed-release-apk-local-keystore--never-commit-keys), installs on hardware and records enrollment, counter and offline results.
