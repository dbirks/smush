// Package skills implements `smush skills list|install|uninstall` (CLI-02,
// AC-18): Agent Skills-compatible skill packages embedded in the CLI and
// installed into the directories external coding agents actually read.
//
// The authoring source is skills/<name>/ at the repository root. Go cannot
// embed files from outside the package directory, so
// scripts/sync-templates.sh copies the tree to internal/skills/embedded/, and
// TestEmbeddedInSync byte-compares the two.
//
// Installed layout is <targetRoot>/<skillName>/… plus an ownership marker
// .smush-skill.json inside the skill directory, which records the installed
// files and their sha256 so uninstall can remove exactly what we wrote.
package skills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"regexp"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/version"
)

//go:embed all:embedded
var embeddedFS embed.FS

// Source is the embedded skill tree rooted at the skill-name level. Tests
// replace it with an on-disk tree.
var Source fs.FS = mustSub(embeddedFS, "embedded")

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// File is one file of a skill package.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Skill is an embedded skill package. Version is the CLI version, per CLI-02
// (skills ship with the binary and are versioned with it).
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Files       []File `json:"files"`
}

// CLIVersion is the version stamped into installed skills and their markers.
func CLIVersion() string { return version.Version }

// List returns every embedded skill, sorted by name.
func List() ([]Skill, error) {
	if Source == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "no skill source")
	}
	entries, err := fs.ReadDir(Source, ".")
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read skills: %v", err)
	}
	var out []Skill
	for _, e := range entries {
		if !e.IsDir() || !nameRe.MatchString(e.Name()) {
			continue
		}
		s, err := load(Source, e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	if len(out) == 0 {
		return nil, httpx.Errorf(httpx.CodeInternal, "the CLI embeds no skills (internal/skills/embedded is empty)")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Get returns one embedded skill by name.
func Get(name string) (*Skill, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if _, err := fs.Stat(Source, name); err != nil {
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown skill %q (see smush skills list)", name)
	}
	return load(Source, name)
}

// ValidateName rejects anything that is not a plain skill directory name, so a
// name can never become a path traversal.
func ValidateName(name string) error {
	if len(name) > 64 || !nameRe.MatchString(name) {
		return httpx.Errorf(httpx.CodeInvalidArgument,
			"invalid skill name %q: lowercase letters, digits and single hyphens, max 63, not starting or ending with a hyphen", name)
	}
	return nil
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]?[a-z0-9])*$`)

// collect returns the skill's files with content hashes, sorted by path.
func collect(src fs.FS, name string) ([]File, error) {
	var files []File
	err := fs.WalkDir(src, name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, name+"/")
		if rel == "" || rel == MarkerName {
			return nil // the marker is generated, never a source file
		}
		if err := ValidateRelPath(rel); err != nil {
			return err
		}
		b, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		files = append(files, File{Path: rel, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
		return nil
	})
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read skill %s: %v", name, err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if len(files) == 0 {
		return nil, httpx.Errorf(httpx.CodeInternal, "skill %s has no files", name)
	}
	return files, nil
}

func load(src fs.FS, name string) (*Skill, error) {
	smd, err := fs.ReadFile(src, name+"/SKILL.md")
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "skill %s has no SKILL.md: %v", name, err)
	}
	fm, err := frontMatter(smd)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "skill %s: %v", name, err)
	}
	if fm["name"] != name {
		return nil, httpx.Errorf(httpx.CodeInternal, "skill %s: front matter name %q must match the directory name", name, fm["name"])
	}
	if strings.TrimSpace(fm["description"]) == "" {
		return nil, httpx.Errorf(httpx.CodeInternal, "skill %s: front matter description is required", name)
	}
	files, err := collect(src, name)
	if err != nil {
		return nil, err
	}
	return &Skill{Name: name, Description: fm["description"], Version: CLIVersion(), Files: files}, nil
}

// ValidateRelPath rejects absolute paths, traversal and platform separators in
// skill-relative paths (both embedded paths and paths read back from a marker).
func ValidateRelPath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid skill file path %q", rel)
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid skill file path %q", rel)
		}
	}
	return nil
}

// frontMatter parses the leading `---` YAML block of a SKILL.md. Only the
// top-level `key: value` scalars we require are decoded, so the skill needs no
// YAML dependency.
func frontMatter(b []byte) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, httpx.Errorf(httpx.CodeInternal, "SKILL.md must start with a `---` front matter block")
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "---" {
			return out, nil
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		if strings.HasPrefix(strings.TrimSpace(key), "-") {
			continue
		}
		out[strings.TrimSpace(key)] = val
	}
	return nil, httpx.Errorf(httpx.CodeInternal, "SKILL.md front matter is not closed with `---`")
}
