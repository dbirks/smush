package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// cov2Recorder is a programmable control-API stub: it records method+URI+body per request so a
// test can assert the exact route and JSON the CLI sent.
type cov2Recorder struct {
	t    *testing.T
	mu   sync.Mutex
	seen []string
	body []string
}

func (r *cov2Recorder) note(req *http.Request, payload []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, req.Method+" "+req.URL.RequestURI())
	r.body = append(r.body, string(payload))
}

func (r *cov2Recorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

func (r *cov2Recorder) bodies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.body...)
}

// cov2ServeFunc builds a recording server whose body depends on the request.
func cov2ServeFunc(t *testing.T, r *cov2Recorder, h func(w http.ResponseWriter, req *http.Request, payload []byte)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		payload, _ := io.ReadAll(req.Body)
		r.note(req, payload)
		w.Header().Set("Content-Type", "application/json")
		h(w, req, payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// --------------------------------------------------------------------------- ui

// TestUICommandsValidateArgumentsBeforeTalkingToTheServer pins the local guards of every `smush
// ui` verb: a missing --session and the wrong argument count are INVALID_ARGUMENT failures raised
// without a single request.
func TestUICommandsValidateArgumentsBeforeTalkingToTheServer(t *testing.T) {
	rec := &cov2Recorder{t: t}
	srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"code":"INTERNAL","message":"the stub must not be reached"}}`)
	})
	cases := []struct {
		name string
		args []string
	}{
		{"snapshot without session", []string{"ui", "snapshot"}},
		{"tap without session", []string{"ui", "tap", "ref-1"}},
		{"tap without ref", []string{"ui", "tap", "--session", "sess-1"}},
		{"tap with two refs", []string{"ui", "tap", "--session", "sess-1", "a", "b"}},
		{"inspect without ref", []string{"ui", "inspect", "--session", "sess-1"}},
		{"input without text", []string{"ui", "input", "--session", "sess-1", "ref-1"}},
		{"input with three args", []string{"ui", "input", "--session", "sess-1", "r", "t", "x"}},
		{"scroll without ref", []string{"ui", "scroll", "--session", "sess-1"}},
		{"wait without text", []string{"ui", "wait", "--session", "sess-1"}},
		{"logs with an argument", []string{"ui", "logs", "--session", "sess-1", "extra"}},
		{"snapshot with an argument", []string{"ui", "snapshot", "--session", "sess-1", "extra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, err := runCLI(t, append(tc.args, "--server", srv.URL, "--home", t.TempDir())...)
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
			if exitCode(err) != 2 {
				t.Errorf("exit code = %d, want 2 (%v)", exitCode(err), err)
			}
			if strings.Contains(errOut, "must not be reached") {
				t.Errorf("the guard reached the server: %s", errOut)
			}
		})
	}
	if got := len(rec.requests()); got != 0 {
		t.Fatalf("validation failures reached the server: %v", rec.requests())
	}
}

// TestUIRelayPayloadsAndOutput covers each verb's payload shape, the --timeout-ms flag and both
// render modes of printRelay (element table in text mode, raw JSON in --json mode).
func TestUIRelayPayloadsAndOutput(t *testing.T) {
	rec := &cov2Recorder{t: t}
	srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		fmt.Fprint(w, `{"status":"ok","result":{"elements":[{"ref":"@1","role":"button","label":"Run"},{"ref":"@2","role":"text","label":"hello"}]}}`)
	})
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-relay-token")

	cases := []struct {
		name string
		args []string
		verb string
		want string // substring of the JSON "args" object
	}{
		{"snapshot", []string{"ui", "snapshot"}, "snapshot", `{}`},
		{"tap", []string{"ui", "tap", "@1"}, "tap", `"ref":"@1"`},
		{"inspect", []string{"ui", "inspect", "@1"}, "inspect", `"ref":"@1"`},
		{"input", []string{"ui", "input", "@1", "smush"}, "input", `"text":"smush"`},
		{"scroll", []string{"ui", "scroll", "@1", "--direction", "up"}, "scroll", `"direction":"up"`},
		{"wait", []string{"ui", "wait", "ready"}, "wait", `"text":"ready"`},
		{"logs", []string{"ui", "logs"}, "logs", `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec.mu.Lock()
			rec.seen, rec.body = nil, nil
			rec.mu.Unlock()
			out, errOut, err := runCLI(t, append(append([]string{}, tc.args...), "--session", "sess-1", "--server", srv.URL, "--home", home)...)
			if err != nil {
				t.Fatalf("ui %s: %v (%s)", tc.verb, err, errOut)
			}
			// Text mode renders one "ref role label" line per element.
			if !strings.Contains(out, `@1 button "Run"`) || !strings.Contains(out, `@2 text "hello"`) {
				t.Fatalf("element table missing:\n%s", out)
			}
			bodies := rec.bodies()
			if len(bodies) != 1 {
				t.Fatalf("want one request, got %v", rec.requests())
			}
			var sent struct {
				Command string         `json:"command"`
				Args    map[string]any `json:"args"`
			}
			if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
				t.Fatalf("request body %q: %v", bodies[0], err)
			}
			if sent.Command != tc.verb {
				t.Errorf("command = %s, want %s", sent.Command, tc.verb)
			}
			encoded, _ := json.Marshal(sent.Args)
			if tc.want != "{}" && !strings.Contains(string(encoded), strings.Trim(tc.want, "{}")) {
				t.Errorf("args = %s, want substring %s", encoded, tc.want)
			}
			if !strings.Contains(rec.requests()[0], "/api/v1/preview/sessions/sess-1/commands") {
				t.Errorf("route = %s", rec.requests()[0])
			}
		})
	}

	t.Run("--json returns the raw result and --timeout-ms is forwarded", func(t *testing.T) {
		rec.mu.Lock()
		rec.seen, rec.body = nil, nil
		rec.mu.Unlock()
		out, _, err := runCLI(t, "ui", "snapshot", "--session", "sess-1", "--timeout-ms", "250",
			"--server", srv.URL, "--home", home, "--json")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			OK   bool           `json:"ok"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || !doc.OK {
			t.Fatalf("bad envelope %q: %v", out, err)
		}
		if len(doc.Data["elements"].([]any)) != 2 {
			t.Fatalf("elements lost: %s", out)
		}
		if !strings.Contains(rec.bodies()[0], `"timeoutMs":250`) {
			t.Errorf("timeoutMs missing from %s", rec.bodies()[0])
		}
	})

	t.Run("printRelay falls back to raw JSON for non-snapshot results", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			fmt.Fprint(w, `{"status":"ok","result":{"scrolled":true}}`)
		})
		out, _, err := runCLI(t, "ui", "scroll", "@1", "--session", "sess-1", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(out) != `{"scrolled":true}` {
			t.Fatalf("fallback output = %q", out)
		}
	})

	t.Run("element entries that are not objects are skipped", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"ok","result":{"elements":["junk",{"ref":"@9","role":"switch"}]}}`)
		}))
		defer srv.Close()
		out, _, err := runCLI(t, "ui", "snapshot", "--session", "sess-1", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "junk") {
			t.Fatalf("non-object element printed: %q", out)
		}
		// A missing label prints as an empty quoted string.
		if !strings.Contains(out, `@9 switch ""`) || strings.Contains(out, "%!") {
			t.Fatalf("element with no label missing: %q", out)
		}
	})
}

// TestUIRelayFailures covers every failure shape relayCommand can return: an invalid session id,
// a failed command carrying a device Problem, STALE_REVISION reworded for the CLI user, a failure
// with no error payload, and a transport failure.
func TestUIRelayFailures(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-relay-token")

	t.Run("invalid session id is refused locally", func(t *testing.T) {
		for _, bad := range []string{"a/b", "a\\b", "a?b", "a#b"} {
			rec := &cov2Recorder{t: t}
			srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {})
			_, _, err := runCLI(t, "ui", "snapshot", "--session", bad, "--server", srv.URL, "--home", home)
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
			if len(rec.requests()) != 0 {
				t.Fatalf("session %q reached the server: %v", bad, rec.requests())
			}
		}
	})

	t.Run("failed command carries the device problem", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"failed","error":{"code":"TIMEOUT","message":"guest did not answer","retryable":true}}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "tap", "@1", "--session", "sess-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeTimeout)
	})

	t.Run("stale revision is reworded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"failed","error":{"code":"STALE_REVISION","message":"revision 4 is gone","retryable":false}}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "snapshot", "--session", "sess-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeStaleRevision)
		if exitCode(err) != 6 {
			t.Errorf("exit code = %d, want 6", exitCode(err))
		}
		if !strings.Contains(err.Error(), "take a new snapshot") {
			t.Errorf("remedy missing: %v", err)
		}
	})

	t.Run("failure without an error payload becomes INTERNAL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"failed"}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "wait", "ready", "--session", "sess-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInternal)
	})

	t.Run("transport failure is UNAVAILABLE with the serve remedy", func(t *testing.T) {
		_, _, err := runCLI(t, "ui", "snapshot", "--session", "sess-1", "--server", deadServerURL(t), "--home", home)
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})

	t.Run("a too-open token file is refused before the request", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix permissions")
		}
		h := t.TempDir()
		cfg := filepath.Join(h, "config")
		if err := os.MkdirAll(cfg, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg, "admin-token"), []byte("fake-token"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_TOKEN", "")
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {})
		_, _, err := runCLI(t, "ui", "snapshot", "--session", "sess-1", "--server", srv.URL, "--home", h)
		wantProblemCode(t, err, httpx.CodeForbidden)
		if exitCode(err) != 4 {
			t.Errorf("exit code = %d, want 4", exitCode(err))
		}
		if len(rec.requests()) != 0 {
			t.Errorf("a refused credential reached the wire: %v", rec.requests())
		}
	})

}

// TestUIScreenshotWritesOwnerOnlyPNG covers the screenshot branch: the base64 PNG is decoded and
// written through writeOwnerOnly, --output is mandatory, and a malformed reply is INTERNAL.
func TestUIScreenshotWritesOwnerOnlyPNG(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-relay-token")
	encoded := base64.StdEncoding.EncodeToString(testPNG(t, 2, 3))

	t.Run("happy path writes the file and prints the path", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"status":"ok","result":{"width":2,"height":3,"png":%q}}`, encoded)
		}))
		defer srv.Close()
		dst := filepath.Join(t.TempDir(), "shot.png")
		out, _, err := runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home, "--output", dst)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(out) != dst {
			t.Fatalf("human output = %q, want the path", out)
		}
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if runtimePerm(info) != "600" {
			t.Errorf("screenshot mode = %s, want 600", runtimePerm(info))
		}
		data, _ := os.ReadFile(dst)
		if len(data) == 0 || data[1] != 'P' {
			t.Errorf("PNG signature missing (%d bytes)", len(data))
		}

		out, _, err = runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home, "--output", dst, "--json")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("json mode must print one envelope: %q (%v)", out, err)
		}
		if doc.Data["output"] != dst {
			t.Errorf("data.output = %v", doc.Data["output"])
		}
	})

	t.Run("--output is required", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"status":"ok","result":{"png":%q}}`, encoded)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "--output") {
			t.Errorf("error must name the flag: %v", err)
		}
	})

	t.Run("a non-object result is INTERNAL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"ok","result":"nope"}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home,
			"--output", filepath.Join(t.TempDir(), "x.png"))
		wantProblemCode(t, err, httpx.CodeInternal)
	})

	t.Run("a result without png is INTERNAL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"ok","result":{"width":2}}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home,
			"--output", filepath.Join(t.TempDir(), "x.png"))
		wantProblemCode(t, err, httpx.CodeInternal)
	})

	t.Run("undecodable png is the decoder's error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"status":"ok","result":{"png":"!!!not base64!!!"}}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "ui", "screenshot", "--session", "sess-1", "--server", srv.URL, "--home", home,
			"--output", filepath.Join(t.TempDir(), "x.png"))
		if err == nil || problemFrom(err) != nil {
			t.Fatalf("want the raw base64 error, got %v", err)
		}
	})
}

// TestRuntimeEvalCoversFileInput covers `smush runtime eval`: both flags are mandatory, the file
// must exist and stay under 64 KiB, and the code travels as {code}.
func TestRuntimeEvalCoversFileInput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-relay-token")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"command":"eval"`) {
			t.Errorf("body = %s", b)
		}
		fmt.Fprint(w, `{"status":"ok","result":{"value":42}}`)
	}))
	defer srv.Close()

	code := filepath.Join(t.TempDir(), "probe.js")
	if err := os.WriteFile(code, []byte("globalThis.__smushApp"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err := runCLI(t, "runtime", "eval", "--server", srv.URL, "--home", home)
	wantProblemCode(t, err, httpx.CodeInvalidArgument)
	_, _, err = runCLI(t, "runtime", "eval", "--session", "sess-1", "--server", srv.URL, "--home", home)
	wantProblemCode(t, err, httpx.CodeInvalidArgument)
	_, _, err = runCLI(t, "runtime", "eval", "--file", code, "--server", srv.URL, "--home", home)
	wantProblemCode(t, err, httpx.CodeInvalidArgument)

	_, _, err = runCLI(t, "runtime", "eval", "--session", "sess-1", "--file", filepath.Join(t.TempDir(), "gone.js"),
		"--server", srv.URL, "--home", home)
	if err == nil || problemFrom(err) != nil {
		t.Fatalf("a missing file must surface the raw OS error, got %v", err)
	}

	big := filepath.Join(t.TempDir(), "big.js")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), 65537), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = runCLI(t, "runtime", "eval", "--session", "sess-1", "--file", big, "--server", srv.URL, "--home", home)
	wantProblemCode(t, err, httpx.CodeInvalidArgument)

	out, errOut, err := runCLI(t, "runtime", "eval", "--session", "sess-1", "--file", code, "--server", srv.URL, "--home", home)
	if err != nil {
		t.Fatalf("eval: %v (%s)", err, errOut)
	}
	if strings.TrimSpace(out) != `{"value":42}` {
		t.Fatalf("result = %q", out)
	}
}

// --------------------------------------------------------------------------- preview

// TestPreviewRepoDiscovery covers every decision of previewRepo: the explicit SMUSH_REPO override,
// a checkout-shaped directory that lacks the driver script, an unreadable manifest, and the walk
// up from the working directory.
func TestPreviewRepoDiscovery(t *testing.T) {
	t.Run("SMUSH_REPO wins when the tree is complete", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/dbirks/smush\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", "preview-driver.mjs"), []byte("// stub\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", root)
		got, err := previewRepo()
		if err != nil {
			t.Fatal(err)
		}
		want, _ := filepath.Abs(root)
		if got != filepath.Clean(want) && got != want {
			t.Fatalf("repo = %s, want %s", got, want)
		}
	})

	t.Run("a go.mod that is not smush is not a checkout", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/other\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", "preview-driver.mjs"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", root)
		_, err := previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})

	t.Run("a driver script only counts when go.mod names smush", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", "preview-driver.mjs"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", root)
		_, err := previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)

		// Both markers present are what make a directory the repository: the walk-up
		// never leaves the tree the operator named.
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/dbirks/smush\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := previewRepo(); err != nil {
			t.Fatalf("a complete SMUSH_REPO tree must be accepted: %v", err)
		}
	})

	// previewRepo shares sdkkit.IsSmushGoMod: a tab-separated module line with a trailing
	// comment is a checkout, and a module that merely starts with the Smush path is not.
	t.Run("a tab-separated module line is a checkout too", func(t *testing.T) {
		for _, tc := range []struct {
			gomod string
			ok    bool
		}{
			{"// header\nmodule\tgithub.com/dbirks/smush // the server\n", true},
			{"module github.com/dbirks/smush-fork\n", false},
		} {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "scripts", "preview-driver.mjs"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(tc.gomod), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SMUSH_REPO", root)
			_, err := previewRepo()
			if tc.ok && err != nil {
				t.Fatalf("go.mod %q must be a checkout: %v", tc.gomod, err)
			}
			if !tc.ok {
				wantProblemCode(t, err, httpx.CodeUnavailable)
			}
		}
	})

	t.Run("an empty go.mod is skipped", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", root)
		_, err := previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})

	t.Run("go.mod as a directory is skipped", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "go.mod"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", root)
		if _, err := previewRepo(); err == nil {
			t.Fatal("a directory named go.mod must not count")
		}
	})

	t.Run("the working directory is the fallback", func(t *testing.T) {
		t.Setenv("SMUSH_REPO", "")
		got, err := previewRepo()
		if err != nil {
			t.Fatalf("the repository tree carries scripts/preview-driver.mjs: %v", err)
		}
		if _, err := os.Stat(filepath.Join(got, "go.mod")); err != nil {
			t.Fatalf("%s is not a repository root: %v", got, err)
		}
	})

	t.Run("the remedy names SMUSH_REPO", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("SMUSH_REPO", filepath.Join(dir, "does-not-exist"))
		_, err := previewRepo()
		if err == nil || !strings.Contains(err.Error(), "SMUSH_REPO") {
			t.Fatalf("error must name the remedy: %v", err)
		}
	})
}

// TestLaunchPreviewDriverReportsASpawnFailure drives the child-spawn error path with an executable
// that cannot exist: nothing is started and no port is opened.
func TestLaunchPreviewDriverReportsASpawnFailure(t *testing.T) {
	home := t.TempDir()
	err := launchPreviewDriver(home, filepath.Join(t.TempDir(), "no-such-node"), t.TempDir(),
		"http://127.0.0.1:9", "sess-spawn", "fake-one-time-token")
	wantProblemCode(t, err, httpx.CodeUnavailable)
	if !strings.Contains(err.Error(), "preview driver") {
		t.Errorf("message must name the driver: %v", err)
	}
}

// TestPreviewStartWithoutTheDriver runs `preview start` on the non-driver path (--headless=false,
// so Playwright is never spawned): the dotted app id is resolved through the apps list, the
// session is created and printed, and every server error is reported as-is.
func TestPreviewStartWithoutTheDriver(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("SMUSH_TOKEN", "fake-preview-token")
	home := t.TempDir()

	appID := "com.example.guest"

	t.Run("the internal id is looked up and printed", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, req *http.Request, _ []byte) {
			switch req.Method + " " + req.URL.Path {
			case "GET /api/v1/apps":
				fmt.Fprint(w, `{"items":[{"id":"other","appId":"com.other"},{"id":"uuid-1","appId":"com.example.guest"}],"nextCursor":null}`)
			case "POST /api/v1/preview/sessions":
				fmt.Fprint(w, `{"id":"sess-1","consoleUrl":"http://127.0.0.1:9/preview/sess-1","appId":"uuid-1","generation":7,"profile":"watch","expiresAt":"2026-01-01T00:15:00Z"}`)
			default:
				t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
			}
		})
		out, errOut, err := runCLI(t, "preview", "start", appID, "--headless=false", "--profile", "iphone",
			"--generation", "7", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("preview start: %v (%s)", err, errOut)
		}
		if strings.Count(out, "\n") != 2 || !strings.HasPrefix(out, "sess-1\n") {
			t.Fatalf("human output = %q", out)
		}
		if !strings.Contains(rec.bodies()[1], `"appId":"uuid-1"`) || !strings.Contains(rec.bodies()[1], `"profile":"iphone"`) {
			t.Errorf("create body = %s", rec.bodies()[1])
		}
	})

	t.Run("JSON mode prints the whole session", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"items":[{"id":"uuid-1","appId":"com.example.guest"}],"nextCursor":null}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "preview", "start", appID, "--headless=false", "--server", srv.URL, "--home", home, "--json")
		// The session POST is answered by the apps stub above (same body) and parses fine.
		if err != nil {
			t.Fatalf("json preview start: %v", err)
		}
	})

	t.Run("a dotted id is resolved across pages", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, req *http.Request, _ []byte) {
			if req.URL.Path == "/api/v1/apps" && req.URL.Query().Get("cursor") == "" {
				fmt.Fprint(w, `{"items":[{"id":"x","appId":"com.other"}],"nextCursor":"c2"}`)
				return
			}
			if req.URL.Path == "/api/v1/apps" {
				fmt.Fprint(w, `{"items":[{"id":"uuid-2","appId":"com.example.guest"}],"nextCursor":null}`)
				return
			}
			fmt.Fprint(w, `{"id":"sess-2"}`)
		})
		if _, _, err := runCLI(t, "preview", "start", appID, "--headless=false", "--server", srv.URL, "--home", home); err != nil {
			t.Fatalf("paged lookup: %v", err)
		}
		if len(rec.requests()) < 3 || !strings.Contains(rec.requests()[1], "cursor=c2") {
			t.Fatalf("the cursor page was not requested: %v", rec.requests())
		}
	})

	t.Run("an unknown dotted id is NOT_FOUND", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"items":[],"nextCursor":null}`)
		}))
		defer srv.Close()
		_, _, err := runCLI(t, "preview", "start", appID, "--headless=false", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeNotFound)
	})

	t.Run("an app list failure is reported, not swallowed", func(t *testing.T) {
		srv := problemServer(t, http.StatusForbidden, httpx.CodeForbidden, "no apps for you")
		_, _, err := runCLI(t, "preview", "start", appID, "--headless=false", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeForbidden)
	})

	t.Run("a plain id skips the lookup", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			fmt.Fprint(w, `{"id":"sess-3","consoleUrl":"http://127.0.0.1:9/preview/sess-3"}`)
		})
		if _, _, err := runCLI(t, "preview", "start", "sessplain", "--headless=false", "--server", srv.URL, "--home", home); err != nil {
			t.Fatal(err)
		}
		if len(rec.requests()) != 1 || !strings.HasSuffix(rec.requests()[0], "/api/v1/preview/sessions") {
			t.Fatalf("requests = %v", rec.requests())
		}
	})

	t.Run("session creation failure is fatal", func(t *testing.T) {
		srv := problemServer(t, http.StatusNotFound, httpx.CodeNotFound, "no such generation")
		_, _, err := runCLI(t, "preview", "start", "plainid", "--headless=false", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeNotFound)
	})
}

// TestPreviewStop closes a session and consumes the driver pid file belonging to it.
func TestPreviewStop(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", "fake-preview-token")

	t.Run("happy path prints and removes the pid file", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, req *http.Request, payload []byte) {
			if !strings.HasSuffix(req.URL.Path, "/close") || len(payload) == 0 {
				t.Errorf("unexpected %s %s body=%s", req.Method, req.URL.Path, payload)
			}
			fmt.Fprint(w, `{"id":"sess-1","status":"closed"}`)
		})
		home := t.TempDir()
		pid := mustPreviewPIDFile(t, home, "sess-1")
		if err := os.WriteFile(pid, []byte(deadPID(t)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, err := runCLI(t, "preview", "stop", "sess-1", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("preview stop: %v (%s)", err, errOut)
		}
		if strings.TrimSpace(out) != "Preview closed" {
			t.Fatalf("output = %q", out)
		}
		if _, err := os.Stat(pid); !os.IsNotExist(err) {
			t.Errorf("the pid file survived: %v", err)
		}
	})

	t.Run("path metacharacters in a session id are refused locally", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {})
		_, _, err := runCLI(t, "preview", "stop", "sess/../etc", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if len(rec.requests()) != 0 {
			t.Fatalf("requests = %v", rec.requests())
		}
	})

	t.Run("a failing close is reported", func(t *testing.T) {
		srv := problemServer(t, http.StatusConflict, httpx.CodeConflict, "already closed")
		_, _, err := runCLI(t, "preview", "stop", "sess-9", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeConflict)
	})
}

// --------------------------------------------------------------------------- logs / apps

// TestLogsPagesAndStreams covers the query builder, the cursor loop, both render modes and the
// empty-result path of `smush logs`. --follow is deliberately not exercised: it blocks on a timer.
func TestLogsPagesAndStreams(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-logs-token")

	entry := func(id int64, msg string) string {
		return fmt.Sprintf(`{"id":%d,"appId":"com.example.app","level":"info","message":%q,"createdAt":"2026-01-01T00:00:0%dZ"}`, id, msg, id%10)
	}

	t.Run("filters land in the query string and pages are followed", func(t *testing.T) {
		var queries []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			queries = append(queries, r.URL.RawQuery)
			if r.URL.Query().Get("cursor") == "" {
				fmt.Fprintf(w, `{"items":[%s,%s],"nextCursor":"cursor-2"}`, entry(1, "first"), entry(2, "second"))
				return
			}
			fmt.Fprintf(w, `{"items":[%s],"nextCursor":null}`, entry(3, "third"))
		}))
		defer srv.Close()
		out, errOut, err := runCLI(t, "logs", "--app", "com.example.app", "--device", "watch-1", "--level", "info",
			"--since", "2026-01-01T00:00:00Z", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("logs: %v (%s)", err, errOut)
		}
		for _, want := range []string{"first", "second", "third"} {
			if !strings.Contains(out, want) {
				t.Errorf("line for %s missing:\n%s", want, out)
			}
		}
		joined := strings.Join(queries, "&")
		for _, want := range []string{"app=com.example.app", "device=watch-1", "level=info", "since=2026-01-01T00%3A00%3A00Z", "cursor=cursor-2"} {
			if !strings.Contains(joined, want) {
				t.Errorf("query %q missing %s", joined, want)
			}
		}
	})

	t.Run("json mode streams one document per line", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"items":[%s,%s],"nextCursor":null}`, entry(1, "one"), entry(2, "two"))
		}))
		defer srv.Close()
		out, _, err := runCLI(t, "logs", "--json", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("want 2 streamed records, got %d: %q", len(lines), out)
		}
		for i, l := range lines {
			if !json.Valid([]byte(l)) {
				t.Errorf("line %d is not JSON: %q", i, l)
			}
		}
	})

	t.Run("an empty result prints nothing and succeeds", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"items":[],"nextCursor":null}`)
		}))
		defer srv.Close()
		out, _, err := runCLI(t, "logs", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		if out != "" {
			t.Fatalf("empty page printed %q", out)
		}
	})

	t.Run("a server problem is reported", func(t *testing.T) {
		srv := problemServer(t, http.StatusForbidden, httpx.CodeForbidden, "logs are admin only")
		_, _, err := runCLI(t, "logs", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeForbidden)
	})
}

// TestAppsListAndCreate covers the two app verbs' render paths and their error mapping.
func TestAppsListAndCreate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-apps-token")

	t.Run("list prints id, app id and name per row", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"items":[{"id":"uuid-1","appId":"com.example.a","name":"A"},{"id":"uuid-2","appId":"com.example.b","name":"B"}]}`)
		}))
		defer srv.Close()
		out, errOut, err := runCLI(t, "apps", "list", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("apps list: %v (%s)", err, errOut)
		}
		for _, want := range []string{"uuid-1\tcom.example.a\tA", "uuid-2\tcom.example.b\tB"} {
			if !strings.Contains(out, want) {
				t.Errorf("row %q missing:\n%s", want, out)
			}
		}
	})

	t.Run("list failures keep the server code", func(t *testing.T) {
		srv := problemServer(t, http.StatusServiceUnavailable, httpx.CodeUnavailable, "server restarting")
		_, _, err := runCLI(t, "apps", "list", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeUnavailable)
		if exitCode(err) != 7 {
			t.Errorf("exit code = %d, want 7", exitCode(err))
		}
	})

	t.Run("create prints the new id", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			fmt.Fprint(w, `{"id":"uuid-new","appId":"com.example.new"}`)
		})
		out, errOut, err := runCLI(t, "apps", "create", "com.example.new", "New app", "--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("apps create: %v (%s)", err, errOut)
		}
		if strings.TrimSpace(out) != "uuid-new" {
			t.Fatalf("output = %q", out)
		}
		if !strings.Contains(rec.bodies()[0], `"appId":"com.example.new"`) || !strings.Contains(rec.bodies()[0], `"name":"New app"`) {
			t.Errorf("body = %s", rec.bodies()[0])
		}
	})

	t.Run("create reports the conflict", func(t *testing.T) {
		srv := problemServer(t, http.StatusConflict, httpx.CodeConflict, "app exists")
		_, _, err := runCLI(t, "apps", "create", "com.example.a", "A", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeConflict)
		if exitCode(err) != 6 {
			t.Errorf("exit code = %d, want 6", exitCode(err))
		}
	})
}

// --------------------------------------------------------------------------- parity verbs

// TestParityRequestVerbs drives the thin requestData-backed verbs end to end: devices, pairing,
// config read/write and the app validate/inspect pair.
func TestParityRequestVerbs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SMUSH_TOKEN", "fake-parity-token")

	cases := []struct {
		name  string
		args  []string
		route string
		body  string
	}{
		{"devices list", []string{"devices", "list"}, "GET /api/v1/devices", ""},
		{"device capabilities", []string{"devices", "capabilities", "dev-1"}, "GET /api/v1/devices/dev-1/capabilities", ""},
		{"revoke needs confirm", []string{"devices", "revoke", "dev-1", "--confirm"}, "POST /api/v1/devices/dev-1/revoke", `"confirm":true`},
		{"pair phrase", []string{"pair", "example phrase"}, "POST /api/v1/admin/enrollments/approve-phrase", `"phrase":"example phrase"`},
		{"config schema", []string{"config", "schema", "app-1"}, "GET /api/v1/apps/app-1/config/schema", ""},
		{"config get device", []string{"config", "get", "app-1", "--device", "dev-1"}, "GET /api/v1/apps/app-1/config?", ""},
		{"apps inspect", []string{"apps", "inspect", "app-1"}, "GET /api/v1/apps/app-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &cov2Recorder{t: t}
			srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				fmt.Fprint(w, `{"ok":"yes"}`)
			})
			out, errOut, err := runCLI(t, append(append([]string{}, tc.args...), "--server", srv.URL, "--home", home)...)
			if err != nil {
				t.Fatalf("%v (%s)", err, errOut)
			}
			// printData always renders indented JSON in text mode.
			var doc any
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("output is not JSON:\n%s", out)
			}
			if len(rec.requests()) != 1 || !strings.Contains(rec.requests()[0], tc.route) {
				t.Fatalf("requests = %v, want %s", rec.requests(), tc.route)
			}
			if tc.body != "" && !strings.Contains(rec.bodies()[0], tc.body) {
				t.Errorf("body = %s, want substring %s", rec.bodies()[0], tc.body)
			}
		})
	}

	t.Run("revocation without --confirm is refused", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {})
		_, _, err := runCLI(t, "devices", "revoke", "dev-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if len(rec.requests()) != 0 {
			t.Fatalf("unconfirmed revoke hit the wire: %v", rec.requests())
		}
	})

	t.Run("config dry-run sends the flag", func(t *testing.T) {
		rec := &cov2Recorder{t: t}
		srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			fmt.Fprint(w, `{"applied":false}`)
		})
		vals := filepath.Join(t.TempDir(), "values.json")
		if err := os.WriteFile(vals, []byte(`{"theme":"dark"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := runCLI(t, "config", "set", "app-1", "--file", vals, "--dry-run", "--device", "dev-1",
			"--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatal(err)
		}
		route := rec.requests()[0]
		if !strings.HasPrefix(route, "POST /api/v1/apps/app-1/config?") {
			t.Fatalf("route = %s", route)
		}
		if !strings.Contains(route, "dryRun=1") || !strings.Contains(route, "deviceId=dev-1") {
			t.Fatalf("query = %s", route)
		}
		if !strings.Contains(rec.bodies()[0], `"theme":"dark"`) {
			t.Errorf("body = %s", rec.bodies()[0])
		}
	})

	t.Run("config set needs a file", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		_, _, err := runCLI(t, "config", "set", "app-1", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})

	t.Run("config set surfaces a missing file", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		_, _, err := runCLI(t, "config", "set", "app-1", "--file", filepath.Join(t.TempDir(), "gone.json"),
			"--server", srv.URL, "--home", home)
		if err == nil || problemFrom(err) != nil {
			t.Fatalf("want the raw open error, got %v", err)
		}
	})

	for _, payload := range []struct{ name, json string }{
		{"not json", `not json`},
		{"an array", `[1,2]`},
		{"null", `null`},
		{"a truncated object", `{"a":1`},
	} {
		t.Run("config set rejects "+payload.name, func(t *testing.T) {
			rec := &cov2Recorder{t: t}
			srv := cov2ServeFunc(t, rec, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				t.Error("a malformed values file must not be POSTed")
			})
			vals := filepath.Join(t.TempDir(), "values.json")
			if err := os.WriteFile(vals, []byte(payload.json), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := runCLI(t, "config", "set", "app-1", "--file", vals, "--server", srv.URL, "--home", home)
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
		})
	}

	t.Run("apps validate loads the project", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		out, errOut, err := runCLI(t, "apps", "validate", "--project", "../build/testdata/hello-script",
			"--server", srv.URL, "--home", home, "--json")
		if err != nil {
			t.Fatalf("apps validate: %v (%s)", err, errOut)
		}
		if !strings.Contains(out, `"appId":"com.example.hello"`) || !strings.Contains(out, `"valid":true`) {
			t.Fatalf("output = %s", out)
		}
		_, _, err = runCLI(t, "apps", "validate", "--project", filepath.Join(t.TempDir(), "nothing"),
			"--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})
}

// --------------------------------------------------------------------------- login

// TestLoginBootstrapAndFailures covers the bootstrap branch end to end (token stored owner-only,
// server remembered) plus each local refusal.
func TestLoginBootstrapAndFailures(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", "")

	t.Run("bootstrap stores the minted admin token", func(t *testing.T) {
		var body string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/auth/bootstrap" {
				t.Errorf("path = %s", r.URL.Path)
			}
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			// An obviously synthetic replacement token.
			fmt.Fprint(w, `{"token":"fake-admin-token-after-bootstrap"}`)
		}))
		defer srv.Close()
		home := t.TempDir()
		out, errOut, err := runCLIInput(t, "smush-boot-token-1\n", "login", "--bootstrap", "--label", "worker",
			"--server", srv.URL, "--home", home)
		if err != nil {
			t.Fatalf("login --bootstrap: %v (%s)", err, errOut)
		}
		if strings.TrimSpace(out) != "Login successful" {
			t.Fatalf("output = %q", out)
		}
		if !strings.Contains(body, `"token":"smush-boot-token-1"`) || !strings.Contains(body, `"label":"worker"`) {
			t.Errorf("bootstrap body = %s", body)
		}
		tok := filepath.Join(home, "config", "admin-token")
		data, err := os.ReadFile(tok)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(data)) != "fake-admin-token-after-bootstrap" {
			t.Errorf("stored token = %q", data)
		}
		if runtimePerm(mustStat(t, tok)) != "600" {
			t.Errorf("admin-token mode = %s, want 600", runtimePerm(mustStat(t, tok)))
		}
		if runtimePerm(mustStat(t, filepath.Join(home, "config", "server-url"))) != "600" {
			t.Error("server-url must be owner-only")
		}
	})

	t.Run("exactly one credential mode", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		defer srv.Close()
		_, _, err := runCLI(t, "login", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		_, _, err = runCLIInput(t, "tok\n", "login", "--token-stdin", "--bootstrap", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})

	t.Run("an unparseable or hostless server URL", func(t *testing.T) {
		home := t.TempDir()
		for _, bad := range []string{"%zz", "http://", "/not-a-url"} {
			_, _, err := runCLIInput(t, "tok\n", "login", "--bootstrap", "--server", bad, "--home", home)
			wantProblemCode(t, err, httpx.CodeInvalidArgument)
		}
	})

	t.Run("bootstrap is refused off the loopback", func(t *testing.T) {
		_, _, err := runCLIInput(t, "tok\n", "login", "--bootstrap", "--server", "https://app.example.com",
			"--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeForbidden)
		if exitCode(err) != 4 {
			t.Errorf("exit code = %d, want 4", exitCode(err))
		}
		// localhost passes the M8-001 guard; the closed port is what fails.
		_, _, err = runCLIInput(t, "tok\n", "login", "--bootstrap", "--server", "http://localhost:9",
			"--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})

	t.Run("an empty credential is refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("no request may be sent without a token")
		}))
		defer srv.Close()
		_, _, err := runCLIInput(t, "   \n", "login", "--token-stdin", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	})

	t.Run("a bootstrap reply without a token is INTERNAL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"token":""}`)
		}))
		defer srv.Close()
		_, _, err := runCLIInput(t, "boot\n", "login", "--bootstrap", "--server", srv.URL, "--home", t.TempDir())
		wantProblemCode(t, err, httpx.CodeInternal)
	})

	t.Run("a server rejection leaves the home untouched", func(t *testing.T) {
		srv := problemServer(t, http.StatusUnauthorized, httpx.CodeUnauthenticated, "bootstrap token expired")
		home := t.TempDir()
		_, _, err := runCLIInput(t, "boot\n", "login", "--bootstrap", "--server", srv.URL, "--home", home)
		wantProblemCode(t, err, httpx.CodeUnauthenticated)
		if _, err := os.Stat(filepath.Join(home, "config", "admin-token")); !os.IsNotExist(err) {
			t.Errorf("a failed login wrote a token file: %v", err)
		}
	})

	t.Run("a config directory that cannot be created is reported", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "home-is-a-file")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"username":"admin"}`)
		}))
		defer srv.Close()
		_, _, err := runCLIInput(t, "tok\n", "login", "--token-stdin", "--server", srv.URL, "--home", blocker)
		if err == nil {
			t.Fatal("want a config directory failure")
		}
		if strings.Contains(err.Error(), "too open") {
			t.Fatalf("wrong failure: %v", err)
		}
	})
}

// TestLoginReadsTheRememberedServer covers login's pre-run override: a stored server-url is used
// when neither --server nor SMUSH_SERVER is set, and a server-url that cannot be read is an error
// rather than a silent fallback.
func TestLoginReadsTheRememberedServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"username":"admin"}`)
	}))
	defer srv.Close()
	t.Setenv("SMUSH_SERVER", "")
	t.Setenv("SMUSH_TOKEN", "")

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config", "server-url"), []byte(srv.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLIInput(t, "fake-remembered-token\n", "login", "--token-stdin", "--home", home); err != nil {
		t.Fatalf("login with the remembered server: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config", "admin-token")); err != nil {
		t.Errorf("the remembered-server login stored nothing: %v", err)
	}

	// server-url existing as a directory is a read error, not a silent fallback.
	h2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(h2, "config", "server-url"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, err := runCLIInput(t, "tok\n", "login", "--token-stdin", "--home", h2)
	if err == nil {
		t.Fatal("a directory named server-url must be an error, not a silent fallback")
	}
}

// --------------------------------------------------------------------------- init

// TestInitCoversTemplateSelection covers every decision in `smush init`'s RunE, including the
// EX-01 guard that an existing directory needs --force.
func TestInitCoversTemplateSelection(t *testing.T) {
	t.Run("the happy path prints the created project", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "counter")
		out, errOut, err := runCLI(t, "init", dst, "--template", "counter", "--app-id", "com.example.counter",
			"--name", "Counter")
		if err != nil {
			t.Fatalf("init: %v (%s)", err, errOut)
		}
		for _, want := range []string{"created " + dst, "from template counter", "id:    com.example.counter", "name:  Counter", "files: ", "next: smush sdk install"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
		if _, err := os.Stat(filepath.Join(dst, "smush.toml")); err != nil {
			t.Errorf("template not copied: %v", err)
		}
	})

	t.Run("json mode prints the scaffold result", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "hello")
		out, _, err := runCLI(t, "init", dst, "--template", "hello", "--json")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			OK   bool `json:"ok"`
			Data struct {
				Dir      string   `json:"dir"`
				Template string   `json:"template"`
				Files    []string `json:"files"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || !doc.OK {
			t.Fatalf("envelope %q: %v", out, err)
		}
		if doc.Data.Template != "hello" || len(doc.Data.Files) == 0 {
			t.Fatalf("payload incomplete: %s", out)
		}
	})

	t.Run("a template that does not exist is refused", func(t *testing.T) {
		_, _, err := runCLI(t, "init", filepath.Join(t.TempDir(), "x"), "--template", "no-such-template")
		if problemFrom(err) == nil {
			t.Fatalf("want a Problem, got %v", err)
		}
	})

	t.Run("an existing directory needs --force", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "taken")
		if err := os.MkdirAll(dst, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "keep.txt"), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := runCLI(t, "init", dst, "--template", "counter")
		if problemFrom(err) == nil {
			t.Fatalf("copying into a populated directory must fail, out=%v", err)
		}
		_, _, err = runCLI(t, "init", dst, "--template", "counter", "--force")
		if err != nil {
			t.Fatalf("--force must allow the copy: %v", err)
		}
		if b, _ := os.ReadFile(filepath.Join(dst, "keep.txt")); string(b) != "mine" {
			t.Error("an existing file was overwritten")
		}
	})

	t.Run("no directory is a usage error", func(t *testing.T) {
		_, _, err := runCLI(t, "init")
		var ee *ExitError
		if !asExit(err, &ee) || !ee.Usage {
			t.Fatalf("want a usage ExitError, got %v", err)
		}
		if exitCode(err) != 2 {
			t.Errorf("exit code = %d, want 2", exitCode(err))
		}
	})

	t.Run("--template is required", func(t *testing.T) {
		_, _, err := runCLI(t, "init", filepath.Join(t.TempDir(), "needs-template"))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "init --list") {
			t.Errorf("error must point at --list: %v", err)
		}
	})

	t.Run("too many arguments is a usage error", func(t *testing.T) {
		_, _, err := runCLI(t, "init", "one", "two")
		if exitCode(err) != 2 {
			t.Fatalf("exit code = %d, want 2 (%v)", exitCode(err), err)
		}
	})
}

// --------------------------------------------------------------------------- helpers

// runCLIInput is runCLI with a scripted stdin (login tokens, password prompts).
func runCLIInput(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader(stdin)}
	root := newRoot(app)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func runtimePerm(info os.FileInfo) string {
	return fmt.Sprintf("%03o", info.Mode().Perm())
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
