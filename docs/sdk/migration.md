# Versioning and migration (protocol v1 baseline)

Smush has one protocol version today: **v1**. Nothing has been deprecated yet, so
this document is the baseline plus the policy future changes must follow. It is
written so an app author can answer one question: *will my app break, and what do
I do if it does?*

## What "v1" pins down

| Artifact | Version marker | Where it is defined |
| --- | --- | --- |
| Guest↔host bridge envelope | `"v": 1` (const) | `protocol/schemas/bridge-request.v1.json`, `bridge-response.v1.json`; `BRIDGE_VERSION = 1` in `@smush/protocol` |
| UI tree commit | `"protocol": 1` (const) | `protocol/schemas/ui-tree.v1.json`; `UI_PROTOCOL_VERSION = 1` |
| UI event | fixed shape, revision-monotonic | `protocol/schemas/ui-event.v1.json` |
| Error object | 14-code enum | `protocol/schemas/error.v1.json`, `ERROR_CODES` |
| Capability contract | `version: 1` per method, sent as `methodVersion` | `protocol/capabilities/*.json`, `capability.v1.json` |
| Device sync / ack | v1 schemas | `device-sync.v1.json`, `device-ack.v1.json` |
| Release manifest | `schemaVersion: 1`, plus `runtimeRange`, `sdkVersion`, `uiProtocolVersion`, `storageSchemaVersion` | `protocol/schemas/manifest.v1.json` |
| App project manifest | `schema = 1`, optional `minimum_runtime = "x.y.z"` | `protocol/schemas/smush-toml.v1.json` |
| Server / CLI / runtime | `protocolVersion: 1`, `runtimeVersion`, `sdkVersion` | `smush version --json` (`internal/version`) |

Reported by `smush version --json` as `{ version, commit, protocolVersion,
sdkVersion, runtimeVersion }`. Device enrollment records the reporting device's
`runtimeVersion` and feature set (`internal/devices`).

## The compatibility policy

1. **Additive within a version.** New optional props, new node types, new methods,
   new enum members on *output* fields: additive, shipped as v1 minors. Methods are
   extended by a new `methodVersion` or by optional fields — never by changing the
   meaning of existing fields under the same version number (SDK-03).
2. **Breaking changes get a new major schema.** A new `ui-tree.v2.json` /
   `bridge-request.v2.json` and a new negotiated `v`, not a reinterpreted v1. Old
   and new hosts coexist by version negotiation; v1 bundles keep working while any
   host still speaks v1.
3. **Fail closed, and say why.** Unknown methods and unsupported versions produce
   `INCOMPATIBLE` before any work happens (`@smush/sdk` refuses methods that are
   not in its generated registry; hosts refuse a `methodVersion` they don't speak).
   A bundle whose `runtimeRange` or required capability doesn't match the device
   blocks activation with an explicit diagnostic and a recovery path — it is never
   silently run, and never silently degraded into "works" (B-04, SDK-03).
4. **Apps must not assume registry contents.** Types are generated; the runtime
   contract is `capabilities.describe/status` plus `device.capabilities()`. Code
   that hard-codes "method X exists" instead of feature-detecting is the code that
   breaks. Ask, then degrade ([devices.md](devices.md)).
5. **Older compatible bundles keep working.** A server or host upgrade must keep
   previous compatible app bundles functional. Incompatible ones keep rendering
   their prior verified generation instead (G-02), so an upgrade never strands an
   app with no UI.
6. **History is append-only.** Generations are immutable, the deployment sequence
   only increases, and a rollback is a *new* authorized sequence (A-03, G-01). No
   re-trusting revoked permissions, no restoring deleted tokens, no automatic
   migration rollback.

## App data and storage schema

`smush.toml` carries `[storage] schema_version = 1` and the manifest carries
`storageSchemaVersion`. Rules:

- Collection definitions are versioned; a destructive change requires a migration
  preview and confirmation (K-03), never an in-place surprise.
- Restoring prior *data* while running newer or older *code* is the snapshots
  surface (`internal/snapshots`, wired into the control API): restore yesterday's
  UI with today's data by creating a new generation that references earlier code
  and compatible current data. The G-01 `smush generations`/`smush snapshots`
  commands are (planned); the admin HTTP API and `@smush/client`
  `listGenerations()` are what exist today.
- If old code cannot read new data, the outcome is safe mode plus an explicit
  user decision, not silent conversion or a rolled-back schema. Backup first.
- Queued outbox payloads pin the generation they were written for. After an update,
  a mismatch surfaces as a conflict on that row rather than a rewrite
  ([offline.md](offline.md), J-02).

## Upgrading without breaking: what app authors do

- Put `minimum_runtime = "1.0.0"` in `smush.toml` when you depend on host behavior
  added after the baseline. The manifest records it as `runtimeRange`; activation
  checks it, so too-new apps are blocked cleanly instead of misbehaving.
- Re-run `smush sdk pack`/`smush sdk install` after any server/CLI upgrade, so the
  kit in `vendor/smush-sdk` matches the server's registry. `smush sdk install`
  refuses a version downgrade unless you pass `--force`; that refusal is the
  migration warning.
- Regenerate and read the docs/types (`pnpm sdk:generate`, or the kit's shipped
  copy) — the kit's `.d.ts` and [capabilities.md](capabilities.md) are generated
  from the same registry the server validates against.
- Treat error-code *semantics* as the stable surface. The 14 codes in
  `error.v1.json` will not be redefined; new codes are additive, and unknown codes
  arrive as `INTERNAL` on the TS side
  ([errors-and-cancellation.md](errors-and-cancellation.md)) — log what you saw and
  carry on.
- Expect new node types and props before you expect removals. Unsupported types
  render a diagnostic in dev and a safe fallback in production (R-03), so an
  older host shows *something* and the app keeps its grant boundary.

## Planned (not implemented)

- Deprecation metadata in the registry (SDK-03 asks for it): the fields exist in the
  requirement, not in `protocol/capabilities/*.json` yet. A method will be retired
  by declaring it deprecated, keeping it served for at least one minor release
  cycle, and only then removing it from the v1 registry.
- A portable request handle / `AbortSignal` for mid-flight cancellation is deferred
  until a guest polyfill is tested (SDK-04).
- Cross-app or inter-app messaging, third-party dynamically downloaded native
  modules, and any second wire protocol are out of scope for V1 (SDK-05, §2).
- Protocol v2 does not exist. If it ever does, expect negotiation, dual-stack hosts,
  and a written migration guide — not a redefinition of v1 fields.

## How to check what a specific device speaks

```sh
smush version --json                                    # CLI/server protocolVersion
smush doctor --json                                     # instance health
smush sdk describe <method> --target watchos --json     # declared contract + version
```

Per-device `runtimeVersion` and feature set come from the control API
(`GET /api/v1/devices`, or `listDevices()` on `@smush/client`) or from the CLI
(`smush devices list`, `smush devices capabilities ID`).

```ts
import { device, capabilities } from "@smush/sdk";
const caps = await device.capabilities();               // this device's feature set
const st = await capabilities.status("jobs.submit");    // effective availability now
const def = await capabilities.describe("db.query");    // contract from the host's registry
```

If `capabilities.status()` reports `supported: false`, that host does not speak the
method at all — treat it as an environment fact, degrade, and file a gap, rather
than retrying.
