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
	Locked       bool // require --frozen-lockfile (default true for generated apps)
	AllowNetwork bool // registry access requires separate approval
	PnpmPath     string
	Timeout      time.Duration
}

// DepsReport is the dependency report produced by CheckDeps/InstallDeps.
type DepsReport struct {
	Packages []string     // dependency names from package.json
	Rejected []Diagnostic // policy rejections (kind "error")
	Command  []string     // the pnpm command that was run (InstallDeps only)
}

const approvedRegistry = "https://registry.npmjs.org/"

// CheckDeps parses package.json / pnpm-lock.yaml / .npmrc and applies the
// PKG-04 default-deny rules without executing anything.
func CheckDeps(dir string) (*DepsReport, error) {
	rep := &DepsReport{}
	pj, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return rep, nil // no package.json: no dependencies
		}
		return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("read package.json: %v", err),
			map[string]any{"file": "package.json"})
	}
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(pj, &manifest); err != nil {
		return nil, problem(httpx.CodeInvalidArgument, fmt.Sprintf("parse package.json: %v", err),
			map[string]any{"file": "package.json"})
	}
	specs := map[string]string{}
	for name, spec := range manifest.Dependencies {
		specs[name] = spec
	}
	for name, spec := range manifest.DevDependencies {
		specs[name] = spec
	}
	names := make([]string, 0, len(specs))
	for name := range specs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec := specs[name]
		switch {
		case strings.HasPrefix(spec, "git+") || strings.HasPrefix(spec, "git://") ||
			strings.HasPrefix(spec, "github:") || strings.HasPrefix(spec, "git:"):
			rep.Rejected = append(rep.Rejected, Diagnostic{File: "package.json", Kind: "error",
				Text: fmt.Sprintf("dependency %s uses git spec %q; git dependencies are not allowed for generated apps (PKG-04)", name, spec)})
		case strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://"):
			rep.Rejected = append(rep.Rejected, Diagnostic{File: "package.json", Kind: "error",
				Text: fmt.Sprintf("dependency %s uses URL spec %q; only registry versions are allowed (PKG-04)", name, spec)})
		case strings.HasPrefix(spec, "file:"):
			target := strings.TrimPrefix(spec, "file:")
			abs := filepath.Join(dir, filepath.FromSlash(target))
			if rel, rerr := filepath.Rel(dir, abs); rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				rep.Rejected = append(rep.Rejected, Diagnostic{File: "package.json", Kind: "error",
					Text: fmt.Sprintf("dependency %s uses file: spec %q that escapes the project directory", name, spec)})
			}
		}
	}
	rep.Packages = names

	// .npmrc: only the approved registry may be configured.
	if rc, err := os.ReadFile(filepath.Join(dir, ".npmrc")); err == nil {
		for _, line := range strings.Split(string(rc), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				k, v, ok = strings.Cut(line, " ")
			}
			if !ok {
				continue
			}
			if strings.TrimSpace(k) == "registry" {
				val := strings.TrimSpace(v)
				if !strings.HasSuffix(val, "/") {
					val += "/"
				}
				if val != approvedRegistry {
					rep.Rejected = append(rep.Rejected, Diagnostic{File: ".npmrc", Kind: "error",
						Text: fmt.Sprintf("custom registry %q is not allowed; only %s may be used (PKG-04)", strings.TrimSpace(v), approvedRegistry)})
				}
			}
		}
	}

	// pnpm-lock.yaml: packages flagged requiresBuild must not be installed
	// with lifecycle scripts running.
	if lock, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml")); err == nil {
		for _, d := range lockfileBuildScripts(string(lock)) {
			rep.Rejected = append(rep.Rejected, Diagnostic{File: "pnpm-lock.yaml", Kind: "error", Text: d})
		}
	}
	sortStrings(rep.Rejected)
	return rep, nil
}

var snapshotKeyRE = regexp.MustCompile(`^  (\S+@\S+):\s*$`)

// lockfileBuildScripts finds snapshot entries with "requiresBuild: true" and
// returns a rejection message per package.
func lockfileBuildScripts(lock string) []string {
	var out []string
	current := ""
	for _, line := range strings.Split(lock, "\n") {
		if m := snapshotKeyRE.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			current = "" // some other top-level entry
		}
		if strings.TrimSpace(line) == "requiresBuild: true" && current != "" {
			name := current
			if at := lastAtSep(name); at > 0 {
				name = name[:at]
			}
			out = append(out, fmt.Sprintf("package %s requires build scripts (preinstall/install/postinstall); "+
				"lifecycle scripts are disabled by default for generated apps (PKG-04)", name))
			current = ""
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
// minimal environment (PKG-04). Never invoked automatically.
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
