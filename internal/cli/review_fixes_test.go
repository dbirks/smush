package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

// runReviewCLI executes the real command tree (plus the probe commands below) the way main does,
// and returns the process exit code together with what the command printed.
func runReviewCLI(t *testing.T, app *App, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	app.Out = &out
	app.Err = &errOut
	if app.input == nil {
		app.input = strings.NewReader("")
	}
	root := newRoot(app)
	addReviewProbeCommands(root)
	wrapArgs(root, app) // give the probe commands the same treatment as the real ones
	root.SetArgs(args)
	code := app.run(root)
	return code, out.String(), errOut.String()
}

// newReviewApp returns an App that "answers" a password prompt with an obviously fake value.
func newReviewApp() *App {
	return &App{input: strings.NewReader("fake-admin-password-1\n")}
}

// addReviewProbeCommands registers the three shapes of failure the exit-code contract has to
// distinguish: a missing required flag (Cobra usage), a Problem (command failure) and a plain
// error (command failure that is not a usage error).
func addReviewProbeCommands(root *cobra.Command) {
	required := &cobra.Command{
		Use:  "review-probe-required",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return nil },
	}
	required.Flags().String("must-be-set", "", "probe flag")
	_ = required.MarkFlagRequired("must-be-set")
	root.AddCommand(required)
	root.AddCommand(&cobra.Command{
		Use:  "review-probe-problem",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error { return httpx.Errorf(args[0], "command failure") },
	})
	root.AddCommand(&cobra.Command{
		Use:  "review-probe-plain",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return errors.New("plain command failure") },
	})
}

// TestUsageErrorsExitTwo is the M1-R-012 regression test: every way of misusing the command line
// that Cobra rejects must exit 2, whatever the message.
func TestUsageErrorsExitTwo(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"unknown flag", []string{"version", "--definitely-not-a-flag"}},
		{"unknown shorthand flag", []string{"version", "-Z"}},
		{"unknown command", []string{"definitely-not-a-command"}},
		{"too many arguments", []string{"version", "extra"}},
		{"missing required argument", []string{"preview", "start"}},
		{"missing required flag", []string{"review-probe-required"}},
	}
	for _, tc := range cases {
		app := newReviewApp()
		code, _, errText := runReviewCLI(t, app, tc.args...)
		if code != 2 {
			t.Errorf("%s: exit code = %d, want 2 (stderr %q)", tc.name, code, errText)
		}
	}
}

// TestCommandFailuresKeepTheirExitCode guards the other half of M1-R-012: a command body that ran
// and failed is not reclassified as a usage error.
func TestCommandFailuresKeepTheirExitCode(t *testing.T) {
	app := newReviewApp()
	code, _, _ := runReviewCLI(t, app, "review-probe-problem", "NOT_FOUND")
	if code != 5 {
		t.Fatalf("NOT_FOUND command failure: exit code = %d, want 5", code)
	}
	app = newReviewApp()
	code, _, _ = runReviewCLI(t, app, "review-probe-plain")
	if code != 1 {
		t.Fatalf("plain command failure: exit code = %d, want 1", code)
	}
}

// TestHelpIsNotAnError keeps --help/help on the success side of the contract.
func TestHelpIsNotAnError(t *testing.T) {
	app := newReviewApp()
	if code, _, _ := runReviewCLI(t, app, "--help"); code != 0 {
		t.Fatalf("smush --help: exit code = %d, want 0", code)
	}
	app = newReviewApp()
	if code, _, _ := runReviewCLI(t, app, "help"); code != 0 {
		t.Fatalf("smush help: exit code = %d, want 0", code)
	}
}

// TestValidateBrowserURL is the second half of M1-R-012: the dashboard URL is only ever handed to
// xdg-open/open/rundll32 when it is a plain http(s) URL.
func TestValidateBrowserURL(t *testing.T) {
	ok := []string{
		"http://127.0.0.1:8080",
		"https://smush.example.test/dashboard",
		"http://localhost:8080/app/1",
	}
	for _, u := range ok {
		if err := validateBrowserURL(u); err != nil {
			t.Errorf("validateBrowserURL(%q) = %v, want nil", u, err)
		}
	}
	bad := []string{
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.test",
		"http://127.0.0.1:8080 x",
		"http://127.0.0.1:8080\n--flag",
		" http://127.0.0.1:8080",
		"http://127.0.0.1:8080\t",
		"-http://127.0.0.1:8080",
		"http://user:pw@127.0.0.1:8080",
		"http://",
		"",
	}
	for _, u := range bad {
		err := validateBrowserURL(u)
		if err == nil {
			t.Errorf("validateBrowserURL(%q) = nil, want an error", u)
			continue
		}
		wantProblemCode(t, err, httpx.CodeInvalidArgument)
	}
	// openBrowserIfAvailable refuses the same values (it is the only path to xdg-open).
	if err := openBrowserIfAvailable("file:///etc/passwd"); err == nil {
		t.Fatal("openBrowserIfAvailable accepted a file:// URL")
	}
}

// TestDashboardRejectsBadServerURL covers `smush dashboard --server file:///etc/passwd`.
func TestDashboardRejectsBadServerURL(t *testing.T) {
	app := newReviewApp()
	code, _, errText := runReviewCLI(t, app, "dashboard", "--server", "file:///etc/passwd")
	if code != 2 {
		t.Fatalf("dashboard with file:// server: exit code = %d, want 2 (stderr %q)", code, errText)
	}
	if !strings.Contains(errText, "http") {
		t.Fatalf("error %q does not explain the http(s) requirement", errText)
	}
}

// TestDashboardURLFollowsTLSAndWildcardListen is M1-R-010's CLI half: the derived server URL uses
// the TLS scheme and a concrete loopback host for a wildcard bind.
func TestDashboardURLFollowsTLSAndWildcardListen(t *testing.T) {
	home := t.TempDir()
	writeServerToml(t, home, "listen = \"0.0.0.0:8443\"\ntls_cert = \"c.pem\"\ntls_key = \"k.pem\"\n")

	app := newReviewApp()
	code, out, errText := runReviewCLI(t, app, "dashboard", "--no-open", "--json", "--home", home)
	if code != 0 {
		t.Fatalf("dashboard: exit code = %d, want 0 (stderr %q)", code, errText)
	}
	var data struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if data.Data.URL != "https://127.0.0.1:8443" {
		t.Fatalf("url = %q, want https://127.0.0.1:8443", data.Data.URL)
	}

	// public_url still wins.
	writeServerToml(t, home, "listen = \"0.0.0.0:8443\"\npublic_url = \"https://smush.example.test\"\n")
	app = newReviewApp()
	code, out, errText = runReviewCLI(t, app, "dashboard", "--no-open", "--json", "--home", home)
	if code != 0 {
		t.Fatalf("dashboard with public_url: exit code = %d, want 0 (stderr %q)", code, errText)
	}
	if !strings.Contains(out, "https://smush.example.test") {
		t.Fatalf("url output %q does not use public_url", out)
	}
}

// TestServeValidatesAfterFlags is M1-R-010's serve half: a flag-provided preview bind beyond the
// loopback interface is refused before anything is started or locked.
func TestServeValidatesAfterFlags(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"cleartext preview flag", []string{"serve", "--listen", "127.0.0.1:9411", "--preview-listen", "0.0.0.0:9412"}, "preview_listen"},
		{"cleartext control flag", []string{"serve", "--listen", "10.0.0.54:9413"}, "listen address"},
		{"tls key without cert", []string{"serve", "--listen", "127.0.0.1:9414", "--tls-key", "k.pem"}, "tls_cert"},
	}
	for _, tc := range cases {
		home := t.TempDir()
		app := newReviewApp()
		args := append([]string{}, append(tc.args, "--home", home)...)
		code, _, errText := runReviewCLI(t, app, args...)
		if code != 2 {
			t.Errorf("%s: exit code = %d, want 2 (stderr %q)", tc.name, code, errText)
			continue
		}
		if !strings.Contains(errText, tc.wantMsg) {
			t.Errorf("%s: error %q does not mention %s", tc.name, errText, tc.wantMsg)
		}
		// Nothing may have been created: validation precedes the instance lock and the database.
		if _, err := os.Stat(filepath.Join(home, "data", "smush.db")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: serve created %s", tc.name, filepath.Join(home, "data", "smush.db"))
		}
	}
}

// TestAdminSetPasswordRefusesWhenServerIsLive is M1-R-011: with a live server (or a held instance
// lock) the CLI must not open the database at all.
func TestAdminSetPasswordRefusesWhenServerIsLive(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}

	// A server answering /healthz wins over everything: the console owns the account.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	app := newReviewApp()
	code, _, errText := runReviewCLI(t, app, "admin", "set-password", "--server", ts.URL, "--home", home)
	if code != 7 {
		t.Fatalf("set-password with a live server: exit code = %d, want 7 (stderr %q)", code, errText)
	}
	if !strings.Contains(errText, "stop the server or use the console") {
		t.Fatalf("error %q lacks the remedy", errText)
	}
	assertNoDB(t, paths)

	// Same answer when the lock is held but no server answers the (bogus) origin.
	release, err := config.Lock(paths)
	if err != nil {
		t.Fatalf("take the instance lock: %v", err)
	}
	defer func() { _ = release() }()

	app = newReviewApp()
	code, _, errText = runReviewCLI(t, app, "admin", "set-password", "--server", deadServerURL(t), "--home", home)
	if code != 7 {
		t.Fatalf("set-password with the lock held: exit code = %d, want 7 (stderr %q)", code, errText)
	}
	if !strings.Contains(errText, "stop the server or use the console") {
		t.Fatalf("error %q lacks the remedy", errText)
	}
	assertNoDB(t, paths)
}

// TestAdminSetPasswordTakesTheLockAndUsesTheDB shows the offline path: no server, lock free, so the
// command migrates the database and fails only because the administrator row does not exist yet.
func TestAdminSetPasswordTakesTheLockAndUsesTheDB(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}

	app := newReviewApp()
	code, _, errText := runReviewCLI(t, app, "admin", "set-password", "--server", deadServerURL(t), "--home", home)
	if code != 5 { // NOT_FOUND: no administrator row in a fresh database
		t.Fatalf("set-password offline: exit code = %d, want 5 (stderr %q)", code, errText)
	}
	if !strings.Contains(errText, "admin") {
		t.Fatalf("error %q does not name the missing administrator", errText)
	}
	if _, err := os.Stat(paths.DBPath()); err != nil {
		t.Fatalf("expected the database to have been created: %v", err)
	}

	// With the row present the same call succeeds, and the lock is released again afterwards: a
	// second run is not blocked by the first.
	seedAdmin(t, paths.DBPath())
	app = newReviewApp()
	if code, _, errText := runReviewCLI(t, app, "admin", "set-password", "--server", deadServerURL(t), "--home", home); code != 0 {
		t.Fatalf("set-password with an administrator: exit code = %d, want 0 (stderr %q)", code, errText)
	}
	release, err := config.Lock(paths)
	if err != nil {
		t.Fatalf("the instance lock was not released after set-password: %v", err)
	}
	_ = release()
}

// --- helpers ---

func writeServerToml(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, "config")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.ServerFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertNoDB(t *testing.T, paths config.Paths) {
	t.Helper()
	t.Cleanup(func() {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if _, err := os.Stat(paths.DBPath() + suffix); err == nil {
				t.Errorf("set-password touched %s", paths.DBPath()+suffix)
			}
		}
	})
}

func deadServerURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// seedAdmin inserts the administrator row that bootstrap would normally create, using an obviously
// fake hash the CLI then overwrites.
func seedAdmin(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO administrators (id, username, password_hash, created_at, updated_at)
		VALUES ('adm-fake-1', 'admin', 'fake-hash-before-cli-run', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
}

func wantProblemCode(t *testing.T, err error, code string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem %s, got %T %v", code, err, err)
	}
	if p.Code != code {
		t.Fatalf("want code %s, got %s (%v)", code, p.Code, err)
	}
}
