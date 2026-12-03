# research
Poll every 2 s and only while foregrounded (`useLifecycle`); stop on suspend, resume on resume.
The provider is a fake: UI text says queued/running/failed, never "done" for a mere ack.
`jobs.get` has no result payload in the registry — keep the tolerant read, add no invented fields.
Capabilities: `jobs.submit` only. Check with `pnpm --filter @smush-examples/research typecheck && test`.
