package config

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockRejectsSecondHolder(t *testing.T) {
	p := tempPaths(t)
	release, err := Lock(p)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if _, err := Lock(p); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Lock err = %v, want ErrLocked", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	release2, err := Lock(p)
	if err != nil {
		t.Fatalf("relock: %v", err)
	}
	if err := release2(); err != nil {
		t.Fatalf("release 2: %v", err)
	}
	// Third acquisition after release must work too.
	release3, err := Lock(p)
	if err != nil {
		t.Fatalf("third lock: %v", err)
	}
	if err := release3(); err != nil {
		t.Fatalf("release 3: %v", err)
	}
}

func TestLockCreatesDataDirAndFile(t *testing.T) {
	p := tempPaths(t)
	release, err := Lock(p)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	defer func() { _ = release() }()
	fi, err := os.Stat(filepath.Join(p.Data, LockFile))
	if err != nil {
		t.Fatalf("lock file: %v", err)
	}
	if !strings.Contains(fi.Name(), "smush.lock") {
		t.Fatalf("lock file name = %q", fi.Name())
	}
	b, err := os.ReadFile(filepath.Join(p.Data, LockFile))
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	if got, want := strings.TrimSpace(string(b)), itoa(os.Getpid()); got != want {
		t.Fatalf("lock file = %q, want pid %s", got, want)
	}
}

// lockChildEnv tells TestLockChild that the test binary was re-executed as a lock competitor.
const lockChildEnv = "SMUSH_LOCK_CHILD"

func TestLockBlocksAnotherProcess(t *testing.T) {
	p := tempPaths(t)
	release, err := Lock(p)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	defer func() { _ = release() }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestLockChild$", "-test.v")
	cmd.Env = append(os.Environ(), lockChildEnv+"="+p.Data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("competitor process failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "SMUSH-LOCKED") {
		t.Fatalf("competitor acquired the lock while this process held it:\n%s", out)
	}
}

// TestLockChild re-executes the test binary to prove the lock is held across processes. It is skipped in
// the parent run.
func TestLockChild(t *testing.T) {
	data := os.Getenv(lockChildEnv)
	if data == "" {
		t.Skip("lock competitor helper")
	}
	p := Paths{Data: data}
	_, err := Lock(p)
	if errors.Is(err, ErrLocked) {
		fmt.Println("SMUSH-LOCKED")
		return
	}
	t.Fatalf("competitor Lock err = %v, want ErrLocked", err)
}

func TestLockReleaseIsIdempotent(t *testing.T) {
	p := tempPaths(t)
	release, err := Lock(p)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
}

func TestErrLockedMessage(t *testing.T) {
	if got := ErrLocked.Error(); !strings.Contains(got, "another smush server") {
		t.Fatalf("ErrLocked = %q", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
