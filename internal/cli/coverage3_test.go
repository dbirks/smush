package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

// cov2DeployStub answers the routes `smush deploy` uses; genStatus/genBody override the generation
// upload answer, deployStatus makes the deployment POST fail, devices overrides the device list.
type cov2DeployStub struct {
	mu           sync.Mutex
	requests     []string
	parts        []string
	genStatus    int
	genBody      string
	deployStatus int
	devices      string
}

func (s *cov2DeployStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/generations"):
			if _, params, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil {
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
					if part.FormName() == "manifestDraft" {
						t.Logf("manifestDraft = %s", data)
					}
					s.mu.Lock()
					s.parts = append(s.parts, part.FormName()+":"+part.FileName())
					s.mu.Unlock()
				}
			}
			status, body := s.genStatus, s.genBody
			if status == 0 {
				status, body = http.StatusOK, `{"generation":7}`
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/deployments"):
			if s.deployStatus != 0 {
				w.WriteHeader(s.deployStatus)
				_, _ = io.WriteString(w, `{"error":{"code":"CONFLICT","message":"device is paired elsewhere","retryable":false}}`)
				return
			}
			fmt.Fprint(w, `{"id":"dep-1","status":"pending"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/devices":
			body := s.devices
			if body == "" {
				body = `{"items":[{"id":"dev-a1","status":"active"},{"id":"dev-stale","status":"revoked"},{"id":"dev-a2","status":"active"}],"nextCursor":null}`
			}
			fmt.Fprint(w, body)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"stub","retryable":false}}`)
		}
	}
}

func (s *cov2DeployStub) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	for _, r := range s.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

// TestDeployFlagsAreMutuallyExclusive pins the local --device/--all guard.
func TestDeployFlagsAreMutuallyExclusive(t *testing.T) {
	dir := guestProject(t, fillerSource(2))
	_, _, err := runCLI(t, "deploy", dir, "--device", "dev-1", "--all", "--server", deadServerURL(t), "--home", t.TempDir())
	wantProblemCode(t, err, httpx.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "at most one") {
		t.Errorf("error must name the remedy: %v", err)
	}
}

// TestDeployArgumentShapes covers the four ways the argument/triple combination can be wrong.
func TestDeployArgumentShapes(t *testing.T) {
	home := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("argument validation must not reach the server")
	}))
	defer srv.Close()

	t.Run("a plain directory is loaded as a project", func(t *testing.T) {
		t.Chdir(home)
		_, _, err := runCLI(t, "deploy", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "smush.toml") {
			t.Errorf("the project loader must answer for a plain directory: %v", err)
		}
	})

	t.Run("a file needs the deployment triple", func(t *testing.T) {
		file := filepath.Join(home, "not-a-project")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := runCLI(t, "deploy", file, "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "--generation") {
			t.Errorf("error must name the triple: %v", err)
		}
	})

	t.Run("--generation needs an app ID", func(t *testing.T) {
		dir := guestProject(t, fillerSource(2))
		_, _, err := runCLI(t, "deploy", dir, "--generation", "4", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "requires an app ID") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a missing project is the loader's error", func(t *testing.T) {
		_, _, err := runCLI(t, "deploy", filepath.Join(home, "nothing"), "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})
}

// TestDeployToAnExistingGeneration is the APP_ID form: no build, one POST to /deployments.
func TestDeployToAnExistingGeneration(t *testing.T) {
	rec := &cov2Recorder{t: t}
	srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, req *http.Request, _ []byte) {
		if req.Method+" "+req.URL.Path != "POST /api/v1/apps/com.example.app/deployments" {
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
		}
		fmt.Fprint(w, `{"id":"dep-9","generation":4}`)
	})
	out, errOut, err := runCLI(t, "deploy", "com.example.app", "--generation", "4", "--device", "dev-1",
		"--server", srv.URL, "--home", t.TempDir())
	if err != nil {
		t.Fatalf("deploy by app id: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "dep-9") || !strings.Contains(rec.bodies()[0], `"deviceId":"dev-1"`) {
		t.Fatalf("out=%s body=%s", out, rec.bodies()[0])
	}
}

// TestDeployUploadThenTargetDevices covers the --device, --all and upload-only paths, both render
// modes, and the error reported when the generation exists but the deployment POST fails.
func TestDeployUploadThenTargetDevices(t *testing.T) {
	dir := guestProject(t, fillerSource(20))
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-deploy-token")

	t.Run("--device deploys to that one device", func(t *testing.T) {
		stub := &cov2DeployStub{}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		out, errOut, err := runCLI(t, "deploy", dir, "--device", "dev-1", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("deploy --device: %v (%s)", err, errOut)
		}
		if !strings.Contains(out, "deployed generation 7 to 1 device(s)") || !strings.Contains(out, "of the watchos limit") {
			t.Fatalf("summary:\n%s", out)
		}
		if strings.Contains(out, "no device targeted") {
			t.Errorf("the targeting hint must not appear when a device was used: %s", out)
		}
	})

	t.Run("--all targets active devices only", func(t *testing.T) {
		stub := &cov2DeployStub{}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		out, errOut, err := runCLI(t, "deploy", dir, "--all", "--json", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("deploy --all: %v (%s)", err, errOut)
		}
		var doc struct {
			Data struct {
				Generation  int              `json:"generation"`
				Deployments []map[string]any `json:"deployments"`
				Size        map[string]any   `json:"size"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("envelope %q: %v", out, err)
		}
		if doc.Data.Generation != 7 || len(doc.Data.Deployments) != 2 || doc.Data.Size["target"] != "watchos" {
			t.Fatalf("payload: %s", out)
		}
		if n := stub.count("POST /api/v1/apps/com.example.guest/deployments"); n != 2 {
			t.Errorf("deployment posts = %d, want 2 (%v)", n, stub.requests)
		}
	})

	t.Run("no active device is NOT_FOUND", func(t *testing.T) {
		stub := &cov2DeployStub{devices: `{"items":[{"id":"d","status":"revoked"}],"nextCursor":null}`}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		_, _, err := runCLI(t, "deploy", dir, "--all", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeNotFound)
		if !strings.Contains(err.Error(), "no active devices") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a devices failure is reported as-is", func(t *testing.T) {
		srv := problemServer(t, http.StatusUnauthorized, httpx.CodeUnauthenticated, "token expired")
		_, _, err := runCLI(t, "deploy", dir, "--all", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeUnauthenticated)
	})

	t.Run("a failed deployment still names the generation", func(t *testing.T) {
		stub := &cov2DeployStub{deployStatus: http.StatusConflict}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		_, _, err := runCLI(t, "deploy", dir, "--device", "dev-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeConflict)
		if !strings.Contains(err.Error(), "generation 7 created") || !strings.Contains(err.Error(), "dev-1") {
			t.Errorf("error must report the created generation and device: %v", err)
		}
	})

	t.Run("an upload refusal is not retried as a registration", func(t *testing.T) {
		stub := &cov2DeployStub{genStatus: http.StatusForbidden, genBody: `{"error":{"code":"FORBIDDEN","message":"read-only","retryable":false}}`}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		_, _, err := runCLI(t, "deploy", dir, "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeForbidden)
	})

	t.Run("a plain upload targets nothing", func(t *testing.T) {
		stub := &cov2DeployStub{}
		srv := httptest.NewServer(stub.handler(t))
		defer srv.Close()
		out, _, err := runCLI(t, "deploy", dir, "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "uploaded generation 7") || !strings.Contains(out, "use --device or --all") {
			t.Fatalf("summary = %q", out)
		}
	})
}

// TestReportBuildWritesEveryWarningShape drives the warning renderer directly: text, file, and
// file:line:column locations, always on the error stream so --json stdout stays parseable.
func TestReportBuildWritesEveryWarningShape(t *testing.T) {
	var out, errOut bytes.Buffer
	reportBuild(&App{Out: &out, Err: &errOut}, &build.Result{Warnings: []build.Diagnostic{
		{Text: "plain warning"},
		{Text: "located warning", File: "src/main.ts"},
		{Text: "precise warning", File: "src/main.ts", Line: 12, Column: 3},
	}})
	for _, want := range []string{
		"warning: plain warning\n",
		"warning: src/main.ts: located warning\n",
		"warning: src/main.ts:12:3: precise warning\n",
	} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("missing %q in %q", want, errOut.String())
		}
	}
	if out.Len() != 0 {
		t.Errorf("warnings must never touch stdout: %q", out.String())
	}
	out.Reset()
	errOut.Reset()
	reportBuild(&App{Out: &out, Err: &errOut}, &build.Result{})
	if errOut.Len() != 0 {
		t.Errorf("no warnings must print nothing, got %q", errOut.String())
	}
}

// TestUploadGenerationAssetRules covers the asset half of the upload against a real
// *build.Project: the flat-asset happy path and each containment refusal the server contract needs.
func TestUploadGenerationAssetRules(t *testing.T) {
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	const token = "fake-upload-token"

	projectWith := func(t *testing.T, extra string, setup func(dir string)) *build.Project {
		t.Helper()
		dir := t.TempDir()
		writeFile(t, dir, "smush.toml", `schema = 1
id = "com.example.assets"
name = "Assets"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
`+extra)
		writeFile(t, dir, "package.json", `{"name":"assets","version":"0.0.0","dependencies":{}}`)
		writeFile(t, dir, "src/main.ts", "export default { ok: true };\n")
		setup(dir)
		p, err := build.LoadProject(dir)
		if err != nil {
			t.Fatalf("LoadProject: %v", err)
		}
		return p
	}
	upload := func(t *testing.T, p *build.Project, srv *httptest.Server) error {
		t.Helper()
		c := &Client{BaseURL: srv.URL, Token: token}
		var out struct {
			Generation int64 `json:"generation"`
		}
		return uploadGeneration(context.Background(), c, p, []byte("bundle"), &out)
	}
	noServer := func(t *testing.T) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("no request may be sent for a locally refused upload")
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("flat assets become asset parts", func(t *testing.T) {
		var fields []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Fatal(err)
			}
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(part)
				fields = append(fields, part.FormName()+"="+part.FileName()+"="+string(body))
			}
			fmt.Fprint(w, `{"generation":3}`)
		}))
		defer srv.Close()
		p := projectWith(t, `assets = "static"
`, func(dir string) {
			writeFile(t, dir, "static/icon.png", "png-bytes")
			writeFile(t, dir, "static/tile.jpg", "jpeg-bytes")
		})
		if err := upload(t, p, srv); err != nil {
			t.Fatalf("upload: %v", err)
		}
		joined := strings.Join(fields, "|")
		for _, want := range []string{"bundle=entry.js=bundle", "asset=icon.png=png-bytes", "asset=tile.jpg=jpeg-bytes", "manifestDraft="} {
			if !strings.Contains(joined, want) {
				t.Errorf("part %q missing from %s", want, joined)
			}
		}
	})

	t.Run("an absent implicit assets directory is skipped", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"generation":1}`)
		}))
		defer srv.Close()
		if err := upload(t, projectWith(t, "", func(string) {}), srv); err != nil {
			t.Fatalf("assets/ is optional: %v", err)
		}
	})

	t.Run("a declared assets directory must exist", func(t *testing.T) {
		err := upload(t, projectWith(t, `assets = "missing"
`, func(string) {}), noServer(t))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("the assets path may not escape the project", func(t *testing.T) {
		for _, bad := range []string{"..", "../outside", "/etc/assets"} {
			err := upload(t, projectWith(t, fmt.Sprintf("assets = %q\n", bad), func(string) {}), noServer(t))
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
			if !strings.Contains(err.Error(), "inside the project") {
				t.Errorf("assets %q: error = %v", bad, err)
			}
		}
	})

	t.Run("nested asset paths are refused", func(t *testing.T) {
		p := projectWith(t, `assets = "assets"
`, func(dir string) { writeFile(t, dir, "assets/inner/deep.png", "x") })
		err := upload(t, p, noServer(t))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "nested") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("symlinked assets are refused", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("needs symlink creation")
		}
		byName := projectWith(t, `assets = "assets"
`, func(dir string) {
			writeFile(t, dir, "outside.bin", "secret")
			if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "outside.bin"), filepath.Join(dir, "assets", "link.bin")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		})
		err := upload(t, byName, noServer(t))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "symlink") {
			t.Errorf("error = %v", err)
		}

		target := t.TempDir()
		writeFile(t, target, "ok.bin", "data")
		byDir := projectWith(t, `assets = "assets"
`, func(dir string) {
			if err := os.Symlink(target, filepath.Join(dir, "assets")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		})
		err = upload(t, byDir, noServer(t))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "symlink") {
			t.Errorf("directory symlink: %v", err)
		}
	})

	t.Run("an unreadable asset is the reader's error", func(t *testing.T) {
		p := projectWith(t, `assets = "assets"
`, func(dir string) {
			writeFile(t, dir, "assets/locked.bin", "data")
			full := filepath.Join(dir, "assets", "locked.bin")
			if err := os.Chmod(full, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(full, 0o600) })
			if _, err := os.ReadFile(full); err == nil {
				t.Skip("running as root: file permissions are not enforced")
			}
		})
		err := upload(t, p, noServer(t))
		if err == nil || problemFrom(err) != nil {
			t.Fatalf("a raw read error must stay raw, got %v", err)
		}
	})

	t.Run("a non-2xx answer without a Problem becomes INTERNAL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
		}))
		defer srv.Close()
		err := upload(t, projectWith(t, "", func(string) {}), srv)
		wantProblemCode(t, err, httpx.CodeInternal)
		if !strings.Contains(err.Error(), "HTTP 502") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a dropped connection becomes UNAVAILABLE", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}))
		defer srv.Close()
		wantProblemCode(t, upload(t, projectWith(t, "", func(string) {}), srv), httpx.CodeUnavailable)
	})

	t.Run("a cleartext remote is refused before the body is built", func(t *testing.T) {
		c := &Client{BaseURL: "http://example.invalid:8080", Token: token}
		err := uploadGeneration(context.Background(), c, projectWith(t, "", func(string) {}), []byte("bundle"), &struct{}{})
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "cleartext") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("an unparsable server URL is INVALID_ARGUMENT", func(t *testing.T) {
		c := &Client{BaseURL: "http://127.0.0.1:%d", Token: token}
		wantProblemCode(t, uploadGeneration(context.Background(), c, projectWith(t, "", func(string) {}),
			[]byte("bundle"), &struct{}{}), httpx.CodeInvalidArgument)
	})
}

// --------------------------------------------------------------------------- sdk

// TestSDKDescribeCoversTheCatalog exercises every render path of `smush sdk describe`: catalog,
// target filter, --json envelope, single method with and without a grant, and both NOT_FOUND shapes.
func TestSDKDescribeCoversTheCatalog(t *testing.T) {
	home := t.TempDir()
	catalog := func(t *testing.T) []map[string]any {
		t.Helper()
		out, _, err := runCLI(t, "sdk", "describe", "--json", "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			OK   bool `json:"ok"`
			Data struct {
				Capabilities []map[string]any `json:"capabilities"`
				Count        int              `json:"count"`
				Target       string           `json:"target"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || !doc.OK {
			t.Fatalf("envelope %q: %v", out, err)
		}
		if doc.Data.Count != len(doc.Data.Capabilities) {
			t.Fatalf("count mismatch: %s", out)
		}
		return doc.Data.Capabilities
	}

	t.Run("the full catalog prints one row per capability", func(t *testing.T) {
		all := catalog(t)
		if len(all) < 10 {
			t.Fatalf("want a populated catalog, got %d", len(all))
		}
		out, errOut, err := runCLI(t, "sdk", "describe", "--home", home)
		if err != nil {
			t.Fatalf("sdk describe: %v (%s)", err, errOut)
		}
		if strings.Count(out, "\n") != len(all) || !strings.Contains(out, "grant=") || !strings.Contains(out, "offline=") {
			t.Fatalf("table mismatch (%d capabilities):\n%s", len(all), out)
		}
	})

	t.Run("--target fills the payload and the table", func(t *testing.T) {
		for _, target := range []string{"watchos", "ios", "android", "preview"} {
			out, _, err := runCLI(t, "sdk", "describe", "--target", target, "--json", "--home", home)
			if err != nil {
				t.Fatalf("--target %s: %v", target, err)
			}
			if !strings.Contains(out, `"target":"`+target+`"`) {
				t.Errorf("target missing from %s", out)
			}
		}
		_, _, err := runCLI(t, "sdk", "describe", "--target", "visionos", "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})

	t.Run("a method detail prints every field", func(t *testing.T) {
		out, errOut, err := runCLI(t, "sdk", "describe", "storage.get", "--home", home)
		if err != nil {
			t.Fatalf("describe storage.get: %v (%s)", err, errOut)
		}
		for _, want := range []string{"storage.get (v", "grant:", "targets:", "location:", "interaction:", "offline:", "timeoutMs:", "errors:", "description:"} {
			if !strings.Contains(out, want) {
				t.Errorf("%q missing from:\n%s", want, out)
			}
		}
	})

	t.Run("a capability without a grant prints none", func(t *testing.T) {
		var noGrant string
		for _, c := range catalog(t) {
			if c["grant"] == nil {
				noGrant, _ = c["id"].(string)
				break
			}
		}
		if noGrant == "" {
			t.Skip("every embedded capability carries a grant")
		}
		human, _, err := runCLI(t, "sdk", "describe", noGrant, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(human, "grant:       none") {
			t.Fatalf("grant=none missing for %s:\n%s", noGrant, human)
		}
	})

	t.Run("a namespace filter matches, a miss does not", func(t *testing.T) {
		out, _, err := runCLI(t, "sdk", "describe", "storage", "--home", home)
		if err != nil || out == "" {
			t.Fatalf("namespace filter: %v", err)
		}
		for _, miss := range []string{"definitely.not.a.capability", "nosuchnamespace"} {
			_, _, err := runCLI(t, "sdk", "describe", miss, "--home", home)
			wantProblemCode(t, err, httpx.CodeNotFound)
		}
	})

	t.Run("a method that does not support the target is NOT_FOUND", func(t *testing.T) {
		for _, c := range catalog(t) {
			targets, _ := c["targets"].([]any)
			if len(targets) == 0 || len(targets) == 4 {
				continue
			}
			id, _ := c["id"].(string)
			_, _, err := runCLI(t, "sdk", "describe", id, "--target", missingTargetOf(targets), "--home", home)
			wantProblemCode(t, err, httpx.CodeNotFound)
			return
		}
		t.Skip("no capability has a partial target list")
	})
}

func missingTargetOf(present []any) string {
	for _, want := range []string{"watchos", "ios", "android", "preview"} {
		found := false
		for _, p := range present {
			if p == want {
				found = true
			}
		}
		if !found {
			return want
		}
	}
	return "preview"
}

// TestSDKPackAndInstallArgumentChecks covers the argument seams of pack/install without building.
func TestSDKPackAndInstallArgumentChecks(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	writeFile(t, proj, "package.json", `{"name":"p","version":"0.0.0","dependencies":{}}`)

	t.Run("pack needs --output", func(t *testing.T) {
		_, _, err := runCLI(t, "sdk", "pack", "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "--output") {
			t.Errorf("error = %v", err)
		}
	})
	t.Run("install needs --project", func(t *testing.T) {
		wantProblemCode(t, onlyErr(runCLI(t, "sdk", "install", "--home", home)), httpx.CodeInvalidArgument)
	})
	t.Run("install needs an existing project", func(t *testing.T) {
		wantProblemCode(t, onlyErr(runCLI(t, "sdk", "install", "--project", filepath.Join(home, "gone"),
			"--kit", home, "--home", home)), httpx.CodeInvalidArgument)
	})
	t.Run("install needs a package.json", func(t *testing.T) {
		wantProblemCode(t, onlyErr(runCLI(t, "sdk", "install", "--project", t.TempDir(), "--kit", home,
			"--home", home)), httpx.CodeNotFound)
	})
	t.Run("a kit directory without kit.json is NOT_FOUND", func(t *testing.T) {
		wantProblemCode(t, onlyErr(runCLI(t, "sdk", "install", "--project", proj, "--kit", filepath.Join(home, "no-kit"),
			"--home", home)), httpx.CodeNotFound)
	})
	t.Run("with no kit anywhere the remedy names --kit", func(t *testing.T) {
		t.Setenv("SMUSH_SDK_KIT", "")
		err := onlyErr(runCLI(t, "sdk", "install", "--project", proj, "--home", home))
		wantProblemCode(t, err, httpx.CodeNotFound)
		if !strings.Contains(err.Error(), "--kit") {
			t.Errorf("error = %v", err)
		}
	})
}

// onlyErr keeps the argument-validation cases readable: runCLI returns two streams plus the error.
func onlyErr(_ string, _ string, err error) error { return err }

// TestSDKInstallCopiesAHandBuiltKit installs a kit assembled in the test (tarball + SRI manifest)
// so the install summary and the rewritten dependency list are exercised.
func TestSDKInstallCopiesAHandBuiltKit(t *testing.T) {
	kit := t.TempDir()
	body := tarballOf(t, "package.json", `{"name":"@smush/runtime","version":"9.9.9","main":"index.js"}`)
	sum := sha512.Sum512(body)
	if err := os.WriteFile(filepath.Join(kit, "smush-runtime.tgz"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"kitVersion":          "9.9.9",
		"capabilitiesCatalog": "catalog.json",
		"reactVersion":        "19.3.1",
		"packages": []any{map[string]any{
			"name": "@smush/runtime", "version": "9.9.9", "file": "smush-runtime.tgz",
			"integrity": "sha512-" + base64.StdEncoding.EncodeToString(sum[:]),
			"license":   "Apache-2.0", "exports": map[string]any{".": "./index.js"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "kit.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	proj := t.TempDir()
	pkgJSON := "{\n  \"name\": \"app\",\n  \"dependencies\": {\n    \"@smush/runtime\": \"0.1.0\",\n    \"other\": \"1.0.0\"\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errOut, err := runCLI(t, "sdk", "install", "--project", proj, "--kit", kit, "--home", t.TempDir())
	if err != nil {
		t.Fatalf("sdk install: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "installed SDK kit 9.9.9") || !strings.Contains(out, "updated @smush/runtime=") {
		t.Fatalf("output = %q", out)
	}
	if _, err := os.Stat(filepath.Join(proj, "vendor", "smush-sdk", "smush-runtime.tgz")); err != nil {
		t.Errorf("tarball not copied: %v", err)
	}
	installed, _ := os.ReadFile(filepath.Join(proj, "package.json"))
	if !strings.Contains(string(installed), "file:./vendor/smush-sdk/smush-runtime.tgz") ||
		!strings.Contains(string(installed), `"other": "1.0.0"`) {
		t.Errorf("package.json rewritten wrong:\n%s", installed)
	}
	// The same version again is not a downgrade.
	if _, _, err := runCLI(t, "sdk", "install", "--project", proj, "--kit", kit, "--home", t.TempDir(), "--json"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
}

func tarballOf(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "package/" + name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// --------------------------------------------------------------------------- skills

// TestSkillsCommandsCoverListInstallUninstall drives the whole CLI-02 surface: the embedded list, a
// dry-run plan, a real install, the idempotent re-install, a modified file needing --force, and
// uninstall with and without something to remove.
func TestSkillsCommandsCoverListInstallUninstall(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	skillDir := filepath.Join(proj, ".claude", "skills")

	t.Run("list prints names, descriptions and files", func(t *testing.T) {
		out, errOut, err := runCLI(t, "skills", "list", "--home", home)
		if err != nil {
			t.Fatalf("skills list: %v (%s)", err, errOut)
		}
		if strings.Count(out, "\n") < 3 || !strings.Contains(out, "  SKILL.md") {
			t.Fatalf("unexpected list output:\n%s", out)
		}
		out, _, err = runCLI(t, "skills", "list", "--json", "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			OK   bool `json:"ok"`
			Data struct {
				Skills []struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"skills"`
				Agents []string
				Scopes []string
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || !doc.OK {
			t.Fatalf("envelope %q: %v", out, err)
		}
		if len(doc.Data.Skills) == 0 || doc.Data.Skills[0].Name == "" || len(doc.Data.Agents) != 3 || len(doc.Data.Scopes) != 2 {
			t.Fatalf("payload incomplete: %s", out)
		}
	})

	t.Run("dry-run plans without writing", func(t *testing.T) {
		out, _, err := runCLI(t, "skills", "install", "--agent", "codex", "--scope", "project",
			"--project", proj, "--dry-run", "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out, "planned ") || !strings.Contains(out, "create     SKILL.md") {
			t.Fatalf("plan output:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(proj, ".agents")); !os.IsNotExist(err) {
			t.Fatalf("--dry-run wrote files: %v", err)
		}
	})

	t.Run("install writes the tree, the marker and is idempotent", func(t *testing.T) {
		out, errOut, err := runCLI(t, "skills", "install", "--agent", "claude-code", "--scope", "project",
			"--project", proj, "--home", home)
		if err != nil {
			t.Fatalf("skills install: %v (%s)", err, errOut)
		}
		if !strings.HasPrefix(out, "installed ") || !strings.Contains(out, ".smush-skill.json") {
			t.Fatalf("install output:\n%s", out)
		}
		if _, err := os.Stat(skillDir); err != nil {
			t.Fatalf("skill tree missing: %v", err)
		}
		out, _, err = runCLI(t, "skills", "install", "--agent", "claude-code", "--scope", "project",
			"--project", proj, "--home", home)
		if err != nil {
			t.Fatalf("reinstall: %v", err)
		}
		if !strings.Contains(out, "unchanged") {
			t.Errorf("an unchanged re-install should say so:\n%s", out)
		}
	})

	t.Run("a modified owned file needs --force and is kept on uninstall", func(t *testing.T) {
		skill := filepath.Join(skillDir, "smush-app-development", "SKILL.md")
		if err := os.WriteFile(skill, []byte("hand edited\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := runCLI(t, "skills", "install", "--agent", "claude-code", "--scope", "project",
			"--project", proj, "--home", home); err == nil {
			t.Fatal("a locally modified owned file must not be replaced silently")
		}
		out, _, err := runCLI(t, "skills", "install", "--agent", "claude-code", "--scope", "project",
			"--project", proj, "--force", "--home", home)
		if err != nil {
			t.Fatalf("--force install: %v", err)
		}
		if !strings.Contains(out, "replaced") {
			t.Errorf("expected a replaced action:\n%s", out)
		}
		out, _, err = runCLI(t, "skills", "uninstall", "--agent", "claude-code", "--scope", "project",
			"--project", proj, "--home", home)
		if err != nil {
			t.Fatalf("uninstall: %v", err)
		}
		if !strings.Contains(out, "removed") {
			t.Fatalf("uninstall output:\n%s", out)
		}
		if _, err := os.Stat(skill); err == nil {
			t.Error("the skill file survived the uninstall")
		}
	})

	t.Run("uninstall with nothing installed says so", func(t *testing.T) {
		out, errOut, err := runCLI(t, "skills", "uninstall", "--agent", "generic", "--scope", "project",
			"--project", t.TempDir(), "--home", home)
		if err != nil {
			t.Fatalf("empty uninstall: %v (%s)", err, errOut)
		}
		if !strings.Contains(out, "nothing to remove") {
			t.Fatalf("output = %q", out)
		}
	})

	t.Run("bad agent and scope values are INVALID_ARGUMENT", func(t *testing.T) {
		wantProblemCode(t, onlyErr(runCLI(t, "skills", "install", "--agent", "copilot", "--scope", "project",
			"--project", proj, "--home", home)), httpx.CodeInvalidArgument)
		wantProblemCode(t, onlyErr(runCLI(t, "skills", "install", "--agent", "codex", "--scope", "machine",
			"--home", home)), httpx.CodeInvalidArgument)
		wantProblemCode(t, onlyErr(runCLI(t, "skills", "uninstall", "--agent", "codex", "--home", home)),
			httpx.CodeInvalidArgument)
		wantProblemCode(t, onlyErr(runCLI(t, "skills", "install", "--agent", "codex", "--scope", "project",
			"no-such-skill", "--home", home)), httpx.CodeNotFound)
	})

	t.Run("user scope honours --user-home", func(t *testing.T) {
		fakeHome := t.TempDir()
		if _, _, err := runCLI(t, "skills", "install", "--agent", "codex", "--scope", "user",
			"--user-home", fakeHome, "--home", home); err != nil {
			t.Fatalf("user install: %v", err)
		}
		if _, err := os.Stat(filepath.Join(fakeHome, ".agents", "skills")); err != nil {
			t.Errorf("user-scope install landed elsewhere: %v", err)
		}
		out, _, err := runCLI(t, "skills", "uninstall", "--agent", "codex", "--scope", "user",
			"--user-home", fakeHome, "--home", home)
		if err != nil || !strings.Contains(out, "removed") {
			t.Fatalf("user uninstall: %v (%q)", err, out)
		}
	})
}

// --------------------------------------------------------------------------- admin / serve

// TestServerHealthyDecisions pins the M1-R-011 probe: only a real answer is healthy, any HTTP
// status counts, a self-signed local TLS endpoint is probed, and a malformed URL is never a request.
func TestServerHealthyDecisions(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer live.Close()
	tlsLive := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{}")
	}))
	defer tlsLive.Close()

	for _, tc := range []struct {
		name, url string
		want      bool
	}{
		{"empty", "", false},
		{"whitespace", "   ", false},
		{"no scheme", "127.0.0.1:1", false},
		{"unsupported scheme", "ftp://127.0.0.1:21", false},
		{"unparsable", "http://[::1", false},
		{"closed loopback port", deadServerURL(t), false},
		{"any status counts as an answer", live.URL, true},
		{"trailing slash is trimmed", live.URL + "/", true},
		{"self-signed https", tlsLive.URL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := serverHealthy(context.Background(), tc.url); got != tc.want {
				t.Errorf("serverHealthy(%q) = %v, want %v", tc.url, got, tc.want)
			}
		})
	}

	t.Run("the lock-held remedy without a configured server", func(t *testing.T) {
		p := errServerHoldsLock("")
		if p.Code != httpx.CodeUnavailable || !strings.Contains(p.Message, "the local server") {
			t.Errorf("problem = %+v", p)
		}
	})
}

// TestSetPasswordRefusesWhenTheLockIsHeld covers the authoritative guard: the probe sees nothing,
// the instance lock does, and no database is opened.
func TestSetPasswordRefusesWhenTheLockIsHeld(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}
	release, err := config.Lock(paths)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	code, _, errText := runReviewCLI(t, newReviewApp(), "admin", "set-password", "--server", "", "--home", home)
	if code != 7 || !strings.Contains(errText, "owns this data directory") {
		t.Fatalf("exit %d, stderr %q", code, errText)
	}
	assertNoDB(t, paths)
}

// TestSetPasswordEmptyInputIsRefused covers the prompt failure before any filesystem work.
func TestSetPasswordEmptyInputIsRefused(t *testing.T) {
	home := t.TempDir()
	code, _, errText := runReviewCLI(t, &App{input: strings.NewReader("\n")}, "admin", "set-password",
		"--server", deadServerURL(t), "--home", home)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stderr %q)", code, errText)
	}
	if !strings.Contains(errText, "password") {
		t.Fatalf("stderr = %q", errText)
	}
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDB(t, paths)
}

// TestServeRejectsInsecureConfigurationBeforeStartingAnything covers the validation failures that
// must exit before a socket is opened. No case below reaches api.New.
func TestServeRejectsInsecureConfigurationBeforeStartingAnything(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct{ name, arg, want string }{
		{"cleartext on a public interface", "--listen=0.0.0.0:8080", "not loopback"},
		{"tls cert without a key", "--tls-cert=/tmp/cert.pem", "must be set together"},
		{"tls key without a cert", "--tls-key=/tmp/key.pem", "must be set together"},
		{"listen is not host:port", "--listen=not-an-address", "listen"},
		{"port is not numeric", "--listen=127.0.0.1:http", "numeric port"},
		{"no room for the preview port", "--listen=127.0.0.1:65535", "no room"},
		{"preview listen is not host:port", "--preview-listen=oops", "preview_listen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := onlyErr(runCLI(t, "serve", tc.arg, "--home", home))
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q must mention %q", err, tc.want)
			}
		})
	}

	t.Run("a broken server.toml is reported", func(t *testing.T) {
		h := t.TempDir()
		writeServerToml(t, h, "listen = ")
		err := onlyErr(runCLI(t, "serve", "--home", h))
		if err == nil || !strings.Contains(err.Error(), "config:") {
			t.Fatalf("want the loader error, got %v", err)
		}
		if exitCode(err) != 1 {
			t.Errorf("a raw config failure exits %d, want 1", exitCode(err))
		}
	})

	// With --server set the pre-run skips the config, so serve's own LoadServer failure is the
	// classified INVALID_ARGUMENT the command contract promises.
	t.Run("unknown keys in server.toml are reported", func(t *testing.T) {
		h := t.TempDir()
		writeServerToml(t, h, "not_a_setting = 1\n")
		err := onlyErr(runCLI(t, "serve", "--home", h, "--server", "http://127.0.0.1:8080"))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("an unresolvable home is reported before anything starts", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("SMUSH_HOME", "")
		err := onlyErr(runCLI(t, "serve", "--home", "~"))
		if err == nil {
			t.Fatal("want the home failure")
		}
		if !strings.Contains(err.Error(), "SMUSH_HOME") && problemFrom(err) == nil {
			t.Errorf("the failure must name the remedy or be a Problem: %v", err)
		}
	})
}

// TestDashboardPaths covers the dashboard verb and the browser hook.
func TestDashboardPaths(t *testing.T) {
	t.Run("--no-open prints the URL", func(t *testing.T) {
		out, _, err := runCLI(t, "dashboard", "--no-open", "--server", "http://127.0.0.1:8080", "--home", t.TempDir())
		if err != nil || strings.TrimSpace(out) != "http://127.0.0.1:8080" {
			t.Fatalf("out=%q err=%v", out, err)
		}
		out, _, err = runCLI(t, "dashboard", "--no-open", "--server", "http://127.0.0.1:8080///",
			"--home", t.TempDir(), "--json")
		var doc struct {
			Data map[string]any `json:"data"`
		}
		if err != nil || json.Unmarshal([]byte(out), &doc) != nil || doc.Data["url"] != "http://127.0.0.1:8080" {
			t.Fatalf("json mode: out=%q err=%v", out, err)
		}
	})

	t.Run("a non-browser URL is a usage error", func(t *testing.T) {
		for _, bad := range []string{"file:///etc/passwd", "-flag", "http://", "not a url", "https://user@host/", "http://127.0.0.1:1/\x7f", strings.Repeat("u", 200) + "\t"} {
			wantProblemCode(t, onlyErr(runCLI(t, "dashboard", "--no-open", "--server", bad, "--home", t.TempDir())),
				httpx.CodeInvalidArgument)
		}
	})

	t.Run("a launched opener is not reported as an error", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("the desktop opener differs on this platform")
		}
		t.Setenv("DISPLAY", ":0")
		t.Setenv("WAYLAND_DISPLAY", "")
		fake := t.TempDir()
		marker := filepath.Join(fake, "called")
		script := filepath.Join(fake, "xdg-open")
		if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := openBrowserIfAvailable("http://127.0.0.1:8080"); err != nil {
			t.Fatalf("a started opener must not report an error: %v", err)
		}
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(marker); err == nil {
				return
			}
		}
		t.Error("the fake opener was never invoked")
	})

	t.Run("headless environments open nothing", func(t *testing.T) {
		switch runtime.GOOS {
		case "darwin", "windows":
			t.Skip("desktop platforms always have an opener")
		}
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		if err := openBrowserIfAvailable("http://127.0.0.1:8080"); err != nil {
			t.Fatalf("headless must be a no-op, got %v", err)
		}
		wantProblemCode(t, openBrowserIfAvailable("javascript:alert(1)"), httpx.CodeInvalidArgument)
	})

	t.Run("a long URL is truncated in the error", func(t *testing.T) {
		long := "http://127.0.0.1:8080/" + strings.Repeat("a", 200)
		if got := redactURL(long); len(got) != 120 || !strings.HasSuffix(got, "...") {
			t.Errorf("redactURL truncated to %d chars", len(got))
		}
		if got := redactURL("http://short"); got != "http://short" {
			t.Errorf("short URLs must pass through, got %q", got)
		}
	})
}

// --------------------------------------------------------------------------- seams

// TestRunChildCoversItsOwnFailures covers dev's reuse seam: an unregistered or body-less child is
// an INTERNAL Problem rather than a nil dereference, and a real child inherits the caller's context.
func TestRunChildCoversItsOwnFailures(t *testing.T) {
	app := &App{Out: io.Discard, Err: io.Discard, input: strings.NewReader("")}
	root := newRoot(app)
	parent := &cobra.Command{Use: "parent"}

	for _, path := range []string{"no-such-command", "apps", "devices"} {
		err := runChild(root, parent, path)
		wantProblemCode(t, err, httpx.CodeInternal)
		if !strings.Contains(err.Error(), "not available") {
			t.Errorf("path %q: error = %v", path, err)
		}
	}

	ran := false
	root.AddCommand(&cobra.Command{Use: "probe", RunE: func(c *cobra.Command, args []string) error {
		ran = true
		if c.Context() == nil {
			t.Error("runChild must hand down a context")
		}
		if len(args) != 1 || args[0] != "arg" {
			t.Errorf("args = %v", args)
		}
		return nil
	}})
	if err := runChild(root, parent, "probe", "arg"); err != nil || !ran {
		t.Fatalf("runChild probe: %v (ran=%v)", err, ran)
	}
}

// TestDevReportsAChildFailure keeps `smush dev` honest: the deploy child's Problem is reported
// unchanged, and a non-JSON upload answer surfaces as a decode error rather than a panic.
func TestDevReportsAChildFailure(t *testing.T) {
	dir := guestProject(t, fillerSource(2))
	t.Setenv("SMUSH_TOKEN", "fake-dev-token")
	t.Setenv("DISPLAY", ":0")

	rejected := problemServer(t, http.StatusForbidden, httpx.CodeForbidden, "upload not allowed")
	wantProblemCode(t, onlyErr(runCLI(t, "dev", "--project", dir, "--home", t.TempDir(), "--server", rejected.URL)),
		httpx.CodeForbidden)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<html>not json</html>")
	}))
	defer srv.Close()
	err := onlyErr(runCLI(t, "dev", "--project", dir, "--home", t.TempDir(), "--server", srv.URL))
	if err == nil || (!strings.Contains(err.Error(), "decode") && !strings.Contains(err.Error(), "invalid character")) {
		t.Fatalf("want a decode failure from the upload, got %v", err)
	}
}

// TestBuildOutputHandling covers the build verb's output paths: an explicit --output, the
// manifest.json collision guard, an uncreatable destination and a failing bundle.
func TestBuildOutputHandling(t *testing.T) {
	dir := guestProject(t, fillerSource(3))
	home := t.TempDir()

	t.Run("explicit output writes the bundle and the manifest beside it", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "dist")
		bundle := filepath.Join(outDir, "app.js")
		out, errOut, err := runCLI(t, "build", "--project", dir, "--output", bundle, "--minify",
			"--target", "watchos", "--json")
		if err != nil {
			t.Fatalf("build: %v (%s)", err, errOut)
		}
		if !strings.Contains(out, `"bundlePath":`) || !strings.Contains(out, `"manifestPath":`) {
			t.Fatalf("payload = %s", out)
		}
		for _, f := range []string{bundle, filepath.Join(outDir, "manifest.json")} {
			if _, err := os.Stat(f); err != nil {
				t.Errorf("%s not written: %v", f, err)
			}
		}
	})

	t.Run("the bundle may not overwrite the manifest", func(t *testing.T) {
		err := onlyErr(runCLI(t, "build", "--project", dir, "--output", filepath.Join(home, "manifest.json")))
		if err == nil || !strings.Contains(err.Error(), "manifest.json") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("an uncreatable output directory is reported", func(t *testing.T) {
		blocker := filepath.Join(home, "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if onlyErr(runCLI(t, "build", "--project", dir, "--output", filepath.Join(blocker, "sub", "b.js"))) == nil {
			t.Fatal("want a write failure")
		}
	})

	t.Run("a broken entry point is reported", func(t *testing.T) {
		broken := t.TempDir()
		writeFile(t, broken, "smush.toml", "schema = 1\nid = \"com.example.broken\"\nname = \"Broken\"\nentry = \"src/main.ts\"\nentry_kind = \"script\"\ntargets = [\"preview\"]\n")
		writeFile(t, broken, "package.json", `{"name":"broken","version":"0.0.0","dependencies":{}}`)
		writeFile(t, broken, "src/main.ts", "this is not typescript !!!\n")
		if onlyErr(runCLI(t, "build", "--project", broken)) == nil {
			t.Fatal("want a bundle failure")
		}
	})
}

// TestDebugSeamsCoverScreenshotAndFailures drives the screenshot writer, the failure renderer and
// the --wait rewrite directly: those are how device commands fail in production.
func TestDebugSeamsCoverScreenshotAndFailures(t *testing.T) {
	t.Run("writeDebugScreenshot refuses every malformed payload", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "shot.png")
		for name, v := range map[string]any{
			"not an object":  "png",
			"no png key":     map[string]any{"width": 1},
			"png not string": map[string]any{"png": 42},
			"png not base64": map[string]any{"png": "!!!not base64!!!"},
			"not a PNG":      map[string]any{"png": base64.StdEncoding.EncodeToString([]byte("JPEG"))},
			"broken header":  map[string]any{"png": base64.StdEncoding.EncodeToString(append(append([]byte(nil), pngMagic...), 1, 2, 3))},
		} {
			if _, err := writeDebugScreenshot(target, v); err == nil {
				t.Errorf("%s: want a Problem", name)
			} else {
				wantProblemCode(t, err, httpx.CodeInternal)
			}
		}
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Error("a rejected screenshot must not leave a file behind")
		}
	})

	t.Run("writeOwnerOnly reports its failures", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-dir", "shot.png")
		err := writeOwnerOnly(missing, []byte("x"))
		wantProblemCode(t, err, httpx.CodeInternal)
		if !strings.Contains(err.Error(), "temporary file") {
			t.Errorf("error = %v", err)
		}
		// A directory destination: the rename cannot replace a non-empty directory.
		dir := t.TempDir()
		nested := filepath.Join(dir, "destination-dir")
		if err := os.MkdirAll(filepath.Join(nested, "not-empty"), 0o700); err != nil {
			t.Fatal(err)
		}
		wantProblemCode(t, writeOwnerOnly(nested, []byte("x")), httpx.CodeInternal)
		target := filepath.Join(dir, "weird*.png")
		if err := writeOwnerOnly(target, []byte("data")); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(target); string(b) != "data" {
			t.Errorf("content = %q", b)
		}
	})

	t.Run("debugCommandFailure reshapes every payload", func(t *testing.T) {
		for _, tc := range []struct {
			name, code, msg string
			v               any
		}{
			{"nil", httpx.CodeInternal, "device command failed", nil},
			{"a real problem", httpx.CodeForbidden, "capability not granted", map[string]any{"code": "FORBIDDEN", "message": "capability not granted"}},
			{"message only", httpx.CodeInternal, "the guest died", map[string]any{"message": "the guest died"}},
			{"blank message", httpx.CodeInternal, "device command failed", map[string]any{"message": "   "}},
			{"array payload", httpx.CodeInternal, "device command failed", []any{"boom"}},
			{"unencodable", httpx.CodeInternal, "device command failed", make(chan int)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := debugCommandFailure(tc.v)
				wantProblemCode(t, err, tc.code)
				if !strings.Contains(err.Error(), tc.msg) {
					t.Errorf("error = %v must mention %q", err, tc.msg)
				}
			})
		}
	})

	t.Run("debugWaitError only rewrites deadline causes", func(t *testing.T) {
		ctx, cancel := context.WithTimeoutCause(context.Background(), time.Millisecond, context.DeadlineExceeded)
		defer cancel()
		<-ctx.Done()
		err := debugWaitError(ctx, "command submission", time.Millisecond, errors.New("boom"))
		wantProblemCode(t, err, httpx.CodeTimeout)
		if !strings.Contains(err.Error(), "within --wait") {
			t.Errorf("error = %v", err)
		}
		if got := debugWaitError(context.Background(), "x", time.Second, errors.New("other")); got.Error() != "other" {
			t.Errorf("a non-deadline error must pass through, got %v", got)
		}
	})

	t.Run("printDebugCommand masks the base64 blob in text mode", func(t *testing.T) {
		var out, errOut bytes.Buffer
		app := &App{Out: &out, Err: &errOut, input: strings.NewReader("")}
		png := testPNG(t, 2, 2)
		dst := filepath.Join(t.TempDir(), "cap*.png")
		err := printDebugCommand(app, "screenshot", dst, map[string]any{
			"status": "done",
			"result": map[string]any{"png": base64.StdEncoding.EncodeToString(png)},
		})
		if err != nil {
			t.Fatalf("printDebugCommand: %v", err)
		}
		if !strings.Contains(out.String(), "screenshot ") || !strings.Contains(out.String(), "2x2") {
			t.Fatalf("saved line missing:\n%s", out.String())
		}
		if strings.Contains(out.String(), base64.StdEncoding.EncodeToString(png)) {
			t.Error("the base64 blob must be masked")
		}
	})
}
