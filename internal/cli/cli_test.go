package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func TestExitCodes(t *testing.T) {
	cases := map[string]int{"INVALID_ARGUMENT": 2, "UNAUTHENTICATED": 3, "FORBIDDEN": 4, "DENIED": 4, "NOT_FOUND": 5, "CONFLICT": 6, "STALE_REVISION": 6, "UNAVAILABLE": 7, "OFFLINE": 7, "TIMEOUT": 8, "INTERNAL": 1}
	for code, want := range cases {
		if got := exitCode(httpx.Errorf(code, "x")); got != want {
			t.Errorf("%s: %d", code, got)
		}
	}
	if exitCode(nil) != 0 {
		t.Fatal("success")
	}
}
func TestVersionJSONAndUsage(t *testing.T) {
	var out, errout bytes.Buffer
	app := &App{Out: &out, Err: &errout, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs([]string{"version", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	var data struct {
		Schema string         `json:"schema"`
		OK     bool           `json:"ok"`
		Data   map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &data); err != nil || data.Schema != "smush.cli/v1" || !data.OK || data.Data["version"] == nil || bytes.Contains(out.Bytes(), []byte("\x1b")) {
		t.Fatalf("bad output: %s %v", out.String(), err)
	}
	root = newRoot(app)
	root.SetArgs([]string{"version", "unexpected"})
	if got := exitCode(root.Execute()); got != 2 {
		t.Fatalf("usage: %d", got)
	}
	out.Reset()
	app.JSON = true
	app.printError(httpx.Errorf(httpx.CodeForbidden, "denied"))
	if !json.Valid(out.Bytes()) || bytes.Contains(out.Bytes(), []byte("\x1b")) || !bytes.Contains(out.Bytes(), []byte(`"ok":false`)) {
		t.Fatal(out.String())
	}
}
func TestRegistry(t *testing.T) {
	old := registry
	defer func() { registry = old }()
	Register(func(root *cobra.Command, app *App) {
		root.AddCommand(&cobra.Command{Use: "registered", Run: func(*cobra.Command, []string) {}})
	})
	root := newRoot(&App{Out: io.Discard, Err: io.Discard, input: strings.NewReader("")})
	cmd, _, err := root.Find([]string{"registered"})
	if err != nil || cmd.Name() != "registered" {
		t.Fatal("missing registered command")
	}
}
func TestClientProblem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/test" || r.Header.Get("Authorization") != "Bearer fake-token" {
			t.Error("request mismatch")
		}
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":{"code":"FORBIDDEN","message":"no","retryable":false}}`)
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL, Token: "fake-token"}
	if p := problemFrom(c.Do(context.Background(), "GET", "/test", nil, nil)); p == nil || p.Code != "FORBIDDEN" {
		t.Fatalf("problem: %v", p)
	}
}
func TestTokenPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	t.Setenv("SMUSH_TOKEN", "")
	home := t.TempDir()
	dir := filepath.Join(home, "config")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admin-token"), []byte("fake-token"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := resolveToken(home)
	if p := problemFrom(err); p == nil || p.Code != "FORBIDDEN" {
		t.Fatalf("got %v", err)
	}
}
