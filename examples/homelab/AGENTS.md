# homelab
No URLs, headers or tokens in app code: only alias names from `connections.list()` reach `connections.request`.
Keep `apiToken` a `x-smush-secret` alias and `refreshSeconds` inside 5..3600 (default 30).
Re-poll with the host-provided `setTimeout` only — never `setInterval` or Node timers.
Check with `pnpm --filter @smush-examples/homelab typecheck && test`.
