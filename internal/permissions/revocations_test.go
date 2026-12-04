package permissions

import (
	"context"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

func TestRevokeTombstoneAndAudit(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','org.example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	log := &fakeAudit{}
	s := New(db, reg, log, clk.Now)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Revoke(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 2 || log.events[0].Target != g.ID || log.events[1].Target != g.ID {
		t.Fatalf("audit events: %+v", log.events)
	}
	if _, err = db.Exec(`DELETE FROM grants WHERE id=?`, g.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id=?`, g.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tombstones=%d err=%v", n, err)
	}
}

func TestRevokeRollsBackTombstoneOnUpdateFailure(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','org.example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	s := New(db, reg, nil, clk.Now)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER reject_grant_update BEFORE UPDATE ON grants BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.Revoke(ctx, g.ID); err == nil {
		t.Fatal("expected update failure")
	}
	var n int
	if err = db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id=?`, g.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("tombstones=%d err=%v", n, err)
	}
}
