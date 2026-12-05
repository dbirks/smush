package sdkkit

import (
	"os"
	"path/filepath"
	"testing"
)

// RR33-014: one shared upward walk for "which directory is the Smush checkout", used by
// FindRepoRoot and by the CLI's preview checkout detection.

// rr33Checkout creates a directory holding go.mod with the given content (empty for no manifest)
// plus an optional nested subdirectory, and returns the directory a walk should start from together
// with the checkout root above it.
func rr33Checkout(t *testing.T, gomod, sub string) (dir, root string) {
	t.Helper()
	root = t.TempDir()
	if gomod != "" {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(gomod), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir = root
	if sub != "" {
		dir = filepath.Join(root, sub)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir, root
}

const rr33SmushMod = "module github.com/dbirks/smush\n\ngo 1.27\n"

// rr33CheckoutFirst is rr33Checkout yielding only the start directory, for use in literal lists.
func rr33CheckoutFirst(t *testing.T, gomod, sub string) string {
	t.Helper()
	dir, _ := rr33Checkout(t, gomod, sub)
	return dir
}

func TestRR33FindSmushRepoWalksUpToTheCheckout(t *testing.T) {
	dir, root := rr33Checkout(t, rr33SmushMod, filepath.Join("internal", "x", "y"))
	got, ok := FindSmushRepo(dir)
	if !ok {
		t.Fatal("FindSmushRepo did not find the ancestor checkout")
	}
	if got != root {
		t.Fatalf("FindSmushRepo(%q) = %q, want the checkout root %q", dir, got, root)
	}
}

func TestRR33FindSmushRepoStartsAtTheFileItself(t *testing.T) {
	dir, _ := rr33Checkout(t, "module\tgithub.com/dbirks/smush // the server\n", "")
	got, ok := FindSmushRepo(dir)
	if !ok || got != dir {
		t.Fatalf("FindSmushRepo(%q) = %q, %v, want the directory itself", dir, got, ok)
	}
}

func TestRR33FindSmushRepoRejectsForeignModules(t *testing.T) {
	// A nested module that is not Smush must not stop the walk: the ancestor still counts.
	dir, root := rr33Checkout(t, rr33SmushMod, "pkg")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/dbirks/smush-fork\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := FindSmushRepo(dir)
	if !ok || got != root {
		t.Fatalf("FindSmushRepo(%q) = %q, %v, want the parent checkout", dir, got, ok)
	}

	// Nothing above a foreign module is Smush either: false, and no path.
	if got, ok := FindSmushRepo(rr33CheckoutFirst(t, "module example.com/other\n", "")); ok || got != "" {
		t.Fatalf("FindSmushRepo over a foreign module = %q, %v", got, ok)
	}
	// A directory with no go.mod at all, and one that does not exist, are both "not a checkout".
	if got, ok := FindSmushRepo(rr33CheckoutFirst(t, "", "")); ok || got != "" {
		t.Fatalf("FindSmushRepo without go.mod = %q, %v", got, ok)
	}
	if got, ok := FindSmushRepo(filepath.Join(t.TempDir(), "missing")); ok || got != "" {
		t.Fatalf("FindSmushRepo over a missing directory = %q, %v", got, ok)
	}
	// A directory named go.mod is not a module manifest.
	dangling := filepath.Join(t.TempDir(), "go.mod")
	if err := os.Mkdir(dangling, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, ok := FindSmushRepo(filepath.Dir(dangling)); ok || got != "" {
		t.Fatalf("FindSmushRepo over a go.mod directory = %q, %v", got, ok)
	}
}

func TestRR33FindSmushRepoEmptyStartDirUsesCwd(t *testing.T) {
	dir, root := rr33Checkout(t, rr33SmushMod, "cmd")
	t.Chdir(dir)
	got, ok := FindSmushRepo("")
	if !ok || got != root {
		t.Fatalf("FindSmushRepo(\"\") from %q = %q, %v", dir, got, ok)
	}
}

// FindRepoRoot keeps its (path, ok, error) contract and must agree with the shared walk.
func TestRR33FindRepoRootAgreesWithFindSmushRepo(t *testing.T) {
	for _, start := range []string{
		rr33CheckoutFirst(t, rr33SmushMod, "internal/httpx"),
		rr33CheckoutFirst(t, "module example.com/other\n", ""),
		rr33CheckoutFirst(t, "", ""),
	} {
		root, ok, err := FindRepoRoot(start)
		if err != nil {
			t.Fatalf("FindRepoRoot(%q): %v", start, err)
		}
		wantRoot, wantOK := FindSmushRepo(start)
		if root != wantRoot || ok != wantOK {
			t.Errorf("FindRepoRoot(%q) = %q, %v but FindSmushRepo = %q, %v", start, root, ok, wantRoot, wantOK)
		}
	}
	if _, _, err := FindRepoRoot(filepath.Join(t.TempDir(), "nope")); err != nil {
		t.Errorf("FindRepoRoot over a missing directory = %v, want no error", err)
	}
}
