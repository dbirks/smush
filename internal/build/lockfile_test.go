package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestLockfilePackagesRealRepoLockfile parses a real pnpm-lock.yaml (a copy of
// this repository's workspace lockfile in testdata/real-lock) and checks that
// the allow-list only ever comes out of the packages:/snapshots: sections.
func TestLockfilePackagesRealRepoLockfile(t *testing.T) {
	dir := fixture(t, "real-lock")
	data, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 1000 {
		t.Fatalf("testdata lockfile looks truncated: %d bytes", len(data))
	}
	pkgs, err := lockfilePackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"react", "react-dom", "vitest", "esbuild", "acorn", "jsdom",
		"@types/node", "@eslint-community/eslint-utils",
	} {
		if !pkgs[want] {
			t.Errorf("real lockfile should list %s, got %d packages", want, len(pkgs))
		}
	}
	// Everything that is not a package reference must not sneak in: settings
	// keys, importer paths and section names (M1-R-005.3).
	for _, bad := range []string{
		"autoInstallPeers", "excludeLinksFromLockfile", "settings", "importers",
		"packages", "snapshots", "lockfileVersion", "tooling", "web", ".", "pnpm-workspace",
		"@smush/protocol", "@smush/runtime", // workspace links, not registry packages
	} {
		if pkgs[bad] {
			t.Errorf("stray lockfile key %q treated as an allowed package", bad)
		}
	}
	for name := range pkgs {
		if strings.Contains(name, "..") || strings.HasPrefix(name, "/") || name == "" {
			t.Fatalf("implausible package name %q", name)
		}
	}
	// No package in the real lockfile requests lifecycle scripts.
	if got := parsePnpmLock(data).buildScriptPackages(); len(got) != 0 {
		t.Fatalf("unexpected requiresBuild packages: %v", got)
	}
}

// TestLockfileIgnoresStraySectionKeys reproduces M1-R-005.3: the old scan
// treated every two-space key as a package, so a crafted (or hand-edited)
// pnpm-lock.yaml could whitelist anything — and an unmodelled section such as
// real pnpm's settings: already leaked keys like autoInstallPeers.
func TestLockfileIgnoresStraySectionKeys(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"leftpad-lite":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true
  excludeLinksFromLockfile: false

evil:

  leftpad-lite@9.9.9:
    requiresBuild: true

patchedDependencies:
  patches/a.patch:
    leftpad-lite: 1.0.0

importers:

  .:
    dependencies: {}

packages: {}

snapshots: {}
`)
	pkgs, err := lockfilePackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 0 {
		t.Fatalf("stray keys became allowed packages: %v", pkgs)
	}
	// requiresBuild only counts inside snapshots:/packages:, so this lockfile is
	// clean as far as CheckDeps is concerned...
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
	// ... while a real snapshot entry still gets flagged.
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

snapshots:

  leftpad-lite@1.0.0:
    resolution: {integrity: sha512-fake==}
    requiresBuild: true
`)
	rep, err = CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "leftpad-lite") ||
		!strings.Contains(rep.Rejected[0].Text, "requires build scripts") {
		t.Fatalf("report: %+v", rep.Rejected)
	}
}

// TestLockfileNormalizesQuotedKeys covers the YAML quoting and peer-suffix
// forms real pnpm lockfiles use for the same package.
func TestLockfileNormalizesQuotedKeys(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

packages:

  '@scope/pkg@1.0.0':
    resolution: {integrity: sha512-fake==}

  "plain@2.0.0": {}

  react@19.3.1(react@19.3.1): {}

  '@eslint-community/eslint-utils@4.10.1(eslint@10.16.0)': {}

  alias@npm:real@1.2.3: {}

snapshots:

  '@scope/pkg@1.0.0':
    requiresBuild: true
`)
	pkgs, err := lockfilePackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"@scope/pkg", "plain", "react", "@eslint-community/eslint-utils", "alias"} {
		if !pkgs[want] {
			t.Errorf("missing %s in %v", want, pkgs)
		}
	}
	if len(pkgs) != 5 {
		t.Fatalf("unexpected package set: %v", pkgs)
	}
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "@scope/pkg") {
		t.Fatalf("quoted scoped requiresBuild not flagged: %+v", rep.Rejected)
	}
}

// TestBundleRejectsPackageWhitelistedOnlyByStrayKey is the end-to-end form of
// M1-R-005.3: node_modules content whose only "approval" is a stray two-space
// key outside packages:/snapshots: must still be rejected.
func TestBundleRejectsPackageWhitelistedOnlyByStrayKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "proj")
	copyTree(t, fixture(t, "fake-pkg"), dir)
	write(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

evil:

  leftpad-lite@1.0.0:
    resolution: {integrity: sha512-fake==}

importers:

  .:
    dependencies: {}

packages: {}

snapshots: {}
`)
	writeNodeModules(t, dir)
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Bundle(context.Background(), p, Options{Target: "preview"})
	prob := asProblem(t, err)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", prob.Code)
	}
	if !strings.Contains(prob.Message, "leftpad-lite is not in pnpm-lock.yaml") {
		t.Fatalf("message: %s", prob.Message)
	}
}
