package doctor

// coverage2_test.go exercises the production plumbing the table tests inject fakes for: the real
// filesystem view, the read-only *sql.DB handle, the subprocess runner and the repository-root walk.
// O-01 promises `smush doctor` measures the running instance, so the code that actually measures has
// to run in tests too — against synthetic data in temporary directories only.

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/config"
)

func covWriteControlDB(t *testing.T, path string, applied []string, rows []struct {
	alias, kind, driver, baseURL string
}) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE providers (id TEXT PRIMARY KEY, alias TEXT NOT NULL UNIQUE,
		kind TEXT NOT NULL, driver TEXT NOT NULL, base_url TEXT, model TEXT NOT NULL,
		secret_name TEXT, options TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, v := range applied {
		if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, '2026-01-02T03:04:05Z')`, v); err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range rows {
		if _, err := db.Exec(`INSERT INTO providers (id, alias, kind, driver, base_url, model, secret_name, options, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'cov-model', NULL, '{}', '2026-01-02T03:04:05Z', '2026-01-02T03:04:05Z')`,
			"p"+string(rune('a'+i)), r.alias, r.kind, r.driver, r.baseURL); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// covOpenHandle is a small helper for the tests that want a live handle at a temp path.
func covOpenHandle(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestRealFileSystemMeasuresRealFiles pins the production fileSystem against an actual directory:
// the modes, sizes and errors the data-dir and keyring checks report come from the disk.
func TestRealFileSystemMeasuresRealFiles(t *testing.T) {
	dir := t.TempDir()
	var fsys fileSystem = osFileSystem{}

	if err := os.WriteFile(filepath.Join(dir, "plain.txt"), []byte("smush"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}

	info, err := fsys.Stat(filepath.Join(dir, "plain.txt"))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size() != 5 || info.IsDir() || info.Mode().Perm() != 0o600 || info.Name() != "plain.txt" {
		t.Fatalf("Stat reported %+v", info)
	}
	if info, err = fsys.Stat(filepath.Join(dir, "sub")); err != nil || !info.IsDir() {
		t.Fatalf("Stat(directory) = %v, %v", info, err)
	}
	if got, err := fsys.ReadFile(filepath.Join(dir, "plain.txt")); err != nil || string(got) != "smush" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("ReadDir returned %d entries, want the two fixtures", len(entries))
	}

	// A missing path must surface fs.ErrNotExist: errorsIsNotFound gates the skip/fail split in
	// data-dir, db and keys.
	if _, err := fsys.Stat(filepath.Join(dir, "nope")); !errorsIsNotFound(err) {
		t.Fatalf("Stat(missing) = %v, want fs.ErrNotExist", err)
	}
	if _, err := fsys.ReadFile(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("ReadFile(missing) succeeded")
	}
	if _, err := fsys.ReadDir(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("ReadDir(missing) succeeded")
	}

	f, err := fsys.CreateTemp(dir, ".cov-probe-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	name := f.Name()
	if filepath.Dir(name) != dir {
		t.Fatalf("CreateTemp escaped the requested directory: %s", name)
	}
	_ = f.Close()
	if err := fsys.Remove(name); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Remove left %s behind: %v", name, err)
	}
	if err := fsys.Remove(filepath.Join(dir, "already-gone")); err == nil {
		t.Fatal("Remove of a missing file reported success")
	}

	if wd, err := fsys.Getwd(); err != nil || wd != covWd(t) {
		t.Fatalf("Getwd = %q, %v (want %s)", wd, err, covWd(t))
	}

	// VolumeFree (free_unix.go) measures the volume holding the directory and refuses a path that
	// does not exist rather than guessing.
	free, err := fsys.VolumeFree(dir)
	if err != nil {
		if runtime.GOOS != "windows" && runtime.GOOS != "js" {
			t.Fatalf("VolumeFree: %v", err)
		}
	} else if free == 0 {
		t.Fatal("VolumeFree reported zero headroom for a live volume")
	}
	if _, err := fsys.VolumeFree(filepath.Join(dir, "no-such-dir")); err == nil {
		t.Fatal("VolumeFree of a missing directory reported success")
	}
}

func covWd(t *testing.T) string {
	t.Helper()
	d, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestSQLHandleReadsScalarRowsAndColumns pins the dbHandle adapter against a real database: the
// ok/false split for a missing row and a NULL value, stringification of numeric columns, and the
// error path a dropped table takes.
func TestSQLHandleReadsScalarRowsAndColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "smush.db")
	covWriteControlDB(t, path, []string{"001_init"}, nil)
	db := covOpenHandle(t, path)
	h := sqlHandle{db: db}
	if h.SQL() != db {
		t.Fatal("SQL() must hand back the underlying handle")
	}

	v, ok, err := h.Scalar(ctx, `SELECT version FROM schema_migrations LIMIT 1`)
	if err != nil || !ok || v != "001_init" {
		t.Fatalf("Scalar = %q,%v,%v", v, ok, err)
	}
	// No rows means "absent", not an error: dbCheck distinguishes the two.
	if v, ok, err := h.Scalar(ctx, `SELECT version FROM schema_migrations WHERE version = 'nope'`); err != nil || ok || v != "" {
		t.Fatalf("Scalar(no rows) = %q,%v,%v", v, ok, err)
	}
	// A NULL value is likewise absent.
	if v, ok, err := h.Scalar(ctx, `SELECT NULL`); err != nil || ok || v != "" {
		t.Fatalf("Scalar(NULL) = %q,%v,%v", v, ok, err)
	}
	// Numeric columns are stringified, which is what the PRAGMA path prints.
	if v, ok, err := h.Scalar(ctx, `SELECT 42`); err != nil || !ok || v != "42" {
		t.Fatalf("Scalar(42) = %q,%v,%v", v, ok, err)
	}
	if _, _, err := h.Scalar(ctx, `SELECT * FROM no_such_table`); err == nil {
		t.Fatal("Scalar on a missing table reported success")
	}

	rows, err := h.Rows(ctx, `SELECT version, applied_at FROM schema_migrations`)
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	if len(rows) != 1 || rows[0][0] != "001_init" {
		t.Fatalf("Rows = %v", rows)
	}
	rows, err = h.Rows(ctx, `SELECT version, NULL FROM schema_migrations`)
	if err != nil {
		t.Fatalf("Rows with a NULL column: %v", err)
	}
	if len(rows) != 1 || rows[0][1] != "" {
		t.Fatalf("a NULL column must read as the empty string, got %v", rows)
	}
	if rows, err = h.Rows(ctx, `SELECT version FROM schema_migrations WHERE 0`); err != nil || len(rows) != 0 {
		t.Fatalf("Rows(none) = %v, %v", rows, err)
	}
	if _, err := h.Rows(ctx, `SELECT * FROM no_such_table`); err == nil {
		t.Fatal("Rows on a missing table reported success")
	}

	cols, err := h.Column(ctx, `SELECT version FROM schema_migrations`)
	if err != nil || len(cols) != 1 || cols[0] != "001_init" {
		t.Fatalf("Column = %v, %v", cols, err)
	}
	// NULLs are dropped rather than reported as empty versions.
	if cols, err := h.Column(ctx, `SELECT NULL FROM schema_migrations`); err != nil || len(cols) != 0 {
		t.Fatalf("Column(NULL) = %v, %v", cols, err)
	}
	if cols, err := h.Column(ctx, `SELECT version FROM schema_migrations WHERE 0`); err != nil || len(cols) != 0 {
		t.Fatalf("Column(none) = %v, %v", cols, err)
	}
	if _, err := h.Column(ctx, `SELECT * FROM no_such_table`); err == nil {
		t.Fatal("Column on a missing table reported success")
	}

	// Closing the handle is idempotent-safe for the caller, which ignores the error.
	h2 := sqlHandle{db: covOpenHandle(t, path)}
	if err := h2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestOpenReadDBOpensTheControlDatabaseReadOnly is the S-02 promise: doctor never writes, so it opens
// the instance database with mode=ro and reports an unreadable path instead of inventing a verdict.
func TestOpenReadDBOpensTheControlDatabaseReadOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "smush.db")
	covWriteControlDB(t, path, []string{"001_init"}, nil)

	h, err := openReadDB(ctx, path)
	if err != nil {
		t.Fatalf("openReadDB: %v", err)
	}
	defer h.Close()
	if h.SQL() == nil {
		t.Fatal("openReadDB must return a handle backed by *sql.DB so the provider registry works")
	}
	if v, ok, err := h.Scalar(ctx, `SELECT version FROM schema_migrations LIMIT 1`); err != nil || !ok || v != "001_init" {
		t.Fatalf("read through the read-only handle = %q,%v,%v", v, ok, err)
	}
	// A write through the same handle fails: the single-writer rule is not broken by diagnostics.
	if _, err := h.SQL().ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES ('999','now')`); err == nil {
		t.Fatal("the read-only handle accepted a write")
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := openReadDB(ctx, filepath.Join(t.TempDir(), "absent.db")); err == nil {
		t.Fatal("openReadDB of a missing file reported success")
	}
	// A file that is not a database at all fails the ping, not the open.
	junk := filepath.Join(t.TempDir(), "smush.db")
	if err := os.WriteFile(junk, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openReadDB(ctx, junk); err == nil {
		t.Fatal("openReadDB accepted a non-database file")
	}
}

// TestDBAndProviderChecksAgainstARealInstance runs the db, schema and provider checks with every
// default probe in place, which is how `smush doctor` behaves on an operator's machine.
func TestDBAndProviderChecksAgainstARealInstance(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	covWriteControlDB(t, filepath.Join(home, "data", "smush.db"),
		[]string{"001_init", "900_from_the_future"},
		[]struct {
			alias, kind, driver, baseURL string
		}{
			{"cov-llm", "llm", "fake", ""},
			{"cov-stt", "stt", "fake", "https://stt.example.invalid"},
		})
	o := Options{Home: home, Assets: func() bool { return true }}
	e := newEnv(o)

	c, db := e.dbCheck(ctx, nil)
	if db == nil {
		t.Fatalf("db check returned no handle: %+v", c)
	}
	defer db.Close()
	if c.Status != StatusFail {
		t.Fatalf("a database carrying an unknown schema version must fail the db check: %+v", c)
	}
	if !strings.Contains(c.Detail, "900_from_the_future") {
		t.Fatalf("detail should name the unknown version: %q", c.Detail)
	}
	if !strings.Contains(c.Detail, "PRAGMA integrity_check ok") {
		t.Fatalf("a small database gets the full integrity check: %q", c.Detail)
	}

	// listProviders takes the internal/providers path for a real handle; secret names never appear.
	p := e.providerCheck(ctx, db, nil)
	if p.Status != StatusOK {
		t.Fatalf("provider check = %+v", p)
	}
	if !strings.Contains(p.Detail, "2 configured") || !strings.Contains(p.Detail, "cov-llm(llm)") {
		t.Fatalf("provider detail = %q", p.Detail)
	}
	if strings.Contains(p.Detail, "secret") {
		t.Fatalf("provider detail leaked secret vocabulary: %q", p.Detail)
	}
	// Without --network the base URLs are deliberately not probed.
	if !strings.Contains(p.Detail, "run doctor --network") {
		t.Fatalf("provider detail should say the URLs were not probed: %q", p.Detail)
	}

	// Dropping schema_migrations is the "this is not a Smush database" case.
	w := covOpenHandle(t, filepath.Join(home, "data", "smush.db"))
	if _, err := w.Exec(`DROP TABLE schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	c2, db2 := newEnv(o).dbCheck(ctx, nil)
	if db2 != nil {
		_ = db2.Close()
	}
	if c2.Status != StatusFail || !strings.Contains(c2.Detail, "no schema_migrations table") {
		t.Fatalf("db check without a schema table = %+v", c2)
	}
}

// TestListProvidersFallsBackToPlainSQLForFakes covers the injected-handle branch: rows of different
// widths must not panic and must fill only the columns that exist.
func TestListProvidersFallsBackToPlainSQLForFakes(t *testing.T) {
	ctx := context.Background()
	list, err := listProviders(ctx, &fakeDB{rows: [][]string{{"a", "llm", "https://a.example"}, {"b"}, {}}})
	if err != nil {
		t.Fatalf("listProviders: %v", err)
	}
	if len(list) != 3 || list[0].Alias != "a" || list[0].Kind != "llm" || list[0].BaseURL != "https://a.example" {
		t.Fatalf("full row lost fields: %+v", list)
	}
	if list[1].Alias != "b" || list[1].Kind != "" || list[1].BaseURL != "" {
		t.Fatalf("short row was over-filled: %+v", list[1])
	}
	if list[2] != (provider{}) {
		t.Fatalf("an empty row must stay empty: %+v", list[2])
	}
	if _, err := listProviders(ctx, &fakeDB{colErr: errors.New("no such table: providers")}); err == nil {
		t.Fatal("a failing query must surface")
	}

	// With a real handle the registry is consulted, and a broken providers table is an error rather
	// than a silently empty list.
	path := filepath.Join(t.TempDir(), "smush.db")
	covWriteControlDB(t, path, nil, []struct {
		alias, kind, driver, baseURL string
	}{{"cov-llm", "llm", "fake", ""}})
	db := covOpenHandle(t, path)
	list, err = listProviders(ctx, sqlHandle{db: db})
	if err != nil {
		t.Fatalf("registry path: %v", err)
	}
	if len(list) != 1 || list[0].Alias != "cov-llm" || list[0].Kind != "llm" {
		t.Fatalf("registry path returned %+v", list)
	}
	if _, err := db.Exec(`DROP TABLE providers`); err != nil {
		t.Fatal(err)
	}
	if _, err := listProviders(ctx, sqlHandle{db: db}); err == nil {
		t.Fatal("a missing providers table must surface as an error")
	}
}

// TestRunCommandExecutesAFixedArgv pins CLI-01's subprocess surface: fixed argv, trimmed stdout, and
// stderr (never the raw exit error) as the failure text.
func TestRunCommandExecutesAFixedArgv(t *testing.T) {
	ctx := context.Background()
	if _, err := runCommand(ctx, "definitely-not-an-installed-tool-cov2"); err == nil {
		t.Fatal("a missing executable must fail")
	} else if !strings.Contains(strings.ToLower(err.Error()), "not found") {
		t.Fatalf("LookPath failure should read as not-found: %v", err)
	}

	out, err := runCommand(ctx, "go", "version")
	if err != nil {
		t.Fatalf("go version: %v", err)
	}
	s := string(out)
	if !strings.HasPrefix(s, "go version go") || strings.Contains(s, "\n") {
		t.Fatalf("stdout must be the trimmed banner without trailing newlines, got %q", s)
	}

	// A command that writes to stderr and exits non-zero reports the stderr text, which is what the
	// ci check prints.
	_, err = runCommand(ctx, "sh", "-c", "echo cov-boom 1>&2; exit 4")
	if err == nil {
		t.Fatal("a failing command must report an error")
	}
	if firstLine(err.Error()) != "cov-boom" {
		t.Fatalf("the error should carry the stderr line, got %q", err.Error())
	}
	// A failing command with no stderr falls back to the exit-status text.
	if _, err := runCommand(ctx, "sh", "-c", "exit 7"); err == nil || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("a silent failure should report the exit status, got %v", err)
	}

	// runTrimmed goes through the injected runner, not the platform one.
	e := newEnv(Options{RunCommand: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  padded \n\n"), nil
	}})
	if got, err := e.runTrimmed(ctx, "tool"); err != nil || got != "padded" {
		t.Fatalf("runTrimmed = %q, %v", got, err)
	}
}

// TestNewEnvUsesProductionDefaults checks that Options with nothing injected resolve to the real
// probes, and that the repository root is discovered from the working directory.
func TestNewEnvUsesProductionDefaults(t *testing.T) {
	t.Setenv("SMUSH_MASTER_KEY_FILE", "/cov/env-key")
	e := newEnv(Options{Home: t.TempDir()})
	if _, ok := e.fs.(osFileSystem); !ok {
		t.Fatalf("default filesystem = %T, want osFileSystem", e.fs)
	}
	if got := e.envGet("SMUSH_MASTER_KEY_FILE"); got != "/cov/env-key" {
		t.Fatalf("default env reader = %q", got)
	}
	b := e.build()
	if !strings.HasPrefix(b.GoVersion, "go") || b.GOOS != runtime.GOOS || b.GOARCH != runtime.GOARCH {
		t.Fatalf("default build identity = %+v", b)
	}
	if e.repoRoot == "" {
		t.Fatal("the repository root must be found from the package directory")
	}
	if _, err := os.Stat(filepath.Join(e.repoRoot, "go.mod")); err != nil {
		t.Fatalf("resolved repository root has no go.mod: %s (%v)", e.repoRoot, err)
	}
	// minGoVersion reads go.mod for the floor the ci check compares against.
	if mv := minGoVersion(e); !strings.Contains(mv, ".") {
		t.Fatalf("minGoVersion from the real go.mod = %q", mv)
	}
	// engineVersionPath resolves inside the checkout, and the real pin file parses.
	path, explicit := e.engineVersionPath()
	if explicit {
		t.Fatal("engineVersionPath should not claim an explicit override")
	}
	if filepath.Base(path) != "VERSION" {
		t.Fatalf("engine pin path = %s", path)
	}
	raw, err := e.fs.ReadFile(path)
	if err != nil {
		t.Fatalf("the repository must carry %s: %v", path, err)
	}
	if _, problems := parseEngineVersion(string(raw)); len(problems) > 0 {
		t.Fatalf("the committed engine pin does not parse: %v", problems)
	}

	// A working directory that cannot be read yields no root rather than a panic.
	if broken := newEnv(Options{FS: &covWdFS{}}); broken.repoRoot != "" {
		t.Fatalf("Getwd failure should give no root, got %q", broken.repoRoot)
	}
	// A directory above which nothing looks like a checkout also yields no root.
	deep := newEnv(Options{FS: &covWdFS{wd: "/cov/nowhere"}})
	if deep.repoRoot != "" {
		t.Fatalf("no go.mod should give no root, got %q", deep.repoRoot)
	}
	// A go.mod immediately above the working directory is found.
	hit := newEnv(Options{FS: &covWdFS{wd: "/cov/here", dotmod: true}})
	if hit.repoRoot != "/cov/here" {
		t.Fatalf("repoRoot = %q", hit.repoRoot)
	}
}

// covWdFS is a fileSystem with fixed Getwd and go.mod answers, to drive findRepoRoot's exits.
type covWdFS struct {
	wd     string
	dotmod bool
}

func (f *covWdFS) Stat(string) (fs.FileInfo, error) {
	if f.dotmod {
		return memInfo{name: "go.mod", mode: 0o600}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: "go.mod", Err: fs.ErrNotExist}
}
func (f *covWdFS) ReadFile(string) ([]byte, error)             { return nil, fs.ErrNotExist }
func (f *covWdFS) ReadDir(string) ([]fs.DirEntry, error)       { return nil, fs.ErrNotExist }
func (f *covWdFS) CreateTemp(string, string) (*os.File, error) { return nil, fs.ErrNotExist }
func (f *covWdFS) Remove(string) error                         { return nil }
func (f *covWdFS) VolumeFree(string) (uint64, error)           { return 0, errors.New("unsupported") }
func (f *covWdFS) Getwd() (string, error) {
	if f.wd == "" {
		return "", errors.New("getwd: permission denied")
	}
	return f.wd, nil
}

// TestEmbeddedMigrationsAndConfigLoader pins the production migration list and the real TOML loader,
// which is the only place doctor learns the instance configuration.
func TestEmbeddedMigrationsAndConfigLoader(t *testing.T) {
	migs, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("embeddedMigrations: %v", err)
	}
	if len(migs) == 0 {
		t.Fatal("this binary ships no migrations")
	}
	for _, m := range migs {
		if m == "" {
			t.Fatalf("empty migration version in %v", migs)
		}
	}

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(Options{Home: home})
	cfg, err := e.config()
	if err != nil {
		t.Fatalf("config with no server.toml: %v", err)
	}
	if cfg.Listen == "" {
		t.Fatal("defaults lost the listen address")
	}
	if _, err := e.paths(); err != nil {
		t.Fatalf("paths: %v", err)
	}

	// The database the binary ships must be able to open a database migrated by it, which pins the
	// embedded list against the schema actually applied by testutil.DB elsewhere in the repository.
	covWriteControlDB(t, filepath.Join(home, "data", "smush.db"), migs, nil)
	c, db := newEnv(Options{Home: home, Assets: func() bool { return true }}).dbCheck(context.Background(), nil)
	if db != nil {
		_ = db.Close()
	}
	if c.Status != StatusOK || !strings.Contains(c.Detail, "migration(s) applied") {
		t.Fatalf("a fully migrated database should be ok: %+v", c)
	}

	// An unknown key is reported by internal/config with the key name and never the value.
	if err := os.WriteFile(filepath.Join(home, "config", "server.toml"), []byte("tls_ky = \"hidden-value\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = newEnv(Options{Home: home}).config()
	if err == nil {
		t.Fatal("an unknown configuration key must be reported")
	}
	if strings.Contains(err.Error(), "hidden-value") || !strings.Contains(err.Error(), "tls_ky") {
		t.Fatalf("the config error names keys, not values: %v", err)
	}
	if c := configCheck(err); c.Status != StatusFail || strings.Contains(c.Detail, "hidden-value") {
		t.Fatalf("config check leaked a value: %+v", c)
	}
	if cfg.Listen != "" {
		t.Fatal("a broken configuration must not report values")
	}
	// Malformed TOML is a different failure of the same check.
	if err := os.WriteFile(filepath.Join(home, "config", "server.toml"), []byte("listen = "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newEnv(Options{Home: home}).config(); err == nil {
		t.Fatal("malformed TOML must be reported")
	}
}

// TestPathsFailureIsReportedByEveryPathConsumer covers the branch where the instance layout cannot be
// resolved at all: config fails, data-dir fails with the --home remedy, keys and db skip.
func TestPathsFailureIsReportedByEveryPathConsumer(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv(config.EnvHome, "")
	e := newEnv(Options{Home: "~/smush"})
	if _, err := e.paths(); err == nil {
		t.Skip("the platform resolved an empty $HOME; nothing to pin here")
	}
	if c := e.dataDirCheck(nil); c.Status != StatusFail || !strings.Contains(c.Remedy, "--home") {
		t.Fatalf("data-dir with unresolvable paths = %+v", c)
	}
	if c := e.keysCheck(); c.Status != StatusSkip {
		t.Fatalf("keys with unresolvable paths = %+v", c)
	}
	c, db := e.dbCheck(context.Background(), nil)
	if db != nil {
		_ = db.Close()
	}
	if c.Status != StatusSkip {
		t.Fatalf("db with unresolvable paths = %+v", c)
	}
	if c := e.tlsCheck(defaultServerCfg(), errors.New("config unavailable")); c.Status != StatusSkip {
		t.Fatalf("tls with unresolvable paths = %+v", c)
	}
	if c := e.providerCheck(context.Background(), nil, errors.New("config unavailable")); c.Status != StatusSkip {
		t.Fatalf("providers with unresolvable paths = %+v", c)
	}
	if c := configCheck(errors.New("config: cannot resolve the user home directory")); c.Status != StatusFail {
		t.Fatalf("config = %+v", c)
	}
}

// TestInstanceWithoutDataDirectoryIsSkippedNotFailed is the fresh-install answer of O-01: nothing
// exists yet, so the checks say what to run rather than claim damage.
func TestInstanceWithoutDataDirectoryIsSkippedNotFailed(t *testing.T) {
	home := t.TempDir()
	o := Options{Home: home, Assets: func() bool { return false }}
	e := newEnv(o)
	if c := e.dataDirCheck(nil); c.Status != StatusSkip || !strings.Contains(c.Remedy, "smush serve") {
		t.Fatalf("data-dir on a fresh home = %+v", c)
	}
	if c := e.keysCheck(); c.Status != StatusSkip || !strings.Contains(c.Detail, home) {
		t.Fatalf("keys on a fresh home = %+v", c)
	}
	if c := e.providerCheck(context.Background(), nil, nil); c.Status != StatusSkip {
		t.Fatalf("providers without a database = %+v", c)
	}
	c := wantCheck(t, []Check{assetsCheck(o)}, "assets", StatusFail)
	if !strings.Contains(c.Remedy, "make web") {
		t.Fatalf("remedy = %q", c.Remedy)
	}
	wantCheck(t, []Check{assetsCheck(Options{Assets: func() bool { return true }})}, "assets", StatusOK)
	// The production assets probe answers without a built console in a test binary.
	if got := defaultAssetsProbe(); got {
		t.Log("the embedded console is present in this build")
	}
}
