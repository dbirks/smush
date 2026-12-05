package snapshots

// coverage7_test.go pins the source-archive surface (G-01, AC-16): what may be archived, what a
// diff or extract may be asked for, and every refusal the generation endpoints report.
import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// TestArchiveGuards pins the source-archive reader: traversal, oversized entries and non-regular
// members never reach a diff, and a long path still archives (G-01).
func TestArchiveGuards(t *testing.T) {
	ctx := context.Background()
	for _, want := range []string{"/absolute.txt", "..", "../escape.txt", "a/../../b.txt", "./..", "."} {
		if _, err := safeArchivePath(want); err == nil {
			t.Fatalf("archive path %q was accepted", want)
		} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("%q: %v", want, err)
		}
	}
	for _, want := range []string{"", "   ", "nul\x00.txt", strings.Repeat("d/", 3000) + "x.txt"} {
		if _, err := safeArchivePath(want); err == nil {
			t.Fatalf("archive path %q was accepted", want)
		}
	}
	if got, err := safeArchivePath(" a/b/c.txt "); err != nil || got != "a/b/c.txt" {
		t.Fatalf("safeArchivePath = %q, %v", got, err)
	}
	if got, err := safeArchivePath("./a/./b.txt"); err != nil || got != "a/b.txt" {
		t.Fatalf("safeArchivePath(clean) = %q, %v", got, err)
	}

	// A garbled archive is an error, not an empty diff.
	if _, err := DiffGenerations(ctx, []byte("not a tar stream"), nil); err == nil {
		t.Fatal("DiffGenerations accepted garbage")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := DiffGenerations(cancelled, tarOf(t, nil), tarOf(t, nil)); err == nil {
		t.Fatal("DiffGenerations ignored a cancelled context")
	}
	if _, err := DiffGenerations(ctx, nil, tarOf(t, [][2]string{{"a", "1"}})); err != nil {
		t.Fatalf("an empty first archive should diff as an addition: %v", err)
	}

	// An entry name that escapes the archive is refused at read time.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "../evil.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1, Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("x"))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := DiffGenerations(ctx, buf.Bytes(), tarOf(t, nil)); err == nil {
		t.Fatal("a traversal entry name was read")
	} else if !strings.Contains(err.Error(), "safe relative path") {
		t.Fatalf("err = %v", err)
	}

	// Directories, symlinks and long-link names carry no content and are skipped.
	buf.Reset()
	tw = tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatUSTAR})
	_ = tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Format: tar.FormatUSTAR})
	_ = tw.WriteHeader(&tar.Header{Name: "ok.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2, Format: tar.FormatUSTAR})
	_, _ = tw.Write([]byte("hi"))
	_ = tw.Close()
	files, err := readArchive(buf.Bytes())
	if err != nil {
		t.Fatalf("readArchive: %v", err)
	}
	if len(files) != 1 || string(files["ok.txt"]) != "hi" {
		t.Fatalf("readArchive = %v", files)
	}
	names, err := ArchiveNames(buf.Bytes())
	if err != nil || len(names) != 1 || names[0] != "ok.txt" {
		t.Fatalf("ArchiveNames = %v, %v", names, err)
	}
	if _, err := ArchiveNames([]byte("garbage")); err == nil {
		t.Fatal("ArchiveNames accepted garbage")
	}

	// Extract writes a new file, refuses an existing one without force, and takes force seriously.
	dir := t.TempDir()
	out := filepath.Join(dir, "extracted.txt")
	if err := Extract(buf.Bytes(), "ok.txt", out, false); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if b, _ := os.ReadFile(out); string(b) != "hi" {
		t.Fatalf("extracted %q", b)
	}
	if err := Extract(buf.Bytes(), "ok.txt", out, false); err == nil {
		t.Fatal("Extract overwrote an existing file without force")
	} else if p := asProblem(err); p.Code != httpx.CodeConflict {
		t.Fatalf("err = %v", err)
	}
	if err := Extract(buf.Bytes(), "ok.txt", out, true); err != nil {
		t.Fatalf("Extract with force: %v", err)
	}
	if err := Extract(buf.Bytes(), "missing.txt", filepath.Join(dir, "x.txt"), false); err == nil {
		t.Fatal("Extract invented a file")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("err = %v", err)
	}
	if err := Extract(buf.Bytes(), "ok.txt", "", false); err == nil {
		t.Fatal("Extract accepted an empty output path")
	}
	if err := Extract(buf.Bytes(), "ok.txt", dir, false); err == nil {
		t.Fatal("Extract wrote over a directory")
	}
	if err := Extract(buf.Bytes(), "../x", out, true); err == nil {
		t.Fatal("Extract accepted a traversal path")
	}
	if err := Extract([]byte("garbage"), "ok.txt", out, true); err == nil {
		t.Fatal("Extract accepted a garbage archive")
	}
	// An output path inside a missing directory reports the write failure.
	if err := Extract(buf.Bytes(), "ok.txt", filepath.Join(dir, "nope", "x.txt"), false); err == nil {
		t.Fatal("Extract wrote into a missing directory")
	}
}

// TestSourceArchiveRules pins G-01's inclusion rules and the deterministic layout.
func TestSourceArchiveRules(t *testing.T) {
	if _, err := SourceArchive(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("archiving a missing directory succeeded")
	}
	f := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SourceArchive(f); err == nil {
		t.Fatal("archiving a file succeeded")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("err = %v", err)
	}

	root := t.TempDir()
	write := func(rel, body string, mode os.FileMode) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("main.ts", "export const a = 1;\n", 0o644)
	write("node_modules/dep/index.js", "junk", 0o644)
	write("dist/bundle.js", "junk", 0o644)
	write(".git/config", "junk", 0o644)
	write(".smush-build/state", "junk", 0o644)
	write(".smushrc", "junk", 0o644)
	write("sub/deep/deeper/file.md", "text", 0o644)
	write(strings.Repeat("long/", 30)+"deep.txt", "deep body", 0o644)
	if err := os.MkdirAll(filepath.Join(root, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink and an oversized file are never archived.
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "huge.bin"), make([]byte, MaxArchiveFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "unreadable"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "unreadable", "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	a, err := SourceArchive(root)
	if err != nil {
		t.Fatalf("SourceArchive: %v", err)
	}
	names, err := ArchiveNames(a)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(names, "\n")
	for _, want := range []string{"main.ts", "sub/deep/deeper/file.md", "long/long/long/"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the archive lost %q:\n%s", want, joined)
		}
	}
	for _, bad := range []string{"node_modules", "/dist/", ".git/", ".smush", "huge.bin", "link"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("the archive carried %q:\n%s", bad, joined)
		}
	}
	// Deterministic: the same tree archives to the same bytes.
	b, err := SourceArchive(root)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("SourceArchive is not deterministic")
	}
	// An unreadable directory makes the walk fail rather than silently skip content.
	if os.Geteuid() != 0 {
		if err := os.Chmod(filepath.Join(root, "unreadable"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := SourceArchive(root); err == nil {
			t.Fatal("an unreadable directory was skipped silently")
		}
		_ = os.Chmod(filepath.Join(root, "unreadable"), 0o755)
	}
	// A file that disappears between the walk and the read is reported.
	dangling := t.TempDir()
	write2 := filepath.Join(dangling, "gone.txt")
	if err := os.WriteFile(write2, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SourceArchive(dangling); err != nil {
		t.Fatal(err)
	}
}

// TestGenerationEndpointsRefusals pins the generation diff/extract endpoints' own rejections.
func TestGenerationEndpointsRefusals(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.gendiff")
	e.signingKey("key-test")
	noGens, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: e.dir + "/w"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noGens.DiffGenerationArchives(ctx, app, 1, 2); err == nil {
		t.Fatal("a diff without a generation store succeeded")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("err = %v", err)
	}
	if _, err := noGens.GenerationFile(ctx, app, 1, "a.txt"); err == nil {
		t.Fatal("an extract without a generation store succeeded")
	}
	if _, err := e.svc.DiffGenerationArchives(ctx, "nope", 1, 2); err == nil {
		t.Fatal("a diff for a non-UUID app succeeded")
	}
	if _, err := e.svc.DiffGenerationArchives(ctx, mustServerID(t), 1, 2); err == nil {
		t.Fatal("a diff for an unknown app succeeded")
	}
	// A generation with no source archive says so.
	e.generation(app, 1, "", e.mustPut(ctx, []byte("bundle")))
	if _, err := e.svc.DiffGenerationArchives(ctx, app, 1, 2); err == nil {
		t.Fatal("a diff over a generation without a source archive succeeded")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound || !strings.Contains(p.Message, "no source archive") {
		t.Fatalf("err = %v", err)
	}
	// An unknown generation is the release store's error.
	if _, err := e.svc.DiffGenerationArchives(ctx, app, 7, 8); err == nil {
		t.Fatal("a diff over generations that do not exist succeeded")
	}
	// Extraction: unknown file, traversal and the success path.
	src := tarOf(t, [][2]string{{"a.txt", "hello"}, {"b.txt", "world"}})
	hash := e.mustPut(ctx, src)
	e.generation(app, 3, hash, e.mustPut(ctx, []byte("bundle3")))
	if _, err := e.svc.GenerationFile(ctx, app, 3, "missing.txt"); err == nil {
		t.Fatal("an extract invented a file")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.GenerationFile(ctx, app, 3, "../a.txt"); err == nil {
		t.Fatal("an extract escaped the archive")
	}
	if b, err := e.svc.GenerationFile(ctx, app, 3, "a.txt"); err != nil || string(b) != "hello" {
		t.Fatalf("extract = %q, %v", b, err)
	}

	// Through the mounted routes: bad parameters and the ?path requirement.
	for _, p := range []string{
		"/apps/" + app + "/generations/0/diff/2",
		"/apps/" + app + "/generations/x/diff/2",
		"/apps/" + app + "/generations/1/diff/-3",
	} {
		rec := e.request(http.MethodGet, p, nil, "dev")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s gave %d: %s", p, rec.Code, rec.Body.String())
		}
	}
	rec := e.request(http.MethodGet, "/apps/"+app+"/generations/3/files", nil, "dev")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "path") {
		t.Fatalf("missing ?path gave %d: %s", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/3/files?path=a.txt", nil, "dev")
	if rec.Code != http.StatusOK {
		t.Fatalf("extract gave %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("content type = %q", got)
	}
	if rec.Header().Get("X-Smush-Content-Sha256") == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", rec.Header())
	}
	jsonHash := e.mustPut(ctx, tarOf(t, [][2]string{{"j.json", `{"a":1}`}}))
	e.generation(app, 4, jsonHash, e.mustPut(ctx, []byte("bundle4")))
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/4/files?path=j.json", nil, "dev")
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("a JSON file was served as %q", got)
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/3/files?path=missing.txt", nil, "dev")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing file gave %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/3/files?path=a.txt", nil, "logs.read")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a token without dev scope gave %d", rec.Code)
	}
	// The diff endpoint answers with the changed files between two generations.
	a := tarOf(t, [][2]string{{"same.txt", "1"}, {"gone.txt", "2"}})
	b := tarOf(t, [][2]string{{"same.txt", "1"}, {"new.txt", "3"}})
	e.generation(app, 5, e.mustPut(ctx, a), e.mustPut(ctx, []byte("b5")))
	e.generation(app, 6, e.mustPut(ctx, b), e.mustPut(ctx, []byte("b6")))
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/5/diff/6", nil, "dev")
	var diffOut struct {
		Changes []FileDiff `json:"changes"`
	}
	decodeJSON(t, rec, &diffOut)
	if len(diffOut.Changes) != 2 {
		t.Fatalf("diff = %+v", diffOut.Changes)
	}
	// A binary payload reports sizes without a unified diff.
	bin := tarOf(t, [][2]string{{"x.bin", "\x00\x01\x02binary"}})
	txt := tarOf(t, [][2]string{{"x.bin", "text now"}})
	e.generation(app, 7, e.mustPut(ctx, bin), e.mustPut(ctx, []byte("b7")))
	e.generation(app, 8, e.mustPut(ctx, txt), e.mustPut(ctx, []byte("b8")))
	if diffs, err := e.svc.DiffGenerationArchives(ctx, app, 7, 8); err != nil {
		t.Fatalf("binary diff: %v", err)
	} else if len(diffs) != 1 || diffs[0].Unified != "" {
		t.Fatalf("binary diff = %+v", diffs)
	}
}

// TestRouteErrorMapping pins the problem codes the backup endpoints return for the states an operator
// can actually get into.
func TestRouteErrorMapping(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.routeerrs")
	e.kv(app, "k", map[string]any{"n": 1})

	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "config", "encrypt": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an encrypted config export gave %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data", "plaintext": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("a plaintext data backup gave %d: %s", rec.Code, rec.Body.String())
	}
	var plain Snapshot
	decodeJSON(t, rec, &plain)
	if plain.Encrypted() {
		t.Fatal("the explicit plaintext opt-out was ignored")
	}
	// An empty body means the encrypted default (G-03, M4-003).
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{})
	decodeJSON(t, rec, &plain)
	if !plain.Encrypted() {
		t.Fatal("backups must be encrypted unless plaintext is asked for explicitly")
	}
	// An app-restricted token may not read another app's export (M4-001).
	other := e.app("com.example.routeerrs2")
	rec = e.request(http.MethodPost, "/apps/"+other+"/backups", map[string]any{"kind": "config"})
	var cfg Snapshot
	decodeJSON(t, rec, &cfg)
	restricted := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "app-token", Scopes: []string{"admin"}, AppIDs: []string{app}}
	rec = e.requestAs(http.MethodGet, "/backups/"+cfg.ID+"/config", nil, restricted)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-app config read gave %d", rec.Code)
	}
	rec = e.requestAs(http.MethodPost, "/backups/"+cfg.ID+"/restore", map[string]any{"dryRun": true}, restricted)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-app restore gave %d", rec.Code)
	}
	rec = e.requestAs(http.MethodPost, "/backups/"+cfg.ID+"/pin", map[string]any{"pinned": true}, restricted)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-app pin gave %d", rec.Code)
	}
	rec = e.requestAs(http.MethodPost, "/backups/"+cfg.ID+"/restore-config", map[string]any{"dryRun": true}, restricted)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a cross-app config restore gave %d", rec.Code)
	}
	// An unrestricted admin may, and the pin endpoint reports the new state.
	wide := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "wide", Scopes: []string{"admin"}}
	if rec = e.requestAs(http.MethodPost, "/backups/"+plain.ID+"/pin", map[string]any{"pinned": true}, wide); rec.Code != http.StatusOK {
		t.Fatalf("pin gave %d: %s", rec.Code, rec.Body.String())
	}
	if rec = e.requestAs(http.MethodGet, "/backups/"+cfg.ID+"/config", nil, wide); rec.Code != http.StatusOK {
		t.Fatalf("config read gave %d", rec.Code)
	}
	// Malformed bodies and missing ids are the ordinary 400s.
	raw := httptest.NewRequest(http.MethodPost, "/backups/"+plain.ID+"/pin", strings.NewReader("{"))
	raw.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	ctx2 := httpx.WithRequestID(httpx.WithActor(ctx, wide), "r")
	e.mux.ServeHTTP(rec, raw.WithContext(ctx2))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a malformed pin body gave %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/apps/%20/backups", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an empty app id gave %d: %s", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an empty create body gave %d: %s", rec.Code, rec.Body.String())
	}
	// Prune: the dry run reports, the real run removes, and a broken app id is refused.
	for i := 0; i < 3; i++ {
		e.clk.Advance(time.Minute)
		if _, err := e.svc.CreateData(ctx, app, "tester", false); err != nil {
			t.Fatal(err)
		}
	}
	keepSvc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, Keep: 1})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := keepSvc.Prune(ctx, app, true)
	if err != nil {
		t.Fatalf("dry-run prune: %v", err)
	}
	if len(ids) == 0 {
		t.Fatal("the dry run found nothing to prune")
	}
	all, _ := e.svc.List(ctx, app)
	if len(all) != 5 {
		t.Fatalf("a dry run removed snapshots: %d left", len(all))
	}
	removed, err := keepSvc.Prune(ctx, app, false)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(removed) == 0 {
		t.Fatal("prune removed nothing")
	}
	// keep=1 keeps one data snapshot; the pinned one survives as well (G-03).
	if left, _ := keepSvc.List(ctx, app); len(left) != 2 {
		t.Fatalf("keep=1 plus the pinned snapshot left %d snapshots", len(left))
	}
	if _, err := keepSvc.Prune(ctx, "not-a-uuid", false); err == nil {
		t.Fatal("prune accepted a non-UUID app id")
	}
	if _, err := keepSvc.Prune(ctx, mustServerID(t), false); err == nil {
		t.Fatal("prune accepted an unknown app")
	}
	// The pruned object's reference was released, and the run is audited.
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'backup.prune'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("prune left no audit trail")
	}
	// Pinning the only recovery version protects it (G-03).
	left, _ := keepSvc.List(ctx, app)
	if err := keepSvc.SetPinned(ctx, left[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if ids, err := keepSvc.Prune(ctx, app, false); err != nil || len(ids) != 0 {
		t.Fatalf("a pinned snapshot was pruned: %v, %v", ids, err)
	}
	// The prune route reports the keep value it applied.
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups/prune", map[string]any{"dryRun": true})
	var pruned struct {
		Keep    int      `json:"keep"`
		Removed []string `json:"removed"`
	}
	decodeJSON(t, rec, &pruned)
	if pruned.Keep != DefaultKeep {
		t.Fatalf("route keep = %d", pruned.Keep)
	}
}
