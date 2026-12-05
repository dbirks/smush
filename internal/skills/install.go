package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// Agents are the supported adapters. Paths were verified against the official
// documentation on 2026-12-03 (see internal/skills/README.md for URLs).
//
//	claude-code  project  <projectDir>/.claude/skills/<name>/
//	           user     $HOME/.claude/skills/<name>/
//	codex        project  <projectDir>/.agents/skills/<name>/
//	           user     $HOME/.agents/skills/<name>/
//	generic      project  <projectDir>/.agents/skills/<name>/
//	           user     $HOME/.agents/skills/<name>/
const (
	AgentClaudeCode = "claude-code"
	AgentCodex      = "codex"
	AgentGeneric    = "generic"

	ScopeProject = "project"
	ScopeUser    = "user"
)

// MarkerName is the ownership marker written next to the skill's files.
const MarkerName = ".smush-skill.json"

// Agents lists the supported --agent values.
func Agents() []string { return []string{AgentClaudeCode, AgentCodex, AgentGeneric} }

// Scopes lists the supported --scope values.
func Scopes() []string { return []string{ScopeProject, ScopeUser} }

// agentRoot returns the skills root for an agent/scope pair.
func agentRoot(agent, scope, projectDir, home string) (string, error) {
	switch agent {
	case AgentClaudeCode, "claude", "claudecode":
		if scope == ScopeProject {
			return filepath.Join(projectDir, ".claude", "skills"), nil
		}
		return filepath.Join(home, ".claude", "skills"), nil
	case AgentCodex, AgentGeneric, "agents":
		if scope == ScopeProject {
			return filepath.Join(projectDir, ".agents", "skills"), nil
		}
		return filepath.Join(home, ".agents", "skills"), nil
	}
	return "", httpx.Errorf(httpx.CodeInvalidArgument, "unknown agent %q (expected one of: %s)", agent, strings.Join(Agents(), ", "))
}

func validateScope(scope string) error {
	for _, s := range Scopes() {
		if s == scope {
			return nil
		}
	}
	return httpx.Errorf(httpx.CodeInvalidArgument, "unknown scope %q (expected one of: %s)", scope, strings.Join(Scopes(), ", "))
}

// ValidateAgent checks an --agent value, accepting a few documented aliases.
func ValidateAgent(agent string) error {
	if _, err := agentRoot(agent, ScopeProject, "p", "h"); err != nil {
		return err
	}
	return nil
}

// TargetRoot returns the directory the skill folders live in for an
// agent/scope pair, without creating anything.
func TargetRoot(opts Options) (string, error) {
	projectDir, home, err := opts.resolve()
	if err != nil {
		return "", err
	}
	return agentRoot(opts.Agent, opts.Scope, projectDir, home)
}

// Options configures Install and Uninstall.
type Options struct {
	Agent   string // claude-code | codex | generic
	Scope   string // project | user
	Project string // project directory for scope=project (default: cwd)
	Home    string // user home for scope=user (default: os.UserHomeDir)
	Skill   string // skill name; empty = every embedded skill
	DryRun  bool
	Force   bool
}

func (o *Options) resolve() (projectDir, home string, err error) {
	if err := validateScope(o.Scope); err != nil {
		return "", "", err
	}
	if _, err := agentRoot(o.Agent, o.Scope, "p", "h"); err != nil {
		return "", "", err
	}
	projectDir = o.Project
	if projectDir == "" {
		projectDir, err = os.Getwd()
		if err != nil {
			return "", "", httpx.Errorf(httpx.CodeInternal, "resolve working directory: %v", err)
		}
	}
	if o.Scope == ScopeProject {
		// Only scope=user needs a home directory; resolving it for project scope
		// would make `skills install --scope project` fail whenever $HOME is unset.
		if err := validateDirArg(projectDir); err != nil {
			return "", "", err
		}
		return projectDir, "", nil
	}
	home = o.Home
	if home == "" {
		home, err = os.UserHomeDir()
		if err != nil {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "cannot resolve the user home directory; pass --home")
		}
	}
	return projectDir, home, nil
}

// Action is what Install will do to one file.
type Action string

const (
	ActionCreate    Action = "create"
	ActionUnchanged Action = "unchanged"
	ActionOverwrite Action = "overwrite" // our own file, unmodified on disk
	ActionUpgrade   Action = "replaced"  // our own file, locally modified, --force
)

// PlannedFile is one entry of an install plan.
type PlannedFile struct {
	Path   string `json:"path"`
	Action Action `json:"action"`
	SHA256 string `json:"sha256"`
}

// InstallResult describes one skill installation.
type InstallResult struct {
	Skill   string        `json:"skill"`
	Version string        `json:"version"`
	Agent   string        `json:"agent"`
	Scope   string        `json:"scope"`
	Dir     string        `json:"dir"`
	DryRun  bool          `json:"dryRun,omitempty"`
	Planned []PlannedFile `json:"plannedFiles"`
	Written []string      `json:"written,omitempty"`
	Skipped []string      `json:"skipped,omitempty"`
}

// Install copies embedded skills into the agent's skills directory
// (CLI-02). It never overwrites a file we do not own, even with --force, and it
// never touches shell profiles.
func Install(opts Options) ([]InstallResult, error) {
	names, err := skillsToInstall(opts)
	if err != nil {
		return nil, err
	}
	root, err := TargetRoot(opts)
	if err != nil {
		return nil, err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve %s: %v", root, err)
	}
	if err := rejectSymlinks(absRoot); err != nil {
		return nil, err
	}
	var out []InstallResult
	for _, name := range names {
		res, err := installOne(opts, absRoot, name)
		if err != nil {
			return nil, err
		}
		out = append(out, *res)
	}
	return out, nil
}

func skillsToInstall(opts Options) ([]string, error) {
	if opts.Skill != "" {
		if _, err := Get(opts.Skill); err != nil {
			return nil, err
		}
		return []string{opts.Skill}, nil
	}
	all, err := List()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(all))
	for _, s := range all {
		names = append(names, s.Name)
	}
	return names, nil
}

// MarkerFile is one owned file recorded in the ownership marker.
type MarkerFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Marker is the .smush-skill.json ownership record of an installed skill.
type Marker struct {
	Name    string       `json:"name"`
	Version string       `json:"version"`
	Agent   string       `json:"agent"`
	Scope   string       `json:"scope"`
	Files   []MarkerFile `json:"files"`
}

func installOne(opts Options, absRoot, name string) (*InstallResult, error) {
	sk, err := Get(name)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(absRoot, name)
	if err := rejectSymlinks(dir); err != nil {
		return nil, err
	}
	mk, err := readMarker(dir)
	if err != nil {
		return nil, err
	}
	owned := map[string]string{} // path -> sha256 we wrote
	if mk != nil {
		for _, f := range mk.Files {
			owned[f.Path] = f.SHA256
		}
	}

	res := &InstallResult{Skill: name, Version: sk.Version, Agent: opts.Agent, Scope: opts.Scope, Dir: dir, DryRun: opts.DryRun}
	var conflicts []string
	var refused []string
	targets := make(map[string][]byte, len(sk.Files))
	for _, f := range sk.Files {
		want, err := fs.ReadFile(Source, name+"/"+f.Path)
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", f.Path, err)
		}
		targets[f.Path] = want
		action := ActionCreate
		cur, isLink, exists := statFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		switch {
		case !exists:
		case isLink:
			refused = append(refused, f.Path)
			continue
		case sameBytes(cur, want):
			action = ActionUnchanged
		default:
			prev, wasOurs := owned[f.Path]
			switch {
			case !wasOurs:
				refused = append(refused, f.Path)
				continue
			case shaHex(cur) != prev: // locally modified by the user
				if !opts.Force {
					conflicts = append(conflicts, f.Path)
					continue
				}
				action = ActionUpgrade
			default:
				action = ActionOverwrite
			}
		}
		res.Planned = append(res.Planned, PlannedFile{Path: f.Path, Action: action, SHA256: f.SHA256})
	}
	if len(refused) > 0 {
		return nil, conflictProblem(fmt.Sprintf(
			"refusing to overwrite %d file(s) in %s that this command does not own (%s); remove them or choose another agent/scope",
			len(refused), dir, strings.Join(refused, ", ")), refused)
	}
	if len(conflicts) > 0 {
		return nil, conflictProblem(fmt.Sprintf(
			"%s contains files you modified since the last install (%s); pass --force to replace them",
			dir, strings.Join(conflicts, ", ")), conflicts)
	}
	sort.Slice(res.Planned, func(i, j int) bool { return res.Planned[i].Path < res.Planned[j].Path })

	if opts.DryRun {
		return res, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "create %s: %v", dir, err)
	}
	for _, p := range res.Planned {
		if p.Action == ActionUnchanged {
			res.Skipped = append(res.Skipped, p.Path)
			continue
		}
		if err := writeFile(filepath.Join(dir, filepath.FromSlash(p.Path)), targets[p.Path]); err != nil {
			return nil, err
		}
		res.Written = append(res.Written, p.Path)
	}
	mk = &Marker{Name: name, Version: sk.Version, Agent: opts.Agent, Scope: opts.Scope}
	for _, f := range sk.Files {
		mk.Files = append(mk.Files, MarkerFile{Path: f.Path, SHA256: f.SHA256})
	}
	if err := writeMarker(dir, mk); err != nil {
		return nil, err
	}
	return res, nil
}

func conflictProblem(msg string, list []string) error {
	return &httpx.Problem{Code: httpx.CodeConflict, Message: msg, Details: map[string]any{"conflicts": list}}
}

// UninstallResult describes what an uninstall removed and what it left alone.
type UninstallResult struct {
	Skill    string   `json:"skill"`
	Dir      string   `json:"dir"`
	Removed  []string `json:"removed"`
	Kept     []string `json:"keptModified,omitempty"`
	Absent   []string `json:"absent,omitempty"`
	DirEmpty bool     `json:"dirRemoved"`
}

// Uninstall removes only files listed in the ownership marker whose content
// still matches the recorded sha256, then the marker itself. Everything else in
// the directory stays exactly as it is (CLI-02).
func Uninstall(opts Options) ([]UninstallResult, error) {
	names, err := skillsToInstall(opts)
	if err != nil {
		return nil, err
	}
	root, err := TargetRoot(opts)
	if err != nil {
		return nil, err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "resolve %s: %v", root, err)
	}
	if err := rejectSymlinks(absRoot); err != nil {
		return nil, err
	}
	var out []UninstallResult
	for _, name := range names {
		res, err := uninstallOne(absRoot, name)
		if err != nil {
			return nil, err
		}
		if res != nil {
			out = append(out, *res)
		}
	}
	return out, nil
}

func uninstallOne(absRoot, name string) (*UninstallResult, error) {
	dir := filepath.Join(absRoot, name)
	if err := rejectSymlinks(dir); err != nil {
		return nil, err
	}
	mk, err := readMarker(dir)
	if err != nil {
		return nil, err
	}
	if mk == nil {
		return nil, nil // nothing we own here
	}
	res := &UninstallResult{Skill: name, Dir: dir}
	for _, f := range mk.Files {
		if err := ValidateRelPath(f.Path); err != nil {
			return nil, err
		}
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		cur, isLink, exists := statFile(p)
		switch {
		case !exists:
			res.Absent = append(res.Absent, f.Path)
		case isLink:
			res.Kept = append(res.Kept, f.Path)
		case shaHex(cur) != f.SHA256:
			res.Kept = append(res.Kept, f.Path)
		default:
			if err := os.Remove(p); err != nil {
				return nil, httpx.Errorf(httpx.CodeInternal, "remove %s: %v", p, err)
			}
			res.Removed = append(res.Removed, f.Path)
		}
	}
	mpath := filepath.Join(dir, MarkerName)
	if info, err := os.Lstat(mpath); err == nil && info.Mode().IsRegular() {
		if err := os.Remove(mpath); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "remove %s: %v", mpath, err)
		}
	}
	// Prune the directories we created, bottom-up, stopping at the first
	// non-empty one; the agent's own skills root is never removed.
	entries, err := os.ReadDir(dir)
	if err == nil {
		pruneEmptyDirs(dir, entries)
		if left, err := os.ReadDir(dir); err == nil && len(left) == 0 {
			if err := os.Remove(dir); err == nil {
				res.DirEmpty = true
			}
		}
	}
	return res, nil
}

// statFile returns content, symlink-ness and existence of a path.
func statFile(p string) ([]byte, bool, bool) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, false, false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, true, true
	}
	if !info.Mode().IsRegular() {
		return nil, true, true // sockets, dirs, devices: never ours to touch
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, true, true
	}
	return b, false, true
}

func sameBytes(cur, want []byte) bool {
	if len(cur) != len(want) {
		return false
	}
	return shaHex(cur) == shaHex(want)
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readMarker(dir string) (*Marker, error) {
	p := filepath.Join(dir, MarkerName)
	info, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "stat %s: %v", p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, httpx.Errorf(httpx.CodeForbidden, "refusing to read %s: not a regular file", p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", p, err)
	}
	var mk Marker
	if err := json.Unmarshal(b, &mk); err != nil {
		return nil, httpx.Errorf(httpx.CodeConflict, "%s exists but is not a valid Smush skill marker: %v", p, err)
	}
	if mk.Name != filepath.Base(dir) {
		return nil, httpx.Errorf(httpx.CodeConflict, "%s claims to own skill %q, not %q", p, mk.Name, filepath.Base(dir))
	}
	for _, f := range mk.Files {
		if err := ValidateRelPath(f.Path); err != nil {
			return nil, err
		}
	}
	return &mk, nil
}

func writeMarker(dir string, mk *Marker) error {
	sort.Slice(mk.Files, func(i, j int) bool { return mk.Files[i].Path < mk.Files[j].Path })
	b, err := json.MarshalIndent(mk, "", "  ")
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "encode marker: %v", err)
	}
	b = append(b, '\n')
	return writeFile(filepath.Join(dir, MarkerName), b)
}

// writeFile creates or replaces a file with mode 0644, refusing symlinks.
func writeFile(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "create %s: %v", filepath.Dir(p), err)
	}
	if info, err := os.Lstat(p); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return httpx.Errorf(httpx.CodeForbidden, "refusing to write through %s: not a regular file", p)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".smush-tmp-*")
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "create temp in %s: %v", filepath.Dir(p), err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return httpx.Errorf(httpx.CodeInternal, "write %s: %v", name, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return httpx.Errorf(httpx.CodeInternal, "chmod %s: %v", name, err)
	}
	if err := tmp.Close(); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "close %s: %v", name, err)
	}
	if err := os.Rename(name, p); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "install %s: %v", p, err)
	}
	return nil
}

// rejectSymlinks refuses to write anywhere below a symlinked path component.
func rejectSymlinks(abs string) error {
	if !filepath.IsAbs(abs) {
		return httpx.Errorf(httpx.CodeInternal, "path %q is not absolute", abs)
	}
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

// pruneEmptyDirs removes empty subdirectories of dir, deepest first. Symlinks
// and non-empty directories are left alone.
func pruneEmptyDirs(dir string, entries []os.DirEntry) {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		sub := filepath.Join(dir, name)
		info, err := os.Lstat(sub)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		left, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		pruneEmptyDirs(sub, left)
		if left, err := os.ReadDir(sub); err == nil && len(left) == 0 {
			_ = os.Remove(sub)
		}
	}
}

func validateDirArg(dir string) error {
	if dir == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "--project requires a directory")
	}
	if strings.ContainsRune(dir, 0) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid project directory")
	}
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == ".." {
			return httpx.Errorf(httpx.CodeInvalidArgument, "--project may not contain '..'")
		}
	}
	return nil
}
