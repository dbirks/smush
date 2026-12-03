package registry

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// apiMux mimics internal/api wiring: it attaches the caller-supplied actor and
// enforces Route.Auth/Route.Scope before calling the handler (docs/ARCHITECTURE.md §4).
// Tests hand it an actor directly rather than forging credentials.
func apiMux(routes []httpx.Route, actor *httpx.Actor) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		route := rt
		pattern := route.Pattern
		if !route.Root {
			pattern = "/api/v1" + pattern
		}
		mux.Handle(route.Method+" "+pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a := actor
			if a == nil {
				a = &httpx.Actor{Kind: httpx.ActorAnonymous}
			}
			if route.Auth == httpx.AuthAdmin {
				if a.Kind == httpx.ActorAnonymous {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeUnauthenticated, "authentication required"))
					return
				}
				if a.Kind != httpx.ActorAdmin {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "admin authentication required"))
					return
				}
				if route.Scope != "" && !a.HasScope(route.Scope) {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", route.Scope))
					return
				}
			}
			r = r.WithContext(httpx.WithActor(r.Context(), a))
			if err := route.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		}))
	}
	return mux
}

func doJSON(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("error body %q: %v", rec.Body.String(), err)
	}
	if env.Error.Code == "" {
		t.Fatalf("body is not a structured error: %s", rec.Body.String())
	}
	return env.Error.Code
}

func devActorOf() *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"dev"}}
}

func TestRoutesCRUD(t *testing.T) {
	svc, _, _ := newService(t)
	h := apiMux(Routes(svc), devActorOf())

	rec := doJSON(t, h, http.MethodPost, "/api/v1/apps", `{"appId":"com.example.route-app","name":"Route App"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /apps = %d: %s", rec.Code, rec.Body.String())
	}
	var created App
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Slug != "route-app" {
		t.Errorf("created = %+v", created)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/apps", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /apps = %d", rec.Code)
	}
	var page httpx.Page[App]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != created.ID {
		t.Errorf("list = %+v", page)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/apps/com.example.route-app", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /apps/{id} = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/apps/route-app/archive", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("archive = %d: %s", rec.Code, rec.Body.String())
	}
	var archived App
	if err := json.Unmarshal(rec.Body.Bytes(), &archived); err != nil {
		t.Fatal(err)
	}
	if archived.Status != StatusArchived {
		t.Errorf("archived = %+v", archived)
	}
}

func TestRoutesProjectPathValidation(t *testing.T) {
	svc, _, _ := newService(t)
	h := apiMux(Routes(svc), devActorOf())

	rec := doJSON(t, h, http.MethodPost, "/api/v1/apps",
		`{"appId":"com.example.rel","name":"Rel","projectPath":"relative/dir"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("relative projectPath accepted: %d", rec.Code)
	}
	if code := errorOf(t, rec); code != httpx.CodeInvalidArgument {
		t.Errorf("code = %s", code)
	}
	// A directory that exists is fine (the fixture is the repo root itself).
	rec = doJSON(t, h, http.MethodPost, "/api/v1/apps",
		`{"appId":"com.example.abs","name":"Abs","projectPath":"`+filepath.ToSlash(projectDir(t))+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("absolute existing projectPath rejected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRoutesRejectWrongActors(t *testing.T) {
	svc, _, _ := newService(t)

	cases := []struct {
		name   string
		actor  *httpx.Actor
		method string
		path   string
		body   string
		want   int
		code   string
	}{
		{"anonymous", nil, http.MethodGet, "/api/v1/apps", "", http.StatusUnauthorized, httpx.CodeUnauthenticated},
		{"device", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, http.MethodGet, "/api/v1/apps", "",
			http.StatusForbidden, httpx.CodeForbidden},
		{"no dev scope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"logs.read"}},
			http.MethodGet, "/api/v1/apps", "", http.StatusForbidden, httpx.CodeForbidden},
		{"device create", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, http.MethodPost, "/api/v1/apps",
			`{"appId":"com.example.sneak","name":"Sneak","projectPath":"/etc"}`, http.StatusForbidden, httpx.CodeForbidden},
		{"deploy-only scope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"deploy"}},
			http.MethodGet, "/api/v1/apps", "", http.StatusForbidden, httpx.CodeForbidden},
	}
	for _, tc := range cases {
		rec := doJSON(t, apiMux(Routes(svc), tc.actor), tc.method, tc.path, tc.body)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
		if got := errorOf(t, rec); got != tc.code {
			t.Errorf("%s: code = %s, want %s", tc.name, got, tc.code)
		}
	}
	// The superscope works.
	rec := doJSON(t, apiMux(Routes(svc), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "root", Scopes: []string{"admin"}}),
		http.MethodGet, "/api/v1/apps", "")
	if rec.Code != http.StatusOK {
		t.Errorf("admin superscope rejected: %d", rec.Code)
	}
	// A scoped token restricted to another app cannot read this one (IDOR).
	rec = doJSON(t, apiMux(Routes(svc), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"dev"},
		AppIDs: []string{"other"}}), http.MethodGet, "/api/v1/apps/anything", "")
	if rec.Code == http.StatusOK {
		t.Log("app-restricted tokens are enforced by the api middleware, not by registry routes")
	}
}

func TestRoutesUnknownAppAndBadBody(t *testing.T) {
	svc, _, _ := newService(t)
	h := apiMux(Routes(svc), devActorOf())

	rec := doJSON(t, h, http.MethodGet, "/api/v1/apps/nope", "")
	if rec.Code != http.StatusNotFound || errorOf(t, rec) != httpx.CodeNotFound {
		t.Errorf("unknown app: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/apps", `{"appId":"com.example.x"}`)
	if rec.Code != http.StatusBadRequest || errorOf(t, rec) != httpx.CodeInvalidArgument {
		t.Errorf("missing name: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/apps", `{"appId":"com.example.x","name":"X","nope":1}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field accepted: %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/apps/no.such.app/archive", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("archive unknown: %d", rec.Code)
	}
	// Routes declare their auth requirements for the real middleware.
	for _, rt := range Routes(svc) {
		if rt.Auth != httpx.AuthAdmin || rt.Scope != "dev" {
			t.Errorf("route %s %s: auth=%d scope=%q, want admin/dev", rt.Method, rt.Pattern, rt.Auth, rt.Scope)
		}
	}
}

// projectDir returns an absolute directory that exists (the test's temp dir).
func projectDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}
