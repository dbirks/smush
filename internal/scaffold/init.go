package scaffold

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// Options configures Init.
type Options struct {
	Dir      string    // destination directory (created; may be relative)
	Template string    // template name
	AppID    string    // optional manifest id override
	Name     string    // optional display name override
	Force    bool      // allow copying into an existing empty-or-not directory
	Source   fs.FS     // template source; nil = Templates
	Manifest *Manifest // optional pre-resolved rewrite values (tests)
}

// Result is the outcome of a scaffold run.
type Result struct {
	Dir         string   `json:"dir"`
	Template    string   `json:"template"`
	AppID       string   `json:"appId"`
	Name        string   `json:"name"`
	Files       []string `json:"files"`
	SdkFileDeps []string `json:"sdkFileDeps,omitempty"`
	NextSteps   []string `json:"nextSteps,omitempty"`
}

// Manifest holds the values written into smush.toml / package.json.
type Manifest struct {
	AppID   string
	Name    string
	PkgName string
}

// ValidateDirName checks a destination directory argument. The final path
// component must be a plain, safe directory name; no component may be "." or
// "..", so a typo cannot walk the copy out of the intended parent.
func ValidateDirName(dir string) error {
	if dir == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "project directory is required")
	}
	if strings.ContainsRune(dir, 0) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid project directory")
	}
	clean := filepath.ToSlash(dir)
	clean = strings.TrimSuffix(clean, "/")
	if clean == "" || clean == "." || clean == "/" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "refusing to scaffold into %q", dir)
	}
	parts := strings.Split(clean, "/")
	for _, p := range parts {
		if p == ".." {
			return httpx.Errorf(httpx.CodeInvalidArgument, "project directory may not contain '..'")
		}
	}
	base := parts[len(parts)-1]
	if !dirBaseRe.MatchString(base) {
		return httpx.Errorf(httpx.CodeInvalidArgument,
			"project directory name %q must start with a letter or digit and contain only letters, digits, '.', '_' or '-' (max 64)", base)
	}
	return nil
}

var dirBaseRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidateAppID matches the smush.toml id pattern (protocol/schemas/smush-toml.v1.json).
func ValidateAppID(id string) error {
	if !appIDRe.MatchString(id) || len(id) > 128 {
		return httpx.Errorf(httpx.CodeInvalidArgument,
			"invalid app id %q: expected reverse-DNS such as com.example.counter (lowercase letters, digits, hyphens and dots)", id)
	}
	return nil
}

var appIDRe = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9-]+)+$`)

// ValidateName checks the app display name written to smush.toml.
func ValidateName(name string) error {
	if len(name) < 1 || len(name) > 64 || strings.HasPrefix(name, " ") || strings.HasSuffix(name, " ") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid app name %q: 1-64 characters, no leading or trailing spaces", name)
	}
	if strings.ContainsAny(name, "\r\n\t\x00") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid app name: control characters are not allowed")
	}
	return nil
}

// DefaultManifest derives id/name/package values from a destination directory
// when the caller did not pass --app-id / --name.
func DefaultManifest(dir, template string) Manifest {
	base := filepath.Base(filepath.Clean(dir))
	if base == "." || base == "/" || base == string(filepath.Separator) {
		base = template
	}
	name := base
	if len(name) > 64 {
		name = name[:64]
	}
	slug := slugify(base)
	if slug == "" {
		slug = slugify(template)
	}
	return Manifest{AppID: "local." + slug, Name: name, PkgName: strings.ReplaceAll("local."+slug, ".", "-")}
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.ToLower(s)
	s = nonSlug.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

// Init copies a template into a new directory (EX-01). It never executes
// anything from the new project and never overwrites an existing file:
// conflicts are reported and nothing is written.
func Init(opts Options) (*Result, error) {
	src := opts.Source
	if src == nil {
		src = Templates
	}
	if err := ValidateTemplateName(opts.Template); err != nil {
		return nil, err
	}
	tfs, err := TemplateFS(src, opts.Template)
	if err != nil {
		return nil, err
	}
	if err := ValidateDirName(opts.Dir); err != nil {
		return nil, err
	}

	m := opts.Manifest
	if m == nil {
		dm := DefaultManifest(opts.Dir, opts.Template)
		m = &dm
	}
	if opts.AppID != "" {
		if err := ValidateAppID(opts.AppID); err != nil {
			return nil, err
		}
		m.AppID = opts.AppID
	}
	if opts.Name != "" {
		if err := ValidateName(opts.Name); err != nil {
			return nil, err
		}
		m.Name = opts.Name
	}
	// An explicit --app-id also decides the npm package name, so the two never
	// disagree in the generated project.
	if opts.AppID != "" || m.PkgName == "" {
		m.PkgName = strings.ReplaceAll(m.AppID, ".", "-")
	}

	abs, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve %s: %v", opts.Dir, err)
	}
	if err := rejectSymlinkChain(abs); err != nil {
		return nil, err
	}
	if existing, err := os.Lstat(abs); err == nil {
		if existing.Mode()&os.ModeSymlink != 0 {
			return nil, httpx.Errorf(httpx.CodeConflict, "refusing to scaffold into symlink %s", abs)
		}
		if !existing.IsDir() {
			return nil, httpx.Errorf(httpx.CodeConflict, "%s exists and is not a directory", abs)
		}
		if !opts.Force {
			empty, err := dirIsEmpty(abs)
			if err != nil {
				return nil, err
			}
			if !empty {
				return nil, httpx.Errorf(httpx.CodeConflict,
					"%s already exists and is not empty; pass --force to add the missing files", abs)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, httpx.Errorf(httpx.CodeInternal, "stat %s: %v", abs, err)
	}

	// Plan first: every source file and every conflict, so we never leave a
	// half-written project behind a refused run.
	type planItem struct {
		srcPath string
		dstPath string
		mode    fs.FileMode
	}
	var plan []planItem
	var conflicts []string
	err = fs.WalkDir(tfs, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if d.IsDir() {
			if skipName(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if skipName(d.Name()) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		mode &^= 0o022 // templates are never group/world writable
		plan = append(plan, planItem{srcPath: p, dstPath: filepath.FromSlash(p), mode: mode})
		if _, err := os.Lstat(filepath.Join(abs, filepath.FromSlash(p))); err == nil {
			conflicts = append(conflicts, filepath.ToSlash(p))
		} else if !os.IsNotExist(err) {
			return httpx.Errorf(httpx.CodeInternal, "stat %s: %v", p, err)
		}
		return nil
	})
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read template %s: %v", opts.Template, err)
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].srcPath < plan[j].srcPath })
	if len(plan) == 0 {
		return nil, httpx.Errorf(httpx.CodeNotFound, "template %q has no files", opts.Template)
	}
	if len(conflicts) > 0 {
		return nil, &httpx.Problem{Code: httpx.CodeConflict, Message: fmt.Sprintf(
			"refusing to overwrite %d existing file(s) in %s (%s); choose another directory or remove those files",
			len(conflicts), abs, strings.Join(conflicts, ", ")), Details: map[string]any{"conflicts": conflicts}}
	}

	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "create %s: %v", abs, err)
	}
	res := &Result{Dir: abs, Template: opts.Template, AppID: m.AppID, Name: m.Name}
	var replaced []string
	for _, it := range plan {
		data, err := fs.ReadFile(tfs, it.srcPath)
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "read template file %s: %v", it.srcPath, err)
		}
		switch path.Clean(it.srcPath) {
		case "smush.toml":
			data, err = RewriteToml(data, m.AppID, m.Name)
			if err != nil {
				return nil, err
			}
		case "package.json":
			data, replaced, err = RewritePackageJSON(data, m.PkgName)
			if err != nil {
				return nil, err
			}
		}
		dst := filepath.Join(abs, it.dstPath)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "create %s: %v", filepath.Dir(dst), err)
		}
		if err := writeFileExclusive(dst, data, it.mode); err != nil {
			return nil, err
		}
		res.Files = append(res.Files, filepath.ToSlash(it.srcPath))
	}
	res.SdkFileDeps = replaced
	res.NextSteps = nextSteps(abs, opts.Dir, replaced)
	return res, nil
}

func nextSteps(abs, given string, replaced []string) []string {
	display := filepath.ToSlash(given)
	var steps []string
	if len(replaced) > 0 {
		steps = append(steps, fmt.Sprintf("smush sdk install --project %s", display))
	}
	return append(steps,
		fmt.Sprintf("smush deps install --project %s --locked", display),
		fmt.Sprintf("smush apps validate --project %s --json", display),
		fmt.Sprintf("smush build --project %s --json", display),
		fmt.Sprintf("smush preview start <app-id> --profile watch --json"),
	)
}

func dirIsEmpty(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, httpx.Errorf(httpx.CodeInternal, "open %s: %v", dir, err)
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if len(names) > 0 && err == io.EOF {
		return false, nil
	}
	if err != nil && err != io.EOF {
		return false, httpx.Errorf(httpx.CodeInternal, "read %s: %v", dir, err)
	}
	return len(names) == 0, nil
}

// rejectSymlinkChain refuses to create anything under a path with a symlinked
// component, so a scaffold cannot be redirected outside the intended parent.
func rejectSymlinkChain(abs string) error {
	vol := filepath.VolumeName(abs)
	cur := vol + string(filepath.Separator)
	for _, part := range strings.Split(filepath.ToSlash(abs), "/") {
		if part == "" || part == "." || (vol != "" && part == vol) {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return httpx.Errorf(httpx.CodeInternal, "stat %s: %v", cur, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return httpx.Errorf(httpx.CodeForbidden, "refusing to write through symlink %s", cur)
		}
	}
	return nil
}

// writeFileExclusive writes data, failing if the file appeared concurrently.
func writeFileExclusive(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if os.IsExist(err) {
			return httpx.Errorf(httpx.CodeConflict, "refusing to overwrite %s", path)
		}
		return httpx.Errorf(httpx.CodeInternal, "write %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "write %s: %v", path, err)
	}
	if err := f.Chmod(mode); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "chmod %s: %v", path, err)
	}
	return nil
}
