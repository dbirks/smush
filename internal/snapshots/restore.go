package snapshots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Conflict is one key whose live value differs from the snapshot value.
type Conflict struct {
	Key      string          `json:"key"`
	Current  json.RawMessage `json:"current,omitempty"`
	Snapshot json.RawMessage `json:"snapshot,omitempty"`
	Reason   string          `json:"reason"`
}

// RestorePlan is the dry-run result and, with PreRestoreBackup set, the receipt of an applied
// restore.
type RestorePlan struct {
	SnapshotID string     `json:"snapshotId"`
	AppID      string     `json:"appId"`
	Keys       []string   `json:"keys,omitempty"`
	Conflicts  []Conflict `json:"conflicts"`
	// WouldWrite counts selected keys a restore creates or replaces.
	WouldWrite int `json:"wouldWrite"`
	// WouldDelete counts selected keys that exist live but not in the snapshot.
	WouldDelete int `json:"wouldDelete"`
	// PreRestoreBackup is the snapshot id of the state saved before applying (empty on a dry run).
	PreRestoreBackup string `json:"preRestoreBackup,omitempty"`
}

// PlanRestore is the dry run (G-03, AC-09): compare a snapshot with the live namespace and report
// what restoring the selected keys would write and delete, plus every conflicting key. Nothing is
// modified. keys selects exact keys; an entry ending in "*" selects a prefix; an empty list selects
// everything.
func (s *Service) PlanRestore(ctx context.Context, snapshotID string, keys []string) (*RestorePlan, error) {
	snap, err := s.Get(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	sel, err := newSelector(keys)
	if err != nil {
		return nil, err
	}
	var plan *RestorePlan
	err = s.withBackup(ctx, snap, sel, func(backup, live *appdata.DB) error {
		plan, err = s.computePlan(ctx, snap, sel, keys, backup, live)
		return err
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// Restore applies the selected keys of a data snapshot. It refuses to run without confirm=true and,
// before touching anything, creates a pre-restore snapshot of the live state (G-03, AC-09) so the
// restore itself can be undone. Application happens in one transaction of the app's own database,
// guarded by the live kv revision observed while the plan was derived: a write that lands
// anywhere between planning, the pre-restore backup and the apply aborts the restore with a
// conflict instead of replacing that write (M4-006, RR5-003).
//
// Restore never touches the audit log, key material, tokens, revocation state or jobs.
func (s *Service) Restore(ctx context.Context, snapshotID string, keys []string, confirm bool, by string) (*RestorePlan, error) {
	if !confirm {
		return nil, errInvalid("snapshots: restore requires confirm=true; run the dry run first")
	}
	if strings.TrimSpace(by) == "" {
		return nil, errInvalid("snapshots: created_by is required")
	}
	snap, err := s.Get(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	sel, err := newSelector(keys)
	if err != nil {
		return nil, err
	}

	var (
		plan    *RestorePlan
		puts    []appdata.Entry
		deletes []string
	)
	err = s.withBackup(ctx, snap, sel, func(backup, live *appdata.DB) error {
		// RR5-003: observe the live revision BEFORE the plan is derived. The apply guard below
		// compares against THIS revision, so a write that lands between planning and apply —
		// including before the pre-restore backup is taken — aborts the restore instead of being
		// silently clobbered by an obsolete plan.
		planRev, rerr := live.Revision(ctx)
		if rerr != nil {
			return rerr
		}
		var perr error
		plan, perr = s.computePlan(ctx, snap, sel, keys, backup, live)
		if perr != nil {
			return perr
		}
		bk, perr := selectedEntries(ctx, backup, sel)
		if perr != nil {
			return perr
		}
		cur, perr := selectedEntries(ctx, live, sel)
		if perr != nil {
			return perr
		}
		for key, want := range bk {
			if have, ok := cur[key]; ok && bytes.Equal(have.Value, want.Value) {
				continue
			}
			puts = append(puts, want)
		}
		for key := range cur {
			if _, ok := bk[key]; !ok {
				deletes = append(deletes, key)
			}
		}
		slices.SortFunc(puts, func(a, b appdata.Entry) int { return strings.Compare(a.Key, b.Key) })
		slices.Sort(deletes)

		// Test hook: lets a test interleave a concurrent write in the exact window between
		// planning and the pre-restore backup (RR5-003).
		if restoreBeforeBackupHook != nil {
			if herr := restoreBeforeBackupHook(ctx, live); herr != nil {
				return herr
			}
		}

		// The pre-restore snapshot is taken BEFORE any write. It is encrypted whenever a key source
		// is configured (G-03: exports containing app data are encrypted by default), and its kv
		// revision guards the apply below so a concurrent write cannot be lost (M4-006).
		pre, cerr := s.CreateData(ctx, snap.AppID, by, s.keys != nil)
		if cerr != nil {
			return cerr
		}
		plan.PreRestoreBackup = pre.ID
		if strAny(pre.Manifest["kvRevision"]) == "" {
			return errInternal("snapshots: pre-restore backup %s has no kv revision recorded", redactID(pre.ID))
		}
		if len(puts) == 0 && len(deletes) == 0 {
			// Nothing was planned: an empty apply returns success without inspecting the guard,
			// which would report a clean restore over data that changed after the plan (RR5-003).
			// Re-check the revision against the one observed at planning.
			got, gerr := live.Revision(ctx)
			if gerr != nil {
				return gerr
			}
			if got != planRev {
				s.auditEvent(ctx, "backup.restore", snap.ID, audit.Error, map[string]any{
					"appId": snap.AppID, "preRestoreBackup": pre.ID,
					"failure": "app data changed between planning and the pre-restore backup",
				})
				return httpx.Errorf(httpx.CodeConflict,
					"snapshots: the app data changed after the restore plan was computed; the restore was not applied and no data was lost, re-run the restore")
			}
		}
		// Guard against planRev, not the backup's revision: the backup is taken after the plan,
		// so its revision would miss writes that landed in the planning window (RR5-003).
		written, deleted, aerr := live.ApplyIfRevision(ctx, puts, deletes, planRev)
		if aerr != nil {
			// The pre-restore backup is kept either way: it is a valid recovery point even when the
			// restore is aborted, and the failure is audited with its id.
			s.auditEvent(ctx, "backup.restore", snap.ID, audit.Error, map[string]any{
				"appId": snap.AppID, "preRestoreBackup": pre.ID, "failure": aerr.Error(),
			})
			return aerr
		}
		s.auditEvent(ctx, "backup.restore", snap.ID, audit.OK, map[string]any{
			"appId":            snap.AppID,
			"preRestoreBackup": pre.ID,
			"written":          written,
			"deleted":          deleted,
			"conflicts":        len(plan.Conflicts),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.sweepScratch()
	return plan, nil
}

// restoreBeforeBackupHook, when non-nil, runs after the plan is derived and before the
// pre-restore backup is taken. Tests use it to interleave a concurrent write deterministically
// (RR5-003); production code never sets it.
var restoreBeforeBackupHook func(ctx context.Context, live *appdata.DB) error

// withBackup materialises a data snapshot's payload and hands the caller the backup and live handles.
func (s *Service) withBackup(ctx context.Context, snap *Snapshot, sel *selector,
	fn func(backup, live *appdata.DB) error) error {
	if snap.Kind != KindData {
		return errInvalid("snapshots: backup %s has kind %q; only %q backups can be restored",
			redactID(snap.ID), snap.Kind, KindData)
	}
	if sel == nil {
		return errInternal("snapshots: no key selection")
	}
	dir, path, err := s.payloadFile(ctx, snap)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	backup, err := appdata.OpenFile(ctx, path)
	if err != nil {
		return err
	}
	defer backup.Close()
	live, err := s.apps.Open(snap.AppID)
	if err != nil {
		return err
	}
	return fn(backup, live)
}

// computePlan diffs the selected keys of backup against live.
func (s *Service) computePlan(ctx context.Context, snap *Snapshot, sel *selector, keys []string,
	backup, live *appdata.DB) (*RestorePlan, error) {
	bk, err := selectedEntries(ctx, backup, sel)
	if err != nil {
		return nil, err
	}
	cur, err := selectedEntries(ctx, live, sel)
	if err != nil {
		return nil, err
	}
	plan := &RestorePlan{SnapshotID: snap.ID, AppID: snap.AppID, Keys: keys, Conflicts: []Conflict{}}
	for key, want := range bk {
		have, ok := cur[key]
		if !ok {
			plan.WouldWrite++
			continue
		}
		if !bytes.Equal(have.Value, want.Value) {
			plan.WouldWrite++
			plan.Conflicts = append(plan.Conflicts, Conflict{
				Key: key, Current: have.Value, Snapshot: want.Value, Reason: "value differs",
			})
		}
	}
	for key := range cur {
		if _, ok := bk[key]; !ok {
			plan.WouldDelete++
		}
	}
	slices.SortFunc(plan.Conflicts, func(a, b Conflict) int { return strings.Compare(a.Key, b.Key) })
	return plan, nil
}

// selectedEntries returns the entries of db that sel covers.
func selectedEntries(ctx context.Context, db *appdata.DB, sel *selector) (map[string]appdata.Entry, error) {
	all, err := db.All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]appdata.Entry, len(all))
	for _, e := range all {
		if sel.match(e.Key) {
			out[e.Key] = e
		}
	}
	return out, nil
}

// Prune applies the retention policy (G-03): the last Keep() data snapshots per app survive, plus
// everything pinned. With dryRun nothing is removed and the ids that would go are returned.
func (s *Service) Prune(ctx context.Context, appID string, dryRun bool) ([]string, error) {
	id, err := s.checkApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, object_hash, pinned FROM snapshots
		  WHERE app_id = ? AND kind = 'data' ORDER BY created_at DESC, id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("snapshots: prune query: %w", err)
	}
	type victim struct {
		id   string
		hash string
	}
	var (
		victims []victim
		kept    int
		scanErr error
	)
	for rows.Next() {
		var (
			v      victim
			pinned int
		)
		if err := rows.Scan(&v.id, &v.hash, &pinned); err != nil {
			scanErr = fmt.Errorf("snapshots: prune scan: %w", err)
			break
		}
		if pinned != 0 || kept < s.keep {
			kept++
			continue
		}
		victims = append(victims, v)
	}
	if scanErr == nil {
		scanErr = rows.Err()
	}
	rows.Close()
	if scanErr != nil {
		return nil, scanErr
	}

	out := make([]string, 0, len(victims))
	for _, v := range victims {
		if dryRun {
			out = append(out, v.id)
			continue
		}
		err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id = ? AND pinned = 0`, v.id)
			if err != nil {
				return fmt.Errorf("snapshots: prune delete: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("snapshots: prune rows affected: %w", err)
			}
			if n == 0 {
				return nil // pinned or removed concurrently: leave the object referenced
			}
			return s.objs.Unref(ctx, tx, v.hash)
		})
		if err != nil {
			return out, err
		}
		out = append(out, v.id)
	}
	if len(out) > 0 {
		s.auditEvent(ctx, "backup.prune", id, audit.OK, map[string]any{
			"appId": id, "removed": len(out), "dryRun": dryRun, "keep": s.keep,
		})
	}
	return out, nil
}

// selector decides which kv keys a plan or restore covers.
type selector struct {
	exact    map[string]bool
	prefixes []string
	all      bool
}

func newSelector(keys []string) (*selector, error) {
	sel := &selector{exact: map[string]bool{}}
	for _, raw := range keys {
		k := strings.TrimSpace(raw)
		if k == "" {
			return nil, errInvalid("snapshots: selected key %q is empty", redactID(raw))
		}
		if len([]rune(k)) > appdata.MaxKeyChars+1 {
			return nil, errInvalid("snapshots: selected key %s is too long", redactID(k))
		}
		if strings.ContainsFunc(k, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, errInvalid("snapshots: selected key contains control characters")
		}
		if k == "*" {
			sel.all = true
			continue
		}
		if strings.HasSuffix(k, "*") {
			sel.prefixes = append(sel.prefixes, strings.TrimSuffix(k, "*"))
			continue
		}
		if strings.ContainsAny(k, "?[") {
			return nil, errInvalid("snapshots: unsupported wildcard in selected key %s (use a trailing * for prefixes)", redactID(k))
		}
		sel.exact[k] = true
	}
	return sel, nil
}

func (s *selector) match(key string) bool {
	if s.all || (len(s.exact) == 0 && len(s.prefixes) == 0) {
		return true
	}
	if s.exact[key] {
		return true
	}
	for _, p := range s.prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}
