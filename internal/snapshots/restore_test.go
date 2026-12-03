package snapshots

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// seedRestore creates an app with one snapshot and then diverges the live namespace:
// a/1 changed, b/1 deleted live, new/1 added live, keep/1 untouched.
func seedRestore(t *testing.T, e *env) (app, snapshotID string) {
	t.Helper()
	ctx := context.Background()
	app = e.app("com.example.restore")
	e.kv(app, "a/1", map[string]any{"v": 1})
	e.kv(app, "b/1", map[string]any{"v": 1})
	e.kv(app, "keep/1", map[string]any{"v": 9})
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	e.kv(app, "a/1", map[string]any{"v": 2})
	live, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.Delete(ctx, "b/1"); err != nil {
		t.Fatal(err)
	}
	e.kv(app, "new/1", map[string]any{"v": 3})
	return app, snap.ID
}

func TestPlanRestoreReportsConflicts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)

	plan, err := e.svc.PlanRestore(ctx, snapID, nil)
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	if plan.SnapshotID != snapID || plan.AppID != app {
		t.Fatalf("plan identity = %+v", plan)
	}
	if plan.WouldWrite != 2 {
		t.Fatalf("WouldWrite = %d, want 2 (a/1 replaced, b/1 re-added)", plan.WouldWrite)
	}
	if plan.WouldDelete != 1 {
		t.Fatalf("WouldDelete = %d, want 1 (new/1)", plan.WouldDelete)
	}
	if len(plan.Conflicts) != 1 || plan.Conflicts[0].Key != "a/1" {
		t.Fatalf("conflicts = %+v", plan.Conflicts)
	}
	if !strings.Contains(string(plan.Conflicts[0].Current), "2") ||
		!strings.Contains(string(plan.Conflicts[0].Snapshot), "1") {
		t.Fatalf("conflict payload = %+v", plan.Conflicts[0])
	}
	if plan.PreRestoreBackup != "" {
		t.Fatalf("dry run recorded a pre-restore backup: %+v", plan)
	}
	got := e.readKV(app)
	if got["a/1"] != `{"v":2}` || got["new/1"] == "" {
		t.Fatalf("live data changed during a dry run: %v", got)
	}
}

func TestPlanRestoreHonoursKeySelection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, snapID := seedRestore(t, e)

	plan, err := e.svc.PlanRestore(ctx, snapID, []string{"a/*"})
	if err != nil {
		t.Fatalf("PlanRestore prefix: %v", err)
	}
	if plan.WouldWrite != 1 || plan.WouldDelete != 0 || len(plan.Conflicts) != 1 {
		t.Fatalf("prefix plan = %+v", plan)
	}
	if plan, err = e.svc.PlanRestore(ctx, snapID, []string{"keep/1"}); err != nil {
		t.Fatalf("PlanRestore exact: %v", err)
	}
	if plan.WouldWrite != 0 || plan.WouldDelete != 0 || len(plan.Conflicts) != 0 {
		t.Fatalf("unchanged key plan = %+v", plan)
	}
	if plan, err = e.svc.PlanRestore(ctx, snapID, []string{"a/1", "b/1"}); err != nil {
		t.Fatalf("PlanRestore two keys: %v", err)
	}
	if plan.WouldWrite != 2 || plan.WouldDelete != 0 {
		t.Fatalf("two-key plan = %+v", plan)
	}
	if _, err := e.svc.PlanRestore(ctx, snapID, []string{"a?1"}); err == nil {
		t.Fatal("an unsupported wildcard was accepted")
	}
	if _, err := e.svc.PlanRestore(ctx, snapID, []string{"  "}); err == nil {
		t.Fatal("an empty selected key was accepted")
	}
}

func TestRestoreRequiresConfirmAndBacksUpFirst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)

	if _, err := e.svc.Restore(ctx, snapID, nil, false, "tester"); err == nil {
		t.Fatal("Restore ran without confirm=true")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("unconfirmed error = %v", err)
	}
	if _, err := e.svc.Restore(ctx, snapID, nil, true, ""); err == nil {
		t.Fatal("Restore accepted an empty actor")
	}
	before, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.Restore(ctx, snapID, []string{"a/*"}, true, "tester")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if plan.PreRestoreBackup == "" {
		t.Fatal("restore recorded no pre-restore backup")
	}
	after, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("snapshot count went %d -> %d, want exactly one pre-restore snapshot", len(before), len(after))
	}
	if after[0].ID != plan.PreRestoreBackup {
		t.Fatalf("newest snapshot is %s, want the pre-restore backup %s", after[0].ID, plan.PreRestoreBackup)
	}
	pre, err := e.svc.Get(ctx, plan.PreRestoreBackup)
	if err != nil {
		t.Fatal(err)
	}
	dir, path, err := e.svc.payloadFile(ctx, pre)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if got := backupKV(t, ctx, path); got["a/1"] != `{"v":2}` {
		t.Fatalf("pre-restore backup holds %v for a/1, want the value the restore overwrote", got["a/1"])
	}

	// Only the selected key was written back.
	live := e.readKV(app)
	if live["a/1"] != `{"v":1}` {
		t.Fatalf("a/1 after restore = %s, want the snapshot value", live["a/1"])
	}
	if live["b/1"] != "" {
		t.Fatalf("b/1 was restored although it was not selected: %v", live)
	}
	if live["new/1"] == "" {
		t.Fatalf("new/1 was deleted although it was outside the selection: %v", live)
	}

	// A backup.restore audit event names the restored snapshot and the pre-restore backup.
	var (
		outcome     string
		target      string
		contextJSON string
	)
	err = e.db.QueryRow(`SELECT outcome, target, context FROM audit_events WHERE action = 'backup.restore'`).
		Scan(&outcome, &target, &contextJSON)
	if err != nil {
		t.Fatalf("no backup.restore audit event: %v", err)
	}
	if outcome != "ok" || target != snapID {
		t.Fatalf("audit event = %s / %s", outcome, target)
	}
	// The audit layer redacts id-shaped values, so assert the fields, not their contents.
	for _, want := range []string{`"preRestoreBackup"`, `"written"`, `"appId"`} {
		if !strings.Contains(contextJSON, want) {
			t.Fatalf("audit context %s lacks %s", contextJSON, want)
		}
	}
}

func TestRestoreAllKeysWritesAndDeletes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)

	if _, err := e.svc.Restore(ctx, snapID, nil, true, "tester"); err != nil {
		t.Fatalf("Restore all: %v", err)
	}
	got := e.readKV(app)
	if got["a/1"] != `{"v":1}` || got["b/1"] != `{"v":1}` || got["keep/1"] != `{"v":9}` {
		t.Fatalf("live namespace after full restore = %v", got)
	}
	if _, ok := got["new/1"]; ok {
		t.Fatalf("new/1 survived a full restore: %v", got)
	}
	plan, err := e.svc.PlanRestore(ctx, snapID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.WouldWrite != 0 || plan.WouldDelete != 0 || len(plan.Conflicts) != 0 {
		t.Fatalf("planning the same snapshot again is not a no-op: %+v", plan)
	}
}

func TestRestoreRejectsConfigSnapshotsAndUnknownIDs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.kind")
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PlanRestore(ctx, cfg.ID, nil); err == nil {
		t.Fatal("a config export was accepted for restore")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("kind error = %v", err)
	}
	if _, err := e.svc.PlanRestore(ctx, "nope", nil); err == nil {
		t.Fatal("an unknown snapshot id was accepted")
	}
	if _, err := e.svc.Restore(ctx, cfg.ID, nil, true, "tester"); err == nil {
		t.Fatal("Restore accepted a config export")
	}
}

func TestRestoreTouchesNoOtherTable(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)
	e.grant(app, "storage.kv", "allow", true)
	e.secret("api-token", "marker-vault-value-0001")
	e.appConfig(app, `{"theme":"dark"}`)

	counts := func() (grants, revoked, secrets, configs, jobs int64) {
		t.Helper()
		query := func(q string, args ...any) int64 {
			var n int64
			if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		return query(`SELECT count(*) FROM grants`),
			query(`SELECT count(*) FROM grants WHERE revoked_at IS NOT NULL`),
			query(`SELECT count(*) FROM secrets`),
			query(`SELECT count(*) FROM app_configs`),
			query(`SELECT count(*) FROM jobs`)
	}
	g0, r0, s0, c0, j0 := counts()
	beforeAudit, err := countAudit(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.Restore(ctx, snapID, nil, true, "tester"); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	g1, r1, s1, c1, j1 := counts()
	if g0 != g1 || r0 != r1 || s0 != s1 || c0 != c1 || j0 != j1 {
		t.Fatalf("restore changed control tables: grants %d->%d revoked %d->%d secrets %d->%d configs %d->%d jobs %d->%d",
			g0, g1, r0, r1, s0, s1, c0, c1, j0, j1)
	}
	if r0 != 1 {
		t.Fatalf("test fixture lost its revoked grant")
	}
	afterAudit, err := countAudit(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	// One restore appends exactly two events: backup.create (pre-restore) and backup.restore.
	if afterAudit-beforeAudit != 2 {
		t.Fatalf("audit grew by %d events, want 2", afterAudit-beforeAudit)
	}
}

func countAudit(ctx context.Context, db *sql.DB) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events`).Scan(&n)
	return n, err
}

func TestPruneKeepsRecentAndPinned(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.retention")
	type rec struct {
		id   string
		hash string
	}
	recs := make([]rec, 0, 13)
	for i := 0; i < 13; i++ {
		e.kv(app, "k", map[string]any{"i": i})
		snap, err := e.svc.CreateData(ctx, app, "tester", false)
		if err != nil {
			t.Fatalf("snapshot %d: %v", i, err)
		}
		recs = append(recs, rec{id: snap.ID, hash: snap.ObjectHash})
		e.clk.Advance(time.Minute)
	}
	if err := e.svc.SetPinned(ctx, recs[0].id, true); err != nil {
		t.Fatal(err)
	}

	dry, err := e.svc.Prune(ctx, app, true)
	if err != nil {
		t.Fatalf("Prune dry run: %v", err)
	}
	want := []string{recs[2].id, recs[1].id} // keep the 10 newest; the oldest survives because it is pinned
	if !slices.Equal(dry, want) {
		t.Fatalf("dry run would remove %v, want %v", dry, want)
	}
	if list, err := e.svc.List(ctx, app); err != nil || len(list) != 13 {
		t.Fatalf("dry run changed the list: %d snapshots", len(list))
	}

	gone, err := e.svc.Prune(ctx, app, false)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if !slices.Equal(gone, want) {
		t.Fatalf("prune removed %v, want %v", gone, want)
	}
	list, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 11 {
		t.Fatalf("%d snapshots left, want 11", len(list))
	}
	if pinned, err := e.svc.Get(ctx, recs[0].id); err != nil || !pinned.Pinned {
		t.Fatalf("pinned snapshot did not survive: %v / %v", pinned, err)
	}
	if _, err := e.svc.Get(ctx, recs[1].id); err == nil {
		t.Fatal("pruned snapshot row is still there")
	}
	// A pruned object's reference is released, so GC can reclaim it; the kept one stays referenced.
	if n, err := e.objs.Refcount(ctx, recs[1].hash); err != nil {
		t.Fatalf("refcount of a pruned object: %v", err)
	} else if n != 0 {
		t.Fatalf("pruned object still has refcount %d", n)
	}
	if n, err := e.objs.Refcount(ctx, recs[12].hash); err != nil {
		t.Fatalf("refcount of a kept object: %v", err)
	} else if n != 1 {
		t.Fatalf("kept object refcount = %d, want 1", n)
	}
	// Nothing left to prune now.
	if again, err := e.svc.Prune(ctx, app, false); err != nil || len(again) != 0 {
		t.Fatalf("second prune = %v / %v", again, err)
	}
}

func TestPruneRequiresAnAppAndKeepAtLeastOne(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.Prune(ctx, "not-a-uuid", true); err == nil {
		t.Fatal("Prune accepted a non-UUID app id")
	}
	if _, err := New(Options{
		DB: e.db, Objects: e.objs, Apps: e.apps, Audit: newAudit(e), Keys: e.keys,
	}); err != nil {
		t.Fatalf("omitted Keep should mean the default, got %v", err)
	}
	if _, err := New(Options{
		DB: e.db, Objects: e.objs, Apps: e.apps, Audit: newAudit(e), Keys: e.keys, Keep: -1,
	}); err == nil {
		t.Fatal("Keep < 1 was accepted: the sole recovery version could be deleted")
	}
}

func TestRestorePlanJSONShape(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, snapID := seedRestore(t, e)
	plan, err := e.svc.PlanRestore(ctx, snapID, []string{"a/*"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"snapshotId"`, `"appId"`, `"conflicts"`, `"wouldWrite":1`, `"wouldDelete":0`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("plan JSON %s lacks %s", b, want)
		}
	}
}
