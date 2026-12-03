package build

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func mustBundle(t *testing.T, dir string, o Options) *Result {
	t.Helper()
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Bundle(context.Background(), p, o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestBundleDeterministic(t *testing.T) {
	dir := fixture(t, "hello-script")
	a := mustBundle(t, dir, Options{Target: "preview"})
	b := mustBundle(t, dir, Options{Target: "preview"})
	if string(a.Bundle) != string(b.Bundle) {
		t.Fatal("two builds produced different bytes")
	}
	if Sha256(a.Bundle) != Sha256(b.Bundle) {
		t.Fatal("sha mismatch")
	}
	if a.Metafile != b.Metafile {
		t.Fatal("metafile differs")
	}
	if !strings.Contains(string(a.Bundle), "__smushApp") {
		t.Fatalf("bundle missing bootstrap:\n%s", a.Bundle)
	}
	if !strings.Contains(string(a.Bundle), "hello ") {
		t.Fatal("bundle missing app code")
	}
	if a.Bytes != len(a.Bundle) {
		t.Fatalf("Bytes=%d len=%d", a.Bytes, len(a.Bundle))
	}
	// Inputs list project files with project-relative paths.
	if len(a.Inputs) != 2 {
		t.Fatalf("inputs: %+v", a.Inputs)
	}
	seen := map[string]bool{}
	for _, in := range a.Inputs {
		seen[in.Path] = true
		if filepath.IsAbs(in.Path) || strings.Contains(in.Path, "..") {
			t.Fatalf("input path not project-relative: %s", in.Path)
		}
	}
	if !seen["src/main.ts"] || !seen["src/util.ts"] {
		t.Fatalf("inputs: %+v", a.Inputs)
	}
	// Absolute project dir (which varies between CI runs) must not leak in.
	for _, in := range a.Inputs {
		if strings.HasPrefix(in.Path, "/") {
			t.Fatalf("absolute input: %s", in.Path)
		}
	}
	// Source map support.
	c := mustBundle(t, dir, Options{Target: "preview", SourceMap: true})
	if len(c.SourceMap) == 0 {
		t.Fatal("expected source map")
	}
	if !strings.Contains(string(c.SourceMap), "src/main.ts") {
		t.Fatalf("source map sources not relative: %s", c.SourceMap)
	}
}

func TestBundleRejectsNodeBuiltin(t *testing.T) {
	for _, name := range []string{"uses-fs", "uses-fs-node"} {
		p := asProblem(t, mustFail(t, name))
		if p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("%s: code %s", name, p.Code)
		}
		ds := diagsOf(t, p)
		found := false
		for _, d := range ds {
			if strings.Contains(d.Text, `is a Node.js builtin and is not available in Smush apps`) {
				found = true
				if !strings.Contains(d.Text, "Use storage/files from @smush/sdk instead") {
					t.Errorf("%s: message not actionable: %s", name, d.Text)
				}
				if d.File == "" || d.Line < 1 {
					t.Errorf("%s: diagnostic missing file/line: %+v", name, d)
				}
			}
		}
		if !found {
			t.Errorf("%s: no builtin rejection diagnostic in %+v", name, ds)
		}
	}
}

func mustFail(t *testing.T, fixtureName string) error {
	t.Helper()
	p, err := LoadProject(fixture(t, fixtureName))
	if err != nil {
		return err
	}
	_, err = Bundle(context.Background(), p, Options{Target: "preview"})
	return err
}

func TestBundleRejectsDynamicImport(t *testing.T) {
	p := asProblem(t, mustFail(t, "dynamic-import"))
	if p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", p.Code)
	}
	if !strings.Contains(p.Message, "dynamic import") && !strings.Contains(p.Message, "import(") {
		t.Fatalf("message: %s", p.Message)
	}
}

func TestBundleEvalWarning(t *testing.T) {
	res := mustBundle(t, fixture(t, "uses-eval"), Options{Target: "preview"})
	found := false
	for _, d := range res.Warnings {
		if d.Kind == "warning" && strings.Contains(d.Text, "eval()") && d.File == "src/main.ts" && d.Line > 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected eval warning, got %+v", res.Warnings)
	}
}

func TestBundleSizeLimit(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.big"
name = "Big"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
`)
	// ~3 MiB of unique string content (no dedupe).
	var sb strings.Builder
	sb.WriteString("const parts: string[] = [];\n")
	for i := 0; i < 60000; i++ {
		sb.WriteString("parts.push(\"chunk-")
		sb.WriteString(strings.Repeat("x", 40))
		sb.WriteString(strings.Repeat("y", 8))
		sb.WriteString("-")
		sb.WriteByte(byte('a' + i%26))
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\");\n")
	}
	sb.WriteString("export default parts.join(\"\");\n")
	write(t, dir, "src/main.ts", sb.String())

	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	prob := asProblem(t, func() error { _, e := Bundle(context.Background(), p, Options{Target: "watchos"}); return e }())
	if prob.Code != httpx.CodeQuota {
		t.Fatalf("want QUOTA, got %s: %s", prob.Code, prob.Message)
	}
	// Same source under the 10 MiB preview limit builds.
	res, err := Bundle(context.Background(), p, Options{Target: "preview"})
	if err != nil {
		t.Fatalf("preview build should pass: %v", err)
	}
	if res.Bytes <= 2<<20 {
		t.Fatalf("fixture not big enough: %d bytes", res.Bytes)
	}
}

func TestBundleBackend(t *testing.T) {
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
	// No backend entry → invalid.
	p.Manifest.Backend = nil
	if _, err := BundleBackend(context.Background(), p, Options{Target: "preview"}); err == nil {
		t.Fatal("expected error without backend entry")
	} else if asProblem(t, err).Code != httpx.CodeInvalidArgument {
		t.Fatal("expected INVALID_ARGUMENT")
	}
}

func writeNodeModules(t *testing.T, dir string) {
	t.Helper()
	base := filepath.Join(dir, "node_modules", "leftpad-lite")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, base, "package.json", `{"name":"leftpad-lite","version":"1.0.0","main":"index.mjs","module":"index.mjs"}`)
	write(t, base, "index.mjs", "export default function leftpad(s, n) { let o = String(s); while (o.length < n) o = ' ' + o; return o; }\n")
}

func TestBundleRejectsPackageNotInLockfile(t *testing.T) {
	// node_modules are created at test time (repo .gitignore excludes them).
	dir := filepath.Join(t.TempDir(), "proj")
	copyTree(t, fixture(t, "fake-pkg"), dir)
	writeNodeModules(t, dir)
	prob := asProblem(t, func() error {
		p, err := LoadProject(dir)
		if err != nil {
			return err
		}
		_, err = Bundle(context.Background(), p, Options{Target: "preview"})
		return err
	}())
	ds := diagsOf(t, prob)
	found := false
	for _, d := range ds {
		if strings.Contains(d.Text, "leftpad-lite is not in pnpm-lock.yaml") && strings.Contains(d.Text, "smush deps install") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected lockfile rejection, got %+v", ds)
	}
}

func TestBundleAllowsLockedPackage(t *testing.T) {
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	dir := filepath.Join(t.TempDir(), "proj")
	copyTree(t, fixture(t, "fake-pkg-locked"), dir)
	writeNodeModules(t, dir)
	res := mustBundle(t, dir, Options{Target: "preview"})
	found := false
	for _, in := range res.Inputs {
		if in.Package == "leftpad-lite" && in.Bytes > 0 && strings.Contains(in.Path, "node_modules") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected leftpad-lite input, got %+v", res.Inputs)
	}
	if !strings.Contains(string(res.Bundle), "leftpad") {
		t.Fatal("package not bundled")
	}
}

func TestBundleRejectsDeniedPackages(t *testing.T) {
	for _, name := range []string{"react-dom", "react-native"} {
		dir := t.TempDir()
		write(t, dir, "smush.toml", `schema = 1
id = "com.example.denied"
name = "Denied"
entry = "src/main.ts"
entry_kind = "react"
targets = ["preview"]
`)
		write(t, dir, "src/main.ts", "import { render } from \""+name+"\"; export default render;\n")
		p, err := LoadProject(dir)
		if err != nil {
			t.Fatal(err)
		}
		prob := asProblem(t, func() error { _, e := Bundle(context.Background(), p, Options{Target: "preview"}); return e }())
		if !strings.Contains(prob.Message, name) && !containsDiag(diagsOf(t, prob), name) {
			t.Fatalf("%s not rejected: %s", name, prob.Message)
		}
	}
}

func containsDiag(ds []Diagnostic, sub string) bool {
	for _, d := range ds {
		if strings.Contains(d.Text, sub) {
			return true
		}
	}
	return false
}
