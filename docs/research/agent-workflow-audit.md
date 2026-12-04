# Audit: docs/AGENT-WORKFLOW.md + bundled agent docs vs. the CLI (AC-18)

Audited at commit `150b9dd`. Method: every `$ ` line and every prose command,
flag and env var in `docs/AGENT-WORKFLOW.md` was checked against the cobra tree
in `internal/cli/*.go`, both by reading the source and by `smush <cmd> --help`
built from this tree with a throwaway `SMUSH_HOME` (temp dirs under `/tmp`;
`~/.smush` untouched). The same check was run over the docs the CLI ships to
agents: `skills/smush-app-development/**` (installed by `smush skills install`)
and the `internal/scaffold/templates/*/README.md|AGENTS.md` files copied by
`smush init` (the template `AGENTS.md` files cite no `smush` commands at all).

Verdict: **every command, flag and env var used in the executable `$ ` blocks of
AGENT-WORKFLOW.md exists and is documented correctly**, including all error
strings and exit codes. Findings are (1) stale template file counts in captured
`init` output, (2) one wrong sentence about `--limit`, (3) six broken citations
in the bundled skill references, and (4) four broken citations in template
READMEs.

## 1. docs/AGENT-WORKFLOW.md

| doc:line | command / flag / env | exists? | actual (source) | fix |
|---|---|---|---|---|
| :93,:148 | `smush serve --listen --no-open` (+ `--data-dir`, `--dev-insecure-http`, `--tls-cert`, `--tls-key` at :132-135) | yes | `cmd_serve.go:141-147`: exactly those flags; `--listen` default `127.0.0.1:8080` | — |
| :93 (notes :104-110) | lock msg, JSON listen log fields, preview = listen+1, lock path `DIR/data/smush.lock` | yes | `config/lock.go:11-14`, `api/server.go:407-412`, `config/config.go:240-252`, `lock.go:22` | — |
| :110 | "`kill` can take ~25 s" (drain) | n/a | drain is "up to 30 s" (`api/server.go:325`); "~25 s" is a runtime observation | keep or say "up to 30 s" |
| :117,:128-130 | first-run bootstrap token on stderr, "loopback listen or attached TTY only", msg text | yes | `cmd_serve.go:125-126` (`created && (isLoopbackListen ∥ isOutTTY)`), text `cmd_serve.go:193-198` | — |
| :146 | `smush admin set-password --username` | yes | `cmd_admin.go:37-87`; stdin form `:40`; prints `Password updated`; running-server refusal exits 7 with the doc's exact msg `:127-135` | — |
| :156,:170 | `smush login --bootstrap` / `--token-stdin` / `--label` | yes | `cmd_login.go:125-127`; non-loopback bootstrap → exit 4 `bootstrap requires a local server` `:44-53`; bad URL → exit 2 `:39-42`; exactly-one-of `:36` | — |
| :173-177 | `config/server-url`, `config/admin-token` mode 0600 | yes | written by `cmd_login.go:88-121` | — |
| :185-195 | `smush init --list` | yes (output stale) | live output: `counter` **11**, `counter-react` **11**, `idea-inbox` **12** files; others match | update lines 188, 189, 192 (and `files: 10` → `files: 11` at :202) |
| :198,:216-218 | `smush init DIR --template --app-id`, prose flags `--name`, `--force` | yes | `cmd_init.go:59-63`; defaults match (`local.<directory>`, dir name) | — |
| :210-218 | printed `files:` and `next:` hints | yes | `nextSteps` emits `smush sdk install --project …` (elided by the `…` in the block), then deps/validate/build/preview exactly as shown `internal/scaffold/init.go:293-302` | — |
| :228,:258 | `smush sdk pack --output` ("`--output` is required") | yes | `cmd_sdk.go:42`; enforced `sdkkit/pack.go:89-90` (`--output is required`, exit 2) | — |
| :244,:250-256 | `smush sdk install --kit --project` (+`--force`); `--kit` fallback order + not-found msg + exit 5 | yes | `cmd_sdk.go:69-71`; `sdkkit/install.go:44-84` (`--kit` → `$SMUSH_SDK_KIT` → `<cache>/sdk-kit/<version>`; `NOT_FOUND` msg verbatim → exit 5) | — |
| :257-261 | `smush sdk describe [method] --target --json`; `storage.local` → `NOT_FOUND unknown capability`; "53 methods" | yes | `cmd_sdk.go:74-134`; `describe.go:61` (NOT_FOUND → exit 5); live `sdk describe --json` count = **53** | — |
| :268,:286 | `pnpm install --ignore-workspace` | yes | pnpm flag; wording matches pnpm semantics | — |
| :296-313 | `smush deps install --project --locked`; shelled-out `pnpm install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false --offline`; `SMUSH_BUILD_STORE_DIR` | yes | `cmd_parity.go:216-226`; `build/deps.go:318-323`; report fields `Packages/Rejected/Command` `deps.go:37-41`; no lockfile → pnpm failure wrapped `CodeInternal` → exit 1 `deps.go:362-368`; env var `build/frozen.go:197,249` | — |
| :324 | `smush apps validate --project --json` | yes | `cmd_parity.go:139-147` | — |
| :326,:335-339 | `smush build --project --json`; `data.inputs[]`/`data.warnings[]`; "no compact human form" | yes | `cmd_parity.go:75-133`; `build/bundle.go:116`; also exists, undocumented here: `--minify`, `--target`, `--output` (default `.smush/build/bundle.js`) | optionally note `--minify/--target` |
| :347-353 | `smush deploy .` / `--json`; msg text; `apps list`; `apps inspect APP_ID --json` | yes | `cmd_deploy.go:28-142`; msg format `:121-123` verbatim incl. `no device targeted; use --device or --all` | — |
| :361-362 | `smush deploy APP_ID --generation N --device ID`; `deploy status APP_ID [--device] --json` | yes | APP_ID form enforced `cmd_deploy.go:36-44`; `deploy status` flag `:139` | — |
| :367,:388-397 | `smush preview start APP_ID --profile --generation --headless`, `--headless=false`, auto-headless when `$DISPLAY` empty, `$SMUSH_REPO`/walk-up, both failure msgs, exit 7 | yes | `cmd_preview.go:27-80` (`:28` DISPLAY rule; `:34` node msg verbatim; `:103-128` repo discovery + UNAVAILABLE msg verbatim) | — |
| :401 | PID file `<home>/cache/preview/<session>.pid`; `preview stop` terminates it | yes | `cmd_preview.go:131-137` (`paths.Cache`), `stopPreviewDriver` `:96` | — |
| :407,:436-468 | `ui snapshot/tap/input/scroll/logs/screenshot/inspect/wait`; `--session`, `--timeout-ms` on all eight; `--direction`; `ui input REF TEXT` positional; `screenshot --output` required; `ui logs` has no `--limit/--follow/--since` | yes | `cmd_ui.go:20-96`; input positional `:36-41`; `--output is required` `:65-68` | — |
| :456-458 | stale ref → exit 6 `take a new snapshot`; no-press-handler → exit 7 | yes | `cmd_ui.go:158-161`; `packages/preview/src/debug.ts:276` UNAVAILABLE | — |
| :473 | "(those belong to `smush logs`…)" | **half** | `smush logs` has `--app --device --level --since --follow` (`cmd_logs.go:62-66`) but **no `--limit`** — the same truth is stated correctly at :687 | reword :473 to "…`smush logs` (which has `--follow`/`--since` but also no `--limit`)…" |
| :476-479 | `ui wait` timeout → exit 8, default 3 s; `Timed out waiting for text='…'` | yes | guest `packages/preview/src/debug.ts` wait: default 3000 ms, cap 30 s; msg verbatim in `debug.ts` (`:395` dist) | "server's default" → guest default (cosmetic) |
| :484-492 | `ui input` on button → exit 2 + msg | yes | `debug.ts:362` INVALID_ARGUMENT → exit 2 | — |
| :502-503 | `smush runtime eval --session --file`, 64 KiB cap | yes | `cmd_ui.go:110-133`; cap `:122-123` (`code exceeds 64 KiB`) | — |
| :508-512 | `smush preview stop` → `Preview closed`; closed session → exit 5 `preview session not found` | yes | `cmd_preview.go:81-99`; `internal/preview/preview.go:99-138` NOT_FOUND | — |
| :516-523 | `--timeout-ms` detach caveat | n/a | runtime behavior; matches the doc's own Known gaps; not statically checkable | — |
| :559-563,:670-673 | `smush dev` panic claim (calls deploy RunE w/o ctx) | yes | `cmd_parity.go:47-60` calls `deploy.RunE(deploy, …)` outside a command run → nil `cmd.Context()` | — |
| :571-577 | `devices list --json`; `deploy … --all` exit 5 `no active devices`; `logs --app --device --json` | yes | `cmd_deploy.go:91`; `cmd_parity.go:153`; `cmd_logs.go:62-66` | — |
| :590-592,:610-615 | `smush skills list/install/uninstall --agent --scope --project`; agent dirs; `.smush-skill.json`; install/uninstall output text | yes | `cmd_skills.go:30-108` (msg formats `:69-76`, `:96-100`); dirs+marker `internal/skills/install.go:20-25,36` | — |
| :619 | `smush doctor --json` check ids (version…health) | yes | live `doctor --json` on fresh home shows the same id set; also exists: `--dev`, `--deep`, `doctor network` | — |
| :621 | `smush dashboard --no-open` prints URL | yes | `cmd_serve.go:151-168` | — |
| :631 | `smush apps create APP_ID NAME` | yes | `cmd_apps.go:36` | — |
| :634 | `smush debug start\|stop` | yes | `cmd_debug.go:34-64` (flags `--app --device --ttl`) | — |
| :54-55,:48 | `smush version`; `make web` stages | yes | `cmd_version.go:11`; `Makefile:42-60`, `build` target stamps `version.Commit` (`Makefile:7-8`) | — |
| :6-9,:14-15,:584-598 | `scripts/test-agent-workflow.sh` as AC-18 gate; `SMUSH_AC18_T/PORT/KEEP`; `SMUSH_TEST_HOME` | yes | script exists and uses those vars (`:9-18,:212-214`); `SMUSH_TEST_HOME` is a shell var only, passed via `--home` — the doc treats it that way | — |
| :48-50,:377 | `scripts/preview-driver.mjs`, `scripts/e2e-preview.sh`, `make e2e-preview`, `PLAYWRIGHT_BROWSERS_PATH` | yes | files exist; `Makefile:85`; var honored by the harness script (`:195-197`) and default `~/.cache/ms-playwright` matches | — |
| :652 (captured doctor output) | remedy cites `scripts/fetch-quickjs.sh` | yes | script exists | — |
| :30,:45,:67 | exit-code table 1-8 | yes | `exit.go:exitCode`: 2 INVALID_ARGUMENT, 3 UNAUTHENTICATED, 4 FORBIDDEN/DENIED, 5 NOT_FOUND, 6 CONFLICT/STALE_REVISION, 7 UNAVAILABLE/OFFLINE, 8 TIMEOUT | — |
| :305 | "authentication required" (exit 3) | yes | `api/middleware.go:241` | — |

## 2. skills/smush-app-development (installed by `smush skills install`)

| doc:line | command / flag | exists? | actual (source) | fix |
|---|---|---|---|---|
| SKILL.md:20-48 | `sdk describe`, `init --template --app-id --json`, `sdk pack/install`, `deps install --locked`, `build`, `apps validate`, `preview start`, `ui snapshot/tap/input/scroll/screenshot/logs` (input positional) | yes | as in §1 | — |
| SKILL.md:55-57 | claim: standalone scaffold `pnpm test` fails `vitest: command not found` | **stale** | `smush init` injects an exact `vitest` devDep for vitest-running starters (`scaffold/rewrite.go:144-193`, AC-25); only `pnpm typecheck` fails (`tsc` absent), per AGENT-WORKFLOW:318-322 and :664-668 | rewrite step 8: `pnpm test` works, `pnpm typecheck` does not |
| SKILL.md:62-73 | `devices list`, `deploy APP_ID --generation --device`, `deploy DIR --device`, `deploy status`, `devices capabilities` (noted UNAVAILABLE), `logs` "no `--limit`; filter by `--since`/`--level`" | yes | `cmd_deploy.go:36-44`, `cmd_parity.go:162`, `cmd_logs.go:62-66` | — |
| references/sdk.md:11-14,53 | `sdk describe [voice.dictate] [--target]`, `devices capabilities` | yes | voice.dictate in catalog (`protocol/capabilities/voice.json:6`) | — |
| references/sdk.md:70,75-76 | `logs --app <id> --json`; `sdk install --project`; `deps install --locked` | yes | — | — |
| references/troubleshooting.md:46 | `smush preview list --json` | **no** | `preview` has only `start`/`stop` (`cmd_preview.go:96`) | drop the command; say to reuse the id captured from `preview start` (or start a second session) |
| references/troubleshooting.md:47 | `smush ui logs --session <S> --limit 50 --json` | **no** | `ui logs` flags: `--session`, `--timeout-ms` only (`cmd_ui.go:90-91`); `--limit` → exit 2 | drop `--limit 50` |
| references/troubleshooting.md:57 | `smush login --server <url>` (no token flag) | **no** | login requires exactly one of `--token-stdin`/`--bootstrap` (`cmd_login.go:36-38`) → exit 2 as written | change to `smush login --server <url> --token-stdin` |
| references/troubleshooting.md:59 | `smush logs --app <id> --limit 100 --json` | **no** | `logs` flags: `--app --device --level --since --follow` (`cmd_logs.go:62-66`) | replace `--limit 100` with `--since <RFC3339>` |
| references/troubleshooting.md:61 | `smush generations list <app> --json`; `smush rollback …` | **no** | no `generations`/`rollback` command in the tree (`smush --help`) | point at `smush apps inspect APP_ID --json` (`latestGeneration`) and deploying an older generation; say no rollback verb exists |
| references/troubleshooting.md:36-39,58 | `apps validate`, `deps install --locked`, `sdk install`, `doctor network --json` | yes | `cmd_parity.go:139`, `cmd_doctor.go:48` | — |

## 3. Scaffolded template docs (installed by `smush init`)

| doc:line | command / flag | exists? | actual (source) | fix |
|---|---|---|---|---|
| templates/*/AGENTS.md | (no `smush` citations) | n/a | grep found none | — |
| templates/README.md:16,20,23,25 | `smush init --list`, `smush init` rewrite, `smush sdk install --project <dir>` | yes | — | — |
| counter, counter-react, hello, homelab, idea-inbox, launcher, research, backend-demo READMEs (`apps validate --project examples/… --json`, `build … --json`, `preview start … --profile watch --json`, `ui snapshot/tap/screenshot --session … --output …`) | — | yes | all flags as shown | — |
| templates/backend-demo/README.md:45 | `smush backend list --json` | **no** | no `backend` command (`smush --help`) | remove, or replace with the generation's backend draft surfaced in `smush apps inspect <app> --json` |
| templates/idea-inbox/README.md:56 | `smush outbox list --json` | **no** | no `outbox` command | remove or name the actual surface (jobs API / console) |
| templates/backend-demo/README.md:47 | `smush ui input TEXT_NODE_ID --text 'First note' --session …` | **no flag** | `ui input` takes positional `REF TEXT` (`cmd_ui.go:36-41`); `--text` → exit 2 | `smush ui input TEXT_NODE_ID 'First note' --session …` |
| templates/research/README.md:59 | `smush ui input TOPIC_NODE_ID --text '…' --session …` | **no flag** | same as above | positional form |
| templates/hello/README.md:31, a2ui/README.md:109 | `smush deploy <app-id> --generation 1 --device DEVICE_ID --json` | yes | `cmd_deploy.go:36-41` | — |
| templates/homelab/README.md:26-28 | `smush config schema/get/set APP_ID --device --file --dry-run` | yes | `cmd_parity.go:169-211`; `--file`/`--dry-run` on `set` only, as used | — |
| templates/a2ui/README.md:117-118 | claim: "this CLI build has no `smush build` / `smush apps validate`… `smush apps` offers `create` and `list` only" | **stale** | `build` (`cmd_parity.go:75`), `apps validate` (`:139`), `apps inspect` (`:148`) all registered | drop the caveat |

## Notes on method limits

- Static + `--help` verification only; no server was run and nothing outside
  this scratch dir was written. Runtime-captured values in the doc (bundle
  bytes, session ids, timings, pnpm store messages, the `--timeout-ms` detach
  bug, "~25 s" drain, "3 tests pass") were checked for shape/wording against the
  source that prints them, not re-executed.
- `go build` of the CLI and `smush init --list` / `sdk describe --json` /
  `doctor --json` were run with a throwaway `SMUSH_HOME` (`/tmp/audit-home.*`).
- The stale `init --list` file counts mean `scripts/test-agent-workflow.sh`
  captures must have been regenerated with looser assertions, or the §3 block
  is not byte-compared by the gate.
