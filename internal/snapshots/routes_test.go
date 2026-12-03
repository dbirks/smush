package snapshots

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func TestRoutesCreateListAndReadBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.routes")
	e.kv(app, "note/1", map[string]any{"body": "hi"})

	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data", "encrypt": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body %s", rec.Code, rec.Body.String())
	}
	var created Snapshot
	decodeJSON(t, rec, &created)
	if created.AppID != app || created.Kind != KindData || !created.Encrypted() || !strings.HasPrefix(created.ObjectHash, "sha256:") {
		t.Fatalf("created = %+v", created)
	}
	if created.CreatedBy != "tester" {
		t.Fatalf("createdBy = %q", created.CreatedBy)
	}

	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "config"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("config create status = %d body %s", rec.Code, rec.Body.String())
	}
	var cfg Snapshot
	decodeJSON(t, rec, &cfg)
	if cfg.Kind != KindConfig {
		t.Fatalf("config snapshot = %+v", cfg)
	}

	rec = e.request(http.MethodGet, "/apps/"+app+"/backups", nil)
	var page httpx.Page[Snapshot]
	decodeJSON(t, rec, &page)
	if len(page.Items) != 2 {
		t.Fatalf("list = %+v", page.Items)
	}

	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "full"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad kind status = %d body %s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("bad kind problem = %+v", p)
	}
	// A data snapshot has no config export to read.
	rec = e.request(http.MethodGet, "/backups/"+created.ID+"/config", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("config read status = %d body %s", rec.Code, rec.Body.String())
	}
	if _, err := e.svc.Get(ctx, created.ID); err != nil {
		t.Fatalf("recorded snapshot vanished: %v", err)
	}
}

func TestRoutesRequireAdminScopeAndAppAccess(t *testing.T) {
	e := newEnv(t)
	app := e.app("com.example.scoped")

	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data"}, "dev")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("dev-scope create status = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data"}, "none")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous create status = %d", rec.Code)
	}
	// A token restricted to another app may not touch this one.
	rec = e.requestAs(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data"},
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "limited", Scopes: []string{"admin"}, AppIDs: []string{"other-app"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-app create status = %d body %s", rec.Code, rec.Body.String())
	}
	// Reading generation sources is dev-scope.
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/1/diff/2", nil, "deploy")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("deploy-scope diff status = %d", rec.Code)
	}
}

func TestRoutesRestoreDryRunThenConfirm(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, snapID := seedRestore(t, e)

	rec := e.request(http.MethodPost, "/backups/"+snapID+"/restore", map[string]any{"dryRun": true})
	var plan RestorePlan
	decodeJSON(t, rec, &plan)
	if plan.WouldWrite != 2 || plan.WouldDelete != 1 || len(plan.Conflicts) != 1 {
		t.Fatalf("dry-run plan = %+v", plan)
	}
	if plan.PreRestoreBackup != "" {
		t.Fatal("dry run created a pre-restore backup")
	}

	rec = e.request(http.MethodPost, "/backups/"+snapID+"/restore", map[string]any{"keys": []string{"a/*"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed restore status = %d body %s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("unconfirmed problem = %+v", p)
	}

	rec = e.request(http.MethodPost, "/backups/"+snapID+"/restore",
		map[string]any{"keys": []string{"a/*"}, "confirm": true})
	decodeJSON(t, rec, &plan)
	if plan.PreRestoreBackup == "" {
		t.Fatalf("confirmed restore has no pre-restore backup: %+v", plan)
	}
	if got := e.readKV(app); got["a/1"] != `{"v":1}` {
		t.Fatalf("route restore did not apply the selected key: %v", got)
	}
	// Unknown backups and malformed bodies.
	if rec = e.request(http.MethodPost, "/backups/nope/restore", map[string]any{"dryRun": true}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown backup status = %d", rec.Code)
	}
	req := e.requestAs(http.MethodPost, "/backups/"+snapID+"/restore", nil,
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "x", Scopes: []string{"admin"}})
	if req.Code != http.StatusBadRequest {
		t.Fatalf("empty body status = %d body %s", req.Code, req.Body.String())
	}
	_ = ctx
}

func TestRoutesPinAndPrune(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.pinroute")
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	rec := e.request(http.MethodPost, "/backups/"+snap.ID+"/pin", map[string]any{"pinned": true})
	decodeJSON(t, rec, &map[string]any{})
	list, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Pinned {
		t.Fatalf("list after pin = %+v", list)
	}

	rec = e.request(http.MethodPost, "/apps/"+app+"/backups/prune", map[string]any{"dryRun": true})
	var report struct {
		AppID   string   `json:"appId"`
		Removed []string `json:"removed"`
		Keep    int      `json:"keep"`
	}
	decodeJSON(t, rec, &report)
	if report.AppID != app || len(report.Removed) != 0 || report.Keep != DefaultKeep {
		t.Fatalf("prune report = %+v", report)
	}
}

func TestRoutesGenerationDiffAndFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.genroutes")
	e.signingKey("key-test")
	a := archiveDir(t, map[string]string{"src/main.js": "one\n"})
	b := archiveDir(t, map[string]string{"src/main.js": "two\n"})
	hashA, hashB := e.mustPut(ctx, a), e.mustPut(ctx, b)
	e.generation(app, 1, hashA, hashA)
	e.generation(app, 2, hashB, hashB)

	rec := e.request(http.MethodGet, "/apps/"+app+"/generations/1/diff/2", nil, "dev")
	var out struct {
		AppID   string     `json:"appId"`
		From    int64      `json:"from"`
		To      int64      `json:"to"`
		Changes []FileDiff `json:"changes"`
	}
	decodeJSON(t, rec, &out)
	if out.From != 1 || out.To != 2 || len(out.Changes) != 1 {
		t.Fatalf("diff response = %+v", out)
	}
	if !strings.Contains(out.Changes[0].Unified, "+two") {
		t.Fatalf("unified = %q", out.Changes[0].Unified)
	}

	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/1/files?path=src%2Fmain.js", nil, "dev")
	if rec.Code != http.StatusOK || rec.Body.String() != "one\n" {
		t.Fatalf("file read status = %d body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Smush-Content-Sha256"); len(got) != 64 {
		t.Fatalf("content hash header = %q", got)
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/1/files", nil, "dev")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing path status = %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/1/files?path=..%2Fmain.js", nil, "dev")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("traversing path status = %d body %s", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/apps/"+app+"/generations/abc/diff/2", nil, "dev")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-numeric generation status = %d", rec.Code)
	}
}

func TestRoutesRejectUnknownFields(t *testing.T) {
	e := newEnv(t)
	app := e.app("com.example.strict")
	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data", "encrypt": true, "surprise": 1})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d body %s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("problem = %+v", p)
	}
}
