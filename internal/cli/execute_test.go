package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/version"
)

// executeInRealStdio calls Execute() the way cmd/smush/main.go does, with os.Args replaced and
// os.Stdout/os.Stderr redirected to temp files (Execute binds the two writers when it builds its
// App, so the swap must happen before the call). It returns the process exit code plus what each
// stream received. This is the only seam that proves the contract at the real-stdio level; the
// buffer-based tests below use the same package seams the rest of the suite uses.
func executeInRealStdio(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	oldArgs, oldOut, oldErr := os.Args, os.Stdout, os.Stderr
	t.Cleanup(func() { os.Args, os.Stdout, os.Stderr = oldArgs, oldOut, oldErr })
	os.Args = append([]string{"smush"}, args...)
	dir := t.TempDir()
	var err error
	if os.Stdout, err = os.CreateTemp(dir, "stdout"); err != nil {
		t.Fatal(err)
	}
	if os.Stderr, err = os.CreateTemp(dir, "stderr"); err != nil {
		t.Fatal(err)
	}
	code = Execute()
	outPath, errPath := os.Stdout.Name(), os.Stderr.Name()
	if err := os.Stdout.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Stderr.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = oldOut, oldErr
	ob, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	eb, err := os.ReadFile(errPath)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(ob), string(eb)
}

// TestExecuteExitCodes pins CLI-01 (M1-R-012) at the Execute entry point: usage mistakes exit 2
// with the message on stderr and nothing on stdout; --help and the version subcommand exit 0 with
// output on stdout. NOTE: `smush --version` is not implemented (root.Version is empty, so Cobra
// does not register the flag); it is reported as an unknown flag and exits 2. `smush version` is
// the working path and is covered here too.
func TestExecuteExitCodes(t *testing.T) {
	t.Setenv("SMUSH_SERVER", "http://127.0.0.1:9")
	cases := []struct {
		name        string
		args        []string
		wantCode    int
		wantStdout  string // substring that must appear on stdout ("" = no requirement)
		wantStderr  string // substring that must appear on stderr ("" = no requirement)
		stdoutEmpty bool   // stdout must carry nothing at all
	}{
		{"unknown command", []string{"frobnicate-apples"}, 2, "", `unknown command "frobnicate-apples" for "smush"`, true},
		{"unknown flag", []string{"--definitely-not-a-flag"}, 2, "", "unknown flag", true},
		{"version flag not implemented", []string{"--version"}, 2, "", "unknown flag: --version", true},
		{"help flag", []string{"--help"}, 0, "Manage a self-hosted Smush instance", "", false},
		{"version subcommand", []string{"version"}, 0, version.Version, "", false},
	}
	for _, tc := range cases {
		code, stdout, stderr := executeInRealStdio(t, tc.args...)
		if code != tc.wantCode {
			t.Errorf("%s: exit code = %d, want %d (stderr %q)", tc.name, code, tc.wantCode, stderr)
		}
		if tc.wantStdout != "" && !strings.Contains(stdout, tc.wantStdout) {
			t.Errorf("%s: stdout = %q, want substring %q", tc.name, stdout, tc.wantStdout)
		}
		if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
			t.Errorf("%s: stderr = %q, want substring %q", tc.name, stderr, tc.wantStderr)
		}
		if tc.stdoutEmpty && stdout != "" {
			t.Errorf("%s: stdout = %q, want empty", tc.name, stdout)
		}
	}
}

// problemServer answers every request with the given Problem status and code.
func problemServer(t *testing.T, status int, code, message string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q,"retryable":false}}`, code, message)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestRunErrorPrintsToStderrOnly is the stderr-not-stdout half of the printError contract: a
// command failure writes the Problem message to app.Err and leaves app.Out untouched.
func TestRunErrorPrintsToStderrOnly(t *testing.T) {
	srv := problemServer(t, http.StatusNotFound, httpx.CodeNotFound, "app gone missing")
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs([]string{"apps", "list", "--server", srv.URL, "--home", t.TempDir()})
	if code := app.run(root); code != 5 {
		t.Fatalf("exit code = %d, want 5 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "app gone missing") {
		t.Fatalf("stderr = %q, want the Problem message", errOut.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
}

// fakeAdminToken is an obviously synthetic credential; the tests below assert it never reaches
// any output stream (M8 secret-echo guard).
const fakeAdminToken = "smush_adm_FAKE-0123456789abcdef"

// assertNoSecretEcho fails if the fake token (or a bearer-credential trace) shows up in either
// stream of an error run.
func assertNoSecretEcho(t *testing.T, stdout, stderr string) {
	t.Helper()
	for name, s := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if strings.Contains(s, fakeAdminToken) {
			t.Errorf("%s echoes the admin token: %q", name, s)
		}
		if strings.Contains(s, "Bearer") {
			t.Errorf("%s contains an Authorization-style trace: %q", name, s)
		}
	}
}

// TestAdminTokenEnvNeverEchoedOnAuthFailure drives `smush apps list` through Execute with a fake
// admin token in SMUSH_TOKEN against a server that rejects it; the error path must not echo it.
func TestAdminTokenEnvNeverEchoedOnAuthFailure(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", fakeAdminToken)
	srv := problemServer(t, http.StatusForbidden, httpx.CodeForbidden, "permission denied")
	code, stdout, stderr := executeInRealStdio(t, "apps", "list", "--server", srv.URL, "--home", t.TempDir())
	if code != 4 {
		t.Fatalf("exit code = %d, want 4 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stderr, "permission denied") {
		t.Fatalf("stderr = %q, want the server Problem message", stderr)
	}
	assertNoSecretEcho(t, stdout, stderr)
}

// TestAdminTokenFileNeverEchoedOnPermissionError covers the resolveToken refusal path: the error
// names the file path (which is inside the fake home) but must never contain the token bytes.
func TestAdminTokenFileNeverEchoedOnPermissionError(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", "")
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	home := t.TempDir()
	cfg := filepath.Join(home, "config")
	if err := os.MkdirAll(cfg, 0700); err != nil {
		t.Fatal(err)
	}
	tokPath := filepath.Join(cfg, "admin-token")
	if err := os.WriteFile(tokPath, []byte(fakeAdminToken+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := executeInRealStdio(t, "apps", "list", "--server", "http://127.0.0.1:9", "--home", home)
	if code != 4 {
		t.Fatalf("exit code = %d, want 4 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stderr, "too open") {
		t.Fatalf("stderr = %q, want the permissions refusal", stderr)
	}
	assertNoSecretEcho(t, stdout, stderr)
}

// TestLoginTokenStdinNeverEchoedOnFailure feeds the fake token through `login --token-stdin` to a
// server that answers 401; the failure output must not carry the credential.
func TestLoginTokenStdinNeverEchoedOnFailure(t *testing.T) {
	t.Setenv("SMUSH_TOKEN", "")
	srv := problemServer(t, http.StatusUnauthorized, httpx.CodeUnauthenticated, "bad credentials")
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader(fakeAdminToken + "\n")}
	root := newRoot(app)
	root.SetArgs([]string{"login", "--token-stdin", "--server", srv.URL, "--home", t.TempDir()})
	if code := app.run(root); code != 3 {
		t.Fatalf("exit code = %d, want 3 (stderr %q)", code, errOut.String())
	}
	assertNoSecretEcho(t, out.String(), errOut.String())
}
