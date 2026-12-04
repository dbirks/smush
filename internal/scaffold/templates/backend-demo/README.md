# backend-demo — WASM-JS HTTP handler + app store

A note list whose persistence lives server-side in the app's own store. The UI
is raw script; the backend is `kind = "wasm-js"` with `backend/handler.ts`
exporting `handle(request, ctx)`.

**Demonstrates:** `backend.request` under the `backend` grant, the
`@smush/server` handler contract (`ctx.db.get/set/list`, `ctx.log`, `json()`,
`HttpError`), deterministic ids from a stored counter (no clock, no random), and
a UI test that runs the real handler behind the mock bridge — so client and
backend are covered by one run.

**Capabilities used:** `backend` (device side). The backend sandbox has its own,
separate capability set: `ctx.db` and `ctx.log` only.

## Routes

| Method | Path | Body | Reply |
| ------ | ---- | ---- | ----- |
| `POST` | `/notes` | `{ "text": "…" }` | `200 { "id": "note-0001" }`, `400` when text is blank |
| `GET`  | `/notes` | – | `200 { "notes": [{ "id", "text" }] }` |
| other  | – | – | `404 { "error": "Not found" }` |

Ids come from the `seq` key, so rebuilding the same writes yields the same ids —
that is what makes the handler unit-testable without a clock.

## Layout

```
smush.toml                  manifest ([backend] kind = "wasm-js", entry = "backend/handler.ts")
backend/handler.ts          HTTP handler
src/main.ts                 script UI: TextInput + "Add note" + list
fixtures/preview.json       seed store and sample requests
tests/handler.test.ts       handler unit tests over an in-memory ctx.db
tests/main.test.ts          UI over the mock bridge, answering from the real handler
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/backend-demo typecheck
pnpm --filter @smush-examples/backend-demo test
smush apps validate --project examples/backend-demo --json
smush build --project examples/backend-demo --json   # builds UI and backend bundles
smush preview start dev.smush.example.backend-demo --json
smush ui input TEXT_NODE_ID 'First note' --session SESSION
smush ui tap ADD_NODE_ID --session SESSION
```

There is no `smush backend` verb. The backend declaration travels with the
generation: read it from the build manifest that the command above prints as
`data.manifestPath` (`.smush/build/manifest.json`, whose `backend` object carries
the `kind`, plus `jobs` for templates that declare job kinds), or from the
catalogue after a deploy with
`smush apps inspect dev.smush.example.backend-demo --json` (`latestGeneration`).

`@smush/server` ships types plus `json()`/`router()`/`HttpError`; it is a
type/handler package, not a Node dependency — the bundle has no Node builtins.
