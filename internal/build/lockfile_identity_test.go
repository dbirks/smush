package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// M2-002: the lockfile check must establish package *identity* (name@version),
// not merely that a name appears somewhere in pnpm-lock.yaml.

// TestBundleRejectsSubstitutedDependencyVersion is the review's substituted
// dependency: node_modules carries a package that reports a version the lockfile
// does not pin.
func TestBundleRejectsSubstitutedDependencyVersion(t *testing.T) {
	for _, version := range []string{"9.9.9", "1.0.1", "1.0.0-beta", "1.0.0+build.2"} {
		t.Run(version, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
			installPkg(t, proj, "leftpad-lite", "leftpad-lite", version, "export default 1;")
			write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
			prob := bundleFails(t, proj)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, "leftpad-lite") || !strings.Contains(prob.Message, "1.0.0") {
				t.Fatalf("message must name the package and the pinned version: %s", prob.Message)
			}
			if filepath.IsAbs(prob.Message) {
				t.Fatalf("message carries a host path: %s", prob.Message)
			}
		})
	}
	// The locked version builds.
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
	installPkg(t, proj, "leftpad-lite", "leftpad-lite", "1.0.0", "export default 7;")
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	if res := bundleOK(t, proj, Options{Target: "preview"}); !strings.Contains(string(res.Bundle), "7") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBundleRejectsScopedSubstitutedVersion repeats it for a scoped package,
// where the name/version split in the lockfile key is easy to get wrong.
func TestBundleRejectsScopedSubstitutedVersion(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"@scope/leftpad\"; export default d;")
	installPkg(t, proj, "@scope/leftpad", "@scope/leftpad", "2.0.0", "export default 1;")
	write(t, proj, "pnpm-lock.yaml", lockWith("@scope/leftpad", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@scope/leftpad") {
		t.Fatalf("message: %s", prob.Message)
	}
	// Pinned version builds.
	installPkg(t, proj, "@scope/leftpad", "@scope/leftpad", "1.0.0", "export default 1;")
	if res := bundleOK(t, proj, Options{Target: "preview"}); !strings.Contains(string(res.Bundle), "1") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBundleRejectsDependencyNameOnlyInImporters covers "name appearing only as
// importer key": real pnpm lockfiles list the direct dependencies under
// `importers:` with the same two-space/indented-key shape, and that must not
// authorize anything.
func TestBundleRejectsDependencyNameOnlyInImporters(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
	installPkg(t, proj, "leftpad-lite", "leftpad-lite", "1.0.0", "export default 1;")
	write(t, proj, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      leftpad-lite:
        specifier: 1.0.0
        version: 1.0.0

packages: {}

snapshots: {}
`)
	prob := bundleFails(t, proj)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", prob.Code)
	}
	if !strings.Contains(prob.Message, "leftpad-lite is not in pnpm-lock.yaml") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsMisleadingLockfileIndentation covers the crafted-lockfile
// form: keys that look like package entries but are block-scalar text or belong
// to a nested field must never pin an identity.
func TestBundleRejectsMisleadingLockfileIndentation(t *testing.T) {
	cases := map[string]string{
		// The identity sits in *field* position (indent 4), where pnpm puts
		// resolution/engines data, not package entries.
		"identity in field position": `lockfileVersion: '9.0'

packages:

  smush-build:
    leftpad-lite@1.0.0:
      resolution: {integrity: sha512-fake==}

snapshots: {}
`,
		// The whole `packages:` section is one block scalar: its body is text.
		"whole section is a block scalar": `lockfileVersion: '9.0'

packages: |
  leftpad-lite@1.0.0:
    resolution: {integrity: sha512-fake==}

snapshots: {}
`,
		// An entry whose body is a block scalar containing a fake entry line.
		"identity inside an entry block scalar": `lockfileVersion: '9.0'

packages:

  smush-note@1.0.0:
    description: |
      leftpad-lite@1.0.0:
        resolution: {integrity: sha512-fake==}

snapshots: {}
`,
	}
	for name, lock := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
			installPkg(t, proj, "leftpad-lite", "leftpad-lite", "1.0.0", "export default 1;")
			write(t, proj, "pnpm-lock.yaml", lock)
			prob := bundleFails(t, proj)
			if !strings.Contains(prob.Message, "leftpad-lite is not in pnpm-lock.yaml") &&
				!strings.Contains(prob.Message, "pnpm-lock.yaml does not pin") {
				t.Fatalf("message: %s", prob.Message)
			}
		})
	}
}

// TestLockedIdentityIgnoresUnpinnedSpecs covers the parser directly: only
// semver-pinned entries from packages:/snapshots: count as identities.
func TestLockedIdentityIgnoresUnpinnedSpecs(t *testing.T) {
	lock := parsePnpmLock([]byte(`lockfileVersion: '9.0'

packages:

  react@19.3.1(react@19.3.1):
    resolution: {integrity: sha512-x==}
  '@scope/pkg@1.0.0': {}
  padder@npm:leftpad-lite@1.0.0: {}
  '@smush/sdk@link:vendor/smush-sdk/sdk': {}
  local@file:deps/local: {}
  odd@1.0.0(build.1): {}
  leftpad-lite@1.0.0: {}
`))
	ids := lock.identities()
	for _, want := range [][2]string{
		{"react", "19.3.1"}, {"@scope/pkg", "1.0.0"}, {"padder", "1.0.0"},
		{"leftpad-lite", "1.0.0"}, {"odd", "1.0.0"},
		// the alias target is pinned too: the installed package.json reports it
		{"leftpad-lite", "1.0.0"},
	} {
		if !ids[want[0]][want[1]] {
			t.Errorf("%s@%s should be pinned, got %v", want[0], want[1], ids)
		}
	}
	for _, bad := range []string{"@smush/sdk", "local"} {
		if len(ids[bad]) != 0 {
			t.Errorf("%s must not be pinned by a link:/file: key: %v", bad, ids[bad])
		}
	}
	id := packageID{Name: "leftpad-lite", Version: "1.0.0", RelDir: "node_modules/leftpad-lite"}
	if !lock.pinsIdentity("leftpad-lite", id) {
		t.Error("pinsIdentity should accept the pinned identity")
	}
	if lock.pinsIdentity("leftpad-lite", packageID{Name: "leftpad-lite", Version: "9.9.9"}) {
		t.Error("pinsIdentity accepted an unpinned version")
	}
	if lock.pinsIdentity("leftpad-lite", packageID{Name: "evil-padder", Version: "1.0.0"}) {
		t.Error("pinsIdentity accepted a renamed package directory")
	}
	// The alias is declared, so the target's own name is authorized under the
	// alias directory.
	if !lock.pinsIdentity("padder", packageID{Name: "leftpad-lite", Version: "1.0.0"}) {
		t.Error("pinsIdentity rejected a declared alias")
	}
}

// TestBundleAllowsAliasedDependency guards the identity check against rejecting
// a legitimate npm: alias, where the import name, the directory name and the
// package.json name differ by design.
func TestBundleAllowsAliasedDependency(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"padder\"; export default d;")
	installPkg(t, proj, "padder", "leftpad-lite", "1.0.0", "export default 3;")
	write(t, proj, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      padder:
        specifier: npm:leftpad-lite@1.0.0
        version: padder@npm:leftpad-lite@1.0.0

packages:

  padder@npm:leftpad-lite@1.0.0:
    resolution: {integrity: sha512-fake==}

snapshots:

  padder@npm:leftpad-lite@1.0.0: {}
`)
	res := bundleOK(t, proj, Options{Target: "preview"})
	if !strings.Contains(string(res.Bundle), "3") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBundleRejectsRenamedPackageDirectory covers a package.json whose name does
// not match the directory the build imported, without a matching alias entry.
func TestBundleRejectsRenamedPackageDirectory(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
	installPkg(t, proj, "leftpad-lite", "evil-padder", "1.0.0", "export default 1;")
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "evil-padder") || !strings.Contains(prob.Message, "leftpad-lite") {
		t.Fatalf("message should name both identities: %s", prob.Message)
	}
}

// TestBundleRejectsPackageWithoutManifest covers installed content that reports
// no identity at all.
func TestBundleRejectsPackageWithoutManifest(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"leftpad-lite\"; export default d;")
	write(t, proj, "node_modules/leftpad-lite/index.js", "export default 1;")
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "leftpad-lite") || !strings.Contains(prob.Message, "package.json") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsDeniedPackageInstalledAsAlias covers a denied package that is
// installed under a different directory name: the resolve-time check sees the
// alias only, so the installed identity has to be checked too (SDK-01).
func TestBundleRejectsDeniedPackageInstalledAsAlias(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import t from \"fakes\"; export default t;")
	installPkg(t, proj, "fakes", "@smush/testing", "0.1.0",
		"export const __smushTestingMarker = \"__smushTestingMarker\"; export default 1;")
	write(t, proj, "pnpm-lock.yaml", lockWith("fakes", "0.1.0"))
	prob := bundleFails(t, proj)
	if prob.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code: %s", prob.Code)
	}
	if !strings.Contains(prob.Message, "testing") && !strings.Contains(prob.Message, testingMarker) {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleAllowsSDKKitPackage covers the vendored SDK kit: it is not a
// registry package, so it is authorized by the kit manifest instead of the
// lockfile (B-02, PKG-02).
func TestBundleAllowsSDKKitPackage(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import { version } from \"@smush/sdk\"; export default version;")
	installPkg(t, proj, "@smush/sdk", "@smush/sdk", "0.4.0", "export const version = \"0.4.0\";")
	write(t, proj, "vendor/smush-sdk/kit.json", `{"kitVersion":"0.4.0","packages":[{"name":"@smush/sdk","version":"0.4.0","file":"sdk-0.4.0.tgz","integrity":"sha512-yTgGTWxldiq6p8mX74VyLsZtwODSlFgbCZxD/F327djmNH2DlcH5GP3JxMhYattIJLcbJJsHVhvF43ujIqbdJw=="}]}`)
	write(t, proj, "vendor/smush-sdk/sdk-0.4.0.tgz", "fake tarball bytes")
	// pnpm records a file: dependency under its spec, not a registry version.
	write(t, proj, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      "@smush/sdk":
        specifier: file:./vendor/smush-sdk/sdk-0.4.0.tgz
        version: file:vendor/smush-sdk/sdk-0.4.0.tgz

packages:

  '@smush/sdk@file:vendor/smush-sdk/sdk-0.4.0.tgz':
    resolution: {directory: vendor/smush-sdk/sdk-0.4.0.tgz, type: directory}

snapshots:

  '@smush/sdk@file:vendor/smush-sdk/sdk-0.4.0.tgz': {}
`)
	res := bundleOK(t, proj, Options{Target: "preview"})
	if !strings.Contains(string(res.Bundle), "0.4.0") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
}

// TestBundleRejectsSDKKitVersionMismatch is the same kit package with a
// substituted version: kit.json must state exactly what is installed.
func TestBundleRejectsSDKKitVersionMismatch(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import { version } from \"@smush/sdk\"; export default version;")
	installPkg(t, proj, "@smush/sdk", "@smush/sdk", "0.9.9", "export const version = \"0.9.9\";")
	write(t, proj, "vendor/smush-sdk/kit.json", `{"kitVersion":"0.4.0","packages":[{"name":"@smush/sdk","version":"0.4.0","file":"sdk-0.4.0.tgz","integrity":"sha512-yTgGTWxldiq6p8mX74VyLsZtwODSlFgbCZxD/F327djmNH2DlcH5GP3JxMhYattIJLcbJJsHVhvF43ujIqbdJw=="}]}`)
	write(t, proj, "vendor/smush-sdk/sdk-0.4.0.tgz", "fake tarball bytes")
	write(t, proj, "pnpm-lock.yaml", `lockfileVersion: '9.0'

packages:

  '@smush/sdk@file:vendor/smush-sdk/sdk-0.4.0.tgz':
    resolution: {directory: vendor/smush-sdk/sdk-0.4.0.tgz, type: directory}

snapshots: {}
`)
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/sdk") {
		t.Fatalf("message: %s", prob.Message)
	}
	// Removing the kit tarball also removes the authorization: kit.json names a
	// package that is no longer there.
	installPkg(t, proj, "@smush/sdk", "@smush/sdk", "0.4.0", "export const version = \"0.4.0\";")
	if err := os.Remove(filepath.Join(proj, "vendor", "smush-sdk", "sdk-0.4.0.tgz")); err != nil {
		t.Fatal(err)
	}
	if prob := bundleFails(t, proj); !strings.Contains(prob.Message, "@smush/sdk") {
		t.Fatalf("kit package without its tarball must not be authorized: %s", prob.Message)
	}
}

// TestLockedPackageCheckFailsClosedOnUnattributableInput covers a node_modules
// input that cannot be traced to a package directory: it must be rejected rather
// than silently skipped.
func TestLockedPackageCheckFailsClosedOnUnattributableInput(t *testing.T) {
	proj := t.TempDir()
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	for _, path := range []string{"node_modules/../evil.js", "node_modules/@scope", "node_modules/"} {
		mf := &metafile{Inputs: map[string]metaInput{path: {Bytes: 1}}}
		diags := lockedPackageCheck(proj, mf)
		if len(diags) == 0 {
			t.Fatalf("%s: expected a rejection", path)
		}
		if !strings.Contains(diags[0].Text, "cannot determine which package") {
			t.Fatalf("%s: %+v", path, diags)
		}
	}
}

// TestIdentitiesFromRealRepoLockfile checks the identity view against the real
// pnpm v9 lockfile of this repository: exact versions, no workspace links, and
// nothing that is not in packages:/snapshots:.
func TestIdentitiesFromRealRepoLockfile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(fixture(t, "real-lock"), "pnpm-lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	lock := parsePnpmLock(data)
	ids := lock.identities()
	for _, want := range [][2]string{
		{"react", "19.3.1"}, {"@types/node", "24.19.4"}, {"vitest", "5.1.2"},
	} {
		if !ids[want[0]][want[1]] {
			t.Errorf("%s@%s should be pinned", want[0], want[1])
		}
	}
	for _, bad := range [][2]string{{"react", "18.0.0"}, {"react", "latest"}, {"@smush/protocol", "0.1.0"}} {
		if ids[bad[0]][bad[1]] {
			t.Errorf("%s@%s must not be pinned by this lockfile", bad[0], bad[1])
		}
	}
	// Workspace members are `link:` specs: they appear in importers only and must
	// never be treated as pinned identities.
	for _, e := range lock.localEntries() {
		t.Errorf("unexpected file:/link: member in packages:/snapshots:: %v", e)
	}
	// A substituted react version is therefore rejected.
	if lock.pinsIdentity("react", packageID{Name: "react", Version: "18.0.0"}) {
		t.Error("pinsIdentity accepted a substituted react version")
	}
	if !lock.pinsIdentity("react", packageID{Name: "react", Version: "19.3.1"}) {
		t.Error("pinsIdentity rejected the pinned react version")
	}
}

func TestResolutionIntegrityMapping(t *testing.T) {
	lock := parsePnpmLock([]byte("packages:\n  one@1.0.0:\n    resolution: {integrity: sha512-inline==}\n  two@1.0.0:\n    resolution:\n      integrity: sha512-block==\n"))
	ids := lock.identityList()
	if len(ids) != 2 || ids[0].integrity != "sha512-inline==" || ids[1].integrity != "sha512-block==" {
		t.Fatalf("resolution integrity: %+v", ids)
	}
}

func TestKitLocalSpecRequiresMatchingTargetAndHash(t *testing.T) {
	proj := t.TempDir()
	write(t, proj, "vendor/smush-sdk/sdk.tgz", "fake tarball bytes")
	write(t, proj, "other.tgz", "fake tarball bytes")
	manifest := `{"kitVersion":"1","packages":[{"name":"@smush/sdk","version":"1.0.0","file":"sdk.tgz","integrity":"sha512-yTgGTWxldiq6p8mX74VyLsZtwODSlFgbCZxD/F327djmNH2DlcH5GP3JxMhYattIJLcbJJsHVhvF43ujIqbdJw=="}]}`
	write(t, proj, "vendor/smush-sdk/kit.json", manifest)
	id := packageID{Name: "@smush/sdk", Version: "1.0.0"}
	check := func(target string) bool {
		lock := parsePnpmLock([]byte("packages:\n  '@smush/sdk@file:" + target + "': {}\n"))
		return authorizedByLocalSpec(proj, lock, "@smush/sdk", id)
	}
	if !check("vendor/smush-sdk/sdk.tgz") || check("other.tgz") {
		t.Fatal("kit target authorization incorrect")
	}
	write(t, proj, "vendor/smush-sdk/sdk.tgz", "tampered")
	if check("vendor/smush-sdk/sdk.tgz") {
		t.Fatal("tampered kit tarball authorized")
	}
}
