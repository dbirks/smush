package build

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	api "github.com/evanw/esbuild/pkg/api"
)

// Options control a bundle build.
type Options struct {
	Target    string // "watchos"|"ios"|"android"|"preview" (size limits)
	Minify    bool
	SourceMap bool
}

// Result is the deterministic bundle output.
type Result struct {
	Bundle    []byte
	SourceMap []byte
	Metafile  string
	Inputs    []Input
	Warnings  []Diagnostic
	Bytes     int
	// Size is the build-time size report (docs/research/bundle-size.md §5.2).
	Size SizeReport
}

// SizeReport is the build-time size report emitted for every bundle: total
// output bytes, whether the output is minified, and the input bytes grouped by
// package (docs/research/bundle-size.md §5.2).
type SizeReport struct {
	Target     string         `json:"target"`
	Bytes      int            `json:"bytes"`
	LimitBytes int            `json:"limitBytes"`
	Percent    int            `json:"percentOfLimit"` // rounded, 0-100+ of the limit
	Minified   bool           `json:"minified"`
	InputBytes int            `json:"inputBytes"`
	Packages   []PackageBytes `json:"packages"`
}

// PackageBytes is one row of SizeReport.Packages: the input bytes a single npm
// package or the project sources contributed to the bundle.
type PackageBytes struct {
	Package string `json:"package"` // npm package name; ProjectInputs for project files
	Bytes   int    `json:"bytes"`
	Files   int    `json:"files"`
}

// ProjectInputs is the Package label used for project-owned (non node_modules)
// inputs in the size report.
const ProjectInputs = "(project)"

// Input is one metafile input.
type Input struct {
	Path    string // project-relative
	Bytes   int
	Package string // npm package name, "" for project files
}

// Diagnostic is a build diagnostic with project-relative file.
type Diagnostic struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Text   string `json:"text"`
	Kind   string `json:"kind"` // error|warning
}

// size limits per target (B-02)
func sizeLimit(target string) int {
	if target == "watchos" {
		return 2 << 20
	}
	return 10 << 20
}

// Bundle builds the app entry with esbuild exactly as docs/ARCHITECTURE.md §8.
func Bundle(ctx context.Context, p *Project, o Options) (*Result, error) {
	if p == nil {
		return nil, problem(httpx.CodeInternal, "build: nil project", nil)
	}
	entryKind := p.Manifest.EntryKind
	// The wrapper registers the entry and, for a project that depends on
	// @smush/runtime (every starter and SDK-kit app), installs the runtime
	// guest, which exposes __smushGuest.{receive,start} to the host
	// (ARCHITECTURE §6.1, §8).
	stdin := fmt.Sprintf("import * as m from %q; globalThis.__smushApp = {kind: %q, default: m.default};",
		"./"+p.Manifest.Entry, entryKind)
	if declaresDependency(p.Dir, "@smush/runtime") {
		stdin = "import { installGuest } from \"@smush/runtime\"; " + stdin + " installGuest();"
	}
	return bundle(ctx, p, o, stdin, "__smush_entry.ts")
}

// BundleBackend builds backend/handler.ts the same way with a backend bootstrap.
func BundleBackend(ctx context.Context, p *Project, o Options) (*Result, error) {
	if p == nil {
		return nil, problem(httpx.CodeInternal, "build: nil project", nil)
	}
	if p.Manifest.Backend == nil || p.Manifest.Backend.Entry == "" {
		return nil, problem(httpx.CodeInvalidArgument, "project has no backend entry", map[string]any{"file": "smush.toml", "field": "backend.entry"})
	}
	// %q, not \"./%s\": the entry is echoed into generated source and must not
	// be able to break out of the string literal (M1-R-003). `jobs` may be
	// undefined: handle-only backends (J-01, ARCHITECTURE §12).
	stdin := fmt.Sprintf("import * as m from %q; globalThis.__smushBackend = {handle: m.handle ?? m.default, jobs: m.jobs};",
		"./"+p.Manifest.Backend.Entry)
	return bundle(ctx, p, o, stdin, "__smush_backend_entry.ts")
}

type metafile struct {
	Inputs  map[string]metaInput  `json:"inputs"`
	Outputs map[string]metaOutput `json:"outputs"`
}

type metaInput struct {
	Bytes   int          `json:"bytes"`
	Imports []metaImport `json:"imports"`
}

type metaImport struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type metaOutput struct {
	Bytes int `json:"bytes"`
}

var evalRE = regexp.MustCompile(`\beval\s*\(`)
var newFunctionRE = regexp.MustCompile(`\bnew\s+Function\s*\(`)

// developmentReactRE matches the development builds React and react-reconciler
// ship next to the production ones. Bundling one is a size and behaviour bug
// (docs/research/bundle-size.md §5.4), so it fails the build.
var developmentReactRE = regexp.MustCompile(`\.development\.js$`)

// nodeEnvAssignRE matches app code that assigns to process.env.NODE_ENV, which
// would override the build's `"production"` define.
var nodeEnvAssignRE = regexp.MustCompile(`process\.env\.NODE_ENV\s*=[^=]`)

// sizeWarnPercent warns once the bundle is over this share of its target limit
// (§5.2); the check is strict, so exactly 50 % is still quiet.
const sizeWarnPercent = 50

// Every argument is required: a nil context or project is a caller bug, and it
// used to surface as `panic: nil pointer dereference` here (`smush dev`,
// docs/research/agent-workflow-walk-2026-12-04.md step 10). Report it instead.
func bundle(ctx context.Context, p *Project, o Options, stdin, sourcefile string) (*Result, error) {
	if ctx == nil {
		return nil, problem(httpx.CodeInternal, "build: nil context", nil)
	}
	if p == nil {
		return nil, problem(httpx.CodeInternal, "build: nil project", nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, problem(httpx.CodeCancelled, fmt.Sprintf("bundle cancelled: %v", err), nil)
	}
	switch o.Target {
	case "watchos", "ios", "android", "preview":
	default:
		return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("unknown build target %q", o.Target),
			map[string]any{"field": "target"})
	}
	bo := api.BuildOptions{
		AbsWorkingDir:   p.Dir,
		Bundle:          true,
		Format:          api.FormatIIFE,
		Platform:        api.PlatformNeutral,
		Target:          api.ES2020,
		MainFields:      []string{"module", "main"},
		Conditions:      []string{"smush", "import", "default"},
		Write:           false,
		Metafile:        true,
		LegalComments:   api.LegalCommentsNone,
		Charset:         api.CharsetUTF8,
		JSX:             api.JSXAutomatic,
		JSXImportSource: "react",
		Loader: map[string]api.Loader{
			".ts": api.LoaderTS, ".tsx": api.LoaderTSX, ".js": api.LoaderJS,
			".jsx": api.LoaderJSX, ".json": api.LoaderJSON,
		},
		Define:      map[string]string{"process.env.NODE_ENV": "\"production\""},
		Stdin:       &api.StdinOptions{Contents: stdin, ResolveDir: p.Dir, Sourcefile: sourcefile, Loader: api.LoaderTS},
		Outfile:     "smush-bundle.js",
		Plugins:     []api.Plugin{policyPlugin(p.Dir)},
		LogLevel:    api.LogLevelSilent,
		Color:       api.ColorNever,
		LogOverride: map[string]api.LogLevel{"unsupported-dynamic-import": api.LogLevelWarning},
	}
	if o.Minify {
		bo.MinifyWhitespace = true
		bo.MinifyIdentifiers = true
		bo.MinifySyntax = true
	}
	if o.SourceMap {
		bo.Sourcemap = api.SourceMapExternal
	}

	res := api.Build(bo)
	if len(res.Errors) > 0 {
		return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("build failed: %s", res.Errors[0].Text),
			map[string]any{"diagnostics": diagnosticsFromMessages(res.Errors, p.Dir, "error")})
	}

	mf, err := parseMetafile(res.Metafile)
	if err != nil {
		return nil, err
	}

	// Import policy post-checks on the metafile (B-02 / PKG-04).
	for _, in := range mf.Inputs {
		for _, imp := range in.Imports {
			if imp.Kind == "dynamic-import" {
				return nil, dynamicImportDiagnostic()
			}
		}
	}
	// Every input must resolve to a real file inside the project directory (or
	// the authorized SDK kit directory inside it): relative `../` imports and
	// symlinks pointing out of the project are rejected here even though esbuild
	// happily resolved them (M1-R-003, M2-001). The metafile lists every file the
	// build read, so this also covers imports that are transitive through a
	// dependency and node_modules packages that resolve outside the project.
	if diags := inputEscapeCheck(p.Dir, sourcefile, mf); len(diags) > 0 {
		return nil, problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("import policy: %s", diags[0].Text),
			map[string]any{"diagnostics": diags})
	}
	for _, w := range diagnosticsFromMessages(res.Warnings, p.Dir, "warning") {
		if w.Text != "" && strings.Contains(w.Text, "\"import\" expression will not be bundled") {
			return nil, dynamicImportDiagnostic()
		}
	}
	if diags := lockedPackageCheck(p.Dir, mf); len(diags) > 0 {
		return nil, problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("dependency policy: %s", diags[0].Text),
			map[string]any{"diagnostics": diags})
	}
	// Compare installed package contents against an offline frozen install.
	if err := VerifyFrozenInstallWithOptions(ctx, p.Dir, FrozenInstallOptions{}); err != nil {
		return nil, err
	}

	warnings := diagnosticsFromMessages(res.Warnings, p.Dir, "warning")
	if os.Getenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL") == "1" {
		warnings = append(warnings, Diagnostic{Kind: "warning", Text: "installed package content verification disabled by SMUSH_BUILD_SKIP_FROZEN_INSTALL=1"})
	}
	warnings = append(warnings, evalWarnings(p.Dir, mf)...)

	var bundleBytes []byte
	var sourceMap []byte
	for _, of := range res.OutputFiles {
		switch {
		case strings.HasSuffix(of.Path, ".js"):
			bundleBytes = of.Contents
		case strings.HasSuffix(of.Path, ".js.map"):
			sourceMap = of.Contents
		}
	}
	if bundleBytes == nil {
		return nil, problem(httpx.CodeInternal, "esbuild produced no output", nil)
	}

	// Production React must be in the bundle (docs/research/bundle-size.md §5.4):
	// a development build costs ~2× minified and 77 % of the watch budget here.
	if err := developmentInputProblem(mf, sourcefile); err != nil {
		return nil, err
	}

	limit := sizeLimit(o.Target)
	if len(bundleBytes) > limit {
		return nil, problem(httpx.CodeQuota,
			fmt.Sprintf("bundle is %d bytes, over the %d byte limit for target %s", len(bundleBytes), limit, o.Target),
			map[string]any{"field": "target", "limit": limit, "bytes": len(bundleBytes)})
	}

	// Defense in depth for SDK-01: @smush/testing is rejected at resolve time,
	// but a bundle that carries its marker by any other route (or a test helper
	// that inlines the same fake-bridge code) never ships. The check runs on the
	// finished bytes, so minification cannot hide the marker.
	if bytes.Contains(bundleBytes, []byte(testingMarker)) {
		return nil, testingMarkerProblem()
	}

	inputs := make([]Input, 0, len(mf.Inputs))
	for path, in := range mf.Inputs {
		if path == sourcefile {
			continue // synthetic bootstrap is not an app input
		}
		inputs = append(inputs, Input{Path: path, Bytes: in.Bytes, Package: packageOfInput(path)})
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Path < inputs[j].Path })

	size := newSizeReport(o.Target, o.Minify, len(bundleBytes), limit, inputs)
	warnings = append(warnings, nodeEnvOverrideWarnings(p.Dir, mf)...)
	if int64(size.Bytes)*100 > int64(size.LimitBytes)*sizeWarnPercent {
		warnings = append(warnings, Diagnostic{Kind: "warning", Text: sizeWarningText(size)})
	}

	return &Result{
		Bundle:    bundleBytes,
		SourceMap: sourceMap,
		Metafile:  normalizeMetafile(res.Metafile),
		Inputs:    inputs,
		Warnings:  warnings,
		Bytes:     len(bundleBytes),
		Size:      size,
	}, nil
}

// newSizeReport groups the metafile inputs by package and relates the finished
// bundle to the target's size limit (§5.2).
func newSizeReport(target string, minified bool, outBytes, limit int, inputs []Input) SizeReport {
	byPackage := map[string]*PackageBytes{}
	total := 0
	for _, in := range inputs {
		name := in.Package
		if name == "" {
			name = ProjectInputs
		}
		row := byPackage[name]
		if row == nil {
			row = &PackageBytes{Package: name}
			byPackage[name] = row
		}
		row.Bytes += in.Bytes
		row.Files++
		total += in.Bytes
	}
	rows := make([]PackageBytes, 0, len(byPackage))
	for _, row := range byPackage {
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Bytes != rows[j].Bytes {
			return rows[i].Bytes > rows[j].Bytes
		}
		return rows[i].Package < rows[j].Package
	})
	return SizeReport{
		Target:     target,
		Bytes:      outBytes,
		LimitBytes: limit,
		Percent:    percentOfLimit(outBytes, limit),
		Minified:   minified,
		InputBytes: total,
		Packages:   rows,
	}
}

// percentOfLimit rounds half up; a bundle over the limit reports >100.
func percentOfLimit(outBytes, limit int) int {
	if limit <= 0 {
		return 0
	}
	return (outBytes*100 + limit/2) / limit
}

// sizeWarningText is the §5.2 warning; it is emitted once the bundle passes
// half of the target limit, so a growing bundle is visible before the hard wall.
func sizeWarningText(r SizeReport) string {
	return fmt.Sprintf("bundle is %d%% of the %s limit (%d of %d bytes)", r.Percent, r.Target, r.Bytes, r.LimitBytes)
}

// developmentInputProblem fails the build when the metafile names a React
// development build (§5.4).
func developmentInputProblem(mf *metafile, sourcefile string) error {
	var paths []string
	for path := range mf.Inputs {
		if path == sourcefile {
			continue
		}
		if developmentReactRE.MatchString(path) {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	diags := make([]Diagnostic, 0, len(paths))
	for _, path := range paths {
		diags = append(diags, Diagnostic{File: path, Kind: "error",
			Text: "development React build must not be bundled"})
	}
	return problem(httpx.CodeInvalidArgument, fmt.Sprintf("bundle input %s is a development build; release bundles must contain the production React build (process.env.NODE_ENV is defined as \"production\")", paths[0]),
		map[string]any{"file": paths[0], "field": "bundle", "diagnostics": diags})
}

// nodeEnvOverrideWarnings warns when project (non node_modules) sources assign
// to process.env.NODE_ENV, which would undo the build's production define.
func nodeEnvOverrideWarnings(dir string, mf *metafile) []Diagnostic {
	var diags []Diagnostic
	var paths []string
	for path := range mf.Inputs {
		if path != "" && path[0] != '<' && !isNodeModulesInput(path) {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		data, err := os.ReadFile(dir + "/" + path)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			if loc := nodeEnvAssignRE.FindStringIndex(line); loc != nil {
				diags = append(diags, Diagnostic{
					File: path, Line: i + 1, Column: loc[0] + 1, Kind: "warning",
					Text: "app code assigns to process.env.NODE_ENV; the build defines it as \"production\" and overriding it can pull in the development React build",
				})
			}
		}
	}
	return diags
}

// normalizeMetafile re-serializes the metafile with sorted keys so two equal
// builds produce identical bytes.
func normalizeMetafile(raw string) string {
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	b, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return raw
	}
	return string(b)
}

func parseMetafile(raw string) (*metafile, error) {
	var mf metafile
	if err := json.Unmarshal([]byte(raw), &mf); err != nil {
		return nil, problem(httpx.CodeInternal, fmt.Sprintf("parse esbuild metafile: %v", err), nil)
	}
	return &mf, nil
}

// packageOfInput returns the npm package name for a node_modules input path.
func packageOfInput(path string) string {
	_, end, ok := lastNodeModulesComponent(path)
	if !ok {
		return ""
	}
	rest := path[end+1:]
	segs := strings.Split(rest, "/")
	if strings.HasPrefix(rest, "@") && len(segs) >= 2 {
		return segs[0] + "/" + segs[1]
	}
	return segs[0]
}

func isNodeModulesInput(path string) bool {
	_, _, ok := lastNodeModulesComponent(path)
	return ok
}

// inputEscapeCheck rejects metafile inputs that live outside the project
// directory, following symlinks (M1-R-003, M2-001). It is the second
// containment layer: it judges every file the build actually read, including
// bare-specifier node_modules resolutions and transitive imports from inside a
// dependency. Messages only ever name the project-relative form of the path,
// never an absolute server path.
func inputEscapeCheck(dir, sourcefile string, mf *metafile) []Diagnostic {
	roots := authorizedRoots(dir)
	var diags []Diagnostic
	seen := map[string]bool{}
	paths := make([]string, 0, len(mf.Inputs))
	for path := range mf.Inputs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if path == sourcefile || strings.HasPrefix(path, "<") {
			continue // synthetic bootstrap / virtual module
		}
		abs := filepath.FromSlash(path)
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(dir, abs)
		}
		_, rel, err := checkInputReal(roots, abs)
		if err == nil || seen[rel] {
			continue
		}
		seen[rel] = true
		diags = append(diags, Diagnostic{File: rel, Kind: "error", Text: err.Error()})
	}
	return diags
}

// evalWarnings warns about eval/new Function in project (non node_modules) sources.
func evalWarnings(dir string, mf *metafile) []Diagnostic {
	var diags []Diagnostic
	paths := make([]string, 0, len(mf.Inputs))
	for path := range mf.Inputs {
		if !isNodeModulesInput(path) {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		if !strings.HasSuffix(path, ".js") && !strings.HasSuffix(path, ".ts") &&
			!strings.HasSuffix(path, ".jsx") && !strings.HasSuffix(path, ".tsx") &&
			!strings.HasSuffix(path, ".mjs") {
			continue
		}
		data, err := os.ReadFile(dir + "/" + path)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			if loc := evalRE.FindStringIndex(line); loc != nil {
				diags = append(diags, Diagnostic{
					File: path, Line: i + 1, Column: loc[0] + 1, Kind: "warning",
					Text: "eval() is discouraged in Smush apps; the runtime may reject it",
				})
			}
			if loc := newFunctionRE.FindStringIndex(line); loc != nil {
				diags = append(diags, Diagnostic{
					File: path, Line: i + 1, Column: loc[0] + 1, Kind: "warning",
					Text: "new Function() is discouraged in Smush apps; the runtime may reject it",
				})
			}
		}
	}
	return diags
}

// diagnosticsFromMessages converts esbuild messages, relativizing paths.
func diagnosticsFromMessages(msgs []api.Message, dir, kind string) []Diagnostic {
	out := make([]Diagnostic, 0, len(msgs))
	for _, m := range msgs {
		d := Diagnostic{Text: cleanText(m.Text), Kind: kind}
		if m.Location != nil {
			d.File = relFile(m.Location.File, dir)
			d.Line = m.Location.Line
			d.Column = m.Location.Column + 1 // esbuild columns are 0-based
		}
		out = append(out, d)
	}
	return out
}

func relFile(file, dir string) string {
	if file == "" {
		return ""
	}
	if strings.HasPrefix(file, "<") { // <stdin> etc.
		return file
	}
	rel, err := filepath.Rel(dir, file)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(file)
	}
	return filepath.ToSlash(rel)
}

func cleanText(s string) string {
	// Plugin notes are appended after a newline by esbuild in some paths.
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// Sha256 is a helper for deterministic output reporting.
func Sha256(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// declaresDependency reports whether package.json lists name in dependencies
// or devDependencies.
func declaresDependency(dir, name string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return false
	}
	var pj struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(data, &pj) != nil {
		return false
	}
	_, a := pj.Dependencies[name]
	_, b := pj.DevDependencies[name]
	return a || b
}
