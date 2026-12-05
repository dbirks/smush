# Common Smush build / preview / deploy errors and fixes

Errors carry a code (`INVALID_ARGUMENT`, `DENIED`, `CONFLICT`, `QUOTA`,
`UNAVAILABLE`, `TIMEOUT`, `INTERNAL`, …) and `--json` adds `details` with
`file`/`field`/`line`. Fix the first error, then rebuild — later errors are
often cascades.

## `smush.toml` validation (INVALID_ARGUMENT, details.file = smush.toml)

| Symptom | Cause | Fix |
|---|---|---|
| `schema must be 1` / unknown key (e.g. `minimumRuntime`) | Manifest keys are snake_case and the schema is `additionalProperties: false` | Rename to `minimum_runtime`; check against `protocol/schemas/smush-toml.v1.json`. |
| `id: … does not match pattern` | id must be lowercase reverse-DNS, ≤128 chars | `id = "com.example.counter"`. |
| `entry_kind must be one of script, react` | Wrong/missing `entry_kind` | Use `script` or `react` and match the file extension. |
| `targets … must contain at least one item` | Empty/omitted `targets` | List at least one of `watchos`, `ios`, `android`, `preview`. |
| `capabilities` present but call fails `DENIED` | Declared in manifest but not granted on the device, or grant name wrong | Compare `smush sdk describe <method-id> --json` `.grant` with the manifest entry; approve the grant in the console **Permissions** page (`POST /admin/grants`, `"confirm": true` for a sensitive capability) — there is no `smush permissions` verb. |
| `entry … does not match pattern` | Entry must be a relative `*.ts|tsx|js|jsx` path inside the project | Move the file into the project and fix the path. |

## Import policy (B-02, esbuild `smush-policy` errors)

| Symptom | Fix |
|---|---|
| `"node:fs" … is not allowed in Smush apps` / `denied package "fs"` | There is no Node in the guest. Use the SDK capability that models the need (`storage`, `db`, `files`, `outbox`). |
| `"<x>" is a denied package` (e.g. `axios`, `react-dom`, `child_process`) | Denied regardless of the lockfile. Replace with an SDK call or an allowed dependency. |
| `"https://…" is a URL import` | No CDN imports; add the dependency to `package.json` with an exact version and install `--locked`. |
| `resolves outside the project directory` | Imports must stay inside the project; no `../`. Vendored code goes under the project. |
| `dynamic import() with a non-literal argument is not allowed` | Use static imports; branch with feature detection instead of computed import paths. |
| `"import" expression will not be bundled` warning promoted to error | Same as above: make the specifier literal. |
| `eval …` warnings | The guest forbids `eval`/`new Function`; drop the code path that needs it. |

## Bundle / deps

| Symptom | Fix |
|---|---|
| `bundle is N bytes, over the M byte limit for target watchos` | Split the app, or keep the watch target lean: no React if a `script` entry works, drop large data blobs into `assets`/`files`. |
| `esbuild produced no output` | Wrong `entry` path or an entry with no exports; run `smush apps validate --project <dir> --json`. |
| `dependency policy: …` (lockfile check) | The lockfile does not match `package.json` or references a forbidden spec (`git:`, `http:`, `file:` outside the project, non-approved registry). Commit an exact-version `package.json` + regenerated lockfile, then `smush deps install --project <dir> --locked`. |
| `pnpm install failed: …` | Read the embedded pnpm output; usually a missing tarball from `vendor/smush-sdk/` → run `smush sdk install --project <dir>` first. |
| `Cannot find module '@smush/sdk'` in a freshly scaffolded project | Expected: `smush init` rewrites `workspace:*` to `file:./vendor/smush-sdk/*.tgz`, so run `smush sdk install --project <dir>` before installing deps. |
| Two copies of React / hook errors | One React per bundle: dedupe by pinning a single version and importing only through `@smush/react`. |

## Preview

| Symptom | Fix |
|---|---|
| You lost a preview session id, or `ui` says `preview session not found` | There is no `smush preview list`; every successful `smush preview start` mints a fresh id and only its own `--json` output prints it, so reuse that id. If it is gone, start another session (a closed or wrong id exits `5`) and `smush preview stop <SESSION>` the ones you do not need. |
| Snapshot is empty / blank screen | The entry threw at boot: `smush ui logs --session <S> --json` (`ui logs` has no `--limit`; it returns the guest's log ring, the last 500 entries), and confirm `entry_kind` matches the code you wrote. |
| `ui tap`/`ui snapshot` says unknown session | You dropped the session id from the `preview start` JSON; sessions are per preview, not per shell. |
| Interaction works in preview but not on device | The capability is `location: server` or `offline: unavailable` and the preview has network the device lacks — check `smush sdk describe <id> --target watchos --json`. |
| Cross-origin/postMessage errors in browser preview | Preview content must be served from the preview origin by the server; never open `dist/index.html` from disk. |
| Screenshot is blank though snapshot has nodes | Wait for the frame (re-snapshot first), and pass `--output ./preview.png` into a writable dir. |

## Deploy / devices

| Symptom | Fix |
|---|---|
| `FORBIDDEN` / `UNAUTHENTICATED` from any write command | `smush login --server <url> --token-stdin` (the token is read from stdin; `login` accepts exactly one of `--token-stdin`/`--bootstrap`, so a bare `--server` exits `2`) or `smush login --bootstrap` locally, then re-check `smush doctor --json`. |
| `devices list` shows the device offline | Nothing to fix in the app: verify the URL/TLS with `smush doctor network --json` and the device's approved status. |
| `deploy status` never acknowledged | `smush logs --app <id> --since <RFC3339> --json` on the server (`logs` has no `--limit`; filter by `--since`/`--level`) and `smush devices capabilities <id> --json` on the device; usually an unsupported `minimum_runtime` or a failed capability check at install. |
| `STALE_REVISION` on config/permission writes | Re-read the current revision and retry once; never blind-retry a mutation. |
| Rollback needed | There is no `smush generations` / `smush rollback` verb. `smush apps inspect <app> --json` gives `latestGeneration`, `smush deploy status <app> --device <DEVICE_ID> --json` gives what the device runs; republish an older generation with `smush deploy <app-id> --generation <N> --device <DEVICE_ID> --json` (recorded as an ordinary deployment, and stopped by a `409` `CONFLICT` whose `error.details.reason` is `migration_approval_required` if its storage schema is lower — then add `--approve-migration`, see the next row). |
| `CONFLICT` / `migration approval is required` (exit 6) from `smush deploy` | G-02: the generation you are deploying has a **lower** `storageSchemaVersion` than the one the device runs, so app data has to be migrated backwards. Take a backup of the server data first, then re-run the **same** command with `--approve-migration` (the flag is sent as `approveMigration: true`; the console asks for the same approval inline with an **Approve migration and deploy** button). Without the flag nothing is deployed; `--json` keeps the versions in `.error.details.migrations.fromSchemaVersion` / `.toSchemaVersion` (plus `from`, `to`, `reason` and the `device` the deployment targets), and the human output names the versions too. An approved downgrade is recorded in the audit log as `deployment.migration_approved` with that same `device` in its context. |

## Command hygiene

- Exit codes: `0` ok, `2` usage, `3` unauthenticated, `4` forbidden, `5` not
  found, `6` conflict, `7` unavailable, `8` timeout, `1` unexpected. Branch on
  the code, not on the message text.
- Always `--json` when you parse output; never scrape human output.
- Never edit `smush-data/`, the SQLite database, or another app's storage to
  "fix" a failure — use the documented CLI surface.
- Simulator, preview and hardware are three different claims. State which one
  you actually ran, with the command and its output.
