package snapshots

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dbirks/smush/internal/appdata"
)

// TestRestoreAbortsWhenDataChangedBetweenPlanningAndBackup (RR5-003): the live namespace
// initially equals the selected snapshot, so the plan derives nothing. A write that lands after
// planning but before the pre-restore backup must abort the restore with a conflict and leave
// the new value in place, not report success over it.
func TestRestoreAbortsWhenDataChangedBetweenPlanningAndBackup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.planwindow")
	e.kv(app, "a/1", map[string]any{"v": 1})
	e.kv(app, "b/1", map[string]any{"v": 2})
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}

	restoreBeforeBackupHook = func(ctx context.Context, live *appdata.DB) error {
		return live.Set(ctx, "a/1", json.RawMessage(`{"v":99}`))
	}
	t.Cleanup(func() { restoreBeforeBackupHook = nil })

	if _, err := e.svc.Restore(ctx, snap.ID, nil, true, "tester"); err == nil {
		t.Fatal("restore succeeded although the data changed between planning and the pre-restore backup")
	} else if p := asProblem(err); p.Code != "CONFLICT" {
		t.Fatalf("error = %v", err)
	}
	got := e.readKV(app)
	if got["a/1"] != `{"v":99}` {
		t.Fatalf("a/1 = %q, want the new value left in place", got["a/1"])
	}
	if got["b/1"] != `{"v":2}` {
		t.Fatalf("b/1 = %q, want unchanged", got["b/1"])
	}
}

// TestRestoreAbortsWhenWriteLandsBeforeBackup (RR5-003): with a pending put and delete, a write
// in the planning-to-backup window aborts the apply with a conflict; nothing from the plan is
// applied and the new value survives.
func TestRestoreAbortsWhenWriteLandsBeforeBackup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e) // plan holds a put of a/1 and a delete of new/1

	restoreBeforeBackupHook = func(ctx context.Context, live *appdata.DB) error {
		return live.Set(ctx, "a/1", json.RawMessage(`{"v":42}`))
	}
	t.Cleanup(func() { restoreBeforeBackupHook = nil })

	if _, err := e.svc.Restore(ctx, snapID, nil, true, "tester"); err == nil {
		t.Fatal("restore succeeded although the data changed between planning and the pre-restore backup")
	} else if p := asProblem(err); p.Code != "CONFLICT" {
		t.Fatalf("error = %v", err)
	}
	got := e.readKV(app)
	if got["a/1"] != `{"v":42}` {
		t.Fatalf("a/1 = %q, want the new value left in place", got["a/1"])
	}
	if _, ok := got["new/1"]; !ok {
		t.Fatal("new/1 was deleted although the restore aborted")
	}
}
