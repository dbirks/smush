package permissions

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/testutil"
)

// txAudit is an Auditor that supports transactional recording like the production audit.Log.
// failTx makes RecordTx fail, and therefore the whole write it is part of.
type txAudit struct {
	events []audit.Event
	failTx error
}

func (a *txAudit) Record(_ context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	return nil
}

func (a *txAudit) RecordTx(_ context.Context, _ *sql.Tx, e audit.Event) error {
	if a.failTx != nil {
		return a.failTx
	}
	a.events = append(a.events, e)
	return nil
}

// grantAuditEnv returns a control DB with one fake app and the embedded registry.
func grantAuditEnv(t *testing.T) (*sql.DB, *Registry) {
	t.Helper()
	db := testutil.DB(t)
	const q = `INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','org.example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	return db, reg
}

// RR9-004: the grant row and its audit event commit together, so an audit write failure leaves no
// active-but-unaudited grant behind.
func TestGrantRollsBackWhenTransactionalAuditFails(t *testing.T) {
	ctx := context.Background()
	db, reg := grantAuditEnv(t)
	clk := testutil.NewClock()
	boom := errors.New("audit write failed")
	log := &txAudit{failTx: boom}
	s := New(db, reg, log, clk.Now)

	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err == nil {
		t.Fatalf("expected the audit failure to surface, got grant %s", g.ID)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want it to wrap %v", err, boom)
	}
	var grants, events int
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM audit_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if grants != 0 {
		t.Fatalf("grants left behind by a failed audit write: %d", grants)
	}
	if events != 0 {
		t.Fatalf("audit events left behind by a rolled-back grant: %d", events)
	}
	if len(log.events) != 0 {
		t.Fatalf("non-transactional fallback used for a RecordTx auditor: %+v", log.events)
	}

	// The retry succeeds once the audit sink works, writing the row and its event together.
	log.failTx = nil
	g2, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if grants != 1 || len(log.events) != 1 || log.events[0].Action != "grant.create" || log.events[0].Target != g2.ID {
		t.Fatalf("grants=%d events=%+v, want 1 grant and one grant.create event for %s", grants, log.events, g2.ID)
	}
}

// RR9-004 with the production audit log: an audit_events insert that the database itself rejects
// rolls the grant back too.
func TestGrantRollsBackWhenAuditInsertIsRejected(t *testing.T) {
	ctx := context.Background()
	db, reg := grantAuditEnv(t)
	clk := testutil.NewClock()
	s := New(db, reg, audit.New(db, clk.Now), clk.Now)
	const trigger = `CREATE TRIGGER reject_audit_insert BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'test audit failure'); END`
	if _, err := db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester"); err == nil {
		t.Fatal("expected the audit failure to surface")
	}
	var grants int
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if grants != 0 {
		t.Fatalf("grants left behind by a rejected audit insert: %d", grants)
	}
}

// An auditor without RecordTx still gets a plain grant.create event after the committed insert.
func TestGrantRecordsWithoutTransactionalAudit(t *testing.T) {
	ctx := context.Background()
	db, reg := grantAuditEnv(t)
	clk := testutil.NewClock()
	log := &fakeAudit{}
	s := New(db, reg, log, clk.Now)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 1 || log.events[0].Action != "grant.create" || log.events[0].Target != g.ID {
		t.Fatalf("audit events: %+v", log.events)
	}
	var grants int
	if err := db.QueryRow(`SELECT count(*) FROM grants WHERE id=?`, g.ID).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if grants != 1 {
		t.Fatalf("grants=%d, want 1", grants)
	}
}
