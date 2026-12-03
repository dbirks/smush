# launcher — list and open installed apps

A grid of big buttons, one per app the device reports, each opening that app
through the host (`navigation.openApp`). Nothing else: the launcher cannot see
another app's data, cannot reorder the system UI, and **cannot hide or replace
the native recovery menu** — that stays available from the host OS on every
target, always.

**Demonstrates:** the `launcher` capability (one grant covers
`apps.listInstalled` and `navigation.openApp`), the `launcher = true` manifest
flag, an error line for a refused open, and an empty state.

**Capabilities used:** `launcher`.

## Layout

```
smush.toml             manifest (launcher = true, capabilities = ["launcher"])
src/main.tsx           entry component
fixtures/preview.json  fake installed-app inventory
tests/                 vitest suite: rows, tap → openApp, failure code, empty
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/launcher typecheck
pnpm --filter @smush-examples/launcher test
smush apps validate --project examples/launcher --json
smush build --project examples/launcher --json
smush apps list --json                          # what the launcher will show
smush preview start dev.smush.example.launcher --profile watch --json
smush ui tap ROW_NODE_ID --session SESSION      # opens that app
```
