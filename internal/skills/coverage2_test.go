package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/skills"
)

// covSource swaps the embedded skill tree for the duration of one test.
func covSource(t *testing.T, src fs.FS) {
	t.Helper()
	prev := skills.Source
	skills.Source = src
	t.Cleanup(func() { skills.Source = prev })
}

// covTree builds an on-disk-shaped skill source out of plain strings.
func covTree(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, body := range files {
		m[name] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	return m
}

// covMD is the minimal valid SKILL.md for a skill directory.
func covMD(name, desc string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# Body\n\nText.\n"
}

// covBlocked refuses Open on the named paths, standing in for an I/O failure mid-scan.
type covBlocked struct {
	fs.FS
	blocked map[string]error
}

func (f covBlocked) Open(name string) (fs.File, error) {
	if err, ok := f.blocked[name]; ok {
		return nil, err
	}
	return f.FS.Open(name)
}

// covNthOpen fails the Open of path number n and later, emulating a read that breaks after the
// tree was already listed once.
type covNthOpen struct {
	fs.FS
	path  string
	after int
	n     int
}

func (f *covNthOpen) Open(name string) (fs.File, error) {
	if name == f.path {
		f.n++
		if f.n > f.after {
			return nil, fmt.Errorf("cov2: read %s failed on attempt %d", name, f.n)
		}
	}
	return f.FS.Open(name)
}

// covChmod lowers a mode for the test and restores it afterwards, so t.TempDir cleanup still works.
func covChmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	prev := info.Mode().Perm()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	// Restored on cleanup so t.TempDir can still tear the tree down.
	t.Cleanup(func() { _ = os.Chmod(path, prev) })
}

func covNeedPermissions(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced for the superuser")
	}
}

func covSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func covMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func covWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAgentAliasesAndOptionDefaults pins CLI-02's explicit adapter/scope selection, including the
// documented aliases and the cwd/$HOME defaults a user gets without --project or --home.
func TestAgentAliasesAndOptionDefaults(t *testing.T) {
	for _, good := range append(skills.Agents(), "claude", "claudecode", "agents") {
		if err := skills.ValidateAgent(good); err != nil {
			t.Errorf("agent %q rejected: %v", good, err)
		}
	}
	if err := skills.ValidateAgent(""); err == nil {
		t.Error("the empty agent was accepted")
	} else if p := problem(t, err); p.Code != httpx.CodeInvalidArgument {
		t.Errorf("want INVALID_ARGUMENT, got %v", p)
	}

	t.Setenv("HOME", filepath.Join(t.TempDir(), "fake-home"))
	// No --project: the cwd is the project root. No --home: $HOME is the user root.
	got, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: "project"})
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cwd, ".agents", "skills"); got != want {
		t.Fatalf("project default = %s, want %s", got, want)
	}
	got, err = skills.TargetRoot(skills.Options{Agent: "claude", Scope: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(os.Getenv("HOME"), ".claude", "skills"); got != want {
		t.Fatalf("user default = %s, want %s", got, want)
	}
	// The "agents" alias is the codex/generic location.
	got, err = skills.TargetRoot(skills.Options{Agent: "agents", Scope: "user", Home: "/h"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("/h", ".agents", "skills"); got != want {
		t.Fatalf("agents alias = %s, want %s", got, want)
	}

	// A bad agent is refused by every entry point that resolves options, before any path is used.
	for _, call := range []func() error{
		func() error {
			_, err := skills.TargetRoot(skills.Options{Agent: "cursor", Scope: "project", Project: t.TempDir()})
			return err
		},
		func() error {
			_, err := skills.Install(skills.Options{Agent: "cursor", Scope: "project", Project: t.TempDir()})
			return err
		},
		func() error {
			_, err := skills.Uninstall(skills.Options{Agent: "cursor", Scope: "project", Project: t.TempDir()})
			return err
		},
	} {
		if p := problem(t, call()); p.Code != httpx.CodeInvalidArgument {
			t.Errorf("bad agent: %v", p)
		} else if !strings.Contains(p.Message, "unknown agent") {
			t.Errorf("message = %q", p.Message)
		}
	}
	// A bad scope is refused the same way.
	if _, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: "machine"}); problem(t, err).Code != httpx.CodeInvalidArgument {
		t.Errorf("bad scope: %v", err)
	}
}

// TestProjectDirArgumentValidation keeps --project from escaping the working tree (CLI-02:
// explicit project scope, no traversal).
func TestProjectDirArgumentValidation(t *testing.T) {
	for _, bad := range []string{"..", "a/../b", "/x/../y", "a\x00b"} {
		_, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: "project", Project: bad, Home: "/h"})
		p := problem(t, err)
		if p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("project %q: %v", bad, p)
		}
		if !strings.Contains(p.Message, "project") {
			t.Fatalf("project %q: message %q should mention --project", bad, p.Message)
		}
	}
	// A leading "./" is not a traversal and stays allowed.
	got, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: "project", Project: "./p", Home: "/h"})
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join("./p", ".agents", "skills") {
		t.Fatalf("./p = %s", got)
	}
	// scope=user never validates the project dir, since it does not use it.
	if _, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: "user", Project: "..", Home: "/h"}); err != nil {
		t.Fatalf("user scope rejected the unused project dir: %v", err)
	}
}

// TestUserScopeWithoutHomeExplain itself covers the one case where the CLI cannot guess a root.
func TestUserScopeWithoutHomeFailsCleanly(t *testing.T) {
	t.Setenv("HOME", "")
	_, err := skills.TargetRoot(skills.Options{Agent: "codex", Scope: "user"})
	p := problem(t, err)
	if p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "--home") {
		t.Fatalf("err = %v, want guidance to pass --home", p)
	}
	// Options are resolved the same way for both scopes, so a project install without $HOME is
	// refused with the same guidance rather than half-resolving the options.
	if _, err := skills.TargetRoot(skills.Options{Agent: "codex", Scope: "project", Project: t.TempDir()}); problem(t, err).Code != httpx.CodeInvalidArgument {
		t.Fatalf("project scope without a home: %v", err)
	}
}

// TestListAndLoadFailures pins the CLI-02 discovery contract: a broken skill is an error, never a
// silently skipped directory, so an install run can never half-succeed.
func TestListAndLoadFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		src   fs.FS
		skill string
		want  string // problem code
		msg   string // substring of the message
	}{
		{name: "no source", want: httpx.CodeInternal, msg: "no skill source"},
		{name: "unreachable tree", src: covBlocked{FS: covTree(map[string]string{"alpha/SKILL.md": covMD("alpha", "does things")}), blocked: map[string]error{".": fs.ErrPermission}}, want: httpx.CodeInternal, msg: "read skills"},
		{name: "not a skill but nothing valid", src: covTree(map[string]string{"notes.txt": "stray file", "Bad_Name/SKILL.md": covMD("Bad_Name", "x"), "-lead/SKILL.md": covMD("-lead", "x"), "trail-/SKILL.md": covMD("trail-", "x")}), want: httpx.CodeInternal, msg: "embeds no skills"},
		{name: "directory without SKILL.md", src: covTree(map[string]string{"alpha/README.md": "# nothing"}), skill: "alpha", want: httpx.CodeInternal, msg: "has no SKILL.md"},
		{name: "no front matter", src: covTree(map[string]string{"alpha/SKILL.md": "# heading only\n"}), skill: "alpha", want: httpx.CodeInternal, msg: "front matter"},
		{name: "unclosed front matter", src: covTree(map[string]string{"alpha/SKILL.md": "---\nname: alpha\ndescription: x\n"}), skill: "alpha", want: httpx.CodeInternal, msg: "not closed"},
		{name: "name mismatch", src: covTree(map[string]string{"alpha/SKILL.md": covMD("beta", "x")}), skill: "alpha", want: httpx.CodeInternal, msg: `front matter name "beta"`},
		{name: "empty description", src: covTree(map[string]string{"alpha/SKILL.md": "---\nname: alpha\ndescription: \"   \"\n---\n"}), skill: "alpha", want: httpx.CodeInternal, msg: "description is required"},
		{name: "unreadable skill directory", src: covBlocked{FS: covTree(map[string]string{"alpha/SKILL.md": covMD("alpha", "x")}), blocked: map[string]error{"alpha": fs.ErrPermission}}, want: httpx.CodeInternal, msg: "read skill alpha"},
		{name: "unreadable member file", src: covBlocked{FS: covTree(map[string]string{"alpha/SKILL.md": covMD("alpha", "x"), "alpha/extra.md": "more"}), blocked: map[string]error{"alpha/extra.md": fs.ErrPermission}}, want: httpx.CodeInternal, msg: "read skill alpha"},
		{name: "path traversal in a member name", src: covTree(map[string]string{"alpha/SKILL.md": covMD("alpha", "x"), "alpha/bad\\x.md": "more"}), want: httpx.CodeInternal, msg: `invalid skill file path "bad\\x.md"`},
		{name: "walk refuses symlink", src: covBlocked{FS: covTree(map[string]string{"alpha/SKILL.md": covMD("alpha", "x")}), blocked: map[string]error{"alpha/SKILL.md": fs.ErrPermission}}, skill: "alpha", want: httpx.CodeInternal, msg: "has no SKILL.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			covSource(t, tc.src)
			var err error
			if tc.skill != "" {
				_, err = skills.Get(tc.skill)
			} else {
				_, err = skills.List()
			}
			p := problem(t, err)
			if p.Code != tc.want {
				t.Fatalf("code = %s, want %s (%v)", p.Code, tc.want, p)
			}
			if !strings.Contains(p.Message, tc.msg) {
				t.Fatalf("message = %q, want it to contain %q", p.Message, tc.msg)
			}
			// The same refusal must stop install and uninstall, not just discovery.
			if _, err := skills.Install(opts("generic", "project", t.TempDir())); err == nil {
				t.Error("install succeeded on a broken skill source")
			}
		})
	}
}

// TestListIgnoresStrayEntries checks that a source tree may carry files that are not skills, as
// long as at least one real skill remains, and that the result is name-sorted.
func TestListIgnoresStrayEntriesAndSorts(t *testing.T) {
	covSource(t, covTree(map[string]string{
		"zeta/SKILL.md":              covMD("zeta", "z description"),
		"alpha/SKILL.md":             covMD("alpha", "a description"),
		"alpha/references/sdk.md":    "# sdk\n",
		"alpha/" + skills.MarkerName: `{"name":"alpha"}`,
		"README.md":                  "not a skill",
		"Nested/deep/x.md":           "nor is this",
		"Bad_Name/SKILL.md":          covMD("Bad_Name", "ignored: invalid name"),
	}))
	all, err := skills.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Name != "alpha" || all[1].Name != "zeta" {
		t.Fatalf("skills = %+v, want alpha then zeta", all)
	}
	// The ownership marker is generated on install and never part of the package.
	for _, f := range all[0].Files {
		if f.Path == skills.MarkerName {
			t.Fatalf("marker listed as a source file: %+v", all[0].Files)
		}
		if f.Path != "SKILL.md" && f.Path != "references/sdk.md" {
			t.Fatalf("unexpected file %q", f.Path)
		}
	}
	if all[0].Version != skills.CLIVersion() {
		t.Errorf("version = %q, want the CLI version %q", all[0].Version, skills.CLIVersion())
	}
	// Get agrees with List.
	one, err := skills.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Files) != len(all[0].Files) {
		t.Fatalf("Get = %+v, List = %+v", one.Files, all[0].Files)
	}
	// Unknown but well-formed names are NOT_FOUND; malformed ones never reach the tree.
	for _, name := range []string{"nope", "alpha2", "references"} {
		if _, err := skills.Get(name); problem(t, err).Code != httpx.CodeNotFound {
			t.Errorf("Get(%q) = %v, want NOT_FOUND", name, err)
		}
	}
	for _, bad := range []string{"", "Bad", "../alpha", "a/b", "-lead", "trail-", strings.Repeat("a", 65), "a\b"} {
		p := problem(t, func() error { _, err := skills.Get(bad); return err }())
		if p.Code != httpx.CodeInvalidArgument {
			t.Errorf("Get(%q) = %v, want INVALID_ARGUMENT before any lookup", bad, p)
		}
	}
}

// TestFrontMatterParsing covers the tiny YAML subset the SKILL.md contract allows.
func TestFrontMatterParsing(t *testing.T) {
	covSource(t, covTree(map[string]string{
		"alpha/SKILL.md": "---\r\nname: alpha\r\n\r\n# a comment\r\n" +
			"a line with no colon\r\n" +
			"  indented: continuation\r\n" +
			"license: MIT\r\n" +
			"list:\r\n" +
			"- name: nested\r\n" +
			"description: \"quoted description\"\r\n" +
			"metadata:\r\n---\nbody\n",
	}))
	s, err := skills.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if s.Description != "quoted description" {
		t.Fatalf("description = %q", s.Description)
	}
}
