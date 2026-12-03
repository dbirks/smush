package appconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

// versionSchema is a minimal accepted config schema with one required string property.
var versionSchema = json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)

func newTestApp(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES(?,?,?,?, 'active','now','now')`,
		id, id, id, id)
	if err != nil {
		t.Fatal(err)
	}
}

func newTestDevice(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at)
VALUES(?, 'test', 'test', 'fake-thumbprint', '{}', '1', 'active', 'now')`, id)
	if err != nil {
		t.Fatal(err)
	}
}

// TestConcurrentSetAllocatesDistinctVersions covers M1-R-008: version allocation must not hand the
// same version to two concurrent writers, and must not need the caller to retry.
func TestConcurrentSetAllocatesDistinctVersions(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)

	const writers = 10
	versions := make([]int, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			versions[i], _, errs[i] = s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": fmt.Sprintf("v%d", i)}, "tester", false)
		}(i)
	}
	close(start)
	wg.Wait()

	got := map[int]bool{}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
		if got[versions[i]] {
			t.Fatalf("Set returned version %d twice (all: %v)", versions[i], versions)
		}
		got[versions[i]] = true
	}
	// Re-read the allocated versions from the history: they must be exactly 1..writers, each once.
	h, err := s.History(ctx, "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != writers {
		t.Fatalf("history rows = %d, want %d", len(h), writers)
	}
	stored := map[int]bool{}
	for _, v := range h {
		if stored[v.Version] {
			t.Fatalf("duplicate version %d in history (returned %v)", v.Version, versions)
		}
		stored[v.Version] = true
		if !got[v.Version] {
			t.Fatalf("history version %d was not returned by any writer (returned %v)", v.Version, versions)
		}
	}
	var missing []int
	for i := 1; i <= writers; i++ {
		if !stored[i] {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("missing versions %v (returned %v)", missing, versions)
	}
	for _, v := range h {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM app_configs WHERE app_id='app' AND version=?`, v.Version).Scan(&n); err != nil || n != 1 {
			t.Fatalf("version %d has %d rows (err %v), want 1", v.Version, n, err)
		}
	}
	// latest() must be unambiguous after the concurrent writes.
	eff, _, ver, err := s.Effective(ctx, "app", nil, versionSchema)
	if err != nil || ver != writers {
		t.Fatalf("effective version = %d err %v, want %d", ver, err, writers)
	}
	if _, ok := eff["name"].(string); !ok {
		t.Fatalf("effective values lost the written name: %v", eff)
	}
}

// TestUniqueIndexRejectsDuplicateVersion pins the migration-002 constraint that makes the atomic
// allocation safe: the database, not the caller, is the backstop. App-level rows (device_id NULL)
// and each device row form their own key, but Service.Set always allocates above every row of the
// app, so the history stays strictly increasing across scopes.
func TestUniqueIndexRejectsDuplicateVersion(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	const ins = `INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at) VALUES(?,?,?,?, '{"name":"raw"}','tester','now')`

	mustFail := func(why string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ins, args...); err == nil {
			t.Fatalf("%s: duplicate version accepted", why)
		}
	}
	if _, err := db.Exec(ins, "row-1", "app", nil, 1); err != nil {
		t.Fatal(err)
	}
	mustFail("app-level duplicate", "row-2", "app", nil, 1)
	if _, err := db.Exec(ins, "row-3", "app", "dev", 1); err != nil {
		t.Fatalf("device row at a free scope: %v", err)
	}
	mustFail("device duplicate", "row-4", "app", "dev", 1)

	s := New(db, nil)
	ctx := context.Background()
	device := "dev"
	if n, _, err := s.Set(ctx, "app", &device, versionSchema, map[string]any{"name": "next"}, "tester", false); err != nil || n != 2 {
		t.Fatalf("Set device = %d err %v, want 2", n, err)
	}
	if n, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "app"}, "tester", false); err != nil || n != 3 {
		t.Fatalf("Set app = %d err %v, want 3", n, err)
	}
	if n, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "dry"}, "tester", true); err != nil || n != 4 {
		t.Fatalf("dry run = %d err %v, want 4", n, err)
	}
	h, err := s.History(ctx, "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen []int
	for _, v := range h {
		seen = append(seen, v.Version)
	}
	sort.Ints(seen)
	if len(seen) != 2 || seen[0] != 1 || seen[1] != 3 {
		t.Fatalf("app-level history = %v, want [1 3]", seen)
	}
}

// TestSetRollbackAndDevicePrecedenceStillAllocate covers that moving the allocation into the INSERT
// did not change the observable version sequence for the normal flows.
func TestSetRollbackAndDevicePrecedenceStillAllocate(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	device := "dev"
	if n, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "app"}, "tester", false); err != nil || n != 1 {
		t.Fatalf("app set = %d err %v", n, err)
	}
	if n, _, err := s.Set(ctx, "app", &device, versionSchema, map[string]any{"name": "device"}, "tester", false); err != nil || n != 2 {
		t.Fatalf("device set = %d err %v", n, err)
	}
	if n, err := s.Rollback(ctx, "app", nil, 1, versionSchema, "tester"); err != nil || n != 3 {
		t.Fatalf("rollback = %d err %v", n, err)
	}
	if n, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "x"}, "tester", true); err != nil || n != 4 {
		t.Fatalf("dry run = %d err %v", n, err)
	}
}
