package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// jobsProject writes a script-kind project that also declares a wasm-js backend
// with one job kind (J-01), so the deploy draft and the `smush build` manifest
// carry backend.jobs.
func jobsProject(t *testing.T) string {
	t.Helper()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	dir := t.TempDir()
	writeFile(t, dir, "smush.toml", `schema = 1
id = "com.example.jobs"
name = "Jobs"
entry = "src/main.ts"
entry_kind = "script"
targets = ["watchos", "ios", "android", "preview"]

[backend]
kind = "wasm-js"
entry = "backend/handler.js"

[[backend.jobs]]
type = "research"
safe_to_retry = true
`)
	writeFile(t, dir, "package.json", `{"name":"jobs","version":"0.0.0","dependencies":{}}`)
	writeFile(t, dir, "src/main.ts", "export default { step000() { return 1; } };\n")
	writeFile(t, dir, "backend/handler.js", "export function handle(req, ctx) { return { status: 200, body: {} }; }\n")
	return dir
}

// TestDeployDraftCarriesBackendJobs: the deploy draft's backend object carries
// jobs: [{type, safeToRetry}] from smush.toml [[backend.jobs]] (J-01), and the
// backend bundle is uploaded alongside.
func TestDeployDraftCarriesBackendJobs(t *testing.T) {
	dir := jobsProject(t)

	var draftRaw []byte
	var parts []string
	var backendBundle []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(part)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			parts = append(parts, part.FormName())
			switch part.FormName() {
			case "manifestDraft":
				draftRaw = data
			case "backend":
				backendBundle = data
			}
		}
		fmt.Fprint(w, `{"generation":7}`)
	}))
	defer srv.Close()
	t.Setenv("SMUSH_SERVER", srv.URL)
	t.Setenv("SMUSH_TOKEN", "fake-token")
	mustRunCLI(t, "deploy", dir, "--json")

	var draft map[string]any
	if err := json.Unmarshal(draftRaw, &draft); err != nil {
		t.Fatalf("manifestDraft is not JSON: %v (%s)", err, draftRaw)
	}
	backend, ok := draft["backend"].(map[string]any)
	if !ok {
		t.Fatalf("draft.backend = %v", draft["backend"])
	}
	if backend["kind"] != "wasm-js" {
		t.Errorf("draft.backend.kind = %v", backend["kind"])
	}
	jobs, ok := backend["jobs"].([]any)
	if !ok || len(jobs) != 1 {
		t.Fatalf("draft.backend.jobs = %v", backend["jobs"])
	}
	one, ok := jobs[0].(map[string]any)
	if !ok || one["type"] != "research" || one["safeToRetry"] != true {
		t.Fatalf("draft.backend.jobs[0] = %v", jobs[0])
	}
	// The backend bundle really went up and carries the backend bootstrap.
	hasBackendPart := false
	for _, p := range parts {
		if p == "backend" {
			hasBackendPart = true
		}
	}
	if !hasBackendPart {
		t.Fatalf("no backend part uploaded; parts=%v", parts)
	}
	text := string(backendBundle)
	for _, want := range []string{"__smushBackend", "jobs"} {
		if !strings.Contains(text, want) {
			t.Fatalf("backend bundle lacks %q:\n%.600s", want, text)
		}
	}
}

// TestBuildManifestCarriesBackendJobs: the `smush build` manifest.json draft
// carries the same backend.jobs, so an offline build and the release deploy
// agree on the declaration (J-01).
func TestBuildManifestCarriesBackendJobs(t *testing.T) {
	dir := jobsProject(t)
	mustRunCLI(t, "build", "--project", dir, "--json")
	manifestPath := filepath.Join(dir, ".smush", "build", "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("manifest.json is not JSON: %v", err)
	}
	backend, ok := manifest["backend"].(map[string]any)
	if !ok {
		t.Fatalf("manifest.backend = %v", manifest["backend"])
	}
	jobs, ok := backend["jobs"].([]any)
	if !ok || len(jobs) != 1 {
		t.Fatalf("manifest.backend.jobs = %v", backend["jobs"])
	}
	one, _ := jobs[0].(map[string]any)
	if one["type"] != "research" || one["safeToRetry"] != true {
		t.Fatalf("manifest.backend.jobs[0] = %v", jobs[0])
	}
}
