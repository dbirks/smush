# Smush operations notes

Operator-facing workflows that the CLI does not (yet) expose as verbs, and the operator detail behind the
verbs it does. All commands below are issue-able with the admin token written by `smush login`
(`$SMUSH_HOME/config/admin-token`); the API base is the server root, e.g. `https://<HOST>:8443`.

```bash
ADMIN_TOKEN=$(cat "$SMUSH_HOME/config/admin-token")
export BASE_URL="https://<HOST>:8443/api/v1"
```

Each section names the scope its routes require (the token must be admin-authenticated *and* carry that
scope): `admin` for backups, keyring and config restore, `dev` for generation sources and debug sessions,
`devices` for pairing administration. Keyring routes additionally require an **unrestricted** admin token:
one limited to particular apps is refused with `FORBIDDEN` ("an unrestricted admin token is required").

## Generation diff and extract

Two admin routes carrying the `dev` scope expose the source archive of a deployed generation
(`internal/snapshots/routes.go`). They only work for generations that were deployed with a
`source` archive (`smush deploy` with the optional source tar); without one they return
`NOT_FOUND`.

Diff two generations of an app (per-file added/removed/modified plus unified diffs for text
files up to the size cap):

```bash
curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$BASE_URL/apps/<app-id>/generations/<A>/diff/<B>"
# 200 -> {"appId": "...", "from": <A>, "to": <B>, "changes": [
#   {"path": "src/main.ts", "status": "modified|added|removed",
#    "unified": "…", "bytesOld": 123, "bytesNew": 140}, …]}
```

Extract one file from a generation's source archive (`?path=` is required, archive-relative,
no `..` traversal). The body is the file content; its hash comes back in a header and large
files (> 4 MiB) return `QUOTA`:

```bash
curl -fsS -D - -o /tmp/<name> -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$BASE_URL/apps/<app-id>/generations/<gen>/files?path=<archive-relative/path>"
# headers include: content-type, cache-control: no-store, x-smush-content-sha256
```

List what a generation contains before extracting: the diff response's `changes[].path`
values are archive-relative paths, and `bytesOld`/`bytesNew` show the file size on each side.


## Vault key rotation and backup key retirement

`internal/vault` implements `Vault.Rotate` (creating `<dataDir>/keys/master.v<N>.key`,
re-encrypting `secrets` rows, and updating `<dataDir>/keys/VERSION`) while retaining historical key
files on disk. There is currently **no** HTTP rotation route and **no** key-removal or retirement
API in `internal/vault` or `internal/cli`; removing an old key file is a manual operator action.

Never delete an old key file (`master.key` for version 1, `master.v<N>.key` for version N) while
any stored backup still references `"master"` or `"master.v<N>"` — doing so makes those backups
unreadable (`UNAVAILABLE` on restore). Follow this sequence instead:

1. **Back up the keyring offline** before modifying `<dataDir>/keys/` (keep historical key files
   in your offline key backup in case an external/archived snapshot still relies on them).
2. **Verify the active key version** in `<dataDir>/keys/VERSION` (for example `2`, corresponding
   to `<dataDir>/keys/master.v2.key` with mode `0600`).
3. **Re-encrypt stored backups onto the active version.** The route is a dry run unless the body
   says otherwise, so previewing and confirming are the same call. `POST /admin/backups/rekey`
   takes an admin-scope body of at most 4 KiB:
   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" -d '{}' "$BASE_URL/admin/backups/rekey"
   # 200 -> {"dryRun":true,"activeKeyId":"master.v2","checked":<all backups>,
   #        "rekeyed":0,"wouldRekey":N,"skipped":<checked-N>}
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" -d '{"confirm":true}' "$BASE_URL/admin/backups/rekey"
   # 200 -> {"activeKeyId":"master.v2","checked":<n>,"rekeyed":<n>,"skipped":<n>}
   ```
   The pass walks every stored snapshot (data and config, all apps) and migrates the encrypted ones
   whose manifest `keyId` is not the active one; plaintext and already-current backups are counted as
   `skipped`. A legacy snapshot whose manifest omits `keyId` is opened: if its envelope already carries
   the active key the pass repairs the manifest metadata without rewriting the object. Each successful
   migration is audited as `backup.rekey` with the old/new key ids and object hashes.

   **Retry semantics.** Each backup is committed on its own, so a confirmed pass is incremental and
   resumable: rerun the same `confirm` call after any failure or crash and already-migrated backups
   are counted as `skipped` rather than rewritten. A pass that stops part-way answers with the
   underlying failure code plus `error.details` carrying `checked`, `rekeyed`, `skipped`,
   `activeKeyId`, `resumable` and `failedBackupId` (the backup where the pass stopped), and writes
   the same progress to the audit trail as `backup.rekey-run` (outcome `error`, with the count under
   `reencrypted`) and `backup.rekey-failed` (targeted at the failed backup). Nothing in the response
   or the audit trail exposes key material. Fix or prune the named backup, then rerun until
   `dependentBackups` for the old key reaches zero in step 4.
4. **Verify zero dependent backups remain** for the key id you intend to retire:
   ```bash
   curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" "$BASE_URL/admin/backups/keys"
   # 200 -> {"items":[{"keyId":"master","active":false,"dependentBackups":0},
   #                 {"keyId":"master.v2","active":true,"dependentBackups":3}]}
   ```
   The inventory covers the active key and every historical version up to it, so an unused key shows
   `0` rather than disappearing. This check reads legacy envelope headers when a snapshot manifest
   omits `keyId`. Proceed only when the key's `dependentBackups` count is zero and no unmigrated
   secrets still depend on the key.
5. **Retire the old key file** from `<dataDir>/keys/` (`rm <dataDir>/keys/master.key` or
   `master.v<N>.key`), then verify representative backups with a dry-run restore:
   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
     -H "Content-Type: application/json" -d '{"dryRun":true}' \
     "$BASE_URL/backups/<backup-id>/restore"
   ```

## Configuration restore and skipped grants

A `config` backup (`POST /apps/<app-id>/backups` with `{"kind":"config"}`) exports app metadata,
generation metadata, grants, app configs and deployments — never key material, tokens, sessions,
audit events or device records. Restoring one re-inserts those rows by their original ids with
`INSERT ... ON CONFLICT(id) DO NOTHING`: a restore never overwrites a live row and never un-revokes
anything, so revocations made after the export stay in place (`GET /backups/<id>/config` reads the
export itself for inspection).

Restore it with `POST /backups/<id>/restore-config` (admin scope, 4 KiB body; only `config` backups
are accepted — a `data` backup returns `INVALID_ARGUMENT`). `{"dryRun":true}` is the plan; the apply
requires `{"confirm":true}` and refuses without it:

```bash
curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"dryRun":true}' "$BASE_URL/backups/<config-backup-id>/restore-config"
# 200 -> {"snapshotId":"…","appId":"…","wouldWrite":N,
#         "conflicts":[{"table":"grants","id":"…","reason":"grant was revoked on this server; re-grant required"}, …]}
curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"confirm":true}' "$BASE_URL/backups/<config-backup-id>/restore-config"
# 200 -> same shape; this response is the receipt, and carries "preRestoreBackup":"<new config backup id>"
```

The apply takes a configuration backup of the current state first (so the restore itself can be rolled
back), inserts in one transaction, and audits `backup.restore-config` with the pre-restore backup id,
`inserted` and `skipped` counts. `preRestoreBackup` is empty when the app row itself is absent — then
there is no current configuration left to back up and the audit event carries
`preRestoreBackupSkipped: "app row absent"`.

**Age limit.** A config backup older than the maximum restore age is refused with `CONFLICT` naming
the limit: the older the export, the wider the window for resurrecting state that has since been
revoked, lapsed, or deliberately rolled forward. The limit is the server setting
`snapshots.max_config_backup_age` (ADR-0024), 720 hours — 30 days — when unset. Set it in
`<config>/server.toml` (`$SMUSH_HOME/config/server.toml` by default) as a Go duration string and
restart the server; it is read once at startup, never per request:

```toml
# <config>/server.toml — optional, 720h (30 days) when the table or key is absent
[snapshots]
max_config_backup_age = "168h"   # one week; must be >= 1h and <= 8760h (one year)
```

`smush serve` rejects a malformed value or one outside `1h`–`8760h` at startup with an error naming
`snapshots.max_config_backup_age`, so the guard can be tightened or relaxed within a year but never
switched off; the range is enforced in `config.Validate` (`internal/config/config.go`) and the parsed
value is what the snapshots service is built with (`internal/api/server.go`), so the refusal a client
sees always quotes the configured bound. Pass `{"allowOld":true}` alongside `dryRun` or `confirm` to
override the limit for one restore after reviewing the plan.

**Skipped grants.** Read `conflicts[]` in the plan and the receipt; every entry is a row the restore
did not insert. For grants the reasons are:

- `grant was revoked on this server; re-grant required` — a permanent revocation tombstone exists
  (`grant_revocations`, migration `007`), so the capability stays revoked.
- `revocation evidence unavailable; re-grant required` — fail closed: this server cannot prove the
  grant was *not* revoked, because revocation tracking postdates the backup (`schema_migrations` or
  its `007_grant_revocations` row is missing/unreadable, or the backup was created before that
  migration was applied) or the evidence could not be read. Treat as revoked and re-grant.
- `expiry unknown; re-grant required` — a v1 export recorded no expiry, so the original time limit
  cannot be established and the grant is not restored (RR5-002).
- `already exists` — a live row with that id (granted or revoked) is left exactly as it is.
- `expired` — the grant's own expiry is not in the future any more.
- `device <id> is not present on this server` — the grant, app config or deployment refers to a
  device this server has never seen.

Non-grant rows skip with `already exists`, `generation <N> already exists for this app`,
`deployment sequence <N> for this device is already used`, or the same missing-device reason. The
revocation check is re-run inside the applying transaction, so a revoke that lands between plan and
apply still wins and shows up in the receipt.

**After a configuration restore**, re-grant every permission the operator still intends to allow
before letting devices sync, and treat any `re-grant required` reason as a capability that no longer
exists on this server.

## Pairing and replay-cache retention

Enrollment rows are purged **24 h after their expiry** (`pairing.EnrollmentRetention`, RR8-002). A row
is functionally dead at expiry — pending enrollments live for `pairing.EnrollmentTTL` (5 min) and
`approved`/`denied`/`redeemed`/`expired` are terminal — so the retention window exists only to keep
recent pairing history readable via `GET /admin/enrollments` (scope `devices`) and to bound how long
the device-code and phrase hashes sit in the database after they stopped being usable.

Two things run the sweep; neither needs an operator action:

- the server's purge ticker, which fires every 5 minutes and purges DPoP replay rows first and
  enrollments second (`internal/api/server.go`; a failed sweep is logged at `warn` and retried on the
  next tick);
- a lazy best-effort sweep on the enrollment-creation path (`internal/pairing/retention.go`), throttled
  to once per hour per process, which never fails an enrollment.

The sweep deletes rows whose expiry is more than 24 h in the past; a still-`pending` row is additionally
required to be past its own window, so a live pairing attempt is never removed.

The same ticker deletes `dpop_jti` rows past their 5-minute TTL (DPoP replay protection). The replay
store is capped at 100 000 rows (`devices.jtiStoreCap`, not configurable), and the cap counts everything
still in the table — expired rows included — until the ticker reclaims them. At the cap, admission fails
closed with a retryable `UNAVAILABLE` rather than evicting a still-valid entry, so sustained
`UNAVAILABLE` from DPoP-proofed calls means the purge is not keeping up: check the ticker's log lines
and `count(*) from dpop_jti`.

## Device debug sessions

`smush debug start|list|command|stop` is the supported verb (flags and kinds are listed in
`docs/cli.md`); this section records the limits the verbs enforce and what they cost. Routes are
`/debug/sessions*` under admin authentication with the `dev` scope (`internal/debugsess`), so the token
must be an admin token that also carries `dev`.

- A session is app- and device-scoped, starts `active`, and dies at its own expiry. `--ttl` accepts whole
  seconds up to 1 hour (default 15 min; the server's default when the field is omitted is 900 s).
  `smush debug list` prints id, app, device, expiry and state for every session the token's app scope
  can see (newest first), including sessions that have already run out — expiry is enforced wherever a
  session is used (`status='active' AND expires_at > now`), not by a reaper, so a lapsed session still
  shows `active` until something closes it. The underlying `GET /debug/sessions` accepts `?app=<id>`.
- `smush debug command SESSION KIND` validates the kind locally against the server allowlist
  (`snapshot|tap|input|scroll|wait|screenshot|inspect|logs`), queues the command, then polls the
  device result for up to `--wait` (default 30 s, max 10 min) and returns `TIMEOUT` if the device
  never answers — the device may still execute it, so stop the session when that happens.
- For `screenshot`, `--output FILE.png` validates the PNG before touching the filesystem and writes
  it mode `0600`; text mode then prints path, bytes and dimensions instead of the base64 blob.
- Close sessions explicitly with `smush debug stop SESSION` (the row goes to `revoked`). One you leave
  alone keeps its `active` label but stops accepting commands and results the moment it expires, and a
  device long-poll then receives nothing more for it.
