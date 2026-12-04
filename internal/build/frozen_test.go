package build

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Verify the offline install comparison and explicit opt-out.

func TestVerifyFrozenInstallExplicitOptOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	dir := t.TempDir()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	write(t, dir, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	write(t, dir, "node_modules/dep/index.js", "export default 1;")
	fake := filepath.Join(dir, "fake-pnpm.sh")
	write(t, dir, "out.txt", "")
	script := "#!/bin/sh\necho CALLED > \"" + filepath.Join(dir, "out.txt") + "\"\nexit 9\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_BUILD_PNPM", fake)
	if err := VerifyFrozenInstall(dir); err != nil {
		t.Fatalf("explicit opt-out must be a no-op: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out.txt")); err == nil && strings.Contains(string(b), "CALLED") {
		t.Fatal("pnpm was invoked despite opt-out")
	}
	// The context form behaves the same.
	if err := VerifyFrozenInstallWithOptions(context.Background(), dir, FrozenInstallOptions{}); err != nil {
		t.Fatalf("explicit opt-out must be a no-op: %v", err)
	}
}

func TestVerifyFrozenInstallComparesAgainstCleanInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	// Trusted content the fake pnpm "installs" from the store.
	stage := t.TempDir()
	// Identical to what installPkg writes, so the second run has nothing to flag.
	write(t, stage, "package.json", `{"name":"dep","version":"1.0.0","main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	write(t, stage, "index.js", "export default \"CLEAN-STORE-CONTENT\";\n")

	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	// The project's installed copy differs from the store copy: a substituted or
	// edited package directory.
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default \"TAMPERED\";")

	log := filepath.Join(stage, "pnpm.log")
	fake := filepath.Join(proj, "fake-pnpm.sh")
	script := "#!/bin/sh\n" +
		"echo \"ARGS $*\" >> \"" + log + "\"\n" +
		"test -d node_modules && echo HAS_NODE_MODULES >> \"" + log + "\"\n" +
		"pwd | grep -q \"" + proj + "\" && echo SAW_PROJECT_DIR >> \"" + log + "\"\n" +
		"mkdir -p node_modules/dep\n" +
		"cp \"" + filepath.Join(stage, "package.json") + "\" node_modules/dep/package.json\n" +
		"cp \"" + filepath.Join(stage, "index.js") + "\" node_modules/dep/index.js\n" +
		"exit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	err := VerifyFrozenInstallWithOptions(ctx, proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 30 * time.Second})
	if err == nil {
		t.Fatal("expected a content mismatch against the frozen install")
	}
	prob := asProblem(t, err)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(prob.Message, "node_modules/dep") || !strings.Contains(prob.Message, "frozen install") {
		t.Fatalf("message: %s", prob.Message)
	}
	ds := diagsOf(t, prob)
	if len(ds) != 1 || ds[0].File != "node_modules/dep" {
		t.Fatalf("diagnostics should name the offending package directory: %+v", ds)
	}
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default \"CLEAN-STORE-CONTENT\";\n")
	if err := VerifyFrozenInstallWithOptions(ctx, proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 30 * time.Second}); err != nil {
		t.Fatalf("matching content should verify: %v", err)
	}
	// What the fake pnpm saw proves the install ran frozen, script-less and
	// offline, in a copy that carried neither the project's node_modules nor any
	// other part of the project directory.
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("fake pnpm did not run: %v", err)
	}
	seen := string(raw)
	if !strings.Contains(seen, "--frozen-lockfile") || !strings.Contains(seen, "--ignore-scripts") ||
		!strings.Contains(seen, "--offline") {
		t.Fatalf("frozen/script-less/offline flags missing: %s", seen)
	}
	if strings.Contains(seen, "HAS_NODE_MODULES") {
		t.Fatal("the verification copy must not carry the project's node_modules")
	}
	if strings.Contains(seen, "SAW_PROJECT_DIR") {
		t.Fatal("the verification install ran inside the project directory")
	}
}

func TestVerifyFrozenInstallReportsFailedInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default 1;")
	fake := filepath.Join(proj, "fake-pnpm.sh")
	script := "#!/bin/sh\necho \"lockfile not up to date\" >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 30 * time.Second})
	if err == nil {
		t.Fatal("a failing frozen install must be reported")
	}
	if !strings.Contains(err.Error(), "lockfile not up to date") {
		t.Fatalf("error: %v", err)
	}
}

func TestBundleRejectsTamperedRegistryPackageByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	stage := t.TempDir()
	installPkg(t, stage, "dep", "dep", "1.0.0", "export default 'clean';")
	proj := npmProject(t, t.TempDir(), "import x from 'dep'; export default x;")
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default 'tampered';")
	fake := filepath.Join(t.TempDir(), "pnpm")
	script := "#!/bin/sh\nmkdir -p node_modules/dep\ncp '" + filepath.Join(stage, "node_modules/dep") + "/" + "'* node_modules/dep/\n"
	if err := os.WriteFile(fake, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_BUILD_PNPM", fake)
	p := bundleFails(t, proj)
	if !strings.Contains(p.Message, "installed contents differ") {
		t.Fatal(p.Message)
	}
}

func TestFrozenCompareFollowsPackageSymlink(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, root := range []string{a, b} {
		write(t, root, "packages/dep/package.json", `{"name":"dep","version":"1.0.0"}`)
		write(t, root, "packages/dep/index.js", "clean")
		if err := os.MkdirAll(filepath.Join(root, "node_modules"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../packages/dep", filepath.Join(root, "node_modules/dep")); err != nil {
			t.Fatal(err)
		}
	}
	if d := frozenInstallCompare(a, b); len(d) != 0 {
		t.Fatalf("identical: %+v", d)
	}
	write(t, a, "packages/dep/index.js", "tampered")
	if d := frozenInstallCompare(a, b); len(d) == 0 {
		t.Fatal("symlinked package tampering not detected")
	}
}

// TestVerifyFrozenInstallFlagsExtraPackageNotInLockfile is the RR-003 / M2-002
// extra-package case: node_modules carries a package directory that
// pnpm-lock.yaml never mentions. It is not even imported here — the content
// comparison alone has to flag it, because a frozen install of the lockfile does
// not produce it.
func TestVerifyFrozenInstallFlagsExtraPackageNotInLockfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	// Trusted store content: the fake pnpm installs exactly this for `dep`.
	stage := t.TempDir()
	installPkg(t, stage, "dep", "dep", "1.0.0", "export default 'clean';")

	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default 'clean';")
	// The extra package: present on disk, absent from the lockfile.
	installPkg(t, proj, "extra", "extra", "9.9.9", "export default 'smuggled';")

	log := filepath.Join(root, "pnpm.log")
	fake := filepath.Join(proj, "fake-pnpm.sh")
	script := "#!/bin/sh\n" +
		"echo \"ARGS $*\" >> \"" + log + "\"\n" +
		"mkdir -p node_modules/dep\n" +
		"cp \"" + filepath.Join(stage, "node_modules/dep") + "/" + "\"* node_modules/dep/\n" +
		"exit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")

	err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake})
	if err == nil {
		t.Fatal("an extra package directory the lockfile does not produce must be flagged")
	}
	prob := asProblem(t, err)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(prob.Message, "node_modules/extra") || !strings.Contains(prob.Message, "frozen install") {
		t.Fatalf("message must name the extra package directory: %s", prob.Message)
	}
	ds := diagsOf(t, prob)
	if len(ds) != 1 || ds[0].File != "node_modules/extra" {
		t.Fatalf("only the extra package should be reported: %+v", ds)
	}
	// Without the extra directory the same project verifies, so the rejection is
	// about the extra package and not about the comparison itself.
	if err := os.RemoveAll(filepath.Join(proj, "node_modules", "extra")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake}); err != nil {
		t.Fatalf("project without the extra package should verify: %v", err)
	}
}

// writePkgDir writes a package directory at an arbitrary project-relative path
// (installPkg only ever writes below the root node_modules).
func writePkgDir(t *testing.T, projectDir, relDir, name, version, body string) {
	t.Helper()
	base := filepath.Join(projectDir, filepath.FromSlash(relDir))
	write(t, base, "package.json", `{"name":`+quoteJSON(name)+`,"version":`+quoteJSON(version)+
		`,"main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	write(t, base, "index.js", body)
}

// TestVerifyFrozenInstallRejectsNestedNodeModules covers the RR-003 bypass where
// a node_modules directory below the project root (which node-style resolution,
// and therefore esbuild, resolves through) is never compared: verification
// refuses the build instead, whether or not a root node_modules exists, and even
// under the SMUSH_BUILD_SKIP_FROZEN_INSTALL opt-out (the opt-out skips the
// comparison, it does not make an unverifiable layout verifiable).
func TestVerifyFrozenInstallRejectsNestedNodeModules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rootInstalled bool
		nested        string
	}{
		{"nested beside a root install", true, "sub/node_modules"},
		{"nested with no root node_modules", false, "sub/node_modules"},
		{"deeply nested", false, "a/b/c/node_modules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
			write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
			write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
			if tc.rootInstalled {
				installPkg(t, proj, "dep", "dep", "1.0.0", "export default 1;")
			}
			// installPkg always writes below the root node_modules, so the nested
			// package directory is written directly.
			writePkgDir(t, proj, tc.nested+"/evil", "evil", "1.0.0", "export default \"SMUGGLED\";")

			log := filepath.Join(root, "pnpm.log")
			fake := filepath.Join(proj, "fake-pnpm.sh")
			script := "#!/bin/sh\necho RUN >> \"" + log + "\"\nexit 0\n"
			if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			// npmProject leaves SMUSH_BUILD_SKIP_FROZEN_INSTALL=1 set: the layout
			// refusal must fire even then.
			err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake})
			if err == nil {
				t.Fatalf("nested %s must refuse the build", tc.nested)
			}
			prob := asProblem(t, err)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, tc.nested) {
				t.Fatalf("message must name the offending directory: %s", prob.Message)
			}
			if strings.Contains(prob.Message, "SMUGGLED") {
				t.Fatalf("message leaks package content: %s", prob.Message)
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Fatal("an unverifiable layout must be refused before pnpm is invoked")
			}
		})
	}
}

// TestVerifyFrozenInstallRejectsCaseVariantNodeModulesDir is the macOS/Windows
// half of RR-003: `Node_Modules` is the install directory on a case-insensitive
// filesystem, but every case-sensitive policy check would treat its content as
// ordinary project source, so the build is refused on any filesystem.
func TestVerifyFrozenInstallRejectsCaseVariantNodeModulesDir(t *testing.T) {
	for _, name := range []string{"Node_Modules", "NODE_MODULES", "sub/Node_Modules"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
			write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
			write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
			writePkgDir(t, proj, name+"/dep", "dep", "1.0.0", "export default 1;")
			err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: "/nonexistent/pnpm"})
			if err == nil {
				t.Fatalf("%s must refuse the build", name)
			}
			prob := asProblem(t, err)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, name) {
				t.Fatalf("message must name the offending directory as spelled: %s", prob.Message)
			}
		})
	}
}

// TestCheckNodeModulesLayoutMatchesPnpmLayout pins the other side of the policy:
// pnpm's own layout is full of nested node_modules directories *inside* the root
// one, and must stay acceptable, as must an absent root node_modules.
func TestCheckNodeModulesLayoutMatchesPnpmLayout(t *testing.T) {
	ok := []struct {
		name  string
		files []string
	}{
		{"plain install", []string{"node_modules/dep/index.js"}},
		{"pnpm store layout", []string{
			"node_modules/.pnpm/dep@1.0.0/node_modules/dep/index.js",
			"node_modules/.pnpm/inner@1.0.0/node_modules/inner/index.js",
			"node_modules/.pnpm/inner@1.0.0/node_modules/.bin/inner"}},
		{"scoped packages", []string{"node_modules/@smush/sdk/index.js"}},
		{"no install at all", []string{"src/main.ts"}},
	}
	for _, tc := range ok {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				write(t, dir, f, "export default 1;")
			}
			if err := checkNodeModulesLayout(dir); err != nil {
				t.Fatalf("acceptable layout refused: %v", err)
			}
		})
	}
	bad := []string{"sub/node_modules/dep/index.js", "Node_Modules/dep/index.js", "a/b/Node_Modules/dep/index.js"}
	for _, f := range bad {
		t.Run("refuse "+f, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, f, "export default 1;")
			write(t, dir, "node_modules/.gitignore", "")
			if err := checkNodeModulesLayout(dir); err == nil {
				t.Fatalf("%s accepted", f)
			}
		})
	}
	// A missing project directory is for the caller to report, not a layout error.
	if err := checkNodeModulesLayout(filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Fatalf("missing project directory: %v", err)
	}
}

// TestBundleRejectsCaseVariantNodeModulesImport is the end-to-end form of the
// case-insensitive bypass: the import path is spelled `Node_Modules/...`, so a
// case-sensitive metafile attribution check would not see it as package content
// at all (M2-002 / RR-003).
func TestBundleRejectsCaseVariantNodeModulesImport(t *testing.T) {
	proj := npmProject(t, t.TempDir(), "import x from \"./Node_Modules/evil/index.js\"; export default x;")
	write(t, proj, "Node_Modules/evil/package.json", `{"name":"evil","version":"1.0.0","main":"index.js"}`)
	write(t, proj, "Node_Modules/evil/index.js", "export default \"CASE-VARIANT-BYPASS\";")
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	prob := bundleFails(t, proj)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
	}
	if !strings.Contains(strings.ToLower(prob.Message), "node_modules") {
		t.Fatalf("message: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "CASE-VARIANT-BYPASS") {
		t.Fatalf("message leaks package content: %s", prob.Message)
	}
}

// TestCopyProjectForVerificationSkipsCaseVariantNodeModules: the trusted copy must
// not carry installed content spelled with another case either.
func TestCopyProjectForVerificationSkipsCaseVariantNodeModules(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	write(t, dir, "Node_Modules/dep/index.js", "export default 1;")
	write(t, dir, "node_modules/dep/index.js", "export default 1;")
	write(t, dir, ".GIT/HEAD", "ref: refs/heads/main")
	copied, err := copyProjectForVerification(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(copied)
	for _, rel := range []string{"Node_Modules", "node_modules", ".GIT", ".git"} {
		if _, err := os.Stat(filepath.Join(copied, rel)); err == nil {
			t.Fatalf("%s was copied into the trusted verification copy", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(copied, "pnpm-lock.yaml")); err != nil {
		t.Fatalf("the lockfile must be copied: %v", err)
	}
}
