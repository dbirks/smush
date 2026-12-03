package scaffold_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/scaffold"
)

func testdata(t *testing.T) string {
	t.Helper()
	return filepath.Join("testdata", "templates")
}

func TestList(t *testing.T) {
	got, err := scaffold.ListFrom(os.DirFS(testdata(t)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 templates, got %d: %+v", len(got), got)
	}
	if got[0].Name != "counter" || got[1].Name != "hello" {
		t.Fatalf("templates not sorted: %s, %s", got[0].Name, got[1].Name)
	}
	// counter has README, AGENTS, smush.toml, package.json, src/main.ts,
	// test/counter.test.ts and nothing from node_modules.
	if got[0].Files != 6 {
		t.Errorf("counter file count = %d, want 6 (node_modules must be skipped)", got[0].Files)
	}
	if !strings.Contains(got[0].Description, "Counts taps") {
		t.Errorf("description = %q", got[0].Description)
	}
}

func TestInitCopiesAndRewrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-ideas")
	res, err := scaffold.Init(scaffold.Options{
		Dir: dir, Template: "counter", Source: os.DirFS(testdata(t)),
		AppID: "com.example.counter", Name: "My Counter",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.AppID != "com.example.counter" || res.Name != "My Counter" {
		t.Fatalf("manifest = %+v", res)
	}
	toml := readFile(t, filepath.Join(res.Dir, "smush.toml"))
	for _, want := range []string{`id = "com.example.counter"`, `name = "My Counter"`, "# Counter starter",
		`entry = "src/main.ts"`, "[storage]", `capabilities = ["storage.local"]`} {
		if !strings.Contains(toml, want) {
			t.Errorf("smush.toml missing %q:\n%s", want, toml)
		}
	}
	pj := readFile(t, filepath.Join(res.Dir, "package.json"))
	for _, want := range []string{`"name": "com-example-counter"`,
		`"@smush/sdk": "file:./vendor/smush-sdk/smush-sdk.tgz"`,
		`"@smush/testing": "file:./vendor/smush-sdk/smush-testing.tgz"`,
		`"@smush/ui": "file:./vendor/smush-sdk/smush-ui.tgz"`,
		`"typescript": "6.0.3"`, `"vitest": "5.1.2"`} {
		if !strings.Contains(pj, want) {
			t.Errorf("package.json missing %q:\n%s", want, pj)
		}
	}
	if strings.Contains(pj, "workspace:") {
		t.Errorf("workspace:* specs left behind:\n%s", pj)
	}
	// key order preserved: name before version before private
	if strings.Index(pj, `"name"`) > strings.Index(pj, `"version"`) {
		t.Errorf("package.json key order changed:\n%s", pj)
	}
	// no node_modules, no .smush* in the copy
	if _, err := os.Stat(filepath.Join(res.Dir, "node_modules")); err == nil {
		t.Error("node_modules was copied")
	}
	for _, want := range []string{"README.md", "AGENTS.md", "src/main.ts", "test/counter.test.ts"} {
		if _, err := os.Stat(filepath.Join(res.Dir, want)); err != nil {
			t.Errorf("missing copied file %s: %v", want, err)
		}
	}
	if len(res.SdkFileDeps) != 3 {
		t.Errorf("sdk placeholders = %v", res.SdkFileDeps)
	}
	if !strings.Contains(strings.Join(res.NextSteps, "\n"), "smush sdk install --project") {
		t.Errorf("next steps lack sdk install: %v", res.NextSteps)
	}
	if info, err := os.Stat(filepath.Join(res.Dir, "smush.toml")); err != nil || info.Mode().Perm()&0o022 != 0 {
		t.Errorf("copied manifest should not be world/group writable: %v %v", info, err)
	}
}

func TestInitDefaultsAndList(t *testing.T) {
	root := t.TempDir()
	res, err := scaffold.Init(scaffold.Options{Dir: filepath.Join(root, "tap-counter"), Template: "hello", Source: os.DirFS(testdata(t))})
	if err != nil {
		t.Fatal(err)
	}
	if res.AppID != "local.tap-counter" {
		t.Errorf("default id = %q", res.AppID)
	}
	toml := readFile(t, filepath.Join(res.Dir, "smush.toml"))
	if !strings.Contains(toml, `id = "local.tap-counter"`) || !strings.Contains(toml, `name = "tap-counter"`) {
		t.Errorf("defaults not written:\n%s", toml)
	}
	if !strings.Contains(strings.Join(res.NextSteps, "\n"), "smush sdk install --project tap-counter") &&
		!strings.Contains(strings.Join(res.NextSteps, "\n"), "sdk install") {
		t.Errorf("hello has a workspace: dependency, so the sdk install step is expected: %v", res.NextSteps)
	}
}

func TestInitRefusesExistingNonEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keepme.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := scaffold.Init(scaffold.Options{Dir: dir, Template: "counter", Source: os.DirFS(testdata(t))})
	if p := problem(t, err); p.Code != "CONFLICT" {
		t.Fatalf("want CONFLICT, got %v", err)
	}
	readFile(t, filepath.Join(dir, "keepme.txt")) // untouched
	if _, err := os.Stat(filepath.Join(dir, "smush.toml")); err == nil {
		t.Error("nothing should have been written")
	}
	// --force into the same directory: our files are added, the existing file is not touched
	res, err := scaffold.Init(scaffold.Options{Dir: dir, Template: "counter", Force: true, Source: os.DirFS(testdata(t))})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(res.Dir, "keepme.txt")); got != "mine" {
		t.Errorf("pre-existing file changed: %q", got)
	}
}

func TestInitForceNeverOverwrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.ts"), []byte("export const mine = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := scaffold.Init(scaffold.Options{Dir: dir, Template: "counter", Force: true, Source: os.DirFS(testdata(t))})
	p := problem(t, err)
	if p.Code != "CONFLICT" {
		t.Fatalf("want CONFLICT, got %v", err)
	}
	if !strings.Contains(p.Error(), "src/main.ts") {
		t.Errorf("conflicts not reported: %v", p.Details)
	}
	if got := readFile(t, filepath.Join(dir, "src", "main.ts")); got != "export const mine = 1;\n" {
		t.Errorf("existing file was overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "smush.toml")); err == nil {
		t.Error("a refused init must not write any file")
	}
}

func TestInitRejectsBadInput(t *testing.T) {
	src := os.DirFS(testdata(t))
	for _, tc := range []struct {
		name string
		opts scaffold.Options
	}{
		{"bad id", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", AppID: "Com.Example", Source: src}},
		{"id without dot", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", AppID: "plain", Source: src}},
		{"traversal id", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", AppID: `a/../../b`, Source: src}},
		{"padded name", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", Name: " padded ", Source: src}},
		{"newline name", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", Name: "a\nb", Source: src}},
		{"long name", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "counter", Name: strings.Repeat("x", 65), Source: src}},
		{"dotdot dir", scaffold.Options{Dir: t.TempDir() + "/../x", Template: "counter", Source: src}},
		{"dot dir", scaffold.Options{Dir: ".", Template: "counter", Source: src}},
		{"bad base dir", scaffold.Options{Dir: "sub/../", Template: "counter", Source: src}},
		{"traversal template", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "../templates", Source: src}},
		{"unknown template", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "nope", Source: src}},
		{"no template", scaffold.Options{Dir: filepath.Join(t.TempDir(), "a"), Template: "", Source: src}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := scaffold.Init(tc.opts); err == nil {
				t.Fatalf("expected an error for %+v", tc.opts)
			} else if p := problem(t, err); p.Code != "INVALID_ARGUMENT" && p.Code != "NOT_FOUND" {
				t.Errorf("want INVALID_ARGUMENT/NOT_FOUND, got %s (%v)", p.Code, err)
			}
		})
	}
}

func TestInitRefusesSymlinkedParent(t *testing.T) {
	tmp := t.TempDir()
	link := filepath.Join(tmp, "escape")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	_, err := scaffold.Init(scaffold.Options{Dir: filepath.Join(link, "app"), Template: "counter", Source: os.DirFS(testdata(t))})
	if p := problem(t, err); p.Code != "FORBIDDEN" {
		t.Fatalf("want FORBIDDEN for a symlinked parent, got %v", err)
	}
	// A symlink as the destination itself is a conflict, not a write-through.
	dir := filepath.Join(tmp, "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(tmp, "link-app")
	if err := os.Symlink(dir, dangling); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := scaffold.Init(scaffold.Options{Dir: dangling, Template: "counter", Force: true, Source: os.DirFS(testdata(t))}); err == nil {
		t.Fatal("expected a refusal to scaffold into a symlink")
	}
}

func TestInitFromInMemoryTemplate(t *testing.T) {
	// A template with no README and CRLF manifests still copies and rewrites.
	src := fstest.MapFS{
		"tiny/smush.toml":   {Data: []byte("schema = 1\r\nid = \"template.tiny\"\r\nname = \"Tiny\"\r\nentry = \"main.js\"\r\nentry_kind = \"script\"\r\ntargets = [\"preview\"]\r\n")},
		"tiny/main.js":      {Data: []byte("export default 1;\n")},
		"tiny/.smush-dev/x": {Data: []byte("ignored")},
	}
	res, err := scaffold.Init(scaffold.Options{Dir: filepath.Join(t.TempDir(), "tiny"), Template: "tiny", Source: src})
	if err != nil {
		t.Fatal(err)
	}
	toml := readFile(t, filepath.Join(res.Dir, "smush.toml"))
	if !strings.Contains(toml, "\r\n") || !strings.Contains(toml, `id = "local.tiny"`) {
		t.Errorf("CRLF or rewrite lost:\n%q", toml)
	}
	if _, err := os.Stat(filepath.Join(res.Dir, ".smush-dev")); err == nil {
		t.Error(".smush* must never be copied")
	}
	if len(res.Files) != 2 {
		t.Errorf("files = %v", res.Files)
	}
	// no package.json -> no workspace: placeholders -> no sdk install hint
	for _, s := range res.NextSteps {
		if strings.Contains(s, "sdk install") {
			t.Errorf("unexpected sdk install step: %v", res.NextSteps)
		}
	}
}

func TestEmbeddedTemplatesAreUsable(t *testing.T) {
	// The generated tree is committed, so CI checks the real templates, not
	// just the fixtures: every one of them carries a smush.toml and can be
	// scaffolded into an empty directory.
	embedded, err := scaffold.List()
	if err != nil {
		t.Fatalf("embedded templates must list cleanly: %v", err)
	}
	if len(embedded) == 0 {
		t.Skip("no templates embedded yet (examples/ is empty)")
	}
	for _, tmpl := range embedded {
		if tmpl.Files == 0 {
			t.Errorf("template %s has no files", tmpl.Name)
		}
		res, err := scaffold.Init(scaffold.Options{Dir: filepath.Join(t.TempDir(), "generated"), Template: tmpl.Name})
		if err != nil {
			t.Errorf("init --template %s: %v", tmpl.Name, err)
			continue
		}
		tomlB, err := os.ReadFile(filepath.Join(res.Dir, "smush.toml"))
		if err != nil {
			t.Errorf("%s: no smush.toml copied: %v", tmpl.Name, err)
			continue
		}
		if !strings.Contains(string(tomlB), `id = "local.generated"`) {
			t.Errorf("%s: manifest id not rewritten:\n%s", tmpl.Name, tomlB)
		}
		if strings.Contains(string(tomlB), "template.") {
			t.Errorf("%s: template id left in the generated manifest:\n%s", tmpl.Name, tomlB)
		}
	}
}

func problem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
