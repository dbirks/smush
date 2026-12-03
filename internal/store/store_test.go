package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "smush.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func migrationCount(t *testing.T, db *sql.DB, version string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	return n
}

func TestOpenAppliesMigrationsOnce(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "smush.db")

	db1, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open #1: %v", err)
	}
	if n := migrationCount(t, db1, "001_init"); n != 1 {
		t.Fatalf("001_init applied %d times, want 1", n)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open #2: %v", err)
	}
	defer db2.Close()
	if n := migrationCount(t, db2, "001_init"); n != 1 {
		t.Fatalf("after reopen 001_init applied %d times, want 1", n)
	}
}

func TestOpenUsesWALAndPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "smush.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("pragma journal_mode: %v", err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var fk string
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("pragma foreign_keys: %v", err)
	}
	if fk != "1" {
		t.Fatalf("foreign_keys = %q, want 1", fk)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatalf("stat: %v", err)
	} else if perm := fi.Mode().Perm(); perm != 0600 {
		t.Fatalf("%s mode = %o, want 600", path, perm)
	}
}

func TestOpenRejectsUnknownMigrationVersion(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	// Pretend a newer binary migrated this database.
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		"999_future_change", FormatTime(time.Now())); err != nil {
		t.Fatalf("insert fake version: %v", err)
	}
	if err := Migrate(ctx, db); !errors.Is(err, ErrUnknownMigration) {
		t.Fatalf("Migrate err = %v, want ErrUnknownMigration", err)
	}
	if _, err := Open(ctx, filepath.Join(t.TempDir(), "unused.db")); err != nil {
		t.Fatalf("unrelated Open: %v", err)
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at)
		 VALUES ('key-1', 'cHVi', 'keys/key-1', 'active', ?)`, FormatTime(time.Now())); err != nil {
		t.Fatalf("insert signing key: %v", err)
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash, signature,
		    key_id, bundle_object, created_by, created_at)
		 VALUES ('gen-1', 'no-such-app', 1, '{}', 'sha256:x', 'sig', 'key-1', 'sha256:y', 'admin', ?)`,
		FormatTime(time.Now()))
	if err == nil {
		t.Fatal("insert into generations with unknown app_id succeeded, want foreign key failure")
	}
	if !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("err = %v, want a foreign key failure", err)
	}
}

func TestAuditEventsAppendOnly(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO audit_events (at, actor_kind, actor_id, action, target, outcome, context, request_id)
		 VALUES (?, 'admin', 'adm-1', 'device.approve', 'dev-1', 'ok', '{}', 'req-1')`, FormatTime(time.Now())); err != nil {
		t.Fatalf("insert audit event: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE audit_events SET action = 'x' WHERE seq = 1`); err == nil {
		t.Fatal("update on audit_events succeeded, want append-only rejection")
	} else if !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("update err = %v, want append-only rejection", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM audit_events WHERE seq = 1`); err == nil {
		t.Fatal("delete on audit_events succeeded, want append-only rejection")
	} else if !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("delete err = %v, want append-only rejection", err)
	}
}

func TestEnsureServerStable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "smush.db")
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	id1, err := EnsureServer(ctx, db, now)
	if err != nil {
		t.Fatalf("EnsureServer #1: %v", err)
	}
	if id1 == "" {
		t.Fatal("EnsureServer returned empty id")
	}
	id2, err := EnsureServer(ctx, db, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("EnsureServer #2: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("EnsureServer unstable in one process: %s then %s", id1, id2)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	db2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	id3, err := EnsureServer(ctx, db2, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("EnsureServer after reopen: %v", err)
	}
	if id1 != id3 {
		t.Fatalf("server id changed across reopen: %s then %s", id1, id3)
	}
	var pv int
	var created string
	if err := db2.QueryRow(`SELECT protocol_version, created_at FROM servers WHERE id = ?`, id1).Scan(&pv, &created); err != nil {
		t.Fatalf("read server row: %v", err)
	}
	if pv != ProtocolVersion {
		t.Fatalf("protocol_version = %d, want %d", pv, ProtocolVersion)
	}
	if got, err := ParseTime(created); err != nil || !got.Equal(now.Truncate(time.Second)) {
		t.Fatalf("created_at = %q (parsed %v, err %v), want %s", created, got, err, FormatTime(now))
	}
	var n int
	if err := db2.QueryRow(`SELECT count(*) FROM servers`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("servers rows = %d, want 1", n)
	}
}

func TestTxRollbackAndPanic(t *testing.T) {
	db := open(t)
	ctx := context.Background()

	err := Tx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO servers (id, protocol_version, created_at) VALUES ('tx-1', 1, ?)`,
			FormatTime(time.Now())); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("Tx err = %v, want boom", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM servers WHERE id = 'tx-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("rolled-back row is visible")
	}

	func() {
		defer func() {
			if p := recover(); p == nil {
				t.Fatal("Tx did not re-raise the panic")
			}
		}()
		_ = Tx(ctx, db, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO servers (id, protocol_version, created_at) VALUES ('tx-2', 1, ?)`,
				FormatTime(time.Now())); err != nil {
				panic(err)
			}
			panic("panic for test")
		})
	}()
	if err := db.QueryRow(`SELECT count(*) FROM servers WHERE id = 'tx-2'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("row from panicking transaction is visible")
	}

	if err := Tx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO servers (id, protocol_version, created_at) VALUES ('tx-3', 1, ?)`,
			FormatTime(time.Now()))
		return err
	}); err != nil {
		t.Fatalf("committing Tx: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM servers WHERE id = 'tx-3'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("committed row is missing")
	}
}

func TestFormatParseTime(t *testing.T) {
	for _, ts := range []time.Time{
		time.Date(2026, 12, 3, 4, 5, 6, 0, time.UTC),
		time.Date(2026, 12, 3, 4, 5, 6, 789_000_000, time.UTC),
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("weird", 5*3600+30*60)),
	} {
		s := FormatTime(ts)
		if !strings.HasSuffix(s, "Z") || strings.Contains(s, ".") {
			t.Fatalf("FormatTime(%v) = %q, want second precision with Z", ts, s)
		}
		back, err := ParseTime(s)
		if err != nil {
			t.Fatalf("ParseTime(%q): %v", s, err)
		}
		if !back.Equal(ts.Truncate(time.Second)) {
			t.Fatalf("round trip %v -> %q -> %v", ts, s, back)
		}
	}
	for _, bad := range []string{"", "2026-13-03T04:05:06Z", "not a time", "2026-12-03 04:05:06"} {
		if _, err := ParseTime(bad); err == nil {
			t.Fatalf("ParseTime(%q) succeeded, want error", bad)
		}
	}
}

func TestMigrationsListedLexically(t *testing.T) {
	migs, err := Migrations()
	if err != nil {
		t.Fatalf("Migrations: %v", err)
	}
	if len(migs) == 0 || migs[0].Version != "001_init" {
		t.Fatalf("first migration = %+v, want 001_init", migs)
	}
	for i := 1; i < len(migs); i++ {
		if migs[i-1].Version >= migs[i].Version {
			t.Fatalf("migrations not sorted: %v", migs)
		}
	}
}
