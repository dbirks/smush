# backend-demo
The backend is a WASM sandbox: no clock, random, network or Node builtins; ids come from the `seq` counter.
Persist through `ctx.db` only, keys prefixed `note-`; return `json(status, body)` and 400/404 as the handler does.
Keep the UI test answering `backend.request` from the real handler, so client and backend are covered together.
Check with `pnpm --filter @smush-examples/backend-demo typecheck && test`.
