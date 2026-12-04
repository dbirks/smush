package scaffold

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for scripts/sync-templates.sh itself, run against a synthetic repo tree
// in a temp dir. TestScriptsCheckPasses covers the real repo; these cover the
// failure modes that flaked there: a source listing taken while the tree is
// being rewritten, churn inside node_modules, an unreadable directory, a
// listing larger than the pipe buffer, and names that are not plain words.

type syncFixture struct {
	root   string
	script string
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not available: %v", err)
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "sync-templates.sh"))
	if err != nil {
		t.Fatalf("read script under test: %v", err)
	}
	f := &syncFixture{root: t.TempDir()}
	f.script = f.path("scripts/sync-templates.sh")
	f.write(t, "scripts/sync-templates.sh", string(src), 0o755)
	// One source template and one skill, with build noise in the source tree.
	f.write(t, "examples/one/smush.toml", "id = \"local.one\"\n", 0o644)
	f.write(t, "examples/one/AGENTS.md", "# agent notes\n", 0o644)
	f.write(t, "examples/one/src/main.ts", "export const n = 1;\n", 0o644)
	f.write(t, "examples/one/two words.md", "spaces\n", 0o644)
	f.write(t, "examples/one/weird [a]*b.md", "glob metacharacters\n", 0o644)
	f.write(t, "examples/one/node_modules/pkg/index.js", "junk\n", 0o644)
	f.write(t, "examples/one/node_modules/.vite/tmp/churn/me.js", "junk\n", 0o644)
	f.write(t, "examples/one/dist/bundle.js", "junk\n", 0o644)
	f.write(t, "examples/one/.smush-dev/state", "junk\n", 0o644)
	f.write(t, "examples/README.md", "top level readme is allowed\n", 0o644)
	// A file directly under the destination root is kept, never copied from
	// examples/README.md: examples/README.md introduces the examples, the
	// generated tree ships its own.
	f.write(t, "internal/scaffold/templates/README.md", "# starter templates\n", 0o644)
	f.write(t, "skills/alpha/SKILL.md", "# alpha\n", 0o644)
	f.write(t, "skills/alpha/notes.md", "notes\n", 0o644)
	if out, code := f.run(t); code != 0 {
		t.Fatalf("fixture sync pass failed: exit %d:\n%s", code, out)
	}
	for _, rel := range []string{
		"internal/scaffold/templates/one/smush.toml",
		"internal/scaffold/templates/one/AGENTS.md",
		"internal/scaffold/templates/one/src/main.ts",
		"internal/scaffold/templates/one/two words.md",
		"internal/scaffold/templates/one/weird [a]*b.md",
		"internal/skills/embedded/alpha/SKILL.md",
	} {
		if _, err := os.Stat(f.path(rel)); err != nil {
			t.Fatalf("sync pass did not copy %s: %v", rel, err)
		}
	}
	return f
}

func (f *syncFixture) path(rel string) string {
	return filepath.Join(f.root, filepath.FromSlash(rel))
}

func (f *syncFixture) write(t *testing.T, rel, content string, mode os.FileMode) {
	t.Helper()
	p := f.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *syncFixture) remove(t *testing.T, rel string) {
	t.Helper()
	if err := os.Remove(f.path(rel)); err != nil {
		t.Fatalf("remove %s: %v", rel, err)
	}
}

// run executes the script and returns its combined output plus exit code.
func (f *syncFixture) run(t *testing.T, args ...string) (string, int) {
	cmd := exec.Command("bash", append([]string{f.script}, args...)...)
	cmd.Dir = f.root
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run sync-templates.sh %v: %v\n%s", args, err, buf.String())
		}
		code = ee.ExitCode()
	}
	return buf.String(), code
}

// runStreaming executes the script and calls onLine for every output line as it
// appears, so a test can act on the script's own progress messages. It returns
// the full output and the exit code.
func (f *syncFixture) runStreaming(t *testing.T, onLine func(string)) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", f.script, "--check")
	cmd.Dir = f.root
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		t.Fatalf("start script: %v", err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		all.WriteString(line)
		all.WriteByte('\n')
		if onLine != nil {
			onLine(line)
		}
	}
	scanErr := sc.Err()
	code := 0
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("wait for script: %v\n%s", err, all.String())
		}
		code = ee.ExitCode()
	}
	pr.Close()
	if scanErr != nil {
		t.Fatalf("read script output: %v", scanErr)
	}
	return all.String(), code
}

func TestSyncTemplatesScriptCleanTree(t *testing.T) {
	f := newSyncFixture(t)
	out, code := f.run(t, "--check")
	if code != 0 || !strings.Contains(out, "in sync") {
		t.Fatalf("clean tree: exit %d:\n%s", code, out)
	}
	// Noise components are never listed, so they cannot become generated files.
	for _, rel := range []string{
		"internal/scaffold/templates/one/node_modules",
		"internal/scaffold/templates/one/dist",
		"internal/scaffold/templates/one/.smush-dev",
	} {
		if _, err := os.Stat(f.path(rel)); !os.IsNotExist(err) {
			t.Errorf("%s must not be copied into the generated tree", rel)
		}
	}
}

// Real drift must be reported once, after the confirming pass, and repaired by a
// sync run.
func TestSyncTemplatesScriptRealDriftPersists(t *testing.T) {
	cases := []struct {
		name        string
		mutate      func(t *testing.T, f *syncFixture)
		want        string
		syncRepairs bool
	}{
		{
			name: "differs",
			mutate: func(t *testing.T, f *syncFixture) {
				f.write(t, "internal/scaffold/templates/one/AGENTS.md", "# edited in the copy\n", 0o644)
			},
			want:        "drift: templates/one/AGENTS.md (differs)",
			syncRepairs: true,
		},
		{
			name: "missing",
			mutate: func(t *testing.T, f *syncFixture) {
				f.remove(t, "internal/scaffold/templates/one/AGENTS.md")
			},
			want:        "drift: templates/one/AGENTS.md (missing)",
			syncRepairs: true,
		},
		{
			name: "extra file",
			mutate: func(t *testing.T, f *syncFixture) {
				f.write(t, "internal/scaffold/templates/one/stale.md", "stale generated file\n", 0o644)
			},
			want:        "drift: templates/one/stale.md (extra generated file)",
			syncRepairs: true,
		},
		{
			name: "extra entry",
			mutate: func(t *testing.T, f *syncFixture) {
				f.write(t, "internal/scaffold/templates/gone/smush.toml", "id = \"local.gone\"\n", 0o644)
			},
			want:        "drift: templates/gone (generated entry with no source)",
			syncRepairs: true,
		},
		{
			name: "stray file at destination root",
			mutate: func(t *testing.T, f *syncFixture) {
				f.write(t, "internal/scaffold/templates/NOTES.md", "not allowed here\n", 0o644)
			},
			want:        "drift: templates/NOTES.md (generated file with no source)",
			syncRepairs: false,
		},
	}
	t.Setenv("SMUSH_SYNC_CHECK_RETRY_DELAY", "0") // drift here is real, the confirming pass need not wait
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSyncFixture(t)
			tc.mutate(t, f)
			out, code := f.run(t, "--check")
			if code != 1 {
				t.Fatalf("want exit 1 for real drift, got %d:\n%s", code, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("want %q in output:\n%s", tc.want, out)
			}
			if !strings.Contains(out, "re-checking") {
				t.Fatalf("drift must be confirmed by a second pass:\n%s", out)
			}
			if n := strings.Count(out, tc.want); n < 2 {
				t.Fatalf("drift must be reported by both passes, saw %d:\n%s", n, out)
			}
			out, code = f.run(t)
			if tc.syncRepairs {
				if code != 0 {
					t.Fatalf("sync should repair this drift: exit %d:\n%s", code, out)
				}
				if out, code = f.run(t, "--check"); code != 0 {
					t.Fatalf("after sync: exit %d:\n%s", code, out)
				}
			} else if code != 1 {
				t.Fatalf("sync must fail loudly on drift it will not delete: exit %d:\n%s", code, out)
			}
		})
	}
}

// TestSyncTemplatesScriptTransientSrcMissing is the regression for the observed
// flake: a tracked source file that is briefly absent (a concurrent
// `git reset --hard` / `git clean -fdx` repopulating the same worktree while
// tests run) must
// not be reported as an "extra generated file". The restore is synchronised on
// the script's own retry notice, so the first pass is guaranteed to miss the
// file and the confirming pass is guaranteed to see it back.
func TestSyncTemplatesScriptTransientSrcMissing(t *testing.T) {
	f := newSyncFixture(t)
	t.Setenv("SMUSH_SYNC_CHECK_ATTEMPTS", "2")
	t.Setenv("SMUSH_SYNC_CHECK_RETRY_DELAY", "1")
	f.remove(t, "examples/one/AGENTS.md")
	restored := false
	out, code := f.runStreaming(t, func(line string) {
		if !restored && strings.Contains(line, "re-checking") {
			f.write(t, "examples/one/AGENTS.md", "# agent notes\n", 0o644)
			restored = true
		}
	})
	if !restored {
		t.Fatalf("the script never reached its confirming pass:\n%s", out)
	}
	if !strings.Contains(out, "drift: templates/one/AGENTS.md (extra generated file)") {
		t.Fatalf("the first pass should have been fooled by the transient absence:\n%s", out)
	}
	if code != 0 {
		t.Fatalf("a transient absence must not fail the check: exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "in sync") {
		t.Fatalf("confirming pass must report the tree in sync:\n%s", out)
	}
}

// TestSyncTemplatesScriptNodeModulesChurn hammers node_modules (the tree that
// must never be listed) with concurrent create/remove traffic while checking.
// That is the window in which the un-pruned walk could truncate a listing.
func TestSyncTemplatesScriptNodeModulesChurn(t *testing.T) {
	f := newSyncFixture(t)
	stop := make(chan struct{})
	churned := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		// Every filesystem call below is synchronous, so once the goroutine has
		// returned nothing can write into the temp tree any more.
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			base := f.path(fmt.Sprintf("examples/one/node_modules/.pnpm/churn-%d", i))
			deep := filepath.Join(base, "dir"+strings.Repeat("x", 1+i%40), "nested")
			_ = os.MkdirAll(deep, 0o755)
			_ = os.WriteFile(filepath.Join(deep, "index.js"), []byte("junk"), 0o644)
			if i == 0 {
				// The first pass proves the writer is live in the tree the checks
				// are running against, instead of having died before the first check.
				close(churned)
			}
			_ = os.RemoveAll(base)
			_ = os.RemoveAll(f.path("examples/one/node_modules/.vite"))
			_ = os.MkdirAll(f.path("examples/one/node_modules/.vite/tmp"), 0o755)
			time.Sleep(time.Millisecond)
		}
	}()
	<-churned
	// The writer lives inside t.TempDir, so it must be finished before the cleanup
	// that removes that tree runs: a MkdirAll racing the cleanup recreates a parent
	// directory RemoveAll has already unlinked and the cleanup fails with
	// "directory not empty", which testing reports as a test failure even though the
	// checks themselves passed (the observed flake). t.Cleanup functions run LIFO and
	// t.TempDir registered its own when the fixture was created, so this one —
	// registered afterwards — runs first and drains the goroutine.
	t.Cleanup(func() {
		close(stop)
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("node_modules churn goroutine did not stop; its writes would race the TempDir cleanup")
		}
	})
	for i := 0; i < 20; i++ {
		out, code := f.run(t, "--check")
		if code != 0 {
			t.Fatalf("check %d under node_modules churn: exit %d:\n%s", i, code, out)
		}
	}
}

// TestSyncTemplatesScriptScanFailureIsNotDrift: a directory find cannot read is a
// scan failure (exit 2), never a drift verdict (exit 1) and never a pass. The
// old `find ... 2>/dev/null || true` turned precisely this into bogus drift.
func TestSyncTemplatesScriptScanFailureIsNotDrift(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, unreadable directories are readable")
	}
	f := newSyncFixture(t)
	dir := f.path("examples/one/locked")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hidden.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	out, code := f.run(t, "--check")
	if code != 2 {
		t.Fatalf("unreadable source directory: want exit 2, got %d:\n%s", code, out)
	}
	if strings.Contains(out, "drift:") || !strings.Contains(out, "failed") {
		t.Fatalf("a scan failure must be reported as a scan failure:\n%s", out)
	}
}

// TestSyncTemplatesScriptHugeListing guards the SIGPIPE class of false "extra":
// a listing larger than the 64 KiB pipe buffer, where `printf | grep -q` can be
// killed after grep had already matched. Names carry spaces and glob
// metacharacters, which the membership test must treat literally.
func TestSyncTemplatesScriptHugeListing(t *testing.T) {
	f := newSyncFixture(t)
	pad := strings.Repeat("p", 225)
	names := make([]string, 0, 280)
	for i := 0; i < 280; i++ {
		names = append(names, fmt.Sprintf("deep/dir %d/file [x]*%03d-%s.ts", i%20, i, pad))
	}
	for _, n := range names {
		f.write(t, "examples/one/"+n, "body\n", 0o644)
	}
	if out, code := f.run(t); code != 0 {
		t.Fatalf("sync: exit %d:\n%s", code, out)
	}
	// The source listing alone is far past the 64 KiB pipe buffer.
	if l := len(strings.Join(append([]string{""}, names...), "\n")); l < 66*1024 {
		t.Fatalf("fixture too small to exercise the pipe-buffer case: %d bytes", l)
	}
	if out, code := f.run(t, "--check"); code != 0 {
		t.Fatalf("huge listing: exit %d:\n%s", code, out)
	}
	// Real drift is still found in a huge tree.
	f.write(t, "internal/scaffold/templates/one/"+names[150], "tampered\n", 0o644)
	out, code := f.run(t, "--check")
	if code != 1 || !strings.Contains(out, "drift: templates/one/"+names[150]+" (differs)") {
		t.Fatalf("huge listing with real drift: exit %d:\n%s", code, out)
	}
}
