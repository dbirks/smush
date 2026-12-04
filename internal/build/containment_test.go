package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// Helpers for the containment/identity tests: a minimal app project plus an
// "installed" node_modules package, written by the test rather than by pnpm.

// npmProject writes a script-kind app project whose entry imports imp.
func npmProject(t *testing.T, dir, imp string) string {
	t.Helper()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	write(t, dir, "smush.toml", `schema = 1
id = "com.example.npm"
name = "Npm"
entry = "src/main.ts"
entry_kind = "script"
targets = ["preview"]
`)
	write(t, dir, "src/main.ts", imp)
	write(t, dir, "pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    dependencies: {}\n\npackages: {}\n\nsnapshots: {}\n")
	return dir
}

// installPkg writes node_modules/<dirRel> as a real (non-symlinked) package
// directory with the given identity and one JS file.
func installPkg(t *testing.T, projectDir, dirRel, name, version, body string) {
	t.Helper()
	base := filepath.Join(projectDir, "node_modules", filepath.FromSlash(dirRel))
	write(t, base, "package.json", `{"name":`+quoteJSON(name)+`,"version":`+quoteJSON(version)+
		`,"main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	write(t, base, "index.js", body)
}

func quoteJSON(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

func bundleFails(t *testing.T, dir string) *httpx.Problem {
	t.Helper()
	p, err := LoadProject(dir)
	if err != nil {
		return asProblem(t, err)
	}
	_, err = Bundle(context.Background(), p, Options{Target: "preview"})
	if err == nil {
		t.Fatal("expected the build to fail")
	}
	return asProblem(t, err)
}

func bundleOK(t *testing.T, dir string, o Options) *Result {
	t.Helper()
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Bundle(context.Background(), p, o)
	if err != nil {
		t.Fatalf("build should succeed: %v", err)
	}
	return res
}

// TestBundleRejectsTransitiveDependencyEscape is M2-001's transitive case: a
// bundled dependency that imports a file outside the project must not smuggle
// that file's contents into the bundle.
func TestBundleRejectsTransitiveDependencyEscape(t *testing.T) {
	// node_modules/dep/index.js is two levels below the project root, so these
	// specifiers all land on <root>/outside.ts, outside the project directory.
	for _, imp := range []string{"../../../outside.ts", "../../../outside"} {
		t.Run(imp, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
			write(t, root, "outside.ts", "export default \"TOP-SECRET-OUTSIDE\";")
			installPkg(t, proj, "dep", "dep", "1.0.0", "export { default } from \""+imp+"\";\n")
			write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
			prob := bundleFails(t, proj)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, "import escapes project") || !strings.Contains(prob.Message, "outside the project") {
				t.Fatalf("message: %s", prob.Message)
			}
			if strings.Contains(prob.Message, "TOP-SECRET-OUTSIDE") || filepath.IsAbs(prob.Message) {
				t.Fatalf("message leaks content or host path: %s", prob.Message)
			}
		})
	}
}

// TestBundleRejectsTransitiveImportFromNestedDependency covers a dependency of a
// dependency: containment must hold for the whole import graph, not just the
// direct one.
func TestBundleRejectsTransitiveImportFromNestedDependency(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	write(t, root, "secret.js", "export default \"NESTED-SECRET\";")
	installPkg(t, proj, "dep", "dep", "1.0.0", "export { default } from \"inner\";\n")
	installPkg(t, proj, "inner", "inner", "1.0.0", "export { default } from \"../../../secret.js\";\n")
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0", "inner", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "import escapes project") {
		t.Fatalf("message: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "NESTED-SECRET") {
		t.Fatalf("leaked content: %s", prob.Message)
	}
}

// TestBundleRejectsSymlinkedDependencyPackage is the pnpm-shaped M2-001 case:
// the node_modules entry is a symlink whose real path is outside the project, so
// the identity check has to see the real directory, not the linked name.
func TestBundleRejectsSymlinkedDependencyPackage(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	// The real package lives outside the project and is reached through a
	// symlink inside node_modules, exactly like pnpm links store packages.
	outside := filepath.Join(root, "real-pkg")
	write(t, outside, "package.json", `{"name":"leftpad-lite","version":"1.0.0","main":"index.js","module":"index.js"}`)
	write(t, outside, "index.js", "export default \"SYMLINK-OUTSIDE-CONTENT\";")
	link := filepath.Join(proj, "node_modules", "leftpad-lite")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	prob := bundleFails(t, proj)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(strings.ToLower(prob.Message), "escapes project") &&
		!strings.Contains(prob.Message, "outside the project") {
		t.Fatalf("expected a containment rejection, got: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "SYMLINK-OUTSIDE-CONTENT") || strings.Contains(prob.Message, outside) {
		t.Fatalf("message leaks target content or path: %s", prob.Message)
	}
}

// TestBundleAllowsSymlinkedDependencyInsideProject is the pnpm-shaped
// counter-case: a symlink into node_modules/.pnpm (inside the project) is the
// normal layout and must keep building.
func TestBundleAllowsSymlinkedDependencyInsideProject(t *testing.T) {
	proj := npmProject(t, t.TempDir(), "import d from \"leftpad-lite\"; export default d;")
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	store := filepath.Join(proj, "node_modules", ".pnpm", "leftpad-lite@1.0.0", "node_modules", "leftpad-lite")
	write(t, store, "package.json", `{"name":"leftpad-lite","version":"1.0.0","main":"index.js","module":"index.js"}`)
	write(t, store, "index.js", "export default 42;\n")
	link := filepath.Join(proj, "node_modules", "leftpad-lite")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	res := bundleOK(t, proj, Options{Target: "preview"})
	if !strings.Contains(string(res.Bundle), "42") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBundleRejectsSymlinkedProjectDirEscape covers a symlinked *directory*
// inside the project: `src/lib -> ../outside`, imported as `./lib/leak`. The
// leaf does not exist until the symlink is followed, so the check has to fall
// back to the nearest existing ancestor (and the metafile post-check has to
// agree).
func TestBundleRejectsSymlinkedProjectDirEscape(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import x from \"./lib/leak\"; export default x;")
	outside := filepath.Join(root, "outside")
	write(t, outside, "leak.ts", "export default \"DIR-SYMLINK-SECRET\";")
	if err := os.Symlink(outside, filepath.Join(proj, "src", "lib")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "outside the project") {
		t.Fatalf("message: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "DIR-SYMLINK-SECRET") || strings.Contains(prob.Message, outside) {
		t.Fatalf("message leaks content or host path: %s", prob.Message)
	}
}

// TestInputEscapeCheckCoversTransitiveInputs checks the post-build layer
// directly: every metafile input is judged, not only the entry's own imports.
func TestInputEscapeCheckCoversTransitiveInputs(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "app")
	write(t, proj, "src/main.ts", "export default 1;")
	write(t, proj, "node_modules/dep/index.js", "export default 2;")
	write(t, root, "outside.ts", "export default 3;")
	write(t, filepath.Join(root, "pkgdir"), "index.js", "export default 4;")
	mf := &metafile{Inputs: map[string]metaInput{
		"src/main.ts":                             {Bytes: 1},
		"node_modules/dep/index.js":               {Bytes: 1},
		"../outside.ts":                           {Bytes: 1}, // relative escape
		filepath.Join(root, "pkgdir", "index.js"): {Bytes: 1}, // absolute escape
	}}
	diags := inputEscapeCheck(proj, "__smush_entry.ts", mf)
	if len(diags) != 2 {
		t.Fatalf("expected both escaping inputs to be reported: %+v", diags)
	}
	want := map[string]bool{"../outside.ts": false, "../pkgdir/index.js": false}
	for _, d := range diags {
		if filepath.IsAbs(d.File) {
			t.Fatalf("diagnostic carries a host path: %s", d.File)
		}
		if _, ok := want[d.File]; !ok {
			t.Fatalf("unexpected diagnostic for %s: %+v", d.File, diags)
		}
		want[d.File] = true
		if !strings.Contains(d.Text, "import escapes project") || !strings.Contains(d.Text, "outside the project") {
			t.Fatalf("text: %s", d.Text)
		}
	}
	for f, seen := range want {
		if !seen {
			t.Fatalf("missing diagnostic for %s: %+v", f, diags)
		}
	}
}

// TestInputEscapeCheckAllowsSDKKit covers the authorized SDK kit directory: it
// is inside the project, and a symlinked package that resolves into it stays
// authorized.
func TestInputEscapeCheckAllowsSDKKit(t *testing.T) {
	proj := t.TempDir()
	kit := filepath.Join(proj, "vendor", "smush-sdk", "sdk")
	write(t, kit, "index.js", "export default 1;")
	write(t, proj, "src/main.ts", "export default 1;")
	mf := &metafile{Inputs: map[string]metaInput{
		"src/main.ts":                      {Bytes: 1},
		"node_modules/@smush/sdk/index.js": {Bytes: 1},
	}}
	link := filepath.Join(proj, "node_modules", "@smush", "sdk")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err == nil {
		if err := os.Symlink(kit, link); err == nil {
			if got := inputEscapeCheck(proj, "__smush_entry.ts", mf); len(got) != 0 {
				t.Fatalf("SDK kit input rejected: %+v", got)
			}
			return
		}
	}
	// No symlink support: the kit directory itself is still authorized.
	mf.Inputs["vendor/smush-sdk/sdk/index.js"] = metaInput{Bytes: 1}
	if got := inputEscapeCheck(proj, "__smush_entry.ts", mf); len(got) != 0 {
		t.Fatalf("SDK kit input rejected: %+v", got)
	}
}

// lockWith renders a minimal v9 lockfile pinning the given name/version pairs.
func lockWith(nameVersion ...string) string {
	var sb strings.Builder
	sb.WriteString("lockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    dependencies: {}\n\npackages:\n")
	for i := 0; i+1 < len(nameVersion); i += 2 {
		name, version := nameVersion[i], nameVersion[i+1]
		sb.WriteString("  " + name + "@" + version + ":\n")
		sb.WriteString("    resolution: {integrity: sha512-fake==}\n")
	}
	sb.WriteString("\nsnapshots:\n")
	for i := 0; i+1 < len(nameVersion); i += 2 {
		sb.WriteString("  " + nameVersion[i] + "@" + nameVersion[i+1] + ":\n")
	}
	return sb.String()
}

// TestResolverHandsEsbuildTheVerifiedRealPath pins down the first containment
// layer: when an import reaches its file through a symlink, esbuild is given the
// real path it was checked against, so nothing is read through a link that was
// not verified.
func TestResolverHandsEsbuildTheVerifiedRealPath(t *testing.T) {
	proj := npmProject(t, t.TempDir(), "import x from \"./alias\";\n\nexport default x;\n")
	write(t, proj, "src/real.ts", "export default \"real-content\";")
	link := filepath.Join(proj, "src", "alias.ts")
	if err := os.Symlink(filepath.Join(proj, "src", "real.ts"), link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	res := bundleOK(t, proj, Options{Target: "preview"})
	seen := map[string]bool{}
	for _, in := range res.Inputs {
		seen[in.Path] = true
	}
	if !seen["src/real.ts"] {
		t.Fatalf("expected the verified real path in the metafile inputs, got %v", res.Inputs)
	}
	if seen["src/alias.ts"] {
		t.Fatalf("the unverified symlink path was used instead: %v", res.Inputs)
	}
	if !strings.Contains(string(res.Bundle), "real-content") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestPackageDirOfIgnoresNodeModulesCase is the RR-003 case-insensitive half:
// `Node_Modules/...` must still be attributed to a package directory, because on
// a case-insensitive filesystem that spelling is the installed content and would
// otherwise skip every node_modules policy check. The path keeps its original
// spelling so diagnostics name the file the build actually read.
func TestPackageDirOfIgnoresNodeModulesCase(t *testing.T) {
	cases := map[string]string{
		"Node_Modules/evil/index.js":                             "Node_Modules/evil",
		"src/Node_Modules/@Scope/Pkg/lib/x.js":                   "src/Node_Modules/@Scope/Pkg",
		"sub/NODE_MODULES/a/node_modules/b/lib/x.js":             "sub/NODE_MODULES/a/node_modules/b",
		"node_modules/.pnpm/dep@1.0.0/Node_Modules/dep/index.js": "node_modules/.pnpm/dep@1.0.0/Node_Modules/dep",
	}
	for in, want := range cases {
		got, ok := packageDirOf(in)
		if !ok || got != want {
			t.Errorf("packageDirOf(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"src/main.ts", "sub/Node_Modules", "node_modules", ""} {
		if got, ok := packageDirOf(in); ok {
			t.Errorf("packageDirOf(%q) = %q, true; want no package directory", in, got)
		}
	}
}

// TestInstalledPackageIDCanonicalizesDeniedName covers a denied package installed
// under another case: identity checks look deniedPackages up by its canonical
// lowercase key, so the installed identity must be reported under that key too
// (SDK-01, M2-002).
func TestInstalledPackageIDCanonicalizesDeniedName(t *testing.T) {
	proj := t.TempDir()
	for _, spelling := range []string{"@SMUSH/testing", "React-DOM", "REACT-NATIVE"} {
		installPkg(t, proj, strings.ToLower("case-variant"), spelling, "1.0.0", "export default 1;")
		id, err := installedPackageID(proj, "node_modules/case-variant")
		if err != nil {
			t.Fatalf("%s: %v", spelling, err)
		}
		if _, ok := deniedPackages[id.Name]; !ok {
			t.Fatalf("installed package reporting %q was not reported as a denied package (got %q)", spelling, id.Name)
		}
		if _, ok := deniedPackageName(id); !ok {
			t.Fatalf("deniedPackageName missed the case variant %q", spelling)
		}
		if err := os.RemoveAll(filepath.Join(proj, "node_modules", "case-variant")); err != nil {
			t.Fatal(err)
		}
	}
	// An ordinary package keeps the name it reports.
	installPkg(t, proj, "LeftPad-Lite", "LeftPad-Lite", "1.0.0", "export default 1;")
	id, err := installedPackageID(proj, "node_modules/LeftPad-Lite")
	if err != nil {
		t.Fatal(err)
	}
	if id.Name != "LeftPad-Lite" {
		t.Fatalf("non-denied name was rewritten: %q", id.Name)
	}
}
