package build

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// AC-29 gap (RR-003/M2-002): SMUSH_BUILD_SKIP_FROZEN_INSTALL=1 is an explicit
// opt-out of the installed-package content comparison, but it must never pass
// silently. Every build that ran with the bypass has to carry an explicit
// warning so the skip is visible in CLI/CI output.

func TestFrozenInstallBypassEmitsWarning(t *testing.T) {
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	res := mustBundle(t, fixture(t, "hello-script"), Options{Target: "preview"})
	found := false
	for _, d := range res.Warnings {
		if d.Kind == "warning" &&
			strings.Contains(d.Text, "SMUSH_BUILD_SKIP_FROZEN_INSTALL=1") &&
			strings.Contains(d.Text, "disabled") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a SMUSH_BUILD_SKIP_FROZEN_INSTALL bypass warning, got %+v", res.Warnings)
	}
}

func TestFrozenInstallNoWarningWithoutBypass(t *testing.T) {
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	res := mustBundle(t, fixture(t, "hello-script"), Options{Target: "preview"})
	for _, d := range res.Warnings {
		if strings.Contains(d.Text, "SMUSH_BUILD_SKIP_FROZEN_INSTALL") {
			t.Fatalf("unexpected bypass warning with the opt-out unset: %+v", res.Warnings)
		}
	}
}

// TestFrozenInstallBypassValueMustBeExactlyOne pins that only the literal "1"
// disables verification; a stray SMUSH_BUILD_SKIP_FROZEN_INSTALL=true (or any
// other value) must still run the frozen-install check, so a mistyped bypass
// cannot silently weaken the build.
func TestFrozenInstallBypassValueMustBeExactlyOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	// Trusted content the fake pnpm "installs" from the store.
	stage := t.TempDir()
	write(t, stage, "package.json", `{"name":"dep","version":"1.0.0","main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	write(t, stage, "index.js", "export default \"CLEAN\";\n")

	root := t.TempDir()
	proj := npmProject(t, root, "import d from \"dep\"; export default d;")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	// The installed copy differs from what a clean frozen install produces.
	installPkg(t, proj, "dep", "dep", "1.0.0", "export default \"TAMPERED\";")

	fake := filepath.Join(proj, "fake-pnpm.sh")
	script := "#!/bin/sh\n" +
		"mkdir -p node_modules/dep\n" +
		"cp \"" + filepath.Join(stage, "package.json") + "\" node_modules/dep/package.json\n" +
		"cp \"" + filepath.Join(stage, "index.js") + "\" node_modules/dep/index.js\n" +
		"exit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	opts := FrozenInstallOptions{PnpmPath: fake}

	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "true")
	if err := VerifyFrozenInstallWithOptions(ctx, proj, opts); err == nil {
		t.Fatal("SMUSH_BUILD_SKIP_FROZEN_INSTALL=true must not bypass the frozen install check")
	}
	// The exact opt-out value still bypasses (the emitted warning is covered by
	// TestFrozenInstallBypassEmitsWarning).
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	if err := VerifyFrozenInstallWithOptions(ctx, proj, opts); err != nil {
		t.Fatalf("explicit opt-out must be a no-op: %v", err)
	}
}
