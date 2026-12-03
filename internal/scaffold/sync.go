package scaffold

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// Drift is the difference between a source tree and its generated copy.
type Drift struct {
	Missing []string // in source, not in the generated copy
	Extra   []string // in the generated copy, not in source
	Changed []string // present in both with different bytes
}

func (d *Drift) Empty() bool {
	return len(d.Missing)+len(d.Extra)+len(d.Changed) == 0
}

// String renders a deterministic summary.
func (d *Drift) String() string {
	var parts []string
	add := func(label string, v []string) {
		if len(v) > 0 {
			parts = append(parts, label+": "+strings.Join(v, " "))
		}
	}
	add("missing", d.Missing)
	add("extra", d.Extra)
	add("changed", d.Changed)
	return strings.Join(parts, "; ")
}

func collectTree(root string, rootIgnore map[string]bool) (map[string]string, error) {
	out := map[string]string{}
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "stat %s: %v", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, httpx.Errorf(httpx.CodeInternal, "%s is not a real directory", root)
	}
	err = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if de.IsDir() {
			if skipName(de.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if de.Type()&os.ModeSymlink != 0 || skipName(de.Name()) {
			return nil
		}
		if filepath.Dir(rel) == "." && rootIgnore[filepath.Base(rel)] {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "walk %s: %v", root, err)
	}
	return out, nil
}

// CompareTrees byte-compares two directory trees, applying the same exclusions
// as scripts/sync-templates.sh (node_modules, dist, .smush*). A missing
// directory counts as an empty tree. rootIgnore names top-level files of the
// generated tree that are not part of the copy.
func CompareTrees(src, dst string, rootIgnore ...string) (*Drift, error) {
	ignore := map[string]bool{}
	for _, n := range rootIgnore {
		ignore[n] = true
	}
	srcFiles, err := collectTree(src, ignore)
	if err != nil {
		return nil, err
	}
	dstFiles, err := collectTree(dst, ignore)
	if err != nil {
		return nil, err
	}
	d := &Drift{}
	for p, sum := range srcFiles {
		got, ok := dstFiles[p]
		switch {
		case !ok:
			d.Missing = append(d.Missing, p)
		case got != sum:
			d.Changed = append(d.Changed, p)
		}
	}
	for p := range dstFiles {
		if _, ok := srcFiles[p]; !ok {
			d.Extra = append(d.Extra, p)
		}
	}
	sort.Strings(d.Missing)
	sort.Strings(d.Extra)
	sort.Strings(d.Changed)
	return d, nil
}

// entryDirs lists subdirectories of root that contain require, i.e. the
// directories that really are a template (smush.toml) or a skill (SKILL.md).
func entryDirs(root, require string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", root, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || skipName(e.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), require)); err != nil {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

// CompareEntryTrees compares two trees entry by entry, where an entry is a
// subdirectory containing require. Entries on only one side are reported as
// missing/extra (path "<entry>/<require>"), so an unrelated directory under
// examples/ (a backend demo service, say) is neither copied nor complained
// about, and a generated entry whose source disappeared is still drift.
func CompareEntryTrees(src, dst, require string) (*Drift, error) {
	srcNames, err := entryDirs(src, require)
	if err != nil {
		return nil, err
	}
	dstNames, err := entryDirs(dst, require)
	if err != nil {
		return nil, err
	}
	isSrc, isDst := map[string]bool{}, map[string]bool{}
	for _, n := range srcNames {
		isSrc[n] = true
	}
	for _, n := range dstNames {
		isDst[n] = true
	}
	d := &Drift{}
	for _, n := range srcNames {
		if !isDst[n] {
			d.Missing = append(d.Missing, n+"/"+require)
			continue
		}
		sub, err := CompareTrees(filepath.Join(src, n), filepath.Join(dst, n))
		if err != nil {
			return nil, err
		}
		for _, p := range sub.Missing {
			d.Missing = append(d.Missing, n+"/"+p)
		}
		for _, p := range sub.Extra {
			d.Extra = append(d.Extra, n+"/"+p)
		}
		for _, p := range sub.Changed {
			d.Changed = append(d.Changed, n+"/"+p)
		}
	}
	for _, n := range dstNames {
		if !isSrc[n] {
			d.Extra = append(d.Extra, n+"/"+require)
		}
	}
	sort.Strings(d.Missing)
	sort.Strings(d.Extra)
	sort.Strings(d.Changed)
	return d, nil
}

// RepoRoot walks up from dir until it finds go.mod, so tests and tools can
// locate examples/ and skills/ regardless of the working directory.
func RepoRoot(dir string) (string, error) {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", httpx.Errorf(httpx.CodeInternal, "go.mod not found above %s", dir)
		}
		cur = parent
	}
}
