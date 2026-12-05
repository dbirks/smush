package skills_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/skills"
)

// TestInstallNamedSkillOnly checks --skill installing exactly one package (CLI-02).
func TestInstallNamedSkillOnly(t *testing.T) {
	root := t.TempDir()
	o := opts("generic", "project", root)
	o.Skill = skillName
	res := mustInstall(t, o)
	if len(res) != 1 || res[0].Skill != skillName {
		t.Fatalf("results = %+v, want only %s", res, skillName)
	}
	if _, err := os.Stat(filepath.Join(res[0].Dir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	// Uninstall of the same single skill removes it again.
	out, err := skills.Uninstall(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !out[0].DirEmpty {
		t.Fatalf("uninstall = %+v", out)
	}
	// An unknown name is reported before anything is created.
	fresh := t.TempDir()
	o.Project = fresh
	o.Skill = "no-such-skill"
	if _, err := skills.Install(o); problem(t, err).Code != httpx.CodeNotFound {
		t.Errorf("unknown named skill: %v", err)
	}
	if entries, err := os.ReadDir(fresh); err != nil || len(entries) != 0 {
		t.Errorf("refused install created entries: %v %v", entries, err)
	}
}

// TestInstallSourceReadFailures covers the source being read again between planning and writing:
// if a skill file cannot be read at write time the install fails instead of writing a partial tree.
func TestInstallSourceReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		skill, path string
		after       int
	}{
		{name: "SKILL.md unreadable by installOne", skill: skillName, path: skillName + "/SKILL.md", after: 3},
		{name: "member file gone mid-install", skill: skillName, path: skillName + "/references/sdk.md", after: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			covSource(t, &covNthOpen{FS: skills.Source, path: tc.path, after: tc.after})
			o := opts("codex", "project", t.TempDir())
			o.Skill = tc.skill
			_, err := skills.Install(o)
			p := problem(t, err)
			if p.Code != httpx.CodeInternal && p.Code != httpx.CodeNotFound {
				t.Fatalf("code = %s, want an internal failure (%v)", p.Code, p)
			}
			root := t.TempDir()
			o.Project = root
			if _, err := skills.Install(o); err == nil {
				t.Error("install reported success with an unreadable source file")
			}
		})
	}
}

// TestInstallMarkerRefusals checks that an existing ownership marker is never papered over: a
// corrupt, alien, unreadable or non-regular marker stops the install.
func TestInstallMarkerRefusals(t *testing.T) {
	cases := []struct {
		name    string
		mk      func(t *testing.T, dir string)
		code    string
		message string
	}{
		{
			name: "corrupt",
			mk:   func(t *testing.T, dir string) { covWrite(t, filepath.Join(dir, skills.MarkerName), "{") },
			code: httpx.CodeConflict, message: "not a valid Smush skill marker",
		},
		{
			name: "alien",
			mk: func(t *testing.T, dir string) {
				covWrite(t, filepath.Join(dir, skills.MarkerName), `{"name":"other","version":"1","files":[]}`)
			},
			code: httpx.CodeConflict, message: `claims to own skill "other"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".claude", "skills", skillName)
			covMkdirAll(t, dir)
			tc.mk(t, dir)
			_, err := skills.Install(opts("claude-code", "project", root))
			p := problem(t, err)
			if p.Code != tc.code || !strings.Contains(p.Message, tc.message) {
				t.Fatalf("err = %v, want %s containing %q", p, tc.code, tc.message)
			}
		})
	}

	t.Run("marker is a directory", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		covMkdirAll(t, filepath.Join(dir, skills.MarkerName))
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeForbidden || !strings.Contains(p.Message, "not a regular file") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("marker unreadable", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		marker := filepath.Join(dir, skills.MarkerName)
		covWrite(t, marker, `{"name":"alpha"}`)
		covChmod(t, marker, 0o000)
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "read ") {
			t.Fatalf("err = %v, want an INTERNAL read failure", err)
		}
	})

	t.Run("skill directory unreadable", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		covMkdirAll(t, dir)
		covChmod(t, dir, 0o000)
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "stat ") {
			t.Fatalf("err = %v, want an INTERNAL stat failure from the marker probe", err)
		}
	})
}

// TestInstallRefusesSpecialFilesAtTargetPaths keeps install away from anything that is not a plain
// file it wrote: directories and unreadable files at target paths are refused like symlinks.
func TestInstallRefusesSpecialFilesAtTargetPaths(t *testing.T) {
	t.Run("directory in place of SKILL.md", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		covMkdirAll(t, filepath.Join(dir, "SKILL.md"))
		_, err := skills.Install(opts("claude-code", "project", root))
		p := problem(t, err)
		if p.Code != httpx.CodeConflict {
			t.Fatalf("err = %v, want CONFLICT", err)
		}
		if !strings.Contains(p.Error(), "SKILL.md") {
			t.Fatalf("conflict list = %v", p.Details)
		}
	})

	t.Run("unreadable file at a target path", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		target := filepath.Join(dir, "SKILL.md")
		covWrite(t, target, "user content\n")
		covChmod(t, target, 0o000)
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeConflict {
			t.Fatalf("err = %v, want CONFLICT instead of reading through an unreadable file", err)
		}
		covChmod(t, target, 0o644)
		if got := mustRead(t, target); got != "user content\n" {
			t.Fatalf("refused install changed the file to %q", got)
		}
	})

	t.Run("symlinked skill directory", func(t *testing.T) {
		root := t.TempDir()
		other := t.TempDir()
		covMkdirAll(t, filepath.Join(root, ".claude", "skills"))
		if err := os.Symlink(other, filepath.Join(root, ".claude", "skills", skillName)); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeForbidden {
			t.Fatalf("err = %v, want FORBIDDEN", err)
		}
		if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
			t.Errorf("symlink target was written into: %v %v", entries, err)
		}
	})

	t.Run("non-directory path component below the root", func(t *testing.T) {
		root := t.TempDir()
		covWrite(t, filepath.Join(root, ".claude"), "not a directory\n")
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal {
			t.Fatalf("err = %v, want an INTERNAL stat failure while walking the path", err)
		}
	})
}

// TestInstallFileSystemFailures drives the write path when the filesystem says no: the command
// reports INTERNAL with the offending path and never leaves a half-installed marker behind.
func TestInstallFileSystemFailures(t *testing.T) {
	covNeedPermissions(t)

	t.Run("skills root not writable", func(t *testing.T) {
		root := t.TempDir()
		skillsRoot := filepath.Join(root, ".claude", "skills")
		covMkdirAll(t, skillsRoot)
		covChmod(t, skillsRoot, 0o500)
		_, err := skills.Install(opts("claude-code", "project", root))
		p := problem(t, err)
		if p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "create "+skillsRoot) {
			t.Fatalf("err = %v, want the create failure to name %s", err, skillsRoot)
		}
	})

	t.Run("skill directory not writable", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		covMkdirAll(t, dir)
		covChmod(t, dir, 0o500)
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal {
			t.Fatalf("err = %v, want INTERNAL", err)
		}
		// Nothing was recorded as owned, so a later install can still succeed.
		covChmod(t, dir, 0o755)
		os.Remove(filepath.Join(dir, skills.MarkerName))
		res := mustInstall(t, opts("claude-code", "project", root))
		if len(res[0].Written) == 0 {
			t.Errorf("recovery install wrote nothing: %+v", res[0])
		}
	})

	t.Run("reference directory shadowed by a file", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "skills", skillName)
		covMkdirAll(t, dir)
		covWrite(t, filepath.Join(dir, "references"), "in the way\n")
		_, err := skills.Install(opts("claude-code", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "references") {
			t.Fatalf("err = %v, want the create failure to name the shadowed directory", err)
		}
	})

	t.Run("ownership marker cannot be written", func(t *testing.T) {
		root := t.TempDir()
		res := mustInstall(t, opts("codex", "project", root))
		dir := res[0].Dir
		// Everything on disk already matches, so the only write left is the marker itself.
		covChmod(t, dir, 0o500)
		_, err := skills.Install(opts("codex", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "create temp in "+dir) {
			t.Fatalf("err = %v, want the marker write failure to name %s", err, dir)
		}
	})
}

// TestUninstallFailurePaths covers the guards Uninstall runs before it touches anything.
func TestUninstallFailurePaths(t *testing.T) {
	t.Run("no skill source", func(t *testing.T) {
		covSource(t, nil)
		if _, err := skills.Uninstall(opts("generic", "project", t.TempDir())); problem(t, err).Code != httpx.CodeInternal {
			t.Errorf("err = %v, want INTERNAL", err)
		}
	})

	t.Run("symlinked skills root", func(t *testing.T) {
		root := t.TempDir()
		other := t.TempDir()
		covMkdirAll(t, filepath.Join(root, ".agents"))
		if err := os.Symlink(other, filepath.Join(root, ".agents", "skills")); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		_, err := skills.Uninstall(opts("generic", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeForbidden {
			t.Fatalf("err = %v, want FORBIDDEN", err)
		}
		covWrite(t, filepath.Join(other, "precious.txt"), "keep\n")
		if _, err := skills.Uninstall(opts("generic", "project", root)); err == nil {
			t.Fatal("uninstall reported success through a symlinked root")
		}
		if got := mustRead(t, filepath.Join(other, "precious.txt")); got != "keep\n" {
			t.Error("the symlink target changed")
		}
	})

	t.Run("symlinked skill directory", func(t *testing.T) {
		root := t.TempDir()
		other := t.TempDir()
		covMkdirAll(t, filepath.Join(root, ".agents", "skills"))
		if err := os.Symlink(other, filepath.Join(root, ".agents", "skills", skillName)); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		covWrite(t, filepath.Join(other, skills.MarkerName), `{"name":"`+skillName+`","version":"1","files":[]}`)
		_, err := skills.Uninstall(opts("generic", "project", root))
		if p := problem(t, err); p.Code != httpx.CodeForbidden {
			t.Fatalf("err = %v, want FORBIDDEN for a symlinked skill dir", err)
		}
		if _, err := os.Stat(filepath.Join(other, skills.MarkerName)); err != nil {
			t.Errorf("the refusal touched the symlink target: %v", err)
		}
	})

	t.Run("unknown named skill", func(t *testing.T) {
		o := opts("generic", "project", t.TempDir())
		o.Skill = "no-such-skill"
		if _, err := skills.Uninstall(o); problem(t, err).Code != httpx.CodeNotFound {
			t.Errorf("err = %v, want NOT_FOUND", err)
		}
	})

	t.Run("nothing installed", func(t *testing.T) {
		out, err := skills.Uninstall(opts("generic", "project", t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 0 {
			t.Fatalf("uninstall of an empty tree = %+v", out)
		}
	})
}

// TestUninstallKeepsWhatItDoesNotOwn walks the remaining removal branches: files that vanished,
// files replaced by symlinks, and a directory that will not give its entries up.
func TestUninstallKeepsWhatItDoesNotOwn(t *testing.T) {
	t.Run("absent and symlinked entries", func(t *testing.T) {
		root := t.TempDir()
		res := mustInstall(t, opts("generic", "project", root))
		dir := res[0].Dir
		victim := filepath.Join(root, "victim.txt")
		covWrite(t, victim, "do not touch\n")
		if err := os.Remove(filepath.Join(dir, "SKILL.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "references", "sdk.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(dir, "references", "sdk.md")); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		out, err := skills.Uninstall(opts("generic", "project", root))
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 1 {
			t.Fatalf("results = %+v", out)
		}
		r := out[0]
		if len(r.Absent) != 1 || r.Absent[0] != "SKILL.md" {
			t.Errorf("absent = %v, want SKILL.md", r.Absent)
		}
		if len(r.Removed) != 1 || r.Removed[0] != "references/troubleshooting.md" {
			t.Errorf("removed = %v, want only the untouched owned file (the symlink and its target stay)", r.Removed)
		}
		if len(r.Kept) != 1 || r.Kept[0] != "references/sdk.md" {
			t.Errorf("kept = %v", r.Kept)
		}
		if got := mustRead(t, victim); got != "do not touch\n" {
			t.Error("the symlink target was written through")
		}
		if r.DirEmpty {
			t.Error("a directory holding a symlink was reported as removed")
		}
	})

	t.Run("entry removal denied", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		res := mustInstall(t, opts("generic", "project", root))
		references := filepath.Join(res[0].Dir, "references")
		covChmod(t, references, 0o500)
		_, err := skills.Uninstall(opts("generic", "project", root))
		p := problem(t, err)
		if p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "remove ") {
			t.Fatalf("err = %v, want the failed removal to be reported", err)
		}
		if _, statErr := os.Stat(filepath.Join(references, "sdk.md")); statErr != nil {
			t.Errorf("the denied file vanished: %v", statErr)
		}
	})

	t.Run("marker removal denied", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		res := mustInstall(t, opts("generic", "project", root))
		dir := res[0].Dir
		mk := readMarker(t, dir)
		mk.Files = []skills.MarkerFile{{Path: "already-gone.md", SHA256: strings.Repeat("0", 64)}}
		writeRaw(t, filepath.Join(dir, skills.MarkerName), mustJSON(t, mk))
		covChmod(t, dir, 0o500)
		_, err := skills.Uninstall(opts("generic", "project", root))
		p := problem(t, err)
		if p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "remove ") {
			t.Fatalf("err = %v, want the failed marker removal reported", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, skills.MarkerName)); statErr != nil {
			t.Errorf("denied marker removal deleted the marker: %v", statErr)
		}
	})

	t.Run("unreadable subdirectory is not pruned", func(t *testing.T) {
		covNeedPermissions(t)
		root := t.TempDir()
		res := mustInstall(t, opts("generic", "project", root))
		dir := res[0].Dir
		stuck := filepath.Join(dir, "zz-stuck")
		covMkdirAll(t, stuck)
		covWrite(t, filepath.Join(stuck, "keep.txt"), "user file\n")
		covChmod(t, stuck, 0o000)
		out, err := skills.Uninstall(opts("generic", "project", root))
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 1 || out[0].DirEmpty {
			t.Fatalf("uninstall = %+v, want the skill dir to survive", out)
		}
		if _, err := os.Stat(stuck); err != nil {
			t.Errorf("the unreadable directory was pruned: %v", err)
		}
	})

	t.Run("empty subdirectories are pruned bottom-up", func(t *testing.T) {
		root := t.TempDir()
		res := mustInstall(t, opts("generic", "project", root))
		dir := res[0].Dir
		covMkdirAll(t, filepath.Join(dir, "references", "deep", "deeper"))
		covMkdirAll(t, filepath.Join(dir, "aaa-empty"))
		out, err := skills.Uninstall(opts("generic", "project", root))
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 1 || !out[0].DirEmpty {
			t.Fatalf("uninstall = %+v", out)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("skill dir survived pruning its empty dirs: %v", err)
		}
	})
}

// TestConcurrentInstalls keeps the atomic write path honest under parallel writers: two agents at
// once either write the tree or refuse, never a mix.
func TestConcurrentInstalls(t *testing.T) {
	root := t.TempDir()
	var mu sync.Mutex
	results := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			agent := "generic"
			if i%2 == 0 {
				agent = "claude-code"
			}
			res, err := skills.Install(opts(agent, "project", root))
			mu.Lock()
			defer mu.Unlock()
			key := "ok"
			if err != nil {
				var p *httpx.Problem
				if !errors.As(err, &p) {
					t.Errorf("install %d: %T %v", i, err, err)
					return
				}
				key = p.Code
			} else if len(res) != 1 {
				t.Errorf("install %d returned %d results", i, len(res))
			}
			results[key]++
		}(i)
	}
	wg.Wait()
	if results["ok"] != 8 {
		t.Fatalf("outcomes = %v, want eight clean installs (idempotent or first-write)", results)
	}
	for _, dir := range []string{
		filepath.Join(root, ".agents", "skills", skillName),
		filepath.Join(root, ".claude", "skills", skillName),
	} {
		mk := readMarker(t, dir)
		if mk.Name != skillName {
			t.Errorf("marker in %s = %+v", dir, mk)
		}
		for _, f := range mk.Files {
			got := mustReadRaw(t, filepath.Join(dir, filepath.FromSlash(f.Path)))
			if covSum(got) != f.SHA256 {
				t.Errorf("%s: hash mismatch after concurrent installs", f.Path)
			}
		}
	}
	// No temp files were left behind by the atomic writers.
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasPrefix(d.Name(), ".smush-tmp-") {
			t.Errorf("leftover temp file %s", p)
		}
		return nil
	})
}
