package skills_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/skills"
)

// A project-scope install must not depend on $HOME: Options.resolve() used to
// resolve the user home for every scope, so `smush skills install --scope
// project` failed outright when the environment had no home directory.

func TestProjectScopeWorksWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	proj := t.TempDir()
	root, err := skills.TargetRoot(skills.Options{Agent: "claude-code", Scope: "project", Project: proj})
	if err != nil {
		t.Fatalf("TargetRoot project scope without $HOME: %v", err)
	}
	if want := filepath.Join(proj, ".claude", "skills"); root != want {
		t.Fatalf("root = %q, want %q", root, want)
	}
	res, err := skills.Install(skills.Options{Agent: "generic", Scope: "project", Project: proj})
	if err != nil {
		t.Fatalf("Install project scope without $HOME: %v", err)
	}
	if len(res) == 0 {
		t.Fatal("Install returned no results")
	}
}

func TestUserScopeFailsClearlyWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	_, err := skills.Install(skills.Options{Agent: "generic", Scope: "user"})
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("user scope without $HOME: want *httpx.Problem, got %T: %v", err, err)
	}
	if p.Code != httpx.CodeInvalidArgument {
		t.Errorf("code = %q, want %q", p.Code, httpx.CodeInvalidArgument)
	}
	if !strings.Contains(p.Message, "home") {
		t.Errorf("error %q does not mention the home directory", p.Message)
	}
}
