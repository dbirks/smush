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

// M2-002, second half: package identity is provable from the lockfile and the
// installed manifest; package *contents* are only provable by re-resolving the
// lockfile in a directory the caller does not control. That is what the isolated
// build job does (InstallDeps), and VerifyFrozenInstall brings the same check to
// a local build — opt-in, because it needs pnpm and the store.

func TestVerifyFrozenInstallDisabledByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	dir := t.TempDir()
	t.Setenv("SMUSH_BUILD_FROZEN_INSTALL", "")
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
		t.Fatalf("disabled by default must be a no-op: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out.txt")); err == nil && strings.Contains(string(b), "CALLED") {
		t.Fatal("pnpm was invoked although SMUSH_BUILD_FROZEN_INSTALL is unset")
	}
	// The context form behaves the same.
	if err := VerifyFrozenInstallWithOptions(context.Background(), dir, FrozenInstallOptions{}); err != nil {
		t.Fatalf("disabled by default must be a no-op: %v", err)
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
	t.Setenv("SMUSH_BUILD_FROZEN_INSTALL", "1")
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
	t.Setenv("SMUSH_BUILD_FROZEN_INSTALL", "1")
	err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 30 * time.Second})
	if err == nil {
		t.Fatal("a failing frozen install must be reported")
	}
	if !strings.Contains(err.Error(), "lockfile not up to date") {
		t.Fatalf("error: %v", err)
	}
}
