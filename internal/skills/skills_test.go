package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/scaffold"
	"github.com/dbirks/smush/internal/skills"
	"github.com/dbirks/smush/internal/version"
)

const skillName = "smush-app-development"

func opts(agent, scope, root string) skills.Options {
	return skills.Options{Agent: agent, Scope: scope, Project: root, Home: filepath.Join(root, "home")}
}

func problem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func mustInstall(t *testing.T, o skills.Options) []skills.InstallResult {
	t.Helper()
	res, err := skills.Install(o)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return res
}

func TestListEmbedsOneVersionedSkill(t *testing.T) {
	all, err := skills.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Name != skillName {
		t.Fatalf("skills = %+v", all)
	}
	s := all[0]
	if s.Version != version.Version {
		t.Errorf("skill version %q must equal the CLI version %q", s.Version, version.Version)
	}
	if !strings.Contains(s.Description, "Smush") {
		t.Errorf("description = %q", s.Description)
	}
	wantFiles := map[string]bool{"SKILL.md": false, "references/sdk.md": false, "references/troubleshooting.md": false}
	for _, f := range s.Files {
		if _, ok := wantFiles[f.Path]; !ok {
			t.Errorf("unexpected skill file %s", f.Path)
			continue
		}
		wantFiles[f.Path] = true
		if len(f.SHA256) != 64 || f.Size <= 0 {
			t.Errorf("%s: sha256=%q size=%d", f.Path, f.SHA256, f.Size)
		}
	}
	for p, seen := range wantFiles {
		if !seen {
			t.Errorf("skill is missing %s", p)
		}
	}
}

func TestTargetPathsPerAgentAndScope(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proj")
	home := filepath.Join(t.TempDir(), "home")
	for _, tc := range []struct{ agent, scope, want string }{
		{"claude-code", "project", filepath.Join(root, ".claude", "skills")},
		{"claude-code", "user", filepath.Join(home, ".claude", "skills")},
		{"codex", "project", filepath.Join(root, ".agents", "skills")},
		{"codex", "user", filepath.Join(home, ".agents", "skills")},
		{"generic", "project", filepath.Join(root, ".agents", "skills")},
		{"generic", "user", filepath.Join(home, ".agents", "skills")},
	} {
		o := skills.Options{Agent: tc.agent, Scope: tc.scope, Project: root, Home: home}
		got, err := skills.TargetRoot(o)
		if err != nil {
			t.Fatalf("%s/%s: %v", tc.agent, tc.scope, err)
		}
		if got != tc.want {
			t.Errorf("%s/%s = %s, want %s", tc.agent, tc.scope, got, tc.want)
		}
	}
	for _, agent := range []string{"cursor", "", "claude-code/../x", "generic; rm -rf /"} {
		if err := skills.ValidateAgent(agent); err == nil {
			t.Errorf("agent %q accepted", agent)
		}
	}
	for _, scope := range []string{"", "machine", "system", "Project"} {
		if _, err := skills.TargetRoot(skills.Options{Agent: "generic", Scope: scope, Project: root, Home: home}); err == nil {
			t.Errorf("scope %q accepted", scope)
		}
	}
}

func TestInstallDryRunWritesNothing(t *testing.T) {
	root := t.TempDir()
	res := mustInstall(t, func() skills.Options { o := opts("claude-code", "project", root); o.DryRun = true; return o }())
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	r := res[0]
	if !r.DryRun {
		t.Error("DryRun not reported")
	}
	if len(r.Written) != 0 || len(r.Planned) == 0 {
		t.Errorf("dry run wrote %v", r.Written)
	}
	for _, p := range r.Planned {
		if p.Action != skills.ActionCreate {
			t.Errorf("planned action = %s for %s", p.Action, p.Path)
		}
		if !strings.HasSuffix(r.Dir, filepath.Join(".claude", "skills", skillName)) {
			t.Errorf("dir = %s", r.Dir)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".claude")); err == nil {
		t.Error("dry run created directories")
	}
}

func TestInstallThenIdempotentReinstall(t *testing.T) {
	root := t.TempDir()
	res := mustInstall(t, opts("codex", "project", root))
	dir := res[0].Dir
	if !strings.HasSuffix(dir, filepath.Join(".agents", "skills", skillName)) {
		t.Fatalf("dir = %s", dir)
	}
	skill, err := skills.Get(skillName)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range skill.Files {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatalf("%s: %v", f.Path, err)
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != f.SHA256 {
			t.Errorf("%s content hash mismatch after install", f.Path)
		}
	}
	mk := readMarker(t, dir)
	if mk.Name != skillName || mk.Version != version.Version || mk.Agent != "codex" || mk.Scope != "project" {
		t.Errorf("marker = %+v", mk)
	}
	if len(mk.Files) != len(skill.Files) {
		t.Errorf("marker files = %+v", mk.Files)
	}
	first, _ := os.ReadFile(filepath.Join(dir, skills.MarkerName))

	// Reinstall with nothing changed: every file is "unchanged", the marker is
	// byte-identical, and the install is deterministic.
	res2 := mustInstall(t, opts("codex", "project", root))
	for _, p := range res2[0].Planned {
		if p.Action != skills.ActionUnchanged {
			t.Errorf("second install action = %s for %s, want unchanged", p.Action, p.Path)
		}
	}
	if len(res2[0].Written) != 0 {
		t.Errorf("second install rewrote %v", res2[0].Written)
	}
	second, _ := os.ReadFile(filepath.Join(dir, skills.MarkerName))
	if string(first) != string(second) {
		t.Errorf("marker is not deterministic:\n%s\n%s", first, second)
	}
}

func TestInstallRefusesForeignFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".claude", "skills", skillName)
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	mine := "# my own skill notes\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "sdk.md"), []byte("mine too"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} {
		o := opts("claude-code", "project", root)
		o.Force = force
		_, err := skills.Install(o)
		p := problem(t, err)
		if p.Code != httpx.CodeConflict {
			t.Fatalf("force=%v: want CONFLICT, got %v", force, err)
		}
		list, _ := p.Details["conflicts"].([]string)
		if len(list) != 2 {
			t.Errorf("force=%v: conflicts = %v", force, p.Details)
		}
		if got := mustRead(t, filepath.Join(dir, "SKILL.md")); got != mine {
			t.Fatalf("a file we do not own was overwritten (force=%v)", force)
		}
	}
	// A dry run reports the same refusal.
	o := opts("claude-code", "project", root)
	o.DryRun = true
	if _, err := skills.Install(o); err == nil {
		t.Error("dry run should also refuse foreign files")
	}
}

func TestInstallOwnedFileSemantics(t *testing.T) {
	root := t.TempDir()
	res := mustInstall(t, opts("generic", "project", root))
	dir := res[0].Dir
	skillMD := filepath.Join(dir, "SKILL.md")
	markerPath := filepath.Join(dir, skills.MarkerName)

	// 1. Our own file, edited by the user since the install: refused without
	//    --force, restored with --force.
	if err := os.WriteFile(skillMD, []byte("my own notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := opts("generic", "project", root)
	if _, err := skills.Install(o); err == nil {
		t.Fatal("a locally modified owned file must be refused without --force")
	} else if p := problem(t, err); p.Code != httpx.CodeConflict {
		t.Fatalf("want CONFLICT, got %v", err)
	}
	if got := mustRead(t, skillMD); got != "my own notes\n" {
		t.Errorf("the refusal still changed the file: %q", got)
	}
	o.Force = true
	res2 := mustInstall(t, o)
	var action skills.Action
	for _, p := range res2[0].Planned {
		if p.Path == "SKILL.md" {
			action = p.Action
		}
	}
	if action != skills.ActionUpgrade {
		t.Errorf("action = %s, want %s", action, skills.ActionUpgrade)
	}
	if body := mustRead(t, skillMD); !strings.Contains(body, "name: "+skillName) {
		t.Errorf("--force did not restore our content: %.80s", body)
	}

	// 2. A version bump: the file on disk matches what we wrote, but the new
	//    embedded content differs. That is replaced without --force and the
	//    marker is updated.
	if err := os.WriteFile(skillMD, []byte("older version of the skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mk := readMarker(t, dir)
	sum := sha256.Sum256([]byte("older version of the skill\n"))
	for i := range mk.Files {
		if mk.Files[i].Path == "SKILL.md" {
			mk.Files[i].SHA256 = hex.EncodeToString(sum[:])
		}
	}
	writeRaw(t, markerPath, mustJSON(t, mk))
	res3 := mustInstall(t, opts("generic", "project", root))
	for _, p := range res3[0].Planned {
		if p.Path == "SKILL.md" && p.Action != skills.ActionOverwrite {
			t.Errorf("action = %s, want %s", p.Action, skills.ActionOverwrite)
		}
	}
	if body := mustRead(t, skillMD); !strings.Contains(body, "name: "+skillName) {
		t.Errorf("upgrade did not write current content: %.80s", body)
	}
	if readMarker(t, dir).Files[0].SHA256 == hex.EncodeToString(sum[:]) {
		t.Error("marker hash was not updated")
	}
}

func TestUninstallRemovesOnlyOwnedUnchangedFiles(t *testing.T) {
	root := t.TempDir()
	res := mustInstall(t, opts("claude-code", "user", root))
	dir := res[0].Dir
	skill, err := skills.Get(skillName)
	if err != nil {
		t.Fatal(err)
	}
	// user additions and a local edit must survive
	custom := filepath.Join(dir, "my-notes.md")
	if err := os.WriteFile(custom, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "sdk.md"), []byte("hand edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// nothing else in the fake home may change
	profile := filepath.Join(res[0].Dir, "..", "..", "..", ".zshrc")
	home := filepath.Clean(filepath.Join(dir, "..", "..", ".."))
	if err := os.WriteFile(profile, []byte("export SMUSH_HOME=/nonexistent-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := treeHashes(t, home)

	out, err := skills.Uninstall(opts("claude-code", "user", root))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("uninstall = %+v", out)
	}
	r := out[0]
	if len(r.Removed) != len(skill.Files)-1 {
		t.Errorf("removed %v, want %d files", r.Removed, len(skill.Files)-1)
	}
	if len(r.Kept) != 1 || r.Kept[0] != "references/sdk.md" {
		t.Errorf("kept = %v", r.Kept)
	}
	if _, err := os.Stat(custom); err != nil {
		t.Error("the user's own file was deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, skills.MarkerName)); err == nil {
		t.Error("the marker was left behind")
	}
	if r.DirEmpty {
		t.Error("a directory with remaining files must not be removed")
	}
	after := treeHashes(t, home)
	for p, sum := range before {
		if strings.Contains(p, ".zshrc") && after[p] != sum {
			t.Errorf("shell profile changed: %s", p)
		}
		if strings.HasPrefix(p, filepath.Join(home, ".claude")+string(filepath.Separator)) && !inAny(p, append(r.Removed, skills.MarkerName)) && after[p] != sum {
			t.Errorf("file changed outside the removal list: %s", p)
		}
	}
	// A second uninstall finds nothing of ours.
	out, err = skills.Uninstall(opts("claude-code", "user", root))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Errorf("second uninstall = %+v", out)
	}
	// After removing the leftovers, the directory is pruned.
	if err := os.Remove(custom); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "references", "sdk.md")); err != nil {
		t.Fatal(err)
	}
	res = mustInstall(t, opts("claude-code", "user", root))
	out, err = skills.Uninstall(opts("claude-code", "user", root))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !out[0].DirEmpty {
		t.Fatalf("clean uninstall should remove the skill dir: %+v", out)
	}
	if _, err := os.Stat(res[0].Dir); !os.IsNotExist(err) {
		t.Errorf("skill dir still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills")); err != nil {
		t.Errorf("the agent's skills root must survive: %v", err)
	}
}

func TestUninstallRefusesTraversalInMarker(t *testing.T) {
	root := t.TempDir()
	res := mustInstall(t, opts("generic", "project", root))
	dir := res[0].Dir
	eviledger := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(eviledger, []byte("victim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := skills.Marker{Name: skillName, Version: "1", Agent: "generic", Scope: "project",
		Files: []skills.MarkerFile{{Path: "../outside.txt", SHA256: strings.Repeat("0", 64)}}}
	writeRaw(t, filepath.Join(dir, skills.MarkerName), mustJSON(t, bad))
	_, err := skills.Uninstall(opts("generic", "project", root))
	if p := problem(t, err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for a traversal path in the marker, got %v", err)
	}
	if got := mustRead(t, eviledger); got != "victim\n" {
		t.Error("outside file was touched")
	}
	// A marker claiming a different skill is refused too.
	writeRaw(t, filepath.Join(dir, skills.MarkerName),
		[]byte(`{"name":"other-skill","version":"1","agent":"generic","scope":"project","files":[]}`))
	if _, err := skills.Uninstall(opts("generic", "project", root)); err == nil {
		t.Error("a marker for a different skill must be refused")
	}
	// A corrupt marker is refused, not ignored.
	writeRaw(t, filepath.Join(dir, skills.MarkerName), []byte("{"))
	if _, err := skills.Uninstall(opts("generic", "project", root)); err == nil {
		t.Error("a corrupt marker must be refused")
	}
}

func TestInstallRefusesSymlinks(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, ".claude", "skills")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	_, err := skills.Install(opts("claude-code", "project", root))
	if p := problem(t, err); p.Code != httpx.CodeForbidden {
		t.Fatalf("want FORBIDDEN for a symlinked skills root, got %v", err)
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Errorf("symlink target was written into: %v %v", entries, err)
	}

	// Symlinked SKILL.md inside an installed skill is never followed.
	root2 := t.TempDir()
	res := mustInstall(t, opts("codex", "project", root2))
	dir := res[0].Dir
	victim := filepath.Join(root2, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "SKILL.md")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := skills.Install(opts("codex", "project", root2)); err == nil {
		t.Fatal("expected a refusal to write through a symlinked SKILL.md")
	}
	if got := mustRead(t, victim); got != "do not touch\n" {
		t.Error("symlink target content changed")
	}
}

func TestValidateRelPath(t *testing.T) {
	for _, ok := range []string{"SKILL.md", "references/sdk.md", "a/b/c.md"} {
		if err := skills.ValidateRelPath(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/abs.md", "../x.md", "a/../b.md", "a//b.md", "./a.md", "a\\b.md", "a/./b.md"} {
		if err := skills.ValidateRelPath(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, bad := range []string{"..", "SKILL MD", "Upper", "-lead", "trail-", "a..b", strings.Repeat("a", 65)} {
		if err := skills.ValidateName(bad); err == nil {
			t.Errorf("skill name %q accepted", bad)
		}
	}
}

func TestEmbeddedSkillsInSyncWithSource(t *testing.T) {
	root := repoRoot(t)
	d, err := scaffold.CompareEntryTrees(filepath.Join(root, "skills"), filepath.Join(root, "internal", "skills", "embedded"), "SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Empty() {
		t.Fatalf("internal/skills/embedded is out of sync with skills/: %s\nrun scripts/sync-templates.sh", d)
	}
}

func TestInstallUnknownSkill(t *testing.T) {
	o := opts("generic", "project", t.TempDir())
	o.Skill = "does-not-exist"
	if _, err := skills.Install(o); err == nil {
		t.Fatal("expected NOT_FOUND")
	} else if p := problem(t, err); p.Code != httpx.CodeNotFound {
		t.Fatalf("want NOT_FOUND, got %v", p)
	}
}

// --- helpers ---------------------------------------------------------------

func readMarker(t *testing.T, dir string) skills.Marker {
	t.Helper()
	b := mustReadRaw(t, filepath.Join(dir, skills.MarkerName))
	var mk skills.Marker
	if err := json.Unmarshal(b, &mk); err != nil {
		t.Fatalf("marker is not valid JSON: %v\n%s", err, b)
	}
	return mk
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustRead(t *testing.T, p string) string { return string(mustReadRaw(t, p)) }

func mustReadRaw(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeRaw(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func treeHashes(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func inAny(p string, rel []string) bool {
	for _, r := range rel {
		if strings.HasSuffix(p, filepath.FromSlash(r)) {
			return true
		}
	}
	return false
}

func repoRoot(t *testing.T) string {
	t.Helper()
	cur, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			t.Fatal("go.mod not found")
		}
		cur = parent
	}
}
