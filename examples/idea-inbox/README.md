# idea-inbox — dictation, offline database, durable outbox

The §9.1 flow finished into a real app: capture an idea by voice, store it on the
device, buzz, and queue the follow-up work so nothing is lost when the phone is
offline. Acknowledgement is never shown as completion — the status line says
`Saved; queued` until the outbox reports delivery (`Saved; submitted`).

**Demonstrates:** `entry_kind = "react"`, collection declaration at start
(`db.createCollection`, `CONFLICT` ignored — it means "already there"), insert →
haptic → outbox ordering, an idempotency key derived from the record id so a
retry cannot double-submit, a double-tap guard, a five-row list, and typed error
codes (`Not saved: QUOTA`) reported *before* any success haptic.

**Flow:** start → ensure `ideas` exists → tap **Capture idea** (`testId: capture`)
→ `voice.dictate({ mode: 'capture' })` → cancelled → `Cancelled`; otherwise
`db.insert` → `Saved` → `haptics.play('success')` →
`outbox.enqueue({ operation: 'jobs.submit', payload: { type: 'research', input: { ideaId, text } }, idempotencyKey: ideaId })`
→ `Saved; queued` / `Saved; submitted` → list refreshed.

**Capabilities used (`smush.toml`):** `storage.db`, `voice.dictate`, `outbox`,
`jobs.submit`. `haptics.play` and `log.*` are always allowed (no grant in the
registry), so declaring them would fail grant validation; the app still calls
`haptics.play('success')`.

**No `backend/` here:** the `research` job type is handled server-side by the
`research` example — see `examples/research/README.md` for the
`jobs.Runner.Register("research", …)` registration that is still pending, and
for the fake-provider disclosure. The same job type is shared on purpose: the
inbox only queues, it never claims the work finished.

## Layout

```
smush.toml             manifest (entry src/main.tsx, entry_kind react)
src/main.tsx           entry component (status line, capture button, 5 rows)
fixtures/preview.json  dictation answers (incl. a cancelled one), sample rows
tests/                 vitest suite: order of operations, cancel, error, list cap, double tap
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/idea-inbox typecheck
pnpm --filter @smush-examples/idea-inbox test
smush apps validate --project examples/idea-inbox --json
smush build --project examples/idea-inbox --json
smush preview start dev.smush.example.idea-inbox --profile watch --json
smush ui tap CAPTURE_NODE_ID --session SESSION
smush ui snapshot --session SESSION --json
smush outbox list --json                  # the queued jobs.submit operation
```

Dictation in preview is the preview's fake dictation (`fixtures/preview.json`
mirrors it). No microphone, watch or server results are claimed.
