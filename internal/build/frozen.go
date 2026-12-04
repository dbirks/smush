package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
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
// options; it is the form bundle() calls. It first applies the node_modules
// layout policy (checkNodeModulesLayout), then compares installed content.
func VerifyFrozenInstallWithOptions(ctx context.Context, projectDir string, o FrozenInstallOptions) error {
	// The node_modules layout policy runs before the SMUSH_BUILD_SKIP_FROZEN_INSTALL
	// opt-out: that variable disables the *content comparison*, not the promise that
	// the build can attribute every package directory esbuild may resolve. A nested
	// or case-variant node_modules is unverifiable by construction, so the build is
	// refused either way.
	if err := checkNodeModulesLayout(projectDir); err != nil {
		return err
	}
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
		StoreDir: hostStoreDir(ctx, pnpm),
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

// nodeModulesLayoutProblem renders the rejection for one misplaced node_modules
// directory. `why` explains what is unverifiable about it.
func nodeModulesLayoutProblem(rel, why string) error {
	return problem(httpx.CodeInvalidArgument,
		fmt.Sprintf("frozen install verification: node_modules directory %q %s "+
			"esbuild resolves bare imports from every node_modules between the importer and the "+
			"filesystem root, so package content installed outside the project's own node_modules "+
			"is bundled without ever being compared against pnpm-lock.yaml. Install the dependency "+
			"into "+nodeModulesDirName+" at the project root instead (PKG-04).", rel, why),
		map[string]any{"file": rel})
}

// checkNodeModulesLayout refuses a project whose installed content the frozen
// install comparison cannot cover (M2-002 / RR-003).
//
// The comparison in frozenInstallCompare walks exactly one directory: the
// project's own `node_modules`. Node-style resolution (which esbuild implements)
// resolves a bare specifier from `sub/module.js` through `sub/node_modules` first,
// so any node_modules below the project root can contribute bundled content that
// is never compared — even when the root node_modules is absent, in which case
// VerifyFrozenInstallWithOptions used to return nil and nothing was checked at all.
//
// Two fixes were possible: compare every node_modules directory esbuild could
// resolve from, or refuse the layout. Refusal is chosen deliberately: a nested
// node_modules in a generated app has no legitimate producer (`smush deps install`
// installs into the project root, and pnpm's own nested node_modules directories
// all live *inside* the root one), while comparing them would mean running the
// frozen install in nested copies and guessing which lockfile authorizes which
// directory. A case-variant root directory (`Node_Modules`) is refused for the
// same reason: on a case-insensitive filesystem it is the install directory, but
// every case-sensitive policy check (metafile attribution, denied packages, the
// verification copy) would treat its content as ordinary project source.
//
// Only one location is accepted: `node_modules` at the project root, spelled
// exactly that way and resolving to a directory (a link out of the project is
// refused later, by the comparison itself). The `.git` subtree and the accepted
// root directory are not descended into — the pnpm layout legitimately nests
// node_modules directories below the root one.
func checkNodeModulesLayout(projectDir string) error {
	var bad []string
	var walkErr error
	root := filepath.Clean(projectDir)
	err := filepath.WalkDir(projectDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// A project directory that is not there at all is for the caller to
			// report; anything else (unreadable subtree) fails closed.
			if filepath.Clean(path) == root && os.IsNotExist(err) {
				return filepath.SkipAll
			}
			walkErr = err
			return err
		}
		rel, rerr := filepath.Rel(projectDir, path)
		if rerr != nil || rel == "." {
			return rerr
		}
		slash := filepath.ToSlash(rel)
		base := slash[strings.LastIndexByte(slash, '/')+1:]
		if !isNodeModulesName(base) {
			if d.IsDir() && isDotGitName(base) {
				return filepath.SkipDir
			}
			return nil
		}
		if slash == nodeModulesDirName {
			// The one verifiable location. A symlinked root node_modules counts too:
			// the comparison resolves it and refuses it when its real path leaves the
			// project, so a link out of the project cannot hide content from it.
			if st, serr := os.Stat(path); serr == nil && st.IsDir() {
				return filepath.SkipDir
			}
		}
		bad = append(bad, slash)
		return filepath.SkipDir
	})
	if walkErr != nil {
		return problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("frozen install verification cannot inspect the project's node_modules layout: %v", walkErr), nil)
	}
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return problem(httpx.CodeInvalidArgument,
			fmt.Sprintf("frozen install verification cannot inspect the project's node_modules layout: %v", err), nil)
	}
	sort.Strings(bad)
	for _, rel := range bad {
		if !strings.Contains(rel, "/") {
			return nodeModulesLayoutProblem(rel,
				fmt.Sprintf("is not the project's install directory, which must be a directory spelled exactly %q.", nodeModulesDirName))
		}
		return nodeModulesLayoutProblem(rel, "sits below the project root.")
	}
	return nil
}

var storeVersionSuffix = regexp.MustCompile(`[\\/]v[0-9]+$`)

// hostStoreDirEnv overrides the pnpm content store used by frozen-install
// verification. It is read from the *server* process environment and is never
// taken from the project (M2-002).
const hostStoreDirEnv = "SMUSH_BUILD_STORE_DIR"

// pnpmStorePathTimeout bounds `<pnpm> store path`.
const pnpmStorePathTimeout = 30 * time.Second

// pnpmStorePathRunner runs `<pnpm> store path` with the server's real environment
// in workDir; it is an unexported variable so tests can inject a fake (M2-002).
var pnpmStorePathRunner = execPnpmStorePath

// execPnpmStorePath is the default pnpmStorePathRunner.
func execPnpmStorePath(ctx context.Context, pnpm, workDir string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, pnpmStorePathTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, pnpm, "store", "path")
	// workDir is a fresh empty directory: neither the project's .npmrc nor its
	// pnpm-workspace.yaml may influence which store the host reports.
	cmd.Dir = workDir
	// The store is the host user's, so the server's real environment (HOME,
	// PNPM_HOME, XDG_*) is what pnpm must see here — deliberately NOT the minimal
	// temp-HOME environment InstallDeps installs with.
	cmd.Env = os.Environ()
	var out, errBuf bytes.Buffer
	cmd.Stdout = &limitWriter{buf: &out}
	cmd.Stderr = &limitWriter{buf: &errBuf}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(errBuf.String()))
	}
	return out.String(), nil
}

type storeDirMemo struct {
	once sync.Once
	dir  string
}

var storeDirCache sync.Map // pnpm path -> *storeDirMemo

// clearStoreDirCache drops the memoized host store paths (tests).
func clearStoreDirCache() {
	storeDirCache.Range(func(k, _ any) bool { storeDirCache.Delete(k); return true })
}

// hostStoreDir returns the pnpm content store of the *host user* (the server
// process), without pnpm's layout-version suffix (pnpm appends it again), or ""
// when it cannot be determined — in that case the verification install passes no
// --store-dir and fails with pnpm's normal offline error rather than guessing.
//
// The project is never consulted: an earlier version read storeDir from the
// project's node_modules/.modules.yaml, which let a malicious project point the
// server's offline install at any directory it controls (M2-002).
//
// Resolution order:
//  1. SMUSH_BUILD_STORE_DIR (server environment, absolute path) — an explicit
//     host override wins.
//  2. `<pnpm> store path` run in an empty temp directory with the server's real
//     environment, memoized per pnpm path (failures are not cached).
func hostStoreDir(ctx context.Context, pnpm string) string {
	if dir := os.Getenv(hostStoreDirEnv); dir != "" && filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	cached, _ := storeDirCache.LoadOrStore(pnpm, &storeDirMemo{})
	memo := cached.(*storeDirMemo)
	memo.once.Do(func() {
		dir, err := queryPnpmStorePath(ctx, pnpm)
		if err != nil || dir == "" {
			// Do not cache failures: a later build may have a working store.
			storeDirCache.Delete(pnpm)
			return
		}
		memo.dir = dir
	})
	return memo.dir
}

// queryPnpmStorePath asks pnpm for the host store and strips its layout-version
// suffix, using a fresh empty working directory.
func queryPnpmStorePath(ctx context.Context, pnpm string) (string, error) {
	if pnpm == "" {
		pnpm = "pnpm"
	}
	work, err := os.MkdirTemp(storeProbeBase(), "smush-store-path")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	// The copy used for the install lives elsewhere; an empty directory means the
	// command sees no project .npmrc / pnpm-workspace.yaml.
	out, err := pnpmStorePathRunner(ctx, pnpm, work)
	if err != nil {
		return "", err
	}
	dir := ""
	for _, line := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(strings.TrimSuffix(line, "\r")); s != "" {
			dir = s
			break
		}
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return "", fmt.Errorf("pnpm store path returned %q", strings.TrimSpace(out))
	}
	dir = filepath.Clean(dir)
	if dir == string(filepath.Separator) {
		return "", fmt.Errorf("pnpm store path returned the filesystem root")
	}
	return storeVersionSuffix.ReplaceAllString(dir, ""), nil
}

// storeProbeBase is where the empty probe directory is created. pnpm picks a store per
// filesystem (a `.pnpm-store` at the root of a filesystem other than the default store's), so
// probing from the system temp dir returns the wrong store when it is a separate filesystem
// (tmpfs /tmp). The user cache dir normally shares the home filesystem with pnpm's default store
// (docs/research/pnpm-store-filesystems.md); fall back to the temp dir if it is unavailable.
func storeProbeBase() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	base := filepath.Join(cache, "smush")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return ""
	}
	return base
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
	// The trusted copy carries no installed package content at all: pnpm recreates
	// it. Component names are matched ignoring case (M2-002 / RR-003), because on a
	// case-insensitive filesystem a `Node_Modules` directory is the installed
	// content and must not be copied into the trusted side of the comparison.
	skipName := func(name string) bool { return isNodeModulesName(name) || isDotGitName(name) }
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
		if d.IsDir() && skipName(base) {
			return filepath.SkipDir
		}
		if !d.IsDir() && skipName(base) {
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
