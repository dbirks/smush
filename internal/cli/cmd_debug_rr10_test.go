package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// rr10ScreenshotB64 is the payload a device returns for a screenshot command: a real 2x1 PNG.
func rr10ScreenshotB64(t *testing.T) string {
	t.Helper()
	return base64.StdEncoding.EncodeToString(testPNG(t, 2, 1))
}

// rr10Run executes `smush debug ...` against a caller-supplied handler. The handler is built
// from a release channel that the test framework closes before shutting the server down, so a
// deliberately stalled handler can never hold httptest.Server.Close hostage: a server that has
// not read a request body does not notice the client hanging up.
func rr10Run(t *testing.T, handler func(release <-chan struct{}) http.Handler, args ...string) (string, error) {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(handler(release))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	var out bytes.Buffer
	app := &App{Out: &out, Err: io.Discard}
	root := &cobra.Command{Use: "smush", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().BoolVar(&app.JSON, "json", false, "")
	addDebug(root, app)
	app.Client = func() (*Client, error) { return &Client{BaseURL: srv.URL}, nil }
	root.SetArgs(args)
	return out.String(), root.Execute()
}

// TestRR10001ScreenshotTightensExistingMode is the RR10-001 regression: os.WriteFile applies its
// mode only when it creates the file, so a destination that already existed world-readable used
// to stay that way. The screenshot must end up owner-only whatever was there before.
func TestRR10001ScreenshotTightensExistingMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits")
	}
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte("stale, world-readable"), 0644); err != nil {
		t.Fatal(err)
	}
	encoded := rr10ScreenshotB64(t)
	if _, err := rr10Run(t, rr10ScreenshotHandler(t, encoded),
		"debug", "command", "sess-1", "screenshot", "--output", path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode after the write = %v, want 0600", info.Mode().Perm())
	}
	want, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("content was not replaced (%d bytes)", len(got))
	}
	rr10NoStrays(t, filepath.Dir(path))
}

// TestRR10001ScreenshotRefusesSymlink is the other half of RR10-001: the destination is a symlink,
// so the write is refused and the file behind the link is untouched.
func TestRR10001ScreenshotRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.png")
	if err := os.WriteFile(target, []byte("someone else's file"), 0644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "shot.png")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err = rr10Run(t, rr10ScreenshotHandler(t, rr10ScreenshotB64(t)),
		"debug", "command", "sess-1", "screenshot", "--output", link)
	if err == nil {
		t.Fatal("a symlink destination was accepted")
	}
	p := problemFrom(err)
	if p == nil || p.Code != "INVALID_ARGUMENT" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(p.Message, "symlink") {
		t.Fatalf("the refusal does not say why: %q", p.Message)
	}
	if exitCode(err) != 2 {
		t.Fatalf("exit code = %d, want 2 (bad destination, not a transport failure)", exitCode(err))
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the link target was replaced")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "someone else's file" {
		t.Fatalf("link target content changed: %q", got)
	}
	if !rr10IsSymlink(t, link) {
		t.Fatal("the symlink itself must be left alone")
	}
	rr10NoStrays(t, dir)
}

// TestRR10002WaitBoundsStalledPoll is the RR10-002 regression: `--wait 200ms` against a server
// that never answers the status poll has to return in about that time, not after the client's
// 10 second per-request timeout.
func TestRR10002WaitBoundsStalledPoll(t *testing.T) {
	var polls atomic.Int32
	handler := func(release <-chan struct{}) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/commands"):
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "cmd-1", "status": "pending"})
			case strings.Contains(r.URL.Path, "/commands/"):
				polls.Add(1)
				rr10Stall(t, release, r)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(500)
			}
		})
	}
	start := time.Now()
	_, err := rr10Run(t, handler, "debug", "command", "sess-1", "snapshot", "--wait", "200ms")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a stalled poll returned success")
	}
	p := problemFrom(err)
	if p == nil || p.Code != "TIMEOUT" {
		t.Fatalf("err = %v", err)
	}
	if exitCode(err) != 8 {
		t.Fatalf("exit code = %d, want 8", exitCode(err))
	}
	if !strings.Contains(p.Message, "200ms") {
		t.Fatalf("the message does not name the promised wait: %q", p.Message)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("returned after %v, want the CLI to give up around --wait 200ms, not hang (5s leaves room for slow -race CI)", elapsed)
	}
	if polls.Load() == 0 {
		t.Fatal("the command was never polled")
	}
}

// TestRR10002WaitBoundsInitialPost covers the other half of RR10-002: the POST that enqueues the
// command is inside the promised wait too.
func TestRR10002WaitBoundsInitialPost(t *testing.T) {
	start := time.Now()
	_, err := rr10Run(t, func(release <-chan struct{}) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { rr10Stall(t, release, r) })
	}, "debug", "command", "sess-1", "screenshot", "--wait", "200ms")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("returned after %v, want the CLI to give up around --wait 200ms, not hang (5s leaves room for slow -race CI)", elapsed)
	}
	if p := problemFrom(err); p == nil || p.Code != "TIMEOUT" {
		t.Fatalf("err = %v", err)
	}
}

// rr10ScreenshotHandler answers one POST and one finished screenshot status.
func rr10ScreenshotHandler(t *testing.T, encodedPNG string) func(<-chan struct{}) http.Handler {
	t.Helper()
	return func(<-chan struct{}) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/commands"):
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "cmd-1", "status": "pending"})
			case strings.Contains(r.URL.Path, "/commands/"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "cmd-1", "status": "done",
					"result": map[string]any{"png": encodedPNG},
				})
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(500)
			}
		})
	}
}

// rr10Stall blocks a handler until the test releases it.
func rr10Stall(t *testing.T, release <-chan struct{}, r *http.Request) {
	t.Helper()
	select {
	case <-time.After(30 * time.Second):
		t.Errorf("handler for %s %s outlived the test", r.Method, r.URL.Path)
	case <-release:
	}
}

// rr10NoStrays asserts the atomic write left no temporary file behind in dir.
func rr10NoStrays(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("leftover temporary file %s", e.Name())
		}
	}
}

func rr10IsSymlink(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink != 0
}
