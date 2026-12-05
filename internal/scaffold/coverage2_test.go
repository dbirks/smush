package scaffold

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dbirks/smush/internal/httpx"
)

// cov2Code extracts the Problem code from err ("" when err is not a *httpx.Problem).
func cov2Code(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

// cov2WriteTree materialises a flat rel->content map under root.
func cov2WriteTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// cov2FSErrorFS fails ReadDir on ".", used to cover ListFrom's read failure.
type cov2FSErrorFS struct{}

func (cov2FSErrorFS) Open(string) (fs.File, error) { return nil, errors.New("cov2 read fail") }

// TestDriftStringRoundTrip pins the deterministic summary rendering (missing;
// extra; changed) and the empty case. scripts/sync-templates.sh --check output
// relies on this format, so it must stay stable and ordered.
func TestDriftStringRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		d    Drift
		want string
	}{
		{"empty", Drift{}, ""},
		{"missing only", Drift{Missing: []string{"a", "b"}}, "missing: a b"},
		{"extra only", Drift{Extra: []string{"c"}}, "extra: c"},
		{"changed only", Drift{Changed: []string{"d"}}, "changed: d"},
		{"all three", Drift{Missing: []string{"a"}, Extra: []string{"b"}, Changed: []string{"c"}},
			"missing: a; extra: b; changed: c"},
	}
	for _, tc := range cases {
		d := tc.d
		if got := d.String(); got != tc.want {
			t.Errorf("%s: String() = %q, want %q", tc.name, got, tc.want)
		}
		if empty := (&d).Empty(); empty != (tc.want == "") {
			t.Errorf("%s: Empty() = %v, want %v", tc.name, empty, tc.want == "")
		}
	}
}

// collectTree and CompareTrees must fail closed on a broken root instead of
// silently reporting "no drift": a file root, a symlinked root, and an
// un-listable path all map to an INTERNAL problem (EX-01 sync integrity).
func TestCollectTreeRootFailures(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("file root is not a directory", func(t *testing.T) {
		_, err := CompareTrees(file, t.TempDir())
		if cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("CompareTrees(file root) = %v, want INTERNAL", err)
		}
		if !strings.Contains(err.Error(), "is not a real directory") {
			t.Errorf("error = %v, want the not-a-real-directory diagnosis", err)
		}
	})

	t.Run("lstat error on the root path", func(t *testing.T) {
		// A component of the root is a regular file: Lstat returns ENOTDIR,
		// which is neither "not exist" nor a real directory.
		_, err := CompareTrees(filepath.Join(file, "child"), t.TempDir())
		if cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("CompareTrees(root under a file) = %v, want INTERNAL", err)
		}
		if !strings.Contains(err.Error(), "stat") {
			t.Errorf("error = %v, want the stat-stage diagnosis", err)
		}
	})

	t.Run("symlinked root is refused", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, "link")
		if err := os.Symlink(filepath.Join(dir, "target"), link); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		if _, err := CompareTrees(link, t.TempDir()); cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("CompareTrees(symlink root) = %v, want INTERNAL", err)
		}
	})
}

// The walk callback must propagate both a per-file read failure and a
// subdirectory it cannot list, so CompareTrees never reports a partial tree as
// clean drift (the whole point of the --check gate).
func TestCollectTreeWalkFailures(t *testing.T) {
	t.Run("unreadable file", func(t *testing.T) {
		src := t.TempDir()
		cov2WriteTree(t, src, map[string]string{"sub/nope.txt": "secret"})
		secret := filepath.Join(src, "sub", "nope.txt")
		if err := os.Chmod(secret, 0o000); err != nil {
			t.Skipf("chmod 000 unsupported (running as root?): %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(secret, 0o644) })

		_, err := CompareTrees(src, t.TempDir())
		if cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("CompareTrees over an unreadable file = %v, want INTERNAL", err)
		}
		if !strings.Contains(err.Error(), "walk") {
			t.Errorf("error = %v, want the walk-stage diagnosis", err)
		}
	})

	t.Run("unlistable subdirectory", func(t *testing.T) {
		src := t.TempDir()
		sub := filepath.Join(src, "locked")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "inside.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sub, 0o000); err != nil {
			t.Skipf("chmod 000 unsupported: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(sub, 0o755) })

		_, err := CompareTrees(src, t.TempDir())
		if cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("CompareTrees over an unlistable dir = %v, want INTERNAL", err)
		}
	})
}

// Symlinked files and root-ignored top-level files are excluded from the tree,
// exactly as scripts/sync-templates.sh does, so they never appear as drift.
func TestCollectTreeSkipsSymlinksAndRootIgnored(t *testing.T) {
	src := t.TempDir()
	cov2WriteTree(t, src, map[string]string{
		"smush.toml":               "id = \"a.b\"\n",
		"README.md":                "docs",
		"real.txt":                 "keep",
		"sub/node_modules/junk.js": "junk",
		".smush-dev/state":         "state",
	})
	target := filepath.Join(src, "real.txt")
	link := filepath.Join(src, "slink.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	dst := t.TempDir()
	cov2WriteTree(t, dst, map[string]string{
		"smush.toml": "id = \"a.b\"\n",
		"real.txt":   "keep",
	})

	// README.md is passed as a top-level ignore; the symlink is skipped by type.
	d, err := CompareTrees(src, dst, "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Empty() {
		t.Fatalf("ignored/symlinked entries leaked into drift: %s", d)
	}
}

// entryDirs returns nil (no error) for a missing root so CompareEntryTrees can
// compare it as an empty side, but fails closed on a root it cannot read.
func TestEntryDirsFailures(t *testing.T) {
	t.Run("missing root is empty", func(t *testing.T) {
		names, err := entryDirs(filepath.Join(t.TempDir(), "nope"), "smush.toml")
		if err != nil {
			t.Fatalf("entryDirs(missing) = %v, want nil error", err)
		}
		if len(names) != 0 {
			t.Errorf("entryDirs(missing) = %v, want empty", names)
		}
	})

	t.Run("unreadable root is internal", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file.txt")
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := entryDirs(file, "smush.toml")
		if cov2Code(err) != httpx.CodeInternal {
			t.Fatalf("entryDirs(file) = %v, want INTERNAL", err)
		}
	})
}

// CompareEntryTrees propagates an entry-listing failure from either side before
// it descends into per-entry comparisons.
func TestCompareEntryTreesListFailures(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CompareEntryTrees(file, t.TempDir(), "smush.toml"); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("CompareEntryTrees(src unreadable) = %v, want INTERNAL", err)
	}
	goodSrc := t.TempDir()
	cov2WriteTree(t, goodSrc, map[string]string{"hello/smush.toml": "id=a.b"})
	if _, err := CompareEntryTrees(goodSrc, file, "smush.toml"); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("CompareEntryTrees(dst unreadable) = %v, want INTERNAL", err)
	}
}

// An entry present only on one side is reported as <entry>/<require>, and
// sub-file drift inside a shared entry is prefixed with the entry name so the
// operator knows which template and which file to look at.
func TestCompareEntryTreesReportsBothSides(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	cov2WriteTree(t, src, map[string]string{
		"gone/smush.toml":   "id = \"g.g\"\n",
		"shared/smush.toml": "id = \"s.s\"\n",
		"shared/only-src":   "src",
		"shared/both":       "src-body",
	})
	cov2WriteTree(t, dst, map[string]string{
		"added/smush.toml":  "id = \"a.a\"\n",
		"shared/smush.toml": "id = \"s.s\"\n",
		"shared/only-dst":   "dst",
		"shared/both":       "changed-body",
	})

	d, err := CompareEntryTrees(src, dst, "smush.toml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"gone/smush.toml",  // src-only entry -> missing
		"added/smush.toml", // dst-only entry -> extra
		"shared/only-src",  // src-only file -> missing
		"shared/only-dst",  // dst-only file -> extra
		"shared/both",      // same path, different bytes -> changed
	} {
		if !cov2HasDrift(d, want) {
			t.Errorf("%s not reported in %s", want, d)
		}
	}
	// changed is classified as changed, not missing/extra.
	if !contains(d.Changed, "shared/both") {
		t.Errorf("shared/both not in Changed: %s", d)
	}
	if contains(d.Missing, "shared/both") || contains(d.Extra, "shared/both") {
		t.Errorf("shared/both misclassified: %s", d)
	}
}

func cov2HasDrift(d *Drift, want string) bool {
	for _, s := range append(append(d.Missing, d.Extra...), d.Changed...) {
		if s == want {
			return true
		}
	}
	return false
}

// RepoRoot walks up to the module root and reports an INTERNAL problem when no
// go.mod exists above the start directory (so tools fail loudly, not silently).
func TestRepoRootNoGoMod(t *testing.T) {
	// /tmp never carries a go.mod in the smush test environment.
	if _, err := RepoRoot(t.TempDir()); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("RepoRoot(/tmp) = %v, want INTERNAL (go.mod not found)", err)
	}
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Errorf("RepoRoot(.) = %q, which has no go.mod: %v", root, err)
	}
}

// ListFrom rejects a nil source and a source whose top-level listing fails,
// instead of returning an empty catalogue that would hide a broken embed.
func TestListFromSourceFailures(t *testing.T) {
	if _, err := ListFrom(nil); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("ListFrom(nil) = %v, want INTERNAL", err)
	}
	if _, err := ListFrom(cov2FSErrorFS{}); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("ListFrom(broken FS) = %v, want INTERNAL", err)
	}
}

// A directory with only skipped content is not a template, and a template with
// no README gets no (empty) description rather than a half-parsed one.
func TestListFromEmptyAndReadmeless(t *testing.T) {
	src := fstest.MapFS{
		"empty/node_modules/x.js": {Data: []byte("x")},
		"bare/smush.toml":         {Data: []byte("id = \"b.b\"\n")},
	}
	list, err := ListFrom(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "bare" {
		t.Fatalf("list = %+v, want only the bare template (empty dir skipped)", list)
	}
	if list[0].Description != "" {
		t.Errorf("description = %q, want empty for a README-less template", list[0].Description)
	}
	if list[0].Files != 1 {
		t.Errorf("files = %d, want 1 (node_modules skipped)", list[0].Files)
	}
}

// describe collapses to the longest of first-prose-or-heading and truncates to
// 120 bytes so a catalogue line stays bounded, preferring a longer heading when
// the first prose line is short.
func TestDescribeTruncationAndHeading(t *testing.T) {
	long := strings.Repeat("z", 200)
	src := fstest.MapFS{
		"prose/README.md":  {Data: []byte("# Title\n\n" + long + "\n\nsecond line\n")},
		"head/README.md":   {Data: []byte("# This heading is longer than the prose\nshort\n")},
		"prose/smush.toml": {Data: []byte("id = \"p.p\"\n")},
		"head/smush.toml":  {Data: []byte("id = \"h.h\"\n")},
	}
	list, err := ListFrom(src)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Template{}
	for _, t := range list {
		byName[t.Name] = t
	}
	if d := byName["prose"].Description; len(d) != 120 || !strings.HasSuffix(d, "...") {
		t.Errorf("prose description = %q (len %d), want 120 bytes ending in ...", d, len(d))
	}
	if d := byName["head"].Description; d != "This heading is longer than the prose" {
		t.Errorf("head description = %q, want the longer heading", d)
	}
}

// tomlQuote escapes every byte that could terminate or corrupt a TOML string,
// including the control characters the app name check would not have caught.
func TestTomlQuoteEscapesAllSpecials(t *testing.T) {
	got := tomlQuote("a\"b\\c\nd\te\x01f")
	want := "\"a\\\"b\\\\c\\nd\\te'\\x01'f\""
	if got != want {
		t.Fatalf("tomlQuote = %s, want %s", got, want)
	}
	// A plain value round-trips with only the surrounding quotes added.
	if q := tomlQuote("Hello"); q != `"Hello"` {
		t.Errorf("tomlQuote(Hello) = %q", q)
	}
}

// RewriteToml validates the id and rejects bodies with trailing data or a
// malformed top-level token before touching the file, so a corrupt template
// never yields a silently half-rewritten manifest.
func TestRewriteTomlAndDecodeFailures(t *testing.T) {
	if _, err := RewriteToml([]byte("id = \"a.b\"\nname = \"n\"\n"), "Bad", "N"); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("RewriteToml(bad id) = %v, want INVALID_ARGUMENT", err)
	}
	// decodeJSON: a bare closing delimiter is a top-level token that is not a
	// supported scalar.
	if _, err := decodeJSON([]byte("]")); err == nil || cov2Code(err) != httpx.CodeInvalidArgument {
		t.Errorf("decodeJSON(]) = %v, want INVALID_ARGUMENT", err)
	}
	// decodeJSON: trailing data after a complete value is rejected.
	if _, err := decodeJSON([]byte(`{"a":1} {}`)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Errorf("decodeJSON trailing data = %v, want a trailing-data rejection", err)
	}
	// decodeJSON: truncated object members are rejected rather than tolerated.
	for _, bad := range []string{`{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `[1,`, `[`} {
		if _, err := decodeJSON([]byte(bad)); err == nil {
			t.Errorf("decodeJSON(%q) accepted malformed input", bad)
		} else if cov2Code(err) != httpx.CodeInvalidArgument {
			t.Errorf("decodeJSON(%q) = %v, want INVALID_ARGUMENT", bad, err)
		}
	}
}
