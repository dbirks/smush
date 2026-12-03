package snapshots

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// writeTree lays out a project directory for archive tests.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func projectFiles() map[string]string {
	return map[string]string{
		"smush.toml":           "name = \"com.example.idea-inbox\"\n",
		"src/main.js":          "export default function app() {\n  return 1\n}\n",
		"src/util/ids.js":      "export const id = 7\n",
		"README.md":            "# idea inbox\n",
		"node_modules/left.js": "module.exports = 1\n",
		".git/config":          "[core]\n",
		"dist/bundle.js":       "console.log(1)\n",
		".smush-cache/blob":    "junk\n",
	}
}

func TestSourceArchiveIsDeterministicAndExcludesBuildState(t *testing.T) {
	dir := writeTree(t, projectFiles())
	// A file over the 1 MiB limit and a symlink out of the tree are both skipped.
	big := filepath.Join(dir, "assets", "big.bin")
	if err := os.MkdirAll(filepath.Dir(big), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), MaxArchiveFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "smush.toml"), filepath.Join(dir, "link.toml")); err != nil {
		t.Fatal(err)
	}

	first, err := SourceArchive(dir)
	if err != nil {
		t.Fatalf("SourceArchive: %v", err)
	}
	second, err := SourceArchive(dir)
	if err != nil {
		t.Fatalf("SourceArchive (again): %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("the same directory archived twice produced different bytes")
	}
	if !bytes.Contains(first, []byte("smush.toml")) {
		t.Fatal("archive lost the project manifest")
	}

	names, err := ArchiveNames(first)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"README.md", "smush.toml", "src/main.js", "src/util/ids.js"}
	if !slices.Equal(names, want) {
		t.Fatalf("archived files = %v, want %v", names, want)
	}

	// Metadata is fixed: relative names, mode 0644, mtime 0, no owner names.
	tr := tar.NewReader(bytes.NewReader(first))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(hdr.Name, "/") || strings.Contains(hdr.Name, "..") {
			t.Fatalf("entry name is not a safe relative path: %q", hdr.Name)
		}
		if !hdr.ModTime.Equal(time.Unix(0, 0).UTC()) {
			t.Fatalf("entry %s carries mtime %v", hdr.Name, hdr.ModTime)
		}
		if hdr.Uname != "" || hdr.Gname != "" || hdr.Uid != 0 || hdr.Gid != 0 {
			t.Fatalf("entry %s carries owner info %q/%q", hdr.Name, hdr.Uname, hdr.Gname)
		}
		if hdr.Typeflag == tar.TypeReg && hdr.Mode != 0o644 {
			t.Fatalf("entry %s mode = %o, want 644", hdr.Name, hdr.Mode)
		}
	}
}

func TestSourceArchiveRejectsNonDirectories(t *testing.T) {
	dir := writeTree(t, map[string]string{"smush.toml": "x\n"})
	if _, err := SourceArchive(filepath.Join(dir, "smush.toml")); err == nil {
		t.Fatal("SourceArchive accepted a file")
	}
	if _, err := SourceArchive(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("SourceArchive accepted a missing path")
	}
}

// archiveDir archives an in-memory tree through SourceArchive so tests get deterministic bytes.
func archiveDir(t *testing.T, files map[string]string) []byte {
	t.Helper()
	b, err := SourceArchive(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDiffGenerationsReportsAddedRemovedModified(t *testing.T) {
	a := archiveDir(t, map[string]string{
		"smush.toml":      "name = \"a\"\n",
		"src/main.js":     "line 1\nline 2\nline 3\n",
		"src/gone.js":     "bye\n",
		"assets/logo.png": "\x89PNG\x00\x01binary\n",
	})
	b := archiveDir(t, map[string]string{
		"smush.toml":      "name = \"a\"\n",
		"src/main.js":     "line 1\nline two\nline 3\nextra\n",
		"src/new.js":      "hello\n",
		"assets/logo.png": "\x89PNG\x00\x02binary\n",
	})

	diffs, err := DiffGenerations(context.Background(), a, b)
	if err != nil {
		t.Fatalf("DiffGenerations: %v", err)
	}
	byPath := map[string]FileDiff{}
	for _, d := range diffs {
		byPath[d.Path] = d
	}
	if len(diffs) != 4 || len(byPath) != 4 {
		t.Fatalf("diffs = %+v", diffs)
	}
	if got := diffs[0].Path; got != "assets/logo.png" {
		t.Fatalf("diffs are not sorted by path: %v", diffs[0].Path)
	}

	if d := byPath["src/new.js"]; d.Status != StatusAdded || !strings.Contains(d.Unified, "+hello") {
		t.Fatalf("added file diff = %+v", d)
	}
	if d := byPath["src/gone.js"]; d.Status != StatusRemoved || !strings.Contains(d.Unified, "-bye") {
		t.Fatalf("removed file diff = %+v", d)
	}
	mod := byPath["src/main.js"]
	if mod.Status != StatusModified {
		t.Fatalf("modified status = %q", mod.Status)
	}
	for _, want := range []string{"--- a/src/main.js", "+++ b/src/main.js", "@@ ", "-line 2", "+line two", "+extra", " line 3"} {
		if !strings.Contains(mod.Unified, want) {
			t.Fatalf("unified diff %q lacks %q", mod.Unified, want)
		}
	}
	if d := byPath["assets/logo.png"]; d.Status != StatusModified || d.Unified != "" {
		t.Fatalf("binary file diff = %+v", d)
	}
}

func TestDiffGenerationsSkipsUnchangedAndOversizedText(t *testing.T) {
	body := strings.Repeat("same\n", 10)
	a := archiveDir(t, map[string]string{"keep.txt": body, "big.txt": "one\n"})
	b := archiveDir(t, map[string]string{"keep.txt": body, "big.txt": "two\n"})
	diffs, err := DiffGenerations(context.Background(), a, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || diffs[0].Path != "big.txt" {
		t.Fatalf("diffs = %+v", diffs)
	}
	if !strings.Contains(diffs[0].Unified, "-one") || !strings.Contains(diffs[0].Unified, "+two") {
		t.Fatalf("unified = %q", diffs[0].Unified)
	}

	// A text file over MaxDiffFileBytes is reported as changed without a text body.
	huge := strings.Repeat("x", MaxDiffFileBytes+1)
	a2 := archiveDir(t, map[string]string{"huge.txt": strings.Repeat("y", MaxDiffFileBytes+1)})
	b2 := archiveDir(t, map[string]string{"huge.txt": huge[:MaxDiffFileBytes] + "z\n"})
	diffs, err = DiffGenerations(context.Background(), a2, b2)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || diffs[0].Status != StatusModified || diffs[0].Unified != "" {
		t.Fatalf("oversized diff = %+v", diffs)
	}
}

func TestUnifiedDiffHunkHeadersAndNoNewlineMarker(t *testing.T) {
	a := []byte("one\ntwo\nthree\n")
	b := []byte("one\ntwo\nthree\nfour")
	text, err := unifiedDiff("a/f", "b/f", a, b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "@@ -1,3 +1,4 @@") {
		t.Fatalf("hunk header wrong:\n%s", text)
	}
	if !strings.Contains(text, "\\ No newline at end of file") {
		t.Fatalf("missing no-newline marker:\n%s", text)
	}
	// Pure insertion into an empty file reports -0,0.
	text, err = unifiedDiff("a/f", "b/f", nil, []byte("only\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "--- a/f\n+++ b/f\n@@ -0,0 +1,1 @@\n+only\n") {
		t.Fatalf("empty-side hunk:\n%s", text)
	}
	if same, err := unifiedDiff("a/f", "b/f", a, a); err != nil || same != "" {
		t.Fatalf("identical files diffed to %q / %v", same, err)
	}
}

func TestExtractWritesNewFilesAndRefusesTraversal(t *testing.T) {
	dir := writeTree(t, map[string]string{"src/main.js": "hello\n", "a.txt": "A\n"})
	b, err := SourceArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "main.js")
	if err := Extract(b, "src/main.js", out, false); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "hello\n" {
		t.Fatalf("extracted %q / %v", got, err)
	}

	// Overwriting needs force.
	err = Extract(b, "src/main.js", out, false)
	if err == nil {
		t.Fatal("Extract overwrote an existing file without force")
	}
	if p := asProblem(err); p.Code != httpx.CodeConflict {
		t.Fatalf("overwrite error = %v", err)
	}
	if err := Extract(b, "src/main.js", out, true); err != nil {
		t.Fatalf("Extract with force: %v", err)
	}

	// Traversal in the requested path is refused before anything is read.
	for _, bad := range []string{"../escape", "/etc/passwd", "src/../../escape", "."} {
		if err := Extract(b, bad, filepath.Join(t.TempDir(), "x"), false); err == nil {
			t.Fatalf("Extract accepted requested path %q", bad)
		} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("path %q error = %v", bad, err)
		}
	}
	if err := Extract(b, "missing.txt", filepath.Join(t.TempDir(), "x"), false); err == nil {
		t.Fatal("Extract accepted a path absent from the archive")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("missing entry error = %v", err)
	}

	// Traversal inside the archive is refused too.
	evil := tarOf(t, [][2]string{{"../escape.txt", "pwned\n"}})
	if err := Extract(evil, "../escape.txt", filepath.Join(t.TempDir(), "x"), false); err == nil {
		t.Fatal("Extract accepted a traversing archive entry")
	} else if p := asProblem(err); p.Code == httpx.CodeNotFound {
		t.Fatalf("traversing entry was only not found, not rejected: %v", err)
	}
	sneaky := tarOf(t, [][2]string{{"ok.txt", "fine\n"}, {"a/../../escape.txt", "pwned\n"}})
	if _, err := readArchive(sneaky); err == nil {
		t.Fatal("readArchive accepted a traversing entry")
	}
	if _, err := DiffGenerations(context.Background(), tarOf(t, nil), sneaky); err == nil {
		t.Fatal("DiffGenerations accepted a traversing entry")
	}
}

func TestDiffGenerationArchivesAndGenerationFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.diff")
	e.signingKey("key-test")
	a := archiveDir(t, map[string]string{"src/main.js": "one\n", "smush.toml": "n\n"})
	b := archiveDir(t, map[string]string{"src/main.js": "two\n", "smush.toml": "n\n"})
	hashA := e.mustPut(ctx, a)
	hashB := e.mustPut(ctx, b)
	e.generation(app, 1, hashA, hashA)
	e.generation(app, 2, hashB, hashB)

	diffs, err := e.svc.DiffGenerationArchives(ctx, app, 1, 2)
	if err != nil {
		t.Fatalf("DiffGenerationArchives: %v", err)
	}
	if len(diffs) != 1 || diffs[0].Path != "src/main.js" || diffs[0].Status != StatusModified {
		t.Fatalf("diffs = %+v", diffs)
	}
	content, err := e.svc.GenerationFile(ctx, app, 1, "src/main.js")
	if err != nil {
		t.Fatalf("GenerationFile: %v", err)
	}
	if string(content) != "one\n" {
		t.Fatalf("content = %q", content)
	}
	if _, err := e.svc.GenerationFile(ctx, app, 1, "../smush.toml"); err == nil {
		t.Fatal("GenerationFile accepted a traversing path")
	}
	if _, err := e.svc.GenerationFile(ctx, app, 9, "src/main.js"); err == nil {
		t.Fatal("GenerationFile accepted an unknown generation")
	}
	if _, err := e.svc.DiffGenerationArchives(ctx, app, 1, 99); err == nil {
		t.Fatal("diff accepted an unknown generation")
	}
	// A generation without a source archive reports a clear error.
	e.generation(app, 3, "", hashB)
	if _, err := e.svc.DiffGenerationArchives(ctx, app, 1, 3); err == nil {
		t.Fatal("diff accepted a generation without a source archive")
	}
}
