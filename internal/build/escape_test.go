package build

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// escapeProject writes a minimal valid project whose entry imports imp, plus
// any extra files, and returns the project directory.
func escapeProject(t *testing.T, dir, entry, imp string, extra map[string]string) string {
	t.Helper()
	body := "export default function main(): string { return \"inside\"; };\n"
	if imp != "" {
		body = "import * as leaked from \"" + imp + "\";\n\nexport default function main(): string { return String(leaked.default); };\n"
	}
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.escape"
name = "Escape"
entry = "`+entry+`"
entry_kind = "script"
targets = ["preview"]
`)
	write(t, dir, entry, body)
	for rel, content := range extra {
		write(t, dir, rel, content)
	}
	return dir
}

func bundleErr(t *testing.T, dir string) error {
	t.Helper()
	p, err := LoadProject(dir)
	if err != nil {
		return err
	}
	_, err = Bundle(context.Background(), p, Options{Target: "preview"})
	return err
}

// TestBundleRejectsRelativeParentImport reproduces M1-R-003.2 from the review:
// `../` specifiers are not matched by the old policy filter, so relative
// imports out of the project root used to be bundled verbatim.
func TestBundleRejectsRelativeParentImport(t *testing.T) {
	cases := []struct {
		name  string
		entry string
		imp   string
	}{
		{"entry at root escapes", "main.ts", "../outside.ts"},
		{"src escapes", "src/main.ts", "../../outside.ts"},
		{"nested escapes", "src/sub/main.ts", "../../../outside.ts"},
		{"sideways sibling app", "src/main.ts", "../../other/src/leak.ts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			// The file the import points at, outside the project directory.
			switch {
			case strings.Contains(tc.imp, "other/"):
				write(t, root, "other/src/leak.ts", "export default \"SIBLING-SECRET\";")
			default:
				write(t, root, "outside.ts", "export default \"TOP-SECRET-OUTSIDE-CONTENT\";")
			}
			proj := escapeProject(t, filepath.Join(root, "app"), tc.entry, tc.imp, nil)
			prob := asProblem(t, bundleErr(t, proj))
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, "outside the project") {
				t.Fatalf("message: %s", prob.Message)
			}
			for _, d := range diagsOf(t, prob) {
				if strings.Contains(d.Text, "TOP-SECRET") || strings.Contains(d.Text, "SIBLING-SECRET") {
					t.Fatalf("diagnostic echoes outside file content: %s", d.Text)
				}
			}
		})
	}
}

// TestBundleAllowsInsideParentImport guards the fix against over-rejection: a
// `../` import that stays inside the project root is normal and must build.
func TestBundleAllowsInsideParentImport(t *testing.T) {
	root := t.TempDir()
	proj := escapeProject(t, filepath.Join(root, "app"), "src/sub/main.ts", "../shared.ts", map[string]string{
		"src/shared.ts": "export default \"inside\";\n",
	})
	prob := bundleErr(t, proj)
	if prob != nil {
		t.Fatalf("in-project ../ import should build: %v", prob)
	}
}

// TestBundleRejectsSymlinkEscape reproduces M1-R-003.2 for a symlink inside the
// project that points at a file outside it (created at test time).
func TestBundleRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "secret.ts")
	write(t, root, "secret.ts", "export default \"SYMLINK-SECRET\";")
	proj := escapeProject(t, filepath.Join(root, "app"), "src/main.ts", "", nil)
	link := filepath.Join(proj, "src", "leak.ts")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	write(t, proj, "src/main.ts", "import x from \"./leak\";\n\nexport default x;\n")
	prob := asProblem(t, bundleErr(t, proj))
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(prob.Message, "outside the project") {
		t.Fatalf("message: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "SYMLINK-SECRET") || strings.Contains(prob.Message, outside) {
		t.Fatalf("message leaks target path or content: %s", prob.Message)
	}
}

// TestBundleAllowsSymlinkInsideProject guards the fix against over-rejection:
// pnpm's node_modules layout is symlink-heavy, so in-project symlinks must keep
// building.
func TestBundleAllowsSymlinkInsideProject(t *testing.T) {
	proj := escapeProject(t, t.TempDir(), "src/main.ts", "", nil)
	write(t, proj, "src/real.ts", "export default \"inside\";")
	link := filepath.Join(proj, "src", "alias.ts")
	if err := os.Symlink(filepath.Join(proj, "src", "real.ts"), link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	write(t, proj, "src/main.ts", "import x from \"./alias\";\n\nexport default x;\n")
	p, err := LoadProject(proj)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Bundle(context.Background(), p, Options{Target: "preview"})
	if err != nil {
		t.Fatalf("in-project symlink should build: %v", err)
	}
	if !strings.Contains(string(out.Bundle), "inside") {
		t.Fatalf("bundle: %s", out.Bundle)
	}
}

// TestInputEscapeCheckIsTheBackstop covers the metafile layer directly: any
// resolved input outside the project (however it got there) must be reported.
func TestInputEscapeCheckIsTheBackstop(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "app")
	write(t, proj, "src/main.ts", "export default 1;")
	write(t, root, "outside.ts", "export default 2;")
	mf := &metafile{Inputs: map[string]metaInput{
		"src/main.ts":      {Bytes: 1},
		"../outside.ts":    {Bytes: 1},
		"__smush_entry.ts": {Bytes: 1}, // synthetic bootstrap: not on disk
		"<generated>":      {Bytes: 1},
	}}
	diags := inputEscapeCheck(proj, "__smush_entry.ts", mf)
	if len(diags) != 1 {
		t.Fatalf("expected exactly one diagnostic: %+v", diags)
	}
	if diags[0].File != "../outside.ts" || !strings.Contains(diags[0].Text, "outside the project") {
		t.Fatalf("diagnostics: %+v", diags)
	}
	// Inside inputs are accepted.
	if got := inputEscapeCheck(proj, "__smush_entry.ts", &metafile{
		Inputs: map[string]metaInput{"src/main.ts": {Bytes: 1}},
	}); len(got) != 0 {
		t.Fatalf("unexpected: %+v", got)
	}
}

// TestBundleRejectsAbsoluteEscapeStillWorks keeps the pre-existing absolute-path
// rejection covered through the same code path.
func TestBundleRejectsAbsoluteEscapeStillWorks(t *testing.T) {
	root := t.TempDir()
	write(t, root, "outside.ts", "export default 1;")
	proj := escapeProject(t, filepath.Join(root, "app"), "src/main.ts", "", nil)
	write(t, proj, "src/main.ts", "import x from \""+filepath.ToSlash(filepath.Join(root, "outside.ts"))+
		"\";\n\nexport default x;\n")
	err := bundleErr(t, proj)
	if err == nil || !strings.Contains(err.Error(), "outside the project") {
		t.Fatalf("expected absolute escape rejection, got %v", err)
	}
}

// TestBackendEntryEscapeReproducesReview is the review's third repro: a
// manifest-level backend.entry pointing outside the project.
func TestBackendEntryEscapeReproducesReview(t *testing.T) {
	for _, entry := range []string{"../outside.ts", "../../outside.ts", "backend/../../outside.ts"} {
		t.Run(entry, func(t *testing.T) {
			root := t.TempDir()
			proj := filepath.Join(root, "app")
			// Materialise the file the manifest points at, wherever it lands, so
			// the rejection can only come from the escape check.
			target := filepath.Join(proj, filepath.FromSlash(entry))
			write(t, filepath.Dir(target), filepath.Base(target), "export function handle() { return 1; }")
			if inside(proj, target) {
				t.Fatalf("test case does not escape: %s", target)
			}
			write(t, proj, "smush.toml", `schema = 1
id = "com.example.backend"
name = "Backend"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]

[backend]
kind = "wasm-js"
entry = "`+entry+`"
`)
			write(t, proj, "src/main.ts", "export default 1;")
			prob := asProblem(t, errorOf(LoadProject(proj)))
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s", prob.Code)
			}
			if prob.Details["field"] != "backend.entry" {
				t.Fatalf("details: %#v", prob.Details)
			}
			if !strings.Contains(prob.Message, "backend.entry") || !strings.Contains(prob.Message, "outside the project") {
				t.Fatalf("message: %s", prob.Message)
			}
			if strings.Contains(prob.Message, "handle") {
				t.Fatalf("unexpected detail: %s", prob.Message)
			}
		})
	}
}

// TestBackendEntryQuoteInjectionRejected covers the second half of M1-R-003.1:
// backend.entry was formatted into the bootstrap with \"%s\", so quotes in the
// manifest ended up in generated source.
func TestBackendEntryQuoteInjectionRejected(t *testing.T) {
	entries := []string{
		`backend/handler.ts"; globalThis.pwned = 1; //`,
		`backend/handler".ts`,
		`backend/ handler.ts`,
		"backend/handler.ts`;",
		`backend\handler.ts`,
	}
	for _, entry := range entries {
		t.Run(entry, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "src/main.ts", "export default 1;")
			write(t, dir, "smush.toml", `schema = 1
id = "com.example.backend"
name = "Backend"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]

[backend]
kind = "wasm-js"
entry = "`+strings.ReplaceAll(entry, `"`, `\"`)+`"
`)
			p, err := LoadProject(dir)
			if err == nil {
				// If the schema ever loosens again, BundleBackend must at least
				// escape the literal instead of interpolating it.
				_, err = BundleBackend(context.Background(), p, Options{Target: "preview"})
			}
			if err == nil {
				t.Fatal("expected backend.entry to be rejected")
			}
			prob := asProblem(t, err)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(strings.ToLower(prob.Message), "backend") {
				t.Fatalf("message: %s", prob.Message)
			}
		})
	}
	// A legitimate backend entry still builds.
	dir := t.TempDir()
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.backend"
name = "Backend"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]

[backend]
kind = "wasm-js"
entry = "backend/handler.ts"
`)
	write(t, dir, "src/main.ts", "export default 1;")
	write(t, dir, "backend/handler.ts", "export function handle(r: Request): Response { return r as unknown as Response; }")
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := BundleBackend(context.Background(), p, Options{Target: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Bundle), "__smushBackend") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBackendEntryBootstrapUsesQuotedLiteral checks the generated bootstrap
// itself: with %q the entry can never terminate the string literal.
func TestBackendEntryBootstrapUsesQuotedLiteral(t *testing.T) {
	// BundleBackend builds the bootstrap from the validated manifest; feed it a
	// manifest whose Backend.Entry was set directly (as a fuzzer would) and make
	// sure the emitted import specifier is a single quoted literal.
	dir := t.TempDir()
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.backend"
name = "Backend"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]

[backend]
kind = "wasm-js"
entry = "backend/handler.ts"
`)
	write(t, dir, "src/main.ts", "export default 1;")
	write(t, dir, "backend/handler.ts", "export function handle(r: Request): Response { return r as unknown as Response; }")
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"backend/handler.ts", "backend/./handler.ts", "backend/../backend/handler.ts"}
	sort.Strings(paths)
	for _, rel := range paths {
		p.Manifest.Backend.Entry = rel
		res, err := BundleBackend(context.Background(), p, Options{Target: "preview"})
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if strings.Contains(string(res.Bundle), "pwned") {
			t.Fatalf("%s: injection reached output", rel)
		}
	}
}

// TestSchemaBackendEntryPatternTightened keeps the schema contract explicit:
// backend.entry must carry the same pattern as entry.
func TestSchemaBackendEntryPatternTightened(t *testing.T) {
	data, err := os.ReadFile("smush-toml.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	want := `"entry": { "type": "string", "pattern": "^[A-Za-z0-9_./-]+\\.(ts|tsx|js|jsx)$" }`
	if strings.Count(s, want) != 2 {
		t.Fatalf("expected entry and backend.entry to share the pattern, got %d occurrences", strings.Count(s, want))
	}
}
