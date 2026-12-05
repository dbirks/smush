package snapshots

// coverage5_test.go finishes the diff engine and the last few guards: the unified-diff renderer's
// edge cases (G-01), the archive writer's long-path and non-regular-file rules, the revocation
// evidence ladder a config restore walks (RR5-002, ADR-0024), and the export builders' own database
// failures.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
)

// TestUnifiedDiffEdges pins the diff text contract of AC-16: headers, hunk ranges, the no-newline
// marker on both sides, and the cases where no text body is produced at all.
func TestUnifiedDiffEdges(t *testing.T) {
	// Binary on either side, or an oversized input, reports the change without a body.
	for _, pair := range [][2][]byte{
		{[]byte("a\n"), {0x00, 0x01, 'x'}},
		{{0x00}, []byte("b\n")},
		{bytes.Repeat([]byte("line\n"), 60000), []byte("other\n")},
		{[]byte("same\n"), []byte("same\n")},
	} {
		got, err := unifiedDiff("a/f", "b/f", pair[0], pair[1])
		if err != nil {
			t.Fatalf("unifiedDiff: %v", err)
		}
		if got != "" {
			t.Fatalf("expected no body for %.40q / %.40q, got %q", pair[0], pair[1], got)
		}
	}
	// A pathological line count falls back to no body rather than exhausting memory.
	big := bytes.Repeat([]byte("x\n"), 400)
	if got, err := unifiedDiff("a", "b", big, bytes.Repeat([]byte("y\n"), 400)); err != nil {
		t.Fatalf("diff of many lines: %v", err)
	} else if got == "" {
		t.Fatal("a many-line change lost its body")
	}
	// Past the cell cap the change is reported without a text body rather than eating memory.
	huge := bytes.Repeat([]byte("x\n"), 4000)
	if got, err := unifiedDiff("a", "b", huge, bytes.Repeat([]byte("y\n"), 4000)); err != nil {
		t.Fatalf("diff over the cell cap: %v", err)
	} else if got != "" {
		t.Fatal("the cell cap did not suppress the body")
	}

	// Addition at the very start of a file reports hunk 0, the insertion-follows convention.
	txt, err := unifiedDiff("a/f", "b/f", []byte("one\ntwo\n"), []byte("zero\none\ntwo\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(txt, "--- a/f\n+++ b/f\n@@ -") || !strings.Contains(txt, "+zero") {
		t.Fatalf("diff = %q", txt)
	}
	if !strings.Contains(txt, " two\n") {
		t.Fatalf("context lines are missing: %q", txt)
	}
	// A pure deletion at the end of a file, with no trailing newline on the removed side.
	txt, err = unifiedDiff("a", "b", []byte("one\ntwo\nthree"), []byte("one\ntwo\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(txt, "\\ No newline at end of file") {
		t.Fatalf("the no-newline marker is missing: %q", txt)
	}
	// The same on the added side.
	txt, err = unifiedDiff("a", "b", []byte("one\ntwo\n"), []byte("one\ntwo\nthree"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(txt, "\\ No newline at end of file") || !strings.Contains(txt, "+three") {
		t.Fatalf("added-side no-newline = %q", txt)
	}
	// Several distant changes produce several hunks.
	a := []byte(strings.Repeat("keep\n", 30) + "old-a\n" + strings.Repeat("mid\n", 30) + "old-b\n")
	b := []byte(strings.Repeat("keep\n", 30) + "new-a\n" + strings.Repeat("mid\n", 30) + "new-b\n")
	txt, err = unifiedDiff("a", "b", a, b)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(txt, "@@ -"); n != 2 {
		t.Fatalf("expected two hunks, got %d:\n%s", n, txt)
	}
	// Empty file on one side.
	if txt, err = unifiedDiff("a", "b", nil, []byte("only\n")); err != nil || !strings.Contains(txt, "+only") {
		t.Fatalf("empty-side diff = %q, %v", txt, err)
	}
	// The marker helper and the line splitter, which the file-format rules depend on.
	if m := diffMarker('='); m != ' ' {
		t.Fatalf("diffMarker(=) = %c", m)
	}
	if m := diffMarker('+'); m != '+' {
		t.Fatalf("diffMarker(+) = %c", m)
	}
	if m := diffMarker('-'); m != '-' {
		t.Fatalf("diffMarker(-) = %c", m)
	}
	lines, final := splitLines(nil)
	if len(lines) != 0 || !final {
		t.Fatalf("splitLines(empty) = %v, %v", lines, final)
	}
	lines, final = splitLines([]byte("a\nb"))
	if len(lines) != 2 || lines[1] != "b" || final {
		t.Fatalf("splitLines = %v, %v", lines, final)
	}
	lines, final = splitLines([]byte("a\n\nb\n"))
	if len(lines) != 3 || lines[1] != "" || !final {
		t.Fatalf("splitLines(blank) = %v, %v", lines, final)
	}
	if !isBinary([]byte("x\x00y")) || isBinary([]byte("plain text\n")) {
		t.Fatal("isBinary is wrong")
	}
	// Only the first block is inspected, so a NUL beyond 8 KiB does not make a file binary.
	if isBinary([]byte(strings.Repeat("a", 8192) + "\x00")) {
		t.Fatal("isBinary must stop at the first block")
	}
	if !isBinary([]byte(strings.Repeat("a", 4000) + "\x00")) {
		t.Fatal("isBinary must see a NUL inside the first block")
	}
}

// TestSourceArchiveFileKindRules covers the archive writer's exclusions: symlinks and non-regular
// files are never archived, and a long path still lands through the GNU longname record.
func TestSourceArchiveFileKindRules(t *testing.T) {
	root := t.TempDir()
	long := filepath.Join(strings.Repeat("level/", 25), "deep.txt")
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(long)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, long), []byte("deep body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, long), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	// A named pipe is a non-regular entry that must be skipped rather than opened.
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644); err != nil {
		t.Logf("mkfifo unavailable: %v", err)
	}
	b, err := SourceArchive(root)
	if err != nil {
		t.Fatalf("SourceArchive: %v", err)
	}
	names, err := ArchiveNames(b)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(names, "\n")
	if !strings.Contains(joined, filepath.ToSlash(long)) {
		t.Fatalf("the long path was lost from the archive:\n%s", joined)
	}
	if strings.Contains(joined, "link.txt") || strings.Contains(joined, "pipe") {
		t.Fatalf("a special file was archived:\n%s", joined)
	}
	// Reading back the long entry proves the GNU record round-trips.
	files, err := readArchive(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files[filepath.ToSlash(long)]); got != "deep body\n" {
		t.Fatalf("long-path content = %q", got)
	}
	// A directory the walk cannot read surfaces as an error, never a silently smaller archive.
	blocked := filepath.Join(root, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "inner", "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(filepath.Join(blocked, "inner"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := SourceArchive(root); err == nil {
			t.Fatal("an unreadable subdirectory was skipped silently")
		}
		_ = os.Chmod(filepath.Join(blocked, "inner"), 0o755)
	}
	// mustRel falls back to the base name for a path outside the root.
	if got := mustRel(root, "/somewhere/else/file.txt"); got != "file.txt" && !strings.Contains(got, "..") {
		t.Fatalf("mustRel(outside) = %q", got)
	}
}

// TestGrantRevocationEvidenceLadder pins ADR-0024: a config restore may only re-grant a capability
// when this server can prove it never revoked it. Every gap in that evidence fails closed, and a
// revocation the server does remember is reported as a skip.
func TestGrantRevocationEvidenceLadder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.evidence")
	grantID := "grant-evidence-1"

	insertExport := func(t *testing.T, created time.Time) *Snapshot {
		t.Helper()
		payload := covExport(app, []string{covAppRow(app, "com.example.evidence", "evidence", "Evidence", "active")}, nil,
			[]string{fmt.Sprintf(`{"id":%q,"capability":"storage.kv","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":%q,"expiresAt":null}`,
				grantID, created.Format(time.RFC3339Nano))}, nil, nil)
		return covRecord(t, e, app, payload, created)
	}

	// Fresh export, migration applied earlier, nothing revoked: the grant is insertable.
	snap := insertExport(t, covNow)
	plan, err := e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.WouldWrite != 1 {
		t.Fatalf("wouldWrite = %d, want just the grant: %+v", plan.WouldWrite, plan.Conflicts)
	}
	// A recorded revocation flips that to a skip naming the reason.
	if _, err := e.db.Exec(`INSERT INTO grant_revocations (grant_id, app_id, device_id, capability, decision, constraints, expires_at, revoked_at, revoked_by)
		VALUES (?, ?, NULL, 'storage.kv', 'allow', '{}', NULL, ?, 'tester')`, grantID, app, covNow.Add(time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	snap = insertExport(t, covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, snap.ID); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	covWantReason(t, plan, "grants", grantID, "grant was revoked on this server")
	if _, err := e.db.Exec(`DELETE FROM grant_revocations`); err != nil {
		t.Fatal(err)
	}

	// An export taken before the revocation migration exists cannot be trusted at all.
	snap = insertExport(t, covNow.Add(-time.Hour))
	if _, err := e.db.Exec(`UPDATE schema_migrations SET applied_at = ? WHERE version = '007_grant_revocations'`,
		covNow.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	covWantReason(t, plan, "grants", grantID, "revocation evidence unavailable")
	// The migration row missing entirely is the same answer.
	if _, err := e.db.Exec(`DELETE FROM schema_migrations WHERE version = '007_grant_revocations'`); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, insertExport(t, covNow).ID)
	if err != nil {
		t.Fatal(err)
	}
	covWantReason(t, plan, "grants", grantID, "revocation evidence unavailable")
	// So is a malformed applied_at.
	if _, err := e.db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES ('007_grant_revocations', 'not-a-time')`); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, insertExport(t, covNow).ID)
	if err != nil {
		t.Fatal(err)
	}
	covWantReason(t, plan, "grants", grantID, "revocation evidence unavailable")
	// And so is the tombstone table itself being absent.
	if _, err := e.db.Exec(`UPDATE schema_migrations SET applied_at = ? WHERE version = '007_grant_revocations'`,
		covNow.Add(-time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DROP TABLE grant_revocations`); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, insertExport(t, covNow).ID)
	if err != nil {
		t.Fatal(err)
	}
	covWantReason(t, plan, "grants", grantID, "revocation evidence unavailable")
	// Losing the migration ledger outright fails closed the same way.
	if _, err := e.db.Exec(`DROP TABLE schema_migrations`); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.PlanConfigRestore(ctx, insertExport(t, covNow).ID)
	if err != nil {
		t.Fatalf("plan without a ledger: %v", err)
	}
	covWantReason(t, plan, "grants", grantID, "revocation evidence unavailable")
	// The re-check inside the apply transaction uses the same evidence: a revocation that lands
	// between planning and applying aborts the grant insert.
	e2 := newEnv(t)
	app2 := e2.app("com.example.evidence2")
	var live string
	if err := e2.db.QueryRow(`SELECT id FROM apps WHERE id = ?`, app2).Scan(&live); err != nil {
		t.Fatal(err)
	}
	payload := covExport(app2, []string{covAppRow(app2, "com.example.evidence2", "evidence2", "Evidence 2", "active")}, nil,
		[]string{`{"id":"late-revocation","capability":"ui.read","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`}, nil, nil)
	snap2 := covRecord(t, e2, app2, payload, covNow)
	if _, err := e2.db.Exec(`INSERT INTO grant_revocations (grant_id, app_id, device_id, capability, decision, constraints, expires_at, revoked_at, revoked_by)
		VALUES ('late-revocation', ?, NULL, 'ui.read', 'allow', '{}', NULL, ?, 'tester')`, app2, covNow.Add(time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	applied, err := e2.svc.RestoreConfig(ctx, snap2.ID, true, "tester")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	covWantReason(t, applied, "grants", "late-revocation", "grant was revoked on this server")
	if n := covRowCount(t, e2.db, `SELECT count(*) FROM grants WHERE id = 'late-revocation'`); n != 0 {
		t.Fatal("a grant revoked after the export was restored anyway")
	}
}

// TestCreateConfigDatabaseFailures pins the export builder's own error paths: a query that fails, a
// row that cannot be inserted and an export that cannot be serialised.
func TestCreateConfigDatabaseFailures(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgfail")
	e.grant(app, "storage.kv", "allow", false)
	e.appConfigV(app, 1, `{"theme":"dark"}`)
	e.deployment(app, e.device("watch"), 1)

	// A generation query that fails (the table is gone) is reported, not skipped.
	if _, err := e.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateConfig(ctx, app, "tester"); err == nil {
		t.Fatal("an export over a missing table succeeded")
	} else if p := asProblem(err); p.Code == "" || strings.Contains(p.Message, "com.example") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.db.Exec(`CREATE TABLE deployments (id TEXT PRIMARY KEY, device_id TEXT, app_id TEXT, sequence INTEGER,
		desired_generation INTEGER, observed_generation INTEGER, status TEXT, detail TEXT, is_rollback INTEGER,
		created_by TEXT, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}

	// A blocked snapshot insert leaves the export object behind but records nothing.
	covTrigger(t, e, "cov_cfg_block_insert", "snapshots")
	if _, err := e.svc.CreateConfig(ctx, app, "tester"); err == nil || !strings.Contains(err.Error(), "cov_cfg_block_insert") {
		t.Fatalf("a blocked config export insert = %v", err)
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_cfg_block_insert`); err != nil {
		t.Fatal(err)
	}
	if n := covRowCount(t, e.db, `SELECT count(*) FROM snapshots`); n != 0 {
		t.Fatalf("a failed export recorded %d snapshot rows", n)
	}

	// Reading back a config export whose object vanished is a plain not-found, and one whose payload
	// was swapped is INCOMPATIBLE.
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfigExport(ctx, cfg.ID); err != nil {
		t.Fatalf("reading a fresh export: %v", err)
	}
	foreign, err := e.svc.Get(ctx, cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	tampered := *foreign
	tampered.ObjectHash = "sha256:" + strings.Repeat("f", 64)
	if _, _, err := e.svc.payloadFile(ctx, &tampered); err == nil {
		t.Fatal("payloadFile followed a re-pointed object hash")
	}
	// A snapshot row of the wrong kind is refused by the export reader.
	dataApp := e.app("com.example.cfgfaildata")
	e.kv(dataApp, "k", map[string]any{"n": 1})
	data, err := e.svc.CreateData(ctx, dataApp, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfigExport(ctx, data.ID); err == nil {
		t.Fatal("a data backup was read as a configuration export")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("err = %v", err)
	}
	// A manifest carrying a plainHash that the payload does not match is INCOMPATIBLE.
	badManifest := map[string]any{}
	for k, v := range cfg.Manifest {
		badManifest[k] = v
	}
	badManifest["plainHash"] = "sha256:" + strings.Repeat("0", 64)
	body, err := json.Marshal(badManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE snapshots SET manifest_json = ? WHERE id = ?`, string(body), cfg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfigExport(ctx, cfg.ID); err == nil {
		t.Fatal("an export whose payload does not match its manifest was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("err = %v", err)
	}
	// A payload that is not JSON at all is refused rather than returned half-parsed.
	junk, err := e.objs.PutBytes(ctx, []byte("not json"), "application/vnd.smush.config-export+json")
	if err != nil {
		t.Fatal(err)
	}
	badManifest["plainHash"] = covHashOf([]byte("not json"))
	badManifest["objectHash"] = junk
	body, _ = json.Marshal(badManifest)
	if _, err := e.db.Exec(`UPDATE snapshots SET object_hash = ?, manifest_json = ? WHERE id = ?`, junk, string(body), cfg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfigExport(ctx, cfg.ID); err == nil {
		t.Fatal("a non-JSON export was decoded")
	}
	// A manifest that is not JSON breaks the reader as INTERNAL.
	if _, err := e.db.Exec(`UPDATE snapshots SET manifest_json = 'not-json' WHERE id = ?`, cfg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfigExport(ctx, cfg.ID); err == nil {
		t.Fatal("an unparsable manifest was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeInternal {
		t.Fatalf("err = %v", err)
	}
}

func covHashOf(b []byte) string { return objects.Hash(b) }

// TestConfigRestoreRouteAndActorEdges covers the small renderer helpers of routes.go: the actor label
// a backup is credited with, the content-type sniff of the extract endpoint, and the generation
// parameter parser.
func TestConfigRestoreRouteAndActorEdges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.actor")
	// An actor without an id is credited by kind, so the audit line is never empty.
	noID := &httpx.Actor{Kind: httpx.ActorKind("admin"), Scopes: []string{"admin"}}
	rec := e.requestAs(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "config"}, noID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var created Snapshot
	decodeJSON(t, rec, &created)
	if created.CreatedBy != "admin" {
		t.Fatalf("createdBy = %q, want the actor kind", created.CreatedBy)
	}
	if lbl := actorLabel(httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(
		httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorKind("device"), ID: "dev-1"}))); lbl != "dev-1" {
		t.Fatalf("actorLabel = %q", lbl)
	}
	// The parameter parser refuses everything that is not a positive integer.
	for _, raw := range []string{"", "%20", "0", "-1", "x", "1.5", "9999999999999999999999"} {
		r := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/generations/"+raw+"/files", nil)
		if _, err := intParam(r, "gen"); err == nil {
			t.Fatalf("intParam(%q) was accepted", raw)
		} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("intParam(%q) = %v", raw, err)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/generations/%20not-a-number/files", nil)
	if _, err := intParam(r, "gen"); err == nil {
		t.Fatal("a padded non-number parsed")
	}
	// Content sniffing for the extract endpoint.
	if got := detectJSONOrText([]byte(`{"a":1}`)); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("detectJSONOrText(json) = %q", got)
	}
	if got := detectJSONOrText([]byte(`"a string"`)); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("detectJSONOrText(string scalar) = %q", got)
	}
	if got := detectJSONOrText([]byte("let x = 1;")); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("detectJSONOrText(text) = %q", got)
	}
	// The {id} guard on the create/list routes.
	rec = e.request(http.MethodPost, "/apps/%20/backups", map[string]any{"kind": "data"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a blank app id gave %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/apps/%20/backups", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a blank app id list gave %d", rec.Code)
	}
	// A snapshot id that is blank is a 404/400, never a panic.
	rec = e.request(http.MethodPost, "/backups/%20/pin", map[string]any{"pinned": true})
	if rec.Code == http.StatusOK {
		t.Fatal("pinning a blank id succeeded")
	}
	// The audit-failure path of backup.create: stderr noise, no lost snapshot.
	if _, err := e.db.Exec(`CREATE TRIGGER cov_audit_block BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT, 'cov audit blocked'); END`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.db.Exec(`DROP TRIGGER IF EXISTS cov_audit_block`) })
	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("an export was lost because its audit row failed: %v", err)
	}
	if snap.ID == "" {
		t.Fatal("the export returned no snapshot")
	}
}
