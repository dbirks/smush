package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/backend/wasm"
)

func TestFixture(t *testing.T) {
	f, err := start()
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

// keyed issues an API request with the admin bearer and an optional Idempotency-Key header.
func (f *fixture) keyed(t *testing.T, method, path string, body any, key string) (int, string) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.desc.BaseURL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.desc.AdminToken)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := f.client.Do(req)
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

func (f *fixture) counter(t *testing.T, key string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.desc.BaseURL+"/__testserver/counters", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Total int            `json:"total"`
		Paths map[string]int `json:"paths"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Paths[key]
}

// TestSeededReplayRoutes verifies the seeds the native replay tests depend on: the mock provider
// alias, the connection alias against the loopback upstream, and the counting backend route, each
// honoring Idempotency-Key so a lost-response retry cannot duplicate the effect.
func TestSeededReplayRoutes(t *testing.T) {
	f, err := start()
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

// TestRestartEndpoint verifies the /__testserver/restart hook: the API closes and reopens from
// the same on-disk paths on the same address and certificate, persisted idempotency receipts
// survive the restart (same key, no duplicate upstream effect), and new keyed requests still
// work with the original admin token.
func TestRestartEndpoint(t *testing.T) {
	f, err := start()
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()

	path := "/apps/" + f.desc.AppUUID + "/connections/" + f.desc.ConnectionAlias + "/request"
	body := map[string]any{"method": "POST", "path": "/api/echo", "body": map[string]any{"text": "hello"}}
	status, first := f.keyed(t, http.MethodPost, path, body, "restart-key-1")
	if status != http.StatusOK {
		t.Fatalf("first: %d %s", status, first)
	}
	if got := f.counter(t, "POST /api/echo"); got != 1 {
		t.Fatalf("upstream hits after first = %d, want 1", got)
	}
	if err := f.restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	// The original admin token still authenticates after the restart.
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
	// The pre-restart idempotency receipt is persisted: same key replays without a new effect.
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

// TestBackendEngineWarmedBeforeDescriptor guards the ordering that native replay tests depend on:
// the descriptor file is the gate the client run waits on, so start() must not publish it until the
// QuickJS engine has been compiled. Apple run 47329646572 charged that one-off compile to a client
// validate and hit the 30 s compileBudget (HTTP 504 TIMEOUT) at 49 s into the test; a hot cache
// takes it out of every client's budget. The warm-up must also not touch the replay app's state.
func TestBackendEngineWarmedBeforeDescriptor(t *testing.T) {
	before := wasm.CompileCacheStats()
	f, err := start()
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	after := wasm.CompileCacheStats()
	// Whichever order the tests in this binary ran in, start() must have gone
	// through the bundle compile cache and left something cached.
	if after.Entries < 1 || (after.Hits+after.Misses) <= (before.Hits+before.Misses) {
		t.Fatalf("start() did not warm the backend engine before publishing the descriptor: %+v -> %+v", before, after)
	}
	// The second warm-up (what POST /__testserver/restart does) must reuse the cached
	// bytecode rather than re-parse, which also proves the warm bundle is the cached entry.
	hitsBefore := after.Hits
	if err := warmBackendLogged("second warm"); err != nil {
		t.Fatal(err)
	}
	if got := wasm.CompileCacheStats(); got.Hits <= hitsBefore || got.Misses != after.Misses {
		t.Fatalf("second warm-up recompiled instead of hitting the cache: %+v", got)
	}
	// The warm-up runs on a throwaway app id: the fixture's replay backend still counts
	// invocations exactly as the native tests expect.
	if got := f.counter(t, "POST /api/echo"); got != 0 {
		t.Fatalf("warm-up touched the upstream counters: %d", got)
	}
	// Restart keeps working and re-warms.
	if err := f.restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if got := wasm.CompileCacheStats(); got.Hits <= hitsBefore {
		t.Fatalf("restart did not re-warm the backend engine: %+v", got)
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
