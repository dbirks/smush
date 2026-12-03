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

func TestCheckDepsGitDep(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"left-pad":"git+https://git.example.com/x/left-pad.git"}}`)
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "git dependencies are not allowed") {
		t.Fatalf("report: %+v", rep)
	}
}

func TestCheckDepsURLDep(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"evil":"https://evil.example.com/evil.tgz"}}`)
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "URL spec") {
		t.Fatalf("report: %+v", rep)
	}
}

func TestCheckDepsFileEscape(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "proj")
	write(t, proj, "package.json", `{"dependencies":{"neighbor":"file:../neighbor"}}`)
	rep, err := CheckDeps(proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "escapes the project") {
		t.Fatalf("report: %+v", rep)
	}
	// A file: dep inside the project is fine.
	write(t, proj, "vendor/pkg/package.json", `{"name":"pkg"}`)
	write(t, proj, "package.json", `{"dependencies":{"vendor":"file:vendor/pkg"}}`)
	rep, err = CheckDeps(proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
}

func TestCheckDepsCustomRegistry(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"a":"1.0.0"}}`)
	write(t, dir, ".npmrc", "registry=https://npm.corp.example/\n")
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "custom registry") {
		t.Fatalf("report: %+v", rep)
	}
	// The approved registry is fine.
	write(t, dir, ".npmrc", "registry=https://registry.npmjs.org/\n")
	rep, err = CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
}

func TestCheckDepsRequiresBuild(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"nativeish":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      nativeish:
        specifier: 1.0.0
        version: 1.0.0

snapshots:

  nativeish@1.0.0:
    resolution: {integrity: sha512-fake==}
    requiresBuild: true
`)
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "nativeish") ||
		!strings.Contains(rep.Rejected[0].Text, "requires build scripts") {
		t.Fatalf("report: %+v", rep)
	}
}

func TestCheckDepsClean(t *testing.T) {
	rep, err := CheckDeps(fixture(t, "fake-pkg-locked"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
	if len(rep.Packages) != 0 {
		t.Fatalf("unexpected packages (fixture has no package.json): %v", rep.Packages)
	}
}

func TestInstallDepsMinimalEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"a":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	fake := filepath.Join(dir, "fake-pnpm.sh")
	script := "#!/bin/sh\necho \"ARGS $*\"\nenv\nexit 7\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NPM_TOKEN", "SUPERSEKRET-TOKEN")

	rep, err := InstallDeps(context.Background(), dir, DepsOptions{
		Locked: true, PnpmPath: fake, Timeout: 30 * time.Second,
	})
	// The fake pnpm exits 7, so we expect a failure carrying its env output.
	if err == nil {
		t.Fatal("expected failure from fake pnpm")
	}
	prob := asProblem(t, err)
	if prob.Code != httpx.CodeInternal {
		t.Fatalf("code: %s", prob.Code)
	}
	// AllowNetwork is false, so the install must be offline (M1-R-005).
	if !strings.Contains(prob.Message, "ARGS install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false --offline") {
		t.Fatalf("wrong args: %s", prob.Message)
	}
	if strings.Contains(prob.Message, "SUPERSEKRET-TOKEN") {
		t.Fatal("NPM_TOKEN leaked into the install environment")
	}
	if !strings.Contains(prob.Message, "HOME=") {
		t.Fatal("expected HOME in environment")
	}
	// The temp HOME must be a fresh dir, not the user's real home.
	homeLine := ""
	for _, line := range strings.Split(prob.Message, "\n") {
		if strings.HasPrefix(line, "HOME=") {
			homeLine = strings.TrimPrefix(line, "HOME=")
		}
	}
	if homeLine == "" || homeLine == os.Getenv("HOME") {
		t.Fatalf("HOME not isolated: %q", homeLine)
	}
	if rep == nil {
		t.Fatal("expected a report even on failure")
	}
	if len(rep.Command) != 6 || rep.Command[0] != fake || rep.Command[5] != "--offline" {
		t.Fatalf("command: %v", rep.Command)
	}
}

func TestInstallDepsRejectsBadPolicyFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"evil":"git+https://x.example/evil.git"}}`)
	fake := filepath.Join(dir, "fake-pnpm.sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := InstallDeps(context.Background(), dir, DepsOptions{PnpmPath: fake, Timeout: time.Minute})
	if err == nil {
		t.Fatal("expected INVALID_ARGUMENT")
	}
	prob := asProblem(t, err)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", prob.Code)
	}
	if rep == nil || len(rep.Rejected) != 1 {
		t.Fatalf("report: %+v", rep)
	}
}
