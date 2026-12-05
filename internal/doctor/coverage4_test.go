package doctor

// coverage4_test.go drives the runtime and development-tool checks against real files and real
// subprocesses, the pure helpers one line at a time, and the whole-suite contract: every named area is
// reported and a failure in one never aborts the rest (O-01).

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestOCICheckAndProbe covers the OCI probe's own answers (most test hosts have no podman, which is
// the documented skip) and the warn path when the runtime answers with something that is not an
// availability problem.
func TestOCICheckAndProbe(t *testing.T) {
	c := newEnv(Options{}).ociCheck(context.Background())
	switch c.Status {
	case StatusSkip, StatusWarn, StatusOK:
	default:
		t.Fatalf("oci status %q: an optional runtime must never fail the base server", c.Status)
	}
	if err := ociAvailable(context.Background()); err == nil {
		t.Log("podman answered; the availability probe is live on this host")
	}

	// A runtime that answers but rejects the pinned bundle is not an availability failure.
	o := Options{OCIAvailable: func(context.Context) error {
		return httpx.Errorf(httpx.CodeInvalidArgument, "the runtime is there but the image is wrong")
	}}
	c = wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusWarn)
	if strings.Contains(c.Detail, "not found") {
		t.Fatalf("a responding runtime must not read as absent: %q", c.Detail)
	}
	// podman answers and is found on PATH: ok with the binary name.
	o = Options{
		OCIAvailable: func(context.Context) error { return nil },
		LookPath:     func(string) (string, error) { return "/usr/bin/podman", nil },
	}
	if c := wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusOK); !strings.Contains(c.Detail, "/usr/bin/podman") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// podman answers through a configured binary that is not on PATH.
	o.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	if c := wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusOK); !strings.Contains(c.Detail, "configured OCI binary") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// podman absent and docker present: the check must not suggest docker works.
	o = Options{
		OCIAvailable: func(context.Context) error { return errors.New("podman: executable file not found") },
		LookPath:     func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	if c := wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusSkip); !strings.Contains(c.Detail, "docker") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// podman absent, docker absent, and the "no such file" wording.
	o.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusSkip)
	o.OCIAvailable = func(context.Context) error { return errors.New("podman: no such file or directory") }
	wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", StatusSkip)
}

// TestEngineCheckWithRealFiles exercises the QuickJS-NG pin check against real files, including the
// fetched-source mismatch scripts/fetch-quickjs.sh can leave behind.
func TestEngineCheckWithRealFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "engines", "quickjs")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	pin := "name=quickjs-ng\ntag=v0.18.0\nurl=https://example.invalid/x.zip\nsha256=" +
		strings.Repeat("a", 64) + "\nlicense=MIT\n"
	pinned := filepath.Join(dir, "VERSION")
	if err := os.WriteFile(pinned, []byte(pin), 0o644); err != nil {
		t.Fatal(err)
	}
	o := Options{RepoRoot: root, Assets: func() bool { return true }}
	c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusOK)
	if strings.Contains(c.Detail, strings.Repeat("a", 64)) {
		t.Fatal("the detail must shorten the digest")
	}
	// An explicit EngineVersionFile wins over the repository layout.
	o.EngineVersionFile = pinned
	if _, explicit := newEnv(o).engineVersionPath(); !explicit {
		t.Fatal("an explicit pin file must be reported as an override")
	}

	// A fetched marker that matches is reported; one that does not warns with the remedy.
	if err := os.WriteFile(filepath.Join(dir, "src", ".sha256"), []byte(strings.Repeat("a", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c = wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusOK); !strings.Contains(c.Detail, "fetched sources match the pin") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", ".sha256"), []byte(strings.Repeat("b", 64)), 0o644); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusWarn)
	if !strings.Contains(c.Remedy, "fetch-quickjs.sh") {
		t.Fatalf("remedy = %q", c.Remedy)
	}

	// Malformed pins.
	for name, body := range map[string]string{
		"no name":    "tag=v1\nsha256=" + strings.Repeat("a", 64) + "\nlicense=MIT\n",
		"bad digest": "name=q\ntag=v1\nsha256=nothex\nlicense=MIT\n",
		"http url":   "name=q\ntag=v1\nurl=http://x/y\nsha256=" + strings.Repeat("a", 64) + "\nlicense=MIT\n",
	} {
		if err := os.WriteFile(pinned, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusFail); c.Detail == "" {
			t.Fatalf("%s: empty detail", name)
		}
	}
	if err := os.WriteFile(pinned, []byte(pin), 0o644); err != nil {
		t.Fatal(err)
	}

	// The pin file exists but cannot be read.
	if os.Geteuid() != 0 {
		if err := os.Chmod(pinned, 0o000); err != nil {
			t.Fatal(err)
		}
		c = wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusFail)
		if !strings.Contains(c.Remedy, "readable") {
			t.Fatalf("remedy = %q", c.Remedy)
		}
		if err := os.Chmod(pinned, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// No repository root at all: the relative path is used and a missing pin is a skip.
	e := newEnv(Options{FS: &covWdFS{}})
	if c := wantCheck(t, []Check{e.engineCheck()}, "engine", StatusSkip); !strings.Contains(c.Detail, "VERSION not found") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// The probe hook reports an embedded engine that disagrees with the pin. The fetched marker has
	// to match first: a mismatch is reported before the probe is consulted.
	if err := os.WriteFile(filepath.Join(dir, "src", ".sha256"), []byte(strings.Repeat("a", 64)), 0o644); err != nil {
		t.Fatal(err)
	}
	o.EngineProbe = func() (string, string) { return StatusFail, "embedded quickjs is v0.17.0" }
	if c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusFail); !strings.Contains(c.Detail, "embedded quickjs") {
		t.Fatalf("detail = %q", c.Detail)
	}
	o.EngineProbe = func() (string, string) { return StatusOK, "embedded engine ok" }
	if c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusOK); !strings.Contains(c.Detail, "embedded engine ok") {
		t.Fatalf("detail = %q", c.Detail)
	}
}

// TestCIPrerqsCoversEveryToolBranch drives the dev check through the branches the happy path misses.
func TestCIPrerqsCoversEveryToolBranch(t *testing.T) {
	o, m, home := baseOptions()
	o.RepoRoot = home
	o.Dev = true
	m.addFile(home+"/go.mod", "module github.com/dbirks/smush\n\ngo 1.27.4\n", 0o644)
	m.addFile(home+"/package.json", `{"packageManager":"pnpm@12.26.0"}`, 0o644)

	// Every tool answers with something unusable.
	o.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		switch name {
		case "go":
			return nil, errors.New("go: signal: killed")
		case "node":
			return nil, errors.New("node: exec format error")
		default:
			return nil, errors.New(name + ": boom")
		}
	}
	c := wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
	for _, want := range []string{"`go version` failed", "`node --version` failed", "`pnpm --version` failed", "gitleaks ok"} {
		if !strings.Contains(c.Detail, want) {
			t.Fatalf("detail lost %q: %q", want, c.Detail)
		}
	}

	// Unparsable version banners.
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		switch name {
		case "go":
			return []byte("go version (devel)"), nil
		case "node":
			return []byte("vX.Y.Z"), nil
		default:
			return []byte("12.26.0"), nil
		}
	}
	c = wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
	if !strings.Contains(c.Detail, "go: unparsable") || !strings.Contains(c.Detail, "node: unparsable") {
		t.Fatalf("detail = %q", c.Detail)
	}

	// A go older than go.mod, an old node, and a pnpm that does not match the pin.
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		switch name {
		case "go":
			return []byte("go version go1.20.5 linux/amd64"), nil
		case "node":
			return []byte("v18.0.0"), nil
		default:
			return []byte("9.0.0"), nil
		}
	}
	c = wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
	for _, want := range []string{"older than go.mod requires", "older than §1 requires", "does not match packageManager"} {
		if !strings.Contains(c.Detail, want) {
			t.Fatalf("detail lost %q: %q", want, c.Detail)
		}
	}

	// Toolchain-suffixed banners still parse, and a missing gitleaks is a fail.
	o.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		switch name {
		case "go":
			return []byte("go version go1.27.4-X:nodwarf5 linux/amd64"), nil
		case "node":
			return []byte("v26.13.1"), nil
		default:
			return []byte("12.26.0"), nil
		}
	}
	o.LookPath = func(name string) (string, error) {
		if name == "gitleaks" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	c = wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
	if !strings.Contains(c.Detail, "go 1.27.4 ok") || !strings.Contains(c.Detail, "secret-scan.sh") {
		t.Fatalf("detail = %q", c.Detail)
	}

	// node missing entirely, and a package.json that cannot be read.
	o.LookPath = func(name string) (string, error) {
		if name == "node" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	m.statErr(home+"/package.json", errors.New("permission denied"))
	c = wantCheck(t, []Check{newEnv(o).ciCheck(context.Background())}, "ci-prereqs", StatusFail)
	if !strings.Contains(c.Detail, "node: not found") || !strings.Contains(c.Detail, "package.json unreadable") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if strings.Contains(c.Detail, "matches packageManager") {
		t.Fatalf("an unreadable pin must not claim a match: %q", c.Detail)
	}

	// No package.json at all; a packageManager that is not a pnpm pin; malformed JSON.
	o2, m2, home2 := baseOptions()
	o2.RepoRoot = home2
	// Stub every tool so the host PATH (CI has no gitleaks) cannot change the verdict. The versions
	// are per tool, so each tool's expected banner shape is visible here and an unexpected invocation
	// fails loudly instead of inheriting the pnpm answer (RR33-015). gitleaks is presence-only.
	o2.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	o2Versions := map[string]string{
		"go":   "go version go1.27.4 linux/amd64",
		"node": "v26.13.1",
		"pnpm": "12.26.0",
	}
	o2.RunCommand = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		v, ok := o2Versions[name]
		if !ok {
			return nil, errors.New(name + " exploded")
		}
		return []byte(v), nil
	}
	m2.addFile(home2+"/go.mod", "module github.com/dbirks/smush\n\ngo 1.27.4\n", 0o644)
	c = wantCheck(t, []Check{newEnv(o2).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
	if !strings.Contains(c.Detail, "no package.json") {
		t.Fatalf("detail = %q", c.Detail)
	}
	m2.addFile(home2+"/package.json", `{"packageManager":"npm@10.0.0"}`, 0o644)
	c = wantCheck(t, []Check{newEnv(o2).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
	if !strings.Contains(c.Detail, "is not a pnpm pin") {
		t.Fatalf("detail = %q", c.Detail)
	}
	m2.addFile(home2+"/package.json", `{`, 0o644)
	c = wantCheck(t, []Check{newEnv(o2).ciCheck(context.Background())}, "ci-prereqs", StatusWarn)
	if !strings.Contains(c.Detail, "not valid JSON") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// An explicit PackageManagerFile that cannot be read.
	o2.PackageManagerFile = filepath.Join(home2, "override.json")
	m2.statErr(o2.PackageManagerFile, errors.New("permission denied"))
	if want, warn := newEnv(o2).pnpmPinned(); want != "" || warn != "packageManager file unreadable" {
		t.Fatalf("pnpmPinned with an unreadable override = %q, %q", want, warn)
	}
	// No repository root: the whole check skips rather than warns about a missing checkout.
	if c := wantCheck(t, []Check{newEnv(Options{FS: &covWdFS{}, Dev: true}).ciCheck(context.Background())}, "ci-prereqs", StatusSkip); c.Remedy == "" {
		t.Fatal("the skip needs a remedy")
	}

	// go.mod unreadable or without a go directive: the floor falls back to the build toolchain.
	o4, m4, home4 := baseOptions()
	o4.RepoRoot = home4
	m4.addFile(home4+"/package.json", `{"packageManager":"pnpm@12.26.0"}`, 0o644)
	m4.statErr(home4+"/go.mod", errors.New("permission denied"))
	if mv := minGoVersion(newEnv(o4)); mv == "" {
		t.Fatal("minGoVersion must fall back to the build toolchain")
	}
	m4.addFile(home4+"/go.mod", "module x\n\ntoolchain go1.27.4\n", 0o644)
	if mv := minGoVersion(newEnv(o4)); mv == "" {
		t.Fatal("minGoVersion must fall back rather than return nothing")
	}
	// A banner with no version at all parses to "" and warns (already covered above); compareDotVersion
	// treats missing components as zero.
	if compareDotVersion("1.27", "1.27.0") != 0 {
		t.Fatal("a missing component must count as zero")
	}
	if compareDotVersion("1.27.4", "1.28") >= 0 {
		t.Fatal("1.27.4 must be older than 1.28")
	}
	if compareDotVersion("1.28", "1.27.4") <= 0 {
		t.Fatal("1.28 must be newer than 1.27.4")
	}
	if _, ok := parseNodeMajor("nope"); ok {
		t.Fatal("parseNodeMajor must reject a non-version")
	}
	if n, ok := parseNodeMajor("  v26.1.1 "); !ok || n != 26 {
		t.Fatalf("parseNodeMajor = %d, %v", n, ok)
	}
}

// TestSmallHelpersPinTheirOwnEdges covers the pure helpers one line at a time.
func TestSmallHelpersPinTheirOwnEdges(t *testing.T) {
	if got := aliasList([]provider{{Alias: "a", Kind: ""}, {Alias: "b", Kind: "llm"}}); got != "a(?), b(llm)" {
		t.Fatalf("aliasList = %q", got)
	}
	if got := firstLine("  one\r\ntwo"); got != "one" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := firstLine("  only-one-line \n"); got != "only-one-line" {
		t.Fatalf("firstLine(single) = %q", got)
	}
	if isMissingTable(nil) {
		t.Fatal("isMissingTable(nil) must be false")
	}
	if !isMissingTable(errors.New(`no such table: schema_migrations`)) {
		t.Fatal("isMissingTable must recognise the driver wording")
	}
	if isMissingTable(errors.New("no such table: objects")) {
		t.Fatal("isMissingTable must stay scoped to schema_migrations")
	}
	if got := trimPatch("1.27"); got != "1.27" {
		t.Fatalf("trimPatch(1.27) = %q", got)
	}
	if got := trimPatch("1.27.4"); got != "1.27" {
		t.Fatalf("trimPatch(1.27.4) = %q", got)
	}
	if got := trimPatch("1"); got != "1" {
		t.Fatalf("trimPatch(1) = %q", got)
	}
	if got := parseGoVersion("go version devel linux/amd64"); got != "" {
		t.Fatalf("parseGoVersion(devel) = %q", got)
	}
	if got := parseGoVersion("go version go1.27 linux/amd64"); got != "1.27" {
		t.Fatalf("parseGoVersion = %q", got)
	}
	if got := parseGoVersion(""); got != "" {
		t.Fatalf("parseGoVersion(empty) = %q", got)
	}
	if n := atoiPrefix("12x3"); n != 12 {
		t.Fatalf("atoiPrefix = %d", n)
	}
	if n := atoiPrefix("x1"); n != 0 {
		t.Fatalf("atoiPrefix(non-numeric) = %d", n)
	}
	if got := fallback("  ", "default text"); got != "default text" {
		t.Fatalf("fallback = %q", got)
	}
	if got := fallback("real", "default"); got != "real" {
		t.Fatalf("fallback passthrough = %q", got)
	}
	if severity("skip") != 0 || severity(StatusOK) != 1 || severity(StatusWarn) != 2 || severity(StatusFail) != 3 {
		t.Fatal("severity pins the worst-status rollup")
	}
	if got := short("0123456789abcdef"); got != "0123456789ab" {
		t.Fatalf("short = %q", got)
	}
	if got := short("tiny"); got != "tiny" {
		t.Fatalf("short(short) = %q", got)
	}
	if got := problemMessage(errors.New("plain error")); got != "plain error" {
		t.Fatalf("problemMessage(plain) = %q", got)
	}
	if got := problemMessage(httpx.Errorf(httpx.CodeUnavailable, "runtime is down\nsecond line")); got != "runtime is down" {
		t.Fatalf("problemMessage(problem) = %q", got)
	}
	if got := errStr(nil); got != "" {
		t.Fatalf("errStr(nil) = %q", got)
	}
	if got := errStr(errors.New("boom")); got != "boom" {
		t.Fatalf("errStr = %q", got)
	}
	h, p := hostPort("[::1]:8443")
	if h != "::1" || p != "8443" {
		t.Fatalf("hostPort(ipv6) = %q, %q", h, p)
	}
	h, p = hostPort("127.0.0.1")
	if h != "127.0.0.1" || p != "8080" {
		t.Fatalf("hostPort(no port) = %q, %q", h, p)
	}
	h, p = hostPort("0.0.0.0:9999")
	if h != "0.0.0.0" || p != "9999" {
		t.Fatalf("hostPort = %q, %q", h, p)
	}
	if got := tlsVersionName(tls.VersionTLS13); got != "TLSv1.3" {
		t.Fatalf("tlsVersionName(1.3) = %q", got)
	}
	if got := tlsVersionName(tls.VersionTLS12); got != "TLSv1.2" {
		t.Fatalf("tlsVersionName(1.2) = %q", got)
	}
	if got := tlsVersionName(0x0301); got != "0x0301" {
		t.Fatalf("tlsVersionName(unknown) = %q", got)
	}
	if contains([]string{"a"}, "b") {
		t.Fatal("contains(b) must be false")
	}
	if !contains([]string{"a", "b"}, "b") {
		t.Fatal("contains(b) must be true")
	}
	if n, err := decodedLen([]byte("not base64!")); err == nil || n != 0 {
		t.Fatalf("decodedLen(bad) = %d, %v", n, err)
	}
	if n, err := decodedLen([]byte(" YWJj \n")); err != nil || n != 3 {
		t.Fatalf("decodedLen = %d, %v", n, err)
	}
	if got := defaultServer; got != "http://127.0.0.1:8080" {
		t.Fatalf("the default probe origin moved: %q", got)
	}
}

// TestPermProblemsRespectThePlatform pins the unix-only permission rules (S-02): on windows nothing is
// reported, because the mode bits there are synthetic.
func TestPermProblemsRespectThePlatform(t *testing.T) {
	e := newEnv(Options{})
	if got := e.permProblem(0o700, "/x", 0o700); got != "" {
		t.Fatalf("a matching mode must be silent, got %q", got)
	}
	if got := e.permProblem(0o755, "/x", 0o700); !strings.Contains(got, "0755") {
		t.Fatalf("loose mode = %q", got)
	}
	if got := e.keyPermProblem("master.key", 0o600); got != "" {
		t.Fatalf("0600 must be acceptable, got %q", got)
	}
	if got := e.keyPermProblem("master.key", 0o400); got != "" {
		t.Fatalf("a stricter owner-only mode must be accepted, got %q", got)
	}
	if got := e.keyPermProblem("master.key", 0o040); !strings.Contains(got, "group or other") {
		t.Fatalf("group-readable = %q", got)
	}
	if got := e.keyPermProblem("master.key", 0o100); !strings.Contains(got, "not readable by its owner") {
		t.Fatalf("owner-unreadable = %q", got)
	}
	if got := e.keyPermProblem("master.key", 0o001); !strings.Contains(got, "group or other") {
		t.Fatalf("other-writable = %q", got)
	}
	if got := e.dirPermProblem("/definitely-not-here-cov2"); !strings.Contains(got, "stat failed") {
		t.Fatalf("dirPermProblem on a missing directory = %q", got)
	}
	win := newEnv(Options{FS: &covWdFS{wd: "/", dotmod: true}})
	win.goos = "windows"
	if got := win.permProblem(0o777, "/x", 0o700); got != "" {
		t.Fatalf("windows must not judge mode bits, got %q", got)
	}
	if got := win.keyPermProblem("k", 0o777); got != "" {
		t.Fatalf("windows keyPermProblem = %q", got)
	}
	if got := win.dirPermProblem("/x"); got != "" {
		t.Fatalf("windows dirPermProblem = %q", got)
	}
}

// TestRunProducesTheDocumentedCheckSet runs the whole suite against a real temporary instance with the
// production probes, pinning O-01's claim that every named area is reported and that a failure in one
// area never aborts the rest.
func TestRunProducesTheDocumentedCheckSet(t *testing.T) {
	home := t.TempDir()
	covWriteControlDB(t, filepath.Join(home, "data", "smush.db"), []string{"001_init"}, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("doctor probed %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	o := Options{Home: home, Server: up.URL, Deep: true, Assets: func() bool { return true }, Network: true, Dev: true}
	checks := Run(context.Background(), o)
	for _, id := range []string{"version", "config", "data-dir", "db", "keys", "tls", "providers", "engine", "oci", "assets", "health", "listen", "interfaces", "port", "dns", "tls-connect", "ci-prereqs"} {
		if c := find(t, checks, id); c.Title == "" || c.Status == "" {
			t.Fatalf("check %s is incomplete: %+v", id, c)
		}
	}
	c := wantCheck(t, checks, "db", StatusWarn) // only 001_init applied: the rest are pending
	if !strings.Contains(c.Detail, "PRAGMA integrity_check ok") {
		t.Fatalf("--deep must run the full integrity check: %q", c.Detail)
	}
	if !strings.Contains(c.Remedy, "smush serve") {
		t.Fatalf("pending migrations must carry the boot remedy: %q", c.Remedy)
	}
	if c := wantCheck(t, checks, "keys", StatusSkip); !strings.Contains(c.Detail, "No keyring") {
		t.Fatalf("keys = %q", c.Detail)
	}
	// The tls-connect probe skips on an http origin; the listen probe reports the bind.
	wantCheck(t, checks, "tls-connect", StatusSkip)
	// Nothing in the report may carry a secret or a key.
	raw, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"-----BEGIN", "master.v", "password"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("the report leaked %q", leak)
		}
	}
}
