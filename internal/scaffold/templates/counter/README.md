# counter — local state + persistence (raw TypeScript)

The `@smush/ui` counter from the SDK-02 snippet: no framework, no build-time
JSX, one `Text` and one big `Button`. The count is written to `storage.local`
before every re-render, so it survives app restarts, device sleep and deploys.

**Demonstrates:** `entry_kind = "script"`, `ui.createRoot()` + `node()`, handler
props (`onPress`) becoming opaque bridge tokens, `storage.get` / `storage.set`,
and re-render on state change.

**Capabilities used:** `storage.local` (declared in `smush.toml`). Nothing else.

**Pair:** `examples/counter-react` is the same app in the React model with the
same `testId`s (`count`, `increment`) — the two are the AC-26 proof that both
models hit one capability contract.

## Layout

```
smush.toml            manifest (id dev.smush.example.counter)
src/main.ts           entry point
fixtures/preview.json initial stored value used by the tests
tests/                vitest suite: tap -> storage.set -> new commit
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/counter typecheck
pnpm --filter @smush-examples/counter test
smush apps validate --project examples/counter --json
smush build --project examples/counter --json
smush preview start dev.smush.example.counter --profile watch --json
smush ui snapshot --session SESSION --json
smush ui tap NODE_ID --session SESSION           # tap the increment button
smush ui snapshot --session SESSION --json       # count went up
```
