// AC-11: exercise orphaned app job leases across a real SIGKILL.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const sigkillLeaseWait = 60 * time.Second

// sigkillCall is an authenticated /api/v1 call returning the raw response body.
type sigkillCall func(method, path string, body any, want int) []byte

// sigkillServe is one `smush serve` child process.
type sigkillServe struct {
	cmd     *exec.Cmd
	base    string
	logPath string
	logFile *os.File
	done    chan error
	killed  bool
}

// sigkillJob is the subset of the job view this test reads back.
type sigkillJob struct {
	ID      string          `json:"id"`
	State   string          `json:"state"`
	Attempt int             `json:"attempt"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func TestJobsSurviveSIGKILL(t *testing.T) {
	if testing.Short() {
		t.Skip("real server crash test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("SIGKILL is not available on windows")
	}
	bin := sigkillBuildSmush(t)
	home, logDir := t.TempDir(), t.TempDir()
	cur := sigkillStartServe(t, bin, home, logDir, "boot")
	token := sigkillBootstrapAdmin(t, bin, home, cur)
	call := sigkillClient(t, cur.base, token)
	appID := sigkillCreateApp(t, call, "com.example.sigkill", "SIGKILL")
	sigkillDeploy(t, cur.base, token, appID)
	parent := t
	for _, tc := range []struct {
		kind, state string
		attempt     int
		second      bool
	}{
		{"slow.safe", "succeeded", 2, true}, {"slow.unsafe", "unknown_outcome", 1, false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			call = sigkillClient(t, cur.base, token)
			body := map[string]any{"type": tc.kind, "idempotencyKey": "ac11-" + tc.kind, "payload": map[string]any{}, "maxAttempts": 3}
			var job sigkillJob
			sigkillJSON(t, call(http.MethodPost, "/apps/"+appID+"/jobs", body, http.StatusCreated), &job)
			deadline := time.Now().Add(10 * time.Second)
			for {
				sigkillJSON(t, call(http.MethodGet, "/jobs/"+job.ID+"?app="+appID, nil, http.StatusOK), &job)
				if job.State == "running" && sigkillMarkers(t, call, appID, job.ID).First {
					break
				}
				if job.State != "running" && job.State != "queued" {
					t.Fatalf("job terminated before kill: %+v", job)
				}
				if time.Now().After(deadline) {
					t.Fatalf("handler did not start: %+v", job)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if job.Attempt != 1 {
				t.Fatalf("first attempt = %d", job.Attempt)
			}
			cur.kill(t)
			cur = sigkillStartServeOwned(t, parent, bin, home, logDir, tc.kind)
			call = sigkillClient(t, cur.base, token)
			fin := sigkillSettle(t, call, appID, job.ID)
			if fin.State != tc.state || fin.Attempt != tc.attempt {
				t.Fatalf("settled job = %+v, error %s", fin, sigkillProblem(&fin))
			}
			if tc.second && string(fin.Result) != `{"done":true}` {
				t.Fatalf("result = %s", fin.Result)
			}
			markers := sigkillMarkers(t, call, appID, job.ID)
			if !markers.First || markers.Second != tc.second {
				t.Fatalf("attempt markers = %+v", markers)
			}
			time.Sleep(500 * time.Millisecond)
			var again, replay sigkillJob
			sigkillJSON(t, call(http.MethodGet, "/jobs/"+job.ID+"?app="+appID, nil, http.StatusOK), &again)
			sigkillJSON(t, call(http.MethodPost, "/apps/"+appID+"/jobs", body, http.StatusOK), &replay)
			if again.State != fin.State || again.Attempt != fin.Attempt || string(again.Result) != string(fin.Result) || replay.ID != job.ID {
				t.Fatalf("job changed or duplicated: again=%+v replay=%+v", again, replay)
			}
			var list struct {
				Items []sigkillJob `json:"items"`
			}
			sigkillJSON(t, call(http.MethodGet, "/apps/"+appID+"/jobs", nil, http.StatusOK), &list)
			count := 0
			for _, item := range list.Items {
				if item.ID == job.ID {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("job rows for %s = %d", job.ID, count)
			}
			if got := sigkillMarkers(t, call, appID, job.ID); got != markers {
				t.Fatalf("markers changed: %+v", got)
			}
		})
	}
}

type sigkillMarkerSet struct {
	First  bool `json:"first"`
	Second bool `json:"second"`
}

func sigkillMarkers(t *testing.T, call sigkillCall, appID, id string) sigkillMarkerSet {
	t.Helper()
	var response struct {
		Body sigkillMarkerSet `json:"body"`
	}
	sigkillJSON(t, call(http.MethodGet, "/apps/"+appID+"/backend/"+id, nil, http.StatusOK), &response)
	return response.Body
}

func sigkillDeploy(t *testing.T, base, token, appID string) {
	t.Helper()
	bundle, err := os.ReadFile(filepath.Join(sigkillRepoRoot(t), "internal/api/testdata/ac11/backend.js"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	draft, err := json.Marshal(map[string]any{"appId": "com.example.sigkill", "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"watchos"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": "slow.safe", "safeToRetry": true}, map[string]any{"type": "slow.unsafe", "safeToRetry": false}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("manifestDraft", string(draft)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"bundle": []byte("export default function main(){return null}"), "backend": bundle} {
		part, err := w.CreateFormFile(name, name+".js")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/apps/"+appID+"/generations", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy: %d %s", resp.StatusCode, raw)
	}
}

// sigkillSettle returns the job once it reaches a terminal state, failing if it never does:
// a job that stays queued/running after a SIGKILL has been lost.
func sigkillSettle(t *testing.T, call sigkillCall, appID, id string) sigkillJob {
	t.Helper()
	deadline := time.Now().Add(sigkillLeaseWait)
	var j sigkillJob
	for {
		sigkillJSON(t, call(http.MethodGet, "/jobs/"+id+"?app="+appID, nil, http.StatusOK), &j)
		if sigkillTerminal(j.State) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job lost after SIGKILL: still %q after %v", j.State, sigkillLeaseWait)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// sigkillTerminal reports whether a job state can still change.
func sigkillTerminal(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled", "unknown_outcome":
		return true
	}
	return false
}

// sigkillProblem renders a job's error for log and skip messages.
func sigkillProblem(j *sigkillJob) string {
	if j.Error == nil {
		return ""
	}
	return j.Error.Code + ": " + j.Error.Message
}

// sigkillRepoRoot walks up from the test's working directory to the module root.
func sigkillRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test working directory")
		}
		dir = parent
	}
}

// sigkillBuildSmush compiles the real CLI binary that is killed and restarted below.
func sigkillBuildSmush(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go toolchain not available: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "smush")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/smush")
	cmd.Dir = sigkillRepoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/smush: %v\n%s", err, out)
	}
	return bin
}

// sigkillStartServe starts `smush serve` on fresh loopback ports against an existing home.
func sigkillStartServe(t *testing.T, bin, home, logDir, tag string) *sigkillServe {
	t.Helper()
	return sigkillStartServeOwned(t, t, bin, home, logDir, tag)
}

// sigkillStartServeOwned reports failures on t but registers the process cleanup on owner, so a
// subtest can restart the shared server without calling FailNow on its parent (which panics and
// hides the child log).
func sigkillStartServeOwned(t, owner *testing.T, bin, home, logDir, tag string) *sigkillServe {
	t.Helper()
	logPath := filepath.Join(logDir, tag+".log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	// Bind 127.0.0.1:0 and let the kernel assign a free port that this child
	// holds for its entire lifetime. The earlier scheme reserved a port by
	// binding it and immediately releasing it, then handed the port string to
	// the child to re-bind: a concurrent process (another worker's server or a
	// CI sibling) could seize the port in that gap and the child died with
	// "address already in use" before /healthz ever answered. That was the
	// TestJobsSurviveSIGKILL listen/preview port-collision flake (CI 47269034702
	// and the intermittent "did not become healthy" seen again on the audit
	// branch). With :0 there is no release/re-bind window, and admin vs preview
	// are distinct ports by construction. The child's real bound addresses are
	// read back from its "server listening" log line below.
	cmd := exec.Command(bin, "serve",
		"--data-dir", home,
		"--listen", "127.0.0.1:0",
		"--preview-listen", "127.0.0.1:0",
		"--no-open")
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "SMUSH_HOME="+home, "DISPLAY=", "WAYLAND_DISPLAY=")
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		t.Fatalf("start smush serve: %v", err)
	}
	p := &sigkillServe{cmd: cmd, logPath: logPath, logFile: f, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	owner.Cleanup(p.cleanup)
	sigkillWaitHealthy(t, p)
	return p
}

// sigkillServeAddrRe captures the admin listen address from the child's JSON
// "server listening" record (the JSON handler emits fields in call order, so
// the admin `listen` key is the first one; the preview key `previewListen`
// does not match the quoted `"listen"` prefix).
var sigkillServeAddrRe = regexp.MustCompile(`"listen":"(127\.0\.0\.1:[0-9]+)"`)

// sigkillWaitHealthy resolves the child's kernel-assigned admin address (it
// binds 127.0.0.1:0) from the "server listening" log line, then waits for
// /healthz and echoes the child log when it never comes up or the child dies
// before it is ready.
func sigkillWaitHealthy(t *testing.T, p *sigkillServe) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-p.done:
			b, _ := os.ReadFile(p.logPath)
			t.Fatalf("smush serve exited before it was ready (err=%v)\n--- child log ---\n%s", err, b)
		default:
		}
		if p.base == "" {
			_ = p.logFile.Sync()
			b, _ := os.ReadFile(p.logPath)
			if m := sigkillServeAddrRe.FindSubmatch(b); m != nil {
				p.base = "http://" + string(m[1])
			}
		}
		if p.base != "" {
			resp, err := client.Get(p.base + "/healthz")
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = p.logFile.Sync()
	b, _ := os.ReadFile(p.logPath)
	t.Fatalf("smush serve did not become healthy at %q/healthz\n--- child log ---\n%s", p.base, b)
}

var sigkillTokenRe = regexp.MustCompile(`(?m)^Token: (\S+)$`)

// sigkillBootstrapAdmin redeems the printed first-run token with `smush login --bootstrap`
// and returns the admin bearer token the CLI stored under <home>/config/admin-token.
func sigkillBootstrapAdmin(t *testing.T, bin, home string, p *sigkillServe) string {
	t.Helper()
	var boot string
	deadline := time.Now().Add(15 * time.Second)
	for boot == "" && time.Now().Before(deadline) {
		_ = p.logFile.Sync()
		b, err := os.ReadFile(p.logPath)
		if err != nil {
			t.Fatalf("read serve log %s: %v", p.logPath, err)
		}
		if m := sigkillTokenRe.FindSubmatch(b); m != nil {
			boot = string(m[1])
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if boot == "" {
		b, _ := os.ReadFile(p.logPath)
		t.Fatalf("smush serve never printed a first-run bootstrap token\n--- child log ---\n%s", b)
	}
	cmd := exec.Command(bin, "login", "--bootstrap", "--server", p.base, "--home", home)
	cmd.Stdin = strings.NewReader(boot + "\n")
	cmd.Env = append(os.Environ(), "SMUSH_HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("smush login --bootstrap: %v\n%s", err, out)
	}
	tok, err := os.ReadFile(filepath.Join(home, "config", "admin-token"))
	if err != nil {
		t.Fatalf("read admin token written by smush login: %v", err)
	}
	return strings.TrimSpace(string(tok))
}

// sigkillClient returns a bearer caller for /api/v1 on base.
func sigkillClient(t *testing.T, base, token string) sigkillCall {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	return func(method, path string, body any, want int) []byte {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, base+"/api/v1"+path, r)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: read body: %v", method, path, err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, resp.StatusCode, want, out)
		}
		return out
	}
}

// sigkillCreateApp registers an app and returns its row id.
func sigkillCreateApp(t *testing.T, call sigkillCall, appKey, name string) string {
	t.Helper()
	var app struct {
		ID string `json:"id"`
	}
	sigkillJSON(t, call(http.MethodPost, "/apps", map[string]any{"appId": appKey, "name": name}, http.StatusCreated), &app)
	if app.ID == "" {
		t.Fatal("POST /apps returned no id")
	}
	return app.ID
}

func sigkillJSON(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

// kill SIGKILLs the process and waits for it to die, proving the shutdown was not graceful.
func (p *sigkillServe) kill(t *testing.T) {
	t.Helper()
	if p.killed {
		return
	}
	if p.cmd.Process == nil {
		t.Fatal("serve process was never started")
	}
	if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL: %v", err)
	}
	select {
	case err := <-p.done:
		var ee *exec.ExitError
		if err == nil || !errors.As(err, &ee) {
			t.Fatalf("smush serve exited cleanly after SIGKILL (err=%v)", err)
		}
		ws, ok := ee.Sys().(syscall.WaitStatus)
		if !ok || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("smush serve exit status after SIGKILL = %v", ee)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("smush serve did not die after SIGKILL")
	}
	p.killed = true
	_ = p.logFile.Close()
}

// cleanup stops a serve process that is still running.
func (p *sigkillServe) cleanup() {
	if p == nil {
		return
	}
	if p.cmd.Process != nil && !p.killed {
		_ = p.cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
		}
		p.killed = true
	}
	_ = p.logFile.Close()
}
