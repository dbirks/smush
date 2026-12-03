package build

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"regexp"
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

// deniedPackages are npm packages rejected regardless of the lockfile (B-02).
var deniedPackages = map[string]string{
	"react-dom":    `"react-dom" targets browsers and is not available in Smush apps. Use a @smush/sdk renderer for your target platform.`,
	"react-native": `"react-native" is not available in Smush apps. Use @smush/sdk components instead.`,
}

// builtinMessage renders the actionable rejection text for a Node builtin.
func builtinMessage(name string) string {
	return fmt.Sprintf("%q is a Node.js builtin and is not available in Smush apps. Use storage/files from @smush/sdk instead.", name)
}

// policyFilter matches only import paths that may need rejection, so esbuild's
// default resolution handles everything else untouched.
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
	d := "^(?:react-dom|react-native)(?:/.*)?$"
	return strings.Join([]string{`^node:`, `^https?:`, `\.node$`, `^/`, `^\.`, b, d}, "|")
}()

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

// policyPlugin returns the smush-policy esbuild plugin (B-02, PKG-04). It
// rejects Node builtins, node:* specifiers, .node native addons, URL imports,
// relative or absolute imports that resolve outside the project directory, and
// denied packages.
func policyPlugin(root string) api.Plugin {
	escape := func(p string) string {
		return fmt.Sprintf("%q resolves outside the project directory; imports must stay inside the project.", p)
	}
	return api.Plugin{
		Name: "smush-policy",
		Setup: func(b api.PluginBuild) {
			b.OnResolve(api.OnResolveOptions{Filter: policyFilter}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				var msg string
				path := args.Path
				switch {
				case strings.HasPrefix(path, "."):
					// Relative import: reject any `../` that leaves the project root
					// before esbuild resolves (and bundles) the target (M1-R-003).
					base := args.ResolveDir
					if base == "" {
						base = root
					}
					resolved := filepath.Join(base, filepath.FromSlash(path))
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(root, resolved)
					}
					if !inside(root, filepath.Clean(resolved)) {
						msg = escape(path)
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
						// Absolute imports inside the project are allowed.
						return api.OnResolveResult{Path: resolved}, nil
					}
					msg = escape(path)
				default:
					pkg := packageNameOf(path)
					if m, ok := deniedPackages[pkg]; ok {
						msg = m
					}
				}
				if msg == "" {
					return api.OnResolveResult{}, nil
				}
				return api.OnResolveResult{
					PluginName: "smush-policy",
					Errors: []api.Message{{
						ID:         "smush-policy",
						PluginName: "smush-policy",
						Text:       msg,
					}},
				}, nil
			})
		},
	}
}

// dynamicImportDiagnostic reports an unbundled dynamic import (B-02).
func dynamicImportDiagnostic() *httpx.Problem {
	return problem(httpx.CodeInvalidArgument,
		"dynamic import() with a non-literal argument is not allowed in Smush apps; import static paths or pre-load modules via storage/config",
		map[string]any{"file": "", "field": "dynamic import"})
}
