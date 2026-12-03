// Package scaffold implements `smush init`: embedded starter app templates
// (EX-01, CLI-02, AC-18) copied into a new user-owned project directory.
//
// The template tree lives in examples/<name>/ in the repository. Go cannot
// embed files from outside its package directory, so scripts/sync-templates.sh
// copies the examples into internal/scaffold/templates/ (this package) before
// the build; TestTemplatesInSync byte-compares the two trees so CI catches
// drift. templates/README.md is documentation, not a template.
package scaffold

import (
	"embed"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

//go:embed all:templates
var embedded embed.FS

// embeddedFS is the embedded template tree rooted at the template-name level.
var embeddedFS fs.FS = mustSub(embedded, "templates")

// Templates is the template source used by Init when Options.Source is nil.
// Tests (and the sync script's --check mode) replace it with an in-memory or
// on-disk tree; production code uses the embedded copy.
var Templates fs.FS = embeddedFS

// Template describes one starter template.
type Template struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Files       int    `json:"files"`
}

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// skipDir reports whether a file or directory name is never part of a template.
// It mirrors the exclusions in scripts/sync-templates.sh.
func skipName(name string) bool {
	switch {
	case name == "node_modules", name == "dist":
		return true
	case strings.HasPrefix(name, ".smush"):
		return true
	}
	return false
}

// List returns the embedded templates, sorted by name.
func List() ([]Template, error) {
	return ListFrom(Templates)
}

// ListFrom enumerates the templates in an arbitrary source tree (used by
// tests and by scripts/sync-templates.sh --check consumers).
func ListFrom(src fs.FS) ([]Template, error) {
	if src == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "no template source")
	}
	entries, err := fs.ReadDir(src, ".")
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read templates: %v", err)
	}
	var out []Template
	for _, e := range entries {
		if !e.IsDir() || skipName(e.Name()) {
			continue
		}
		t := Template{Name: e.Name()}
		n := 0
		err := fs.WalkDir(src, e.Name(), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != e.Name() && skipName(d.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if skipName(d.Name()) {
				return nil
			}
			n++
			return nil
		})
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "scan template %s: %v", t.Name, err)
		}
		if n == 0 {
			continue // empty directory is not a template
		}
		t.Files = n
		t.Description = describe(src, t.Name)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// describe summarises a template from its README: the first prose line, which
// says more than the "# <name>" heading that templates start with.
func describe(src fs.FS, name string) string {
	b, err := fs.ReadFile(src, path.Join(name, "README.md"))
	if err != nil {
		return ""
	}
	heading := ""
	prose := ""
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "<!--") || strings.HasPrefix(line, "[") {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if heading == "" {
				heading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			}
			continue
		}
		if strings.HasPrefix(line, "`") || strings.HasPrefix(line, "```") {
			continue
		}
		if prose == "" {
			prose = line
		}
		break
	}
	out := prose
	if len(out) < len(heading) {
		out = heading
	}
	if len(out) > 120 {
		out = out[:117] + "..."
	}
	return out
}

// TemplateFS returns the file system for one template.
func TemplateFS(src fs.FS, name string) (fs.FS, error) {
	if err := ValidateTemplateName(name); err != nil {
		return nil, err
	}
	sub, err := fs.Sub(src, name)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "template %s: %v", name, err)
	}
	if _, err := fs.Stat(sub, "."); err != nil {
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown template %q (see smush init --list)", name)
	}
	return sub, nil
}

// ValidateTemplateName rejects anything that could escape the template root.
func ValidateTemplateName(name string) error {
	if !templateNameRe.MatchString(name) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid template name %q", name)
	}
	return nil
}

var templateNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
