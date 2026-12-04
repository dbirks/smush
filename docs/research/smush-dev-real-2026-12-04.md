# `smush dev` against a real server (no stubs) — 2026-12-04

Goal: verify the one-command dev loop (`smush dev --project DIR` = `deploy` + `preview start`)
end to end against a real `smush serve` process, including a second run after an edit that must
produce a new generation and a preview session that renders the edited app. No Go code was changed.

Result: **PASS.** Both `smush dev` runs exited `0`; run 1 uploaded generation 1, run 2 uploaded
generation 2; each printed a preview session whose `consoleUrl` answered `200`, and the headless
preview driver attached to both sessions (`ui snapshot` on the run-2 session rendered the edited
title). All tokens and the admin password are redacted; nothing sensitive was printed by any
command below.

## Environment

| | |
|---|---|
| Checkout | `/home/david/dev/smush` (dirty shared tree; only this doc is owned by this run) |
| Binary | `go build -o ~/.cache/pi-orch/smush/tmp-dev-real/smush ./cmd/smush` → `smush version` = `0.1.0-dev` (unstamped → `doctor` would `warn`, expected) |
| Web assets | Not rebuilt: `internal/web/dist` and `internal/web/preview` were already staged by an earlier `make web`, so a plain `go build` produced a server that serves the console (the `curl` 200 + `text/html` below is the proof). A fresh checkout still needs `make web` first (docs/AGENT-WORKFLOW.md step 0). |
| Node / pnpm / Go | v26.13.1 / 12.26.0 / go1.27.4 |
| Throwaway tree | `T=$HOME/.cache/pi-orch/smush/tmp-dev-real` (`$T/home` instance, `$T/proj`, `$T/kit`) — deleted after the run |
| Display | `DISPLAY` unset → `preview start` (and therefore `dev`) auto-starts the headless driver; `SMUSH_REPO=/home/david/dev/smush` exported so the driver finds `scripts/preview-driver.mjs` from outside the checkout |
| Ports | `--listen 127.0.0.1:0 --preview-listen 127.0.0.1:0`; the real bound origins were read back from the JSON `server listening` record (the `scripts/e2e-preview.sh` L-04 technique), never probed |

The whole sequence is reproducible from `$T/run.sh`-style scripting; the transcript below is the
redacted evidence log (trimmed where noted).

## Transcript

### 1. serve (first run) — ephemeral ports

```console
$ export SMUSH_HOME=$T/home            # docs step 0 convention: later commands need no --home
$ $T/smush serve --listen 127.0.0.1:0 --preview-listen 127.0.0.1:0 --no-open >$T/serve1.log 2>&1 &
{"time":"2026-12-04T17:34:15.494937428-05:00","level":"INFO","msg":"server listening",
 "listen":"127.0.0.1:42213","previewListen":"127.0.0.1:46077","tls":false,
 "serverId":"01a24331-a01e-7873-baa1-1afb5a2293de"}
$ sed -n 's/^Token: //p' $T/serve1.log | head -n 1 >$T/token && chmod 600 $T/token
bootstrap token captured: yes (54 bytes)
```

Only a first run against an empty data directory prints the token (observed directly: a second
`serve` on the same directory printed the banner and `server listening` but no `Token:` line), so
the run used a fresh `$T/home`.

### 2. Admin password, restart, CLI login

```console
$ kill "$SRV_PID"; wait "$SRV_PID"
$ printf '%s\n' "$PASSWORD" | $T/smush --home $T/home --server http://127.0.0.1:42213 \
    admin set-password --username admin
Password updated                                                  (exit 0)
$ $T/smush serve --listen 127.0.0.1:0 --preview-listen 127.0.0.1:0 --no-open >$T/serve2.log 2>&1 &
{"…","msg":"server listening","listen":"127.0.0.1:35857","previewListen":"127.0.0.1:38153",…}
$ printf '%s\n' "$(cat $T/token)" | $T/smush --home $T/home --server http://127.0.0.1:35857 login --bootstrap
Login successful                                                  (exit 0)
```

The restart bound a **new** ephemeral admin port (35857), which is why `login` had to be given
`--server` explicitly; every later command resolved the URL from `$T/home/config/server-url` with
no flag at all (confirmed by the `apps inspect` request appearing in the server log).

### 3. init → sdk pack → sdk install → project install

```console
$ cd $T && $T/smush init ./proj --template counter --app-id com.example.counter
created /home/david/.cache/pi-orch/smush/tmp-dev-real/proj from template counter
  id:    com.example.counter
  name:  proj
  files: 11
    AGENTS.md
    README.md
    fixtures/preview.json
    package.json
    smush.toml
    src/main.ts
    tests/contract.test.ts
    tests/harness.ts
    tests/main.test.ts
    tsconfig.json
    vitest.config.ts
next: smush sdk install --project ./proj
next: smush deps install --project ./proj --locked
next: smush apps validate --project ./proj --json
next: smush build --project ./proj --json
next: smush preview start <app-id> --profile watch --json          (exit 0)
$ cd $REPO && $T/smush sdk pack --output $T/kit
packed SDK kit 0.1.0 (7 packages) into /home/david/.cache/pi-orch/smush/tmp-dev-real/kit
  @smush/protocol 0.1.0 protocol-0.1.0.tgz … @smush/testing 0.1.0 testing-0.1.0.tgz      (exit 0)
$ cd $T && $T/smush sdk install --kit $T/kit --project ./proj
installed SDK kit 0.1.0 into /home/david/.cache/pi-orch/smush/tmp-dev-real/proj/vendor/smush-sdk
  updated @smush/sdk=file:./vendor/smush-sdk/sdk-0.1.0.tgz
  updated @smush/ui=file:./vendor/smush-sdk/ui-0.1.0.tgz
  updated @smush/runtime=file:./vendor/smush-sdk/runtime-0.1.0.tgz
  updated @smush/testing=file:./vendor/smush-sdk/testing-0.1.0.tgz        (exit 0)
$ cd $T/proj && pnpm install --ignore-workspace
+ @smush/sdk 0.1.0  + @smush/ui 0.1.0  + @smush/runtime 0.1.0  + @smush/testing 0.1.0
+ @types/node 26.6.11  + typescript 6.0.3  + vitest 5.1.2
Done in 105ms using pnpm v12.23.0                                          (exit 0)
```

(`…` marks elided file lists only, not different behaviour. The first `next:` line `smush sdk
install --project ./proj` is the documented known gap: it needs `--kit`/`$SMUSH_SDK_KIT` when no
kit is cached, so `--kit $T/kit` was passed.)

### 4. `smush dev` run 1

```console
$ cd $T && $T/smush dev --project ./proj
{
  "deploy": {
    "deployments": [],
    "generation": 1,
    "size": { "bytes": 108108, "inputBytes": 353693, "limitBytes": 2097152, "minified": true,
              "percentOfLimit": 5, "target": "watchos",
              "packages": [ {"package":"@smush/protocol","bytes":281005,"files":8},
                            {"package":"@smush/sdk","bytes":32202,"files":24},
                            {"package":"@smush/runtime","bytes":24546,"files":8},
                            {"package":"@smush/ui","bytes":14936,"files":6},
                            {"package":"(project)","bytes":1004,"files":1} ] }
  },
  "preview": {
    "appId": "01a24331-bf00-7411-b547-b584e5e1aa38",
    "consoleUrl": "http://127.0.0.1:35857/#/preview/01a24331-bf26-77f0-ae44-9382cf791624",
    "expiresAt": "2026-12-05T00:34:23.398520446Z",
    "generation": 1,
    "id": "01a24331-bf26-77f0-ae44-9382cf791624",
    "profile": "watch"
  }
}                                                            (exit 0)
```

Preview URL and session proof (the driver attaches asynchronously, so the guest was polled
through `ui logs` before the snapshot):

```console
$ curl -s -o /dev/null -w '%{http_code} %{content_type} %{size_download}\n' \
    'http://127.0.0.1:35857/#/preview/01a24331-bf26-77f0-ae44-9382cf791624'
200 text/html; charset=utf-8 390
$ curl -s -o /dev/null -w '%{http_code}' 'http://127.0.0.1:35857/'     # path without the fragment
200
$ $T/smush --home $T/home ui logs --session 01a24331-bf26-77f0-ae44-9382cf791624
{"logs":[{"level":"info","message":"Guest ready (script)","seq":1,"ts":"2026-12-04T22:34:24.066Z"}]}
$ $T/smush --home $T/home ui snapshot --session 01a24331-bf26-77f0-ae44-9382cf791624
e5 screen "Counter"
e6 vstack ""
e7 text "0"
e8 button "Increment"
```

Refs start at `e5`, not `e1`, because the readiness poll above ran `ui snapshot` once per second
and refs advance per snapshot (docs step 9) — the revision counter, not the app, produced the gap.

### 5. Edit the title, re-run `smush dev`

```console
$ grep -n "title: 'Counter'" $T/proj/src/main.ts
20:    root.render(node('Screen', { title: 'Counter' }, [
$ sed -i "s/title: 'Counter'/title: 'Counter v2'/" $T/proj/src/main.ts
$ grep -n "title: 'Counter v2'" src/main.ts
20:    root.render(node('Screen', { title: 'Counter v2' }, [
$ cd $T && $T/smush dev --project ./proj
{
  "deploy": { "deployments": [], "generation": 2,
              "size": { "bytes": 108111, "inputBytes": 353696, …,
                        "packages": [ …, {"package":"(project)","bytes":1007,"files":1} ] } },
  "preview": { "appId": "01a24331-bf00-7411-b547-b584e5e1aa38",
               "consoleUrl": "http://127.0.0.1:35857/#/preview/01a24331-d27c-71d4-9a79-d36854590d32",
               "expiresAt": "2026-12-05T00:34:28.348120138Z", "generation": 2,
               "id": "01a24331-d27c-71d4-9a79-d36854590d32", "profile": "watch" }
}                                                            (exit 0)
$ curl -s -o /dev/null -w '%{http_code}' 'http://127.0.0.1:35857/#/preview/01a24331-d27c-71d4-9a79-d36854590d32'
200
$ $T/smush --home $T/home ui snapshot --session 01a24331-d27c-71d4-9a79-d36854590d32
e5 screen "Counter v2"
e6 vstack ""
e7 text "0"
e8 button "Increment"
$ $T/smush --home $T/home apps inspect com.example.counter --json
{"data":{"appId":"com.example.counter","createdAt":"2026-12-04T22:34:23.360267218Z",
 "id":"01a24331-bf00-7411-b547-b584e5e1aa38","isLauncher":false,"latestGeneration":2,
 "name":"proj","slug":"counter","status":"active",
 "updatedAt":"2026-12-04T22:34:23.360267218Z"},"ok":true,"schema":"smush.cli/v1"}
```

**Generation bump confirmed three ways:** `dev` run 2 reported `"generation": 2` in both the
`deploy` and the `preview` blocks, `apps inspect` reported `"latestGeneration":2`, and the bundle
grew by exactly the two added characters (`108108 → 108111` bytes, `(project)` `1004 → 1007`).
The new session rendered `"Counter v2"`, i.e. the session `dev` started really serves the
generation it just uploaded.

### 6. Teardown

```console
$ $T/smush --home $T/home preview stop 01a24331-bf26-77f0-ae44-9382cf791624
Preview closed                                                 (exit 0)
$ $T/smush --home $T/home preview stop 01a24331-d27c-71d4-9a79-d36854590d32
Preview closed                                                 (exit 0)
$ kill "$SRV_PID"; wait "$SRV_PID"     # the PID this run started; lock released on exit
$ rm -rf $T/home $T/proj $T/kit        # and finally the whole throwaway tree
```

The last server-log lines show the close calls landing (`POST /api/v1/preview/sessions/{id}/close`
→ `200`) and the two driver long-polls (`GET …/driver-next`, `GET …/next`) unwinding with `404`
once their session was gone — expected, not an error.

## What this adds to AGENT-WORKFLOW.md

1. **`smush dev` resolves the server like every other command.** Bare `smush dev --project ./proj`
   with neither `--home`/`$SMUSH_HOME` nor `--server`/`$SMUSH_SERVER` pointing at the throwaway
   instance targets the *default* home and therefore the default origin, and fails in the upload
   leg with exit `7`:
   `generation upload failed: Post "http://127.0.0.1:8080/api/v1/apps/com.example.counter/generations": dial tcp 127.0.0.1:8080: connect: connection refused`
   (observed on this run's first attempt; the bundle build succeeded before it, so `dev` reaches
   the network only after bundling). Exporting `SMUSH_HOME=$T/home` after `login` — exactly what
   docs step 0 does for `serve`/`deploy` — makes the bare command in the brief work. Worth one
   sentence in step 10: "`dev` honours `--home`/`SMUSH_HOME`, so the `login` from step 2 must have
   used the same home."
2. **Human output of `dev` is pretty-printed JSON**, `{"deploy": {…}, "preview": {…}}`, and it is
   the same object under `--json`. It carries no line equivalent to `smush deploy`'s
   `uploaded generation 1 (bundle … bytes)`, so a script should read `deploy.generation` and
   `preview.consoleUrl`; a human gets a wall of size data. Minor UX follow-up, not a defect.
3. Everything else in the brief matched the documented behaviour: `deploy`+`preview start`
   equivalence, non-watching single-shot semantics, headless driver auto-start with `DISPLAY` unset,
   the `~2 h` session expiry (see item 4), and the new session's counter starting at `0`.
4. Session TTL: `deploy`/`preview start` at `22:34:23Z` returned `"expiresAt":
   "2026-12-05T00:34:23Z"` = exactly 2 h; the `updatedAt`/`expiresAt` pair is consistent with the
   docs' "~2 h here".

## Limits of this evidence

* Preview only: no device was paired, so nothing here is device or hardware evidence.
* `dev` does not run the project's tests; the scaffold's `pnpm test` was not re-run after the title
  edit, and docs step 10 already records that both title assertions
  (`tests/main.test.ts`, `tests/contract.test.ts`) must be updated for the edited starter to pass.
* Single checkout, single admin user, loopback HTTP only, Linux/Node 26/pnpm 12.
* No repo file other than this doc was created or modified; the failure in note 1 was reproduced
  with the existing binary, and no Go code was touched.
