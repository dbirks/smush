package scaffold

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// TestStandaloneVersionsMatchRootPackageJSON guards every injected version
// against drift: a standalone project must end up with the same tools the
// monorepo pins, or CI and `pnpm test` / `pnpm typecheck` in scaffolded apps
// disagree.
func TestStandaloneVersionsMatchRootPackageJSON(t *testing.T) {
	root := repoRootPkgJSON(t)
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		t.Fatalf("read root package.json: %v", err)
	}
	var pkg struct {
		Name            string            `json:"name"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatalf("parse root package.json: %v", err)
	}
	if pkg.Name != "smush-monorepo" {
		t.Fatalf("walked up to the wrong root package.json (name = %q)", pkg.Name)
	}
	for _, tc := range []struct {
		constName string
		value     string
		rootKey   string
	}{
		{"StandaloneVitestVersion", StandaloneVitestVersion, "vitest"},
		{"StandaloneTypescriptVersion", StandaloneTypescriptVersion, "typescript"},
		{"StandaloneTypesNodeVersion", StandaloneTypesNodeVersion, "@types/node"},
	} {
		got := pkg.DevDependencies[tc.rootKey]
		if got == "" {
			t.Errorf("root package.json pins no %q devDependency; update %s or the root manifest together", tc.rootKey, tc.constName)
			continue
		}
		if got != tc.value {
			t.Errorf("%s = %q, root package.json devDependencies[%q] = %q (keep them in sync)",
				tc.constName, tc.value, tc.rootKey, got)
		}
		if strings.ContainsAny(got, "^~*>| ") {
			t.Errorf("injected %s version %q is not an exact semver", tc.constName, got)
		}
	}
}

// TestStandaloneTemplatesAskForNodeTypes guards the assumption behind
// StandaloneTypesNodeVersion: a template tsconfig that does not ask for the node
// types would not need @types/node, and one that asks for other type packages
// would still fail `pnpm typecheck` after init.
func TestStandaloneTemplatesAskForNodeTypes(t *testing.T) {
	roots, err := fs.Glob(Templates, "*")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, root := range roots {
		data, err := fs.ReadFile(Templates, root+"/package.json")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !scriptsRunTsc(mustNode(t, data)) {
			continue
		}
		checked++
		cfg, err := fs.ReadFile(Templates, root+"/tsconfig.json")
		if err != nil {
			t.Errorf("%s runs tsc but has no tsconfig.json: %v", root, err)
			continue
		}
		var ts struct {
			CompilerOptions struct {
				Types []string `json:"types"`
			} `json:"compilerOptions"`
		}
		if err := json.Unmarshal(cfg, &ts); err != nil {
			t.Fatalf("%s/tsconfig.json: %v", root, err)
		}
		if len(ts.CompilerOptions.Types) != 1 || ts.CompilerOptions.Types[0] != "node" {
			t.Errorf("%s/tsconfig.json compilerOptions.types = %v; the injected @types/node assumes exactly [\"node\"] — update StandaloneTypesNodeVersion handling if a template asks for more", root, ts.CompilerOptions.Types)
		}
	}
	if checked == 0 {
		t.Fatal("no shipped template runs tsc; the guard above is vacuous")
	}
}

// mustNode decodes a package.json for the template-level guards above.
func mustNode(t *testing.T, data []byte) *node {
	t.Helper()
	nd, err := decodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return &nd
}

// repoRootPkgJSON walks up from the test's cwd to the monorepo root.
func repoRootPkgJSON(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil &&
			json.Valid(data) && strings.Contains(string(data), `"smush-monorepo"`) &&
			fileExists(filepath.Join(dir, "pnpm-workspace.yaml")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no smush-monorepo package.json above the test cwd")
		}
		dir = parent
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func rewritePkg(t *testing.T, in string) string {
	t.Helper()
	out, _, err := RewritePackageJSON([]byte(in), "com-example-app")
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	return string(out)
}

func TestRewritePackageJSONInjectsVitestForStandalone(t *testing.T) {
	in := `{
  "name": "smush-template-counter",
  "scripts": { "test": "vitest run" },
  "dependencies": { "@smush/sdk": "workspace:*" },
  "devDependencies": { "@smush/testing": "workspace:*" }
}`
	got := rewritePkg(t, in)
	var round struct {
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal([]byte(got), &round); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, got)
	}
	if v := round.DevDependencies["vitest"]; v != StandaloneVitestVersion {
		t.Errorf("devDependencies.vitest = %q, want exact %q:\n%s", v, StandaloneVitestVersion, got)
	}
	if strings.ContainsAny(round.DevDependencies["vitest"], "^~") {
		t.Errorf("injected a range instead of an exact version:\n%s", got)
	}
	// existing deps and key order survive; vitest is appended last
	if !strings.Contains(got, `"@smush/testing": "file:./vendor/smush-sdk/smush-testing.tgz"`) {
		t.Errorf("workspace spec not rewritten:\n%s", got)
	}
	if strings.Index(got, `"scripts"`) > strings.Index(got, `"devDependencies"`) {
		t.Errorf("key order changed:\n%s", got)
	}
}

func TestRewritePackageJSONVitestInjectionCases(t *testing.T) {
	const injected = `"vitest": "` + StandaloneVitestVersion + `"`
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"plain vitest run", `{"scripts":{"test":"vitest run"},"devDependencies":{}}`, true},
		{"chained vitest", `{"scripts":{"test":"tsc -p . && vitest --run"}}`, true},
		{"no devDependencies table", `{"scripts":{"test":"vitest run"}}`, true},
		{"already declared", `{"scripts":{"test":"vitest run"},"devDependencies":{"vitest":"4.0.0"}}`, false},
		{"declared in dependencies", `{"scripts":{"test":"vitest run"},"dependencies":{"vitest":"5.0.0"}}`, false},
		{"script does not run vitest", `{"scripts":{"test":"node --test","watch":"vitest"}}`, false},
		{"vitest-like word only", `{"scripts":{"test":"my-vitest-runner"},"devDependencies":{}}`, false},
		{"no scripts", `{"devDependencies":{"@smush/ui":"workspace:*"}}`, false},
		{"devDependencies not an object", `{"scripts":{"test":"vitest run"},"devDependencies":null}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rewritePkg(t, tc.in)
			if strings.Contains(got, injected) != tc.want {
				t.Errorf("injected vitest = %v, want %v:\n%s", !strings.Contains(got, injected), tc.want, got)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("invalid json:\n%s", got)
			}
		})
	}
}

func TestRewritePackageJSONInjectsTypescriptForStandalone(t *testing.T) {
	in := `{
  "name": "smush-template-counter",
  "scripts": { "typecheck": "tsc --noEmit", "test": "vitest run" },
  "dependencies": { "@smush/sdk": "workspace:*" },
  "devDependencies": { "@smush/testing": "workspace:*" }
}`
	got := rewritePkg(t, in)
	var round struct {
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal([]byte(got), &round); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, got)
	}
	for name, want := range map[string]string{
		"typescript":  StandaloneTypescriptVersion,
		"@types/node": StandaloneTypesNodeVersion,
		"vitest":      StandaloneVitestVersion,
	} {
		if v := round.DevDependencies[name]; v != want {
			t.Errorf("devDependencies[%q] = %q, want exact %q", name, v, want)
		}
		if strings.ContainsAny(round.DevDependencies[name], "^~") {
			t.Errorf("injected a range instead of an exact version:\n%s", got)
		}
	}
	// the source table is untouched and the new deps are appended after it
	if !strings.Contains(got, `"@smush/testing": "file:./vendor/smush-sdk/smush-testing.tgz"`) {
		t.Errorf("workspace spec not rewritten:\n%s", got)
	}
	if strings.Index(got, `"@smush/testing"`) > strings.Index(got, `"typescript"`) {
		t.Errorf("injected dep landed before the declared ones:\n%s", got)
	}
}

func TestRewritePackageJSONTypescriptInjectionCases(t *testing.T) {
	const injectedTs = `"typescript": "` + StandaloneTypescriptVersion + `"`
	const injectedTypes = `"@types/node": "` + StandaloneTypesNodeVersion + `"`
	tests := []struct {
		name           string
		in             string
		wantTypescript bool
		wantTypesNode  bool
	}{
		{"typecheck script", `{"scripts":{"typecheck":"tsc --noEmit"},"devDependencies":{}}`, true, true},
		{"chained build", `{"scripts":{"build":"tsc -p . && node build.mjs"}}`, true, true},
		{"already declared typescript", `{"scripts":{"typecheck":"tsc --noEmit"},"devDependencies":{"typescript":"5.0.0"}}`, false, false},
		{"declared in dependencies", `{"scripts":{"typecheck":"tsc"},"dependencies":{"typescript":"5.0.0"}}`, false, false},
		{"@types/node declared, typescript is not", `{"scripts":{"typecheck":"tsc"},"devDependencies":{"@types/node":"20.0.0"}}`, true, false},
		{"tsc-like word only", `{"scripts":{"typecheck":"my-tsc-runner"},"devDependencies":{}}`, false, false},
		{"tsc inside a longer word", `{"scripts":{"lint":"eslint .","docs":"gentsc ./x"},"devDependencies":{}}`, false, false},
		{"no tsc script", `{"scripts":{"test":"vitest run"},"devDependencies":{}}`, false, false},
		{"no scripts", `{"devDependencies":{"@smush/ui":"workspace:*"}}`, false, false},
		{"scripts not an object", `{"scripts":null,"devDependencies":{}}`, false, false},
		{"devDependencies not an object", `{"scripts":{"typecheck":"tsc"},"devDependencies":null}`, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rewritePkg(t, tc.in)
			if gotTs := strings.Contains(got, injectedTs); gotTs != tc.wantTypescript {
				t.Errorf("injected typescript = %v, want %v:\n%s", gotTs, tc.wantTypescript, got)
			}
			if gotTypes := strings.Contains(got, injectedTypes); gotTypes != tc.wantTypesNode {
				t.Errorf("injected @types/node = %v, want %v:\n%s", gotTypes, tc.wantTypesNode, got)
			}
			if !json.Valid([]byte(got)) {
				t.Errorf("invalid json:\n%s", got)
			}
		})
	}
}

// TestRewritePackageJSONKeepsRealTemplateTypecheckRunnable is the regression
// guard for the `pnpm typecheck: tsc: command not found` failure: every shipped
// template that declares a typecheck script must end up with the tool it needs
// after `smush init` outside the monorepo (AC-25).
func TestRewritePackageJSONKeepsRealTemplateTypecheckRunnable(t *testing.T) {
	roots, err := fs.Glob(Templates, "*")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, root := range roots {
		data, err := fs.ReadFile(Templates, root+"/package.json")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !scriptsRunTsc(mustNode(t, data)) {
			continue
		}
		checked++
		out := rewritePkg(t, string(data))
		for _, want := range []string{`"typescript": "`, `"@types/node": "`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s runs tsc but the rewrite added no %s devDependency:\n%s", root, want, out)
			}
		}
		if strings.Contains(out, "workspace:") {
			t.Errorf("%s kept a workspace: spec:\n%s", root, out)
		}
	}
	if checked == 0 {
		t.Fatal("no shipped template runs tsc; the guard above is vacuous")
	}
}

func TestRewritePackageJSONKeepsRealTemplateTestRunnable(t *testing.T) {
	// Every shipped template that tests with vitest must end up runnable after
	// `smush init` outside the monorepo (AC-25).
	roots, err := fs.Glob(Templates, "*")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, root := range roots {
		data, err := fs.ReadFile(Templates, root+"/package.json")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if err := json.Unmarshal(data, &pkg); err != nil {
			t.Fatalf("%s: %v", root, err)
		}
		if !vitestWordRe.MatchString(pkg.Scripts["test"]) {
			continue
		}
		checked++
		out := rewritePkg(t, string(data))
		if !strings.Contains(out, `"vitest": "`) {
			t.Errorf("%s declares `test: %q` but the rewrite added no vitest devDependency:\n%s",
				root, pkg.Scripts["test"], out)
		}
		if strings.Contains(out, "workspace:") {
			t.Errorf("%s kept a workspace: spec:\n%s", root, out)
		}
	}
	if checked == 0 {
		t.Fatal("no shipped template declares a vitest test script; the guard above is vacuous")
	}
}
