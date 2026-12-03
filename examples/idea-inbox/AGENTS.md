# idea-inbox
Keep the §9.1 order: dictate → insert → `Saved` → success haptic → outbox enqueue; errors set
`Not saved: <code>` *before* any haptic, and the capture button stays guarded against a double submit.
`haptics.play`/`log.*` need no grant, so they must not appear in `smush.toml`. The `research` job
handler is server-side (see examples/research/README.md): never fake remote completion here.
Check with `pnpm --filter @smush-examples/idea-inbox typecheck && test`.
