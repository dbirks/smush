package api

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/testutil"
)

// startTestServerConfigAge runs the real wiring (api.New) with an explicit config-restore age bound
// and a controllable clock, and returns the server plus the id of an app it can back up.
func startTestServerConfigAge(t *testing.T, maxAge string, clk *testutil.Clock) (*Server, string) {
	t.Helper()
	srv, err := New(context.Background(), Options{
		Paths: testPaths(t),
		Server: config.Server{
			Listen:        freePort(t),
			PreviewListen: freePort(t),
			LogLevel:      "info",
			Snapshots:     config.Snapshots{MaxConfigBackupAge: maxAge},
		},
		Log: slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo})),
		Now: clk.Now,
	})
	if err != nil {
		t.Fatalf("New(max_config_backup_age=%q): %v", maxAge, err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	appKey := "org.example.agebound"
	id := uuid.Must(uuid.NewV7()).String()
	now := clk.Now().UTC().Format(time.RFC3339)
	if _, err := srv.db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES (?, ?, 'agebound', ?, 'active', ?, ?)`, id, appKey, appKey, now, now); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	if _, err := srv.db.Exec(`INSERT INTO grants (id, app_id, device_id, capability, decision, constraints,
			expires_at, created_by, created_at, revoked_at)
		VALUES (?, ?, NULL, 'storage.kv', 'allow', '{}', NULL, 'tester', ?, NULL)`,
		uuid.Must(uuid.NewV7()).String(), id, now); err != nil {
		t.Fatalf("insert grant: %v", err)
	}
	return srv, id
}

// TestConfigBackupAgeSettingReachesService is the ADR-0024 wiring test: a server configured with
// snapshots.max_config_backup_age = "24h" refuses a config restore of a 2-day-old backup and names the
// configured limit, while the same backup is still plannable inside the bound and under allowOld.
func TestConfigBackupAgeSettingReachesService(t *testing.T) {
	clk := testutil.NewClock()
	srv, appID := startTestServerConfigAge(t, "24h", clk)
	ctx := context.Background()

	snap, err := srv.snapshots.CreateConfig(ctx, appID, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	if _, err := srv.snapshots.PlanConfigRestore(ctx, snap.ID); err != nil {
		t.Fatalf("config restore plan inside the 24h bound: %v", err)
	}

	clk.Advance(48 * time.Hour)
	if _, err := srv.snapshots.PlanConfigRestore(ctx, snap.ID); err == nil {
		t.Fatal("2-day-old config backup planned under a 24h bound")
	}
	_, err = srv.snapshots.RestoreConfig(ctx, snap.ID, true, "tester")
	if err == nil {
		t.Fatal("restore of a 2-day-old config backup accepted under a 24h bound")
	}
	if msg := err.Error(); !strings.Contains(msg, "maximum restore age") || !strings.Contains(msg, "24h0m0s") {
		t.Fatalf("error %q does not name the configured 24h limit", msg)
	}
	// The explicit allowOld override remains the only way past the bound.
	if _, err := srv.snapshots.PlanConfigRestore(ctx, snap.ID, true); err != nil {
		t.Fatalf("allowOld override under the 24h bound: %v", err)
	}
}

// TestConfigBackupAgeSettingDefault pins the unconfigured behaviour: the server builds the service
// with the 720h (30 day) default, so a 2-day-old backup is still restorable and a 31-day-old one is
// not.
func TestConfigBackupAgeSettingDefault(t *testing.T) {
	clk := testutil.NewClock()
	srv, appID := startTestServerConfigAge(t, "", clk)
	ctx := context.Background()

	snap, err := srv.snapshots.CreateConfig(ctx, appID, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	clk.Advance(2 * 24 * time.Hour)
	if _, err := srv.snapshots.RestoreConfig(ctx, snap.ID, true, "tester"); err != nil {
		t.Fatalf("2-day-old backup under the 720h default: %v", err)
	}
	clk.Advance(29 * 24 * time.Hour)
	if _, err := srv.snapshots.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil {
		t.Fatal("31-day-old backup applied under the 720h default")
	}
}

// TestNewRejectsBadConfigBackupAge is the startup gate: a malformed or out-of-range
// snapshots.max_config_backup_age must stop the server before it opens the instance.
func TestNewRejectsBadConfigBackupAge(t *testing.T) {
	clk := testutil.NewClock()
	for _, bad := range []string{"30m", "8761h", "1d", "nonsense"} {
		_, err := New(context.Background(), Options{
			Paths: testPaths(t),
			Server: config.Server{
				Listen:        freePort(t),
				PreviewListen: freePort(t),
				LogLevel:      "info",
				Snapshots:     config.Snapshots{MaxConfigBackupAge: bad},
			},
			Log: slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo})),
			Now: clk.Now,
		})
		if err == nil {
			t.Fatalf("New(max_config_backup_age=%q) succeeded, want a startup error", bad)
		}
		if !strings.Contains(err.Error(), "snapshots.max_config_backup_age") {
			t.Fatalf("New(%q) error %q does not name the setting", bad, err)
		}
	}
}
