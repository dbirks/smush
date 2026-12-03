# Reading the Smush capability catalog

Apps never call native APIs directly. They call capability methods through
`@smush/sdk`, and the set of callable methods is defined by the capability
registry (`protocol/capabilities/*.json`, 19 namespaces) plus what the target
supports and what the app declared and was granted.

## Ask the CLI, not the docs

```bash
smush sdk describe --json                                   # every method
smush sdk describe voice.dictate --json                     # one method
smush sdk describe voice.dictate --target watchos --json    # one method, one target
smush devices capabilities DEVICE_ID --json                 # what a real device supports
```

Read `--json`; the human output is a summary. Every described method carries the
fields below (same vocabulary as the registry files).

| Field | Meaning / how to use it |
|---|---|
| `id` | Method name, `<namespace>.<method>`, e.g. `storage.get`. |
| `version` | Wire version; pin behaviour to it, do not assume newer fields. |
| `grant` | **Grant name to put in `smush.toml` `capabilities`.** Methods with `grant: null` (e.g. `config.get`, `capabilities.*`) need no declaration. |
| `targets` | `watchos`, `ios`, `android`, `preview`. A method missing your target must be feature-detected, not called. |
| `location` | `device` (runs on the device, offline-capable) or `server` (round-trip; needs connectivity). |
| `interaction` | `query` (safe to retry, no state change) or `mutation` (deduplicate/retry carefully). |
| `offline` | `works`, `cached`, or `unavailable`. Design the offline path from this field, never from hope. |
| `timeoutMs` | Host-side deadline. Do not add your own longer timeout around it. |
| `input` / `output` | JSON Schema 2020-12 for the request/response payloads. These are the authoritative shapes; generated TS types in `@smush/protocol` come from the same schemas. |
| `errors` | Error codes the method can return. Handle each one; see below. |
| `sensitive` | `true` means the call touches personal data or credentials: never log arguments or responses, never persist them in app state. |
| `idempotent` | Safe to replay after an ambiguous failure. |

Namespaces in V1: `ai`, `apps`, `backend`, `capabilities`, `config`,
`connections`, `db`, `device`, `files`, `haptics`, `jobs`, `log`, `navigation`,
`notifications`, `outbox`, `permissions`, `storage`, `ui`, `voice`.

## Choosing a capability

1. Find the namespace that owns the effect you want (`storage`/`db`/`files` for
   local state, `outbox`/`jobs` for durable work, `connections`/`backend` for
   outbound calls, `voice` for dictation, `notifications`/`haptics` for the
   device itself, `ui` for rendering).
2. Check `targets` and `offline` for your manifest's targets; if the watch path
   is `unavailable`, the app needs a local-first fallback screen.
3. Add the `grant` value to `smush.toml`:

   ```toml
   capabilities = ["storage.local", "outbox.enqueue"]
   ```

4. Re-run `smush sdk describe <id> --target <target> --json` after editing the
   manifest: availability is evaluated as separate `supported`, `configured`,
   `granted`, `online` and `available` flags. `available: false` with
   `granted: false` is your bug; with `online: false` it is the user's network
   and your UI must say so.
5. In code, call through the SDK namespace, check `found`/status fields, and
   map error codes to UX:

| Code | Meaning | App behaviour |
|---|---|---|
| `INVALID_ARGUMENT` | Payload violates the input schema | Bug: fix the call site. |
| `DENIED` | Not granted/declared, or user refused | Show a reason; ask the owner to grant it. |
| `OFFLINE` / `UNAVAILABLE` | Device or server unreachable | Queue via `outbox`, retry with backoff. |
| `QUOTA` | Storage/budget limit | Surface it; stop writing. |
| `TIMEOUT` | Exceeded `timeoutMs` | Retry only if `idempotent`. |
| `STALE_REVISION` / `CONFLICT` | Concurrent change | Re-read, merge, retry. |
| `INCOMPATIBLE` | Runtime too old | Ask to update the host; degrade. |
| `INTERNAL` | Host bug | Report with `smush logs --app <id> --json`. |

## Types and the SDK kit

```bash
smush sdk install --project <dir>        # fills vendor/smush-sdk/*.tgz
smush deps install --project <dir> --locked
```

`smush init` rewrites `workspace:*` dependencies to
`file:./vendor/smush-sdk/<pkg>.tgz`, so a generated project must run
`smush sdk install` before its first `smush deps install`. Import types from
`@smush/protocol` (schema-derived) and behaviour from `@smush/sdk`; UI tree
construction belongs to `@smush/ui` (or `@smush/react` on top of it). Never
import `@smush/preview` host internals or `@smush/testing` hooks into app code.
