# Server behaviour for replayed, stale and out-of-order device acks

Research notes (read-only audit). Sources: `internal/releases/deploy.go` (`Ack`,
`validateAck`, `checkTransition`), `internal/releases/sync.go` (`decodeAckBody`,
`handleAck`), `internal/httpx/httpx.go` (`Status`), and the tests in
`internal/releases/{deploy_test,sync_test,ack_test,ack_schema_negative_test,migration_approval_test}.go`.
No code was changed.

## Endpoint and response envelope

- Route: `POST /api/v1/device/ack`, `httpx.AuthDevice`, `MaxBody: 16 << 10`
  (`internal/releases/sync.go:101`). Body is
  `protocol/schemas/device-ack.v1.json` (`appUuid`, `sequence`, `status`,
  optional `observedGeneration`, optional `detail`).
- A non-device actor reaching the handler answers
  `401 UNAUTHENTICATED` (`sync.go:455-458`).
- Success (`200 OK`) returns the full updated `Deployment` JSON — including the
  row's canonical app **UUID** in `appId` (never the `app_key`/slug the device may
  have sent) and a fresh `updatedAt` (`deploy.go:427-429`,
  `GetBySequence` at `deploy.go:250`, `handleAck` at `sync.go:463-467`).
- Errors are `*httpx.Problem`; the HTTP status is derived from the problem code by
  `httpx.Status` (`internal/httpx/httpx.go:53-74`):
  `INVALID_ARGUMENT→400`, `NOT_FOUND→404`, `CONFLICT→409`,
  `STALE_REVISION→409`, `INCOMPATIBLE→422`.

## Order in which an ack is judged (matters for which error wins)

`Deployer.Ack` (`deploy.go:347-431`) evaluates strictly in this order, so the
first failing rule is what the device sees:

1. `deviceId` non-empty (from the auth actor, not the body) → `400 INVALID_ARGUMENT`.
2. `validateAck(&a)` — schema value bounds and the two extra rules
   (`deploy.go:444-481`) → `400 INVALID_ARGUMENT`. Runs **before** any table is
   read, so a malformed ack never reveals whether a sequence exists.
3. `lookupApp(a.AppID)` → `404 NOT_FOUND` for an unknown app
   (`deploy.go:377-381`, `538-550`).
4. `BEGIN IMMEDIATE`, then load the row
   `(device_id, app_id, sequence)` (`scanDeploymentRow`, `deploy.go:563`) →
   `404 NOT_FOUND` when there is no such row. This covers both a sequence that
   never existed and a valid sequence belonging to **another device** — one
   indistinguishable answer, so the endpoint cannot probe other devices.
5. Staleness: `cur.Sequence != MAX(sequence)` for that device/app →
   `409 STALE_REVISION` (case B below). Evaluated **before** the transition
   machine, so a replayed ack that would otherwise be a legal transition is still
   rejected as stale.
6. `checkTransition(cur.Status, a)` (case C).
7. healthy-generation rules (case E).
8. `UPDATE` + `COMMIT`, then re-read and return the row.

Rejected acks leave the deployment byte-for-byte unchanged (the transaction is
rolled back by the `defer` at `deploy.go:352-358`); the only acks that write
anything without advancing state are stale ones, which overwrite `detail` only
(case B).

## Case-by-case results

| # | Case | HTTP status | Problem code | Effect on state | Covering test |
|---|------|-------------|--------------|-----------------|---------------|
| A | Same status repeated (`from == to`) | `200 OK` | — | Idempotent: same status re-written, `detail` replaced by the new ack's detail, `observed_generation` kept (or replaced by the ack's value), `updated_at` bumped | `TestAckWalksTheStateMachine` (repeated `healthy`, `deploy_test.go:386-389`); `TestAckForAnOlderSequenceIsRecordedButNotApplied` (repeated `downloading` on the current sequence, `deploy_test.go:526`); `TestAckSchemaBounds` (repeated `activating` over HTTP, `ack_test.go:82-88`); `TestAckSchemaNegative` (re-acked `downloading` with `detail:"retry 1"` accepted with `200`, `ack_schema_negative_test.go:96` — that one is `queued→downloading`, so it is a legal move rather than a repeat) |
| B | Older (superseded) sequence | `409 Conflict` | `STALE_REVISION` | Live deployment untouched. The stale row keeps its own status; its `detail` is overwritten with `"stale ack <status> at sequence N; current sequence M<orig detail>"`, truncated to 512 chars, and it is COMMITted. Message says "current is M" | `TestAckForAnOlderSequenceIsRecordedButNotApplied` (`deploy_test.go:481`, asserts code, "current is 2", live row, stale-row detail); `TestSyncRollbackAndArtifactRetention` (`sync_test.go:57-59`, stale `downloading`); `TestSyncRollbackAndArtifactRetention` (`sync_test.go:79-82`, replayed `rolled_back` against the superseded sequence after a rollback → same code); `TestMigrationApprovalRoute` (`migration_approval_test.go:67-69`) |
| C | Invalid transition | `409 Conflict` | `CONFLICT` | No change (transaction rolled back; `detail` is **not** recorded) | `TestAckWalksTheStateMachine` (`queued→healthy`, `deploy_test.go:354`); `TestAckRejectsBadTransitionsAndForeignDevices` covers device-said `queued` and silent `rolled_back` — but those are `400`, see notes |
| D | Unknown sequence (never deployed to this device/app, or another device's sequence) | `404 Not Found` | `NOT_FOUND` | None | Partly: `TestAckRejectsBadTransitionsAndForeignDevices` (`deploy_test.go:427`, foreign device acking a sequence that exists for someone else). A sequence number that has never existed for the pair is UNTESTED |
| E1 | `healthy` with missing `observedGeneration` | `400 Bad Request` | `INVALID_ARGUMENT`, field `observedGeneration`, "a healthy ack must report the observed generation" | None — stays `activating` | `TestAckRejectsBadTransitionsAndForeignDevices` (`deploy_test.go:467-469`) |
| E2 | `healthy` with wrong `observedGeneration` | `422 Unprocessable Entity` | `INCOMPATIBLE` ("device reported healthy on generation X but generation Y was staged") | None — stays `activating` | `TestAckRejectsBadTransitionsAndForeignDevices` (`deploy_test.go:470-475`, wrong `7`; live row asserted still `activating`); `TestAckSchemaBounds` (`ack_test.go:93-98`, wrong `99` over HTTP — and it proves the check is not short-circuited by the idempotent-repeat path, since the row was already `healthy`) |
| F | Ack after `rolled_back` (different status) | `409 Conflict` | `CONFLICT` | None — `rolled_back` is terminal for that sequence | `TestAckWalksTheStateMachine` (`deploy_test.go:409-412`, `rolled_back→healthy`). A repeated `rolled_back` ack is UNTESTED |
| G | `rolled_back` ack with blank/whitespace/missing `detail` | `400 Bad Request` | `INVALID_ARGUMENT`, field `detail` | None (G-02: the device must always explain a local fallback, even when the transition would be legal) | `TestAckRejectsBadTransitionsAndForeignDevices` (`deploy_test.go:436-439`, `"   "`); `TestAckSchemaBounds` (`ack_test.go:99-102`, missing detail) |

### The B-04 machine actually implemented (`checkTransition`, deploy.go:491-514)

`from == to` → allowed (idempotent). Otherwise:

- `queued → downloading | blocked | failed`
- `downloading → activating | blocked | failed`
- `activating → healthy | failed | blocked`
- `blocked → downloading | failed | rolled_back`
- `healthy | failed → rolled_back` only
- `rolled_back →` nothing
- unknown stored status → `500 INTERNAL`

`queued` is not an accepted ack status at all (`validateAck`, `deploy.go:459-463`),
so a device claiming `queued` gets `400 INVALID_ARGUMENT`, never `409`.

## Untested cases, with suggested Go test names

All in package `releases`, following the existing `deployStack`/`ackSeq`/`mustCode`
style (unit-level) or `newSyncHandler`+`ack()` HTTP-level:

1. **D — unknown sequence for the owning device** (`404 NOT_FOUND`, message
   "device … has no deployment sequence N of app …"): `TestAckUnknownSequenceIsNotFound`
   (also assert the response is identical for sequence `0`-ish/absurd values below
   the schema bound, e.g. `sequence: 99` on an app with one deployment, and at the
   HTTP layer so the status code is checked, not just the problem code).
2. **F — repeated `rolled_back` ack** (idempotent `200`, detail refreshed, status
   still `rolled_back`): `TestAckRolledBackRepeatIsIdempotent`.
3. **F — other statuses from the terminal state** (`rolled_back→downloading`,
   `rolled_back→failed`, `rolled_back→blocked` all `409 CONFLICT`):
   `TestAckAfterRolledBackRejectsEveryAdvance` (table-driven).
4. **C — full transition matrix**: only `queued→healthy` and `rolled_back→healthy`
   are asserted as illegal today. Add
   `TestAckTransitionMatrixCoversEveryPair` driving all 6×6 pairs over
   `queued/downloading/blocked/activating/healthy/failed/rolled_back` and asserting
   allowed/`CONFLICT` per the table above (needs two deploys to reach `blocked`→…
   cycles).
5. **B/C interaction — a stale ack whose transition would be legal** must still be
   `409 STALE_REVISION`, and must **not** be relabelled `CONFLICT`:
   `TestAckStaleSequenceCheckedBeforeTransition`. (Today only
   `TestMigrationApprovalRoute` hints at it, with a legal `downloading` ack.)
6. **B — stale `detail` overwrite is truncated at 512 runes** and preserves the
   original detail suffix, on an already-`failed`/`rolled_back` row:
   `TestStaleAckNoteIsTruncated`, `TestStaleAckOnTerminalRowDoesNotChangeStatus`.
7. **A — non-healthy repeat replaces `detail` and preserves `observed_generation`
   when the repeat omits it** (`observed` fall-through at `deploy.go:405-408`):
   `TestRepeatedAckKeepsObservedGenerationButUpdatesDetail`. No test asserts any
   same-status repeat other than `healthy→healthy` and `activating→activating`, so
   `downloading→downloading`, `blocked→blocked`, `failed→failed` and
   `rolled_back→rolled_back` idempotency are all unpinned.
8. **E — `observedGeneration` on a non-healthy ack is stored verbatim and is not
   validated against `desired_generation`** (only `healthy` is checked): a device
   could report `observedGeneration: 99` with `status: "downloading"` and the server
   records it. Worth pinning as intended or tightening:
   `TestAckStoresObservedGenerationBeforeHealthy`.
9. **3 — ack for an existing app whose app record was deleted / unknown canonical
   UUID** → `404 NOT_FOUND` (`unknown app …`), distinct from the
   uppercase-UUID case already covered in `TestAckSchemaNegative`:
   `TestAckUnknownAppIsNotFound`.
10. **HTTP status for the stale path**: no test asserts `409` +
    `"STALE_REVISION"` on the wire (only the problem code, via `problemCode`).
    Add `TestDeviceAckHTTPStatuses` covering `200/400/404/409 STALE/409 CONFLICT/422`.
11. **Body over `MaxBody` (16 KiB) on `/device/ack`** — status/code produced by
    `httpx` for an oversized body: `TestDeviceAckBodyTooLarge`.

## Notes / observations worth reporting

- Stale acks are the only rejected ack that persist anything, and what they
  persist is the *note*, overwriting the row's own `detail`. A device that later
  re-acks the superseded sequence will find its original diagnostic gone. This is
  intentional (A-03 replay protection records the late report) but is lossy.
- A rejected ack caused by `checkTransition` or the healthy-generation rules does
  **not** record `a.Detail` anywhere — the failure reason exists only in the HTTP
  response to the device.
- `Ack` never consults the device's platform/status or the deployment's
  `is_rollback` flag; ack authorisation is purely "row exists for this device+app".
  A revoked/disabled device can still ack (device status gating, if any, lives in
  the auth/middleware layer — not verified here).
- `deploy.go:399-403` compares `cur.Sequence != liveSeq` where `liveSeq` is
  `MAX(sequence)`; sequence allocation is monotonic per (device, app)
  (`TestDeploySequenceIsMonotonicPerPair`, `TestDeployConcurrentSequencesAreUnique`),
  so MAX is the live deployment — but a deployment row inserted out of order would
  silently make an older-acked row "live".
