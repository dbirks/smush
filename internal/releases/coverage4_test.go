package releases

// coverage4_test.go drives the admin and device HTTP surface handler-first
// (deploy_routes.go, sync.go): the scope checks that must fail closed even when this
// package is mounted without the api wrapper, the multipart upload rules of B-03/J-01,
// and the device-sync refusals of M6-001/M6-002. Calling handlers directly means a
// missing authorisation check cannot hide behind the mount-time middleware.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// cov2Part is one ordered multipart part.
type cov2Part struct {
	Field    string
	Filename string
	Body     string
	Raw      bool // write the filename verbatim, bypassing CreateFormFile's escaping
}

// cov2Body streams parts in the given order; deploy_test.go's multipartBody writes a
// map, whose order is not fixed, so the duplicate-part rules need an ordered writer.
func cov2Body(t *testing.T, parts []cov2Part) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		if p.Raw {
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", p.Field+`; filename="`+p.Filename+`"`)
			part, err := mw.CreatePart(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(p.Body)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if p.Filename == "" {
			if err := mw.WriteField(p.Field, p.Body); err != nil {
				t.Fatal(err)
			}
			continue
		}
		part, err := mw.CreateFormFile(p.Field, p.Filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(p.Body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), mw.FormDataContentType()
}

func cov2Admin(scopes ...string) *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "cov4-admin", Scopes: scopes}
}

func cov2StackWithApp(t *testing.T, appUUID, appKey string) *deployStack {
	t.Helper()
	s := newDeployStack(t)
	s.devices()
	insertApp(t, s.db, appUUID, appKey)
	// A server that has never signed anything has an empty key chain, which is
	// separately covered (and buggy); every sync here runs against a server that got
	// at least one key.
	if _, _, err := s.signer.EnsureKey(s.ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

// cov2Upload posts a multipart generation upload.
func cov2Upload(t *testing.T, routes []httpx.Route, app string, actor *httpx.Actor, parts []cov2Part) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := cov2Body(t, parts)
	return cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/generations", actor, body,
		map[string]string{"id": app}, ct)
}

func cov2WantCode(t *testing.T, name string, rec *httptest.ResponseRecorder, code string) {
	t.Helper()
	if got := problemCode(jsonProblem(rec)); got != code {
		t.Fatalf("%s: code = %s, want %s (%s)", name, got, code, rec.Body.String())
	}
}

// cov4Draft is the minimal valid manifestDraft.
const cov4Draft = `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script"}`

// newCov4Logger captures the sync handler's warnings.
func newCov4Logger(w *strings.Builder) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// --- scope guards -----------------------------------------------------------

func TestCov4RouteScopeChecksFailClosed(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	routes := DeployRoutes(s.dep, s.store, s.objs)

	cases := []struct {
		method, pattern   string
		pathValues        map[string]string
		scopes            []string
		body, contentType string
		want              string
	}{
		{http.MethodPost, "/apps/{id}/deployments", map[string]string{"id": "x"}, nil, `{}`, "application/json", httpx.CodeUnauthenticated},
		{http.MethodPost, "/apps/{id}/deployments", map[string]string{"id": "x"}, []string{"dev"}, `{}`, "application/json", httpx.CodeForbidden},
		{http.MethodGet, "/apps/{id}/deployments", map[string]string{"id": "x"}, nil, "", "", httpx.CodeUnauthenticated},
		{http.MethodGet, "/apps/{id}/deployments", map[string]string{"id": "x"}, []string{"dev"}, "", "", httpx.CodeForbidden},
		{http.MethodGet, "/apps/{id}/generations", map[string]string{"id": "x"}, nil, "", "", httpx.CodeUnauthenticated},
		{http.MethodGet, "/apps/{id}/generations", map[string]string{"id": "x"}, []string{"deploy"}, "", "", httpx.CodeForbidden},
		{http.MethodGet, "/apps/{id}/generations/{gen}", map[string]string{"id": "x", "gen": "1"}, nil, "", "", httpx.CodeUnauthenticated},
		{http.MethodGet, "/apps/{id}/generations/{gen}", map[string]string{"id": "x", "gen": "1"}, []string{"deploy"}, "", "", httpx.CodeForbidden},
		{http.MethodPost, "/apps/{id}/generations/{gen}/pin", map[string]string{"id": "x", "gen": "1"}, nil, `{"pinned":true}`, "application/json", httpx.CodeUnauthenticated},
		{http.MethodPost, "/apps/{id}/generations/{gen}/pin", map[string]string{"id": "x", "gen": "1"}, []string{"deploy"}, `{"pinned":true}`, "application/json", httpx.CodeForbidden},
		{http.MethodPost, "/apps/{id}/generations", map[string]string{"id": "x"}, nil, "", "", httpx.CodeUnauthenticated},
		{http.MethodPost, "/apps/{id}/generations", map[string]string{"id": "x"}, []string{"dev"}, "", "", httpx.CodeForbidden},
	}
	for _, tc := range cases {
		actor := &httpx.Actor{Kind: httpx.ActorDevice, ID: "cov4-device"}
		if tc.scopes != nil {
			actor = cov2Admin(tc.scopes...)
		}
		rec := cov2CallRoute(t, routes, tc.method, tc.pattern, actor, tc.body, tc.pathValues, tc.contentType)
		if code := problemCode(jsonProblem(rec)); code != tc.want {
			t.Errorf("%s %s as %v = %s, want %s (%s)", tc.method, tc.pattern, actor, code, tc.want, rec.Body.String())
		}
	}
}

// --- deploy / list / detail routes ------------------------------------------

func TestCov4DeployRouteBodyRules(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	s.generation(testAppUUID(), []string{"watchos", "ios"}, "cov4 bundle")
	routes := DeployRoutes(s.dep, s.store, s.objs)
	path := map[string]string{"id": "com.example.cov4"}

	call := func(body string) *httptest.ResponseRecorder {
		return cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/deployments", cov2Admin("deploy"),
			body, path, "application/json")
	}
	cov2WantCode(t, "malformed body", call(`{`), httpx.CodeInvalidArgument)
	cov2WantCode(t, "missing deviceId", call(`{"generation":1}`), httpx.CodeInvalidArgument)
	cov2WantCode(t, "blank deviceId", call(`{"deviceId":"  ","generation":1}`), httpx.CodeInvalidArgument)
	cov2WantCode(t, "zero generation", call(`{"deviceId":"d","generation":0}`), httpx.CodeInvalidArgument)
	cov2WantCode(t, "unknown device", call(`{"deviceId":"cov4-no-device","generation":1}`), httpx.CodeNotFound)

	// A storage-schema downgrade answers 409 with the approval problem inside the
	// body, so the CLI can ask for approval and retry (G-02).
	for _, m := range []*Manifest{s.richManifest(testAppUUID(), 4), s.richManifest(testAppUUID(), 1)} {
		if _, err := s.store.Create(s.ctx, testAppUUID(), m, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.dep.Deploy(s.ctx, devWatch, testAppUUID(), 2, "cov4-admin", false); err != nil {
		t.Fatalf("deploy the newest generation: %v", err)
	}
	rec := call(fmt.Sprintf(`{"deviceId":"%s","generation":1}`, devWatch))
	if rec.Code != http.StatusConflict {
		t.Fatalf("downgrade without approval = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("approval body %s: %v", rec.Body.String(), err)
	}
	// The code stays inside the closed httpx.Code* vocabulary (RR35-001); the approval request is
	// carried by details.reason, which is what callers branch on.
	if env.Error.Code != httpx.CodeConflict {
		t.Errorf("approval problem code = %q, want %s", env.Error.Code, httpx.CodeConflict)
	}
	if env.Error.Details["reason"] != "migration_approval_required" {
		t.Errorf("approval problem details = %q, want reason=migration_approval_required", env.Error.Details)
	}
}

func TestCov4ListAndDetailRoutes(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	routes := DeployRoutes(s.dep, s.store, s.objs)

	// An empty history is an empty array: the CLI renders items unconditionally.
	rec := cov2CallRoute(t, routes, http.MethodGet, "/apps/{id}/deployments", cov2Admin("deploy"),
		"", map[string]string{"id": "com.example.cov4"}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty deployment list = %d (%s)", rec.Code, rec.Body.String())
	}
	var page struct {
		Items *[]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Items == nil {
		t.Errorf("empty deployment list has no items field at all: %s", rec.Body.String())
	} else if len(*page.Items) != 0 {
		t.Errorf("empty deployment list = %d items, want none", len(*page.Items))
	}

	// Unknown apps answer NOT_FOUND on every surface, before any other work.
	for _, tc := range []struct {
		method, pattern, body string
	}{
		{http.MethodGet, "/apps/{id}/deployments", ""},
		{http.MethodGet, "/apps/{id}/generations", ""},
		{http.MethodGet, "/apps/{id}/generations/{gen}", ""},
		{http.MethodPost, "/apps/{id}/generations/{gen}/pin", `{"pinned":true}`},
	} {
		pv := map[string]string{"id": "com.example.cov4-nope"}
		if strings.Contains(tc.pattern, "{gen}") {
			pv["gen"] = "1"
		}
		rec := cov2CallRoute(t, routes, tc.method, tc.pattern, cov2Admin("deploy", "dev"), tc.body, pv, "application/json")
		cov2WantCode(t, tc.method+" "+tc.pattern+" unknown app", rec, httpx.CodeNotFound)
	}

	// A broken generations table is INTERNAL, not an empty page; the same for the
	// deployment history.
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 list bundle")
	if _, err := s.db.Exec(`DROP TABLE generations`); err != nil {
		t.Fatal(err)
	}
	rec = cov2CallRoute(t, routes, http.MethodGet, "/apps/{id}/generations", cov2Admin("dev"),
		"", map[string]string{"id": "com.example.cov4"}, "")
	cov2WantCode(t, "generation list with a broken table", rec, httpx.CodeInternal)
	if _, err := s.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	rec = cov2CallRoute(t, routes, http.MethodGet, "/apps/{id}/deployments", cov2Admin("deploy"),
		"", map[string]string{"id": "com.example.cov4"}, "")
	cov2WantCode(t, "deployment list with a broken table", rec, httpx.CodeInternal)
}

func TestCov4GenerationDetailAndPinRoutes(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 pin bundle")
	routes := DeployRoutes(s.dep, s.store, s.objs)
	gen := map[string]string{"id": "com.example.cov4", "gen": "1"}

	rec := cov2CallRoute(t, routes, http.MethodGet, "/apps/{id}/generations/{gen}", cov2Admin("dev"),
		"", map[string]string{"id": "com.example.cov4", "gen": "nope"}, "")
	cov2WantCode(t, "non-numeric generation", rec, httpx.CodeInvalidArgument)

	for _, tc := range []struct{ method, pattern string }{
		{http.MethodGet, "/apps/{id}/generations/{gen}"},
		{http.MethodPost, "/apps/{id}/generations/{gen}/pin"},
	} {
		rec := cov2CallRoute(t, routes, tc.method, tc.pattern, cov2Admin("dev"), `{"pinned":true}`,
			map[string]string{"id": "com.example.cov4", "gen": "42"}, "application/json")
		cov2WantCode(t, tc.pattern+" for a missing generation", rec, httpx.CodeNotFound)
	}
	for _, body := range []string{`{`, `{"pinned":null}`} {
		rec := cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/generations/{gen}/pin", cov2Admin("dev"),
			body, gen, "application/json")
		cov2WantCode(t, "pin body "+body, rec, httpx.CodeInvalidArgument)
	}

	// The pin write itself can fail.
	if _, err := s.db.Exec(`CREATE TRIGGER cov4_no_pin BEFORE UPDATE ON generations
		BEGIN SELECT RAISE(ABORT, 'cov4: pin blocked'); END`); err != nil {
		t.Fatal(err)
	}
	rec = cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/generations/{gen}/pin", cov2Admin("dev"),
		`{"pinned":true}`, gen, "application/json")
	cov2WantCode(t, "blocked pin", rec, httpx.CodeInternal)
	if _, err := s.db.Exec(`DROP TRIGGER cov4_no_pin`); err != nil {
		t.Fatal(err)
	}
	// The read-back after a successful pin can fail too: the row vanished.
	if _, err := s.db.Exec(`CREATE TRIGGER cov4_after_pin AFTER UPDATE ON generations
		BEGIN DELETE FROM generations WHERE id = OLD.id; END`); err != nil {
		t.Fatal(err)
	}
	rec = cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/generations/{gen}/pin", cov2Admin("dev"),
		`{"pinned":true}`, gen, "application/json")
	cov2WantCode(t, "pin whose row vanishes afterwards", rec, httpx.CodeNotFound)
	if _, err := s.db.Exec(`DROP TRIGGER cov4_after_pin`); err != nil {
		t.Fatal(err)
	}
}

// --- upload -----------------------------------------------------------------

func TestCov4UploadRouteRejections(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	routes := DeployRoutes(s.dep, s.store, s.objs)
	bundle := cov2Part{Field: "bundle", Filename: "entry.js", Body: "x"}
	draft := cov2Part{Field: "manifestDraft", Body: cov4Draft}
	app := "com.example.cov4"

	cov2WantCode(t, "two drafts", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, draft, bundle}), httpx.CodeInvalidArgument)
	cov2WantCode(t, "draft with an unknown field", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{{Field: "manifestDraft", Body: `{"nope":1}`}, bundle}), httpx.CodeInvalidArgument)
	cov2WantCode(t, "oversized draft", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{{Field: "manifestDraft", Body: `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0",` +
			`"targets":["watchos"],"entryKind":"script","displayName":"` + strings.Repeat("d", int(uploadDraftMax)+10) + `"}`},
			bundle}), httpx.CodeQuota)
	cov2WantCode(t, "no draft", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{bundle}), httpx.CodeInvalidArgument)
	cov2WantCode(t, "unexpected field", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, {Field: "surprise", Filename: "x", Body: "y"}}), httpx.CodeInvalidArgument)
	cov2WantCode(t, "two bundles", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "bundle", Filename: "entry2.js", Body: "y"}}), httpx.CodeConflict)
	cov2WantCode(t, "two backends", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "backend", Filename: "b.wasm", Body: "w1"},
			{Field: "backend", Filename: "b2.wasm", Body: "w2"}}), httpx.CodeConflict)
	cov2WantCode(t, "two sources", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "source", Filename: "s.tar", Body: "t1"},
			{Field: "source", Filename: "s2.tar", Body: "t2"}}), httpx.CodeConflict)
	cov2WantCode(t, "absolute asset path", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "asset", Filename: "/etc/passwd", Body: "p", Raw: true}}),
		httpx.CodeInvalidArgument)
	cov2WantCode(t, "traversing asset path", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "asset", Filename: "../escape", Body: "p", Raw: true}}),
		httpx.CodeInvalidArgument)
	cov2WantCode(t, "asset uploaded twice", cov2Upload(t, routes, app, cov2Admin("deploy"),
		[]cov2Part{draft, bundle, {Field: "asset", Filename: "icon.png", Body: "p1"},
			{Field: "asset", Filename: "icon.png", Body: "p2"}}), httpx.CodeConflict)
	cov2WantCode(t, "json where multipart is expected", cov2CallRoute(t, routes, http.MethodPost,
		"/apps/{id}/generations", cov2Admin("deploy"), `{}`, map[string]string{"id": app}, "application/json"),
		httpx.CodeInvalidArgument)

	// A stream that ends mid-part: the multipart reader fails and the handler answers
	// INVALID_ARGUMENT rather than storing half an upload.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("manifestDraft", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(cov4Draft)); err != nil {
		t.Fatal(err)
	}
	truncated := buf.String() // deliberately no mw.Close(): there is no final boundary
	rec := cov2CallRoute(t, routes, http.MethodPost, "/apps/{id}/generations", cov2Admin("deploy"),
		truncated, map[string]string{"id": app}, mw.FormDataContentType())
	if code := problemCode(jsonProblem(rec)); code != httpx.CodeInvalidArgument {
		t.Errorf("truncated multipart body = %s, want INVALID_ARGUMENT (%s)", code, rec.Body.String())
	}
}

func TestCov4UploadRouteStoreAndAppState(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 archived bundle")
	routes := DeployRoutes(s.dep, s.store, s.objs)
	app := "com.example.cov4"
	parts := []cov2Part{{Field: "manifestDraft", Body: cov4Draft},
		{Field: "bundle", Filename: "entry.js", Body: "x"}}

	// The app is archived: no new generations (AC-06 stops distribution without
	// deleting history).
	if _, err := s.db.Exec(`UPDATE apps SET status = 'archived' WHERE id = ?`, testAppUUID()); err != nil {
		t.Fatal(err)
	}
	cov2WantCode(t, "upload to an archived app",
		cov2Upload(t, routes, app, cov2Admin("deploy"), parts), httpx.CodeConflict)
	if _, err := s.db.Exec(`UPDATE apps SET status = 'active' WHERE id = ?`, testAppUUID()); err != nil {
		t.Fatal(err)
	}

	// No object store configured: the upload cannot be honoured at all.
	noObjs := DeployRoutes(s.dep, s.store, nil)
	cov2WantCode(t, "upload without an object store",
		cov2Upload(t, noObjs, app, cov2Admin("deploy"), parts), httpx.CodeUnavailable)

	// The object store refuses a part: the store's own error reaches the client.
	failing := DeployRoutes(s.dep, s.store, cov2FailingObjects{putErr: httpx.Errorf(httpx.CodeQuota, "cov4: disk full")})
	rec := cov2Upload(t, failing, app, cov2Admin("deploy"), parts)
	cov2WantCode(t, "upload with a failing object store", rec, httpx.CodeQuota)

	// A draft that fails validation after the parts were stored is refused; the stored
	// objects stay unreferenced and are reclaimed by the object GC.
	cov2WantCode(t, "upload with an empty target set",
		cov2Upload(t, routes, app, cov2Admin("deploy"),
			[]cov2Part{{Field: "manifestDraft", Body: `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0",` +
				`"targets":[],"entryKind":"script"}`}, parts[1]}), httpx.CodeInvalidArgument)
}

func TestCov4UploadRouteDefaults(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4")
	routes := DeployRoutes(s.dep, s.store, s.objs)
	app := "com.example.cov4"

	// A generation with no assets and no capabilities stores [] for both (the wire
	// schema requires arrays), and a backend declared without a kind defaults to
	// wasm-js (J-01, ARCHITECTURE §12).
	rec := cov2Upload(t, routes, app, cov2Admin("deploy"), []cov2Part{
		{Field: "manifestDraft", Body: `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],` +
			`"entryKind":"script","backend":{"image":"ghcr.io/example/app@sha256:` + strings.Repeat("a", 64) +
			`","jobs":[{"type":"sync"}]}}`},
		{Field: "bundle", Filename: "entry.js", Body: "console.log(1)"},
		{Field: "source", Filename: "src.tar", Body: "tar-bytes"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
	}
	g, err := s.store.Get(s.ctx, testAppUUID(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		t.Fatal(err)
	}
	if m.Assets == nil || len(m.Assets) != 0 {
		t.Errorf("assets = %v, want an empty array", m.Assets)
	}
	if m.RequestedCapabilities == nil || len(m.RequestedCapabilities) != 0 {
		t.Errorf("requestedCapabilities = %v, want an empty array", m.RequestedCapabilities)
	}
	if m.Backend == nil || m.Backend.Kind != "wasm-js" || m.Backend.Image == "" {
		t.Errorf("backend = %+v, want the wasm-js default carrying the image", m.Backend)
	}
	if m.SourceObject == "" {
		t.Error("source_object was not recorded from the source part")
	}
	rc, _, err := s.objs.Open(s.ctx, m.SourceObject)
	if err != nil {
		t.Fatalf("source object: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "tar-bytes" {
		t.Errorf("source object = %q, want the uploaded bytes", got)
	}

	// Job-kind declarations are re-checked on the way in (J-01).
	for name, draft := range map[string]string{
		"bad pattern": `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script",` +
			`"backend":{"kind":"wasm-js","jobs":[{"type":"Bad Kind"}]}}`,
		"duplicate": `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script",` +
			`"backend":{"kind":"wasm-js","jobs":[{"type":"sync"},{"type":"sync"}]}}`,
		"over 32": `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script",` +
			`"backend":{"kind":"wasm-js","jobs":[` + cov4Jobs(33) + `]}}`,
	} {
		rec := cov2Upload(t, routes, app, cov2Admin("deploy"),
			[]cov2Part{{Field: "manifestDraft", Body: draft}, {Field: "bundle", Filename: "entry.js", Body: "x"}})
		cov2WantCode(t, "job kinds ("+name+")", rec, httpx.CodeInvalidArgument)
	}
}

// cov4Jobs renders n distinct, syntactically valid job kinds.
func cov4Jobs(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`{"type":"job%d"}`, i)
	}
	return strings.Join(out, ",")
}
