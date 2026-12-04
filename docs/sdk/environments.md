# Environments: device JS, sandbox backend, trusted admin (SDK-06, SEC-01)

Smush runs your code in three places. They have different APIs, different trust,
and different failure modes. The most common authoring bug is assuming one
environment's API exists in another — `fetch` in device code, `@smush/sdk` in
backend code, `@smush/client` in an app bundle. None of those work.

## Quick table

| | **Device JS (guest)** | **Sandbox backend** | **Trusted admin** |
| --- | --- | --- | --- |
| Where it runs | QuickJS-NG guest VM inside the native host, or the QuickJS-NG WASM worker in browser preview | QuickJS-NG sandbox on the server, per request | Your Node process: `smush` CLI, scripts, CI |
| npm package | `@smush/sdk` + `@smush/ui` (+ `@smush/react`) | `@smush/server` | `@smush/client` |
| Entry shape | IIFE assigning `globalThis.__smushApp` | exported `handle` / `default` (`Handler`) from `smush.toml` `backend.entry` | plain Node program |
| Globals provided | `__smushHost.post/now`, `setTimeout/clearTimeout`, `console.*`, `__smushGuest` | `globalThis.smush` (`{ db, log }`) — see `context()` | all of Node |
| Network from your code | **No** — no `fetch`, no sockets | **No** — no `fetch`, no sockets; use a brokered connection | Yes, you are the caller |
| DOM | **No** | **No** | **No** (jsdom is not available to app bundles) |
| Node built-ins | **No** (`node:*` rejected at build) | **No** | Yes |
| Sees secrets | Never — opaque aliases only | Never — secrets injected by the broker at request time | Only what the API returns (values are write-only by default) |
| Capability calls | `@smush/sdk` namespaces over the bridge | not available; `ctx.db`, `ctx.log` only | control API over HTTPS (`@smush/client`, `/api/v1`) |
| Who decides permissions | native host, per call (R-04) | server policy + app's grants | your admin token's role |
| Data you can touch | this app's own storage/DB/files, brokered requests | this app's backend key/value namespace | every app, device, generation, secret — by token scope |
| Trust level | untrusted app code | untrusted app code, server-hosted | trusted operator tooling |
| Tests | `@smush/testing` mock host + fixtures | `pnpm test` (vitest) in the project; `go test ./internal/backend/...` for the host | API integration tests |

## Device JS (the guest)

The bundle is an IIFE that assigns `globalThis.__smushApp = { kind, default }`
(ARCHITECTURE §6.1). Before it evaluates, the host installs exactly:

```text
__smushHost.post(json: string): void
__smushHost.now(): number
setTimeout / clearTimeout            // bounded, max 256 pending
console.log / info / warn / error    // routed to the app log ring
```

Nothing else. No `fetch`, no `XMLHttpRequest`, no `localStorage`, no DOM, no
`process`, no `Buffer`. Your code reaches the world through the bridge:

```ts
import { storage, db, haptics } from "@smush/sdk";
import { ui, h, Text, VStack } from "@smush/ui";

const value = await storage.get("theme");          // grant: storage.local
await db.insert("ideas", { text: "ship it" });     // grant: storage.db
await haptics.play("success");
```

- Every call is validated host-side against your app identity, its grants from
  `smush.toml`, the platform target, and per-method budgets (R-04). Arguments
  cannot forge the context.
- `@smush/sdk` re-exports `capability`, `invoke`, `call`, `SmushError` and the
  namespaces; it deliberately does **not** re-export `ui.mount`/`ui.createRoot`
  (that would create the forbidden `sdk → ui` edge). Import UI from `@smush/ui`.
- Server-located methods are still callable from here — you go through
  `backend.request`, `connections.request` or `jobs.submit`, and the server does
  the network on your behalf with the brokered secret.

## Sandbox backend (`@smush/server`)

Backend code is the same app's logic, run on the server instead of the device.
It is still untrusted app code: same build rules, no Node built-ins, no network
from inside the sandbox. It gets a data plane and a log, nothing else.

```ts
import { context, router, json, HttpError } from "@smush/server";

const routes = router();
routes.on("GET", "/entries/:id", async (req, ctx, params) => {
  const row = await ctx.db.get(`entry:${params.id}`);
  if (row === undefined) throw new HttpError(404, "no such entry");
  return json(200, { id: params.id, row });
});
export default routes.handle;
```

- `ctx` is a `BackendContext`: `{ appId, deviceId, generation, db, log }`. `db`
  is `get/set/delete/list(prefix, limit)` over your app's backend namespace —
  not the device `db` namespace, and no SQL.
- `context({ appId, deviceId, generation })` rebuilds that object from the
  sandbox-installed `globalThis.smush`; calling it outside a Smush sandbox throws
  deliberately.
- Your entry is `backend.entry` in `smush.toml` with `backend.kind = "wasm-js"`;
  the build wraps it as `globalThis.__smushBackend = { handle: m.handle ?? m.default, jobs: m.jobs }`
  (`internal/build/bundle.go`), so export `handle` (or `default`), optionally
  `jobs` via `defineJobs`, and let your `router()` decide the path. Requests are
  JSON with a bounded body (BE-01).
- One invocation per request in a **fresh** guest — no state across requests, no
  background work. Budgets (BE-02, `backend.DefaultLimits`): 32 MiB WASM heap, 5 s
  wall clock, 1 MiB request and response, 4 concurrent invocations. Response
  headers are filtered to `content-type`, `cache-control` and `x-*`.
- The public HTTP route that reaches a backend is wired: `backend.Routes` is
  mounted by `internal/api/wire.go` and served under
  `/api/v1/apps/{id}/backend/{path…}`, so device `backend.request` goes to the
  real sandbox on a running server; preview serves it from fixtures.
- Outbound calls from the backend go to a **brokered connection** (admin-created
  alias + secret). Your code passes a path and body; the server attaches the
  credential. You never see it.

## Trusted admin (`@smush/client`)

Node-side control-plane client for the admin/device API (`api/openapi.json`).
This is operator tooling, not an app dependency.

```ts
import { createClient } from "@smush/client";

const admin = createClient({ server: "https://smush.lan:8443", token: process.env.SMUSH_TOKEN! });
const apps = await admin.listApps({ limit: 50 });
```

- Plain `fetch`, one method per documented route, cursor pagination via
  `pageQuery()` (server caps `limit` at 100).
- Errors are always `SmushApiError` with `status`, `code`, `message`,
  `requestId`, `retryable`, optional `details`. `toJSON()` is safe to log; the
  bearer token never appears in it, nor in the error, nor in anything the
  package prints.
- `clientMethods` lists the exported method names if you want to check coverage.
- Creating secrets, changing grants, enrolling devices, deploying or restoring
  generations live **here** (or in the CLI), never in the app SDK (K-01).
- The same surface is available as HTTP from any language; `smush` CLI is the
  first client of it.

## What each environment may import

| Import | Device bundle | Backend bundle | Admin script |
| --- | --- | --- | --- |
| `@smush/protocol` | yes | yes | yes |
| `@smush/sdk`, `@smush/ui`, `@smush/react` | yes | no (bridge absent, wrong trust) | no |
| `@smush/server` | no | yes | no |
| `@smush/client` | no | no | yes |
| `@smush/testing` | tests only | tests only | tests only |
| `@smush/preview` | no — host-only | no | no |
| npm deps | pure JS, lockfile-approved (see [dependencies.md](dependencies.md)) | same rules | unconstrained (it's your machine) |

`@smush/preview` is the browser host: it renders guest bundles in a sandboxed
iframe with a second origin and `connect-src 'none'`, and never calls the admin
API (ARCHITECTURE §9). It is a development tool, not a library you import.

## Failure-mode differences worth knowing

- **Device:** calls can fail `DENIED`, `OFFLINE`, `CANCELLED` on teardown, and
  time out at the registry's `timeoutMs`. See
  [errors-and-cancellation.md](errors-and-cancellation.md).
- **Backend:** you are invoked *because* someone called you; you return an HTTP
  response. Your caller gets your status code, and `HttpError` maps to a JSON
  problem body. Timeouts and retries are the caller's, and device calls carry an
  `Idempotency-Key` — make handlers replay-safe.
- **Admin:** plain HTTP semantics plus the same error codes; the CLI maps them
  to exit codes 0/2/3/4/5/6/7/8/1 (CLI-01). Use `--json` for scripts.

If a feature needs "the app did it", it belongs on the device. If it needs a
credential, durable queue, or a schedule, it belongs in the backend or a job. If
it changes trust, it belongs to the admin plane.
