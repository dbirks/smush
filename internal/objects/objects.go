// Package objects is the content-addressed object store (sha256:<hex>) behind the
// objects table (docs/ARCHITECTURE.md §5, SMUSH_IMPLEMENTATION_SPEC.md §6).
//
// Put writes content to a temp file and fsyncs it, then *claims* the objects row and
// only then renames the temp file into sha256/<first-two-hex>/<hex> (M1-R-007). The
// claim happens first so that GC, which unlinks inside the same write transaction that
// deletes the row, can never remove a file under a Put that already published it: any
// Put that returns success has verified the file is present afterwards, and a crash in
// between leaves at most a row whose file is missing, which GC reclaims (and a later
// Put re-adopts). A crash before the rename leaves an unreferenced file, never a
// half-written object.
package objects

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// DefaultMaxObjectBytes is the default Put size limit (64 MiB).
const DefaultMaxObjectBytes int64 = 64 << 20

// DirSHA256 and DirTmp are the object buckets under the store dir.
const (
	DirSHA256 = "sha256"
	DirTmp    = "tmp"
)

var hashRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Store writes and reads content-addressed objects. MaxObjectBytes bounds Put;
// zero or negative resets it to DefaultMaxObjectBytes at Put time.
type Store struct {
	dir string
	db  *sql.DB
	now func() time.Time

	// locks serialises publish/delete per object hash inside this process (M1-R-007).
	// It is only an optimisation and a same-timestamp guard: cross-process safety comes
	// from claiming the row before publishing plus GC's re-check inside its write
	// transaction.
	locks [hashLockShards]sync.Mutex

	// MaxObjectBytes is the largest object Put accepts.
	MaxObjectBytes int64
}

// hashLockShards is the number of per-hash publish mutexes; a power of two.
const hashLockShards = 256

// lockHash takes the per-hash publish mutex and returns its release function. Lock
// order is always hash mutex first, database write transaction second, so Put and GC can
// never deadlock against each other.
func (s *Store) lockHash(hash string) func() {
	var h uint32 = 2166136261
	for i := 0; i < len(hash); i++ {
		h = (h ^ uint32(hash[i])) * 16777619
	}
	mu := &s.locks[h%hashLockShards]
	mu.Lock()
	return mu.Unlock
}

// New prepares dir (mode 0700) with its sha256/ and tmp/ buckets and returns a store.
func New(dir string, db *sql.DB, now func() time.Time) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "objects: store dir is required")
	}
	if db == nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "objects: db is required")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	for _, d := range []string{dir, filepath.Join(dir, DirSHA256), filepath.Join(dir, DirTmp)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("objects: mkdir %s: %w", d, err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("objects: chmod %s: %w", dir, err)
	}
	return &Store{dir: dir, db: db, now: now, MaxObjectBytes: DefaultMaxObjectBytes}, nil
}

// Dir returns the root directory of the store.
func (s *Store) Dir() string { return s.dir }

// Hash returns the store hash ("sha256:<hex>") for b.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CheckHash reports whether hash is a well-formed object hash.
func CheckHash(hash string) error {
	if !hashRE.MatchString(hash) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid object hash %q (want sha256:<64 hex>)", redactShort(hash))
	}
	return nil
}

// Path returns the filesystem path for hash.
func (s *Store) Path(hash string) string {
	hexPart := strings.TrimPrefix(hash, "sha256:")
	return filepath.Join(s.dir, DirSHA256, hexPart[:2], hexPart)
}

// Put streams r into the store and upserts its row. Writing is idempotent: an
// object that already exists is not rewritten, only re-claimed (its grace window is
// refreshed). Exceeding MaxObjectBytes returns a QUOTA problem and leaves no state
// behind. A successful Put always leaves an openable file: if the object disappears
// mid-publish Put fails with UNAVAILABLE and the caller retries.
func (s *Store) Put(ctx context.Context, r io.Reader, mediaType string) (string, int64, error) {
	if r == nil {
		return "", 0, httpx.Errorf(httpx.CodeInvalidArgument, "objects: nil reader")
	}
	media := strings.TrimSpace(mediaType)
	if media == "" {
		media = "application/octet-stream"
	}
	max := s.MaxObjectBytes
	if max <= 0 {
		max = DefaultMaxObjectBytes
	}

	tmpDir := filepath.Join(s.dir, DirTmp)
	f, err := os.CreateTemp(tmpDir, "put-*")
	if err != nil {
		return "", 0, fmt.Errorf("objects: temp file: %w", err)
	}
	tmpPath := f.Name()
	// The temp file is removed on every failure path; after a successful rename the path
	// is simply gone, so the Remove is a harmless no-op.
	defer func() { _ = os.Remove(tmpPath) }()

	hasher := sha256.New()
	buf := make([]byte, 32<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return "", 0, err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if size+int64(n) > max {
				_ = f.Close()
				return "", 0, httpx.Errorf(httpx.CodeQuota, "object exceeds %d byte limit", max)
			}
			if _, werr := hasher.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return "", 0, fmt.Errorf("objects: hash: %w", werr)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return "", 0, fmt.Errorf("objects: write temp: %w", werr)
			}
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return "", 0, fmt.Errorf("objects: read: %w", rerr)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", 0, fmt.Errorf("objects: fsync: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", 0, fmt.Errorf("objects: close: %w", err)
	}

	hash := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
	final := s.Path(hash)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", 0, fmt.Errorf("objects: mkdir bucket: %w", err)
	}

	unlock := s.lockHash(hash)
	defer unlock()

	// Claim the row before publishing (M1-R-007): GC only unlinks a file inside the
	// transaction that deletes the row, and it re-checks the timestamps it saw in its
	// pass, so a fresh claim makes this object invisible to that pass.
	claimedAt, inserted, err := s.claim(ctx, hash, size, media)
	if err != nil {
		return "", 0, err
	}
	if err := s.publish(tmpPath, final); err != nil {
		if inserted {
			s.dropClaim(ctx, hash, claimedAt)
		}
		return "", 0, err
	}
	return hash, size, nil
}

// claim inserts the objects row, or refreshes the grace window of an existing one. It reports the
// created_at it wrote and whether it inserted the row (only then may the caller remove the row again
// after a failed publish).
//
// The INSERT/UPDATE pair is not one statement, so a GC pass in another process can delete the row in
// between (it held no references and was past grace). That must not leave the object published with
// no row at all, so claim loops: an UPDATE that matched nothing means "the row is gone again", and we
// insert it once more.
func (s *Store) claim(ctx context.Context, hash string, size int64, media string) (string, bool, error) {
	now := formatTime(s.now())
	for attempt := 0; attempt < 4; attempt++ {
		res, err := s.db.ExecContext(ctx,
			`INSERT INTO objects (hash, size, media_type, refcount, created_at, last_ref_at)
			 VALUES (?, ?, ?, 0, ?, NULL) ON CONFLICT(hash) DO NOTHING`,
			hash, size, media, now)
		if err != nil {
			return "", false, fmt.Errorf("objects: insert row: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return "", false, fmt.Errorf("objects: insert row: %w", err)
		}
		if n > 0 {
			return now, true, nil
		}
		// The row already exists (maybe referenced): refresh its grace window, keep refcount.
		res, err = s.db.ExecContext(ctx,
			`UPDATE objects SET size = ?, media_type = ?, created_at = ?, last_ref_at = NULL WHERE hash = ?`,
			size, media, now, hash)
		if err != nil {
			return "", false, fmt.Errorf("objects: refresh row: %w", err)
		}
		n, err = res.RowsAffected()
		if err != nil {
			return "", false, fmt.Errorf("objects: refresh row: %w", err)
		}
		if n > 0 {
			return now, false, nil
		}
	}
	return "", false, fmt.Errorf("objects: claim row for %s: lost it to GC repeatedly", hash)
}

// dropClaim removes a row Put inserted but could not publish content for. A row that got
// referenced in the meantime is left alone.
func (s *Store) dropClaim(ctx context.Context, hash, claimedAt string) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM objects WHERE hash = ? AND refcount = 0 AND created_at = ?`,
		hash, claimedAt)
}

// publish renames tmpPath to final and verifies the file is there afterwards, retrying
// the rename once. It returns an error rather than leaving a row without content.
func (s *Store) publish(tmpPath, final string) error {
	for {
		fi, err := os.Stat(final)
		switch {
		case err == nil && fi.Mode().IsRegular():
			// Already published (by us earlier or by a byte-identical racing writer).
			return nil
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("objects: stat %s: %w", final, err)
		}
		if _, terr := os.Stat(tmpPath); terr != nil {
			// Our copy was renamed and the object unlinked anyway: refuse to report an
			// object that cannot be opened.
			return httpx.Errorf(httpx.CodeUnavailable,
				"object was collected while publishing; retry the upload")
		}
		if rerr := os.Rename(tmpPath, final); rerr != nil {
			if _, serr := os.Stat(final); serr != nil {
				return fmt.Errorf("objects: rename: %w", rerr)
			}
			return nil // lost a publish race: the other object is byte-identical
		}
		if err := syncDir(filepath.Dir(final)); err != nil {
			return err
		}
		// Loop: re-stat after the rename so a removal between rename and verification is
		// caught instead of reported as success.
	}
}

// PutBytes stores b and returns its hash.
func (s *Store) PutBytes(ctx context.Context, b []byte, mediaType string) (string, error) {
	hash, _, err := s.Put(ctx, bytes.NewReader(b), mediaType)
	return hash, err
}

// Open returns a reader over the object and its size. NOT_FOUND when absent.
func (s *Store) Open(ctx context.Context, hash string) (io.ReadCloser, int64, error) {
	if err := CheckHash(hash); err != nil {
		return nil, 0, err
	}
	f, err := os.Open(s.Path(hash))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
		}
		return nil, 0, fmt.Errorf("objects: open: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("objects: stat: %w", err)
	}
	if fi.IsDir() {
		_ = f.Close()
		return nil, 0, httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
	}
	var stored int64
	if err := s.db.QueryRowContext(ctx, `SELECT size FROM objects WHERE hash = ?`, hash).Scan(&stored); err == nil {
		return f, stored, nil
	}
	return f, fi.Size(), nil
}

// ReadAll returns the object content, failing with QUOTA when it is larger than max.
func (s *Store) ReadAll(ctx context.Context, hash string, max int64) ([]byte, error) {
	rc, size, err := s.Open(ctx, hash)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	if max <= 0 {
		max = DefaultMaxObjectBytes
	}
	if size > max {
		return nil, httpx.Errorf(httpx.CodeQuota, "object %s is %d bytes, limit %d", hash, size, max)
	}
	b, err := io.ReadAll(io.LimitReader(rc, max+1))
	if err != nil {
		return nil, fmt.Errorf("objects: read: %w", err)
	}
	if int64(len(b)) > max {
		return nil, httpx.Errorf(httpx.CodeQuota, "object %s is larger than %d bytes", hash, max)
	}
	return b, nil
}

// Verify re-hashes the stored file and fails when it does not match its own hash
// (disk corruption) or when the object is missing.
func (s *Store) Verify(ctx context.Context, hash string) error {
	if err := CheckHash(hash); err != nil {
		return err
	}
	f, err := os.Open(s.Path(hash))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
		}
		return fmt.Errorf("objects: open: %w", err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fmt.Errorf("objects: verify read: %w", err)
	}
	got := hex.EncodeToString(sum.Sum(nil))
	if got != strings.TrimPrefix(hash, "sha256:") {
		return httpx.Errorf(httpx.CodeInternal, "object %s failed verification: content hashes sha256:%s", hash, got)
	}
	return nil
}

// Ref increments the reference count of an object and stamps last_ref_at, which GC
// uses as the start of the grace window. The object must exist.
func (s *Store) Ref(ctx context.Context, tx *sql.Tx, hash string) error {
	if err := CheckHash(hash); err != nil {
		return err
	}
	res, err := s.exec(ctx, tx,
		`UPDATE objects SET refcount = refcount + 1, last_ref_at = ? WHERE hash = ?`,
		formatTime(s.now()), hash)
	if err != nil {
		return fmt.Errorf("objects: ref: %w", err)
	}
	return s.checkRow(res, hash)
}

// Unref decrements the reference count, never below zero.
func (s *Store) Unref(ctx context.Context, tx *sql.Tx, hash string) error {
	if err := CheckHash(hash); err != nil {
		return err
	}
	res, err := s.exec(ctx, tx,
		`UPDATE objects SET refcount = CASE WHEN refcount > 0 THEN refcount - 1 ELSE 0 END WHERE hash = ?`,
		hash)
	if err != nil {
		return fmt.Errorf("objects: unref: %w", err)
	}
	return s.checkRow(res, hash)
}

// Refcount returns the current reference count (mainly for tests and admin tooling).
func (s *Store) Refcount(ctx context.Context, hash string) (int64, error) {
	if err := CheckHash(hash); err != nil {
		return 0, err
	}
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT refcount FROM objects WHERE hash = ?`, hash).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
	}
	if err != nil {
		return 0, fmt.Errorf("objects: refcount: %w", err)
	}
	return n, nil
}

func (s *Store) exec(ctx context.Context, tx *sql.Tx, q string, args ...any) (sql.Result, error) {
	if tx != nil {
		return tx.ExecContext(ctx, q, args...)
	}
	return s.db.ExecContext(ctx, q, args...)
}

func (s *Store) checkRow(res sql.Result, hash string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("objects: rows affected: %w", err)
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
	}
	return nil
}

// syncDir fsyncs a directory so a rename survives power loss.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("objects: open dir: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("objects: fsync dir: %w", err)
	}
	return nil
}

const timeLayout = "2006-01-02T15:04:05.999999999Z07:00"

func formatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

func parseTime(s string) (time.Time, error) {
	return time.Parse(timeLayout, s)
}

// redactShort keeps echo of untrusted hash arguments bounded.
func redactShort(s string) string {
	if len(s) <= 80 {
		return s
	}
	return s[:77] + "..."
}
