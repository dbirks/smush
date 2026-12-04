package snapshots

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
)

// TestRestoreAbortsWhenDataChangedAfterBackup (M4-006) exercises the exact boundary the review
// names: a write that lands after the pre-restore backup must abort the apply with a conflict,
// leave the live namespace untouched, and survive; a fresh pre-restore backup then lets the same
// restore through without losing that write.
func TestRestoreAbortsWhenDataChangedAfterBackup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, _ := seedRestore(t, e)
	live, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-restore backup of the current live state (a/1=v2, new/1, keep/1).
	pre, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("pre-restore backup: %v", err)
	}
	wantRev := strAny(pre.Manifest["kvRevision"])
	if wantRev == "" {
		t.Fatal("pre-restore backup recorded no kv revision")
	}

	// The boundary: a write lands after the backup, then the apply runs against the stale revision.
	e.kv(app, "late/1", map[string]any{"v": 99})
	puts := []appdata.Entry{{Key: "a/1", Value: json.RawMessage(`{"v":1}`)}}
	if _, _, err := live.ApplyIfRevision(ctx, puts, []string{"new/1"}, wantRev); err == nil {
		t.Fatal("apply accepted a stale revision")
	} else if p := asProblem(err); p.Code != "CONFLICT" {
		t.Fatalf("stale revision error = %v (want CONFLICT)", err)
	}
	// Nothing was applied: a/1 keeps its live value, new/1 was not deleted, the late write survives.
	got := e.readKV(app)
	if got["a/1"] != `{"v":2}` {
		t.Fatalf("aborted apply still wrote a/1 = %s", got["a/1"])
	}
	if _, ok := got["new/1"]; !ok {
		t.Fatalf("aborted apply still deleted new/1: %v", got)
	}
	if got["late/1"] != `{"v":99}` {
		t.Fatalf("late write lost: %v", got)
	}

	// A fresh pre-restore backup captures the late write; the same apply now goes through.
	pre2, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("second pre-restore backup: %v", err)
	}
	rev2 := strAny(pre2.Manifest["kvRevision"])
	if rev2 == "" || rev2 == wantRev {
		t.Fatalf("fresh revision = %q, want a new digest (old %q)", rev2, wantRev)
	}
	written, deleted, err := live.ApplyIfRevision(ctx, puts, []string{"new/1"}, rev2)
	if err != nil || written != 1 || deleted != 1 {
		t.Fatalf("apply with fresh revision = %v / %d / %d", err, written, deleted)
	}
	got = e.readKV(app)
	if got["a/1"] != `{"v":1}` || got["new/1"] != "" {
		t.Fatalf("restored state = %v", got)
	}
	if got["late/1"] != `{"v":99}` {
		t.Fatalf("concurrent write lost after the guarded restore: %v", got)
	}
}

// hammerN parses a writer's {"n":N} value (0 when the key is absent).
func hammerN(t *testing.T, raw string) int64 {
	t.Helper()
	if raw == "" {
		return 0
	}
	var v struct {
		N int64 `json:"n"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("hammer value %q: %v", raw, err)
	}
	return v.N
}

// TestRestoreUnderConcurrentWriter (M4-006) is the no-loss property under a live writer: while the
// writer is active the revision guard either lets the restore through or aborts it with a clean
// conflict (never a partial write); once the writer quiesces the restore succeeds, and the final
// state plus the pre-restore backup account for every committed write.
func TestRestoreUnderConcurrentWriter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)
	db, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var failed atomic.Bool
	var committed atomic.Int64
	const total = 2000
	go func() {
		defer close(done)
		for i := int64(1); i <= total; i++ {
			if err := db.Set(ctx, "hammer", json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
				failed.Store(true)
				t.Errorf("writer: %v", err)
				return
			}
			committed.Store(i)
			time.Sleep(100 * time.Microsecond)
		}
	}()

	var (
		plan      *RestorePlan
		rerr      error
		conflicts int
	)
	for attempt := 0; attempt < 300; attempt++ {
		plan, rerr = e.svc.Restore(ctx, snapID, []string{"a/*"}, true, "tester")
		if rerr == nil {
			break
		}
		if p := asProblem(rerr); p.Code != "CONFLICT" {
			t.Fatalf("unexpected restore error %v (want CONFLICT while the writer is active)", rerr)
		}
		conflicts++
	}
	<-done
	if failed.Load() {
		t.Fatal("the concurrent writer failed; the race test is invalid")
	}
	// A late attempt can conflict because its pre-restore backup was taken while the writer's
	// final writes were still landing. Now that the writer is confirmed done, retry until clean.
	for i := 0; rerr != nil && i < 20; i++ {
		plan, rerr = e.svc.Restore(ctx, snapID, []string{"a/*"}, true, "tester")
		if rerr != nil && asProblem(rerr).Code != "CONFLICT" {
			t.Fatalf("unexpected restore error %v (want CONFLICT)", rerr)
		}
	}
	if rerr != nil {
		t.Fatalf("restore never succeeded after the writer quiesced (%d conflicts): %v", conflicts, rerr)
	}

	// The selected key holds the snapshot value.
	got := e.readKV(app)
	if got["a/1"] != `{"v":1}` {
		t.Fatalf("a/1 after the racing restore = %s", got["a/1"])
	}
	// Nothing the writer committed is lost: the final live value is the writer's last write.
	if n := hammerN(t, got["hammer"]); n != committed.Load() {
		t.Fatalf("live hammer = %d, the writer committed %d", n, committed.Load())
	}
	// The pre-restore backup of the successful restore saw a value no newer than the final one.
	pre, err := e.svc.Get(ctx, plan.PreRestoreBackup)
	if err != nil {
		t.Fatal(err)
	}
	dir, path, err := e.svc.payloadFile(ctx, pre)
	if err != nil {
		t.Fatalf("payload of the pre-restore backup: %v", err)
	}
	defer os.RemoveAll(dir)
	bk := backupKV(t, ctx, path)
	if bkN := hammerN(t, bk["hammer"]); bkN > committed.Load() {
		t.Fatalf("pre-restore backup holds hammer n=%d, ahead of the final n=%d", bkN, committed.Load())
	}
	t.Logf("restore succeeded after %d guarded conflict(s)", conflicts)
}
