# Agent workflow: nothing → running preview (AC-18)

The command sequence an AI coding agent follows to go from a fresh checkout to a
deployed app it can inspect, interact with, fix and redeploy. Every command and
flag below exists in the current CLI (`smush <cmd> --help`), and every expected
output was captured from a real run of this flow (commit `bb0fd3a`, Linux,
Node 26.13.1, pnpm 12.23.0). Admin/bootstrap tokens are shown as
`smush_[redacted]`; never paste a real token into a file, log or report.

Read this top to bottom the first time; afterwards the one-line summary is:

`serve` → `login --bootstrap` → `init` → `sdk pack`/`sdk install` →
`pnpm install --ignore-workspace` → `apps validate`/`build` → `deploy` →
`preview start` → `ui snapshot|tap|input|logs` → edit → `deploy` again.

## 0. Prerequisites

| Need | Why | Check |
|---|---|---|
| Go 1.27, pure Go (no cgo) | build the CLI and the server | `go version` |
| A source checkout of this repo | `sdk pack` builds `@smush/*` from it; `preview start` (headless) runs `scripts/preview-driver.mjs` from it | `ls scripts/preview-driver.mjs` |
| Node + pnpm on `PATH` | project install, SDK kit tarballs, headless preview driver | `node --version && pnpm --version` |
| A free loopback port pair `P`/`P+1` | `serve` derives the preview origin as admin port + 1 when you pass `--listen` | `ss -ltn` |

Build the CLI once; everything below uses that binary.

```console
$ go build -o bin/smush ./cmd/smush
$ ./bin/smush version
0.1.0-dev
```

`make build` does the same thing after building and staging the web console
(`make web`) and stamping the commit; a plain `go build` embeds whatever is
already staged in `internal/web/dist` and leaves the version unstamped, which
`smush doctor` reports as a `warn` on the `version` check.

Conventions used below: `HOME=/tmp/ac18/home` is a throwaway `--home` (add
`--home "$HOME"` to every command that talks to the server, or export
`SMUSH_HOME`), `URL=http://127.0.0.1:9314`, and `PROJ=/tmp/ac18/proj` is the app
project. Pass `--json` whenever you are parsing output programmatically; it
always yields the `smush.cli/v1` envelope
`{"ok":true,"schema":"smush.cli/v1","data":{…}}` on success or
`{"ok":false,"schema":"smush.cli/v1","error":{"code","message","retryable"}}`
on failure, and the process exit code is the CLI-01 class (see
[Exit codes](#exit-codes)).

## 1. Start the server

```console
$ smush --home "$HOME" serve --listen 127.0.0.1:9314 --no-open
Dashboard: http://127.0.0.1:9314
```

`Dashboard:` goes to stdout. On the **first** run against an empty data
directory the server also prints a one-time bootstrap token to **stderr**
(loopback listen or an attached TTY only):

```
First run: redeem this one-time token within 15 minutes:
  smush login --bootstrap   (paste token)
Token: smush_[redacted]
```

Notes:

- `--no-open` suppresses the browser launch; without it the CLI tries
  `xdg-open`/`open` and only warns if that fails.
- `--home DIR` (global) and `serve --data-dir DIR` both relocate config, data and
  cache; `--data-dir` wins. Layout is `DIR/config`, `DIR/data`, `DIR/cache`.
- The server holds `DIR/data/smush.lock`. A second `serve` on the same
  directory fails with `another smush server is using this data directory`.
- Log lines are JSON on stderr (`{"level":"INFO","msg":"server listening",
  "listen":"127.0.0.1:9314","previewListen":"127.0.0.1:9315","tls":false,
  "serverId":"01a23c02-…"}`). Use the `server listening` line as the readiness
  signal, not the banner.
- Graceful shutdown drains in-flight long-polls, so `kill <pid>` can take ~25 s
  to finish if a preview driver is connected. Wait for the process to exit
  before reusing the data directory.
- Plain HTTP is allowed on loopback only. `--dev-insecure-http` is needed for
  non-loopback HTTP and prints a warning; `--tls-cert`/`--tls-key` enable TLS.

## 2. Log the CLI in (once)

Paste the token on stdin (it is never an argument, so it stays out of `ps`):

```console
$ printf '%s\n' "$TOKEN" | smush --home "$HOME" login --server "$URL" --bootstrap
Login successful
```

`login` persists the server URL for every later command, so `--server` is needed
only this once:

```console
$ cat "$HOME/config/server-url"
http://127.0.0.1:9314
```

The admin token is stored at `$HOME/config/admin-token` (mode `0600`).
`--token-stdin` is the alternative form when you already have an admin token
(`smush login --server URL --token-stdin`). `--bootstrap` is refused unless the
server URL is loopback.

The browser console signs in with a **password**, not the token, and
`admin set-password` is offline maintenance (it takes the instance lock), so set
it with the server stopped:

```console
$ printf '%s\n' "$PASSWORD" | smush --home "$HOME" admin set-password --username admin
Password updated
$ smush --home "$HOME" serve --listen 127.0.0.1:9314 --no-open &
```

Against a running server the same command exits `7` with
`a smush server owns this data directory (http://127.0.0.1:9314); remedy: stop
the server or use the console (…)`. Generate throwaway passwords locally
(`head -c 18 /dev/urandom | base64 | tr -d '/+=' | cut -c1-20`); never commit
them.

## 3. Scaffold a project

`smush init` copies an embedded starter (EX-01) into a new directory. Nothing in
the new project is executed and existing files are never overwritten.

```console
$ smush init --list
a2ui              11 files  **assistant** hands the app a declarative A2UI message, and the app renders it.
backend-demo      12 files  A note list whose persistence lives server-side in the app's own store. The UI
counter           10 files  The `@smush/ui` counter from the SDK-02 snippet: no framework, no build-time
…
```

```console
$ smush init "$PROJ" --template counter --app-id com.example.counter
created /tmp/ac18/proj from template counter
  id:    com.example.counter
  name:  proj
  files: 10
    AGENTS.md
    README.md
    fixtures/preview.json
    package.json
    smush.toml
    src/main.ts
    tests/harness.ts
    tests/main.test.ts
    tsconfig.json
    vitest.config.ts
next: smush sdk install --project ./proj
next: smush deps install --project ./proj --locked
next: smush apps validate --project ./proj --json
next: smush build --project ./proj --json
next: smush preview start <app-id> --profile watch --json
```

Flags: `--template NAME`, `--app-id ID` (default `local.<directory>`),
`--name DISPLAY` (default: directory name), `--force` (copy into an existing
directory; still never overwrites), `--list`.

`init` rewrites `smush.toml`/`package.json` for the new project and replaces the
templates' `workspace:*` SDK dependencies with `file:./vendor/smush-sdk/…`
placeholders, so step 4 and step 5 are mandatory before building.

## 4. Install the SDK (source checkout only)

`smush sdk pack` builds the `@smush/*` packages from this checkout and writes a
versioned kit directory; `--output` is required.

```console
$ smush sdk pack --output "$HOME/kit"        # run inside the source checkout
packed SDK kit 0.1.0 (7 packages) into /tmp/ac18/kit
  @smush/protocol    0.1.0    protocol-0.1.0.tgz
  @smush/runtime     0.1.0    runtime-0.1.0.tgz
  @smush/ui          0.1.0    ui-0.1.0.tgz
  @smush/sdk         0.1.0    sdk-0.1.0.tgz
  @smush/react       0.1.0    react-0.1.0.tgz
  @smush/server      0.1.0    server-0.1.0.tgz
  @smush/testing     0.1.0    testing-0.1.0.tgz
```

Install the kit into the project; this copies the tarballs to
`vendor/smush-sdk/` and rewrites the placeholder dependency specifiers to the
exact kit files:

```console
$ smush sdk install --kit "$HOME/kit" --project "$PROJ"
installed SDK kit 0.1.0 into /tmp/ac18/proj/vendor/smush-sdk
  updated @smush/sdk=file:./vendor/smush-sdk/sdk-0.1.0.tgz
  updated @smush/ui=file:./vendor/smush-sdk/ui-0.1.0.tgz
  updated @smush/runtime=file:./vendor/smush-sdk/runtime-0.1.0.tgz
  updated @smush/testing=file:./vendor/smush-sdk/testing-0.1.0.tgz
```

`--kit` defaults to `$SMUSH_SDK_KIT`, then `$HOME/cache/sdk-kit/<version>`;
without any of them the command exits `5` with
`SDK kit not found; pass --kit DIR, set SMUSH_SDK_KIT, or place a kit in
/tmp/ac18/home/cache/sdk-kit/0.1.0`. Pass `--force` to allow replacing a newer
installed kit with an older one. Inspect the capability contract with
`smush sdk describe [--target watchos|ios|android|preview] [method] --json`;
`smush sdk describe storage.get --target watchos --json` is the filtered form
(the argument is a **method** id; `storage.local` is the *grant* name written in
`smush.toml`, and `smush sdk describe storage.local` returns `NOT_FOUND unknown
capability "storage.local"`). The full catalog is 53 methods in this build.

## 5. Install project dependencies

From the project directory:

```console
$ cd "$PROJ" && pnpm install --ignore-workspace
Packages: +5
…
Done in 26ms using pnpm v12.23.0
```

`--ignore-workspace` tells pnpm to ignore any workspace above the project (this
repo's globs are `packages/*`, `web`, `tooling`, `examples/*`, so a project placed
under one of them would be installed as a workspace package instead of on its
own); keep it so the same command works wherever the project
lives. This step creates `pnpm-lock.yaml`, and it must come **after** step 4: on a
scaffold that has not had its kit installed, `pnpm install` fails with
`Failed to resolve dependency: Could not install from
"…/vendor/smush-sdk/smush-runtime.tgz" as it does not exist`.
Only once a lockfile exists does the frozen, offline form work —
`smush deps install --locked` shells out to
`pnpm install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false --offline`:

```console
$ smush deps install --project . --locked
{ "Packages": [ "@smush/runtime", "@smush/sdk", "@smush/testing", "@smush/ui" ],
  "Rejected": null, "Command": [ "pnpm", "install", "--frozen-lockfile", … ] }
```

On a fresh scaffold without a lockfile it fails first (exit `1`):
`ERR_PNPM_NO_LOCKFILE … Headless installation requires a pnpm-lock.yaml file`.
Run `pnpm install --ignore-workspace` once, then use `--locked` for everything
after. The scaffold does **not** declare `vitest`/`typescript` as dev
dependencies, so `pnpm test` / `pnpm typecheck` inside a standalone scaffold
fail with `vitest: command not found` / `tsc: command not found`; those commands
work for `examples/*` inside this repo (`pnpm --filter … test`).

## 6. Validate and build

```console
$ smush apps validate --project . --json
{"data":{"appId":"com.example.counter","valid":true},"ok":true,"schema":"smush.cli/v1"}

$ smush build --project . --json | head -c 200
{"data":{"appId":"com.example.counter","bytes":233024,"inputs":[{"Path":"node_modules/…
```

`data.inputs[]` is every bundled file with its byte count and owning package;
`data.warnings[]` carries esbuild diagnostics (`file`, `line`, `column`, `text`,
`kind`). Fix every diagnostic before previewing. A standalone scaffold reports
one expected warning:

```
{"file":"tsconfig.json","line":2,"column":14,"kind":"warning",
 "text":"Cannot find base config file \"../../tsconfig.base.json\""}
```

because the starter's `tsconfig.json` extends this repo's base config; it does
not affect the bundle.

Without `--json`, `build` prints the same object as pretty-printed JSON (there is
no compact human form yet).

## 7. Deploy (upload a generation)

`smush deploy DIR` builds the project, uploads it as a new generation, and
registers the app if the server has never seen its id. With no `--device`/`--all`
it targets no device, which is exactly what a preview needs:

```console
$ smush deploy .
uploaded generation 1 (no device targeted; use --device or --all)
$ smush deploy . --json
{"data":{"deployments":[],"generation":2},"ok":true,"schema":"smush.cli/v1"}

$ smush apps list --json
{"data":{"items":[{"id":"01a23c02-a530-796f-91af-00f023d874c5","appId":"com.example.counter","name":"proj"}]},"ok":true,"schema":"smush.cli/v1"}
```

Every deploy bumps `generation`; `smush apps inspect com.example.counter --json`
shows `"latestGeneration":2`, `"slug":"counter"`, `"status":"active"`.
`smush deploy APP_ID --generation N --device ID` deploys an existing generation
to one device, and `smush deploy status APP_ID [--device ID] --json` lists
deployment history (`{"data":{"items":[],"nextCursor":null},…}` when nothing has
been deployed to a device).

## 8. Start a preview session

```console
$ SMUSH_REPO=/path/to/smush/checkout smush preview start com.example.counter --profile watch --json
{"data":{"id":"01a23c02-cd82-7c89-b041-213b48257784",
         "consoleUrl":"http://127.0.0.1:9314/#/preview/01a23c02-cd82-7c89-b041-213b48257784",
         "appId":"01a23c02-a530-796f-91af-00f023d874c5",
         "generation":2,"profile":"watch",
         "expiresAt":"2026-12-03T15:05:46Z"},
 "ok":true,"schema":"smush.cli/v1"}
```

Capture `data.id` (the session id) and `data.consoleUrl`. `APP_ID` accepts the
manifest id (`com.example.counter`) or the registry UUID. Flags:
`--profile watch|iphone|android` (default `watch`), `--generation N` (default
latest), `--headless`.

**The headless driver needs a source checkout.** When `--headless` is given, or
when you did not pass `--headless` at all and `$DISPLAY` is empty, the CLI starts
`node scripts/preview-driver.mjs` against `scripts/` in a Smush checkout, found
via `$SMUSH_REPO` or by walking up from the current directory. Outside a checkout
with no `DISPLAY` the call fails before creating anything:

```
{"error":{"code":"UNAVAILABLE","message":"Smush repository not found; set SMUSH_REPO to the repository path","retryable":true},"ok":false,"schema":"smush.cli/v1"}
```

So either export `SMUSH_REPO` (as above), run the command from inside this repo,
or pass `--headless=false` to create the session for a human to open in a browser
and skip the driver entirely. Without `node` on `PATH` the same path fails with
`node is required for headless preview; install Node and Playwright or use
--headless=false`. The driver's PID file is
`$HOME/cache/preview/<session>.pid`; `smush preview stop` terminates it.

Sessions expire (`data.expiresAt`, ~2 h here). Close one explicitly with:

```console
$ smush preview stop 01a23c02-cd82-7c89-b041-213b48257784
Preview closed
```

After that, `ui` commands on the id report `preview session not found` (exit `5`).

## 9. Inspect and drive the preview

Either branch is acceptable evidence; the CLI branch is what an agent should use
when no display is available.

**Browser.** Sign in to `data.consoleUrl` as `admin` with the password from step 2
(the console and the app render inside `iframe[title="App preview"]`), then take
a full-page screenshot. `scripts/e2e-preview.sh` (also `make e2e-preview`)
automates exactly this for `hello`, `counter` and `idea-inbox` across the three
profiles; the run behind this document reproduced the same five checks for one
session:

```
PASS console login (username admin)
PASS counter/watch: preview iframe loads
PASS counter/watch: counter starts at 0
PASS counter/watch: click Increment -> 1
PASS counter/watch: screenshot
e2e-preview.mjs: 5/5 checks passed
```

**CLI.** Snapshot the rendered tree semantically — `ref`, `role`, `label`
(`testId` and `bounds` come with `--json`):

```console
$ smush ui snapshot --session "$SID"
e1 vstack ""
e2 text "0"
e3 button "Increment"
$ smush ui snapshot --session "$SID" --json
{"data":{"elements":[{"bounds":{"h":80,"w":184,"x":0,"y":99},"label":"","ref":"e4",
"role":"vstack"},{"bounds":{"h":28,"w":184,"x":0,"y":99},"label":"0","ref":"e5",
"role":"text","testId":"count"}, …],"instanceId":"i1","revision":1}, …}
```

Refs restart at `e1` for a new session and keep advancing **per snapshot** (the
two calls above yielded `e1..e3`, then `e4..e6`), so always act on refs from the
**most recent** snapshot. Acting on an older ref is refused with
`take a new snapshot` (exit `6`).

```console
$ smush ui tap e6 --session "$SID"
{"nodeId":"n0.k:increment","tapped":true}
$ smush ui snapshot --session "$SID"
e7 vstack ""
e8 text "1"
e9 button "Increment"
```

`ui input REF TEXT` targets a text node (`role: textbox`); `ui input` on a button
is a clean refusal:

```console
$ smush ui input e7 'Water the plants' --session "$SID"
{"nodeId":"n0.k:root.k:answer-card.k:answer-body.k:answer-field","updated":true}
$ smush ui tap e8 --session "$SID"
{"nodeId":"n0.k:root.k:answer-card.k:answer-body.k:submit-button","tapped":true}
$ smush ui input e9 hello --session "$SID"       # counter has no text field
Node 'Button' does not accept input              # exit 2
```

(That exchange is from the `a2ui` starter, which renders a `TextField`. On that
starter the guest keeps reporting `props.value: ""` for the field after
`ui input`, and the snapshot reports the field's label rather than its value, so
treat `{"updated":true}` as delivery evidence and confirm the effect with
`ui inspect REF` on whatever the input is supposed to change, or with
`ui wait TEXT` for text the app really renders — `smush ui wait 'Submit'
--session "$SID"` → `{"found":true}`.)

The rest of the surface, with captured output:

```console
$ smush ui logs --session "$SID"
{"logs":[{"level":"info","message":"Guest ready (script)","seq":1,"ts":"2026-12-03T13:05:47.222Z"}]}
$ smush ui screenshot --session "$SID" --output ./preview.png
./preview.png
$ smush ui scroll e7 --session "$SID" --direction down
{"direction":"down","nodeId":"n0","scrolled":true}
$ smush ui inspect e6 --session "$SID"           # node detail for one ref
{"childCount":0,"id":"n0.k:increment","props":{"key":"increment","label":"Increment",
 "onPress":"h1","testId":"increment"},"type":"Button"}
$ smush runtime eval --session "$SID" --file ./probe.js   # ≤ 64 KiB of JS in the sandbox
2
```

There is **no** `--limit`, `--follow` or `--since` on `smush ui logs` (those
belong to `smush logs`, which reads device-side app logs and is empty until an
app has run on a paired device). `--output` is required for `ui screenshot`.
`ui wait TEXT` returns `{"found":true}`; if the text never appears it exits `8`
with `Timed out waiting for text='…'` after the server's default 3 s. A snapshot
+ one interaction + a screenshot is the minimum evidence that an interactive
change works.

One caveat on `--timeout-ms` (accepted by every `ui` command): passing it
explicitly to `ui wait` for text that is **not** on screen detaches the preview
page — the command exits `8` with `no preview page is attached — open …` and
every later command on that session repeats it, even though the driver process is
still running. Recover with `smush preview stop SESSION` + `smush preview start
APP_ID`. Omit `--timeout-ms` on `wait` and use the default.

## 10. Fix, redeploy, re-preview

Edit `src/**`, then `smush deploy . && smush preview start com.example.counter
--profile watch --json` — the new session renders the new generation. Pin an old
generation with `--generation N` to compare. `smush dev --project .` is the
one-command form of deploy + preview start, but it currently panics
(`smush dev` calls `deploy`'s run function without propagating a context, so
`build.Bundle` dereferences a nil `context.Context`; see
[Known gaps](#known-gaps-in-this-build)); use the two commands.

## 11. Device deploy (only when a device exists)

A fresh instance has none: `smush devices list --json` →
`{"data":{"items":null,"nextCursor":null},…}` and `smush deploy . --all` exits
`5` with `no active devices`. Pair one from the native host first (console
**Devices → Pair device**, or `smush pair PHRASE` with the enrollment phrase);
then:

```console
$ smush devices list --json
$ smush deploy com.example.counter --generation 3 --device DEVICE_ID --json
$ smush deploy status com.example.counter --device DEVICE_ID --json
$ smush logs --app com.example.counter --device DEVICE_ID --json
```

Never broadcast with `--all` without an explicit instruction, and never treat a
preview (simulator) result as hardware evidence.

## 12. Install the bundled agent skill

The workflow above is also shipped as a skill so an agent picks it up inside a
project directory (`skills/smush-app-development` in this repo, embedded in the
CLI and versioned with it):

```console
$ smush skills list --json
{"data":{"agents":["claude-code","codex","generic"],"scopes":["project","user"],
 "skills":[{"name":"smush-app-development","version":"0.1.0-dev","files":[
 {"path":"SKILL.md", …}]}]},"ok":true,"schema":"smush.cli/v1"}

$ smush skills install --agent codex --scope project --project "$PROJ"
installed smush-app-development 0.1.0-dev in /tmp/ac18/proj/.agents/skills/smush-app-development
  create     SKILL.md
  create     references/sdk.md
  create     references/troubleshooting.md
```

`--agent` (required: `claude-code` | `codex` | `generic`) chooses the directory
(`.claude/skills` vs `.agents/skills`; `--scope user` puts the same directory under
`--user-home`, default `$HOME`), `--dry-run` prints the plan, `--force` replaces
skill files you edited, and `smush skills uninstall` removes what we own and did
not change:

```console
$ smush skills uninstall --agent claude-code --scope project
smush-app-development: removed 3 file(s) from /tmp/ac18c/proj/.claude/skills/smush-app-development
```

`.smush-skill.json` is the ownership marker — files we do not own are
never overwritten, and shell profiles are never touched.

## 13. Other commands worth knowing

```console
$ smush doctor --json
{"data":[{"id":"version","title":"Version","status":"warn","detail":"smush 0.1.0-dev commit unknown; go1.27.4-X:nodwarf5 linux/amd64",
   "remedy":"Unstamped build: `make build` passes -X …Commit; fine for hacking, not for a deployed instance."},
  {"id":"config","title":"Server configuration","status":"ok","detail":"Configuration loaded.","remedy":""},
  {"id":"data-dir","title":"Data directory","status":"ok","detail":"/tmp/ac18/home/data; mode 0700; 4.7 GiB free","remedy":""},
  {"id":"db","title":"Database","status":"ok","detail":"/tmp/ac18/home/data/smush.db (4096 bytes); PRAGMA integrity_check ok; schema 004_idempotency (4 migration(s) applied)","remedy":""}, …],
 "ok":true,"schema":"smush.cli/v1"}
$ smush dashboard
http://127.0.0.1:9314
$ smush apps create APP_ID NAME              # explicit registration; deploy does it for you
$ smush init --list --json                         # template names, file counts, descriptions
$ smush sdk describe storage.get --target watchos --json
```

`doctor` is the first thing to run when something looks environment-related; each
check carries a `remedy`. `smush debug start|stop` covers device debug sessions and
needs a paired device, so it is outside this walkthrough.

## Exit codes

| Code | Meaning (CLI-01) | Observed in this flow as |
|---|---|---|
| 0 | success | — |
| 1 | internal error | `deps install --locked` before a lockfile exists (`ERR_PNPM_NO_LOCKFILE`) |
| 2 | usage / invalid argument | `ui input` on a button, `ui logs --limit`, `login --server 'ht tp://x'` |
| 3 | unauthenticated | `apps list` with a rejected admin token (`authentication required`) |
| 4 | forbidden / denied | `login --bootstrap` against a non-loopback URL (`bootstrap requires a local server`) |
| 5 | not found | `deploy . --all` with no active devices, `sdk install` with no kit, a closed session |
| 6 | conflict / stale revision | stale `ui` ref → `take a new snapshot` |
| 7 | unavailable / offline | `preview start` without a discoverable checkout, `admin set-password` against a running server |
| 8 | timeout | `ui wait` for text that never appears |

## Known gaps in this build

Verified against `bb0fd3a`; none of them block steps 1–13, and this document
describes the working command in every case.

- `smush dev --project .` panics (`nil` context into
  `internal/build.bundle`, from `internal/cli/cmd_parity.go`); use
  `deploy` + `preview start`.
- The `next:` hints `smush init` prints assume a kit is already cached: the
  literal `smush sdk install --project ./proj` needs `--kit`, `$SMUSH_SDK_KIT` or
  `$HOME/cache/sdk-kit/<version>`, and `smush deps install --project ./proj
  --locked` needs the lockfile from step 5.
- A standalone scaffold cannot run its own `pnpm test` / `pnpm typecheck`:
  `vitest`/`typescript` are only provided by this repo's workspace, and
  `tsconfig.json` extends `../../tsconfig.base.json`.
- `smush deps install --locked` fails on a scaffold until
  `pnpm install --ignore-workspace` has created `pnpm-lock.yaml`.
- `smush devices capabilities ID --json` → `UNAVAILABLE`, message
  `server does not expose /devices/{id}/capabilities yet`.
- `smush logs` prints nothing until an app has run on a paired device, and it has
  no `--limit` (only `--app`, `--device`, `--level`, `--since`, `--follow`).
- `smush ui wait TEXT --timeout-ms N` (N greater than the server's default 3 s)
  for text that is not on screen detaches the preview page: the session then
  answers `no preview page is attached` to everything until you
  `smush preview stop` and start a new session. Without `--timeout-ms` the same
  wait is harmless (`Timed out waiting for text='…'`, exit `8`, session alive).
- Each example project's own `README.md` documents `pnpm --filter …` and the
  template's default `dev.smush.example.*` id; both are in-repo forms. `smush
  init` rewrites the id, and `--ignore-workspace` replaces the filter form.
- The `counter` scaffold's `fixtures/preview.json` is a test fixture, not
  preview state; the preview always starts from the app's own empty storage.

## Cleanup

Kill the server by the PID you started (`kill "$SRV_PID"`, then wait for exit so
the data-directory lock is released) and remove the throwaway `--home`. Close
any browser session you opened. Nothing in this flow writes outside `--home`,
the project directory, and the pnpm store.
