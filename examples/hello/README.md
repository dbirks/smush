# hello — smallest working Smush app

Shows a static greeting plus the platform reported by `device.info`, and writes
one `log.info` line. This is the template to copy when you want to see the
whole pipeline (build → deploy → preview) with the least code.

**Demonstrates:** `entry_kind = "script"` entry (`export default async function main()`),
the framework-neutral tree API (`node()` + `ui.createRoot().render()`), one
grant-free device capability, and log lines.

**Capabilities used:** `device.info` and `log.info` only. Both are always allowed
(no grant in the capability registry), so `smush.toml` declares
`capabilities = []`.

## Layout

```
smush.toml            manifest (schema 1, id dev.smush.example.hello)
src/main.ts           entry point
fixtures/preview.json host answers used by the tests (device.info)
tests/                vitest suite driving the app over the mock guest bridge
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/hello typecheck
pnpm --filter @smush-examples/hello test
smush apps validate --project examples/hello --json
smush build --project examples/hello --json
smush deploy dev.smush.example.hello --generation 1 --device DEVICE_ID --json
smush preview start dev.smush.example.hello --profile watch --json
smush ui snapshot --session SESSION --json
smush ui screenshot --session SESSION --output ./hello.png
```

`smush init hello --template hello` copies this project into a user-owned
directory (EX-01: no overwrites by default).
