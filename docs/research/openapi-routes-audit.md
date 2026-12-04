# Audit: is `api/openapi.json` in sync with the routes the server mounts? (API-01, AC-27)

Read-only audit of the route table in `internal/api/wire.go` (+ every package it mounts) against
`api/openapi.json`, of the error-code enums (`internal/httpx`, `protocol/schemas/error.v1.json`,
`api/openapi.json`, SDK constants), and of the tests that guard that parity.
Date: working tree at `main` + unrelated in-flight edits to `internal/obs`.

Headline: **path/method parity is exact — 101 mounted routes, 101 documented operations, zero drift
in either direction** — and it is enforced by `go test ./internal/api/ -run TestOpenAPI`. The real
gaps are one level deeper: per-operation `x-smush-error-codes` lists, HTTP status response entries,
the non-API HTTP surface (console SPA, `/api/v1` catch-all, preview listener) and one phantom code.

## 1. Inventory of mounted routes

`internal/api/wire.go:36` `Server.routeGroups()` returns 20 `routeGroup`s; `mountRoutes()`
(`wire.go:257`) prefixes `/api/v1` unless `Route.Root` and registers each as
`mux.Handle("METHOD /pattern", …)`, panicking on a duplicate `METHOD pattern` key.

Extraction was independent of the test: every `httpx.Route{…}` literal in non-test Go under the
mounted packages, plus the two dynamic cases —
`internal/backend/routes.go:56-67` fans one pattern out over GET/POST/PUT/PATCH/DELETE, and
`internal/snapshots/routes.go:33-37` adds the two generation-inspection routes when `s.gens != nil`
(true for the wired server, `internal/api/server.go:184`).

| owner (group) | ops | owner | ops |
| --- | --- | --- | --- |
| snapshots | 11 | jobs | 4 |
| preview | 10 | registry | 4 |
| releases (deploy + sync groups) | 9 | obs (metrics + logs) | 3 |
| debugsess | 7 | vault | 3 |
| pairing (routes + QR group) | 7 | audit | 1 |
| auth | 6 | api (`ownRoutes`) | 5 |
| providers | 6 | appconfig | 5 |
| backend | 5 | connections | 5 |
| devices | 5 | permissions | 5 |

**Total 101.** Auth split: admin 71, any 16, none 9, device 5. Root-mounted: `GET /healthz`,
`GET /readyz` (`internal/api/info.go:17-18`), `GET /metrics` (`internal/obs/metrics.go:138`).

## 2. Diff, both ways

| direction | result |
| --- | --- |
| Mounted (code) but absent from `paths` | **0** |
| Present in `paths` but not mounted | **0** |
| Mounted but still listed under `x-smush-planned` | **0** |
| `x-smush-package` / `x-smush-auth` / `x-smush-scope` / `x-smush-root` vs the Go `httpx.Route` values | 101/101 agree |
| `security[]` vs `x-smush-auth` (independent reduction) | 101/101 agree |
| Documented `x-smush-error-codes` ⊄ `SmushError.code` enum | 0 |
| Dangling `$ref`s / unused components (schemas, responses, parameters) | 0 |
| Console + Apple/Android client call sites vs documented paths (`web/src`, `clients/apple/.../SmushCore`) | all resolve to documented operations |

`x-smush-planned` holds exactly one entry — `GET /debug/sessions/{id}/commands` (owner `debugsess`) —
which is genuinely not mounted; the mounted neighbours are
`GET /debug/sessions/{id}/commands/{cmd}` and `GET /device/debug/next`.

## 3. Error-code enums

`internal/httpx/httpx.go:22-35` defines 14 codes. Identical 14-item set, no extras, no omissions, in:

* `protocol/schemas/error.v1.json` (`properties.code.enum`) — the canonical wire schema,
* `api/openapi.json` `components.schemas.SmushError.properties.code.enum`,
* `packages/protocol/src/constants.ts` `ERROR_CODES`, `packages/runtime/src/wire.ts` `ERROR_CODES`
  (and their `dist/*.d.ts` builds),
* required/type/additionalProperties/`message.maxLength: 2048` all match the canonical schema
  (`Error` envelope `{error, requestId}` matches `httpx.WriteError`, `httpx.go:287`).

Deliberate subset: `protocol/schemas/capability.v1.json` `$defs.Method.errors` allows 12 codes —
it omits `UNAUTHENTICATED`/`FORBIDDEN`, which are transport/auth failures, never capability
decisions. Consistent with `DENIED`/`INCOMPATIBLE` being used for grants
(`internal/permissions/grants.go:258`, `registry.go:79`).

Enum members that no operation documents:

* `CANCELLED` (499) — produced for *any* endpoint when the request context is cancelled
  (`httpx.go:276`) and by the wasm driver (`internal/backend/wasm/driver.go:312,388`).
* `OFFLINE` — never produced by the server; only mapped to 503 by `httpx.Status` and consumed by the
  CLI exit-code table (`internal/cli/exit.go:94`). Client/host-side code.

## 4. Findings — missing in the spec

Nothing is missing at the path/method level. Everything below is per-operation documentation depth or
non-route HTTP surface.

### 4.1 Per-operation `x-smush-error-codes` under-reports reachable codes

Package-level emission (non-test files) minus the union of that package's documented codes. Each row
is reachable from a real handler; file:line is the emitter.

| operation(s) | codes a caller can actually receive | evidence |
| --- | --- | --- |
| `POST /device/ack` | `STALE_REVISION` (→409, already a documented response entry) | `internal/releases/deploy.go:400`; the contract itself says so: `protocol/schemas/device-ack.v1.json:5` |
| `GET /admin/audit` | `INVALID_ARGUMENT` (→400; no `400` response documented either) | `internal/audit/routes.go:20,27` (`?cursor=`, `?since=` parsing) |
| `POST /apps/{id}/connections/{alias}/request`, `GET /apps/{id}/connections` | `DENIED`, `TIMEOUT`, `UNAVAILABLE` | `internal/connections/broker.go:136,147,230,235,249` |
| `POST /admin/secrets` | `CONFLICT` (→409, no `409` entry) | `internal/vault/vault.go:156` |
| `POST /admin/secrets/{name}/revoke`, `GET /admin/secrets` | `NOT_FOUND` (→404, no `404` entry) | `internal/vault/vault.go:170,223,235` |
| vault ops (any key/DEK failure) | `INCOMPATIBLE` (→422, no `422` entry) | `internal/vault/masterkey.go:76` |
| `POST /devices/{id}/revoke`, `GET /devices*` | `DENIED`, `UNAVAILABLE` (DPoP replay cache full) | `internal/devices/devices.go:90`, `internal/devices/replay.go:35,41` |
| `POST /apps/{id}/jobs`, `GET /apps/{id}/jobs`, `GET /jobs/{id}`, `POST /jobs/{id}/cancel` | `DENIED`, `UNAVAILABLE`, `TIMEOUT` | `internal/jobs/routes.go:134,224,231,238,245` |
| `POST /providers/{alias}/chat`, `…/transcribe`, `/admin/providers*` | `DENIED`, `NOT_FOUND`, `TIMEOUT`, `UNAVAILABLE` | `internal/providers/registry.go:142,181`, `internal/providers/service.go:87,99,110` |
| `POST /enrollments/poll` (denied enrollment) | `DENIED` | `internal/pairing/pairing.go:498` |
| `POST /admin/grants`, `GET /apps/{id}/permissions`, `GET /sdk/capabilities/{method}` | `DENIED`, `INCOMPATIBLE` (→422, no `422` entry) | `internal/permissions/grants.go:258`, `registry.go:76,79` |
| `POST /auth/login` | `NOT_FOUND` → currently folded into 401 by design? It surfaces as an Error body | `internal/auth/password.go:113`, `tokens.go:193,260` |
| `POST /debug/sessions`, `POST /debug/sessions/{id}/…`, `GET /device/debug/next` | `NOT_FOUND` | `internal/debugsess/debug.go:52,83,188,245,283,296` |
| `POST /apps/{id}/backend/{path...}` (all 5 methods) | `CANCELLED` | `internal/backend/wasm/driver.go:312,388`, `internal/httpx/httpx.go:276` |

Status-code response entries that are missing although the code is documented (only `default`
currently covers them): 504 for `TIMEOUT` on all five backend operations; 400 for
`INVALID_ARGUMENT` on `GET /admin/pairing/qr`. There is no `GatewayTimeout` (504) or 499 response
component in `components.responses` at all.

### 4.2 Missing in the code (spec claims work the code does not do)

* **`POST /apps/{id}/config` documents `STALE_REVISION`.** No code path can produce it: `internal/appconfig`
  never references `CodeStaleRevision`, and there is no `expectedVersion` / `If-Match` field in the
  request schema, the Go service, the SDK or the console (grep for `expectedVersion|If-Match` across
  `internal/`, `packages/sdk/src`, `web/src` → no hits). Config writes are last-write-wins with a
  history table (`/apps/{id}/config/history`). Either drop the code or implement the optimistic-
  concurrency field it implies.
* **`GET /readyz` documents `INTERNAL` + a `500` Error response; it never returns either.** The handler
  writes `200 {"status":"ok"}` or `503 {"status":"not_ready","reason":…}` (`internal/api/info.go:29-58`)
  — a body that does **not** validate against `components.schemas.Error`. The operation's own
  `description` says 503, but its `responses` map has no `503` entry. Same class of mismatch, smaller,
  for `GET /healthz` / `GET /info` (`INTERNAL` is unreachable; those handlers only write 200).

### 4.3 Non-route HTTP surface that the spec does not model

`buildAdminHandler` registers three things outside `routeGroups()`, so no test can ever see them:

* `wire.go:234-235` — `/api/v1` and `/api/v1/` → structured `NOT_FOUND` JSON
  (`middleware.go:355`). Documented nowhere: `TestOpenAPISpecPathsAreRelative` *forbids* an
  `/api/v1…` path entry, so there is no legal place for it in `paths`.
* `wire.go:239` — `/` → the embedded console SPA (`internal/web/embed.go:80`, incl. `/assets/*`
  immutable caching and SPA fallback) — only mentioned in prose in `servers[1].description`.
* `Server.buildPreviewHandler` / `web.PreviewHandler` (`internal/web/embed.go:120`) — the preview
  listener on its own port serves static `index.html` + assets; there is no server entry for the
  preview origin at all, and no operations for it.
* Method handling: patterns are registered as `METHOD /path`, so a wrong verb yields Go's plain-text
  `405 Method Not Allowed`, not a `SmushError`. `405` appears zero times in the spec. `HEAD` is
  accepted on every GET route (mux + the SPA handler explicitly allows it) and documented on none.
* Doc nit: `info.description` and `servers[1]` name only `/healthz` and `/readyz` as root paths;
  `GET /metrics` is also root-mounted (`x-smush-root: true`).

### 4.4 Wildcard parameter is undeclared

All five `/apps/{id}/backend/{path...}` operations declare only `id`; the `{path...}` wildcard is not a
parameter anywhere, so generated clients cannot know it is a multi-segment free-form path. The parity
test cannot catch this: its regex `\{([A-Za-z_][A-Za-z0-9_]*)\}`
(`internal/api/openapi_test.go:30`) does not match `{path...}`, so `TestOpenAPIPathParameters` passes
while the wildcard stays undeclared.

## 5. What enforces parity today

`internal/api/openapi_test.go` — five tests, run by `make test-go` → `go test ./...` inside
`scripts/verify.sh:141` (`make verify`), i.e. on every CI run:

* `TestOpenAPIDrift` (AC-27): builds a real `Server` against a temp home and reads
  `srv.routeGroups()` — the same table `mountRoutes()` consumes — then compares `METHOD pattern` in
  both directions, checks `x-smush-package`/`-auth`/`-scope`/`-root`, summaries, 2xx + `default`
  responses, error `$ref`s, `x-smush-error-codes ⊆ SmushError.code`, and that no live route is left
  under `x-smush-planned`.
* `TestOpenAPISecurityMatchesRouteAuth`, `TestOpenAPIPathParameters`,
  `TestOpenAPIPlannedEntriesAreDocumented`, `TestOpenAPISpecPathsAreRelative`,
  `TestOpenAPISmushErrorMatchesProtocolSchema` (spec enum vs `protocol/schemas/error.v1.json` vs the
  14 `httpx.Code*` constants).

Current state: `flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run TestOpenAPI ./internal/api/`
→ `ok github.com/dbirks/smush/internal/api 0.055s`.

Blind spots: (a) only `routeGroups()` is inspected — the three direct `mux.HandleFunc` registrations
and the preview listener are invisible; (b) patterns are compared as literal strings, so `{path...}`
parameters and verb/prefix shadowing between patterns are not modelled; (c) nothing compares
`x-smush-error-codes` with the codes the handlers can return (findings 4.1/4.2 are invisible to CI);
(d) nothing checks that each documented code has its `httpx.Status` HTTP response entry; (e) no
schema-level check that a 2xx `content` matches what the handler marshals (the `/readyz` body proves
this can drift).

## 6. Suggested fixes

1. **Spec-only, cheap, CI-guardable later:** add the reachable codes from 4.1 to each operation's
   `x-smush-error-codes`, and add a `components.responses.GatewayTimeout` (504) plus `400/404/409/422`
   entries where the newly documented code maps to them. Highest-value single line:
   `STALE_REVISION` on `POST /device/ack`, since `protocol/schemas/device-ack.v1.json` already promises it.
2. **Remove or implement** `STALE_REVISION` on `POST /apps/{id}/config` (4.2). If optimistic config
   writes are wanted, that is a code task: add `expectedVersion` to `ConfigSetRequest` + `appconfig`
   service, then the spec entry becomes true.
3. **Fix `/readyz`**: document `503` with its own schema (`{status,reason}` or reuse `StatusResponse`)
   and drop `INTERNAL`; or change the handler to return a real `Problem` via
   `httpx.Errorf(CodeUnavailable|…)` so it matches the shared error contract.
4. **Declare the wildcard**: add a `deepPath`-style free-form parameter (or switch the pattern to a
   documented `{path}` + `x-smush-wildcard: true`) to the five backend operations, and extend
   `pathParamRe` in `openapi_test.go` to accept `{name…}` so the check bites.
5. **Model the non-API surface**: an `x-smush-nonapi` extension (or prose + a `tags` entry) covering
   `GET /` console SPA, the preview listener origin, the `/api/v1` `NOT_FOUND` catch-all and the 405
   behaviour; add a `servers[]` entry for the preview origin. Optionally add
   `TestOpenAPINonRouteHandlersDocumented` asserting the exact set of `mux.HandleFunc` patterns is
   listed, which closes blind spot (a).
6. **Make the enum honest about unused codes**: say in the `SmushError.code` description that
   `CANCELLED` (499) can arise on any endpoint via context cancellation and `OFFLINE` is never
   returned over HTTP (client/CLI-side only), or move them into a separate `x-smush-client-codes`.
7. **Add drift tests for (c)/(d)/(e)** in `openapi_test.go`: per-operation
   `x-smush-error-codes` → required HTTP status entries (a 10-line table driven by `httpx.Status`),
   and an AST check that every `httpx.Code*` literal in the owning package appears in ≥1 operation of
   that owner. Both are mechanical and would have caught every finding in §4.1.
