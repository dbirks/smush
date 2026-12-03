package doctor

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/store"
	"github.com/dbirks/smush/internal/version"
	_ "modernc.org/sqlite"
)

// fileSystem is the read-only filesystem view every check uses. Tests substitute one that returns
// fixed modes, sizes and errors so the ok/warn/fail paths are exercised without chmod races.
type fileSystem interface {
	Stat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	// CreateTemp makes a file in dir for the writability probe; the caller removes it.
	CreateTemp(dir, pattern string) (*os.File, error)
	Remove(name string) error
	// VolumeFree returns the bytes available to a non-privileged writer on the volume holding dir.
	VolumeFree(dir string) (uint64, error)
	// Getwd is the working directory, used to locate the repository root for the ci checks.
	Getwd() (string, error)
}

// dbHandle is the read-only query surface of the control database.
type dbHandle interface {
	// Scalar runs a one-row/one-column query; ok is false when the row or value is missing/NULL.
	Scalar(ctx context.Context, query string, args ...any) (value string, ok bool, err error)
	// Rows runs a multi-column query with string columns.
	Rows(ctx context.Context, query string, args ...any) ([][]string, error)
	// Column runs a single-column query and returns the non-NULL values.
	Column(ctx context.Context, query string, args ...any) ([]string, error)
	// SQL returns the underlying handle for packages that take a *sql.DB, or nil for fakes.
	SQL() *sql.DB
	Close() error
}

// osFileSystem is the production fileSystem.
type osFileSystem struct{}

func (osFileSystem) Stat(name string) (fs.FileInfo, error)      { return os.Stat(name) }
func (osFileSystem) ReadFile(name string) ([]byte, error)       { return os.ReadFile(name) }
func (osFileSystem) ReadDir(name string) ([]fs.DirEntry, error) { return os.ReadDir(name) }
func (osFileSystem) CreateTemp(dir, pattern string) (*os.File, error) {
	return os.CreateTemp(dir, pattern)
}
func (osFileSystem) Remove(name string) error { return os.Remove(name) }
func (osFileSystem) Getwd() (string, error)   { return os.Getwd() }

// sqlHandle adapts *sql.DB to dbHandle.
type sqlHandle struct{ db *sql.DB }

func (h sqlHandle) Scalar(ctx context.Context, query string, args ...any) (string, bool, error) {
	var v sql.NullString
	if err := h.db.QueryRowContext(ctx, query, args...).Scan(&v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	if !v.Valid {
		return "", false, nil
	}
	return v.String, true, nil
}

func (h sqlHandle) Rows(ctx context.Context, query string, args ...any) ([][]string, error) {
	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out [][]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(vals))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (h sqlHandle) Column(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v.Valid {
			out = append(out, v.String)
		}
	}
	return out, rows.Err()
}

func (h sqlHandle) SQL() *sql.DB { return h.db }
func (h sqlHandle) Close() error { return h.db.Close() }

// env is the resolved view of the outside world: Options with production defaults applied.
type env struct {
	opts     Options
	fs       fileSystem
	now      func() time.Time
	lookPath func(string) (string, error)
	run      func(ctx context.Context, name string, args ...string) ([]byte, error)
	oci      func(ctx context.Context) error
	openDB   func(ctx context.Context, path string) (dbHandle, error)
	migList  func() ([]string, error)
	listProv func(ctx context.Context, db dbHandle) ([]provider, error)
	envGet   func(string) string
	build    func() Build
	goos     string
	repoRoot string
}

func newEnv(o Options) *env {
	e := &env{opts: o, goos: goOS()}
	e.fs = o.FS
	if e.fs == nil {
		e.fs = osFileSystem{}
	}
	e.now = o.Now
	if e.now == nil {
		e.now = time.Now
	}
	e.lookPath = o.LookPath
	if e.lookPath == nil {
		e.lookPath = exec.LookPath
	}
	e.run = o.RunCommand
	if e.run == nil {
		e.run = runCommand
	}
	e.oci = o.OCIAvailable
	if e.oci == nil {
		e.oci = ociAvailable
	}
	e.openDB = o.OpenDB
	if e.openDB == nil {
		e.openDB = openReadDB
	}
	e.migList = o.Migrations
	if e.migList == nil {
		e.migList = embeddedMigrations
	}
	e.listProv = o.Providers
	if e.listProv == nil {
		e.listProv = listProviders
	}
	e.envGet = o.Env
	if e.envGet == nil {
		e.envGet = os.Getenv
	}
	e.build = o.BuildInfo
	if e.build == nil {
		e.build = defaultBuild
	}
	e.repoRoot = o.RepoRoot
	if e.repoRoot == "" {
		e.repoRoot = e.findRepoRoot()
	}
	return e
}

// defaultBuild reads the stamped identity of the running binary.
func defaultBuild() Build {
	return Build{Version: version.Version, Commit: version.Commit,
		GoVersion: runtime.Version(), GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

// openReadDB opens the control database read-only. Doctor never writes: the server may hold the
// single-writer lock (S-02) while an operator runs diagnostics.
func openReadDB(ctx context.Context, path string) (dbHandle, error) {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return sqlHandle{db: db}, nil
}

// runCommand executes a fixed argv (never a shell string, CLI-01) and returns trimmed stdout.
func (e *env) runTrimmed(ctx context.Context, name string, args ...string) (string, error) {
	out, err := e.run(ctx, name, args...)
	return strings.TrimSpace(string(out)), err
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	exe, err := exec.LookPath(name)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return []byte(strings.TrimSpace(stdout.String())), nil
}

// config loads the instance configuration exactly as the server does.
func (e *env) config() (config.Server, error) {
	paths, err := e.paths()
	if err != nil {
		return config.DefaultServer(), err
	}
	return config.LoadServer(paths)
}

func (e *env) paths() (config.Paths, error) { return config.ResolvePaths(e.opts.Home) }

// findRepoRoot walks up from the working directory looking for go.mod, so `smush doctor --dev` run
// anywhere inside the checkout finds package.json and engines/quickjs/VERSION.
func (e *env) findRepoRoot() string {
	dir, err := e.fs.Getwd()
	if err != nil {
		return ""
	}
	for i := 0; i < 12 && dir != "" && dir != filepath.Dir(dir); i++ {
		if _, err := e.fs.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

// embeddedMigrations lists the schema versions the running binary ships.
func embeddedMigrations() ([]string, error) {
	migs, err := store.Migrations()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(migs))
	for _, m := range migs {
		out = append(out, m.Version)
	}
	return out, nil
}

// listProviders reads configured providers through internal/providers when a real handle is
// available, and through plain SQL for injected fakes.
func listProviders(ctx context.Context, db dbHandle) ([]provider, error) {
	if db.SQL() != nil {
		rows, err := providers.NewRegistry(db.SQL(), nil).List(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]provider, 0, len(rows))
		for _, p := range rows {
			out = append(out, provider{Alias: p.Alias, Kind: p.Kind, BaseURL: p.BaseURL})
		}
		return out, nil
	}
	rows, err := db.Rows(ctx, `SELECT alias, kind, base_url FROM providers ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	out := make([]provider, 0, len(rows))
	for _, r := range rows {
		var p provider
		if len(r) > 0 {
			p.Alias = r[0]
		}
		if len(r) > 1 {
			p.Kind = r[1]
		}
		if len(r) > 2 {
			p.BaseURL = r[2]
		}
		out = append(out, p)
	}
	return out, nil
}
