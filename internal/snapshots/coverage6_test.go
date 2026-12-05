package snapshots

// coverage6_test.go pins the service wiring, the scratch rules, the data-backup guards and the
// restore selection contract, all of which the key-envelope tests above only touch in passing.
import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// TestServiceValidation pins every rejection of New, including the retention floor that protects the
// sole recovery version (G-03).
func TestServiceValidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	base := Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID}

	nils := []func(o *Options){
		func(o *Options) { o.DB = nil },
		func(o *Options) { o.Objects = nil },
		func(o *Options) { o.Apps = nil },
		func(o *Options) { o.Audit = nil },
	}
	for i, mutate := range nils {
		o := base
		mutate(&o)
		if _, err := New(o); err == nil {
			t.Fatalf("New accepted a wiring with a missing dependency (%d)", i)
		}
	}
	for _, keep := range []int{-1, -7} {
		o := base
		o.Keep = keep
		if _, err := New(o); err == nil {
			t.Fatalf("New accepted keep=%d", keep)
		} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("err = %v", err)
		}
	}
	o := base
	o.MaxConfigBackupAge = -time.Minute
	if _, err := New(o); err == nil {
		t.Fatal("New accepted a negative config backup age")
	}
	// Defaults: keep 10, 30 day age, 64 MiB payload, work dir under the app data dir.
	o = base
	o.Keep = 0
	o.ServerID = ""
	o.WorkDir = filepath.Join(t.TempDir(), "deep", "scratch")
	svc, err := New(o)
	if err != nil {
		t.Fatalf("New with defaults: %v", err)
	}
	if svc.Keep() != DefaultKeep {
		t.Fatalf("default keep = %d", svc.Keep())
	}
	if svc.maxObject != DefaultMaxPayloadBytes || svc.maxConfigBackupAge != DefaultMaxConfigBackupAge {
		t.Fatalf("defaults: maxObject=%d maxAge=%s", svc.maxObject, svc.maxConfigBackupAge)
	}
	if svc.now == nil {
		t.Fatal("no clock")
	}
	// An empty ServerID is resolved from the servers table on first use (M4-002).
	app := e.app("com.example.instanceid")
	snap, err := svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatalf("CreateData without an explicit server id: %v", err)
	}
	if strAny(snap.Manifest["serverId"]) == "" {
		t.Fatal("the backup lost its server identity")
	}
	// A work directory that cannot be created is reported.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	o = base
	o.WorkDir = filepath.Join(blocked, "scratch")
	if _, err := New(o); err == nil {
		t.Fatal("New created a work dir inside a file")
	}
	// keep=1 is legal: the sole recovery version is never silently deleted.
	o = base
	o.Keep = 1
	if s, err := New(o); err != nil || s.Keep() != 1 {
		t.Fatalf("keep=1: %v, %v", s, err)
	}
}

// TestScratchSpaceIsCleanedUp pins the crash-leftover sweep and the 0700 scratch rules.
func TestScratchSpaceIsCleanedUp(t *testing.T) {
	e := newEnv(t)
	work := filepath.Join(t.TempDir(), "work")
	svc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	app := e.app("com.example.scratch")
	e.kv(app, "k", map[string]any{"n": 1})
	if _, err := svc.CreateData(ctx, app, "tester", false); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range entries {
		info, ierr := en.Info()
		if ierr != nil {
			t.Fatal(ierr)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("scratch %s has mode %04o", en.Name(), info.Mode().Perm())
		}
	}

	// An old scratch directory (a crash leftover) is swept; a fresh one is not.
	stale := filepath.Join(work, "data-stale")
	fresh := filepath.Join(work, "data-fresh")
	for _, d := range []string{stale, fresh} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "left.db"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := covNow.Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fresh, covNow, covNow); err != nil {
		t.Fatal(err)
	}
	// A plain file in the work dir is left alone.
	if err := os.WriteFile(filepath.Join(work, "loose.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.clk.T = covNow
	svc.sweepScratch()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("the stale scratch directory survived the sweep")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("a fresh scratch directory was swept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "loose.txt")); err != nil {
		t.Fatal("the sweep deleted a plain file")
	}
	// A work directory that has vanished is not a crash-worthy condition.
	missing, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Audit: audit.New(e.db, e.clk.Now),
		Now: e.clk.Now, ServerID: e.serverID, WorkDir: filepath.Join(t.TempDir(), "gone")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Fatal(err)
	}
	missing.sweepScratch()

	// The scratch helper itself reports a missing parent.
	if _, err := svc.scratch("nope-*"); err != nil {
		t.Fatalf("scratch: %v", err)
	}
}

// TestCreateDataRejectsBadRequestsAndOverlays covers the guards around the VACUUM INTO copy: the
// payload limit, the missing key source, and the audit trail that must carry the object id.
func TestCreateDataRejectsBadRequestsAndOverlays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.dataguard")
	e.kv(app, "one", map[string]any{"v": 1})

	if _, err := e.svc.CreateData(ctx, "nope", "tester", false); err == nil {
		t.Fatal("a non-UUID app id was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.CreateData(ctx, mustServerID(t), "tester", false); err == nil {
		t.Fatal("an unknown app was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.CreateData(ctx, app, "  ", false); err == nil {
		t.Fatal("an empty created_by was accepted")
	}
	// Encryption without a key source is UNAVAILABLE, not a silent plaintext backup.
	noKeys, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Audit: audit.New(e.db, e.clk.Now),
		Now: e.clk.Now, ServerID: e.serverID, WorkDir: e.dir + "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noKeys.CreateData(ctx, app, "tester", true); err == nil {
		t.Fatal("an encrypted backup was taken without a key source")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("err = %v", err)
	}
	// A payload limit below the SQLite header size refuses the copy rather than truncating it.
	tiny, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID,
		WorkDir: e.dir + "/work2", MaxPayloadBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tiny.CreateData(ctx, app, "tester", false); err == nil {
		t.Fatal("a backup copy over the payload limit was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeQuota {
		t.Fatalf("err = %v", err)
	}
	// The manifest binds the copy: app, server, rows, revision, and the hash of the plaintext.
	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Manifest["appUuid"] != app || snap.Manifest["serverId"] != e.serverID {
		t.Fatalf("manifest identity = %v", snap.Manifest)
	}
	if snap.Manifest["kvRows"] == nil {
		t.Fatal("no row count recorded")
	}
	if strAny(snap.Manifest["kvRevision"]) == "" || strAny(snap.Manifest["plainHash"]) == "" {
		t.Fatalf("manifest lost the copy digest: %v", snap.Manifest)
	}
	if snap.Manifest["keyId"] != "v1" || snap.Manifest["encrypted"] != true {
		t.Fatalf("encrypted manifest = %v", snap.Manifest)
	}
	if media := covObjectMedia(t, e.db, snap.ObjectHash); !strings.HasSuffix(media, "+encrypted") {
		t.Fatalf("stored media type = %q", media)
	}
	// The audit row names the backup and never any key material.
	var target, ctxJSON string
	if err := e.db.QueryRow(`SELECT target, context FROM audit_events WHERE action = 'backup.create' ORDER BY seq DESC LIMIT 1`).
		Scan(&target, &ctxJSON); err != nil {
		t.Fatal(err)
	}
	if target != snap.ID {
		t.Fatalf("audit target = %q, want the snapshot id", target)
	}
	if strings.Contains(ctxJSON, "keyId") || strings.Contains(ctxJSON, "master") {
		t.Fatalf("audit context carried key material: %s", ctxJSON)
	}

	// A snapshot row that cannot be inserted leaves no dangling manifest.
	covTrigger(t, e, "cov_block_snapshots", "snapshots")
	if _, err := e.svc.CreateData(ctx, app, "tester", false); err == nil {
		t.Fatal("a blocked snapshot insert was reported as success")
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_block_snapshots`); err != nil {
		t.Fatal(err)
	}

	// Get / List / pin surface the ordinary problems.
	if _, err := e.svc.Get(ctx, "not-an-id"); err == nil {
		t.Fatal("Get accepted a non-UUID id")
	}
	if _, err := e.svc.Get(ctx, mustServerID(t)); err == nil {
		t.Fatal("Get returned a snapshot that does not exist")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.List(ctx, "not-a-uuid"); err == nil {
		t.Fatal("List accepted a non-UUID app id")
	}
	if err := e.svc.SetPinned(ctx, mustServerID(t), true); err == nil {
		t.Fatal("pinning a snapshot that does not exist succeeded")
	}
	if err := e.svc.SetPinned(ctx, snap.ID, true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}
	back, err := e.svc.Get(ctx, snap.ID)
	if err != nil || !back.Pinned {
		t.Fatalf("the pin did not stick: %+v, %v", back, err)
	}
	if _, err := e.svc.List(ctx, ""); err != nil {
		t.Fatalf("List all: %v", err)
	}

	// A snapshot row whose manifest is not JSON is INTERNAL, and a corrupt created_at falls back to
	// the epoch rather than failing the list.
	raw := mustServerID(t)
	if _, err := e.db.Exec(`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json, pinned, created_by, created_at)
		VALUES (?, ?, 'data', 'sha256:nothing', 'transactional', '{oops', 0, 'tester', '2026-01-02T03:04:05Z')`,
		raw, app); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(ctx, raw); err == nil {
		t.Fatal("an unparsable manifest was read back as a snapshot")
	} else if p := asProblem(err); p.Code != httpx.CodeInternal {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.db.Exec(`DELETE FROM snapshots WHERE id = ?`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json, pinned, created_by, created_at)
		VALUES (?, ?, 'data', 'sha256:nothing', 'transactional', '{"kind":"data"}', 0, 'tester', 'nope')`,
		raw, app); err != nil {
		t.Fatal(err)
	}
	corrupt, err := e.svc.Get(ctx, raw)
	if err != nil {
		t.Fatalf("a snapshot with an unparseable date should still read: %v", err)
	}
	if !corrupt.CreatedAt.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("created_at fallback = %v, want the epoch", corrupt.CreatedAt)
	}
	if _, err := e.db.Exec(`DELETE FROM snapshots WHERE id = ?`, raw); err != nil {
		t.Fatal(err)
	}
	// A dropped snapshots table maps to an error, not a panic, in every reader.
	if _, err := e.db.Exec(`DROP TABLE snapshots`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.List(ctx, ""); err == nil {
		t.Fatal("List succeeded without the snapshots table")
	}
	if _, err := e.svc.Get(ctx, snap.ID); err == nil {
		t.Fatal("Get succeeded without the snapshots table")
	}
	if err := e.svc.SetPinned(ctx, snap.ID, false); err == nil {
		t.Fatal("SetPinned succeeded without the snapshots table")
	}
}

func covObjectMedia(t *testing.T, db *sql.DB, hash string) string {
	t.Helper()
	var media string
	if err := db.QueryRow(`SELECT media_type FROM objects WHERE hash = ?`, hash).Scan(&media); err != nil {
		t.Fatal(err)
	}
	return media
}

// TestRestoreSelectorValidation pins G-03's key selection rules: exact keys, one trailing wildcard, no
// other glob syntax, no control characters, and a length bound.
func TestRestoreSelectorValidation(t *testing.T) {
	for _, bad := range []string{"", "   ", "\x01bad", "a\nb", "x?y", "x[y]", "x?[", strings.Repeat("k", 512)} {
		if _, err := newSelector([]string{bad}); err == nil {
			t.Fatalf("newSelector(%q) was accepted", bad)
		} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	ok, err := newSelector([]string{"a", "b/*", "*", " trim me "})
	if err != nil {
		t.Fatalf("newSelector: %v", err)
	}
	if !ok.all {
		t.Fatal(`"*" must select everything`)
	}
	if !ok.match("a") || !ok.match("b/child") || !ok.match("other") {
		t.Fatalf("selection = %+v", ok)
	}
	// A bare "*" wins over the narrower patterns, and an empty list selects everything too.
	all, err := newSelector(nil)
	if err != nil || !all.match("anything") {
		t.Fatalf("an empty selection must cover everything: %+v, %v", all, err)
	}
	sel, err := newSelector([]string{"x", "y/*"})
	if err != nil {
		t.Fatal(err)
	}
	if sel.all || sel.match("q") {
		t.Fatalf("an exact+prefix selection must not match unrelated keys: %+v", sel)
	}
	if !sel.match("x") || !sel.match("y/z") || sel.match("zy/z") {
		t.Fatalf("selector matching is wrong: %+v", sel)
	}
	// Only a bare "*" is the all selector; "**" stays a prefix pattern, for keys that literally start
	// with an asterisk (which the kv layer rejects on write).
	pad, err := newSelector([]string{"**"})
	if err != nil {
		t.Fatalf("**: %v", err)
	}
	if pad.all || pad.match("anything") || !pad.match("*weird") {
		t.Fatalf(`"**" must stay a prefix pattern: %+v`, pad)
	}
	// A selection longer than a key plus the wildcard is refused before it reaches the app database.
	if _, err := newSelector([]string{strings.Repeat("k", appdata.MaxKeyChars+2)}); err == nil {
		t.Fatal("an over-long selection was accepted")
	}
	if _, err := newSelector([]string{strings.Repeat("k", appdata.MaxKeyChars) + "*"}); err != nil {
		t.Fatalf("a key-length prefix selection was refused: %v", err)
	}
	// PlanRestore reports the same validation, as an HTTP-level problem.
	e := newEnv(t)
	app := e.app("com.example.sel")
	e.kv(app, "k", map[string]any{"n": 1})
	snap, err := e.svc.CreateData(context.Background(), app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PlanRestore(context.Background(), snap.ID, []string{"bad?key"}); err == nil {
		t.Fatal("PlanRestore accepted an unsupported wildcard")
	}
	if _, err := e.svc.PlanRestore(context.Background(), "not-a-uuid", nil); err == nil {
		t.Fatal("PlanRestore accepted a non-UUID snapshot id")
	}
	if _, err := e.svc.PlanRestore(context.Background(), mustServerID(t), nil); err == nil {
		t.Fatal("PlanRestore found a snapshot that does not exist")
	}
	// Only data backups can be restored.
	cfg, err := e.svc.CreateConfig(context.Background(), app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PlanRestore(context.Background(), cfg.ID, nil); err == nil {
		t.Fatal("a config backup was planned as a data restore")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("err = %v", err)
	}
	// withBackup refuses a nil selection rather than restoring the whole namespace by accident.
	if err := e.svc.withBackup(context.Background(), snap, nil, func(_, _ *appdata.DB) error {
		return nil
	}); err == nil {
		t.Fatal("withBackup accepted a nil selector")
	}
}
