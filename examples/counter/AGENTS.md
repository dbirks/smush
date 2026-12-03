# counter
Keep `src/main.ts` equal to the SDK-02 raw-TypeScript snippet (only testId/style props added).
Persist with `storage.set` *before* the re-render that shows the new value; no optimistic render.
`testId`s `count` and `increment` are shared with counter-react — keep them identical.
Capabilities: `storage.local` only. Check with `pnpm --filter @smush-examples/counter typecheck && test`.
