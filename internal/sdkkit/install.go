package sdkkit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/version"
)

// EnvKit overrides the default SDK kit location.
const EnvKit = "SMUSH_SDK_KIT"

// InstallOptions configures Install.
type InstallOptions struct {
	ProjectDir string
	KitDir     string
	Home       string
	Force      bool
}

// InstallResult is returned by Install.
type InstallResult struct {
	Project         string   `json:"project"`
	KitDir          string   `json:"kitDir"`
	KitVersion      string   `json:"kitVersion"`
	VendorDir       string   `json:"vendorDir"`
	Packages        []string `json:"packages"`
	RewrittenDeps   []string `json:"rewrittenDeps"`
	PreviousVersion string   `json:"previousVersion,omitempty"`
}

// ResolveKitDir finds the SDK kit directory in lookup order:
// 1. explicit --kit flag
// 2. SMUSH_SDK_KIT environment variable
// 3. <cache>/sdk-kit/<version>
func ResolveKitDir(explicitKit, envKit, home string) (string, error) {
	if explicitKit != "" {
		abs, err := filepath.Abs(explicitKit)
		if err != nil {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "resolve --kit %q: %v", explicitKit, err)
		}
		if _, err := os.Stat(filepath.Join(abs, "kit.json")); err != nil {
			return "", httpx.Errorf(httpx.CodeNotFound, "SDK kit not found at %s", abs)
		}
		return abs, nil
	}
	if envKit != "" {
		abs, err := filepath.Abs(envKit)
		if err != nil {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "resolve %s %q: %v", EnvKit, envKit, err)
		}
		if _, err := os.Stat(filepath.Join(abs, "kit.json")); err != nil {
			return "", httpx.Errorf(httpx.CodeNotFound, "SDK kit not found at %s (from %s)", abs, EnvKit)
		}
		return abs, nil
	}
	paths, err := config.ResolvePaths(home)
	if err != nil {
		return "", err
	}
	candidates := []string{
		filepath.Join(paths.Cache, "sdk-kit", version.SDKVersion),
	}
	if version.Version != "" && version.Version != version.SDKVersion {
		candidates = append(candidates, filepath.Join(paths.Cache, "sdk-kit", version.Version))
	}
	for _, c := range candidates {
		if _, err := os.Stat(filepath.Join(c, "kit.json")); err == nil {
			return c, nil
		}
	}
	return "", httpx.Errorf(httpx.CodeNotFound,
		"SDK kit not found; pass --kit DIR, set %s, or place a kit in %s", EnvKit, candidates[0])
}

// Install verifies an SDK kit, copies its tarballs and kit.json into
// <project>/vendor/smush-sdk/, and rewrites @smush/* entries in package.json
// to file:./vendor/smush-sdk/<file> without touching other dependencies.
//
// Every project-side write goes through an os.Root (M8-004): no component of a
// destination path may leave the project, symlinks are refused instead of followed,
// and files are replaced atomically with rename(2).
func Install(opts InstallOptions) (*InstallResult, error) {
	if strings.TrimSpace(opts.ProjectDir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "--project is required")
	}
	absProj, err := filepath.Abs(opts.ProjectDir)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve --project %q: %v", opts.ProjectDir, err)
	}
	proj, err := os.OpenRoot(absProj)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "open project directory %s: %v", absProj, err)
	}
	defer proj.Close()

	pkgInfo, err := rootedStatRegular(proj, "package.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, httpx.Errorf(httpx.CodeNotFound, "project package.json not found at %s", filepath.Join(absProj, "package.json"))
		}
		return nil, err
	}

	kitDir, err := ResolveKitDir(opts.KitDir, os.Getenv(EnvKit), opts.Home)
	if err != nil {
		return nil, err
	}

	kit, rawKitJSON, err := VerifyKit(kitDir)
	if err != nil {
		return nil, err
	}

	// Create/validate the destination tree before anything is read or compared, so a
	// symlinked vendor directory can never steer the checks below outside the project.
	roots, err := openVendorRoots(proj)
	if err != nil {
		return nil, err
	}
	defer roots.Close()
	sdkRoot := roots.sdk
	vendorDir := filepath.Join(absProj, "vendor", "smush-sdk")

	var prevVersion string
	if existing, verr := rootedReadManifest(sdkRoot); verr == nil {
		prevVersion = existing.KitVersion
		cmp, cerr := CompareSemver(kit.KitVersion, existing.KitVersion)
		if cerr != nil {
			if kit.KitVersion != existing.KitVersion && !opts.Force {
				return nil, httpx.Errorf(httpx.CodeConflict,
					"installed SDK kit version %s differs from %s (%v); pass --force to override",
					existing.KitVersion, kit.KitVersion, cerr)
			}
		} else if cmp < 0 && !opts.Force {
			return nil, httpx.Errorf(httpx.CodeConflict,
				"refusing to downgrade SDK kit from %s to %s; pass --force to override",
				existing.KitVersion, kit.KitVersion)
		}
	}

	origPkgJSON, err := proj.ReadFile("package.json")
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", filepath.Join(absProj, "package.json"), err)
	}
	byName := make(map[string]PackageEntry, len(kit.Packages))
	for _, p := range kit.Packages {
		byName[p.Name] = p
	}
	updatedPkgJSON, rewritten, err := rewritePackageJSON(origPkgJSON, byName)
	if err != nil {
		return nil, err
	}

	expectedFiles := make(map[string]bool, len(kit.Packages))
	for _, p := range kit.Packages {
		expectedFiles[p.File] = true
	}
	if err := pruneStaleTarballs(sdkRoot, expectedFiles); err != nil {
		return nil, err
	}

	pkgNames := make([]string, 0, len(kit.Packages))
	for _, p := range kit.Packages {
		data, err := os.ReadFile(filepath.Join(kitDir, p.File))
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", p.File, err)
		}
		if err := rootedWrite(sdkRoot, p.File, data, 0o644); err != nil {
			return nil, err
		}
		pkgNames = append(pkgNames, p.Name)
	}

	if err := rootedWrite(sdkRoot, "kit.json", rawKitJSON, 0o644); err != nil {
		return nil, err
	}

	mode := pkgInfo.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := rootedWrite(proj, "package.json", updatedPkgJSON, mode); err != nil {
		return nil, err
	}

	return &InstallResult{
		Project:         absProj,
		KitDir:          kitDir,
		KitVersion:      kit.KitVersion,
		VendorDir:       vendorDir,
		Packages:        pkgNames,
		RewrittenDeps:   rewritten,
		PreviousVersion: prevVersion,
	}, nil
}

// rootedStatRegular Lstats name inside root and refuses symlinks and non-regular
// files. The returned FileInfo is the link target-free observation.
func rootedStatRegular(root *os.Root, name string) (fs.FileInfo, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, httpx.Errorf(httpx.CodeForbidden, "%s is a symlink; refusing to install through it", name)
	}
	if !fi.Mode().IsRegular() {
		return nil, httpx.Errorf(httpx.CodeConflict, "%s is not a regular file", name)
	}
	return fi, nil
}

// vendorRoots holds the rooted handles for <project>/vendor and its smush-sdk
// subdirectory. Both stay open for the duration of the install.
type vendorRoots struct{ vendor, sdk *os.Root }

func (v vendorRoots) Close() {
	if v.sdk != nil {
		_ = v.sdk.Close()
	}
	if v.vendor != nil {
		_ = v.vendor.Close()
	}
}

// openVendorRoots returns handles for <project>/vendor/smush-sdk, creating the two
// directories when missing. A symlink at either level is a refusal, not a follow
// (M8-004): a project that vendors the SDK through a link must be fixed by its owner.
func openVendorRoots(proj *os.Root) (vendorRoots, error) {
	var out vendorRoots
	if err := rootedMkdir(proj, "vendor", 0o755); err != nil {
		return out, err
	}
	vendor, err := proj.OpenRoot("vendor")
	if err != nil {
		return out, httpx.Errorf(httpx.CodeInternal, "open %s: %v", "vendor", err)
	}
	out.vendor = vendor
	if err := rootedMkdir(vendor, "smush-sdk", 0o755); err != nil {
		return out, err
	}
	sdk, err := vendor.OpenRoot("smush-sdk")
	if err != nil {
		return out, httpx.Errorf(httpx.CodeInternal, "open %s: %v", "vendor/smush-sdk", err)
	}
	out.sdk = sdk
	return out, nil
}

// rootedMkdir creates name if absent and rejects a symlink or a non-directory.
func rootedMkdir(root *os.Root, name string, perm fs.FileMode) error {
	fi, err := root.Lstat(name)
	switch {
	case err == nil:
		if fi.Mode()&os.ModeSymlink != 0 {
			return httpx.Errorf(httpx.CodeForbidden, "%s is a symlink; refusing to install through it", name)
		}
		if !fi.IsDir() {
			return httpx.Errorf(httpx.CodeConflict, "%s exists and is not a directory", name)
		}
		return nil
	case errors.Is(err, fs.ErrNotExist):
		if err := root.Mkdir(name, perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return httpx.Errorf(httpx.CodeInternal, "create %s: %v", name, err)
		}
		return nil
	default:
		return httpx.Errorf(httpx.CodeInternal, "inspect %s: %v", name, err)
	}
}

// rootedWrite replaces name inside root atomically: a checked, exclusive temporary
// file in the same directory is written, synced and renamed over the target. Writing
// through an existing symlink or into anything but a regular file is refused.
func rootedWrite(root *os.Root, name string, data []byte, perm fs.FileMode) error {
	if _, err := rootedStatRegular(root, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !isTarballNameSafe(name) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "refusing to write %q inside the project", name)
	}
	nonce := make([]byte, 6)
	if _, err := rand.Read(nonce); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "temporary file name: %v", err)
	}
	dir := "."
	if i := strings.LastIndex(name, "/"); i >= 0 {
		dir = name[:i]
	}
	tmp := path.Join(dir, name[strings.LastIndex(name, "/")+1:]+".tmp-"+strconv.Itoa(os.Getpid())+"-"+hex.EncodeToString(nonce))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "create temporary file for %s: %v", name, err)
	}
	remove := func() { _ = root.Remove(tmp) }
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		remove()
		return httpx.Errorf(httpx.CodeInternal, "write %s: %v", name, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		remove()
		return httpx.Errorf(httpx.CodeInternal, "chmod %s: %v", name, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		remove()
		return httpx.Errorf(httpx.CodeInternal, "sync %s: %v", name, err)
	}
	if err := f.Close(); err != nil {
		remove()
		return httpx.Errorf(httpx.CodeInternal, "close %s: %v", name, err)
	}
	if err := root.Rename(tmp, name); err != nil {
		remove()
		return httpx.Errorf(httpx.CodeInternal, "replace %s: %v", name, err)
	}
	return nil
}

// pruneStaleTarballs deletes vendor tarballs that the verified kit no longer ships.
// Entries are Lstat-checked first: a symlinked tarball is a refusal, never a removal
// shortcut onto somebody else's file.
func pruneStaleTarballs(root *os.Root, expected map[string]bool) error {
	entries, err := rootedReadDir(root)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "read vendor directory: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		fi, err := root.Lstat(name)
		if err != nil {
			return httpx.Errorf(httpx.CodeInternal, "inspect %s: %v", name, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if strings.HasSuffix(name, ".tgz") || expected[name] || name == "kit.json" {
				return httpx.Errorf(httpx.CodeForbidden, "vendor/smush-sdk/%s is a symlink; refusing to install through it", name)
			}
			continue
		}
		if fi.Mode().IsRegular() && strings.HasSuffix(name, ".tgz") && !expected[name] {
			if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return httpx.Errorf(httpx.CodeInternal, "remove stale %s: %v", name, err)
			}
		}
	}
	return nil
}

// rootedReadDir lists a rooted directory without following any of its entries.
func rootedReadDir(root *os.Root) ([]fs.DirEntry, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.ReadDir(-1)
}

// rootedReadManifest reads the vendor kit.json through the rooted handle with the
// minimum checks LoadManifest applies, without following a link out of the project.
func rootedReadManifest(root *os.Root) (*KitManifest, error) {
	data, err := root.ReadFile("kit.json")
	if err != nil {
		return nil, err
	}
	var m KitManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.KitVersion == "" || len(m.Packages) == 0 {
		return nil, errors.New("vendor kit.json is incomplete")
	}
	return &m, nil
}

// isTarballNameSafe re-checks a destination name: VerifyKit already rejects unsafe
// kit.json entries, and the write path must not depend on that alone.
func isTarballNameSafe(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\") || strings.HasPrefix(name, "/") {
		return false
	}
	return path.Clean(name) == name && !strings.Contains(name, "..")
}
