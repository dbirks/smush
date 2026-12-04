package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// withStoreRunner installs a fake `pnpm store path` runner for one test and
// restores the real one plus the memo cache afterwards (M2-002).
func withStoreRunner(t *testing.T, runner func(ctx context.Context, pnpm, workDir string) (string, error)) {
	t.Helper()
	old := pnpmStorePathRunner
	pnpmStorePathRunner = runner
	clearStoreDirCache()
	t.Cleanup(func() {
		pnpmStorePathRunner = old
		clearStoreDirCache()
	})
}

// TestHostStoreDirStripsLayoutSuffix covers the success path: the store pnpm
// reports ends in /v<N>, which pnpm re-appends, so it must be stripped. It also
// covers the per-pnpm memoization.
func TestHostStoreDirStripsLayoutSuffix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path layout")
	}
	var mu sync.Mutex
	var calls int
	var gotPnpm, gotWork string
	withStoreRunner(t, func(_ context.Context, pnpm, workDir string) (string, error) {
		mu.Lock()
		calls++
		gotPnpm, gotWork = pnpm, workDir
		mu.Unlock()
		return "/host/store/v11\n", nil
	})
	if got := hostStoreDir(context.Background(), "/bin/pnpm-host"); got != "/host/store" {
		t.Fatalf("hostStoreDir = %q, want %q", got, "/host/store")
	}
	if gotPnpm != "/bin/pnpm-host" {
		t.Fatalf("runner asked for %q", gotPnpm)
	}
	// The command must not run with the project as its working directory: the
	// runner is handed a fresh temp directory (removed again afterwards).
	if gotWork == "" || gotWork == "/host" || gotWork == "/host/store/v11" {
		t.Fatalf("unexpected working directory %q", gotWork)
	}
	// Memoized per pnpm path: a second call does not re-run the command.
	if got := hostStoreDir(context.Background(), "/bin/pnpm-host"); got != "/host/store" {
		t.Fatalf("cached value = %q", got)
	}
	mu.Lock()
	if calls != 1 {
		mu.Unlock()
		t.Fatalf("expected one lookup per pnpm path, got %d", calls)
	}
	mu.Unlock()
	// A different pnpm path is a different store lookup.
	hostStoreDir(context.Background(), "/bin/pnpm-other")
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected a lookup per pnpm path, got %d", calls)
	}
}

// TestHostStoreDirFailureNotCached: a failing `pnpm store path` yields "" and is
// retried by the next build instead of being memoized forever.
func TestHostStoreDirFailureNotCached(t *testing.T) {
	var calls int
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		calls++
		return "", errors.New("pnpm: command not found")
	})
	for i := 0; i < 2; i++ {
		if got := hostStoreDir(context.Background(), "/bin/nope"); got != "" {
			t.Fatalf("hostStoreDir = %q, want \"\"", got)
		}
	}
	if calls != 2 {
		t.Fatalf("failures must not be cached, got %d calls", calls)
	}
}

// TestHostStoreDirRejectsUnusableOutput: output that is not an absolute store
// path is treated as "no store", never handed to --store-dir.
func TestHostStoreDirRejectsUnusableOutput(t *testing.T) {
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return "store/v11\n", nil
	})
	if got := hostStoreDir(context.Background(), "pnpm-rel"); got != "" {
		t.Fatalf("hostStoreDir = %q, want \"\"", got)
	}
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return "/\n", nil
	})
	if got := hostStoreDir(context.Background(), "pnpm-root"); got != "" {
		t.Fatalf("hostStoreDir = %q, want \"\"", got)
	}
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return "\n", nil
	})
	if got := hostStoreDir(context.Background(), "pnpm-empty"); got != "" {
		t.Fatalf("hostStoreDir = %q, want \"\"", got)
	}
}

// TestHostStoreDirEnvOverrideWins: SMUSH_BUILD_STORE_DIR is an explicit host
// setting and must win without consulting pnpm at all; a relative value is not a
// store path and falls back to the query.
func TestHostStoreDirEnvOverrideWins(t *testing.T) {
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		t.Fatal("pnpm store path must not run when SMUSH_BUILD_STORE_DIR is set")
		return "", nil
	})
	t.Setenv("SMUSH_BUILD_STORE_DIR", "/override/store")
	if got, want := hostStoreDir(context.Background(), "pnpm"), filepath.Clean("/override/store"); got != want {
		t.Fatalf("hostStoreDir = %q, want %q", got, want)
	}
	t.Setenv("SMUSH_BUILD_STORE_DIR", "relative/store")
	ran := false
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		ran = true
		return "/host/store/v3", nil
	})
	if got := hostStoreDir(context.Background(), "pnpm-fallback"); got != "/host/store" || !ran {
		t.Fatalf("hostStoreDir = %q, ran = %v", got, ran)
	}
}

// fakeFailingPnpm writes a pnpm stand-in that echoes its arguments and fails, so
// the arguments of the verification install can be read back from the problem
// message without a real store.
func fakeFailingPnpm(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "fake-pnpm.sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"ARGS $*\"\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return fake
}

// TestFrozenInstallIgnoresProjectModulesYaml is the M2-002 regression: the store
// passed to the offline verification install is the host's, and a project whose
// node_modules/.modules.yaml names another directory must not change it.
func TestFrozenInstallIgnoresProjectModulesYaml(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	hostStore := filepath.Join(t.TempDir(), "host-store", "v11")
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return hostStore + "\n", nil
	})
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	// npmProject itself sets the opt-out; the verification under test must run.
	t.Setenv("SMUSH_BUILD_STORE_DIR", "")
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	// The attacker-controlled store the project's own metadata points at.
	evil := filepath.Join(root, "evil-store", "v11")
	if err := os.MkdirAll(filepath.Join(proj, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "node_modules", ".modules.yaml"),
		[]byte("storeDir: "+evil+"\nlayoutVersion: 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := fakeFailingPnpm(t, proj)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := VerifyFrozenInstallWithOptions(ctx, proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 20 * time.Second})
	if err == nil {
		t.Fatal("expected the failing fake install to fail the verification")
	}
	msg := asProblem(t, err).Message
	if want := "--store-dir=" + filepath.Dir(hostStore); !strings.Contains(msg, want) {
		t.Fatalf("expected the host store %q in %q", want, msg)
	}
	if strings.Contains(msg, evil) || strings.Contains(msg, filepath.Dir(evil)) {
		t.Fatalf("the project's .modules.yaml storeDir leaked into the install: %s", msg)
	}
}

// TestFrozenInstallWithoutHostStorePassesNoStoreDir: when the host store cannot
// be determined the install is attempted with no --store-dir at all, so pnpm
// fails with its own offline error instead of the server guessing a directory.
func TestFrozenInstallWithoutHostStorePassesNoStoreDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return "", fmt.Errorf("exit status 1")
	})
	root := t.TempDir()
	proj := npmProject(t, filepath.Join(root, "app"), "import d from \"dep\"; export default d;")
	// npmProject itself sets the opt-out; the verification under test must run.
	t.Setenv("SMUSH_BUILD_STORE_DIR", "")
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	write(t, proj, "package.json", `{"dependencies":{"dep":"1.0.0"}}`)
	write(t, proj, "pnpm-lock.yaml", lockWith("dep", "1.0.0"))
	if err := os.MkdirAll(filepath.Join(proj, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "node_modules", ".modules.yaml"),
		[]byte("storeDir: "+filepath.Join(root, "any-store", "v11")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := fakeFailingPnpm(t, proj)
	err := VerifyFrozenInstallWithOptions(context.Background(), proj, FrozenInstallOptions{PnpmPath: fake, Timeout: 20 * time.Second})
	if err == nil {
		t.Fatal("expected the failing fake install to fail the verification")
	}
	msg := asProblem(t, err).Message
	if strings.Contains(msg, "--store-dir") {
		t.Fatalf("no --store-dir expected when the host store is unknown: %s", msg)
	}
}

// TestExecPnpmStorePathUsesRealEnvInEmptyCwd exercises the real runner against a
// script that reports its cwd: the working directory must be a fresh empty temp
// directory (never the project) and the environment must be the server's own,
// so pnpm reports the host user's store.
func TestExecPnpmStorePathUsesRealEnvInEmptyCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake pnpm")
	}
	root := t.TempDir()
	proj := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(proj, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".npmrc"), []byte("store-dir="+filepath.Join(root, "project-store")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	probe := filepath.Join(root, "cwd.txt")
	fake := filepath.Join(root, "pnpm-fake")
	script := "#!/bin/sh\n" +
		// The cwd must be empty: no project manifest, .npmrc or workspace file.
		"test -z \"$(ls -A .)\" || { echo NOT_EMPTY >&2; exit 3; }\n" +
		// The server's real HOME must reach pnpm, not the install's temp HOME.
		"[ \"$HOME\" = \"" + home + "\" ] || { echo WRONG_HOME >&2; exit 4; }\n" +
		"pwd > \"" + probe + "\"\n" +
		"echo \"" + filepath.Join(root, "store") + "/v11\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	work, err := os.MkdirTemp("", "smush-store-path-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(work)
	out, err := execPnpmStorePath(context.Background(), fake, work)
	if err != nil {
		t.Fatalf("execPnpmStorePath: %v (%s)", err, out)
	}
	if strings.TrimSpace(out) != filepath.Join(root, "store")+"/v11" {
		t.Fatalf("output: %q", out)
	}
	recorded, err := os.ReadFile(probe)
	if err != nil {
		t.Fatalf("the store lookup never ran: %v", err)
	}
	cwd := strings.TrimSpace(string(recorded))
	if cwd == proj || cwd == root {
		t.Fatalf("store lookup ran in the project tree: %q", cwd)
	}
	// queryPnpmStorePath must strip pnpm's layout-version suffix.
	withStoreRunner(t, func(context.Context, string, string) (string, error) {
		return execPnpmStorePath(context.Background(), fake, work)
	})
	if got := hostStoreDir(context.Background(), fake); got != filepath.Join(root, "store") {
		t.Fatalf("hostStoreDir = %q, want %q", got, filepath.Join(root, "store"))
	}
}
