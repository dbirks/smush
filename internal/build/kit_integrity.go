package build

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// kitTreeMatches compares the installed package with the authenticated npm tarball.
func kitTreeMatches(project string, lock *pnpmLock, id packageID) bool {
	kit, err := filepath.EvalSymlinks(filepath.Join(project, sdkKitSubdir))
	if err != nil {
		return false
	}
	for _, e := range lock.localEntries() {
		if e.name != id.Name {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(project, filepath.FromSlash(e.target)))
		if err != nil || !kitStates(kit, target, id.Name, id.Version) {
			continue
		}
		ok, err := compareKitArchive(target, id.Path)
		return err == nil && ok
	}
	return false
}

func compareKitArchive(archive, installed string) (bool, error) {
	f, err := os.Open(archive)
	if err != nil {
		return false, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return false, err
	}
	defer gz.Close()
	tmp, err := os.MkdirTemp("", "smush-kit-tree-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
		name := strings.TrimPrefix(h.Name, "package/")
		if name == h.Name || name == "" || filepath.IsAbs(name) || strings.Contains(name, "\\") {
			return false, fmt.Errorf("invalid archive path")
		}
		dst := filepath.Join(tmp, filepath.FromSlash(name))
		if !inside(tmp, dst) {
			return false, fmt.Errorf("archive path escapes package")
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0755); err != nil {
				return false, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return false, err
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			if err != nil {
				return false, err
			}
			_, err = io.Copy(out, tr)
			closeErr := out.Close()
			if err != nil {
				return false, err
			}
			if closeErr != nil {
				return false, closeErr
			}
		default:
			return false, fmt.Errorf("unsupported archive entry")
		}
	}
	a, err := treeDigest(tmp)
	if err != nil {
		return false, err
	}
	b, err := treeDigest(installed)
	return a == b, err
}
