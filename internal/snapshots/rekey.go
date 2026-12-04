package snapshots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/store"
)

// RekeyResult summarizes one run of Service.RekeyBackups. FailedBackupID is set when the pass
// stopped part-way, so the caller can report how far the resumable run got (RR9-005). It carries
// an id only — never key material.
type RekeyResult struct {
	ActiveKeyID    string `json:"activeKeyId"`
	Checked        int    `json:"checked"`
	Rekeyed        int    `json:"rekeyed"`
	Skipped        int    `json:"skipped"`
	FailedBackupID string `json:"failedBackupId,omitempty"`
}

// DependentBackups counts stored backups (data or config) whose encrypted envelope still relies on
// keyID. When a snapshot's manifest omits keyId, its stored envelope header is inspected directly.
func (s *Service) DependentBackups(ctx context.Context, keyID string) (int, error) {
	want := strings.TrimSpace(keyID)
	if want == "" {
		return 0, errInvalid("snapshots: key id is required")
	}
	snaps, err := s.listAllSnapshots(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, snap := range snaps {
		if !snap.Encrypted() {
			continue
		}
		kid := snap.KeyID()
		if kid == "" {
			raw, rerr := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
			if rerr != nil {
				return 0, rerr
			}
			h, _, perr := parseHeader(raw)
			if perr != nil {
				return 0, perr
			}
			kid = h.keyID
		}
		if kid == want {
			count++
		}
	}
	return count, nil
}

// CheckKeyRetirement verifies no stored backup still requires keyID before retiring that key file.
// When any backup depends on keyID it fails with CONFLICT (409) naming the dependent count: the
// request itself is fine, but the server's current state (backups still sealed under that key
// version) blocks it, so the caller must re-encrypt backups and try again.
//
// The code must come from the httpx vocabulary that httpx.Status maps. This used to return the
// string "FAILED_PRECONDITION", which is not one of them, so it fell through Status's default and
// the client got a 500 shaped like a server bug for what is a retry-after-you-rekey conflict.
func (s *Service) CheckKeyRetirement(ctx context.Context, keyID string) error {
	count, err := s.DependentBackups(ctx, keyID)
	if err != nil {
		return err
	}
	if count > 0 {
		p := httpx.Errorf(httpx.CodeConflict,
			"snapshots: cannot retire vault key %q: %d stored backup(s) still reference it; re-encrypt backups first",
			redactID(keyID), count)
		p.Details = map[string]any{"keyId": keyID, "dependentBackups": count}
		return p
	}
	return nil
}

// RekeyBackups re-wraps every stored encrypted backup (data or config) whose key version is not the
// active key version under the active key. Each backup is updated atomically — write new object
// file, fsync, rename into the object store, then update snapshot metadata and object references in
// one database transaction — making the pass idempotent and safely resumable after a crash.
func (s *Service) RekeyBackups(ctx context.Context) (*RekeyResult, error) {
	return s.rekeyBackupsWithHook(ctx, nil)
}

func (s *Service) rekeyBackupsWithHook(ctx context.Context, beforeCommit func(ctx context.Context, snapID, oldHash, newHash string) error) (*RekeyResult, error) {
	if s.keys == nil {
		return nil, errUnavailable("snapshots: no key source is configured")
	}
	activeID, activeKey, err := s.keys.CurrentKey(ctx)
	if err != nil {
		return nil, err
	}
	zero(activeKey)
	if activeID == "" || len(activeID) > keyIDMax {
		return nil, errInternal("snapshots: key source returned an unusable active key id")
	}

	res := &RekeyResult{ActiveKeyID: activeID}
	snaps, err := s.listAllSnapshots(ctx)
	if err != nil {
		return res, err
	}
	for _, snap := range snaps {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.Checked++
		if !snap.Encrypted() || snap.KeyID() == activeID {
			res.Skipped++
			continue
		}
		rekeyed, err := s.rekeyOne(ctx, snap, activeID, beforeCommit)
		if err != nil {
			res.FailedBackupID = snap.ID
			return res, err
		}
		if rekeyed {
			res.Rekeyed++
		} else {
			res.Skipped++
		}
	}
	return res, nil
}

func (s *Service) rekeyOne(ctx context.Context, snap *Snapshot, activeID string, beforeCommit func(ctx context.Context, snapID, oldHash, newHash string) error) (bool, error) {
	raw, err := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
	if err != nil {
		// A snapshot pruned concurrently between listing and reading is no longer present to rekey.
		var p *httpx.Problem
		if errors.As(err, &p) && p.Code == httpx.CodeNotFound {
			if _, gerr := s.Get(ctx, snap.ID); gerr != nil {
				if errors.As(gerr, &p) && p.Code == httpx.CodeNotFound {
					return false, nil
				}
			}
		}
		return false, err
	}
	plain, oldKeyID, ident, err := openEnvelope(ctx, s.keys, raw, s.maxObject)
	if err != nil {
		return false, err
	}
	defer zero(plain)

	if err := s.verifyRekeyIdentity(ctx, snap, ident); err != nil {
		return false, err
	}
	if want := strAny(snap.Manifest["plainHash"]); want != "" {
		if got := objects.Hash(plain); got != want {
			return false, errIncompatible("snapshots: backup payload hashes %s, manifest says %s", got, want)
		}
	}

	// If the envelope already carries the active key id (only manifest keyId was missing), repair
	// the manifest metadata without rewriting the object.
	if oldKeyID == activeID {
		committed, err := s.commitRekeyMetadata(ctx, snap.ID, snap.ObjectHash, snap.ObjectHash, activeID, len(raw))
		if err != nil {
			return false, err
		}
		if committed {
			s.auditEvent(ctx, "backup.rekey", snap.ID, audit.OK, map[string]any{
				"appId": snap.AppID, "oldKeyId": oldKeyID, "newKeyId": activeID,
				"oldObjectHash": snap.ObjectHash, "newObjectHash": snap.ObjectHash,
			})
		}
		return committed, nil
	}

	newBlob, err := seal(ctx, s.keys, plain, ident)
	if err != nil {
		return false, err
	}
	nh, _, err := parseHeader(newBlob)
	if err != nil {
		return false, err
	}
	newKeyID := nh.keyID

	media := s.objectMediaType(ctx, snap)
	newHash, err := s.objs.PutBytes(ctx, newBlob, media)
	if err != nil {
		return false, err
	}

	if beforeCommit != nil {
		if err := beforeCommit(ctx, snap.ID, snap.ObjectHash, newHash); err != nil {
			return false, err
		}
	}

	committed, err := s.commitRekeyMetadata(ctx, snap.ID, snap.ObjectHash, newHash, newKeyID, len(newBlob))
	if err != nil {
		return false, err
	}
	if committed {
		s.auditEvent(ctx, "backup.rekey", snap.ID, audit.OK, map[string]any{
			"appId": snap.AppID, "oldKeyId": oldKeyID, "newKeyId": newKeyID,
			"oldObjectHash": snap.ObjectHash, "newObjectHash": newHash,
		})
	}
	return committed, nil
}

func (s *Service) commitRekeyMetadata(ctx context.Context, snapID, expectedOldHash, newHash, newKeyID string, storedSize int) (bool, error) {
	var committed bool
	err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, snapshotSelect+` WHERE id = ?`, snapID)
		cur, err := scanSnapshot(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !cur.Encrypted() || cur.KeyID() == newKeyID || cur.ObjectHash != expectedOldHash {
			return nil
		}
		cur.Manifest["keyId"] = newKeyID
		cur.Manifest["objectHash"] = newHash
		cur.Manifest["storedSize"] = storedSize
		manifestBytes, err := json.Marshal(cur.Manifest)
		if err != nil {
			return errInternal("snapshots: manifest is not serialisable: %v", err)
		}
		if newHash != cur.ObjectHash {
			if err := s.objs.Ref(ctx, tx, newHash); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE snapshots SET object_hash = ?, manifest_json = ? WHERE id = ?`,
			newHash, string(manifestBytes), snapID); err != nil {
			return fmt.Errorf("snapshots: rekey update row: %w", err)
		}
		if newHash != cur.ObjectHash {
			if err := s.objs.Unref(ctx, tx, cur.ObjectHash); err != nil {
				return err
			}
		}
		committed = true
		return nil
	})
	return committed, err
}

func (s *Service) verifyRekeyIdentity(ctx context.Context, snap *Snapshot, ident envIdentity) error {
	if snap.AppID != "" {
		return s.checkIdentity(ctx, snap, ident)
	}
	srv, err := s.instanceID(ctx)
	if err != nil {
		return err
	}
	switch {
	case ident.ServerID != srv:
		return errIncompatible("snapshots: backup %s was created on server %s, not this server (%s)",
			redactID(snap.ID), redactID(ident.ServerID), redactID(srv))
	case ident.BackupID != snap.ID:
		return errIncompatible("snapshots: backup %s carries the identity of backup %s",
			redactID(snap.ID), redactID(ident.BackupID))
	case ident.Kind != snap.Kind:
		return errIncompatible("snapshots: backup %s payload has kind %q, its row has kind %q",
			redactID(snap.ID), ident.Kind, snap.Kind)
	}
	if wantApp := strAny(snap.Manifest["appUuid"]); wantApp != "" && ident.AppID != wantApp {
		return errIncompatible("snapshots: backup %s belongs to app %s, manifest names %s",
			redactID(snap.ID), redactID(ident.AppID), redactID(wantApp))
	}
	if wantFmt := strAny(snap.Manifest["format"]); wantFmt != "" && ident.Format != wantFmt {
		return errIncompatible("snapshots: backup %s payload has format %q, its row has format %q",
			redactID(snap.ID), ident.Format, wantFmt)
	}
	return nil
}

func (s *Service) objectMediaType(ctx context.Context, snap *Snapshot) string {
	var media string
	if err := s.db.QueryRowContext(ctx, `SELECT media_type FROM objects WHERE hash = ?`, snap.ObjectHash).Scan(&media); err == nil && media != "" {
		return media
	}
	if snap.Kind == KindData {
		return "application/vnd.smush.sqlite+encrypted"
	}
	return "application/octet-stream"
}

func (s *Service) listAllSnapshots(ctx context.Context) ([]*Snapshot, error) {
	rows, err := s.db.QueryContext(ctx, snapshotSelect+` ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("snapshots: list for rekey: %w", err)
	}
	defer rows.Close()
	var out []*Snapshot
	for rows.Next() {
		snap, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, snap)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("snapshots: list for rekey rows: %w", err)
	}
	return out, nil
}

// currentKeyID returns the active backup key id and zeroes the returned key
// material. It refuses when no key source is configured.
func (s *Service) currentKeyID(ctx context.Context) (string, error) {
	if s.keys == nil {
		return "", errUnavailable("snapshots: no key source is configured")
	}
	id, key, err := s.keys.CurrentKey(ctx)
	if err != nil {
		return "", err
	}
	zero(key)
	return id, nil
}

// backupKeyCounts inventories the active and referenced key versions in one
// snapshot pass. Missing legacy manifest key IDs are read from the envelope
// before counting, so every inventoried key carries its dependent count and
// unused key versions up to the active one are reported with 0.
func (s *Service) backupKeyCounts(ctx context.Context) (string, map[string]int, error) {
	active, err := s.currentKeyID(ctx)
	if err != nil {
		return "", nil, err
	}
	ids := map[string]int{active: 0}
	if version, err := versionForKeyID(active); err == nil {
		for i := 1; i <= version; i++ {
			ids[keyIDForVersion(i)] = 0
		}
	}
	snaps, err := s.listAllSnapshots(ctx)
	if err != nil {
		return "", nil, err
	}
	for _, snap := range snaps {
		if !snap.Encrypted() {
			continue
		}
		id := snap.KeyID()
		if id == "" {
			raw, err := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
			if err != nil {
				return "", nil, err
			}
			h, _, err := parseHeader(raw)
			if err != nil {
				return "", nil, err
			}
			id = h.keyID
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errInvalid("snapshots: key id is required")
		}
		ids[id]++
	}
	return active, ids, nil
}
