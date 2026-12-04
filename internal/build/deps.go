package build

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// DepsOptions controls InstallDeps (PKG-04).
type DepsOptions struct {
	// Locked is kept for call compatibility: generated-app installs always run
	// with --frozen-lockfile, because relaxing it would let pnpm rewrite the
	// lockfile the dependency report was produced from.
	Locked       bool
	AllowNetwork bool // registry access requires separate approval (--offline when false)
	PnpmPath     string
	Timeout      time.Duration
	// StoreDir, when set, is passed as --store-dir: the frozen-install verification names the HOST
	// user's store explicitly (see hostStoreDir), because pnpm otherwise picks a store per filesystem
	// (and from rc files under HOME, which this install replaces), so an offline install in a temp copy
	// could look in a different, empty store. The value never comes from the project (M2-002).
	StoreDir string
}

// DepsReport is the dependency report produced by CheckDeps/InstallDeps.
type DepsReport struct {
	Packages []string     // dependency names from package.json
	Rejected []Diagnostic // policy rejections (kind "error")
	Command  []string     // the pnpm command that was run (InstallDeps only)
}

const approvedRegistry = "https://registry.npmjs.org/"

// pnpmfileHooks are the install-time hook files pnpm executes from the project
// directory; names are compared with strings.EqualFold (see CheckDeps).
var pnpmfileHooks = []string{".pnpmfile.cjs", ".pnpmfile.mjs", ".pnpmfile.js"}

// CheckDeps parses package.json / pnpm-lock.yaml / .npmrc and applies the
// PKG-04 default-deny rules without executing anything.
func CheckDeps(dir string) (*DepsReport, error) {
	rep := &DepsReport{}
	var manifest struct {
		Dependencies         map[string]string `json:"dependencies"`
		DevDependencies      map[string]string `json:"devDependencies"`
		OptionalDependencies map[string]string `json:"optionalDependencies"`
		PeerDependencies     map[string]string `json:"peerDependencies"`
		Resolutions          map[string]string `json:"resolutions"`
		Pnpm                 struct {
			Overrides map[string]any `json:"overrides"`
		} `json:"pnpm"`
	}
	pj, err := os.ReadFile(filepath.Join(dir, "package.json"))
	switch {
	case err != nil && !os.IsNotExist(err):
		return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("read package.json: %v", err),
			map[string]any{"file": "package.json"})
	case err == nil:
		if err := json.Unmarshal(pj, &manifest); err != nil {
			return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("parse package.json: %v", err),
				map[string]any{"file": "package.json"})
		}
	}
	// Every map that can name something to fetch (M1-R-005): optional and peer
	// dependencies install like the others, and resolutions / pnpm.overrides can
	// retarget any dependency to an arbitrary source.
	specs := map[string]string{}
	installed := map[string]bool{}
	add := func(m map[string]string, isInstalled bool) {
		for name, spec := range m {
			specs[name] = spec
			if isInstalled {
				installed[name] = true
			}
		}
	}
	add(manifest.Dependencies, true)
	add(manifest.DevDependencies, true)
	add(manifest.OptionalDependencies, true)
	add(manifest.PeerDependencies, false)
	add(manifest.Resolutions, false)
	for path, spec := range flattenOverrides("pnpm.overrides", manifest.Pnpm.Overrides) {
		specs[path] = spec
	}

	names := make([]string, 0, len(specs))
	for name := range specs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if msg := checkSpec(dir, name, specs[name]); msg != "" {
			rep.Rejected = append(rep.Rejected, Diagnostic{File: "package.json", Kind: "error", Text: msg})
		}
	}
	for _, name := range names {
		if installed[name] {
			rep.Packages = append(rep.Packages, name)
		}
	}

	// .pnpmfile.* hooks run inside pnpm even with --ignore-scripts (M1-R-005).
	// Matched against the directory listing with case-insensitive names: pnpm's own
	// lookup also matches a differently spelled hook on a case-insensitive
	// filesystem (macOS, Windows), and the reverse — a `.PNPMFILE.CJS` on Linux —
	// must not read as an innocuous file (M2-002 / RR-003).
	if entries, err := os.ReadDir(dir); err == nil {
		seen := map[string]bool{}
		for _, e := range entries {
			for _, hook := range pnpmfileHooks {
				if !seen[hook] && !e.IsDir() && strings.EqualFold(e.Name(), hook) {
					seen[hook] = true
					rep.Rejected = append(rep.Rejected, Diagnostic{File: hook, Kind: "error",
						Text: fmt.Sprintf("%s is executed by pnpm during install even with --ignore-scripts and is not allowed for generated apps (PKG-04)", hook)})
				}
			}
		}
	} else {
		// The listing is unavailable; fall back to naming the files directly.
		for _, hook := range pnpmfileHooks {
			if _, err := os.Stat(filepath.Join(dir, hook)); err == nil {
				rep.Rejected = append(rep.Rejected, Diagnostic{File: hook, Kind: "error",
					Text: fmt.Sprintf("%s is executed by pnpm during install even with --ignore-scripts and is not allowed for generated apps (PKG-04)", hook)})
			}
		}
	}

	// .npmrc: only the approved registry may be configured, and no network,
	// credential or lifecycle-script settings.
	if rc, err := os.ReadFile(filepath.Join(dir, ".npmrc")); err == nil {
		rep.Rejected = append(rep.Rejected, checkNpmrc(string(rc))...)
	}

	// pnpm-lock.yaml: packages flagged requiresBuild must not be installed
	// with lifecycle scripts running.
	if lock, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml")); err == nil {
		for _, pkg := range parsePnpmLock(lock).buildScriptPackages() {
			rep.Rejected = append(rep.Rejected, Diagnostic{File: "pnpm-lock.yaml", Kind: "error",
				Text: fmt.Sprintf("package %s requires build scripts (preinstall/install/postinstall); "+
					"lifecycle scripts are disabled by default for generated apps (PKG-04)", pkg)})
		}
	}
	sortStrings(rep.Rejected)
	return rep, nil
}

// flattenOverrides returns every replacement spec in a pnpm.overrides tree,
// keyed by its path (e.g. "pnpm.overrides.foo").
func flattenOverrides(path string, v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case string:
		out[path] = t
	case map[string]any:
		for k, child := range t {
			for pk, pv := range flattenOverrides(path+"."+k, child) {
				out[pk] = pv
			}
		}
	}
	return out
}

// checkSpec returns a rejection message for a dependency spec that is not a
// plain registry version, or "" when the spec is allowed (PKG-04).
func checkSpec(dir, name, spec string) string {
	s := strings.TrimSpace(spec)
	switch {
	case s == "":
		return fmt.Sprintf("dependency %s has an empty spec; use an exact registry version (PKG-04)", name)
	case strings.HasPrefix(s, "git+") || strings.HasPrefix(s, "git://") ||
		strings.HasPrefix(s, "git:") || strings.HasPrefix(s, "github:") ||
		strings.HasPrefix(s, "gitlab:") || strings.HasPrefix(s, "bitbucket:"):
		return fmt.Sprintf("dependency %s uses git spec %q; git dependencies are not allowed for generated apps (PKG-04)", name, spec)
	case strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://"):
		return fmt.Sprintf("dependency %s uses URL spec %q; only registry versions are allowed (PKG-04)", name, spec)
	case genericURLSpec(s):
		return fmt.Sprintf("dependency %s uses non-registry spec %q; only registry versions are allowed (PKG-04)", name, spec)
	case strings.HasPrefix(s, "/"), strings.HasPrefix(s, "~"), strings.HasPrefix(s, "./"), strings.HasPrefix(s, "../"):
		return fmt.Sprintf("dependency %s uses local path spec %q; generated apps may only depend on registry packages (PKG-04)", name, spec)
	case strings.HasPrefix(s, "link:"), strings.HasPrefix(s, "workspace:"),
		strings.HasPrefix(s, "portal:"), strings.HasPrefix(s, "catalog:"):
		return fmt.Sprintf("dependency %s uses local spec %q; generated apps may only depend on registry packages (PKG-04)", name, spec)
	case strings.HasPrefix(s, "file:"):
		target := strings.TrimPrefix(s, "file:")
		abs := filepath.Join(dir, filepath.FromSlash(target))
		if rel, rerr := filepath.Rel(dir, abs); rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Sprintf("dependency %s uses file: spec %q that escapes the project directory", name, spec)
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return fmt.Sprintf("dependency %s uses file: spec %q that cannot be resolved inside the project directory", name, spec)
		}
		if !inside(dir, real) {
			return fmt.Sprintf("dependency %s uses file: spec %q that resolves outside the project directory through a symlink", name, spec)
		}
	}
	return ""
}

var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// genericURLSpec reports any spec carrying a URL scheme that is not a plain
// git/http URL, e.g. `tarball+https://…` or `sftp://…` (M1-R-005).
func genericURLSpec(s string) bool {
	if schemeRE.MatchString(s) {
		return true
	}
	return strings.Contains(s, "://")
}

// npmrcAllowed are the only .npmrc settings a generated app may set. Everything
// else (scoped registries, proxies, credentials, hook or script switches) is
// rejected: .npmrc is project-authored and fully attacker-controlled (PKG-04).
var npmrcAllowed = map[string]bool{
	"registry": true, "engine-strict": true, "audit": true, "fund": true,
	"update-notifier": true, "loglevel": true, "color": true, "progress": true,
}

var (
	proxyKeyRE  = regexp.MustCompile(`(?i)(^|[-_])proxy$|^https?-agent$|^local-address$`)
	credKeyRE   = regexp.MustCompile(`(?i)_auth|token|password|username|certfile|keyfile|^ca$|^cafile$|^sso-`)
	scriptKeyRE = regexp.MustCompile(`(?i)script|pnpmfile|shell|node-version|^runtime$|patch`)
)

// checkNpmrc returns a diagnostic for every .npmrc setting a generated app may
// not use (M1-R-005: registry bypasses, proxies, credentials, hooks, scripts).
func checkNpmrc(rc string) []Diagnostic {
	var out []Diagnostic
	d := func(text string) {
		out = append(out, Diagnostic{File: ".npmrc", Kind: "error", Text: text})
	}
	for _, line := range strings.Split(rc, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			k, v, ok = strings.Cut(line, " ")
		}
		if !ok {
			d(".npmrc line without a value is not allowed; only the approved registry may be configured (PKG-04)")
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch {
		case key == "registry":
			norm := val
			if !strings.HasSuffix(norm, "/") {
				norm += "/"
			}
			if norm != approvedRegistry {
				d(fmt.Sprintf("custom registry %q is not allowed; only %s may be used (PKG-04)", val, approvedRegistry))
			}
		case !npmrcAllowed[key]:
			switch {
			case credKeyRE.MatchString(key):
				d(fmt.Sprintf(".npmrc setting %q carries a credential; generated-app installs never receive credentials (PKG-04)", key))
			case proxyKeyRE.MatchString(key):
				d(fmt.Sprintf(".npmrc setting %q routes the install through a proxy; network policy is controlled by the server (PKG-04)", key))
			case strings.HasSuffix(key, ":registry") || strings.Contains(key, "registry"):
				d(fmt.Sprintf("registry override %q is not allowed; dependencies must come from %s (PKG-04)", key, approvedRegistry))
			case scriptKeyRE.MatchString(key):
				d(fmt.Sprintf(".npmrc setting %q can enable lifecycle scripts or install-time code execution; installs run with --ignore-scripts (PKG-04)", key))
			default:
				d(fmt.Sprintf(".npmrc setting %q is not allowed for generated apps; only the approved registry may be configured (PKG-04)", key))
			}
		}
	}
	return out
}

func sortStrings(d []Diagnostic) {
	for i := 1; i < len(d); i++ {
		for j := i; j > 0 && d[j].Text < d[j-1].Text; j-- {
			d[j], d[j-1] = d[j-1], d[j]
		}
	}
}

// InstallDeps runs CheckDeps, then a frozen, script-less pnpm install in a
// minimal environment (PKG-04). Never invoked automatically. Without
// DepsOptions.AllowNetwork the install runs with --offline, so it can only use
// packages already present in the pnpm store (B-02, PKG-04).
func InstallDeps(ctx context.Context, dir string, o DepsOptions) (*DepsReport, error) {
	rep, err := CheckDeps(dir)
	if err != nil {
		return nil, err
	}
	if len(rep.Rejected) > 0 {
		return rep, problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("%d dependencies rejected by policy; run smush deps install only after fixing package.json", len(rep.Rejected)),
			map[string]any{"diagnostics": rep.Rejected})
	}
	pnpm := o.PnpmPath
	if pnpm == "" {
		pnpm = "pnpm"
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"install", "--frozen-lockfile", "--ignore-scripts", "--config.side-effects-cache=false"}
	if !o.AllowNetwork {
		args = append(args, "--offline")
	}
	if o.StoreDir != "" {
		args = append(args, "--store-dir="+o.StoreDir)
	}
	rep.Command = append([]string{pnpm}, args...)

	home, err := os.MkdirTemp("", "smush-deps-home")
	if err != nil {
		return nil, problem(httpx.CodeInternal, fmt.Sprintf("temp home: %v", err), nil)
	}
	defer os.RemoveAll(home)

	cmd := exec.CommandContext(cctx, pnpm, args...)
	cmd.Dir = dir
	// Minimal environment: no npm tokens or other user credentials leak in.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
	}
	// Preserve access to the local pnpm content store without exposing home credentials.
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			dataHome = filepath.Join(userHome, ".local", "share")
		}
	}
	if dataHome != "" {
		cmd.Env = append(cmd.Env, "XDG_DATA_HOME="+dataHome)
	}
	cacheHome := os.Getenv("XDG_CACHE_HOME")
	if cacheHome == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			cacheHome = filepath.Join(userHome, ".cache")
		}
	}
	if cacheHome != "" {
		cmd.Env = append(cmd.Env, "XDG_CACHE_HOME="+cacheHome)
	}
	var buf bytes.Buffer
	cmd.Stdout = &limitWriter{buf: &buf}
	cmd.Stderr = &limitWriter{buf: &buf}
	if err := cmd.Run(); err != nil {
		code := httpx.CodeInternal
		if cctx.Err() != nil {
			code = httpx.CodeTimeout
		}
		return rep, problem(code, fmt.Sprintf("pnpm install failed: %v\n%s", err, strings.TrimSpace(buf.String())),
			map[string]any{"file": "pnpm-lock.yaml"})
	}
	return rep, nil
}

const maxDepsOutput = 64 << 10

type limitWriter struct {
	buf   *bytes.Buffer
	total int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	room := maxDepsOutput - w.total
	if room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
			w.total = maxDepsOutput
			return len(p), nil
		}
		w.buf.Write(p)
		w.total += len(p)
	}
	return len(p), nil // count as consumed but drop
}

var _ io.Writer = (*limitWriter)(nil)
