# Agent-workflow walk: `docs/AGENT-WORKFLOW.md`, executed end to end (AC-18)

Walked on 2026-12-04 at HEAD `787177e` (dirty working tree — concurrent workers were editing
`internal/audit`, `internal/backend/wasm`, `packages/preview`, `pnpm-lock.yaml`; none of my steps
touched a tracked file). Companion to [agent-workflow-audit.md](agent-workflow-audit.md), which
checked the doc against the cobra tree **statically**; this walk **executed** it and reports only
what a following agent would see.

## Method

* Binary: `go build -o /tmp/smush-awf/smush ./cmd/smush` (unstamped, `smush version` → `0.1.0-dev`),
  on `PATH` as plain `smush`. Toolchain: go1.27.4-X:nodwarf5, node v26.13.1, pnpm 12.26.0 in-repo.
* Scratch root outside the repo: `T=/tmp/smush-awf/run` (fed to the doc through its own
  `SMUSH_AC18_T` override), fresh `SMUSH_HOME=$T/home`, port pair `9417`/`9418` chosen free via the
  doc's own `SMUSH_AC18_PORT` override — no default port, no `~/.smush` contact.
* Every `$ ` line of the doc's blocks was extracted with the AC-18 harness's own regexes and run
  literally, in document order, in one long-lived bash process per numbered step (state and `cd`
  carried across steps in a snapshot file, mirroring the harness's single-session model).
  `scripts/test-agent-workflow.sh` itself was **not** run: it builds/stages in the shared checkout.
* Exit codes were captured per command. Token and password output went through the harness's
  redaction (`sed -E 's/smush_[A-Za-z0-9_-]{20,}/[redacted]/g'` + the generated password) before it
  was read, so nothing here carries a credential.
* Probes beyond the executable blocks (the doc's prose claims, error paths, exit-code table) are
  marked *probe*. Steps 1–10 and 12–14 ran against the same server instance; steps 11/13 probes
  reused it.

**Verdict: the flow works, and the doc's command surface is right.** All 15 steps reached their
documented result; every exit code in the Exit-codes table reproduced exactly; every error string I
targeted reproduced verbatim; the `ui` evidence (snapshot → tap → snapshot → screenshot) reproduced
**byte-for-byte**, including ref numbering, bounds and `revision`. What drifted is the **captured
example output** — template counts, skill hashes, a migration number, one `next:` line, one JSON
field list — plus three prose sentences that describe behaviour the binary no longer has. None of
it blocks an agent; all of it will confuse one that compares output to the doc, which is exactly
what AC-18 tells the agent to do.

## 1. Command-by-command record

`rc` = exit code of the doc's line as executed. "match" compares the **shape/wording**, not
run-specific ids, sizes and times (which the doc's own carve-out allows).

| Step | Command (doc line) | rc | Observed (excerpt) | Match |
|---|---|---|---|---|
| 0 | `REPO=$(pwd)`; `export PATH="$REPO/bin:$PATH"`; the 7-line `T`/`PORT`/`URL`/`mkdir`/password block | 0 | vars as documented; `T`/`PORT` came from the doc's `SMUSH_AC18_T`/`SMUSH_AC18_PORT` overrides | yes |
| 0 | `pnpm install --frozen-lockfile`, `make web`, `go build -o bin/smush`, `./bin/smush version` | — | **not re-run by design**: the brief mandated a separate `-o /tmp/...` binary and the checkout is shared with live workers. `smush version` → `0.1.0-dev` (rc 0); `pnpm ls -r --depth -1` → 21 projects (line 44 ✓); in-repo `pnpm --version` → 12.26.0 | see W7, W9a |
| 1 | `smush --home … serve --listen 127.0.0.1:$PORT --no-open &` | 0 | `$T/serve1.log`: `Dashboard: http://127.0.0.1:9417`, JSON line `"msg":"server listening","listen":"127.0.0.1:9417","previewListen":"127.0.0.1:9418","tls":false,"serverId":"01a242d5-…"` | yes |
| 1 | readiness `grep "server listening"`; `echo "listening (pid $SRV_PID)"` | 0 | `listening (pid 3750590)`; ready in <1 s | yes |
| 1 | first-run token on **stderr** → `sed` to `$TOKEN_FILE && chmod 600` | 0 | `First run: redeem this one-time token within 15 minutes:` / `Token: [redacted]`; file 54 bytes `-rw-------` | yes |
| 2 | `kill "$SRV_PID"; wait "$SRV_PID"` | 127 | `kill` fine (the next command proves the lock was free); `wait: pid … is not a child of this shell` — see advisory A2 | yes (same-shell requirement) |
| 2 | `… \| smush --home … admin set-password --username admin` | 0 | `Password updated` | yes |
| 2 | restart `serve` + readiness | 0 | `server listening` again, **no** token line | yes |
| 2 | `cat "$TOKEN_FILE" \| smush login --server "$URL" --bootstrap` | 0 | `Login successful`; `config/server-url` → `http://127.0.0.1:9417`; `config/admin-token` mode `0600` | yes |
| 2 | *probe* `admin set-password` against the **running** server | 7 | `a smush server owns this data directory (http://127.0.0.1:9417); remedy: stop the server or use the console (…)` | yes, verbatim |
| 3 | `smush init --list` | 0 | 9 templates, all 9 descriptions **and all 9 file counts identical** to the doc | yes |
| 3 | `smush init "$PROJ" --template counter --app-id com.example.counter` | 0 | `created … from template counter`, `files: 11`, file list in the doc's order, 5 `next:` lines | wording W9a |
| 3 | *probe* `smush init --help` | 0 | `--app-id` (default `local.<directory>`), `--force`, `--list`, `--name`, `--template` — exactly the doc's flag list | yes |
| 4 | `cd "$REPO" && smush sdk pack --output "$T/kit"` | 0 | `packed SDK kit 0.1.0 (7 packages) into …` + the 7 `@smush/*` rows, identical wording and order | yes |
| 4 | `smush sdk install --kit "$T/kit" --project "$PROJ"` | 0 | `installed SDK kit 0.1.0 into …/vendor/smush-sdk` + 4 `updated @smush/*=file:…` lines | yes |
| 4 | *probe* `sdk install` with no kit/`SMUSH_SDK_KIT` | 5 | `SDK kit not found; pass --kit DIR, set SMUSH_SDK_KIT, or place a kit in $T/home/cache/sdk-kit/0.1.0` | yes |
| 4 | *probe* `sdk describe --json` (catalog size) | 0 | `data.count = 53`, `capabilities.length = 53` | yes ("53 methods") |
| 4 | *probe* `sdk describe storage.local --json` | 5 | `NOT_FOUND unknown capability "storage.local"` | yes |
| 5 | `cd "$PROJ" && pnpm install --ignore-workspace` | 0 | same store-fallback warning (tmpfs project → `/tmp/.pnpm-store/v11`), `Packages: +40`, `Progress: resolved 40, reused 40`, `+ vitest 5.1.2`, `Done in 533ms using pnpm v12.23.0` | yes |
| 5 | *probe* `deps install --locked` **before** the lockfile | 1 | `Error: ERR_PNPM_NO_LOCKFILE … Headless installation requires a pnpm-lock.yaml file` (wrapped `pnpm install failed: exit status 1`) | yes |
| 5 | `smush deps install --project . --locked` | 0 | pretty JSON, `Rejected: null`, `Command: [pnpm, install, --frozen-lockfile, --ignore-scripts, --config.side-effects-cache=false, --offline]`; **`Packages` also lists `vitest`** | field list W4 |
| 6 | `smush apps validate --project . --json` | 0 | `{"data":{"appId":"com.example.counter","valid":true},"ok":true,"schema":"smush.cli/v1"}` | yes |
| 6 | `smush build --project . --json` + the doc's `node` summariser | 0 | `{"appId":"com.example.counter","bytes":236944,"warnings":[]}`; `data.inputs[]` = 47 entries with `Path`/`Bytes`/`Package` | yes (sizes differ) |
| 6 | *probe* `smush build --project .` (no `--json`) | 0 | pretty-printed JSON object (`appId`, `bundlePath`, `bytes`, `inputs`…) | yes |
| 6 | *probe* `smush build --help` | 0 | `--minify`, `--target watchos\|ios\|android\|preview (default "preview")`, `--output` | yes |
| 7 | `smush deploy .` | 0 | `uploaded generation 1 (bundle 108108 bytes, 5% of the watchos limit; no device targeted; use --device or --all)` | yes |
| 7 | `smush deploy . --json \| tee` | 0 | `generation:2`, `deployments:[]`, `size{target,bytes,limitBytes:2097152,percentOfLimit:5,minified:true,inputBytes:353693,packages[5]}` — same keys, same order | yes |
| 7 | `smush apps list --json` | 0 | `items:[{id,appId,name:"proj"}]` | yes |
| 7 | `smush apps inspect com.example.counter --json` | 0 | `latestGeneration:2, slug:"counter", status:"active", isLauncher:false` | yes |
| 7 | *probe* `deploy status com.example.counter --json` | 0 | `{"data":{"items":[],"nextCursor":null},…}` | yes |
| 8 | `smush preview start com.example.counter --profile watch --headless --json` | 0 | `data{ id, consoleUrl, appId(UUID), generation:2, profile:"watch", expiresAt }`; `expiresAt − now` = exactly 2 h | yes |
| 8 | `export SID=$(node … <"$SID_FILE")`; boot poll `ui logs \| grep "\"message\"` | 0 | booted in ~1 s; `$SMUSH_HOME/cache/preview/<session>.pid` (mode 0600); poll ran `ui logs` 3× and the first snapshot still started at `e1` → "`ui logs` does not advance refs" ✓ | yes |
| 8 | *probe* `--headless=false` | 0 | session created, **no** pid file; `preview stop` → `Preview closed` | yes |
| 8 | *probe* `--headless` outside a checkout, no `DISPLAY`, `SMUSH_REPO` unset | 7 | `{"error":{"code":"UNAVAILABLE","message":"Smush repository not found; set SMUSH_REPO to the repository path","retryable":true},…}` — and nothing was created | yes, verbatim |
| 8 | *probe* `--headless` with `node` off `PATH` | 7 | `node is required for headless preview; install Node and Playwright or use --headless=false` | yes, verbatim |
| 9 | `smush ui snapshot --session "$SID"` | 0 | `e1 screen "Counter"` / `e2 vstack ""` / `e3 text "0"` / `e4 button "Increment"` | **byte-identical** |
| 9 | `smush ui snapshot --json` | 0 | same 4 elements, same `bounds` (`{h:208,w:184,x:0,y:50}` …), `testId`s, `instanceId:"i1"`, `revision:1` | **byte-identical** |
| 9 | `smush ui tap e8` | 0 | `{"nodeId":"n0.0.k:increment","tapped":true}` | yes |
| 9 | `smush ui snapshot` | 0 | `e9..e12`, counter at `1` | yes |
| 9 | `smush ui logs \| tee` | 0 | `{"logs":[{"level":"info","message":"Guest ready (script)","seq":1,"ts":…}]}` | yes |
| 9 | `smush ui screenshot --output "$ART/preview.png"` | 0 | printed the path; PNG 1280×720 | yes |
| 9 | `smush ui scroll e9 --direction down` | 0 | `{"direction":"down","nodeId":"n0","scrolled":true}` | yes |
| 9 | `smush ui inspect e12` | 0 | `{"childCount":0,"id":"n0.0.k:increment","props":{key,label,onPress:"h1",testId},"type":"Button"}` | yes |
| 9 | `smush ui wait Increment` | 0 | `{"found":true}` | yes |
| 9 | `smush preview stop "$SID"` → `ui` on the id | 0 / 5 | `Preview closed`; then `preview session not found` | yes |
| 9 | *probe* stale `ui tap e8` | 6 | `take a new snapshot` | yes |
| 9 | *probe* `ui tap <vstack ref>` (a2ui session) | 7 | `Node 'VStack' has no press handler` | yes |
| 9 | *probe* `ui input e12` (counter button) | 2 | `Node 'Button' does not accept input`; *same probe* on `e9` | → W5 |
| 9 | *probe* `ui logs --limit 5` | 2 | `unknown flag: --limit` (`ui logs` has only `--session`, `--timeout-ms`) | yes |
| 9 | *probe* `smush logs --help` | 0 | exactly `--app --device --follow --level --since` (no `--limit`) | yes |
| 9 | *probe* `ui screenshot` without `--output` | 2 | `--output is required` | yes |
| 9 | *probe* `ui wait NEVERSEEN` (no flag) | 8 | `Timed out waiting for text='NEVERSEEN'`; session still alive (`ui logs` ok) | yes |
| 9 | *probe* `ui wait NEVERSEEN --timeout-ms 6000` | 8 | `no preview page is attached — open http://127.0.0.1:9417/#/preview/… or run \`smush preview start\` with Playwright available`, and every later command on that session repeats it (also rc 8) — recovered by stop+start | yes (caveat real) |
| 9 | `smush ui input e7 'Water the plants'` / `ui tap e8` (a2ui starter, *probe*) | 0 | `{"nodeId":"n0.k:root.k:answer-card.k:answer-body.k:answer-field","updated":true}` and `…submit-button","tapped":true}` — identical to the doc, same refs `e7`/`e8` in a first snapshot (14 nodes) | yes |
| 9 | *probe* a2ui claims: `ui inspect <field>`, snapshot label | 0 | `props` contain `"value":""` after the input; snapshot label = the placeholder `One line`, not the typed text | yes (both claims) |
| 9 | *probe* `smush runtime eval --session … --file probe.js` | 0 | printed `{"ok":2,"platform":"undefined"}` | yes |
| 10 | `sed -i … && grep -n` | 0 | `20:    root.render(node('Screen', { title: 'Counter v2' }, [` | yes (same line no.) |
| 10 | `smush deploy .`; `preview start`; boot poll | 0 | `uploaded generation 3 (bundle 108111 bytes, 5% …)`; session `generation:3` | yes |
| 10 | `ui snapshot` → `ui tap e4` → `ui snapshot` | 0 | `e1 screen "Counter v2"`, tap `n0.0.k:increment`, then `e5..e8` with text `"1"` | **byte-identical** |
| 10 | `apps inspect` → `preview stop` | 0 | `latestGeneration:3`; `Preview closed` | yes |
| 10 | *probe* `pnpm test` / `pnpm typecheck` in the edited scaffold | 1 / 127 | 7 tests in 2 files, **2 failed** (`tests/main.test.ts` 1/3, `tests/contract.test.ts` 1/4, the latter from `@smush/testing/dist/contracts/counter.js`); `sh: line 1: tsc: command not found` | counts W6; typecheck claim yes |
| 10 | *probe* fresh second counter scaffold `pnpm test` | 0 | `Test Files 2 passed (2) / Tests 7 passed (7)` | count W6 |
| 10 | *probe* `smush dev --project .` (Known gaps) | 2 | `panic: … nil pointer dereference`, frame `internal/build.bundle(0x0, 0x0, …) internal/build/bundle.go:151`; nothing uploaded (`latestGeneration` still 3) | yes (gap real) |
| 11 | `smush devices list --json` | 0 | `{"data":{"items":null,"nextCursor":null},…}` | yes |
| 11 | `smush deploy . --all` (*probe*) | 5 | `no active devices` | yes |
| 11 | `smush logs --app … --json` | 0 | empty output, rc 0 | yes |
| 11 | the three `--device DEVICE_ID` lines | — | not run: placeholders, and pairing needs a native host / **console → Devices → Pair device**, unavailable here | not verified |
| 12 | `smush skills list --json` | 0 | same agents/scopes/description/version; `references/sdk.md` hash+size **match**; `SKILL.md` and `troubleshooting.md` do **not** | hashes W2 |
| 12 | `smush skills install --agent codex --scope project --project "$PROJ"` + `ls -1` | 0 | `installed smush-app-development 0.1.0-dev in …/.agents/skills/…`, 3 × `create`, `.smush-skill.json`; tree matches the doc | yes |
| 12 | *probe* edit `SKILL.md`, then `skills uninstall` | 0 | `removed 2 file(s)` + `kept (modified or symlink): SKILL.md` | yes ("removes what we own and did not change") |
| 12 | *probe* `skills install … --dry-run` / `--force` after that uninstall | 6 | both refuse: `refusing to overwrite 1 file(s) … that this command does not own (SKILL.md)` | wording W12 |
| 13 | `smush doctor --json` | 0 | same 11 checks in the same order with the same ids/statuses (`version` warn = unstamped, `engine`/`tls`/`oci` skip, `assets` ok, `health` ok) | db detail W3 |
| 13 | `smush dashboard --no-open` | 0 | `http://127.0.0.1:9417` | yes |
| 13 | `smush init --list --json` | 0 | file counts `11/12/11/11/10/11/12/10/10` | counts W1 |
| 13 | `smush sdk describe storage.get --target watchos --json` | 0 | identical object (grant `storage.local`, `timeoutMs:5000`, 3 errors, `idempotent:true`) | yes |
| 13 | *probe* `smush apps create com.example.extra Extra` | 0 | printed a registry UUID; it then appears in `apps list` | yes |
| 13 | *probe* `smush devices capabilities <bogus-uuid> --json` | 5 | `NOT_FOUND device not found` — the documented `UNAVAILABLE … /devices/{id}/capabilities yet` needs a **real** device id | not verified |
| 14 | `smush skills uninstall …` → `test ! -e …` | 0 / 0 | `removed 3 file(s) from …` (untouched install), then `skill removed` | yes |
| 14 | `kill "$SRV_PID"; wait "$SRV_PID"` | 127 | server gone (A2); lock verified free: a fresh `serve` on the same `--home` reached `server listening` and stopped cleanly; `9417`/`9418` unbound | yes |
| 1 | *probe* `serve` **without** `--no-open`, second `serve` on the same home | — / — | no browser line at all (2-line log, `xdg-open` present, `DISPLAY` unset); second server → `another smush server is using this data directory` | sentence W11; lock msg yes |

## 2. Drift table (doc lines are `docs/AGENT-WORKFLOW.md` at `787177e`)

| ID | Line(s) | Doc says | Walk found | Correction |
|---|---|---|---|---|
| **W1** | 627 (§13) | `init --list --json` counts: `counter 10`, `counter-react 10`, `idea-inbox 10` | `counter 11`, `counter-react 11`, `idea-inbox 12` (`init --list` and `init --list --json` agree with each other and with §3's table; only the §13 JSON is stale, so the doc contradicts itself) | In line 627 change `"name":"counter"…"files":10`→`11`, `"name":"counter-react"…"files":10`→`11`, `"name":"idea-inbox"…"files":10`→`12`. The other six (`a2ui 11`, `backend-demo 12`, `hello 10`, `homelab 11`, `launcher 10`, `research 10`) are right |
| **W2** | 594 (§12) | `SKILL.md` `sha256":"ab7b93fa…c743c883","size":6831`; `troubleshooting.md` `"sha256":"c36d76b1…57b6914c","size":6218` | `SKILL.md` `488dbad1ae1fc531e17b5c683579ab087c8ee6f6edd13de9c520391f34c60a3b`, size `7051`; `troubleshooting.md` `9637f340e4a945aaf6afcd505d96b837b2141ecdeb2563661a68d951744fcccd`, size `7103`; `sdk.md` unchanged (`10602859…`, 4664) ✓. Cause: `skills/` changed in `4e0ba87` (2026-12-04 09:02), after the `bb0fd3a` capture this block came from; the §12 hashes were never re-captured | Re-capture the whole `skills list --json` line, or drop the hash/size pair from the example and say "hashes and sizes are printed per build"; on-disk `stat`+`sha256sum` of `skills/smush-app-development/**` match the new values exactly |
| **W3** | 623 (§13) | `db` check detail: `schema 006_job_kind_policy (6 migration(s) applied)` | `schema 010_idempotency_prune_index (10 migration(s) applied)` | Not a per-run value like the byte counts around it — it is the build's migration head. Either re-capture it or write `schema <latest migration id> (<N> migration(s) applied)` |
| **W4** | 300 (§5) | `{ "Packages": [ "@smush/runtime", "@smush/sdk", "@smush/testing", "@smush/ui" ], … }` | five entries: `@smush/runtime`, `@smush/sdk`, `@smush/testing`, `@smush/ui`, **`vitest`** (`smush init` injects `vitest`, and the frozen-install report lists it) | Add `"vitest"` to the example array, or say "the kit packages plus every dependency in the lockfile" |
| **W5** | 493-494 (§9 plain block) | `$ smush ui input e9 hello --session "$SID"  # counter has no text field` → `Node 'Button' does not accept input  # exit 2` | Exit 2 is right; the **node is wrong for that ref**. In the counter's newest snapshot `e9` is the `Screen` (the doc's own §9 output prints `e9 screen "Counter"` two lines earlier) → real message `Node 'Screen' does not accept input`. `Node 'Button' …` appears for the button's ref, `e12` in that snapshot. Inside the a2ui block the same command is a *different* case again: `e9` is the `Last submitted answer` text node, and since the preceding tap re-rendered the tree it answers `take a new snapshot` (exit 6) | Change the example to `smush ui input e12 hello --session "$SID"` and keep the comment `# the counter's button takes no input`; if the a2ui framing is kept, note that a stale ref answers exit `6` instead |
| **W6** | 531 (§10), 681 (Known gaps) | "the starter's own `pnpm test` asserts the old title, so update `tests/main.test.ts` with the fix"; "the fresh `counter` scaffold's **3 tests** pass" | The scaffold ships **7 tests in 2 files** and all pass untouched. After the §10 title edit **two** files fail: `tests/main.test.ts` (1 of 3, `restores the persisted count and renders it`) **and** `tests/contract.test.ts` (1 of 4, `commits the same shell: title, a zero count and an increment button`, thrown from `@smush/testing/dist/contracts/counter.js:56`) | §10: "update `tests/main.test.ts` **and** `tests/contract.test.ts` (the shared `@smush/testing` counter contract asserts the title too)". Known gaps: "…the fresh `counter` scaffold's **7 tests (2 files)** pass". Drop the `(step 5)` cross-reference in §10 — step 5 does not mention tests |
| **W7** | 44-47 (§0) | `Scope: all 21 workspace projects`, `…(255/255 entries in 6.2s)`, `Done in 6.3s using pnpm v12.23.0` | The scope count still holds (`pnpm ls -r --depth -1` → 21). The version line cannot be right for a repo-root install today: the in-repo `pnpm --version` is **12.26.0** (the `packageManager` pin the §0 text itself calls out), and a *standalone* scaffold install really does report 12.23.0 (observed in §5). The entry count is install-run specific and was not re-captured | Re-capture lines 44-47 (`Scope: all 21 … / using pnpm v12.26.0`), and note in §0 that `make web`'s sub-build logs are elided **because** their `$ ` prefixes would be re-extracted — that sentence already exists and is the reason this block is the doc's least reproducible one |
| **W8** | 652 (§14), 708 (Cleanup) | "Nothing in this flow writes outside `$HOME` (the `--home` tree), `$PROJ`, the pnpm store and `$ART`" | Step 4 also writes into **`$REPO`**: `smush sdk pack` shells `pnpm sdk:pack`, whose package builds land in the checkout's gitignored `dist/` trees (observed; no tracked file changed) | Add the checkout: "…, `$PROJ`, the source checkout you ran `sdk pack` in (gitignored build output), the pnpm store and `$ART`" |
| **W9a** | 205-211 (§3 block) | The `next:` list starts at `next: smush deps install --project … --locked` | The binary prints **five** `next:` lines and the first is `next: smush sdk install --project <PROJ>` (no `--kit`). The `…` at line 207 sits *above* the `next:` lines, so a literal reader takes the list as complete — and then runs a command that is missing, while §Known gaps says exactly that this hint needs `--kit`/`$SMUSH_SDK_KIT` | Show it: insert `next: smush sdk install --project /tmp/ac18/proj` as the first of the four lines and shrink the elision to the file list only |
| **W10** | 165, 370, 539, 625 (§2, §8, §10, §13) | `http://127.0.0.1:9328` (four times) | Every one of them is the instance port in my run (`9417`), and the doc's own default is `PORT=9314` (§1's banner/`previewListen` pair `9314`/`9315`). The captured outputs came from a run on `9328`; `URL` is derived from `$PORT`, so a reader who copies the block literally gets a different port in the prose than in the JSON | Either re-capture the four lines at `$PORT` values consistent with §0 (`9314`/`9315`), or extend the line-24 carve-out to "ids, **ports**, sizes and times differ per run" |
| **W11** | 122-123 (§1 notes) | "`--no-open` suppresses the browser launch; without it the CLI tries `xdg-open`/`open` and only warns if that fails" | On a headless Linux box it tries **nothing** and prints nothing: `serve` without `--no-open` left a 2-line log (banner + `server listening`) with `xdg-open` on `PATH` and `DISPLAY` unset, because `canOpenBrowser()` (internal/cli/cmd_serve.go:238-245) returns false without `DISPLAY`/`WAYLAND_DISPLAY`; the warning path (`:134`, `:174`) is only reached when a launch was attempted | Reword: "`--no-open` skips the attempt; without it `serve` opens a browser only when the environment has one (on Linux, `DISPLAY`/`WAYLAND_DISPLAY` set) and a failed launch is reported, not fatal" |
| **W12** | 612-614 (§12 prose), 649-651 (§14) | "`--force` replaces skill files you edited", and uninstall "removes what we own and did not change" | Both sentences are right **while the ownership marker exists**, but they compose into a dead end: uninstalling an install with one edited file keeps that file *and deletes `.smush-skill.json`*, after which both `skills install` and `skills install --force` refuse with exit `6` (`refusing to overwrite 1 file(s) … that this command does not own`), so the skill can never be reinstalled without manual surgery | Add to §12/§14: "after an uninstall that kept modified files the tree is unowned: delete the leftover `<dir>/SKILL.md` (or the whole skill directory) before reinstalling — `--force` overrides *owned* files only" |

## 3. Behaviour the doc does not state (advisories, no wrongness)

* **A1 — refs die on every mutating command, not only on re-snapshot.** §9's "acting on an older ref
  is refused with `take a new snapshot`" (454-456) under-describes the rule an agent needs: a
  `tap`/`input` that re-renders invalidates the *current* snapshot's refs too. Observed on a2ui:
  `input e7` ok → `tap e8` ok → `input e9` → exit `6`. Read: **one mutation per snapshot**; on the
  counter the doc's own sequence is re-snapshot → tap → re-snapshot, which is why nobody notices.
* **A2 — `kill "$SRV_PID"; wait "$SRV_PID"` needs the same shell.** §1 says "from this shell", so
  the doc is right, but every one-shot-shell agent (the common case) sees
  `wait: pid … is not a child of this shell` and rc `127` on a step that actually worked. A
  one-clause hint (`wait` only in the originating shell; otherwise poll the pid with `kill -0`)
  would stop the false alarm — and the poll *is* required, since the lock only releases on exit.
* **A3 — `data.inputs[]` is PascalCase (`Path`, `Bytes`, `Package`) while `deploy --json`
  `size.packages[]` is lowercase (`package`, `bytes`, `files`).** §6/§7 describe both in prose without
  saying the two conventions differ; an agent that writes one parser for both will be surprised.
* **A4 — `--output` is a *global* CLI flag** (`--home/--json/--non-interactive/--output/--server`),
  not a `ui screenshot` flag. §9's "`--output` is required" is true but is enforced globally
  (`--output` appears in every command's help), so a `smush init --list --json --output f` also
  "works". Cosmetic; mention once if the doc ever lists global flags.
* **A5 — there is no `smush preview list`.** The only recovery/inspection path for sessions is the
  pid file under `<home>/cache/preview/` (which `preview stop` does remove) plus the ids you kept.
* **A6 — gate coverage.** §24 and the closing paragraph are accurate about *extraction* ("every `$ `
  line … from the `console` blocks"), but three documented commands sit in plain ``` blocks and are
  therefore **never executed** by `scripts/test-agent-workflow.sh`: `smush deps install --project .
  --locked` (§5), the whole §9 input/tap exchange, and all four §11 device lines. Two of the five
  drifts above (W4, W5) live in exactly those uncovered blocks. Converting those three blocks to
  ```console would put them under the gate (they are runnable where the doc says they run).
* **A7 — `PATH="$REPO/bin:$PATH"` (line 41) silently picks a stale binary.** `bin/smush` existed in
  this checkout, 28 h older than my build, and the doc's own PATH order makes it win over a fresh
  `go build -o <elsewhere>/smush`. Worth one imperative sentence: "confirm `command -v smush`
  resolves to the binary you just built".
* **A8 — token/banner details all held**: the token appears **only** on the first run and only in the
  log file (`sed -n 's/^Token: //p'` extracted exactly one line, 54 bytes, mode `0600`); restart
  did not invalidate it; the second `serve` refused the same `--home` with the documented sentence
  verbatim; `kill` completed in well under the 30 s drain bound with no driver attached.

## 4. Claims I could not verify (and why)

* §9 **Browser** branch (console login, `iframe[title="App preview"]`, the 5 `e2e-preview` PASS
  lines) — needs a display or `scripts/e2e-preview.sh` against this shared checkout; this walk took
  the CLI branch the brief named. The doc's claim that both branches are equivalent evidence stands
  untested here.
* §0's captured `pnpm install` / `make web` / vite logs (shared checkout with live workers; the
  brief mandated a separate output path). Only the 21-project scope count and the pnpm version were
  checked read-only (W7).
* §5's `SMUSH_BUILD_STORE_DIR` warning path (M2-002) — `deps install --locked` passed on this tmpfs
  project **without** the variable, because pnpm's own fallback store (`/tmp/.pnpm-store/v11`) is the
  one the server environment also picks; the documented failure (`ERR_PNPM_NO_OFFLINE_TARBALL`) was
  therefore not reachable, and the doc's advice stands unverified.
* §7/§11 device delivery (`deploy APP_ID --generation N --device ID`, `deploy status --device`,
  `logs --device`), §11 pairing, and the Known-gaps `devices capabilities` message: no device can be
  paired from this environment. A bogus id yields `NOT_FOUND device not found` (exit 5), which is a
  different answer from the one recorded in Known gaps.
* §1's 30 s drain bound under an attached driver, and the `ui logs` empty-until-paired-device claim
  for a *device* (I could only verify the app-filtered empty output).

## 5. Reproduction and cleanup evidence

* `T=/tmp/smush-awf/run`: `home/` (config, data, cache), `proj/` (counter, generation 3, title
  edited), `proj2/`, `proja/` (a2ui probes), `kit/`, `art/` (`build.json`, `logs.json`,
  `preview.png` 1280×720, `caps.json`, `desc.json`), `deploy/7.json`, `sid.json`, token/password.
  Per-run logs: `log/step<N>.log` (commands + `--- rc=N`) and `log/rc.tsv` (step, rc, command).
* All preview sessions were closed by `smush preview stop` (5 created: §8, the two §8 probes, §10,
  a2ui ×2); the data-directory lock was confirmed released by starting and stopping a fresh `serve`
  on the same `--home`; ports `9417`/`9418`/`9421` verified unbound afterwards.
* The server was stopped by its own PID only — no `pkill`/`killall`/pattern kill anywhere in the walk.
* `git status --short` in the repo afterwards showed only other workers' pre-existing modifications;
  my walk created **no** tracked-file change and left only gitignored `dist/` build output under
  `$REPO` (W8).
* Scratch root deleted after this file was written.

## 6. Net assessment for an agent following the doc today

Steps 0→14 are executable as written and land where the doc says they land; the failure modes the
doc warns about (`deps install --locked` before a lockfile, `sdk install` without a kit, the headless
driver's checkout/`node` requirements, the `--timeout-ms` detach trap, the `dev` panic, `tsc`
missing in a scaffold) are all real and reproduced. Fix W1-W6 before quoting the doc as captured
output — an agent that diffs its run against §12/§13 will conclude its build is broken when it is
not — and W9a/W11/W12 are sentences that cost an agent a detour.
