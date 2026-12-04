# RR5-002: can config restore avoid resurrecting revoked grants?

Design research only — no code changed. Follow-up to `docs/DECISIONS.md` ADR-0021, which accepted the
residual as a limitation and deferred "the design question (append-only revocation evidence carried by
the export, or an explicit 'restore grants only if not revoked since' tombstone table)" to this file.
Finding trail: `docs/reviews/rereview-5.md` §RR5-002 (High), `rereview-6.md`, `rereview-7.md`
("Still partially fixed … lost revocation rows can still be resurrected on config restore").

## 1. The residual, stated precisely

Today a config restore preserves every revocation it can *see* and silently re-authorises every
revocation it cannot. The visibility test is row identity:

- `internal/snapshots/config.go:76-79` exports only `FROM grants WHERE app_id = ? AND revoked_at IS
  NULL`, so revoked grants never enter the export (`omitted.grantsSkipped` at `:126`);
  `revoked_at`/`expires_at` are also blocklisted by name at `:24-29`.
- `internal/snapshots/configrestore.go:284-291` skips an exported grant whose row **still exists**
  (reason `"already exists"`, live state wins, `INSERT … ON CONFLICT(id) DO NOTHING` at `:515-527`).
- RR5-002's earlier fix (`611aa8b`) closed the expiry half: missing expiry info is refused
  (`:293-298`, `"expiry unknown; re-grant required"`) and a grant that lapsed after export is refused
  (`:300-310`, `"expired"`).
- Restore never touches the audit log, tokens or key material (`internal/snapshots/restore.go:73`),
  and only the five exported tables are written (`internal/snapshots/configrestore.go:491-493`).

So the hole is exactly: *grant G was live at export time, G was revoked afterwards, and G's row
(including its `revoked_at`) no longer exists on this server.* The restore sees no row, no tombstone,
no revocation column, and re-inserts the exported allow — permanently if the grant had no expiry.
An exported `expiresAt` bounds the damage of a time-limited grant only.

### Loss vectors that produce that state

| Vector | Reachable today? | Notes |
|---|---|---|
| Whole control DB lost; server rebuilt; old config export imported | yes (the intended DR story) | no in-DB evidence survives any of the designs below |
| Control DB rolled back / file-copied from an older snapshot | manual operator action only | no supported control-DB restore path exists; snapshots restore app-data kv (`restore.go`) and config rows (`configrestore.go`) only |
| `DELETE` of grant rows: operator SQL, or a future app/device delete | not today | `grants.app_id` and `grants.device_id` are `ON DELETE CASCADE` (`001_init.sql:159-160`); no `DELETE FROM grants`, `apps` or `devices` exists in the code (apps are archived, `internal/registry/apps.go:182-196`) |
| Device-scoped grant row dropped by cascade, then config restored | latent | the FK cascade is the one *schema-level* resurrection path, and it is why any tombstone must not be FK-cascaded |
| Attacker-supplied export (crafted `expiresAt: null`, RR6 note) | needs snapshot-metadata write access | matters for designs that trust in-document claims; see §4 |

### Spec constraints (all binding)

- `SMUSH_IMPLEMENTATION_SPEC.md:439` (G-03): "Restore selective collections/files with dry run, conflict
  handling, admin confirmation, pre-restore backup and audit. **Never restore key/revocation state**,
  audit log, external effects or replay jobs automatically."
- `:247` (CFG-01): "**Never roll back credential revocation.**"
- `:437` (G-02): "**Recovery cannot re-enable revoked permissions** or restore deleted tokens."
- `:615` (AC-16): "audit/revocations not rolled back; restore dry-run and confirmation."
- `:431` (SEC-01): "revocation enforced online and at next sync."
- `:47` (non-goals): "no … restoration of revoked credentials."
- `:39` (P-14): safe restore.

Read together: a restored grant must not be *effective* unless the server can show it is not revoked.
Nothing in the spec requires the restore to remain frictionless, so a design may lawfully be
inconvenient; it may not be permissive-by-default.

## 2. Prior art worth stealing

- **Keycloak** has realm/client/user "not-before" revocation policies: one timestamp outside the token
  stream, and any token issued before it is rejected (`https://www.keycloak.org/docs/latest/server_admin/`).
  That is design (B) reduced to one scalar — coarse, and it works because it is *not* stored in the
  artefact being replayed.
- **CouchDB** represents a deletion as a new revision (`_deleted` stub) rather than removing the
  document, precisely so replication of an older copy cannot resurrect it
  (`https://docs.couchdb.org/en/stable/replication/intro.html`). Design (A).
- **etcd** refuses reads at compacted revisions and forces a full relist instead of guessing
  (`https://etcd.io/docs/v3.5/op-guide/maintenance/`): when evidence for a decision is gone, fail
  closed and demand fresh state. The fail-closed fallback in (D).

## 3. Option (A): persistent revocation tombstones consulted at restore

**Shape.** A new append-only table, written transactionally by `permissions.Service.Revoke`
(`internal/permissions/grants.go:79-91`) and consulted by the config restore planner.

```sql
-- internal/store/migrations/007_grant_revocations.sql
-- RR5-002: revocation evidence that outlives the grant row. Deliberately NOT an FK cascade:
-- deleting an app or device must not erase the fact that a grant was revoked.
CREATE TABLE grant_revocations (
  grant_id    TEXT PRIMARY KEY,
  app_id      TEXT NOT NULL,          -- plain column, no REFERENCES: survives app deletion
  device_id   TEXT,                   -- snapshot of the scope, audit/report only
  capability  TEXT NOT NULL,
  decision    TEXT NOT NULL,          -- 'allow' | 'deny' as of revocation
  revoked_at  TEXT NOT NULL,
  expires_at  TEXT,
  actor       TEXT NOT NULL,
  reason      TEXT
);
CREATE INDEX grant_revocations_app ON grant_revocations(app_id, capability);
```

Consult it in `planConfigRows` (`internal/snapshots/configrestore.go:277-320`), right after the
row-exists check:

```go
if revoked, err := revokedEvidence(g.ID); err != nil { … } else if revoked {
    add("grants", g.ID, "revoked after this export; re-grant required")
    continue
}
```

and again *inside* the apply transaction, so a revoke that lands between dry-run/plan and apply
cannot slip through (transactions begin IMMEDIATE — `internal/store/store.go:37-42`). Use
`INSERT … SELECT … WHERE NOT EXISTS (SELECT 1 FROM grant_revocations WHERE grant_id = ?)`, or re-check
inside the tx before calling `insertConfigRow`.

**Variants.**

- **A1 (recommended) id-keyed tombstones, permanent.** Grant ids are UUIDv7 and never reused
  (`grants.go:63-71`), so id lookup is unambiguous and never produces false positives. Rows are tiny
  (~150 B); a personal server with thousands of lifetime revocations is <1 MiB. No TTL, no policy knob.
- **A2 + coarse per-app watermark.** Also keep `MAX(revoked_at)` (derivable by query from A1, no new
  column) and refuse *every* missing grant row from any export older than it. Covers "the grant was
  deleted outright and its tombstone went with it" only in the case where the tombstone table itself
  survived, so it buys little on top of A1; cheap to add later as defence in depth.
- **A3 tombstones inside the export.** Export a `revocations` section (negative facts) so a rebuild on
  a fresh server still learns about revocations that predate *that* backup. Safe in direction (imported
  tombstones can only deny), but G-03's sentence "never restore revocation state" is normally read the
  other way; it needs an ADR note and it grows the export. It also cannot help the RR5-002 ordering,
  because an export taken before the revocation cannot contain it. Not recommended now.

**Retention vs. backup age.** Option (a) as posed ("kept for N days > max backup age") is not sound
today, because nothing bounds config-export age: `Prune` only selects `kind = 'data'`
(`internal/snapshots/restore.go:275-300`), config snapshots are never deleted, and an operator may hold
a downloaded copy (`GET /backups/{id}/config`, `routes.go:30`) indefinitely. So either tombstones are
permanent (A1), or config exports must first get a hard age bound — refuse restore of a config snapshot
whose *server-side* `snapshots.created_at` exceeds a configured maximum, which is a separately useful
guard against stale restores anyway. Prefer permanent tombstones over a new invariant.

**Files.**
`internal/store/migrations/007_grant_revocations.sql` (new; next free number — `001_init.sql` is
read-only per project rules); `internal/permissions/grants.go` (revoke writes the tombstone + audit in
one tx; new unexported `revokeTx`), `internal/permissions/routes.go` (pass `httpx.ActorFrom(r)`
identity and an optional `reason` into `Revoke`), `internal/snapshots/configrestore.go` (plan skip +
in-tx re-check), `internal/snapshots/config.go` (add `"grant_revocations"` to `notExported`,
`:163-165`; count them into `omitted.grantRevocations`), `api/openapi.json` (the
`/backups/{id}/restore-config` conflict `reason` enum/documentation), `docs/ARCHITECTURE.md` §5 table
ownership (`grant_revocations(permissions)`), `docs/OPERATIONS.md` + `docs/DECISIONS.md` (supersede
ADR-0021).

**Tests.**
- `internal/permissions/revocations_test.go` (new): `TestRevokeWritesTombstoneAtomically`
  (one tx: update + tombstone; force an error after the update and assert neither landed),
  `TestRevokeIsIdempotentAndDoesNotDuplicateTombstone`,
  `TestTombstoneSurvivesDeviceDeleteCascade` (`DELETE FROM devices WHERE id=?` on a device-scoped
  grant, tombstone still there), `TestRevokeAuditsWithRedactionSafeRef` (assert the written event
  carries a non-`[redacted]` reference — see §6).
- `internal/snapshots/config_revocations_test.go` (new):
  `TestConfigRestoreRefusesGrantWithLostRowButTombstone` — the decisive RR5-002 reproduction: export
  live grant → revoke → `DELETE FROM grants WHERE id=?` (simulating row loss, not cascade) →
  `PlanConfigRestore` reports `grants/<id>` `"revoked after this export; re-grant required"`,
  `WouldWrite == 0`; `RestoreConfig` inserts nothing;
  `TestConfigRestoreResurrectsNothingUnderDeviceCascade` (same through device deletion);
  `TestConfigRestoreInsertsGrantWithNoTombstone` (false-positive check: an unrelated lost live grant
  still restores); `TestConfigRestoreTombstoneCheckRacesRevoke` (plan first, revoke, then apply —
  apply must skip). Reuse the existing env helpers (`helpers_test.go:212` `e.grant`,
  `config_expiry_test.go:14` `e.grantWithExpiry`).
- Regression: existing `TestConfigRestoreRoundTripAndRevokedGrants`, `TestConfigRestoreKeepsPostExportRevocation`
  and the whole `internal/snapshots` package must stay green.

**Trade-offs.**
+ Precise: only the provably revoked grant is refused; unrelated grants restore normally.
+ Server-side evidence: immune to a forged document (contrast §4).
+ Satisfies G-03/CFG-01/G-02/AC-16 for every revocation whose row or tombstone survives.
+ Also gives the (currently missing) durable audit trail of *what* was revoked and by whom.
− New migration, one more write per revoke (trivial volume).
− Useless when the tombstone is lost with the whole DB (full DR): A1 is not a whole-DR fix.
− Permanent rows, so a long-lived server accumulates data; a documented "prune tombstones older than
  any restorable export" job would need the export-age invariant first.
− App-device FK cascade still removes the live row; the design must keep tombstones out of every
  cascade path, which is easy to regress in a future migration.

## 4. Option (B): monotonic grant epoch stored outside backups

**Shape.** The server keeps a `grant_epoch` (int64, monotonic, bumped on every grant revoke — or on
every grant mutation for a stricter rule). The config export records the epoch it was taken at. At
restore, if `live epoch > export epoch` *and* the grant row is missing, the grant is unverifiable and
is refused; live rows still win.

Where it lives is the whole design problem, and every candidate has a hole:

1. **New column/table in the control DB** (a column on the single-row `servers` table,
   `001_init.sql:5-9`, or a new one-row control-state table — there is no generic kv table today;
   `004`/`005` are idempotency-receipt specific). Survives a *config* restore (restore writes
   only the five exported tables, `configrestore.go:491-493`), so it closes the same window as A1 —
   and dies in exactly the same whole-DB-loss case.
2. **File outside the DB** (`<dataDir>/grants/epoch`, next to the vault keyring, `docs/OPERATIONS.md:44-56`).
   This is the only variant that survives an out-of-band control-DB rollback, but it becomes a fourth
   piece of operator-backed-up state ("separately backed up keys" already exists, G-03) and its loss
   must fail closed — i.e. it collapses into (C)/(D) when missing.
3. **In-document claim** (`{"grantEpoch": N}` in the export): unusable as a security control. Config
   exports are plaintext by policy (`routes.go:86`; manifest `"encrypted": false`, `config.go:155`), the
   format marker carries no provenance, and `loadConfigExport` only verifies the payload against the
   locally stored manifest (`configrestore.go:171`) and decodes it with `DisallowUnknownFields` but no
   signature (`:175-182`). RR6 already exploited the same weakness with a crafted
   `expiresAt: null`. An attacker who can write the document controls the epoch, so the check is
   worthless in exactly the form that requires no new operator state.

Granularity is the second problem: one epoch is a bloom filter over all revocations. A single revoke
anywhere on the app makes every missing grant row from an older export unverifiable, so operators
re-grant grants that were never revoked — while, conversely, an epoch bump caused by an *unrelated*
revoke produces the same collateral. Per-grant monotonic state is exactly a tombstone, i.e. option (A).

**Files (if pursued).** `internal/store/migrations/007_grant_epoch.sql`;
`internal/permissions/grants.go` (bump inside `Revoke`);
`internal/snapshots/config.go` + `configrestore.go` (`grantEpoch` field, strict-decode interplay with
`DisallowUnknownFields` at `:175` — needs `configFormat` → `smush-config-export-v2`);
`internal/snapshots/crypto.go:145-200` if the epoch is bound into envelope AAD (data backups only);
tests in `internal/snapshots/config_epoch_test.go`
(`TestConfigRestoreRejectsStaleEpoch`, `TestConfigRestoreAcceptsCurrentEpochGrant`).

**Trade-offs.**
+ One integer; cheap to store, cheap to consult, no growth.
+ Coherent story for "any grant from an era we cannot vouch for is suspect".
− Coarse: one revocation invalidates every missing grant from that export.
− Only meaningful if stored *outside* both the export and the control DB — and then it is operator-managed state with a fail-closed-on-loss path, i.e. (C) wearing a counter.
− In-document epoch is attacker-writable: not a control.
− Needs a format-version bump, so old exports must fail closed anyway (`DisallowUnknownFields` + format check at `configrestore.go:175-183`).

## 5. Option (C): restore marks every restored grant "needs re-confirmation"

**Shape.** Whatever a restore *inserts* is not live: it lands in a provisional state until the owner
confirms it. Because the restore path inserts only rows that are currently missing (`:284-291`),
the flagged set is exactly the set whose live state is unknown — no evidence question left.

Implementation: migration `007_grant_pending.sql`
(`ALTER TABLE grants ADD COLUMN pending_confirmation INTEGER NOT NULL DEFAULT 0`), the grant insert at
`configrestore.go:515-527` sets it to 1 for restored rows, every read path treats pending as not-live
(`decide` `grants.go:167`, `SyncGrants` `:237`, `DeviceGrants` `:248`), a `POST /admin/grants/{id}/confirm`
route plus a bulk confirm, a console column/CTA in `web/src/pages/Permissions.tsx`, CLI verb, and
`api/openapi.json`. The export query must also omit pending grants (like revoked ones), so a backup taken while grants sat
pending cannot smuggle them past the confirmation gate — it loses them instead, and the owner re-grants.
That is the intended fail-closed direction, and it is the UX price of (C).

**Variants.**
- **C1 everything restored** — simple, unconditional, no evidence needed.
- **C2 only grants the plan cannot verify** (row missing AND no tombstone AND export older than the
  revocation watermark) — needs (A) or (B) anyway, so it is a refinement, not an alternative.
- **C3 restored grants get a short TTL instead of a flag** (e.g. `expires_at = min(orig, now+72h)`,
  audited loudly) — no new column, no UI, no new route: the grant simply expires on its own and the
  existing expiry machinery does the enforcement. Cheapest thing that plausibly satisfies G-02. Cost:
  the app breaks 72 h after a DR restore with an opaque `expired` reason unless the restore plan receipt
  and an audit event spell out what will lapse.

**Files.** as above: migration, `internal/snapshots/configrestore.go` (insert + plan report line),
`internal/snapshots/config.go` (omit pending), `internal/permissions/{grants,routes}.go` (pending in
`Grant`, confirm route, list filter), `internal/api/wire.go:131-147` + `internal/releases/sync.go`
grants extender (pending must not reach devices), `web/src/pages/Permissions.tsx`, `api/openapi.json`,
`docs/ARCHITECTURE.md` §6 device-sync note.
**Tests.** `internal/snapshots/config_pending_test.go`
(`TestConfigRestoreInsertsPendingNotLive`, `TestPendingGrantDeniedByAuthorize`,
`TestPendingGrantNotInDeviceSync`, `TestConfirmPendingGrantMakesItLive`,
`TestConfigExportOmitsPending`), `internal/permissions/pending_test.go`, and a console test in
`web/src/pages/Permissions.test.tsx` (new file; the console has vitest page tests such as
`PairDevice.test.tsx`).

**Trade-offs.**
+ The only design that is correct under total evidence loss, and it never trusts the document.
+ Directly matches G-02/G-03's letter: nothing re-enabled without a fresh human decision.
− Kills the point of config restore for the common legit case (DR of a home server with 30 grants):
  the owner must click 30 times before the watch works again.
− New column + enforcement in three read paths + sync payload: a wide, easy-to-half-implement surface
  (any path that filters on `revoked_at IS NULL` but forgets `pending = 0` re-opens the hole).
− C3's TTL trick reuses "expired" for a different meaning, which is confusing forensics.

## 6. Option (D), and the recommendation

**(D) fail closed when the evidence is absent.** Not a mechanism, the mechanism's missing half, and the
pattern the codebase already uses twice (`"expiry unknown; re-grant required"` at
`configrestore.go:293-298`, `"device … is not present on this server"` at `:311-318`): a plan conflict
reason plus refusal to insert, so the owner re-grants. Its cost is identical to (C1)'s in the
whole-evidence-loss case and zero otherwise. It needs no new state and no enforcement surface, which is
why it is the right companion to (A) and the wrong thing to ship alone (it refuses *every* grant restore
on a rebuilt server, including ones with no revocation history at all).

**Recommendation: (A1) with the (D) fallback.**

Implement permanent, id-keyed revocation tombstones, consulted at plan time and again inside
the apply transaction; keep the existing RR5-002 fail-closed skips unchanged. Take **C3** as a small,
separate hardening *only if* a reviewer demands protection against whole-control-DB rollback, keep **(D)**
as the behaviour whenever tombstone evidence cannot be established at all, and keep (B) on the shelf unless
config exports become authenticated documents.

Why:

1. A1 closes the exact mechanism the reviewers keep re-finding — `configrestore.go:285` checks only the
   row id it is about to insert — by making the evidence independent of the row's lifetime. It converts
   "revocation state" from a column that dies with the grant into a fact that outlives it, which is
   what G-03/CFG-01/G-02 actually ask for.
2. A1 is *server-side* evidence, so it is immune to the document-forgery weakness that kills (B) in its
   most convenient form, and it preserves the useful property of config restore (only provably revoked
   grants are refused; everything else restores). (C) throws away that property for every restore.
3. (B) with a single integer is strictly coarser than (A1) and strictly weaker against a forged
   document; it also forces an export format bump. Its one advantage — surviving whole-DB rollback —
   is also (C)'s advantage, and (C) gets it without pretending a scalar proves anything.
4. (C) is the honest answer for full DR, but as the *default* it converts a security control into
   routine operator pain, and half-implementing it (a path that forgets `pending`) silently reintroduces
   the bug. Keep it as the documented behaviour when evidence is *absent* (i.e. the (D) fallback), not
   as the normal restore outcome.
5. A1 needs no new operator obligation. Any TTL variant of (A) requires bounding config-export age
   first, and today nothing bounds it (`restore.go:275-300` prunes `kind='data'` only).

**Ship it with these companion changes** (all small, all in the same commit series):

- Fail-closed fallback (D): when the restore cannot speak to a grant's current state at all — the
  tombstone table is absent/empty on a server that has restored exports, or the export predates the
  first migration — skip with reason `"revocation evidence unavailable; re-grant required"`, mirroring
  the existing `"expiry unknown; re-grant required"` precedent. Do not mark pending: skipping is already
  the codebase's language for "we cannot prove this is safe".
- Audit the revocation (it is not audited today: `internal/permissions/routes.go:69-85` records nothing
  for grant revoke or grant create, unlike `appconfig` Set/Rollback). The event must carry the grant
  reference in `Event.Target`, *not* in `Context`: `audit.redactString` blanks any ≥32-char
  base64url/hex-ish string (`internal/audit/audit.go:244`, `:340-359`), and a UUIDv7 matches, so a
  grant id in context would land as `[redacted]` and be useless as evidence.
- Add `"grant_revocations"` to the config export's `notExported` manifest list
  (`internal/snapshots/config.go:163-165`) so the exclusion is explicit, and assert it in
  `internal/snapshots/config_test.go::TestCreateConfigExportsNoSecretsAuditOrRevocations`.
- Add an age bound to config restores (refuse or loudly flag a config snapshot whose server-side
  `snapshots.created_at` is older than a configurable `maxConfigBackupAge`, default e.g. 30 days). That
  is the invariant (A)-with-TTL would have needed, it shrinks the resurrection window for every other
  design, and it is cheap: the timestamp is already in the row and is not attacker-editable without DB
  write access.
- Supersede ADR-0021 with an ADR recording tombstones + the fallback, and add the operator step to
  `docs/OPERATIONS.md` (after a config restore, review the plan's skipped-grant reasons before letting
  devices sync). Keep `docs/STATUS.md`'s AC-16/AC-09/P-14 rows honest: the residual becomes
  "revocations lost together with the whole control DB remain possible".

**Out of scope / follow-ups found on the way** (not caused by this design, report don't fix here):

- Grant create/revoke/confirm write no audit events, so G-03's "restore … and audit" cannot be
  satisfied for grants today (fixed by the companion change above).
- Device revocation (`internal/devices/devices.go:188-220`) does not revoke device-scoped grants; it
  relies on device-token revocation at auth time, so a restored config that references a revoked device
  is skipped for a different reason (`configrestore.go:311-318`). Worth a follow-up finding.
- Config exports are unauthenticated, unencrypted and carry no server binding (`configrestore.go:162-194`,
  `routes.go:86`), unlike sealed data backups (M4-002, `crypto.go:145-200`): an operator who can write
  `snapshots.manifest_json` plus an object can restore an arbitrary grant document. Sealing config
  exports (or signing their hash into the manifest) is the real fix and is the precondition for ever
  trusting in-document metadata such as an epoch.
- `Prune` only prunes `kind='data'` (`restore.go:284`), so config exports accumulate forever: storage
  growth plus an unbounded resurrection window. Fix alongside the age bound.

## 7. Verification plan for the implementing worker

```
flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 ./internal/permissions/
flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 ./internal/snapshots/
flock ~/.cache/pi-orch/smush/go.lock go test -race -p 1 -count=1 ./internal/snapshots/
flock ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1 ./internal/api/      # openapi route/schema drift
gofmt -l internal/permissions internal/snapshots internal/store
```
plus `pnpm --filter @smush/web test` (or the repo's `pnpm test`) if the console changes.
