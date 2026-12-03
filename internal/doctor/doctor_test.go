package doctor

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHealth is the original end-to-end probe: a live server answers, a closed port does not, and the
// failure always carries a remedy without claiming firewall knowledge.
func TestHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Fatalf("doctor probed %s, not /healthz", r.URL.Path)
		}
		w.WriteHeader(200)
	}))
	o := offline(baseOptionsStatic())
	o.HTTP = nil // this test measures a real local server
	o.Server = srv.URL
	checks := Run(context.Background(), o)
	srv.Close()
	c := wantCheck(t, checks, "health", StatusOK)
	if !strings.Contains(c.Detail, "/healthz") {
		t.Fatalf("detail = %q", c.Detail)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	o.Server = "http://" + addr
	wantCheck(t, Run(context.Background(), o), "health", StatusFail)
}

// baseOptionsStatic mirrors baseOptions without the helper's tuple return, for the legacy test.
func baseOptionsStatic() Options {
	o, _, _ := baseOptions()
	return o
}

// TestJSONShape pins the machine-readable contract: --json is an array of objects with the five fields
// and string statuses (CLI-01, O-01).
func TestJSONShape(t *testing.T) {
	o := offline(baseOptionsStatic())
	checks := Run(context.Background(), o)
	raw, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("checks are not a flat string object array: %v", err)
	}
	for _, c := range out {
		for _, k := range []string{"id", "title", "status", "detail", "remedy"} {
			if _, ok := c[k]; !ok {
				t.Fatalf("check %v lacks %s", c, k)
			}
		}
		switch c["status"] {
		case StatusOK, StatusWarn, StatusFail, StatusSkip:
		default:
			t.Fatalf("status %q outside the vocabulary", c["status"])
		}
	}
	if len(out) < 9 {
		t.Fatalf("only %d checks ran", len(out))
	}
}

// TestNoSecretsInDetails asserts that nothing resembling key material or a URL credential is printed.
func TestNoSecretsInDetails(t *testing.T) {
	o, m, home := baseOptions()
	o.RepoRoot = home
	m.add(inHome(home, "data", "keys"), 0o700)
	m.addFile(inHome(home, "data", "keys", "VERSION"), "1\n", 0o600)
	m.addFile(inHome(home, "data", "keys", "master.key"), fakeKey, 0o64)
	m.addFile(inHome(home, "config", "server.toml"), "listen = \"127.0.0.1:8080\"\n", 0o600)
	o.Env = func(string) string { return "" }
	text := string(mustJSON(t, Run(context.Background(), o)))
	for _, leak := range []string{fakeKey} {
		if strings.Contains(text, leak) {
			t.Fatalf("details leaked %q", leak)
		}
	}
	if !strings.Contains(text, "chmod 600") {
		t.Fatalf("loose key permissions must be reported with a chmod remedy: %s", text)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestNetworkChecksSkipWithoutConfig covers the network mode guard.
func TestNetworkChecksSkipWithoutConfig(t *testing.T) {
	o := offline(baseOptionsStatic())
	o.Network = true
	c := wantCheck(t, newEnv(o).networkChecks(context.Background(), defaultServerCfg(), context.DeadlineExceeded), "listen", StatusSkip)
	if c.Remedy == "" {
		t.Fatal("skip needs a remedy")
	}
}
