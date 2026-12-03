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
	type row struct {
		hash string
		age  time.Time
	}
	live := map[string]bool{}
	var stale []row
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return rep, err
		}
		var (
			r         row
			refcount  int64
			created   string
			lastRefAt sql.NullString
			age       time.Time
		)
		if err := rows.Scan(&r.hash, &refcount, &created, &lastRefAt); err != nil {
			rows.Close()
			return rep, fmt.Errorf("objects: gc scan: %w", err)
		}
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
			if err := s.deleteObject(ctx, r.hash); err != nil {
				return rep, err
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
			var one int
			if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM objects WHERE hash = ?`, hash).Scan(&one); err == nil {
				continue
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return rep, fmt.Errorf("objects: gc remove %s: %w", path, err)
			}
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

// deleteObject removes the row first so a crash cannot leave an undeletable file
// that still looks referenced, then the content. A row that was re-referenced during
// the pass is left alone together with its file.
func (s *Store) deleteObject(ctx context.Context, hash string) error {
	if err := CheckHash(hash); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM objects WHERE hash = ? AND refcount = 0`, hash)
	if err != nil {
		return fmt.Errorf("objects: gc delete row: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("objects: gc rows affected: %w", err)
	}
	if n == 0 {
		return nil // referenced again after the pass read it
	}
	if err := os.Remove(s.Path(hash)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("objects: gc delete file: %w", err)
	}
	return nil
}

// orphanFiles lists files under sha256/ that have no live row and are older than grace.
func (s *Store) orphanFiles(live, protect map[string]bool, now time.Time, grace time.Duration) ([]string, error) {
	root := filepath.Join(s.dir, DirSHA256)
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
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
