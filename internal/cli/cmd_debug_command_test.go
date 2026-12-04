package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// debugRecorder serves canned debug-session answers and records every request it saw.
type debugRecorder struct {
	t        *testing.T
	mu       sync.Mutex
	requests []string
	bodies   []string
	// replies are the GET status answers in order; the last one repeats.
	replies []map[string]any
}

func (d *debugRecorder) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.requests = append(d.requests, r.Method+" "+r.URL.Path)
	d.bodies = append(d.bodies, string(body))
	reply := map[string]any{"id": "cmd-1", "status": "done", "result": map[string]any{"found": true}}
	if len(d.replies) > 0 {
		reply = d.replies[0]
		if len(d.replies) > 1 {
			d.replies = d.replies[1:]
		}
	}
	d.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/api/v1/debug/sessions":
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
			map[string]any{"id": "sess-1", "appId": "com.example.app", "deviceId": "watch-1", "status": "active", "createdAt": "2026-01-01T00:00:00Z", "expiresAt": "2026-01-01T00:15:00Z"},
		}})
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/commands"):
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cmd-1", "status": "pending"})
	case r.Method == "GET" && strings.Contains(r.URL.Path, "/commands/"):
		_ = json.NewEncoder(w).Encode(reply)
	default:
		d.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}
}

func (d *debugRecorder) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func (d *debugRecorder) all() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.requests, ",") + " || " + strings.Join(d.bodies, ",")
}

// runDebug executes `smush debug ...` against the recorder.
func runDebug(t *testing.T, rec *debugRecorder, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.serve(w, r)
	}))
	defer srv.Close()
	var out bytes.Buffer
	app := &App{Out: &out, Err: io.Discard}
	root := &cobra.Command{Use: "smush", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().BoolVar(&app.JSON, "json", false, "")
	addDebug(root, app)
	app.Client = func() (*Client, error) { return &Client{BaseURL: srv.URL}, nil }
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// testPNG renders a tiny real PNG so the screenshot path sees genuine magic bytes.
func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDebugListText(t *testing.T) {
	rec := &debugRecorder{t: t}
	out, err := runDebug(t, rec, "debug", "list")
	if err != nil {
		t.Fatal(err)
	}
	want := "sess-1\tcom.example.app\twatch-1\t2026-01-01T00:15:00Z\tactive\n"
	if out != want {
		t.Fatalf("out = %q want %q", out, want)
	}
	if got := rec.all(); !strings.Contains(got, "GET /api/v1/debug/sessions") {
		t.Fatalf("requests = %s", got)
	}
}

func TestDebugCommandHappyPath(t *testing.T) {
	rec := &debugRecorder{t: t, replies: []map[string]any{
		{"id": "cmd-1", "status": "pending"},
		{"id": "cmd-1", "status": "done", "result": map[string]any{"found": true}},
	}}
	out, err := runDebug(t, rec, "debug", "command", "sess-1", "wait", "--args-json", `{"text":"Hello","timeoutMs":100}`, "--wait", "5s")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"found":true`) {
		t.Fatalf("out = %s", out)
	}
	seen := rec.all()
	if !strings.Contains(seen, "POST /api/v1/debug/sessions/sess-1/commands") || !strings.Contains(seen, "GET /api/v1/debug/sessions/sess-1/commands/cmd-1") {
		t.Fatalf("requests = %s", seen)
	}
	if !strings.Contains(seen, `"kind":"wait"`) || !strings.Contains(seen, `"timeoutMs":100`) {
		t.Fatalf("post body = %s", seen)
	}
}

func TestDebugCommandScreenshotOutput(t *testing.T) {
	data := testPNG(t, 3, 2)
	rec := &debugRecorder{t: t, replies: []map[string]any{
		{"id": "cmd-1", "status": "done", "result": map[string]any{"png": base64.StdEncoding.EncodeToString(data)}},
	}}
	path := filepath.Join(t.TempDir(), "shot.png")
	out, err := runDebug(t, rec, "debug", "command", "sess-1", "screenshot", "--output", path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("file bytes differ (%d)", len(got))
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if !strings.Contains(out, "shot.png") || !strings.Contains(out, "3x2") || !strings.Contains(out, strconv.Itoa(len(data))+" bytes") {
		t.Fatalf("out = %s", out)
	}
	if strings.Contains(out, base64.StdEncoding.EncodeToString(data)[:24]) {
		t.Fatalf("base64 blob echoed: %s", out)
	}
}

func TestDebugCommandRefusedLocally(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown kind", []string{"debug", "command", "sess-1", "reboot"}},
		{"args not an object", []string{"debug", "command", "sess-1", "tap", "--args-json", `[1,2]`}},
		{"args not json", []string{"debug", "command", "sess-1", "tap", "--args-json", "nope"}},
		{"args null", []string{"debug", "command", "sess-1", "tap", "--args-json", `null`}},
		{"bad session id", []string{"debug", "command", `bad/id`, "tap"}},
		{"bad wait", []string{"debug", "command", "sess-1", "tap", "--wait", "0s"}},
		{"output on non-screenshot", []string{"debug", "command", "sess-1", "tap", "--output", "x.png"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &debugRecorder{t: t}
			out, err := runDebug(t, rec, tc.args...)
			if err == nil {
				t.Fatalf("accepted %v (out %s)", tc.args, out)
			}
			if problemFrom(err) == nil || problemFrom(err).Code != "INVALID_ARGUMENT" {
				t.Fatalf("err = %v", err)
			}
			if rec.count() != 0 {
				t.Fatalf("request made: %s", rec.all())
			}
		})
	}
}

func TestDebugCommandTimeout(t *testing.T) {
	old := debugPollInterval
	debugPollInterval = time.Millisecond
	t.Cleanup(func() { debugPollInterval = old })
	rec := &debugRecorder{t: t, replies: []map[string]any{{"id": "cmd-1", "status": "delivered"}}}
	_, err := runDebug(t, rec, "debug", "command", "sess-1", "snapshot", "--wait", "50ms")
	if err == nil {
		t.Fatal("timeout accepted")
	}
	if problemFrom(err) == nil || problemFrom(err).Code != "TIMEOUT" {
		t.Fatalf("err = %v", err)
	}
}

func TestDebugCommandFailedAndJSON(t *testing.T) {
	rec := &debugRecorder{t: t, replies: []map[string]any{
		{"id": "cmd-1", "status": "failed", "error": map[string]any{"code": "STALE_REVISION", "message": "take a new snapshot", "retryable": false}},
	}}
	if _, err := runDebug(t, rec, "debug", "command", "sess-1", "tap", "--args-json", `{"ref":"@1"}`); err == nil {
		t.Fatal("failed command accepted")
	} else if problemFrom(err) == nil || problemFrom(err).Code != "STALE_REVISION" {
		t.Fatalf("err = %v", err)
	}

	rec = &debugRecorder{t: t, replies: []map[string]any{
		{"id": "cmd-1", "status": "done", "result": map[string]any{"logs": []any{"one"}}},
	}}
	out, err := runDebug(t, rec, "debug", "command", "sess-1", "logs", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"schema":"smush.cli/v1"`) || !strings.Contains(out, `"logs":["one"]`) {
		t.Fatalf("out = %s", out)
	}
}
