# Errors and cancellation (SDK-04, R-04)

Every capability call fails through one shape, defined in
`protocol/schemas/error.v1.json`:

```json
{ "code": "TIMEOUT", "message": "voice.dictate: timed out after 130000ms",
  "retryable": true, "details": { "timeoutMs": 130000 } }
```

- `code` — one of the fourteen codes below. `message` — human text, ≤ 2048
  chars. `retryable` — whether retrying the same call *could* succeed; it is a
  hint, not a promise. `details` — optional, JSON object only, **never
  contains raw secrets**.
- In guest code the SDK raises this as a `SmushError` (exported from
  `@smush/sdk` and `@smush/runtime`) with `.code`, `.retryable`, `.details`.
  A host error whose code is not in the enum is normalized to `INTERNAL`.
- The control HTTP API (`/api/…`, `/device/…`) uses the same codes inside
  `httpx.Problem` bodies; `smush` CLI errors print the same shape with
  `--json`.

## The promise-settlement contract

`invoke`/`call` promises settle **exactly once on every path** (SDK-04): by the
matching `bridge.response`, by a timeout (`TIMEOUT`), or by runtime shutdown
(`CANCELLED`). There is no fourth outcome. A response that arrives after its
request already settled (or belongs to a replaced instance) is dropped, never
delivered twice. `@smush/sdk`'s `invoke()` fills `methodVersion` and
`timeoutMs` from the generated registry; you rarely pass them yourself.

## Error codes

| Code | Meaning | When an app sees it |
| --- | --- | --- |
| `UNAVAILABLE` | The method cannot be served in this environment right now. | Target platform or preview host has no provider: e.g. `connections.request` in preview with no fixtures, `voice.dictate` on a platform with no dictation, `ai.chat` with no provider alias configured. The capability exists; nobody is there to answer. |
| `DENIED` | The capability exists and could run, but this app identity is not allowed. | Grant missing/revoked (per-call grant checks, R-04), user answered a permission prompt "Don't allow", preview permission sim set to deny. Not retryable until the grant changes in `smush.toml` **and** the user approves. |
| `OFFLINE` | The operation needs the server and the device has no usable connection. | Server-located methods (`backend.request`, `ai.chat`, `jobs.list` …) while offline (retryable). Methods with registry `offline: "queued"` (`jobs.submit`) return success — the intent is queued, not failed. `voice.transcribe` declares `offline: "unavailable"` (RR12-007): the host does not persist audio uploads, so offline it fails `OFFLINE` like any other server call. Device-local methods like `storage.set` and `outbox.enqueue` declare `offline: "works"`: they never see `OFFLINE` at all. See [offline.md](offline.md). |
| `QUOTA` | A documented budget is exhausted. | See [Quotas](#quotas). Almost always retryable — back off. |
| `TIMEOUT` | No response arrived within the deadline. | Bridge calls time out at the registry's per-method `timeoutMs` (default `DEFAULT_CALL_TIMEOUT_MS` = 30 000 ms). Retryable, but the side effect may already have happened — retry idempotently (methods mark themselves `idempotent` in the registry). |
| `INVALID_ARGUMENT` | The call was rejected before dispatch or by the host's schema check. | `@smush/sdk` validates args against the registry input schema **locally**, so most bad calls fail here without touching the host; also a malformed method name or `timeoutMs < 0` in a raw runtime `call()`. Not retryable — fix the code. |
| `CONFLICT` | The request contradicts current server state. | Declared by the methods whose registry `errors` list includes `CONFLICT` (`db.insert`, `db.update`, `db.createCollection`, `db.transaction`, `storage.transaction`, `files.write`, `jobs.submit`, `jobs.cancel`, `backend.request`, `navigation.pop`, `outbox.enqueue`/`retry`/`cancel`): an id collides, a collection already exists, an operation is not allowed in the row's current state, or a queued payload's app generation no longer matches (J-02). Re-read, then re-apply. (v1 has no expected-revision parameter on `db.*`.) |
| `STALE_REVISION` | A response/ack about state that has already been superseded. | Deployment acks carry a device sequence number; an ack for an older sequence is stored verbatim but answered `STALE_REVISION` instead of moving live state (A-03 replay protection). Apps normally see this only via device sync/admin flows; the UI layer drops stale events silently — see [Stale event revisions](#stale-event-revisions). |
| `INCOMPATIBLE` | The method is not part of the negotiated protocol/registry, or versions are incompatible. | `@smush/sdk` fails **closed** before posting anything: `capability("nope.now")` throws `SmushError("INCOMPATIBLE", "unknown capability … not in the generated registry")` (SDK-03). Also returned when a device/host rejects protocol v1 or a `methodVersion` it does not speak. |
| `INTERNAL` | Unexpected host failure, or an error with an unknown code. | Provider crash, storage fault. Retryable only if flagged so; otherwise report it and move on. |
| `UNAUTHENTICATED` | No valid device/session credentials on the HTTP layer. | Device APIs require DPoP-bound tokens (`internal/devices/dpop.go`); an expired session or replayed proof (`jti` reuse) is refused with `DENIED`/`UNAUTHENTICATED` problems. The SDK surface hides this — the host re-authenticates and re-syncs; apps see it as `OFFLINE`. |
| `FORBIDDEN` | Authenticated, but policy forbids this caller. | Wrong device for this installation, revoked pairing, admin-only route hit with a device token. Not retryable. |
| `NOT_FOUND` | The referenced object does not exist for this identity. | Unknown app id, collection, file path, job id. Distinct from `UNAVAILABLE`: the namespace works, this key doesn't exist. |
| `CANCELLED` | The call was cancelled locally, not by policy. | Runtime teardown rejects every pending call with `CANCELLED` (not retryable); raw `call()` after shutdown throws `CANCELLED` immediately. **User cancellation is different — see below.** |

## DENIED vs UNAVAILABLE

Both mean "you didn't get a result", and the fix is opposite:

- `UNAVAILABLE` is an *environment* fact: no provider on this target, no
  fixture in preview, service not configured. The app's permissions are fine.
  Answer: degrade gracefully or run on a target that lists the method in its
  `targets`; in preview, configure fixtures. `smush sdk describe <method>
  --target <t>` tells you which targets have it.
- `DENIED` is an *identity* fact: the host recognized the app and refused.
  Answer: add the grant to `smush.toml` (B-01), redeploy, and have the user
  approve. Never re-prompt in a loop — the host state won't change by asking
  again.

In the preview host (`packages/preview/src/providers/`) the split is literal:
an unregistered method fails `UNAVAILABLE` ("not available in preview"), a
method whose simulated permission is denied fails `DENIED`, and an offline
simulation fails `OFFLINE`.

## Timeouts

- Each registry row carries `timeoutMs` (53 methods; 39 device-local calls are
  5 000 or 10 000, the 9 server-located calls are 30 000, the 5 user-initiated
  calls are 130 000 — see the generated [capabilities.md](capabilities.md)).
  `invoke()` passes it to the bridge; the runtime default
  `DEFAULT_CALL_TIMEOUT_MS` is 30 000 ms when unspecified.
- A timeout settles the promise with `TIMEOUT` (`retryable: true`,
  `details.timeoutMs`) and frees a pending slot. It does **not** cancel the
  host-side work; for mutations, retry with the same idempotency expectations.
- `timeoutMs: 0` disables the timer (raw `call()` only). Timers are host-
  provided and bounded (max 256 pending timers, ARCHITECTURE §6.1); an app
  that cannot get a timer gets a diagnostic, not a silent no-op.

## Cancellation and teardown

- **Teardown (`shutdownBridge`)**: on app destruction/reload the guest rejects
  *every* pending call with `SmushError("CANCELLED", "runtime shut down before
  the response arrived", retryable: false)`, stops accepting new calls (they
  throw `CANCELLED` immediately), and stops event/lifecycle dispatch. UI roots
  `unmount()` disposes their handler table, so late events cannot invoke a
  dangling closure. No JS function pointers are retained across shutdown
  (SDK-04).
- **User cancellation is not an error.** Methods with an interactive UI return
  a typed result union: e.g. `voice.dictate` resolves `{cancelled: true, …}`
  (registry output schema requires the `cancelled` field). Per method,
  cancellation is consistently either the typed success branch or the
  `CANCELLED` code — the registry's declared `errors` list tells you which.
  Check the union first; never map `cancelled: true` to DENIED.
- **No portable AbortSignal in v1.** A request handle/signal is only offered
  if the guest polyfill is tested (SDK-04); it is not in the current runtime,
  so mid-flight app-side cancel is not available. Persist important data
  before acknowledging (R-04).

## Quotas

`QUOTA` is raised by documented, fixed budgets — never by an undisclosed
server heuristic:

| Budget | Limit | Where |
| --- | --- | --- |
| Pending bridge calls | 256 (`MAX_PENDING_CALLS`) | `packages/runtime/src/bridge.ts`; the 257th concurrent `call()` throws `QUOTA` immediately, retryable. |
| Event/lifecycle listeners | 256 each (`MAX_LISTENERS`) | `packages/runtime/src/events.ts`; `onEvent`/`onLifecycle` throw `QUOTA` beyond it. Unsubscribe first. |
| Live UI handlers | 500 per root (`MAX_HANDLERS`) | `packages/ui/src/handlers.ts`; a plain `Error` at commit time — your tree is too interactive, split the screen. |
| Per-method rate/capacity | registry `maxPerHour`, `maxItems` (e.g. `ai.chat` 120/h, `jobs.submit` budget, outbox capacity) | Enforced server/device-side; the app receives `QUOTA` with `retryable: true`. |
| Tree size | depth ≤ 32; ≤ 500 nodes (watch) / ≤ 2000 (phone); ≤ 256 KiB serialized commit; ≤ 1 MiB per bridge message | Host-enforced (ARCHITECTURE §6, ui-tree.v1 description). |

All SDK-side quota errors are retryable: back off, drain pending work, retry.
`@smush/testing`'s memory fakes expose the same budgets (`jobsMaxPerHour`,
`outboxMaxItems`, `storageQuotaBytes`) so tests see quota behavior offline —
that is mock evidence, not hardware evidence.

## Stale event revisions

Each UI commit bumps a monotonic `revision`. Each `ui-event` names the
`instanceId`, `revision` and `handlerId` it targets:

- The event pump accepts events at the **current or immediately previous**
  revision only (the host may dispatch a hair before the next commit lands).
  Anything older is a tap on a node that no longer exists: it is dropped and
  logged (`smush ui: stale handler …`) — handlers are *not* invoked, and no
  error reaches the app.
- Handler tokens rotate when a node's handler function changes identity
  between renders, so an in-flight event can never call the *previous*
  closure. Unmounted instances drop every event whose `instanceId` isn't
  theirs (no cross-app delivery, SDK-04).
- Events are serialized per root: an async handler delays the next one rather
  than interleaving.

## Failure-handling recipe

1. `catch` the error; `instanceof SmushError` (or duck-type `code`).
2. `cancelled`/`CANCELLED` → clean up UI state; it's your own teardown, not a
   user rejection.
3. `retryable: true` (`TIMEOUT`, `OFFLINE`, `QUOTA`, some `UNAVAILABLE`) →
   retry with backoff and idempotent expectations.
4. `DENIED` / `FORBIDDEN` / `INCOMPATIBLE` / `INVALID_ARGUMENT` / `NOT_FOUND` →
   do not retry; degrade the feature or fix the code/config.
5. Show the feature as unavailable rather than pretending; never claim
   success you didn't observe (R-03 parity rule applies to app logic too).
