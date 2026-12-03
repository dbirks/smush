package build

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func asProblem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func diagsOf(t *testing.T, p *httpx.Problem) []Diagnostic {
	t.Helper()
	raw, ok := p.Details["diagnostics"].([]Diagnostic)
	if !ok {
		t.Fatalf("problem %q has no []Diagnostic details: %#v", p.Message, p.Details)
	}
	if len(raw) == 0 {
		t.Fatalf("problem %q has empty diagnostics", p.Message)
	}
	return raw
}

func TestSchemaCopyIdentical(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "protocol", "schemas", "smush-toml.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("smush-toml.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatal("internal/build/smush-toml.schema.json must be an exact copy of protocol/schemas/smush-toml.v1.json")
	}
}

func TestLoadProjectHello(t *testing.T) {
	p, err := LoadProject(fixture(t, "hello-script"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Manifest.ID != "com.example.hello" || p.Manifest.EntryKind != "script" {
		t.Fatalf("manifest: %+v", p.Manifest)
	}
	if len(p.Manifest.Targets) != 4 || p.ConfigSchema != nil || p.CollectionsJSON != nil {
		t.Fatalf("unexpected project: %+v", p)
	}
}

func TestLoadProjectConfigAndCollections(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.cfg"
name = "Cfg"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
config_schema = "config.schema.json"

[storage]
schema_version = 2
collections = "collections.json"
`)
	write(t, dir, "src/main.ts", "export default 1;")
	write(t, dir, "config.schema.json", `{"type":"object"}`)
	write(t, dir, "collections.json", `{"items":{"kind":"collection"}}`)
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	if string(p.ConfigSchema) != `{"type":"object"}` {
		t.Fatalf("config schema: %s", p.ConfigSchema)
	}
	if !strings.Contains(string(p.CollectionsJSON), "collection") {
		t.Fatalf("collections: %s", p.CollectionsJSON)
	}
	if p.Manifest.Storage == nil || p.Manifest.Storage.SchemaVersion != 2 {
		t.Fatalf("storage: %+v", p.Manifest.Storage)
	}
}

func TestLoadProjectBadToml(t *testing.T) {
	p := asProblem(t, errorOf(LoadProject(fixture(t, "bad-toml"))))
	if p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", p.Code)
	}
	if p.Details["file"] != "smush.toml" {
		t.Fatalf("details: %#v", p.Details)
	}
	// The manifest is missing the required "id" and has an unknown key; both
	// must be reported with the offending field and a line.
	joined := p.Message
	for _, v := range p.Details["violations"].([]map[string]any) {
		if _, ok := v["message"]; !ok {
			t.Fatalf("violation missing message: %#v", v)
		}
		joined += " " + v["message"].(string)
	}
	if !strings.Contains(joined, "id") {
		t.Errorf("expected missing id in %q", joined)
	}
	if !strings.Contains(joined, "totally_unknown_key") {
		t.Errorf("expected unknown key in %q", joined)
	}
	if p.Details["line"] == nil || p.Details["line"].(int) < 1 {
		t.Errorf("expected line in details: %#v", p.Details)
	}
}

func errorOf(_ *Project, err error) error { return err }

func TestLoadProjectEscapeEntry(t *testing.T) {
	p := asProblem(t, errorOf(LoadProject(fixture(t, "escape-entry"))))
	if p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", p.Code)
	}
	if !strings.Contains(p.Message, "outside the project") {
		t.Fatalf("message: %s", p.Message)
	}
	if p.Details["field"] != "entry" {
		t.Fatalf("details: %#v", p.Details)
	}
}

func TestLoadProjectSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "secret.ts")
	write(t, dir, "secret.ts", "export default 2;")
	proj := filepath.Join(dir, "proj")
	if err := os.MkdirAll(filepath.Join(proj, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, proj, "smush.toml", `schema = 1
id = "com.example.sym"
name = "Sym"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
`)
	write(t, proj, "src/main.ts", "export default 1;")
	link := filepath.Join(proj, "src", "link.ts")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	// Point the entry at the symlink instead.
	write(t, proj, "smush.toml", `schema = 1
id = "com.example.sym"
name = "Sym"
entry = "src/link.ts"
entry_kind = "script"
targets = ["preview"]
`)
	_, err := LoadProject(proj)
	if err == nil {
		t.Fatal("expected symlink escape to be rejected")
	}
	if p := asProblem(t, err); !strings.Contains(p.Message, "outside the project") {
		t.Fatalf("message: %s", p.Message)
	}
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
