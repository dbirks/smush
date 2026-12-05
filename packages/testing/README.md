# @smush/testing

Mock host and in-memory capability fakes for Smush apps (SDK-07). **Everything in this package answers
from memory: mock results are never evidence of behaviour on hardware, a simulator or the server.** Native
runners report their own evidence level; `EVIDENCE_LEVEL` here is always `"mock"`.

The deployed app build must reject bundles containing the `__smushTestingMarker` symbol; enforcement lives in
`internal/build`. This package is a devDependency only and is never bundled into an app.

## Mock host

```ts
import { call } from "@smush/runtime";
import { createMockHost, memoryFakes } from "@smush/testing";

const host = createMockHost({ instanceId: "unit", now: 0 });
try {
  memoryFakes(host, ["dictate this"]);            // storage / db / files / jobs / outbox / voice / log
  await call("storage.set", { key: "a", value: 1 });
  host.tap("button");                             // press through the staleness gate
  host.advance(1_000);                            // run due timers on the virtual clock
} finally {
  host.dispose();                                 // restores timers, console and guest globals
}
```

The host is registry-driven (`protocol/capabilities/*.json` via `@smush/protocol`), so it fails closed the
way a real host does:

| Situation | Answer |
|---|---|
| method not in the registry | `UNAVAILABLE`, `details.reason = "unknown-method"` |
| registered, no fake installed | `UNAVAILABLE`, `details.method` + `reason = "not-faked"` |
| `methodVersion` the registry does not know | `INCOMPATIBLE` |
| args violate the registry input schema | `INVALID_ARGUMENT` (before the fake runs) |
| fake result violates the output schema | `INTERNAL` |
| fake throws an undeclared error code | downgraded to `INTERNAL` |

`host.fake(method, fn)` refuses unknown methods; `fakeResult` / `fakeError` / `unfake` cover the common
shapes. `host.requests()`, `host.responses()`, `host.messages()`, `host.logs()`, `host.tree()`, `host.find()`
and `host.ignored()` expose everything the guest posted and the host answered or dropped.

`host.deliver(event)` applies the host-side staleness rules (AC-30): events for another `instanceId`, for a
revision older than the previous commit, for a future revision, or for an unknown handler token never reach
the app — they are listed in `host.ignored()` with their reason. `host.send(message)` injects raw host
messages when a test needs to bypass that gate.

## In-memory capability fakes

`memoryFakes(host, scriptOrOptions)` installs `storage.*`, `db.*`, `files.*`, `jobs.*`, `outbox.*`,
`voice.*` and `log.*` and returns their live state (`storage`, `db`, `files`, `jobs`, `outbox`, `recordings`,
`dictation`, `logs`, `storageQuotaBytes`, `filesLimits`, `usedBytes()`, `filesUsedBytes()`) so tests can
assert on it. Timestamps
come from the mock host clock, ids are deterministic
UUIDs, and budgets come from the registry (`maxPerHour`, `maxItems`, `maxCollections`, `maxOps`,
`maxValueBytes`, `maxLimit`, `maxFileBytes`, `maxAppBytes`) unless an option overrides them.

- `storage` — byte quota (`QUOTA` on overflow, nothing applied), `keys` prefix/limit/cursor, atomic
  `storage.transaction`.
- `files` — one in-memory app sandbox with the registry path grammar (`..`, absolute and empty-segment paths
  are `INVALID_ARGUMENT`), `utf8`/`base64` round trips, atomic replace (`{path,sizeBytes,created}`),
  deterministic `list` with synthetic directory rows and a 2000-entry limit, idempotent `remove`, `CONFLICT`
  on file/directory component collisions, `QUOTA` at the 1 MiB file ceiling and the shared per-app budget
  (prior content untouched), and `DENIED` ahead of every other answer when `storage.files` is not granted
  (`filesGrants`, AC-27). `filesFakes()` stands alone if a test wants only this namespace.
- `db` — typed collections, `createCollection`/`collections`/`insert`/`update`/`delete`, `query` with the
  `=`, `!=`, `<`, `<=`, `>`, `>=`, `in`, `prefix` ops plus `orderBy`, `limit` and cursor pagination, and
  `db.transaction` that rolls every op back when one fails. An `insert` (or a transaction `insert`) whose
  record carries no primary key gets a host-minted UUIDv4-shaped id, like both native hosts do, and that id
  is what comes back and what `query` returns.
- `log` — `debug`/`info`/`warn`/`error` accept the registry's `{message, data?}` and answer `{accepted:true}`
  (`protocol/capabilities/log.json`: anything else is a fake result the host itself refuses), with the
  message kept in a bounded ring (`logs`) for the test to assert on, and `INVALID_ARGUMENT`/`QUOTA` for the
  registry message, data and per-minute budgets. `logFakes(now, options)` stands alone too.
- `jobs` — idempotent `submit` per `idempotencyKey` (`duplicate: true` on replay, `CONFLICT` when a key is
  reused for different work), `get`/`list` (state filter, limit, cursor), `cancel` (idempotent, `CONFLICT`
  once terminal), hourly `QUOTA`.
- `outbox` — idempotent `enqueue` per key, `status` (all or one id), `retry`, `cancel`, capacity `QUOTA`.
- `voice` — scripted `dictate` (strings, `{ text, source }`, `{ cancelled: true }`, `{ error }`), plus
  `record`/`transcribe` from a recording script. An exhausted script answers `cancelled`.

## Conformance runner

```
pnpm --filter @smush/testing run conformance -- ../../protocol/fixtures
```

Validates every `protocol/fixtures/ui/*.json` and `protocol/fixtures/bridge/*.json` against the shared
schemas and the §6.1 envelope rules (`src/envelope.ts`), then runs the mock-host bridge scenarios: stale
instance and stale revision events, timeout, cancellation on shutdown, `QUOTA` at 257 pending calls,
`DENIED` vs `UNAVAILABLE`, argument validation, and the memory-fake contracts. Each line is `PASS`/`FAIL`
with `mock` as the detail; the summary repeats that no hardware evidence was produced.
