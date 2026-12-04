package jobs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
)

type allowJobs struct{}

func (allowJobs) Authorize(context.Context, string, string, string, []string, string, int) (permissions.Decision, error) {
	return permissions.Decision{Allowed: true}, nil
}
func testRouteDeps() RouteDeps {
	return RouteDeps{Authorizer: allowJobs{}, Requested: func(context.Context, string) ([]string, string, error) {
		return []string{"jobs.submit"}, "watchos", nil
	}, Deployments: func(context.Context, string, string) (bool, error) { return true, nil }}
}

// newHandler mounts Routes exactly like the api mux does (minus auth middleware).
func newHandler(q *Queue) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range Routes(q, testRouteDeps()) {
		handler := rt.Handler
		mux.HandleFunc(rt.Method+" "+rt.Pattern, func(w http.ResponseWriter, r *http.Request) {
			if rt.MaxBody > 0 && r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, rt.MaxBody)
			}
			if err := handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	return mux
}

type apiCall struct {
	method  string
	path    string
	body    string
	actor   *httpx.Actor
	headers map[string]string
}

func do(t *testing.T, h http.Handler, c apiCall) (int, string) {
	t.Helper()
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	req := httptest.NewRequest(c.method, c.path, body)
	if c.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	actor := c.actor
	if actor == nil {
		actor = &httpx.Actor{Kind: httpx.ActorAnonymous}
	}
	req = req.WithContext(httpx.WithActor(req.Context(), actor))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func decodeJob(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("bad job json %q: %v", body, err)
	}
	return m
}

var (
	deviceActor = &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-9"}
	adminActor  = &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"dev"}}
)

func TestRoutesSubmitAndGetAndCancel(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	insertApp(t, q.db, "app-b")
	h := newHandler(q)

	// Device submit: 201, device id comes from the actor.
	code, body := do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: deviceActor,
		body: `{"type":"research.run","idempotencyKey":"k1","payload":{"q":"hello"}}`})
	if code != http.StatusCreated {
		t.Fatalf("submit status=%d body=%s", code, body)
	}
	view := decodeJob(t, body)
	id, _ := view["id"].(string)
	if id == "" || view["state"] != "queued" || view["appId"] != "app-a" || view["type"] != "research.run" {
		t.Fatalf("job view = %v", view)
	}
	if view["attempt"].(float64) != 0 || view["maxAttempts"].(float64) != DefaultMaxAttempts {
		t.Fatalf("attempt/maxAttempts = %v/%v", view["attempt"], view["maxAttempts"])
	}
	if _, ok := view["createdAt"].(string); !ok {
		t.Fatalf("createdAt missing in %v", view)
	}
	if _, ok := view["finishedAt"]; !ok {
		t.Fatalf("finishedAt key missing in %v", view)
	}
	if _, leaked := view["payload"]; leaked {
		t.Fatal("payload must not be exposed")
	}
	if got := get(t, q, "app-a", id); got.DeviceID != "dev-9" {
		t.Fatalf("device id = %q", got.DeviceID)
	}

	// Same key, same payload: 200 with the existing job.
	code, body = do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: deviceActor,
		body: `{"type":"research.run","idempotencyKey":"k1","payload":{"q":"hello"}}`})
	if code != http.StatusOK || decodeJob(t, body)["id"] != id {
		t.Fatalf("idempotent resubmit status=%d body=%s", code, body)
	}
	// Same key, different payload: 409.
	code, body = do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: deviceActor,
		body: `{"type":"research.run","idempotencyKey":"k1","payload":{"q":"other"}}`})
	if code != http.StatusConflict || !strings.Contains(body, httpx.CodeConflict) {
		t.Fatalf("conflict status=%d body=%s", code, body)
	}

	// Admin submit is not device scoped.
	code, body = do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: adminActor,
		body: `{"type":"research.run","idempotencyKey":"k2","payload":{},"maxAttempts":7,"timeoutMs":1500}`})
	if code != http.StatusCreated {
		t.Fatalf("admin submit status=%d body=%s", code, body)
	}
	adminID := decodeJob(t, body)["id"].(string)
	if got := get(t, q, "app-a", adminID); got.DeviceID != "" || got.MaxAttempts != 7 || got.TimeoutMs != 1500 {
		t.Fatalf("admin job = %+v", got)
	}

	// Get by id, scoped by ?app=.
	if code, body = do(t, h, apiCall{method: http.MethodGet, path: "/jobs/" + id + "?app=app-a", actor: deviceActor}); code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", code, body)
	}
	if code, body = do(t, h, apiCall{method: http.MethodGet, path: "/jobs/" + id + "?app=app-b", actor: deviceActor}); code != http.StatusNotFound {
		t.Fatalf("cross-app get status=%d body=%s", code, body)
	}
	if code, body = do(t, h, apiCall{method: http.MethodGet, path: "/jobs/" + id, actor: deviceActor}); code != http.StatusBadRequest ||
		!strings.Contains(body, "app query parameter") {
		t.Fatalf("missing app status=%d body=%s", code, body)
	}

	// Cancel a queued job.
	if code, body = do(t, h, apiCall{method: http.MethodPost, path: "/jobs/" + id + "/cancel?app=app-a", actor: deviceActor}); code != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", code, body)
	} else if decodeJob(t, body)["state"] != string(StateCancelled) {
		t.Fatalf("cancel body=%s", body)
	}

	// List with a state filter.
	if code, body = do(t, h, apiCall{method: http.MethodGet, path: "/apps/app-a/jobs?state=cancelled", actor: adminActor}); code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", code, body)
	} else {
		var page struct {
			Items []jobView `json:"items"`
		}
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].ID != id {
			t.Fatalf("list items = %+v", page.Items)
		}
	}
	if code, body = do(t, h, apiCall{method: http.MethodGet, path: "/apps/app-a/jobs?state=nonsense", actor: adminActor}); code != http.StatusBadRequest {
		t.Fatalf("bad state filter status=%d body=%s", code, body)
	}
}

func TestRoutesAuthAndValidation(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	h := newHandler(q)

	// Anonymous callers are refused.
	if code, _ := do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", body: `{"type":"a","idempotencyKey":"k"}`}); code != http.StatusUnauthorized {
		t.Fatalf("anonymous status=%d", code)
	}
	// A scoped token for another app may not touch this one.
	scoped := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-2", Scopes: []string{"dev"}, AppIDs: []string{"app-b"}}
	if code, body := do(t, h, apiCall{method: http.MethodGet, path: "/apps/app-a/jobs", actor: scoped}); code != http.StatusForbidden {
		t.Fatalf("scoped status=%d body=%s", code, body)
	}
	// Invalid job type / unknown field / bad JSON are all 400.
	bad := []string{
		`{"type":"BAD","idempotencyKey":"k"}`,
		`{"type":"ok","idempotencyKey":"k","nope":1}`,
		`{"type":"ok"}`,
		`{`,
	}
	for _, b := range bad {
		code, body := do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: adminActor, body: b})
		if code != http.StatusBadRequest {
			t.Errorf("body %q -> status %d (%s)", b, code, body)
		}
	}
	// Cancelling a job of an unknown app is a 404/403, never a 500.
	if code, _ := do(t, h, apiCall{method: http.MethodPost, path: "/jobs/whatever/cancel?app=app-nope", actor: adminActor}); code > 499 {
		t.Fatalf("unknown app cancel status=%d", code)
	}
	// Routes carry the expected auth and scope metadata.
	for _, rt := range Routes(q, testRouteDeps()) {
		if rt.Auth != httpx.AuthAny || rt.Scope != "dev" {
			t.Errorf("route %s %s: auth=%v scope=%q", rt.Method, rt.Pattern, rt.Auth, rt.Scope)
		}
	}
}

func TestRoutesCancelRunningIsCooperative(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	h := newHandler(q)
	_, body := do(t, h, apiCall{method: http.MethodPost, path: "/apps/app-a/jobs", actor: deviceActor,
		body: `{"type":"t.long","idempotencyKey":"k","payload":{}}`})
	id := decodeJob(t, body)["id"].(string)

	if _, err := q.Claim(context.Background(), "w", 1, 0); err != nil {
		t.Fatal(err)
	}
	_, body = do(t, h, apiCall{method: http.MethodPost, path: "/jobs/" + id + "/cancel?app=app-a", actor: deviceActor})
	if decodeJob(t, body)["state"] != string(StateCancelRequested) {
		t.Fatalf("cancel running body=%s", body)
	}
	if err := q.MarkCancelled(context.Background(), "w", id); err != nil {
		t.Fatal(err)
	}
	_, body = do(t, h, apiCall{method: http.MethodGet, path: "/jobs/" + id + "?app=app-a", actor: deviceActor})
	if decodeJob(t, body)["state"] != string(StateCancelled) {
		t.Fatalf("final body=%s", body)
	}
}
