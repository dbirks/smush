# Review of 327cbb0 — scripts/e2e-preview.{mjs,sh} (console-login race fix + failure evidence)

Independent review, read-only, of `327cbb036fda6644e8aed8c00c0a2188682bd9d1` (`scripts/e2e-preview.mjs`,
`scripts/e2e-preview.sh`; both unchanged in the working tree since that commit, so line numbers below match
`git show 327cbb0` and HEAD). Motivation under review: Linux core run `47315236912` attempt 1 failed all 9
`preview iframe loads` checks. Findings are code-path analyses unless a reproduction is stated. `make e2e-preview`
was **not** run (the orchestrator owns the ports); no CI logs were downloaded.

## Verdict

Ship it: the diagnosis is correct, the fix removes the race, and it cannot report "signed in" while the browser is
signed out. The failure-evidence additions are worth having, but three things need follow-up: the redactor does not
cover session/CSRF cookie values that the newly-widened artifact could expose (`internal/api/middleware.go` is quiet
today, so this is latent, not an active leak), the new cleanup block can abort the whole `EXIT` trap under
`set -e` and orphan the server plus an unredacted temp dir, and the check most likely to break now — login itself —
still gets no failure evidence.

### (1) Diagnosis: plausible and corroborated; the race is gone

The console is an auth-gated SPA. `App` renders a spinner (`main.center`) while `session === undefined` and only
then either `<Login>` or the shell (`web/src/App.tsx:110-155`, `web/src/App.tsx:145-155`); `GET /api/v1/auth/me`
is fired from a `useEffect` on mount (`web/src/App.tsx:115-133`, base path `web/src/api/client.ts:52`). The old
probe ran at `waitUntil: 'domcontentloaded'`, so the Sign in button usually did not exist yet, and Playwright
`isVisible()` is a zero-wait query that returns `false` for a missing element instead of throwing — which also made
the old `.catch(() => false)` dead code. The early `return` then *passed* the login check while the context stayed
signed out, and a signed-out console renders `<Login>` for `#/preview/<id>` with no iframe at all — the iframe is
emitted only inside the authed Preview page (`web/src/pages/Preview.tsx:91`). That reproduces the observed
signature exactly: 9 identical `preview iframe loads` FAILs with no content/screenshot FAILs, because
`if (!frame) continue;` skips the dependent checks (`scripts/e2e-preview.mjs:121`).

The fix asks the server instead of the DOM (`scripts/e2e-preview.mjs:73`), then blocks on
`signIn.waitFor({state:'visible'})` (`:75`) and asserts the session after the click (`:79-81`). Verified against
the server: `/auth/me` is `Auth: httpx.AuthAdmin` (`internal/auth/routes.go:19`), mounted under `/api/v1`
(`internal/api/wire.go:262`), returns 401 for anonymous callers (`internal/api/middleware.go:239-241`), and unknown
`/api/v1` paths return structured NOT_FOUND JSON rather than the SPA shell (`internal/api/wire.go:232-234`) — so
there is no 200-HTML path that could be mistaken for a session. Playwright 1.65.2 `APIResponse.ok()` is strictly
200–299 (`node_modules/.pnpm/playwright-core@1.65.2/.../lib/coreBundle.js:61380`), so a redirect cannot read as
success, and `context.request` shares the browser context's cookie jar — already relied on by the pre-existing
`csrfToken()`/`simulate()` path (`:84-96`), and consistent with the HttpOnly/`SameSite=Strict` cookie
(`internal/auth/auth.go:242-253`).

### (2) Pass without signing in / fail when it should pass

No fail-open found for the normal flow (fresh context → 401 → forced sign-in; wrong password → the post-login
`/auth/me` assertion throws). See L-04 for the one 2xx-shaped hole (a foreign listener on the reused loopback port,
which would reproduce the misleading green-login/failed-preview shape) and L-01 for the evidence gap when login does
fail. No new way to fail a good run was found: React replaces the root element on
login (`main.login-page` → `div.shell/main.main`, `web/src/App.tsx:42` vs `:211-223`), so `state: 'detached'` is a
real detach, the form labels/role match the markup (`web/src/App.tsx:49-71`), a successful login is not rate-limited
(`internal/auth/session.go:58-71` refunds on success), and the extra `GET /auth/me` costs one request.

### (3) Secret leakage in the new failure artifact

Bootstrap token and admin password are safe today. The token is printed once as `Token: %s`
(`internal/cli/cmd_serve.go:124-128`) and is `smush_adm_` + base64url (`internal/auth/auth.go:118-124`, `:32`);
both `REDACT_SED` patterns match it — checked directly: `Token: smush_adm_AAA…01234` → `Token: [redacted]`.
Only `serve1.log` can carry it (`Bootstrap` returns `created=false` on restart, `internal/auth/tokens.go:86-93`).
The admin password never enters the log: `admin set-password` reads stdin in a separate process and its output goes
through `dump` (`scripts/e2e-preview.sh:159`), `E2E_PASS` is passed in the environment (`:193`), and neither
`innerText` nor a `type=password` screenshot reveals a typed value (`web/src/App.tsx:61-67`). The new
screenshot/page-text/console lines add nothing secret: the session cookie is `HttpOnly` so page JS and the console
cannot print it, and `consoleUrl` is only a session UUID (`internal/preview/preview.go:114`, `:214`).

Session cookie values are the gap — see M-02. Note the artifact surface did widen: `.work-e2e-preview/` is
uploaded with `if: always()` (`.github/workflows/linux-core.yml:251-257`), so failure runs now publish a server log
whose content is far less predictable than a green run's (partial requests, ERROR and panic records), and `smush
serve` logs through a plain JSON handler, not the redacting one (`internal/cli/cmd_serve.go:101` vs
`internal/obs/log.go:100`, whose `NewLogger` is used only by tests), while the panic record includes the recovered
value and a full stack (`internal/api/middleware.go:120-124`). This is the M9-002 class of issue already open in
`docs/reviews/M8-M9-review.md`.

## Findings

### L-01 — Low — Login failure still produces no screenshot, page text, or console evidence

`scripts/e2e-preview.mjs:113`, `:121-129`. The new diagnostics live only inside the session loop. If the two new
assertions fire — `signIn.waitFor` timing out because the SPA shell/asset never rendered, or `signed in but GET
/auth/me -> NNN` from a lockout 429 or a cookie that was not stored — the job prints one 300-char line plus the
copied server log, i.e. exactly the evidence-blind state this commit set out to fix, and the run now reports 10
FAILs whose first line is the real cause. Concrete scenario: someone renames the `<h1>Sign in</h1>`/label text or
breaks the login form and CI has to be diagnosed from a `Timeout 45000ms exceeded` line. Extract the block into
`dumpFailure(reason)` and call it from `check()`'s catch (or at least around `login()`).

### M-02 — Medium — `REDACT_SED` redacts the session cookie *name* and leaves the value behind

`scripts/e2e-preview.sh:23`, now reachable from the artifact on every failing run (`:47`). Reproduced with the
patterns as written (bash + `sed -E`):

```
Set-Cookie: smush_session=dGVzdA-tx_yZ0123456789abcdefghijklmnop; Path=/; HttpOnly
  -> Set-Cookie: [redacted]=dGVzdA-tx_yZ0123456789abcdefghijklmnop; Path=/; HttpOnly
{"cookie":"smush_session=deadbeef","csrfToken":"x"}  -> {"cookie":"[redacted]=deadbeef","csrfToken":"x"}
```

`smush_[A-Za-z0-9_-]*` stops at `=`, and `[Tt]oken:.*` cannot match `"csrfToken":"…"` (a quote sits between `Token`
and `:`). Session ids and CSRF tokens are unprefixed base64url(32 bytes) (`internal/auth/session.go:92`, `:97`,
`internal/auth/auth.go:128-131`), so neither pattern can ever catch them. Nothing logs request headers today
(`internal/api/middleware.go:104-111` logs method/route/status/duration/actor/requestId only), so no live credential
is in the current artifact — hence Medium rather than High. But a session cookie value is an admin credential with
the same blast radius as the bootstrap token, the diff makes an unredacted-by-default log an artifact on *failure*
runs, and the Go-side redactor that would catch these keys (`obs.secretKey`, `internal/obs/log.go:14`) is not wired
into serve. Fix in the script: add
`s/(Set-Cookie|Cookie|Authorization)[[:space:]]*[:=][[:space:]]*.*/\1: [redacted]/Ig` and
`s/"(csrf[Tt]oken|cookie|authorization)"[[:space:]]*:[[:space:]]*"[^"]*"/"\1":"[redacted]"/g`, and separately switch
`smush serve` to `obs.NewLogger(app.Err, lvl)` so the process, not the shell wrapper, is the redaction boundary.
Both additions were run against the sample lines above and behave (the JSON rule leaves sibling fields intact; the
header rule is line-greedy like the existing `[Tt]oken:` rule, so list the JSON rule first in `REDACT_SED`).

### M-03 — Medium — A failed write in the new cleanup block aborts the `EXIT` trap and orphans the server

`scripts/e2e-preview.sh:45-48`, under `set -euo pipefail` (`:14`). `[ -f "$f" ] && redact <"$f" >>"$OUT/server.log"`
succeeds when the guard fails (the missing-file and unmatched-glob cases are fine — verified: no abort, `$f` holds
the literal `serve*.log`), but when `redact`/`sed` *is* the failing last command — `$OUT` unwritable, disk full (this
repo's own guidance says the disk is nearly full), or `$OUT` removed between the `-d` test and the write — errexit
fires inside the trap. Reproduced with a mirrored trap under bash 5.3.20: `TRAP-REACHED-END` never printed, the
`kill`/`wait` (`:49-52`) and `rm -rf "$T"` (`:53`) were skipped, and exit status 7 collapsed to 1. Concrete failure:
artifact-directory pressure on a runner → the e2e job exits 1 with **no** `server.log`, the serve process keeps the
data-dir lock for a sibling job, and `$T` with the *unredacted* bootstrap token plus the redeemed CLI token survives
the run. Fix: `for f in …; do [ -f "$f" ] || continue; redact <"$f" >>"$OUT/server.log" || true; done || true`, or
wrap the whole block in `{ …; } 2>/dev/null || true` and keep `exit $rc` reachable.

### L-04 — Low — `ok()` is a status test, not a session test, on a port that was only *momentarily* free

`scripts/e2e-preview.mjs:73`, `:80-81`. `free_port` (`scripts/e2e-preview.sh:95-105`) releases the port it picks, so
another worker or job in 9400–9499 can take it before `start_server`. Any 200–299 answer to `GET /api/v1/auth/me`
from a foreign listener makes `login()` return "already signed in" and the run then dies with 9 iframe FAILs behind
a green login line — the same misleading shape as the flake being fixed, in the opposite direction. Cheap hardening:
read the body and require the expected identity (`const me = await …get(); if (me.ok()) { const j = await me.json();
if (j?.username !== user) throw new Error(`unexpected /auth/me subject …`); return; }`) — `/auth/me` returns
`adminId`/`username`/`scopes`/`session` (`internal/auth/routes.go:77-84`) — and call `me.dispose()` on the
discarded responses (`:73`, `:80`) so bodies are not held until context close.

### L-05 — Low — Failure-path `server.log` appends and never truncates, so artifacts can mix runs

`scripts/e2e-preview.sh:47` uses `>>` while the success path starts with `>` (`:208`). With the default
`E2E_OUT=$REPO/.work-e2e-preview` (`:19`), a second failing run on the same tree appends a second server's log to the
first: interleaved ports, two `server listening` records and stale `Token: [redacted]` lines presented as evidence
for the current failure. It also disagrees with the up-to-40-line `die` dump (`:34-37`). Fix: `: >"$OUT/server.log"`
inside the new block (or factor one `emit_server_log` helper used by both `:47` and `:208-209`, and move
`mkdir -p "$OUT"` up next to `mktemp -d` at `:25` so it always exists).

### L-06 — Low — Copied log is captured before the server is killed, so shutdown records are lost

`scripts/e2e-preview.sh:45-48` runs before `kill "$PID"`/`wait` (`:49-52`), and `Run` performs up to 30 s of graceful
shutdown that logs (`internal/api/server.go:39`, `:423`, plus the periodic purge warnings at `:451-455`). The
artifact therefore always stops mid-stream: the in-flight request lines and any shutdown error are exactly what would
explain a preview that died on teardown, and they are in the file that `rm -rf "$T"` deletes one line later. Fix:
move the copy after the `wait`, or copy twice (before and after).

### L-07 — Low — Console errors can be attributed to the wrong session, and good sessions' errors are dropped

`scripts/e2e-preview.mjs:58-62`, `:127`. `consoleErrors` is drained only in the failure branch, so messages emitted
while earlier *passing* sessions ran (benign 404s from a previous page load) are printed as `console:` context for the
first failing session, and errors from passing sessions are never surfaced at all. Scenario: `counter/iphone` logs a
404 for a favicon, `idea-inbox/android` is the real failure, and the evidence prints the favicon line under the
idea-inbox heading. Fix: keep a `currentLabel` alongside the array, tag each entry, and drain per session
unconditionally. `message.location().url` is available and would already say which document produced the line
(`types.d.ts:20970-20993`), but the handler keeps only `message.text()`, so iframe and shell errors are
indistinguishable in the artifact.

### N-08 — Nit — Diagnostics gate on a truthiness contract

`scripts/e2e-preview.mjs:121` relies on `openSession` returning a truthy `FrameLocator` or throwing (`:98-105`); true
today, but a future `return null` on a soft failure would print a FAIL screenshot for a passing check. Prefer
returning an explicit `{frame, error}` or gating on the recorded check result.

## Not findings (checked and clean)

`bash -n scripts/e2e-preview.sh` and `node --check scripts/e2e-preview.mjs` are both silent. The `<"$f"` stdin fix is
correct and consistent with `:208-209` (`redact` takes no argument, so `"$1"` would be ignored and it would block on
an inherited stdin) — `redact()` now has no remaining argument-taking call sites. `FAIL.png` names cannot collide with
success shots (`:122` vs `:108`), `outDir` exists (`:31`), and both screenshot and `innerText` are timeout-capped and
`catch`-guarded, so the diagnostic path cannot mask the original failure or hang the job. `page.on('console')`
is page-level, so the sandboxed preview iframe's own errors are captured too; `pageerror` is main-frame only, which is
the right split. The `for f in "$T"/serve*.log` glob is safe because `nullglob` is switched back off at `:139` before
any trap can fire, and the `[ -f ]` guard handles the literal. `local rc=$?` is captured first, so the bookkeeping in
the trap itself cannot lose the original status (an aborted trap still reports 1, per M-03). The `if: always()` upload
(`.github/workflows/linux-core.yml:251-257`) means green runs already carried `server.log`; nothing in this diff
makes an existing leak worse except the failure-run widening noted under (3).

## Recommended order

M-03 (make the cleanup block non-fatal) and M-02 (cookie/CSRF patterns) before this evidence is trusted in CI; L-01
(login diagnostics) and L-05/L-06 (truncate, copy after kill) next; L-04, L-07, N-08 as cleanups. No change to the
login logic itself is requested.
