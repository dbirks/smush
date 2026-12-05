# Agent workflow: nothing → running preview (AC-18)

The command sequence an AI coding agent follows to go from a fresh checkout to a
deployed app it can inspect, interact with, fix and redeploy. Every command and
flag below exists in the current CLI (`smush <cmd> --help`), and every expected
output was captured from a real run of this flow (Linux, Node 26.13.1,
pnpm 12.23.0, pin now 12.26.0). **AC-18 gate:** `scripts/test-agent-workflow.sh` extracts every
line starting with `$ ` from the `console` blocks below and runs it literally,
in order, in a throwaway home and project directory — so the blocks are an
executable script, not an illustration (ids, ports, sizes and times differ per
run — captured prose below assumes the documented default `PORT=9314`).
Admin/bootstrap tokens are shown as `smush_[redacted]`; never paste a real token
into a file, log or report.

Read this top to bottom the first time; afterwards the one-line summary is:

`serve` → `admin set-password` + restart → `login --bootstrap` → `init` →
`sdk pack`/`sdk install` → `pnpm install --ignore-workspace` →
`apps validate`/`build` → `deploy` ×2 → `preview start` →
`ui snapshot|tap|logs|screenshot|scroll|inspect|wait` → edit → `deploy` →
`preview start` again → `skills install` → `skills uninstall` + `kill`.
`scripts/test-agent-workflow.sh` is exactly this line, executed.

## 0. Prerequisites

| Need | Why | Check |
|---|---|---|
| Go 1.27, pure Go (no cgo) | build the CLI and the server | `go version` |
| A source checkout of this repo | `sdk pack` builds `@smush/*` from it; `preview start` (headless) runs `scripts/preview-driver.mjs` from it | `ls scripts/preview-driver.mjs` |
| Node + pnpm on `PATH` | project install, SDK kit tarballs, headless preview driver | `node --version && pnpm --version` |
| A free loopback port pair `P`/`P+1` | `serve` derives the preview origin as admin port + 1 when you pass `--listen` | `ss -ltn` |

Build the CLI once; every step below runs that binary through `PATH`, so write
plain `smush`, not a path. The console and preview assets that `go:embed` packs
are staged, not committed, so a fresh checkout stages them first (`make build`
does `make web` + a commit-stamped build in one go; the version stays
`0.1.0-dev` either way, and a plain `go build` leaves the commit unstamped, which
`smush doctor` reports as a `warn` on the `version` check). The first two lines
also set up what the whole walkthrough uses.

```console
$ REPO=$(pwd)
$ export PATH="$REPO/bin:$PATH"
$ pnpm install --frozen-lockfile
Scope: all 21 workspace projects
? Lockfile passes supply-chain policies (255/255 entries in 6.2s)
Lockfile is up to date, resolution step is skipped
Done in 6.3s using pnpm v12.23.0
$ make web
pnpm --filter @smush/web build
… (vite build log, elided: the printed script lines of the sub-builds start
  with `$ `, which would be re-extracted as workflow commands) …
staged web/dist -> internal/web/dist
staged packages/preview/dist -> internal/web/preview
$ go build -o bin/smush ./cmd/smush
$ ./bin/smush version
0.1.0-dev
```

Conventions: `$REPO` is the source checkout (set above; `sdk pack` and the headless
preview driver need it). Everything else hangs off one throwaway root `T`, and
`SMUSH_TEST_HOME` is the throwaway instance directory every `--home` below
points at, and it is exported as `SMUSH_HOME` too, so the later server commands
need no flag at all. Never point `--home` at your real `$HOME`: the instance
writes `config/`, `data/` and `cache/` there.

```console
$ export T=${SMUSH_AC18_T:-/tmp/ac18} SMUSH_AC18_T= SMUSH_HOME="$T/home" SMUSH_SERVER=
$ export SMUSH_TEST_HOME="$T/home" SMUSH_HOME="$T/home" PROJ="$T/proj" ART="$T/art" DEPLOY="$T/deploy" SMUSH_REPO="$REPO"
$ export PORT=${SMUSH_AC18_PORT:-9314} TOKEN_FILE="$T/token" PASSWORD_FILE="$T/password"
$ export URL=http://127.0.0.1:$PORT SID= SID_FILE="$T/sid.json" PING_FILE="$T/ping.json" SERVE1="$T/serve1.log"
$ mkdir -p "$ART" "$DEPLOY"
$ printf '%s\n' "$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | cut -c1-20)" >"$PASSWORD_FILE"
$ export PASSWORD=$(cat "$PASSWORD_FILE")
```

`SID` is the current preview session id: step 8/10's `preview start` writes the
JSON to `$SID_FILE` (`tee`) and the next line extracts `data.id` into `$SID`, so
run that second line whenever you start a session. Pass `--json` whenever you
are parsing output programmatically; it
always yields the `smush.cli/v1` envelope
`{"ok":true,"schema":"smush.cli/v1","data":{…}}` on success or
`{"ok":false,"schema":"smush.cli/v1","error":{"code","message","retryable"}}`
on failure, and the process exit code is the CLI-01 class (see
[Exit codes](#exit-codes)).

## 1. Start the server (in the background)

Run `serve` in the background from this shell so you own its PID (step 2 stops
this process again), keep its output in a log, and wait for the
`server listening` line — that line is the readiness signal, not the banner:

```console
$ smush --home "$SMUSH_TEST_HOME" serve --listen "127.0.0.1:$PORT" --no-open >"$SERVE1" 2>&1 & SRV_PID=$!
$ timeout 90 bash -c 'until grep -q "server listening" "$1"; do sleep 0.5; done' _ "$SERVE1"
$ echo "listening (pid $SRV_PID)"
listening (pid 3770941)
```

```
Dashboard: http://127.0.0.1:9314
```

On the **first** run against an empty data directory the server prints a one-time
bootstrap token to **stderr** (loopback listen or an attached TTY only), so it is
in that log:

```
First run: redeem this one-time token within 15 minutes:
  smush login --bootstrap   (paste token)
Token: smush_[redacted]
```

Keep a copy in a `0600` file (never in the command line) — step 2 pipes it to
`login` after the restart:

```console
$ sed -n 's/^Token: //p' "$SERVE1" | head -n 1 >"$TOKEN_FILE" && chmod 600 "$TOKEN_FILE"
```

Notes:

- `--no-open` suppresses the browser launch; without it `serve` opens a browser
  only when the environment actually has one (on Linux that requires
  `DISPLAY`/`WAYLAND_DISPLAY`, and `xdg-open`/`open` must exist). On a headless
  box it therefore neither launches nor warns — the log is the same banner plus
  `server listening` either way. A launch that is attempted and fails is
  reported and is not fatal.
- `--home DIR` (global) and `serve --data-dir DIR` both relocate config, data and
  cache; `--data-dir` wins. Layout is `DIR/config`, `DIR/data`, `DIR/cache`.
- The server holds `DIR/data/smush.lock`. A second `serve` on the same
  directory fails with `another smush server is using this data directory`.
- Log lines are JSON on stderr (`{"level":"INFO","msg":"server listening",
  "listen":"127.0.0.1:9314","previewListen":"127.0.0.1:9315","tls":false,
  "serverId":"01a23c02-…"}`), which is why the readiness probe above greps for
  `server listening`.
- Graceful shutdown drains in-flight long-polls (the drain bound is 30 s), so
  `kill <pid>` can take up to 30 s to finish if a preview driver is connected.
  Wait for the process to exit before reusing the data directory.
- Plain HTTP is allowed on loopback only. `--dev-insecure-http` is needed for
  non-loopback HTTP and prints a warning; `--tls-cert`/`--tls-key` enable TLS.

## 2. Set the admin password, restart, and log the CLI in (once)

The browser console signs in with a **password**, not the token, and
`admin set-password` is offline maintenance (it takes the instance lock), so set
it with the server stopped:

```console
$ kill "$SRV_PID"; wait "$SRV_PID"
$ printf '%s\n' "$PASSWORD" | smush --home "$SMUSH_TEST_HOME" --server "$URL" admin set-password --username admin
Password updated
$ smush --home "$SMUSH_TEST_HOME" serve --listen "127.0.0.1:$PORT" --no-open >"$T/serve2.log" 2>&1 & SRV_PID=$!
$ timeout 90 bash -c 'until grep -q "server listening" "$1"; do sleep 0.5; done' _ "$T/serve2.log"
```

Then redeem the bootstrap token from step 1 on stdin (it is never an argument, so
it stays out of `ps`) — the restart does not invalidate it:

```console
$ printf '%s\n' "$(cat "$TOKEN_FILE")" | smush --home "$SMUSH_TEST_HOME" login --server "$URL" --bootstrap
Login successful
```

`login` persists the server URL for every later command, so `--server` is needed
only this once:

```console
$ cat "$SMUSH_TEST_HOME/config/server-url"
http://127.0.0.1:9314
```

The admin token is stored at `$SMUSH_TEST_HOME/config/admin-token` (mode `0600`).
`--token-stdin` is the alternative form when you already have an admin token
(`smush login --server URL --token-stdin`). `--bootstrap` is refused unless the
server URL is loopback.

Against a running server `admin set-password` exits `7` with
`a smush server owns this data directory (http://127.0.0.1:9314); remedy: stop
the server or use the console (…)`. Generate throwaway passwords locally
(`head -c 18 /dev/urandom | base64 | tr -d '/+=' | cut -c1-20`, as the setup block
in step 0 does); never commit them.

## 3. Scaffold a project

`smush init` copies an embedded starter (EX-01) into a new directory. Nothing in
the new project is executed and existing files are never overwritten.

```console
$ smush init --list
a2ui              11 files  **assistant** hands the app a declarative A2UI message, and the app renders it.
backend-demo      12 files  A note list whose persistence lives server-side in the app's own store. The UI
counter           11 files  The `@smush/ui` counter from the SDK-02 snippet: no framework, no build-time
counter-react     11 files  react-reconciler renderer). Same `testId`s (`count`, `increment`), same
hello             10 files  Shows a static greeting plus the platform reported by `device.info`, and writes
homelab           11 files  Lists the connection **aliases** this app may use, and polls
idea-inbox        12 files  The §9.1 flow finished into a real app: capture an idea by voice, store it on the
launcher          10 files  A grid of big buttons, one per app the device reports, each opening that app
research          10 files  Type a topic, tap **Research**, and the app submits a durable job
```

```console
$ smush init "$PROJ" --template counter --app-id com.example.counter
created /tmp/ac18/proj from template counter
  id:    com.example.counter
  name:  proj
  files: 11
    AGENTS.md
    README.md
    fixtures/preview.json
    package.json
    …
next: smush sdk install --project /tmp/ac18/proj
next: smush deps install --project /tmp/ac18/proj --locked
next: smush apps validate --project /tmp/ac18/proj --json
next: smush build --project /tmp/ac18/proj --json
next: smush preview start <app-id> --profile watch --json
```

Flags: `--template NAME`, `--app-id ID` (default `local.<directory>`),
`--name DISPLAY` (default: directory name), `--force` (copy into an existing
directory; still never overwrites), `--list`.

`init` rewrites `smush.toml`/`package.json` for the new project and replaces the
templates' `workspace:*` SDK dependencies with `file:./vendor/smush-sdk/…`
placeholders, so step 4 and step 5 are mandatory before building. The `…` above
elides file names only: `init` prints exactly the five `next:` lines shown, and
the first one carries no `--kit`, so it only works once `$SMUSH_SDK_KIT` or
`<home>/cache/sdk-kit/<version>` names a kit (see
[Known gaps](#known-gaps-in-this-build)).

## 4. Install the SDK (source checkout only)

`smush sdk pack` builds the `@smush/*` packages from this checkout and writes a
versioned kit directory; `--output` is required.

```console
$ cd "$REPO" && smush sdk pack --output "$T/kit"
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
$ smush sdk install --kit "$T/kit" --project "$PROJ"
installed SDK kit 0.1.0 into /tmp/ac18/proj/vendor/smush-sdk
  updated @smush/sdk=file:./vendor/smush-sdk/sdk-0.1.0.tgz
  updated @smush/ui=file:./vendor/smush-sdk/ui-0.1.0.tgz
  updated @smush/runtime=file:./vendor/smush-sdk/runtime-0.1.0.tgz
  updated @smush/testing=file:./vendor/smush-sdk/testing-0.1.0.tgz
```

`--kit` defaults to `$SMUSH_SDK_KIT`, then `<home>/cache/sdk-kit/<version>`;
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
[WARN] The store at <home>/.local/share/pnpm/store/v11 is not used because packages cannot be hard linked from it into this project. Using the store at /tmp/.pnpm-store/v11 instead. Set storeDir to choose the store.
Packages are hard linked from the content-addressable store to the virtual store.
  Content-addressable store is at: /tmp/.pnpm-store/v11
  Virtual store is at:             node_modules/.pnpm
Packages: +40
++++++++++++++++++++++++++++++++++++++++
Progress: resolved 40, reused 40, downloaded 0, added 40, done

…
+ @smush/testing 0.1.0
+ vitest 5.1.2

Done in 495ms using pnpm v12.23.0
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
`pnpm install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false --offline`
(and, unlike a bare `pnpm install`, with the store the project's own install recorded —
see below):

```
$ smush deps install --project . --locked
{ "Packages": [ "@smush/runtime", "@smush/sdk", "@smush/testing", "@smush/ui",
    "vitest" ],
  "Rejected": null, "Command": [ "pnpm", "install", "--frozen-lockfile", … ] }
```

`Packages` lists the kit packages **plus every dependency the lockfile pins**, so
on a scaffold it also names `vitest` (which `smush init` injects — see below).

On a fresh scaffold without a lockfile it fails first (exit `1`):
`ERR_PNPM_NO_LOCKFILE … Headless installation requires a pnpm-lock.yaml file`.
Run `pnpm install --ignore-workspace` once, then use `--locked` for everything
after — but pin one store for both invocations when the project sits on a
different filesystem than pnpm's default store (`--config.store-dir=DIR`), and
tell the server about it with `SMUSH_BUILD_STORE_DIR=DIR` in the environment of
`smush serve` / `smush build`: the frozen-install check uses only a host-chosen
store (that variable, else `pnpm store path` from the server's own environment)
and never the store a project's `node_modules/.modules.yaml` names (M2-002).
pnpm silently picks a store per filesystem, and with a mismatch the frozen
install fails with `ERR_PNPM_NO_OFFLINE_TARBALL`. This walkthrough does not
use `--locked`. `smush init` injects the workspace's exact `vitest` into any
starter whose test script runs vitest, and the exact `typescript` and
`@types/node` into any starter whose scripts run `tsc`. A standalone scaffold
can therefore run both `pnpm test` and `pnpm typecheck`; inside this repo the
workspace provides both, so `pnpm --filter … test|typecheck` works for
`examples/*`.

## 6. Validate and build

```console
$ smush apps validate --project . --json
{"data":{"appId":"com.example.counter","valid":true},"ok":true,"schema":"smush.cli/v1"}
$ smush build --project . --json >"$ART/build.json" && head -n 1 "$ART/build.json" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const x=JSON.parse(s).data;console.log(JSON.stringify({appId:x.appId,bytes:x.bytes,warnings:x.warnings}))})'
{"appId":"com.example.counter","bytes":236460,"warnings":[]}
```

`data.inputs[]` (in the file above, not in that summary) is every bundled file
with its byte count and owning package;
`data.warnings[]` carries esbuild diagnostics (`file`, `line`, `column`, `text`,
`kind`). Fix every diagnostic before previewing. A fresh scaffold builds with
`"warnings":[]`; its `tsconfig.json` is standalone (no `extends` outside the
project). `build` also accepts `--minify`, `--target watchos|ios|android|preview`
(size budget, default `preview`) and `--output` (default
`<project>/.smush/build/bundle.js`).

Without `--json`, `build` prints the same object as pretty-printed JSON (there is
no compact human form yet).

## 7. Deploy (upload a generation)

`smush deploy DIR` builds the project, uploads it as a new generation, and
registers the app if the server has never seen its id. With no `--device`/`--all`
it targets no device, which is exactly what a preview needs:

```console
$ smush deploy .
uploaded generation 1 (bundle 107841 bytes, 5% of the watchos limit; no device targeted; use --device or --all)
$ smush deploy . --json | tee "$DEPLOY/7.json"
{"data":{"deployments":[],"generation":2,"size":{"target":"watchos","bytes":107841,"limitBytes":2097152,"percentOfLimit":5,"minified":true,"inputBytes":353069,"packages":[{"package":"@smush/protocol","bytes":280381,"files":8},{"package":"@smush/sdk","bytes":32202,"files":24},{"package":"@smush/runtime","bytes":24546,"files":8},{"package":"@smush/ui","bytes":14936,"files":6},{"package":"(project)","bytes":1004,"files":1}]}},"ok":true,"schema":"smush.cli/v1"}
$ smush apps list --json
{"data":{"items":[{"id":"01a23cbc-cdbf-7da6-8910-d3214f1553e7","appId":"com.example.counter","name":"proj"}]},"ok":true,"schema":"smush.cli/v1"}
$ smush apps inspect com.example.counter --json >"$PING_FILE" && head -n 1 "$PING_FILE"
{"data":{"appId":"com.example.counter","createdAt":"2026-12-03T16:28:56.127894943Z","id":"01a23cbc-cdbf-7da6-8910-d3214f1553e7","isLauncher":false,"latestGeneration":2,"name":"proj","slug":"counter","status":"active","updatedAt":"2026-12-03T16:28:56.127894943Z"},"ok":true,"schema":"smush.cli/v1"}
```

Every deploy bumps `generation`, and the app record carries the newest one
(`"latestGeneration":2`, `"slug":"counter"`, `"status":"active"`).
`smush deploy APP_ID --generation N --device ID` deploys an existing generation
to one device, and `smush deploy status APP_ID [--device ID] --json` lists
deployment history (`{"data":{"items":[],"nextCursor":null},…}` when nothing has
been deployed to a device).

A deployment that lowers the app's storage schema version needs your explicit
approval (G-02): without `--approve-migration` the command exits 6, says which
schema versions are involved, and deploys nothing. Take a backup of the server
data first, then re-run the same command with `--approve-migration`.

## 8. Start a preview session

```console
$ smush preview start com.example.counter --profile watch --headless --json | tee "$SID_FILE"
{"data":{"id":"01a23cbc-d4cb-7a35-a733-ec4279bcddf7","consoleUrl":"http://127.0.0.1:9314/#/preview/01a23cbc-d4cb-7a35-a733-ec4279bcddf7","appId":"01a23cbc-cdbf-7da6-8910-d3214f1553e7","generation":2,"profile":"watch","expiresAt":"2026-12-03T18:28:57.931669323Z"},"ok":true,"schema":"smush.cli/v1"}
$ export SID=$(node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>process.stdout.write(JSON.parse(s).data.id))' <"$SID_FILE")
```

Capture `data.id` (the session id) and `data.consoleUrl`; every `ui` command
below uses `--session "$SID"`. `APP_ID` accepts the
manifest id (`com.example.counter`) or the registry UUID. Flags:
`--profile watch|iphone|android` (default `watch`), `--generation N` (default
latest), `--headless`.

**The headless driver needs a source checkout.** `--headless` starts it
explicitly; without the flag the CLI still starts it when `$DISPLAY` is empty, so
an automation should pass `--headless` (or unset `DISPLAY`) to get the same
behaviour on a desktop. It runs `node scripts/preview-driver.mjs` against
`scripts/` in a Smush checkout, found via `$SMUSH_REPO` (exported in step 0) or
by walking up from the current directory. Playwright resolves its browser
install from `$PLAYWRIGHT_BROWSERS_PATH` (default `~/.cache/ms-playwright`), so
under a throwaway `HOME` point that variable at the real browser directory. If
`pnpm exec playwright install chromium` has never run for this checkout, the
driver fails with a `browserType.launch` message. Outside a checkout
with no `DISPLAY` the call fails before creating anything:

```
{"error":{"code":"UNAVAILABLE","message":"Smush repository not found; set SMUSH_REPO to the repository path","retryable":true},"ok":false,"schema":"smush.cli/v1"}
```

So either export `SMUSH_REPO` (as step 0 does), run the command from inside this
repo, or pass `--headless=false` to create the session for a human to open in a
browser and skip the driver entirely. Without `node` on `PATH` the same path fails with
`node is required for headless preview; install Node and Playwright or use
--headless=false`. The driver's PID file is
`$SMUSH_TEST_HOME/cache/preview/<session>.pid`; `smush preview stop` terminates it.

The driver attaches a page asynchronously, and a relay command issued before the
guest has booted fails with `no preview page is attached`. `ui logs` does not
advance the snapshot refs, so poll it (bounded) instead of practising with a
snapshot:

```console
$ timeout 90 bash -c 'until smush ui logs --session "$1" | grep -q "\"message\""; do sleep 1; done' _ "$SID"
```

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
(`testId` and `bounds` come with `--json`). Every line below is the real output
of the run the AC-18 script performs:

```console
$ smush ui snapshot --session "$SID"
e1 screen "Counter"
e2 vstack ""
e3 text "0"
e4 button "Increment"
$ smush ui snapshot --session "$SID" --json
{"data":{"elements":[{"bounds":{"h":208,"w":184,"x":0,"y":50},"label":"Counter","ref":"e5","role":"screen"},{"bounds":{"h":91,"w":164,"x":10,"y":91},"label":"","ref":"e6","role":"vstack"},{"bounds":{"h":35,"w":16,"x":84,"y":91},"label":"0","ref":"e7","role":"text","testId":"count"},{"bounds":{"h":44,"w":164,"x":10,"y":138},"label":"Increment","ref":"e8","role":"button","testId":"increment"}],"instanceId":"i1","revision":1},"ok":true,"schema":"smush.cli/v1"}
$ smush ui tap e8 --session "$SID"
{"nodeId":"n0.0.k:increment","tapped":true}
$ smush ui snapshot --session "$SID"
e9 screen "Counter"
e10 vstack ""
e11 text "1"
e12 button "Increment"
```

Refs restart at `e1` for a new session and keep advancing **per snapshot** (the
counter renders four nodes, so the three calls above yielded `e1..e4`, then
`e5..e8`, then `e9..e12`), and the element `role`/`label` of the newest snapshot
is what `tap`/`input`/`scroll`/`inspect` act on — acting on an older ref is
refused with `take a new snapshot` (exit `6`), and tapping a node without a press
handler is refused with `Node 'VStack' has no press handler` (exit `7`).

```console
$ smush ui logs --session "$SID" | tee "$ART/logs.json"
{"logs":[{"level":"info","message":"Guest ready (script)","seq":1,"ts":"2026-12-03T16:28:59.062Z"}]}
$ smush ui screenshot --session "$SID" --output "$ART/preview.png"
/tmp/ac18/art/preview.png
$ smush ui scroll e9 --session "$SID" --direction down
{"direction":"down","nodeId":"n0","scrolled":true}
$ smush ui inspect e12 --session "$SID"
{"childCount":0,"id":"n0.0.k:increment","props":{"key":"increment","label":"Increment","onPress":"h1","testId":"increment"},"type":"Button"}
$ smush ui wait Increment --session "$SID"
{"found":true}
```

`ui screenshot` prints the path it wrote; `--output` is required. There is no
`--limit`, `--follow` or `--since` on `smush ui logs` (`smush logs` has
`--since` and `--follow`, but **also** has no `--limit`; it reads device-side app
logs and is empty until an app has run on a paired device). `ui wait TEXT`
returns `{"found":true}`; if the text never appears it exits `8` with
`Timed out waiting for text='…'` after the default 3 s applied in the preview
guest. A snapshot + one interaction + a screenshot is the minimum evidence
that an interactive change works.

`ui input REF TEXT` targets a text node (`role: textbox`); `ui input` on a button
is a clean refusal. The tap/input exchange below is from the `a2ui` starter,
which renders a `TextField`; the last command is back on the counter, which has
no text field, so `ui input` on its button (the button's ref in the newest
snapshot, `e12`) answers with exit `2`:

```
$ smush ui input e7 'Water the plants' --session "$SID"
{"nodeId":"n0.k:root.k:answer-card.k:answer-body.k:answer-field","updated":true}
$ smush ui tap e8 --session "$SID"
{"nodeId":"n0.k:root.k:answer-card.k:answer-body.k:submit-button","tapped":true}
$ smush ui input e12 hello --session "$SID"      # the counter's button takes no input
Node 'Button' does not accept input              # exit 2
```

Keep the two refusals apart: an accepted-but-wrong **node** is exit `2` with
`Node '<type>' does not accept input`, while any ref invalidated by an earlier
mutation is exit `6` with `take a new snapshot` — even one that names a node
still on screen (a `tap`/`input` that re-renders invalidates the refs of the
snapshot it came from, so run at most one mutation per snapshot).

On that `a2ui` starter the guest keeps reporting `props.value: ""` for the field
after `ui input`, and the snapshot reports the field's label rather than its
value, so treat `{"updated":true}` as delivery evidence and confirm the effect
with `ui inspect REF` on whatever the input is supposed to change, or with
`ui wait TEXT` for text the app really renders.

`smush runtime eval --session "$SID" --file ./probe.js` evaluates up to 64 KiB of
JS in the app sandbox and prints the returned value; `ui scroll` and
`ui inspect` take a ref from the newest snapshot, like `tap`.

Sessions expire (`data.expiresAt`, ~2 h here); close this one when the evidence
is collected (step 10 starts a new one, and step 14 closes it again):

```console
$ smush preview stop "$SID"
Preview closed
```

After that, `ui` commands on the id report `preview session not found` (exit `5`).

One caveat on `--timeout-ms` (accepted by every `ui` command): passing it
explicitly to `ui wait` for text that is **not** on screen detaches the preview
page — the command exits `8` with `no preview page is attached — open …` and
every later command on that session repeats it, even though the driver process is
still running. Recover with `smush preview stop SESSION` + `smush preview start
APP_ID`. Omit `--timeout-ms` on `wait` and use the default.

## 10. Fix, redeploy, re-preview

The counter's `Screen` title is `Counter`; change it, redeploy (a new
generation), and start a fresh session — the new session renders the new
generation. Pin an old generation with `--generation N` to compare. The edit
below is deliberately visible to `ui snapshot`, whose first line then reads
`e1 screen "Counter v2"`; the starter's own `pnpm test` asserts the old title in
**two** files, so update `tests/main.test.ts` (`restores the persisted count and
renders it`) **and** `tests/contract.test.ts` (`commits the same shell: title, a
zero count and an increment button`, thrown from the shared
`@smush/testing/dist/contracts/counter.js`) with the fix or the suite breaks.

```console
$ sed -i "s/title: 'Counter'/title: 'Counter v2'/" src/main.ts && grep -n "title: 'Counter v2'" src/main.ts
20:    root.render(node('Screen', { title: 'Counter v2' }, [
$ smush deploy .
uploaded generation 3 (bundle 107844 bytes, 5% of the watchos limit; no device targeted; use --device or --all)
$ smush preview start com.example.counter --profile watch --headless --json | tee "$SID_FILE"
{"data":{"id":"01a23cbc-e7e6-739a-9728-8ffae3ef52d0","consoleUrl":"http://127.0.0.1:9314/#/preview/01a23cbc-e7e6-739a-9728-8ffae3ef52d0","appId":"01a23cbc-cdbf-7da6-8910-d3214f1553e7","generation":3,"profile":"watch","expiresAt":"2026-12-03T18:29:02.822236746Z"},"ok":true,"schema":"smush.cli/v1"}
$ export SID=$(node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>process.stdout.write(JSON.parse(s).data.id))' <"$SID_FILE")
$ timeout 90 bash -c 'until smush ui logs --session "$1" | grep -q "\"message\""; do sleep 1; done' _ "$SID"
$ smush ui snapshot --session "$SID"
e1 screen "Counter v2"
e2 vstack ""
e3 text "0"
e4 button "Increment"
$ smush ui tap e4 --session "$SID"
{"nodeId":"n0.0.k:increment","tapped":true}
$ smush ui snapshot --session "$SID"
e5 screen "Counter v2"
e6 vstack ""
e7 text "1"
e8 button "Increment"
$ smush apps inspect com.example.counter --json >"$PING_FILE" && head -n 1 "$PING_FILE"
{"data":{"appId":"com.example.counter","createdAt":"2026-12-03T16:28:56.127894943Z","id":"01a23cbc-cdbf-7da6-8910-d3214f1553e7","isLauncher":false,"latestGeneration":3,"name":"proj","slug":"counter","status":"active","updatedAt":"2026-12-03T16:28:56.127894943Z"},"ok":true,"schema":"smush.cli/v1"}
$ smush preview stop "$SID"
Preview closed
```

Preview storage is per session (the preview host keeps an in-memory store), so a
new session starts the counter at `0` again; the tapped state above is the
evidence that the **new** generation responds. `smush dev --project .` is the
one-command form of deploy + preview start. Like every server command it uses
the `SMUSH_HOME` exported in step 0; without it, it reads the default home and
fails the upload with `dial tcp 127.0.0.1:8080: connect: connection refused`
(exit 7). It prints the deploy and preview results as one JSON object and does
not watch for changes, so re-run it, or the two commands, after every edit (see
[Known gaps](#known-gaps-in-this-build); verified against a real server in
`docs/research/smush-dev-real-2026-12-04.md`).

## 11. Device deploy (only when a device exists)

A fresh instance has none: `smush devices list --json` →
`{"data":{"items":null,"nextCursor":null},…}` and `smush deploy . --all` exits
`5` with `no active devices`. Pair one from the native host first (console
**Devices → Pair device**, or `smush pair PHRASE` with the enrollment phrase);
then:

```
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
{"data":{"agents":["claude-code","codex","generic"],"scopes":["project","user"],"skills":[{"name":"smush-app-development","description":"Build, preview, test and deploy Smush apps with the smush CLI. Use when working in a Smush project (a directory with smush.toml), scaffolding a new Smush app, fixing build or preview errors, or when asked to verify an app on a device.","version":"0.1.0-dev","files":[{"path":"SKILL.md","sha256":"488dbad1ae1fc531e17b5c683579ab087c8ee6f6edd13de9c520391f34c60a3b","size":7051},{"path":"references/sdk.md","sha256":"10602859232d7645604c9aa814c05a489eb3db275e6380ae2a004a8d9b0f3922","size":4664},{"path":"references/troubleshooting.md","sha256":"9637f340e4a945aaf6afcd505d96b837b2141ecdeb2563661a68d951744fcccd","size":7103}]}]},"ok":true,"schema":"smush.cli/v1"}
$ smush skills install --agent codex --scope project --project "$PROJ"
installed smush-app-development 0.1.0-dev in /tmp/ac18/proj/.agents/skills/smush-app-development
  create     SKILL.md
  create     references/sdk.md
  create     references/troubleshooting.md
  .smush-skill.json
$ ls -1 "$PROJ/.agents/skills/smush-app-development" "$PROJ/.agents/skills/smush-app-development/references"
/tmp/ac18/proj/.agents/skills/smush-app-development:
references
SKILL.md

/tmp/ac18/proj/.agents/skills/smush-app-development/references:
sdk.md
troubleshooting.md
```

`--agent` (required: `claude-code` | `codex` | `generic`) chooses the directory
(`.claude/skills` vs `.agents/skills`; `--scope user` puts the same directory under
`--user-home`, default the process `$HOME`), `--dry-run` prints the plan, `--force` replaces
skill files you edited, and `smush skills uninstall` (step 14) removes what we
own and did not change.
`.smush-skill.json` is the ownership marker — files we do not own are
never overwritten, and shell profiles are never touched.

Those two sentences compose into a dead end you can walk into: an uninstall that
had to **keep** a modified file still deletes `.smush-skill.json`, so the
leftover tree is unowned and *both* `skills install` and `skills install --force`
then refuse (exit `6`) with `refusing to overwrite 1 file(s) in <dir> that this
command does not own (SKILL.md); remove them or choose another agent/scope`.
`--force` overrides *owned* files only. Recovery is to delete the leftovers first
(`rm <dir>/SKILL.md`, or the whole skill directory); the next `skills install`
succeeds and writes the marker again.

## 13. Other commands worth knowing

```console
$ smush doctor --json
{"data":[{"id":"version","title":"Version","status":"warn","detail":"smush 0.1.0-dev commit unknown; go1.27.4-X:nodwarf5 linux/amd64","remedy":"Unstamped build: `make build` passes -X github.com/dbirks/smush/internal/version.Commit; fine for hacking, not for a deployed instance."},{"id":"config","title":"Server configuration","status":"ok","detail":"Configuration loaded.","remedy":""},{"id":"data-dir","title":"Data directory","status":"ok","detail":"/tmp/ac18/home/data; mode 0700; 3.1 GiB free","remedy":""},{"id":"db","title":"Database","status":"ok","detail":"/tmp/ac18/home/data/smush.db (339968 bytes); PRAGMA integrity_check ok; schema 010_idempotency_prune_index (10 migration(s) applied)","remedy":""},{"id":"keys","title":"Vault master key","status":"ok","detail":"Keyring in /tmp/ac18/home/data/keys: active version 1 (master.key, 32 key bytes), 3 file(s); no key material printed","remedy":""},{"id":"tls","title":"TLS certificate","status":"skip","detail":"No tls_cert configured (loopback development mode)","remedy":"Devices require TLS: set tls_cert and tls_key in server.toml before enrolling hardware."},{"id":"providers","title":"LLM/STT providers","status":"ok","detail":"0 configured","remedy":""},{"id":"engine","title":"QuickJS-NG engine pin","status":"skip","detail":"engines/quickjs/VERSION not found","remedy":"Run doctor from the Smush checkout, or record the engine pin beside the instance; scripts/fetch-quickjs.sh trusts engines/quickjs/VERSION."},{"id":"oci","title":"OCI backend runtime","status":"skip","detail":"podman not found; docker is present but the OCI driver only speaks rootless podman","remedy":"Install podman and run it rootless for the smush user, or leave OCI backends unused; the base server works without it."},{"id":"assets","title":"Embedded console assets","status":"ok","detail":"Built console embedded.","remedy":""},{"id":"health","title":"Server health","status":"ok","detail":"http://127.0.0.1:9314/healthz answered 200 OK","remedy":""}],"ok":true,"schema":"smush.cli/v1"}
$ smush dashboard --no-open
http://127.0.0.1:9314
$ smush init --list --json
{"data":{"templates":[{"name":"a2ui","description":"**assistant** hands the app a declarative A2UI message, and the app renders it.","files":11},{"name":"backend-demo","description":"A note list whose persistence lives server-side in the app's own store. The UI","files":12},{"name":"counter","description":"The `@smush/ui` counter from the SDK-02 snippet: no framework, no build-time","files":11},{"name":"counter-react","description":"react-reconciler renderer). Same `testId`s (`count`, `increment`), same","files":11},{"name":"hello","description":"Shows a static greeting plus the platform reported by `device.info`, and writes","files":10},{"name":"homelab","description":"Lists the connection **aliases** this app may use, and polls","files":11},{"name":"idea-inbox","description":"The §9.1 flow finished into a real app: capture an idea by voice, store it on the","files":12},{"name":"launcher","description":"A grid of big buttons, one per app the device reports, each opening that app","files":10},{"name":"research","description":"Type a topic, tap **Research**, and the app submits a durable job","files":10}]},"ok":true,"schema":"smush.cli/v1"}
$ smush sdk describe storage.get --target watchos --json
{"data":{"id":"storage.get","version":1,"grant":"storage.local","targets":["watchos","ios","android","preview"],"location":"device","interaction":"query","offline":"works","timeoutMs":5000,"errors":["INVALID_ARGUMENT","DENIED","INTERNAL"],"sensitive":false,"idempotent":true,"description":"Read one app-scoped value by key, reporting absence rather than erroring."},"ok":true,"schema":"smush.cli/v1"}
```

`smush apps create APP_ID NAME` is the explicit registration form (`deploy` does
it for you). `doctor` is the first thing to run when something looks
environment-related; each check carries a `remedy`. The `db` detail ends in this
build's migration head (`schema <id> (<N> migration(s) applied)`), which moves
whenever a migration file is added — read `ls internal/store/migrations/`, not
the line above, for the current value. `smush debug start|stop`
covers device debug sessions and needs a paired device, so it is outside this
walkthrough.

## 14. Undo the skill install, and clean up

Removing the skill deletes only what the CLI owns (the ownership marker and the
files it wrote, none of them edited — if a file *was* edited it is kept and the
marker goes with it, so delete the leftovers before reinstalling; see step 12);
stopping the server releases the data-directory lock:

```console
$ smush skills uninstall --agent codex --scope project --project "$PROJ"
smush-app-development: removed 3 file(s) from /tmp/ac18/proj/.agents/skills/smush-app-development
$ test ! -e "$PROJ/.agents/skills/smush-app-development" && echo "skill removed"
skill removed
$ kill "$SRV_PID"; wait "$SRV_PID"
```

Nothing in this flow writes outside `$HOME` (the `--home` tree), `$PROJ`, the
source checkout you ran `sdk pack` in (gitignored `dist/` build output only —
`smush sdk pack` shells `pnpm sdk:pack`, which builds every `@smush/*` package in
place), the pnpm store and `$ART`.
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

- `smush dev --project .` is a non-watching shortcut: it runs one
  `deploy` + `preview start` and exits, so re-run it (or the two commands)
  after every edit.
- The `next:` hints `smush init` prints assume a kit is already cached: the
  literal `smush sdk install --project ./proj` needs `--kit`, `$SMUSH_SDK_KIT` or
  `$HOME/cache/sdk-kit/<version>`, and `smush deps install --project ./proj
  --locked` needs the lockfile from step 5.
- A standalone scaffold can run its own `pnpm test` and `pnpm typecheck`
  (`smush init` injects the workspace's exact `vitest`, `typescript` and
  `@types/node`; the fresh `counter` scaffold's **7 tests in 2 files** pass).
  `pnpm test` after
  the step-10 edit fails until **both** title assertions (`tests/main.test.ts`
  and `tests/contract.test.ts`) are updated with the edit.
- `smush deps install --locked` fails on a scaffold until
  `pnpm install --ignore-workspace` has created `pnpm-lock.yaml`.
- `smush devices capabilities ID --json` → `UNAVAILABLE`, message
  `server does not expose /devices/{id}/capabilities yet`.
- `smush logs` prints nothing until an app has run on a paired device, and it has
  no `--limit` (only `--app`, `--device`, `--level`, `--since`, `--follow`).
- `smush ui wait TEXT --timeout-ms N` (N greater than the guest's default 3 s)
  for text that is not on screen detaches the preview page: the session then
  answers `no preview page is attached` to everything until you
  `smush preview stop` and start a new session. Without `--timeout-ms` the same
  wait is harmless (`Timed out waiting for text='…'`, exit `8`, session alive).
- Each example project's own `README.md` documents `pnpm --filter …` and the
  template's default `dev.smush.example.*` id; both are in-repo forms. `smush
  init` rewrites the id, and `--ignore-workspace` replaces the filter form.
- The `counter` scaffold's `examples/counter/fixtures/preview.json` is a test fixture, not
  preview state; the preview always starts from the app's own empty storage.

## Cleanup

Step 14 does this for you: `smush skills uninstall` removes the skill files the
CLI owns, and `kill "$SRV_PID"; wait "$SRV_PID"` stops the server by the PID you
started (waiting matters — the data-directory lock is only released on exit) —
never `pkill smush`, which would hit other instances on the machine. Then remove
`$T`. Close any browser session you opened. Nothing in this flow writes outside
`$SMUSH_TEST_HOME`, `$PROJ`, the source checkout (`sdk pack` leaves gitignored
`dist/` output in it), the pnpm store and `$ART`.

`scripts/test-agent-workflow.sh` is this page as a test: it extracts every `$ `
line of the console blocks above, runs them in order in a throwaway tree against
a `smush serve` on a free port pair, and asserts the deployed generation, the
tapped snapshot, the screenshot and the installed skill files.
