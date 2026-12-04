package build

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// jobsProject writes a minimal valid project that declares backend jobs via
// the extra TOML text (J-01, ARCHITECTURE §12).
func jobsProject(t *testing.T, backendTable string) string {
	t.Helper()
	dir := t.TempDir()
	toml := "schema = 1\nid = \"com.example.jobs\"\nname = \"Jobs\"\nentry = \"src/main.ts\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n\n" + backendTable
	if err := os.WriteFile(filepath.Join(dir, "smush.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.ts"), []byte("export default {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "backend"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backend", "handler.ts"), []byte("export function handle() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func wantJobsProblem(t *testing.T, err error, field string) {
	t.Helper()
	p := asProblem(t, err)
	if p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code = %s, want INVALID_ARGUMENT (%v)", p.Code, err)
	}
	if p.Details["file"] != "smush.toml" {
		t.Fatalf("details.file = %v, want smush.toml", p.Details["file"])
	}
	if p.Details["field"] != field {
		t.Fatalf("details.field = %v, want %q", p.Details["field"], field)
	}
}

// TestLoadProjectAcceptsBackendJobs: [[backend.jobs]] entries load into
// TomlBackend.Jobs with safe_to_retry.
func TestLoadProjectAcceptsBackendJobs(t *testing.T) {
	dir := jobsProject(t, `[backend]
kind = "wasm-js"
entry = "backend/handler.ts"

[[backend.jobs]]
type = "research"
safe_to_retry = true

[[backend.jobs]]
type = "digest.daily"
`)
	p, err := LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	jobs := p.Manifest.Backend.Jobs
	if len(jobs) != 2 {
		t.Fatalf("jobs = %+v", jobs)
	}
	if jobs[0].Type != "research" || !jobs[0].SafeToRetry {
		t.Errorf("jobs[0] = %+v", jobs[0])
	}
	if jobs[1].Type != "digest.daily" || jobs[1].SafeToRetry {
		t.Errorf("jobs[1] = %+v (safe_to_retry defaults to false)", jobs[1])
	}
}

// TestBackendJobsValidation pins the J-01 declaration rules: a declared kind
// needs backend.entry, types match the pattern, at most 32, no duplicates, and
// the problem cites backend.jobs[i].type.
func TestBackendJobsValidation(t *testing.T) {
	one := func(extra string) string {
		return "[backend]\nkind = \"wasm-js\"\nentry = \"backend/handler.ts\"\n" + extra
	}
	t.Run("bad pattern cites the field", func(t *testing.T) {
		dir := jobsProject(t, one("[[backend.jobs]]\ntype = \"Research\"\n"))
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.jobs[0].type")
	})
	t.Run("64 char type is ok, 65 is not", func(t *testing.T) {
		long := strings.Repeat("a", 64)
		dir := jobsProject(t, one("[[backend.jobs]]\ntype = \""+long+"\"\n"))
		if _, err := LoadProject(dir); err != nil {
			t.Fatalf("64-char type rejected: %v", err)
		}
		dir = jobsProject(t, one("[[backend.jobs]]\ntype = \""+long+"b\"\n"))
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.jobs[0].type")
	})
	t.Run("second index is cited", func(t *testing.T) {
		dir := jobsProject(t, one("[[backend.jobs]]\ntype = \"ok\"\n\n[[backend.jobs]]\ntype = \"Bad\"\n"))
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.jobs[1].type")
	})
	t.Run("duplicate type cites the second entry", func(t *testing.T) {
		dir := jobsProject(t, one("[[backend.jobs]]\ntype = \"research\"\n\n[[backend.jobs]]\ntype = \"research\"\n"))
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.jobs[1].type")
	})
	t.Run("more than 32 kinds is rejected", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("[backend]\nkind = \"wasm-js\"\nentry = \"backend/handler.ts\"\n")
		for i := 0; i < 33; i++ {
			fmt.Fprintf(&sb, "\n[[backend.jobs]]\ntype = \"job%02d\"\n", i)
		}
		dir := jobsProject(t, sb.String())
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.jobs")
	})
	t.Run("exactly 32 kinds is accepted", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("[backend]\nkind = \"wasm-js\"\nentry = \"backend/handler.ts\"\n")
		for i := 0; i < 32; i++ {
			fmt.Fprintf(&sb, "\n[[backend.jobs]]\ntype = \"job%02d\"\n", i)
		}
		dir := jobsProject(t, sb.String())
		if _, err := LoadProject(dir); err != nil {
			t.Fatalf("32 jobs rejected: %v", err)
		}
	})
	t.Run("jobs without backend.entry are rejected", func(t *testing.T) {
		dir := jobsProject(t, "[backend]\nkind = \"wasm-js\"\n\n[[backend.jobs]]\ntype = \"research\"\n")
		_, err := LoadProject(dir)
		wantJobsProblem(t, err, "backend.entry")
	})
	t.Run("no jobs leaves validation untouched", func(t *testing.T) {
		dir := jobsProject(t, "[backend]\nkind = \"wasm-js\"\nentry = \"backend/handler.ts\"\n")
		p, err := LoadProject(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Manifest.Backend.Jobs) != 0 {
			t.Fatalf("jobs = %+v", p.Manifest.Backend.Jobs)
		}
	})
}
