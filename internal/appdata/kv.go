package appdata

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/httpx"
)

// Entry is one kv row. Value is the stored JSON document.
type Entry struct {
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// Get returns the value stored under key. The bool is false when the key is absent; a malformed
// stored value is an INTERNAL error, never a silent zero.
func (d *DB) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if err := d.checkOpen(); err != nil {
		return nil, false, err
	}
	if err := checkKey(key); err != nil {
		return nil, false, err
	}
	var (
		value string
	)
	err := d.queryRow(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, dbErr("get", err)
	}
	raw := json.RawMessage(value)
	if !json.Valid(raw) {
		return nil, false, httpx.Errorf(httpx.CodeInternal, "appdata: stored value for %q is not valid JSON", safe(key))
	}
	return raw, true, nil
}

// Set stores value under key, stamping updated_at from the manager clock. This is the shape the
// backend AppDB interface uses.
func (d *DB) Set(ctx context.Context, key string, value json.RawMessage) error {
	return d.SetEntry(ctx, Entry{Key: key, Value: value, UpdatedAt: d.now()})
}

// SetEntry stores an entry with an explicit updated_at (restore replays the original timestamp).
func (d *DB) SetEntry(ctx context.Context, e Entry) error {
	if err := checkKey(e.Key); err != nil {
		return err
	}
	if err := checkValue(e.Value); err != nil {
		return err
	}
	if err := d.checkQuota(ctx); err != nil {
		return err
	}
	at := e.UpdatedAt
	if at.IsZero() {
		at = d.now()
	}
	_, err := d.exec(ctx,
		`INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		e.Key, string(e.Value), at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return httpx.Errorf(httpx.CodeUnavailable, "appdata: set %s: %v", safe(e.Key), err)
	}
	tighten(d.path)
	return nil
}

// Delete removes key; the bool reports whether it existed.
func (d *DB) Delete(ctx context.Context, key string) (bool, error) {
	if err := checkKey(key); err != nil {
		return false, err
	}
	res, err := d.exec(ctx, `DELETE FROM kv WHERE key = ?`, key)
	if err != nil {
		return false, httpx.Errorf(httpx.CodeUnavailable, "appdata: delete %s: %v", safe(key), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("appdata: delete rows affected: %w", err)
	}
	return n > 0, nil
}

// List returns up to limit entries whose keys start with prefix, in key order. limit defaults to
// 100 and is capped at 1000.
func (d *DB) List(ctx context.Context, prefix string, limit int) ([]Entry, error) {
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	where := []string{}
	args := []any{}
	if prefix != "" {
		where = append(where, "key >= ?")
		args = append(args, prefix)
		if end := prefixUpperBound(prefix); end != "" {
			where = append(where, "key < ?")
			args = append(args, end)
		}
	}
	args = append(args, limit)
	q := `SELECT key, value, updated_at FROM kv`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY key ASC LIMIT ?`
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, dbErr("list", err)
	}
	defer rows.Close()
	out := make([]Entry, 0, 8)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("appdata: list rows: %w", err)
	}
	return out, nil
}

// Entries returns the exact keys present in the database, keyed by name. Absent keys are simply
// missing from the result.
func (d *DB) Entries(ctx context.Context, keys []string) (map[string]Entry, error) {
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	out := make(map[string]Entry, len(keys))
	for _, k := range keys {
		if err := checkKey(k); err != nil {
			return nil, err
		}
		var value, at string
		err := d.queryRow(ctx, `SELECT value, updated_at FROM kv WHERE key = ?`, k).Scan(&value, &at)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, dbErr("entries", err)
		}
		raw := json.RawMessage(value)
		if !json.Valid(raw) {
			return nil, httpx.Errorf(httpx.CodeInternal, "appdata: stored value for %q is not valid JSON", safe(k))
		}
		out[k] = Entry{Key: k, Value: raw, UpdatedAt: parseTime(at)}
	}
	return out, nil
}

// All returns every entry in key order. Callers that need a bounded read use List.
func (d *DB) All(ctx context.Context) ([]Entry, error) {
	var out []Entry
	var last string
	for {
		rows, err := d.listAfter(ctx, last, 1000)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return out, nil
		}
		out = append(out, rows...)
		last = rows[len(rows)-1].Key
		if len(rows) < 1000 {
			return out, nil
		}
	}
}

func (d *DB) listAfter(ctx context.Context, after string, limit int) ([]Entry, error) {
	q := `SELECT key, value, updated_at FROM kv`
	args := []any{}
	if after != "" {
		q += ` WHERE key > ?`
		args = append(args, after)
	}
	q += ` ORDER BY key ASC LIMIT ?`
	args = append(args, limit)
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, dbErr("list", err)
	}
	defer rows.Close()
	out := make([]Entry, 0, 16)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("appdata: list rows: %w", err)
	}
	return out, nil
}

// Apply writes puts and deletes deletes in ONE immediate transaction, so a reader never sees half a
// restore. Existing rows in puts are replaced, including their updated_at.
func (d *DB) Apply(ctx context.Context, puts []Entry, deletes []string) (int64, int64, error) {
	return d.ApplyIfRevision(ctx, puts, deletes, "")
}

// Revision returns a deterministic digest of the whole kv table: SHA-256 over every row's key,
// value and updated_at in key order, each length-prefixed. Two namespaces with identical content
// produce identical revisions. A restore compares the live revision against the revision of its
// pre-restore backup inside the apply transaction, so a write that lands between the backup and
// the apply aborts the restore instead of being silently overwritten (G-03).
func (d *DB) Revision(ctx context.Context) (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	rows, err := d.sql.QueryContext(ctx, `SELECT key, value, updated_at FROM kv ORDER BY key ASC`)
	if err != nil {
		return "", dbErr("revision", err)
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var key, value, at string
		if err := rows.Scan(&key, &value, &at); err != nil {
			return "", fmt.Errorf("appdata: revision scan: %w", err)
		}
		writeRevPart(h, key)
		writeRevPart(h, value)
		writeRevPart(h, at)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("appdata: revision rows: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeRevPart feeds a length-prefixed field into the revision digest so adjacent fields can never
// be re-parsed as one another ("ab"+"c" and "a"+"bc" digest differently).
func writeRevPart(h hash.Hash, s string) {
	var lb [4]byte
	lb[0] = byte(len(s))
	lb[1] = byte(len(s) >> 8)
	lb[2] = byte(len(s) >> 16)
	lb[3] = byte(len(s) >> 24)
	h.Write(lb[:])
	h.Write([]byte(s))
}

// ApplyIfRevision is Apply with a guard: inside the same IMMEDIATE transaction, before writing,
// it recomputes the kv digest and aborts with a CONFLICT problem when it differs from wantRev.
// A restore passes the revision of its pre-restore backup, so a write that lands between the
// backup and the apply aborts the restore (nothing was written, nothing is lost) instead of
// silently replacing that write. An empty wantRev skips the check.
//
// On any error the counts are 0, 0: every failure leaves the IMMEDIATE transaction uncommitted, so
// the rollback discards whatever the loop had already applied and the caller must never read a
// partial count as "these keys did land".
func (d *DB) ApplyIfRevision(ctx context.Context, puts []Entry, deletes []string, wantRev string) (int64, int64, error) {
	if err := d.checkOpen(); err != nil {
		return 0, 0, err
	}
	for _, e := range puts {
		if err := checkKey(e.Key); err != nil {
			return 0, 0, err
		}
		if err := checkValue(e.Value); err != nil {
			return 0, 0, err
		}
	}
	for _, k := range deletes {
		if err := checkKey(k); err != nil {
			return 0, 0, err
		}
	}
	if err := d.checkQuota(ctx); err != nil {
		return 0, 0, err
	}
	if len(puts) == 0 && len(deletes) == 0 {
		return 0, 0, nil
	}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return 0, 0, dbErr("apply", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return 0, 0, dbErr("apply begin", err)
	}
	// Installed before any early return so no path leaves the IMMEDIATE transaction open on the
	// pooled connection (a leaked one breaks later writes and VACUUM).
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()
	if wantRev != "" {
		got, err := revisionOnConn(ctx, conn)
		if err != nil {
			return 0, 0, err
		}
		if got != wantRev {
			return 0, 0, httpx.Errorf(httpx.CodeConflict,
				"appdata: the app data changed after the pre-restore backup (revision mismatch); the restore was not applied and no data was lost, re-run the restore")
		}
	}
	var written, deleted int64
	for _, e := range puts {
		at := e.UpdatedAt
		if at.IsZero() {
			at = d.now()
		}
		res, err := conn.ExecContext(ctx,
			`INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			e.Key, string(e.Value), at.UTC().Format(time.RFC3339Nano))
		if err != nil {
			// Rolled back with the transaction, so report nothing as written.
			return 0, 0, httpx.Errorf(httpx.CodeUnavailable, "appdata: apply set %s: %v", safe(e.Key), err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, fmt.Errorf("appdata: apply rows affected: %w", err)
		}
		written += n
	}
	for _, k := range deletes {
		res, err := conn.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, k)
		if err != nil {
			return 0, 0, httpx.Errorf(httpx.CodeUnavailable, "appdata: apply delete %s: %v", safe(k), err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, fmt.Errorf("appdata: apply rows affected: %w", err)
		}
		deleted += n
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return 0, 0, httpx.Errorf(httpx.CodeUnavailable, "appdata: commit: %v", err)
	}
	committed = true
	tighten(d.path)
	return written, deleted, nil
}

// revisionOnConn computes the kv digest on a connection already inside a transaction, so the
// check and the writes that follow it see the same locked state.
func revisionOnConn(ctx context.Context, conn *sql.Conn) (string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT key, value, updated_at FROM kv ORDER BY key ASC`)
	if err != nil {
		return "", dbErr("apply revision", err)
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var key, value, at string
		if err := rows.Scan(&key, &value, &at); err != nil {
			return "", fmt.Errorf("appdata: apply revision scan: %w", err)
		}
		writeRevPart(h, key)
		writeRevPart(h, value)
		writeRevPart(h, at)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("appdata: apply revision rows: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Count returns the number of kv rows.
func (d *DB) Count(ctx context.Context) (int64, error) {
	if err := d.checkOpen(); err != nil {
		return 0, err
	}
	var n int64
	if err := d.queryRow(ctx, `SELECT count(*) FROM kv`).Scan(&n); err != nil {
		return 0, dbErr("count", err)
	}
	return n, nil
}

// VacuumInto writes a transactionally-consistent copy of the database to dest using VACUUM INTO,
// which is consistent under WAL and never copies a live file byte-for-byte (G-03). dest must not
// exist. The copy is created 0600.
func (d *DB) VacuumInto(ctx context.Context, dest string) error {
	if strings.TrimSpace(dest) == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: vacuum destination is required")
	}
	if _, err := os.Stat(dest); err == nil {
		return httpx.Errorf(httpx.CodeConflict, "appdata: vacuum destination %s already exists", safe(dest))
	}
	if _, err := d.exec(ctx, `VACUUM INTO ?`, dest); err != nil {
		_ = os.Remove(dest)
		return httpx.Errorf(httpx.CodeUnavailable, "appdata: vacuum into backup: %v", err)
	}
	if err := os.Chmod(dest, 0600); err != nil {
		return fmt.Errorf("appdata: chmod backup copy: %w", err)
	}
	return nil
}

// Size returns the current database size in bytes, counting the WAL sidecar: page_count x
// page_size from the database itself plus the size of the -wal file SQLite has open.
func (d *DB) Size(ctx context.Context) (int64, error) {
	var size int64
	if err := d.queryRow(ctx,
		`SELECT (SELECT * FROM pragma_page_count()) * (SELECT * FROM pragma_page_size())`).Scan(&size); err != nil {
		fi, ferr := os.Stat(d.path)
		if ferr != nil {
			return 0, fmt.Errorf("appdata: size: %w", err)
		}
		size = fi.Size()
	}
	if fi, err := os.Stat(d.path + "-wal"); err == nil && !fi.IsDir() {
		size += fi.Size()
	}
	return size, nil
}

// checkQuota refuses writes once the file is at or past its limit.
func (d *DB) checkQuota(ctx context.Context) error {
	if d.quota <= 0 {
		return nil
	}
	size, err := d.Size(ctx)
	if err != nil {
		return err
	}
	if size >= d.quota {
		return httpx.Errorf(httpx.CodeQuota,
			"appdata: app %s database is %d bytes, quota %d bytes", safe(d.appID), size, d.quota)
	}
	return nil
}

func scanEntry(s interface{ Scan(dest ...any) error }) (Entry, error) {
	var key, value, at string
	if err := s.Scan(&key, &value, &at); err != nil {
		return Entry{}, fmt.Errorf("appdata: scan: %w", err)
	}
	raw := json.RawMessage(value)
	if !json.Valid(raw) {
		return Entry{}, httpx.Errorf(httpx.CodeInternal, "appdata: stored value for %q is not valid JSON", safe(key))
	}
	return Entry{Key: key, Value: raw, UpdatedAt: parseTime(at)}, nil
}

func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// checkKey rejects empty, over-long and control-character keys.
func checkKey(key string) error {
	if key == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: key is required")
	}
	if utf8.RuneCountInString(key) > MaxKeyChars {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: key is longer than %d characters", MaxKeyChars)
	}
	if strings.ContainsRune(key, 0) || strings.ContainsFunc(key, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: key contains control characters")
	}
	return nil
}

// checkValue rejects non-JSON or oversized values (QUOTA).
func checkValue(value json.RawMessage) error {
	if len(value) == 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: value is required")
	}
	if !json.Valid(value) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "appdata: value is not valid JSON")
	}
	if len(value) > MaxValueBytes {
		return httpx.Errorf(httpx.CodeQuota, "appdata: value is %d bytes, limit %d bytes", len(value), MaxValueBytes)
	}
	return nil
}

// prefixUpperBound returns the smallest key greater than every key with the given prefix, or "" when
// the prefix has no upper bound inside byte space.
func prefixUpperBound(prefix string) string {
	b := []byte(prefix)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xff {
			b[i]++
			return string(b[:i+1])
		}
	}
	return ""
}

// dbErr converts driver-level failures into problems a client can act on: a closed handle is a
// transient UNAVAILABLE, anything else keeps its cause for the log.
func dbErr(op string, err error) error {
	if err == nil {
		return nil
	}
	// database/sql has no exported sentinel for a closed pool, so match its message too.
	if strings.Contains(err.Error(), "database is closed") {
		return httpx.Errorf(httpx.CodeUnavailable, "appdata: database is closed")
	}
	return fmt.Errorf("appdata: %s: %w", op, err)
}

// checkOpen refuses work on a closed handle with a problem instead of a driver error.
func (d *DB) checkOpen() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return httpx.Errorf(httpx.CodeUnavailable, "appdata: database is closed")
	}
	return nil
}
