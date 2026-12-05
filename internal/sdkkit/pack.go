package sdkkit

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

const smushModulePath = "github.com/dbirks/smush"

// PackOptions configures Pack.
type PackOptions struct {
	OutputDir string
	StartDir  string
	PnpmPath  string
}

// PackResult is returned by Pack.
type PackResult struct {
	OutputDir           string         `json:"outputDir"`
	KitVersion          string         `json:"kitVersion"`
	Packages            []PackageEntry `json:"packages"`
	CapabilitiesCatalog string         `json:"capabilitiesCatalog"`
	ReactVersion        string         `json:"reactVersion"`
}

// FindRepoRoot walks up from startDir looking for a go.mod that declares the
// github.com/dbirks/smush module. The walk itself is shared with the CLI's preview checkout
// detection through FindSmushRepo; FindRepoRoot keeps the resolution failures as problems so a
// caller can tell "cannot look" from "not a checkout".
func FindRepoRoot(startDir string) (string, bool, error) {
	start, err := absStartDir(startDir)
	if err != nil {
		return "", false, err
	}
	root, ok := FindSmushRepo(start)
	return root, ok, nil
}

// absStartDir resolves startDir (or the process working directory when empty) to an absolute path.
func absStartDir(startDir string) (string, error) {
	if startDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", httpx.Errorf(httpx.CodeInternal, "getwd: %v", err)
		}
		startDir = cwd
	}
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "resolve directory %q: %v", startDir, err)
	}
	return abs, nil
}

// FindSmushRepo walks up from startDir (an empty startDir begins at the process working directory)
// and reports the first directory whose go.mod declares the Smush module, per IsSmushGoMod. It
// returns false when the walk reaches the filesystem root, when startDir does not exist or cannot be
// resolved; callers that must distinguish "cannot look" from "not a checkout" use FindRepoRoot.
func FindSmushRepo(startDir string) (string, bool) {
	cur, err := absStartDir(startDir)
	if err != nil {
		return "", false
	}
	for {
		if IsSmushGoMod(filepath.Join(cur, "go.mod")) {
			return cur, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

// IsSmushGoMod reports whether the go.mod at path declares the Smush module, tolerating
// tab separators, comments and blank lines. The CLI's checkout detection shares it; prefer
// FindSmushRepo, which takes a directory and does the upward walk.
func IsSmushGoMod(path string) bool { return isSmushGoMod(path) }

func isSmushGoMod(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "module ") || strings.HasPrefix(line, "module\t") {
			mod := strings.TrimSpace(strings.TrimPrefix(line, "module"))
			if i := strings.Index(mod, "//"); i >= 0 {
				mod = strings.TrimSpace(mod[:i])
			}
			return mod == smushModulePath
		}
	}
	return false
}

// Pack shells `pnpm sdk:pack -- --output DIR` when run inside a Smush source
// checkout. Outside a checkout it returns UNAVAILABLE.
func Pack(ctx context.Context, opts PackOptions) (*PackResult, error) {
	if strings.TrimSpace(opts.OutputDir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "--output is required")
	}
	absOut, err := filepath.Abs(opts.OutputDir)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve output directory %q: %v", opts.OutputDir, err)
	}
	repoRoot, ok, err := FindRepoRoot(opts.StartDir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "run from a Smush source checkout, or use a prebuilt kit")
	}

	pnpm := opts.PnpmPath
	if pnpm == "" {
		pnpm = "pnpm"
	}
	cmd := exec.CommandContext(ctx, pnpm, "sdk:pack", "--", "--output", absOut)
	cmd.Dir = repoRoot
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, httpx.Errorf(httpx.CodeTimeout, "pnpm sdk:pack timed out: %v", ctx.Err())
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "pnpm sdk:pack failed: %v\n%s", err, strings.TrimSpace(buf.String()))
	}

	manifest, _, err := VerifyKit(absOut)
	if err != nil {
		return nil, fmt.Errorf("verify packed kit: %w", err)
	}
	return &PackResult{
		OutputDir:           absOut,
		KitVersion:          manifest.KitVersion,
		Packages:            manifest.Packages,
		CapabilitiesCatalog: manifest.CapabilitiesCatalog,
		ReactVersion:        manifest.ReactVersion,
	}, nil
}
