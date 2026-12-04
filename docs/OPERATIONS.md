# Smush operations notes

Operator-facing workflows that the CLI does not (yet) expose as verbs. All commands below
are issue-able with the admin token written by `smush login` (`$SMUSH_HOME/config/admin-token`);
the API base is the server root, e.g. `https://<HOST>:8443`.

```bash
ADMIN_TOKEN=$(cat "$SMUSH_HOME/config/admin-token")
export BASE_URL="https://<HOST>:8443/api/v1"
```

## Generation diff and extract

Two admin routes (scope `dev`) expose the source archive of a deployed generation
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
3. **Re-encrypt stored backups onto the active version.** Preview the counts, then confirm:
   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" -d '{}' "$BASE_URL/admin/backups/rekey"
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" -d '{"confirm":true}' "$BASE_URL/admin/backups/rekey"
   ```
   **Retry semantics.** Each backup is committed on its own, so a confirmed pass is incremental and
   resumable: rerun the same `confirm` call after any failure or crash and already-migrated backups
   are counted as `skipped` rather than rewritten. A pass that stops part-way answers with the
   underlying failure code plus `error.details` carrying `checked`, `rekeyed`, `skipped`,
   `activeKeyId`, `resumable` and `failedBackupId` (the backup where the pass stopped), and writes
   the same progress to the audit trail as `backup.rekey-run` (outcome `error`, with the count under
   `reencrypted`) and `backup.rekey-failed` (targeted at the failed backup). Nothing in the response
   or the audit trail exposes key material. Fix or prune the named backup, then rerun until
   `dependentBackups` for the old key reaches zero in step 4.
4. **Verify zero dependent backups remain** for the key id you intend to retire using
   `curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" "$BASE_URL/admin/backups/keys"`.
   This check reads legacy envelope headers when necessary. Proceed only when the key's
   `dependentBackups` count is zero and no unmigrated secrets still depend on the key.
5. **Retire the old key file** from `<dataDir>/keys/` (`rm <dataDir>/keys/master.key` or
   `master.v<N>.key`), then verify representative backups with a dry-run restore:
   ```bash
   curl -fsS -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
     -H "Content-Type: application/json" -d '{"dryRun":true}' \
     "$BASE_URL/backups/<backup-id>/restore"
   ```

### After a configuration restore

Review the restore plan and receipt for skipped grant reasons, and re-grant any permissions that are still needed before allowing devices to sync. Config backups older than the configured maximum age (30 days by default) require the explicit `allowOld` restore option.
