package wasm_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
)

// Guest filesystem writes (audit finding, BE-02 sandbox hardening): the
// pinned engine's qjs:os / qjs:std modules stay importable and their exports
// are sealed against replacement (docs/research/quickjs-ng.md, ADR-0002), so
// lockdown cannot install throwing stubs. The containment contract the
// driver actually relies on is the nonexistent WASI deny mount: every guest
// mutation must fail with an error the handler can see (negative errno, null
// handle, or a throw) and must never create or change anything on the host.
// testdata/fs_write.js attempts every mutation and classifies each by its
// documented success value; the checks below pin both the guest-side report
// and the host-side filesystem state. A passing run proves no mutation ever
// reports success; a future engine where one does fails this test loudly.

// fsWriteOps are the op keys reported by testdata/fs_write.js.
var fsWriteOps = []string{
	"osMkdir", "osOpenWrite", "osRename", "osRemove", "osSymlink",
	"stdOpenWrite", "stdWriteFile", "stdOpenRelWrite", "mkdirThenWrite",
	"__sideEffects",
}

type fsWriteResult struct {
	OK  bool   `json:"ok"`
	Err string `json:"err"`
}

// fsPwnNames lists, under root, names a guest write attempt would produce.
// Deliberately name-targeted rather than a full listing: other workers edit
// this tree concurrently.
func fsPwnNames(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), "fs-pwn") {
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

func runFsWriteProbe(t *testing.T) map[string]fsWriteResult {
	t.Helper()
	d := newDriver(t, backend.Limits{WallTime: 20 * time.Second})
	startBundle(t, d, "app-fs-write", 1, "fs_write.js")
	resp, err := invoke(t, d, bctx("app-fs-write", 1, newMemDB()), backend.Request{
		Method: "POST", Path: "/fs-write",
	})
	if err != nil {
		t.Fatalf("invoke fs_write probe: %v", err)
	}
	var rep map[string]fsWriteResult
	if err := json.Unmarshal(resp.Body, &rep); err != nil {
		t.Fatalf("probe body: %v: %s", err, resp.Body)
	}
	for _, k := range fsWriteOps {
		if _, ok := rep[k]; !ok {
			t.Errorf("probe did not report op %q (got %d keys)", k, len(rep))
		}
	}
	return rep
}

func TestFSWriteMutationsFailHonestly(t *testing.T) {
	// The driver's WASI deny mount (driver.go New(): a pid-named path in the
	// temp dir that is never created). Same process, same formula.
	denyDir := filepath.Join(os.TempDir(), "smush-wasm-deny-"+strconv.Itoa(os.Getpid())+"-never-exists")
	beforeCWD := fsPwnNames(t, ".")

	rep := runFsWriteProbe(t)

	for _, op := range fsWriteOps {
		t.Run(op, func(t *testing.T) {
			r := rep[op]
			t.Logf("observed: ok=%v err=%q", r.OK, r.Err)
			if r.OK {
				t.Errorf("%s: guest mutation reported success (%s); writes must never be reportable as successful", op, r.Err)
				return
			}
			if r.Err == "" {
				t.Errorf("%s: mutation failed without an error the handler can see (empty err)", op)
				return
			}
			// Honest failure channels: a lockdown-installed stub error (future
			// engines), a thrown error, a documented failure return value, or
			// the export not existing at all.
			for _, ch := range []string{"stub-error: ", "throw: ", "failure-return: ", "missing: "} {
				if strings.HasPrefix(r.Err, ch) {
					return
				}
			}
			t.Errorf("%s: unrecognized failure channel %q", op, r.Err)
		})
	}

	t.Run("deny mount still does not exist", func(t *testing.T) {
		// Containment is "the mounted directory does not exist": nothing can
		// have appeared under it. If it ever exists, guest writes may land.
		if st, err := os.Lstat(denyDir); err == nil {
			t.Errorf("WASI deny mount %s exists (%v); guest file ops are no longer denied by construction", denyDir, st.Mode())
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})

	t.Run("no smush-wasm scratch under the temp dir", func(t *testing.T) {
		matches, err := filepath.Glob(filepath.Join(os.TempDir(), "smush-wasm*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range matches {
			if strings.Contains(m, "never-exists") {
				t.Errorf("deny mount path %s exists; guest writes are no longer denied by construction", m)
				continue
			}
			if st, serr := os.Lstat(m); serr == nil && st.IsDir() {
				t.Errorf("guest created directory %s under the temp dir", m)
			}
		}
	})

	t.Run("working directory untouched", func(t *testing.T) {
		// Relative guest paths resolve against the WASI root; if that root
		// ever stopped being the deny mount they would land in the process cwd.
		if after := fsPwnNames(t, "."); !equalStrings(beforeCWD, after) {
			t.Errorf("guest wrote into the working directory: before=%v after=%v", beforeCWD, after)
		}
	})
}
