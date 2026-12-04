# Bridge golden vectors

Rules and the envelope table live in `../README.md`. Every `request-*.json` holds one
`bridge-request.v1` payload; every `response-*.json` holds one `bridge-response.v1` payload.
Mirrored file-name suffixes pair a request with the response that answers it (same
`requestId`), which is what the Swift replay in `BridgeFixtureTests.swift` cross-checks.

## outbox.* (J-02, host-coverage gap 7)

Shapes are derived only from `protocol/capabilities/outbox.json`; the TypeScript replay in
`packages/protocol/test/fixtures.test.ts` checks args and success results against the registry
input/output schemas and every response against the envelope schema. All ids and timestamps are
synthetic.

| suffix | method | vector |
|---|---|---|
| `outbox-enqueue` | `outbox.enqueue` | valid: persists an offline `backend.request` intent, answers `{id,status:"queued_local"}` |
| `outbox-enqueue-bad-args` | `outbox.enqueue` | `INVALID_ARGUMENT`: `idempotencyKey` "tiny" is shorter than the registry's 8-char minimum |
| `outbox-enqueue-denied` | `outbox.enqueue` | `DENIED`: the app holds no `outbox` grant |
| `outbox-status` | `outbox.status` | valid: `args {}` lists the queued item plus one delivered one; `pending` counts only the unsent item |
| `outbox-status-bad-args` | `outbox.status` | `INVALID_ARGUMENT`: `id` "not-a-uuid" is not a lowercase UUID |
| `outbox-status-denied` | `outbox.status` | `DENIED`: the app holds no `outbox` grant |
| `outbox-cancel` | `outbox.cancel` | valid: the same unsent `queued_local` item flips to `cancelled` |
| `outbox-cancel-bad-args` | `outbox.cancel` | `INVALID_ARGUMENT`: `id` "not-a-uuid" is not a lowercase UUID |
| `outbox-cancel-denied` | `outbox.cancel` | `DENIED`: the app holds no `outbox` grant |
| `outbox-retry` | `outbox.retry` | valid: the `queued_local` item of `outbox-enqueue` is retried now and reports `sending` |
| `outbox-retry-bad-args` | `outbox.retry` | `INVALID_ARGUMENT`: `id` "not-a-uuid" is not a lowercase UUID |
| `outbox-retry-denied` | `outbox.retry` | `DENIED`: the app holds no `outbox` grant |

No outbox vector is host-dependent: the Apple (`BridgeFixtureTests.swift`) and Kotlin
(`FixtureTest.kt`) replays decode the recorded envelope and cross-check `requestId` by suffix,
they do not dispatch the request against seeded host state, so no vector needs the
`invalid-`/seed-state handling described in `../README.md`. Behaviour of these methods on a
seeded outbox stays covered by `OutboxTests.swift`, `OutboxBridgeTest.kt`,
`packages/preview/test/outbox.test.ts` and `packages/testing/test/fakes.test.ts`.

The `outbox.status` result lists one `queued_local` and one `delivered` item so that `pending: 1`
is the same number on every host: `delivered`/`cancelled` are settled everywhere, whereas a
`failed` item counts as pending in the preview provider (`SETTLED`) but not in the Apple store
(`Outbox.swift:181`), and `nextAttemptAt` is only ever present on a host that schedules a retry.
