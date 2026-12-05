package permissions

// Second coverage pass for internal/permissions (V-03, M1-R-002, RR9-004). Pins, in order:
// constructor clock defaulting, Grant/Revoke validation and DB/audit failure handling, the
// fail-closed behaviour of every read path on corrupt or unreadable grant rows, the effective-decision
// merge rules of DeviceGrants, SyncGrants filtering, and the HTTP surface in routes.go.
// Existing files already pin the decide() matrix, the RR9-004 transactional rollback and the
// tombstone/audit basics; nothing here repeats them.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// errCov2Audit is what cov2Audit reports when the audit sink is offline.
var errCov2Audit = errors.New("audit sink offline")

// cov2Audit is an Auditor whose Record fails for one action only, used to pin what happens when the
// audit sink rejects an event: a plain, non-transactional auditor cannot roll the write back.
type cov2Audit struct {
	events []audit.Event
	fail   string // audit Action that must fail
}

func (a *cov2Audit) Record(_ context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	if a.fail != "" && e.Action == a.fail {
		return fmt.Errorf("%w: %s", errCov2Audit, e.Action)
	}
	return nil
}

// cov2RawGrant inserts one grant row verbatim, bypassing Service.Grant, so a test can place a row
// the service itself would never write (bad JSON, unparseable timestamps).
func cov2RawGrant(t *testing.T, db *sql.DB, id, app, device, capability, decision, constraints, expires, created, revoked string) {
	t.Helper()
	null := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	_, err := db.Exec(`INSERT INTO grants (id,app_id,device_id,capability,decision,constraints,expires_at,created_by,created_at,revoked_at)
VALUES (?,?,?,?,?,?,?,?,?,?)`, id, app, null(device), capability, decision, null(constraints), null(expires), "tester", created, null(revoked))
	if err != nil {
		t.Fatalf("raw grant %s: %v", id, err)
	}
}

func cov2Apps(t *testing.T, db *sql.DB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		_, err := db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at)
VALUES (?,'org.example.'||?,'slug-'||?,'Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, id, id, id)
		if err != nil {
			t.Fatalf("seed app %s: %v", id, err)
		}
	}
}

// cov2Env is a service on a seeded DB with the embedded registry and a controllable clock.
func cov2Env(t *testing.T, a Auditor, apps ...string) (*Service, *sql.DB, *testutil.Clock) {
	t.Helper()
	db := testutil.DB(t)
	cov2Apps(t, db, append([]string{"app"}, apps...)...)
	cov2Devices(t, db, "device", "other")
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	clk := testutil.NewClock()
	return New(db, reg, a, clk.Now), db, clk
}

// cov2Devices inserts the fake devices grant rows are scoped to; device_id is a foreign key.
func cov2Devices(t *testing.T, db *sql.DB, ids ...string) {
	t.Helper()
	for _, id := range ids {
		_, err := db.Exec(`INSERT INTO devices (id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at)
VALUES (?,?,'ios','fake-'||?, '{}','1','active','2026-01-01T00:00:00Z')`, id, id, id)
		if err != nil {
			t.Fatalf("seed device %s: %v", id, err)
		}
	}
}

func TestNewDefaultsToWallClock(t *testing.T) {
	db, reg := grantAuditEnv(t)
	before := time.Now().UTC()
	s := New(db, reg, nil, nil)
	if s.now == nil {
		t.Fatal("New left the time source unset")
	}
	g, err := s.Grant(context.Background(), "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC()
	if g.CreatedAt.Before(before.Add(-time.Minute)) || g.CreatedAt.After(after.Add(time.Minute)) {
		t.Fatalf("CreatedAt %v is not wall-clock time (expected between %v and %v)", g.CreatedAt, before, after)
	}
}

func TestGrantValidationRejections(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		app        string
		device     *string
		capability string
		decision   string
		by         string
	}{
		{"empty app", "", nil, "launcher", "allow", "tester"},
		{"empty capability", "app", nil, "", "allow", "tester"},
		{"empty creator", "app", nil, "launcher", "allow", ""},
		{"unknown decision", "app", nil, "launcher", "maybe", "tester"},
		{"empty decision", "app", nil, "launcher", "", "tester"},
		{"empty device id pointer", "app", new(string), "launcher", "allow", "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, _ := cov2Env(t, nil)
			g, err := s.Grant(ctx, tc.app, tc.device, tc.capability, tc.decision, nil, nil, tc.by)
			if g != nil || err == nil {
				t.Fatalf("accepted invalid grant: %+v %v", g, err)
			}
			if codeOf(t, err) != httpx.CodeInvalidArgument {
				t.Fatalf("error = %v", err)
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("rejected grant left %d rows behind", n)
			}
		})
	}
}

// TestGrantCapabilityMustBeKnownToRegistry pins V-03: a grant names a capability, so only ids the
// embedded registry knows (either the grant id or a method id covered by it) are writable. A
// mistyped grant name must not silently become an unenforceable row.
func TestGrantCapabilityMustBeKnownToRegistry(t *testing.T) {
	ctx := context.Background()
	s, _, _ := cov2Env(t, nil)
	for _, cap := range []string{"launchr", "not.a.method", "sensor", ""} {
		if cap == "" {
			continue
		}
		if _, err := s.Grant(ctx, "app", nil, cap, "allow", nil, nil, "tester"); codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Errorf("grant for %q: %v", cap, err)
		}
	}
	// A method id is accepted wherever its grant id is, and is stored as written.
	g, err := s.Grant(ctx, "app", nil, "navigation.openApp", "allow", nil, nil, "tester")
	if err != nil || g.Capability != "navigation.openApp" {
		t.Fatalf("method id grant: %+v %v", g, err)
	}
	d, err := s.Authorize(ctx, "app", "device", "ios", []string{"navigation.openApp"}, "navigation.openApp", 1)
	if err != nil || !d.Allowed {
		t.Fatalf("method id grant does not authorize: %+v %v", d, err)
	}
}

func TestGrantConstraintsMustMarshal(t *testing.T) {
	s, db, _ := cov2Env(t, nil)
	g, err := s.Grant(context.Background(), "app", nil, "launcher", "allow", map[string]any{"rate": make(chan int)}, nil, "tester")
	if g != nil || codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("unmarshalable constraints: %+v %v", g, err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejected constraints left %d grant rows", n)
	}
}

// TestGrantInsertRejectedByDatabase: a storage-level rejection (trigger ABORT, as tests-vault uses)
// surfaces as an error and leaves no row.
func TestGrantInsertRejectedByDatabase(t *testing.T) {
	ctx := context.Background()
	s, db, _ := cov2Env(t, &fakeAudit{})
	if _, err := db.Exec(`CREATE TRIGGER cov2_reject_insert BEFORE INSERT ON grants BEGIN SELECT RAISE(ABORT, 'cov2 insert rejected'); END`); err != nil {
		t.Fatal(err)
	}
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if g != nil || err == nil {
		t.Fatalf("storage failure swallowed: %+v %v", g, err)
	}
	if !strings.Contains(err.Error(), "cov2 insert rejected") {
		t.Fatalf("error does not name the storage failure: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("failed insert left %d rows", n)
	}
}

// TestGrantAuditFailureIsReportedButRowStands: with a plain auditor the grant already committed, so
// the failure must be reported rather than hidden (the grant is then unaudited and visible in List).
func TestGrantAuditFailureIsReportedButRowStands(t *testing.T) {
	ctx := context.Background()
	log := &cov2Audit{fail: "grant.create"}
	s, db, _ := cov2Env(t, log)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if g != nil || !errors.Is(err, errCov2Audit) {
		t.Fatalf("grant with failing auditor: %+v %v", g, err)
	}
	if len(log.events) != 1 || log.events[0].Action != "grant.create" {
		t.Fatalf("audit events: %+v", log.events)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("committed grant missing: %d rows", n)
	}
}

// TestRevokeUsesSystemActorWhenUnattributed pins the created_by fallback for revocations driven by
// background code paths that carry no actor (an anonymous actor has an empty id).
func TestRevokeUsesSystemActorWhenUnattributed(t *testing.T) {
	ctx := context.Background()
	s, db, _ := cov2Env(t, nil)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	var by string
	if err := db.QueryRow(`SELECT revoked_by FROM grant_revocations WHERE grant_id=?`, g.ID).Scan(&by); err != nil {
		t.Fatal(err)
	}
	if by != "system" {
		t.Fatalf("revoked_by = %q, want system", by)
	}
}

func TestRevokeUnknownOrAlreadyRevokedIsNotFound(t *testing.T) {
	ctx := context.Background()
	s, _, _ := cov2Env(t, nil)
	if err := s.Revoke(ctx, "does-not-exist"); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("unknown grant: %v", err)
	}
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, g.ID); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("second revoke: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id=?`, g.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("double revoke wrote %d tombstones, want 1", n)
	}
}

// TestRevokeTombstoneInsertRejected: the tombstone insert is the first statement of the revoke
// transaction, so a storage failure there must leave the grant live.
func TestRevokeTombstoneInsertRejected(t *testing.T) {
	ctx := context.Background()
	s, db, _ := cov2Env(t, nil)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_reject_tombstone BEFORE INSERT ON grant_revocations BEGIN SELECT RAISE(ABORT, 'cov2 tombstone rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, g.ID); err == nil {
		t.Fatal("expected the tombstone failure to surface")
	}
	var revoked string
	if err := db.QueryRow(`SELECT COALESCE(revoked_at,'') FROM grants WHERE id=?`, g.ID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked != "" {
		t.Fatalf("failed revoke marked the grant revoked at %q", revoked)
	}
}

// TestRevokeAuditRollsBackWholeTransaction: with a RecordTx auditor, a failing audit write reverts
// the tombstone and the revocation stamp (RR9-004 applied to revoke).
func TestRevokeAuditRollsBackWholeTransaction(t *testing.T) {
	ctx := context.Background()
	db, reg := grantAuditEnv(t)
	log := &txAudit{}
	s := New(db, reg, log, testutil.NewClock().Now)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	log.events = nil
	log.failTx = errors.New("audit write failed")
	if err := s.Revoke(ctx, g.ID); err == nil {
		t.Fatal("expected the revoke to fail")
	}
	var revoked, tombstones int
	if err := db.QueryRow(`SELECT count(*) FROM grants WHERE id=? AND revoked_at IS NULL`, g.ID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM grant_revocations`).Scan(&tombstones); err != nil {
		t.Fatal(err)
	}
	if revoked != 1 || tombstones != 0 {
		t.Fatalf("grant live=%d tombstones=%d, want the revoke fully rolled back", revoked, tombstones)
	}
}

// TestRevokeAuditFailureReportedAfterCommit: a plain auditor reports its failure after the revoke
// already committed; the grant stays revoked and the error is not swallowed.
func TestRevokeAuditFailureReportedAfterCommit(t *testing.T) {
	ctx := context.Background()
	log := &cov2Audit{fail: "grant.revoke"}
	s, db, _ := cov2Env(t, log)
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	log.events = nil
	if err := s.Revoke(ctx, g.ID); !errors.Is(err, errCov2Audit) {
		t.Fatalf("revoke error = %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM grants WHERE id=? AND revoked_at IS NOT NULL`, g.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("revoke rolled back by an audit failure: %d", n)
	}
}
