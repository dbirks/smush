package build

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// Tests for docs/research/bundle-size.md §5.1 (minify), §5.2 (build-time size
// report) and §5.4 (production React must be the one that gets bundled).

// fakeRuntimeSource is a stand-in for @smush/runtime's guest installer: it
// exposes the host-facing boundary the bundle has to survive minification
// (ARCHITECTURE §6.1). Property names are what the host calls, so they are the
// thing property mangling would break.
const fakeRuntimeSource = `export function installGuest() {
  const receiveMessage = function receiveMessage(message) { return message; };
  const startApp = function startApp() { return undefined; };
  globalThis.__smushGuest = { receive: receiveMessage, start: startApp };
}
`

// runtimeProject writes a script-kind project that imports @smush/runtime, with
// a hand-written node_modules install and a lockfile pinning its identity, so
// the bundle carries the guest boundary without an SDK kit.
func runtimeProject(t *testing.T, dir string, body string) string {
	t.Helper()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.minify"
name = "Minify"
entry = "src/main.ts"
entry_kind = "script"
targets = ["watchos", "preview"]
`)
	write(t, dir, "package.json", `{"name":"minify","version":"0.0.0","dependencies":{"@smush/runtime":"0.1.0"}}`)
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      '@smush/runtime':
        specifier: 0.1.0
        version: 0.1.0

snapshots:

  '@smush/runtime@0.1.0':
    resolution: {integrity: sha512-fakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefake==}
`)
	write(t, dir, "src/main.ts", body)
	base := filepath.Join(dir, "node_modules", "@smush", "runtime")
	write(t, base, "package.json", `{"name":"@smush/runtime","version":"0.1.0","main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	write(t, base, "index.js", fakeRuntimeSource)
	return dir
}

const smallAppSource = `const counterState: { count: number } = { count: 0 };

export function increment(): number {
	counterState.count = counterState.count + 1;
	return counterState.count;
}

export default { increment };
`

// TestBundleMinifyShrinksAndKeepsBoundary covers §5.1: minification is a large
// win and must not damage the host boundary, because property mangling stays off.
func TestBundleMinifyShrinksAndKeepsBoundary(t *testing.T) {
	dir := runtimeProject(t, filepath.Join(t.TempDir(), "app"), smallAppSource)
	plain := mustBundle(t, dir, Options{Target: "watchos"})
	min := mustBundle(t, dir, Options{Target: "watchos", Minify: true})

	if min.Bytes >= plain.Bytes {
		t.Fatalf("minified %d bytes is not smaller than unminified %d bytes", min.Bytes, plain.Bytes)
	}
	if min.Bytes*100 > plain.Bytes*70 {
		t.Fatalf("minified bundle barely shrank: %d -> %d", plain.Bytes, min.Bytes)
	}
	for _, tc := range []struct {
		name string
		res  *Result
	}{{"plain", plain}, {"minified", min}} {
		bundle := string(tc.res.Bundle)
		for _, want := range []string{"globalThis.__smushApp", "__smushGuest", "receive", "start"} {
			if !strings.Contains(bundle, want) {
				t.Fatalf("%s bundle lost boundary name %q:\n%s", tc.name, want, bundle)
			}
		}
	}
	// Property mangling stays off: the minified guest object keeps its keys.
	if !regexp.MustCompile(`__smushGuest\s*=\s*\{[^}]*\breceive\b[^}]*\bstart\b`).Match(min.Bundle) {
		t.Fatalf("property mangling appears to be on:\n%s", min.Bundle)
	}
	// The minified result is still a single IIFE with the production define and
	// no leftover newlines from the source formatting.
	if strings.Contains(string(min.Bundle), "\n\tcounterState") {
		t.Fatalf("minified bundle kept source layout:\n%s", min.Bundle)
	}
	if !min.Size.Minified || plain.Size.Minified {
		t.Fatalf("size report minified flags: %v %v", plain.Size.Minified, min.Size.Minified)
	}
	if min.Size.Target != "watchos" || min.Size.LimitBytes != 2<<20 {
		t.Fatalf("size report target/limit: %+v", min.Size)
	}
}

// TestBundleSizeReportGroupsInputsByPackage covers §5.2: the report states total
// output bytes, the minified flag and per-package input bytes.
func TestBundleSizeReportGroupsInputsByPackage(t *testing.T) {
	dir := runtimeProject(t, filepath.Join(t.TempDir(), "app"), smallAppSource)
	res := mustBundle(t, dir, Options{Target: "watchos", Minify: true})

	rows := map[string]PackageBytes{}
	for _, row := range res.Size.Packages {
		rows[row.Package] = row
	}
	runtime, ok := rows["@smush/runtime"]
	if !ok || runtime.Bytes != len(fakeRuntimeSource) || runtime.Files != 1 {
		t.Fatalf("@smush/runtime row: %+v (want %d bytes)", runtime, len(fakeRuntimeSource))
	}
	project, ok := rows[ProjectInputs]
	if !ok || project.Bytes != len(smallAppSource) || project.Files != 1 {
		t.Fatalf("project row: %+v (want %d bytes)", project, len(smallAppSource))
	}
	if res.Size.Bytes != res.Bytes || res.Size.InputBytes != len(fakeRuntimeSource)+len(smallAppSource) {
		t.Fatalf("report totals: %+v", res.Size)
	}
	// Rows are sorted by contribution, largest first.
	for i := 1; i < len(res.Size.Packages); i++ {
		if res.Size.Packages[i-1].Bytes < res.Size.Packages[i].Bytes {
			t.Fatalf("rows not sorted by size: %+v", res.Size.Packages)
		}
	}
	// Small bundles stay quiet: no 50 % warning, nothing in the report to
	// complain about.
	if res.Size.Percent != percentOfLimit(res.Size.Bytes, res.Size.LimitBytes) {
		t.Fatalf("percent %d != %d", res.Size.Percent, percentOfLimit(res.Size.Bytes, res.Size.LimitBytes))
	}
	for _, w := range res.Warnings {
		if strings.Contains(w.Text, " of the ") {
			t.Fatalf("unexpected size warning: %+v", w)
		}
	}
	// The report survives a JSON round trip (the CLI prints it verbatim).
	encoded, err := json.Marshal(res.Size)
	if err != nil {
		t.Fatal(err)
	}
	var back SizeReport
	if err := json.Unmarshal(encoded, &back); err != nil {
		t.Fatal(err)
	}
	if back.Bytes != res.Size.Bytes || len(back.Packages) != len(res.Size.Packages) || back.Minified != res.Size.Minified {
		t.Fatalf("json round trip: %s", encoded)
	}
}

// TestBundleWarnsAtHalfTheLimit covers §5.2's early warning: a bundle over half
// of the target budget warns instead of failing, so growth is visible before the
// deploy-time wall.
func TestBundleWarnsAtHalfTheLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "big")
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.bigwarn"
name = "BigWarn"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
`)
	// ~1.5 MiB of unique string content: over half of the 2 MiB watch budget,
	// still under it.
	var sb strings.Builder
	sb.WriteString("const parts: string[] = [];\n")
	for i := 0; i < 20000; i++ {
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

	res := mustBundle(t, dir, Options{Target: "watchos"})
	if res.Size.Bytes*2 <= res.Size.LimitBytes {
		t.Fatalf("fixture not big enough to warn: %d of %d bytes", res.Size.Bytes, res.Size.LimitBytes)
	}
	want := fmt.Sprintf("bundle is %d%% of the watchos limit (%d of %d bytes)", res.Size.Percent, res.Size.Bytes, res.Size.LimitBytes)
	found := false
	for _, w := range res.Warnings {
		if w.Kind != "warning" {
			t.Fatalf("size entry must be a warning: %+v", w)
		}
		if w.Text == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings %v do not contain %q", res.Warnings, want)
	}
	// The same source under the 10 MiB phone budget is below half and stays quiet.
	phone := mustBundle(t, dir, Options{Target: "ios"})
	for _, w := range phone.Warnings {
		if strings.Contains(w.Text, " of the ") {
			t.Fatalf("unexpected size warning under the 10 MiB limit: %+v", w)
		}
	}
}

// TestBundleRejectsDevelopmentReactInput covers §5.4: React and react-reconciler
// ship paired builds and picking the development one is a size and behaviour bug.
func TestBundleRejectsDevelopmentReactInput(t *testing.T) {
	dir := runtimeProject(t, filepath.Join(t.TempDir(), "app"), smallAppSource)
	// A stand-in for react's development build: the package main entry resolves
	// to index.development.js, exactly like react/cjs/react.development.js.
	base := filepath.Join(dir, "node_modules", "devreact")
	write(t, base, "package.json", `{"name":"devreact","version":"1.0.0","main":"index.development.js","module":"index.development.js","exports":{".":"./index.development.js"}}`)
	write(t, base, "index.development.js", "export const flag = true;\n")
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies: {}

snapshots:

  '@smush/runtime@0.1.0':
    resolution: {integrity: sha512-fakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefake==}

  devreact@1.0.0:
    resolution: {integrity: sha512-fakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefake==}
`)
	write(t, dir, "package.json", `{"name":"minify","version":"0.0.0","dependencies":{"@smush/runtime":"0.1.0","devreact":"1.0.0"}}`)
	write(t, dir, "src/main.ts", "import { flag } from \"devreact\";\nexport default flag;\n")

	prob := asProblem(t, func() error {
		p, err := LoadProject(dir)
		if err != nil {
			return err
		}
		_, err = Bundle(context.Background(), p, Options{Target: "watchos", Minify: true})
		return err
	}())
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(prob.Message, "development") || !strings.Contains(prob.Message, "index.development.js") {
		t.Fatalf("message: %s", prob.Message)
	}
	ds := diagsOf(t, prob)
	if len(ds) == 0 || !strings.Contains(ds[0].File, ".development.js") {
		t.Fatalf("diagnostics: %+v", ds)
	}
}

// TestBundleWarnsOnNodeEnvOverride covers the second half of §5.4: an app that
// reassigns process.env.NODE_ENV can undo the production define.
func TestBundleWarnsOnNodeEnvOverride(t *testing.T) {
	dir := runtimeProject(t, filepath.Join(t.TempDir(), "app"),
		"process.env.NODE_ENV = \"development\";\nexport default 1;\n")
	res := mustBundle(t, dir, Options{Target: "watchos"})
	found := false
	for _, w := range res.Warnings {
		if w.Kind == "warning" && strings.Contains(w.Text, "process.env.NODE_ENV") {
			found = true
			if w.File != "src/main.ts" || w.Line != 1 {
				t.Fatalf("warning location: %+v", w)
			}
		}
	}
	if !found {
		t.Fatalf("warnings %v lack the NODE_ENV override warning", res.Warnings)
	}
}

// TestBundleKeepsProductionReactDefine guards the define itself: without it the
// same app bundles the development React build (research §2).
func TestBundleKeepsProductionReactDefine(t *testing.T) {
	src, err := os.ReadFile("bundle.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `Define:      map[string]string{"process.env.NODE_ENV": "\"production\""}`) {
		t.Fatal("bundle.go must keep the explicit production NODE_ENV define (§5.4)")
	}
}
