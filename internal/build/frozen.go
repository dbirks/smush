package build

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Frozen install verification compares installed content with an offline,
// script-less frozen install. The pnpm store must already contain dependencies.

// FrozenInstallOptions controls VerifyFrozenInstall.
type FrozenInstallOptions struct {
	PnpmPath string        // defaults to $SMUSH_BUILD_PNPM or "pnpm"
	Timeout  time.Duration // defaults to 5 minutes
	// AllowNetwork lets the verification install reach the approved registry.
	// Without it the install runs --offline and can only use the local store.
	AllowNetwork bool
}

// VerifyFrozenInstall re-installs the project's lockfile with
// `pnpm install --frozen-lockfile --ignore-scripts` in an isolated copy of the
// project and compares the resulting node_modules package trees with the ones
// already in the project directory. A package whose contents differ, or which
// the frozen install cannot produce, is an error.
//
// SMUSH_BUILD_SKIP_FROZEN_INSTALL=1 explicitly disables this check.
func VerifyFrozenInstall(projectDir string) error {
	return VerifyFrozenInstallWithOptions(context.Background(), projectDir, FrozenInstallOptions{})
}

// VerifyFrozenInstallWithOptions is VerifyFrozenInstall with a context and
// options; it is the form bundle() calls.
func VerifyFrozenInstallWithOptions(ctx context.Context, projectDir string, o FrozenInstallOptions) error {
	if os.Getenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL") == "1" {
		return nil
	}
	// Only projects that carry both a dependency manifest and installed content
	// can be verified: the copy pnpm installs into needs package.json, and
	// without node_modules there is nothing to compare against.
	for _, need := range []string{"node_modules", "package.json"} {
		if _, err := os.Stat(filepath.Join(projectDir, need)); err != nil {
			if need == "node_modules" && os.IsNotExist(err) {
				return nil
			}
			return problem(httpx.CodeInvalidArgument, fmt.Sprintf("frozen install verification requires %s: %v", need, err), nil)
		}
	}
	pnpm := o.PnpmPath
	if pnpm == "" {
		pnpm = os.Getenv("SMUSH_BUILD_PNPM")
	}
	if pnpm == "" {
		pnpm = "pnpm"
	}
	copied, err := copyProjectForVerification(projectDir)
	if err != nil {
		return problem(httpx.CodeInternal, fmt.Sprintf("prepare frozen-install verification: %v", err), nil)
	}
	defer os.RemoveAll(copied)

	if _, err := InstallDeps(ctx, copied, DepsOptions{
		Locked: true, AllowNetwork: o.AllowNetwork, PnpmPath: pnpm, Timeout: o.Timeout,
		StoreDir: projectStoreDir(projectDir),
	}); err != nil {
		return err
	}
	if diags := frozenInstallCompare(projectDir, copied); len(diags) > 0 {
		return problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("frozen install verification: %s", diags[0].Text),
			map[string]any{"diagnostics": diags, "file": "pnpm-lock.yaml"})
	}
	return nil
}

var storeDirLine = regexp.MustCompile(`(?m)^\s*"?storeDir"?\s*:\s*"?([^"\r\n]+?)"?\s*,?\s*$`)
var storeVersionSuffix = regexp.MustCompile(`[\\/]v[0-9]+$`)

// projectStoreDir returns the pnpm store the project's own install used, as recorded in
// node_modules/.modules.yaml, without pnpm's layout-version suffix (pnpm appends it again), or "" when
// the file or key is absent (pnpm then chooses its default store).
func projectStoreDir(projectDir string) string {
	b, err := os.ReadFile(filepath.Join(projectDir, "node_modules", ".modules.yaml"))
	if err != nil {
		return ""
	}
	m := storeDirLine.FindSubmatch(b)
	if m == nil {
		return ""
	}
	dir := strings.TrimSpace(string(m[1]))
	if !filepath.IsAbs(dir) {
		return ""
	}
	return storeVersionSuffix.ReplaceAllString(dir, "")
}

// copyProjectForVerification copies the parts of the project an install needs
// (manifests, lockfile, npmrc, vendored SDK kit) into a fresh temp directory,
// without node_modules, so the verification install cannot write into the
// project it is checking.
func copyProjectForVerification(projectDir string) (string, error) {
	dst, err := os.MkdirTemp("", "smush-frozen")
	if err != nil {
		return "", err
	}
	skip := map[string]bool{"node_modules": true, ".git": true}
	err = filepath.WalkDir(projectDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(projectDir, path)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		base := filepath.Base(filepath.FromSlash(rel))
		if d.IsDir() && skip[base] {
			return filepath.SkipDir
		}
		if !d.IsDir() && skip[base] {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Never copy symlinks: the copy is the trusted side of the
			// comparison, so only real files count.
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target)
	})
	if err != nil {
		os.RemoveAll(dst)
		return "", err
	}
	return dst, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// frozenInstallCompare reports every package directory that the project has but
// the frozen install produced differently (or not at all).
func frozenInstallCompare(projectDir, copiedDir string) []Diagnostic {
	installed, err := packageDirsUnder(filepath.Join(projectDir, "node_modules"))
	if err != nil {
		return []Diagnostic{{File: "node_modules", Kind: "error", Text: err.Error()}}
	}
	var diags []Diagnostic
	for _, rel := range installed {
		want := filepath.Join(copiedDir, filepath.FromSlash(rel))
		if _, err := os.Stat(want); err != nil {
			diags = append(diags, Diagnostic{File: rel, Kind: "error",
				Text: fmt.Sprintf("%s: a frozen install of pnpm-lock.yaml does not produce this package directory (PKG-04)", rel)})
			continue
		}
		a, aerr := digestResolvedPackage(projectDir, filepath.Join(projectDir, filepath.FromSlash(rel)))
		b, berr := digestResolvedPackage(copiedDir, want)
		if aerr != nil || berr != nil {
			msg := append([]string{}, "cannot read the installed package tree")
			if aerr != nil {
				msg = append(msg, aerr.Error())
			}
			if berr != nil {
				msg = append(msg, berr.Error())
			}
			diags = append(diags, Diagnostic{File: rel, Kind: "error",
				Text: fmt.Sprintf("%s: %s", rel, strings.Join(msg, ": "))})
			continue
		}
		if a != b {
			diags = append(diags, Diagnostic{File: rel, Kind: "error",
				Text: fmt.Sprintf("%s: installed contents differ from a frozen install of pnpm-lock.yaml, so the package was modified or substituted after it was locked (PKG-04)", rel)})
		}
	}
	return diags
}

// packageDirsUnder lists node_modules package directories below root, in the
// project-relative form used by the metafile ("node_modules/pkg",
// "node_modules/@scope/pkg").
func packageDirsUnder(root string) ([]string, error) {
	project, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		return nil, err
	}
	var out []string
	var walk func(string, map[string]bool) error
	walk = func(path string, parents map[string]bool) error {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if !inside(project, real) {
			return fmt.Errorf("package directory escapes project: %s", path)
		}
		if parents[real] {
			return fmt.Errorf("symlink cycle in %s", path)
		}
		st, err := os.Stat(real)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return nil
		}
		if _, err := os.Stat(filepath.Join(real, "package.json")); err == nil {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			out = append(out, "node_modules/"+filepath.ToSlash(rel))
		}
		parents[real] = true
		defer delete(parents, real)
		entries, err := os.ReadDir(real)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				if err := walk(filepath.Join(path, e.Name()), parents); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil, nil
	}
	if err := walk(root, map[string]bool{}); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func digestResolvedPackage(root, path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if !inside(root, real) {
		return "", fmt.Errorf("package escapes project: %s", path)
	}
	return treeDigest(real)
}
