package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestMigration009Buckets verifies the committed 008-to-009 migration of
// pairing_attempts: non-negative timestamps (all server clocks >= 1970) group
// into exact 1-minute UTC buckets and preserve attempt sums.
//
// RR15-003 (accepted): committed migration 009 uses SQLite integer division,
// which truncates toward zero for negative (pre-1970) attempted_at values
// (e.g. -1 ns lands in bucket 0 rather than -1). Because the server never
// writes pre-1970 timestamps (time.Now / injected clocks are >= 1970) and
// pushed migrations are immutable, this behaviour is accepted and asserted
// below.
func TestMigration009Buckets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "smush.db")
	if err := preCreate(path); err != nil {
		t.Fatal(err)
	}

	raw, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := raw.ExecContext(ctx,
		`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		_ = raw.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}

	migs, err := Migrations()
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	appliedAt := FormatTime(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	saw008 := false
	for _, m := range migs {
		if m.Version >= "009" {
			break
		}
		if _, err := raw.ExecContext(ctx, m.SQL); err != nil {
			_ = raw.Close()
			t.Fatalf("apply %s: %v", m.Version, err)
		}
		if _, err := raw.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			m.Version, appliedAt); err != nil {
			_ = raw.Close()
			t.Fatalf("record %s: %v", m.Version, err)
		}
		if m.Version == "008_pairing_attempts" {
			saw008 = true
		}
	}
	if !saw008 {
		_ = raw.Close()
		t.Fatal("008_pairing_attempts migration not found")
	}

	seed := []struct {
		attemptedAt int64
		attempts    int64
	}{
		// Pre-1970 negative row: committed 009 truncates toward zero (-1 / 60e9 == 0).
		{-1, 4},
		// Non-negative rows bucket exactly by 1-minute UTC boundaries and sum.
		{0, 5},              // 0s    -> bucket 0
		{59_900_000_000, 6}, // 59.9s -> bucket 0
		{60_000_000_000, 8}, // 60s   -> bucket 1
		{120_000_000_000, 2},
		{179_999_999_999, 3}, // -> bucket 2
	}
	for _, row := range seed {
		if _, err := raw.ExecContext(ctx,
			`INSERT INTO pairing_attempts (attempted_at, attempts) VALUES (?, ?)`,
			row.attemptedAt, row.attempts); err != nil {
			_ = raw.Close()
			t.Fatalf("seed attempted_at=%d: %v", row.attemptedAt, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open runs Migrate, applying 009_pairing_attempt_buckets inside the store transaction.
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open (migrate 008 -> 009): %v", err)
	}
	defer db.Close()

	if n := migrationCount(t, db, "009_pairing_attempt_buckets"); n != 1 {
		t.Fatalf("009_pairing_attempt_buckets recorded %d times, want 1", n)
	}

	rows, err := db.QueryContext(ctx, `SELECT bucket, attempts FROM pairing_attempts ORDER BY bucket`)
	if err != nil {
		t.Fatalf("query pairing_attempts: %v", err)
	}
	defer rows.Close()

	got := map[int64]int64{}
	var count int
	for rows.Next() {
		var bucket, attempts int64
		if err := rows.Scan(&bucket, &attempts); err != nil {
			t.Fatal(err)
		}
		got[bucket] = attempts
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := map[int64]int64{
		0: 15, // -1 (truncated to 0) + 0 + 59.9s = 4 + 5 + 6
		1: 8,  // 60s
		2: 5,  // 120s + 179.999999999s
	}
	if count != len(want) {
		t.Fatalf("migrated row count = %d, want %d (got=%v)", count, len(want), got)
	}
	for b, w := range want {
		if got[b] != w {
			t.Fatalf("bucket %d attempts = %d, want %d (got=%v)", b, got[b], w, got)
		}
	}
}
