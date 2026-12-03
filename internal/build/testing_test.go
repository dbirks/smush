package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// M2-003 / SDK-01: the test-only package and its marker may not reach a
// deployed bundle, not even through a tree-shaken import, a transitive import, a
// dependency, an alias or a minifier.

func TestTestingDeniedPackageMessageIsActionable(t *testing.T) {
	msg, ok := deniedPackages[testingPackage]
	if !ok {
		t.Fatal("@smush/testing must be on the denied package list (SDK-01)")
	}
	for _, want := range []string{"@smush/testing", "test", "SDK-01"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q does not mention %q", msg, want)
		}
	}
	// The resolve-time filter must match the specifier itself, so the package is
	// rejected before esbuild tries to resolve it: a project that has no
	// node_modules at all must still get the policy error, not "could not
	// resolve".
	if !strings.Contains(policyFilter, "@smush/testing") {
		t.Fatalf("policy filter does not mention @smush/testing: %s", policyFilter)
	}
}

// TestBundleRejectsTestingPackageDirect covers the direct import.
func TestBundleRejectsTestingPackageDirect(t *testing.T) {
	for _, body := range []string{
		`import { createMockHost } from "@smush/testing"; export default createMockHost;`,
		`import * as t from "@smush/testing"; export default t.createMockHost;`,
		`const t = require("@smush/testing"); export default t;`,
		`import { createMockHost } from "@smush/testing/dist/index.js"; export default createMockHost;`,
	} {
		t.Run(body[:min(28, len(body))], func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"), body)
			prob := bundleFails(t, proj)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s (%s)", prob.Code, prob.Message)
			}
			if !strings.Contains(prob.Message, "@smush/testing") || !strings.Contains(prob.Message, "SDK-01") {
				t.Fatalf("message: %s", prob.Message)
			}
		})
	}
}

// TestBundleRejectsTestingPackageTreeShaken covers the review's tree-shaking
// case: importing only another export drops the marker from the output, so an
// output-only check would miss it. Rejection at resolve time does not.
func TestBundleRejectsTestingPackageTreeShaken(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"),
		"import { EVIDENCE_LEVEL } from \"@smush/testing\";\n\nexport default EVIDENCE_LEVEL;\n")
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/testing") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsTestingPackageTransitive covers an app file that re-exports
// the testing package, so the entry itself never names it.
func TestBundleRejectsTestingPackageTransitive(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import { host } from \"./mock\"; export default host;")
	write(t, proj, "src/mock.ts", "import { createMockHost } from \"@smush/testing\";\nexport const host = createMockHost();\n")
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/testing") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsTestingPackageFromDependency covers a bundled dependency that
// reaches for the testing package at import time.
func TestBundleRejectsTestingPackageFromDependency(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	installPkg(t, proj, "dep", "dep", "1.0.0", "export { host } from \"@smush/testing\";\n")
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/testing") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsTestingPackageFromNestedDependency covers the tree-shaken
// route through a dependency that imports another export of the package.
func TestBundleRejectsTestingPackageFromNestedDependency(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	installPkg(t, proj, "dep", "dep", "1.0.0", "export { level } from \"./level\";\n")
	base := filepath.Join(proj, "node_modules", "dep")
	write(t, base, "level.js", "export { EVIDENCE_LEVEL as level } from \"@smush/testing\";\n")
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/testing") {
		t.Fatalf("message: %s", prob.Message)
	}
}

// TestBundleRejectsTestingMarkerInOutput is the defense-in-depth half: content
// that carries the marker is rejected whatever route put it there. This also
// covers a project that inlines the mock host itself (same data, same risk).
func TestBundleRejectsTestingMarkerInOutput(t *testing.T) {
	for _, minify := range []bool{false, true} {
		name := "unminified"
		if minify {
			name = "minified"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			proj := npmProject(t, filepath.Join(root, "app"),
				"export const marker = \"__smush\" + \"Testing\" + \"Marker\";\nexport default marker;\n")
			var err error
			p, lerr := LoadProject(proj)
			if lerr != nil {
				t.Fatal(lerr)
			}
			_, err = Bundle(context.Background(), p, Options{Target: "preview", Minify: minify})
			if err == nil {
				t.Fatal("expected the marker to be rejected in the finished bundle")
			}
			prob := asProblem(t, err)
			if prob.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code: %s", prob.Code)
			}
			if !strings.Contains(prob.Message, testingMarker) || !strings.Contains(prob.Message, "SDK-01") {
				t.Fatalf("message: %s", prob.Message)
			}
			if strings.Contains(prob.Message, "marker =") {
				t.Fatalf("message should not echo source: %s", prob.Message)
			}
		})
	}
}

// TestBundleRejectsTestingMarkerInDependency is the same check applied to a
// dependency file (marker outside the project's own sources).
func TestBundleRejectsTestingMarkerInDependency(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	// The marker stays reachable from the dependency's default export, so it
	// survives into the output the same way an inlined mock host would.
	installPkg(t, proj, "dep", "dep", "1.0.0",
		"const marker = \"__smushTestingMarker\";\nexport default marker;\n")
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, testingMarker) || !strings.Contains(prob.Message, "testing hook") {
		t.Fatalf("expected the output marker rejection, got: %s", prob.Message)
	}
}

// TestBundleAllowsOrdinaryDependencyNameContainingTesting guards over-rejection:
// a normal package with "testing" in its name is not @smush/testing.
func TestBundleAllowsOrdinaryDependencyNameContainingTesting(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"testing-utils\"; export default d;")
	installPkg(t, proj, "testing-utils", "testing-utils", "1.0.0", "export default 5;\n")
	write(t, proj, "pnpm-lock.yaml", lockWith("testing-utils", "1.0.0"))
	res := bundleOK(t, proj, Options{Target: "preview"})
	if !strings.Contains(string(res.Bundle), "5") {
		t.Fatalf("bundle: %s", res.Bundle)
	}
	// The marker check must not fire on an app that merely mentions the word.
	write(t, proj, "src/main.ts", "export default \"not the testing marker\";")
	if _, err := func() (*Result, error) {
		p, err := LoadProject(proj)
		if err != nil {
			return nil, err
		}
		return Bundle(context.Background(), p, Options{Target: "preview"})
	}(); err != nil {
		t.Fatalf("benign build rejected: %v", err)
	}
	_ = os.Remove(proj)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestBundleRejectsTestingPackagePinnedByKit is the realistic SDK-01 case: a
// scaffolded app's SDK kit ships @smush/testing, so it *is* in the lockfile and
// in node_modules. Denial must not be bypassed by that legitimate presence, and
// it must happen even when the app only imports it from a helper module.
func TestBundleRejectsTestingPackagePinnedByKit(t *testing.T) {
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import { h } from \"./helper\"; export default h;")
	installPkg(t, proj, "@smush/testing", "@smush/testing", "0.4.0",
		"export const __smushTestingMarker = \"__smushTestingMarker\";\nexport const createMockHost = () => ({ marker: __smushTestingMarker });\n")
	write(t, proj, "src/helper.ts", "import { createMockHost } from \"@smush/testing\";\nexport const h = createMockHost();\n")
	write(t, proj, "pnpm-lock.yaml", `lockfileVersion: '9.0'

packages:

  '@smush/sdk@file:vendor/smush-sdk/sdk-0.4.0.tgz':
    resolution: {directory: vendor/smush-sdk/sdk-0.4.0.tgz, type: directory}
  '@smush/testing@file:vendor/smush-sdk/testing-0.4.0.tgz':
    resolution: {directory: vendor/smush-sdk/testing-0.4.0.tgz, type: directory}

snapshots: {}
`)
	write(t, proj, "vendor/smush-sdk/kit.json",
		`{"kitVersion":"0.4.0","packages":[{"name":"@smush/sdk","version":"0.4.0","file":"sdk-0.4.0.tgz"},`+
			`{"name":"@smush/testing","version":"0.4.0","file":"testing-0.4.0.tgz"}]}`)
	write(t, proj, "vendor/smush-sdk/testing-0.4.0.tgz", "fake tarball bytes")
	prob := bundleFails(t, proj)
	if !strings.Contains(prob.Message, "@smush/testing") {
		t.Fatalf("message: %s", prob.Message)
	}
}
