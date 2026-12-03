package wasm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The engine pin: the QuickJS-NG module we execute is embedded by a
// dependency that has no release process and no disclosure channel
// (docs/research/qjs-wasm-upgrade.md §1), so any change to those bytes must
// break a test rather than silently move the threat model. Every failure
// message below carries enginePinHint, which names the three places to
// update together.

func TestEnginePinHintWorded(t *testing.T) {
	// The pin only helps if breaking it names the three places to change
	// together, so the sentence itself is under test.
	const want = "backend QuickJS engine changed: update " +
		"docs/research/qjs-wasm-upgrade.md, THREAT-MODEL and the pin together"
	if enginePinHint != want {
		t.Errorf("pin hint reworded: %q, want %q", enginePinHint, want)
	}
}

func TestEnginePinSHA256(t *testing.T) {
	b, path, err := engineModuleBytes()
	if err != nil {
		t.Fatalf("%s: cannot read the embedded %s module: %v", enginePinHint, engineDepModule, err)
	}
	if len(b) == 0 {
		t.Fatalf("%s: %s is empty", enginePinHint, path)
	}
	sum := sha256.Sum256(b)
	got := hex.EncodeToString(sum[:])
	if got != enginePinnedSHA256 {
		t.Errorf("%s: %s sha256 = %s, want %s", enginePinHint, path, got, enginePinnedSHA256)
	}
	// The fingerprint used by the startup log must agree with the direct read.
	fp, err := engineModuleFingerprint()
	if err != nil {
		t.Fatalf("%s: fingerprint: %v", enginePinHint, err)
	}
	if fp.sha256hex != got {
		t.Errorf("%s: cached fingerprint %s != %s", enginePinHint, fp.sha256hex, got)
	}
	t.Logf("engine module: %s (%d bytes, sha256 %s)", path, len(b), got)
}

func TestEnginePinVersion(t *testing.T) {
	// Primary: ask the engine itself (navigator.userAgent = "quickjs-ng/<v>"),
	// which is the identity the running interpreter reports before lockdown.
	version, err := probeEngineVersion(probeConfig())
	if err != nil {
		t.Fatalf("%s: engine version probe failed: %v", enginePinHint, err)
	}
	if version != enginePinnedVersion {
		t.Errorf("%s: engine reports version %q, want %q", enginePinHint, version, enginePinnedVersion)
	}

	// Secondary: the version literal inside the module bytes, the `strings`
	// check recorded in docs/research/qjs-wasm-upgrade.md §1.
	b, path, err := engineModuleBytes()
	if err != nil {
		t.Fatalf("%s: %v", enginePinHint, err)
	}
	if !engineVersionFromBytes(b, enginePinnedVersion) {
		t.Errorf("%s: %s does not contain the %s/%s marker",
			enginePinHint, path, engineName, enginePinnedVersion)
	}
	if engineVersionFromBytes(b, "0.18.0") {
		t.Errorf("%s: %s mentions an unexpected engine version 0.18.0", enginePinHint, path)
	}
	t.Logf("engine version: %s (reported) / %s (module bytes)", version, enginePinnedVersion)
}

func TestEnginePinDependencyVersion(t *testing.T) {
	if got := engineDepVersion(); got != engineDepVersionPinned {
		t.Errorf("%s: built against %s %s, pin documented for %s",
			enginePinHint, engineDepModule, got, engineDepVersionPinned)
	}
}

func TestEngineUserAgentParsing(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"quickjs-ng/0.10.1", "0.10.1"},
		{"QuickJS/0.10.1", "0.10.1"},
		{"  quickjs-ng/0.18.0  ", "0.18.0"},
		{"", ""},
	} {
		if got := parseEngineUserAgent(tc.in); got != tc.want {
			t.Errorf("parseEngineUserAgent(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEngineIdentityReportIsLoud(t *testing.T) {
	// Pinned engine -> one info line with the required structured fields.
	r := engineIdentity(probeConfig())
	if r.err != nil {
		t.Fatalf("%s: identity: %v", enginePinHint, r.err)
	}
	if !r.pinned() {
		t.Fatalf("%s: version=%q sha256=%q", enginePinHint, r.version, r.sha256hex)
	}
	level, _, attrs := engineIdentityReport(r)
	if level != slog.LevelInfo {
		t.Errorf("pinned engine logged at %s, want INFO", level)
	}
	fields := map[string]any{}
	for i := 0; i+1 < len(attrs); i += 2 {
		fields[attrs[i].(string)] = attrs[i+1]
	}
	for _, k := range []string{"engine", "version", "sha256"} {
		if v, ok := fields[k]; !ok || v == "" {
			t.Errorf("report field %q missing/empty: %v", k, fields)
		}
	}
	if fields["engine"] != engineName || fields["version"] != enginePinnedVersion ||
		fields["sha256"] != enginePinnedSHA256 {
		t.Errorf("%s: report fields = %v", enginePinHint, fields)
	}

	// A swapped engine must warn with the pin hint, and so must an engine we
	// cannot identify at all.
	for name, rep := range map[string]engineReport{
		"upgraded": {version: "0.18.0", sha256hex: strings.Repeat("a", 64), modulePath: "/tmp/other.wasm"},
		"unknown":  {version: "", sha256hex: ""},
	} {
		level, msg, _ := engineIdentityReport(rep)
		if level != slog.LevelWarn {
			t.Errorf("%s engine logged at %s, want WARN", name, level)
		}
		if !strings.Contains(msg, enginePinHint) {
			t.Errorf("%s engine message %q lacks the pin hint %q", name, msg, enginePinHint)
		}
	}
}

// TestEngineReportLoggedOnceAtLoad checks that loading a guest produces the
// info line, and that it happens exactly once per process.
func TestEngineReportLoggedOnceAtLoad(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	engineOnce = sync.Once{} // this test owns the once guard
	reportEngine(log, probeConfig())
	first := buf.String()
	if !strings.Contains(first, "engine=quickjs-ng") ||
		!strings.Contains(first, "version="+enginePinnedVersion) ||
		!strings.Contains(first, "sha256="+enginePinnedSHA256) {
		t.Fatalf("%s: startup report missing fields: %q", enginePinHint, first)
	}
	if strings.Contains(first, "level=WARN") {
		t.Fatalf("%s: pinned engine logged a warning: %q", enginePinHint, first)
	}

	buf.Reset()
	reportEngine(log, probeConfig())
	reportEngine(nil, probeConfig()) // nil logger must not panic the driver
	if buf.Len() != 0 {
		t.Fatalf("engine report logged twice: %q", buf.String())
	}
	engineOnce = sync.Once{} // let later tests in this process re-report if they care
}

// TestEngineReportWiredIntoDriver checks the production path: a driver built
// with Options.Log must emit the identity line when the engine is first loaded
// by a real driver call, and must not fail the call.
func TestEngineReportWiredIntoDriver(t *testing.T) {
	var buf bytes.Buffer
	engineOnce = sync.Once{}
	defer func() { engineOnce = sync.Once{} }()

	d := New(Options{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	if err := d.Validate(context.Background(), []byte(
		`(() => { globalThis.__smushBackend = { handle: async () => ({ status: 200, headers: {}, body: {} }) }; })()`)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	line := buf.String()
	if !strings.Contains(line, "level=INFO") ||
		!strings.Contains(line, "engine=quickjs-ng") ||
		!strings.Contains(line, "version="+enginePinnedVersion) ||
		!strings.Contains(line, "sha256="+enginePinnedSHA256) {
		t.Fatalf("%s: driver did not log the engine identity: %q", enginePinHint, line)
	}
	t.Logf("startup log: %s", strings.TrimSpace(line))
}

// probeConfig is a guestConfig for engine probes: the same nonexistent WASI
// deny mount a real driver uses, a small heap, no output capture.
func probeConfig() guestConfig {
	return guestConfig{
		denyDir:     filepath.Join(os.TempDir(), "smush-wasm-pin-deny-"+strconv.Itoa(os.Getpid())+"-never-exists"),
		memoryBytes: 8 << 20,
	}
}
