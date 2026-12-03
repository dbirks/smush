package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// minNodeMajor is docs/ARCHITECTURE.md §1 (Node >= 26 for repo development only).
const minNodeMajor = 26

// ciCheck is the O-01 "CI prerequisites" check. It runs only with Options.Dev (`smush doctor --dev`):
// a deployed instance must not warn about absent development tools.
//
// Every tool is looked up through the injected LookPath and versioned through the injected RunCommand,
// so the check is deterministic under test.
func (e *env) ciCheck(ctx context.Context) Check {
	if e.repoRoot == "" {
		return check("ci-prereqs", "CI prerequisites", StatusSkip, "No repository root found from the working directory",
			"Run doctor inside the checkout, or pass a repository root, to check development tools.")
	}
	want, pmWarn := e.pnpmPinned()
	var lines []string
	status := StatusOK
	note := func(s, line string) {
		if severity(s) > severity(status) {
			status = s
		}
		lines = append(lines, line)
	}

	goPath, err := e.lookPath("go")
	if err != nil {
		note(StatusFail, "go: not found")
	} else {
		out, err := e.runTrimmed(ctx, "go", "version")
		if err != nil {
			note(StatusWarn, "go: found at "+goPath+" but `go version` failed: "+firstLine(err.Error()))
		} else {
			v := parseGoVersion(out)
			if v == "" {
				note(StatusWarn, "go: unparsable version output "+firstLine(out))
			} else if compareDotVersion(v, minGoVersion(e)) < 0 {
				note(StatusFail, fmt.Sprintf("go %s is older than go.mod requires (%s)", v, minGoVersion(e)))
			} else {
				note(StatusOK, "go "+v+" ok")
			}
		}
	}

	nodePath, err := e.lookPath("node")
	if err != nil {
		note(StatusFail, "node: not found")
	} else {
		out, err := e.runTrimmed(ctx, "node", "--version")
		if err != nil {
			note(StatusWarn, "node: found at "+nodePath+" but `node --version` failed: "+firstLine(err.Error()))
		} else {
			major, ok := parseNodeMajor(out)
			if !ok {
				note(StatusWarn, "node: unparsable version output "+firstLine(out))
			} else if major < minNodeMajor {
				note(StatusFail, fmt.Sprintf("node v%d is older than §1 requires (>= %d)", major, minNodeMajor))
			} else {
				note(StatusOK, "node "+out+" ok (>= "+strconv.Itoa(minNodeMajor)+")")
			}
		}
	}

	pnpmPath, err := e.lookPath("pnpm")
	if err != nil {
		note(StatusFail, "pnpm: not found")
	} else if want == "" {
		note(StatusWarn, "pnpm: found at "+pnpmPath+"; "+fallback(pmWarn, "packageManager is unreadable"))
	} else {
		out, err := e.runTrimmed(ctx, "pnpm", "--version")
		if err != nil {
			note(StatusWarn, "pnpm: `pnpm --version` failed: "+firstLine(err.Error()))
		} else if out != want {
			note(StatusFail, fmt.Sprintf("pnpm %s does not match packageManager pnpm@%s", out, want))
		} else {
			note(StatusOK, "pnpm "+out+" matches packageManager")
		}
	}

	if _, err := e.lookPath("gitleaks"); err != nil {
		note(StatusFail, "gitleaks: not found (scripts/secret-scan.sh runs it before every push)")
	} else {
		note(StatusOK, "gitleaks ok")
	}

	remedy := ""
	if status != StatusOK {
		remedy = "Install or fix the tools above; see the pinned versions in docs/ARCHITECTURE.md §1 and `make verify`."
	}
	return check("ci-prereqs", "CI prerequisites", status, strings.Join(lines, "; ")+" (repo "+e.repoRoot+")", remedy)
}

// pnpmPinned reads packageManager from the repository package.json. It returns the pinned version and
// a warning string for a missing or malformed file (a warn, not a fail: the tools may still be right).
func (e *env) pnpmPinned() (string, string) {
	if e.opts.PackageManagerFile != "" {
		raw, err := e.fs.ReadFile(e.opts.PackageManagerFile)
		if err != nil {
			return "", "packageManager file unreadable"
		}
		return pnpmFromPackageJSON(raw)
	}
	raw, err := e.fs.ReadFile(filepath.Join(e.repoRoot, "package.json"))
	if err != nil {
		if errorsIsNotFound(err) {
			return "", "no package.json in " + e.repoRoot
		}
		return "", "package.json unreadable"
	}
	return pnpmFromPackageJSON(raw)
}

func pnpmFromPackageJSON(raw []byte) (string, string) {
	var doc struct {
		PackageManager string `json:"packageManager"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", "package.json is not valid JSON"
	}
	name, ver, ok := strings.Cut(doc.PackageManager, "@")
	if !ok || name != "pnpm" || ver == "" {
		return "", fmt.Sprintf("packageManager %q is not a pnpm pin", doc.PackageManager)
	}
	return ver, ""
}

// minGoVersion reads the go directive from go.mod (the repo's own floor). Falls back to the toolchain
// the binary was built with when go.mod cannot be read.
func minGoVersion(e *env) string {
	if raw, err := e.fs.ReadFile(filepath.Join(e.repoRoot, "go.mod")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if rest, ok := strings.CutPrefix(line, "go "); ok {
				return strings.TrimSpace(rest)
			}
		}
	}
	return trimPatch(goVersionNumber())
}

func trimPatch(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) >= 3 {
		return strings.Join(parts[:2], ".")
	}
	return v
}

// parseGoVersion extracts "1.27.4" from `go version go1.27.4 linux/amd64`. Toolchain suffixes
// (go1.27.4-X:nodwarf5) are trimmed so the detail reads as a version.
func parseGoVersion(out string) string {
	for _, f := range strings.Fields(out) {
		rest, ok := strings.CutPrefix(f, "go")
		if !ok || rest == "" || rest[0] < '0' || rest[0] > '9' {
			continue
		}
		end := 0
		for end < len(rest) && (rest[end] == '.' || rest[end] >= '0' && rest[end] <= '9') {
			end++
		}
		return rest[:end]
	}
	return ""
}

// parseNodeMajor turns "v26.13.1" into 26.
func parseNodeMajor(out string) (int, bool) {
	v := strings.TrimPrefix(strings.TrimSpace(out), "v")
	major, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(major)
	return n, err == nil && n > 0
}

// compareDotVersion compares dotted numeric versions; missing components count as zero.
func compareDotVersion(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		x, y := 0, 0
		if i < len(as) {
			x = atoiPrefix(as[i])
		}
		if i < len(bs) {
			y = atoiPrefix(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func atoiPrefix(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// fallback renders def when the injected reader reported nothing usable.
func fallback(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func severity(s string) int {
	switch s {
	case StatusFail:
		return 3
	case StatusWarn:
		return 2
	case StatusOK:
		return 1
	default:
		return 0
	}
}
