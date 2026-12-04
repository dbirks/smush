# SDK docs audit vs the capability registry

Audit of `docs/sdk/*.md` (everything except `docs/sdk/devices.md`, held by the
orchestrator) against the source of truth:

- `protocol/capabilities/*.json` — 19 namespaces, **53 methods** (checked with
  `node protocol/capabilities/check.mjs` and a direct count).
- `protocol/schemas/error.v1.json`, `ui-tree.v1.json`, `ui-event.v1.json`,
  `smush-toml.v1.json` — where the docs cite them.
- `packages/sdk/src`, `packages/runtime/src`, `packages/ui/src`,
  `packages/react/src`, `packages/testing/src`, `packages/client/src`,
  `packages/server/src`, `packages/preview/src/providers`, `internal/build`,
  `internal/backend`, `internal/cli`, `clients/apple/…/Outbox.swift`,
  `clients/android/…/Outbox.kt` — code-sample imports, exports, CLI flags and
  native limits.

Date of audit: against the working tree as of this branch (main + local
workstream changes). Line numbers below refer to the fixed files.

## `docs/sdk/capabilities.md` (generated)

Verified, not edited: `pnpm sdk:check` reports all generated files up to date,
and an independent field-by-field diff of every method table (grant, targets,
location, interaction, offline, timeoutMs, errors, limits, sensitive) against
`protocol/capabilities/*.json` found **0 mismatches across all 53 methods**.
Never hand-edit this file (`tooling/src/generate.ts` is the only writer).

## Findings and fixes

| Doc | Line | Claim (before fix) | Registry / code says | Fixed? |
| --- | --- | --- | --- | --- |
| errors-and-cancellation.md | 7 | Example: `voice.dictate: timed out after 30000ms`, `details.timeoutMs: 30000` | `voice.dictate` `timeoutMs = 130000` (user-initiated policy) | yes → 130000 |
| errors-and-cancellation.md | 37 | `OFFLINE` row cites `backend.call`; says queued-offline methods are `storage.set`, `db.put`, `jobs.submit`, `outbox.enqueue` | No `backend.call` (it is `backend.request`); no `db.put`; registry `offline: "queued"` = exactly `jobs.submit`, `voice.transcribe`; `storage.set`/`outbox.enqueue` declare `offline: "works"` | yes |
| errors-and-cancellation.md | 41 | `CONFLICT` declared by "`db.*` put/delete with expected revision, `files.*`, `jobs.*`, `backend.call`, outbox" | No expected-revision parameter exists in any `db.*` input schema; `db.delete` does not declare `CONFLICT`; full declaring set: `db.insert`/`update`/`createCollection`/`transaction`, `storage.transaction`, `files.write`, `jobs.submit`/`cancel`, `backend.request`, `navigation.pop`, `outbox.enqueue`/`retry`/`cancel` | yes (row rewritten) |
| README.md | 18 | devices.md "derived from the registry `platforms`/`targets` fields" | Registry files carry only `namespace`/`description`/`methods`; methods carry `targets` — there is no `platforms` field (check.mjs invariant) | yes → `targets` |
| README.md | 67 | `smush sdk describe` prints `location` "(device/sandbox/server)" | Registry `location` values used by v1 are `device` and `server`; the CLI prints them verbatim (`internal/cli/cmd_sdk.go`) | yes |
| offline.md | 34–37 | outbox "has **no preview provider**, so `outbox.*` answers `UNAVAILABLE` in browser preview" | Registry lists `preview` in `targets` for all four `outbox.*` methods, and `packages/preview/src/providers/outbox.ts` is registered in `providers/index.ts` | yes |
| offline.md | 65 | "the Android host currently allows 1000 rows / 5 MiB" | `clients/android/…/Outbox.kt`: `MAX_ITEMS_PER_APP = 512`, `MAX_TOTAL_BYTES_PER_APP = 5 MiB`, same as Apple (`maxItemsPerApp = 512`) | yes |
| environments.md | ~14 (quick table) | Backend entry: "exported `Handler` / `Router` from `smush.toml [[backend.http]]`" | `smush-toml.v1.json` `backend` table = `kind`/`entry`/`image`/`connection`/`jobs`; there is no `backend.http` key anywhere in the repo; entry is `backend.entry` with a `Handler` export | yes |
| environments.md | 85 | Build wraps entry as `{ handle: m.handle ?? m.default }` | `internal/build/bundle.go` emits `{ handle: m.handle ?? m.default, jobs: m.jobs }` | yes |
| environments.md | 93–96 | "public HTTP route … not wired yet (`internal/api/wire.go` carries `TODO(backend)`); `backend.request` against a real server is (planned)" | `backend.Routes` is mounted by `routeGroups()` in `internal/api/wire.go` and served on `/apps/{id}/backend/{path…}` (`internal/backend/routes.go`); no `TODO(backend)` remains in `wire.go` | yes |
| migration.md | 117–118 | "there is no `smush devices` subcommand yet" | `internal/cli/cmd_parity.go` registers `smush devices list|revoke|capabilities` | yes |
| examples.md | 22–25 | "There is no separate `smush build` subcommand: deploy is the build path." | `smush build --project DIR [--minify --target …]` exists (`internal/cli/cmd_parity.go`) | yes |

No mismatches found in `docs/sdk/dependencies.md` and `docs/sdk/components.md`
(claims cross-checked: rejection messages in `internal/build/policy.go` /
`identity.go`, size limits 2 MiB watch / 10 MiB others, all 20 node types and
per-type prop tables vs `ui-tree.v1.json`, style token ranges, event payload
matrix vs `ui-event.v1.json`, handler token pattern `^h[0-9]{1,15}$`).
`capabilities.md` — see above, byte-clean.

## Claims verified correct (selected)

- 14 error codes, `message` ≤ 2048 (`error.v1.json`); unknown codes normalize
  to `INTERNAL`; teardown rejects with `SmushError("CANCELLED", "runtime shut
  down before the response arrived", retryable: false)` (`packages/runtime`).
- Quota constants: `MAX_PENDING_CALLS = 256` (thrown in `bridge.ts`, defined in
  `errors.ts`), `MAX_LISTENERS = 256` (`events.ts`), `MAX_HANDLERS = 500`
  (`packages/ui/src/handlers.ts`); `timeoutMs: 0` disables the timer, negative
  → `INVALID_ARGUMENT` (raw `call()` only).
- `@smush/sdk` exports `capability`, `invoke`, `call`, `SmushError` + all 19
  namespaces and deliberately not `ui.mount`/`ui.createRoot`; unknown
  capability → `INCOMPATIBLE` "unknown capability … not in the generated
  registry" before posting (SDK-03).
- `ai.chat 120/h` (`maxPerHour: 120`), `jobs.submit maxPerHour: 200`,
  `outbox maxItems: 512 / maxPayloadBytes: 262144`; outbox backoff
  `min(900000, 2^attempt×1000)` jittered ×0.8–1.2, terminal after 8 attempts,
  7-day terminal retention — matches both native hosts.
- `outbox.enqueue` input patterns as documented (operation
  `[a-z][a-zA-Z]*(\.[a-zA-Z][a-zA-Z]*){1,2}` ≤64, key `[A-Za-z0-9_-]{8,64}`,
  target ≤128).
- `permissions.request` error set quoted in offline.md matches the registry.
- Preview offline simulation fails every `location: "server"` method with
  `OFFLINE` (`packages/preview/src/providers/index.ts`), unregistered method →
  `UNAVAILABLE`, denied sim permission → `DENIED`.
- `@smush/testing` `memoryFakes` options `storageQuotaBytes`, `jobsMaxPerHour`,
  `outboxMaxItems`; `createMockHost` exported.
- `@smush/client`: `createClient`, `SmushApiError`, `pageQuery` (limit 1..100),
  `clientMethods`, `listApps`, `listGenerations`, `listDevices`.
- `@smush/server`: `context`, `router`, `json`, `HttpError`, `Handler`/`Router`
  types; backend budgets 32 MiB / 5 s wall / 1 MiB in+out / 4 concurrent
  (`internal/backend/driver.go DefaultLimits`, BE-02).
- Every code sample's imports exist: `@smush/ui` (`node`, `ui.createRoot`,
  `mount`), `@smush/react` (all 20 host components, `useLifecycle`,
  `SmushErrorBoundary`), `@smush/sdk` namespaces used in samples.
- examples.md CLI surface: `smush init`, `smush deploy --device|--all`,
  `smush preview start`, `smush ui snapshot|tap|logs` (all exist); the listed
  larger starters exist under `examples/`; react pinned `19.3.1`.

## Registry methods not mentioned in any hand-written doc

All 53 methods are covered by the generated `capabilities.md` and
`catalog.json`. These 21 appear in **no** hand-written guide (and not in
`devices.md`, which is namespace-level):

`db.collections`, `db.createCollection`, `db.delete`, `db.transaction`,
`db.update`, `files.list`, `files.read`, `files.remove`, `files.write`,
`log.debug`,
`log.error`, `log.warn`, `navigation.openApp`, `navigation.pop`,
`navigation.push`, `navigation.replace`, `notifications.permission`,
`notifications.request`, `storage.delete`, `storage.keys`,
`storage.transaction`.

Suggest covering at least `navigation.push/pop/replace` and `files.*` in
examples or a cookbook guide.

## Non-issues (correctly non-method tokens)

`storage.db`, `storage.local`, `outbox` (grants); `backend.entry`,
`backend.kind` (smush.toml keys); `backend.DefaultLimits` (Go); `db.get` in the
backend sample (the `ctx.db.get` backend API, not a capability);
`ui.mount`/`ui.createRoot` (`@smush/ui` host API); `apps.id` in offline.md is
the app-id placeholder in a URL template — worth rewording someday but not a
registry mismatch.

## Notes for the orchestrator

- `docs/sdk/errors-and-cancellation.md` quota table attributes
  `MAX_PENDING_CALLS` to `packages/runtime/src/bridge.ts`; the constant is
  *defined* in `errors.ts` and *thrown* in `bridge.ts` — behaviorally correct,
  left as is.
- Registry itself was not changed; no `pnpm sdk:gen` / fixture regeneration
  needed (`pnpm sdk:check` still reports 4 generated files up to date after
  these doc-only edits).
