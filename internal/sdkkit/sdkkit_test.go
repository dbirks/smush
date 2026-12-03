package sdkkit_test

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/sdkkit"
	"github.com/dbirks/smush/internal/version"
)

func asProblem(err error) *httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	return nil
}

func sri512(data []byte) string {
	sum := sha512.Sum512(data)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func makeFakeKit(t *testing.T, dir, kitVersion string, pkgFiles map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var entries []sdkkit.PackageEntry
	for name, file := range pkgFiles {
		tgzBytes := []byte("fake-tgz-" + name + "-" + kitVersion)
		if err := os.WriteFile(filepath.Join(dir, file), tgzBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, sdkkit.PackageEntry{
			Name:      name,
			Version:   kitVersion,
			File:      file,
			Integrity: sri512(tgzBytes),
			License:   "Apache-2.0",
			Exports:   json.RawMessage(`{".":{"import":"./dist/index.js"}}`),
		})
	}
	manifest := sdkkit.KitManifest{
		KitVersion:          kitVersion,
		Packages:            entries,
		CapabilitiesCatalog: "catalog.json",
		ReactVersion:        "19.3.1",
	}
	b, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(dir, "kit.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFindRepoRootAndPackUnavailableOutsideRepo(t *testing.T) {
	outside := t.TempDir()
	// Even with another go.mod, FindRepoRoot must not mistake it for Smush.
	if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.com/other\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(outside, "nested", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_, ok, err := sdkkit.FindRepoRoot(sub)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected FindRepoRoot to return false outside Smush repo")
	}

	_, err = sdkkit.Pack(context.Background(), sdkkit.PackOptions{
		OutputDir: filepath.Join(outside, "kit"),
		StartDir:  sub,
	})
	p := asProblem(err)
	if p == nil || p.Code != httpx.CodeUnavailable {
		t.Fatalf("want UNAVAILABLE, got %v", err)
	}
	if !strings.Contains(p.Message, "run from a Smush source checkout") {
		t.Fatalf("unexpected message: %s", p.Message)
	}
}

func TestPackFromCheckoutWithFakePnpm(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module github.com/dbirks/smush\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "apps", "demo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	tgz := []byte("packed-tarball-bytes")
	integrity := sri512(tgz)
	fakePnpm := filepath.Join(t.TempDir(), "pnpm")
	script := `#!/usr/bin/env bash
set -euo pipefail
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --output) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$out"
printf '%s' 'packed-tarball-bytes' > "$out/sdk-0.1.0.tgz"
cat > "$out/kit.json" <<JSON
{"kitVersion":"0.1.0","packages":[{"name":"@smush/sdk","version":"0.1.0","file":"sdk-0.1.0.tgz","integrity":"` + integrity + `","license":"Apache-2.0","exports":{}}],"capabilitiesCatalog":"catalog.json","reactVersion":"19.3.1"}
JSON
`
	if err := os.WriteFile(fakePnpm, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "my kit")
	res, err := sdkkit.Pack(context.Background(), sdkkit.PackOptions{
		OutputDir: outDir,
		StartDir:  sub,
		PnpmPath:  fakePnpm,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.KitVersion != "0.1.0" || len(res.Packages) != 1 || res.Packages[0].Name != "@smush/sdk" {
		t.Fatalf("unexpected PackResult: %+v", res)
	}
}

func TestResolveKitDirLookupOrder(t *testing.T) {
	home := t.TempDir()
	cacheKit := filepath.Join(home, "cache", "sdk-kit", version.SDKVersion)
	envKit := filepath.Join(t.TempDir(), "env-kit")
	flagKit := filepath.Join(t.TempDir(), "flag-kit")

	makeFakeKit(t, cacheKit, version.SDKVersion, map[string]string{"@smush/sdk": "sdk-0.1.0.tgz"})
	makeFakeKit(t, envKit, "0.2.0", map[string]string{"@smush/sdk": "sdk-0.2.0.tgz"})
	makeFakeKit(t, flagKit, "0.3.0", map[string]string{"@smush/sdk": "sdk-0.3.0.tgz"})

	got, err := sdkkit.ResolveKitDir(flagKit, envKit, home)
	if err != nil || got != flagKit {
		t.Fatalf("want flagKit %s, got %s (%v)", flagKit, got, err)
	}
	got, err = sdkkit.ResolveKitDir("", envKit, home)
	if err != nil || got != envKit {
		t.Fatalf("want envKit %s, got %s (%v)", envKit, got, err)
	}
	got, err = sdkkit.ResolveKitDir("", "", home)
	if err != nil || got != cacheKit {
		t.Fatalf("want cacheKit %s, got %s (%v)", cacheKit, got, err)
	}
	if _, err := sdkkit.ResolveKitDir("", "", t.TempDir()); asProblem(err) == nil || asProblem(err).Code != httpx.CodeNotFound {
		t.Fatalf("want NOT_FOUND when no kit exists, got %v", err)
	}
}

func TestInstallRewritesOnlySmushDepsAndVerifiesIntegrity(t *testing.T) {
	t.Setenv(sdkkit.EnvKit, "")
	kitDir := makeFakeKit(t, filepath.Join(t.TempDir(), "kit"), "0.1.0", map[string]string{
		"@smush/protocol": "protocol-0.1.0.tgz",
		"@smush/sdk":      "sdk-0.1.0.tgz",
		"@smush/testing":  "testing-0.1.0.tgz",
		"@smush/ui":       "ui-0.1.0.tgz",
	})

	projDir := filepath.Join(t.TempDir(), "dir with spaces", "app")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origPkg := `{
  "name": "my-counter",
  "version": "0.0.1",
  "private": true,
  "dependencies": {
    "react": "19.3.1",
    "@smush/sdk": "file:./vendor/smush-sdk/smush-sdk.tgz",
    "@smush/ui": "workspace:*"
  },
  "devDependencies": {
    "@smush/testing": "file:./vendor/smush-sdk/smush-testing.tgz",
    "vitest": "5.1.2"
  }
}
`
	if err := os.WriteFile(filepath.Join(projDir, "package.json"), []byte(origPkg), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := sdkkit.Install(sdkkit.InstallOptions{
		ProjectDir: projDir,
		KitDir:     kitDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.KitVersion != "0.1.0" || len(res.RewrittenDeps) != 3 {
		t.Fatalf("unexpected InstallResult: %+v", res)
	}

	updatedBytes, err := os.ReadFile(filepath.Join(projDir, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	updated := string(updatedBytes)
	for _, want := range []string{
		`"react": "19.3.1"`,
		`"vitest": "5.1.2"`,
		`"@smush/sdk": "file:./vendor/smush-sdk/sdk-0.1.0.tgz"`,
		`"@smush/ui": "file:./vendor/smush-sdk/ui-0.1.0.tgz"`,
		`"@smush/testing": "file:./vendor/smush-sdk/testing-0.1.0.tgz"`,
	} {
		if !strings.Contains(updated, want) {
			t.Errorf("updated package.json missing %q:\n%s", want, updated)
		}
	}
	// Key order preserved: "name" before "version", "react" before "@smush/sdk".
	if strings.Index(updated, `"react"`) > strings.Index(updated, `"@smush/sdk"`) {
		t.Errorf("dependency key order changed:\n%s", updated)
	}

	if _, err := os.Stat(filepath.Join(projDir, "vendor", "smush-sdk", "kit.json")); err != nil {
		t.Errorf("missing vendor/smush-sdk/kit.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projDir, "vendor", "smush-sdk", "protocol-0.1.0.tgz")); err != nil {
		t.Errorf("missing transitive tarball protocol-0.1.0.tgz: %v", err)
	}

	// Tampered tarball in a new kit must be rejected before modifying anything.
	badKit := makeFakeKit(t, filepath.Join(t.TempDir(), "bad-kit"), "0.2.0", map[string]string{
		"@smush/sdk": "sdk-0.2.0.tgz",
	})
	if err := os.WriteFile(filepath.Join(badKit, "sdk-0.2.0.tgz"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = sdkkit.Install(sdkkit.InstallOptions{ProjectDir: projDir, KitDir: badKit})
	if p := asProblem(err); p == nil || p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "integrity mismatch") {
		t.Fatalf("want integrity mismatch INVALID_ARGUMENT, got %v", err)
	}
}

func TestInstallRefusesSilentDowngradeWithoutForce(t *testing.T) {
	t.Setenv(sdkkit.EnvKit, "")
	kitV2 := makeFakeKit(t, filepath.Join(t.TempDir(), "kit-v2"), "0.2.0", map[string]string{
		"@smush/sdk": "sdk-0.2.0.tgz",
	})
	kitV1 := makeFakeKit(t, filepath.Join(t.TempDir(), "kit-v1"), "0.1.0", map[string]string{
		"@smush/sdk": "sdk-0.1.0.tgz",
	})

	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "package.json"), []byte(`{"name":"app","dependencies":{"@smush/sdk":"workspace:*"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: projDir, KitDir: kitV2}); err != nil {
		t.Fatal(err)
	}

	_, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: projDir, KitDir: kitV1})
	if p := asProblem(err); p == nil || p.Code != httpx.CodeConflict {
		t.Fatalf("want CONFLICT on downgrade without --force, got %v", err)
	}
	// Existing v2 tarball must still be intact.
	if _, err := os.Stat(filepath.Join(projDir, "vendor", "smush-sdk", "sdk-0.2.0.tgz")); err != nil {
		t.Fatalf("expected v2 tarball to remain after refused downgrade: %v", err)
	}

	// With Force: true, downgrade succeeds and cleans stale v2 tarball.
	res, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: projDir, KitDir: kitV1, Force: true})
	if err != nil {
		t.Fatalf("downgrade with --force failed: %v", err)
	}
	if res.PreviousVersion != "0.2.0" || res.KitVersion != "0.1.0" {
		t.Fatalf("unexpected version transition: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(projDir, "vendor", "smush-sdk", "sdk-0.2.0.tgz")); !os.IsNotExist(err) {
		t.Fatalf("expected stale v2 tarball to be removed on forced downgrade")
	}
	if _, err := os.Stat(filepath.Join(projDir, "vendor", "smush-sdk", "sdk-0.1.0.tgz")); err != nil {
		t.Fatalf("expected v1 tarball to exist: %v", err)
	}
}

func TestDescribeCapabilities(t *testing.T) {
	all, err := sdkkit.Describe(sdkkit.DescribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Capabilities) < 10 {
		t.Fatalf("expected embedded capability catalog, got %d items", len(all.Capabilities))
	}

	one, err := sdkkit.Describe(sdkkit.DescribeOptions{Method: "storage.get", Target: "watchos"})
	if err != nil {
		t.Fatal(err)
	}
	if one.Method == nil || one.Method.ID != "storage.get" {
		t.Fatalf("unexpected single method result: %+v", one)
	}

	ns, err := sdkkit.Describe(sdkkit.DescribeOptions{Method: "storage"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ns.Capabilities) == 0 {
		t.Fatal("expected storage.* methods")
	}
	for _, c := range ns.Capabilities {
		if id, _ := c["id"].(string); !strings.HasPrefix(id, "storage.") {
			t.Errorf("unexpected method %q in storage namespace", id)
		}
	}

	_, err = sdkkit.Describe(sdkkit.DescribeOptions{Method: "does.not.exist"})
	if p := asProblem(err); p == nil || p.Code != httpx.CodeNotFound {
		t.Fatalf("want NOT_FOUND, got %v", err)
	}

	_, err = sdkkit.Describe(sdkkit.DescribeOptions{Target: "invalid-target"})
	if p := asProblem(err); p == nil || p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT, got %v", err)
	}
}

// --- M8-004: symlinked destinations must be refused, never followed -------------

// escapeFixture returns a verified kit directory and a fresh project directory, plus
// an outside directory holding a canary file that no install may touch.
func escapeFixture(t *testing.T) (kitDir, proj, outside, canary string) {
	t.Helper()
	kitDir = makeFakeKit(t, filepath.Join(t.TempDir(), "kit"), "0.1.0", map[string]string{
		"@smush/sdk": "sdk-0.1.0.tgz",
	})
	proj = t.TempDir()
	outside = t.TempDir()
	canary = filepath.Join(outside, "canary.txt")
	if err := os.WriteFile(canary, []byte("do not overwrite"), 0o644); err != nil {
		t.Fatal(err)
	}
	return kitDir, proj, outside, canary
}

func writeProjectPackageJSON(t *testing.T, proj string) {
	t.Helper()
	body := `{"name":"my-counter","version":"0.0.1","private":true,"dependencies":{"@smush/sdk":"0.1.0"}}` + "\n"
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func assertCanaryUntouched(t *testing.T, outside, canary string) {
	t.Helper()
	b, err := os.ReadFile(canary)
	if err != nil || string(b) != "do not overwrite" {
		t.Fatalf("canary changed or vanished outside the project: %q, %v", b, err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("install created %d extra entries outside the project", len(entries)-1)
	}
}

func TestInstallRefusesSymlinkedProjectEscapes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlinks")
	}
	t.Setenv(sdkkit.EnvKit, "")
	for _, tc := range []struct {
		name string
		link func(t *testing.T, kitDir, proj, outside, canary string)
	}{
		{"symlinked vendor directory", func(t *testing.T, _, proj, outside, _ string) {
			writeProjectPackageJSON(t, proj)
			mustSymlink(t, outside, filepath.Join(proj, "vendor"))
		}},
		{"symlinked vendor/smush-sdk directory", func(t *testing.T, _, proj, outside, _ string) {
			writeProjectPackageJSON(t, proj)
			if err := os.Mkdir(filepath.Join(proj, "vendor"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, outside, filepath.Join(proj, "vendor", "smush-sdk"))
		}},
		{"symlinked package.json", func(t *testing.T, _, proj, _, canary string) {
			mustSymlink(t, canary, filepath.Join(proj, "package.json"))
		}},
		{"symlinked vendor tarball", func(t *testing.T, _, proj, _, canary string) {
			writeProjectPackageJSON(t, proj)
			if err := os.MkdirAll(filepath.Join(proj, "vendor", "smush-sdk"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, canary, filepath.Join(proj, "vendor", "smush-sdk", "sdk-0.1.0.tgz"))
		}},
		{"symlinked vendor kit.json", func(t *testing.T, _, proj, _, canary string) {
			writeProjectPackageJSON(t, proj)
			if err := os.MkdirAll(filepath.Join(proj, "vendor", "smush-sdk"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, canary, filepath.Join(proj, "vendor", "smush-sdk", "kit.json"))
		}},
		{"vendor directory replaced by a symlink after a first install", func(t *testing.T, kitDir, proj, outside, _ string) {
			writeProjectPackageJSON(t, proj)
			if _, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: proj, KitDir: kitDir}); err != nil {
				t.Fatalf("first install failed: %v", err)
			}
			sdk := filepath.Join(proj, "vendor", "smush-sdk")
			if err := os.RemoveAll(sdk); err != nil {
				t.Fatal(err)
			}
			mustSymlink(t, outside, sdk)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kitDir, proj, outside, canary := escapeFixture(t)
			tc.link(t, kitDir, proj, outside, canary)
			_, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: proj, KitDir: kitDir, Force: true})
			if err == nil {
				t.Fatal("install into a symlinked destination succeeded, want refusal")
			}
			if p := asProblem(err); p == nil || p.Code != httpx.CodeForbidden {
				t.Fatalf("want FORBIDDEN refusal, got %v", err)
			}
			assertCanaryUntouched(t, outside, canary)
		})
	}
}

// TestInstallRejectsKitPathEscapes covers the destination half of the same finding:
// a kit.json that names a path instead of a plain tarball must never be written.
func TestInstallRejectsKitPathEscapes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlinks")
	}
	t.Setenv(sdkkit.EnvKit, "")
	kitDir, proj, outside, canary := escapeFixture(t)
	writeProjectPackageJSON(t, proj)
	kitJSON := filepath.Join(kitDir, "kit.json")
	good, err := os.ReadFile(kitJSON)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.WriteFile(kitJSON, good, 0o644) }()
	for _, name := range []string{"../escaped.tgz", "sub/inner.tgz", "/abs.tgz", ".."} {
		bad := `{"kitVersion":"0.2.0","packages":[{"name":"@smush/sdk","version":"0.2.0","file":"` + name +
			`","integrity":"sha512-AA==","license":"Apache-2.0","exports":{}}],"capabilitiesCatalog":"catalog.json","reactVersion":"19.3.1"}`
		if err := os.WriteFile(kitJSON, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: proj, KitDir: kitDir, Force: true})
		if p := asProblem(err); p == nil || p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("kit file %q: want INVALID_ARGUMENT, got %v", name, err)
		}
	}
	assertCanaryUntouched(t, outside, canary)
	if _, err := os.Stat(filepath.Join(proj, "vendor")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a kit that fails verification must not create the vendor tree: %v", err)
	}
}

// TestInstallReplacesFilesAtomically checks that a second install leaves no temporary
// litter behind and rewrites the vendor files in place.
func TestInstallReplacesFilesAtomically(t *testing.T) {
	t.Setenv(sdkkit.EnvKit, "")
	kitDir, proj, _, _ := escapeFixture(t)
	writeProjectPackageJSON(t, proj)
	if _, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: proj, KitDir: kitDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := sdkkit.Install(sdkkit.InstallOptions{ProjectDir: proj, KitDir: kitDir, Force: true}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(proj, "vendor", "smush-sdk"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
	if len(entries) != 2 {
		t.Errorf("vendor/smush-sdk holds %d entries, want sdk-0.1.0.tgz and kit.json", len(entries))
	}
	if _, err := os.Stat(filepath.Join(proj, "vendor", "smush-sdk", "sdk-0.1.0.tgz")); err != nil {
		t.Errorf("tarball missing: %v", err)
	}
}
