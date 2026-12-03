// Package appdata is the server-side per-app data namespace (SMUSH_IMPLEMENTATION_SPEC.md G-03,
// P-14): one private SQLite file per app at <dataDir>/apps/<appUUID>/data.db, completely separate
// from the control database.
//
// The file holds a single key/value table for now (collections arrive with a later migration of the
// app-data format, so the format version is recorded in PRAGMA user_version). Values are JSON
// documents; quotas bound key length, value size and total file size so one app cannot grow its
// namespace into the disk.
//
// Manager caches one open handle per app; DB methods are safe for concurrent use.
package appdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"

	"github.com/dbirks/smush/internal/httpx"
)

// Quotas (P-14). A write that would take the file past MaxFileBytes is refused with QUOTA.
const (
	// MaxKeyChars is the longest accepted key, in Unicode characters.
	MaxKeyChars = 256
	// MaxValueBytes is the largest accepted JSON value (256 KiB).
	MaxValueBytes = 256 << 10
	// MaxFileBytes is the default size limit for one app's database file (100 MiB).
	MaxFileBytes int64 = 100 << 20
	// MinFileBytes floors a configured quota so an app can always hold its schema plus one value.
	MinFileBytes int64 = 64 << 10
)

// formatVersion is stored in PRAGMA user_version of every app database.
const formatVersion = 1

// schema is the app-data DDL. It is applied idempotently on open; changes require a new version and
// an in-place migration, never a silent rewrite.
const schema = `CREATE TABLE IF NOT EXISTS kv (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS kv_key_prefix ON kv(key);`

// Manager opens and caches per-app databases below dataDir. The zero value is not usable; use
// NewManager. MaxFileBytes may be adjusted after construction to change the quota of apps opened
// later (values below MinFileBytes are raised to it).
type Manager struct {
	dataDir string
	now     func() time.Time

	mu      sync.Mutex
	handles map[string]*DB
	closed  bool

	// MaxFileBytes is the per-app database size quota.
	MaxFileBytes int64
}

// NewManager prepares <dataDir>/apps (mode 0700) and returns a manager stamping writes from now.
func NewManager(dataDir string, now func() time.Time) (*Manager, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "appdata: data dir is required")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	root := filepath.Join(dataDir, "apps")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("appdata: mkdir %s: %w", root, err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return nil, fmt.Errorf("appdata: chmod %s: %w", root, err)
	}
	return &Manager{
		dataDir:      dataDir,
		now:          now,
		handles:      map[string]*DB{},
		MaxFileBytes: MaxFileBytes,
	}, nil
}

// DataDir returns the root the app namespaces live under.
func (m *Manager) DataDir() string { return m.dataDir }

// Root returns the directory holding the per-app databases (<dataDir>/apps).
func (m *Manager) Root() string { return filepath.Join(m.dataDir, "apps") }

// Path returns the database path for appUUID without opening it. The id must be a UUID; anything
// else is refused so a caller cannot smuggle a path into the namespace root.
func (m *Manager) Path(appUUID string) (string, error) {
	id, err := uuid.Parse(strings.TrimSpace(appUUID))
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "appdata: app id %q is not a UUID", safe(appUUID))
	}
	if err := os.MkdirAll(filepath.Join(m.Root(), id.String()), 0o700); err != nil {
		return "", fmt.Errorf("appdata: mkdir app namespace: %w", err)
	}
	return filepath.Join(m.Root(), id.String(), "data.db"), nil
}

// Open returns the app's database handle, creating the file (0600) and its schema on first use.
// Repeated calls for the same app return the same handle.
func (m *Manager) Open(appUUID string) (*DB, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "appdata: manager is closed")
	}
	if strings.TrimSpace(appUUID) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "appdata: app id is required")
	}
	id, err := uuid.Parse(strings.TrimSpace(appUUID))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "appdata: app id %q is not a UUID", safe(appUUID))
	}
	key := id.String()
	if db, ok := m.handles[key]; ok && !db.isClosed() {
		return db, nil
	} else if ok {
		delete(m.handles, key)
	}
	path, err := m.Path(key)
	if err != nil {
		return nil, err
	}
	quota := m.MaxFileBytes
	if quota < MinFileBytes {
		quota = MinFileBytes
	}
	db, err := open(path, key, quota, m.now)
	if err != nil {
		return nil, err
	}
	m.handles[key] = db
	return db, nil
}

// Close closes every cached handle. Open after Close fails with UNAVAILABLE.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	var errs []error
	for k, db := range m.handles {
		if err := db.close(); err != nil {
			errs = append(errs, err)
		}
		delete(m.handles, k)
	}
	return errors.Join(errs...)
}

// DB is one app's data namespace.
type DB struct {
	appID  string
	path   string
	sql    *sql.DB
	now    func() time.Time
	quota  int64
	closed bool
	mu     sync.Mutex
}

// open prepares the SQLite file behind path with the required pragmas and applies the schema.
func open(path, appID string, quota int64, now func() time.Time) (*DB, error) {
	if err := preCreate(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("appdata: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("appdata: connect %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA user_version = "+fmt.Sprint(formatVersion)); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("appdata: version %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("appdata: schema %s: %w", path, err)
	}
	tighten(path)
	return &DB{appID: appID, path: path, sql: db, now: now, quota: quota}, nil
}

// OpenFile opens an existing app database file read-only, for inspecting a backup copy. Writes
// through the returned DB fail.
func OpenFile(ctx context.Context, path string) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "appdata: file path is required")
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, httpx.Errorf(httpx.CodeNotFound, "appdata: %s not found", safe(path))
		}
		return nil, fmt.Errorf("appdata: stat %s: %w", safe(path), err)
	}
	db, err := sql.Open("sqlite", "file:"+escapePath(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("appdata: open %s: %w", safe(path), err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("appdata: connect %s: %w", safe(path), err)
	}
	return &DB{appID: "", path: path, sql: db, now: func() time.Time { return time.Now().UTC() }}, nil
}

// AppID returns the app UUID this handle belongs to ("" for a read-only copy).
func (d *DB) AppID() string { return d.appID }

// Path returns the database file path.
func (d *DB) Path() string { return d.path }

// isClosed reports whether the handle has been closed.
func (d *DB) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

// Close releases the handle. Manager.Close closes cached handles; closing a handle the manager still
// lists makes the next Open recreate it.
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closeLocked()
}

func (d *DB) close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closeLocked()
}

func (d *DB) closeLocked() error {
	if d.closed {
		return nil
	}
	d.closed = true
	if err := d.sql.Close(); err != nil {
		return fmt.Errorf("appdata: close %s: %w", safe(d.path), err)
	}
	return nil
}

func (d *DB) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "appdata: database is closed")
	}
	return d.sql.ExecContext(ctx, q, args...)
}

func (d *DB) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return d.sql.QueryRowContext(ctx, q, args...)
}

func (d *DB) begin(ctx context.Context) (*sql.Tx, error) {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "appdata: database is closed")
	}
	return d.sql.BeginTx(ctx, nil)
}

// dsn mirrors internal/store: WAL, busy timeout and synchronous=NORMAL on every connection.
func dsn(path string) string {
	const pragmas = "?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)"
	return "file:" + escapePath(path) + pragmas
}

// escapePath percent-encodes DSN punctuation so odd path characters keep working.
func escapePath(path string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := 0; i < len(path); i++ {
		switch c := path[i]; c {
		case '?', '#', '&', ' ', '%':
			b = append(b, '%', hex[c>>4], hex[c&0xF])
		default:
			b = append(b, c)
		}
	}
	return string(b)
}

// preCreate makes sure the file and its parents exist with restrictive modes before SQLite touches
// them (SQLite creates new files with the process umask).
func preCreate(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("appdata: mkdir %s: %w", safe(dir), err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("appdata: create %s: %w", safe(path), err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("appdata: create %s: %w", safe(path), err)
	}
	return os.Chmod(path, 0600)
}

// tighten strips group/other bits from the database and its WAL sidecars.
func tighten(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if p := path + suffix; fileExists(p) {
			_ = os.Chmod(p, 0600)
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// safe bounds the echo of untrusted paths and ids in error messages.
func safe(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}
