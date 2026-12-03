# counter-react — same counter, React model

`examples/counter` rewritten with `@smush/react` (`useState` + the pinned
react-reconciler renderer). Same `testId`s (`count`, `increment`), same
`storage.local` key, same capability list — that equivalence is the AC-26 /
SDK-02 point of the pair: both models build the same UI tree and cross the same
bridge.

**Demonstrates:** `entry_kind = "react"` (`export default function` component,
mounted by the runtime's React mounter — no top-level `await`), typed host
components, a ref guard against double submit, and an error line in the tree.

**Capabilities used:** `storage.local`.

## Layout

```
smush.toml            manifest (entry src/main.tsx, entry_kind react)
src/main.tsx          root component
fixtures/preview.json initial stored value used by the tests
tests/                vitest suite mounting the component over the mock bridge
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/counter-react typecheck
pnpm --filter @smush-examples/counter-react test
smush apps validate --project examples/counter-react --json
smush build --project examples/counter-react --json
smush preview start dev.smush.example.counter-react --profile watch --json
smush ui tap NODE_ID --session SESSION
```

React is pinned to 19.3.1 (one copy per bundle); `@smush/react` refuses to mount
another version and renders an `EmptyState` instead.
