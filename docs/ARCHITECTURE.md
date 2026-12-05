# Smush architecture and implementation contract

This document is the binding contract between all workstreams. The product spec is
`SMUSH_IMPLEMENTATION_SPEC.md` (requirement IDs like `S-01`, `AC-04` refer to it). When code and this
document disagree, fix one of them in the same change and note it in `docs/DECISIONS.md`.

## 1. Toolchain (pinned)

| Tool | Version | Notes |
|---|---|---|
| Go | 1.27.x (`go.mod`) | pure Go only: **no cgo** in the server (cross-compiles everywhere) |
| Node | >= 26 | only for repo development and app builds, never at server runtime |
| pnpm | 12.27.0 (`packageManager`) | workspaces; `pnpm install --frozen-lockfile` in CI |
| TypeScript | 6.0.3 | 7.x not yet supported by typescript-eslint |
| Vite 8.4.1 · Vitest 5.1.2 · Playwright 1.65.2 · React 19.3.1 + react-reconciler 0.34.0 | | pin exactly, no `^` |
| esbuild Go API | v0.28.2 | `github.com/evanw/esbuild/pkg/api` |
| SQLite | `modernc.org/sqlite` v1.64.0 | driver name `sqlite` |
| CLI | `github.com/spf13/cobra` v1.10.2 | |
| JOSE | `github.com/go-jose/go-jose/v4` v4.1.9 | JWK thumbprints, JWS verify for DPoP |
| JCS (RFC 8785) | `github.com/gowebpki/jcs` v1.0.2 | canonical manifest bytes |
| JSON Schema (Go) | `github.com/santhosh-tekuri/jsonschema/v6` v6.0.3 | validate protocol payloads |
| TOML | `github.com/BurntSushi/toml` v1.6.0 | `smush.toml` |
| WASM | `github.com/tetratelabs/wazero` v1.11.0 (via fastschema/qjs; v1.12.0 breaks it across runtimes) | backend sandbox |
| Backend JS engine | QuickJS-NG via `github.com/fastschema/qjs` v0.0.6 (spike, ADR-0002) | |
| Native/browser engine | QuickJS-NG v0.18.0 (`quickjs-amalgam.zip`, sha256-pinned in `engines/quickjs/VERSION`) | browser: `quickjs-emscripten-core` 0.32.0 + self-built `@jitl/quickjs-ng-wasmfile-release-sync` carrying 0.18.0 (vendored tarball, ADR-0033) |

Python is not used unless a later ADR adds it (uv, P-16).

## 2. Repository layout (who owns what)

```
cmd/smush/main.go              CLI entry: calls internal/cli.Execute()
internal/
  cli/            cobra commands; one file per command group (cmd_<group>.go); output.go = JSON/human/exit codes
  config/         paths (XDG / SMUSH_HOME), server config file, instance lock
  store/          *sql.DB open (WAL, FKs, busy_timeout), migrations/NNN_*.sql (embedded), tx helper
  httpx/          shared HTTP helpers: JSON IO, Problem errors, request IDs, Route type, middleware   [orchestrator-owned]
  api/            server assembly: builds mux from every package's Routes(), auth middleware, embedded web
  auth/           admin bootstrap, Argon2id, sessions, CSRF, scoped CLI tokens, scope checks
  pairing/        enrollment state machine, word list, device code/phrase hashing, approval
  devices/        device records, DPoP verification, access/refresh tokens, revocation, /device/sync, /device/ack
  registry/       apps CRUD
  releases/       manifest model, JCS canonicalisation, Ed25519 signing key, generations, deployments, rollback
  build/          smush.toml parsing, esbuild bundling, import policy, deps install (isolated pnpm)
  objects/        content-addressed object store (sha256), GC
  vault/          AEAD secret storage, master key
  connections/    connection registry + broker (SSRF-safe dialer)
  permissions/    grants matrix, capability registry loading (embedded protocol/capabilities)
  audit/          append-only audit events
  jobs/           durable SQLite job queue + workers
  backend/        driver interface; backend/wasm (QuickJS-on-wazero), backend/oci (podman CLI)
  providers/      LLM/STT provider registry, OpenAI-compatible + fake adapters
  appconfig/      per-install configuration schema/values (CFG-01)
  snapshots/      backups (SQLite online backup), restore
  preview/        preview sessions + semantic debug command relay (W-03)
  debug/          native device debug sessions
  doctor/         `smush doctor` checks
  scaffold/       embedded starter templates (examples/* copied in at build time), `smush init`
  skills/         embedded skills + `smush skills install`
  web/            go:embed of web/dist (built console) + preview origin assets
api/openapi.json               control/device HTTP API (source of truth for routes)
protocol/
  schemas/*.json               wire schemas (JSON Schema 2020-12)          [orchestrator-owned]
  capabilities/*.json          capability registry, one file per namespace
  fixtures/                    golden fixtures shared by Go/TS/Swift/Kotlin
packages/<name>/               @smush/<name>, each: package.json, tsconfig.json, src/, test/
tooling/                       @smush/tooling: schema->TS generation, sdk docs, sdk pack, drift check
web/                           Vite React admin console + preview host page + e2e tests
clients/apple/                 XcodeGen project.yml, Packages/SmushCore (SwiftPM), Watch/, iOS/, Tests/
clients/android/               Gradle wrapper, app/ (Compose), quickjs/ (NDK CMake + JNI)
engines/quickjs/               VERSION (tag + sha256), fetch.sh, LICENSE notes; sources fetched not committed
examples/<name>/               starter projects (also embedded into the binary by internal/scaffold)
skills/smush-app-development/  SKILL.md
scripts/                       fetch-quickjs.sh, secret-scan.sh, verify.sh …
```

## 3. Go conventions

- Every domain package exposes `func Routes(d *httpx.Deps) []httpx.Route` (when it has HTTP surface) and a
  `Service` struct with methods taking `ctx context.Context`. No package imports `internal/api` or `internal/cli`.
- DB access: each package queries only its own tables (see §5). Cross-package reads go through the other
  package's Service. `store.Tx(ctx, db, func(tx *sql.Tx) error)` for transactions.
- IDs: UUIDv7 strings (`github.com/google/uuid` `uuid.NewV7()`); times: `time.Time` UTC, wire RFC 3339 with `Z`.
- Errors: return `*httpx.Problem` (see `internal/httpx/httpx.go`) for anything that reaches a client. Codes are
  the SDK error codes (`UNAVAILABLE`, `DENIED`, `OFFLINE`, `QUOTA`, `TIMEOUT`, `INVALID_ARGUMENT`, `CONFLICT`,
  `STALE_REVISION`, `INCOMPATIBLE`, `INTERNAL`) plus control-plane codes `UNAUTHENTICATED`, `FORBIDDEN`,
  `NOT_FOUND`, `CANCELLED`.
- Logging: `log/slog` JSON. Never log secrets, tokens, phrases, audio or prompts.
- Tests: `go test ./...` and `go test -race ./...`; use `t.TempDir()` for all data; no network.
- `gofmt` and `go vet` clean.

## 4. HTTP API shape

Base: `/api/v1`. JSON. Errors are `{"error":{"code":"NOT_FOUND","message":"…","retryable":false,"details":{}},"requestId":"…"}`
with HTTP status mapping in `httpx`. Every response has `X-Request-Id`. Pagination: `?cursor=&limit=` (max 100),
response `{"items":[…],"nextCursor":"…"|null}`.

Actors and auth (resolved by `api` middleware, exposed via `httpx.ActorFrom(ctx)`):
- `admin`: `Authorization: Bearer smush_adm_<token>` (CLI token file, scoped) or session cookie `smush_session`
  + `X-CSRF-Token` for unsafe methods (web console).
- `device`: `Authorization: DPoP <access token>` + `DPoP: <proof JWS>` header.
- `preview`: none on the admin origin; the preview origin talks only via postMessage to the console.

DPoP htu normalisation (RFC 9449 §4.1; RFC 3986 §6.2, implemented once in
`devices.NormalizeHTU` and applied to both the proof `htu` and the request URL before
comparing): the value must be an absolute `http(s)` URL with a host, otherwise it is
rejected; scheme and host are lowercased; the default port is dropped (80 for http,
443 for https) while any other port is significant; in the path only percent-escapes
of unreserved characters (RFC 3986 §2.3: `ALPHA / DIGIT / "-" / "." / "_" / "~"`) are
decoded (e.g. `%7E` == `~`), every other byte stays escaped and significant, and the
trailing slash is preserved; query and fragment are stripped.

Admin scopes: `admin` (all), `dev`, `deploy`, `logs.read`, `backend.admin`, `vault`, `devices`.

Route ownership (package → routes) is listed in `api/openapi.json` with `x-smush-package`.

## 5. Control database (internal/store/migrations/001_init.sql)

Tables and owning package: servers(store) · administrators, admin_sessions, admin_tokens(auth) ·
enrollments(pairing) · devices, device_tokens, dpop_jti(devices) · apps(registry) · generations, deployments,
signing_keys(releases) · grants(permissions) · secrets(vault) · connections(connections) · jobs(jobs) ·
app_backends(backend) · objects(objects) · snapshots(snapshots) · audit_events(audit) · debug_sessions(debug) ·
preview_sessions, debug_commands(preview) · providers(providers) · app_configs(appconfig) · outbox_receipts(jobs, idempotency).

Column definitions are in `001_init.sql`; add new columns only via new migration files `NNN_<pkg>_<what>.sql`
(one file per worker, never edit an existing migration after it is committed).

## 6. Wire protocol (protocol/schemas)

| Schema | Purpose |
|---|---|
| `error.v1.json` | `{code,message,retryable,details?}` |
| `ui-tree.v1.json` | full-tree commit `{protocol:1,instanceId,revision,root:Node}`; Node = `{id,type,props,children}` |
| `ui-event.v1.json` | `{instanceId,revision,nodeId,eventType,handlerId,payload?}` |
| `bridge-request.v1.json` | `{v:1,requestId,method,methodVersion,args}` |
| `bridge-response.v1.json` | `{v:1,requestId,ok:true,result}` or `{v:1,requestId,ok:false,error}` |
| `manifest.v1.json` | release manifest (B-03) |
| `capability.v1.json` | one capability registry record (SDK-03) |
| `smush-toml.v1.json` | app project manifest (B-01), validated after TOML decode |
| `device-sync.v1.json` | `/device/sync` response |
| `device-ack.v1.json` | `/device/ack` request |

UI node types (R-03) and their allowed props are defined in `ui-tree.v1.json` `$defs`. Limits: depth ≤ 32,
watch ≤ 500 nodes / 256 KiB serialized, phone ≤ 2000 nodes. Handler props (`onPress`, `onChange`, `onSubmit`,
`onToggle`) carry opaque string tokens `h<digits>`.

### 6.1 Guest ↔ host bridge (what every runtime implements: browser preview, Swift, Kotlin, Go tests)

The guest bundle is an IIFE that assigns `globalThis.__smushApp = { kind: "script"|"react", default: <fn|Component> }`.
The host provides exactly these globals before evaluating the bundle (nothing else: no fetch, no DOM, no std/os):

```
__smushHost.post(json: string): void          // guest -> host messages (bridge requests, ui commits, logs)
__smushHost.now(): number                     // ms epoch (deterministic in tests)
setTimeout / clearTimeout                     // host-implemented, bounded (max 256 pending)
console.log/info/warn/error                   // routed to app log ring, bounded
```

The host delivers messages to the guest by calling `globalThis.__smushGuest.receive(json: string)` and then
draining pending jobs with a deadline. `@smush/runtime` installs `__smushGuest = {receive, start}` and owns the event pump.
After evaluating the bundle the host calls `__smushGuest.start()` once (it runs the app entry); a bundle with no `start` is
a raw fixture that rendered during evaluation.

Guest → host message union (`type` field): `bridge.request` (bridge-request.v1), `ui.commit` (ui-tree.v1),
`log` `{level,message}`, `ready` `{entryKind}`, `fatal` `{message,stack?}`.
Host → guest: `bridge.response` (bridge-response.v1), `ui.event` (ui-event.v1), `lifecycle` `{phase:"start"|"resume"|"suspend"|"stop"}`.

Every message is a JSON string ≤ 1 MiB; hosts reject larger, cyclic, NaN/Infinity. Fixtures for every message
type live in `protocol/fixtures/bridge/*.json` and `protocol/fixtures/ui/*.json`; all four runtimes test against them.

## 7. TypeScript packages

| Package | Depends on | Exports |
|---|---|---|
| `@smush/protocol` | – | generated types from schemas (`src/generated/`), constants, `validateTree()`, error codes |
| `@smush/runtime` | protocol | `installGuest()`, bridge `call(method, args, {version,timeoutMs})`, event pump, timers shim |
| `@smush/ui` | protocol, runtime | `node(type, props, children?)`, `ui.createRoot()`, `root.render(node)`, handler table |
| `@smush/sdk` | protocol, runtime | namespaces `device, capabilities, config, ui(delegates), navigation, apps, storage, db, files, voice, connections, backend, jobs, ai, outbox, haptics, notifications, permissions, log` |
| `@smush/react` | ui, react, react-reconciler | host components `Screen, VStack, …`, `mount(Component)` |
| `@smush/preview` | protocol | browser host: QuickJS-NG VM in a Worker, DOM renderer, fake capability providers, debug snapshot API |
| `@smush/server` | protocol | backend handler types `handle(request, context)`, `ctx.db`, `ctx.log` |
| `@smush/client` | protocol | Node control-plane client (fetch) |
| `@smush/testing` | protocol, runtime | `createMockHost()`, capability fakes, fixture loaders (never bundled into apps) |
| `@smush/create-app` | client | thin wrapper that shells `smush init` with argument validation |

Every package: `"private": true`, `"type": "module"`, `exports` with `types` + `import` → `dist/`, `build` = `tsc -p tsconfig.build.json`,
`typecheck` = `tsc --noEmit`, `test` = `vitest run`. Source in `src/`, tests in `test/*.test.ts`. `workspace:*` deps.
No DOM lib in protocol/runtime/ui/sdk/react/server (tsconfig `lib: ["ES2022"]`).

## 8. Build pipeline (internal/build)

`smush build --project DIR` → read `smush.toml` → validate → esbuild Go API: `Bundle:true, Format:IIFE,
Platform:neutral, Target:ES2020, MainFields:["module","main"], Conditions:["smush","import","default"], Write:false,
Metafile:true, LegalComments:none, Charset:UTF8, JSX: automatic, JSXImportSource:"react",
Define:{"process.env.NODE_ENV":"\"production\""}`. Release builds (`smush deploy`) set `Minify` (whitespace, identifiers,
syntax; never property mangling, because `__smushApp`/`__smushHost`/`__smushGuest` and JSON wire keys cross the bundle
boundary); `smush build` is unminified unless `--minify`. Inputs matching `*.development.js` fail the build, and the result
warns at 50% of the target size limit (docs/research/bundle-size.md). A synthetic entry wraps the user entry:
`import { installGuest } from "@smush/runtime"; import * as m from "<entry>"; globalThis.__smushApp = {kind: "<entry_kind>", default: m.default}; installGuest();`.
The `installGuest` part is emitted when package.json declares `@smush/runtime` (every starter and `smush sdk install` add it);
without it the bundle never starts in a host.
Resolution: `@smush/*` resolves to the SDK kit (`node_modules/@smush/*` in the project). Import policy rejects
Node builtins (`fs`, `node:*`, …), dynamic `import()` of non-literal, `.node` files, and packages outside the
lockfile. Output: bundle bytes (deterministic), metafile report, dependency report. Then `releases` turns it into
a generation (objects + manifest + signature).

## 9. Preview isolation (W-02, SEC-04)

`smush serve` opens two listeners: admin `127.0.0.1:8080` and preview origin `127.0.0.1:8081`
(`--preview-listen`). The preview origin serves only `@smush/preview` static assets with CSP
`default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'none'`
and no cookies. The console embeds it in `<iframe sandbox="allow-scripts">` and sends the bundle + fixtures by
`postMessage` with an origin check on both sides. The preview never calls the admin API.
Semantic debug (`smush ui snapshot|tap|…`) goes CLI → admin API (`/api/v1/preview/sessions/{id}/commands`) →
console page (long-poll) → postMessage → preview → result back. For headless CLI use, `smush preview start`
drives the console page with Playwright when available, else returns `UNAVAILABLE` with a remedy.

## 10. Ports for tests and workers

Workers pick random ports in 9000–9999. CI uses 18080/18081.

## 11. Native clients

Shared C engine: QuickJS-NG amalgamation fetched by `scripts/fetch-quickjs.sh` into `engines/quickjs/src/`
(gitignored) and verified against the sha256 in `engines/quickjs/VERSION`.
Apple: `clients/apple/project.yml` (XcodeGen, generated in CI), SwiftPM package `Packages/SmushCore` with targets
`CQuickJS` (C, the amalgamation + `smush_shim.c`), `SmushCore` (API client, crypto, storage, runtime, renderer
model), app targets `SmushWatch` (watchOS 10) and `SmushPhone` (iOS 17), SwiftUI.
Android: `clients/android` Gradle (Kotlin DSL, version catalog), module `quickjs` (NDK CMake + JNI shim
`smush_jni.c`), module `app` (Compose, minSdk 26). Both implement §6.1 and run the shared fixtures.

### Device sync contract

`GET /api/v1/device/sync` returns the authenticated device's live grants and
chronological `trustRotations` in the device-sync v1 schema. Grant `appId` is
`apps.id` (the UUID), and rotation `statement` is a string containing the exact
canonical UTF-8 bytes signed by the previous key.

**Signing-key retention (M6-001).** Both `trustRoot` and `trustRotations` are
capped at 32 entries by the schema, and the server enforces that bound before
emitting a response: the trust root is the retained window of the signing chain —
the active key plus the 31 most recently retired keys — and `trustRotations` is
the at-most-31 statements linking that window, each signed by a still-retained
key. Older `signing_keys` rows are never deleted while signed generations
reference them; the window simply slides forward. A device whose pinned key has
fallen out of the window (it enrolled long enough ago that every key it pins was
superseded) can no longer verify new releases and must re-enroll. Sync fails with
a typed `INTERNAL` error rather than emit an over-cap response (caps: `trustRoot`
32, `trustRotations` 32, `apps` 2000, `grants` 512).

Per-install config (CFG-01, AC-28): each `apps[]` entry carries `config` =
`{version, values, aliases}` — exactly the `config.get` result, computed by
`appconfig.Effective(app, device, manifest.configSchema)` — and omits it when the release
declares no `configSchema`. Hosts persist the last received config per app (with the release
journal / app metadata) and answer `config.get` from that cache, so it works offline. On
receipt the host validates `values` against the active release's schema; an invalid or
incompatible value is ignored and the previous compatible config stays in use. Every
appconfig `Set` and `Rollback` writes an `internal/audit` record. Top-level `configVersion`
is deprecated and stays 0.

### Outbox replay contract

Replay targets are `POST /api/v1/providers/{alias}/chat?app=<apps.id>` and
`POST /api/v1/apps/{id}/connections/{alias}/request`, where `{id}` is the
`apps.id` UUID. Device calls (always, including outbox replays) require an `Idempotency-Key` header (optional for admin callers) and must return the
stored response for the same key and body within 24 hours without calling the
upstream again. Reusing a key with a different body during that period returns `409 CONFLICT`.

The receipt is **crash-safe**: the `(key, body)` reservation is written in its
own transaction as `in_progress` *before* the upstream call is dispatched, and is
settled to `done` (with the stored response) only after the handler returns. A
replay of a key stuck in `in_progress` — the process died between reservation
and settle, or the previous attempt is still running — returns `409 CONFLICT`
"previous attempt outcome unknown" (non-retryable), because the server cannot
know whether the upstream side effect already happened; the client must not
blindly re-execute.

## 12. App job kinds (J-01, AC-11)

An app declares each background job kind it runs, and its backend bundle implements them.
The server runs a claimed job on the backend generation recorded when the job was submitted.

**Declaration.** `smush.toml` declares kinds with `[[backend.jobs]] type = "research"` and `safe_to_retry = false`.
- Types match `^[a-z][a-z0-9_.-]{0,63}$`, with at most 32 per app and no duplicates.
- A declared kind requires `[backend]` with an `entry`; `internal/build` rejects anything else with INVALID_ARGUMENT, citing the field.
- The build copies the declarations into the manifest as `backend.jobs: [{type, safeToRetry}]`. The fields are in `protocol/schemas/manifest.v1.json`, and the Go struct `releases.Backend.Jobs []BackendJob` uses the same JSON tags.
- The manifest is signed, so the declaration is part of the generation.

**Bundle.** The backend entry module may export `jobs`, an object mapping each type to a handler.
- `BundleBackend` boots the bundle with `globalThis.__smushBackend = {handle: m.handle ?? m.default, jobs: m.jobs}`.
- `handle` becomes optional when `jobs` is present.
- `Validate` and `Prepare` accept a bundle exporting either.
- `@smush/server` exports these types:
  - `JobContext = BackendContext & {job: {id: string; type: string; attempt: number}}`
  - `JobHandler<I = unknown, R = unknown> = (input: I, ctx: JobContext) => R | Promise<R>`
  - `defineJobs<T extends Record<string, JobHandler>>(jobs: T): T`, an identity helper for typing.
- A handler has the same sandbox and limits as `handle` (fresh guest, `ctx.db`, `ctx.log`, BE-02 budgets, including the 5 s wall clock).
- Its JSON-serialisable return value becomes the job `result`, and `undefined` becomes `null`. A result larger than `MaxResponseBytes` fails with QUOTA, non-retryable.
- A throw fails the attempt as INTERNAL, retryable, unless the thrown value has `retryable === false`.
- A missing handler for the type fails the job as UNAVAILABLE, non-retryable.

**Submit.** `POST /apps/{id}/jobs` (`jobs.Routes(q, jobs.RouteDeps{Resolve})`) works in this order:
1. An existing job with the same (app, device, idempotency key) is returned unchanged, as today, before any validation. Outbox replays therefore stay stable across deploys.
2. `Resolve(ctx, appID, actor)` returns the generation and its declared kinds:
   - for a device actor, the generation healthy on that device (wire.go `deviceGeneration`);
   - for an admin or dev actor, the latest generation.
3. With no generation, or a generation with no backend, the response is `UNAVAILABLE` ("app has no deployed backend").
4. A type that is not declared is rejected with `INVALID_ARGUMENT` ("job type %q is not declared in smush.toml [[backend.jobs]]").
5. The job row stores `generation` and `safe_to_retry`. Migration `006_job_kind_policy.sql` adds `safe_to_retry INTEGER NOT NULL DEFAULT 0` to `jobs`.
- A nil `Resolve` skips steps 2–4 (unit tests only). `internal/api/wire.go` always sets it.

**Claim.** The replay guard becomes `(safe_to_retry = 1 OR type IN (<RegisterKind safe types>))`.
- An expired lease on a kind declared `safe_to_retry = false` becomes `unknown_outcome`, as today.
- `RegisterKind` remains for server-internal kinds.

**Dispatch.** `jobs.Runner.Fallback Handler` runs any claimed job whose type has no `Register`ed handler. The Runner keeps the existing UNAVAILABLE failure when `Fallback` is nil. `wire.go` sets it to `backendMgr.RunJob`.
- `(*backend.Manager).RunJob(ctx, job *jobs.Job)` must not import `jobs`. Pass a `backend.JobInvocation{AppID, Generation, DeviceID, JobID, Type, Attempt, Payload}` and adapt it in wire.go.
- `RunJob` works in this order:
  1. Resolve the app.
  2. Load that exact generation.
  3. Call `EnsureStarted`.
  4. Call the driver's optional `backend.JobDriver` interface, `InvokeJob(ctx, bctx Context, job JobRequest) (json.RawMessage, error)`. A driver without it is UNAVAILABLE, non-retryable. The OCI driver does not implement it in V1.
- It shares the Manager's concurrency limit and `recordLog`.
- `wasm.Driver.InvokeJob` evaluates `globalThis.__smushBackend.jobs[type](input, ctx)`. Here `ctx` is the `handle` context plus `job`, and `input` is the stored job payload. Native hosts send the SDK's `jobs.submit` `input` as `payload`.
- Errors come back as `*httpx.Problem`, so `toProblem` keeps their retryability.

**Example.** Idea Inbox declares `[[backend.jobs]] type = "research"` and `safe_to_retry = true`. Its handler is deterministic: it writes `research/<ideaId>` to `ctx.db` and returns the same value. This makes the outbox submit → server job → result path testable end to end (AC-11 server-kill test `internal/api/jobs_sigkill_test.go`).
