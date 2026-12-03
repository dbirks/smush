// Package doctor performs local and network diagnostics without changing server state (O-01).
//
// Every check is read-only and reports id, title, status (ok|warn|fail|skip), detail and remedy.
// Details never carry secret material: key files are inspected by name, permission bits and decoded
// byte count only; provider probes send no credentials; configuration errors come from internal/config,
// which quotes paths and unknown key names but never values.
//
// The outside world is reached through Options fields — filesystem, clock, executable lookups,
// subprocesses, the OCI availability probe and the provider list — so every check is deterministic
// under test.
package doctor

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// Check statuses.
const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"
	StatusSkip = "skip"
)

// Check is one diagnostic result.
type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Remedy string `json:"remedy"`
}

func check(id, title, status, detail, remedy string) Check {
	return Check{ID: id, Title: title, Status: status, Detail: detail, Remedy: remedy}
}

// Options selects the checks and injects the environment. Zero values mean "use the real world": the
// process filesystem, time.Now, exec.LookPath, exec.Command, the internal/backend/oci availability
// probe and the embedded console.
type Options struct {
	// Home is an explicit SMUSH_HOME; empty falls back to the environment and platform defaults.
	Home string
	// Server is the admin origin used by the health and tls-connect checks.
	Server string
	// Network adds the S-04 probes (bind address, interfaces, port, DNS, live TLS, provider base URLs).
	// CLI-01: `smush doctor network --json`.
	Network bool
	// Dev adds the ci-prereqs check; a deployed instance has no business requiring development tools.
	Dev bool
	// Deep runs the full PRAGMA integrity_check regardless of database size.
	Deep bool
	// Assets reports whether the built admin console is embedded. nil defaults to internal/web.
	Assets func() bool
	// HTTP is used by the health and provider probes; nil uses a 3 second client.
	HTTP *http.Client

	// --- injection points that make the checks deterministic in tests ---

	// FS replaces the filesystem view.
	FS fileSystem
	// Now replaces time.Now.
	Now func() time.Time
	// LookPath replaces exec.LookPath.
	LookPath func(string) (string, error)
	// RunCommand runs a fixed argv (never a shell string) and returns stdout.
	RunCommand func(ctx context.Context, name string, args ...string) ([]byte, error)
	// OCIAvailable is the internal/backend/oci probe; nil error means rootless podman works.
	OCIAvailable func(ctx context.Context) error
	// OpenDB opens the control database read-only.
	OpenDB func(ctx context.Context, path string) (dbHandle, error)
	// Migrations lists the schema versions this binary expects.
	Migrations func() ([]string, error)
	// Providers lists configured provider aliases and base URLs.
	Providers func(ctx context.Context, db dbHandle) ([]provider, error)
	// Env reads an environment variable (SMUSH_MASTER_KEY_FILE).
	Env func(string) string
	// Interfaces lists "name: ipv4" strings; nil uses net.Interfaces.
	Interfaces func() ([]string, error)
	// LookupHost resolves a hostname; nil uses net.DefaultResolver.
	LookupHost func(ctx context.Context, host string) ([]string, error)
	// EngineProbe reports the status and detail of the engine embedded in this binary, if the runtime
	// exposes one. nil means "no public probe exists", which is reported, not invented.
	EngineProbe func() (status, detail string)
	// EngineVersionFile overrides the path of engines/quickjs/VERSION.
	EngineVersionFile string
	// PackageManagerFile overrides <repo root>/package.json for the ci-prereqs check.
	PackageManagerFile string
	// RepoRoot is the checkout used for VERSION/package.json/go.mod; empty walks up from the cwd.
	RepoRoot string
	// BuildInfo reports the binary identity for the version check; nil uses internal/version.
	BuildInfo func() Build
	// DialTLSContext replaces the TLS handshake used by the tls-connect check. nil uses the platform
	// verifier; tests inject a dialer with a test-only root pool. Doctor never disables verification.
	DialTLSContext func(ctx context.Context, addr string) (net.Conn, error)
}

// handshake performs one TLS connection with the platform verifier (minimum TLS 1.2).
func (o Options) handshake(ctx context.Context, addr, serverName string) (net.Conn, error) {
	if o.DialTLSContext != nil {
		return o.DialTLSContext(ctx, addr)
	}
	dialer := &tls.Dialer{Config: &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return dialer.DialContext(dctx, "tcp", addr)
}

// Build is the binary identity the version check prints.
type Build struct {
	Version   string
	Commit    string
	GoVersion string
	GOOS      string
	GOARCH    string
}

// provider is the subset of a provider record doctor reports. Secret names are deliberately excluded.
type provider struct {
	Alias   string
	Kind    string
	BaseURL string
}

// Run executes the checks for opts in a stable order. It never returns an error: a check that could
// not be performed is reported as fail or skip with a remedy.
func Run(ctx context.Context, opts Options) []Check {
	e := newEnv(opts)
	var out []Check
	add := func(cs ...Check) { out = append(out, cs...) }

	cfg, cfgErr := e.config()
	add(versionCheck(e))
	add(configCheck(cfgErr))
	add(e.dataDirCheck(cfgErr))

	dbCheck, db := e.dbCheck(ctx, cfgErr)
	defer func() {
		if db != nil {
			_ = db.Close()
		}
	}()
	add(dbCheck)
	add(e.keysCheck())
	add(e.tlsCheck(cfg, cfgErr))
	add(e.providerCheck(ctx, db, cfgErr))
	add(e.engineCheck())
	add(e.ociCheck(ctx))
	add(assetsCheck(opts))
	add(e.healthCheck(ctx))
	if opts.Dev {
		add(e.ciCheck(ctx))
	}
	if opts.Network {
		add(e.networkChecks(ctx, cfg, cfgErr)...)
	}
	return out
}
