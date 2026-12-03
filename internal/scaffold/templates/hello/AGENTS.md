# hello
Smallest script entry: one screen, two Text rows, `device.info` + `log.info` only.
Both calls are grant-free, so `capabilities = []` stays; do not add grants here.
Tests run over the mock bridge (`tests/harness.ts`); keep `@smush/testing` out of `src/`.
Check with `pnpm --filter @smush-examples/hello typecheck && pnpm --filter @smush-examples/hello test`.
