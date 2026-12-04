package releases

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// jobsJobsDraft returns a valid upload manifestDraft JSON with the given
// backend.jobs array literal (J-01).
func jobsJobsDraft(jobsJSON string) string {
	return `{"appId":"com.example.upload","runtimeRange":">=1.0.0","sdkVersion":"1.0.0",` +
		`"targets":["watchos"],"entryKind":"script","requestedCapabilities":["storage.db"],` +
		`"backend":{"kind":"wasm-js"` +
		`,"jobs":` + jobsJSON + `}}`
}

// jobsUpload posts a bundle, one asset and a backend part to the generations
// route and returns the recorder.
func jobsUpload(t *testing.T, h http.Handler, draftJSON string) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartBody(t, map[string]string{"manifestDraft": draftJSON},
		map[string]multipartFile{
			"bundle":  {Name: "entry.js", Content: []byte("console.log(1)")},
			"asset":   {Name: "icon.png", Content: []byte("png-bytes")},
			"backend": {Name: "backend.js", Content: []byte("globalThis.__smushBackend = {}")},
		})
	return call(t, h, http.MethodPost, "/api/v1/apps/com.example.upload/generations", body, contentType)
}

// TestGenerationUploadCarriesBackendJobs: draft.backend.jobs is copied into the
// signed manifest (J-01) — the declaration becomes part of the generation.
func TestGenerationUploadCarriesBackendJobs(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.upload")
	h := routeMux(DeployRoutes(s.dep, s.store, s.objs),
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"admin"}})

	rec := jobsUpload(t, h, jobsJobsDraft(`[{"type":"research","safeToRetry":true},{"type":"digest"}]`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
	}
	g, err := s.store.Get(s.ctx, app, 1)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		t.Fatal(err)
	}
	if m.Backend == nil {
		t.Fatal("manifest has no backend")
	}
	if len(m.Backend.Jobs) != 2 || m.Backend.Jobs[0].Type != "research" || !m.Backend.Jobs[0].SafeToRetry ||
		m.Backend.Jobs[1].Type != "digest" || m.Backend.Jobs[1].SafeToRetry {
		t.Fatalf("manifest backend.jobs = %+v", m.Backend.Jobs)
	}
	// The jobs ride on the canonical signed bytes.
	if _, err := Verify(g.Signed(), trustMap(t, s.signer)); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

// TestGenerationUploadRejectsBadBackendJobs: a client cannot smuggle a bad
// declaration into the manifest — pattern, cap and duplicates are enforced
// server-side with INVALID_ARGUMENT.
func TestGenerationUploadRejectsBadBackendJobs(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.upload")
	h := routeMux(DeployRoutes(s.dep, s.store, s.objs),
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"admin"}})

	cases := []struct {
		name, jobs, field string
	}{
		{"bad pattern", `[{"type":"Research"}]`, "backend.jobs[0].type"},
		{"duplicate", `[{"type":"research"},{"type":"research"}]`, "backend.jobs[1].type"},
		{"over the cap", jobsOverTheCap(), "backend.jobs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := jobsUpload(t, h, jobsJobsDraft(tc.jobs))
			if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
				t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
			}
			prob := jsonProblem(rec)
			var p *httpx.Problem
			if !errorsAsProblem(prob, &p) {
				t.Fatalf("problem: %v", prob)
			}
			if p.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code = %s", p.Code)
			}
			if p.Details["field"] != tc.field {
				t.Fatalf("field = %v, want %q", p.Details["field"], tc.field)
			}
		})
	}
	// Nothing was created by the rejected uploads.
	if _, err := s.store.Get(s.ctx, app, 1); err == nil {
		t.Fatal("a generation was created from a rejected draft")
	}
}

func jobsOverTheCap() string {
	var sb strings.Builder
	sb.WriteString("[")
	for i := 0; i < 33; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"type":"job%02d"}`, i)
	}
	sb.WriteString("]")
	return sb.String()
}

func errorsAsProblem(err error, p **httpx.Problem) bool {
	prob, ok := err.(*httpx.Problem)
	*p = prob
	return ok
}
