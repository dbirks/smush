---
name: smush-app-development
description: Build, preview, test and deploy Smush apps with the smush CLI. Use when working in a Smush project (a directory with smush.toml), scaffolding a new Smush app, fixing build or preview errors, or when asked to verify an app on a device.
---

# Smush app development

Smush apps are small TypeScript/JavaScript programs that run in a restricted JS
sandbox on watchOS, iOS, Android and in a browser preview. There is no Node
runtime, no DOM and no filesystem on the guest; everything outside the app goes
through declared capabilities. The `smush` CLI is the automation contract — you
drive builds and previews with it, never by reading its database or calling the
HTTP API by hand.

## Workflow

1. **Inspect the project.** Read `smush.toml` (id, entry, targets, capabilities,
   backend, storage), `package.json`, the entry source and the tests. Never
   assume a capability is available because it exists in the SDK.
2. **Read the SDK surface you intend to use:** `smush sdk describe --json`
   (all methods) or `smush sdk describe <method-id> --target <watchos|ios|android|preview> --json`.
   The argument is a method id (`storage.get`), not the grant name you put in
   `smush.toml` (`storage.local`); passing a grant returns `NOT_FOUND`. See
   `references/sdk.md` for how to read the catalog.
3. **Scaffold if new:** `smush init <dir> --template counter --app-id com.example.counter --json`,
   then `smush sdk pack --output <kit>` (source checkout, `--output` required) and
   `smush sdk install --kit <kit> --project <dir>` to fill `vendor/smush-sdk/`, then
   `pnpm install --ignore-workspace` in the project to create `pnpm-lock.yaml`.
   Before any of this the CLI must be logged in to a running instance:
   `smush serve` prints a one-time bootstrap token on stderr, and
   `printf '%s\n' "$TOKEN" | smush login --server URL --bootstrap` saves the URL.
   See `docs/AGENT-WORKFLOW.md` for the whole sequence.
4. **Edit** the source. Keep layouts per-target (watch is tiny; see Rules).
5. **Install locked deps:** `smush deps install --project <dir> --locked` (this is
   `pnpm install --frozen-lockfile --offline`; it needs the lockfile from step 3).
6. **Build:** `smush build --project <dir> --json`. Fix every reported
   diagnostic before continuing; `smush apps validate --project <dir> --json`
   checks the manifest without bundling.
7. **Preview:** `smush preview start <app-id> --profile watch --json` (capture
   the returned session id). Outside a Smush checkout with no `$DISPLAY`, headless
   preview needs `SMUSH_REPO` pointing at one, or pass `--headless=false` and open
   `consoleUrl` in a browser. Inspect the rendered tree semantically:
   `smush ui snapshot --session <SESSION> --json`,
   `smush ui tap <element-id> --session <SESSION>`,
   `smush ui input <element-id> 'Example idea' --session <SESSION>`,
   `smush ui scroll <element-id> --direction down --session <SESSION>`,
   `smush ui screenshot --session <SESSION> --output ./preview.png`,
   `smush ui logs --session <SESSION> --json`.
   Refs come from the latest snapshot only; an older ref is refused with
   `take a new snapshot`. Do not pass `--timeout-ms` to `ui wait` for text that
   may be absent — it detaches the preview page. Omit it and take the default
   timeout. A snapshot plus one interaction plus a screenshot is the minimum
   evidence that an interactive change works.
8. **Fix, then run the project tests.** A project inside this checkout: `pnpm
   --filter <pkg> test`. A standalone scaffold: `pnpm test` works once
   `pnpm install --ignore-workspace` has run, because `smush init` injects the
   workspace's exact `vitest` as a devDependency into every starter whose `test`
   script runs vitest. `pnpm typecheck` does **not** work there: `typescript` is
   not injected and only this repo's workspace provides it, so it fails with
   `tsc: command not found` until you add the exact-version dev dependency. Add
   it or say plainly that the check was not run. Report real output; never claim
   a check you did not run.
9. **Deploy only to an explicitly selected device.** List devices first:
   `smush devices list --json`. Then
   `smush deploy <app-id> --generation <N> --device <DEVICE_ID> --json`, or
   `smush deploy <project-dir> --device <DEVICE_ID> --json` to build, upload and
   target in one step. `smush deploy <project-dir>` with no `--device`/`--all`
   uploads a generation for `smush preview start` and targets nothing. Never
   broadcast to every device, and never treat a simulator result as hardware
   evidence.
10. **Verify the ack:** `smush deploy status <app-id> --device <DEVICE_ID> --json`
    (`smush devices capabilities <DEVICE_ID> --json` is not served yet and returns
    `UNAVAILABLE`). If the deployment is not acknowledged, read
    `smush logs --app <app-id> --device <DEVICE_ID> --json` (there is no
    `--limit`; filter by `--since`/`--level`) before retrying.
11. Finish with `smush doctor --json` if anything looked environment-related,
    and report: files changed, commands run, observed output, what is untested.

## Rules

- **No Node builtins, no DOM, no browser-only CSS.** No `fs`, `path`, `process`,
  `Buffer`, `require`, `child_process`, `XMLHttpRequest`, `document`, `window`,
  `eval`, `new Function`. Bundles run in QuickJS; the build fails on forbidden
  imports and dynamic `import()`.
- **Capabilities must be declared** in `smush.toml` under `capabilities` before
  the app may call them, and the target must support them. Undeclared calls
  fail with `DENIED` at runtime, not at build time.
- **Never handle raw secrets.** App code references a connection/secret alias
  configured by the owner; the host injects the secret at the outbound request
  boundary. Do not print, log, snapshot, cache or embed secret values, tokens or
  enrollment phrases, and never write them into fixtures — use obviously fake
  values.
- **Offline-first:** treat the network as intermittent. Use the local
  KV/DB APIs for state, put user-visible writes in the durable outbox so they
  survive a process kill, and design so the UI renders from cached data first.
  Surface a local queue depth rather than blocking the user.
- **Watch layout:** one primary action per screen, large hit targets, short
  labels, vertical scroll, no hover/pointer assumptions, no dense grids, and
  keep each screen's render tree small. Provide `preview` and `watchos`
  layouts; test the watch profile.
- **Deterministic, reviewable changes:** exact dependency versions, lockfile
  committed, `--locked` installs only, no `npm`/`yarn`/`npx` (pnpm only).
- Do not edit another app's data, other apps' storage, or server state through
  the database. Only the CLI/API contract.
- Do not deploy, revoke, restore or roll back without an explicit instruction
  for that specific action and target.

## Troubleshooting

See `references/troubleshooting.md` for the common build/preview errors and
their fixes, and `references/sdk.md` for reading the capability catalog.
