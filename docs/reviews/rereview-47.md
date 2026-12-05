# rereview-47 — Independent closure review: api-error-leaks and M7-002

- HEAD: 95298a185994569875829787146b58750f447447
- Reviewer: rereview-47 (flash worker, independent)
- Date: 2026-12-05
- Scope: A) api-error-leaks (High, docs/research/api-error-leaks.md, THREAT-MODEL row "api-error-leaks",
  fixes ebe2d36 / 01497fb / 25263fb / dd121c0). B) M7-002 (High, ACCEPTED-RISK, ADR-0010, fix ea7237a,
  RR-007 in docs/reviews/M0-review.md). Read-only review: no source edits, no git state changes.

## Verdict table

| ID | Verdict | Severity now | Evidence |
|---|---|---|---|
| api-error-leaks | CLOSED (High closed; one misrecorded Medium residual left → RR47-002) | Medium (residuals, not the High) | A1–A5 below; all four fix commits are inside green Linux-core run at `d799ae4` (ancestor of HEAD); HEAD run in progress |
| M7-002 (actionable scrub) | PARTIAL — compressed-body scrub bypass (RR47-001, High) | High while RR47-001 stands | B1–B3 below |
| ADR-0010 accepted residual (deliberate upstream transformation) | correctly accepted | Medium (re-grade; was High as M7-002) | B2 below |

## A. api-error-leaks

### A1 WriteError coverage

`internal/httpx/httpx.go:422-451` (`WriteError`), verified line by line:

- Non-`*Problem` errors: `errors.As` fails → `context.DeadlineExceeded` → TIMEOUT / `context.Canceled` →
  CANCELLED / `IsRetryableDBError` → generic UNAVAILABLE `"database is busy; retry"` (driver text logged
  server-side at WARN) / **default** → `logInternal` at ERROR with the request id, then
  `Errorf(CodeInternal, "internal error")`. A wrapped non-Problem error that *contains* a `*Problem` is
  found by `errors.As` and goes through the Problem branch.
- `*Problem` (direct or wrapped): if `p.Code == CodeInternal` the message is replaced with the fixed
  `"internal error"` and the original is logged (unless it already equalled the sentinel); a brand-new
  Problem is constructed, so INTERNAL `Details` are dropped too (`TestWriteErrorDropsInternalDetails`).
- The body is always `{"error": p, "requestId": RequestID(ctx)}` via `WriteJSON` — every INTERNAL render
  carries the request id. Panic recovery (`internal/api/middleware.go:113-127`) logs the stack and calls
  `WriteError` with a fixed `"internal error"` Problem; `wrapRoute` (`:204-208`) renders every handler
  error through `WriteError`. There is one mux, one middleware chain
  (`internal/api/wire.go:231-247`), so no second dispatch path escapes it.

Verdict on the claim: **yes** — every INTERNAL problem, Problem or wrapped plain error, renders as
"internal error" + request id at this single point.

### A2 Other error render paths bypassing WriteError (grep of internal/**)

`http.Error(`: **zero hits** in non-test code (server-side). `json.NewEncoder(w).Encode(` of an error
object: zero (the only `NewEncoder(w)` is `httpx.WriteJSON` itself). `w.Write([]byte(err.Error()))`,
`fmt.Fprint(w, err…)`: zero hits — the `fmt.Fprintf(w, …)` hits are CLI output
(`internal/cli/*`, `internal/doctor/*` — operator terminals, the documented `/doctor` residual) and the
Prometheus text encoder (`internal/obs/metrics.go`, metrics only, admin scope). Remaining non-WriteError
response writers:

| path | can it carry SQL / paths / podman stderr / upstream body? |
|---|---|
| `internal/jobs/routes.go:125,154,169,184,200` — `JobView.Error` serves the **persisted** job Problem verbatim; `toProblem` (`internal/jobs/worker.go:358-367`) stamps a non-Problem handler error as `CodeInternal` with `Message: err.Error()` into `error_json` (`internal/jobs/queue.go:549-585`), and `Get` unmarshals it back verbatim (`:166-169`). **Yes — raw DB/FS/exec text reaches `GET /jobs/{id}` (AuthAny, so device-reachable) inside an otherwise-successful 200 body, bypassing the INTERNAL mask.** → RR47-002 (Medium). |
| `internal/idempotency/idempotency.go` `writeStored` — replays settled responses verbatim within 24 h. Safe: the captured body is what `WriteError` already wrote. |
| `internal/web/embed.go:84,93,110,…` `http.NotFound` — static "404 page not found", no internals. |
| `internal/api/wire.go:234` `notFoundAPIHandler` — fixed NOT_FOUND JSON. |
| `internal/releases/sync.go:508` `io.Copy(w, rc)` — object content (authorized download), not an error. |
| `internal/providers/service.go:92-130` — fixed status-mapped strings, never the upstream body (re-verified). |

### A3 store.MapError / vault ErrKeyMissing

- `internal/store/errors.go:6-104`: `MapError` returns generic per-code client messages
  (`"record already exists"`, `"conflicting reference"`, `"value fails a storage constraint"`,
  `"database is busy; retry"`, `"database cannot be written"`, `"database schema is newer than this
  server"`); no driver text, table or column names in any of them. The raw driver error is reachable only
  via `mappedError.Unwrap()` (`:25`) and is written to the log at mapping time (`mapped`, `:37-41`).
  Already-Problem errors and `sql.ErrNoRows`/context errors pass through. Lock contention delegates to
  the shared `httpx.IsRetryableDBError` classifier. **Matches the claim.**
- `internal/vault/masterkey.go:45-77`: `ErrKeyMissing.Error()` is
  `"restore master key version %d from backup"` — version only, path-free; `Path` survives on the type for
  `Detail()` (log/CLI only). `Unwrap()` returns an `INCOMPATIBLE` Problem (422, mapped code, no longer the
  unmapped `FAILED_PRECONDITION` 500). **Matches the claim.**
- Login timing: `internal/auth/session.go:100-125` — rate-limit reserve and verify-semaphore precede the
  lookup; unknown (`sql.ErrNoRows`) **and** passwordless (`phc == ""`) admins verify against
  `dummyHash()` (`internal/auth/password.go:68`) through the same Argon2id `VerifyPassword`, and the dummy
  match is discarded (`&& !constantWork`). Failure messages are the identical `UNAUTHENTICATED
  "invalid credentials"`. Pinned by `TestLoginPasswordlessAdminUsesDummyVerify` and
  `TestDummyHashUsesRealParameters` (`internal/auth/login_timing_test.go:159,205`). **Present.**

### A4 Tests and CI

```
flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -p 1 ./internal/httpx/   -> ok  github.com/dbirks/smush/internal/httpx   0.063s
… ./internal/store/   -> ok  github.com/dbirks/smush/internal/store   5.469s
… ./internal/vault/   -> ok  github.com/dbirks/smush/internal/vault   1.056s
… ./internal/auth/    -> ok  github.com/dbirks/smush/internal/auth    9.419s
gh run list -R dbirks/smush -w "Linux core" -L 1 --json conclusion,headSha
  -> [{"conclusion":"","headSha":"95298a185994569875829787146b58750f447447"}]  (in_progress at HEAD)
gh run list … -L 3 -> HEAD run in_progress; d799ae48… "success"; `git merge-base --is-ancestor` confirms
  ebe2d36, 01497fb, 25263fb, dd121c0 are ALL inside green run d799ae48 (ancestor of HEAD).
```

The register's "CI pending" caveat is therefore closed at the code level (a green Linux core run covers
all four fixes); the run at exact HEAD was still in progress during this review.

### A5 Verdict — CLOSED (as High)

The two audit Highs (MapError driver text, vault key path + 500) are fixed and test-pinned; the blanket
INTERNAL mask covers the ~150 `%v` sites at the single render point; the login timing oracle is closed.
Residuals are Medium/Low as documented in the register — **except** that the register's claim that the
blanket mask also suppresses the job `toProblem` detail is **false on the serve path** (RR47-002 below).

## B. M7-002 broker response scrub

Fix `ea7237a` touched `internal/connections/broker.go` (+ tests); scrub at
`broker.go:445-495`, wired at `broker.go:244,251-265`.

### B1 Scrub completeness

Verified against the actionable claim:

- **Exact + encoded forms**: `scrubBytes` (`:446-479`) removes the raw secret, std/raw-std base64,
  std/raw-URL base64, lower/upper hex, `url.QueryEscape`/`url.PathEscape`/`urlEncode` and their
  lowercase-hex-escape spellings, and the JSON string-escaped form; longest-first replacement prevents
  substring reassembly. Replaces with `[redacted]`. **Yes**, as claimed.
- **Bodies**: full response buffered via `readLimited` (`:247`, cap `c.MaxBytes`) → scrubbed (`:251`);
  chunked framing is reassembled by `net/http` before the body is read, so **chunk-boundary splitting is
  not a bypass** (scrub runs on the whole buffered byte slice, not per chunk). **Large/truncated**:
  `truncated && len(secret) > 0` → the whole body becomes `"[redacted]"` (`:254-255`) — a capped body is
  **never passed unscanned**. JSON branch fail-closes (`json.Valid` of scrubbed data → 503 if the
  replacement broke structure). Redirects (3xx with Location) return no body at all and never follow
  (`CheckRedirect` → `ErrUseLastResponse`).
- **Headers**: `filterHeaders` (`:406-414`) allow-lists only `Content-Type`, `Etag`, `Cache-Control` —
  `Set-Cookie`, `Location`, `Www-Authenticate` and every other credential/framing header are dropped, and
  the three survivors are scrubbed (`scrubHeaders`). Caller request headers: allow-list `safeCallerHeaders`
  (`:77-82`) plus explicit strip of `Authorization`/`Cookie`/`Set-Cookie`/framing and all
  `X-Forwarded-*`/`Proxy-*` (`:83-95,184-196`).
- **Gap — compressed bodies scanned before decompression**: `SafeTransport` sets
  `DisableCompression: true` (`internal/connections/dialer.go:250`), so the client never sends
  `Accept-Encoding` and Go **never transparently decompresses**. The broker neither rejects nor decodes a
  response that nonetheless carries `Content-Encoding` (grep: zero mentions of `Content-Encoding` anywhere
  in `internal/connections/`, including tests; `broker_test.go` has zero gzip cases). `scrubBytes` then
  scans compressed bytes, matches nothing, and the body is handed to the caller — `Content-Encoding` is
  filtered out of the headers, but a binary body is returned as
  `textOrBase64` → `"binary response (N bytes, base64): …"` (`:438-444`), which any guest can
  base64-decode and gunzip to recover the untouched body, secret intact. This is the bypass the audit
  class named; see RR47-001.

### B2 Residual re-grade (the ADR-0010 class proper)

Who chooses the origin: the administrator (connection registration is admin-scoped; the guest cannot pick
an origin, cannot control the injected header, cannot even request compression — `Accept-Encoding` is not
caller-settable). What the attacker must already control: either (a) the response of an admin-approved
origin — a malicious approved upstream can already emit the secret in *any* form no generic scrub can
catch (hash, split, custom re-encode), which is exactly the class ADR-0010 names, or (b) guest code on a
connection whose origin *accidentally* reflects headers — but then the scrub does catch it, unless B1's
compression hole applies. Under the threat model's own scale (High = untrusted-caller-visible; Medium =
authenticated-caller-visible / requires an operator trust error), class (a) re-grades to **Medium**, not
High: it is not attacker-triggerable without first winning an admin registration decision, and such an
origin can already abuse everything the grant legitimately gives it (serve arbitrary data, time side
channels); the incremental disclosure is conditional on a decision the ADR explicitly delegates to the
admin. The blast radius (a vault credential to guest JS) keeps it out of Low. **Medium is the honest
grade; that still means AC-20 keeps it as an accepted High until re-graded in the register — this review
does not have that authority, it reports the grade.** But the *actionable* half cannot carry Medium while
RR47-001 lets a non-malicious misconfigured upstream (verbose error page + always-on compression — neither
of which transforms the secret deliberately) defeat the scrub: that hole is **High**.

### B3 Tests

```
flock … go test -count=1 -p 1 ./internal/connections/ -> ok  github.com/dbirks/smush/internal/connections  1.222s
```
`TestBrokerScrubsReflectedCredential` passes. No test feeds a compressed or `Content-Encoding`-bearing
response — the hole is untested as well as unguarded.

## New findings

**RR47-001 — High — Connections broker scans compressed bodies before decompression; the M7-002 scrub is
bypassable without any deliberate transformation of the secret.**
`internal/connections/dialer.go:250` sets `DisableCompression: true`, so the client sends no
`Accept-Encoding` and Go performs no automatic decompression;
`internal/connections/broker.go:247-251` scrubs `resp.Body` bytes without ever inspecting
`Content-Encoding`, and `filterHeaders` (`:406`) drops that header so the caller cannot even see what
happened. An approved upstream that (as many diagnostic/error surfaces do) reflects request headers into
the body **and** compresses responses unconditionally — plain transport behaviour, not hashing/splitting/
re-encoding *of the secret* — defeats the scrub completely: the guest receives base64 of the compressed
body (`broker.go:438-444`) and recovers the plaintext secret by decoding + gunzip (br/zstd pass through
Go undecompressed too). This is outside ADR-0010's accepted class, which covers only *deliberate*
transformations of the secret by the upstream; here an honest, non-adversarial server configuration
silently disables the control. Fix is one line either way: reject any response with a non-empty
`Content-Encoding` (the broker never requests one, so a conforming upstream will never send one), or
decompress before scrubbing. Add a gzip/br negative-control test alongside
`TestBrokerScrubsReflectedCredential`. Until fixed, M7-002 stays High-open (PARTIAL) and the milestone
blocker stands on RR47-001, not on the accepted class.

**RR47-002 — Medium — Job error bodies bypass the INTERNAL mask; the THREAT-MODEL residual claim is
wrong for this path.** `internal/jobs/worker.go:358-367` (`toProblem`) persists
`Problem{Code: INTERNAL, Message: err.Error()}` verbatim into `jobs.error_json`
(`internal/jobs/queue.go:549-585`), and `GET /apps/{id}/jobs[/{id}]` (`internal/jobs/routes.go:45-67,
154-200`, `AuthAny` — device-reachable with a jobs grant) serves it inside a 200 `JobView` via
`WriteJSON`, never touching `WriteError`. Raw SQL/fs/exec text from host-side job handlers therefore
reaches a semi-trusted caller despite the register asserting the blanket INTERNAL mask suppresses "job
`toProblem`" (`docs/THREAT-MODEL.md` row "API error surfaces"). Severity Medium per the audit's own scale
(authenticated/device caller, needs a failing host-side job), but the bookkeeping is false. Fix: mask
INTERNAL messages in `viewJob`/`toProblem` (generic message + log) or filter at serve time, pinning the
property with a test like the httpx ones.

**RR47-003 — Info — CI at exact HEAD.** Linux core run at `95298a1` was `in_progress` when this review
finished; all four api-error-leaks fixes are inside green run `d799ae48` (ancestor), so the register's
"CI pending" caveat can be narrowed to "pending at HEAD, green at the fixes" once the HEAD run closes.
