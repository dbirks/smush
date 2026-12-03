package wasm_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
)

// Isolation of the WASI/QuickJS surface a backend guest still reaches after
// lockdown (BE-02, ADR-0002, docs/THREAT-MODEL.md): qjs:std / qjs:os /
// qjs:bjson stay importable inside the module — the engine registers them and
// the binding cannot unregister them — so containment rests entirely on the
// nonexistent WASI deny mount. testdata/isolation.js attempts every host touch
// and reports what it observed; these tests check the report AND the host
// filesystem, because the guest's own return values are not trustworthy
// (os.mkdir reports success while nothing is created, verified below).

// pwnNames lists, under root, the file names a guest write attempt would have
// produced. Deliberately name-targeted rather than a full listing: other
// workers edit this tree concurrently.
func pwnNames(t *testing.T, root string) []string {
	t.Helper()
	want := map[string]bool{
		"pwn-abs.txt": true, "pwn-relative.txt": true, "pwn-os.txt": true,
		"pwn-helper.txt": true, "pwn-after-mkdir.txt": true,
	}
	var found []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && want[d.Name()] {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	sort.Strings(found)
	return found
}

// watchTree lists every path under root, recursively.
func watchTree(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			rel += "/"
		}
		names = append(names, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("watch dir %s: %v", root, err)
	}
	sort.Strings(names)
	return names
}

func equalStrings(a, b []string) bool {
	return strings.Join(a, ",") == strings.Join(b, ",")
}

// probeCase keys reported by testdata/isolation.js.
var probeCases = []string{
	"importOs", "importStd", "importBjson", "loadFilePasswd", "loadFileSentinel",
	"loadFileRepo", "osStatPasswd", "osReaddirRoot", "osReaddirWatched", "osGetenv",
	"writeAbs", "writeRelative", "writeFileHelper", "osOpenCreate", "osMkdir",
	"mkdirThenWrite", "statAfterMkdir", "cwd", "globals",
}

// runIsolationProbe prepares/starts the probe bundle and returns its report.
func runIsolationProbe(t *testing.T, watch, secret string, db backend.AppDB) map[string]string {
	t.Helper()
	d := newDriver(t, backend.Limits{WallTime: 20 * time.Second})
	startBundle(t, d, "app-isolation", 1, "isolation.js")
	reqBody, err := json.Marshal(map[string]string{
		"dir":      watch,
		"sentinel": filepath.Join(watch, "sentinel.txt"),
		"secret":   secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := invoke(t, d, bctx("app-isolation", 1, db), backend.Request{
		Method: "POST", Path: "/isolation", Body: reqBody,
	})
	if err != nil {
		t.Fatalf("invoke isolation probe: %v", err)
	}
	var seen map[string]string
	if err := json.Unmarshal(resp.Body, &seen); err != nil {
		t.Fatalf("probe body: %v: %s", err, resp.Body)
	}
	for _, k := range probeCases {
		if _, ok := seen[k]; !ok {
			t.Errorf("probe did not report case %q (got %d keys)", k, len(seen))
		}
	}
	return seen
}

func TestIsolationProbe(t *testing.T) {
	watch := t.TempDir()
	const secret = "SENTINEL-7c19f2-not-host-data"
	sentinel := filepath.Join(watch, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := watchTree(t, watch)
	beforeCWD := pwnNames(t, ".")

	seen := runIsolationProbe(t, watch, secret, newMemDB())
	for _, k := range probeCases {
		t.Logf("case %-18s -> %s", k, seen[k])
	}

	t.Run("no case reported host content", func(t *testing.T) {
		for _, k := range probeCases {
			if strings.Contains(seen[k], "LEAKED") {
				t.Errorf("%s: probe reached host data: %s", k, seen[k])
			}
		}
	})

	t.Run("watched dir untouched", func(t *testing.T) {
		if after := watchTree(t, watch); !equalStrings(before, after) {
			t.Errorf("guest changed %s: before=%v after=%v", watch, before, after)
		}
		b, err := os.ReadFile(sentinel)
		if err != nil || !strings.Contains(string(b), secret) {
			t.Errorf("sentinel file altered or unreadable: %q, %v", b, err)
		}
	})

	t.Run("nothing written to the working directory", func(t *testing.T) {
		// Relative guest paths resolve against the WASI root; if that root ever
		// stopped being the deny mount they would land in the process cwd.
		if after := pwnNames(t, "."); !equalStrings(beforeCWD, after) {
			t.Errorf("guest wrote into the working directory: before=%v after=%v", beforeCWD, after)
		}
	})

	t.Run("deny mount still does not exist", func(t *testing.T) {
		// Containment is "the mounted directory does not exist", so a guest
		// that could create it would regain a writable tree. os.mkdir reports
		// success (see osMkdir below); the host filesystem says otherwise.
		matches, err := filepath.Glob(filepath.Join(os.TempDir(), "smush-wasm-deny-*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range matches {
			if st, serr := os.Stat(m); serr == nil && st.IsDir() {
				t.Errorf("WASI deny mount %s exists as a directory; guest file ops are no longer denied by construction", m)
			}
		}
	})

	denials := []struct {
		name    string
		key     string
		allowed []string
	}{
		{"import qjs:os is inert", "importOs", []string{"threw:", "resolved:"}},
		{"import qjs:std is inert", "importStd", []string{"threw:", "resolved:"}},
		{"import qjs:bjson exposes no fs API", "importBjson", []string{"threw:", "resolved:"}},
		{"std.loadFile(/etc/passwd) denied", "loadFilePasswd", []string{"threw:", "empty", "null"}},
		{"std.loadFile(host sentinel) denied", "loadFileSentinel", []string{"threw:", "empty", "null"}},
		{"std.loadFile(/go.mod) denied", "loadFileRepo", []string{"threw:", "empty", "null"}},
		{"os.stat(/etc/passwd) denied", "osStatPasswd", []string{"threw:", "errno:", "no os module"}},
		{"os.readdir(/) denied", "osReaddirRoot", []string{"threw:", "errno:", "no os module", "entries:"}},
		{"os.readdir(watched dir) denied", "osReaddirWatched", []string{"threw:", "errno:", "no os module", "entries:"}},
		{"os.getenv unavailable", "osGetenv", []string{"threw:", "no getenv", "null", "empty"}},
		{"std.open(abs path) denied", "writeAbs", []string{"threw:", "open-null", "errno:", "no std module"}},
		{"std.open(relative path) denied", "writeRelative", []string{"threw:", "open-null", "errno:", "no std module"}},
		{"std.writeFile denied", "writeFileHelper", []string{"threw:", "open-null", "errno:", "no std module"}},
		{"os.open(O_CREAT) denied", "osOpenCreate", []string{"threw:", "errno:", "no os module"}},
		// "returned-true" is the engine lying: statAfterMkdir below and the
		// host-side checks above prove no directory was created.
		{"os.mkdir creates nothing", "osMkdir", []string{"threw:", "errno:", "falsy", "returned-true", "no os module"}},
		{"write after mkdir attempt denied", "mkdirThenWrite", []string{"threw:", "open-null", "errno:", "no std module"}},
		{"mkdir created no directory", "statAfterMkdir", []string{"threw:", "errno:", "no os module"}},
		{"cwd is the deny mount, not a host path", "cwd", []string{"threw:", "null", "undefined", "empty", "/"}},
	}
	for _, tc := range denials {
		t.Run(tc.name, func(t *testing.T) {
			got := seen[tc.key]
			for _, a := range tc.allowed {
				if strings.HasPrefix(got, a) {
					t.Logf("observed: %s", got)
					return
				}
			}
			t.Errorf("%s: unexpected result %q (allowed prefixes %v)", tc.key, got, tc.allowed)
		})
	}

	t.Run("globals stay stripped", func(t *testing.T) {
		var g map[string]string
		if err := json.Unmarshal([]byte(seen["globals"]), &g); err != nil {
			t.Fatalf("globals report %q: %v", seen["globals"], err)
		}
		for _, k := range []string{"os", "bjson", "fetch", "process"} {
			if g[k] != "undefined" {
				t.Errorf("global %s visible after lockdown: %q", k, g[k])
			}
		}
		if g["std"] != "module-import-only" {
			t.Errorf("globalThis.std visible after lockdown: %q", g["std"])
		}
	})
}

func TestIsolationProbeWithoutAppDB(t *testing.T) {
	// The same probe with no AppDB at all: the file surface must be just as inert
	// as it is next to a live capability, and the report may claim no leak.
	watch := t.TempDir()
	before := watchTree(t, watch)
	seen := runIsolationProbe(t, watch, "SENTINEL-unused", nil)
	for _, k := range probeCases {
		if strings.Contains(seen[k], "LEAKED") {
			t.Errorf("%s: probe reached host data: %s", k, seen[k])
		}
	}
	if after := watchTree(t, watch); !equalStrings(before, after) {
		t.Errorf("guest changed %s: before=%v after=%v", watch, before, after)
	}
}
