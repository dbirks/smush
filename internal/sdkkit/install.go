package sdkkit

import (
	"os"
	"path/filepath"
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
func Install(opts InstallOptions) (*InstallResult, error) {
	if strings.TrimSpace(opts.ProjectDir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "--project is required")
	}
	absProj, err := filepath.Abs(opts.ProjectDir)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve --project %q: %v", opts.ProjectDir, err)
	}
	pkgJSONPath := filepath.Join(absProj, "package.json")
	pkgInfo, err := os.Stat(pkgJSONPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, httpx.Errorf(httpx.CodeNotFound, "project package.json not found at %s", pkgJSONPath)
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "stat %s: %v", pkgJSONPath, err)
	}

	kitDir, err := ResolveKitDir(opts.KitDir, os.Getenv(EnvKit), opts.Home)
	if err != nil {
		return nil, err
	}

	kit, rawKitJSON, err := VerifyKit(kitDir)
	if err != nil {
		return nil, err
	}

	vendorDir := filepath.Join(absProj, "vendor", "smush-sdk")
	var prevVersion string
	if existing, _, err := LoadManifest(vendorDir); err == nil {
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

	origPkgJSON, err := os.ReadFile(pkgJSONPath)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", pkgJSONPath, err)
	}
	byName := make(map[string]PackageEntry, len(kit.Packages))
	for _, p := range kit.Packages {
		byName[p.Name] = p
	}
	updatedPkgJSON, rewritten, err := rewritePackageJSON(origPkgJSON, byName)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(vendorDir, 0o755); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "create %s: %v", vendorDir, err)
	}

	expectedFiles := make(map[string]bool, len(kit.Packages))
	for _, p := range kit.Packages {
		expectedFiles[p.File] = true
	}
	if entries, err := os.ReadDir(vendorDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".tgz") && !expectedFiles[e.Name()] {
				_ = os.Remove(filepath.Join(vendorDir, e.Name()))
			}
		}
	}

	pkgNames := make([]string, 0, len(kit.Packages))
	for _, p := range kit.Packages {
		data, err := os.ReadFile(filepath.Join(kitDir, p.File))
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", p.File, err)
		}
		if err := os.WriteFile(filepath.Join(vendorDir, p.File), data, 0o644); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "write %s: %v", p.File, err)
		}
		pkgNames = append(pkgNames, p.Name)
	}

	if err := os.WriteFile(filepath.Join(vendorDir, "kit.json"), rawKitJSON, 0o644); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "write vendor kit.json: %v", err)
	}

	mode := pkgInfo.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := os.WriteFile(pkgJSONPath, updatedPkgJSON, mode); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "write %s: %v", pkgJSONPath, err)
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
