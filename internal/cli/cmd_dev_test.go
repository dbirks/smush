package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
)

// Regression for docs/research/agent-workflow-walk-2026-12-04.md step 10:
// `smush dev --project .` exited 2 with a nil pointer dereference whose frame
// was internal/build.bundle (bundle.go). dev calls `deploy`'s RunE directly and
// cobra leaves a command's context nil unless it was reached through Execute,
// so the nil context reached bundle()'s ctx.Err() check.

// devStubServer records the requests `smush dev` makes: the generation upload
// and the preview session create.
func devStubServer(t *testing.T, calls *[]string) *httptest.Server {
	t.Helper()
	var uploaded int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/generations"):
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Errorf("upload content type %q: %v", r.Header.Get("Content-Type"), err)
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("multipart: %v", err)
					break
				}
				data, _ := io.ReadAll(part)
				if part.FormName() == "bundle" {
					uploaded += len(data)
				}
			}
			if uploaded == 0 {
				t.Error("generation upload carried no bundle part")
			}
			fmt.Fprint(w, `{"generation":7}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/apps":
			fmt.Fprint(w, `{"id":"fake-uuid"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apps":
			// `preview start` resolves the dotted app id to the server's internal id.
			fmt.Fprint(w, `{"items":[{"id":"app-uuid-1","appId":"com.example.guest"}],"nextCursor":null}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/preview/sessions":
			fmt.Fprint(w, `{"id":"sess-fake","appId":"com.example.guest","generation":7,"profile":"watch","consoleUrl":"http://127.0.0.1:1/preview/sess-fake"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"NOT_FOUND","message":"stub"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestDevBuildsUploadsAndStartsPreview runs the whole dev path against a
// scaffolded guest project and a stub server: one generation uploaded, one
// preview session started, no panic, and both results reported.
func TestDevBuildsUploadsAndStartsPreview(t *testing.T) {
	dir := guestProject(t, fillerSource(20))
	t.Setenv("DISPLAY", ":0") // non-empty: preview start stays on the plain path
	var calls []string
	srv := devStubServer(t, &calls)
	t.Setenv("SMUSH_SERVER", srv.URL)
	t.Setenv("SMUSH_TOKEN", "fake-token")

	out, errOut, err := runCLI(t, "dev", "--project", dir, "--json")
	if err != nil {
		t.Fatalf("smush dev: %v\nout=%s\nerr=%s", err, out, errOut)
	}
	want := []string{"POST /api/v1/apps/com.example.guest/generations", "GET /api/v1/apps", "POST /api/v1/preview/sessions"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("requests: %v", calls)
	}
	compact := strings.ReplaceAll(out, " ", "")
	for _, needle := range []string{`"generation":7`, `"sess-fake"`} {
		if !strings.Contains(compact, needle) {
			t.Fatalf("dev output missing %s: %s", needle, out)
		}
	}
}

// TestDevMissingProjectIsErrorNotPanic: a directory without smush.toml is a
// usage-class failure with a clear message, not a crash, and nothing is
// uploaded before the project is loaded.
func TestDevMissingProjectIsErrorNotPanic(t *testing.T) {
	var calls []string
	srv := devStubServer(t, &calls)
	t.Setenv("SMUSH_SERVER", srv.URL)
	t.Setenv("SMUSH_TOKEN", "fake-token")

	_, errOut, err := runCLI(t, "dev", "--project", filepath.Join(t.TempDir(), "missing"))
	if err == nil {
		t.Fatalf("dev on a missing directory must fail, errOut=%s", errOut)
	}
	var problem *httpx.Problem
	if !errors.As(err, &problem) {
		t.Fatalf("dev error is not a problem: %T %v", err, err)
	}
	if problem.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code = %s, want INVALID_ARGUMENT (%v)", problem.Code, err)
	}
	if len(calls) != 0 {
		t.Fatalf("dev talked to the server before validating the project: %v", calls)
	}
}

// TestBundleRejectsNilInputs is the second half of the fix: build.Bundle and
// build.BundleBackend report an error instead of dereferencing a nil context or
// a nil project.
func TestBundleRejectsNilInputs(t *testing.T) {
	dir := guestProject(t, fillerSource(4))
	p, err := build.LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"Bundle nil ctx nil project", func() error {
			_, e := build.Bundle(nil, nil, build.Options{Target: "preview"})
			return e
		}},
		{"Bundle nil ctx", func() error {
			_, e := build.Bundle(nil, p, build.Options{Target: "preview"})
			return e
		}},
		{"BundleBackend nil ctx nil project", func() error {
			_, e := build.BundleBackend(nil, nil, build.Options{Target: "preview"})
			return e
		}},
		{"BundleBackend nil project", func() error {
			_, e := build.BundleBackend(context.Background(), nil, build.Options{Target: "preview"})
			return e
		}},
		{"Bundle nil project", func() error {
			_, e := build.Bundle(context.Background(), nil, build.Options{Target: "preview"})
			return e
		}},
	} {
		err := tc.run()
		if err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		var problem *httpx.Problem
		if !errors.As(err, &problem) {
			t.Errorf("%s: error is not a problem: %T %v", tc.name, err, err)
		}
	}
}
