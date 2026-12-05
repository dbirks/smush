# idea-inbox
Keep the §9.1 order: dictate → insert → `Saved` → success haptic → outbox enqueue; errors set
`Not saved: <code>` *before* any haptic, and the capture button stays guarded against a double submit.
`haptics.play`/`log.*` need no grant, so they must not appear in `smush.toml`. The `research` job
handler is server-side (see examples/research/README.md): never fake remote completion here.
Check with `pnpm --filter @smush-examples/idea-inbox typecheck && test`.
`ideas.createdAt` is declared indexed but *not* required, and both the stamp and the
`orderBy` clause are only used when `db.collections` says the device's stored schema has the
field: K-03 registers no ALTER, so a collection created by an earlier build cannot gain it, and
writing or sorting by an undeclared field is `INVALID_ARGUMENT` on every host. Keep the
no-stamp/no-ordering fallback — the upgrade tests pin it. If the schema ever changes, the
upgrade path changes with it.
