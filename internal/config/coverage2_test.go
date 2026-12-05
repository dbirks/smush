package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// This file widens coverage of the failure paths of S-01 / S-02 / ADR-0024 handling: unreadable or
// partial server.toml, unusable bind addresses, unusable public_url values, the platform layout
// fallbacks in resolvePaths, the instance-lock error paths and the Ensure() permission errors.

// cov2WriteFile creates one regular file (used to make a path that cannot hold a directory).
func cov2WriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// cov2UnsetHome makes os.UserHomeDir fail: on every non-Windows platform an empty HOME is rejected,
// which is exactly the situation config must report with an actionable message (S-02).
func cov2UnsetHome(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("os.UserHomeDir reads USERPROFILE on Windows")
	}
	t.Setenv("HOME", "")
}

// TestLoadServerReportsReadErrors pins S-02: a config directory that cannot be read is a startup
// error naming the file, never a silent fall back to the defaults (a operator whose file is
// unreadable must not unknowingly start with default policy).
func TestLoadServerReportsReadErrors(t *testing.T) {
	root := t.TempDir()
	cov2WriteFile(t, filepath.Join(root, "config"), "not a directory")
	p := Paths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
	}
	_, err := LoadServer(p)
	if err == nil {
		t.Fatal("LoadServer accepted an unreadable config directory")
	}
	if !strings.Contains(err.Error(), "read") {
		t.Fatalf("error = %v, want the read diagnosis", err)
	}
	if !strings.Contains(err.Error(), ServerFile) {
		t.Fatalf("error = %v, want it to name %s", err, ServerFile)
	}
	var pe *os.PathError
	if !errors.As(err, &pe) {
		t.Fatalf("error = %v, want the wrapped *os.PathError so callers can inspect it", err)
	}
	if runtime.GOOS != "windows" && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("error = %v, want it to wrap ENOTDIR", err)
	}
}

// TestLoadServerPartialFileKeepsEveryDefault covers the branch where server.toml exists but sets no
// bind address: the loopback default (S-01) plus the derived preview port and log level still apply.
func TestLoadServerPartialFileKeepsEveryDefault(t *testing.T) {
	p := tempPaths(t)
	writeServerFile(t, p, "log_level = \"warn\"\n")
	got, err := LoadServer(p)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if got.Listen != DefaultListen {
		t.Fatalf("Listen = %q, want the loopback default %q", got.Listen, DefaultListen)
	}
	if got.PreviewListen != "127.0.0.1:8081" {
		t.Fatalf("PreviewListen = %q, want the derived preview port", got.PreviewListen)
	}
	if got.LogLevel != "warn" {
		t.Fatalf("LogLevel = %q, want warn", got.LogLevel)
	}
	if got.Snapshots.MaxConfigBackupAge != DefaultMaxConfigBackupAge {
		t.Fatalf("max_config_backup_age = %q, want %q (ADR-0024)", got.Snapshots.MaxConfigBackupAge, DefaultMaxConfigBackupAge)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

// TestLoadServerRejectsUnusableListen pins S-01: a listen address with a non-numeric port cannot
// even yield a default preview bind, so the load fails instead of half-starting.
func TestLoadServerRejectsUnusableListen(t *testing.T) {
	p := tempPaths(t)
	writeServerFile(t, p, "listen = \"api.example.com:http\"\n")
	_, err := LoadServer(p)
	if err == nil {
		t.Fatal("LoadServer accepted a listen address with a non-numeric port")
	}
	if !strings.Contains(err.Error(), "numeric port") {
		t.Fatalf("error = %v, want the numeric-port diagnosis", err)
	}
}

// TestValidateRejectsUnusableListen is the same check for a Server built in memory (flags, tests):
// an empty preview_listen must be derived from listen, and that derivation is part of validation.
func TestValidateRejectsUnusableListen(t *testing.T) {
	err := Server{Listen: "api.example.com:http"}.Validate()
	if err == nil {
		t.Fatal("Validate accepted a listen address with a non-numeric port")
	}
	if !strings.Contains(err.Error(), "numeric port") {
		t.Fatalf("error = %v, want the numeric-port diagnosis", err)
	}
	// The bound port must leave room for the preview port (port+1) above it.
	if err := (Server{Listen: "127.0.0.1:65535"}).Validate(); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("Validate(listen=127.0.0.1:65535) = %v, want the preview-port-room error", err)
	}
}

// TestValidateHostnameIsNotLoopback pins S-01 + M1-R-010: a named (non-IP) bind address is not
// loopback, so cleartext is refused; with TLS it is accepted.
func TestValidateHostnameIsNotLoopback(t *testing.T) {
	cleartext := Server{Listen: "smush.example.com:8443"}
	err := cleartext.Validate()
	if err == nil || !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("Validate(%q) = %v, want the cleartext bind refusal", cleartext.Listen, err)
	}
	withTLS := Server{Listen: "smush.example.com:8443", TLSCert: "c", TLSKey: "k"}
	if err := withTLS.Validate(); err != nil {
		t.Fatalf("Validate with TLS: %v", err)
	}
	// A named preview bind gets the same rule.
	if err := (Server{Listen: "127.0.0.1:8443", PreviewListen: "preview.example.com:8444"}).Validate(); err == nil {
		t.Fatal("Validate accepted a cleartext named preview_listen")
	}
}

// TestValidateUnusablePublicURL covers the remaining public_url refusals: an address url.Parse
// rejects, one without a host, and cleartext http without the development opt-in.
func TestValidateUnusablePublicURL(t *testing.T) {
	base := func(publicURL string) Server {
		return Server{Listen: "127.0.0.1:8080", PreviewListen: "127.0.0.1:8081", PublicURL: publicURL}
	}
	for _, tc := range []struct {
		name, publicURL, want string
	}{
		{"unparsable", "http://[::1", "public_url"},
		{"no host", "https://", "has no host"},
		{"cleartext", "http://smush.example.com:8080", "cleartext"},
	} {
		err := base(tc.publicURL).Validate()
		if err == nil {
			t.Fatalf("%s: Validate(public_url=%q) = nil, want an error", tc.name, tc.publicURL)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	// The same cleartext URL is accepted once the operator opts into development HTTP.
	srv := base("http://smush.example.com:8080")
	srv.DevInsecureHTTP = true
	if err := srv.Validate(); err != nil {
		t.Fatalf("Validate(dev_insecure_http) = %v, want the development opt-in to be honoured", err)
	}
}

// TestValidateKeyWithoutCert covers the mirrored half of the pair check: a key without a cert is as
// unusable as a cert without a key, and the message names both settings.
func TestValidateKeyWithoutCert(t *testing.T) {
	err := Server{Listen: "127.0.0.1:8443", TLSKey: "k"}.Validate()
	if err == nil {
		t.Fatal("Validate accepted tls_key without tls_cert")
	}
	for _, want := range []string{"tls_cert", "tls_key", "set together"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to mention %q", err, want)
		}
	}
}

// TestMaxConfigBackupAgeZeroValueTable pins ADR-0024 for a hand-built Server (flags, tests): the
// zero-valued [snapshots] table parses as the default rather than an error.
func TestMaxConfigBackupAgeZeroValueTable(t *testing.T) {
	d, err := Server{}.MaxConfigBackupAge()
	if err != nil {
		t.Fatalf("Server{}.MaxConfigBackupAge: %v", err)
	}
	if d != 720*time.Hour {
		t.Fatalf("Server{}.MaxConfigBackupAge = %s, want 720h", d)
	}
	if err := (Server{}).Validate(); err != nil {
		t.Fatalf("Validate of the zero value: %v", err)
	}
	// Surrounding whitespace is tolerated at the parse boundary, the way the file loader trims it.
	if _, err := ParseMaxConfigBackupAge("  24h  "); err != nil {
		t.Fatalf("ParseMaxConfigBackupAge(padded): %v", err)
	}
}

// ---------------------------------------------------------------- paths (S-02)

// TestResolvePathsNeedsAHomeDirectory proves every platform layout reports a missing home the same
// actionable way (S-02): the error names SMUSH_HOME as the escape hatch.
func TestResolvePathsNeedsAHomeDirectory(t *testing.T) {
	cov2UnsetHome(t)
	t.Setenv(EnvHome, "")
	for _, goos := range []string{"linux", "darwin", "windows", "freebsd"} {
		_, err := resolvePaths(goos, "")
		if err == nil {
			t.Fatalf("resolvePaths(%q) succeeded without a home directory", goos)
		}
		if !strings.Contains(err.Error(), EnvHome) {
			t.Fatalf("resolvePaths(%q) error = %v, want it to name %s", goos, err, EnvHome)
		}
	}
	// An explicit SMUSH_HOME that expands to ~ needs the home too.
	t.Setenv(EnvHome, "~")
	if _, err := resolvePaths("linux", ""); err == nil {
		t.Fatal("resolvePaths accepted ~ without a home directory")
	}
	// The explicit argument takes the same path as the environment variable.
	if _, err := ResolvePaths("~"); err == nil {
		t.Fatal("ResolvePaths(~) accepted ~ without a home directory")
	}
}

// TestResolvePathsWindowsFallsBackToHome covers the Windows branch when AppData / LocalAppData are
// absent: both must fall back under the profile directory (S-02 "platform-appropriate directories").
func TestResolvePathsWindowsFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join("C:", "Users", "dev", "AppData", "Roaming")
	local := filepath.Join("C:", "Users", "dev", "AppData", "Local")

	// Neither variable set: both fall back to the profile.
	t.Setenv(EnvHome, "")
	t.Setenv("AppData", "")
	t.Setenv("LocalAppData", "")
	t.Setenv("HOME", home)
	p, err := resolvePaths("windows", "")
	if err != nil {
		t.Fatalf("resolvePaths(windows): %v", err)
	}
	if want := filepath.Join(home, "AppData", "Roaming", "Smush", "config"); p.Config != want {
		t.Fatalf("Config = %q, want %q", p.Config, want)
	}
	if want := filepath.Join(home, "AppData", "Local", "Smush", "data"); p.Data != want {
		t.Fatalf("Data = %q, want %q", p.Data, want)
	}
	if want := filepath.Join(home, "AppData", "Local", "Smush", "cache"); p.Cache != want {
		t.Fatalf("Cache = %q, want %q", p.Cache, want)
	}

	// Only AppData set: LocalAppData falls back, AppData is honoured verbatim.
	t.Setenv("AppData", appData)
	t.Setenv("LocalAppData", "")
	p, err = resolvePaths("windows", "")
	if err != nil {
		t.Fatalf("resolvePaths(windows, AppData only): %v", err)
	}
	if want := filepath.Join(appData, "Smush", "config"); p.Config != want {
		t.Fatalf("Config = %q, want %q", p.Config, want)
	}
	if want := filepath.Join(home, "AppData", "Local", "Smush", "data"); p.Data != want {
		t.Fatalf("Data = %q, want the profile fallback %q", p.Data, want)
	}

	// Only LocalAppData set: AppData falls back.
	t.Setenv("AppData", "")
	t.Setenv("LocalAppData", local)
	p, err = resolvePaths("windows", "")
	if err != nil {
		t.Fatalf("resolvePaths(windows, LocalAppData only): %v", err)
	}
	if want := filepath.Join(home, "AppData", "Roaming", "Smush", "config"); p.Config != want {
		t.Fatalf("Config = %q, want the profile fallback %q", p.Config, want)
	}
	if want := filepath.Join(local, "Smush", "data"); p.Data != want {
		t.Fatalf("Data = %q, want %q", p.Data, want)
	}

	// Windows without any of the three inputs cannot resolve a layout at all.
	cov2UnsetHome(t)
	if _, err := resolvePaths("windows", ""); err == nil {
		t.Fatal("resolvePaths(windows) succeeded with no home and no AppData")
	}
}

// TestExpandHomeTilde pins the ~ / ~/sub forms of SMUSH_HOME (S-02 override) against a temp home.
func TestExpandHomeTilde(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.UserHomeDir uses USERPROFILE on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, tc := range []struct{ in, want string }{
		{"~", home},
		{"~/", home},
		{"~/instances/one", filepath.Join(home, "instances", "one")},
		{"~//instances", filepath.Join(home, "instances")},
		{filepath.Join(home, "absolute"), filepath.Join(home, "absolute")},
	} {
		got, err := expandHome(tc.in)
		if err != nil {
			t.Fatalf("expandHome(%q): %v", tc.in, err)
		}
		if got != filepath.Clean(tc.want) {
			t.Fatalf("expandHome(%q) = %q, want %q", tc.in, got, filepath.Clean(tc.want))
		}
	}
	// On POSIX the separator is '/', so a backslash-escaped home is an ordinary relative path.
	if runtime.GOOS != "windows" {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		got, err := expandHome(`~\instances`)
		if err != nil {
			t.Fatalf("expandHome(~\\instances): %v", err)
		}
		if want := filepath.Join(wd, `~\instances`); got != want {
			t.Fatalf("expandHome(~\\instances) = %q, want %q", got, want)
		}
	}
}

// TestEnsureReportsCreationFailure pins S-02's directory setup: a layout that collides with a file
// is reported with the offending directory instead of being half-created.
func TestEnsureReportsCreationFailure(t *testing.T) {
	root := t.TempDir()
	cov2WriteFile(t, filepath.Join(root, "config"), "not a directory")
	p := Paths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
	}
	err := p.Ensure()
	if err == nil {
		t.Fatal("Ensure accepted a config path that is a regular file")
	}
	if !strings.Contains(err.Error(), "create") || !strings.Contains(err.Error(), p.Config) {
		t.Fatalf("error = %v, want it to name the directory it could not create", err)
	}
	if _, statErr := os.Stat(p.Data); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Ensure created %q after failing on config: %v", p.Data, statErr)
	}
}

// TestEnsureReportsChmodFailure pins the 0700 requirement (S-02): when a directory cannot be made
// owner-only, Ensure fails rather than leaving a world-readable layout behind.
func TestEnsureReportsChmodFailure(t *testing.T) {
	if isWindows() {
		t.Skip("chmod is a no-op on Windows")
	}
	dir, ok := cov2UnchmodableDir(t)
	if !ok {
		t.Skip("no host directory available whose chmod is refused; nothing to pin here")
	}
	p := Paths{Config: dir, Data: filepath.Join(t.TempDir(), "data"), Cache: filepath.Join(t.TempDir(), "cache")}
	err := p.Ensure()
	if err == nil {
		t.Fatalf("Ensure(%s) = nil, want the chmod failure", dir)
	}
	if !strings.Contains(err.Error(), "chmod") || !strings.Contains(err.Error(), dir) {
		t.Fatalf("error = %v, want it to name the directory it could not chmod", err)
	}
	if _, statErr := os.Stat(p.Data); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Ensure continued past the failed chmod and created %q: %v", p.Data, statErr)
	}
}

// cov2UnchmodableDir returns an existing directory whose mode cannot be changed (procfs / sysfs
// reject chmod with EPERM), or ("", false) when the host has none.
func cov2UnchmodableDir(t *testing.T) (string, bool) {
	t.Helper()
	for _, cand := range []string{"/proc/self", "/proc/self/task", "/sys/firmware"} {
		fi, err := os.Stat(cand)
		if err != nil || !fi.IsDir() {
			continue
		}
		if err := os.Chmod(cand, 0700); err != nil {
			return cand, true
		}
		t.Logf("note: chmod(%s) unexpectedly succeeded; leaving it alone", cand)
	}
	return "", false
}

// TestIsWindowsMatchesRuntime pins the platform predicate that gates the chmod requirement.
func TestIsWindowsMatchesRuntime(t *testing.T) {
	if got, want := isWindows(), runtime.GOOS == "windows"; got != want {
		t.Fatalf("isWindows() = %v, want %v on %s", got, want, runtime.GOOS)
	}
}

// ---------------------------------------------------------------- lock (S-02)

// TestLockReportsUnusableDataDir pins the single-writer lock's failure modes: a data directory that
// cannot be created, and one that cannot hold the lock file, both fail closed instead of starting
// without a lock (S-02: startup acquires the single-writer instance lock).
func TestLockReportsUnusableDataDir(t *testing.T) {
	// config: create <data> failure (the data path collides with a regular file).
	root := t.TempDir()
	cov2WriteFile(t, filepath.Join(root, "data"), "not a directory")
	_, err := Lock(Paths{Data: filepath.Join(root, "data")})
	if err == nil {
		t.Fatal("Lock accepted a data path that is a regular file")
	}
	if !strings.Contains(err.Error(), "create") {
		t.Fatalf("error = %v, want the create failure", err)
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits do not apply on Windows")
	}
	// open lock file failure: the data directory exists but is not writable.
	data := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(data, 0500); err != nil {
		t.Fatal(err)
	}
	_, err = Lock(Paths{Data: data})
	if err == nil {
		t.Fatal("Lock succeeded on a read-only data directory")
	}
	if errors.Is(err, ErrLocked) {
		t.Fatalf("Lock = ErrLocked, want the open failure: %v", err)
	}
	if !strings.Contains(err.Error(), "lock file") {
		t.Fatalf("error = %v, want the lock-file diagnosis", err)
	}
	if permErr := os.Chmod(data, 0700); permErr != nil {
		t.Fatal(permErr)
	}
	// Once the directory is writable again the lock is acquirable.
	release, err := Lock(Paths{Data: data})
	if err != nil {
		t.Fatalf("Lock after fixing permissions: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}
