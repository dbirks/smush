# M1/M2 Core Packages Security & Correctness Review (T-03)

- **Reviewer:** Independent review worker (T-03)
- **Baseline commit:** `6301937` (`HEAD -> main`)
- **Scope:** `internal/store`, `internal/config`, `internal/objects`, `internal/audit`, `internal/build`, `internal/providers`, `internal/appconfig`, `internal/permissions`, `internal/backend/oci`, `internal/api`, `internal/web`, `internal/cli` (`root`, `output`, `exit`, `client`, `cmd_serve`, `cmd_admin`, `cmd_doctor`, `cmd_login`, `cmd_version`), `web/`, `packages/preview`.
- **Specifications checked:** `docs/ARCHITECTURE.md`, `docs/THREAT-MODEL.md`, and `SMUSH_IMPLEMENTATION_SPEC.md` (`S-01`..`S-04`, `SEC-01`..`SEC-04`, `B-02`, `PKG-04`, `BE-03`, `CFG-01`, `V-03`, `SDK-03`, `W-02`, `CLI-01`, `API-01`, `O-01`, `T-03`).

## Test & Static Analysis Summary

| Check | Outcome | Notes |
|---|---|---|
| `go vet ./...` | 1 out-of-scope compile error | `internal/backend/wasm/guest.go:72` (`classifyGuestFault` arg count; in-flight worker edit outside scope). All in-scope packages vetted cleanly. |
| `go test -race -count=1 ./internal/{store,config,objects,audit,build,providers,appconfig,permissions,backend/oci,api,web,cli}/...` | Pass (11 packages ok, `internal/web` `[no test files]`) | `internal/backend/oci` integration test (`//go:build oci`) not run without build tag/podman. |
| `pnpm --filter @smush/web test` | Pass (1 file, 4 tests) | Tests mock `fetch`, which masked `M1-R-001`. |
| `pnpm --filter @smush/preview test` | Pass (5 files, 22 tests) | Covers protocol, providers, debug, renderer, and QuickJS-NG VM limits. |

## Severity Summary

- **Critical:** 1 (`M1-R-001`)
- **High:** 4 (`M1-R-002` .. `M1-R-005`)
- **Medium:** 7 (`M1-R-006` .. `M1-R-012`)
- **Low:** 5 (`M1-R-013` .. `M1-R-017`)

---

## Findings

### M1-R-001 (Critical): Web console calls `/api/v1/auth/*` while server mounts `/auth/*` at root, and CSRF token is lost on reload

- **Locations:**
  - `web/src/api/client.ts:1-18`
  - `web/src/App.tsx:7-8`
  - `web/vite.config.ts:4`
  - `internal/auth/routes.go:17-22, 64-83`
  - `internal/api/wire.go:78-81`
- **Description:**
  1. `web/src/api/client.ts:10` prepends `/api/v1` to every path (`fetch(\`/api/v1${path}\`, ...)`), so `web/src/App.tsx:7-8` calls `/api/v1/auth/login`, `/api/v1/auth/me`, and `/api/v1/auth/logout`. However, `internal/auth/routes.go:17-22` sets `Root: true` on `/auth/login`, `/auth/logout`, `/auth/me`, `/admin/tokens`, and `/admin/tokens/{id}/revoke`, causing `internal/api/wire.go:79-81` to mount them at root (`/auth/*`), not under `/api/v1`. In dev mode, `web/vite.config.ts:4` also only proxies `/api` and `/healthz`, omitting `/auth`.
  2. `web/src/api/client.ts:1` keeps `csrfToken` only in module-level JS memory and `App.tsx:8` expects `GET /auth/me` to return `csrfToken`, but `handleMe` (`internal/auth/routes.go:77-82`) does not return `csrfToken`. Reloading the console loses `csrfToken`, breaking all subsequent cookie-authenticated unsafe requests (`POST`).
- **Reproduction / Failing Scenario:**
  Run `smush serve`, open the console at `http://127.0.0.1:8080/`, and inspect network calls. `GET /api/v1/auth/me` returns `404 NOT_FOUND` (`notFoundAPIHandler`), and `POST /api/v1/auth/login` returns `404 NOT_FOUND`. Even if paths are aligned, refreshing an authenticated tab leaves `csrfToken === ""`, causing `POST /auth/logout` or device approve/revoke calls to fail with `403 FORBIDDEN`.
- **Suggested Fix:**
  Align the route contract across `internal/auth/routes.go`, `web/`, and `internal/cli` (either mount `/auth/*` and `/admin/tokens*` under `/api/v1` per `API-01`, or give `web/src/api/client.ts` and `vite.config.ts` explicit root-path support for `/auth/*`). When `actor.Session` is true, return the session's `csrfToken` from `handleMe` (or issue a fresh CSRF token / double-submit cookie readable by JS) so reloads preserve CSRF state.

---

### M1-R-002 (High): Any authenticated device can invoke any LLM/STT provider for any app without a deployment or capability grant

- **Locations:**
  - `internal/providers/routes.go:46-95`
  - `internal/api/middleware.go:270-288`
  - `internal/httpx/httpx.go:113-126`
- **Description:**
  `POST /api/v1/providers/{alias}/chat` and `POST /api/v1/providers/{alias}/transcribe` use `Auth: httpx.AuthAny, Scope: "dev"` and take the app ID via query parameter `?app=<id>` (`providers/routes.go:87`). `api/middleware.go:270` (`hasAppIDParam`) only checks `requireDeviceDeployment` on routes whose pattern begins with `/apps/{id}`. `providers/routes.go:91` instead calls `actor.AllowsApp(app)`, which returns `true` whenever `len(a.AppIDs) == 0` (`httpx.go:117`)—which is always true for every `ActorDevice`. Neither `providers/routes.go` nor `providers/service.go` checks `permissions.Service.Authorize` for `ai.chat` / `voice.*` grants (`SEC-03`, `V-03`).
- **Reproduction / Failing Scenario:**
  A paired device with no deployments and no `ai` or `voice` grants sends `POST /api/v1/providers/my-llm/chat?app=nonexistent-or-other-app` using its DPoP access token. `authorizeRoute` permits it, `AllowsApp` returns `true`, and `Service.Chat` injects the Vault API key and bills/executes the upstream LLM request.
- **Suggested Fix:**
  Enforce device deployment checks (either mount under `/apps/{id}/...` or verify deployment in `providers`) and call `permissions.Service.Authorize` for the appropriate capability (`ai.chat` / `voice.*`) when `actor.Kind == httpx.ActorDevice` (or for app-scoped invocations).

---

### M1-R-003 (High): `internal/build` allows project-root escape via relative imports (`../`), symlinks, and `backend.entry`

- **Locations:**
  - `internal/build/policy.go:55, 76-123`
  - `internal/build/bundle.go:68-75, 156-163`
  - `internal/build/project.go:182-220`
  - `internal/build/smush-toml.schema.json:25`
- **Description:**
  1. `LoadProject` validates `inside(root, real)` for `entry`, `config_schema`, and `storage.collections`, but never validates `backend.entry`. `smush-toml.schema.json:25` defines `backend.entry` only as `"type": "string"`, and `BundleBackend` (`bundle.go:72`) formats it unescaped with `\"./%s\"`, allowing `../` escapes outside `p.Dir` and quote injection into the generated entry source.
  2. `policyPlugin` (`policy.go:55, 97-103`) only intercepts absolute paths (`^/`). Relative imports such as `../../outside.ts` and symlinks inside `p.Dir` pointing outside `p.Dir` bypass `policyFilter` and are bundled by esbuild without any `inside(p.Dir, realPath)` check on resolved paths or `mf.Inputs`.
- **Reproduction / Failing Scenario:**
  In a valid project, add `import x from "../../testdata/outside.ts"; export default x;` to `src/main.ts` (or symlink `src/leak.ts` to a file outside the project), or set `[backend] kind = "wasm-js", entry = "../outside.ts"`. `LoadProject` and `Bundle` / `BundleBackend` succeed and embed the external file's contents in `Result.Bundle`.
- **Suggested Fix:**
  Apply the same filename pattern and `EvalSymlinks` + `inside(root, ...)` check to `backend.entry` in `LoadProject` (and format with `%q` in `BundleBackend`). In `bundle.go` / `policyPlugin`, resolve every non-virtual input path in `mf.Inputs` (and/or in `OnResolve` for relative paths) via `filepath.EvalSymlinks` and reject any file where `!inside(p.Dir, real)`.

---

### M1-R-004 (High): Preview frame accepts `postMessage` commands (including `debug eval`) from any parent origin and lacks `frame-ancestors`

- **Locations:**
  - `packages/preview/src/frame.ts:100, 195-202, 244`
  - `internal/web/embed.go:119-131, 165-178`
- **Description:**
  `docs/ARCHITECTURE.md §9` requires `postMessage` origin checks on both sides and CSP `connect-src 'none'`.
  1. `frame.ts:195-202` checks `event.source !== window.parent` but never validates `event.origin` against an expected admin origin; it accepts `load`, `sim`, `event`, `reset`, and `debug` (including `eval`) from any parent origin and overwrites `parentTargetOrigin = event.origin`. `parentTargetOrigin` also starts as `"*"` (`frame.ts:100`), broadcasting `{ t: "ready" }` (`frame.ts:244`) to any ancestor.
  2. `PreviewHandler` (`internal/web/embed.go:123-130`) sets neither `frame-ancestors` in CSP nor `X-Frame-Options`, so any untrusted website can frame `http://127.0.0.1:8081/` and drive the preview runtime. Additionally, `previewCSP` (`embed.go:175`) sets `connect-src 'self' <previewOrigin>` rather than `'none'`.
- **Reproduction / Failing Scenario:**
  An attacker webpage opened by the developer embeds `<iframe src="http://127.0.0.1:8081/">`, waits for `{ t: "ready" }` (sent with `targetOrigin = "*"`), and posts `{ t: "load", profile: "watch", bundle: "..." }` or `{ t: "debug", id: "1", command: "eval", args: { code: "1+1" } }`. `frame.ts` executes it and posts results back to the attacker origin.
- **Suggested Fix:**
  Pass the expected admin origin to `PreviewHandler` / preview frame (e.g., via query/config or `frame-ancestors <adminOrigin>` in CSP), reject any `MessageEvent` whose `event.origin` does not match the configured admin origin (or expected parent origin), and avoid `targetOrigin = "*"` for `ready` / responses unless explicitly running in opaque-origin mode with verified `frame-ancestors`.

---

### M1-R-005 (High): `InstallDeps` ignores `AllowNetwork: false`, and `CheckDeps` / `lockfilePackages` miss registry/script bypasses

- **Locations:**
  - `internal/build/deps.go:49-125, 166-206`
  - `internal/build/bundle.go:289-314`
- **Description:**
  1. `DepsOptions.AllowNetwork` (`deps.go:23`) is never read by `InstallDeps`: even with `AllowNetwork: false`, `InstallDeps` runs `pnpm install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false` without `--offline`, permitting network registry fetches without separate approval (`PKG-04`, `B-02`). (`DepsOptions.Locked` is likewise ignored.)
  2. `CheckDeps` (`deps.go:49-125`) checks only `dependencies` and `devDependencies` (ignoring `optionalDependencies`, `peerDependencies`, `pnpm.overrides`, and `resolutions`), ignores `link:` specs and symlinks under `file:`, misses scoped registry overrides (`@scope:registry=...`) and proxy/auth keys in `.npmrc`, and does not reject `.pnpmfile.cjs` (which pnpm executes even with `--ignore-scripts`).
  3. `lockfilePackages` (`bundle.go:289-314`) scans `pnpm-lock.yaml` by 2-space indentation without YAML section tracking (`snapshots:`/`packages:`) or quote stripping, so arbitrary 2-space keys anywhere in `pnpm-lock.yaml` are treated as allowed packages while YAML-quoted scoped keys (`'@scope/pkg@1.0.0':`) are not normalized.
- **Reproduction / Failing Scenario:**
  An app with `.npmrc` containing `@evil:registry=https://evil.example/` or `optionalDependencies: {"x": "git+https://..."}` passes `CheckDeps(dir)`, and `InstallDeps(ctx, dir, DepsOptions{AllowNetwork: false})` invokes `pnpm` online against the unapproved source.
- **Suggested Fix:**
  Add `--offline` when `!o.AllowNetwork`. Extend `CheckDeps` to inspect all dependency/override maps in `package.json`, reject `link:`/`workspace:` and symlinked `file:` escapes, reject `.pnpmfile.cjs`, reject all `*registry` (unless equal to `approvedRegistry`) and proxy/script settings in `.npmrc`, and parse `pnpm-lock.yaml` with a YAML parser.

---

### M1-R-006 (Medium): `smush login --token-stdin` requests `/api/v1/auth/me` instead of `/auth/me`

- **Locations:**
  - `internal/cli/cmd_login.go:56`
  - `internal/cli/client.go:35`
  - `internal/auth/routes.go:19`
- **Description:**
  `Client.Do` always prepends `/api/v1` (`client.go:35`). `cmd_login.go:56` calls `c.Do(cmd.Context(), "GET", "/auth/me", nil, nil)` to verify the token, hitting `/api/v1/auth/me`. Because `auth.Routes()` marks `/auth/me` with `Root: true`, the server serves it only at `/auth/me`.
- **Reproduction / Failing Scenario:**
  Pipe a valid `smush_adm_...` token into `smush login --token-stdin` against `smush serve`; the CLI fails with exit code `5` (`NOT_FOUND`).
- **Suggested Fix:**
  Unify the route prefix with `M1-R-001` so `/auth/me` (or `/api/v1/auth/me`) matches across server, CLI, and web console.

---

### M1-R-007 (Medium): TOCTOU race between `objects.Store.Put` and `GC` can leave a dangling DB row with a missing file

- **Locations:**
  - `internal/objects/objects.go:168-195`
  - `internal/objects/gc.go:153-172`
- **Description:**
  `deleteObject` (`gc.go:157-170`) deletes the `objects` row (`refcount = 0`) and then unlinks the file on disk (`os.Remove(s.Path(hash))`) without synchronization against `Put`. If a concurrent `Put` of the same bytes reaches `os.Stat(final)` (`objects.go:168`) before `GC` calls `os.Remove`, `Put` sees `err == nil`, skips `os.Rename`, and inserts the `objects` row—after which `GC` deletes the underlying file.
- **Reproduction / Failing Scenario:**
  Concurrently run `GC(ctx, 0, nil, false)` on an expired unreferenced object and `Put` with identical content. `Put` returns success, `Ref` succeeds, and subsequent `Open(ctx, hash)` returns `NOT_FOUND`.
- **Suggested Fix:**
  Coordinate `Put` publish/DB-insert and `GC` `deleteObject` with a store mutex (or per-hash lock) so `GC` cannot unlink a path after `Put` has observed/reused it.

---

### M1-R-008 (Medium): Non-atomic version allocation in `appconfig.Service.Set` permits duplicate version numbers

- **Locations:**
  - `internal/appconfig/service.go:152-197`
  - `internal/store/migrations/001_init.sql:213-222`
- **Description:**
  `Service.Set` opens a `DEFERRED` SQLite transaction (`s.db.BeginTx`), reads `SELECT COALESCE(MAX(version),0) FROM app_configs WHERE app_id=?`, and inserts `max + 1`. Because `app_configs` has no `UNIQUE (app_id, version)` constraint and `DEFERRED` transactions do not acquire a write lock on `SELECT`, two concurrent `Set` calls compute and insert the same `version`. Subsequent `latest()` (`ORDER BY version DESC LIMIT 1`) and `Rollback()` (`WHERE ... AND version=?`) become ambiguous.
- **Reproduction / Failing Scenario:**
  Two concurrent `POST /api/v1/apps/{id}/config` calls on an app with no prior versions both read `max = 0` and both commit `version = 1`.
- **Suggested Fix:**
  Add a `UNIQUE (app_id, version)` index via a new migration and retry on busy/conflict, or acquire an immediate write lock (`BEGIN IMMEDIATE`) / serialize `Set` per app.

---

### M1-R-009 (Medium): `PreviewHost.getPermissionState` defaults ungranted capabilities to `"granted"` instead of default-deny

- **Locations:**
  - `packages/preview/src/host.ts:106-121`
- **Description:**
  Per `SEC-03`, capability authorization is default-deny (intersection of requested capabilities and grants). In `host.ts:117-120`, even when `manifest.grants` is specified, any capability not present in `manifest.grants` falls through to `return "granted"` at line 120.
- **Reproduction / Failing Scenario:**
  Configure `host.configure({ profile: "watch", manifest: { grants: [] }, fixtures: { ai: { chat: "ok" } } })` and invoke `ai.chat`; `getPermissionState("ai.chat")` returns `"granted"` and the call succeeds instead of returning `DENIED`.
- **Suggested Fix:**
  When `manifest.grants` is present (and ideally whenever a method has a non-null `grant` not overridden by `sim.permissions` or `permissionOverrides`), return `"denied"` (or `"prompt"`) if not listed in `manifest.grants`.

---

### M1-R-010 (Medium): `config.Server.Validate()` omits TLS/loopback check for `preview_listen`, and `cli` `PersistentPreRunE` ignores TLS/wildcard listen

- **Locations:**
  - `internal/config/config.go:91-120`
  - `internal/cli/root.go:34-50`
- **Description:**
  1. `Server.Validate()` (`config.go:116`) validates `!loopbackHost(host) && !tls && !s.DevInsecureHTTP` only for `listen`, allowing `preview_listen = "0.0.0.0:8081"` alongside `listen = "127.0.0.1:8080"` without TLS or `DevInsecureHTTP`.
  2. `root.go:44-47` builds `app.Server = "http://" + cfg.Listen` when `PublicURL` is empty, ignoring `cfg.TLSCert != ""` (producing `http://` instead of `https://`) and wildcard `0.0.0.0`/`::` (unlike `dashboardURLForServer` in `cmd_serve.go:192-209`).
- **Reproduction / Failing Scenario:**
  Configure `listen = "0.0.0.0:8443"`, `tls_cert`/`tls_key` with no `public_url`: CLI commands derive `http://0.0.0.0:8443`. Or run `smush serve --preview-listen 0.0.0.0:8081`: `Validate()` passes and exposes preview on all interfaces in cleartext.
- **Suggested Fix:**
  Validate `preview_listen` with the same loopback/TLS/`DevInsecureHTTP` rule in `Server.Validate()`, and reuse `dashboardURLForServer(cfg)` in `root.go`.

---

### M1-R-011 (Medium): `smush admin set-password` opens and mutates SQLite without acquiring `config.Lock`

- **Locations:**
  - `internal/cli/cmd_admin.go:43-56`
- **Description:**
  `S-02` and `CLI-01` require the single-writer instance lock for offline maintenance that directly touches the DB. `smush admin set-password` calls `store.Open` directly without `config.Lock(paths)`, so it can run `Migrate` and mutate `administrators` concurrently with a running `smush serve` process.
- **Reproduction / Failing Scenario:**
  Run `smush serve` in one terminal and `smush admin set-password` in another against the same `SMUSH_HOME`; `set-password` ignores `smush.lock` and modifies `smush.db` directly.
- **Suggested Fix:**
  Acquire `config.Lock(paths)` before `store.Open` in `cmd_admin.go` (returning `ErrLocked` / conflict if a server is running), or route password changes through the authenticated admin API when the server is online.

---

### M1-R-012 (Medium): `internal/cli` returns exit code `1` for some Cobra usage errors and passes unvalidated URLs to browser opener

- **Locations:**
  - `internal/cli/root.go:86-100`
  - `internal/cli/cmd_serve.go:157-170, 220-234`
  - `internal/cli/cmd_doctor.go:11-23`
- **Description:**
  1. `Execute()` (`root.go:95`) only maps `strings.HasPrefix(err.Error(), "unknown command ")` to usage exit code `2`; other Cobra usage errors (such as missing required flags) fall through to exit code `1` (`CLI-01`).
  2. `smush dashboard` (`cmd_serve.go:158-167`) passes `app.Server` directly to `openBrowserIfAvailable` (`exec.Command("xdg-open", targetURL)` / `open` / `rundll32`) without checking that the URL scheme is `http` or `https` or does not begin with `-`.
  3. (Minor) `cmd_doctor.go:13-22` always exits `0` even if checks report `"fail"`, and omits `Assets: web.HasDistAssets` (unlike `internal/api/info.go:88`).
- **Reproduction / Failing Scenario:**
  Run `smush dashboard --server file:///etc/passwd` when `DISPLAY` is set: `xdg-open` is executed with `file:///etc/passwd`.
- **Suggested Fix:**
  Classify Cobra flag/argument errors consistently as exit code `2`, validate `http`/`https` schemes in `openBrowserIfAvailable`, and wire `web.HasDistAssets` in `cmd_doctor.go`.

---

### M1-R-013 (Low): `internal/backend/oci` holds mutex across subprocess calls, leaks container on port-parse failure, uses default HTTP proxy env, and loses state on restart

- **Locations:**
  - `internal/backend/oci/driver.go:141, 150-178, 206-236`
  - `internal/backend/oci/http.go:29-31, 76-85`
- **Description:**
  1. `Driver.Start` (`driver.go:150-178`) holds `d.mu.Lock()` across `podman` subprocess calls and fails to run `podman rm -f` if `strconv.ParseUint` fails at line 174 (unlike lines 166 and 171).
  2. `d.deployments` is purely in-memory, so a server restart orphans running containers/networks (`Stop`/`Logs`/`Cleanup`/`Invoke` cannot find them). `Logs()` (`driver.go:218-235`) also iterates `d.deployments` in random Go map order across generations before slicing.
  3. `http.go:30, 84` uses `http.DefaultTransport` (honoring `HTTP_PROXY` env vars for `127.0.0.1`) and forwards all `req.Headers` except `Content-Type` and `Host` (allowing `Authorization`/`Cookie` forwarding if passed). `--tmpfs /tmp:rw,size=64m` (`driver.go:141`) omits `noexec,nosuid,nodev`.
- **Reproduction / Failing Scenario:**
  With `HTTP_PROXY=http://127.0.0.1:1` in the server environment, `Health` and `Invoke` to the container's `127.0.0.1:<port>` fail via the proxy.
- **Suggested Fix:**
  Drop `d.mu` during `podman` CLI calls, remove the container on `ParseUint` error, reconcile state via `podman ps --filter label=smush.app=...`, use a transport with `Proxy: nil`, strip `Authorization`/`Cookie` headers in `Invoke`, and add `noexec,nosuid,nodev` to `--tmpfs`.

---

### M1-R-014 (Low): Preview frame falls back to main-thread QuickJS execution inside opaque sandboxed iframes

- **Locations:**
  - `packages/preview/src/frame.ts:29-66`
  - `packages/preview/src/vm.ts:15`
  - `packages/preview/src/render/renderer.ts:406-410`
- **Description:**
  Under `<iframe sandbox="allow-scripts">` (`window.origin === "null"`, per `docs/ARCHITECTURE.md §9`), Chromium blocks module Web Workers, so `frame.ts:33` falls back to `mode: "main-thread"`. Guest JS evaluation (`EVAL_SLICE_MS = 2000`) runs on the iframe's main UI thread rather than a Worker (`docs/ARCHITECTURE.md §7`). Additionally, `renderer.ts:406` allows any `data:` URI in `Image` `img.src` rather than restricting to raster `data:image/*` MIME types.
- **Reproduction / Failing Scenario:**
  Load an app with a `while (true) {}` initialization bug into an opaque sandboxed preview iframe; the preview frame UI becomes unresponsive for 2 seconds until the interrupt handler fires.
- **Suggested Fix:**
  Document the opaque-origin main-thread fallback in `docs/ARCHITECTURE.md §9` (or construct a Worker under a compatible CSP/origin model) and narrow `Image` `data:` URIs to safe raster image types.

---

### M1-R-015 (Low): `permissions.SyncGrants` and `decide` omit grant `constraints`

- **Locations:**
  - `internal/permissions/grants.go:142-192, 230-243`
- **Description:**
  `Grant.Constraints` (`{maxRate, maxBytes, ...}`) is stored in the `grants` table, but `SyncGrants` (`grants.go:240`) returns only `{capability, decision, expiresAt}` and `decide()` (`grants.go:142-192`) does not surface constraints in `Decision`.
- **Reproduction / Failing Scenario:**
  Grant a capability with `constraints: {"maxRate": 2}` and call `SyncGrants`; the returned slice omits `constraints`.
- **Suggested Fix:**
  Include non-empty `constraints` in `SyncGrants` and `Decision` so server and device enforcement can apply them.

---

### M1-R-016 (Low): `store.Migrate` race without external lock & raw SQLite FK errors on `appconfig`/`permissions`

- **Locations:**
  - `internal/store/migrate.go:57-104`
  - `internal/appconfig/service.go:191-194`
  - `internal/permissions/grants.go:73-76`
- **Description:**
  `store.Migrate` reads `appliedVersions` before entering `Tx` (`DEFERRED`), so two concurrent `Open` calls without `config.Lock` can race on initial schema creation. Separately, `appconfig.Service.Set` and `permissions.Service.Grant` pass raw SQLite foreign-key errors (e.g., unknown `device_id` or `app_id`) straight through to `httpx.WriteError`, returning `500 INTERNAL` instead of `404 NOT_FOUND` or `400 INVALID_ARGUMENT`.
- **Reproduction / Failing Scenario:**
  Call `POST /api/v1/admin/grants` with a nonexistent `deviceId`; SQLite FK failure yields HTTP `500 INTERNAL`.
- **Suggested Fix:**
  Check referenced `app_id`/`device_id` existence (or translate FK errors into `NOT_FOUND`/`INVALID_ARGUMENT`) and use `BEGIN IMMEDIATE` in `Migrate`.

---

### M1-R-017 (Low): `providers.Registry` allows plain `http://` BaseURL with Vault secret injection when `allowPrivate` is false

- **Locations:**
  - `internal/providers/registry.go:41-59`
  - `internal/providers/service.go:92-101`
- **Description:**
  `normalizeBaseURL` permits both `http` and `https` regardless of `allowPrivate`, and `Service.request` sends `Authorization: Bearer <secret>` over plain `http://` even to non-private internet hosts.
- **Reproduction / Failing Scenario:**
  Register an OpenAI provider with `baseUrl: "http://api.example.com"`, `secretName: "openai_key"`, and `allowPrivate: false`; `Service.Chat` transmits the Vault secret in cleartext over the public network.
- **Suggested Fix:**
  Require `https://` for `openai` providers unless `allowPrivate` (or an explicit `allowInsecureHTTP` option for LAN/loopback providers) is enabled.

---

## Verified OK

- **SQLite configuration & migrations (`internal/store`):** DSN applies `journal_mode=WAL`, `foreign_keys=1`, `busy_timeout=5000`, `synchronous=NORMAL` to every pooled connection; DB files/dirs are created with `0700`/`0600` permissions; downgrade guard (`ErrUnknownMigration`) refuses DBs migrated by newer builds; `audit_events` update/delete triggers enforce append-only behavior; `EnsureServer` converges on a single stable `serverId`.
- **Paths, server config & instance lock (`internal/config`):** `SMUSH_HOME`, `~`, XDG, macOS, and Windows paths resolve cleanly; `Paths.Ensure` sets `0700`; `LoadServer` rejects unknown TOML keys; `Lock` uses non-blocking `flock(2)` (`0600`) on Unix and `O_CREATE|O_EXCL` fallback elsewhere.
- **Content-addressed object store (`internal/objects`):** Streaming `Put` enforces `MaxObjectBytes` (`QUOTA`), writes `0600` temp files in `tmp/`, fsyncs file and bucket dir before committing SQLite rows, validates `^sha256:[0-9a-f]{64}$` everywhere (preventing path traversal), and `Verify` detects on-disk tampering.
- **Audit log & redaction (`internal/audit`):** All queries use parameterized `?` placeholders against fixed column names (no SQLi); `Redact` deep-clones and redacts sensitive keys (`secret`, `token`, `password`, `authorization`, `cookie`, `key`, `phrase`, `code`, `audio`, `prompt`, `dpop`), `smush_adm_` tokens, Bearer headers, PEM blocks, and long hex/base64url blobs; pagination is cursor-based and capped at 100.
- **Providers SSRF & secret hygiene (`internal/providers`):** `Service.client` uses `connections.SafeTransport` (proxy disabled, metadata/link-local/CGNAT blocked even with `allowPrivate`), disables redirects (`http.ErrUseLastResponse`), enforces 1 MiB response and 10 MiB audio limits, validates audio MIME vs extension, and maps 401/403/429/5xx without echoing upstream bodies or Vault secrets.
- **App config isolation & secret aliasing (`internal/appconfig`):** Schema validator restricts JSON Schema to an explicit allowlisted keyword set (`$ref` rejected), enforces opaque alias format on `x-smush-secret` fields and strips them from `values` into `aliases`, enforces `defaults -> app -> device` precedence, and isolates apps.
- **Permissions registry & fail-closed matrix (`internal/permissions`):** Embedded registry validates all 53 methods across 19 namespaces; unknown methods (`UNAVAILABLE`), incompatible versions (`INCOMPATIBLE`), unsupported targets, unrequested capabilities, expired/revoked grants, and explicit `deny` overrides all fail closed (`DENIED`) and audit denials; sensitive capabilities require `confirm: true`.
- **OCI container hardening (`internal/backend/oci`):** Validates rootless Podman before use (`UNAVAILABLE` otherwise), enforces `@sha256:<64 hex>` digest pinning and UUIDv4/v7 app IDs, sets `--pull=never --read-only --cap-drop=all --security-opt=no-new-privileges --user 65534:65534 --pids-limit 128` with per-app `--internal` network and `127.0.0.1` loopback port binding, and validates JSON request/response sizes and paths.
- **API middleware (`internal/api`):** Sets `X-Request-Id`, panic recovery, structured `slog` access logs without credentials/bodies, `MaxBytesReader` body limits (`QUOTA`), strict admin security headers (`X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, no CORS on admin origin), loopback-only `/api/v1/auth/bootstrap`, scope checks, and `/apps/{id}` IDOR checks for devices and app-scoped tokens.
- **Web console (`web/`):** React JSX text-only rendering with no `dangerouslySetInnerHTML`, `eval`, or unsafe `href` attributes; explicit confirmation-word dialog for device revocation.
- **Preview VM & protocol validation (`packages/preview`):** QuickJS-NG VM exposes only `__smushHost.{post,now}`, bounded `console`, and `setTimeout`/`clearTimeout` (max 256 pending timers), enforces memory limits (16 MiB watch / 32 MiB phone), 512 KiB stack, 1 MiB message size, NaN/Infinity/cycle checks, execution interrupt slices, UI tree schema/depth/node limits, and runs `debug eval` in a separate no-bridge QuickJS context.

---

## Not Reviewed

- **Out-of-scope Go packages (including mid-edit packages):** `internal/auth` (read only to verify `api` and `web` route/session integration), `internal/connections` (read-only reference via `providers`), `internal/backend/wasm` (failed `go vet` during review), `internal/devices`, `internal/pairing`, `internal/registry`, `internal/releases`, `internal/jobs`, `internal/vault`, `internal/snapshots`, `internal/preview`, `internal/debug`, `internal/doctor`, `internal/scaffold`, `internal/skills`.
- **Out-of-scope TypeScript & native code:** `packages/{protocol,react,runtime,sdk,ui,server,client,testing,create-app}`, `clients/apple`, `clients/android`.
- **Live runtime / hardware / Podman OCI execution:** `internal/backend/oci` `//go:build oci` integration test, live browser E2E (`web/e2e` Playwright), and live `smush serve` manual interaction were not executed in this review.
