package permissions

import (
	"context"
	"time"

	"bytes"
	"github.com/dbirks/smush/internal/testutil"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryCopySync(t *testing.T) {
	files, err := filepath.Glob("../../protocol/capabilities/*.json")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, f := range files {
		if filepath.Base(f) == "catalog.json" {
			continue
		}
		count++
		want, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := capabilityFiles.ReadFile("capabilities/" + filepath.Base(f))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("registry copy differs: %s: %v", f, err)
		}
	}
	entries, err := capabilityFiles.ReadDir("capabilities")
	if err != nil || len(entries) != count {
		t.Fatalf("registry copy count mismatch: %v", err)
	}
}

func TestDeviceGrantsEffectiveDecisions(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, reg, nil, clk.Now)
	if _, err := db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','org.example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	past := clk.Now().Add(-time.Second)
	if _, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "test"); err != nil {
		t.Fatal(err)
	}
	denied, err := s.Grant(ctx, "app", nil, "launcher", "deny", nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, &past, "test"); err != nil {
		t.Fatal(err)
	}
	grants, err := s.DeviceGrants(ctx, "device")
	if err != nil || len(grants) != 1 || grants[0].Decision != "deny" {
		t.Fatalf("grants: %+v, %v", grants, err)
	}
	if err := s.Revoke(ctx, denied.ID); err != nil {
		t.Fatal(err)
	}
	grants, err = s.DeviceGrants(ctx, "device")
	if err != nil || len(grants) != 1 || grants[0].Decision != "allow" || grants[0].ExpiresAt != nil {
		t.Fatalf("grants: %+v, %v", grants, err)
	}
}
