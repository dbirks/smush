# homelab — scoped external connection + secret injection

Lists the connection **aliases** this app may use, and polls
`GET /status` through the host's broker. The app never handles a base URL, a
header or a token: it names an alias, the host dials (SSRF-safe) and injects the
configured secret. Settings come from `config.get` against `config.schema.json`.

**Demonstrates:** `connections.list` / `connections.request` under one grant,
`config.get` with a declared schema (grant-free), secret aliases via
`x-smush-secret`, controlled timers for a re-poll interval, and a watch-friendly
list of big buttons.

**Capabilities used:** `connections`. `config.get`, `device.info` and `log.*`
need no grant, so they are not declared in `smush.toml`.

## Settings (`config.schema.json`)

| Key | Type | Range / default | Notes |
| --- | ---- | --------------- | ----- |
| `refreshSeconds` | integer | 5…3600, default 30 | host validates; the app clamps anyway |
| `apiToken` | string | secret alias `homelab-token` | value is never visible to app code |

Set them with the control plane, not in the app:

```bash
smush config schema dev.smush.example.homelab --json
smush config set dev.smush.example.homelab --device DEVICE_ID --file values.json --dry-run
smush config get dev.smush.example.homelab --device DEVICE_ID --json
```

## Layout

```
smush.toml             manifest (config_schema = "config.schema.json")
config.schema.json     declared settings, including the secret alias
src/main.ts            entry point
fixtures/preview.json  config values, aliases, one brokered response
tests/                 vitest suite: buttons, tap, interval, DENIED, defaults
```

## Build, validate, preview

```bash
pnpm --filter @smush-examples/homelab typecheck
pnpm --filter @smush-examples/homelab test
smush apps validate --project examples/homelab --json
smush build --project examples/homelab --json
smush preview start dev.smush.example.homelab --profile watch --json
```

In preview the aliases are the preview's fake connections; the fixture answers
are in `fixtures/preview.json`. No hardware or live homelab results are claimed.
