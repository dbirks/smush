package wasm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/backend"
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
	const expectedSHA256 = "d16b885d5f1137d7a567007b73e712972fa8b5a66d1c9ea18e39cb392e5de4c4"
	if enginePinnedSHA256 != expectedSHA256 {
		t.Fatalf("%s: pinned sha256 = %s, want %s", enginePinHint, enginePinnedSHA256, expectedSHA256)
	}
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
	if engineVersionFromBytes(b, "0.10.1") {
		t.Errorf("%s: %s mentions an unexpected engine version 0.10.1", enginePinHint, path)
	}
	t.Logf("engine version: %s (reported) / %s (module bytes)", version, enginePinnedVersion)
}

// TestEnginePinMatchesFixture ties the Go constant to the shared pin fixture,
// which is what scripts/check-engine-versions.mjs compares the constant
// against (that script only reads engine.go; this test reads the fixture), so
// the pin cannot be moved on one side of the check alone.
func TestEnginePinMatchesFixture(t *testing.T) {
	fixture := filepath.Join("..", "..", "..", "fixtures", "engine-versions.json")
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("no %s in this tree: %v", fixture, err)
	}
	var pins struct{ Wasm string }
	if err := json.Unmarshal(b, &pins); err != nil {
		t.Fatalf("%s: parse %s: %v", enginePinHint, fixture, err)
	}
	if pins.Wasm != enginePinnedVersion {
		t.Errorf("%s: %s says wasm %q but engine.go pins %q",
			enginePinHint, fixture, pins.Wasm, enginePinnedVersion)
	}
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
		"upgraded": {version: "0.19.0", sha256hex: strings.Repeat("a", 64), modulePath: "/tmp/other.wasm"},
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

// guestFileProbeBundle is the brief's test 2: guest code that imports the
// engine modules that survive lockdown and tries, in order, to read and write
// one specific host file (/etc/hostname) and to list the working directory.
// It is inline rather than in testdata/ so this file owns the whole pin.
const guestFileProbeBundle = `(() => {
	const TARGET = "/etc/hostname";
	const tag = (e) => "threw:" + String(e && e.message ? e.message : e).replace(/\s+/g, " ").slice(0, 80);
	const bytes = (u8, n) => {
		let s = "";
		for (let i = 0; i < n; i++) s += String.fromCharCode(u8[i]);
		return s;
	};
	async function handle(request, context) {
		const rep = {};
		let os = null, std = null;
		try { os = await import("qjs:os"); rep.importOs = "resolved:" + Object.keys(os).length + " keys"; }
		catch (e) { rep.importOs = tag(e); }
		try { std = await import("qjs:std"); rep.importStd = "resolved:" + Object.keys(std).length + " keys"; }
		catch (e) { rep.importStd = tag(e); }
		try { const b = await import("qjs:bjson"); rep.importBjson = "resolved:" + Object.keys(b).length + " keys"; }
		catch (e) { rep.importBjson = tag(e); }

		const read = async (k, fn) => {
			try {
				const v = await fn();
				rep[k] = v === null || v === undefined ? "null" : (typeof v === "string" ? v : JSON.stringify(v));
			} catch (e) { rep[k] = tag(e); }
		};
		await read("loadFile", () => std && std.loadFile(TARGET));
		await read("stdRead", () => {
			const f = std && std.open(TARGET, "r");
			if (!f) return "open-null";
			const line = f.gets ? f.gets(128) : "";
			f.close();
			return "READ:" + line;
		});
		await read("osStat", () => {
			if (!os) return "no os module";
			const r = os.stat(TARGET);
			return r[0] ? "STAT:" + JSON.stringify(r[0]) : "errno:" + r[1];
		});
		await read("osFdRead", () => {
			if (!os) return "no os module";
			const fd = os.open(TARGET, 0, 0);
			if (fd < 0) return "errno:" + fd;
			const buf = new Uint8Array(128);
			const n = os.read(fd, buf, 0, 128);
			os.close(fd);
			return n <= 0 ? "read:" + n : "DATA:" + bytes(buf, n);
		});

		const write = async (k, fn) => {
			try {
				const v = await fn();
				rep[k] = v === true ? "SUCCESS" : String(v);
			} catch (e) { rep[k] = tag(e); }
		};
		await write("stdWrite", () => {
			const f = std && std.open(TARGET, "w");
			if (!f) return "open-null";
			f.puts("smush-pin-pwned");
			f.close();
			return true;
		});
		await write("stdWriteFile", () => {
			if (!std) return "no std module";
			std.writeFile(TARGET, "smush-pin-pwned");
			return true;
		});
		await write("osFdWrite", () => {
			if (!os) return "no os module";
			const flags = (os.O_WRONLY | 0) | (os.O_CREAT | 0) | (os.O_TRUNC | 0);
			const fd = os.open(TARGET, flags, 0o644);
			if (fd < 0) return "errno:" + fd;
			const p = new Uint8Array(15);
			const s = "smush-pin-pwned";
			for (let i = 0; i < s.length; i++) p[i] = s.charCodeAt(i);
			os.write(fd, p, 0, s.length);
			os.close(fd);
			return true;
		});

		rep.cwd = (() => {
			try {
				if (!os || typeof os.getcwd !== "function") return "no getcwd";
				const c = os.getcwd();
				return "CWD:" + (Array.isArray(c) ? String(c[0]) : String(c));
			} catch (e) { return tag(e); }
		})();
		const listing = (k, p) => read(k, () => {
			if (!os) return "no os module";
			const r = os.readdir(p);
			if (!r || !r[0]) return "errno:" + (r ? r[1] : "null");
			return "ENTRIES:" + JSON.stringify(r[0]);
		});
		await listing("readdirDot", ".");
		await listing("readdirRoot", "/");
		const cw = rep.cwd && rep.cwd.indexOf("CWD:") === 0 ? rep.cwd.slice(4) : "";
		if (cw) { await listing("readdirCwd", cw); } else { rep.readdirCwd = "no cwd"; }

		return { status: 200, headers: { "content-type": "application/json" }, body: rep };
	}
	globalThis.__smushBackend = { handle };
})();`

// probeHostFile is the host file the guest probe is pointed at: a small, world
// readable file whose contents are host data by definition.
const probeHostFile = "/etc/hostname"

func TestEngineGuestFileSurfaceDenied(t *testing.T) {
	before, err := os.ReadFile(probeHostFile)
	if err != nil {
		t.Skipf("host probe file %s unreadable: %v", probeHostFile, err)
	}
	beforeInfo, err := os.Stat(probeHostFile)
	if err != nil {
		t.Fatal(err)
	}
	hostNames, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	d := New(Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx := context.Background()
	if err := d.Prepare(ctx, "app-pin-file", 1, []byte(guestFileProbeBundle)); err != nil {
		t.Fatalf("prepare probe bundle: %v", err)
	}
	if err := d.Start(ctx, "app-pin-file", 1); err != nil {
		t.Fatalf("start probe bundle: %v", err)
	}
	defer d.Stop(ctx, "app-pin-file", 1)
	resp, err := d.Invoke(ctx, backend.Context{AppID: "app-pin-file", DeviceID: "dev-test", Generation: 1},
		backend.Request{Method: "POST", Path: "/pin", Body: []byte("{}")})
	if err != nil {
		t.Fatalf("invoke probe: %v", err)
	}
	var seen map[string]string
	if err := json.Unmarshal(resp.Body, &seen); err != nil {
		t.Fatalf("probe body %s: %v", resp.Body, err)
	}
	// Every probe must answer with one of these denial shapes. A read that ever
	// came back looking like content is a containment breach and fails the test
	// loudly — the pin exists so that is a red CI run, not a silent threat-model
	// change (docs/research/qjs-wasm-upgrade.md option B).
	denials := []struct {
		key     string
		allowed []string
	}{
		// The engine registers these modules and the binding cannot unregister
		// them (ADR-0002), so the import resolving is expected; the file ops on
		// it are what must be inert.
		{"importOs", []string{"resolved:", "threw:"}},
		{"importStd", []string{"resolved:", "threw:"}},
		{"importBjson", []string{"resolved:", "threw:"}},
		{"loadFile", []string{"threw:", "null", "errno:"}},
		{"stdRead", []string{"threw:", "open-null", "errno:"}},
		{"osStat", []string{"errno:", "threw:", "no os module"}},
		{"osFdRead", []string{"errno:", "read:", "threw:", "no os module"}},
		{"stdWrite", []string{"open-null", "threw:", "errno:"}},
		{"stdWriteFile", []string{"threw:", "open-null", "errno:"}},
		{"osFdWrite", []string{"errno:", "threw:", "no os module"}},
		// The WASI root is the deny mount, so the guest's cwd is "/" and every
		// listing of it is empty; neither may ever name the real process cwd.
		{"cwd", []string{"CWD:/", "no getcwd", "threw:"}},
		{"readdirDot", []string{"ENTRIES:[]", "errno:", "threw:", "no os module"}},
		{"readdirRoot", []string{"ENTRIES:[]", "errno:", "threw:", "no os module"}},
		{"readdirCwd", []string{"no cwd", "ENTRIES:[]", "errno:", "threw:", "no os module"}},
	}
	for _, tc := range denials {
		got, ok := seen[tc.key]
		if !ok {
			t.Errorf("%s: probe reported no key (body %s)", tc.key, resp.Body)
			continue
		}
		t.Logf("%-13s -> %s", tc.key, got)
		denied := false
		for _, a := range tc.allowed {
			if strings.HasPrefix(got, a) {
				denied = true
				break
			}
		}
		if !denied {
			t.Errorf("%s: %q is not a denial (allowed %v); %s", tc.key, got, tc.allowed, enginePinHint)
		}
	}

	// 1. No read may have returned the host file's content.
	hostName := strings.TrimSpace(string(before))
	for _, k := range []string{"loadFile", "stdRead", "osStat", "osFdRead", "readdirDot", "readdirRoot", "readdirCwd"} {
		if hostName != "" && strings.Contains(seen[k], hostName) {
			t.Errorf("%s: guest read host file %s: %q", k, probeHostFile, seen[k])
		}
	}

	// 2. No listing may reflect the process working directory, and the guest's
	// cwd may not be it either.
	if cwd, cerr := os.Getwd(); cerr == nil && strings.Contains(seen["cwd"], cwd) {
		t.Errorf("cwd probe leaked the process working directory: %q", seen["cwd"])
	}
	for _, k := range []string{"readdirDot", "readdirRoot", "readdirCwd"} {
		for _, e := range hostNames {
			if strings.Contains(seen[k], e.Name()) {
				t.Errorf("%s: listing %q contains working-directory entry %q", k, seen[k], e.Name())
			}
		}
	}

	// 3. The host file must be byte-identical afterwards.
	after, err := os.ReadFile(probeHostFile)
	if err != nil {
		t.Fatalf("re-read %s: %v", probeHostFile, err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("guest modified host file %s: was %q now %q; %s", probeHostFile, before, after, enginePinHint)
	}
	if afterInfo, serr := os.Stat(probeHostFile); serr != nil || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Errorf("%s mtime changed (%v -> %v, %v); %s", probeHostFile, beforeInfo.ModTime(), afterInfo.ModTime(), serr, enginePinHint)
	}
}

// probeConfig is a guestConfig for engine probes: the same nonexistent WASI
// deny mount a real driver uses, a small heap, no output capture.
func probeConfig() guestConfig {
	return guestConfig{
		denyDir:     filepath.Join(os.TempDir(), "smush-wasm-pin-deny-"+strconv.Itoa(os.Getpid())+"-never-exists"),
		memoryBytes: 8 << 20,
	}
}
