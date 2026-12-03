# research — durable background job with a fake provider

Type a topic, tap **Research**, and the app submits a durable job
(`jobs.submit`, type `research`) and then polls `jobs.get` every 2 s **while the
app is in the foreground only**. Suspending the app stops the polling; resuming
restarts it. A job is never presented as finished just because submission was
acknowledged.

**Honesty note (EX-01):** the default server-side provider for the `research`
job type is a **fake**. Nothing here is an autonomous agent: no tool use, no
browsing, no multi-step planning. A configured real endpoint can replace the
fake handler in the server-side registration; the app code does not change.

**Capabilities used:** `jobs.submit` (the grant covers `jobs.submit` /
`jobs.get` / `jobs.list` / `jobs.cancel`).

## Server side (planned wiring, not part of this example)

`internal/jobs` exposes handler registration — `Runner.Register(jobType, Handler)`
(`internal/jobs/worker.go`) plus `Queue.RegisterKind(jobType, KindPolicy)` for
policy (concurrency/lease). The `research` handler is **not** registered by this
repository yet, so submitting the job from a deployed app currently ends in
`blocked`/`failed` until that wiring lands; the example is still runnable against
the mock host and the preview fakes. Wiring it is a server-side change in
`internal/cli/cmd_serve.go` (owned by another workstream), e.g.:

```go
runner.Register("research", func(ctx context.Context, job *jobs.Job) (json.RawMessage, error) {
    return json.Marshal(map[string]string{"summary": "fake provider: not connected"})
})
```

`idea-inbox` queues the same `research` operation through the outbox, so both
examples share one job type.

**Registry gap:** `protocol/capabilities/jobs.json` declares no result payload for
`jobs.get` (`additionalProperties: false`, fields are `state`, `error`,
`attempts`, timestamps), while the control-plane job route does return a
`result`. The app therefore renders `state` plus the `error` text, and reads an
optional `result` field tolerantly so it appears as soon as the registry carries it.

## Layout

```
smush.toml            manifest (id dev.smush.example.research)
src/main.tsx          entry component (TextInput + Button + two Text rows)
fixtures/preview.json topic, job id, scripted job states (success and failure)
tests/                vitest suite: poll timing, foreground gate, error text
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/research typecheck
pnpm --filter @smush-examples/research test
smush apps validate --project examples/research --json
smush build --project examples/research --json
smush preview start dev.smush.example.research --json
smush ui input TOPIC_NODE_ID --text 'Watch face battery use' --session SESSION
smush ui tap SUBMIT_NODE_ID --session SESSION
smush ui snapshot --session SESSION --json      # state: queued -> running -> succeeded
```
