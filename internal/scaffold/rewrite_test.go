package scaffold

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRewriteToml(t *testing.T) {
	in := "# keep me\nschema = 1\nid = \"template.counter\"\nname = \"Counter\"   # inline\n\n# comment in table area\n[storage]\nschema_version = 1\nname = \"not-the-app-name\"\n"
	out, err := RewriteToml([]byte(in), "com.example.x", "Ideas")
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	want := "# keep me\nschema = 1\nid = \"com.example.x\"\nname = \"Ideas\"   # inline\n\n# comment in table area\n[storage]\nschema_version = 1\nname = \"not-the-app-name\"\n"
	if got != want {
		t.Errorf("rewrite changed the wrong lines:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRewriteTomlQuotesAndErrors(t *testing.T) {
	base := "schema = 1\nid = \"t.x\"\nname = \"X\"\n"
	out, err := RewriteToml([]byte(base), "com.example.x", `He said "hi" \ back`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `name = "He said \"hi\" \\ back"`) {
		t.Errorf("bad quoting:\n%s", out)
	}
	if _, err := RewriteToml([]byte("schema = 1\n"), "com.example.x", "X"); err == nil {
		t.Error("missing id/name must be reported")
	}
	if _, err := RewriteToml([]byte("id = \"a.b\"\nid = \"c.d\"\nname = \"X\"\n"), "com.example.x", "X"); err == nil {
		t.Error("duplicate id must be reported")
	}
	if _, err := RewriteToml([]byte(base), "com.Example", "X"); err == nil {
		t.Error("invalid id must be rejected")
	}
}

func TestRewritePackageJSON(t *testing.T) {
	in := `{
  "version": "0.0.0",
  "name": "smush-template-counter",
  "private": true,
  "scripts": { "test": "vitest run" },
  "dependencies": { "@smush/sdk": "workspace:*", "typescript": "6.0.3" },
  "devDependencies": { "@smush/testing": "workspace:*" },
  "targets": ["watchos", "preview"],
  "numbers": [1, 2.5, -3],
  "flags": { "a": true, "b": null }
}`
	out, replaced, err := RewritePackageJSON([]byte(in), "com-example-counter")
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	var round map[string]any
	if err := json.Unmarshal(out, &round); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, got)
	}
	if round["name"] != "com-example-counter" {
		t.Errorf("name = %v", round["name"])
	}
	for _, want := range []string{`"name": "com-example-counter"`,
		`"@smush/sdk": "file:./vendor/smush-sdk/smush-sdk.tgz"`,
		`"@smush/testing": "file:./vendor/smush-sdk/smush-testing.tgz"`,
		`"typescript": "6.0.3"`, `2.5`, `"a": true`, `"b": null`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "workspace:") {
		t.Errorf("workspace specs left:\n%s", got)
	}
	// version came before name in the source and must stay first
	if strings.Index(got, `"version"`) > strings.Index(got, `"name"`) {
		t.Errorf("key order not preserved:\n%s", got)
	}
	if len(replaced) != 2 {
		t.Errorf("replaced = %v", replaced)
	}
	// numbers keep their literal text
	if !strings.Contains(got, "-3") {
		t.Errorf("numbers mangled:\n%s", got)
	}
	if _, _, err := RewritePackageJSON([]byte("{"), "x"); err == nil {
		t.Error("invalid json must be reported")
	}
	if _, _, err := RewritePackageJSON([]byte("[]"), "x"); err == nil {
		t.Error("array root must be reported")
	}
}

func TestSdkPlaceholderCollisionFree(t *testing.T) {
	a := sdkPlaceholder("@smush/sdk")
	b := sdkPlaceholder("smush/sdk")
	c := sdkPlaceholder("left-pad")
	if a != b {
		t.Errorf("scoped names should normalise the same: %s vs %s", a, b)
	}
	if c != "file:./vendor/smush-sdk/left-pad.tgz" {
		t.Errorf("unscoped name: %s", c)
	}
	if sdkPlaceholder("@smush/sdk") == sdkPlaceholder("@other/sdk") {
		t.Error("scope must be part of the file name")
	}
}
