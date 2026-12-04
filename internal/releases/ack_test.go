package releases

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// newSyncHandler mounts the device-facing sync routes exactly like the api
// mux does (minus the DPoP middleware): the actor comes from the context.
func newSyncHandler(s *SyncHandler) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range SyncRoutes(s) {
		h := rt.Handler
		mux.HandleFunc(rt.Method+" "+rt.Pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	return mux
}

// TestAckSchemaBounds is the schema-negative HTTP half of M6-002: every bound
// of device-ack.v1.json is enforced with INVALID_ARGUMENT, and boundary
// values that sit exactly on the limit are still accepted.
func TestAckSchemaBounds(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.ack")
	s.generation(app, []string{"watchos"}, "one", "a")
	dep, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	h := newSyncHandler(syncer)

	ack := func(body string) (int, string) {
		r := httptest.NewRequest("POST", "/device/ack", strings.NewReader(body))
		r = r.WithContext(httpx.WithActor(context.Background(), &httpx.Actor{Kind: httpx.ActorDevice, ID: devWatch}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}

	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`, app, dep.Sequence)); code != http.StatusOK {
		t.Fatalf("valid ack: %d %s", code, body)
	}

	cases := []struct {
		name string
		body string
	}{
		{"sequence zero", fmt.Sprintf(`{"appUuid":"%s","sequence":0,"status":"downloading"}`, app)},
		{"sequence negative", fmt.Sprintf(`{"appUuid":"%s","sequence":-3,"status":"downloading"}`, app)},
		{"sequence above 2^53-1", fmt.Sprintf(`{"appUuid":"%s","sequence":9007199254740992,"status":"downloading"}`, app)},
		{"sequence not an integer", fmt.Sprintf(`{"appUuid":"%s","sequence":1.5,"status":"downloading"}`, app)},
		{"observedGeneration negative", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","observedGeneration":-1}`, app, dep.Sequence)},
		{"observedGeneration zero", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","observedGeneration":0}`, app, dep.Sequence)},
		{"observedGeneration above 2^53-1", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","observedGeneration":9007199254740992}`, app, dep.Sequence)},
		{"detail too long", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","detail":"%s"}`, app, dep.Sequence, strings.Repeat("x", 513))},
		{"appUuid not a UUID", fmt.Sprintf(`{"appUuid":"com.example.ack","sequence":%d,"status":"downloading"}`, dep.Sequence)},
		{"appUuid missing", fmt.Sprintf(`{"sequence":%d,"status":"downloading"}`, dep.Sequence)},
		{"server-owned status", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"queued"}`, app, dep.Sequence)},
		{"unknown status", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"shipped"}`, app, dep.Sequence)},
		{"extra field", fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","extra":1}`, app, dep.Sequence)},
	}
	for _, c := range cases {
		if code, body := ack(c.body); code != http.StatusBadRequest || !strings.Contains(body, httpx.CodeInvalidArgument) {
			t.Errorf("%s: %d %s, want 400 INVALID_ARGUMENT", c.name, code, body)
		}
	}

	// An invalid transition exposes the live row through the HTTP error envelope.
	code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":%d}`, app, dep.Sequence, dep.DesiredGeneration))
	var envelope struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusConflict || envelope.Error.Code != httpx.CodeConflict || envelope.Error.Details["currentStatus"] != DeployDownloading {
		t.Fatalf("invalid transition: %d %s", code, body)
	}

	// The transition machine requires activating before healthy.
	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"activating"}`, app, dep.Sequence)); code != http.StatusOK {
		t.Fatalf("activating ack: %d %s", code, body)
	}

	// Boundary values that must still be accepted.
	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"activating","detail":"%s"}`, app, dep.Sequence, strings.Repeat("x", 512))); code != http.StatusOK {
		t.Errorf("512-char detail: %d %s", code, body)
	}
	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":%d}`, app, dep.Sequence, dep.DesiredGeneration)); code != http.StatusOK {
		t.Errorf("healthy ack with observed generation: %d %s", code, body)
	}
	// The healthy rule still applies on top of the bounds: a healthy ack must
	// report the staged generation (healthy→healthy is an idempotent repeat,
	// so the rule — not the transition machine — is what rejects this).
	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":99}`, app, dep.Sequence)); code != http.StatusUnprocessableEntity {
		t.Errorf("healthy with wrong generation: %d %s, want 422", code, body)
	}
	// The rolled_back rule still applies on top of the bounds.
	if code, body := ack(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"rolled_back"}`, app, dep.Sequence)); code != http.StatusBadRequest {
		t.Errorf("rolled_back without detail: %d %s, want 400", code, body)
	}
}
