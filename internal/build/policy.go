package build

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	api "github.com/evanw/esbuild/pkg/api"
)

// nodeBuiltins is the full set of Node.js builtin module names (B-02).
var nodeBuiltins = map[string]bool{
	"assert": true, "async_hooks": true, "buffer": true, "child_process": true,
	"cluster": true, "console": true, "constants": true, "crypto": true,
	"dgram": true, "diagnostics_channel": true, "dns": true, "domain": true,
	"events": true, "fs": true, "http": true, "http2": true, "https": true,
	"inspector": true, "module": true, "net": true, "os": true,
	"path": true, "perf_hooks": true, "process": true, "punycode": true,
	"querystring": true, "readline": true, "repl": true, "sqlite": true,
	"stream": true, "string_decoder": true, "sys": true, "test": true,
	"timers": true, "tls": true, "trace_events": true, "tty": true,
	"url": true, "util": true, "v8": true, "vm": true, "wasi": true,
	"worker_threads": true, "zlib": true,
}

// testingPackage is the test-only SDK package: its mock host installs a fake
// bridge into the guest, so it must never reach a deployed bundle (SDK-01).
const testingPackage = "@smush/testing"

// testingMarker is exported by @smush/testing as both an export name and a
// string literal. Seeing it in the finished output means testing hooks got in,
// whatever route the resolve-time check missed (including tree shaking, which
// drops the marker export while the mock host stays).
const testingMarker = "__smushTestingMarker"

// deniedPackages are npm packages rejected regardless of the lockfile (B-02).
// @smush/testing is one of them: it provides the fake bridge and fixtures that
// only make sense in a test runner (SDK-01).
var deniedPackages = map[string]string{
	"react-dom":    `"react-dom" targets browsers and is not available in Smush apps. Use a @smush/sdk renderer for your target platform.`,
	"react-native": `"react-native" is not available in Smush apps. Use @smush/sdk components instead.`,
	testingPackage: `"@smush/testing" is a test-only package: it installs a mock host and fake capability bridge ` +
		`(marker "__smushTestingMarker"). Run it from your test runner instead of importing it from app code (SDK-01).`,
}

// builtinMessage renders the actionable rejection text for a Node builtin.
func builtinMessage(name string) string {
	return fmt.Sprintf("%q is a Node.js builtin and is not available in Smush apps. Use storage/files from @smush/sdk instead.", name)
}

var urlImportRE = regexp.MustCompile(`^https?://`)

// packageNameOf extracts the npm package name from an import path
// ("@scope/pkg/sub" -> "@scope/pkg", "pkg/sub" -> "pkg").
func packageNameOf(path string) string {
	segs := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if strings.HasPrefix(path, "@") {
		if len(segs) >= 2 {
			return segs[0] + "/" + segs[1]
		}
		return path
	}
	return segs[0]
}

// policyFilter matches import paths whose *specifier* alone is enough to reject
// them: Node builtins, node:* specifiers, native addons, URLs and the denied
// package list. Everything else is handled by the containment pass below
// (registered for all paths) and by esbuild's own resolution.
var policyFilter = func() string {
	names := make([]string, 0, len(nodeBuiltins))
	for n := range nodeBuiltins {
		names = append(names, n)
	}
	// Sorted for a deterministic filter string.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	b := "^(?:" + strings.Join(names, "|") + ")$"
	denied := make([]string, 0, len(deniedPackages))
	for name := range deniedPackages {
		denied = append(denied, regexp.QuoteMeta(name))
	}
	sort.Strings(denied)
	d := "^(?:" + strings.Join(denied, "|") + ")(?:/.*)?$"
	return strings.Join([]string{`^node:`, `^https?:`, `\.node$`, `^/`, `^\.`, `(?i)(?:^|/)node_modules/`, b, d}, "|")
}()

// policyPlugin returns the smush-policy esbuild plugin (B-02, PKG-04, SDK-01).
//
// It registers two callbacks:
//
//  1. the specifier policy above, which rejects Node builtins, node:*
//     specifiers, .node native addons, URL imports, denied packages (including
//     @smush/testing, SDK-01) and — first of all — any relative or absolute
//     import that lexically leaves the project directory;
//  2. a containment pass registered for *every* import path, which resolves the
//     import to its real path (following symlinks), rejects it when the real
//     path is outside the project directory or the authorized SDK kit
//     directory, and otherwise hands esbuild exactly the path it verified
//     (M2-001). Because esbuild then opens that path directly, a symlink cannot
//     be swapped between resolution and read.
//
// The metafile post-check (inputEscapeCheck) applies the same real-path rule to
// every input the build ended up reading, which additionally covers
// bare-specifier node_modules resolutions and transitive imports from inside a
// dependency.
func policyPlugin(root string) api.Plugin {
	roots := authorizedRoots(root)
	escape := func(rel string) string {
		return importEscapeMessage(rel)
	}
	return api.Plugin{
		Name: "smush-policy",
		Setup: func(b api.PluginBuild) {
			// (1) Specifier policy.
			b.OnResolve(api.OnResolveOptions{Filter: policyFilter}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				var msg string
				path := args.Path
				switch {
				case strings.HasPrefix(path, "."):
					// Relative import: reject any `../` that lexically leaves the
					// project root before anything is read (M1-R-003), so a
					// nonexistent target is rejected too.
					base := args.ResolveDir
					if base == "" {
						base = root
					}
					resolved := filepath.Join(base, filepath.FromSlash(path))
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(root, resolved)
					}
					if !inside(root, filepath.Clean(resolved)) {
						msg = escape(relDisplay(roots, filepath.Clean(resolved)))
					}
				case strings.HasPrefix(path, "node:"):
					base := strings.TrimPrefix(path, "node:")
					if base == "fs/promises" || nodeBuiltins[base] {
						msg = builtinMessage(base)
					} else {
						msg = builtinMessage(path)
					}
				case nodeBuiltins[path]:
					msg = builtinMessage(path)
				case strings.HasSuffix(path, ".node"):
					msg = fmt.Sprintf("%q is a native addon (.node) and cannot be loaded in Smush apps.", path)
				case urlImportRE.MatchString(path):
					msg = fmt.Sprintf("%q is a URL import and is not allowed in Smush apps; dependencies must be bundled from the project lockfile.", path)
				case strings.HasPrefix(path, "/"):
					resolved := filepath.Clean(path)
					if inside(root, resolved) {
						// Absolute imports inside the project are allowed; the
						// containment pass below judges the real path.
						return api.OnResolveResult{}, nil
					}
					msg = escape(relDisplay(roots, resolved))
				default:
					if m, ok := deniedPackages[packageNameOf(path)]; ok {
						msg = m
					}
				}
				if msg == "" {
					return api.OnResolveResult{}, nil
				}
				return pluginError(msg), nil
			})

			// (2) Containment for every import path (M2-001).
			b.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				// Only file imports, and only paths we can locate ourselves:
				// CSS url() tokens, virtual modules and bare specifiers are left
				// to esbuild and judged by the metafile post-check.
				if args.Namespace != "" && args.Namespace != "file" {
					return api.OnResolveResult{}, nil
				}
				path := args.Path
				if !containedFilterRE.MatchString(path) {
					// A package name, a URL or a virtual path: nothing here names
					// a file below the project that we could locate yet.
					return api.OnResolveResult{}, nil
				}
				base := args.ResolveDir
				if base == "" {
					base = root
				}
				abs := filepath.Clean(filepath.FromSlash(path))
				if !strings.HasPrefix(path, "/") {
					abs = filepath.Clean(filepath.Join(base, filepath.FromSlash(path)))
				}
				real, _, err := checkInputReal(roots, abs)
				if err != nil {
					return pluginError(err.Error()), nil
				}
				st, serr := os.Lstat(real)
				if serr != nil || !st.Mode().IsRegular() {
					// Directory (index resolution) or not resolvable yet: the
					// whole directory chain above it is verified, so let esbuild
					// pick the concrete file inside it.
					return api.OnResolveResult{}, nil
				}
				// Hand esbuild the verified real path. Side-effect-free hints are
				// derived from package.json by esbuild itself, so report the path
				// without overriding them.
				return api.OnResolveResult{Path: real}, nil
			})
		},
	}
}

// containedFilterRE matches the import paths whose absolute location the plugin
// can compute itself — relative and absolute specifiers, as opposed to package
// names — which is what the containment pass can therefore judge before the
// read. Everything else is judged on the metafile.
var containedFilterRE = regexp.MustCompile(`^[./]`)

// pluginError reports a policy rejection as an esbuild plugin error.
func pluginError(msg string) api.OnResolveResult {
	return api.OnResolveResult{
		PluginName: "smush-policy",
		Errors: []api.Message{{
			ID:         "smush-policy",
			PluginName: "smush-policy",
			Text:       msg,
		}},
	}
}

// testingMarkerProblem reports a finished bundle that carries the testing marker.
func testingMarkerProblem() *httpx.Problem {
	return problem(httpx.CodeInvalidArgument,
		"bundle contains the "+testingMarker+" testing hook, so it ships mock-host or fake-bridge code from "+
			testingPackage+" (or inlined test helpers); deployed apps may not contain testing hooks (SDK-01)",
		map[string]any{"field": "bundle"})
}

// dynamicImportDiagnostic reports an unbundled dynamic import (B-02).
func dynamicImportDiagnostic() *httpx.Problem {
	return problem(httpx.CodeInvalidArgument,
		"dynamic import() with a non-literal argument is not allowed in Smush apps; import static paths or pre-load modules via storage/config",
		map[string]any{"file": "", "field": "dynamic import"})
}
