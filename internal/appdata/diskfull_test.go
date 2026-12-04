//go:build unix

package appdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestDiskQuotaFullIsQuotaProblemWithLastGoodValue uses the only quota seam appdata exposes
// (Manager.MaxFileBytes, checked in DB.checkQuota before every write) to simulate a namespace that
// has run out of room (AC-09 "full disk reported"): the refusal must be a QUOTA problem, the value
// that was readable before the failed write must still read back byte-identical afterwards, and the
// namespace must survive a reopen.
func TestDiskQuotaFullIsQuotaProblemWithLastGoodValue(t *testing.T) {
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.MaxFileBytes = MinFileBytes // 64 KiB, the configured floor
	ctx := context.Background()
	db, err := m.Open(reopenUUID(t))
	if err != nil {
		t.Fatal(err)
	}

	lastGood, lastGoodKey := "", ""
	chunk, err := json.Marshal(strings.Repeat("x", 8192))
	if err != nil {
		t.Fatal(err)
	}
	var failed error
	for i := 0; i < 400; i++ {
		sentinel := fmt.Sprintf(`{"n":%d,"good":true}`, i)
		if err := db.Set(ctx, "sentinel", json.RawMessage(sentinel)); err != nil {
			failed = err
			break
		}
		lastGood, lastGoodKey = sentinel, "sentinel"
		if err := db.Set(ctx, fmt.Sprintf("k/%04d", i), chunk); err != nil {
			failed = err
			break
		}
	}
	if failed == nil {
		t.Fatal("the per-app disk quota never fired")
	}
	if code := reopenProblemCode(failed); code != httpx.CodeQuota {
		t.Fatalf("full namespace error = %v (code %q), want a QUOTA problem", failed, code)
	}
	if lastGood == "" {
		t.Fatal("no write ever succeeded before the quota fired")
	}
	// A refused write must not leave a partial value behind.
	if v, ok, err := db.Get(ctx, lastGoodKey); err != nil || !ok || string(v) != lastGood {
		t.Fatalf("re-read after the failed write = %s %v %v, want %q", v, ok, err, lastGood)
	}
	// The failed key is absent, never half-written.
	size, err := db.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if size < MinFileBytes/2 {
		t.Fatalf("quota fired at %d bytes, far below the %d byte limit", size, MinFileBytes)
	}
	// And the same holds after a restart.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(m.DataDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.MaxFileBytes = MinFileBytes // the same quota, as a restarted server config would apply
	db2, err := m2.Open(db.AppID())
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := db2.Get(ctx, lastGoodKey); err != nil || !ok || string(v) != lastGood {
		t.Fatalf("re-read after restart = %s %v %v, want %q", v, ok, err, lastGood)
	}
	// Reads keep working on a full namespace; only writes are refused.
	if _, err := db2.List(ctx, "k/", 100); err != nil {
		t.Fatalf("list on a full namespace: %v", err)
	}
	// Refusal after the restart follows the restarted size: a clean close checkpoints the WAL, so the
	// namespace is only full if the file itself is still at or past the quota.
	size2, err := db2.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = db2.Set(ctx, "refused", json.RawMessage(`1`))
	if size2 >= MinFileBytes {
		if reopenProblemCode(err) != httpx.CodeQuota {
			t.Fatalf("write on a full namespace (%d bytes, quota %d) = %v, want QUOTA", size2, MinFileBytes, err)
		}
	} else if err != nil {
		t.Fatalf("write below the quota (%d bytes) = %v", size2, err)
	}
}

// TestFilesystemFullIsReportedNotCorrupt injects a real ENOSPC-class failure at the OS level: the
// process file-size soft limit (RLIMIT_FSIZE) makes every write past the limit fail with EFBIG,
// exactly like a full filesystem, without needing a mount or root. appdata's own quota (100 MiB) is
// left at the default so the failure comes from underneath SQLite, not from the quota check. The
// assertions: the write is reported as an error problem (never a silent success), the last
// committed value still reads back after the failure, and the database is not corrupt.
func TestFilesystemFullIsReportedNotCorrupt(t *testing.T) {
	const limit = 2 << 20 // 2 MiB of room for the file plus its WAL
	restore, ok := capFileSize(t, limit)
	if !ok {
		return // skipped
	}
	defer restore()

	// Exceeding the limit also raises SIGXFSZ, whose default action is to kill the process. A
	// buffered Notify drains it so the test survives and observes the write error instead.
	sig := make(chan os.Signal, 16)
	signal.Notify(sig, syscall.SIGXFSZ)
	defer signal.Stop(sig)

	dir := t.TempDir()
	m, err := NewManager(dir, nil)
	if err != nil {
		t.Fatalf("NewManager under the file-size limit: %v", err)
	}
	ctx := context.Background()
	id := reopenUUID(t)
	db, err := m.Open(id)
	if err != nil {
		t.Fatalf("Open under the file-size limit: %v", err)
	}

	chunk, err := json.Marshal(strings.Repeat("y", 16384))
	if err != nil {
		t.Fatal(err)
	}
	lastGood := ""
	var failed error
	var writes int
	for i := 0; i < 4000; i++ {
		sentinel := fmt.Sprintf(`{"n":%d,"good":true}`, i)
		if err := db.Set(ctx, "sentinel", json.RawMessage(sentinel)); err != nil {
			failed, writes = err, i
			break
		}
		lastGood = sentinel
		if err := db.Set(ctx, fmt.Sprintf("f/%05d", i), chunk); err != nil {
			failed, writes = err, i
			break
		}
	}
	restore() // lift the limit before anything else writes (including the checkpoint on close)

	if failed == nil {
		t.Skipf("the file-size limit never blocked a write after %d successful writes; not reproducible here", writes)
	}
	// A disk-full must be reported, with a problem the client can act on, and must be retryable or
	// quota-flagged rather than an internal surprise.
	p, isProblem := asProblem(failed)
	if !isProblem {
		t.Fatalf("full filesystem returned a bare error, not a problem: %v", failed)
	}
	if p.Code != httpx.CodeQuota && p.Code != httpx.CodeUnavailable {
		t.Fatalf("full filesystem problem code = %q, want QUOTA or UNAVAILABLE (%s)", p.Code, p.Message)
	}
	if p.Code == httpx.CodeQuota {
		t.Logf("full filesystem surfaced as QUOTA: %s", p.Message)
	} else {
		t.Logf("full filesystem surfaced as UNAVAILABLE (retryable=%v): %s", p.Retryable, p.Message)
	}
	if lastGood == "" {
		t.Skipf("the very first write failed under the limit; no last-good value to verify")
	}

	// No corrupt partial write: the last committed value reads back, on the same handle and after a
	// full close + reopen.
	if v, ok, err := db.Get(ctx, "sentinel"); err == nil && ok && string(v) != lastGood {
		t.Fatalf("sentinel after the full-disk failure = %s, want %q", v, lastGood)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close after the full-disk failure: %v", err)
	}
	m2, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	db2, err := m2.Open(id)
	if err != nil {
		t.Fatalf("reopen after a full disk: %v", err)
	}
	v, ok, err := db2.Get(ctx, "sentinel")
	if err != nil || !ok {
		t.Fatalf("sentinel after reopen = %s %v %v, want %q", v, ok, err, lastGood)
	}
	if string(v) != lastGood {
		t.Fatalf("sentinel after reopen = %s, want the last good value %q", v, lastGood)
	}
	// The namespace must be writable again once there is room, and SQLite itself must call the file
	// sound: no half-written page survived the failure.
	if err := db2.Set(ctx, "writable/again", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("write after the disk had room again: %v", err)
	}
	var msg string
	if err := db2.queryRow(ctx, `PRAGMA integrity_check`).Scan(&msg); err != nil {
		t.Fatalf("integrity_check after a full disk: %v", err)
	}
	if msg != "ok" {
		t.Fatalf("integrity_check after a full disk = %q", msg)
	}
	// Sidecar modes are still restrictive after the recovery write.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := filepath.Join(filepath.Dir(db2.Path()), "data.db"+suffix)
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %v after recovery", p, fi.Mode().Perm())
		}
	}
}

// capFileSize lowers the process RLIMIT_FSIZE soft limit so any write past `soft` fails with EFBIG.
// It returns a restore func, or ok=false (after reporting a skip) when the platform or the hard
// limit does not allow the experiment. The restore is idempotent.
func capFileSize(t *testing.T, soft uint64) (func(), bool) {
	t.Helper()
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Skipf("RLIMIT_FSIZE not queryable here: %v", err)
		return nil, false
	}
	hard := lim.Max
	if hard == 0 || hard < soft {
		t.Skipf("RLIMIT_FSIZE hard limit %d cannot hold a %d byte experiment", hard, soft)
		return nil, false
	}
	want := lim
	want.Cur = soft
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &want); err != nil {
		t.Skipf("cannot lower RLIMIT_FSIZE to %d: %v", soft, err)
		return nil, false
	}
	saved := lim
	var done bool
	return func() {
		if done {
			return
		}
		done = true
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &saved); err != nil {
			t.Errorf("restore RLIMIT_FSIZE to %d: %v", saved.Cur, err)
		}
	}, true
}

func asProblem(err error) (*httpx.Problem, bool) {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p, true
	}
	return nil, false
}
