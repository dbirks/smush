# counter-react
React twin of examples/counter: same behaviour, same `testId`s, same `storage.local` key.
Mount only via the default-exported component (the runtime mounts it); no DOM, no ReactDOM.
Keep the ref guard that swallows a second tap while the first write is in flight.
Capabilities: `storage.local` only. Check with `pnpm --filter @smush-examples/counter-react typecheck && test`.
