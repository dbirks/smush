# Rereview 44 — independent review of `a09b271` (RR40-008, RR40-011, RR43-001)

Reviewer: fresh-context worker `rereview-44`. HEAD `aba6128`; `a09b271` is an ancestor and
`git diff --stat a09b271 HEAD` over `internal/preview/`, `internal/api/`, `internal/audit/`,
`internal/auth/` and the two updated review docs is **empty**, so the working tree equals the
reviewed state for everything examined. Read-only review — this file is the only change.
Constraints honored: Go tests only, every run through `flock ~/.cache/pi-orch/smush/go.lock`
with `-p 1`, no gradle, no pnpm.

## Verdicts

| ID | Verdict | Evidence |
|----|---------|----------|
| RR40-011 | CLOSED | See §1 |
| RR40-008 | CLOSED | See §2 |
| RR43-001 | CLOSED | See §3 |

One new Low finding (RR44-001, a narrow race residual in the fail-closed compensation) and two
Info notes; none reopen a verdict.

## 1. RR40-011 — preview driver-token mint journalled (`preview.driver_token`)

Source read: `internal/preview/preview.go::issueDriverToken` (working tree = commit),
`internal/audit/admin.go`, `internal/preview/audit_rr40_011_test.go`,
`internal/api/audit_gate_test.go`.

- **Can the token value reach `audit_events` (context, target)?** No, from this call site. The
  only argument carrying anything is the map `{sessionId: v.ID, appId: v.AppID, generation:
  v.Generation}` and the target `v.ID` — all server-derived from the stored session view `v`;
  the minted `token` (raw base64url of 32 rand bytes) appears nowhere in the `audit.Admin`
  call, only in the response body, and the trail's other columns (actor from ctx middleware,
  request_id from httpx) are minted server-side. The test enforces this structurally, not just
  by inspecting the event: `auditAbsentOrFail` scans **five** columns (`action`, `target`,
  `context`, `actor_id`, `request_id`) of **every** row for the literal issued value. The
  analogue is `token.create`, which the trail already carries the same way. Verdict: closed
  with respect to leakage.
- **On audit failure is the token really deleted before the error returns?** Yes.
  `s.tokens[hash] = …` / `Unlock` / `audit.Admin(…)`; on `e != nil` the handler re-locks,
  `delete(s.tokens, hash)`, unlocks, `return e`. Every earlier return path (session lookup,
  allowedDev, actor check, `rand.Read`) returns **before** insertion, so there is no path from
  this handler that returns an error with a token live and no trail — with the single
  millisecond-scale race noted as RR44-001. `TestAuditDriverTokenMintFailsClosedWhenTheJournalIsUnwritable`
  drops `audit_events`, asserts the raw (non-`httpx.Problem`) error surfaces, asserts no
  response body was written, and asserts `len(svc.tokens) == 0` under the service mutex.
- **Is the deletion itself error-checked?** It is a Go map `delete` under the service mutex —
  no error is possible, and the test pins the post-condition (0 live tokens) rather than a
  return value, which is the right way to check it.
- The fail-closed error is the raw store error, matching every other preview writer's treatment
  of a store failure (mapped to 5xx by the api layer); the test pins that it is not converted
  into a `Problem`. The gate row for the route flipped from exemption to
  `{action: "preview.driver_token", pkg: "preview"}` and the literal check (`auditActionLiteral`,
  `go/ast` over non-test files) backs it.

Both new tests PASS under `-run Audit` (see §3 for the run). Residuals: RR44-001 (Low), and the
in-memory-only nature of the credential means a restart drops live tokens — pre-existing design,
5-minute expiry, single-use.

## 2. RR40-008 — default-deny gate over every mutating route

Source read: `internal/api/audit_gate_test.go` in full, plus each newly allowlisted handler.

- **Enumeration:** `required[key] = true` for every POST/PUT/PATCH/DELETE route of every Auth
  class in `routeGroups()` of a wired `api.Server`; `adminMintRoutes` is gone (both its routes
  have real action rows). Default-deny confirmed by code, and by the test's own log:
  `enumerated 55 mutating routes (55 table rows, 20 of them allowlisted)` /
  `55 mutating routes: 35 audited, 20 allowlisted` (PASS).
- **The three new AuthDevice allowlist reasons, each read against its handler:**
  - `POST /device/ack` (`internal/releases/sync.go::handleAck` → `deploy.go::Ack`): device id
    comes from the authenticated actor; the handler validates the ack against
    `device-ack.v1.json` and writes only `UPDATE deployments SET status/observed_generation/
    detail` (stale acks update `detail` and answer STALE_REVISION, A-03). No other state. The
    instruction behind the ack is the audited `deployment.create`/`deployment.rollback` (the
    action row for `POST /apps/{id}/deployments` claims both, literal-checked). **Reason true.**
  - `POST /debug/sessions/{id}/results` (`internal/debugsess/debug.go::result`): one
    `UPDATE debug_commands SET status,result_json,updated_at WHERE … status='delivered' AND
    EXISTS (active session bound to this device)`; device must match the session's device. The
    session itself brackets on `debug.start`/`debug.close` action rows; the body is a command
    payload the requirement says must not be stored. **Reason true.**
  - `POST /device/logs` (`internal/obs/app_logs.go::upload`): checks the app is deployed to the
    calling device, then `Insert`s `app_logs` rows only. Device telemetry; the store is the
    record. **Reason true.**
  Each row declares `auth: []httpx.Auth{httpx.AuthDevice}` and the gate fails a row whose
  declared class does not match the live mount, so these cannot be silently reclassified.
- **Is the floor sound?** Yes, and the checks are mutually reinforcing. `live` holds only
  mutating routes, so the stale check forces `table ⊆ live`, and the missing check forces
  `required ⊆ table`; since `required` **is** the mutating set, table and enumeration must agree
  exactly — the relative floor `len(required) < len(auditRouteCoverage)-1` is therefore a
  belt-and-braces message improvement (it catches an unwired `New()` with a clearer failure than
  55 stale rows) and the absolute floor of 50 backstops a gutted table. Deleting a row without
  deleting the route fails (missing); deleting routes and rows together is an ordinary, review
  visible API change. The header comment's account of what moved (floor from 30 to table−1/50)
  matches the code. No leak or bypass found: an allowlist row still has to carry a non-empty
  `why` (`bad` check) and audited rows need a pkg whose source literally contains the action.

## 3. RR43-001 — regression tests renamed so `-run Audit` selects them

`flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -p 1 -run Audit -v ./internal/auth/
./internal/audit/ ./internal/preview/ ./internal/api/` → `grep -c -- '--- PASS'` = **20**;
per package: **auth 3, audit 12, preview 2, api 3** — exactly the counts recorded in the
rereview-40 fix row (audit's 12 = the 4 renamed top-level tests, 2 pre-existing `Audit`-named
tests, and 6 subtests). Named check of the `-v` output confirms each renamed test is selected
and green: `TestAuditLoginTrailDoesNotGrowForFreeRequests`, `TestAuditLoginJournalsAuthenticatedActor`,
`TestAuditSetPasswordRollsBackWithItsEvent` (auth); `TestAuditAdminSurvivesCancelledContext`,
`TestAuditAdminActorOverridesContextActor`, `TestAuditTargetRedactedByValueRules`,
`TestAuditRedactsPasswordHashValues` (audit); plus the two new preview tests and the gate
(`TestAuditGateAdminMutatingRoutesAreCovered`, whose doc/header comment still correctly warns
that `-run Audit` alone covers it by substring match). `docs/TEST-MATRIX.md` and both review docs
were updated for the new names; no stale reference to a renamed test remains in the touched docs.

## 4. Full-package runs (fresh)

```
$ flock …/go.lock go test -count=1 -p 1 ./internal/preview/ ./internal/api/
ok  	github.com/dbirks/smush/internal/preview	1.352s
ok  	github.com/dbirks/smush/internal/api	86.182s
```

`bash scripts/secret-scan.sh` → `secret scan: clean` (this file included). No new fixture-shaped
literals are introduced by the commit's tests (token values are minted at run time).

## New findings

| ID | Sev | Finding |
|----|-----|---------|
| RR44-001 | Low | `issueDriverToken` inserts the credential into `s.tokens` **before** journalling, then compensates on journal failure. A concurrent `POST /preview/driver/redeem` (AuthNone, loopback, single-use) landing inside the journal-write window consumes the token **before** the compensating delete (which then no-ops), so `MintPreviewSession` issues a 2 h app-scoped preview console session whose initiating mint has **no** trail row. Requires the audit write to fail (trail already broken) plus a loopback redeem within a millisecond window — not a leak and not an auth bypass (the attacker must already hold the unrecorded token). Suggested shape for a future pass: journal first, insert second — insertion after a journalled mint cannot fail, which removes the untrailed-live-credential window entirely; or journal inside the same lock step as insertion. The fail-closed test could pin the chosen order. |
| RR44-002 | Info | The `POST /preview/driver/redeem` allowlist reason says it "writes no administrative state", but the handler calls `auth.MintPreviewSession` (`internal/auth/session.go:333-356`), which inserts an `admin_sessions` row (preview-scoped) — the same table whose mint `admin.login` journals. The exemption is still defensible (single-use consumption of a mint the trail now records; session lifecycle bracketed by audited `preview.start`/`preview.close`), but the reason's wording overstates: say "consumes the journalled mint and opens the session it describes" rather than "writes no state". Pre-existing wording, unchanged by `a09b271`. |
| RR44-003 | Info | Not a defect of this commit, recorded for completeness: `audit.Admin` journalling is non-atomic (RR40-003 residual, documented in `admin.go`), so RR40-011's guarantee for the driver mint is "no live token without a trail **after the handler returns**", not per-instant atomicity. The commit's own comment and the residual text already scope the claim correctly. |
