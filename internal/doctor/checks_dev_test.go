package doctor

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/config"
)

func configServer(listen, public string) config.Server {
	return config.Server{Listen: listen, PublicURL: public}
}

// ciOptions points the dev check at a fake checkout with a pinned toolchain.
func ciOptions(t *testing.T, versions map[string]string, missing map[string]bool) Options {
	t.Helper()
	o, m, home := baseOptions()
	o.RepoRoot = home
	o.Dev = true
	m.addFile(home+"/go.mod", "module github.com/dbirks/smush\n\ngo 1.27.4\n", 0o644)
	m.addFile(home+"/package.json", `{"packageManager":"pnpm@12.23.0","engines":{"node":">=26.0.0"}}`, 0o644)
	o.LookPath = func(name string) (string, error) {
		if missing[name] {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		v, ok := versions[name]
		if !ok {
			return nil, errors.New(name + " exploded")
		}
		return []byte(v), nil
	}
	return o
}

func TestCIPrerqsCheck(t *testing.T) {
	good := map[string]string{
		"go":    "go version go1.27.4 linux/amd64",
		"node":  "v26.13.1",
		"pnpm":  "12.23.0",
		"other": "",
	}

	t.Run("all prereqs met", func(t *testing.T) {
		o := ciOptions(t, good, nil)
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusOK)
		for _, want := range []string{"go 1.27.4 ok", "node v26.13.1 ok", "pnpm 12.23.0 matches packageManager", "gitleaks ok"} {
			if !strings.Contains(c.Detail, want) {
				t.Fatalf("detail lost %q: %q", want, c.Detail)
			}
		}
	})

	t.Run("tool missing fails", func(t *testing.T) {
		o := ciOptions(t, good, map[string]bool{"node": true})
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
		if !strings.Contains(c.Detail, "node: not found") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("pnpm mismatch fails", func(t *testing.T) {
		o := ciOptions(t, map[string]string{"go": good["go"], "node": good["node"], "pnpm": "9.1.0"}, nil)
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
		if !strings.Contains(c.Detail, "does not match packageManager pnpm@12.23.0") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("old node fails", func(t *testing.T) {
		o := ciOptions(t, map[string]string{"go": good["go"], "node": "v22.3.0", "pnpm": "12.23.0"}, nil)
		wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
	})

	t.Run("old go fails", func(t *testing.T) {
		o := ciOptions(t, map[string]string{"go": "go version go1.24.0 linux/amd64", "node": good["node"], "pnpm": "12.23.0"}, nil)
		wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
	})

	t.Run("gitleaks missing fails", func(t *testing.T) {
		o := ciOptions(t, good, map[string]bool{"gitleaks": true})
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
		if !strings.Contains(c.Detail, "gitleaks: not found") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("version command broken warns", func(t *testing.T) {
		o := ciOptions(t, map[string]string{"go": good["go"], "node": good["node"]}, nil)
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
		if !strings.Contains(c.Detail, "pnpm:") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("package.json unreadable warns", func(t *testing.T) {
		o := ciOptions(t, good, nil)
		o.PackageManagerFile = "/nope/package.json"
		c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
		if !strings.Contains(c.Detail, "pnpm: "+"/nope/package.json unreadable") && !strings.Contains(c.Detail, "pnpm:") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("outside a checkout skips", func(t *testing.T) {
		o, m, _ := baseOptions()
		m.wd = ""
		o.RepoRoot = ""
		wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusSkip)
	})

	t.Run("hidden without the dev flag", func(t *testing.T) {
		o := offline(ciOptions(t, good, map[string]bool{"go": true, "node": true, "pnpm": true, "gitleaks": true}))
		o.Dev = false
		for _, c := range Run(context.Background(), o) {
			if c.ID == "ci-prereqs" {
				t.Fatal("ci-prereqs must only run with the dev flag")
			}
		}
	})
}

func TestHealthCheck(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Fatalf("probe path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	o, _, _ := baseOptions()
	o.Server = ok.URL
	c := wantCheck(t, []Check{newEnv(o).healthCheck(context.Background())}, "health", StatusOK)
	if !strings.Contains(c.Detail, "/healthz") {
		t.Fatalf("detail = %q", c.Detail)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer bad.Close()
	o.Server = bad.URL
	c = wantCheck(t, []Check{newEnv(o).healthCheck(context.Background())}, "health", StatusFail)
	if !strings.Contains(c.Detail, "503") {
		t.Fatalf("detail should record the status: %q", c.Detail)
	}

	down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := down.URL
	down.Close()
	o.Server = addr
	c = wantCheck(t, []Check{newEnv(o).healthCheck(context.Background())}, "health", StatusFail)
	if c.Remedy == "" || strings.Contains(c.Remedy, "firewall is open") {
		t.Fatalf("health remedy must stay unmeasured: %q", c.Remedy)
	}
}

func TestNetworkChecks(t *testing.T) {
	serve := newListener(t)
	defer serve.Close()
	o, _, _ := baseOptions()
	o.Network = true
	o.Interfaces = func() ([]string, error) { return []string{"eth0: 10.0.0.54"}, nil }
	o.LookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "smush.example" {
			return []string{"10.0.0.54"}, nil
		}
		return nil, errors.New("no such host")
	}
	cfg := configServer(serve.Addr().String(), "https://smush.example:8443")
	checks := newEnv(o).networkChecks(context.Background(), cfg, nil)
	wantCheck(t, checks, "listen", StatusOK)
	wantCheck(t, checks, "interfaces", StatusOK)
	wantCheck(t, checks, "port", StatusOK)
	wantCheck(t, checks, "dns", StatusOK)
	wantCheck(t, checks, "tls-connect", StatusSkip)

	o.Interfaces = func() ([]string, error) { return nil, errors.New("route ip+net: no such network interface") }
	wantCheck(t, newEnv(o).networkChecks(context.Background(), cfg, nil), "interfaces", StatusWarn)

	o.Interfaces = func() ([]string, error) { return []string{}, nil }
	wantCheck(t, newEnv(o).networkChecks(context.Background(), cfg, nil), "interfaces", StatusWarn)
	e := newEnv(o)

	dead := newListener(t)
	deadAddr := dead.Addr().String()
	dead.Close()
	cfg = configServer(deadAddr, "")
	c := wantCheck(t, e.networkChecks(context.Background(), cfg, nil), "port", StatusFail)
	if strings.Contains(c.Remedy, "firewall is") {
		t.Fatalf("doctor may not claim firewall state: %q", c.Remedy)
	}
	wantCheck(t, e.networkChecks(context.Background(), configServer(serve.Addr().String(), "not a url"), nil), "dns", StatusFail)
	wantCheck(t, e.networkChecks(context.Background(), configServer(serve.Addr().String(), "https://missing.example"), nil), "dns", StatusFail)
	wantCheck(t, e.networkChecks(context.Background(), cfg, errors.New("bad config")), "listen", StatusSkip)
}

func TestTLSCheckAgainstLiveServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	// Doctor never disables verification: against the platform trust store the test certificate must
	// fail. With a test-only root pool the same handshake passes and the expiry is reported.
	o, _, _ := baseOptions()
	o.Server = srv.URL
	o.Now = func() time.Time { return time.Now() }
	wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusFail)

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	o.DialTLSContext = func(ctx context.Context, addr string) (net.Conn, error) {
		d := &tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}}
		return d.DialContext(ctx, "tcp", addr)
	}
	c := wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusOK)
	if !strings.Contains(c.Detail, "TLSv1.") {
		t.Fatalf("detail should record the protocol: %q", c.Detail)
	}

	o.Server = "http://127.0.0.1:1"
	wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusSkip)

	o.Server = "https://127.0.0.1:1"
	wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusFail)
}

func TestRunOrderAndStatusVocabulary(t *testing.T) {
	srv := newListener(t)
	defer srv.Close()
	o, m, home := baseOptions()
	m.addFile(inHome(home, "data", "keys", "VERSION"), "1\n", 0o600)
	m.addFile(inHome(home, "data", "keys", "master.key"), fakeKey, 0o600)
	m.add(inHome(home, "data", "keys"), 0o700)
	o.RepoRoot = home
	o.EngineVersionFile = inHome(home, "engines", "quickjs", "VERSION")
	m.addFile(o.EngineVersionFile, pinnedVersion, 0o644)
	o.Dev = true
	o.Network = true
	o.Server = "http://" + srv.Addr().String()
	o.Interfaces = func() ([]string, error) { return []string{"lo: 127.0.0.1"}, nil }
	o.BuildInfo = func() Build {
		return Build{Version: "1.0.0", Commit: "cafe123", GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64"}
	}
	o.Assets = func() bool { return true }
	o.LookPath = func(string) (string, error) { return "/usr/bin/tool", nil }
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		return []byte(map[string]string{
			"go":   "go version go1.27.4 linux/amd64",
			"node": "v26.13.1",
			"pnpm": "12.23.0",
		}[name]), nil
	}

	checks := Run(context.Background(), offline(o))
	seen := map[string]bool{}
	for _, c := range checks {
		if seen[c.ID] {
			t.Fatalf("duplicate check id %q", c.ID)
		}
		seen[c.ID] = true
		switch c.Status {
		case StatusOK, StatusWarn, StatusFail, StatusSkip:
		default:
			t.Fatalf("check %q has unknown status %q", c.ID, c.Status)
		}
		if c.Title == "" || c.Detail == "" {
			t.Fatalf("check %+v is missing title or detail", c)
		}
		if strings.Contains(strings.ToLower(c.Detail), fakeKey) {
			t.Fatalf("check %q leaked key material", c.ID)
		}
	}
	for _, want := range []string{"version", "config", "data-dir", "db", "keys", "tls", "providers",
		"engine", "oci", "assets", "health", "ci-prereqs", "listen", "interfaces", "port", "dns", "tls-connect"} {
		if !seen[want] {
			t.Fatalf("Run reported %v, missing %q", ids(checks), want)
		}
	}
	// Stable order: the local checks always come first.
	if checks[0].ID != "version" || checks[1].ID != "config" {
		t.Fatalf("unexpected order: %v", ids(checks))
	}
	if wantCheck(t, checks, "db", StatusSkip).Detail == "" {
		t.Fatal("skip checks still need a detail")
	}
}

func newListener(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}
