# Audit: do API error responses leak internals? (2026-12, read-only audit)

Scope: `internal/httpx` (the `Problem` vocabulary + `WriteError`) and every handler reachable through
`internal/api` (`server.go`, `wire.go`, `middleware.go`, `info.go` plus the route groups it mounts:
auth, vault, connections, providers, appconfig, jobs, permissions, snapshots, pairing, devices,
registry, releases, backend, preview, debugsess, audit, obs). No code was changed.

## Baseline that already holds

* `httpx.WriteError` (`internal/httpx/httpx.go:211-226`) is the single render point. A non-`*Problem`
  error is logged with its request id and rendered as `INTERNAL` / `"internal error"` — raw driver,
  filesystem and exec text never reaches a body **unless a handler wrapped it into a `Problem` first**.
* Panic recovery (`internal/api/middleware.go:113-128`) logs `debug.Stack()` and writes only
  `{"error":{"code":"INTERNAL","message":"internal error"}}`. No stack trace is ever written to a body
  (`debug.Stack`/`runtime.Stack` appear exactly once in non-test code, in the log call).
* `/readyz` (`internal/api/info.go:31-62`) reports fixed reason strings, never the `Ping`/query error.
  `/info` returns id/version/tls-bool only. `/doctor` echoes filesystem paths and key-file modes but is
  `AuthAdmin` + scope `admin` — operator-facing by design, not a leak.
* `/auth/login` (`internal/auth/session.go:63-107`) answers both unknown username and wrong password with
  the identical `UNAUTHENTICATED "invalid credentials"`, and the rate-limit/`QUOTA` check runs *before*
  the user lookup, so lockout messages do not distinguish users either. No message-level enumeration.
* No route returns a vault secret value (`internal/vault/routes.go:11-19`); the connections broker scrubs
  the injected secret from response headers and never includes it, the URL query, or request headers in
  any error (`internal/connections/broker.go:199-250`); provider calls answer with fixed strings, never
  the upstream body (`internal/providers/service.go:92-130`).

Gap: **no test asserts any of the negative properties.** Every error assertion in the suite checks a
`code` (or a message fragment a handler deliberately chose); none asserts "body must not contain
paths / SQL / driver text". See *Tests* below.

## Findings

Severity: **high** = untrusted-caller-visible internals; **medium** = authenticated-caller-visible
internals or enumeration oracle; **low** = cosmetic / status-code or hygiene issue.

| file:line | what leaks | sev | suggested fix |
|---|---|---|---|
| `internal/vault/masterkey.go:50-56` + `internal/vault/vault.go:103-106` | `ErrKeyMissing.Error()` embeds the master-key **file path** and `Unwrap()` returns a `*httpx.Problem`, so `errors.As` in `WriteError` renders that message verbatim. `vault.go:105` deliberately returns the raw `*ErrKeyMissing`, so a device/admin call that resolves a secret whose key version is gone (connections broker, providers, backend config) gets `500 {"code":"FAILED_PRECONDITION","message":"restore master key version N from backup into /var/lib/smush/keys/master.key"}`. Two bugs at once: absolute path disclosure **and** an unknown code that falls through `httpx.Status`'s default → 500 for what is a precondition failure. | high | Delete the `Unwrap`→`Problem` trick; return a Problem built from version only (drop `Path`) with a mapped code (`CodeUnavailable`/`CodeIncompatible`). Keep `Path` on the error type for logs/CLI only. |
| `internal/store/errors.go:40,46,50,55,57,59` (`MapError`) | Raw SQLite driver text is copied into `Problem.Message` (`"...: %s", msg`), so clients see `FOREIGN KEY constraint failed`, `UNIQUE constraint failed: <table>.<column>`, `NOT NULL`/`CHECK` constraint names, and `store:`/migration prefixes. Applied to everything returned from `store.Tx` (`internal/store/store.go:150,163,166`) and thus reachable from auth, pairing, devices, permissions and snapshots handlers. The doc comment calls this deliberate for operators, but the same body goes to device tokens. Internal pattern-matching (`internal/jobs`, `internal/devices`, `internal/idempotency:109`) only needs the wrapped error, not the client message. | high | Keep the code mapping, move the driver text to `slog` (with request id) and to `Details.constraint` only on admin-scoped responses; client message should name the operation, not the schema. At minimum truncate + strip `internal/…` and `store:` prefixes. |
| `internal/releases/*` — `deploy.go:130,158,163,168,175,181,192,202,206,215,230,235,238,326,338,361-427,526,547`; `generations.go:92,97,106,112,151,167,170,198,210,234,238,314`; `sync.go:262,274,286,561,569,577,590` | ~40 `httpx.Errorf(CodeInternal, "…: %v", err)` on DB, object-store and JSON-decode errors, on **device-facing** routes (`/releases/sync`, deploy/ack). SQL text, `objects: stat /…/sha256/…` paths and stored-manifest decode errors are echoed in 500 bodies. | high | Replace with a fixed message + `slog` of the real error (mirrors `WriteError`'s own behaviour); let non-Problem errors fall through so `WriteError` sanitises them. `sync.go:561,569,577` also mislabel SQL failures as `"objects: deployments:"`. |
| `internal/releases/signing.go:146,155,166,198,264,268,422,435,443,446,468,471,484,487,491,482` | `CodeInternal` Problems embedding `%v` of filesystem/SQL errors plus key-file mode (`"key file mode %o is group/world readable"`), `signing_keys` column names and "corrupt key file". Discloses the signing-key layout and paths on 500s. | medium | Fixed message to clients; details (path, mode, column) to logs and to admin-only `/admin` diagnostics. |
| `internal/registry/apps.go:100,120,165,177,195,212,297` | `httpx.Errorf(CodeInternal, "registry: %v", err)` and friends → raw SQL/driver text on admin+device app routes. | medium | Same pattern: log, return fixed message. |
| `internal/jobs/worker.go:358-368` (`toProblem`) | Any non-Problem job-handler error becomes `Problem{Message: err.Error()}` and is persisted, then served by `internal/jobs/routes.go:40,55` to admins **and** to the owning device. Raw DB/FS/exec text from host-side job paths leaks. `jobs/queue.go:254,319` add `%v` of JSON/canonicalisation errors on the enqueue route. | medium | In `toProblem`, keep the raw error in the log and set a generic message; add an allow-list of handler-produced Problems (guest messages already arrive as Problems). |
| `internal/pairing/qr.go:57,114,124,128` | `CodeInternal` Problems with `%v` of `tls.LoadX509KeyPair`/cert-parse errors → cert **and key file paths** on the admin QR route; `:124` is `"%"v", err` with no context at all. | medium | Return `CodeUnavailable`/"pairing QR unavailable, check server TLS configuration"; details to logs. |
| `internal/backend/oci/driver.go:84` | `"podman %s failed: %v"` — `exec.ExitError` text includes podman's stderr tail (container IDs, host paths, image refs) as a 503 to backend callers. | medium | Log the error, return `CodeUnavailable "OCI backend command failed"`. Same for `driver.go:104`. |
| `internal/backend/wasm/limits.go:90` (`classifyGuestFault`) + `driver.go:190,362,435` | `CodeInternal` with `sanitize(err)` = first line of the guest/VM error, 256-byte cap. This is the *intended* guest-channel echo and is covered by `TestThrowsNoHostStack` (`internal/backend/wasm/driver_test.go:340-357`), but `driver.go:362/435` also run it for **host-side** load failures (missing file → path). | low | Use the fixed message for host-side load errors; keep `sanitize` for guest faults only. |
| `internal/objects/objects.go:374` | `"object %s failed verification: content hashes sha256:%s"` on 500 — echoes the computed hash of the just-uploaded blob. | low | Drop `got` from the client message; keep it in the log. |
| `internal/httpx/httpx.go:236` (`DecodeJSON`) | `CodeInvalidArgument "invalid JSON body: %v"` → Go JSON error text, which quotes the offending character/offset, unknown field names and internal Go struct field names (`json: unknown field "ttlSeconds"`; `cannot unmarshal … into Go struct field .username`). 400s echo raw input. | low | Return `"invalid JSON body"` plus a sanitised `Details` (path + expected type); keep the full error in the log. Same shape at `releases/canonical.go:31,35`, `releases/deploy_routes.go:343,362,374,383`, `devices/dpop.go:248,271,380,419`, `pairing/pairing.go:283`, `connections/registry.go:89,150`, `audit/audit.go:139`, `appconfig/schema.go:104`, `jobs/queue.go:254`. |
| `internal/auth/session.go:82-90` | Timing oracle, not a message difference: Argon2id verification is skipped entirely when the username does not exist (`err == sql.ErrNoRows`) or the admin has no password, so response time for a nonexistent user is an order of magnitude lower than for a real one. | medium | Always call `verify` against a fixed dummy PHC hash (and for NULL hashes) so the cost is constant; add a test asserting equal-ish latency. |
| `internal/auth/password.go:80` | `"administrator %q not found"` — echoes an arbitrary username string from the caller. Reachable from `SetPassword` (CLI `smush admin password`, admin scope), so not a remote enumeration vector, but it is unbounded input echo. | low | `CodeNotFound "administrator not found"` and log the name; `tokens.go:193` already does the right thing. |
| `internal/httpx/httpx.go:53-78` (`Status`, reached from `WriteError` at :213) | Unknown codes (`"FAILED_PRECONDITION"` from `masterkey.go:55`) silently become 500. The `Problem` type accepts any string, so a typo'd code becomes a 500 with an internal-looking message. | low | Add a guard: `Errorf` should reject/normalise non-constant codes, or `Status` should log the unknown code before defaulting. |
| `internal/api/middleware.go:204` (handler errors) and `:235-268` (authorization) | Good hygiene overall: authorization failures name only the caller's own app id / the required scope (`"missing required scope %q"` discloses the scope a token lacks — required for the CLI to self-fix, acceptable). | — | no change |

Also checked and clean: `internal/api/info.go`, `internal/api/wire.go` (only `fmt.Errorf` wraps → sanitised
by `WriteError`), `internal/appconfig/*` (validation messages carry paths + verdicts, never submitted
values; secrets travel as opaque aliases), `internal/providers/*`, `internal/connections/broker.go`,
`internal/permissions/*`, `internal/debugsess/*`, `internal/preview/*`, `internal/audit/routes.go`,
`internal/snapshots/errors.go` (typed fixed-prefix constructors; remaining `%v` uses carry app ids/hashes on
admin-only restore paths), `internal/skills/*` and `internal/scaffold/*` (verbose path + `%v` messages, but
neither package registers routes — CLI-side only, the operator owns those paths).

## Recommended shape

1. `httpx.Errorf` gains a sibling for internal failures: `httpx.Internal(cause)` which logs and returns
   `Problem{Code: INTERNAL, Message: "internal error"}` — one place, so packages stop inventing their own.
2. Ban `Errorf(CodeInternal, "…%v", err)` on any route-mounted package by test (below), and strip the
   remaining ~90 sites mechanically.
3. Move SQL detail out of `MapError`'s client message into `Details` + log; keep the wrapped error intact
   for the packages that pattern-match on it.
4. Constant-time login: dummy Argon2 verify for unknown users.

## Tests that assert error bodies (there is no "no-leak" test)

* `internal/api/server_test.go` — `decodeProblem` helper (line 129) used by
  `TestServerLifecycleInfoAndRestartPreservesID`, `TestAuthScopeCSRFBootstrapAndLogsRedaction`,
  `TestDeviceRoutesAndIDORScoping`, `TestPanicRecoveryBodyLimitAndReadyz503`: asserts **code** and
  `requestId` only (panic test asserts 500 + `INTERNAL` + that the *log* has the request id; it does not
  assert the body lacks the panic value or a stack).
* `internal/api/backend_wire_test.go:425-475` (`TestBackendDemoEndToEnd`) — asserts `code == "TIMEOUT"`.
* `internal/api/config_sync_wire_test.go:530-545` (`TestConfigSyncWire`) — asserts
  `INVALID_ARGUMENT` + `Details.fields`.
* `internal/api/jobs_runtime_wire_test.go:150-165` (`TestJobsRuntimeWiredDevice`) — the only test that
  looks at a message at all, and only to require it be **non-empty** (`Message == ""` fails).
* `internal/api/jobs_restart_wire_test.go:440-450` (`TestJobsRestartReclaimsInFlightAndIdempotency`) — code `CONFLICT`.
* `internal/api/jobs_sigkill_test.go:226-233,101` (`TestJobsSurviveSIGKILL`) — decodes the job `error`
  object and renders `code + ": " + message`, but only into a `t.Fatalf` string; it asserts settlement
  state, not message content, so it neither pins nor prevents the leak.
* `internal/api/tls_wire_test.go:280-295` (`TestTLSRemoteAuthAndLockout`) — codes only.
* `internal/api/openapi_test.go:300-310` — schema of the error envelope, not bodies.
* `internal/auth/routes_test.go:253-277` (`TestLoginRouteRateLimitAndBadCredentials`) and
  `internal/auth/auth_test.go:273,297` (`TestLoginRateLimitPerIPAndUsername`,
  `TestFailedLoginForUnknownUserAlsoQuotas`) — status codes 401/429 for wrong password **and** unknown
  user; this is the closest thing to an enumeration test and is message-blind.
* `internal/backend/wasm/driver_test.go:340-357` (`TestThrowsNoHostStack`) — the only existing anti-leak
  assertion: rejects `goroutine`, `internal/backend`, `fastschema`, `wazero` in a client message.
* `internal/store/review_test.go:90-127` (`TestMapError`, assertion at :125) — **requires** `"FOREIGN KEY"`
  in the message, i.e. asserts the SQL-text leak.
* `internal/jobs/queue_test.go:305-320,380-390`, `internal/jobs/worker_test.go:375-385`
  (`TestExpiredLeaseSettlement`, `TestServerRestartDoesNotReplayAmbiguousEffect`) — assert the stored
  failure `Problem.Message` contains `leaseExpiredReason`, i.e. they pin a host-generated message string
  reaching the jobs API.

Suggested new tests (not added; out of scope): (a) a table test in `internal/api` that triggers 500s and
`INVALID_ARGUMENT`s and asserts the body matches no path/SQL/`goroutine` pattern; (b) an `httpx` unit test
that `WriteError(errors.New("secret path /x/y"))` returns exactly `"internal error"`; (c) a login test that
asserts unknown-user and wrong-password timings fall in the same band; (d) fix `TestMapError` alongside the
`MapError` change.

```
STATUS: done
FILES: docs/research/api-error-leaks.md
CHECKS: read-only audit, no edits to code -> nothing to build; `grep -rn 'Errorf(httpx.CodeInternal' internal | grep -v _test | grep -E '%v|%s' | wc -l` -> `152`; `grep -rn 'debug.Stack|runtime.Stack' internal cmd` -> 1 hit, internal/api/middleware.go:123 (log only); `go vet ./internal/api/... ./internal/httpx/...` not run (no code changed).
NOTES: Task scoped handlers to internal/api; that package only wires routes, so every mounted package's handlers were audited (list in Scope). Highest-value fixes: vault/masterkey.go:55 path leak via Unwrap+unmapped code, store.MapError SQL text, the ~90 `Errorf(CodeInternal, "%v")` sites, oci exec text, and constant-time login (session.go:82 skips Argon2 for unknown users -> username enumeration by timing even though messages match). Test gaps named above; TestMapError and TestJobsSurviveSIGKILL currently pin the leaks. No web search needed: all findings are from repo source.
