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
// github.com/dbirks/smush module.
func FindRepoRoot(startDir string) (string, bool, error) {
	if startDir == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return "", false, httpx.Errorf(httpx.CodeInternal, "getwd: %v", err)
		}
	}
	cur, err := filepath.Abs(startDir)
	if err != nil {
		return "", false, httpx.Errorf(httpx.CodeInvalidArgument, "resolve directory %q: %v", startDir, err)
	}
	for {
		goModPath := filepath.Join(cur, "go.mod")
		if info, err := os.Stat(goModPath); err == nil && !info.IsDir() {
			if isSmushGoMod(goModPath) {
				return cur, true, nil
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false, nil
		}
		cur = parent
	}
}

// IsSmushGoMod reports whether the go.mod at path declares the Smush module, tolerating
// tab separators, comments and blank lines. The CLI's checkout detection shares it.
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
