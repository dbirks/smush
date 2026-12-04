package build

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The build may only read files that belong to the project itself (B-02,
// M2-001). Two layers enforce it:
//
//  1. policyPlugin resolves every relative/absolute import to its real path,
//     rejects it when that path leaves an authorized root, and hands esbuild
//     exactly the path it verified, so a symlink cannot be swapped between
//     resolution and read;
//  2. inputEscapeCheck re-validates every metafile input after the build, which
//     additionally covers bare-specifier node_modules resolutions, transitive
//     imports from inside dependencies, and anything else esbuild read.
//
// Both layers share the helpers below so their verdicts cannot drift apart.

// sdkKitSubdir is the directory the SDK kit is installed into (the pinned host
// SDK facade of B-02 / SDK-01). It lives inside the project directory, so it is
// listed as an authorized root in its own right: the containment rule is
// "project directory or authorized SDK kit directory", never "anywhere below
// the parent of the project".
const sdkKitSubdir = "vendor/smush-sdk"

// nodeModulesDirName is the canonical directory name installs use for package
// content. Policy comparisons against it are case-insensitive on purpose
// (M2-002 / RR-003): on a case-insensitive filesystem (macOS APFS, Windows
// NTFS) `Node_Modules` *is* that directory, and esbuild records the specifier
// case it was given in its metafile, so a case-sensitive comparison lets the
// same content look like ordinary project source and skip every node_modules
// policy check. Names matched for policy are therefore compared with
// isNodeModulesName / isDotGitName / EqualFold below.
const nodeModulesDirName = "node_modules"

// isNodeModulesName reports whether one path component names the installed
// package directory, ignoring case.
func isNodeModulesName(name string) bool {
	return strings.EqualFold(name, nodeModulesDirName)
}

// isDotGitName reports whether one path component names the git metadata
// directory, ignoring case (it is never part of a verification copy).
func isDotGitName(name string) bool {
	return strings.EqualFold(name, ".git")
}

// lastNodeModulesComponent finds the last `node_modules` path component of the
// slash-separated path p, ignoring case (the innermost one, which is what
// node-style resolution resolves through). It reports the byte offsets of the
// component itself; ok is false when no component matches, or when the match is
// the final component and nothing follows it.
func lastNodeModulesComponent(p string) (start, end int, ok bool) {
	off := 0
	for off <= len(p) {
		rest := p[off:]
		sep := strings.IndexByte(rest, '/')
		seg := rest
		if sep >= 0 {
			seg = rest[:sep]
		}
		if isNodeModulesName(seg) && sep >= 0 {
			start, end, ok = off, off+len(seg), true
		}
		if sep < 0 {
			break
		}
		off += sep + 1
	}
	return start, end, ok
}

// authorizedRoots returns the directories bundle inputs may live in. The first
// entry is always the project directory, which is also the display root used
// for diagnostics.
func authorizedRoots(projectDir string) []string {
	return []string{projectDir, filepath.Join(projectDir, filepath.FromSlash(sdkKitSubdir))}
}

// insideRoots reports whether abs is one of the roots or below it.
func insideRoots(roots []string, abs string) bool {
	for _, root := range roots {
		if inside(root, abs) {
			return true
		}
	}
	return false
}

// relDisplay renders a path relative to the project directory. Paths that are
// not below it keep their `../` form, so a diagnostic can never carry an
// absolute host path (M1-R-003 keeps this property).
func relDisplay(roots []string, abs string) string {
	if rel, err := filepath.Rel(roots[0], abs); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(abs)
}

// inputRealPath resolves a path including every symlink component, falling back
// to the nearest existing ancestor when the leaf does not exist yet. A missing
// leaf is not a reason to skip the check: `../../etc/passwd` has no extension
// esbuild would resolve, and a specifier that is an existing directory must be
// judged on the directory itself.
func inputRealPath(abs string) (string, error) {
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// The leaf does not exist: check the deepest existing ancestor instead.
	cur := filepath.Clean(abs)
	for depth := 0; depth < 64; depth++ {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		if real, err := filepath.EvalSymlinks(parent); err == nil {
			rest, rerr := filepath.Rel(parent, cur)
			if rerr != nil {
				return "", rerr
			}
			if rest == "." {
				return real, nil
			}
			return filepath.Join(real, rest), nil
		}
		cur = parent
	}
	return "", errors.New("input does not exist")
}

// importEscapeMessage is the single rejection text used by both layers.
func importEscapeMessage(rel string) string {
	return fmt.Sprintf("import escapes project: %s; the resolved file is outside the project directory (B-02)", rel)
}

// checkInputReal resolves abs to its real path and rejects it when that path is
// not inside the authorized roots. It returns the verified real path plus the
// project-relative display path used in messages.
func checkInputReal(roots []string, abs string) (real, rel string, err error) {
	real, rerr := inputRealPath(abs)
	rel = relDisplay(roots, abs)
	if rerr != nil {
		return "", rel, fmt.Errorf("input %s cannot be resolved inside the project directory", rel)
	}
	if !insideRoots(roots, real) {
		return "", rel, errors.New(importEscapeMessage(rel))
	}
	return real, rel, nil
}

// packageDirOf returns the project-relative node_modules package directory that
// contains rel, so that containment and identity are judged once per package
// instead of once per file. The last node_modules component wins, which is the
// innermost (nested) package, and it is matched ignoring case (M2-002 / RR-003:
// `Node_Modules` must not read as ordinary project source). The path is returned
// with its original spelling so diagnostics name the file the build read. The
// boolean is false for paths with `.`/`..` components inside node_modules,
// which are rejected rather than guessed at.
func packageDirOf(rel string) (string, bool) {
	p := filepath.ToSlash(rel)
	_, end, ok := lastNodeModulesComponent(p)
	if !ok {
		return "", false
	}
	segs := strings.Split(p[end+1:], "/")
	name := ""
	for _, seg := range segs {
		if seg == "." || seg == ".." || seg == "" {
			return "", false
		}
		if name == "" {
			name = seg
			continue
		}
		if strings.HasPrefix(name, "@") {
			name += "/" + seg
			break
		}
		break // a directory below the package (dist/, lib/, nested files)
	}
	if name == "" || strings.HasPrefix(name, "@") && !strings.Contains(name, "/") {
		return "", false
	}
	// Keep the prefix: a pnpm package lives at
	// node_modules/.pnpm/<id>/node_modules/<name>, and a transitive dependency
	// has no top-level node_modules/<name> link at all.
	return p[:end] + "/" + name, true
}

// packageID is the identity a node_modules package reports for itself.
type packageID struct {
	Name    string
	Version string
	RelDir  string // project-relative package directory
	Path    string // verified real path of the package directory
}

// canonicalDeniedName maps an installed package name onto the denied-package
// spelling it must be judged as, ignoring case (M2-002 / RR-003). deniedPackages
// is keyed by the canonical lowercase names npm issues, so a `React-DOM` spelling
// must hit the same entry as `react-dom`: on a case-insensitive filesystem the two
// are the same package directory, and npm issues lowercase names only, so folding
// towards the canonical key can never authorize something the deny list allows.
func canonicalDeniedName(name string) (string, bool) {
	for denied := range deniedPackages {
		if strings.EqualFold(name, denied) {
			return denied, true
		}
	}
	return "", false
}

// installedPackageID reads package.json from an installed package directory,
// after re-checking that the directory itself stays inside an authorized root
// (M2-001 and M2-002 share this step: identity is only meaningful for a
// directory whose real location is known). The name a package reports for itself
// is canonicalized when it is a case variant of a denied package, so policy
// lookups on it cannot be evaded by spelling.
func installedPackageID(projectDir, relDir string) (packageID, error) {
	roots := authorizedRoots(projectDir)
	abs := filepath.Join(projectDir, filepath.FromSlash(relDir))
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return packageID{}, fmt.Errorf("%s cannot be resolved inside the project directory", relDir)
	}
	if !insideRoots(roots, real) {
		return packageID{}, errors.New(importEscapeMessage(relDir))
	}
	data, err := os.ReadFile(filepath.Join(real, "package.json"))
	if err != nil {
		return packageID{}, fmt.Errorf("%s has no readable package.json", relDir)
	}
	var pj struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &pj); err != nil {
		return packageID{}, fmt.Errorf("%s/package.json is not valid JSON", relDir)
	}
	name, version := strings.TrimSpace(pj.Name), strings.TrimSpace(pj.Version)
	if name == "" || version == "" {
		return packageID{}, fmt.Errorf("%s/package.json does not state a name and version", relDir)
	}
	if denied, ok := canonicalDeniedName(name); ok {
		name = denied
	}
	return packageID{Name: name, Version: version, RelDir: relDir, Path: real}, nil
}

// treeDigest hashes the regular files below dir (relative path + content), plus
// rejecting symlinks within the tree. It is used to compare two installs of the same
// package, so it must not silently skip anything.
func treeDigest(dir string) (string, error) {
	type entry struct{ rel, sum string }
	var entries []entry
	err := filepath.Walk(dir, func(path string, st os.FileInfo, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				// Unreadable content cannot be trusted: record it as a poisoned
				// entry so a mismatch is guaranteed against a readable tree.
				rel, rerr := filepath.Rel(dir, path)
				if rerr != nil {
					return rerr
				}
				entries = append(entries, entry{filepath.ToSlash(rel), "unreadable"})
				return nil
			}
			return err
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("symlink within package tree cannot be verified: %s", rel)
		case st.IsDir():
		case st.Mode().IsRegular():
			sum, oerr := digestFile(path)
			if oerr != nil {
				return oerr
			}
			entries = append(entries, entry{rel, sum})
		default:
			entries = append(entries, entry{rel, "special"})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\t%s\n", e.rel, e.sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func digestFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
