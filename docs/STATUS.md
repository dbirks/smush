# Smush status and requirements matrix

Levels: `not started` / `implemented` / `unit-tested` / `integration-tested` / `simulator-tested` / `physical-device-tested` / `blocked` / `n/a`.
Every claim links the commit, the command that was run and the artifact. Mocks are never hardware evidence.

## Milestones

| Milestone | Status | Evidence |
|---|---|---|
| M0 | not started | |
| M1 | not started | |
| M2 | not started | |
| M3 | not started | |
| M4 | not started | |
| M5 | not started | |
| M6 | not started | |
| M7 | not started | |
| M8 | not started | |
| M9 | not started | |

## User-approved decisions (P-01..P-18)

| ID | Requirement | Status | Evidence |
|---|---|---|---|
| P-01 | Personal development builds first; public distribution is a separate future decision. | not started | |
| P-02 | Apache-2.0 open source. Retain third-party notices and license compatibility. | not started | |
| P-03 | Local JavaScript execution on all native devices; optional remote backends. | not started | |
| P-04 | V1 supports lightweight sandboxed JS backends, external APIs, and optional OCI containers. | not started | |
| P-05 | One administrator, many devices and apps; each device connects to one server in V1. | not started | |
| P-06 | Cached apps, local storage and durable offline request queues. | not started | |
| P-07 | External coding agents are first-class; optional LLM SDK, no mandatory AI provider or built-in coding agent. | not started | |
| P-08 | First release includes watchOS, iOS, Android; Apple Watch is the priority. | not started | |
| P-09 | Owner has an Apple Developer Program account but no local Mac. Hosted macOS builds are required. | not started | |
| P-10 | Server ships as a Go executable; optional OCI deployment for long-running hosting. | not started | |
| P-11 | Local Vite/React/TypeScript administration and interactive previews, agent-operable through a CLI. | not started | |
| P-12 | User-programmable multi-app launcher and immutable recovery, pairing, permission and device controls. | not started | |
| P-13 | User-controlled LLM, speech-to-text and service endpoints; secrets are not exposed by default. | not started | |
| P-14 | Versioned releases, rollback, inspect/diff/extract and safe data restore. | not started | |
| P-15 | Use Smush as product, CLI and local SDK namespace (`@smush/*`); namespace ownership is not assumed. | not started | |
| P-16 | pnpm for JavaScript/TypeScript workspaces and application dependency preparation; uv for Python tooling/examples when needed. | not started | |
| P-17 | React is optional. Framework-neutral capability and rendering contracts are mandatory. | not started | |
| P-18 | Build locally; do not publish packages, images, source, apps or release artifacts externally without separate authorization. | not started | |

## Acceptance tests (AC-01..AC-31)

| ID | Pri | Acceptance test | Status | Evidence (commit · command · artifact) |
|---|---|---|---|---|
| AC-01 | P0 | Fresh Go binary starts embedded console, creates data, works without Node/Docker; restart retains apps/enrollment. | not started | |
| AC-02 | P0 | Local admin setup no default password; remote unauthorized API denied; CSRF and scope checks pass. | not started | |
| AC-03 | P0 | Pair device with one-time phrase and device key proof; expired, reused, wrong-key and revoked requests denied. | not started | |
| AC-04 | P0 | Same signed Hello/Counter JS bundle runs in watch, iOS, Android and isolated browser preview; stateful button behavior consistent. | not started | |
| AC-05 | P0 | Native watch connects to home LAN URL using verified TLS, with phone present and independently where supported; record routing limitations. | not started | |
| AC-06 | P0 | Invalid/corrupt release rejected; broken runtime recovers to previous verified release without server. | not started | |
| AC-07 | P0 | JS loop/memory exhaustion terminated; no ungranted filesystem, network, native calls or cross-app reads. | not started | |
| AC-08 | P0 | Two apps installed, custom launcher can navigate; immutable recovery remains available after launcher crash. | not started | |
| AC-09 | P0 | Local DB/KV and files isolated, survive restart; full disk reported; safe migration and selective data restore tested. | not started | |
| AC-10 | P0 | Watch dictation/recording path captures and saves; offline capture durable; actual action count and latency measured. | not started | |
| AC-11 | P0 | Outbox survives process kill; response-loss retry does not duplicate server job; job survives server restart and client suspension. | not started | |
| AC-12 | P0 | User-configurable STT and LLM aliases independently work with mock adapters; opt-in real provider test documented. | not started | |
| AC-13 | P0 | Vault injected secret reaches only authorized endpoint; JS/logs/snapshots cannot retrieve it; denied host/path/SSRF cases pass. | not started | |
| AC-14 | P0 | WASM backend handles real starter API, persists data, stops runaway computation, no default network/filesystem. | not started | |
| AC-15 | P0 | Optional OCI app runs on supported rootless host; no Docker requirement for base; policy and unavailable cases tested. | not started | |
| AC-16 | P0 | Generation diff/extract/rollback and consistent backups work; audit/revocations not rolled back; restore dry-run and confirmation. | not started | |
| AC-17 | P0 | Browser preview uses same real bundle, snapshot/tap/input/screenshot/logs via CLI; no admin origin/secret exposure. | not started | |
| AC-18 | P0 | Agent skill install and example scaffold work; agent can build, preview, inspect, fix, deploy and verify using documented commands. | not started | |
| AC-19 | P0 | Linux CI + Android emulator + hosted macOS Apple build/sim evidence; hardware status distinct. | not started | |
| AC-20 | P0 | Threat model reviewed; no unresolved critical/high issues; license/NOTICE and secret scan pass. | not started | |
| AC-21 | P1 | Watch complication or supported shortcut opens capture quickly; document real hardware interactions. | not started | |
| AC-22 | P1 | QR pairing and LAN discovery on phone; no long-lived keys in QR. | not started | |
| AC-23 | P1 | Native app-owned screenshot/remote debug on authorized physical device, if SDK permits. | not started | |
| AC-24 | P1 | A2UI starter renders supported subset and demonstrates agent-generated interface without widening privileges. | not started | |
| AC-25 | P0 | Local SDK kit scaffolds standalone projects outside the monorepo using pinned pnpm and no public `@smush` dependency; frozen install, build and tests succeed; no publication credentials. | not started | |
| AC-26 | P0 | Raw TypeScript/no-React app and React app execute through the same capability and rendering contracts; no React dependency in core SDK. | not started | |
| AC-27 | P0 | Canonical registry generates versioned types, docs, CLI discovery and golden fixtures; native/server enforce the same contract; unsupported and denied calls have distinct results. | not started | |
| AC-28 | P0 | Per-install configuration schema validates values, prevents raw secret disclosure, survives offline and restores previous compatible settings with audit. | not started | |
| AC-29 | P0 | Generated app dependency preparation runs isolated, frozen and without automatic lifecycle scripts; denied dependencies and incompatible runtime imports produce actionable diagnostics. | not started | |
| AC-30 | P0 | Cross-platform conformance tests verify bridge errors, timeout, cancellation, stale instance handling and resource budgets; mocks are distinguished from native evidence. | not started | |
| AC-31 | P1 | Optional embedded source editor with explicit save/build and no automatic privileged execution. | not started | |

## Normative requirement IDs

| ID | Status | Notes |
|---|---|---|
| A-01 | not started | |
| A-02 | not started | |
| A-03 | not started | |
| API-01 | not started | |
| B-01 | not started | |
| B-02 | not started | |
| B-03 | not started | |
| B-04 | not started | |
| BE-01 | not started | |
| BE-02 | not started | |
| BE-03 | not started | |
| CFG-01 | not started | |
| CLI-01 | not started | |
| CLI-02 | not started | |
| EX-01 | not started | |
| G-01 | not started | |
| G-02 | not started | |
| G-03 | not started | |
| J-01 | not started | |
| J-02 | not started | |
| K-01 | not started | |
| K-02 | not started | |
| K-03 | not started | |
| N-01 | not started | |
| N-02 | not started | |
| N-03 | not started | |
| N-04 | not started | |
| O-01 | not started | |
| PKG-01 | partial | pnpm workspace has tooling + packages/protocol with exact pins; `pnpm install` clean, root `pnpm sdk:generate`/`sdk:check` run (sdk:pack is a stub). `pnpm exec eslint packages/protocol tooling` -> rc=0 |
| PKG-02 | not started | |
| PKG-03 | not started | |
| PKG-04 | not started | |
| PKG-05 | not started | |
| R-01 | not started | |
| R-02 | not started | |
| R-03 | not started | |
| R-04 | not started | |
| S-01 | not started | |
| S-02 | not started | |
| S-03 | not started | |
| S-04 | not started | |
| SDK-01 | partial | @smush/protocol: schema-derived types + constants + dependency-free validateTree/validateEvent/validateBridgeRequest/validateBridgeResponse/safeJson; `pnpm --filter @smush/protocol test` -> Tests 52 passed (52) |
| SDK-02 | not started | |
| SDK-03 | partial | generator reads protocol/capabilities/*.json (0..n namespaces), emits generated/capabilities.ts + protocol/capabilities/catalog.json; duplicate ids / invalid JSON fail `pnpm sdk:check` (rc=1) |
| SDK-04 | not started | |
| SDK-05 | not started | |
| SDK-06 | partial (generation) | `pnpm sdk:generate` writes docs/sdk/capabilities.md + catalog.json from the same inputs; `pnpm sdk:check` -> 4 generated files up to date; rest of docs/sdk still to write |
| SDK-07 | not started | |
| SEC-01 | not started | |
| SEC-02 | not started | |
| SEC-03 | not started | |
| SEC-04 | not started | |
| T-01 | not started | |
| T-02 | not started | |
| T-03 | not started | |
| V-01 | not started | |
| V-02 | not started | |
| V-03 | not started | |
| W-01 | not started | |
| W-02 | not started | |
| W-03 | not started | |

## Blocked gates (owner action required)

_None recorded yet._
