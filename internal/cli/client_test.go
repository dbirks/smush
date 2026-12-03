package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
)

// --- M8-001: the CLI must never put a credential on a cleartext remote ----------

// scriptTransport answers from a table so redirect policy can be tested without a
// second listener, and records every URL it was actually asked to dial.
type scriptTransport struct {
	mu    sync.Mutex
	calls []string
	resp  func(*http.Request) *http.Response
}

func (s *scriptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.calls = append(s.calls, req.URL.String())
	resp := s.resp
	s.mu.Unlock()
	if resp == nil {
		resp = func(*http.Request) *http.Response {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}
		}
	}
	r := resp(req.Clone(req.Context()))
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	if r.Body == nil {
		r.Body = io.NopCloser(strings.NewReader("{}"))
	}
	return r, nil
}

func (s *scriptTransport) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func redirect(status int, location string) func(*http.Request) *http.Response {
	return func(*http.Request) *http.Response {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Location": []string{location}},
			Body:       io.NopCloser(strings.NewReader("")),
		}
	}
}

func withLoopbackHosts(t *testing.T, addrs []string, err error) {
	t.Helper()
	old := lookupLoopbackHost
	lookupLoopbackHost = func(string) ([]string, error) { return addrs, err }
	t.Cleanup(func() { lookupLoopbackHost = old })
}

func parsed(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestCheckServerURLAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1", "::1"}, nil)
	for _, raw := range []string{
		"https://smush.example.test",
		"https://smush.example.test:8443/base",
		"http://127.0.0.1:8080",
		"http://127.0.5.1:1",
		"http://[::1]:8080",
		"http://LOCALHOST:8080",
		"http://localhost",
	} {
		if err := checkServerURL(parsed(t, raw)); err != nil {
			t.Errorf("checkServerURL(%q) = %v, want nil", raw, err)
		}
	}
}

func TestCheckServerURLRejectsCleartextRemote(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1"}, nil)
	for _, raw := range []string{
		"http://smush.example.test:8080",
		"http://10.0.0.54:8443",
		"http://192.168.1.7:8080",
		"http://0.0.0.0:8080",
		"http://169.254.1.1",
	} {
		err := checkServerURL(parsed(t, raw))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		host := parsed(t, raw).Hostname()
		want := "refusing to send credentials over cleartext to " + host + "; use https or a loopback address"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("checkServerURL(%q) = %v, want it to contain %q", raw, err, want)
		}
	}
}

func TestCheckServerURLRejectsUserinfoAndOtherSchemes(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1"}, nil)
	for _, raw := range []string{
		"http://admin@127.0.0.1:8080",
		"https://admin:pw@smush.example.test",
		"file:///etc/passwd",
		"ftp://127.0.0.1",
		"javascript:alert(1)",
		"grpc://127.0.0.1:9000",
		"//127.0.0.1:8080",
		"http:///api",
		"",
	} {
		err := checkServerURL(parsed(t, raw))
		if err == nil {
			t.Errorf("checkServerURL(%q) = nil, want a refusal", raw)
			continue
		}
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "use https or a loopback address") {
			t.Errorf("checkServerURL(%q) = %v, want remediation text", raw, err)
		}
	}
	if err := checkServerURL(nil); err == nil {
		t.Error("checkServerURL(nil) = nil, want a refusal")
	}
}

// A "localhost" name is only trusted when every address it resolves to is loopback:
// an /etc/hosts entry or a DHCP-provided mapping can point it at a LAN host.
func TestCheckServerURLLocalhostMustResolveOnlyToLoopback(t *testing.T) {
	for _, addrs := range [][]string{
		{"93.184.216.34"},
		{"127.0.0.1", "10.0.0.54"},
		{"example.test"},
		{},
	} {
		withLoopbackHosts(t, addrs, nil)
		err := checkServerURL(parsed(t, "http://localhost:8080"))
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), "refusing to send credentials over cleartext to localhost") {
			t.Errorf("localhost -> %v: got %v", addrs, err)
		}
	}
	withLoopbackHosts(t, nil, errors.New("no such host"))
	wantProblemCode(t, checkServerURL(parsed(t, "http://localhost:8080")), httpx.CodeInvalidArgument)
	withLoopbackHosts(t, []string{"::1"}, nil)
	if err := checkServerURL(parsed(t, "http://localhost:8080")); err != nil {
		t.Errorf("loopback-only localhost refused: %v", err)
	}
}

func TestClientDoRefusesCleartextCredentials(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1"}, nil)
	for _, base := range []string{"http://smush.example.test:8080", "http://10.0.0.54:8443", "file:///tmp"} {
		tr := &scriptTransport{}
		c := &Client{BaseURL: base, Token: "smush_adm_faketoken", HTTP: &http.Client{Transport: tr}}
		err := c.Do(context.Background(), "GET", "/apps", nil, nil)
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
		if tr.count() != 0 {
			t.Errorf("base %q: %d requests reached the transport, want 0", base, tr.count())
		}
	}
}

func TestClientDoSendsCredentialsOnAllowedURLs(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", "")
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "smush_adm_faketoken"}
	var out map[string]any
	if err := c.Do(context.Background(), "GET", "/apps", nil, &out); err != nil {
		t.Fatalf("loopback http: %v", err)
	}
	if len(auth) != 1 || auth[0] != "Bearer smush_adm_faketoken" {
		t.Fatalf("authorization headers: %v", auth)
	}

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer tlsSrv.Close()
	tc := &Client{BaseURL: tlsSrv.URL, Token: "smush_adm_faketoken", HTTP: tlsSrv.Client()}
	if err := tc.Do(context.Background(), "GET", "/apps", nil, &out); err != nil {
		t.Fatalf("https: %v", err)
	}
	// The policy wrapper must not mutate the caller's client.
	if tc.HTTP.CheckRedirect != nil {
		t.Error("credentialSafeClient mutated the caller's CheckRedirect")
	}
}

func TestClientRedirectPolicy(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1"}, nil)
	for _, tc := range []struct {
		name      string
		base      string
		resp      func(*http.Request) *http.Response
		wantCalls int
		wantCode  string
		wantText  string
	}{
		{
			name:      "https to remote http",
			base:      "https://smush.example.test",
			resp:      redirect(302, "http://smush.example.test:8080/api/v1/apps"),
			wantCalls: 1,
			wantCode:  httpx.CodeInvalidArgument,
			wantText:  "over cleartext to smush.example.test",
		},
		{
			name:      "https downgrades to loopback http",
			base:      "https://smush.example.test",
			resp:      redirect(302, "http://127.0.0.1:8080/api/v1/apps"),
			wantCalls: 1,
			wantCode:  httpx.CodeInvalidArgument,
			wantText:  "https to http downgrade",
		},
		{
			name:      "loopback http bounces to a remote host",
			base:      "http://127.0.0.1:8080",
			resp:      redirect(307, "http://203.0.113.9:9/api/v1/apps"),
			wantCalls: 1,
			wantCode:  httpx.CodeInvalidArgument,
			wantText:  "over cleartext to 203.0.113.9",
		},
		{
			name:      "redirect carries userinfo",
			base:      "https://smush.example.test",
			resp:      redirect(302, "https://admin@smush.example.test/api/v1/apps"),
			wantCalls: 1,
			wantCode:  httpx.CodeInvalidArgument,
			wantText:  "must not contain userinfo",
		},
		{
			name: "redirect loop",
			base: "https://smush.example.test",
			resp: func(r *http.Request) *http.Response {
				return redirect(302, "https://smush.example.test/api/v1/apps")(r)
			},
			wantCalls: maxServerRedirects,
			wantCode:  httpx.CodeInvalidArgument,
			wantText:  "too many redirects",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &scriptTransport{resp: tc.resp}
			c := &Client{BaseURL: tc.base, Token: "smush_adm_faketoken", HTTP: &http.Client{Transport: tr}}
			err := c.Do(context.Background(), "GET", "/apps", nil, nil)
			wantProblemCode(t, err, tc.wantCode)
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not mention %q", err, tc.wantText)
			}
			if got := tr.count(); got != tc.wantCalls {
				t.Errorf("transport saw %d requests, want %d (%v)", got, tc.wantCalls, tr.calls)
			}
		})
	}
}

func TestClientFollowsAllowedLoopbackRedirect(t *testing.T) {
	n := 0
	tr := &scriptTransport{resp: func(r *http.Request) *http.Response {
		n++
		if n == 1 {
			return redirect(302, "http://127.0.0.1:8080/api/v1/next")(r)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`)), Header: make(http.Header)}
	}}
	c := &Client{BaseURL: "http://127.0.0.1:8080", Token: "smush_adm_faketoken", HTTP: &http.Client{Transport: tr}}
	var out map[string]any
	if err := c.Do(context.Background(), "GET", "/apps", nil, &out); err != nil {
		t.Fatalf("loopback-to-loopback redirect refused: %v", err)
	}
	if n != 2 {
		t.Fatalf("saw %d requests, want 2", n)
	}
}

func TestUploadGenerationRefusesCleartextBeforeReadingProject(t *testing.T) {
	withLoopbackHosts(t, []string{"127.0.0.1"}, nil)
	tr := &scriptTransport{}
	c := &Client{BaseURL: "http://203.0.113.9:8443", Token: "smush_adm_faketoken", HTTP: &http.Client{Transport: tr}}
	// Assets names a directory that does not exist: if the URL policy did not run
	// first, the caller would get the missing-assets error instead.
	p := &build.Project{Dir: t.TempDir(), Manifest: build.Toml{ID: "demo", Name: "Demo", Assets: "missing-assets"}}
	err := uploadGeneration(context.Background(), c, p, []byte("bundle"), nil)
	wantProblemCode(t, err, httpx.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "refusing to send credentials over cleartext to 203.0.113.9") {
		t.Fatalf("error = %v", err)
	}
	if tr.count() != 0 {
		t.Fatalf("upload reached the transport: %v", tr.calls)
	}
}

func TestLoginRefusesCleartextRemote(t *testing.T) {
	var stderr bytes.Buffer
	app := &App{Out: io.Discard, Err: &stderr, input: strings.NewReader("smush_adm_faketoken\n")}
	root := newRoot(app)
	root.SetArgs([]string{"login", "--token-stdin", "--server", "http://smush.example.test:8080"})
	code := app.run(root)
	if code == 0 {
		t.Fatal("login over cleartext to a remote host succeeded")
	}
	if !strings.Contains(stderr.String(), "refusing to send credentials over cleartext to smush.example.test") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// --- M8-002: the preview driver token must not appear in the child's arguments ---

func TestPreviewDriverTokenIsNotAnArgument(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("preview driver is detached with Setsid on unix only")
	}
	const token = "smush_drv_faketoken-XYZ_123"
	node := "/usr/bin/node"
	repo := filepath.Join(string(filepath.Separator), "repo")
	cmd, closeStdin, err := previewDriverCommand(node, repo, "http://127.0.0.1:9999", "sess-1", "/tmp/sess-1.pid", token)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStdin()
	if joined := strings.Join(cmd.Args, " "); strings.Contains(joined, token) {
		t.Errorf("driver token found in child arguments: %q", joined)
	}
	want := []string{node, filepath.Join(repo, "scripts", "preview-driver.mjs"), "http://127.0.0.1:9999", "sess-1", "/tmp/sess-1.pid"}
	if strings.Join(cmd.Args, " ") != strings.Join(want, " ") {
		t.Errorf("cmd.Args = %q, want %q", cmd.Args, want)
	}
	for _, env := range cmd.Env {
		if strings.Contains(env, token) {
			t.Errorf("driver token found in child environment: %q", env)
		}
	}
	if cmd.Stdin == nil {
		t.Fatal("driver has no stdin, so it cannot receive the token")
	}
	data, err := io.ReadAll(cmd.Stdin)
	if err != nil {
		t.Fatalf("read driver stdin: %v", err)
	}
	if string(data) != token+"\n" {
		t.Errorf("driver stdin = %q, want the token followed by a newline", data)
	}
}

func TestPreviewDriverScriptReadsStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell script")
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "preview-driver.mjs"))
	if err != nil {
		t.Fatalf("preview driver script: %v", err)
	}
	text := string(src)
	if strings.Contains(text, "<token>") {
		t.Error("preview driver usage text still documents a token argument")
	}
	if !strings.Contains(text, "process.stdin") {
		t.Error("preview driver does not read the token from stdin")
	}
}
