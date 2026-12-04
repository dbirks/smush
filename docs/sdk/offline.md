# Offline behavior (J-02, SEC-01, K-02)

A Smush device is often disconnected: a watch on wrist radio, a phone on a
train, a server being restarted. Apps must keep working locally, queue what
cannot be delivered, and never pretend a queue is a remote success.

Every capability declares its offline mode in
`protocol/capabilities/*.json`. Read it with `smush sdk describe <method>` or
in the generated [capabilities.md](capabilities.md). Apps do not guess.

## The four offline modes

| Mode | Meaning | Methods |
| --- | --- | --- |
| `works` | Runs entirely on the device; connectivity is irrelevant. | `device.*`, `capabilities.*`, `config.get`, `storage.*`, `db.*`, `files.*`, `log.*`, `haptics.play`, `navigation.*`, `notifications.*`, `permissions.*`, `apps.listInstalled`, `connections.list`, `ui.alert`, `ui.toast`, `outbox.*` |
| `queued` | Needs the server, but the host persists the intent locally and returns a local-queue state instead of failing. | `jobs.submit` |
| `unavailable` | Needs the server now; fails `OFFLINE` (retryable) while disconnected. | `ai.chat`, `ai.models`, `backend.request`, `connections.request`, `jobs.get`, `jobs.list`, `jobs.cancel`, `voice.transcribe` |
| `platform-dependent` | Depends on the OS and the device. Native dictation may work offline on one watch and not on another. | `voice.dictate`, `voice.record` |

Practical rules:

- Device-mode features (UI, storage, DB, files, haptics, logs, navigation) keep
  working with the radio off. That is the point of the split.
- Never treat `queued_local` as remote completion. The K-01 example in the spec
  says it plainly: acknowledgement is not completion.
- Ask before you call, when the answer changes your UI:
  `await capabilities.status("ai.chat")` returns
  `{ supported, configured, granted, online, available, reason? }`
  (`reason: "offline"` when connectivity is the blocker).

## Outbox semantics (J-02)

`outbox.*` is the durable client queue the host uses for queued operations, and
you can use it directly for your own intents. Implemented natively
(`clients/apple/…/Outbox.swift`, `clients/android/…/Outbox.kt`), faked in
`@smush/testing`, and simulated in browser preview by the in-memory provider in
`packages/preview/src/providers/outbox.ts` — the registry lists `preview` as a
target for every `outbox.*` method.

### Enqueue is durable before it returns

```ts
import { outbox } from "@smush/sdk";

const entry = await outbox.enqueue({
  operation: "backend.request",           // [a-z][a-zA-Z]* with 1–2 dots, ≤ 64 chars
  payload: { path: "/v1/entries" },       // JSON value, ≤ 256 KiB serialized
  idempotencyKey: "cap-2026-02-03-017",   // [A-Za-z0-9_-]{8,64}
  target: "notes-api",                    // optional, ≤ 128 chars
});
// entry: { id, status: "queued_local" | "queued" | ... }
```

The host writes the row — id, app id, pinned server/device pairing, logical
operation, payload, idempotency key, target generation, attempt counter,
`nextAttemptAt`, status — in one transaction **before** the promise resolves.
A crash after `enqueue` resolves loses nothing (J-02, AC-11).

Guarantees and limits enforced by the hosts:

| Rule | Behavior |
| --- | --- |
| Idempotent replay of `enqueue` | Same `idempotencyKey` + same pairing/generation/operation/payload/target returns the existing row. Same key, any field different → `CONFLICT`. |
| Payload validation | Bad `operation`/`idempotencyKey` shape or oversized payload → `INVALID_ARGUMENT`. Over row/byte budget → `QUOTA` (retryable). |
| Capacity | Registry documents `maxItems: 512`, `maxPayloadBytes: 262144` per entry; both native hosts enforce 512 rows / 5 MiB total per app (`maxTotalBytesPerApp` / `MAX_TOTAL_BYTES_PER_APP`) with 7-day retention of terminal rows (`terminalRetentionMs` / `TERMINAL_RETENTION_MS`). Code against the registry's 512. Overflow is `QUOTA`, not silent eviction. |
| Pinned destination | Each row stores the server and device it belongs to. Replay never sends a queued item under a different pairing or to another server; mismatched rows are skipped with `lastError: "belongs to another server"`. |
| Revoked grant blocks replay | Before sending, the flush asks the grant gate. A revoked/missing grant fails the row with `lastError: "DENIED"` — the item is **not** silently kept retrying. |
| App update mismatch | Rows carry the target generation. If the installed generation no longer matches, the row goes to the conflict state (`lastError: "generation mismatch"`) and surfaces as a conflict for the user to resolve; the queued payload is never rewritten by an update (J-02). |
| Backoff | Exponential: `min(900000, 2^attempt × 1000) ms`, jittered ×0.8–1.2, capped at 15 minutes. After 8 attempts the row is `failed`. A non-retryable failure — a `SmushError` with `retryable: false`, or a 4xx problem response that is not 401/408/425/429 and not flagged retryable — is terminal at once instead of burning the remaining attempts. |
| Replay grant gate | An operation is only sent if the app's cached grants allow it: the `outbox` (or `outbox.enqueue`) grant **and** the operation's own grant (`jobs.submit`, `connections`/`connections.request`, `ai`/`ai.chat`, `backend`/`backend.request`, otherwise the operation's namespace). |
| Concurrency | One flush at a time; two hosts/replays never send the same row concurrently. Rows left `sending` by a crash are retried. |
| Replay transport | Replays target `POST /api/v1/providers/{alias}/chat?app=<apps.id>` and `POST /api/v1/apps/{id}/connections/{alias}/request`, always with an `Idempotency-Key` header. The server returns the stored response for the same key+body within 24 h; same key + different body → `409 CONFLICT` (ARCHITECTURE §11). |

### Statuses you can observe

`outbox.status({ id? })` returns `{ items: [...], pending: n }` with up to 512
rows for this app. Each item has `id`, `operation`, `status`, `attempts`,
`capturedAt` (UTC RFC 3339), and optional `target`, `nextAttemptAt` (UTC RFC 3339)
and `error`. `pending` counts rows still waiting to send.

Bridge statuses: `queued_local` → `queued` → `sending` → `delivered`, with
`failed`, `cancelled` and `blocked` as side exits.

User-facing controls (K-02 keeps an outbox view in the native shell):

```ts
for (const item of (await outbox.status()).items) {
  if (item.status === "failed") await outbox.retry(item.id);   // resets attempts
  if (item.status === "blocked") continue;                     // needs a decision, not a retry
}
await outbox.cancel(id);   // only for rows not yet sent/delivering → CONFLICT otherwise
```

`retry`/`cancel` never resurrect a `delivered` row. Cancelling leaves the row
visible as `cancelled` until retention prunes it, so the user can audit it.

### Original data is independent of the queue

The outbox stores *intents*. Captured content (a thought, a recording handle)
belongs in `db`/`files` and keeps its own lifecycle — the user can retry,
cancel, or export either side independently (J-02). Don't encode the only copy
of user data inside an outbox payload: terminal rows are pruned after retention.

## Grants and secrets while offline

- Grant decisions are cached with an explicit expiry, so a disconnected device
  can keep using already-approved **local** capabilities (SEC-01).
- Offline permission caching never unlocks secrets or network. Raw secret values
  are not delivered to app JS in any mode; connection and provider secrets are
  resolved server-side at request time. Offline = no server = no secret-backed
  call. Anything needing one comes back `OFFLINE` or `UNAVAILABLE`.
- Revocation is enforced on every online request and at the next sync. A device
  that stays offline can keep using cached local grants until they expire;
  recovery paths cannot re-enable a revoked permission (G-02). Document this
  limitation rather than promising instant revocation.
- `permissions.status()` works offline and reports the cached state;
  `permissions.request()` needs the native prompt, and its declared error set is
  `INVALID_ARGUMENT, NOT_FOUND, DENIED, UNAVAILABLE, CANCELLED, INTERNAL` — where
  the prompt cannot be shown the host answers `UNAVAILABLE`, and closing it
  without deciding is `CANCELLED`, not `DENIED`.

## Cached app code and configuration offline

- The native shell keeps the current and previous verified generations plus
  pinned ones, so apps launch and roll back locally when the server is
  unreachable (K-02, G-02). Cached apps and local rollback work with no network.
- `config.get()` serves the last validated nonsecret values from the device
  cache (CFG-01). Secret bindings stay opaque references; a config change that
  revoked a credential is never undone by an offline cache.

## Testing offline behavior

- Preview: `SimSettings { offline: true }` (`packages/preview/src/protocol/types.ts`).
  The preview provider registry fails **every** `location: "server"` method with
  `OFFLINE` while offline is simulated — including the `queued` ones, because
  preview has no server to queue against (`packages/preview/src/providers/index.ts`).
  `voice.transcribe` is `unavailable` (RR12-007): it is never queued, offline it
  fails `OFFLINE` on every host. Queueing and replay are native-host behavior: cover them with
  `@smush/testing`'s `outboxFakes()` / `jobsFakes()` and the host conformance
  fixtures, and say so in test names.
- `@smush/testing` fakes accept a deterministic clock and expose the same budgets
  (`outboxMaxItems`, `jobsMaxPerHour`). A fake queue is mock evidence, never
  hardware evidence.
- Cases the spec requires you to exercise (J-02): response lost after server
  commit, server restart, process kill between capture and dispatch, duplicate
  replay, manual cancellation, revoked grant mid-queue.

## Failure-handling recipe for offline

1. `OFFLINE` → keep the UI honest: "Saved on device, waiting to sync" is fine,
   "done" is not. Retry when `capabilities.status()` reports `online: true`.
2. `queued_local` / `blocked` states → show a queue indicator, offer retry and
   cancel from `outbox.status()`.
3. `CONFLICT` on a queued write → the record changed underneath you; re-read and
   re-apply, don't force.
4. Never swallow a `QUOTA` from the outbox. Surface it; the queue is full and
   the user's next enqueue will fail too.
