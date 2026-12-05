# rereview-40 — independent review of the administrative-audit change (78cf417)

HEAD reviewed: `cfdd4ae` (commit under review: `78cf417` "Audit every administrative change (spec:181)",
18 files under internal/, +883/-6). Reviewer: pi worker rereview-40b, independent of the author. Scope:
that commit plus the supporting lines cited below. Evidence: grep + cited reads, the commands §1 and §6
quote, and one throwaway `smush serve` on its own `--home` and a random port (started, probed, killed,
directory deleted; no source file edited).

Bottom line: no secret leak, no auth bypass, and no administrative route that journals nothing. The actor
is ctx-derived at every new write, the metadata maps are clean, and the static gate plus behaviour tests
are a real fix for the empty trail at 9e768a4. What does not hold as advertised is "fail closed on a write
error": only 6 of the 23 new `audit.Admin`/`AdminTx` calls are inside the change's transaction, one new
write discards its error entirely, and an anonymous caller can append to the trail at request rate because
the login journal write sits *after* the lockout instead of being bounded by it.

## Findings

| ID | Severity | Where | Finding | Fix |
|----|----------|-------|---------|-----|
| RR40-001 | Medium | internal/auth/routes.go:50 + internal/auth/session.go:66-68,71-72,228-230 | **Unauthenticated, unbounded trail growth.** `audit.Admin` runs for every login POST, including the attempts the limiter refuses: empty credentials return before `reserveAttempt` (session.go:66-68), and once locked out `Login` answers CodeQuota (session.go:71-72; budget check session.go:228-230) — either way a row is still appended, and the locked-out request is *cheaper* than a real attempt (no Argon2). Measured on a fresh server: 30 POSTs `{"username":"","password":""}` → 30 `admin.login/error` rows (actor `anonymous`, target NULL, context `{"ip":"127.0.0.1"}`); then 5×401 + 7×429 → 42 rows. Nothing prunes `audit_events` (the only `DELETE` is in internal/audit/audit_test.go:325-326), and because writers fail closed, a filled disk becomes total administrative lockout. | Don't append (or coalesce: one rejection row per IP per window) when `Login` answers CodeQuota/CodeInvalidArgument; give `audit_events` a retention policy. auth/tokens.go:175-179 already states this exact rationale for bootstrap and journals no failures there. |
| RR40-002 | Medium | internal/snapshots/routes.go:223 → internal/snapshots/snapshots.go:526-531 | `backup.pin` is the one new write whose failure is **silently ignored**: `auditEvent` drops the error into `fmt.Fprintf(os.Stderr, …)`, returns nothing, and the handler answers 200 with the pin applied and no trail. Pinning decides what GC may delete, and stderr bypasses the logger, so log-based monitoring and the console Logs page never see the gap. It also contradicts the commit message's "fail closed on a write error". | Use `audit.Admin(r.Context(), …)` and return the error in `handlePin` (one UPDATE — no durability excuse), or make `auditEvent` log through `httpx.Logger` and record the exception on its gate row (audit_gate_test.go:113). |
| RR40-003 | Medium | auth/routes.go:50,78,161,174 · password.go:126 · vault/routes.go:61,74 · registry/apps.go:125,205 · connections/registry.go:286,353 · providers/registry.go:140,195 · preview/preview.go:225,267 · debugsess/debug.go:270 · releases/deploy_routes.go:183 | 17 of the 23 new writes journal **after** the change is durable, outside any transaction. The realistic trigger is not a broken disk but a cancelled request: the INSERT uses `r.Context()`, so a disconnect between the two writes leaves *change applied, trail empty*; a busy DB surfaces as retryable UNAVAILABLE (httpx.go:430-439), and "retry" is the wrong advice once the change landed. Worst instances: `token.create` (auth/routes.go:152-165) leaves an **active** admin token whose plaintext nobody received; `app.create` (apps.go:125) leaves a row whose retry now conflicts; `secret.set` stores a version nobody was told about. Atomic today: auth/tokens.go:180, pairing/pairing.go:723,732, devices/devices.go:231, releases/deploy.go:256, releases/generations.go:173. | Wrap each state write and its event in one `store.Tx` + `AdminTx(tx)` — the pattern this commit already uses five times. Where a change really is already durable, keep the log-instead choice but say so at the call site instead of claiming blanket atomicity in internal/audit/admin.go:23-27. |
| RR40-004 | Low | internal/auth/password.go:103,123,126 | `audit.AdminTx(ctx, s.db, s.now, nil, "admin.password", …)` passes a nil tx, which by admin.go:33-36 is exactly `Record`: the `UPDATE administrators` at :104 has already committed and the id lookup at :123 is a third statement. So a credential change can be permanent with no trail while `smush admin set-password` (internal/cli/cmd_admin.go:77-78) exits with an error — and the `AdminTx(…, nil, …)` spelling reads as if it were atomic. | One `store.Tx` over UPDATE + lookup + event with a non-nil tx, or call `audit.Admin` so nothing implies atomicity. |
| RR40-005 | Low | internal/audit/audit.go:117-126 | **`Target` is never redacted** — `prepare` passes only `e.Context` through `Redact` (:117) and inserts `nullStr(e.Target)` verbatim (:126); `action`/`request_id` likewise. Nothing leaks today because targets are server-minted ids or names constrained to `^[a-z0-9][a-z0-9_.-]{0,63}$` (vault/vault.go:29, connections/registry.go:63, providers/registry.go:41), and the login target is written only after the password verified. But the property is held by validators, not by the redactor, while admin.go:19-22 tells writers Redact is the backstop. | Apply `redactString` to `Target` in `prepare`, and state the exemption on `Event`/`Admin` docs. |
| RR40-006 | Low | internal/audit/audit.go:253-261,345,374-380,521-535 | `Redact` misses a PHC/argon2 password hash: no `hash`, `phc`, `verifier` or `credential` in the key-word list, and no value rule matches one (`blobRe`'s class excludes `$`, `hexRe` needs pure hex, `credentialShapeRe` matches Bearer/smush_/eyJ only). Proven live: a `token.create` row whose `label` was `phc in label: $argon2id$v=19$m=65536,t=3,p=4$…$…` was written **verbatim**, so password.go:118's "the PHC hash never reaches the trail" is carried by that one line of writer discipline, not by the backstop it points at. Also uncaught: a ≥32-char single-case letter run (:521-535, documented) and any short secret under a benign key. Over-caught: my probe's legitimate-looking `model` value `sk-abc…` came back `[redacted]`. | Add `(?s)^\$argon2(id|i|d)\$` (and `bcrypt`/`ssha`) to `credentialShapeRe`, add `phc`/`credential`/`hash` to `secretKeyWords`, and record the residual in admin.go's bullet list. |
| RR40-007 | Low | internal/api/audit_gate_test.go:107 vs :48-50,:245 | The row for `POST /apps/{id}/deployments` claims only `deployment.rollback`, although deploy.go:252-254 writes `deployment.create` for every ordinary deploy; `also` — documented for precisely this shared-route case — is used by **zero** rows. Deleting the create-path journal call (or the branch) keeps the gate green as long as the rollback literal survives somewhere in internal/releases. | `{action: "deployment.create", also: []string{"deployment.rollback"}, pkg: "releases"}`. |
| RR40-008 | Low | internal/api/audit_gate_test.go:171-176,197-198,215-217 | Coverage is required per **Auth class**: only `AuthAdmin`/`AuthAny` mutating routes plus two hard-coded AuthNone entries need a row. A new administrative mutation mounted `AuthNone`/`AuthDevice` — a second bootstrap-style credential mint, say — needs no action and no reason and passes silently; today's unseen AuthDevice writers are `POST /device/ack` (releases/sync.go:101, changes deployment state), `POST /debug/sessions/{id}/results`, `POST /device/logs`. The sanity floor (`len(required) < 30`) sits 18 below the current 48, so a partial enumeration drop also passes. | Default-deny: require a row for every mutating route of every Auth class (or at least assert the floor at the live count and fail on a stale `adminMintRoutes` entry). |
| RR40-009 | Low | internal/api/audit_gate_test.go:236-237,245-249,271-300 | The gate is a tripwire, not a proof, and its header overstates it ("deleting the Record call breaks the gate", :18-20). An allowlist row passes on *any* non-empty `why`; a claimed action only has to exist as a string literal *somewhere* in the owning package, so a new route may borrow a sibling's action (a second registry row claiming `app.create`) and write nothing; and where an action has two literals, deleting one write stays green — permissions/grants.go:85 vs :93 (grant.create), :125 vs :130 (grant.revoke), snapshots restore.go:159,173,178 (backup.restore ×3), snapshots.go:272 vs config.go:178 (backup.create ×2). Behavioural proof exists for 9 of the 34 audited actions (audit_events_test.go:191-269). | Tag exemptions (`data-plane:`, `in-session:`, `no-state-change:`) and length-check them, assert the action literal sits in the file declaring the handler, and extend the behaviour test to `device.revoke`, `enrollment.*`, `connection.*`, `provider.*`, `release.pin`, `debug.close`, `preview.*`, `backup.pin`. |
| RR40-010 | Low | internal/auth/routes.go:44-50 + internal/api/middleware.go:195,229-232 | A **successful** login is journalled with `actor_kind='anonymous'`, `actor_id NULL` (verified on all 42 probe rows), because the actor is attached before authentication exists; only `target` names the account. So `GET /admin/audit?actor=…` (internal/audit/routes.go:13, scope admin) can never return the logins that opened an admin's activity — the first query an investigator writes. `admin.bootstrap` is anonymous by necessity. | `Service.Login` already resolves `adminID` (session.go:85): return it and write the success row through `Record` with an explicit `Event{ActorKind: admin, ActorID: adminID}` — server-derived, so no self-declared actor is involved. |
| RR40-011 | Low | internal/api/audit_gate_test.go:134 | The `POST /preview/sessions/{id}/driver-token` exemption (AuthAdmin, scope dev) argues about the *value* while exempting the *event*: minting a bearer credential that redeems into an app-scoped console session (preview.go:509,547) leaves no trace, unlike `token.create` (auth/routes.go:161) which journals a mint with metadata only. Impact is bounded — single-use, 5-minute TTL, loopback-only redemption (preview.go:513-517) — and the session is journalled at start/close. | Journal `preview.driver_token` with target = session id and no secret; keep the value out and the exemption for redeem. |
| RR40-012 | Info | internal/api/audit_gate_test.go:143-146,147-150,153,156 | The remaining exemptions check out against the code: `Service.Probe` (providers/service.go:238-253) issues one outbound `GET /models` and there is no `Exec`/INSERT/UPDATE anywhere in internal/providers/service.go, so "changes no state" is accurate; the backend-proxy/jobs/inference/brokered-call rows match the grant trail already journalled at permissions/grants.go:85,93,125,130. Worth knowing that a probe or a brokered call — both outbound, both made with a vault-backed credential — is attributed nowhere, and `POST /auth/refresh` (:94) rotates device credentials untracked. | Optional: outcome-only rows (`provider.probe`, `connection.request`) with target and no body. |
| RR40-013 | Info | internal/api/audit_events_test.go:198-204 | The rejected-login case asserts the mistyped **username** is absent (`assertAbsent(t, misTyped)`) but never asserts the wrong **password** absent — the passphrase needle at :206 is from the successful login and is a different string. A future regression that echoed the submitted body into the login context would keep this suite green, and that is the exact leak the design comment at auth/routes.go:42-44 claims to prevent. | After the 401 call: `h.assertAbsent(t, "wrong" + "-passphrase-0")` (concatenated so gitleaks stays quiet). |
| RR40-014 | Info | selector naming + auth/routes.go:51-62 | Two review-practice nits: the gate is named `TestAdminMutatingRoutesAreCovered`, so `-run Audit` — this brief's selector, and any reviewer's copy-paste default — runs only the behavioural half and reports green with the route table unchecked; and on the fail-closed login branch (auth/routes.go:57-62) the audit error is returned without the Warn the rejected-login branch gets (:51-55), so the one case where an administrative action was *withheld* for want of a trail logs nothing of its own. Relatedly, a login request whose stale session cookie is refused in the middleware (middleware.go:187-190 → session.go:153,164) never reaches the handler and is journalled nowhere. | Rename the gate `TestAuditAdminMutatingRoutesAreCovered`; Warn-log the success-branch audit failure the same way. |

Severity counts: Critical 0 · High 0 · Medium 3 (RR40-001..003) · Low 8 (RR40-004..011) · Info 3
(RR40-012..014). Nothing here is a secret leak, an auth bypass, or an administrative change that writes no
trail on the success path — the Mediums are all about the failure path and about anonymous write growth.

## 1. Coverage

```
$ flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 -run Audit -v ./internal/api/ 2>&1 | tail -40
--- PASS: TestAuditWiredAdminChangesWritesEvents (0.32s)
--- PASS: TestAuditFailedChangeWritesNoEvent (0.01s)
PASS
ok  	github.com/dbirks/smush/internal/api	0.349s
```
The access-log lines interleaved in that output also answer §3: both `POST /api/v1/auth/login` calls log
`actorKind=anonymous`, every other call `actorKind=admin`. Since `-run Audit` does not select the gate
test (RR40-014), I ran it on its own: `-run TestAdminMutatingRoutesAreCovered -v` →
`enumerated 48 admin mutating routes (52 table rows, 18 of them allowlisted)` /
`48 admin mutating routes: 34 audited, 14 allowlisted` → PASS.

`auditRouteCoverage` (internal/api/audit_gate_test.go:64-159) exempts 18 mutating routes; the 14 that the
enumeration actually requires a row for, with the exempting line:

| Route(s) | Line | Verdict |
|----------|------|---------|
| `POST /debug/sessions/{id}/commands`, `POST /preview/sessions/{id}/commands`, `POST /preview/sessions/{id}/results` | :129, :130, :131 | **Justified.** Bodies are keystrokes, coordinates, screen contents — the payloads spec:181 forbids storing — and the session is bracketed by journalled `debug.start`/`debug.close` (debug.go:180,270) and `preview.start`/`preview.close` (preview.go:225,267). |
| `POST/PUT/PATCH/DELETE /apps/{id}/backend/{path...}`, `POST /apps/{id}/jobs`, `POST /jobs/{id}/cancel`, `POST /providers/{alias}/chat`, `POST /providers/{alias}/transcribe`, `POST /apps/{id}/connections/{alias}/request` | :143-:146, :147, :148, :149, :150, :153 | **Justified.** AuthAny app/device data plane; the *decision* behind each is journalled (`grant.create`/`grant.revoke`, permissions/grants.go:85,93,125,130) together with `capability.denied`, and the connection/provider row that authorises the egress is journalled at upsert/delete. |
| `POST /admin/providers/{alias}/probe` | :156 | **Justified, factually verified.** `Probe` (providers/service.go:238-253) makes one outbound `GET /models`; no DB write exists in that file. Note the residual: an admin-triggered outbound call with a vault-backed secret leaves no trace (RR40-012). |
| `POST /preview/sessions/{id}/driver-token` | :134 | **Weakly justified — the one I would overturn.** The reason answers "may the value be stored?" while the question is "may the event be recorded?"; `token.create` proves a mint can be journalled without its secret (RR40-011). |
| `POST /enrollments`, `POST /enrollments/poll`, `POST /auth/refresh`, `POST /preview/driver/redeem` | :92, :93, :94, :135 | AuthNone, so outside the required set regardless. Creation of a *pending* enrollment is not an administrative decision (approve/deny is, pairing.go:723,732) and creation is per-IP limited (pairing.go:54-61, wire.go:44); poll is a read; redeem consumes a single-use loopback token. `auth/refresh` is the only one that changes credential state with nothing in the trail — defensible under spec:181's "administrative" wording, worth a follow-up. |

Every administrative change in the spec:181 enumeration has an action row: login/logout/password,
app create/archive, release publish/pin, deployment create/rollback, token create/revoke, secret
set/revoke, provider/connection upsert/delete, device revoke, enrollment approve/deny, preview/debug
start/close, snapshot pin/create/restore/prune/rekey. The coverage weaknesses are structural, not a
forgotten route: RR40-007 (`deployment.create` unclaimed) and RR40-008 (Auth class filter).

## 2. Secrets in audit contexts/targets

I read all 23 new `audit.Admin`/`AdminTx` maps (grep `audit\.Admin(\|audit\.AdminTx(`, internal/) plus the
snapshots helper. **No call site can carry a secret, token, password, PHC hash, session cookie, CSRF
token, provider option value or request payload.** Specifically:

- `admin.login` (auth/routes.go:46-50): `ip`, plus `username` *only* when `err == nil`. The password, the
  session cookie and the CSRF token are only `Login`'s return values (`newSecret(32)` at session.go:104,:109)
  and appear nowhere in the map; the test asserts the passphrase absent from every column (audit_events_test.go:206).
- `admin.logout` (:78): nil context — no session identifier (deliberate; the cookie is the secret).
- `admin.password` (password.go:126-128): username only, never the PHC hash.
- `token.create` (auth/routes.go:161-163): label, scopes, appIds, ttlSeconds — plaintext absent (test
  asserts it, audit_events_test.go:249-250). `admin.bootstrap` (tokens.go:180-182): label, kind.
- `secret.set` (vault/routes.go:61-63): name, version, encoding — the value is absent (test asserts it,
  audit_events_test.go:258-259, and :260 pins that the secret *name* must survive as metadata), and
  `encoding` is constrained to text|base64 at routes.go:45-53 so it cannot smuggle text either; the name
  itself is validated by `secretNameRe` (vault/vault.go:29, enforced in `Vault.Set` at vault.go:139).
- `provider.upsert` (providers/registry.go:140-142): alias, kind, driver, model — `options`, `base_url` and
  `secret_name` deliberately excluded. Live confirmation: my upsert journalled
  `{"alias":"probe.one","driver":"fake","kind":"llm","model":"[redacted]"}` and nothing else.
- `connection.upsert` (connections/registry.go:286-289): alias, origin, methods, appIds, allowPrivate,
  updated. The origin cannot smuggle credentials: `NormaliseOrigin` rejects userinfo, path, query, fragment
  and IPv6 zones (registry.go:81-100); `inject` (header-injection material) and the referenced secret name
  are excluded.
- `enrollment.approve|deny` (pairing.go:723-734): enrollment id, device id, `platform` (validated enum,
  pairing.go:351), decidedBy. The pairing **phrase** never reaches the trail — `handleApprovePhrase` passes
  it only to `ApprovePhrase` (pairing/routes.go:96-106) — and the key would be blanked anyway (`phrase` ∈
  `secretKeyWords`).
- `device.revoke` (devices.go:231-233), `release.publish` (generations.go:173-176), `deployment.*`
  (deploy.go:256-259), `release.pin` (deploy_routes.go:183-185), `preview.start|close`
  (preview.go:225-227,267-269), `debug.close` (debug.go:270-272), `app.create|archive`
  (apps.go:125-127,205-207), `backup.pin` (snapshots/routes.go:223-225): ids, validated slugs
  (`appKeyPattern` registry/apps.go:39,85; `uniqueSlug` :104,:213), numbers and booleans. `release.publish`'s `manifestHash` (`sha256:<hex>`) is a digest and is *not* blanked, because
  the `:` sits outside `blobRe`'s class — intended, and worth knowing as a shape-rule blind spot.

What `Redact` (audit.go:393-475, key list :253-261) does catch: any value whose key tokenises to
`secret|token|password|authorization|cookie|key|phrase|code|audio|prompt|dpop` (whole-token match over
camel/snake/kebab/dotted, plurals, glued acronyms), plus credential-*shaped* strings anywhere in any value:
Bearer/DPoP in any case, `smush_<word>_<secret>`, bare or truncated `eyJ…` JWTs, PEM headers, and ≥32-char
base64/hex blobs that contain a digit, punctuation or both cases. It recurses into maps, slices and
structs (normalised through JSON, :456-475). What it does **not** catch: (1) anything outside `Context` —
`Target`, `Action`, `RequestID` (RR40-005); (2) PHC/argon2 hashes and secrets under keys outside the eleven
words (`hash`, `phc`, `credential`, `value`, `label`) — RR40-006, reproduced live; (3) ≥32-char
single-case letter runs (:521-535) and short low-entropy secrets; (4) numbers and booleans. So the trail is
secret-free by *writer discipline*, with shape rules as a partial net — which is what admin.go:19-22
should say.

## 3. Actor source

Always the authenticated request context; never the body. `Admin`/`AdminTx` take no actor argument at all
(audit/admin.go:28-36) and `prepare` fills `ActorKind`/`ActorID` *only* from `httpx.ActorFrom(ctx)` and
`RequestID(ctx)` (audit.go:98-113), with the actor attached by the middleware before dispatch
(internal/api/middleware.go:195) and an anonymous default otherwise (:229-232). Every actor-ish value in
the new contexts is likewise ctx-derived or server-minted: `decidedBy` = `adminActor(r).ID`
(pairing/routes.go:113,117,130), `createdBy` = `deployerLabel(httpx.ActorFrom(…))`
(deploy_routes.go:88-90, :503), `revokedBy` = `httpx.ActorFrom(ctx).ID` with a `system` fallback
(devices/devices.go:214). No handler reads an actor from its body, so no caller can aim a token mint, an
enrollment approval or a device revoke at somebody else.

An **unauthenticated login attempt** records `actor_kind='anonymous'`, `actor_id` NULL (the empty id goes
through `nullStr`, audit.go:125), `target` NULL, `outcome='error'`, context `{"ip":"127.0.0.1"}` — verified
row by row in the probe DB, and pinned by audit_events_test.go:201-202 (no username on a rejected attempt).
Two consequences worth recording: a *successful* login is equally anonymous in the actor columns, so
logins are unfilterable by actor id (RR40-010); and a login request refused in the middleware (expired or
revoked cookie, session.go:153,164; middleware.go:187-190 never reaches the handler, so that attempt is
journalled nowhere at all (RR40-014).

## 4. Atomicity / fail-closed

**Inside the change's transaction — correct, and the model for the rest:** auth/tokens.go:180 (first-run
bootstrap, inside the redeem tx), pairing/pairing.go:723 and :732 (inside `store.Tx` of `decide`),
devices/devices.go:231 (inside the revoke cascade tx), releases/deploy.go:256 and
releases/generations.go:173 (both before `tx.Commit()`). At these six a failed audit insert rolls the
change back, so an unjournalled change cannot commit.

**After the change, error returned** — the 17 sites in RR40-003, including password.go:126 whose
`AdminTx(…, nil, …)` *is* an after-the-fact `Record` (RR40-004). Resulting state on audit-write failure:
change applied, trail empty, caller told it failed. For the idempotent writers (upsert by alias, revoke,
archive, pin, close) a retry converges and I accept the residual; for the creates it is a real finding:
an active token whose plaintext nobody has, an app row whose retry conflicts, a secret version nobody was
told about, a password changed while the CLI says it failed. The login handler is the most honest instance:
the dead session row is acknowledged in the comment and the cookie is never echoed
(auth/routes.go:57-62).

**Silently ignored — one:** `backup.pin` (RR40-002). The pre-existing `auditEvent` sites
(`backup.create`/`restore`/`prune`/`rekey`) defend themselves better because those operations are genuinely
durable and long-running before the event; `POST /backups/{id}/pin` is not, so the new site inherits a
fire-and-forget pattern it did not need to.

## 5. Abuse / unauthenticated growth

Yes, unbounded — RR40-001, measured. Login *is* otherwise well protected: `MaxFailedLogins = 5` per
`FailedLoginWindow = 15 * time.Minute`, sliding, keyed on both `ip:<RemoteAddr host>` and `user:<name>`,
reserved before verification and refunded on internal errors, cleared on success
(internal/auth/auth.go:48-51, session.go:70-72, :215-236), concurrent Argon2 capped at 2
(`maxConcurrentPasswordVerifies = 2` session.go:18, semaphore :46, acquire :75-80), constant-work verification for unknown or password-less users so timing is not an
enumeration oracle (session.go:87-96), and `ClientIP` taken from RemoteAddr rather than a client header,
so the limit cannot be spoofed (auth.go:206-212). Remote plain-HTTP login is refused outright
(auth/routes.go:31-33). The gap is not the limiter but where the append sits relative to it: every
rejection — including the pre-limit `InvalidArgument` and the post-lockout `Quota` — still appends, so
`audit_events` grows at HTTP request rate under anonymous flood with no retention policy anywhere in
internal/. On this platform (SQLite control DB, every writer fail-closed) unbounded anonymous growth is an
availability and lockout vector, not just untidiness. By contrast `admin.bootstrap` in the same commit
journals *only* on success and states that anonymous failures were rejected for exactly this reason
(auth/tokens.go:175-179).

## 6. Does the gate test fail closed?

```
$ flock ~/.cache/pi-orch/smush/go.lock go test -count=1 -run Audit ./internal/api/ ./internal/audit/
ok  	github.com/dbirks/smush/internal/api	0.357s
ok  	github.com/dbirks/smush/internal/audit	0.057s
```
Green, and so are the surrounding checks: `go test -count=1 ./internal/audit/` (`ok … 0.319s`),
`go test -race -count=1 ./internal/audit/` (`ok … 6.434s`), `go test -count=1 ./internal/auth/`
(`ok … 7.057s`), `go vet ./internal/auth/ ./internal/audit/ ./internal/api/` (silent), `gofmt -l` over the
twelve touched/related packages (silent), and `-run TestAdminMutatingRoutesAreCovered` (PASS, §1).

Reasoning over internal/api/audit_gate_test.go — I edited no source, so this is code reading, not an
experiment:

1. **Forgetting the table fails the test.** The enumeration walks the live wiring
   (`s.routeGroups()`, :184-200) — the same slice `buildAdminHandler` mounts (wire.go:231, :257-275, whose
   duplicate-pattern panic at :268-270 stops a route hiding behind a shadowed mount) — marks every
   `AuthAdmin`/`AuthAny` mutating route (plus `adminMintRoutes`) `required` (:191-199), and reports any
   required key missing from `auditRouteCoverage` in `missing` (:221-225) → `t.Errorf` (:257-260). That is
   the failure mode the header names, and it does fire.
2. **Lying about it in most ways also fails.** A stale row for a removed route (:252-255), an audited row
   with no `pkg` or a `pkg` that is not the group owner without a `cross-package:` reason (:238-243), a row
   whose claimed action has no string literal in that package (:245-249 via `auditActionLiteral`,
   :271-300, `go/ast` over non-test files so a comment cannot satisfy it), an allowlist row with no reason
   (:236-237), a covered route re-mounted at a different Auth class (:228-234), and an enumeration that
   collapses below 30 rows (:215-217) all fail.
3. **But three real evasions remain open.** An allowlist row needs only a *non-empty* sentence — any new
   administrative route can be self-exempted in one keystroke; an action claim is satisfied by a literal
   written for a *different* handler in the same package, so a route can be marked covered while writing
   nothing; and AuthNone/AuthDevice mutations are outside the required set entirely (RR40-008, RR40-009).
   Concretely today: `deployment.create` is asserted by no row because `also` is unused (RR40-007), and
   `grant.create`, `grant.revoke`, `backup.create`, `backup.rekey`, `backup.restore` have 2-3 literals each,
   so deleting one write site would not fail the gate (RR40-009).
4. The behavioural half is honest but partial: `TestAuditWiredAdminChangesWritesEvents` proves writes and
   secret-absence for 9 actions across the console's own story, and `TestAuditFailedChangeWritesNoEvent`
   (:295-317) proves the other convention — a change that never happened writes no event. The remaining 25
   audited actions rest on the static claim alone.

So: the gate fails closed against *omission* (the case it was built for) and against staleness/ownership
drift, but not against *assertion* — a route author can satisfy it without writing an event, which is why
RR40-007/-008/-009 are Low rather than Info.

## Fixes

Applied by worker `fix-rr40` against the findings it was assigned (RR40-001..007, RR40-010,
RR40-013, RR40-014). RR40-009/-012 are untouched: they are gate-design and
coverage-policy changes the brief did not assign. RR40-008 and RR40-011 were picked up later, by
worker `fix-rr40-lows`; their rows are appended at the end of this table.

| ID | What changed | Test |
|----|--------------|------|
| RR40-001 | `internal/auth/session.go`: `Login` splits into `LoginAttempt`, which returns `LoginResult{Attempted, Lockout}`; `Login` is a wrapper with the old signature. `reserveAttempt` now reports the reservation that *exhausts* the budget, so the transition is visible exactly once. `internal/auth/routes.go` journals `admin.login` only when `Attempted` (a request that consumed a limiter slot and reached password verification), never for the empty-credential 400 or the locked-out 429, and writes one `admin.lockout` (outcome `denied`, context `{ip}`) on the transition. | `internal/auth/audit_rr40_test.go::TestAuditLoginTrailDoesNotGrowForFreeRequests` — 30 empty-credential POSTs → 0 rows; 5 real attempts → 5 rows + exactly 1 lockout row; 30 locked-out POSTs → still 5 and 1; one more real attempt from a clean IP is still journalled. |
| RR40-002 | `internal/snapshots/routes.go::handlePin` journals through `audit.Admin(r.Context(), …)` and returns the error, instead of `auditEvent` (which printed to stderr and answered 200 with no trail). Other `auditEvent` call sites are unchanged — see NOTES for the list. | `internal/snapshots/pin_audit_rr40_test.go::TestPinJournalsAndFailsClosed` — happy path writes one `backup.pin` row with target + metadata; with an `INSERT` trigger blocking `audit_events` the route no longer answers 200 and claims no row. |
| RR40-003 | `internal/audit/admin.go`: `Admin`, `AdminActor` and `AdminTx` write through `context.WithoutCancel(ctx)` (values kept, so actor and request id still come from the ctx), and the doc comment now states the residual: only `AdminTx` is atomic, so a non-transactional writer that fails its journal write fails the *request* with the *change already durable*. | `internal/audit/admin_rr40_test.go::TestAuditAdminSurvivesCancelledContext` (cancelled ctx and an already-expired deadline both still record, with the ctx actor/request values intact). |
| RR40-004 | `internal/auth/password.go::SetPassword` runs UPDATE + id lookup + `AdminTx(tx, …)` inside one `store.Tx`, replacing the `AdminTx(…, nil, …)` spelling that was a post-commit `Record` in disguise. | `internal/auth/audit_rr40_test.go::TestAuditSetPasswordRollsBackWithItsEvent` — with `audit_events` inserts blocked by a trigger, `SetPassword` errors and the stored hash is unchanged. |
| RR40-005 | `internal/audit/audit.go::prepare` passes `Target` through `redactString` (the value rules; key rules do not apply to a target), and the `Event` doc comment states the exemption for server-minted ids/names. | `internal/audit/admin_rr40_test.go::TestAuditTargetRedactedByValueRules` — names, secret names and canonical UUIDs survive; a bearer credential, a PHC hash and a long mixed-case blob come back `[redacted]`. |
| RR40-006 | `internal/audit/audit.go`: new `phcRe` value rule for `$argon2(id|i|d)$`, `$scrypt$` and `$2a$/$2b$/$2y$` bcrypt (kept out of `credentialShapeRe`, whose alternatives stay byte-identical with `internal/obs` and the host sanitizers); `phc` + `verifier` join `secretKeyWords`; `hash`/`hashes`/`credential` join a new `secretWholeKeys` checked against the whole key only — as *token* words they would have blanked `manifestHash`, `objectHash`, `plainHash`, i.e. the content addresses the trail needs, and `credentials` (plural) would have stopped being a walked container, both pinned by `TestRedact` / `TestAuditRedactsStructsAndLongBlobs`. Residual recorded in `admin.go`. | `internal/audit/admin_rr40_test.go::TestAuditRedactsPasswordHashValues` — the review's probe value (`phc in label: $argon2id$…`) is `[redacted]` in `redactString`, in `Redact` and in the stored column; qualified digest names and algorithm prose stay readable. |
| RR40-007 | `internal/api/audit_gate_test.go`: the `POST /apps/{id}/deployments` row claims `deployment.create` with `also: ["deployment.rollback"]` (first use of `also`); the `POST /auth/login` row likewise claims `also: ["admin.lockout"]` for the event RR40-001 adds. | `TestAuditGateAdminMutatingRoutesAreCovered` still reports `48 admin mutating routes: 34 audited, 14 allowlisted`. |
| RR40-010 | `audit.AdminActor` (RR40-003's file) takes an explicit server-derived actor; `handleLogin` names the administrator `LoginAttempt` resolved, so the success row is `actor_kind=admin`, `actor_id=<adminID>`. `Event`'s doc comment restricts the override to server-derived identities. | `internal/auth/audit_rr40_test.go::TestAuditLoginJournalsAuthenticatedActor` (kind/id/`target=admin`/`outcome=ok`, no cookie or passphrase in the context, and a rejected attempt still anonymous with `actor_id` NULL) and `internal/api/audit_events_test.go::TestAuditWiredAdminChangesWritesEvents` case 1 now asserts the row's `actor_id` equals the harness admin. |
| RR40-013 | `internal/api/audit_events_test.go` asserts the mistyped **passphrase** absent after the 401, not only the username. | `TestAuditWiredAdminChangesWritesEvents` (`h.assertAbsent(t, "wrong"+"-passphrase-0")`). |
| RR40-014 | Gate renamed `TestAdminMutatingRoutesAreCovered` → `TestAuditGateAdminMutatingRoutesAreCovered`, which also makes `-run Audit` select it (substring match) instead of silently skipping the route table; the header comment says so. The fail-closed login branch now `Warn`s the audit failure the way the rejected branch does. `docs/TEST-MATRIX.md` updated for the new name and for the selector consequence. Other mentions in `docs/STATUS.md` / `docs/THREAT-MODEL.md` are outside this worker's files and are reported as a follow-up. | `go test -count=1 -run 'Audit' ./internal/api/` now runs the gate together with both behaviour tests (all three `--- PASS`). |
| RR40-008 | `internal/api/audit_gate_test.go`: the enumeration is default-deny — every mutating route of **every** Auth class needs a row (`adminMintRoutes` deleted; its two routes are covered by their own rows already). Three AuthDevice writers that the old filter could not see are now allowlisted with the reason read from each handler: `POST /device/ack` (device reporting the outcome of an instruction whose `deployment.create`/`deployment.rollback` is journalled; the deployments row is the record), `POST /debug/sessions/{id}/results` (result of a command inside an audited debug session, body is a payload), `POST /device/logs` (device telemetry; the app_logs store is the record). The sanity floor no longer sits 18 below the live count: it is `len(auditRouteCoverage)-1` (54 against 55 enumerated), so an enumeration that drops routes fails instead of passing quietly, with an absolute backstop at 50. | `go test -count=1 -run TestAuditGate -v ./internal/api/` → `enumerated 55 mutating routes (55 table rows, 20 of them allowlisted)` / `55 mutating routes: 35 audited, 20 allowlisted` → PASS. Removing a row from `auditRouteCoverage` without removing its route fails on the missing/stale/floor checks. |
| RR40-011 | `internal/preview/preview.go::issueDriverToken` journals `preview.driver_token` (`audit.Admin`, target = session id, context `{sessionId, appId, generation}` — never the token) after the mint, returns the journal error, and deletes the minted credential on that error so a refused mint leaves nothing live. The gate row for `POST /preview/sessions/{id}/driver-token` is now an audited row naming that action (`pkg: preview`) instead of an exemption; the redemption route stays exempt. | `internal/preview/audit_rr40_011_test.go::TestAuditDriverTokenMintJournalsEventWithoutTheToken` (row exists with target/outcome/actor and session metadata; no column of any row carries the issued value) and `::TestAuditDriverTokenMintFailsClosedWhenTheJournalIsUnwritable` (with `audit_events` dropped, the handler errors, writes no body, and keeps 0 tokens). |

RR43-001, which rereview-43 raised against these fixes, is closed in the same pass: the seven
`internal/auth/audit_rr40_test.go` / `internal/audit/admin_rr40_test.go` regression tests are
renamed `TestAuditLoginTrailDoesNotGrowForFreeRequests`, `TestAuditLoginJournalsAuthenticatedActor`,
`TestAuditSetPasswordRollsBackWithItsEvent`, `TestAuditAdminSurvivesCancelledContext`,
`TestAuditAdminActorOverridesContextActor`, `TestAuditTargetRedactedByValueRules`,
`TestAuditRedactsPasswordHashValues`, so `-run Audit` selects them; `go test -count=1 -run Audit -v`
now reports 3 `--- PASS` lines in `internal/auth/` (the three renamed here) and 12 in
`internal/audit/` (the four renamed here plus that package's pre-existing `Audit`-named tests and
their subtests). Mentions of the old names in
this file and `docs/reviews/rereview-43.md` are updated (names only).
