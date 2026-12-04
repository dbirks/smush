# Capability registry (SDK-03, K-01, AC-27)

One canonical, machine-readable file per SDK namespace: `<namespace>.json`. These files are the **only**
definition of the guest-callable bridge surface. TS types/validators, Go binding metadata, Swift/Kotlin wire
types, the compact agent catalog, `docs/sdk/` and golden fixtures are *generated* from them — never hand-edit a
derived copy, and never add a second handwritten definition of the same wire contract.

```
protocol/capabilities/
  <namespace>.json      canonical registry record for one namespace (19 files, 53 methods in V1)
  check.mjs             dependency-free validator (this file's rules + capability.v1.json)
  README.md             this document
  catalog.json          GENERATED compact agent catalog — not canonical, do not edit
```

The wire shape of a namespace file is `protocol/schemas/capability.v1.json`; the bridge envelope around a call is
`protocol/schemas/bridge-request.v1.json` / `bridge-response.v1.json`.

## Validate

```sh
node protocol/capabilities/check.mjs        # exit 0 + method count; non-zero on any problem
python3 -m json.tool protocol/capabilities/device.json   # per-file syntax check
```

`check.mjs` re-implements `capability.v1.json` by hand (no ajv, no dependencies) and adds the invariants the JSON
Schema cannot express. CI must run it; a failing check means the registry is stale or malformed.

Enforced invariants:

- file name == `namespace`, namespace matches `^[a-z][a-zA-Z]*$`, only `namespace`/`description`/`methods` at top level
- every method carries all required fields and no unknown fields; `id` matches `^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$`
- method ids are unique across the whole directory **and** start with their own namespace plus `.`
- `version` is pinned to `1` in the V1 registry (extend by adding a method or a new version record, never by
  redefining a v1 method's semantics)
- `input` and `output` are inline JSON Schemas with a top-level `"type"`; every `input` sets
  `additionalProperties: false` and its `required` list names only declared properties
- timeout policy: `location: "server"` → 30000; otherwise query → 5000, mutation → 10000,
  user-initiated → 130000
- error policy: `INVALID_ARGUMENT` and `INTERNAL` always; `DENIED` when a grant exists; `UNAVAILABLE` when the
  method is platform-dependent (fewer than four targets or `offline: "platform-dependent"`); `OFFLINE` and
  `TIMEOUT` for server calls; `QUOTA` when `limits` are declared; `CANCELLED` for user-initiated calls
- `consent`, when present, implies `sensitive: true`
- every method has ≥ 1 example, and each example's `args`/`result` are validated against the method's own
  inline input/output schemas (subset validator: type, required, additionalProperties, enum, pattern,
  min/max length, value, items, properties, `$ref` to the document's own `$defs`, `oneOf`/`anyOf`/`allOf`/`not`)

## Field semantics

| Field | Meaning |
|---|---|
| `grant` | Grant id the host and server broker must both honour, or `null` for always-allowed calls (`log.*`, `device.*`, `ui.*`, `navigation.push/pop/replace`, `permissions.*`, `haptics.play`). |
| `targets` | Hosts that implement the method. `preview` is always the simulated equivalent, never real hardware evidence (AC-30). |
| `location` | `device` = trusted host runs it locally, `server` = control-plane broker runs it, `preview` = browser-only. |
| `interaction` | `query` (no state change), `mutation`, or `user-initiated` (a human must answer; cancellable). |
| `offline` | `works` (device-local or cached), `queued` (intent persisted and replayed), `unavailable` (needs the server), `platform-dependent` (varies by OS/device state). |
| `timeoutMs` | Hard bridge deadline; the promise always settles (SDK-04). |
| `errors` | Structured codes only; `DENIED` (no grant / user refused) is distinct from `UNAVAILABLE` (cannot run here) and from `OFFLINE`/`TIMEOUT` (retryable transport). Unknown method or version fails closed. |
| `sensitive` | Result/args carry personal or outbound data: redact in logs, exclude from diagnostics bundles. |
| `consent` | Required OS/user consent token, e.g. `os-microphone`, `os-notifications`, `ai-provider`. |
| `limits` | Host-enforced resource or rate limits; `QUOTA` is returned when they are exceeded. |
| `examples` | One `{args, result}` pair per method; validated, so they stay honest. |

## V1 surface and grants

| Namespace | Methods | Grant |
|---|---|---|
| `device` | `info`, `capabilities` | – |
| `capabilities` | `describe`, `status` | – |
| `config` | `get` | – |
| `ui` | `alert`, `toast` | – |
| `navigation` | `push`, `pop`, `replace` | – |
| `navigation` | `openApp` | `launcher` |
| `apps` | `listInstalled` | `launcher` |
| `storage` | `get`, `set`, `delete`, `keys`, `transaction` | `storage.local` |
| `db` | `collections`, `createCollection`, `query`, `insert`, `update`, `delete`, `transaction` | `storage.db` |
| `files` | `read`, `write`, `list`, `remove` | `storage.files` |
| `voice` | `dictate`, `record`, `transcribe` | `voice` (+ `os-microphone` / `ai-provider` consent) |
| `connections` | `list`, `request` | `connections` |
| `backend` | `request` | `backend` |
| `jobs` | `submit`, `get`, `list`, `cancel` | `jobs.submit` |
| `ai` | `chat`, `models` | `ai.chat` (+ `ai-provider` consent, `models` reuses the chat grant) |
| `outbox` | `enqueue`, `status`, `retry`, `cancel` | `outbox` |
| `haptics` | `play` | – |
| `notifications` | `request`, `permission` | `notifications` (+ `os-notifications` consent) |
| `permissions` | `status`, `request` | – (cannot grant itself) |
| `log` | `debug`, `info`, `warn`, `error` | – |

## Deliberate exclusions

- **UI mounting is not a capability.** Tree updates travel over `ui.commit` / `ui-tree.v1.json`; only
  `ui.alert` and `ui.toast` are bridge calls in the `ui` namespace (K-01).
- Camera, location, motion, Bluetooth, health, contacts, NFC and canvas are **not** registered (SDK-05); a
  missing record is the signal that the capability does not exist in V1.
- `jobs.*` and `backend.request`/`connections.request` are server-executed and therefore `offline: unavailable`
  or `queued`; app code that must survive offline uses `outbox.enqueue`.

## Adding or changing a method

1. Edit (or add) the namespace file; keep files under ~600 lines by splitting a namespace only if it truly
   becomes two contracts.
2. `node protocol/capabilities/check.mjs` and `python3 -m json.tool` on the changed file must pass.
3. Add the matching golden fixtures under `protocol/fixtures/bridge/` and regenerate types/docs/catalog; the
   generated output must be committed by the generation command, never written by hand.
4. Additive changes only for a v1 method (new optional property, new example, widened `targets`). Anything
   breaking a v1 contract gets a new `version` record and keeps the old one until the compatibility window ends.

## Target matrix (SDK-07)

Run `node scripts/check-target-matrix.mjs` or `ONLY_STEPS=target-matrix bash scripts/verify.sh` to compare
advertised targets with host dispatch and preview provider registrations. A claimed method missing from a host
fails unless `protocol/target-gaps.json` records that method and target with a reason and owner task. Remove the gap as
soon as the host implements it; stale or invalid entries fail the check. Implemented but unclaimed methods are
warnings. This source-level check does not substitute for host conformance tests or hardware evidence.

`protocol/target-gaps.json` is keyed by method id, then by the claimed target, with a free-text reason that ends
in the owning task in parentheses — the check only requires a non-empty string per target, and every key must match
a real claimed (but unimplemented) method/target pair:

```json
{
  "ai.models": {
    "watchos": "Admin-only route; no device API (native-ai-models)",
    "ios": "Admin-only route; no device API (native-ai-models)",
    "android": "Admin-only route; no device API (native-ai-models)"
  },
  "navigation.push": {
    "preview": "Preview provider not implemented (preview-capabilities)"
  }
}
```

That is the shape today's file uses; the current accepted set is `ai.models` on all three native targets and
`navigation.*` / `notifications.*` on `preview`. The check prints the counts it derived, which are the numbers to
quote when documenting host support (`docs/sdk/devices.md` defers to this gate):

```text
Target     Claimed  Implemented  Accepted gaps
watchos         53           52              1
ios             53           52              1
android         53           52              1
preview         53           47              6
target-matrix: OK
```

Note that `docs/sdk/capabilities.md`, `protocol/capabilities/catalog.json` and the generated TS types are output of
`pnpm sdk:generate` and are drift-checked by `pnpm sdk:check`: per-platform availability in those files comes from
the registry `targets` field, so changing a note there means changing the registry and regenerating, never editing
the generated copy.
