package build

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Build-time dependency authorization (PKG-04, M2-002). lockfile.go parses
// pnpm-lock.yaml; this file decides, for every package a bundle actually
// contains, whether the lockfile (or the authorized SDK kit) pins it.

// pinsIdentity decides whether the lockfile authorizes one installed package.
// `dirName` is the directory the build imported from, `id` what that directory
// reports itself to be. A plain install matches by package.json name; a
// directory name may only differ from it when the lockfile declares the alias
// (`padder@npm:leftpad-lite@1.0.0`), so renaming a package directory does not
// borrow another package's pin (M2-002).
func (l *pnpmLock) pinsIdentity(dirName string, id packageID) bool {
	for _, e := range l.identityList() {
		if e.version != id.Version {
			continue
		}
		switch {
		case e.name == id.Name && e.aliasOf == "":
			return true
		case e.name == id.Name && e.aliasOf == dirName:
			return true
		case e.name == dirName && e.aliasOf == id.Name:
			return true
		}
	}
	return false
}

// lockLocalEntry parses a `packages:`/`snapshots:` key that refers to a local
// (non-registry) member: `@smush/sdk@file:vendor/smush-sdk/sdk-0.4.0.tgz` or
// `@smush/sdk@link:vendor/smush-sdk/sdk`. Only these two spec forms are
// recognized, and only the two package sections are consulted.
func lockLocalEntry(key string) (name, target string, ok bool) {
	s := key
	if i := strings.IndexByte(s, '('); i > 0 {
		s = s[:i]
	}
	at := lastAtSep(s)
	if at <= 0 {
		return "", "", false
	}
	name, spec := s[:at], s[at+1:]
	if !looksLikePackageName(name) {
		return "", "", false
	}
	for _, prefix := range []string{"file:", "link:"} {
		if strings.HasPrefix(spec, prefix) {
			t := strings.TrimPrefix(spec, prefix)
			if t == "" || strings.ContainsRune(t, '\\') || filepath.IsAbs(t) {
				return "", "", false
			}
			return name, t, true
		}
	}
	return "", "", false
}

// lockLocalMember is one `file:`/`link:` member of the package sections.
type lockLocalMember struct {
	name, target string
}

// localEntries lists the file:/link: members of the two package sections.
func (l *pnpmLock) localEntries() []lockLocalMember {
	var out []lockLocalMember
	for _, section := range []string{"packages", "snapshots"} {
		for _, n := range l.Sections[section] {
			if name, target, ok := lockLocalEntry(n.Key); ok {
				out = append(out, lockLocalMember{name, target})
			}
		}
	}
	return out
}

// authorizedByLocalSpec authorizes an installed package that pnpm linked or
// unpacked from inside the project rather than from the registry. The lockfile
// must name it, the target must stay inside an authorized root (project
// directory or SDK kit), and the identity must be confirmed: by kit.json when
// the target is a kit tarball or the package is a @smush/ member, otherwise by
// the target directory's own package.json.
func authorizedByLocalSpec(projectDir string, lock *pnpmLock, dirName string, id packageID) bool {
	roots := authorizedRoots(projectDir)
	kitDir := roots[1]
	realKit, kitErr := filepath.EvalSymlinks(kitDir)
	for _, e := range lock.localEntries() {
		if e.name != id.Name && e.name != dirName {
			continue
		}
		target := filepath.Join(projectDir, filepath.FromSlash(e.target))
		real, err := filepath.EvalSymlinks(target)
		if err != nil || !insideRoots(roots, real) {
			continue
		}
		inKit := kitErr == nil && inside(realKit, real)
		if inKit || strings.HasPrefix(id.Name, "@smush/") {
			if kitErr != nil {
				continue
			}
			if !inKit || !kitStates(realKit, real, id.Name, id.Version) {
				continue
			}
			// The target and hash match the kit manifest.
			return true
		}
		// A plain in-project `file:` directory: its own manifest must agree.
		if data, err := os.ReadFile(filepath.Join(real, "package.json")); err == nil {
			var pj struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			}
			if json.Unmarshal(data, &pj) == nil &&
				strings.TrimSpace(pj.Name) == id.Name && strings.TrimSpace(pj.Version) == id.Version {
				return true
			}
		}
	}
	return false
}

// kitStates reports whether the SDK kit manifest lists exactly this identity.
func kitStates(kitDir, target, name, version string) bool {
	data, err := os.ReadFile(filepath.Join(kitDir, "kit.json"))
	if err != nil {
		return false
	}
	var m kitManifest
	if err := json.Unmarshal(data, &m); err != nil || m.KitVersion == "" {
		return false
	}
	for _, p := range m.Packages {
		if p.Name == name && p.Version == version && p.File != "" {
			if filepath.Base(p.File) != p.File {
				continue
			}
			file, err := filepath.EvalSymlinks(filepath.Join(kitDir, p.File))
			if err != nil || !inside(kitDir, file) || file != target {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			sum := sha512.Sum512(data)
			return p.Integrity == "sha512-"+base64.StdEncoding.EncodeToString(sum[:])
		}
	}
	return false
}

// lockfilePackages parses pnpm-lock.yaml for the set of package names listed in
// its packages:/snapshots: sections (the name-level PKG-04 view used by the
// dependency report).
func lockfilePackages(dir string) (map[string]bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "pnpm-lock.yaml"))
	if err != nil {
		return nil, fmt.Errorf("pnpm-lock.yaml not found; run smush deps install before building")
	}
	return parsePnpmLock(data).packageNames(), nil
}

// readLockfile parses the project's pnpm-lock.yaml.
func readLockfile(projectDir string) (*pnpmLock, error) {
	data, err := os.ReadFile(filepath.Join(projectDir, "pnpm-lock.yaml"))
	if err != nil {
		return nil, fmt.Errorf("pnpm-lock.yaml not found; run smush deps install before building")
	}
	return parsePnpmLock(data), nil
}

// lockedPackageCheck is the build-time dependency policy (PKG-04, M2-002). For
// every node_modules package the build actually bundled — direct or transitive
// — it reads the INSTALLED package identity (package.json name + version, from
// the real directory the build read) and requires that exact `name@version` to
// be pinned in the lockfile's packages:/snapshots: sections. A name appearing
// anywhere else in the lockfile (an importer key, a settings key, a peer
// suffix, a block-scalar body) authorizes nothing, so a substituted version or
// a renamed package directory is rejected.
//
// This proves the identity of what was installed, not the safety of its code:
// content integrity requires the frozen install of VerifyFrozenInstall.
func lockedPackageCheck(projectDir string, mf *metafile) []Diagnostic {
	pkgs, unknown := bundledPackageDirs(projectDir, mf)
	if len(pkgs) == 0 && len(unknown) == 0 {
		return nil
	}
	var diags []Diagnostic
	// Fail closed: a node_modules input we cannot attribute to a package cannot
	// be authorized either.
	for _, path := range unknown {
		diags = append(diags, Diagnostic{File: path, Kind: "error",
			Text: "cannot determine which package this node_modules input belongs to, so it cannot be checked against pnpm-lock.yaml (PKG-04)"})
	}
	lock, err := readLockfile(projectDir)
	if err != nil {
		return append(diags, Diagnostic{File: "pnpm-lock.yaml", Text: err.Error(), Kind: "error"})
	}
	ids := lock.identities()
	for _, dir := range pkgs {
		dirName := packageOfInput(dir)
		if m, ok := deniedPackages[dirName]; ok {
			diags = append(diags, Diagnostic{File: dir, Kind: "error", Text: m})
			continue
		}
		id, err := installedPackageID(projectDir, dir)
		if err != nil {
			diags = append(diags, Diagnostic{File: dir, Kind: "error",
				Text: fmt.Sprintf("%s; installed node_modules content must match a locked, script-less install (PKG-04)", err)})
			continue
		}
		if name, ok := deniedPackageName(id); ok {
			diags = append(diags, Diagnostic{File: dir, Kind: "error", Text: deniedPackages[name]})
			continue
		}
		localKit := false
		if strings.HasPrefix(id.Name, "@smush/") {
			for _, entry := range lock.localEntries() {
				if entry.name == id.Name || entry.name == dirName {
					localKit = true
					break
				}
			}
		}
		if localKit {
			if !authorizedByLocalSpec(projectDir, lock, dirName, id) || !kitTreeMatches(projectDir, lock, id) {
				diags = append(diags, Diagnostic{File: dir, Kind: "error", Text: fmt.Sprintf("installed package %s contents differ from the authenticated SDK kit tarball (PKG-04)", id.Name)})
			}
			continue
		}
		if lock.pinsIdentity(dirName, id) {
			continue
		}
		if authorizedByLocalSpec(projectDir, lock, dirName, id) {
			// Not a registry package: a `file:`/`link:` member whose target is
			// inside the project — in practice the pinned SDK facade from the
			// authorized SDK kit directory (vendor/smush-sdk), whose name and
			// version kit.json states and whose tarballs were hash-verified by
			// `smush sdk install` (PKG-02, PKG-03).
			continue
		}
		text := fmt.Sprintf("package %s is not in pnpm-lock.yaml at version %s", id.Name, id.Version)
		if id.Name != dirName {
			text = fmt.Sprintf("package installed as %s reports itself as %s, which pnpm-lock.yaml does not pin at version %s",
				dirName, id.Name, id.Version)
		} else if vs := lockedVersions(ids[id.Name]); len(vs) > 0 {
			text = fmt.Sprintf("package %s is not in pnpm-lock.yaml at version %s; the lockfile pins %s, so the installed dependency does not match it",
				id.Name, id.Version, strings.Join(vs, ", "))
		}
		diags = append(diags, Diagnostic{File: dir, Kind: "error",
			Text: fmt.Sprintf("%s; run smush deps install to prepare dependencies (PKG-04)", text)})
	}
	return diags
}

// deniedPackageName reports a denied package by either its installed name or the
// directory it was installed as (an aliased or renamed @smush/testing still has
// to be rejected — SDK-01).
func deniedPackageName(id packageID) (string, bool) {
	for _, name := range []string{id.Name, packageOfInput(id.RelDir)} {
		if _, ok := deniedPackages[name]; ok {
			return name, true
		}
	}
	return "", false
}

// lockedVersions lists the versions the lockfile pins for a package name.
func lockedVersions(byName map[string]bool) []string {
	out := make([]string, 0, len(byName))
	for v := range byName {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// bundledPackageDirs returns the sorted project-relative node_modules package
// directories of every metafile input, including transitive dependencies, plus
// the inputs that could not be attributed to a package.
func bundledPackageDirs(projectDir string, mf *metafile) (dirs, unknown []string) {
	set := map[string]bool{}
	for path := range mf.Inputs {
		if !isNodeModulesInput(path) {
			continue
		}
		rel := filepath.ToSlash(path)
		if filepath.IsAbs(rel) {
			// esbuild reports inputs below the working directory relatively and
			// anything else absolutely; normalize to the project-relative form.
			if r, err := filepath.Rel(projectDir, rel); err == nil {
				rel = filepath.ToSlash(r)
			}
		}
		if dir, ok := packageDirOf(rel); ok {
			set[dir] = true
			continue
		}
		unknown = append(unknown, rel)
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	sort.Strings(unknown)
	return out, unknown
}

// kitManifest is the subset of vendor/smush-sdk/kit.json used to authorize
// installed @smush/* packages (PKG-02, PKG-03).
type kitManifest struct {
	KitVersion string `json:"kitVersion"`
	Packages   []struct {
		Name      string `json:"name"`
		Version   string `json:"version"`
		File      string `json:"file"`
		Integrity string `json:"integrity"`
	} `json:"packages"`
}
