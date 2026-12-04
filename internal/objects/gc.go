package objects

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// TmpStaleAfter is how long a file may sit in tmp/ before GC treats it as a crashed Put.
const TmpStaleAfter = time.Hour

// GCReport summarizes one collection pass.
type GCReport struct {
	// Deleted holds object hashes whose rows (and files) were, or would have been, removed.
	Deleted []string
	// Orphans holds store-relative paths in sha256/ or tmp/ with no live row.
	Orphans []string
	// Kept counts live rows that survived the pass.
	Kept   int
	DryRun bool
}

// staleRow is one candidate row as the GC pass read it. deleteObject re-checks every
// field before unlinking anything.
type staleRow struct {
	hash    string
	age     time.Time      // newest of created_at/last_ref_at, used for the grace window
	created string         // created_at as read by the pass
	lastRef sql.NullString // last_ref_at as read by the pass
}

// GC removes unreferenced objects after grace, sweeps files that have no row (a
// crash between write and insert) and drops tmp/ leftovers older than TmpStaleAfter.
// Hashes in protect are never deleted, whatever their refcount or age: callers pass
// recovery releases and objects referenced by pending jobs there (spec §6).
// With dryRun nothing is removed and the report describes what would happen.
func (s *Store) GC(ctx context.Context, grace time.Duration, protect map[string]bool, dryRun bool) (GCReport, error) {
	if grace < 0 {
		return GCReport{}, httpx.Errorf(httpx.CodeInvalidArgument, "objects: gc grace must not be negative")
	}
	rep := GCReport{DryRun: dryRun}
	now := s.now().UTC()

	rows, err := s.db.QueryContext(ctx, `SELECT hash, refcount, created_at, last_ref_at FROM objects`)
	if err != nil {
		return rep, fmt.Errorf("objects: gc query: %w", err)
	}
	live := map[string]bool{}
	var stale []staleRow
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return rep, err
		}
		var (
			r         staleRow
			refcount  int64
			created   string
			lastRefAt sql.NullString
			age       time.Time
		)
		if err := rows.Scan(&r.hash, &refcount, &created, &lastRefAt); err != nil {
			rows.Close()
			return rep, fmt.Errorf("objects: gc scan: %w", err)
		}
		r.created, r.lastRef = created, lastRefAt
		if age, err = parseTime(created); err != nil {
			age = now // unparseable timestamp: treat as just written, retried next pass
		}
		if lastRefAt.Valid {
			if lr, lerr := parseTime(lastRefAt.String); lerr == nil && lr.After(age) {
				age = lr
			}
		}
		r.age = age
		live[r.hash] = true
		if CheckHash(r.hash) != nil {
			rep.Kept++ // malformed row: leave it for a human rather than deleting blindly
			continue
		}
		switch {
		case refcount > 0:
			rep.Kept++
		case protect[r.hash]:
			rep.Kept++
		case now.Sub(age) <= grace:
			rep.Kept++
		default:
			stale = append(stale, r)
		}
	}
	if err := rows.Close(); err != nil {
		return rep, fmt.Errorf("objects: gc close: %w", err)
	}
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("objects: gc rows: %w", err)
	}

	// unreferenced objects past the grace window
	for _, r := range stale {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if !dryRun {
			gone, err := s.deleteObject(ctx, r)
			if err != nil {
				return rep, err
			}
			if !gone {
				rep.Kept++ // re-referenced or re-claimed during the pass
				continue
			}
		}
		rep.Deleted = append(rep.Deleted, r.hash)
	}

	// files with no row at all: written before a crash, or a row deleted under us
	orphans, err := s.orphanFiles(live, protect, now, grace)
	if err != nil {
		return rep, err
	}
	for _, path := range orphans {
		if !dryRun {
			// the walk snapshot can be stale: a Put may have committed the row meanwhile
			hash := s.hashOfPath(path)
			unlock := s.lockHash(hash)
			var one int
			rowErr := s.db.QueryRowContext(ctx, `SELECT 1 FROM objects WHERE hash = ?`, hash).Scan(&one)
			if rowErr == nil {
				unlock()
				continue
			}
			// Still unlink under the same hash mutex: Put claims its row before renaming,
			// so holding the mutex here closes the window where it had claimed but not yet
			// published (M1-R-007).
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				unlock()
				return rep, fmt.Errorf("objects: gc remove %s: %w", path, err)
			}
			unlock()
		}
		rep.Orphans = append(rep.Orphans, s.rel(path))
	}

	// abandoned temp writes
	tmpOrphans, err := s.staleTmp(now)
	if err != nil {
		return rep, err
	}
	for _, path := range tmpOrphans {
		if !dryRun {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return rep, fmt.Errorf("objects: gc remove %s: %w", path, err)
			}
		}
		rep.Orphans = append(rep.Orphans, s.rel(path))
	}
	return rep, nil
}

// deleteObject removes one stale object. The row re-check, the DELETE and the unlink all
// happen inside one IMMEDIATE write transaction while the per-hash mutex is held
// (M1-R-007):
//
//   - refcount must still be 0, and created_at/last_ref_at must still be exactly what the
//     pass read; a Put that re-claimed the row (or a Ref/Unref) changed at least one of
//     them, so the object survives and is collected on a later pass.
//   - unlinking inside the transaction means a concurrent Put, whose INSERT blocks on the
//     write lock, can only claim the row after the file is already gone; it then renames
//     its own temp file and republishes the object instead of returning a dangling row.
//
// A row whose file is already missing is still reclaimed, so "the objects table mirrors the
// disk" holds again after the pass. The boolean reports whether anything was deleted.
func (s *Store) deleteObject(ctx context.Context, r staleRow) (bool, error) {
	if err := CheckHash(r.hash); err != nil {
		return false, err
	}
	unlock := s.lockHash(r.hash)
	defer unlock()

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("objects: gc conn: %w", err)
	}
	defer conn.Close()

	if err := beginImmediate(ctx, conn); err != nil {
		return false, fmt.Errorf("objects: gc begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()

	var (
		refcount  int64
		created   string
		lastRefAt sql.NullString
	)
	err = conn.QueryRowContext(ctx,
		`SELECT refcount, created_at, last_ref_at FROM objects WHERE hash = ?`, r.hash).Scan(
		&refcount, &created, &lastRefAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil // gone already; the orphan sweep will take the file
	case err != nil:
		return false, fmt.Errorf("objects: gc recheck: %w", err)
	}
	if refcount != 0 || created != r.created || lastRefAt != r.lastRef {
		return false, nil // referenced or re-claimed since the pass: leave it and its file alone
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM objects WHERE hash = ? AND refcount = 0`, r.hash); err != nil {
		return false, fmt.Errorf("objects: gc delete row: %w", err)
	}
	if err := crashHook(gcBeforeFileDelete); err != nil {
		return false, fmt.Errorf("objects: gc crash hook: %w", err)
	}
	if err := os.Remove(s.Path(r.hash)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("objects: gc delete file: %w", err)
	}
	if err := crashHook(gcBeforeCommit); err != nil {
		return false, fmt.Errorf("objects: gc crash hook: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return false, fmt.Errorf("objects: gc commit: %w", err)
	}
	committed = true
	return true, nil
}

// gcBeforeFileDelete and gcBeforeCommit are test-only crash hooks (M4-008): tests replace
// them to simulate a process death at those points inside deleteObject by returning an
// error. The then-rolled-back open transaction leaves the same on-disk state as an
// abrupt process exit (uncommitted writes discarded); the file unlink, already a plain
// filesystem operation, is not rolled back. Production code leaves them nil.
var (
	gcBeforeFileDelete func() error
	gcBeforeCommit     func() error
)

// crashHook runs a test-only crash hook (nil-safe).
func crashHook(f func() error) error {
	if f == nil {
		return nil
	}
	return f()
}

// beginImmediate opens a write transaction, retrying a few times while the database is
// busy so a contended GC pass waits rather than failing. The DSN busy_timeout already
// blocks inside SQLite; the loop only covers the case where that wait expired.
func beginImmediate(ctx context.Context, conn *sql.Conn) error {
	var last error
	for attempt := 0; attempt < 8; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`)
		if err == nil {
			return nil
		}
		last = err
		if !isBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	return last
}

// isBusy reports a SQLite SQLITE_BUSY style error that retrying can clear.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is busy")
}

// orphanFiles lists files under sha256/ that have no live row and are older than grace.
func (s *Store) orphanFiles(live, protect map[string]bool, now time.Time, grace time.Duration) ([]string, error) {
	root := filepath.Join(s.dir, DirSHA256)
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// A bucket removed or a file unlinked mid-walk (another GC pass, a Put that
			// failed and cleaned up): skip it, the next pass sees the settled state.
			if errors.Is(err, fs.ErrNotExist) {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		hash := s.hashOfPath(path)
		if hash == "" {
			// not a bucket path we wrote; leave it for a human
			return nil
		}
		if live[hash] || protect[hash] {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			if errors.Is(ierr, fs.ErrNotExist) {
				return nil // unlinked after the walk listed it
			}
			return fmt.Errorf("objects: gc stat %s: %w", path, ierr)
		}
		if now.Sub(info.ModTime().UTC()) <= grace {
			return nil
		}
		out = append(out, path)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("objects: gc walk: %w", err)
	}
	return out, nil
}

// staleTmp lists files in tmp/ older than TmpStaleAfter: leftovers of a Put whose
// process died mid-write.
func (s *Store) staleTmp(now time.Time) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, DirTmp))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("objects: gc tmp read: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			// A Put in this or another process renames its temp file away (or removes it
			// after a failure) between the directory read and the stat: the entry is simply
			// gone, not an error (M1-R-007 flake).
			if errors.Is(ierr, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("objects: gc tmp stat: %w", ierr)
		}
		if now.Sub(info.ModTime().UTC()) > TmpStaleAfter {
			out = append(out, filepath.Join(s.dir, DirTmp, e.Name()))
		}
	}
	return out, nil
}

// hashOfPath inverts Path, returning "" for anything that is not an object file.
func (s *Store) hashOfPath(path string) string {
	rel, err := filepath.Rel(s.dir, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[0] != DirSHA256 || len(parts[1]) != 2 {
		return ""
	}
	hash := "sha256:" + parts[2]
	if CheckHash(hash) != nil || !strings.HasPrefix(parts[2], parts[1]) {
		return ""
	}
	return hash
}

func (s *Store) rel(path string) string {
	rel, err := filepath.Rel(s.dir, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}
