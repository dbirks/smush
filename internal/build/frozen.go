package build

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Frozen install verification (M2-002, PKG-04).
//
// What lockedPackageCheck proves is *identity*: for every package the bundle
// contains, the installed package.json name+version is pinned by
// pnpm-lock.yaml, and the lockfile keys are only taken from the
// packages:/snapshots: sections. That does not prove the *contents* of the
// installed directory match the registry tarball that integrity hash names —
// `pnpm install` trusts its content-addressed store, and a writable
// node_modules can be edited in place.
//
// Verifying contents requires re-resolving the lockfile from the registry in a
// directory the caller does not control, which is exactly what the isolated
// build job does for untrusted apps (InstallDeps runs
// `pnpm install --frozen-lockfile --ignore-scripts` in a minimal environment).
// VerifyFrozenInstall performs that step for a local copy of the project and
// compares the freshly installed package trees with the ones the build read, so
// a modified or substituted package directory is reported. It is opt-in:
// `SMUSH_BUILD_FROZEN_INSTALL=1` (it needs pnpm, the store/registry and seconds
// per package), and the server build path keeps using the isolated job.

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
// It returns nil without doing anything unless SMUSH_BUILD_FROZEN_INSTALL=1, so
// it is safe to call from every build path; bundle() calls it for that reason.
func VerifyFrozenInstall(projectDir string) error {
	return VerifyFrozenInstallWithOptions(context.Background(), projectDir, FrozenInstallOptions{})
}

// VerifyFrozenInstallWithOptions is VerifyFrozenInstall with a context and
// options; it is the form bundle() calls.
func VerifyFrozenInstallWithOptions(ctx context.Context, projectDir string, o FrozenInstallOptions) error {
	if os.Getenv("SMUSH_BUILD_FROZEN_INSTALL") != "1" {
		return nil
	}
	// Only projects that carry both a dependency manifest and installed content
	// can be verified: the copy pnpm installs into needs package.json, and
	// without node_modules there is nothing to compare against.
	for _, need := range []string{"node_modules", "package.json"} {
		if _, err := os.Stat(filepath.Join(projectDir, need)); err != nil {
			return nil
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
		a, aerr := treeDigest(filepath.Join(projectDir, filepath.FromSlash(rel)))
		b, berr := treeDigest(want)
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
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if filepath.Base(path) != "package.json" {
			return nil
		}
		rel, rerr := filepath.Rel(root, filepath.Dir(path))
		if rerr != nil {
			return rerr
		}
		out = append(out, "node_modules/"+filepath.ToSlash(rel))
		return nil
	})
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
