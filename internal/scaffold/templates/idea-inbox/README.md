# idea-inbox — dictation, offline database, durable outbox

The §9.1 flow finished into a real app: capture an idea by voice, store it on the
device, buzz, and queue the follow-up work so nothing is lost when the phone is
offline. Acknowledgement is never shown as completion — the status line says
`Saved; queued` until the outbox reports delivery (`Saved; submitted`).

**Demonstrates:** `entry_kind = "react"`, collection declaration at start
(`db.createCollection`, `CONFLICT` ignored — it means "already there", and the app then reads
the stored field list with `db.collections` because K-03 has no ALTER), insert →
haptic → outbox ordering, an idempotency key derived from the record id so a
retry cannot double-submit, a double-tap guard, a five-row list ordered newest-first by the
registry's `orderBy` clause, and typed error
codes (`Not saved: QUOTA`) reported *before* any success haptic.

**Schema evolution:** every row this build writes carries a `createdAt` datetime stamp, and the
list sorts on it — but the field is declared indexed *not required*, and both the stamp and the
ordering clause are only used when the device's stored schema really has the field. A device
whose `ideas` was created by the build before the stamp answers `CONFLICT` to the richer
declaration, refuses `createdAt` on `db.insert` and refuses it in `orderBy` (all three hosts,
`INVALID_ARGUMENT`); the app probes, drops the ordering, and keeps saving.

**Flow:** start → ensure `ideas` exists (and learn whether it has `createdAt`) → tap
**Capture idea** (`testId: capture`)
→ `voice.dictate({ mode: 'capture' })` → cancelled → `Cancelled`; otherwise
`db.insert` → `Saved` → `haptics.play('success')` →
`outbox.enqueue({ operation: 'jobs.submit', payload: { type: 'research', input: { ideaId, text } }, idempotencyKey: ideaId })`
→ `Saved; queued` / `Saved; submitted` → list refreshed.

**Capabilities used (`smush.toml`):** `storage.db`, `voice.dictate`, `outbox`,
`jobs.submit`. `haptics.play` and `log.*` are always allowed (no grant in the
registry), so declaring them would fail grant validation; the app still calls
`haptics.play('success')`.

**The `research` job (J-01):** this app declares the kind in `smush.toml`
(`[[backend.jobs]] type = "research"`, `safe_to_retry = true`) and implements it
in its own wasm-js backend (`backend/handler.ts`, `jobs = defineJobs({…})`). The
server runs the claimed job on this backend: the handler is deterministic — it
writes `research/<ideaId>` to `ctx.db` as `{ ideaId, summary, words }` (summary =
first 80 trimmed chars of the text, words = word count) and returns that same
value, so a replayed submission (safe to retry) stores the same key with the same
value. Bad input (`ideaId`/`text` missing or blank) throws a non-retryable error
and stores nothing. The inbox only queues the work via the outbox; it never
claims the work finished.

## Layout

```
smush.toml             manifest (entry src/main.tsx, entry_kind react; [backend] + [[backend.jobs]])
src/main.tsx           entry component (status line, capture button, 5 rows)
backend/handler.ts     wasm-js backend: the `research` job (J-01)
fixtures/preview.json  dictation answers (incl. a cancelled one), sample rows
tests/                 vitest suite: order of operations, cancel, error, list cap, double tap,
                       newest-first ordering + the no-stamp upgrade path, research job
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/idea-inbox typecheck
pnpm --filter @smush-examples/idea-inbox test
smush apps validate --project examples/idea-inbox --json
smush build --project examples/idea-inbox --json
smush preview start dev.smush.example.idea-inbox --profile watch --json
smush ui tap CAPTURE_NODE_ID --session SESSION
smush ui snapshot --session SESSION --json      # status line: Saved; queued -> Saved; submitted
```

There is no `smush outbox` verb. The queued `jobs.submit` operation is reported
by the app itself (the `outbox.status` SDK method, `smush sdk describe
outbox.status --json`, with attempts and next retry time), and the work it
replays lands as a job on the server:
`GET /apps/dev.smush.example.idea-inbox/jobs`, which the console **Backends &
jobs** page renders.

Dictation in preview is the preview's fake dictation (`fixtures/preview.json`
mirrors it). No microphone, watch or server results are claimed.
