package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestScriptsCheckPasses runs the real sync script in --check mode, which is
// the same thing CI does. It compares examples/ against
// internal/scaffold/templates/ and skills/ against internal/skills/embedded/.
func TestScriptsCheckPasses(t *testing.T) {
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "sync-templates.sh")
	if _, err := os.Stat(script); err != nil {
		t.Skipf("sync script not present: %v", err)
	}
	cmd := exec.Command("bash", script, "--check")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scripts/sync-templates.sh --check failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "in sync") {
		t.Fatalf("unexpected output: %s", out)
	}
}

// TestTemplatesInSync byte-compares the generated copy against its source
// (EX-01): examples/<name> -> internal/scaffold/templates/<name>.
func TestTemplatesInSync(t *testing.T) {
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	d, err := CompareEntryTrees(filepath.Join(root, "examples"),
		filepath.Join(root, "internal", "scaffold", "templates"), "smush.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Empty() {
		t.Fatalf("internal/scaffold/templates is out of sync with examples/: %s\nrun scripts/sync-templates.sh", d)
	}
}

func TestCompareTreesDetectsDrift(t *testing.T) {
	src := filepath.Join(t.TempDir(), "examples")
	dst := filepath.Join(t.TempDir(), "templates")
	write := func(base, rel, content string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(src, "one/smush.toml", "id = \"a.b\"\n")
	write(src, "one/src/main.ts", "export const n = 1;\n")
	write(src, "one/node_modules/junk.js", "junk")
	write(dst, "one/smush.toml", "id = \"a.b\"\n")
	write(dst, "one/src/main.ts", "export const n = 2;\n") // changed
	write(dst, "one/extra.txt", "stale")                   // extra
	write(dst, "gone/smush.toml", "id = \"c.d\"\n")        // extra template dir
	write(src, "new/smush.toml", "id = \"e.f\"\n")         // missing template dir

	d, err := CompareTrees(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if d.Empty() {
		t.Fatal("drift not detected")
	}
	for _, want := range []string{"new/smush.toml", "one/src/main.ts", "one/extra.txt", "gone/smush.toml"} {
		found := false
		for _, s := range append(append(d.Missing, d.Extra...), d.Changed...) {
			if s == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s not reported in %s", want, d)
		}
	}
	for _, s := range append(append(d.Missing, d.Extra...), d.Changed...) {
		if strings.Contains(s, "node_modules") {
			t.Errorf("node_modules should be excluded from the comparison: %s", s)
		}
	}

	// Excluded noise never counts as drift in either direction.
	cleanDst := filepath.Join(t.TempDir(), "dst")
	write(cleanDst, "one/smush.toml", "id = \"a.b\"\n")
	write(cleanDst, "one/src/main.ts", "export const n = 1;\n")
	write(cleanDst, "one/node_modules/junk.js", "junk")
	write(cleanDst, "one/dist/bundle.js", "junk")
	write(cleanDst, "one/.smush-dev/state", "junk")
	cleanSrc := filepath.Join(t.TempDir(), "src")
	write(cleanSrc, "one/smush.toml", "id = \"a.b\"\n")
	write(cleanSrc, "one/src/main.ts", "export const n = 1;\n")
	d2, err := CompareTrees(cleanSrc, cleanDst)
	if err != nil {
		t.Fatal(err)
	}
	if !d2.Empty() {
		t.Errorf("node_modules/dist/.smush* noise must not be drift: %s", d2)
	}

	// A dst with content and no source directory at all is drift, not success.
	noSrc, err := CompareTrees(filepath.Join(t.TempDir(), "nope"), dst)
	if err != nil {
		t.Fatal(err)
	}
	if noSrc.Empty() || len(noSrc.Extra) == 0 {
		t.Errorf("a dst with no source must report drift: %s", noSrc)
	}
	d3, err := CompareTrees(filepath.Join(t.TempDir(), "nope-src"), filepath.Join(t.TempDir(), "nope-dst"))
	if err != nil {
		t.Fatal(err)
	}
	if !d3.Empty() {
		t.Errorf("two missing trees should compare equal: %s", d3)
	}
}

// TestCompareEntryTreesIgnoresNonTemplates guards the rule that only
// directories carrying smush.toml are starter templates: examples/ also holds
// demo services (examples/oci-demo) that must never be copied or listed.
func TestCompareEntryTreesIgnoresNonTemplates(t *testing.T) {
	src := filepath.Join(t.TempDir(), "examples")
	dst := filepath.Join(t.TempDir(), "templates")
	mk := func(base, rel string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("body of "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk(src, "hello/smush.toml")
	mk(src, "hello/README.md")
	mk(src, "oci-demo/main.go") // a backend demo, not a starter template
	mk(src, "README.md")
	mk(dst, "hello/smush.toml")
	mk(dst, "hello/README.md")
	mk(dst, "templates-ignore/README.md")

	d, err := CompareEntryTrees(src, dst, "smush.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Empty() {
		t.Fatalf("only smush.toml entries should be compared: %s", d)
	}

	// a stale generated template with no source smush.toml is drift
	if err := os.WriteFile(filepath.Join(src, "hello", "smush.toml"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err = CompareEntryTrees(src, dst, "smush.toml")
	if err != nil {
		t.Fatal(err)
	}
	if d.Empty() || !contains(d.Changed, "hello/smush.toml") {
		t.Fatalf("changed template file not reported: %s", d)
	}
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func TestValidateDirName(t *testing.T) {
	ok := []string{"app", "./app", "apps/my-idea", filepath.Join(t.TempDir(), "demo"), "a_b.1", "sub/dir/app"}
	for _, d := range ok {
		if err := ValidateDirName(d); err != nil {
			t.Errorf("%q rejected: %v", d, err)
		}
	}
	bad := []string{"", ".", "/", "..", "a/../b", "APP*x", "-app", "~me", "a\\b", "x y;z", strings.Repeat("a", 65)}
	for _, d := range bad {
		if err := ValidateDirName(d); err == nil {
			t.Errorf("%q accepted", d)
		}
	}
}

func TestValidateAppIDAndName(t *testing.T) {
	for _, id := range []string{"com.example.x", "local.tap-counter", "a.b"} {
		if err := ValidateAppID(id); err != nil {
			t.Errorf("%q rejected: %v", id, err)
		}
	}
	for _, id := range []string{"", "com", "com.", ".com", "Com.example", "com.Example.x", "com.example..x",
		"com.example/x", "com.example x", "com." + strings.Repeat("x", 130), "com.example.x/../y"} {
		if err := ValidateAppID(id); err == nil {
			t.Errorf("%q accepted", id)
		}
	}
	for _, n := range []string{"Counter", "Ideas inbox", "a"} {
		if err := ValidateName(n); err != nil {
			t.Errorf("name %q rejected: %v", n, err)
		}
	}
	for _, n := range []string{"", " lead", "trail ", strings.Repeat("x", 65), "a\nb", "a\tb", "a\x00"} {
		if err := ValidateName(n); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
}

func TestDefaultManifest(t *testing.T) {
	m := DefaultManifest("/tmp/x/My Idea.app", "counter")
	if m.AppID != "local.my-idea-app" || m.PkgName != "local-my-idea-app" {
		t.Errorf("manifest = %+v", m)
	}
	if m := DefaultManifest(".", "counter"); m.AppID == "" || m.Name == "" {
		t.Errorf("empty defaults: %+v", m)
	}
}
