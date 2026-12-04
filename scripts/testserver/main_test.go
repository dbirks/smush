package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFixture(t *testing.T) {
	f, err := start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	path := filepath.Join(t.TempDir(), "descriptor.json")
	if err := writeDescriptor(path, f.desc); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var d descriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.PairingCode, "smush://pair?") || d.AppUUID == "" || d.AdminToken == "" || d.Certificate == "" {
		t.Fatalf("incomplete descriptor")
	}
	var apps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.call("GET", "/apps", nil, d.AdminToken, &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps.Items) != 1 || apps.Items[0].ID != d.AppUUID {
		t.Fatalf("unexpected apps: %+v", apps)
	}
	var generation struct {
		Manifest struct {
			Targets []string `json:"targets"`
		} `json:"manifest"`
	}
	if err := f.call("GET", "/apps/"+d.AppUUID+"/generations/1", nil, d.AdminToken, &generation); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"android", "ios"} {
		found := false
		for _, got := range generation.Manifest.Targets {
			found = found || got == target
		}
		if !found {
			t.Errorf("manifest missing target %q: %v", target, generation.Manifest.Targets)
		}
	}
}

// TestLockedHolderSurvivesHostileThreads (regression guard for
// docs/research/pdeathsig-go.md): Pdeathsig is armed against the OS thread that
// forks. The Go runtime reuses that thread, and a goroutine that locks a thread and
// exits while locked makes the runtime kill it — so a child started from an UNLOCKED
// goroutine can be SIGKILLed by the kernel mid-test although the supervisor is alive.
// startChild instead starts and reaps the child from one locked holder goroutine, so
// the child must survive the same churn that reproduces the bug for the unlocked shape
// (5/6 rounds in the research's standalone repro).
func TestLockedHolderSurvivesHostileThreads(t *testing.T) {
	s, err := start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	pid := s.childPID()
	if pid == 0 {
		t.Fatal("no child running")
	}
	// Ordinary thread-pinning code: lock a thread and return without unlocking, which
	// the runtime documents as terminating the thread (runtime.LockOSThread).
	for i := 0; i < 5000; i++ {
		ch := make(chan struct{})
		go func() { runtime.LockOSThread(); close(ch) }()
		<-ch
	}
	if !pidAlive(pid) {
		t.Fatalf("child %d died after hostile locked-thread churn: Pdeathsig fired on a retired forking thread", pid)
	}
}

// keyed issues an API request with the admin bearer and an optional Idempotency-Key header.
func (s *supervisor) keyed(t *testing.T, method, path string, body any, key string) (int, string) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, s.desc.BaseURL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.desc.AdminToken)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw.String()
}

func (s *supervisor) counter(t *testing.T, key string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.desc.BaseURL+"/__testserver/counters", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Total    int            `json:"total"`
		Paths    map[string]int `json:"paths"`
		ChildPID int            `json:"childPid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if key == "" {
		return out.ChildPID
	}
	return out.Paths[key]
}

// TestSeededReplayRoutes verifies the seeds the native replay tests depend on: the mock provider
// alias, the connection alias against the loopback upstream, and the counting backend route, each
// honoring Idempotency-Key so a lost-response retry cannot duplicate the effect.
func TestSeededReplayRoutes(t *testing.T) {
	f, err := start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()

	var providersRaw struct {
		Items []struct {
			Alias string `json:"alias"`
		} `json:"items"`
	}
	var connectionsRaw struct {
		Items []map[string]any `json:"items"`
	}
	if err := f.call("GET", "/admin/providers", nil, f.desc.AdminToken, &providersRaw); err != nil {
		t.Fatal(err)
	}
	foundProvider := false
	for _, p := range providersRaw.Items {
		if p.Alias == f.desc.ProviderAlias {
			foundProvider = true
		}
	}
	if !foundProvider {
		t.Fatalf("provider %q not seeded: %+v", f.desc.ProviderAlias, providersRaw.Items)
	}
	if err := f.call("GET", "/admin/connections", nil, f.desc.AdminToken, &connectionsRaw); err != nil {
		t.Fatal(err)
	}
	foundConnection := false
	for _, c := range connectionsRaw.Items {
		if c["alias"] == f.desc.ConnectionAlias {
			foundConnection = true
		}
	}
	if !foundConnection {
		t.Fatalf("connection %q not seeded: %+v", f.desc.ConnectionAlias, connectionsRaw.Items)
	}

	chatPath := "/providers/" + f.desc.ProviderAlias + "/chat?app=" + f.desc.AppUUID
	connPath := "/apps/" + f.desc.AppUUID + "/connections/" + f.desc.ConnectionAlias + "/request"
	backendPath := "/apps/" + f.desc.AppUUID + "/backend/echo"
	checks := []struct {
		name  string
		path  string
		body  any
		hit   string
		first string
	}{
		{"ai.chat", chatPath, map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}, "", `echo: hello`},
		{"connections.request", connPath, map[string]any{"method": "POST", "path": "/api/echo", "body": map[string]any{"text": "hello"}}, "POST /api/echo", "ok"},
		{"backend.request", backendPath, map[string]any{"text": "hello"}, "", `"count":1`},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			key := "fixture-key-" + tc.name
			status, first := f.keyed(t, http.MethodPost, tc.path, tc.body, key)
			if status != http.StatusOK {
				t.Fatalf("first: %d %s", status, first)
			}
			if !strings.Contains(first, tc.first) {
				t.Fatalf("first response missing %q: %s", tc.first, first)
			}
			if tc.hit != "" {
				if got := f.counter(t, tc.hit); got != 1 {
					t.Fatalf("upstream hits after first = %d, want 1", got)
				}
			}
			status, second := f.keyed(t, http.MethodPost, tc.path, tc.body, key)
			if status != http.StatusOK || second != first {
				t.Fatalf("replay: %d first=%s second=%s", status, first, second)
			}
			if tc.hit != "" {
				if got := f.counter(t, tc.hit); got != 1 {
					t.Fatalf("upstream hits after replay = %d, want 1", got)
				}
			}
			if tc.name == "backend.request" {
				status, probe := f.keyed(t, http.MethodPost, tc.path, tc.body, key+"-probe")
				if status != http.StatusOK || !strings.Contains(probe, `"count":2`) {
					t.Fatalf("fresh-key probe: %d %s", status, probe)
				}
			}
		})
	}
}

// TestRestartEndpoint verifies the /__testserver/restart hook as a REAL process restart
// (RR16-001): the supervisor SIGTERMs the API child, waits for the exit (the old PID is
// gone), and starts a new child on the same data dir, the same external address and the
// same certificate — the pinned f.client (root CAs = the original leaf) still connects
// after the restart. Persisted idempotency receipts survive the restart (same key, no
// duplicate upstream effect) and new keyed requests still work with the original admin
// token.
func TestRestartEndpoint(t *testing.T) {
	f, err := start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()

	pidBefore := f.counter(t, "")
	if pidBefore <= 0 {
		t.Fatalf("no child PID reported before restart")
	}
	path := "/apps/" + f.desc.AppUUID + "/connections/" + f.desc.ConnectionAlias + "/request"
	body := map[string]any{"method": "POST", "path": "/api/echo", "body": map[string]any{"text": "hello"}}
	status, first := f.keyed(t, http.MethodPost, path, body, "restart-key-1")
	if status != http.StatusOK {
		t.Fatalf("first: %d %s", status, first)
	}
	if got := f.counter(t, "POST /api/echo"); got != 1 {
		t.Fatalf("upstream hits after first = %d, want 1", got)
	}
	oldPid, newPid, err := f.restartHTTP(t)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if oldPid != pidBefore {
		t.Fatalf("restart oldPid %d != running child %d", oldPid, pidBefore)
	}
	if newPid <= 0 || newPid == oldPid {
		t.Fatalf("restart did not change the child process: old=%d new=%d", oldPid, newPid)
	}
	if pidAlive(oldPid) {
		t.Fatalf("old child %d still alive after restart", oldPid)
	}
	if got := f.counter(t, ""); got != newPid {
		t.Fatalf("counters childPid after restart = %d, want %d", got, newPid)
	}
	// Same address and same certificate: the pinned f.client talks to the same BaseURL
	// and the original admin token still authenticates.
	var apps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.call("GET", "/apps", nil, f.desc.AdminToken, &apps); err != nil {
		t.Fatalf("admin after restart: %v", err)
	}
	if len(apps.Items) != 1 || apps.Items[0].ID != f.desc.AppUUID {
		t.Fatalf("unexpected apps after restart: %+v", apps.Items)
	}
	// The pre-restart idempotency receipt is persisted in the DB: same key replays without a new effect.
	status, second := f.keyed(t, http.MethodPost, path, body, "restart-key-1")
	if status != http.StatusOK || second != first {
		t.Fatalf("replay after restart: %d first=%s second=%s", status, first, second)
	}
	if got := f.counter(t, "POST /api/echo"); got != 1 {
		t.Fatalf("upstream hits after replay = %d, want 1", got)
	}
	// A fresh key after the restart still executes the effect exactly once.
	status, third := f.keyed(t, http.MethodPost, path, body, "restart-key-2")
	if status != http.StatusOK || !strings.Contains(third, "ok") {
		t.Fatalf("fresh key after restart: %d %s", status, third)
	}
	if got := f.counter(t, "POST /api/echo"); got != 2 {
		t.Fatalf("upstream hits after fresh key = %d, want 2", got)
	}
}

// restartHTTP exercises the restart hook over HTTP and parses its JSON response, so the
// contract the native tests read (ok, oldPid, newPid) is covered too.
func (s *supervisor) restartHTTP(t *testing.T) (int, int, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.desc.BaseURL+"/__testserver/restart", bytes.NewReader(nil))
	if err != nil {
		return 0, 0, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	var out struct {
		OK     bool `json:"ok"`
		OldPID int  `json:"oldPid"`
		NewPID int  `json:"newPid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, 0, err
	}
	if resp.StatusCode != http.StatusOK || !out.OK {
		return out.OldPID, out.NewPID, fmt.Errorf("restart: %d", resp.StatusCode)
	}
	return out.OldPID, out.NewPID, nil
}

// TestEngineWarmedBeforeDescriptor guards the ordering native replay tests depend on:
// the descriptor file is the gate the client run waits on, so start() must not publish it
// until the API child has compiled the QuickJS engine. A fresh process pays that one-off
// compile inside whichever request creates its first guest; Apple run 47329646572 charged
// it to a client validate and hit the 30 s compileBudget. Since RR16-001 the API runs in a
// child OS process, so the child reports its post-warm-up cache stats in its ready file
// and the supervisor gates on that file. Every restart spawns a fresh child, so every
// child must warm before it is reported ready. The warm-up must not touch replay state.
func TestEngineWarmedBeforeDescriptor(t *testing.T) {
	f, err := start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()

	ready := f.lastReady()
	if ready.Warm == nil || ready.Warm.Entries < 1 || ready.Warm.Misses < 1 {
		t.Fatalf("start() published the descriptor before the child warmed the backend engine: %+v", ready)
	}
	// The warm-up runs on a throwaway app id: the fixture's upstream counters stay clean.
	if got := f.counter(t, "POST /api/echo"); got != 0 {
		t.Fatalf("warm-up touched the upstream counters: %d", got)
	}
	// A restart spawns a FRESH child process, which must warm before the hook reports ready.
	oldPid, newPid, err := f.restartHTTP(t)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if newPid == oldPid {
		t.Fatalf("restart did not change the child process: %d", oldPid)
	}
	ready = f.lastReady()
	if ready.PID != newPid {
		t.Fatalf("ready file PID %d != restart newPid %d", ready.PID, newPid)
	}
	if ready.Warm == nil || ready.Warm.Entries < 1 || ready.Warm.Misses < 1 {
		t.Fatalf("post-restart child did not warm the backend engine: %+v", ready)
	}
	var apps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.call("GET", "/apps", nil, f.desc.AdminToken, &apps); err != nil {
		t.Fatalf("admin after restart: %v", err)
	}
}

// lastReady returns the ready record of the child currently serving.
func (s *supervisor) lastReady() childReady {
	c := s.currentChild()
	if c == nil {
		return childReady{}
	}
	return c.ready
}

// supervisorEntryTest is the test that runs the full SUPERVISOR flow when the supervisor
// itself is a `go test` binary (see TestSmushTestserverSupervisorEntry). Keep the name in
// sync with TestSignalDuringStartupKillsChildAndRemovesDir, which re-execs the test
// binary with it. The descriptor path travels in SMUSH_TESTSERVER_OUT.
const supervisorEntryTest = "TestSmushTestserverSupervisorEntry"

// TestSmushTestserverSupervisorEntry is the supervisor flow under `go test`: the test
// binary's entry is the generated testing main (which never calls main()), so a test that
// needs the REAL supervisor binary (signal handling, cleanup-on-failure) re-execs this
// binary by test name. In a normal test run SMUSH_TESTSERVER_OUT is unset and the entry
// is inert. It mirrors main(): signal handling installed before the child spawns, cleanup
// via close on every failure path (RR17-001). The non-zero exit on startup failure is what
// TestSignalDuringStartupKillsChildAndRemovesDir asserts.
func TestSmushTestserverSupervisorEntry(t *testing.T) {
	out := os.Getenv("SMUSH_TESTSERVER_OUT")
	if out == "" {
		t.Skip("supervisor entry; runs only when re-exec'd by TestSignalDuringStartupKillsChildAndRemovesDir")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := start(ctx)
	if err != nil {
		t.Fatalf("supervisor: startup failed: %v", err) // start() already cleaned up; exit non-zero
	}
	defer s.close()
	if err := writeDescriptor(out, s.desc); err != nil {
		t.Fatalf("supervisor: write descriptor: %v", err)
	}
	<-ctx.Done()
}

// TestSignalDuringStartupKillsChildAndRemovesDir (RR17-001, RR18-001): start the real
// supervisor binary, send SIGTERM while the child is still warming up (before the
// descriptor exists), and assert the supervisor exits non-zero, the child PID is gone
// (killed and reaped) and the fixture dir is removed. The child PID is observed via the
// status file the supervisor writes early (SMUSH_TESTSERVER_STATUS), because the
// descriptor is written only at the end of startup. The child's warm-up is blocked by
// SMUSH_TESTSERVER_CHILD_WARM_DELAY so the signal ALWAYS lands during startup — the
// test cannot skip because warm-up finished first (RR18-001).
func TestSignalDuringStartupKillsChildAndRemovesDir(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outFile := filepath.Join(dir, "descriptor.json")
	statusFile := filepath.Join(dir, "status.json")
	cmd := exec.Command(exe, "-test.run=^"+supervisorEntryTest+"$", "-test.timeout=1h")
	cmd.Env = append(os.Environ(),
		"SMUSH_TESTSERVER_OUT="+outFile, "SMUSH_TESTSERVER_STATUS="+statusFile,
		"SMUSH_TESTSERVER_CHILD_WARM_DELAY=15s")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	// Wait until the supervisor has launched its child (status file written right after
	// Start) — the descriptor must not exist yet: the child is still in warm-up.
	var status struct {
		PID int    `json:"pid"`
		Dir string `json:"dir"`
	}
	deadline := time.Now().Add(3 * time.Minute)
	for status.PID == 0 {
		if time.Now().After(deadline) {
			t.Fatal("supervisor never launched a child")
		}
		data, err := os.ReadFile(statusFile)
		if err == nil {
			_ = json.Unmarshal(data, &status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(outFile); err == nil {
		t.Fatal("descriptor already published despite the warm-up delay hook; startup phase not exercised")
	}

	// SIGTERM during warm-up: the supervisor must kill and reap the child, remove the
	// fixture dir, and exit non-zero.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		if err == nil {
			t.Fatal("supervisor exited 0 after SIGTERM during startup, want non-zero")
		}
	case <-time.After(3 * time.Minute):
		_ = cmd.Process.Kill()
		t.Fatal("supervisor did not exit after SIGTERM during startup")
	}

	// The child must be gone (killed and reaped by the supervisor's cleanup).
	deadline = time.Now().Add(30 * time.Second)
	for pidAlive(status.PID) {
		if time.Now().After(deadline) {
			t.Fatalf("child %d still alive after supervisor shutdown", status.PID)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The fixture dir must be removed.
	if _, err := os.Stat(status.Dir); !os.IsNotExist(err) {
		t.Fatalf("fixture dir %s not removed after SIGTERM during startup: %v", status.Dir, err)
	}
	if _, err := os.Stat(statusFile); !os.IsNotExist(err) {
		t.Fatalf("status file %s not removed after supervisor shutdown", statusFile)
	}
}

// TestSmushTestserverChildEntry is the child-process entry point under `go test`: the
// test binary's entry is the generated testing main (which never calls main()), so the
// supervisor selects this single test by name when it re-execs the test binary (see
// childLaunch in main.go). In a normal test run the supervisor env vars are unset and the
// entry is inert.
func TestSmushTestserverChildEntry(t *testing.T) {
	dir := os.Getenv("SMUSH_TESTSERVER_CHILD_DIR")
	ready := os.Getenv("SMUSH_TESTSERVER_CHILD_READY")
	cert := os.Getenv("SMUSH_TESTSERVER_CHILD_CERT")
	key := os.Getenv("SMUSH_TESTSERVER_CHILD_KEY")
	if dir == "" || ready == "" || cert == "" || key == "" {
		t.Skip("supervised child entry; runs only when re-exec'd by the supervisor")
	}
	runChild(dir, ready, cert, key) // returns only after the supervisor sends SIGTERM
}
